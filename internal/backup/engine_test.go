package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

type fakeBackupAdapter struct {
	containers      []runtime.ContainerInfo
	inspects        map[string]runtime.ContainerInspect
	execRes         runtime.ExecResult
	execErr         error
	execCalls       []runtime.ExecRequest
	actions         []string
	archivedVolumes []string
	archiveData     map[string]string
}

func (f *fakeBackupAdapter) Info(_ context.Context) (runtime.RuntimeInfo, error) {
	return runtime.RuntimeInfo{Kind: runtime.RuntimeMock}, nil
}
func (f *fakeBackupAdapter) ListStacks(_ context.Context) ([]runtime.StackSummary, error) {
	return nil, nil
}
func (f *fakeBackupAdapter) DeployStack(_ context.Context, _ runtime.DeployStackRequest) (runtime.DeployStackResult, error) {
	return runtime.DeployStackResult{}, nil
}
func (f *fakeBackupAdapter) StopStack(_ context.Context, _ string, _ time.Duration) error {
	return nil
}
func (f *fakeBackupAdapter) RemoveStack(_ context.Context, _ string, _ bool) error { return nil }
func (f *fakeBackupAdapter) ListContainers(_ context.Context, _ string) ([]runtime.ContainerInfo, error) {
	return f.containers, nil
}
func (f *fakeBackupAdapter) InspectContainer(_ context.Context, cid string) (runtime.ContainerInspect, error) {
	if ins, ok := f.inspects[cid]; ok {
		return ins, nil
	}
	return runtime.ContainerInspect{ID: cid}, nil
}
func (f *fakeBackupAdapter) ContainerAction(_ context.Context, cid string, action runtime.ContainerAction) error {
	f.actions = append(f.actions, string(action)+":"+cid)
	return nil
}
func (f *fakeBackupAdapter) Exec(_ context.Context, req runtime.ExecRequest) (runtime.ExecResult, error) {
	f.execCalls = append(f.execCalls, req)
	return f.execRes, f.execErr
}
func (f *fakeBackupAdapter) StreamLogs(_ context.Context, _ runtime.LogStreamRequest) (io.ReadCloser, error) {
	return nil, nil
}
func (f *fakeBackupAdapter) ContainerStats(_ context.Context, _ string) (runtime.ContainerStatsSample, error) {
	return runtime.ContainerStatsSample{}, nil
}
func (f *fakeBackupAdapter) ListVolumes(_ context.Context, _ string) ([]runtime.VolumeInfo, error) {
	return nil, nil
}
func (f *fakeBackupAdapter) ListImages(_ context.Context) ([]runtime.ImageInfo, error) {
	return nil, nil
}
func (f *fakeBackupAdapter) PullImage(_ context.Context, _ string, _ *runtime.RegistryAuth) error {
	return nil
}
func (f *fakeBackupAdapter) LoadImage(_ context.Context, _ io.Reader) (runtime.ImageLoadResult, error) {
	return runtime.ImageLoadResult{}, nil
}
func (f *fakeBackupAdapter) RemoveImage(_ context.Context, _ string, _ bool) error { return nil }
func (f *fakeBackupAdapter) UsedHostPorts(_ context.Context) ([]runtime.HostPortBinding, error) {
	return nil, nil
}
func (f *fakeBackupAdapter) ListNetworks(_ context.Context) ([]runtime.NetworkInfo, error) {
	return nil, nil
}
func (f *fakeBackupAdapter) EnsureNetwork(_ context.Context, _ runtime.NetworkSpec) error {
	return nil
}
func (f *fakeBackupAdapter) RemoveNetwork(_ context.Context, _ string) error { return nil }
func (f *fakeBackupAdapter) ListHostInterfaces(_ context.Context) ([]runtime.HostInterface, error) {
	return nil, nil
}
func (f *fakeBackupAdapter) RenderEffectiveCompose(_ context.Context, _ string) (string, error) {
	return "", nil
}
func (f *fakeBackupAdapter) ArchiveVolume(_ context.Context, volumeName, _ string) (io.ReadCloser, error) {
	f.archivedVolumes = append(f.archivedVolumes, volumeName)
	data := "TAR-DATA-" + volumeName
	if f.archiveData != nil {
		if v, ok := f.archiveData[volumeName]; ok {
			data = v
		}
	}
	return io.NopCloser(strings.NewReader(data)), nil
}

func TestEngineRunStackBackupMountAbortDumpAndColdRecovery(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	binPath, _ := writeFakeRestic(t, tmp)
	runner := NewResticRunner(binPath)
	runner.MountInfoPath = filepath.Join(tmp, "mountinfo")
	_ = os.WriteFile(runner.MountInfoPath, []byte("22 1 8:1 / / rw - ext4 /dev/sda1 rw\n"), 0o644)

	stacksDir := filepath.Join(tmp, "stacks")
	_ = os.MkdirAll(filepath.Join(stacksDir, "app"), 0o755)
	_ = os.WriteFile(filepath.Join(stacksDir, "app", "compose.yaml"), []byte("services: {}\n"), 0o644)

	volDir := filepath.Join(tmp, "pgvol")
	_ = os.MkdirAll(volDir, 0o755)

	adapter := &fakeBackupAdapter{
		containers: []runtime.ContainerInfo{
			{ID: "c-db", Name: "app-db-1", Service: "db", State: "running"},
			{ID: "c-web", Name: "app-web-1", Service: "web", State: "running"},
		},
		inspects: map[string]runtime.ContainerInspect{
			"c-db": {
				ID: "c-db",
				Labels: map[string]string{
					"pierward.backup.strategy":        "dump",
					"pierward.backup.db.type":         "postgres",
					"pierward.backup.db.password_env": "POSTGRES_PASSWORD",
					"pierward.backup.exclude_volume":  "true",
				},
				Mounts: []runtime.MountInfo{{Type: "volume", Source: volDir, Destination: "/var/lib/postgresql/data"}},
			},
			"c-web": {ID: "c-web"},
		},
		execRes: runtime.ExecResult{ExitCode: 0, Stdout: "-- SQL DUMP\n"},
	}
	eng := NewEngine(runner, adapter, stacksDir, nil)

	// 1. Missing mountpoint aborts BEFORE touching containers
	_, err := eng.RunStackBackup(ctx, protocol.BackupRunPayload{
		StackName: "app",
		Target:    protocol.BackupTargetConfig{Type: "nfs", MountRoot: filepath.Join(tmp, "unmounted"), URI: filepath.Join(tmp, "unmounted", "repo"), ResticPassword: "pw"},
	})
	if !errors.Is(err, ErrBackupTargetNotMounted) || len(adapter.execCalls) != 0 {
		t.Fatalf("expected mount abort before exec, got err=%v execs=%d", err, len(adapter.execCalls))
	}

	// 2. Failed DB dump (exit code 1) aborts backup cleanly
	adapter.execRes = runtime.ExecResult{ExitCode: 1, Stderr: "pg_dumpall: auth failed"}
	_, err = eng.RunStackBackup(ctx, protocol.BackupRunPayload{
		StackName: "app",
		Target:    protocol.BackupTargetConfig{Type: "rest", URI: "rest:https://backup/repo", ResticPassword: "pw"},
	})
	if err == nil || !strings.Contains(err.Error(), "exited with code 1") {
		t.Fatalf("expected db dump exit code failure, got %v", err)
	}

	// 3. Successful DB dump + stack files + retention
	adapter.execRes = runtime.ExecResult{ExitCode: 0, Stdout: "-- VALID SQL DUMP\n"}
	res, err := eng.RunStackBackup(ctx, protocol.BackupRunPayload{
		StackName:  "app",
		AgentID:    "agent-1",
		Trigger:    "manual",
		EnvContent: "POSTGRES_PASSWORD=topsecret\n",
		Target:     protocol.BackupTargetConfig{Type: "rest", URI: "rest:https://backup/repo", ResticPassword: "pw"},
		Retention:  protocol.BackupRetentionPolicy{KeepDaily: 7, Prune: true},
	})
	if err != nil {
		t.Fatalf("RunStackBackup failed: %v", err)
	}
	if res.SnapshotID == "" || len(res.DumpSnapshotIDs) != 1 {
		t.Fatalf("expected snapshot and dump snapshot IDs, got %+v", res)
	}

	// 4. Cold backup guarantees containers are restarted even if restic fails (locked repo)
	_ = os.WriteFile(filepath.Join(tmp, "state", "locked"), []byte("1"), 0o644)
	adapter.actions = nil
	_, err = eng.RunStackBackup(ctx, protocol.BackupRunPayload{
		StackName:   "app",
		ComposeYAML: "services:\n  db:\n    image: postgres\n  web:\n    image: nginx\n    depends_on: [db]\n",
		Strategies: []protocol.BackupServiceStrategy{
			{Service: "db", Strategy: "stop"},
			{Service: "web", Strategy: "stop"},
		},
		Target: protocol.BackupTargetConfig{Type: "rest", URI: "rest:https://backup/repo", ResticPassword: "pw"},
	})
	if !errors.Is(err, ErrRepoLocked) {
		t.Fatalf("expected ErrRepoLocked during cold backup, got %v", err)
	}
	joinedActions := strings.Join(adapter.actions, ",")
	if joinedActions != "stop:c-web,stop:c-db,start:c-db,start:c-web" {
		t.Fatalf("expected deterministic stop(web->db) and guaranteed restart(db->web), got %q", joinedActions)
	}
}

func TestEngineRunStackBackupNamedVolumeFallback(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	binPath, logPath := writeFakeRestic(t, tmp)
	runner := NewResticRunner(binPath)

	stacksDir := filepath.Join(tmp, "stacks")
	_ = os.MkdirAll(filepath.Join(stacksDir, "app"), 0o755)
	_ = os.WriteFile(filepath.Join(stacksDir, "app", "compose.yaml"), []byte("services: {}\n"), 0o644)

	accessibleVolDir := filepath.Join(tmp, "accessible_vol")
	_ = os.MkdirAll(accessibleVolDir, 0o755)

	adapter := &fakeBackupAdapter{
		containers: []runtime.ContainerInfo{
			{ID: "c-app", Name: "app-web-1", Service: "web", State: "running"},
			{ID: "c-db", Name: "app-db-1", Service: "db", State: "running"},
		},
		inspects: map[string]runtime.ContainerInspect{
			"c-app": {
				ID: "c-app",
				Mounts: []runtime.MountInfo{
					{Type: "volume", Name: "app_accessible", Source: accessibleVolDir, Destination: "/accessible"},
					{Type: "volume", Name: "app_data", Source: "/nonexistent/docker/volumes/app_data/_data", Destination: "/data"},
				},
			},
			"c-db": {
				ID: "c-db",
				Labels: map[string]string{
					"pierward.backup.strategy":        "dump",
					"pierward.backup.db.type":         "postgres",
					"pierward.backup.db.password_env": "POSTGRES_PASSWORD",
					"pierward.backup.exclude_volume":  "true",
				},
				Mounts: []runtime.MountInfo{
					{Type: "volume", Name: "app_pgdata", Source: "/nonexistent/docker/volumes/app_pgdata/_data", Destination: "/var/lib/postgresql/data"},
				},
			},
		},
		execRes: runtime.ExecResult{ExitCode: 0, Stdout: "-- SQL DUMP\n"},
	}

	eng := NewEngine(runner, adapter, stacksDir, nil)
	res, err := eng.RunStackBackup(ctx, protocol.BackupRunPayload{
		StackName:  "app",
		AgentID:    "agent-1",
		Trigger:    "manual",
		EnvContent: "POSTGRES_PASSWORD=secret\n",
		Target:     protocol.BackupTargetConfig{Type: "rest", URI: "rest:https://backup/repo", ResticPassword: "pw"},
	})
	if err != nil {
		t.Fatalf("RunStackBackup failed: %v", err)
	}
	if len(adapter.archivedVolumes) != 1 || adapter.archivedVolumes[0] != "app_data" {
		t.Fatalf("expected only app_data to be archived via fallback, got %v", adapter.archivedVolumes)
	}
	if len(res.DumpSnapshotIDs) != 2 {
		t.Fatalf("expected 2 stdin snapshots (db dump + app_data volume), got %d (%+v)", len(res.DumpSnapshotIDs), res)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read restic log: %v", err)
	}
	logStr := string(logBytes)
	if !strings.Contains(logStr, "--stdin-filename app/volumes/app_data.tar") {
		t.Fatalf("expected restic --stdin-filename app/volumes/app_data.tar in log, got:\n%s", logStr)
	}
	if !strings.Contains(logStr, "--tag volume:app_data") {
		t.Fatalf("expected restic --tag volume:app_data in log, got:\n%s", logStr)
	}
	if !strings.Contains(logStr, accessibleVolDir) {
		t.Fatalf("expected direct backup path %q in log, got:\n%s", accessibleVolDir, logStr)
	}
	if strings.Contains(logStr, "volume:app_pgdata") || strings.Contains(logStr, "app/volumes/app_pgdata.tar") {
		t.Fatalf("expected excluded DB volume app_pgdata not to be backed up, got:\n%s", logStr)
	}
}
