# Interface: Centralized Logs, Metrics & Observability

This document defines collection, transport, centralized storage, automatic retention, and optional external export for **container logs** and **host/container metrics** (`internal/telemetry`).

---

## 1. Log Pipeline (Agent → Hub)

### 1.1 Agent Collection & Batching
- The agent subscribes to logs for running containers via `RuntimeAdapter.StreamLogs` (`Follow: true`, `Timestamps: true`).
- Each log line is normalized:
  - `ts`: UTC timestamp (`RFC3339Nano`)
  - `stream`: `"stdout"` or `"stderr"`
  - `line`: log text (bounded line length, e.g., 64 KB)
  - `agent_id`, `stack_name`, `container_id`, `container_name`
- **Batching & Compression:** The agent batches lines up to **5 seconds** or **256 KB** uncompressed, compresses with `zstd`, and sends them as `logs.batch` over WSS.
- **Offline Buffer:** On Hub disconnects, batches queue inside the configurable ring buffer (default 32 MB shared with metrics).

### 1.2 Centralized Storage in Hub
Logs are persisted as daily `zstd`-compressed files:

```text
data/logs/
└── <agent_id>/
    └── <stack_name>/          # "_standalone" for containers without a Compose stack
        └── <container_name>/
            ├── 2026-12-01.log.zst
            └── 2026-12-02.log.zst
```

- **Live Tail:** When a user opens live logs in the web UI, the Hub opens a `logs.subscribe` stream (`logs.stream`) to the agent for real-time output.
- **Historical Query & Download:** `/api/v1/logs/query` and `/api/v1/logs/download` stream-decompress daily files (`zstd.NewReader`), filtering by time range, `stream` (`stdout`/`stderr`), and search query/regex.

### 1.3 Automatic Log Retention
Configurable **globally (`*`)** and **per agent** in SQLite (`log_retention_policies`):

```yaml
logging:
  retention:
    max_age_days: 30      # Delete log files older than 30 days
    max_size_mb: 1024     # Maximum total log size per scope
```

The periodic cleanup job in the Hub checks hourly:
1. Deletes daily files older than `today - max_age_days`.
2. If total log bytes exceed `max_size_mb`, deletes the oldest daily log files until usage is back under the limit.

---

## 2. Metric Pipeline (Agent → Hub)

### 2.1 Collected Metrics (Default Interval: `15s`)
- **Container Metrics** (via `RuntimeAdapter.ContainerStats`):
  - `cpu_percent` (normalized to available host cores)
  - `mem_usage_bytes`, `mem_limit_bytes`
  - `net_rx_bytes`, `net_tx_bytes`
  - `blk_read_bytes`, `blk_write_bytes`
  - `pids`
- **Host Metrics** (pure-Go collector reading `/host/proc` or `/proc` and `syscall.Statfs` without CGO):
  - `cpu_percent`, `load1`, `load5`, `load15`
  - `mem_used_bytes`, `mem_total_bytes`
  - `disk_used_bytes`, `disk_total_bytes`

### 2.2 Storage & Downsampling in SQLite
To keep SQLite small and fast:
1. **`metric_samples_raw`:** Stores 15-second samples (`agent_id`, `scope`, `target_id`, CPU, Load, RAM, Disk, Net, Block I/O, PIDs). **Retention: 24 hours**.
2. **Automatic Rollup (every 5 minutes):** Aggregates completed 5-minute buckets per target into **`metric_samples_rollup`** (`cpu_avg`, `cpu_max`, `mem_used_avg`, `mem_used_max`, `net_rx_rate_bps`, `net_tx_rate_bps`). **Retention: 30 days**.
3. **Automatic Cleanup:** Periodically prunes expired rows from `metric_samples_raw` (> 24 h) and `metric_samples_rollup` (> 30 days).

---

## 3. Optional Interoperability (Grafana Alloy / Prometheus / Loki)

PierWard requires **no** additional monitoring agent on container hosts—the PierWard agent covers both logs and metrics over its existing WSS connection (including through a Proxy-Agent).

For existing Prometheus/Grafana/Loki stacks, the Hub exposes two optional integrations:

1. **Prometheus `/metrics` Endpoint (Pull):**
   - Enabled via `--prometheus` (`PIERWARD_PROMETHEUS=true`) with optional Bearer token `--prometheus-token` (`PIERWARD_PROMETHEUS_TOKEN`).
   - Exports `pierward_agent_up`, `pierward_host_cpu_percent`, `pierward_host_load1`, `pierward_host_memory_*`, `pierward_host_disk_*`, `pierward_container_cpu_percent`, `pierward_container_memory_*`, `pierward_container_network_*`, `pierward_container_block_*`, and `pierward_container_pids`.
2. **OTLP Forwarder (Push from Hub):**
   - Configured via `--otlp-logs-url` (`PIERWARD_OTLP_LOGS_URL`) and `--otlp-metrics-url` (`PIERWARD_OTLP_METRICS_URL`) in OTLP/HTTP JSON format (`resourceLogs` / `resourceMetrics`).
   - Forwards incoming log and metric batches centrally from the Hub without installing another agent on managed servers.
