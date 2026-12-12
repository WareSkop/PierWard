package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"

	"github.com/klauspost/compress/zstd"
)

func TestStreamAndExtractStackArchiveRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	stacksDir := filepath.Join(tmp, "stacks")
	stackDir := filepath.Join(stacksDir, "webapp")
	if err := os.MkdirAll(filepath.Join(stackDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, "compose.yaml"), []byte("services:\n  app:\n    image: nginx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, "config", "app.conf"), []byte("port=8080\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	bindDir := filepath.Join(tmp, "bind-data")
	if err := os.MkdirAll(bindDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bindDir, "hello.txt"), []byte("from-bind-mount"), 0o644); err != nil {
		t.Fatal(err)
	}

	adapter := &fakeBackupAdapter{
		containers: []runtime.ContainerInfo{
			{ID: "c1", Name: "webapp-app-1", Service: "app", State: "running", Image: "nginx:latest"},
		},
		inspects: map[string]runtime.ContainerInspect{
			"c1": {
				ID: "c1",
				Mounts: []runtime.MountInfo{
					{Type: "bind", Source: bindDir, Destination: "/data"},
					{Type: "volume", Name: "webapp_named_vol", Source: filepath.Join(tmp, "nonexistent-vol-path"), Destination: "/vol"},
				},
			},
		},
		archiveData: map[string]string{
			"webapp_named_vol": "named-volume-tar-bytes",
		},
	}

	eng := NewEngine(nil, adapter, stacksDir, nil)
	var buf bytes.Buffer
	sum, err := eng.StreamStackArchive(context.Background(), protocol.BackupHubPullStartPayload{
		TransferID: "tr-1",
		StackName:  "webapp",
		AgentID:    "agent-1",
		Trigger:    "manual",
	}, &buf)
	if err != nil {
		t.Fatalf("StreamStackArchive failed: %v", err)
	}
	if sum.FilesCount < 3 {
		t.Fatalf("expected at least 3 archived files, got %d", sum.FilesCount)
	}
	if len(sum.Volumes) != 1 || sum.Volumes[0] != "webapp_named_vol" {
		t.Fatalf("expected fallback volume webapp_named_vol, got %v", sum.Volumes)
	}

	restoreDir := filepath.Join(tmp, "restored")
	if err := ExtractStackArchive(context.Background(), bytes.NewReader(buf.Bytes()), restoreDir); err != nil {
		t.Fatalf("ExtractStackArchive failed: %v", err)
	}

	gotCompose, err := os.ReadFile(filepath.Join(restoreDir, "stack", "compose.yaml"))
	if err != nil || !strings.Contains(string(gotCompose), "nginx") {
		t.Fatalf("restored compose.yaml mismatch: err=%v got=%q", err, string(gotCompose))
	}
	gotAppConf, err := os.ReadFile(filepath.Join(restoreDir, "stack", "config", "app.conf"))
	if err != nil || string(gotAppConf) != "port=8080\n" {
		t.Fatalf("restored app.conf mismatch: err=%v got=%q", err, string(gotAppConf))
	}
	gotBind, err := os.ReadFile(filepath.Join(restoreDir, "mounts", "01-bind-data", "hello.txt"))
	if err != nil || string(gotBind) != "from-bind-mount" {
		t.Fatalf("restored bind mount file mismatch: err=%v got=%q", err, string(gotBind))
	}
	gotVol, err := os.ReadFile(filepath.Join(restoreDir, "volumes", "webapp_named_vol.tar"))
	if err != nil || string(gotVol) != "named-volume-tar-bytes" {
		t.Fatalf("restored named volume tar mismatch: err=%v got=%q", err, string(gotVol))
	}
}

func TestExtractStackArchiveRejectsZipSlip(t *testing.T) {
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	payload := []byte("evil")
	if err := tw.WriteHeader(&tar.Header{
		Name: "../evil.txt",
		Mode: 0o644,
		Size: int64(len(payload)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = zw.Close()

	target := filepath.Join(t.TempDir(), "out")
	err = ExtractStackArchive(context.Background(), bytes.NewReader(buf.Bytes()), target)
	if err == nil || !strings.Contains(err.Error(), "unsafe archive path") {
		t.Fatalf("expected unsafe archive path error, got: %v", err)
	}
}

func TestApplyHubRetention(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		id := time.Date(2026, 12, 12-i, 12, 0, 0, 0, time.UTC).Format("20060102-150405")
		if err := os.WriteFile(filepath.Join(dir, id+".tar.zst"), []byte("archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		meta := HubSnapshotMeta{
			SnapshotID: id,
			StackName:  "app",
			CreatedAt:  base.AddDate(0, 0, -i).Format(time.RFC3339),
		}
		raw, _ := json.Marshal(meta)
		if err := os.WriteFile(filepath.Join(dir, id+".meta.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	deleted, err := ApplyHubRetention(dir, protocol.BackupRetentionPolicy{
		KeepDaily:   2,
		KeepWeekly:  0,
		KeepMonthly: 0,
		Prune:       true,
	})
	if err != nil {
		t.Fatalf("ApplyHubRetention failed: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("expected 3 deleted archives, got %d", deleted)
	}
	remaining, _ := filepath.Glob(filepath.Join(dir, "*.tar.zst"))
	if len(remaining) != 2 {
		t.Fatalf("expected 2 remaining archives, got %d", len(remaining))
	}
}
