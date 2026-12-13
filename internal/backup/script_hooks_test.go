package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

func TestRunHooksHostEnvAndParams(t *testing.T) {
	tmp := t.TempDir()
	stackDir := filepath.Join(tmp, "stacks", "mystack")
	if err := os.MkdirAll(stackDir, 0o755); err != nil {
		t.Fatal(err)
	}

	adapter := runtime.NewMockAdapter()
	ctx := context.Background()
	if _, err := adapter.DeployStack(ctx, runtime.DeployStackRequest{
		StackName:   "mystack",
		ComposeYAML: "services:\n  db_1:\n    image: postgres:16\n",
	}); err != nil {
		t.Fatal(err)
	}
	ctrs, err := adapter.ListContainers(ctx, "mystack")
	if err != nil || len(ctrs) == 0 {
		t.Fatalf("expected mock containers, got err=%v", err)
	}

	eng := NewEngine(nil, adapter, filepath.Join(tmp, "stacks"), nil)
	outFile := filepath.Join(tmp, "hook-env.txt")
	hooks := []protocol.BackupHookSpec{
		{
			Name:    "host-env-test",
			Phase:   "pre_backup",
			Target:  "host",
			Service: "db_1",
			Params: map[string]string{
				"DUMP_DIR": "/backup",
				"OUT_FILE": outFile,
			},
			Script: `printf "%s|%s|%s|%s|%s|%s" "$PIERWARD_SERVICE_NAME" "$PIERWARD_CONTAINER_NAME" "$PIERWARD_RUNTIME" "$PIERWARD_STACK_NAME" "$POSTGRES_PASSWORD" "$DUMP_DIR" > "$OUT_FILE"`,
		},
	}

	outputs, err := eng.RunHooks(ctx, "pre_backup", HookExecContext{
		StackName:  "mystack",
		AgentID:    "agent-1",
		Trigger:    "manual",
		EnvContent: "POSTGRES_PASSWORD=secret-pw\n",
		Containers: ctrs,
	}, hooks)
	if err != nil {
		t.Fatalf("RunHooks failed: %v (outputs=%v)", err, outputs)
	}

	gotBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read hook output file: %v", err)
	}
	got := string(gotBytes)
	wantPrefix := "db_1|" + strings.TrimPrefix(ctrs[0].Name, "/") + "|mock|mystack|secret-pw|/backup"
	if got != wantPrefix {
		t.Fatalf("hook env mismatch:\ngot:  %q\nwant: %q", got, wantPrefix)
	}
}

type recordingExecAdapter struct {
	*runtime.MockAdapter
	execLog []runtime.ExecRequest
}

func (r *recordingExecAdapter) Exec(_ context.Context, req runtime.ExecRequest) (runtime.ExecResult, error) {
	r.execLog = append(r.execLog, req)
	return runtime.ExecResult{ExitCode: 0, Stdout: "dump ok"}, nil
}

func TestRunHooksContainerTargetAndErrors(t *testing.T) {
	baseAdapter := runtime.NewMockAdapter()
	ctx := context.Background()
	if _, err := baseAdapter.DeployStack(ctx, runtime.DeployStackRequest{
		StackName:   "app",
		ComposeYAML: "services:\n  db_1:\n    image: postgres:16\n  db_2:\n    image: postgres:16\n",
	}); err != nil {
		t.Fatal(err)
	}
	ctrs, err := baseAdapter.ListContainers(ctx, "app")
	if err != nil {
		t.Fatal(err)
	}

	adapter := &recordingExecAdapter{MockAdapter: baseAdapter}

	eng := NewEngine(nil, adapter, t.TempDir(), nil)
	hooks := []protocol.BackupHookSpec{
		{
			Name:    "pg-dump",
			Phase:   "pre_backup",
			Target:  "container",
			Service: "db_1",
			Script:  "pg_dumpall > /backup/db_1.sql",
		},
		{
			Name:    "pg-dump",
			Phase:   "pre_backup",
			Target:  "container",
			Service: "db_2",
			Script:  "pg_dumpall > /backup/db_2.sql",
		},
	}

	outputs, err := eng.RunHooks(ctx, "pre_backup", HookExecContext{
		StackName:  "app",
		Containers: ctrs,
	}, hooks)
	if err != nil {
		t.Fatalf("RunHooks container failed: %v", err)
	}
	if len(outputs) != 2 || len(adapter.execLog) != 2 {
		t.Fatalf("expected 2 exec calls and 2 outputs, got exec=%d outputs=%d", len(adapter.execLog), len(outputs))
	}
	if adapter.execLog[0].ContainerID == adapter.execLog[1].ContainerID {
		t.Fatalf("expected different container IDs for db_1 and db_2, got %q", adapter.execLog[0].ContainerID)
	}

	// Missing container should fail
	_, err = eng.RunHooks(ctx, "pre_backup", HookExecContext{
		StackName:  "app",
		Containers: ctrs,
	}, []protocol.BackupHookSpec{{
		Name:    "missing",
		Phase:   "pre_backup",
		Target:  "container",
		Service: "db_missing",
		Script:  "echo hi",
	}})
	if err == nil {
		t.Fatal("expected error for missing container")
	}
}

func TestStreamStackArchivePreBackupAbort(t *testing.T) {
	tmp := t.TempDir()
	stacksDir := filepath.Join(tmp, "stacks")
	if err := os.MkdirAll(filepath.Join(stacksDir, "demo"), 0o755); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(nil, runtime.NewMockAdapter(), stacksDir, nil)
	var buf bytes.Buffer
	onErrFile := filepath.Join(tmp, "on-error-ran")

	_, err := eng.StreamStackArchive(context.Background(), protocol.BackupHubPullStartPayload{
		TransferID: "t1",
		StackName:  "demo",
		Hooks: []protocol.BackupHookSpec{
			{
				Name:   "fail-pre",
				Phase:  "pre_backup",
				Target: "host",
				Script: "echo boom >&2; exit 1",
			},
		},
	}, &buf)
	if err == nil {
		t.Fatal("expected pre_backup failure to abort StreamStackArchive")
	}
	if buf.Len() != 0 {
		t.Fatalf("expected empty archive on pre_backup abort, got %d bytes", buf.Len())
	}

	// Test RunOnError post_backup hook runs when pre_backup succeeded but later step fails?
	// Here we verify RunHooks with BackupFailed=true only runs RunOnError=true hooks.
	_, err = eng.RunHooks(context.Background(), "post_backup", HookExecContext{
		StackName:    "demo",
		BackupFailed: true,
	}, []protocol.BackupHookSpec{
		{
			Name:       "skip-me",
			Phase:      "post_backup",
			Target:     "host",
			RunOnError: false,
			Script:     "exit 9",
		},
		{
			Name:       "run-me",
			Phase:      "post_backup",
			Target:     "host",
			RunOnError: true,
			Script:     "touch " + onErrFile,
		},
	})
	if err != nil {
		t.Fatalf("RunHooks on error failed: %v", err)
	}
	if _, statErr := os.Stat(onErrFile); statErr != nil {
		t.Fatalf("expected RunOnError hook to create %s: %v", onErrFile, statErr)
	}
}
