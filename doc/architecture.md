# PierWard — Architecture & Data Model

This document describes the system architecture, components, SQLite data model, security architecture, and cross-cutting concerns such as migration and failover in **PierWard**.

---

## 1. System Topology

PierWard follows a clean separation between **Control Plane (Hub)** and **Data Plane (Agent)**. Optionally, the Hub can run in **Standalone Mode** with a locally embedded agent on the same host.

```mermaid
flowchart LR
    Browser["Browser / Admin"] -->|"HTTPS + WSS"| Hub["Hub (Go + Svelte UI)"]
    Hub -->|"SQLite (WAL)"| DB[("pierward.db")]
    Hub -->|"zstd Logfiles"| Logs[("data/logs/")]
    Hub -->|"Git + age Secrets"| GitRepo[("Git Repository")]
    Hub -.->|"Optional: /metrics / OTLP"| ExtObs["Grafana / Alloy / Prometheus"]

    AgentA["Agent A (Docker)"] -->|"Outbound WSS"| Hub
    AgentB["Agent B (Podman rootless)"] -->|"Outbound WSS"| Hub

    subgraph IsolatedNet["Isolated Network"]
        AgentC["Agent C (Docker)"]
        AgentD["Agent D (Podman)"]
    end

    AgentC -->|"Outbound WSS + /v2/ Pull"| Proxy["Proxy-Agent (Relay)"]
    AgentD -->|"Outbound WSS + /v2/ Pull"| Proxy
    Proxy -->|"Multiplexed WSS"| Hub

    AgentA -->|"restic (SFTP / REST / Mount)"| BackupStore[("Network Storage / Restic Repo")]
    AgentB -->|"restic (SFTP / REST / Mount)"| BackupStore
    AgentC -->|"restic"| BackupStore
```

### Topology Design Decisions
1. **Agent-Initiated Connections:** Every agent opens an outbound `wss://` connection to the Hub. No inbound ports need to be opened on container hosts.
2. **Proxy-Capable from Day 1:** Because all messages flow through a routable `Envelope` protocol ([Hub-Agent Protocol](interfaces/hub-agent-protocol.md)), a **Proxy-Agent** sits transparently between isolated agents and the Hub.
3. **Direct Backup Path:** Restic data streams go directly from the agent to the backup target (SFTP, Restic REST server, or verified network mount), avoiding a Hub bottleneck.

---

## 2. Components & Responsibilities

### 2.1 Hub (`cmd/hub`, `internal/hub`, `internal/gitstore`, `web/`)
The Hub is the central control and observation plane:
- **HTTP/WSS Server & Embedded UI:** Serves the compiled Svelte 5 web UI (`go:embed`) and provides the REST/WebSocket API under `/api/v1` plus the read-only OCI pull-through registry under `/v2/` ([Web API](interfaces/web-api.md)).
- **Agent Registry & Router:** Tracks connected agents and proxy agents, maintains routing tables, and correlates asynchronous RPCs via `correlation_id`.
- **State & SQLite (`modernc.org/sqlite`):** Stores agents, stacks, policies, registries, job histories, audit events, and downsampled metrics in WAL mode without CGO dependencies.
- **Scheduler:** Orchestrates scheduled backups, `restic check`/`prune`, registry digest checks (and optional `hub_push` deliveries), and log/metric retention.
- **Git & Secret Engine (`internal/gitstore`):** Automatically syncs stack and policy configurations with a Git repository and encrypts/decrypts secrets using native `filippo.io/age` ([Git & Secrets](interfaces/git-and-secrets.md)).
- **Network Management, IPAM & Override Generator:** Manages logical `bridge`, `macvlan`, and `ipvlan` networks with collision-free IP allocation and deterministically generates `compose.pierward.yaml` ([Networking & IPAM](interfaces/networking.md)).
- **Log & Metric Store (`internal/telemetry`):** Receives compressed log and metric batches from agents, writes daily `.log.zst` files, performs rollups, and enforces retention ([Logs & Metrics](interfaces/logs-and-metrics.md)).
- **Alerting:** Dispatches notifications (Webhook, Ntfy, Discord, SMTP) on failed backups, healthcheck rollbacks, or disconnected agents.

### 2.2 Agent (`cmd/agent`, `internal/runtime`, `internal/backup`, `internal/updater`, `internal/telemetry`)
The Agent is a lightweight Go binary (~15–30 MB RAM) running on each container host:
- **WSS Client & Offline Buffer:** Maintains the persistent connection to the Hub (reconnect with exponential backoff + jitter) and buffers logs/metrics in a bounded in-memory ring buffer.
- **Runtime Adapter (`internal/runtime`):** Wraps Docker and Podman sockets (Rootful & Rootless) as well as `docker compose` / `podman compose`, including streaming `POST /images/load` imports ([Runtime Adapter](interfaces/runtime-adapter.md)).
- **Backup & DB Hook Runner (`internal/backup`):** Executes mountpoint checks, consistent DB dumps (or ordered cold stops), and `restic` operations ([Backups & Databases](interfaces/backup-and-db.md)).
- **Registry Checker (`internal/updater`):** Checks OCI manifest digests against local `RepoDigests`/`ImageID`, pulls updates (or deploys Hub-pushed images with `skip_pull`), verifies healthchecks, and rolls back on failure ([Image Updates](interfaces/updates.md)).
- **Telemetry Collector (`internal/telemetry`):** Streams container logs and batched, zstd-compressed container/host metrics to the Hub.

### 2.3 Proxy-Agent (`cmd/proxy`)
- Accepts outbound `wss://` connections from agents in isolated subnets (e.g., VLANs/DMZs without direct Hub access).
- Multiplexes envelopes based on `target_id` / `source_id` over its own outbound WSS connection to the Hub.
- Persists its upstream Hub URL and token in `<data-dir>/proxy-state.json` (`0600`) and supports live Hub reconfiguration with automatic 2-minute rollback if the new Hub is unreachable.
- Tunnels read-only `/v2/` OCI registry requests from isolated Docker hosts over the same WSS connection (`proxy.http.*`) so neither Proxy nor Agent needs direct internet access or a local Docker daemon on the proxy host.
- Does not inspect plaintext payloads or store long-lived agent secrets—agents authenticate end-to-end with the Hub.

### 2.4 Standalone Mode
- When the Hub starts with `--standalone` (or `PIERWARD_STANDALONE=true`), a local agent runs inside the same process over an in-memory pipe transport (`protocol.NewPipePair`). All APIs and workflows remain identical, allowing external agents to be added at any time.

---

## 3. Package Structure

```text
internal/
├── protocol/   # Envelope, Codec (JSON/zstd), Message types, Transport (WS / Pipe)
├── proxy/      # Proxy-Agent relay routing, hop-limit, /v2/ HTTP-over-WSS tunnel
├── runtime/    # RuntimeAdapter, Docker/Podman Socket Client, Compose Runner, Port scan
├── backup/     # Restic CLI wrapper, Mountpoint validator, DB dump presets, Lock handling
├── gitstore/   # Git CLI sync, age encrypt/decrypt, Pre-commit secret guard
├── updater/    # OCI Distribution v2 client, PullImageTar, SemVer/Tag filter, Rollback
├── telemetry/  # Log/Stats collector, Offline ring buffer, zstd LogStore, Rollup, OTLP/Prom
└── hub/        # SQLite migrations & stores, Scheduler, Migration/Failover, REST/WS & /v2/ API
```

---

## 4. Core Data Model (SQLite, WAL Mode)

All persistent metadata in the Hub resides in SQLite (`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;`).

| Table | Purpose & Key Columns |
| :--- | :--- |
| `users` | Web UI users (`id`, `username`, `password_hash` Argon2id, `role`, `created_at`) |
| `agents` | Registered hosts & proxies (`id`, `name`, `description`, `hostname`, `ip_address`, `status`, `os`, `arch`, `runtime_type`, `rootless`, `proxy_agent_id`, `token_hash`, `last_seen_at`, `capabilities_json`) |
| `stacks` | Host-independent stack definitions (`id`, `name`, `compose_yaml`, `env_age_blob`, `stack_meta_yaml`, `git_commit_sha`, `updated_at`) |
| `stack_deployments` | Current stack-to-agent assignment (`id`, `stack_id`, `agent_id`, `deploy_path`, `state`, `last_deployed_at`, `portability_warnings_json`) |
| `networks` | Logical networks (`id`, `name`, `driver`, `subnet`, `gateway`, `ip_range`, `vlan_id`, `internal`, `agent_bindings_json`) |
| `ip_allocations` | Central IPAM allocations (`id`, `network_id`, `stack_id`, `service_name`, `ipv4_address`, `mac_address`, `UNIQUE(network_id, ipv4_address)`) |
| `backup_targets` | Restic targets (`id`, `name`, `type` [`sftp`\|`rest`\|`local`\|`smb`\|`nfs`], `uri`, `marker_file`, `credentials_age_blob`, `created_at`) |
| `backup_policies` | Per-stack backup rules (`id`, `stack_id`, `target_id`, `schedule_cron`, `strategy_overrides_json`, `hooks_json`, `excludes_json`, `keep_daily`, `keep_weekly`, `keep_monthly`, `enabled`) |
| `script_templates` | Reusable backup/restore script templates (`id`, `name`, `description`, `category`, `target` [`host`\|`container`], `shell`, `script`, `params_json`, `timeout_sec`, `is_builtin`, `created_at`, `updated_at`) |
| `backup_runs` | Execution history (`id`, `policy_id`, `stack_id`, `agent_id`, `trigger` [`scheduled`\|`manual`\|`pre_update`\|`migration`], `status`, `snapshot_id`, `bytes_added`, `duration_ms`, `error_message`, `started_at`, `finished_at`) |
| `update_policies` | Per-stack update rules (`id`, `stack_id`, `mode` [`off`\|`notify`\|`auto`], `image_delivery` [`agent_pull`\|`hub_push`], `schedule_cron`, `tag_strategy`, `pre_update_backup`, `healthcheck_timeout_sec`, `auto_rollback`, `exclude_services_json`) |
| `registries` | Central OCI registry credentials in Hub (`id`, `name`, `registry_host`, `username`, `secret_age_blob`, `plain_http`, `insecure_skip_tls`, `created_at`, `updated_at`) |
| `update_events` | Detected/applied updates (`id`, `stack_id`, `service_name`, `image_ref`, `old_digest`, `new_digest`, `status` [`available`\|`updated`\|`rolled_back`\|`failed`], `created_at`) |
| `metric_samples_raw` | Raw metrics (default 24 h retention): `ts`, `agent_id`, `container_id` (empty = host), `cpu_pct`, `mem_bytes`, `net_rx`, `net_tx`, `blk_read`, `blk_write`, `disk_used` |
| `metric_samples_rollup` | 5-minute rollups (`ts_bucket`, `agent_id`, `container_id`, `cpu_avg`, `cpu_max`, `mem_avg`, `mem_max`, `net_rx_rate`, `net_tx_rate`, `disk_used`) |
| `log_retention_policies` | Log retention rules (`agent_id`, `max_age_days`, `max_size_mb`, `updated_at`) |
| `audit_events` | Audit trail for security-relevant actions (`id`, `actor`, `action`, `resource`, `details_json`, `created_at`) |

---

## 5. Security Architecture

- **Transport Security:** TLS 1.3 / HTTPS and WSS. Agents authenticate during enrollment via one-time, time-limited enrollment tokens and receive a persistent agent token afterward (optionally with mTLS client certificates).
- **Web UI Authentication:** Passwords hashed with Argon2id; sessions stored in signed `HttpOnly; SameSite=Strict` cookies (or short-lived Bearer tokens for API/CLI calls).
- **Secret Lifecycle:**
  1. User enters `.env`, backup, or OCI registry credentials in the web UI.
  2. Hub immediately encrypts secrets with the `age` public key (`age1...`) before storing them in Git and SQLite.
  3. At runtime (deploy, backup, or registry pull/push), the Hub decrypts secrets in memory and transmits runtime-required values exclusively over the encrypted WSS channel.
  4. On the agent, decrypted `.env` files exist only in the stack directory with `0600` permissions and are never written back to Git.
- **Least Privilege:** Full support for **Rootless Podman** without root privileges on the host; the agent process only needs access to the target container socket and `STACKS_DIR`.

---

## 6. Cross-Cutting Concerns: Migration, Failover & Resilience

- **Planned Migration (`Server A → Server B`):** Because stacks are not bound to specific hosts, the Hub orchestrates a 5-step sequence (pre-flight checks on target agent → stop + final backup on A → deploy config on B → Restic restore on B → start + healthcheck on B → optional post-migration webhook → deactivate on A). See [Runtime Adapter](interfaces/runtime-adapter.md).
- **1-Click Failover on Total Loss of Server A:** Hub deploys the stack config from Git onto Server B, restores the latest Restic snapshot from shared network backup storage, and starts the stack. No complex cluster storage, no split-brain.
- **Hub ↔ Agent Disconnects:** Running containers and scheduled/in-progress backups continue autonomously; logs and metrics buffer in the agent's bounded ring buffer and drain upon reconnect.
