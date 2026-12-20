# Interface: Web API (REST & WebSockets)

This document defines the HTTP and WebSocket interfaces between the embedded Svelte 5 web UI (or API/CLI clients) and the **Hub** (`internal/hub`).

---

## 1. General Conventions

- **Base Path:** `/api/v1` (plus `/v2/` for the read-only OCI pull-through registry proxy)
- **Content-Type:** `application/json; charset=utf-8`
- **Authentication:**
  - Web UI: `HttpOnly; Secure; SameSite=Strict` session cookie (`pierward_session`)
  - API / Webhook Clients: `Authorization: Bearer <api_token>`
- **Standard Error Format:**

```json
{
  "error": {
    "code": "PORT_CONFLICT",
    "message": "Port 8080 is already bound on Agent homeserver-02.",
    "details": {
      "port": 8080,
      "occupied_by": "traefik"
    }
  }
}
```

---

## 2. REST Endpoints

### 2.1 Authentication & Setup
| Method | Path | Description |
| :--- | :--- | :--- |
| `GET` | `/api/v1/health` | Liveness/readiness (no auth; returns version & `setup_required`) |
| `GET` | `/api/v1/install/proxy.sh` | Interactive Linux Proxy-Agent installer & upgrader bash script (dual-NIC agent interface selection, optional TLS, systemd setup, direct Hub binary download) |
| `GET` | `/api/v1/install/proxy-binary` | Download & disk-cache the platform-matched `pierward-proxy-linux-<arch>` binary (`?arch=amd64\|arm64`) for Linux proxy installation & upgrades |
| `POST` | `/api/v1/auth/setup` | Initial admin account creation (only when `users` table is empty) |
| `POST` | `/api/v1/auth/login` | Login with username & password; sets session cookie |
| `POST` | `/api/v1/auth/logout` | Invalidates session |
| `GET` | `/api/v1/auth/me` | Current authenticated user & role |

### 2.2 Agents
| Method | Path | Description |
| :--- | :--- | :--- |
| `GET` | `/api/v1/agents` | List all agents (status, `description`, `hostname`, `ip_address`, runtime, arch, `proxy_agent_id`, capabilities) |
| `POST` | `/api/v1/agents/enroll-token` | Generate time-limited enrollment token + snippets (`agent_name`, optional `proxy_url`, optional `platform`: `""`\|`"auto"`\|`"linux/amd64"`\|`"linux/arm64"`\|`"linux/arm/v7"`; returns `docker_command`, `compose_yaml`, `binary_command`, `proxy_command`, optional `proxy_docker_command` when `proxy_url` is set) |
| `POST` | `/api/v1/agents/remote-install` | Remotely install `pierward-agent` onto a Docker host over SSH (directly from Hub or via an online Proxy), streaming the platform-matched Docker image tar from the Hub, clearing stale state volumes, and verifying live registration (`host`, `port`, `username`, `auth_method`, `password`/`private_key`, `use_sudo`, optional `hub_url`, `agent_name`, `stacks_dir`, `replace_existing`, `proxy_id`, `proxy_url`; response includes `result.connected`, `result.container_status`, and `result.container_logs` on timeout) |
| `GET` | `/api/v1/system/agent-image-tar` | Stream a cached/pulled Docker-loadable `pierward-agent` image `.tar` for `?os=linux&arch=<arch>` (used by Hub & Proxy SSH remote installer) |
| `GET` | `/api/v1/agents/{id}` | Agent details incl. `description`, `hostname`, `ip_address`, capabilities & used host ports |
| `PATCH` | `/api/v1/agents/{id}` | Update agent `name` and/or `description` (also synced to online agents) |
| `POST` | `/api/v1/agents/{id}/upstream` | Reconfigure an online Agent or Proxy to connect to a different Hub or Proxy (`target`, `target_type`, optional `token`, `use_tls`, `fallback_timeout_sec`, `remove_from_old_hub`); migrates managed stacks to the new Hub, optionally removes the Agent/Proxy from the old Hub on success, and reports errors/rolls back after 2 minutes if unreachable |
| `DELETE` | `/api/v1/agents/{id}/upstream-error` | Dismiss a reported upstream switch/rollback error banner on an Agent or Proxy |
| `POST` | `/api/v1/agents/{id}/self-update` | Trigger Agent or Proxy self-update ([Deployment & Self-Update](../deployment.md)) |
| `DELETE` | `/api/v1/agents/{id}` | Deregister agent (optional `?force=true` also removes stack records associated with the agent from this Hub) |
| `GET` | `/api/v1/agents/{id}/volumes` | List named volumes on agent (optional `?stack=`) |
| `POST` | `/api/v1/agents/{id}/volumes` | Create a named volume (`name`, `driver`, `driver_opts`, `labels`) |
| `DELETE` | `/api/v1/agents/{id}/volumes/{name}` | Delete named volume (optional `?force=true`) |
| `POST` | `/api/v1/agents/{id}/volumes/prune` | Prune unused volumes on agent |
| `GET` | `/api/v1/agents/{id}/volumes/{name}/files` | List directory entries inside a volume (`?path=`) |
| `GET` | `/api/v1/agents/{id}/volumes/{name}/file` | Read file content inside a volume (`?path=`) |
| `PUT` | `/api/v1/agents/{id}/volumes/{name}/file` | Write/edit a file inside a volume (`path`, `content`, `create_dirs`) |
| `POST` | `/api/v1/agents/{id}/volumes/{name}/mkdir` | Create a directory inside a volume (`path`) |
| `DELETE` | `/api/v1/agents/{id}/volumes/{name}/files` | Delete a file or directory inside a volume (`?path=&recursive=`) |
| `GET` | `/api/v1/agents/{id}/volumes/{name}/download` | Download a file or directory (`.tar.gz` archive) from a volume (`?path=`) |
| `POST` | `/api/v1/agents/{id}/volumes/{name}/upload` | Multipart upload of files or folders (`dir`, `files[]`, `relative_paths[]`) into a volume |

### 2.3 Stacks, Containers & Images
| Method | Path | Description |
| :--- | :--- | :--- |
| `GET` | `/api/v1/stacks` | List all stacks incl. target agent, state, and portability warnings |
| `POST` | `/api/v1/stacks` | Create stack (`name`, `agent_id`, `compose_yaml`, `env_plaintext`, `allocations`) + Git commit |
| `GET` | `/api/v1/stacks/{id}` | Stack details incl. decrypted `.env` and live container list |
| `PUT` | `/api/v1/stacks/{id}` | Update Compose/Env (encrypts `.env` with `age`, commits to Git) |
| `DELETE` | `/api/v1/stacks/{id}` | Remove stack (optional `?remove_volumes=true`) |
| `POST` | `/api/v1/stacks/{id}/deploy` | Deploy / update stack on assigned agent |
| `POST` | `/api/v1/stacks/{id}/stop` | Stop stack |
| `POST` | `/api/v1/stacks/{id}/restart` | Restart stack |
| `POST` | `/api/v1/stacks/{id}/migrate` | Planned migration `{ "target_agent_id": "...", "dry_run": true\|false }` |
| `POST` | `/api/v1/stacks/{id}/failover` | 1-click failover `{ "target_agent_id": "...", "snapshot_id": "latest" }` |
| `PUT` | `/api/v1/stacks/{id}/weblinks` | Update stack weblinks (`[{ "id", "label", "url", "via_proxy" }]`) |
| `ANY` | `/api/v1/stacks/{id}/links/{linkId}/proxy[/{rest...}]` | Authenticated HTTP reverse-proxy tunnel to a stack weblink via its Agent; rewrites `Location`, `Refresh`, `Set-Cookie`, HTML attributes/inline styles/scripts, CSS `url()`/`@import`, JS ES-module imports, injects a runtime `fetch`/`XHR`/`history`/DOM shim for SPAs, automatically falls back between `https://` and `http://` on protocol mismatch (with a per-weblink scheme cache cleared on weblink updates), and supports authenticated same-origin `Referer` fallback for escaped subresource requests |
| `GET` | `/api/v1/agents/{id}/containers` | List containers on agent |
| `GET` | `/api/v1/containers/unmanaged` | List unmanaged/external containers across all connected agents (excluding PierWard-managed stack containers) |
| `POST` | `/api/v1/agents/{id}/containers/{cid}/action` | `{ "action": "start\|stop\|restart" }` |
| `GET` | `/api/v1/agents/{id}/containers/{cid}/inspect` | Full container inspect payload |
| `POST` | `/api/v1/agents/{id}/containers/adopt/preview` | Inspect selected container(s) and generate `compose.yaml`, `.env`, `.env` path hints, extracted & image-default env lists, resolved-value hints, and manual migration checklist |
| `POST` | `/api/v1/agents/{id}/containers/adopt/apply` | Create PierWard stack from previewed/edited config with safe cutover (stop + rename old containers, deploy new stack, auto-rollback on failure, optional removal of backup containers) |
| `GET` | `/api/v1/agents/{id}/images` | List local container images on the agent |
| `POST` | `/api/v1/agents/{id}/images/check-updates` | Check all local agent images against Hub-configured OCI registries |
| `POST` | `/api/v1/agents/{id}/images/push` | Pull `{ "image_ref": "..." }` (or `image_refs`) on Hub and push chunked (also via Proxy) to agent |
| `POST` | `/api/v1/agents/{id}/images/load` | Streaming upload of `.tar`, `.tar.gz`, `.tgz`, or `.tar.zst` (`multipart/form-data` or raw binary) into Docker/Podman |
| `DELETE` | `/api/v1/agents/{id}/images/{imageId}` | Remove local image on agent (optional `?force=true`) |

### 2.4 Git & Secrets (`age`)
| Method | Path | Description |
| :--- | :--- | :--- |
| `GET` | `/api/v1/git/config` | Git remote, branch, sync status, last commit |
| `PUT` | `/api/v1/git/config` | Save remote URL, auth (SSH key/PAT), auto-push setting |
| `POST` | `/api/v1/git/sync` | Trigger manual pull/push |
| `GET` | `/api/v1/git/history` | Commit history (filter `?stack=...&limit=...`) |
| `GET` | `/api/v1/git/diff` | Formatted commit diff for `?sha=<commit_sha>` |
| `POST` | `/api/v1/git/rollback` | `{ "commit_sha": "...", "stack_name": "..." }` |
| `GET` | `/api/v1/secrets/key-status` | Check whether `age` public/private key is loaded |
| `POST` | `/api/v1/secrets/generate-key` | Generate new `age` keypair (returns private key once for backup) |
| `POST` | `/api/v1/secrets/import-key` | Unlock/persist `age` key (`0600`) |
| `POST` | `/api/v1/secrets/recover` | 1-key disaster recovery `{ "git_url": "...", "age_private_key": "..." }` |

### 2.5 Backups & Restore
| Method | Path | Description |
| :--- | :--- | :--- |
| `GET` | `/api/v1/backup/targets` | List configured Restic targets (secrets masked) |
| `POST` / `PUT` / `DELETE` | `/api/v1/backup/targets[/{id}]` | Create, update, delete backup target |
| `POST` | `/api/v1/backup/targets/{id}/test` | Connectivity & mountpoint/repo verification |
| `GET` / `POST` / `PUT` / `DELETE` | `/api/v1/backup/policies[/{id}]` | Manage per-stack backup, DB strategy, and script hook (`hooks`) policies |
| `GET` / `POST` / `PUT` / `DELETE` | `/api/v1/backup/scripts[/{id}]` | Manage reusable backup/restore script templates (`target`: `host` \| `container`, `params`, `shell`, `timeout_sec`) |
| `POST` | `/api/v1/backup/scripts/seed` | Restore missing built-in example script templates |
| `GET` | `/api/v1/backup/runs` | Backup run history (filters: `stack_id`, `status`) |
| `POST` | `/api/v1/backup/run-now` | Trigger immediate backup `{ "stack_id": "...", "policy_id": "..." }` |
| `GET` | `/api/v1/backup/snapshots` | List snapshots for `?target_id=...&stack_id=...` |
| `POST` | `/api/v1/backup/restore` | Restore `{ "agent_id": "...", "target_id": "...", "snapshot_id": "...", "mode": "folder\|container", "target_path": "...", "stack_id": "...", "stack_name": "...", "policy_id": "...", "skip_hooks": false, "hooks": [...] }` |
| `POST` | `/api/v1/backup/maintenance` | Run `forget`, `check`, or `unlock` on a target via an agent |

### 2.6 Image Updates & OCI Registries (incl. `/v2/` Pull-Through)
| Method | Path | Description |
| :--- | :--- | :--- |
| `GET` / `PUT` | `/api/v1/updates/policies[/{stackId}]` | Update policy (`off`\|`notify`\|`auto`, `image_delivery`: `agent_pull`\|`hub_push`, cron, rollback, excludes) |
| `POST` | `/api/v1/updates/check` | Trigger registry digest check (optional `stack_id`; runs on Hub when `hub_push`) |
| `POST` | `/api/v1/updates/apply` | Apply available updates `{ "stack_id": "...", "services": [...] }` (pushes from Hub first when `hub_push`) |
| `GET` | `/api/v1/updates/history` | History of applied updates & rollbacks |
| `GET` / `POST` / `PUT` / `DELETE` | `/api/v1/registries[/{id}]` | Manage OCI registry credentials in Hub (`age`-encrypted, masked in responses) |
| `POST` | `/api/v1/registries/{id}/test` | Test registry connectivity & auth from Hub |
| `GET` / `HEAD` | `/v2/` | OCI Distribution v2 ping (`Docker-Distribution-Api-Version: registry/2.0`), also tunneled via Proxy-Agent |
| `GET` / `HEAD` | `/v2/{repo...}/manifests/{ref}` | Read-only pull-through manifest proxy (alias `pierward-agent` → `PIERWARD_AGENT_IMAGE`; modes: `agent-only`, `auth`, `open`, `off`) |
| `GET` / `HEAD` | `/v2/{repo...}/blobs/{digest}` | Read-only pull-through blob stream from upstream registry (enrollment tokens are not consumed) |

### 2.7 Logs, Metrics & Notifications
| Method | Path | Description |
| :--- | :--- | :--- |
| `GET` | `/api/v1/logs/query` | Log query (`agent_id`, `stack`, `container`, `from`, `to`, `search`, `stream`, `limit`) |
| `GET` | `/api/v1/logs/download` | Download decompressed plain-text logs for a filter range |
| `GET` / `PUT` | `/api/v1/logs/retention` | Global (`*`) and per-agent log retention (`max_age_days`, `max_size_mb`) |
| `POST` | `/api/v1/logs/retention/run` | Trigger immediate log retention run |
| `GET` | `/api/v1/metrics/host/{agentId}` | Host CPU, RAM, and disk time series (`from`, `to`, `resolution`) |
| `GET` | `/api/v1/metrics/container/{agentId}/{cid}` | Container CPU, RAM, Net, and Block I/O time series |
| `GET` | `/metrics` | Optional Prometheus scrape endpoint |
| `GET` / `POST` / `DELETE` | `/api/v1/notifications/channels[/{id}]` | Alert channels (Webhook, Ntfy, Discord) |
| `POST` | `/api/v1/notifications/test` | Send test notification |

### 2.8 Networks, IPAM & Compose Tools
| Method | Path | Description |
| :--- | :--- | :--- |
| `GET` / `POST` / `PUT` / `DELETE` | `/api/v1/networks[/{id}]` | Manage logical networks (`bridge`, `macvlan`, `ipvlan`) and agent interface bindings |
| `GET` / `POST` / `DELETE` | `/api/v1/networks/{id}/allocations[/{allocId}]` | Inspect, reserve (or auto-allocate), and release IPAM addresses |
| `GET` | `/api/v1/agents/{id}/interfaces` | List host network interfaces of an agent |
| `GET` | `/api/v1/stacks/{id}/effective-compose` | Return merged Compose preview (`compose.yaml` + `compose.pierward.yaml`) |
| `POST` | `/api/v1/tools/convert-docker-run` | Convert `{ "command": "docker run ..." }` into `compose.yaml` |

---

## 3. UI WebSocket Endpoints

| Path | Purpose | Message Format |
| :--- | :--- | :--- |
| `/api/v1/ws/events` | Global UI event stream (agent online/offline, stack state, backup/update/image upload progress incl. `image.upload.progress`) | JSON `{ "event": "...", "data": {...} }` |
| `/api/v1/ws/logs/{agentId}/{containerId}` | Live container log tail relayed via Hub → Agent | JSON `{ "ts": "...", "stream": "stdout\|stderr", "line": "..." }` |
| `/api/v1/ws/backup/restore` | Live backup restore stream (`folder` or `container` mode) | JSON `{ "type": "progress", "stage": "...", "message": "...", "percent": 0-100, "current": 0, "total": 0, "ts": "..." }` and `{ "type": "done", "ok": true\|false, "result": {...}, "error": "..." }` |
