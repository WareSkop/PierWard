package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pierward/internal/protocol"
)

func writeFakeRestic(t *testing.T, dir string) (binPath, logPath string) {
	t.Helper()
	binPath = filepath.Join(dir, "restic")
	logPath = filepath.Join(dir, "restic-calls.log")
	stateDir := filepath.Join(dir, "state")
	_ = os.MkdirAll(stateDir, 0o755)

	script := `#!/bin/sh
set -eu
LOG="` + logPath + `"
STATE="` + stateDir + `"
echo "REPO=${RESTIC_REPOSITORY:-} PASS_SET=${RESTIC_PASSWORD:+yes} ARGS=$*" >> "$LOG"

if [ "${1:-}" = "version" ]; then
  echo "restic 0.17.1 compiled with go1.23"
  exit 0
fi

# Strip -o sftp.command=... prefix if present
while [ "${1:-}" = "-o" ]; do
  shift 2
done

CMD="${1:-}"
case "$CMD" in
  cat)
    if [ -f "$STATE/inited" ]; then exit 0; fi
    echo "Fatal: repository does not exist" >&2
    exit 10
    ;;
  init)
    touch "$STATE/inited"
    echo "created restic repository"
    ;;
  backup)
    if [ -f "$STATE/locked" ]; then
      echo "unable to create lock in backend: repository is already locked by PID 99" >&2
      exit 1
    fi
    # Drain stdin if --stdin
    for a in "$@"; do
      if [ "$a" = "--stdin" ]; then
        cat > "$STATE/last_stdin.dat"
      fi
    done
    echo '{"message_type":"summary","snapshot_id":"aabbccdd1122","data_added":4096,"files_new":3}'
    ;;
  snapshots)
    echo '[{"id":"aabbccdd11223344","short_id":"aabbccdd","time":"2026-12-02T22:00:00Z","hostname":"node-1","tags":["pierward","stack:demo"],"paths":["/opt/stacks/demo"]}]'
    ;;
  restore)
    echo "restored ok"
    ;;
  forget)
    echo "forget prune ok"
    ;;
  check)
    echo "no errors were found"
    ;;
  unlock)
    rm -f "$STATE/locked"
    echo "successfully removed locks"
    ;;
  *)
    echo "unknown cmd $CMD" >&2
    exit 2
    ;;
esac
`
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake restic: %v", err)
	}
	return binPath, logPath
}

func TestResticRunnerAllOperationsAndGuards(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	binPath, logPath := writeFakeRestic(t, tmp)
	runner := NewResticRunner(binPath)

	target := protocol.BackupTargetConfig{
		ID:             "t1",
		Name:           "rest-nas",
		Type:           "rest",
		URI:            "rest:https://backup.lan:8000/repo",
		RESTUsername:   "dp",
		RESTPassword:   "rest-secret",
		ResticPassword: "repo-secret-password",
	}

	// TestTarget initializes repo cleanly
	testRes, err := runner.TestTarget(ctx, target)
	if err != nil || !testRes.OK || !testRes.RepoInitialized {
		t.Fatalf("TestTarget failed: res=%+v err=%v", testRes, err)
	}

	// BackupPaths & BackupStdin
	srcDir := filepath.Join(tmp, "stack")
	_ = os.MkdirAll(srcDir, 0o755)
	_ = os.WriteFile(filepath.Join(srcDir, "compose.yaml"), []byte("services: {}\n"), 0o644)

	sum, err := runner.BackupPaths(ctx, target, []string{srcDir}, []string{"*.tmp"}, []string{"pierward", "stack:demo"})
	if err != nil || sum.SnapshotID != "aabbccdd1122" || sum.BytesAdded != 4096 {
		t.Fatalf("BackupPaths failed: sum=%+v err=%v", sum, err)
	}

	sumStdin, err := runner.BackupStdin(ctx, target, strings.NewReader("CREATE TABLE t(id int);"), "demo/db.sql", []string{"pierward", "stack:demo"})
	if err != nil || sumStdin.SnapshotID != "aabbccdd1122" {
		t.Fatalf("BackupStdin failed: sum=%+v err=%v", sumStdin, err)
	}
	stdinSaved, _ := os.ReadFile(filepath.Join(tmp, "state", "last_stdin.dat"))
	if string(stdinSaved) != "CREATE TABLE t(id int);" {
		t.Fatalf("expected exact stdin content, got %q", string(stdinSaved))
	}

	// Snapshots, Restore, ForgetPrune, Check, Unlock
	snaps, err := runner.ListSnapshots(ctx, target, "demo")
	if err != nil || len(snaps) != 1 || snaps[0].ShortID != "aabbccdd" {
		t.Fatalf("ListSnapshots failed: snaps=%+v err=%v", snaps, err)
	}

	restoreDir := filepath.Join(tmp, "restored")
	if _, err := runner.Restore(ctx, target, "aabbccdd", restoreDir, []string{"/opt/stacks/demo"}); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if _, err := runner.Restore(ctx, target, "bad;rm -rf", restoreDir, nil); !errors.Is(err, ErrInvalidSnapshotID) {
		t.Fatalf("expected ErrInvalidSnapshotID, got %v", err)
	}

	if _, err := runner.ForgetPrune(ctx, target, "demo", protocol.BackupRetentionPolicy{
		KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6, Prune: true,
	}); err != nil {
		t.Fatalf("ForgetPrune failed: %v", err)
	}
	if _, err := runner.Check(ctx, target, "5%"); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if _, err := runner.Check(ctx, target, "5%;evil"); err == nil {
		t.Fatal("expected invalid read_data_subset error")
	}

	// Lock detection -> ErrRepoLocked -> Unlock clears it
	_ = os.WriteFile(filepath.Join(tmp, "state", "locked"), []byte("1"), 0o644)
	if _, err := runner.BackupPaths(ctx, target, []string{srcDir}, nil, nil); !errors.Is(err, ErrRepoLocked) {
		t.Fatalf("expected ErrRepoLocked, got %v", err)
	}
	if _, err := runner.Unlock(ctx, target); err != nil {
		t.Fatalf("Unlock failed: %v", err)
	}
	if _, err := runner.BackupPaths(ctx, target, []string{srcDir}, nil, nil); err != nil {
		t.Fatalf("expected BackupPaths after Unlock to succeed, got %v", err)
	}

	// Verify RESTIC_PASSWORD was NEVER passed on CLI args and was passed via ENV
	callLogBytes, _ := os.ReadFile(logPath)
	callLog := string(callLogBytes)
	if strings.Contains(callLog, "repo-secret-password") {
		t.Fatalf("RESTIC_PASSWORD leaked into CLI args: %s", callLog)
	}
	if !strings.Contains(callLog, "PASS_SET=yes") || !strings.Contains(callLog, "--keep-daily 7 --keep-weekly 4 --keep-monthly 6 --prune") {
		t.Fatalf("expected env password and GFS prune flags in call log: %s", callLog)
	}
}
