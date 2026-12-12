# PierWard — Documentation

**PierWard** is a lightweight, self-hosted management platform for **Docker** and **Podman Compose** stacks, inspired by the simplicity of Dockge and extended with distributed agents, GitOps versioning with encrypted secrets, consistent Restic backups, automated image updates, and centralized logs and metrics.

---

## 1. Project Goals & Explicit Non-Goals

### Goals
- **Lightweight & Resource-Efficient:** Small static Go binaries (`hub`, `agent`, `proxy`), embedded Svelte 5 web UI, and SQLite instead of heavy external databases.
- **Equal Support for Docker & Podman:** Supports Docker (Rootful/Rootless) as well as Podman (Rootful & Rootless) through a unified `RuntimeAdapter` abstraction.
- **Network-Friendly:** Agents connect outbound (`wss://`) to the Hub—no open inbound ports are required on target servers, and isolated networks can be bridged transparently via a **Proxy-Agent**.
- **Disaster-Recovery Ready:** Stack configurations live in Git with `age`-encrypted secrets right alongside them. With **a single `age` private key**, the entire environment including Restic credentials can be restored.
- **Consistent Backups:** Automatic volume discovery plus safe database dumps (PostgreSQL, MySQL/MariaDB, SQLite, MongoDB, Redis) or coordinated cold backups prior to Restic runs.
- **Portability:** Stacks are modeled independently of hosts to enable planned migrations (`Server A → Server B`) and 1-click snapshot failovers.
- **Network Management & IPAM:** Managed `bridge`, `macvlan`, and `ipvlan` networks with central, collision-free IP allocation and deterministic `compose.pierward.yaml` overrides without rewriting user-authored `compose.yaml` files.
- **Centralized Observability:** Batched container logs (zstd-compressed, with retention) and host/container metrics in the Hub, optionally exportable via Prometheus `/metrics` or OTLP.
- **Topology-First Web UI:** Embedded Svelte 5 interface featuring an interactive `Hub → Proxy → Agents → Stacks` topology dashboard, collapsible sidebar navigation with `Ctrl+K` quick jump, Dark/Light theme support, and a unified Settings hub.

### Explicit Non-Goals
- **No Kubernetes / Swarm / Nomad:** PierWard manages individual container hosts based on Compose files rather than distributed orchestration schedulers.
- **No Synchronous Cluster Filesystem (Ceph, DRBD, GlusterFS):** No real-time block replication; availability is intentionally kept lightweight and split-brain-free via frequent incremental Restic snapshots.
- **No Full Enterprise Grafana/Loki Replacement:** Built-in logs and metrics fully cover homelab and SMB operations; Prometheus/OTLP interfaces are provided for complex external dashboards.

---

## 2. Table of Contents

### Core Documentation
- [AGENTS.md](../AGENTS.md) — Mandatory working instructions, architectural invariants, and developer conventions
- [Architecture & Data Model](architecture.md) — System topology, components, SQLite schema, security architecture
- [Development Roadmap & Plan](roadmap-and-plan.md) — Phases 1–6 with work packages, acceptance criteria, and risks
- [Deployment, Installation & Self-Update](deployment.md) — Deployment matrix (Hub, Agent container, Proxy binary incl. Windows), token persistence, Agent self-update (Variant A), and Air-Gapped / Proxy image transfer

### Interface Specifications (`interfaces/`)
- [Hub ↔ Agent ↔ Proxy Protocol](interfaces/hub-agent-protocol.md) — Outbound WSS, `Envelope` format, RPC/streaming, Proxy-Agent routing, `/v2/` tunnel, offline buffer
- [Runtime Adapter & Migration](interfaces/runtime-adapter.md) — `RuntimeAdapter` interface, Docker/Podman, stack layout, migration & failover
- [Networking & IPAM](interfaces/networking.md) — `bridge`/`macvlan`/`ipvlan`, central IPAM, `compose.pierward.yaml` overrides, container wizard
- [Web API](interfaces/web-api.md) — REST endpoints (`/api/v1`, `/v2/`), error format, auth, and UI WebSockets
- [Git & Secrets](interfaces/git-and-secrets.md) — Git directory layout, `age` encryption, auto-commit, 1-key recovery
- [Backups & Databases](interfaces/backup-and-db.md) — Restic backends, mountpoint check, DB dump presets, retention, restore
- [Automated Image Updates](interfaces/updates.md) — OCI registry digest checks, `agent_pull` vs. `hub_push`, policies, pre-update backup, rollback
- [Centralized Logs & Metrics](interfaces/logs-and-metrics.md) — Log pipeline (`.log.zst`), SQLite metric rollups, retention, Prometheus/OTLP

---

## 3. Glossary

| Term | Meaning |
| :--- | :--- |
| **Hub** | Central control plane of PierWard (Go backend + SQLite + embedded Svelte UI). Manages configuration, schedules, Git sync, OCI registry checks/pushes, logs, and metrics. |
| **Agent** | Lightweight Go process on a Docker/Podman host. Opens an outbound WSS connection to the Hub and executes stack, backup, update, image load, and telemetry tasks locally. |
| **Proxy-Agent** | Lightweight relay service in a bridge/DMZ network that accepts outbound WSS connections from isolated agents, multiplexes envelopes over its own outbound WSS connection to the Hub, and tunnels read-only `/v2/` OCI registry pulls. |
| **Standalone Mode** | Hub operating mode that runs a local agent in-process to manage a single server without a separate agent setup. |
| **Stack** | Logical application unit consisting of a `compose.yaml`, optional `.env.age`, and metadata (`stack.yaml`), not hardcoded to a specific host. |
| **Envelope** | Unified JSON/zstd message wrapper between Hub, Proxy-Agent, and Agent with routing headers (`source_id`, `target_id`, `correlation_id`). |
| **`age` Master Key** | A single X25519 key (`AGE-SECRET-KEY-1...`) capable of recovering all encrypted `.env.age` files and Restic/Registry credentials from the Git repository and SQLite. |
| **RPO / RTO** | *Recovery Point Objective* (maximum data loss on failure, equal to backup interval) and *Recovery Time Objective* (recovery duration during failover). |
| **Retention** | Retention and pruning rules for backups (GFS: daily/weekly/monthly), log files (age/size), and metrics (raw samples → 5-minute rollups). |
| **IPAM** | *IP Address Management* — centralized management of networks, IP pools, and collision-free static IP assignments per container/service. |
| **`macvlan` / `ipvlan`** | Linux network drivers to assign containers dedicated IP addresses directly on the physical LAN (requires Rootful Docker or Rootful Podman). |
| **`compose.pierward.yaml`** | Compose override file deterministically generated by the Hub for network/IP assignments and labels so the user-maintained `compose.yaml` remains untouched. |
