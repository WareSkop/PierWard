# Interface: Hub ↔ Agent ↔ Proxy-Agent Protocol

This document specifies the transport, routing, and message protocol between **Hub**, **Agent**, and **Proxy-Agent** (`internal/protocol`, `internal/proxy`).

---

## 1. Connection Setup & Authentication

### Transport
- **Protocol:** Outbound WebSocket over TLS (`wss://<hub-host>:<port>/api/v1/agent/ws` for Agents or `/api/v1/proxy/ws` for Proxy-Agents).
- **Direction:** Always **Agent → Hub** or **Agent → Proxy-Agent → Hub**. The Hub never initiates outbound TCP connections to Agents.
- **Standalone Mode:** Uses the exact same `Envelope` protocol over an in-memory channel transport (`protocol.NewPipePair`).

### Handshake Headers & Authentication
During the WebSocket upgrade, the Agent or Proxy sends:
- `Authorization: Bearer <agent_token>` (or one-time `<enrollment_token>` on initial registration)
- `X-PierWard-Agent-ID: <id>` (or `X-PierWard-Proxy-ID: <proxy_id>` on `/api/v1/proxy/ws`)
- `X-PierWard-Protocol-Version: 1`
- Optional with mTLS: TLS client certificate.

Immediately after connecting, the Agent sends `agent.hello` with its capabilities (including `deploy_mode` (`"container"` | `"binary"`) and `container_id` for self-updates; see [Deployment & Self-Update](../deployment.md)):

```json
{
  "agent_name": "homeserver-01",
  "agent_version": "0.2.3",
  "deploy_mode": "container",
  "container_id": "a1b2c3d4e5f6",
  "hostname": "homeserver-01.lan",
  "ip_address": "192.168.10.20",
  "os": "linux",
  "arch": "amd64",
  "runtime": "podman",
  "runtime_version": "5.2.0",
  "rootless": true,
  "compose_provider": "podman compose",
  "restic_version": "0.17.1",
  "stacks_dir": "/home/podman/.local/share/pierward/stacks"
}
```
- `hostname`: Host node name (from the container runtime engine `/info` or OS hostname).
- `ip_address`: Optional fallback outbound/hub-communication IP; the Hub prefers the observed non-loopback peer IP of the WebSocket connection so Docker bridge IPs are never reported.

### Reconnect Behavior
- Exponential backoff with jitter: starts at `1s`, doubles up to `60s`, ±20% jitter.
- Heartbeat via `agent.heartbeat` every `15s`; if `3` heartbeats are missed (`45s`), the Hub marks the agent `offline`.

---

## 2. Unified Envelope Format

Every message in the system—whether direct or relayed through a Proxy-Agent—is wrapped in an `Envelope`:

```go
package protocol

import (
    "encoding/json"
    "time"
)

type Encoding string

const (
    EncodingJSON     Encoding = "json"
    EncodingZstdJSON Encoding = "zstd+json"
)

type Envelope struct {
    Version       int             `json:"version"`                  // Currently: 1
    ID            string          `json:"id"`                       // Unique UUIDv7
    CorrelationID string          `json:"correlation_id,omitempty"` // Links RPC response to request
    StreamID      string          `json:"stream_id,omitempty"`      // Multiplex ID for active streams
    SourceID      string          `json:"source_id"`                // "hub" or agent_id / proxy_id
    TargetID      string          `json:"target_id"`                // "hub" or agent_id
    HopCount      int             `json:"hop_count"`                // Loop guard (Max: 4)
    Timestamp     time.Time       `json:"timestamp"`                // UTC RFC3339Nano
    Type          string          `json:"type"`                     // e.g. "stack.deploy"
    Encoding      Encoding        `json:"encoding"`                 // "json" or "zstd+json"
    Payload       json.RawMessage `json:"payload"`                  // JSON object
}
```

---

## 3. Message Types

### 3.1 Control & Lifecycle
| Type | Direction | Description |
| :--- | :--- | :--- |
| `agent.hello` | Agent → Hub | Capabilities, runtime info, host metadata after connect (optional `hub_url`, `upstream_fallback_error`, `upstream_fallback_target`, `upstream_fallback_at`) |
| `agent.welcome` | Hub → Agent | Confirmation, assigned token (if enrolled) and heartbeat interval |
| `agent.heartbeat` | Bidirectional | Keepalive including timestamp & offline buffer usage |
| `proxy.register` | Proxy → Hub | Proxy-Agent registers as relay (incl. `hostname`, `ip_address`, `hub_url`, `listen_addr`, `tls_enabled`, optional `upstream_fallback_*`) |
| `proxy.welcome` | Hub → Proxy | Confirmation and assigned persistent `proxy_token` (if enrolled) |
| `proxy.agent_status` | Proxy → Hub | Proxy reports connect/disconnect of a downstream agent (incl. `remote_ip` on connect) |
| `proxy.route_error` | Proxy ↔ Hub | Target agent unreachable, unauthorized, or `hop_count` exceeded |

### 3.2 RPC Request / Response (`<action>` & `<action>.result`)
Every request carries `id`; the reply sets `correlation_id = request.id`. Errors return `{ "success": false, "error": { "code": "...", "message": "..." } }`.

| Type | Direction | Purpose |
| :--- | :--- | :--- |
| `stack.list` | Hub → Agent | List known Compose stacks & container states |
| `stack.deploy` | Hub → Agent | `stack_name`, `compose_yaml`, optional `override_yaml` (`compose.pierward.yaml`), decrypted `env_content`, `pull: bool` |
| `stack.stop` | Hub → Agent | `stack_name`, `timeout_sec` |
| `stack.remove` | Hub → Agent | `stack_name`, `remove_volumes: bool` (default `false`) |
| `stack.effective` | Hub → Agent | Render merged Compose config (`compose config`) |
| `container.list` | Hub → Agent | List containers (optionally filtered by stack) |
| `container.action` | Hub → Agent | `container_id`, `action` (`start`\|`stop`\|`restart`\|`pause`\|`unpause`) |
| `container.inspect` | Hub → Agent | Full runtime inspect JSON incl. `ImageID`, `RepoDigests`, `Env`, `ImageEnv`, mounts, ports, networks, healthcheck & Compose labels |
| `container.rename` | Hub → Agent | Rename a container (`container_id`, `new_name`) for safe adoption cutover/rollback |
| `container.remove` | Hub → Agent | Remove a container (`container_id`, `force: bool`) |
| `host.ports` | Hub → Agent | Currently bound host TCP/UDP ports for migration checks |
| `host.interfaces` | Hub → Agent | Available host network interfaces for `macvlan`/`ipvlan` bindings |
| `network.list` | Hub → Agent | List container networks incl. subnet/driver |
| `network.ensure` | Hub → Agent | Create/verify managed `bridge`/`macvlan`/`ipvlan` network |
| `network.remove` | Hub → Agent | Remove managed network from host |
| `backup.test` | Hub → Agent | Verify target mountpoint, Restic version & repo init |
| `backup.run` | Hub → Agent | Execute backup job (target credentials, DB hooks, `hooks` (`BackupHookSpec[]`), excludes, retention) |
| `backup.snapshots` | Hub → Agent | List Restic snapshots for target/stack |
| `backup.restore` | Hub → Agent | Restore snapshot ID to `target_path` (`mode: folder`) or directly into stack/container volumes (`mode: container`, with `compose_yaml`, `env_content`, `hooks`) |
| `backup.maintenance` | Hub → Agent | `forget --prune`, `check`, or `unlock` |
| `update.check` | Hub → Agent | Check local digests against OCI registry |
| `update.apply` | Hub → Agent | Redeploy stack/services with healthcheck & rollback (`skip_pull` optional for Hub-Push) |
| `image.list` | Hub → Agent | List locally stored container images (`RepoTags`, `RepoDigests`, `Size`) |
| `image.remove` | Hub → Agent | Remove local container image (`image_id`, `force`) |
| `image.upload.start` | Hub → Agent | Start chunked image load stream (`upload_id`, `filename`, `total_bytes`, `chunk_size`, `archive_format`) into `POST /images/load` |
| `image.upload.chunk` | Hub → Agent | Transfer ordered 256 KiB chunk (`upload_id`, `seq`, `data`, `sha256`, `compressed`) with ACK backpressure |
| `image.upload.finish` | Hub → Agent | Close upload pipe (`upload_id`, `total_chunks`, `expected_sha256`) and return `loaded_images` |
| `image.upload.abort` | Hub → Agent | Abort an active image upload (`upload_id`, `reason`) |
| `backup.hub.pull.start` | Hub → Agent | Start streaming a `.tar.zst` stack + volume archive from Agent to Hub (`transfer_id`, `hooks`) |
| `backup.hub.pull.chunk` | Hub → Agent | Pull the next 512 KiB base64 chunk (final chunk includes `sha256`, `bytes_total`, `files_count`) |
| `backup.hub.pull.abort` | Hub → Agent | Abort an active Hub-pull backup stream (`transfer_id`, `reason`) |
| `backup.hub.restore.start` | Hub → Agent | Start streaming a `.tar.zst` archive from Hub to Agent (`mode`: `folder` \| `container`, `target_path`, `compose_yaml`, `env_content`, `hooks`, `archive_paths`, `archive_volumes`) |
| `backup.hub.restore.chunk` | Hub → Agent | Send an ordered 512 KiB base64 chunk (`seq`, `data_base64`) |
| `backup.hub.restore.finish` | Hub → Agent | Finalize extraction and verify SHA-256 (`expected_sha256`, `total_bytes`) |
| `backup.hub.restore.abort` | Hub → Agent | Abort an active Hub restore stream (`transfer_id`, `reason`) |
| `volume.files.list` / `volume.file.read` / `volume.file.write` / `volume.file.mkdir` / `volume.file.delete` | Hub → Agent | Browse, read, edit, create directories, and delete files inside a volume |
| `volume.file.download.*` / `volume.file.upload.*` | Hub → Agent | Chunked file/folder (`.tar.gz`) download and multipart upload into a volume |
| `agent.self_update` | Hub → Agent | Trigger Agent/Proxy self-update (Variant A one-shot helper or signed binary update) |
| `agent.reconfigure_upstream` | Hub → Agent/Proxy | Reconfigure upstream Hub or Proxy WebSocket URL (`target_url`, optional `token`, `fallback_timeout_sec` defaulting to `120`, `remove_from_old_hub`, `stacks`). When `remove_from_old_hub` is true, the Agent/Proxy probes the target Hub while keeping the old Hub connection open, imports `stacks`, notifies the old Hub via `agent.upstream_switched`, and switches over; otherwise it switches directly and rolls back after timeout if unreachable |
| `agent.import_stacks` | Agent → Hub | Import/sync managed Compose stacks (`stacks[]` with `name`, `compose_yaml`, `env_plaintext`, `state`) from the Agent's local `StacksDir` onto the connected Hub on connect or Hub-to-Hub migration |
| `agent.update_metadata` | Hub → Agent | Sync display `name` and `description` changes to the Agent so they persist in `agent-state.json` and survive Hub-to-Hub migrations |
| `agent.upstream_switched` | Agent/Proxy → Hub | Notify the old Hub that the Agent/Proxy has successfully registered on the target Hub (`target_url`, `remove_from_old_hub`) so the old Hub can deregister it |
| `proxy.remote_install_agent` | Hub → Proxy | Instruct a Proxy-Agent to install `pierward-agent` onto a remote Docker host over SSH, streaming the platform-matched image tarball from the Hub over the existing WSS HTTP tunnel (`proxy.http.*`), clearing stale state volumes, and returning `connected`, `container_status`, and diagnostic `container_logs` |

### 3.3 Streaming (`stream_id` Multiplexing)
| Type | Direction | Description |
| :--- | :--- | :--- |
| `logs.subscribe` / `logs.unsubscribe` | Hub → Agent | Start/stop live container log stream (`stream_id`) |
| `logs.stream` | Agent → Hub | Real-time log lines for live tailing in web UI |
| `logs.batch` | Agent → Hub | Periodically batched container logs |
| `metrics.batch` | Agent → Hub | Periodically batched host & container metrics |
| `backup.restore.progress` | Agent → Hub | Live restore progress stream (`stage`, `message`, `percent`, `current`, `total`, `timestamp`) correlated via `correlation_id` |
| `proxy.http.request` | Proxy → Hub | Read-only OCI registry tunnel request (`GET`/`HEAD` on `/v2/...`) over existing WSS (`stream_id`) |
| `proxy.http.head` | Hub → Proxy | HTTP status code and headers for tunneled registry response (`stream_id`) |
| `proxy.http.chunk` | Hub → Proxy | Ordered 256 KiB response body chunk (`seq`, `data`) |
| `proxy.http.end` | Hub → Proxy | Clean end (or terminal error) of tunneled HTTP response stream |
| `proxy.http.abort` | Proxy → Hub | Abort signal when downstream HTTP client (e.g., Docker) closes connection early |

---

## 4. Proxy/Relay Agent Architecture

The Proxy-Agent enables managing agents inside isolated networks without direct routing to the Hub:

```mermaid
sequenceDiagram
    participant A as "Agent C (Isolated Net)"
    participant P as "Proxy-Agent (DMZ / Bridge)"
    participant H as "Hub (Control Plane)"

    P->>H: WSS Connect + proxy.register (Proxy Token)
    A->>P: WSS Connect + Authorization (Agent C Token)
    P->>H: Forward Envelope (agent.hello, source_id="agent-c", hop_count+1)
    H->>H: Validate Agent C token end-to-end
    H-->>P: Envelope (agent.welcome, target_id="agent-c")
    P-->>A: Forward Envelope (target_id="agent-c")
    Note over A,H: Transparent RPC & stream routing
    H->>P: stack.deploy (target_id="agent-c")
    P->>A: Forward stack.deploy
    A-->>P: stack.deploy.result (target_id="hub")
    P-->>H: Forward stack.deploy.result
```

### Proxy-Agent Routing Rules
1. Proxy maintains a local map `agent_id -> downstreamTransport`.
2. Inbound message from an agent with `target_id == "hub"`: increment `hop_count` (`> 4` → `proxy.route_error` and drop), forward unchanged over the Hub WSS connection.
3. Inbound message from Hub with `target_id != "hub"`: increment `hop_count`, look up `target_id`, and deliver; if absent, send `proxy.route_error` to Hub.
4. **Security:** Although the Proxy terminates transport TLS for local agents, **the agent token is verified end-to-end by the Hub**.

---

## 5. Offline Buffer & Backpressure

- **Agent Ring Buffer:** When disconnected from the Hub, the agent buffers `logs.batch` and `metrics.batch` in memory (default limit **32 MB**, oldest batches dropped FIFO).
- **Reconnect Drain:** After `agent.welcome`, the agent drains buffered batches paced to avoid saturating the control link.
- **RPC Timeouts:** Every RPC carries a deadline (`30s` status/inspect, `15 min` deploy/pull, `30 min` image push/upload, `2 h` backups).

---

## 6. Chunked Binary Image Transfer (Air-Gapped & Proxy-Capable)

To load Docker/Podman images onto target agents without direct internet or registry access (including through a **Proxy-Agent**), PierWard uses ordered RPCs over `Envelope`:

1. **Start (`image.upload.start`):** Agent opens an `io.Pipe` into `POST /images/load?quiet=0` (with automatic on-the-fly `zstd` decompression for `.tar.zst` archives).
2. **Ordered Chunks (`image.upload.chunk`):** Hub streams `256 KiB` chunks with monotonically increasing `seq`, per-chunk SHA-256, and optional `zstd` transport compression (`compressed: true` for uncompressed `.tar` streams). Each chunk is acknowledged with `ImageUploadAck`, guaranteeing strict byte ordering, zero data loss, end-to-end backpressure, and < 1 MB memory overhead in the Proxy-Agent without blocking `agent.heartbeat`.
3. **Finish (`image.upload.finish`) / Abort (`image.upload.abort`):** Agent verifies `total_chunks` and overall SHA-256, closes the pipe, and returns `loaded_images`. Disconnects or client cancellations immediately trigger `AbortAll()` / `image.upload.abort`.

---

## 7. OCI Registry Tunnel via Proxy-Agent (`proxy.http.*`)

For bootstrapping containerized agents on isolated Docker hosts (with no Docker daemon or internet access on the Proxy-Agent), the Proxy-Agent tunnels read-only `GET`/`HEAD` requests on `/v2/...` over its existing outbound WSS connection to the Hub:

1. Proxy sends `proxy.http.request` (`method`, `path`, `raw_query`, `accept`, `authorization`) with a fresh `stream_id` to `"hub"`.
2. Hub enforces that only `GET`/`HEAD` on `/v2/...`, `/api/v1/system/release-assets/...`, or `/api/v1/system/agent-image-tar` are permitted, applies the configured policy (`agent-only` | `auth` | `open` | `off`), and streams the upstream manifest, release asset, or agent image tarball back via `proxy.http.head` + ordered `256 KiB` `proxy.http.chunk` frames + `proxy.http.end`.
3. If Docker closes the HTTP connection early, the Proxy sends `proxy.http.abort` so the Hub cancels the upstream request immediately.
