package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseLevel(t *testing.T) {
	cases := []struct {
		in      string
		want    slog.Level
		wantErr bool
	}{
		{"", slog.LevelInfo, false},
		{"DEBUG", slog.LevelDebug, false},
		{"info", slog.LevelInfo, false},
		{"warn", slog.LevelWarn, false},
		{"warning", slog.LevelWarn, false},
		{"ERROR", slog.LevelError, false},
		{"trace", slog.LevelInfo, true},
	}
	for _, tc := range cases {
		got, err := ParseLevel(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ParseLevel(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
		}
		if got != tc.want {
			t.Fatalf("ParseLevel(%q)=%v want=%v", tc.in, got, tc.want)
		}
	}
}

func TestRedactStringAndIsSecretKey(t *testing.T) {
	raw := "failed auth Bearer abc.def.ghi with AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ and https://alice:s3cr3t@git.example.com/repo.git?token=xyz123&path=/ok"
	red := RedactString(raw)
	for _, leaked := range []string{"abc.def.ghi", "AGE-SECRET-KEY-1QQQ", "alice:s3cr3t", "xyz123"} {
		if strings.Contains(red, leaked) {
			t.Fatalf("expected %q to be redacted, got %q", leaked, red)
		}
	}
	if !strings.Contains(red, "path=/ok") {
		t.Fatalf("expected benign query param to remain intact, got %q", red)
	}
	if RedactString("") != "" {
		t.Fatal("expected empty string to stay empty")
	}

	secretKeys := []string{"token", "age_private_key", "https_pat", "pat", "password", "env_plaintext", "Authorization"}
	for _, k := range secretKeys {
		if !IsSecretKey(k) {
			t.Fatalf("expected %q to be treated as secret key", k)
		}
	}
	safeKeys := []string{"", "path", "pattern", "stack_name", "status", "agent_id"}
	for _, k := range safeKeys {
		if IsSecretKey(k) {
			t.Fatalf("expected %q NOT to be treated as secret key", k)
		}
	}
}

func TestRotatingFileWriterLifecycle(t *testing.T) {
	if _, err := NewRotatingFileWriter("   ", 100, 2); err == nil {
		t.Fatal("expected error for empty log path")
	}

	dir := t.TempDir()
	logPath := filepath.Join(dir, "logs", "pierward.log")
	w, err := NewRotatingFileWriter(logPath, 64, 2)
	if err != nil {
		t.Fatalf("NewRotatingFileWriter failed: %v", err)
	}

	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat log file failed: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions, got %04o", perm)
	}

	// Write enough lines to trigger multiple rotations beyond maxBackups=2
	line := strings.Repeat("a", 40) + "\n"
	for i := 0; i < 6; i++ {
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatalf("write %d failed: %v", i, err)
		}
	}

	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated .1 file: %v", err)
	}
	if _, err := os.Stat(logPath + ".2"); err != nil {
		t.Fatalf("expected rotated .2 file: %v", err)
	}
	if _, err := os.Stat(logPath + ".3"); !os.IsNotExist(err) {
		t.Fatalf("expected .3 file to be pruned (maxBackups=2), got err=%v", err)
	}

	// Concurrent writes should never race or fail
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_, _ = w.Write([]byte("concurrent-entry\n"))
			}
		}()
	}
	wg.Wait()

	if err := w.Close(); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("idempotent second Close failed: %v", err)
	}
	if _, err := w.Write([]byte("after-close")); err == nil {
		t.Fatal("expected Write after Close to fail")
	}
}

func TestSetupSetLevelAndRedaction(t *testing.T) {
	if _, err := Setup(Config{Level: "invalid"}); err == nil {
		t.Fatal("expected error for invalid log level")
	}
	if _, err := Setup(Config{Level: "info", Format: "xml"}); err == nil {
		t.Fatal("expected error for invalid log format")
	}

	var console bytes.Buffer
	logFile := filepath.Join(t.TempDir(), "hub.log")
	l, err := Setup(Config{
		Level:     "warn",
		Format:    "json",
		FilePath:  logFile,
		Component: "hub",
		Console:   &console,
	})
	if err != nil {
		t.Fatalf("Setup failed: %v", err)
	}
	defer l.Close()

	if l.Level() != "warn" {
		t.Fatalf("expected level warn, got %s", l.Level())
	}

	l.Slog().Info("should-be-filtered")
	l.Slog().Warn("visible warning with AGE-SECRET-KEY-1ABC123", "token", "raw-secret", "path", "/ok")
	if err := l.SetLevel("debug"); err != nil {
		t.Fatalf("SetLevel(debug) failed: %v", err)
	}
	if l.Level() != "debug" {
		t.Fatalf("expected level debug, got %s", l.Level())
	}
	if err := l.SetLevel("bad"); err == nil {
		t.Fatal("expected SetLevel(bad) to fail")
	}
	l.Slog().Debug("now visible debug")

	fileBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file failed: %v", err)
	}
	content := string(fileBytes)
	if strings.Contains(content, "should-be-filtered") {
		t.Fatalf("info log should have been filtered at warn level: %s", content)
	}
	if strings.Contains(content, "raw-secret") || strings.Contains(content, "AGE-SECRET-KEY-1ABC123") {
		t.Fatalf("secret leaked in log file: %s", content)
	}
	if !strings.Contains(content, "now visible debug") {
		t.Fatalf("expected debug log after SetLevel(debug), got %s", content)
	}

	// Verify valid JSON lines
	lines := strings.Split(strings.TrimSpace(content), "\n")
	for _, ln := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(ln), &obj); err != nil {
			t.Fatalf("expected valid JSON log line, got %q: %v", ln, err)
		}
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestRecoverMiddlewareRequestLoggerAndSafeGo(t *testing.T) {
	var buf syncBuffer
	l, err := Setup(Config{Level: "debug", Format: "text", FilePath: "none", Console: &buf})
	if err != nil {
		t.Fatalf("Setup failed: %v", err)
	}
	defer l.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /bad", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	})
	mux.HandleFunc("GET /panic", func(_ http.ResponseWriter, _ *http.Request) {
		panic("boom with Bearer secret-token-999")
	})

	h := RequestLoggerMiddleware(l.Slog(), RecoverMiddleware(l.Slog(), mux))

	for _, tc := range []struct {
		path       string
		wantStatus int
	}{
		{"/ok?token=topsecret", http.StatusOK},
		{"/bad", http.StatusBadRequest},
		{"/panic", http.StatusInternalServerError},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != tc.wantStatus {
			t.Fatalf("%s status=%d want=%d", tc.path, rr.Code, tc.wantStatus)
		}
	}

	SafeGo(l.Slog(), "test-worker", func() {
		panic("worker crash AGE-SECRET-KEY-1XYZ")
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), "goroutine panic recovered") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	logs := buf.String()
	if strings.Contains(logs, "topsecret") || strings.Contains(logs, "secret-token-999") || strings.Contains(logs, "AGE-SECRET-KEY-1XYZ") {
		t.Fatalf("secret leaked in middleware/SafeGo logs: %s", logs)
	}
	if !strings.Contains(logs, "http handler panic recovered") || !strings.Contains(logs, "goroutine panic recovered") {
		t.Fatalf("expected panic recovery logs, got: %s", logs)
	}
}
