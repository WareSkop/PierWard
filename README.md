# PierWard

**PierWard** is a lightweight, self-hosted management platform for **Docker** and **Podman Compose** stacks. Inspired by the simplicity of Dockge, it adds a **Hub & Agent** architecture with an optional **Proxy-Agent** for isolated networks, **GitOps versioning with `age`-encrypted secrets**, **database-consistent Restic backups**, **centralized OCI image updates (pull or Hub-push)**, a **built-in `/v2/` pull-through registry proxy**, **centralized IPAM**, and **compressed logs & metrics**.

```mermaid
flowchart LR
    Browser["Browser / Admin"] -->|"HTTPS + WSS"| Hub["PierWard Hub (Go + Embedded Svelte 5 UI)"]
    Hub -->|"SQLite (WAL)"| DB[("pierward.db")]
    Hub -->|"zstd Logfiles"| Logs[("data/logs/")]
    Hub -->|"Git + age Secrets"| GitRepo[("Git Repository")]
    Hub -.->|"Optional: /metrics / OTLP"| ExtObs["Prometheus / Grafana / Alloy"]

    AgentA["Agent A (Docker)"] -->|"Outbound WSS"| Hub
    AgentB["Agent B (Podman Rootless)"] -->|"Outbound WSS"| Hub

    subgraph IsolatedNet["Isolated / Air-Gapped Network"]
        AgentC["Agent C (Docker)"]
        AgentD["Agent D (Podman)"]
    end

    AgentC -->|"Outbound WSS + /v2/ Pull"| Proxy["Proxy-Agent (Relay)"]
    AgentD -->|"Outbound WSS + /v2/ Pull"| Proxy
    Proxy -->|"Multiplexed WSS"| Hub
```

---

## Key Features

- **Hub & Agent Architecture (Outbound-Only):** Agents always connect outbound via `wss://` to the Hub or a Proxy-Agent. Zero inbound ports need to be opened on container hosts.
- **Docker & Podman Support:** Unified `RuntimeAdapter` supporting Rootful Docker as well as Rootful and Rootless Podman (`podman.sock` + `podman compose`).
- **Proxy-Agent for Isolated / Air-Gapped Networks:** Single static binary (`linux/amd64`, `linux/arm64`, `windows/amd64`, `darwin/arm64`) that relays agent RPCs and tunnels read-only `/v2/` OCI pulls over the existing outbound WSS connection—requiring **no Docker daemon** and **no direct internet access** on the proxy host. Native **Windows Setup installers** (`pierward-hub-setup-windows-amd64.exe` and `pierward-proxy-setup-windows-amd64.exe`) are published with every GitHub Release.
- **Air-Gapped Image Delivery (`hub_push` & Offline Upload):**
  - Central OCI registry credentials stored in Hub (`age`-encrypted).
  - Detect outdated images per agent, pull from upstream OCI registries on the Hub, and push chunked TAR streams through the Proxy-Agent directly into Docker/Podman (`POST /images/load`).
  - Manual streaming upload of `.tar`, `.tar.gz`, `.tgz`, or `.tar.zst` archives via Web UI or `curl`.
  - Built-in read-only `/v2/` pull-through registry on both Hub and Proxy-Agent (`agent-only` mode by default) to bootstrap the `pierward-agent` container on offline Docker hosts.
- **GitOps & 1-Key Disaster Recovery:** Stack `compose.yaml` files and `age`-encrypted `.env.age` / backup credentials are automatically committed to Git. A single `age` private key recovers your entire setup.
- **Database-Consistent Restic & Zero-Config Hub Backups:** Stream `.tar.zst` stack & volume backups directly to the Hub over WSS (direct or via Proxy-Agent, with zero Agent-side share/restic setup) or use Restic targets with automatic mountpoint verification (`local`, `smb`, `nfs`, `sftp`, `rest`), native DB dump hooks (`pg_dump`, `mariadb-dump`/`mysqldump`, `sqlite3 .backup`, `mongodump`, `redis-cli BGSAVE`) or ordered cold stops, plus GFS retention & restore.
- **Central Networking & IPAM:** Manage `bridge`, `macvlan`, and `ipvlan` networks with collision-free IP allocation via deterministic `compose.pierward.yaml` overrides (user `compose.yaml` files are never rewritten).
- **Observability:** Live container log tailing, daily `.log.zst` log storage with retention policies, host & container metrics with 5-minute rollups, plus optional Prometheus `/metrics` and OTLP/HTTP export.
- **Modern Web UI (Dark & Light Themes):** Collapsible grouped sidebar navigation with `Ctrl+K` quick-jump command palette, an interactive **Infrastructure Topology Dashboard** (`Hub → Proxy → Agents → Stacks` with backup/update/health badges and live inspector), Dark/Light theme switcher, and a unified **Settings** hub for Git & Secrets, OCI Registries, and Notification Channels.

---

## Quick Start

### 1. Run the Hub with Docker Compose

```bash
git clone https://github.com/WareSkop/PierWard.git
cd PierWard
docker compose -f deploy/compose.hub.yaml up -d --build
```

Open `http://localhost:8090`, create your admin account, and generate an **Agent Enrollment Token** under **Agents**.

### 2. Build from Source (`CGO_ENABLED=0`)

Prerequisites: **Go 1.23+** and **Node.js / npm** (for the embedded Svelte 5 UI).

```bash
make build
# Produces:
#   bin/pierward-hub
#   bin/pierward-agent
#   bin/pierward-proxy
```

Run Hub in **Standalone Mode** (Hub + embedded local Agent in one process):

```bash
./bin/pierward-hub --standalone --listen :8090 --data-dir ./data
```

### 3. Connect a Container Agent

```bash
docker run -d \
  --name pierward-agent \
  --restart unless-stopped \
  --network host \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v pierward_agent_data:/data \
  -v /opt/pierward/stacks:/opt/pierward/stacks \
  -v /proc:/host/proc:ro \
  -e PIERWARD_HUB_URL="wss://hub.example.org/api/v1/agent/ws" \
  -e PIERWARD_AGENT_ID="<agent-id>" \
  -e PIERWARD_ENROLL_TOKEN="<enrollment-token>" \
  ghcr.io/pierward/pierward-agent:latest
```

---

## Documentation & Wiki

- **[GitHub Wiki](https://github.com/WareSkop/PierWard/wiki)** — Detailed installation guides for all variants (Docker Compose, Linux `systemd`, Rootless Podman, Standalone, Windows/Linux Proxy-Agent), **First Deployment Guide**, and Air-Gapped / Proxy setup.
- **[Documentation Index](doc/README.md)** — Architecture overview, glossary, and complete interface specifications:
  - [Architecture & Data Model](doc/architecture.md)
  - [Deployment, Installation & Self-Update](doc/deployment.md)
  - [Hub ↔ Agent ↔ Proxy Protocol](doc/interfaces/hub-agent-protocol.md)
  - [Runtime Adapter & Migration](doc/interfaces/runtime-adapter.md)
  - [Networking, IPAM & Overrides](doc/interfaces/networking.md)
  - [Web API (REST & WebSockets)](doc/interfaces/web-api.md)
  - [Git Sync & `age` Secrets](doc/interfaces/git-and-secrets.md)
  - [Restic Backups & DB Hooks](doc/interfaces/backup-and-db.md)
  - [Automated Image Updates & Hub-Push](doc/interfaces/updates.md)
  - [Centralized Logs & Metrics](doc/interfaces/logs-and-metrics.md)
  - [Roadmap & Implementation Plan](doc/roadmap-and-plan.md)
