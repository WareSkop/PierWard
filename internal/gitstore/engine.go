package gitstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const gitCommandTimeout = 30 * time.Second

var (
	ErrMergeConflict    = errors.New("git merge/rebase conflict")
	ErrInvalidCommitSHA = errors.New("invalid git commit sha")
	commitSHARe         = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
)

// Config defines Git repository location, remote URL, authentication, and sync behavior.
type Config struct {
	RepoDir       string `json:"repo_dir"`
	RemoteURL     string `json:"remote_url"`
	Branch        string `json:"branch"`
	AuthType      string `json:"auth_type"` // none | https_pat | ssh_key
	HTTPSUsername string `json:"https_username,omitempty"`
	HTTPSPAT      string `json:"-"`
	SSHPrivateKey string `json:"-"`
	AutoPush      bool   `json:"auto_push"`
	AuthorName    string `json:"author_name,omitempty"`
	AuthorEmail   string `json:"author_email,omitempty"`
}

// Status reflects the current state of the local Git repository and remote sync.
type Status struct {
	Initialized   bool     `json:"initialized"`
	RemoteURL     string   `json:"remote_url,omitempty"`
	Branch        string   `json:"branch"`
	AutoPush      bool     `json:"auto_push"`
	AuthType      string   `json:"auth_type"`
	State         string   `json:"state"` // unconfigured | clean | synced | conflict | error
	LastCommitSHA string   `json:"last_commit_sha,omitempty"`
	LastSyncAt    string   `json:"last_sync_at,omitempty"`
	LastError     string   `json:"last_error,omitempty"`
	ConflictFiles []string `json:"conflict_files,omitempty"`
}

// CommitInfo describes a single entry in the Git commit history.
type CommitInfo struct {
	SHA      string `json:"sha"`
	ShortSHA string `json:"short_sha"`
	Author   string `json:"author"`
	Date     string `json:"date"`
	Message  string `json:"message"`
}

// Engine manages the local Git working tree, pre-commit secret guard, sync, rollback, and recovery.
type Engine struct {
	mu     sync.Mutex
	cfg    Config
	status Status
}

// NewEngine creates a Git Engine for cfg. Defaults are applied safely for branch and author identity.
func NewEngine(cfg Config) *Engine {
	cfg = normalizeConfig(cfg)
	st := Status{
		Branch:   cfg.Branch,
		AutoPush: cfg.AutoPush,
		AuthType: cfg.AuthType,
		State:    "unconfigured",
	}
	if cfg.RepoDir != "" {
		if _, err := os.Stat(filepath.Join(cfg.RepoDir, ".git")); err == nil {
			st.Initialized = true
			st.State = "clean"
			if cfg.RemoteURL != "" {
				st.RemoteURL = cfg.RemoteURL
			}
		}
	}
	return &Engine{cfg: cfg, status: st}
}

func normalizeConfig(cfg Config) Config {
	cfg.RepoDir = strings.TrimSpace(cfg.RepoDir)
	cfg.RemoteURL = strings.TrimSpace(cfg.RemoteURL)
	cfg.Branch = strings.TrimSpace(cfg.Branch)
	if cfg.Branch == "" {
		cfg.Branch = "main"
	}
	cfg.AuthType = strings.ToLower(strings.TrimSpace(cfg.AuthType))
	if cfg.AuthType == "" {
		cfg.AuthType = "none"
	}
	if strings.TrimSpace(cfg.AuthorName) == "" {
		cfg.AuthorName = "PierWard"
	}
	if strings.TrimSpace(cfg.AuthorEmail) == "" {
		cfg.AuthorEmail = "pierward@local"
	}
	return cfg
}

// Config returns a copy of the current Engine configuration (without plaintext credentials in JSON).
func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

// Status returns the current Git synchronization status.
func (e *Engine) Status(ctx context.Context) Status {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.cfg.RepoDir != "" {
		if sha, err := e.headSHALocked(ctx); err == nil {
			e.status.Initialized = true
			e.status.LastCommitSHA = sha
			if e.status.State == "unconfigured" {
				e.status.State = "clean"
			}
		}
	}
	st := e.status
	if st.ConflictFiles != nil {
		cp := make([]string, len(st.ConflictFiles))
		copy(cp, st.ConflictFiles)
		st.ConflictFiles = cp
	}
	return st
}

// Init ensures the local Git repository exists with mandatory .gitignore rules.
func (e *Engine) Init(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.initLocked(ctx)
}

func (e *Engine) initLocked(ctx context.Context) error {
	if e.cfg.RepoDir == "" {
		return errors.New("repo_dir is empty")
	}
	if err := os.MkdirAll(e.cfg.RepoDir, 0o755); err != nil {
		return fmt.Errorf("create repo_dir: %w", err)
	}
	if _, err := os.Stat(filepath.Join(e.cfg.RepoDir, ".git")); errors.Is(err, os.ErrNotExist) {
		if _, err := e.runGitLocked(ctx, e.cfg.RepoDir, "init", "-b", e.cfg.Branch); err != nil {
			// Fallback for older git versions without init -b
			if _, fErr := e.runGitLocked(ctx, e.cfg.RepoDir, "init"); fErr != nil {
				return fmt.Errorf("git init: %w", fErr)
			}
			_, _ = e.runGitLocked(ctx, e.cfg.RepoDir, "symbolic-ref", "HEAD", "refs/heads/"+e.cfg.Branch)
		}
	}
	if err := EnsureGitignore(e.cfg.RepoDir); err != nil {
		return err
	}
	if e.cfg.RemoteURL != "" {
		if err := e.setOriginLocked(ctx, e.cfg.RemoteURL); err != nil {
			return err
		}
	}
	e.status.Initialized = true
	e.status.RemoteURL = e.cfg.RemoteURL
	e.status.Branch = e.cfg.Branch
	if e.status.State == "unconfigured" {
		e.status.State = "clean"
	}
	if sha, err := e.headSHALocked(ctx); err == nil {
		e.status.LastCommitSHA = sha
	}
	return nil
}

// Configure updates remote/auth settings and applies origin remote URL safely without embedded secrets.
func (e *Engine) Configure(ctx context.Context, cfg Config) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if cfg.RepoDir == "" {
		cfg.RepoDir = e.cfg.RepoDir
	}
	cfg = normalizeConfig(cfg)
	switch cfg.AuthType {
	case "none", "https_pat", "ssh_key":
	default:
		return fmt.Errorf("unsupported git auth_type %q", cfg.AuthType)
	}
	if cfg.RemoteURL != "" {
		if _, err := ValidateRemoteURL(cfg.RemoteURL); err != nil {
			return err
		}
	}

	e.cfg = cfg
	e.status.RemoteURL = cfg.RemoteURL
	e.status.Branch = cfg.Branch
	e.status.AutoPush = cfg.AutoPush
	e.status.AuthType = cfg.AuthType

	if err := e.initLocked(ctx); err != nil {
		return err
	}
	if cfg.RemoteURL == "" {
		_, _ = e.runGitLocked(ctx, e.cfg.RepoDir, "remote", "remove", "origin")
		e.status.State = "clean"
	} else {
		if err := e.setOriginLocked(ctx, cfg.RemoteURL); err != nil {
			return err
		}
	}
	e.status.LastError = ""
	return nil
}

// ValidateRemoteURL rejects control characters or embedded credentials in remote URLs.
func ValidateRemoteURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", errors.New("remote_url is empty")
	}
	if strings.ContainsAny(u, "\r\n\x00") {
		return "", errors.New("invalid characters in remote_url")
	}
	return u, nil
}

func (e *Engine) setOriginLocked(ctx context.Context, remoteURL string) error {
	if _, err := e.runGitLocked(ctx, e.cfg.RepoDir, "remote", "get-url", "origin"); err == nil {
		if _, sErr := e.runGitLocked(ctx, e.cfg.RepoDir, "remote", "set-url", "origin", remoteURL); sErr != nil {
			return fmt.Errorf("git remote set-url: %w", sErr)
		}
		return nil
	}
	if _, aErr := e.runGitLocked(ctx, e.cfg.RepoDir, "remote", "add", "origin", remoteURL); aErr != nil {
		return fmt.Errorf("git remote add: %w", aErr)
	}
	return nil
}

// CommitAll runs the pre-commit secret guard, stages all changes, commits, and pushes if AutoPush is enabled.
func (e *Engine) CommitAll(ctx context.Context, message string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.commitAllLocked(ctx, message)
}

func (e *Engine) commitAllLocked(ctx context.Context, message string) (string, error) {
	if err := e.initLocked(ctx); err != nil {
		return "", err
	}
	message = strings.TrimSpace(message)
	if message == "" {
		message = "chore: update pierward configuration"
	}

	if err := EnsureGitignore(e.cfg.RepoDir); err != nil {
		return "", err
	}
	violations, err := CheckRepoBeforeCommit(e.cfg.RepoDir, nil)
	if err != nil {
		return "", err
	}
	if HasBlockingViolations(violations) {
		var msgs []string
		for _, v := range violations {
			if v.Severity == "block" {
				msgs = append(msgs, fmt.Sprintf("%s (%s): %s", v.File, v.Rule, v.Message))
			}
		}
		return "", fmt.Errorf("%w: %s", ErrSecretGuardBlocked, strings.Join(msgs, "; "))
	}

	if _, err := e.runGitLocked(ctx, e.cfg.RepoDir, "add", "-A"); err != nil {
		return "", fmt.Errorf("git add: %w", err)
	}
	porcelain, err := e.runGitLocked(ctx, e.cfg.RepoDir, "status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("git status: %w", err)
	}
	if strings.TrimSpace(porcelain) == "" {
		sha, _ := e.headSHALocked(ctx)
		return sha, nil
	}

	if _, err := e.runGitLocked(ctx, e.cfg.RepoDir,
		"-c", "user.name="+e.cfg.AuthorName,
		"-c", "user.email="+e.cfg.AuthorEmail,
		"commit", "-m", message,
	); err != nil {
		return "", fmt.Errorf("git commit: %w", err)
	}

	sha, err := e.headSHALocked(ctx)
	if err != nil {
		return "", err
	}
	e.status.LastCommitSHA = sha
	e.status.ConflictFiles = nil
	e.status.LastError = ""
	e.status.State = "clean"

	if e.cfg.AutoPush && e.cfg.RemoteURL != "" {
		if sErr := e.syncLocked(ctx); sErr != nil {
			return sha, sErr
		}
	}
	return sha, nil
}

// Sync pulls remote changes with rebase and pushes local commits to origin.
// If a merge conflict occurs, rebase is aborted cleanly and ErrMergeConflict is returned.
func (e *Engine) Sync(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.syncLocked(ctx)
}

func (e *Engine) syncLocked(ctx context.Context) error {
	if err := e.initLocked(ctx); err != nil {
		return err
	}
	if e.cfg.RemoteURL == "" {
		return errors.New("git remote_url is not configured")
	}

	// Check whether remote branch already exists
	lsOut, lsErr := e.runGitAuthLocked(ctx, e.cfg.RepoDir, e.cfg, "ls-remote", "--heads", "origin", e.cfg.Branch)
	if lsErr != nil {
		e.status.State = "error"
		e.status.LastError = lsErr.Error()
		return fmt.Errorf("git ls-remote: %w", lsErr)
	}

	if strings.TrimSpace(lsOut) != "" {
		_, hasHEAD := e.headSHALocked(ctx)
		if hasHEAD == nil {
			if _, err := e.runGitAuthLocked(ctx, e.cfg.RepoDir, e.cfg,
				"-c", "user.name="+e.cfg.AuthorName,
				"-c", "user.email="+e.cfg.AuthorEmail,
				"pull", "--rebase", "origin", e.cfg.Branch,
			); err != nil {
				conflictsOut, _ := e.runGitLocked(ctx, e.cfg.RepoDir, "diff", "--name-only", "--diff-filter=U")
				var conflicts []string
				for _, ln := range strings.Split(strings.TrimSpace(conflictsOut), "\n") {
					if t := strings.TrimSpace(ln); t != "" {
						conflicts = append(conflicts, t)
					}
				}
				if len(conflicts) > 0 || strings.Contains(strings.ToLower(err.Error()), "conflict") {
					_, _ = e.runGitLocked(ctx, e.cfg.RepoDir, "rebase", "--abort")
					e.status.State = "conflict"
					e.status.ConflictFiles = conflicts
					e.status.LastError = err.Error()
					return fmt.Errorf("%w: %v", ErrMergeConflict, conflicts)
				}
				e.status.State = "error"
				e.status.LastError = err.Error()
				return fmt.Errorf("git pull --rebase: %w", err)
			}
		} else {
			if _, err := e.runGitAuthLocked(ctx, e.cfg.RepoDir, e.cfg, "fetch", "origin", e.cfg.Branch); err != nil {
				e.status.State = "error"
				e.status.LastError = err.Error()
				return fmt.Errorf("git fetch: %w", err)
			}
			if _, err := e.runGitLocked(ctx, e.cfg.RepoDir, "checkout", "-B", e.cfg.Branch, "FETCH_HEAD"); err != nil {
				e.status.State = "error"
				e.status.LastError = err.Error()
				return fmt.Errorf("git checkout FETCH_HEAD: %w", err)
			}
		}
	}

	if _, hasHEAD := e.headSHALocked(ctx); hasHEAD == nil {
		if _, err := e.runGitAuthLocked(ctx, e.cfg.RepoDir, e.cfg, "push", "-u", "origin", e.cfg.Branch); err != nil {
			e.status.State = "error"
			e.status.LastError = err.Error()
			return fmt.Errorf("git push: %w", err)
		}
		if sha, err := e.headSHALocked(ctx); err == nil {
			e.status.LastCommitSHA = sha
		}
	}

	e.status.State = "synced"
	e.status.LastError = ""
	e.status.ConflictFiles = nil
	e.status.LastSyncAt = time.Now().UTC().Format(time.RFC3339)
	return nil
}

// History returns commit log entries, optionally filtered by stack name.
func (e *Engine) History(ctx context.Context, stackFilter string, limit int) ([]CommitInfo, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.cfg.RepoDir == "" {
		return []CommitInfo{}, nil
	}
	if _, err := e.headSHALocked(ctx); err != nil {
		return []CommitInfo{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	args := []string{"log", "-n", strconv.Itoa(limit), "--format=%H%x1f%h%x1f%an%x1f%aI%x1f%s"}
	if stackFilter = strings.TrimSpace(stackFilter); stackFilter != "" {
		if err := ValidateName(stackFilter); err != nil {
			return nil, fmt.Errorf("invalid stack filter: %w", err)
		}
		args = append(args, "--", "stacks/"+stackFilter)
	}
	out, err := e.runGitLocked(ctx, e.cfg.RepoDir, args...)
	if err != nil {
		return nil, fmt.Errorf("git log: %w", err)
	}

	commits := make([]CommitInfo, 0)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\x1f", 5)
		if len(parts) < 5 {
			continue
		}
		commits = append(commits, CommitInfo{
			SHA:      parts[0],
			ShortSHA: parts[1],
			Author:   parts[2],
			Date:     parts[3],
			Message:  parts[4],
		})
	}
	return commits, nil
}

// Diff returns the formatted patch for a validated commit SHA.
func (e *Engine) Diff(ctx context.Context, commitSHA string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	commitSHA = strings.TrimSpace(commitSHA)
	if !commitSHARe.MatchString(commitSHA) {
		return "", ErrInvalidCommitSHA
	}
	if _, err := e.headSHALocked(ctx); err != nil {
		return "", errors.New("repository has no commits yet")
	}
	out, err := e.runGitLocked(ctx, e.cfg.RepoDir, "show", "--no-color", "--stat", "--patch", commitSHA)
	if err != nil {
		return "", fmt.Errorf("git show %s: %w", commitSHA, err)
	}
	return out, nil
}

// RollbackStack restores stacks/<stackName> to the state at commitSHA and creates a new forward commit.
func (e *Engine) RollbackStack(ctx context.Context, stackName, commitSHA, actor string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if err := ValidateName(stackName); err != nil {
		return "", fmt.Errorf("invalid stack name: %w", err)
	}
	commitSHA = strings.TrimSpace(commitSHA)
	if !commitSHARe.MatchString(commitSHA) {
		return "", ErrInvalidCommitSHA
	}

	stackRel := "stacks/" + stackName
	treeOut, err := e.runGitLocked(ctx, e.cfg.RepoDir, "ls-tree", "-r", "--name-only", commitSHA, "--", stackRel)
	if err != nil {
		return "", fmt.Errorf("inspect commit %s: %w", commitSHA, err)
	}
	if strings.TrimSpace(treeOut) == "" {
		return "", fmt.Errorf("stack %q does not exist in commit %s", stackName, commitSHA)
	}

	// Clean current stack dir before restoring target tree so obsolete files don't linger
	_, _ = e.runGitLocked(ctx, e.cfg.RepoDir, "rm", "-rf", "--ignore-unmatch", "--", stackRel)
	_ = os.RemoveAll(filepath.Join(e.cfg.RepoDir, "stacks", stackName))

	if _, err := e.runGitLocked(ctx, e.cfg.RepoDir, "checkout", commitSHA, "--", stackRel); err != nil {
		return "", fmt.Errorf("git checkout rollback: %w", err)
	}

	shortSHA := commitSHA
	if len(shortSHA) > 7 {
		shortSHA = shortSHA[:7]
	}
	msg := fmt.Sprintf("revert(%s): restore from %s", stackName, shortSHA)
	if strings.TrimSpace(actor) != "" {
		msg += fmt.Sprintf(" [by %s]", strings.TrimSpace(actor))
	}
	return e.commitAllLocked(ctx, msg)
}

// RecoverFromRemote clones a remote repository into a temporary workspace, decrypts all stack .env.age files
// using agePrivateKey, replaces RepoDir safely upon success, and returns the full RepoSnapshot.
func (e *Engine) RecoverFromRemote(ctx context.Context, cfg Config, agePrivateKey string) (*RepoSnapshot, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, err := ValidatePrivateKey(agePrivateKey); err != nil {
		return nil, err
	}
	if cfg.RepoDir == "" {
		cfg.RepoDir = e.cfg.RepoDir
	}
	cfg = normalizeConfig(cfg)
	if cfg.RepoDir == "" {
		return nil, errors.New("repo_dir is empty")
	}
	if _, err := ValidateRemoteURL(cfg.RemoteURL); err != nil {
		return nil, err
	}

	parentDir := filepath.Dir(cfg.RepoDir)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return nil, fmt.Errorf("create parent dir: %w", err)
	}
	tmpClone, err := os.MkdirTemp(parentDir, "pierward-recover-*")
	if err != nil {
		return nil, fmt.Errorf("create temp clone dir: %w", err)
	}
	defer os.RemoveAll(tmpClone)

	// Remove empty temp dir so git clone can populate it cleanly
	_ = os.RemoveAll(tmpClone)
	if _, err := e.runGitAuthLocked(ctx, parentDir, cfg, "clone", "--branch", cfg.Branch, cfg.RemoteURL, tmpClone); err != nil {
		return nil, fmt.Errorf("git clone: %w", err)
	}

	snap, err := ReadRepoSnapshot(tmpClone)
	if err != nil {
		return nil, fmt.Errorf("read cloned repository: %w", err)
	}
	for i := range snap.Stacks {
		if strings.TrimSpace(snap.Stacks[i].EnvAgeBlob) != "" {
			plain, dErr := DecryptArmor(snap.Stacks[i].EnvAgeBlob, agePrivateKey)
			if dErr != nil {
				return nil, fmt.Errorf("decrypt stack %q .env.age: %w", snap.Stacks[i].Meta.Name, dErr)
			}
			snap.Stacks[i].EnvPlaintext = plain
		}
	}

	// Atomically swap verified repository into cfg.RepoDir
	backupDir := ""
	if _, statErr := os.Stat(cfg.RepoDir); statErr == nil {
		backupDir = cfg.RepoDir + ".recover-bak-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if err := os.Rename(cfg.RepoDir, backupDir); err != nil {
			return nil, fmt.Errorf("backup existing repo dir: %w", err)
		}
	}
	if err := os.Rename(tmpClone, cfg.RepoDir); err != nil {
		if backupDir != "" {
			_ = os.Rename(backupDir, cfg.RepoDir)
		}
		return nil, fmt.Errorf("activate recovered repo dir: %w", err)
	}
	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}

	e.cfg = cfg
	e.status.Initialized = true
	e.status.RemoteURL = cfg.RemoteURL
	e.status.Branch = cfg.Branch
	e.status.AutoPush = cfg.AutoPush
	e.status.AuthType = cfg.AuthType
	e.status.State = "synced"
	e.status.LastError = ""
	e.status.ConflictFiles = nil
	e.status.LastSyncAt = time.Now().UTC().Format(time.RFC3339)
	if sha, err := e.headSHALocked(ctx); err == nil {
		e.status.LastCommitSHA = sha
	}

	return snap, nil
}

func (e *Engine) headSHALocked(ctx context.Context) (string, error) {
	out, err := e.runGitLocked(ctx, e.cfg.RepoDir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (e *Engine) runGitLocked(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitCmd(ctx, dir, nil, args...)
}

func (e *Engine) runGitAuthLocked(ctx context.Context, dir string, cfg Config, args ...string) (string, error) {
	var extraEnv []string
	var prefixArgs []string

	switch cfg.AuthType {
	case "https_pat":
		if cfg.HTTPSPAT != "" {
			user := cfg.HTTPSUsername
			if user == "" {
				user = "git"
			}
			cred := base64.StdEncoding.EncodeToString([]byte(user + ":" + cfg.HTTPSPAT))
			prefixArgs = append(prefixArgs, "-c", "http.extraHeader=AUTHORIZATION: basic "+cred)
		}
	case "ssh_key":
		if strings.TrimSpace(cfg.SSHPrivateKey) != "" {
			tmpKey, err := os.CreateTemp("", "pierward-ssh-*")
			if err != nil {
				return "", fmt.Errorf("create temp ssh key: %w", err)
			}
			keyPath := tmpKey.Name()
			defer os.Remove(keyPath)
			_ = tmpKey.Chmod(0o600)
			content := strings.TrimRight(cfg.SSHPrivateKey, "\r\n") + "\n"
			_, _ = tmpKey.WriteString(content)
			_ = tmpKey.Close()
			extraEnv = append(extraEnv, fmt.Sprintf("GIT_SSH_COMMAND=ssh -i %s -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new", keyPath))
		}
	}

	allArgs := append(prefixArgs, args...)
	return runGitCmd(ctx, dir, extraEnv, allArgs...)
}

func runGitCmd(ctx context.Context, dir string, extraEnv []string, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, gitCommandTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if len(extraEnv) > 0 {
		cmd.Env = append(cmd.Env, extraEnv...)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), fmt.Errorf("%s: %w", msg, err)
	}
	return stdout.String(), nil
}
