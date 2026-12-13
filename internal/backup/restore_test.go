package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

func TestClearDirectoryContentsSafetyGuards(t *testing.T) {
	if err := clearDirectoryContents(""); err == nil {
		t.Fatal("expected error for empty path")
	}
	if err := clearDirectoryContents("/"); err == nil {
		t.Fatal("expected error for root /")
	}
	if err := clearDirectoryContents("/tmp"); err == nil {
		t.Fatal("expected error for top-level /tmp")
	}
}

func TestRestoreHubArchiveToStack(t *testing.T) {
	tmp := t.TempDir()
	stacksDir := filepath.Join(tmp, "stacks")
	stackDir := filepath.Join(stacksDir, "demo")
	if err := os.MkdirAll(filepath.Join(stackDir, "old-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, "stale.txt"), []byte("old-stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, "old-dir", "legacy.txt"), []byte("old-legacy"), 0o644); err != nil {
		t.Fatal(err)
	}

	mountDir := filepath.Join(tmp, "ext-mount")
	if err := os.MkdirAll(mountDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mountDir, "stale-mount.txt"), []byte("old-mount"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Setup mock runtime with a running stack and a named volume
	adapter := runtime.NewMockAdapter()
	ctx := context.Background()
	if _, err := adapter.DeployStack(ctx, runtime.DeployStackRequest{
		StackName:   "demo",
		ComposeYAML: "services:\n  app:\n    image: alpine:3.21\n",
	}); err != nil {
		t.Fatal(err)
	}
	vol, err := adapter.CreateVolume(ctx, runtime.VolumeCreateSpec{Name: "demo_data"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vol.Mountpoint, "old-vol.txt"), []byte("old-vol-content"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Prepare staging dir simulating extracted .tar.zst archive
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(filepath.Join(stagingDir, "stack", "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagingDir, "stack", "config", "app.yml"), []byte("restored: true"), 0o644); err != nil {
		t.Fatal(err)
	}

	stagedMount := filepath.Join(stagingDir, "mounts", "01-ext-mount")
	if err := os.MkdirAll(stagedMount, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedMount, "fresh.txt"), []byte("fresh-mount"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create volume tar archive inside staging/volumes/demo_data.tar
	if err := os.MkdirAll(filepath.Join(stagingDir, "volumes"), 0o755); err != nil {
		t.Fatal(err)
	}
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	payload := []byte("restored-volume-file")
	if err := tw.WriteHeader(&tar.Header{Name: "vault.db", Mode: 0o644, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagingDir, "volumes", "demo_data.tar"), tarBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(nil, adapter, stacksDir, nil)
	var stages []string
	res, err := eng.RestoreHubArchiveToStack(
		ctx,
		stagingDir,
		"demo",
		"services:\n  app:\n    image: alpine:3.21\n",
		"",
		nil,
		[]string{stackDir, mountDir},
		[]string{"demo_data"},
		func(stage, _ string, _ int) {
			stages = append(stages, stage)
		},
	)
	if err != nil {
		t.Fatalf("RestoreHubArchiveToStack failed: %v", err)
	}
	if !res.Restored || res.Mode != "container" {
		t.Fatalf("unexpected restore result: %+v", res)
	}
	if len(stages) == 0 {
		t.Fatal("expected progress callbacks")
	}

	// Old files must be deleted
	if _, err := os.Stat(filepath.Join(stackDir, "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected stale.txt to be deleted, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(mountDir, "stale-mount.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected stale-mount.txt to be deleted, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(vol.Mountpoint, "old-vol.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected old-vol.txt to be deleted, err=%v", err)
	}

	// Restored files must exist
	gotCfg, err := os.ReadFile(filepath.Join(stackDir, "config", "app.yml"))
	if err != nil || string(gotCfg) != "restored: true" {
		t.Fatalf("stack config mismatch: err=%v got=%q", err, string(gotCfg))
	}
	gotMount, err := os.ReadFile(filepath.Join(mountDir, "fresh.txt"))
	if err != nil || string(gotMount) != "fresh-mount" {
		t.Fatalf("mount file mismatch: err=%v got=%q", err, string(gotMount))
	}
	gotVol, err := os.ReadFile(filepath.Join(vol.Mountpoint, "vault.db"))
	if err != nil || string(gotVol) != "restored-volume-file" {
		t.Fatalf("volume file mismatch: err=%v got=%q", err, string(gotVol))
	}

	// Container must be running again
	ctrs, err := adapter.ListContainers(ctx, "demo")
	if err != nil || len(ctrs) == 0 {
		t.Fatalf("expected demo containers, got err=%v ctrs=%+v", err, ctrs)
	}
	if ctrs[0].State != "running" {
		t.Fatalf("expected container to be restarted and running, got %q", ctrs[0].State)
	}
	if len(res.RestartedContainers) == 0 {
		t.Fatalf("expected restarted_containers to be populated")
	}
}

func TestRestoreHubArchiveToStack_FailureKeepsContainersStopped(t *testing.T) {
	tmp := t.TempDir()
	stacksDir := filepath.Join(tmp, "stacks")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(filepath.Join(stagingDir, "stack"), 0o755); err != nil {
		t.Fatal(err)
	}

	adapter := runtime.NewMockAdapter()
	ctx := context.Background()
	if _, err := adapter.DeployStack(ctx, runtime.DeployStackRequest{
		StackName:   "demo",
		ComposeYAML: "services:\n  db:\n    image: postgres:16\n",
	}); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(nil, adapter, stacksDir, nil)

	// 1. Pre-restore failure must abort restore and leave containers stopped
	hooksPreFail := []protocol.BackupHookSpec{
		{
			Name:   "pre-fail",
			Phase:  "pre_restore",
			Target: "host",
			Script: "exit 1",
		},
	}
	_, err := eng.RestoreHubArchiveToStack(ctx, stagingDir, "demo", "services:\n  db:\n    image: postgres:16\n", "", hooksPreFail, nil, nil, nil)
	if err == nil {
		t.Fatal("expected pre_restore failure")
	}
	ctrs, err := adapter.ListContainers(ctx, "demo")
	if err != nil || len(ctrs) == 0 {
		t.Fatalf("expected demo containers, got err=%v", err)
	}
	if ctrs[0].State == "running" {
		t.Fatalf("expected container to remain stopped after pre_restore failure, got %q", ctrs[0].State)
	}

	// Bring container back up and test post_restore failure
	if err := adapter.ContainerAction(ctx, ctrs[0].ID, runtime.ActionStart); err != nil {
		t.Fatal(err)
	}
	hooksPostFail := []protocol.BackupHookSpec{
		{
			Name:   "post-fail",
			Phase:  "post_restore",
			Target: "host",
			Script: "echo 'import failed' >&2; exit 2",
		},
	}
	res, err := eng.RestoreHubArchiveToStack(ctx, stagingDir, "demo", "services:\n  db:\n    image: postgres:16\n", "", hooksPostFail, nil, nil, nil)
	if err == nil {
		t.Fatal("expected post_restore failure")
	}
	if len(res.RestartedContainers) != 0 {
		t.Fatalf("expected restarted_containers to be empty on post_restore failure, got %v", res.RestartedContainers)
	}
	ctrsAfter, err := adapter.ListContainers(ctx, "demo")
	if err != nil || len(ctrsAfter) == 0 {
		t.Fatalf("expected demo containers, got err=%v", err)
	}
	if ctrsAfter[0].State == "running" {
		t.Fatalf("expected container to be stopped after post_restore failure, got %q", ctrsAfter[0].State)
	}
}
