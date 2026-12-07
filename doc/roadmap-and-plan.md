# PierWard — Development Roadmap & Implementation Plan

This plan structures the development of **PierWard** into **6 sequential phases** (**Phases 1–6 implemented and verified**). Each phase concludes with a runnable, testable milestone.

---

## Phase Overview

```mermaid
flowchart LR
    P1["Phase 1: Foundation, Protocol & Runtime"] --> P2["Phase 2: Git Sync & age Secrets"]
    P2 --> P3["Phase 3: Restic Backups & DB Hooks"]
    P3 --> P4["Phase 4: Automated Image Updates"]
    P4 --> P5["Phase 5: Centralized Logs & Metrics"]
    P5 --> P6["Phase 6: Proxy-Agent, Migration & Polish"]
```

---

## Phase 1 — Foundation, Protocol & Runtime (MVP)

**Goal:** A runnable Hub + Agent system (including Standalone Mode) capable of managing Docker and Podman Compose stacks via a clean web UI.

### Work Packages
1. **Repository & Build Setup:**
   - Go module (`go.mod`, Go 1.23+), directory layout per [AGENTS.md](../AGENTS.md).
   - Svelte 5 + TypeScript + Vite + Tailwind CSS under `web/`, embedded via `go:embed` in `cmd/hub`.
   - SQLite setup (`modernc.org/sqlite`, WAL mode, base migrations).
2. **Hub-Agent Protocol (`internal/protocol`):**
   - `Envelope` struct, JSON codec, `correlation_id` request/response dispatcher, heartbeat, and reconnect backoff.
   - Agent enrollment flow and token authentication over `wss://`.
   - In-memory pipe transport for Standalone Mode.
3. **Runtime Adapter (`internal/runtime`):**
   - Socket auto-discovery for Docker (`/var/run/docker.sock`) and Podman (Rootful & Rootless `$XDG_RUNTIME_DIR/podman/podman.sock`).
   - `RuntimeAdapter` implementation: stack listing, deploy (`-f compose.yaml -f compose.pierward.yaml up -d`), stop, remove, container actions (start/stop/restart), inspect, live log stream, host port discovery, and network/interface management (`EnsureNetwork`, `ListHostInterfaces`).
   - Portability linter (warnings for absolute host bind mounts).
4. **Base Web UI, Container Wizard & IPAM (`internal/hub`, `web/`):**
   - Admin initialization & login (Argon2id + session cookie).
   - Agent overview (online/offline, runtime, arch, host interfaces).
   - Stack list, Compose YAML & `.env` editor, container wizard ("Add Container"), `docker run` converter, effective Compose preview (`compose config`), live logs, and deploy/stop controls.
   - Base network management & IPAM (`bridge`, `macvlan`, `ipvlan`, per-agent interface binding, IP collision checks).

### Acceptance Criteria / Verification
- Unit tests for `Envelope` routing, codec, and mock `RuntimeAdapter`.
- Integration test against local Docker/Podman socket: create stack, start, inspect live logs in UI, stop, and remove.
- Standalone mode starts as a single binary serving the web UI.

---

## Phase 2 — Git Versioning & `age` Secrets

**Goal:** Every configuration change is automatically versioned in Git; `.env` files and secrets are `age`-encrypted and support 1-key disaster recovery.

### Work Packages
1. **`age` Crypto Module (`internal/gitstore`):**
   - Native encryption/decryption with `filippo.io/age` (public-key encryption in Hub, optional private-key import/storage for automated deploys and recovery).
   - Pre-commit secret guard rejecting unencrypted `.env` or key files prior to any Git commit.
2. **Git Sync Engine:**
   - Manages local working clone in Hub (`init`, `pull --rebase`, `commit`, `push`) via SSH key or HTTPS PAT.
   - Canonical repository layout (`pierward.yaml`, `agents/`, `stacks/<name>/compose.yaml`, `.env.age`, `stack.yaml`).
   - Conflict detection surfaced cleanly in the web UI.
3. **History, Rollback & 1-Key Recovery:**
   - API & web UI for per-stack commit history, diffs, and rollback to a previous commit.
   - Guided recovery flow: Git repo URL + single `age` private key restores all stacks and credentials.

---

## Phase 3 — Restic Backups & Consistent DB Hooks

**Goal:** Automated, consistent backups of container volumes and databases to network storage / REST / SFTP including snapshot browsing and restore.

### Work Packages
1. **Restic Wrapper & Target Validation (`internal/backup`):**
   - Support for `sftp`, `rest` (Restic REST server), and `local`/`smb`/`nfs`.
   - Mandatory mountpoint check + marker file validation (`.pierward-backup-target`) before every run on mount targets.
   - Repo init, `backup`, `snapshots`, `restore`, `forget --prune`, `check`, `unlock`.
2. **Volume Discovery & DB Consistency:**
   - Automatic discovery of named volumes and bind mounts via Compose + Inspect.
   - Built-in DB dump presets (PostgreSQL, MySQL/MariaDB, SQLite, MongoDB, Redis) via `exec` + uncompressed `--stdin` streaming into Restic.
   - Coordinated cold backup mode (stop dependent app containers before DB).
   - Configurable via web UI and/or Compose labels (`pierward.backup.*`).
3. **Scheduler, Restore UI & Notifications:**
   - Cron scheduler in Hub + manual "Backup Now".
   - Snapshot browser and restore workflow in web UI.
   - Alerting on failures (Webhook, Ntfy, Discord, SMTP).

---

## Phase 4 — Automated Image Updates & Hub-Push

**Goal:** Bandwidth-friendly OCI digest checks and policy-driven updates with automatic rollback—supporting both direct `agent_pull` and air-gapped `hub_push`.

### Work Packages
1. **OCI Registry Client & Puller (`internal/updater`):**
   - `HEAD`/`GET` on OCI manifest endpoints with Docker Hub / GHCR Bearer auth and multi-arch manifest list resolution (`amd64`/`arm64`).
   - `PullImageTar` for streaming OCI images into Docker/Podman `POST /images/load` archives on Hub-Push and `/v2/` pull-through operations.
2. **Update Engine & Rollback:**
   - Per-stack policies (`off`, `notify`, `auto`), delivery mode (`agent_pull` vs. `hub_push`), service excludes, optional SemVer tag filtering, and pre-update Restic backup hook.
   - Automatic rollback to previous `RepoDigest` or `ImageID` on startup failure or healthcheck timeout.
3. **Web UI:**
   - Registry credential management (`age`-encrypted), per-agent image update checks, 1-click push/apply buttons, and update/rollback history.

---

## Phase 5 — Centralized Logs, Metrics & Observability

**Goal:** Centralized storage and querying of container logs and host/container metrics in the Hub with automatic retention and external export.

### Work Packages
1. **Agent Collector & Offline Buffer (`internal/telemetry`):**
   - Container log streaming (`stdout`/`stderr`, timestamps), batching + zstd compression.
   - Container stats + host metrics (`gopsutil`) on a configurable interval (default `15s`).
   - Bounded in-memory ring buffer during Hub disconnects.
2. **Hub Storage & Retention:**
   - Daily log files at `data/logs/<agent_id>/<stack>/<container>/YYYY-MM-DD.log.zst` + query API & plain-text download.
   - Automated retention job (`max_age_days`, `max_size_mb`).
   - SQLite metrics (`metric_samples_raw` → 5-minute rollups in `metric_samples_rollup` → pruning).
3. **UI Visualization & Export:**
   - Log explorer and resource charts in the web UI.
   - Optional Prometheus `/metrics` endpoint and OTLP/HTTP JSON forwarder.

---

## Phase 6 — Proxy-Agent, Migration & Failover, Deployment Polish

**Goal:** Reachability of isolated/air-gapped networks via Proxy-Agent, guided stack migration/failover, and production packaging.

### Work Packages
1. **Proxy/Relay Agent (`cmd/proxy`):**
   - Outbound WSS connection to Hub, accepts downstream agent WSS connections, envelope routing (`target_id`/`source_id`, `hop_count` checks), and read-only `/v2/` OCI pull-through tunneling (`proxy.http.*`).
   - End-to-end agent token validation at the Hub.
2. **Stack Migration & 1-Click Failover (`internal/hub`):**
   - Pre-flight check (CPU arch, free host ports on target agent, runtime compatibility incl. Rootful check for `macvlan`/`ipvlan`, network bindings, Rootless Podman UID/GID hints).
   - Automated 5-step migration workflow (stop + backup A → deploy config B → Restic restore B → start + healthcheck B → post-migration webhook).
   - 1-click failover dialog for offline agents.
3. **Deployment & Packaging (see [deployment.md](deployment.md)):**
   - Multi-arch builds (`linux/amd64`, `linux/arm64` for Hub/Agent; additionally `windows/amd64`, `darwin/arm64` for Proxy-Agent as static `CGO_ENABLED=0` binaries).
   - Containerized Agent with token persistence (`/data`) and **Ephemeral One-Shot Self-Update** (`self-update-container`, Variant A) with automatic rollback.
   - Native Proxy-Agent binary with Windows Service support and Linux `systemd` units (`pierward-hub.service`, `pierward-agent.service`, `pierward-proxy.service`).
