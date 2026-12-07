package telemetry

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pierward/internal/protocol"
)

func TestFormatPrometheusMetricsAndLabelEscaping(t *testing.T) {
	out := FormatPrometheusMetrics(
		[]PrometheusHostSnapshot{
			{
				AgentID:  "agent-1",
				Hostname: `host-"edge"\1`,
				Status:   "online",
				Metrics: protocol.HostMetricSample{
					CPUPercent:     23.5,
					Load1:          0.85,
					MemTotalBytes:  8192,
					MemUsedBytes:   4096,
					DiskTotalBytes: 100000,
					DiskUsedBytes:  50000,
				},
			},
			{
				AgentID:  "agent-2",
				Hostname: "down-node",
				Status:   "offline",
			},
		},
		[]PrometheusContainerSnapshot{
			{
				AgentID: "agent-1",
				Metrics: protocol.ContainerMetricSample{
					ContainerID:   "c1",
					ContainerName: "api",
					StackName:     "core",
					CPUPercent:    12.25,
					MemUsageBytes: 1024,
					MemLimitBytes: 4096,
					NetRxBytes:    500,
					NetTxBytes:    300,
					BlkReadBytes:  100,
					BlkWriteBytes: 200,
					PIDs:          7,
				},
			},
		},
	)

	checks := []string{
		`pierward_agent_up{agent_id="agent-1",hostname="host-\"edge\"\\1"} 1`,
		`pierward_agent_up{agent_id="agent-2",hostname="down-node"} 0`,
		`pierward_host_cpu_percent{agent_id="agent-1",hostname="host-\"edge\"\\1"} 23.5000`,
		`pierward_container_memory_usage_bytes{agent_id="agent-1",stack="core",container="api"} 1024`,
		`pierward_container_pids{agent_id="agent-1",stack="core",container="api"} 7`,
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Fatalf("missing Prometheus line %q in:\n%s", want, out)
		}
	}
}

func TestOTLPForwarder(t *testing.T) {
	disabled := NewOTLPForwarder("", "", nil)
	if disabled.EnabledLogs() || disabled.EnabledMetrics() {
		t.Fatal("empty URLs should report disabled")
	}
	if err := disabled.ForwardLogs(context.Background(), "a1", []protocol.LogBatchEntry{{Line: "x"}}); err != nil {
		t.Fatalf("disabled ForwardLogs should noop: %v", err)
	}
	if err := disabled.ForwardMetrics(context.Background(), "a1", protocol.MetricsBatchPayload{}); err != nil {
		t.Fatalf("disabled ForwardMetrics should noop: %v", err)
	}

	var gotLogs map[string]any
	var gotMetrics map[string]any
	failMode := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failMode {
			http.Error(w, "downstream err", http.StatusBadGateway)
			return
		}
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1/logs":
			_ = json.Unmarshal(body, &gotLogs)
		case "/v1/metrics":
			_ = json.Unmarshal(body, &gotMetrics)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	fwd := NewOTLPForwarder(srv.URL+"/v1/logs", srv.URL+"/v1/metrics", nil)
	if !fwd.EnabledLogs() || !fwd.EnabledMetrics() {
		t.Fatal("expected both logs and metrics OTLP enabled")
	}

	if err := fwd.ForwardLogs(context.Background(), "agent-otlp", []protocol.LogBatchEntry{
		{ContainerID: "c1", ContainerName: "web", StackName: "shop", Stream: "stdout", Timestamp: "2026-12-01T00:00:00Z", Line: "hello"},
	}); err != nil {
		t.Fatalf("ForwardLogs: %v", err)
	}
	if _, ok := gotLogs["resourceLogs"]; !ok {
		t.Fatalf("missing resourceLogs in OTLP payload: %+v", gotLogs)
	}

	if err := fwd.ForwardMetrics(context.Background(), "agent-otlp", protocol.MetricsBatchPayload{
		Host: protocol.HostMetricSample{Timestamp: "2026-12-01T00:00:00Z", CPUPercent: 10, MemUsedBytes: 2048},
		Containers: []protocol.ContainerMetricSample{
			{ContainerName: "web", StackName: "shop", Timestamp: "2026-12-01T00:00:00Z", CPUPercent: 5, MemUsageBytes: 512},
		},
	}); err != nil {
		t.Fatalf("ForwardMetrics: %v", err)
	}
	if _, ok := gotMetrics["resourceMetrics"]; !ok {
		t.Fatalf("missing resourceMetrics in OTLP payload: %+v", gotMetrics)
	}

	failMode = true
	if err := fwd.ForwardLogs(context.Background(), "agent-otlp", []protocol.LogBatchEntry{{Line: "boom"}}); err == nil {
		t.Fatal("expected HTTP 502 error from ForwardLogs")
	}
	if err := fwd.ForwardMetrics(context.Background(), "agent-otlp", protocol.MetricsBatchPayload{}); err == nil {
		t.Fatal("expected HTTP 502 error from ForwardMetrics")
	}
}
