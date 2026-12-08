# Interface: Runtime Adapter, Docker/Podman & Migration

This document defines the `internal/runtime` abstraction layer for **Docker** and **Podman** as well as stack portability, planned migration, and 1-click failover.

---

## 1. Go Interface `RuntimeAdapter`

All container and Compose operations on an agent go exclusively through this interface (`internal/runtime/adapter.go`):

```go
package runtime

import (
    "context"
    "io"
    "time"
)

type RuntimeKind string

const (
    RuntimeDocker RuntimeKind = "docker"
    RuntimePodman RuntimeKind = "podman"
)

type RuntimeAdapter interface {
    // Info returns capabilities, socket path, version, and rootless status.
    Info(ctx context.Context) (RuntimeInfo, error)

    // Stack operations (based on STACKS_DIR/<stackName>/compose.yaml)
    ListStacks(ctx context.Context) ([]StackSummary, error)
    DeployStack(ctx context.Context, req DeployStackRequest) (DeployStackResult, error)
    StopStack(ctx context.Context, stackName string, timeout time.Duration) error
    RemoveStack(ctx context.Context, stackName string, removeVolumes bool) error

    // Container operations
    ListContainers(ctx context.Context, stackFilter string) ([]ContainerInfo, error)
    InspectContainer(ctx context.Context, containerID string) (ContainerInspect, error)
    ContainerAction(ctx context.Context, containerID string, action ContainerAction) error
    Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
    StreamLogs(ctx context.Context, req LogStreamRequest) (io.ReadCloser, error)
    ContainerStats(ctx context.Context, containerID string) (ContainerStatsSample, error)

    // Volumes, Images, Networks & Host Information
    ListVolumes(ctx context.Context, stackFilter string) ([]VolumeInfo, error)
    ListImages(ctx context.Context) ([]ImageInfo, error)
    PullImage(ctx context.Context, imageRef string, auth *RegistryAuth) error
    LoadImage(ctx context.Context, archive io.Reader) (ImageLoadResult, error)
    RemoveImage(ctx context.Context, imageID string, force bool) error
    UsedHostPorts(ctx context.Context) ([]HostPortBinding, error)
    ListNetworks(ctx context.Context) ([]NetworkInfo, error)
    EnsureNetwork(ctx context.Context, spec NetworkSpec) error
    RemoveNetwork(ctx context.Context, networkName string) error
    ListHostInterfaces(ctx context.Context) ([]HostInterface, error)
    RenderEffectiveCompose(ctx context.Context, stackName string) (string, error)
}

// ContainerLifecycleAdapter is an optional RuntimeAdapter extension for renaming and removing individual containers (used during container adoption cutover/rollback).
type ContainerLifecycleAdapter interface {
    RenameContainer(ctx context.Context, containerID, newName string) error
    RemoveContainer(ctx context.Context, containerID string, force bool) error
}
```

### Key Data Structures
- `DeployStackRequest`: `StackName`, `ComposeYAML`, `OverrideYAML` (optional for `compose.pierward.yaml`), `EnvContent` (passed in RAM, written `0600`), `PullBeforeUp bool`, `WaitHealthyTimeout time.Duration`.
- `ContainerInspect`: `ID`, `Name`, `Image`, `ImageID` (local config digest `sha256:...`), `RepoDigests []string`, `State` (`running`, `exited`, `restarting`), `HealthStatus` (`healthy`, `unhealthy`, `none`), `Mounts []MountInfo` (Name, Type `volume|bind|tmpfs`, Source, Destination, RW), `Labels map[string]string`, plus full runtime configuration (`Env`, `ImageEnv`, `Cmd`, `Entrypoint`, `WorkingDir`, `User`, `Hostname`, `Tty`, `OpenStdin`, `StopSignal`, `RestartPolicy`, `RestartMaxRetry`, `NetworkMode`, `Ports`, `Networks`, `ExtraHosts`, `DNS`, `Devices`, `CapAdd`, `CapDrop`, `Privileged`, `ShmSize`, `MemoryBytes`, `NanoCPUs`, `Tmpfs`, `Healthcheck`, `LogDriver`, `LogOpts`, `SecurityOpt`, `Sysctls`, and Compose labels `ComposeProject`, `ComposeService`, `ComposeWorkingDir`, `ComposeConfigFiles`, `ComposeEnvFile`).
- `BuildAdoptPreview(stackName, containers, existingNetworks)`: Reconstructs a clean `compose.yaml` + `.env` (`Container.Env - Image.Env`), detects `.env` file paths (`detected` | `probable` | `unknown`), extracts image defaults & resolved runtime hints, and builds a manual migration checklist.
- `ImageInfo`: `ID`, `RepoTags []string`, `RepoDigests []string`, `Size int64`, `Created int64`.
- `ImageLoadResult`: `LoadedImages []string`, `Output string`, `BytesTransferred int64`, `DurationMs int64`.
- `HostPortBinding`: `Protocol` (`tcp`|`udp`), `HostIP`, `HostPort`, `ContainerName`.

---

## 2. Docker vs. Podman — Differences & Auto-Discovery

### Socket Auto-Discovery Order (when not explicitly configured)
1. `DOCKER_HOST` / `--socket`
2. Docker Rootful: `/var/run/docker.sock`
3. Podman Rootful: `/run/podman/podman.sock`
4. Podman Rootless: `$XDG_RUNTIME_DIR/podman/podman.sock` (typically `/run/user/1000/podman/podman.sock`)

### Runtime Comparison
| Topic | Docker | Podman (Rootful & Rootless) |
| :--- | :--- | :--- |
| **API Access** | Docker Engine API via Unix socket | Docker-compatible REST API via `podman.sock` |
| **Compose CLI** | `docker compose -f compose.yaml ...` | `podman compose -f compose.yaml ...` |
| **Privileged Ports** | Ports `< 1024` allowed by default | Rootless: ports `< 1024` require `net.ipv4.ip_unprivileged_port_start` |
| **Volume Paths** | `/var/lib/docker/volumes/<name>/_data` | Rootless: `~/.local/share/containers/storage/volumes/<name>/_data` |
| **UID/GID & SELinux** | Standard host UIDs | User namespaces (`subuid`/`subgid`); `:Z` / `:z` mount labels on SELinux |

---

## 3. Stack Filesystem Conventions (Portability)

To move stacks seamlessly across hosts, every agent uses a uniform layout under `STACKS_DIR`:
- Docker / Rootful: default `/opt/pierward/stacks/`
- Rootless Podman: default `~/.local/share/pierward/stacks/`

```text
<STACKS_DIR>/
└── <stack-name>/
    ├── compose.yaml            # Hub-delivered user file (untouched)
    ├── compose.pierward.yaml   # Optional: auto-generated network/IP/label overrides
    ├── .env                    # Runtime-only, mode 0600, never in Git
    └── data/                   # Recommended directory for relative bind mounts (./data/...)
```

### Portability Linter
Before saving or deploying, the Hub checks and warns in the web UI on:
- **Absolute host paths** in `volumes:` (e.g., `/mnt/disk1/media:/media`) → warning `ABS_HOST_PATH`
- **Fixed host IP bindings** (e.g., `192.168.1.10:8080:80`) → warning `HOST_IP_BINDING`
- **Hardware devices** (`/dev/dri`, USB passthrough) → hint `DEVICE_PASSTHROUGH`

---

## 4. Planned Migration (A → B) & 1-Click Failover

### 4.1 Planned Migration (`Server A → Server B`)

```mermaid
sequenceDiagram
    participant UI as "Web UI / Hub"
    participant A as "Agent A (Source)"
    participant R as "Restic Storage"
    participant B as "Agent B (Target)"

    UI->>B: Pre-Flight Check (Arch, free ports, runtime, UID/GID)
    B-->>UI: Check OK
    UI->>A: stack.stop (graceful shutdown)
    A-->>UI: Stopped
    UI->>A: backup.run (final incremental snapshot + DB dump)
    A->>R: Write snapshot
    A-->>UI: Snapshot ID
    UI->>B: stack.deploy (stage config + .env)
    UI->>B: backup.restore (Snapshot ID into target path/volumes)
    R->>B: Restore data
    B-->>UI: Restore OK
    UI->>B: stack.deploy (start + healthcheck)
    B-->>UI: Healthy
    UI->>UI: Post-Migration Webhook (optional)
    UI->>A: stack.remove (deactivate old deployment)
```

### 4.2 Pre-Flight Check Validations
1. **Architecture:** Does `target.arch` match `source.arch`?
2. **Port Collisions:** Compares `UsedHostPorts` on Agent B against published stack ports.
3. **Network & Runtime Compatibility:** Checks all assigned logical networks have `agent_bindings` on Agent B, verifies rootful requirement for `macvlan`/`ipvlan`, and flags `Docker ↔ Rootless Podman` transitions.
4. **Backup Target Reachability:** Verifies Agent B can access the shared Restic repository.

### 4.3 1-Click Failover on Server A Outage
If Agent A is `offline`, the Hub skips Agent A steps, runs pre-flight checks on Agent B, deploys `compose.yaml` + decrypted `.env` from Hub/Git, restores the latest Restic snapshot onto Agent B, and starts the stack.

### 4.4 Post-Migration Webhook Payload
```json
{
  "event": "stack.migrated",
  "stack_name": "nextcloud",
  "from_agent": { "id": "agent-a", "name": "node-1" },
  "to_agent": { "id": "agent-b", "name": "node-2" },
  "snapshot_id": "a1b2c3d4",
  "timestamp": "2026-12-02T20:25:00Z"
}
```
