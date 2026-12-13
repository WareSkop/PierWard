# PierWard — Deployment, Installation & Self-Update

This document specifies the target deployment architecture for **PierWard**, container requirements for the **Agent**, native cross-platform deployment for the **Proxy-Agent** (including Windows), the automated **Agent Self-Update flow (Variant A: Ephemeral One-Shot Helper)**, and **Air-Gapped / Proxy image distribution**.

---

## 1. Deployment Matrix

| Component | Primary Deployment | Alternatives | Target Platforms |
| :--- | :--- | :--- | :--- |
| **Hub (`cmd/hub`)** | Docker/Podman container (behind TLS reverse proxy) | Static single binary (`systemd`), Windows Setup (`pierward-hub-setup-windows-amd64.exe`), optional `--standalone` | `linux/amd64`, `linux/arm64`, `windows/amd64` |
| **Agent (`cmd/agent`)** | **Docker/Podman container** (small multi-arch image, ~30–60 MB) | Static single binary (`systemd` / `systemd --user` for Rootless Podman) | `linux/amd64`, `linux/arm64` |
| **Proxy-Agent (`cmd/proxy`)** | **Native static single binary** (`CGO_ENABLED=0`, zero external DLLs/libs) | Windows Setup (`pierward-proxy-setup-windows-amd64.exe`) | `windows/amd64`, `linux/amd64`, `linux/arm64`, `darwin/arm64` |

```mermaid
flowchart LR
    Hub["Hub (Container or Binary)"]
    ProxyWin["Proxy-Agent (Windows Service .exe)"]
    ProxyLin["Proxy-Agent (Linux systemd Binary)"]
    AgentDocker["Agent (Docker/Podman Container)"]
    AgentRootless["Agent (Rootless Podman Binary)"]

    AgentDocker -->|"Outbound WSS"| Hub
    AgentRootless -->|"Outbound WSS"| ProxyLin
    ProxyLin -->|"Multiplexed WSS"| Hub
    ProxyWin -->|"Multiplexed WSS"| Hub
```

---

## 2. Hub Deployment (`cmd/hub`)

The **Hub** bundles the Go backend and compiled Svelte 5 web UI (`go:embed` in `web/dist/`) into a single binary or container image.

- **Container Operation ([Dockerfile.hub](../Dockerfile.hub), [deploy/compose.hub.yaml](../deploy/compose.hub.yaml)):**
  - Persistent volume at `/data` for `pierward.db` (SQLite WAL), compressed logs (`data/logs/`), `age.key`, and the Git working clone.
  - Run behind a reverse proxy (Caddy, Traefik, Nginx) with **TLS 1.3 / HTTPS** and WebSocket upgrades (`wss://`) forwarding to port `8090`.
  - Configuration via CLI flags or environment variables: `PIERWARD_LISTEN` (`:8090`), `PIERWARD_DATA_DIR` (`./data` or `/data` in container), `PIERWARD_PUBLIC_URL`, `PIERWARD_AGENT_IMAGE`, `PIERWARD_STANDALONE`, `PIERWARD_STACKS_DIR`, `PIERWARD_SOCKET`, `PIERWARD_MOCK_RUNTIME`, `PIERWARD_MAX_IMAGE_UPLOAD_MB` (default `10240`), `PIERWARD_REGISTRY_PROXY_MODE` (`agent-only|auth|open|off`, default `agent-only`), `PIERWARD_LOG_LEVEL` (`debug|info|warn|error`), `PIERWARD_LOG_FILE` (default `<data-dir>/hub.log`, `none` disables file logging), `PIERWARD_LOG_FORMAT` (`text|json`).
  - Set `--public-url` / `PIERWARD_PUBLIC_URL=https://hub.example.org` so generated enrollment commands automatically use the external `wss://` address (`wss://hub.example.org/api/v1/agent/ws`).
- **Single Binary (`systemd`):**
  - Template [pierward-hub.service](../deploy/systemd/pierward-hub.service) with dedicated system user and write access to `/var/lib/pierward/hub`.
  - Multi-arch builds (`linux/amd64`, `linux/arm64`) via `make build-release` (`CGO_ENABLED=0`) or `make docker-hub` / `make docker-agent` in [Makefile](../Makefile).
- **Standalone Mode (`--standalone`):**
  - Starts a local agent in the same process over an in-memory pipe transport (`protocol.NewPipePair`), ideal for single-server setups without separate agent provisioning.
- **Windows Setup Installer (`pierward-hub-setup-windows-amd64.exe`):**
  - Built automatically on every GitHub Release (`deploy/windows/pierward-hub.iss`), available at `https://github.com/WareSkop/PierWard/releases/latest/download/pierward-hub-setup-windows-amd64.exe`.
  - Installs `pierward-hub.exe` into `%ProgramFiles%\PierWard\Hub`, optionally registers and starts the `PierWardHub` Windows Service, and adds a Windows Firewall rule.
  - Supports interactive configuration as well as silent/unattended installation (`/VERYSILENT /LISTEN=:8090 /DATADIR=C:\ProgramData\PierWard\Hub /PUBLICURL=https://hub.example.org /RELEASEREPO=https://github.com/WareSkop/PierWard /LOGLEVEL=info`).
  - On in-place upgrade, automatically stops `PierWardHub`, updates the binary, preserves `%ProgramData%\PierWard\Hub`, and restarts the service.

---

## 3. Agent Deployment (`cmd/agent`)

### 3.1 Primary Deployment: Docker / Podman Container

Docker or Podman is already installed on container hosts. Therefore, the Agent is primarily delivered as a slim Alpine-based multi-arch container (`linux/amd64`, `linux/arm64`) bundling `pierward-agent` along with `docker-cli` + `compose` plugin and `restic`.

#### The 4 Mandatory Container Requirements

1. **Identical `STACKS_DIR` Path on Host and in Container:**
   When the containerized agent executes `docker compose up` against the mounted host socket, the host daemon resolves relative bind mounts (`./data/...`) using the path passed from the container. Therefore, `STACKS_DIR` inside the container **must match the exact path** on the host (e.g. `/opt/pierward/stacks:/opt/pierward/stacks`).
2. **`network_mode: host` (Recommended):**
   The agent opens **no** inbound ports (outbound WSS only). Running with `network_mode: host` lets `ListHostInterfaces()` observe real host NICs (e.g., `eth0`, `enp3s0`, VLANs) for `macvlan`/`ipvlan` networks instead of an isolated bridge interface.
3. **Persistent Agent Data Volume (`/data`):**
   The persistent agent token issued during enrollment is saved with mode `0600` inside `/data/agent-state.json`. When an Agent's upstream Hub/Proxy URL is reconfigured from the Web UI (`hub_url_configured: true`), that URL is persisted in `agent-state.json` and takes precedence over bootstrap `--hub-url` / `PIERWARD_HUB_URL` across container or binary restarts. This allows the agent to survive restarts and self-updates without re-enrollment.
4. **Sockets, Host Metrics & Restic Backups:**
   - **Container Socket:** Mount `/var/run/docker.sock:/var/run/docker.sock` (or `/run/podman/podman.sock`).
   - **Host Metrics (`gopsutil`):** Optional read-only mounts `/proc:/host/proc:ro` and `/sys:/host/sys:ro`.
   - **Local/SMB/NFS Backup Mounts:** Mount with `:rslave` propagation (e.g., `/mnt/backups:/mnt/backups:rslave`) so the mandatory mountpoint check (`/proc/self/mountinfo`) reliably detects unmounted network shares.
   - **Named Volume Backups:** Uses discovered volume mountpoints or portable backup helper containers.

#### Reference `compose.yaml` for Container Agent

```yaml
services:
  pierward-agent:
    image: ghcr.io/pierward/pierward-agent:latest
    container_name: pierward-agent
    restart: unless-stopped
    network_mode: host
    environment:
      PIERWARD_HUB_URL: "wss://hub.example.org/api/v1/agent/ws"
      PIERWARD_AGENT_ID: "agent-xxxxxxxx"
      PIERWARD_AGENT_NAME: "homeserver-01"
      PIERWARD_ENROLL_TOKEN: "<one-time-enrollment-token>" # Persisted into /data on first start
      PIERWARD_DATA_DIR: "/data"
      PIERWARD_STACKS_DIR: "/opt/pierward/stacks"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - pierward_agent_data:/data
      - /opt/pierward/stacks:/opt/pierward/stacks
      - /proc:/host/proc:ro
      - /sys:/host/sys:ro
      # Optional for SMB/NFS backup targets:
      # - /mnt/backups:/mnt/backups:rslave

volumes:
  pierward_agent_data:
```

#### Enrollment One-Liner (`docker run`)

In the web UI (*Agents → + Enroll Agent → Generate Enrollment Command*) or via `POST /api/v1/agents/enroll-token`, the Hub generates a single-use 24-hour enrollment token and ready-to-run commands:

```bash
docker run -d \
  --name pierward-agent \
  --restart unless-stopped \
  --network host \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v pierward_agent_data:/data \
  -v /opt/pierward/stacks:/opt/pierward/stacks \
  -e PIERWARD_HUB_URL="wss://hub.example.org/api/v1/agent/ws" \
  -e PIERWARD_AGENT_ID="agent-xxxxxxxx" \
  -e PIERWARD_AGENT_NAME="homeserver-01" \
  -e PIERWARD_ENROLL_TOKEN="<one-time-enrollment-token>" \
  ghcr.io/pierward/pierward-agent:latest
```

- **Hub Observability Flags & Env Vars:**
  - `--prometheus` / `PIERWARD_PROMETHEUS` (default `false`): Enables `GET /metrics`.
  - `--prometheus-token` / `PIERWARD_PROMETHEUS_TOKEN`: Optional Bearer token for `/metrics`.
  - `--otlp-logs-url` / `PIERWARD_OTLP_LOGS_URL` & `--otlp-metrics-url` / `PIERWARD_OTLP_METRICS_URL`: Optional OTLP/HTTP JSON forwarding endpoints.
- **Agent Flag:** `--telemetry-interval` / `PIERWARD_TELEMETRY_INTERVAL` (default `15s`, `0s` disables).

### 3.2 Optional Native Binary (`systemd` / Rootless Podman)

For hosts where running the agent in a container is undesirable (such as **Rootless Podman** without root socket exposure), `pierward-agent` is available as a single static Go binary:
- System-wide operation via `pierward-agent.service` (`systemd`) or per-user via `systemctl --user enable --now pierward-agent`.
- Automatic socket discovery for `$XDG_RUNTIME_DIR/podman/podman.sock` and default `STACKS_DIR` under `~/.local/share/pierward/stacks`.

---

## 4. Automated Agent Self-Updates — Variant A (Ephemeral One-Shot Helper)

Containerized agents intentionally avoid a second permanently running updater container. Instead, PierWard uses **Variant A (Ephemeral One-Shot Helper)**: the running agent pulls the new agent image and launches that new image as a temporary `--rm` helper container to safely swap itself out.

### Benefits of Variant A
- **Zero Persistent Overhead:** No permanent second updater container/process.
- **No Separate Updater Maintenance:** Only one image and codebase to maintain.
- **Always Up-to-Date Update Logic:** The swap and migration logic (`self-update-container`) ships directly inside the new target image.

### Container Self-Update Flow

```mermaid
sequenceDiagram
    participant Hub as "Hub"
    participant Old as "Old Agent Container"
    participant Reg as "Registry / Hub Pull-Through"
    participant Helper as "One-Shot Helper (New Image, --rm)"
    participant New as "New Agent Container"

    Hub->>Old: agent.self_update (target_version, image_ref, expected_digest)
    Old->>Reg: Pull new image
    Old->>Old: Verify expected_digest
    Old->>Helper: Start container (--rm, Socket + /data Mount)
    Helper->>Old: Inspect and save container config
    Helper->>Old: Rename to "<name>-rollback" & stop
    Helper->>New: Start new container with identical config & new image
    New->>Hub: WSS Connect + agent.hello (new agent_version)
    New->>Helper: Write ready marker in /data
    alt Reconnect within rollback_timeout_sec succeeds
        Helper->>Old: Remove "<name>-rollback"
        Helper-->>Helper: Exit cleanly (--rm cleans up)
    else Timeout, startup error, or crash loop
        Helper->>New: Stop & remove broken container
        Helper->>Old: Rename "<name>-rollback" back & start
        Old->>Hub: agent.hello + status "rolled_back"
    end
```

### Step-by-Step Specification (`self-update-container`)
1. **Detection / Trigger:** Hub detects an outdated `agent_version` from `agent.hello` or an admin invokes `POST /api/v1/agents/{id}/self-update`.
2. **RPC Dispatch (`agent.self_update`):** Hub sends `target_version`, `image_ref`, `expected_digest`, and `rollback_timeout_sec`.
3. **Pull & Digest Verification:** Running agent verifies `deploy_mode == "container"`, detects its container ID, pulls the new image, and verifies `expected_digest`.
4. **Launch One-Shot Helper:** Agent launches a short-lived container (`--rm`, named `pierward-agent-updater-<shortid>`) from the **new** image with the container socket and `/data` volume mounted:
   ```text
   pierward-agent self-update-container \
     --target-container <agent-container-id> \
     --new-image <image@sha256:...> \
     --timeout 60
   ```
5. **Config Preservation & Cutover:** Helper inspects all parameters of the running agent (mounts incl. `STACKS_DIR` & `/data`, env vars, `network_mode`, labels, restart policy, user/group), renames the old container to `<name>-rollback`, stops it, and recreates `<name>` with the exact same configuration using the new image. Running stack containers remain untouched.
6. **Health & Reconnect Verification:** Helper waits up to `rollback_timeout_sec` for the new container to stay running and write its ready marker upon successful Hub handshake.
7. **Finalize or Rollback:**
   - **Success:** Helper removes `<name>-rollback` and exits (`--rm` removes the helper).
   - **Failure:** Helper stops/removes the broken new container, renames `<name>-rollback` back to `<name>`, and restarts the previous version.

### Self-Update for Native Binaries (Proxy-Agent & Native Agent)
For native binary installations (`deploy_mode == "binary"`):
1. Downloads the platform binary from `binary_url` (reachable via Hub if isolated).
2. Verifies the **SHA-256 checksum**.
3. Backs up the running binary as `.prev` and atomically replaces it on disk (handling Windows executable locking via temporary rename).
4. Triggers an orderly restart via `systemd` (`Restart=always`) or Windows Service Control Manager.

---

## 5. Proxy-Agent Deployment (`cmd/proxy`)

The **Proxy-Agent** acts as a lightweight relay in DMZs, branch offices, or isolated VLANs connecting local agents to the central Hub.

### Native Go Binary Properties
- **Zero Dependencies:** Compiled with `CGO_ENABLED=0` into a single static binary without runtime libraries or DLLs.
- **Supported Targets:** `windows/amd64` (`pierward-proxy.exe`), `linux/amd64`, `linux/arm64`, `darwin/arm64`.

### Running on Windows & Linux
- **Windows:**
  - Runs interactively or as a native **Windows Service** (`golang.org/x/sys/windows/svc`):
    `pierward-proxy.exe service install` / `pierward-proxy.exe service uninstall`.
  - **Windows Setup Installer (`pierward-proxy-setup-windows-amd64.exe`):** Built automatically on every GitHub Release (`deploy/windows/pierward-proxy.iss`), available at `https://github.com/WareSkop/PierWard/releases/latest/download/pierward-proxy-setup-windows-amd64.exe`. Installs into `%ProgramFiles%\PierWard\Proxy`, registers/starts `PierWardProxy`, and adds a Windows Firewall rule. Supports silent installation (`/VERYSILENT /HUBURL=wss://hub.example.org/api/v1/proxy/ws /TOKEN=<token> /LISTEN=:8443 /DATADIR=C:\ProgramData\PierWard\Proxy`). On upgrade, leaving `/TOKEN` blank preserves the existing service registration and credentials.
- **Linux:**
  - Managed via [pierward-proxy.service](../deploy/systemd/pierward-proxy.service) under an unprivileged system user.
- **Networking, Persistence & Security:**
  - Establishes **only an outbound `wss://` connection** to the Hub (no inbound ports needed at the Hub site).
  - Persists its identity, token, and UI-reconfigured `hub_url` (`hub_url_configured: true`) with mode `0600` inside `<data-dir>/proxy-state.json`, taking precedence over bootstrap `--hub-url` / `PIERWARD_HUB_URL` across restarts.
  - Accepts local outbound `wss://` connections from isolated agents and forwards `Envelope` messages by `target_id`/`source_id`; agent authentication remains end-to-end at the Hub ([Hub-Agent Protocol](interfaces/hub-agent-protocol.md)).

---

## 6. Air-Gapped / Offline Image Delivery (incl. Proxy-Agent)

For target hosts without internet or upstream registry access (directly or behind a Proxy-Agent), three mechanisms are available:

1. **Built-in OCI v2 Pull-Through Registry Proxy (`/v2/...`) for Agent Bootstrapping:**
   Both the Hub and the Proxy-Agent (tunneled over its existing outbound WSS connection to the Hub—**without Docker on Hub or Proxy**) expose a read-only OCI v2 registry. In default `agent-only` mode (`--registry-proxy-mode agent-only`), Docker hosts can pull the agent image without `docker login` (`docker run -d ... <proxy-host>:8443/pierward-agent:latest`), while any other upstream image (`<proxy-host>:8443/<upstream>/<repo>:<tag>`) requires a valid enrollment or agent token via `docker login`.
   *Docker TLS note:* If the Proxy-Agent runs on plain HTTP or a self-signed certificate inside an isolated LAN, add `"insecure-registries": ["<proxy-host>:8443"]` to `/etc/docker/daemon.json` on the Docker host (or install your internal CA) and reload Docker.
2. **Hub Registry Push (Manual & Automated):**
   The Hub manages central OCI registry credentials (`GET/POST /api/v1/registries`), detects outdated images per agent (`POST /api/v1/agents/{id}/images/check-updates`), streams images from upstream registries via `PullImageTar`, and pushes them chunked over `Envelope` (transparently through the Proxy-Agent) directly into `POST /images/load` on the target daemon (`POST /api/v1/agents/{id}/images/push` or automatically via update policy `image_delivery: "hub_push"`).
3. **Manual Archive Upload:**
   `.tar`, `.tar.gz`, `.tgz`, or `.tar.zst` archives (from `docker save` / `podman save`) can be streamed through the Hub (and Proxy-Agent) into Docker/Podman via the web UI or `POST /api/v1/agents/{id}/images/load` without disk buffering (max size configurable via `--max-image-upload-mb` / `PIERWARD_MAX_IMAGE_UPLOAD_MB`).

---

## 7. GitHub Release Self-Update Chain (`Hub → Proxy → Agents`)

PierWard includes an end-to-end release update orchestrator driven from a single setting in the Hub UI (**Updates → PierWard System-Updates**):

1. **GitHub Releases Workflow ([.github/workflows/release.yml](../.github/workflows/release.yml)):**
   Pushing a tag (`vX.Y.Z`) automatically builds cross-platform static binaries (`linux/amd64`, `linux/arm64`, `windows/amd64`, `darwin/arm64`), compiles the Inno Setup Windows installers (`pierward-hub-setup-windows-amd64.exe` and `pierward-proxy-setup-windows-amd64.exe`), generates `checksums.txt`, and pushes multi-arch container images to `ghcr.io/<owner>/pierward-hub` and `ghcr.io/<owner>/pierward-agent`.
2. **Hub Repository Setting:**
   Enter only the GitHub repository URL (e.g. `https://github.com/WareSkop/PierWard`, or set `--release-repo` / `PIERWARD_RELEASE_REPO`). The Hub automatically checks GitHub Releases, compares versions across Hub, Proxies, and Agents, caches verified binaries locally, and exposes `/api/v1/system/release-assets/{name}` (including through the Proxy-Agent HTTP tunnel for air-gapped nodes).
3. **1-Click Chain Execution (`Hub → Proxy → Agents`):**
   - **Hub:** Replaces its binary (or container via Variant A when socket is mounted), persists the job in SQLite, restarts cleanly (`systemd` `Restart=always` or Windows Service), and resumes the remaining steps automatically on startup.
   - **Proxies:** Receive `agent.self_update` over their existing WSS connection, verify SHA-256, replace the binary atomically, and restart (`systemd` or Windows Service `PierWardProxy`).
   - **Agents:** Update after their upstream Proxy reconnects — either via Variant A container self-update (with automatic Hub-Push for proxied/air-gapped hosts) or atomic binary replacement.
4. **Linux `systemd` & Windows Service Notes:**
   - **Linux (`systemd`):** For binary self-updates, the service user (`User=pierward`) needs write permissions on the binary directory (e.g., `/opt/pierward/bin` owned by `pierward:pierward`) so the process can stage `.new` and rotate `.prev`.
   - **Windows Services:** Both `pierward-hub.exe service install` (`PierWardHub`) and `pierward-proxy.exe service install` (`PierWardProxy`) register native Windows Services with automatic restart recovery; leftover `.prev` executables are cleaned up automatically on startup.
