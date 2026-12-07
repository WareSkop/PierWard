package hub

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/telemetry"
)

func (s *Server) handleIncomingLogsBatch(ctx context.Context, agentID string, payload protocol.LogsBatchPayload) {
	if len(payload.Entries) == 0 {
		return
	}
	if s.logStore != nil {
		if _, err := s.logStore.WriteBatch(agentID, payload.Entries); err != nil {
			s.logger.Warn("persist logs.batch failed", "agent_id", agentID, "error", err)
		}
	}
	if s.otlp != nil && s.otlp.EnabledLogs() {
		entries := append([]protocol.LogBatchEntry(nil), payload.Entries...)
		logging.SafeGo(s.logger, "otlp-forward-logs", func() {
			fCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := s.otlp.ForwardLogs(fCtx, agentID, entries); err != nil {
				s.logger.Debug("otlp log forwarding failed", "agent_id", agentID, "error", err)
			}
		})
	}
	_ = ctx
}

func (s *Server) handleIncomingMetricsBatch(ctx context.Context, agentID string, payload protocol.MetricsBatchPayload) {
	if err := s.store.InsertMetricsBatch(ctx, agentID, payload); err != nil {
		s.logger.Warn("persist metrics.batch failed", "agent_id", agentID, "error", err)
	}
	if s.otlp != nil && s.otlp.EnabledMetrics() {
		cp := payload
		cp.Containers = append([]protocol.ContainerMetricSample(nil), payload.Containers...)
		logging.SafeGo(s.logger, "otlp-forward-metrics", func() {
			fCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := s.otlp.ForwardMetrics(fCtx, agentID, cp); err != nil {
				s.logger.Debug("otlp metrics forwarding failed", "agent_id", agentID, "error", err)
			}
		})
	}
}

func parseTimeOrRangeParam(raw string, fallback time.Time) time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	if t, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return t.UTC()
	}
	if strings.HasSuffix(trimmed, "d") {
		if days, err := strconv.Atoi(strings.TrimSuffix(trimmed, "d")); err == nil && days > 0 {
			return time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
		}
	}
	if d, err := time.ParseDuration(trimmed); err == nil {
		return time.Now().UTC().Add(-d)
	}
	return fallback
}

func buildLogQueryFilter(r *http.Request) telemetry.LogQueryFilter {
	q := r.URL.Query()
	limit := 500
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	var from, to time.Time
	if rawFrom := strings.TrimSpace(q.Get("from")); rawFrom != "" {
		from = parseTimeOrRangeParam(rawFrom, time.Time{})
	}
	if rawTo := strings.TrimSpace(q.Get("to")); rawTo != "" {
		to = parseTimeOrRangeParam(rawTo, time.Time{})
	}
	return telemetry.LogQueryFilter{
		AgentID:       strings.TrimSpace(q.Get("agent_id")),
		StackName:     strings.TrimSpace(q.Get("stack")),
		ContainerName: strings.TrimSpace(q.Get("container")),
		Stream:        strings.TrimSpace(q.Get("stream")),
		Search:        strings.TrimSpace(q.Get("search")),
		From:          from,
		To:            to,
		Limit:         limit,
	}
}

func (s *Server) handleLogsQuery(w http.ResponseWriter, r *http.Request) {
	if s.logStore == nil {
		writeError(w, http.StatusServiceUnavailable, "LOGSTORE_UNAVAILABLE", "compressed log store is not initialized", nil)
		return
	}
	filter := buildLogQueryFilter(r)
	records, err := s.logStore.Query(filter)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_LOG_QUERY", err.Error(), nil)
		return
	}
	if records == nil {
		records = []telemetry.LogRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": records,
		"count":   len(records),
	})
}

func (s *Server) handleLogsDownload(w http.ResponseWriter, r *http.Request) {
	if s.logStore == nil {
		writeError(w, http.StatusServiceUnavailable, "LOGSTORE_UNAVAILABLE", "compressed log store is not initialized", nil)
		return
	}
	filter := buildLogQueryFilter(r)
	if strings.TrimSpace(r.URL.Query().Get("limit")) == "" {
		filter.Limit = 5000
	}
	if _, err := s.logStore.Query(filter); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_LOG_QUERY", err.Error(), nil)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="pierward-logs.txt"`)
	w.WriteHeader(http.StatusOK)
	_, _ = s.logStore.Download(w, filter)
}

func (s *Server) handleGetLogRetention(w http.ResponseWriter, r *http.Request) {
	policies, err := s.store.ListLogRetentionPolicies(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"policies":             policies,
		"default_max_age_days": telemetry.DefaultLogMaxAgeDays,
		"default_max_size_mb":  telemetry.DefaultLogMaxSizeMB,
	})
}

func (s *Server) handlePutLogRetention(w http.ResponseWriter, r *http.Request) {
	var body telemetry.RetentionPolicy
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	saved, err := s.store.UpsertLogRetentionPolicy(r.Context(), body)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policy": saved})
}

func (s *Server) handleRunLogRetention(w http.ResponseWriter, r *http.Request) {
	if s.logStore == nil {
		writeError(w, http.StatusServiceUnavailable, "LOGSTORE_UNAVAILABLE", "compressed log store is not initialized", nil)
		return
	}
	policies, err := s.store.ListLogRetentionPolicies(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	stats, err := s.logStore.EnforceRetention(policies, telemetry.DefaultLogMaxAgeDays, telemetry.DefaultLogMaxSizeMB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "RETENTION_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stats": stats})
}

func (s *Server) handleGetHostMetrics(w http.ResponseWriter, r *http.Request) {
	agentID := strings.TrimSpace(r.PathValue("agentId"))
	q := r.URL.Query()
	res := strings.TrimSpace(q.Get("resolution"))
	if res != "rollup" {
		res = "raw"
	}
	defaultLookback := -1 * time.Hour
	if res == "rollup" {
		defaultLookback = -24 * time.Hour
	}
	now := time.Now().UTC()
	from := parseTimeOrRangeParam(q.Get("from"), now.Add(defaultLookback))
	to := parseTimeOrRangeParam(q.Get("to"), now.Add(1*time.Minute))

	points, err := s.store.ListHostMetrics(r.Context(), agentID, from, to, res)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_METRICS_QUERY", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agent_id":   agentID,
		"resolution": res,
		"points":     points,
	})
}

func (s *Server) handleGetContainerMetrics(w http.ResponseWriter, r *http.Request) {
	agentID := strings.TrimSpace(r.PathValue("agentId"))
	cid := strings.TrimSpace(r.PathValue("cid"))
	q := r.URL.Query()
	res := strings.TrimSpace(q.Get("resolution"))
	if res != "rollup" {
		res = "raw"
	}
	defaultLookback := -1 * time.Hour
	if res == "rollup" {
		defaultLookback = -24 * time.Hour
	}
	now := time.Now().UTC()
	from := parseTimeOrRangeParam(q.Get("from"), now.Add(defaultLookback))
	to := parseTimeOrRangeParam(q.Get("to"), now.Add(1*time.Minute))

	points, err := s.store.ListContainerMetrics(r.Context(), agentID, cid, from, to, res)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_METRICS_QUERY", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agent_id":     agentID,
		"container_id": cid,
		"resolution":   res,
		"points":       points,
	})
}

func (s *Server) handlePrometheusMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.PrometheusEnabled {
		http.NotFound(w, r)
		return
	}
	if tok := strings.TrimSpace(s.cfg.PrometheusToken); tok != "" {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if len(auth) == 0 || subtle.ConstantTimeCompare([]byte(auth), []byte(tok)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="pierward-metrics"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}

	hosts, containers, err := s.store.LatestTelemetrySnapshots(r.Context())
	if err != nil {
		http.Error(w, fmt.Sprintf("collect metrics error: %v", err), http.StatusInternalServerError)
		return
	}
	body := telemetry.FormatPrometheusMetrics(hosts, containers)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

// RunTelemetryMaintenanceOnce executes one pass of 5-minute metric rollup, raw/rollup pruning, and log retention.
func (s *Server) RunTelemetryMaintenanceOnce(ctx context.Context, now time.Time) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if n, err := s.store.RollupMetrics(ctx, now); err != nil {
		s.logger.Warn("metrics rollup pass failed", "error", err)
	} else if n > 0 {
		s.logger.Debug("metrics rollup completed", "buckets", n)
	}

	rawCutoff := now.Add(-24 * time.Hour)
	rollupCutoff := now.Add(-30 * 24 * time.Hour)
	if rawDel, rollDel, err := s.store.PruneOldMetrics(ctx, rawCutoff, rollupCutoff); err != nil {
		s.logger.Warn("metrics prune failed", "error", err)
	} else if rawDel > 0 || rollDel > 0 {
		s.logger.Debug("metrics prune completed", "raw_deleted", rawDel, "rollup_deleted", rollDel)
	}

	if s.logStore != nil {
		policies, err := s.store.ListLogRetentionPolicies(ctx)
		if err != nil {
			s.logger.Warn("load log retention policies failed", "error", err)
			return
		}
		if stats, err := s.logStore.EnforceRetention(policies, telemetry.DefaultLogMaxAgeDays, telemetry.DefaultLogMaxSizeMB); err != nil {
			s.logger.Warn("log retention enforcement failed", "error", err)
		} else if stats.DeletedFiles > 0 {
			s.logger.Info("log retention reclaimed disk space", "deleted_files", stats.DeletedFiles, "freed_bytes", stats.FreedBytes)
		}
	}
}

// StartTelemetryMaintenance launches periodic 5-minute metric rollups + hourly pruning/log retention.
func (s *Server) StartTelemetryMaintenance(ctx context.Context) {
	logging.SafeGo(s.logger, "telemetry-maintenance", func() {
		rollupTicker := time.NewTicker(5 * time.Minute)
		defer rollupTicker.Stop()
		pruneTicker := time.NewTicker(1 * time.Hour)
		defer pruneTicker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case now := <-rollupTicker.C:
				if _, err := s.store.RollupMetrics(ctx, now.UTC()); err != nil {
					s.logger.Warn("periodic metrics rollup failed", "error", err)
				}
			case now := <-pruneTicker.C:
				s.RunTelemetryMaintenanceOnce(ctx, now.UTC())
			}
		}
	})
}
