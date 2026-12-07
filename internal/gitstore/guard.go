package gitstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ErrSecretGuardBlocked indicates that a pre-commit check detected unencrypted secrets or forbidden files.
var ErrSecretGuardBlocked = errors.New("pre-commit secret guard blocked commit")

// GuardViolation describes a single finding produced by CheckRepoBeforeCommit.
type GuardViolation struct {
	File     string `json:"file"`
	Rule     string `json:"rule"`
	Message  string `json:"message"`
	Severity string `json:"severity"` // "block" | "warn"
}

var RequiredGitignoreRules = []string{
	".env",
	"*.env",
	".env.*",
	"!.env.age",
	"!*.env.age",
	"*.key",
	"*.pem",
	"id_rsa",
	"id_ed25519",
	"age.key",
	"compose.pierward.yaml",
	"data/",
	"*.db",
	"*.db-shm",
	"*.db-wal",
}

var (
	agePrivLeakRe = regexp.MustCompile(`AGE-SECRET-KEY-1[0-9A-Za-z]+`)
	pemPrivLeakRe = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	yamlPassHint  = regexp.MustCompile(`(?i)^\s*[a-z0-9_]*(password|passwd|secret|token|api_key)\s*:\s*["']?([^"'\s#]+)["']?\s*$`)
)

// EnsureGitignore creates or updates .gitignore in repoDir with all mandatory secret exclusion rules.
func EnsureGitignore(repoDir string) error {
	if strings.TrimSpace(repoDir) == "" {
		return errors.New("repo directory is empty")
	}
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		return fmt.Errorf("create repo directory: %w", err)
	}
	giPath := filepath.Join(repoDir, ".gitignore")
	existing := ""
	if b, err := os.ReadFile(giPath); err == nil {
		existing = string(b)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read .gitignore: %w", err)
	}

	present := make(map[string]bool)
	var lines []string
	for _, ln := range strings.Split(existing, "\n") {
		trimmed := strings.TrimSpace(ln)
		if trimmed != "" || len(lines) > 0 {
			lines = append(lines, strings.TrimRight(ln, "\r"))
		}
		if trimmed != "" {
			present[trimmed] = true
		}
	}

	// Remove trailing blank lines before appending missing rules
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	changed := false
	for _, rule := range RequiredGitignoreRules {
		if !present[rule] {
			lines = append(lines, rule)
			present[rule] = true
			changed = true
		}
	}

	if !changed && existing != "" {
		return nil
	}
	content := strings.Join(lines, "\n") + "\n"
	return os.WriteFile(giPath, []byte(content), 0o644)
}

// CheckRepoBeforeCommit validates .gitignore and scans files for plaintext secrets before a commit.
func CheckRepoBeforeCommit(repoDir string, files []string) ([]GuardViolation, error) {
	if strings.TrimSpace(repoDir) == "" {
		return nil, errors.New("repo directory is empty")
	}

	var violations []GuardViolation

	// 1. Validate .gitignore presence and mandatory rules
	giBytes, err := os.ReadFile(filepath.Join(repoDir, ".gitignore"))
	if err != nil {
		violations = append(violations, GuardViolation{
			File:     ".gitignore",
			Rule:     "MISSING_GITIGNORE",
			Message:  ".gitignore fehlt und muss vor jedem Commit angelegt werden",
			Severity: "block",
		})
	} else {
		rules := make(map[string]bool)
		for _, ln := range strings.Split(string(giBytes), "\n") {
			rules[strings.TrimSpace(ln)] = true
		}
		for _, req := range RequiredGitignoreRules {
			if !rules[req] {
				violations = append(violations, GuardViolation{
					File:     ".gitignore",
					Rule:     "MISSING_GITIGNORE_RULE",
					Message:  fmt.Sprintf("Pflichtregel %q fehlt in .gitignore", req),
					Severity: "block",
				})
			}
		}
	}

	// 2. Determine files to scan
	scanList := files
	if len(scanList) == 0 {
		err = filepath.WalkDir(repoDir, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			if d.IsDir() {
				if d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rErr := filepath.Rel(repoDir, p)
			if rErr != nil {
				return rErr
			}
			scanList = append(scanList, filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			return violations, fmt.Errorf("walk repo files: %w", err)
		}
	}

	// 3. Scan each file
	for _, rel := range scanList {
		rel = filepath.ToSlash(strings.TrimSpace(rel))
		if rel == "" || strings.HasPrefix(rel, ".git/") {
			continue
		}
		base := filepath.Base(rel)

		if isForbiddenFileName(base, rel) {
			violations = append(violations, GuardViolation{
				File:     rel,
				Rule:     "FORBIDDEN_FILE",
				Message:  fmt.Sprintf("Unverschlüsselte Secret-/Key-/DB-Datei %q darf nicht ins Git committet werden", rel),
				Severity: "block",
			})
			continue
		}

		// Encrypted .age files are intentionally allowed and not scanned as plaintext
		if strings.HasSuffix(base, ".age") {
			continue
		}

		fullPath := filepath.Join(repoDir, filepath.FromSlash(rel))
		info, sErr := os.Stat(fullPath)
		if sErr != nil || info.IsDir() || info.Size() > 2<<20 {
			continue
		}
		b, rErr := os.ReadFile(fullPath)
		if rErr != nil {
			return violations, fmt.Errorf("read %s: %w", rel, rErr)
		}
		content := string(b)

		if agePrivLeakRe.MatchString(content) {
			violations = append(violations, GuardViolation{
				File:     rel,
				Rule:     "AGE_PRIVATE_KEY_LEAK",
				Message:  "Klartext age-Private-Key (AGE-SECRET-KEY-1...) erkannt",
				Severity: "block",
			})
		}
		if pemPrivLeakRe.MatchString(content) {
			violations = append(violations, GuardViolation{
				File:     rel,
				Rule:     "PRIVATE_KEY_LEAK",
				Message:  "Unverschlüsselter PEM Private Key erkannt",
				Severity: "block",
			})
		}

		if strings.HasSuffix(base, ".yaml") || strings.HasSuffix(base, ".yml") {
			for _, ln := range strings.Split(content, "\n") {
				m := yamlPassHint.FindStringSubmatch(ln)
				if len(m) == 3 {
					val := m[2]
					if !strings.Contains(val, "${") && val != "true" && val != "false" && val != "null" && val != `""` {
						violations = append(violations, GuardViolation{
							File:     rel,
							Rule:     "PLAINTEXT_SECRET_HINT",
							Message:  fmt.Sprintf("Verdächtiges Klartext-Literal bei Feld %q — bevorzugt ${VAR} über .env.age referenzieren", m[1]),
							Severity: "warn",
						})
					}
				}
			}
		}
	}

	return violations, nil
}

// HasBlockingViolations reports whether any violation has Severity == "block".
func HasBlockingViolations(violations []GuardViolation) bool {
	for _, v := range violations {
		if v.Severity == "block" {
			return true
		}
	}
	return false
}

func isForbiddenFileName(base, rel string) bool {
	lowerBase := strings.ToLower(base)
	lowerRel := strings.ToLower(rel)

	if strings.HasSuffix(lowerBase, ".age") {
		return false
	}
	if lowerBase == ".env" || strings.HasPrefix(lowerBase, ".env.") || strings.HasSuffix(lowerBase, ".env") {
		return true
	}
	for _, exact := range []string{"id_rsa", "id_ed25519", "id_ecdsa", "age.key", "compose.pierward.yaml"} {
		if lowerBase == exact {
			return true
		}
	}
	for _, ext := range []string{".key", ".pem", ".db", ".db-shm", ".db-wal"} {
		if strings.HasSuffix(lowerBase, ext) {
			return true
		}
	}
	if strings.HasPrefix(lowerRel, "data/") {
		return true
	}
	return false
}
