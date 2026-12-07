package telemetry

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pierward/internal/protocol"

	"github.com/klauspost/compress/zstd"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write boom") }

func TestLogStoreWriteQueryDownloadAndCorruptHandling(t *testing.T) {
	if _, err := NewLogStore("", nil); err == nil {
		t.Fatal("expected error for empty baseDir")
	}

	dir := t.TempDir()
	store, err := NewLogStore(dir, nil)
	if err != nil {
		t.Fatalf("NewLogStore: %v", err)
	}
	if store.BaseDir() != filepath.Clean(dir) {
		t.Fatalf("unexpected BaseDir: %s", store.BaseDir())
	}

	if _, err := store.WriteBatch("", nil); err == nil {
		t.Fatal("expected error when agentID empty")
	}
	if n, err := store.WriteBatch("agent-1", nil); err != nil || n != 0 {
		t.Fatalf("expected 0 written for empty batch, got n=%d err=%v", n, err)
	}

	day1 := "2026-12-01T10:00:00Z"
	day1b := "2026-12-01T10:05:00Z"

	// First batch: stack + standalone + path-traversal name check
	n, err := store.WriteBatch("agent-1", []protocol.LogBatchEntry{
		{
			ContainerID:   "cid-web",
			ContainerName: "web",
			StackName:     "shop",
			Stream:        "stdout",
			Timestamp:     day1,
			Line:          "HTTP server listening on :8080",
		},
		{
			ContainerID:   "cid-solo",
			ContainerName: "../escape",
			StackName:     "",
			Stream:        "",
			Timestamp:     day1b,
			Line:          "ERROR failed connection timeout",
		},
	})
	if err != nil || n != 2 {
		t.Fatalf("WriteBatch 1: n=%d err=%v", n, err)
	}

	// Second append to same daily file (multi-frame zstd append)
	n, err = store.WriteBatch("agent-1", []protocol.LogBatchEntry{
		{
			ContainerID:   "cid-web",
			ContainerName: "web",
			StackName:     "shop",
			Stream:        "stderr",
			Timestamp:     "2026-12-01T10:10:00Z",
			Line:          "WARN upstream retry #1",
		},
	})
	if err != nil || n != 1 {
		t.Fatalf("WriteBatch 2: n=%d err=%v", n, err)
	}

	// Standalone stored under _standalone and sanitized outside traversal
	standalonePath := filepath.Join(dir, "agent-1", standaloneStackDir, "_escape", "2026-12-01.log.zst")
	if _, err := os.Stat(standalonePath); err != nil {
		t.Fatalf("expected sanitized standalone archive at %s: %v", standalonePath, err)
	}

	// Corrupt a daily file with partially valid JSON + invalid JSON line
	corruptMixPath := filepath.Join(dir, "agent-1", "broken", "app", "2026-12-01.log.zst")
	if err := os.MkdirAll(filepath.Dir(corruptMixPath), 0o750); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Create(corruptMixPath)
	zw, _ := zstd.NewWriter(f)
	_, _ = zw.Write([]byte("not-valid-json\n{\"agent_id\":\"agent-1\",\"stack_name\":\"broken\",\"container_name\":\"app\",\"stream\":\"stdout\",\"timestamp\":\"2026-12-01T11:00:00Z\",\"line\":\"recovered line\"}\n"))
	_ = zw.Close()
	_ = f.Close()

	// Completely corrupted zstd bytes should be skipped cleanly without crashing Query
	badZstd := filepath.Join(dir, "agent-1", "broken", "corrupt", "2026-12-01.log.zst")
	if err := os.MkdirAll(filepath.Dir(badZstd), 0o750); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(badZstd, []byte("not-zstd-bytes"), 0o640)

	// Invalid regex rejected explicitly
	if _, err := store.Query(LogQueryFilter{Search: "[unclosed"}); err == nil {
		t.Fatal("expected regex validation error")
	}

	// Query all
	all, err := store.Query(LogQueryFilter{AgentID: "agent-1"})
	if err != nil {
		t.Fatalf("Query all: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("expected 4 valid lines (skipping corrupt), got %d: %+v", len(all), all)
	}

	// Query regex + stack + stream
	filtered, err := store.Query(LogQueryFilter{
		AgentID:   "agent-1",
		StackName: "shop",
		Stream:    "stderr",
		Search:    `retry #\d+`,
	})
	if err != nil || len(filtered) != 1 || !strings.Contains(filtered[0].Line, "retry #1") {
		t.Fatalf("unexpected filtered query result: len=%d err=%v %+v", len(filtered), err, filtered)
	}

	// Download plain text + writer error path
	var dl bytes.Buffer
	dlCount, err := store.Download(&dl, LogQueryFilter{AgentID: "agent-1", StackName: "_standalone"})
	if err != nil || dlCount != 1 {
		t.Fatalf("Download standalone: count=%d err=%v", dlCount, err)
	}
	if !strings.Contains(dl.String(), "ERROR failed connection timeout") {
		t.Fatalf("unexpected download text: %s", dl.String())
	}
	if _, err := store.Download(failingWriter{}, LogQueryFilter{AgentID: "agent-1"}); err == nil {
		t.Fatal("expected writer error propagation in Download")
	}
	if _, err := store.Download(nil, LogQueryFilter{}); err == nil {
		t.Fatal("expected error for nil writer")
	}
}

func TestLogStoreEnforceRetentionAgeAndSize(t *testing.T) {
	dir := t.TempDir()
	store, err := NewLogStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	oldDate := time.Now().UTC().Add(-45 * 24 * time.Hour).Format("2006-01-02")
	recentDate1 := time.Now().UTC().Add(-2 * 24 * time.Hour).Format("2006-01-02")
	recentDate2 := time.Now().UTC().Add(-1 * 24 * time.Hour).Format("2006-01-02")
	today := time.Now().UTC().Format("2006-01-02")

	// Write one aged-out file and 3 recent files under agent-age
	_, err = store.WriteBatch("agent-age", []protocol.LogBatchEntry{
		{ContainerName: "c1", StackName: "s1", Stream: "stdout", Timestamp: oldDate + "T12:00:00Z", Line: "ancient"},
		{ContainerName: "c1", StackName: "s1", Stream: "stdout", Timestamp: today + "T12:00:00Z", Line: "fresh"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Write > 1 MiB incompressible random-ish data split across recentDate1 & recentDate2 under agent-size
	p1 := filepath.Join(dir, "agent-size", "s1", "c1", recentDate1+".log.zst")
	p2 := filepath.Join(dir, "agent-size", "s1", "c1", recentDate2+".log.zst")
	_ = os.MkdirAll(filepath.Dir(p1), 0o750)
	// Raw file size on disk counts toward MaxSizeMB
	_ = os.WriteFile(p1, bytes.Repeat([]byte("A"), 700*1024), 0o640)
	_ = os.WriteFile(p2, bytes.Repeat([]byte("B"), 700*1024), 0o640)

	stats, err := store.EnforceRetention([]RetentionPolicy{
		{AgentID: "*", MaxAgeDays: 30, MaxSizeMB: 10},
		{AgentID: "agent-size", MaxAgeDays: 30, MaxSizeMB: 1},
	}, 30, 10)
	if err != nil {
		t.Fatalf("EnforceRetention: %v", err)
	}
	if stats.DeletedFiles < 2 || stats.FreedBytes == 0 {
		t.Fatalf("expected old + oversized files deleted, got %+v", stats)
	}

	// Ancient file must be gone; fresh file kept; recentDate1 pruned to satisfy 1 MiB cap while recentDate2 remains.
	if _, err := os.Stat(filepath.Join(dir, "agent-age", "s1", "c1", oldDate+".log.zst")); !os.IsNotExist(err) {
		t.Fatal("expected old archive to be deleted")
	}
	if _, err := os.Stat(filepath.Join(dir, "agent-age", "s1", "c1", today+".log.zst")); err != nil {
		t.Fatal("expected today's archive to remain")
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Fatal("expected oldest oversized file p1 to be pruned first")
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatal("expected newer file p2 to remain under 1 MiB budget")
	}
}
