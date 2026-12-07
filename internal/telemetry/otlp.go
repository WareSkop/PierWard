package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"pierward/internal/protocol"
)

// OTLPForwarder pushes incoming logs and metrics to optional OTLP/HTTP JSON endpoints.
type OTLPForwarder struct {
	LogsURL    string
	MetricsURL string
	client     *http.Client
	logger     *slog.Logger
}

// NewOTLPForwarder creates an OTLP/HTTP JSON forwarder with a 10-second HTTP timeout.
func NewOTLPForwarder(logsURL, metricsURL string, logger *slog.Logger) *OTLPForwarder {
	if logger == nil {
		logger = slog.Default()
	}
	return &OTLPForwarder{
		LogsURL:    strings.TrimSpace(logsURL),
		MetricsURL: strings.TrimSpace(metricsURL),
		client:     &http.Client{Timeout: 10 * time.Second},
		logger:     logger,
	}
}

// EnabledLogs reports whether an OTLP logs endpoint is configured.
func (f *OTLPForwarder) EnabledLogs() bool {
	return f != nil && f.LogsURL != ""
}

// EnabledMetrics reports whether an OTLP metrics endpoint is configured.
func (f *OTLPForwarder) EnabledMetrics() bool {
	return f != nil && f.MetricsURL != ""
}

type otlpKV struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

type otlpValue struct {
	StringValue string `json:"stringValue,omitempty"`
}

// ForwardLogs exports a batch of log records in OTLP/HTTP JSON format.
func (f *OTLPForwarder) ForwardLogs(ctx context.Context, agentID string, entries []protocol.LogBatchEntry) error {
	if !f.EnabledLogs() || len(entries) == 0 {
		return nil
	}

	records := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		ts := parseEntryTimestamp(entry.Timestamp)
		records = append(records, map[string]any{
			"timeUnixNano": strconv.FormatInt(ts.UnixNano(), 10),
			"severityText": strings.ToUpper(entry.Stream),
			"body":         map[string]any{"stringValue": entry.Line},
			"attributes": []otlpKV{
				{Key: "stack.name", Value: otlpValue{StringValue: entry.StackName}},
				{Key: "container.name", Value: otlpValue{StringValue: entry.ContainerName}},
				{Key: "container.id", Value: otlpValue{StringValue: entry.ContainerID}},
			},
		})
	}

	payload := map[string]any{
		"resourceLogs": []map[string]any{
			{
				"resource": map[string]any{
					"attributes": []otlpKV{
						{Key: "service.name", Value: otlpValue{StringValue: "pierward-agent"}},
						{Key: "host.id", Value: otlpValue{StringValue: agentID}},
					},
				},
				"scopeLogs": []map[string]any{
					{
						"scope":      map[string]any{"name": "pierward.telemetry"},
						"logRecords": records,
					},
				},
			},
		},
	}

	return f.postJSON(ctx, f.LogsURL, payload)
}

// ForwardMetrics exports host and container metric samples in OTLP/HTTP JSON format.
func (f *OTLPForwarder) ForwardMetrics(ctx context.Context, agentID string, batch protocol.MetricsBatchPayload) error {
	if !f.EnabledMetrics() {
		return nil
	}

	nowNano := strconv.FormatInt(parseEntryTimestamp(batch.Host.Timestamp).UnixNano(), 10)
	metrics := []map[string]any{
		gaugeMetric("pierward.host.cpu_percent", nowNano, batch.Host.CPUPercent, nil),
		gaugeMetric("pierward.host.memory_used_bytes", nowNano, float64(batch.Host.MemUsedBytes), nil),
		gaugeMetric("pierward.host.disk_used_bytes", nowNano, float64(batch.Host.DiskUsedBytes), nil),
	}
	for _, c := range batch.Containers {
		cNano := strconv.FormatInt(parseEntryTimestamp(c.Timestamp).UnixNano(), 10)
		attrs := []otlpKV{
			{Key: "stack.name", Value: otlpValue{StringValue: c.StackName}},
			{Key: "container.name", Value: otlpValue{StringValue: c.ContainerName}},
		}
		metrics = append(metrics,
			gaugeMetric("pierward.container.cpu_percent", cNano, c.CPUPercent, attrs),
			gaugeMetric("pierward.container.memory_usage_bytes", cNano, float64(c.MemUsageBytes), attrs),
		)
	}

	payload := map[string]any{
		"resourceMetrics": []map[string]any{
			{
				"resource": map[string]any{
					"attributes": []otlpKV{
						{Key: "service.name", Value: otlpValue{StringValue: "pierward-agent"}},
						{Key: "host.id", Value: otlpValue{StringValue: agentID}},
					},
				},
				"scopeMetrics": []map[string]any{
					{
						"scope":   map[string]any{"name": "pierward.telemetry"},
						"metrics": metrics,
					},
				},
			},
		},
	}

	return f.postJSON(ctx, f.MetricsURL, payload)
}

func gaugeMetric(name, tsNano string, val float64, attrs []otlpKV) map[string]any {
	dp := map[string]any{
		"timeUnixNano": tsNano,
		"asDouble":     val,
	}
	if len(attrs) > 0 {
		dp["attributes"] = attrs
	}
	return map[string]any{
		"name":  name,
		"gauge": map[string]any{"dataPoints": []map[string]any{dp}},
	}
}

func (f *OTLPForwarder) postJSON(ctx context.Context, url string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := f.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("otlp endpoint returned status %d", resp.StatusCode)
	}
	return nil
}
