# Interface: Automated Image Updates & Rollback

This document specifies OCI registry digest checks, the update policy schema, and safe update/rollback flows (`internal/updater`), including both direct **Agent Pull** (`agent_pull`) and air-gapped **Hub Push** (`hub_push`).

---

## 1. OCI Registry Digest Check (Without Image Pull)

To save bandwidth and respect registry rate limits, PierWard **never** downloads image layers when checking for updates.

### Check Flow
1. **Determine Local Digest / ImageID:** Inspects `RepoDigests` (e.g., `sha256:abc123...`) and `ImageID` (`sha256:...`) along with the configured image tag.
2. **Registry Auth (if needed):** Parses `WWW-Authenticate: Bearer realm="...",service="...",scope="..."` and applies stored Hub registry credentials.
3. **Manifest Request:** `HEAD` (fallback `GET`) to `/v2/<repo>/manifests/<tag>` with OCI/Docker Accept headers:
   - `application/vnd.oci.image.index.v1+json`
   - `application/vnd.docker.distribution.manifest.list.v2+json`
   - `application/vnd.oci.image.manifest.v1+json`
   - `application/vnd.docker.distribution.manifest.v2+json`
4. **Comparison:** Compares `Docker-Content-Digest` (resolved to the agent's `os`/`arch` for multi-arch indexes) against local `RepoDigests`, or compares `ConfigDigest` against local `ImageID` (for images loaded via `POST /images/load`).
5. **Caching & Jitter:** Uses ETag caching (`If-None-Match`) to minimize registry hits.

---

## 2. Update Policy Schema

Each stack has a configurable update policy stored in SQLite (`update_policies`) and `stack.yaml`:

```yaml
updates:
  mode: "auto"                  # off | notify | auto
  image_delivery: "agent_pull"  # agent_pull | hub_push (Hub pulls & pushes via Envelope/Proxy)
  schedule: "0 4 * * *"         # Cron schedule for checks / auto-updates
  tag_policy:
    strategy: "same_tag"        # same_tag | semver_patch | semver_minor
    allow_prerelease: false
  pre_update_backup: true       # Run incremental Restic backup before auto-update
  healthcheck_timeout_sec: 120  # Time to wait for healthy container state
  auto_rollback: true           # Roll back to old_digest / old_image_id on failure
  exclude_services:             # Recommended defaults: avoid blind database upgrades
    - postgres
    - mariadb
    - redis
```

---

## 3. Update & Rollback Flow

```mermaid
sequenceDiagram
    participant Hub as "Hub Scheduler"
    participant Agent as "Agent"
    participant Reg as "OCI Registry"
    participant Backup as "Restic Engine"

    Hub->>Agent: update.check (Stack + Policy)
    Agent->>Reg: HEAD /v2/.../manifests/<tag>
    Reg-->>Agent: New digest (sha256:new)
    Agent-->>Hub: Update available (old -> new)
    alt mode == "notify"
        Hub->>Hub: Send notification & mark available
    else mode == "auto"
        opt pre_update_backup == true
            Hub->>Agent: backup.run (trigger="pre_update")
            Agent->>Backup: Snapshot + DB dump
            Backup-->>Agent: Snapshot OK
        end
        Hub->>Agent: update.apply (record old_digest / old_image_id)
        Agent->>Reg: Pull new image
        Agent->>Agent: Compose Up
        Agent->>Agent: Wait for Running + Healthcheck
        alt Container healthy
            Agent-->>Hub: update_event (status="updated")
        else Startup failure or unhealthy
            Agent->>Agent: Roll back to Image@old_digest / old_image_id
            Agent-->>Hub: update_event (status="rolled_back")
            Hub->>Hub: Send critical alert
        end
    end
```

### Rollback Guarantee
- Before pulling (or receiving a Hub push), the agent records the previous `RepoDigest` (`image@sha256:old`) and—for `docker load` images without `RepoDigests`—the local `ImageID` (`sha256:...`).
- If `compose up` fails or the container becomes `unhealthy` / `exited` / `restarting` within `healthcheck_timeout_sec`, the agent immediately redeploys the previous image reference offline.
- If `pre_update_backup` ran beforehand, the alert includes the snapshot ID for quick data recovery if needed.

---

## 4. Hub Registry Access & Hub-Push (`image_delivery: "hub_push"`)

For target hosts without internet or registry access (especially behind a **Proxy-Agent**), PierWard supports centralized **Hub-Push**:
1. **Central Registry Credentials (`registries`):** Hub stores private/internal OCI registry credentials encrypted with `age` in SQLite (with optional `plain_http` and `insecure_skip_tls`).
2. **Update Detection Without Agent Internet:**
   - For stacks using `image_delivery: "hub_push"` and ad-hoc checks (`POST /api/v1/agents/{id}/images/check-updates`), the Hub only queries local container/image metadata (`RepoDigests` + `ImageID`) from the agent and checks upstream manifests for the agent's `os`/`arch` directly from the Hub.
   - Because `docker load` (`POST /images/load`) often leaves `RepoDigests` empty, the Hub compares `ImageID == ConfigDigest` to avoid false-positive update alerts.
3. **Manual & Automated Hub Push:**
   - Hub streams manifest, config, and layer blobs using its pure-Go OCI client (`PullImageTar`, verifying SHA-256 per blob) as a `docker load`-compatible TAR directly into the chunked `image.upload.*` channel (transparently through any Proxy-Agent) into Docker/Podman.
   - With `mode: "auto"` + `image_delivery: "hub_push"`, after an optional pre-update backup, the Hub pushes updated images to the agent and invokes `update.apply` with `skip_pull: true`.

---

## 5. Scope: Agent & Proxy Self-Updates

This document covers automated updates for **managed container stack images**. Self-updates for the **PierWard Agent** (Variant A: ephemeral one-shot helper) and **Proxy-Agent** (signed binary update) are specified in [Deployment, Installation & Self-Update](../deployment.md).
