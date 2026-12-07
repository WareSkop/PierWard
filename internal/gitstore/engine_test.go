package gitstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func initBareRemote(t *testing.T) string {
	t.Helper()
	bareDir := filepath.Join(t.TempDir(), "remote.git")
	if _, err := runGitCmd(context.Background(), "", nil, "init", "--bare", "-b", "main", bareDir); err != nil {
		t.Fatalf("init bare remote: %v", err)
	}
	return bareDir
}

func TestEngineEndToEndCommitHistoryDiffRollbackAndRecover(t *testing.T) {
	ctx := context.Background()
	bareRemote := initBareRemote(t)

	repoDir := filepath.Join(t.TempDir(), "hub-repo")
	eng := NewEngine(Config{
		RepoDir:   repoDir,
		RemoteURL: bareRemote,
		Branch:    "main",
		AutoPush:  true,
	})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	// Empty history returns empty slice without error
	hist, err := eng.History(ctx, "", 10)
	if err != nil || len(hist) != 0 {
		t.Fatalf("expected empty history, got len=%d err=%v", len(hist), err)
	}

	kp, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	_ = WriteRecipientsFile(repoDir, []string{kp.PublicKey})
	_ = WriteNetworkFile(repoDir, NetworkMeta{ID: "net-1", Name: "apps_internal", Driver: "bridge", Subnet: "172.25.0.0/24"})

	envV1, _ := EncryptArmor("APP_SECRET=v1\n", kp.PublicKey)
	if err := WriteStackFiles(repoDir, StackMeta{ID: "st-1", Name: "caddy", AgentID: "agent-1"}, "services:\n  caddy:\n    image: caddy:2.8\n", envV1); err != nil {
		t.Fatalf("WriteStackFiles v1: %v", err)
	}
	sha1, err := eng.CommitAll(ctx, "stack(caddy): initial v1 [by admin]")
	if err != nil {
		t.Fatalf("CommitAll v1 failed: %v", err)
	}
	if sha1 == "" {
		t.Fatal("expected non-empty commit SHA")
	}

	// Pre-Commit-Guard must block plaintext .env even if placed inside repo
	_ = os.WriteFile(filepath.Join(repoDir, "stacks", "caddy", ".env"), []byte("LEAK=1\n"), 0o600)
	if _, err := eng.CommitAll(ctx, "should block"); !errors.Is(err, ErrSecretGuardBlocked) {
		t.Fatalf("expected ErrSecretGuardBlocked, got %v", err)
	}
	_ = os.Remove(filepath.Join(repoDir, "stacks", "caddy", ".env"))

	// Commit v2
	envV2, _ := EncryptArmor("APP_SECRET=v2\n", kp.PublicKey)
	_ = WriteStackFiles(repoDir, StackMeta{ID: "st-1", Name: "caddy", AgentID: "agent-1"}, "services:\n  caddy:\n    image: caddy:2.9\n", envV2)
	sha2, err := eng.CommitAll(ctx, "stack(caddy): update to v2 [by admin]")
	if err != nil {
		t.Fatalf("CommitAll v2 failed: %v", err)
	}

	// History & Diff
	hist, err = eng.History(ctx, "caddy", 10)
	if err != nil || len(hist) != 2 {
		t.Fatalf("expected 2 history commits for caddy, got len=%d err=%v", len(hist), err)
	}
	diffOut, err := eng.Diff(ctx, sha2)
	if err != nil || !strings.Contains(diffOut, "caddy:2.9") {
		t.Fatalf("unexpected diff output: err=%v out=%q", err, diffOut)
	}
	if _, err := eng.Diff(ctx, "bad;rm -rf /"); !errors.Is(err, ErrInvalidCommitSHA) {
		t.Fatalf("expected ErrInvalidCommitSHA for injection attempt, got %v", err)
	}

	// Rollback stack caddy back to sha1 -> creates linear v3 forward commit
	sha3, err := eng.RollbackStack(ctx, "caddy", sha1, "admin")
	if err != nil {
		t.Fatalf("RollbackStack failed: %v", err)
	}
	if sha3 == sha1 || sha3 == sha2 {
		t.Fatalf("expected new forward commit SHA, got %s", sha3)
	}
	compAfterRollback, _ := os.ReadFile(filepath.Join(repoDir, "stacks", "caddy", "compose.yaml"))
	if !strings.Contains(string(compAfterRollback), "caddy:2.8") {
		t.Fatalf("expected caddy:2.8 after rollback, got %s", string(compAfterRollback))
	}

	// 1-Key-Disaster-Recovery on a completely fresh Engine
	freshRepo := filepath.Join(t.TempDir(), "recovered-repo")
	eng2 := NewEngine(Config{RepoDir: freshRepo})
	// Wrong private key must fail cleanly before activating repo
	wrongKP, _ := GenerateKeyPair()
	if _, err := eng2.RecoverFromRemote(ctx, Config{RemoteURL: bareRemote, Branch: "main"}, wrongKP.PrivateKey); err == nil {
		t.Fatal("expected RecoverFromRemote with wrong age key to fail")
	}

	snap, err := eng2.RecoverFromRemote(ctx, Config{RemoteURL: bareRemote, Branch: "main"}, kp.PrivateKey)
	if err != nil {
		t.Fatalf("RecoverFromRemote failed: %v", err)
	}
	if len(snap.Networks) != 1 || snap.Networks[0].Name != "apps_internal" {
		t.Fatalf("unexpected recovered networks: %+v", snap.Networks)
	}
	if len(snap.Stacks) != 1 || snap.Stacks[0].Meta.Name != "caddy" {
		t.Fatalf("unexpected recovered stacks: %+v", snap.Stacks)
	}
	if snap.Stacks[0].EnvPlaintext != "APP_SECRET=v1\n" {
		t.Fatalf("expected decrypted v1 env after rollback+recover, got %q", snap.Stacks[0].EnvPlaintext)
	}
}

func TestEngineSyncConflictDetection(t *testing.T) {
	ctx := context.Background()
	bareRemote := initBareRemote(t)

	// Repo A pushes initial compose.yaml
	repoA := filepath.Join(t.TempDir(), "repo-a")
	engA := NewEngine(Config{RepoDir: repoA, RemoteURL: bareRemote, Branch: "main", AutoPush: true})
	_ = engA.Init(ctx)
	_ = WriteStackFiles(repoA, StackMeta{Name: "app", AgentID: "a1"}, "services:\n  app:\n    image: alpine:3.19\n", "")
	if _, err := engA.CommitAll(ctx, "init"); err != nil {
		t.Fatalf("engA initial commit: %v", err)
	}

	// Repo B clones same state (AutoPush=false)
	repoB := filepath.Join(t.TempDir(), "repo-b")
	engB := NewEngine(Config{RepoDir: repoB, RemoteURL: bareRemote, Branch: "main", AutoPush: false})
	if _, err := engB.RecoverFromRemote(ctx, Config{RemoteURL: bareRemote, Branch: "main"}, func() string { kp, _ := GenerateKeyPair(); return kp.PrivateKey }()); err != nil {
		t.Fatalf("engB clone: %v", err)
	}

	// Repo A modifies compose.yaml and pushes
	_ = WriteStackFiles(repoA, StackMeta{Name: "app", AgentID: "a1"}, "services:\n  app:\n    image: alpine:3.20\n", "")
	if _, err := engA.CommitAll(ctx, "update A"); err != nil {
		t.Fatalf("engA update: %v", err)
	}

	// Repo B modifies same line locally without pulling first, then Sync() -> conflict!
	_ = WriteStackFiles(repoB, StackMeta{Name: "app", AgentID: "a1"}, "services:\n  app:\n    image: alpine:3.21\n", "")
	if _, err := engB.CommitAll(ctx, "update B"); err != nil {
		t.Fatalf("engB local commit: %v", err)
	}

	err := engB.Sync(ctx)
	if !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict, got %v", err)
	}
	st := engB.Status(ctx)
	if st.State != "conflict" {
		t.Fatalf("expected status.State=conflict, got %+v", st)
	}
	// Verify repo is clean (rebase aborted, no lingering .git/rebase-merge)
	if _, statErr := os.Stat(filepath.Join(repoB, ".git", "rebase-merge")); !os.IsNotExist(statErr) {
		t.Fatal("expected rebase --abort to clean up rebase-merge")
	}
}

func TestEngineValidationErrors(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(Config{})
	if err := eng.Init(ctx); err == nil {
		t.Fatal("expected Init with empty repo_dir to fail")
	}
	if err := eng.Configure(ctx, Config{RepoDir: t.TempDir(), AuthType: "kerberos"}); err == nil {
		t.Fatal("expected Configure with invalid auth_type to fail")
	}
	if _, err := ValidateRemoteURL(""); err == nil {
		t.Fatal("expected empty remote url error")
	}
	if _, err := ValidateRemoteURL("https://example.com\nrm -rf"); err == nil {
		t.Fatal("expected newline injection error in remote url")
	}
}
