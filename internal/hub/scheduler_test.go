package hub

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseCronAndMatches(t *testing.T) {
	sched, err := ParseCron("*/15 2-4,6 * 1,6,12 0,5")
	if err != nil {
		t.Fatalf("ParseCron failed: %v", err)
	}

	// Sunday (0), Dec (12), 03:30 -> matches
	if !sched.Matches(time.Date(2026, 12, 6, 3, 30, 0, 0, time.UTC)) {
		t.Fatal("expected Sunday Dec 6 03:30 to match")
	}
	// Friday (5), Jan (1), 06:00 -> matches
	if !sched.Matches(time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)) {
		t.Fatal("expected Friday Jan 2 06:00 to match")
	}
	// Wrong minute (03:31)
	if sched.Matches(time.Date(2026, 12, 6, 3, 31, 0, 0, time.UTC)) {
		t.Fatal("expected 03:31 NOT to match")
	}

	// Day-of-week 7 aliases Sunday 0
	sun7, err := ParseCron("0 12 * * 7")
	if err != nil || !sun7.Matches(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected dow=7 to match Sunday, err=%v", err)
	}

	invalidExprs := []string{
		"",
		"* * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * * 13 *",
		"* * * * 8",
		"5-2 * * * *",
		"*/0 * * * *",
		"abc * * * *",
		"1,,2 * * * *",
	}
	for _, expr := range invalidExprs {
		if _, err := ParseCron(expr); err == nil {
			t.Fatalf("expected ParseCron(%q) to fail", expr)
		}
	}
}

func TestBackupSchedulerTickAndInFlightDedupe(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	_ = store.UpsertAgent(ctx, AgentRecord{ID: "ag1", Name: "ag1", Status: "online"})
	st, err := store.UpsertStack(ctx, StackRecord{Name: "web", AgentID: "ag1", ComposeYAML: "services: {}"})
	if err != nil {
		t.Fatalf("UpsertStack: %v", err)
	}
	tgt, err := store.UpsertBackupTarget(ctx, BackupTargetRecord{Name: "t1", Type: "rest", URI: "rest:https://b/r", CredentialsAgeBlob: "enc"})
	if err != nil {
		t.Fatalf("UpsertBackupTarget: %v", err)
	}
	pol, err := store.UpsertBackupPolicy(ctx, BackupPolicyRecord{
		StackID:      st.ID,
		TargetID:     tgt.ID,
		ScheduleCron: "30 3 * * *",
		Enabled:      true,
	})
	if err != nil {
		t.Fatalf("UpsertBackupPolicy: %v", err)
	}

	var mu sync.Mutex
	var calls []string
	sched := NewBackupScheduler(store, nil, func(_ context.Context, p BackupPolicyRecord, trigger string) {
		mu.Lock()
		calls = append(calls, p.ID+":"+trigger)
		mu.Unlock()
	})

	// Non-matching minute
	sched.Tick(ctx, time.Date(2026, 12, 2, 3, 29, 0, 0, time.UTC))
	// Matching minute (twice in same minute -> runs only once)
	due := time.Date(2026, 12, 2, 3, 30, 15, 0, time.UTC)
	sched.Tick(ctx, due)
	sched.Tick(ctx, due.Add(20*time.Second))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0] != pol.ID+":scheduled" {
		t.Fatalf("expected exactly 1 scheduled trigger, got %+v", calls)
	}
}

func TestSendAlertChannelsAndRedaction(t *testing.T) {
	var (
		mu       sync.Mutex
		received []struct {
			path   string
			auth   string
			title  string
			body   string
		}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, struct {
			path  string
			auth  string
			title string
			body  string
		}{
			path:  r.URL.Path,
			auth:  r.Header.Get("Authorization"),
			title: r.Header.Get("Title"),
			body:  string(b),
		})
		mu.Unlock()
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("bad webhook"))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx := context.Background()
	ev := AlertEvent{
		Title:    "Backup Failed",
		Severity: "critical",
		Message:  "error with AGE-SECRET-KEY-1ABC123",
	}

	if err := SendAlert(ctx, NotificationChannelRecord{Type: "webhook", Endpoint: srv.URL + "/hook"}, "tok1", ev); err != nil {
		t.Fatalf("webhook alert failed: %v", err)
	}
	if err := SendAlert(ctx, NotificationChannelRecord{Type: "ntfy", Endpoint: srv.URL + "/ntfy"}, "", ev); err != nil {
		t.Fatalf("ntfy alert failed: %v", err)
	}
	if err := SendAlert(ctx, NotificationChannelRecord{Type: "discord", Endpoint: srv.URL + "/discord"}, "", ev); err != nil {
		t.Fatalf("discord alert failed: %v", err)
	}
	if err := SendAlert(ctx, NotificationChannelRecord{Type: "webhook", Endpoint: srv.URL + "/fail"}, "", ev); err == nil {
		t.Fatal("expected error for HTTP 400 alert endpoint")
	}
	if err := SendAlert(ctx, NotificationChannelRecord{Type: "email", Endpoint: srv.URL}, "", ev); err == nil {
		t.Fatal("expected error for unsupported channel type")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 4 {
		t.Fatalf("expected 4 requests, got %d", len(received))
	}
	for _, r := range received {
		if strings.Contains(r.body, "AGE-SECRET-KEY-1ABC123") {
			t.Fatalf("secret leaked in alert payload: %s", r.body)
		}
	}
	if received[0].auth != "Bearer tok1" || received[1].title != "Backup Failed" || !strings.Contains(received[2].body, "**[CRITICAL] Backup Failed**") {
		t.Fatalf("unexpected channel formatting: %+v", received)
	}
}

func TestUpdateSchedulerTick(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	_ = store.UpsertAgent(ctx, AgentRecord{ID: "ag1", Name: "ag1", Status: "online"})
	st, _ := store.UpsertStack(ctx, StackRecord{Name: "web", AgentID: "ag1", ComposeYAML: "services: {}"})
	_, err = store.UpsertUpdatePolicy(ctx, UpdatePolicyRecord{
		StackID:      st.ID,
		Mode:         "notify",
		ScheduleCron: "15 4 * * *",
	})
	if err != nil {
		t.Fatalf("UpsertUpdatePolicy: %v", err)
	}

	var mu sync.Mutex
	var checked []string
	sched := NewUpdateScheduler(store, nil, func(_ context.Context, pol UpdatePolicyRecord) {
		mu.Lock()
		checked = append(checked, pol.StackID)
		mu.Unlock()
	})

	sched.Tick(ctx, time.Date(2026, 12, 2, 4, 14, 0, 0, time.UTC))
	sched.Tick(ctx, time.Date(2026, 12, 2, 4, 15, 0, 0, time.UTC))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(checked)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(checked) != 1 || checked[0] != st.ID {
		t.Fatalf("expected 1 update check for %s, got %+v", st.ID, checked)
	}
}
