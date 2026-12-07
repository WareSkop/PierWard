package agent

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

func TestAgentTelemetryOfflineBufferingAndDrain(t *testing.T) {
	procDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(procDir, "stat"), []byte("cpu  100 0 0 900 0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procDir, "loadavg"), []byte("0.33 0.22 0.11 1/100 1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procDir, "meminfo"), []byte("MemTotal: 8192 kB\nMemAvailable: 2048 kB\n"), 0o644)

	mock := runtime.NewMockAdapter()
	_, err := mock.DeployStack(context.Background(), runtime.DeployStackRequest{
		StackName:   "web",
		ComposeYAML: "services:\n  app:\n    image: nginx:alpine\n",
	})
	if err != nil {
		t.Fatalf("DeployStack: %v", err)
	}

	ag := New(Config{
		AgentID:   "agent-tel-1",
		AgentName: "tel-node",
		Token:     "tok",
		Adapter:   mock,
		ProcRoot:  procDir,
	})

	// While offline, batches buffer in RingBuffer without error.
	if err := ag.SendLogsBatch(context.Background(), []protocol.LogBatchEntry{
		{ContainerID: "c1", ContainerName: "app", StackName: "web", Stream: "stdout", Timestamp: time.Now().UTC().Format(time.RFC3339Nano), Line: "buffered offline line"},
	}); err != nil {
		t.Fatalf("offline SendLogsBatch: %v", err)
	}
	if ag.RingBuffer.Len() != 1 {
		t.Fatalf("expected 1 buffered envelope, got %d", ag.RingBuffer.Len())
	}

	// Connect via PipeTransport
	aTr, hTr := protocol.NewPipePair(64)
	defer aTr.Close()
	defer hTr.Close()

	var mu sync.Mutex
	gotLogs := 0
	gotMetrics := 0
	var gotHostLoad1 float64
	var gotContainers int

	hDisp := protocol.NewDispatcher("hub", hTr)
	hDisp.Handle(protocol.TypeAgentHello, func(context.Context, protocol.Envelope) (any, error) {
		return protocol.AgentWelcomePayload{
			AgentID:             "agent-tel-1",
			HeartbeatIntervalMs: 60000,
		}, nil
	})
	hDisp.Handle(protocol.TypeLogsBatch, func(_ context.Context, env protocol.Envelope) (any, error) {
		var p protocol.LogsBatchPayload
		if err := protocol.DecodePayload(env, &p); err == nil {
			mu.Lock()
			gotLogs += len(p.Entries)
			mu.Unlock()
		}
		return nil, nil
	})
	hDisp.Handle(protocol.TypeMetricsBatch, func(_ context.Context, env protocol.Envelope) (any, error) {
		var p protocol.MetricsBatchPayload
		if err := protocol.DecodePayload(env, &p); err == nil {
			mu.Lock()
			gotMetrics++
			gotHostLoad1 = p.Host.Load1
			gotContainers = len(p.Containers)
			mu.Unlock()
		}
		return nil, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() { _ = hDisp.Run(ctx) }()
	go func() { _ = ag.RunWithTransport(ctx, aTr) }()

	// Wait for offline drain of logs batch
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := gotLogs
		mu.Unlock()
		if n > 0 && ag.RingBuffer.Len() == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if gotLogs != 1 || ag.RingBuffer.Len() != 0 {
		mu.Unlock()
		t.Fatalf("expected offline log batch drained: gotLogs=%d bufLen=%d", gotLogs, ag.RingBuffer.Len())
	}
	mu.Unlock()

	if err := ag.CollectAndSendMetrics(ctx); err != nil {
		t.Fatalf("CollectAndSendMetrics: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		m := gotMetrics
		mu.Unlock()
		if m > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotMetrics == 0 || gotHostLoad1 != 0.33 || gotContainers == 0 {
		t.Fatalf("unexpected collected metrics: count=%d load1=%.2f containers=%d", gotMetrics, gotHostLoad1, gotContainers)
	}
}

func TestAgentBackgroundLogCollector(t *testing.T) {
	mock := runtime.NewMockAdapter()
	_, err := mock.DeployStack(context.Background(), runtime.DeployStackRequest{
		StackName:   "web",
		ComposeYAML: "services:\n  app:\n    image: nginx:alpine\n",
	})
	if err != nil {
		t.Fatalf("DeployStack: %v", err)
	}

	ag := New(Config{
		AgentID:             "agent-log-1",
		AgentName:           "log-node",
		Token:               "tok",
		Adapter:             mock,
		TelemetryInterval:   5 * time.Second,
		LogDiscoverInterval: 50 * time.Millisecond,
		LogFlushInterval:    50 * time.Millisecond,
	})

	aTr, hTr := protocol.NewPipePair(64)
	defer aTr.Close()
	defer hTr.Close()

	var mu sync.Mutex
	var collected []protocol.LogBatchEntry

	hDisp := protocol.NewDispatcher("hub", hTr)
	hDisp.Handle(protocol.TypeAgentHello, func(context.Context, protocol.Envelope) (any, error) {
		return protocol.AgentWelcomePayload{
			AgentID:             "agent-log-1",
			HeartbeatIntervalMs: 60000,
		}, nil
	})
	hDisp.Handle(protocol.TypeLogsBatch, func(_ context.Context, env protocol.Envelope) (any, error) {
		var p protocol.LogsBatchPayload
		if err := protocol.DecodePayload(env, &p); err == nil {
			mu.Lock()
			collected = append(collected, p.Entries...)
			mu.Unlock()
		}
		return nil, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() { _ = hDisp.Run(ctx) }()
	go func() { _ = ag.RunWithTransport(ctx, aTr) }()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(collected)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(collected) == 0 {
		t.Fatalf("expected background log collector to ship at least one log entry")
	}
	if collected[0].StackName != "web" || collected[0].ContainerName == "" || collected[0].Line == "" {
		t.Fatalf("unexpected log entry: %+v", collected[0])
	}
}
