package gitstore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureGitignoreAndPreCommitGuard(t *testing.T) {
	if err := EnsureGitignore(""); err == nil {
		t.Fatal("expected error for empty repo dir")
	}
	if _, err := CheckRepoBeforeCommit("", nil); err == nil {
		t.Fatal("expected error for empty repo dir")
	}

	dir := t.TempDir()

	// Without .gitignore, guard must block
	violations, err := CheckRepoBeforeCommit(dir, nil)
	if err != nil {
		t.Fatalf("CheckRepoBeforeCommit failed: %v", err)
	}
	if !HasBlockingViolations(violations) {
		t.Fatal("expected blocking violation when .gitignore is missing")
	}

	// EnsureGitignore creates valid .gitignore idempotently
	if err := EnsureGitignore(dir); err != nil {
		t.Fatalf("EnsureGitignore failed: %v", err)
	}
	if err := EnsureGitignore(dir); err != nil {
		t.Fatalf("second EnsureGitignore failed: %v", err)
	}

	// Safe stack files (.env.age + compose.yaml with ${VAR}) must pass without blocking
	stackDir := filepath.Join(dir, "stacks", "demo")
	_ = os.MkdirAll(stackDir, 0o755)
	_ = os.WriteFile(filepath.Join(stackDir, "compose.yaml"), []byte("services:\n  db:\n    environment:\n      POSTGRES_PASSWORD: ${DB_PASS}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(stackDir, ".env.age"), []byte("-----BEGIN AGE ENCRYPTED FILE-----\nAGE-SECRET-KEY-1LOOKSLIKEARMOR\n"), 0o644)

	violations, err = CheckRepoBeforeCommit(dir, nil)
	if err != nil {
		t.Fatalf("CheckRepoBeforeCommit failed: %v", err)
	}
	if HasBlockingViolations(violations) || len(violations) != 0 {
		t.Fatalf("expected zero violations for clean repo, got %+v", violations)
	}

	// Plaintext .env must be blocked
	_ = os.WriteFile(filepath.Join(stackDir, ".env"), []byte("DB_PASS=secret\n"), 0o600)
	violations, err = CheckRepoBeforeCommit(dir, nil)
	if err != nil {
		t.Fatalf("CheckRepoBeforeCommit with .env failed: %v", err)
	}
	if !HasBlockingViolations(violations) {
		t.Fatal("expected blocking violation for plaintext .env")
	}
	_ = os.Remove(filepath.Join(stackDir, ".env"))

	// AGE-SECRET-KEY-1 inside compose.yaml must be blocked
	_ = os.WriteFile(filepath.Join(stackDir, "compose.yaml"), []byte("x-leak: AGE-SECRET-KEY-1ABCDEF12345\n"), 0o644)
	violations, _ = CheckRepoBeforeCommit(dir, nil)
	if !HasBlockingViolations(violations) {
		t.Fatal("expected blocking violation for AGE-SECRET-KEY leak")
	}

	// PEM private key inside yaml must be blocked
	_ = os.WriteFile(filepath.Join(stackDir, "compose.yaml"), []byte("key: |\n  -----BEGIN OPENSSH PRIVATE KEY-----\n"), 0o644)
	violations, _ = CheckRepoBeforeCommit(dir, nil)
	if !HasBlockingViolations(violations) {
		t.Fatal("expected blocking violation for PEM private key")
	}

	// Plaintext password literal in YAML triggers warning (not blocking)
	_ = os.WriteFile(filepath.Join(stackDir, "compose.yaml"), []byte("services:\n  app:\n    password: hardcoded123\n"), 0o644)
	violations, _ = CheckRepoBeforeCommit(dir, nil)
	if HasBlockingViolations(violations) {
		t.Fatal("expected warning (not block) for heuristic password hint")
	}
	if len(violations) != 1 || violations[0].Severity != "warn" {
		t.Fatalf("expected 1 warn violation, got %+v", violations)
	}
}
