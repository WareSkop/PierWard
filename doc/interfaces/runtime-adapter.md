# Schnittstelle: Runtime-Adapter, Docker/Podman & Migration

Dieses Dokument definiert die Abstraktionsschicht `internal/runtime` für **Docker** und **Podman** sowie die Schnittstellen und Regeln für Stack-Portabilität, geplante Migration und 1-Klick-Failover.

---

## 1. Go-Interface `RuntimeAdapter`

Alle Container- und Compose-Operationen auf dem Agent laufen ausschließlich über dieses Interface (`internal/runtime/adapter.go`):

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
    // Info liefert Capabilities, Socket-Pfad, Version und Rootless-Status.
    Info(ctx context.Context) (RuntimeInfo, error)

    // Stack-Operationen (basierend auf STACKS_DIR/<stackName>/compose.yaml)
    ListStacks(ctx context.Context) ([]StackSummary, error)
    DeployStack(ctx context.Context, req DeployStackRequest) (DeployStackResult, error)
    StopStack(ctx context.Context, stackName string, timeout time.Duration) error
    RemoveStack(ctx context.Context, stackName string, removeVolumes bool) error

    // Container-Operationen
    ListContainers(ctx context.Context, stackFilter string) ([]ContainerInfo, error)
    InspectContainer(ctx context.Context, containerID string) (ContainerInspect, error)
    ContainerAction(ctx context.Context, containerID string, action ContainerAction) error
    Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
    StreamLogs(ctx context.Context, req LogStreamRequest) (io.ReadCloser, error)
    ContainerStats(ctx context.Context, containerID string) (ContainerStatsSample, error)

    // Volumes, Images, Netzwerke & Host-Informationen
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
```

### Wichtige Datenstrukturen
- `DeployStackRequest`: `StackName`, `ComposeYAML`, `OverrideYAML` (optional für `compose.pierward.yaml`), `EnvContent` (im RAM übergeben, mit `0600` geschrieben), `PullBeforeUp bool`, `WaitHealthyTimeout time.Duration`.
- `ContainerInspect`: Enthält `ID`, `Name`, `Image`, `ImageID` (lokaler Config-Digest `sha256:...`), `RepoDigests []string`, `State` (`running`, `exited`, `restarting`), `HealthStatus` (`healthy`, `unhealthy`, `none`), `Mounts []MountInfo` (Name, Type `volume|bind`, Source, Destination), `Labels map[string]string`.
- `ImageInfo`: Enthält `ID`, `RepoTags []string`, `RepoDigests []string`, `Size int64`, `Created int64`.
- `ImageLoadResult`: Enthält `LoadedImages []string`, `Output string`, `BytesTransferred int64`, `DurationMs int64`.
- `HostPortBinding`: `Protocol` (`tcp`|`udp`), `HostIP`, `HostPort`, `ContainerName`.

---

## 2. Docker vs. Podman — Besonderheiten & Auto-Discovery

### Socket-Auto-Discovery (Reihenfolge, falls nicht explizit konfiguriert)
1. Umgebungsvariable `DOCKER_HOST` bzw. Konfig-Wert `runtime.socket`
2. Docker Rootful: `/var/run/docker.sock`
3. Podman Rootful: `/run/podman/podman.sock`
4. Podman Rootless: `$XDG_RUNTIME_DIR/podman/podman.sock` (typisch `/run/user/1000/podman/podman.sock`)

### Behandeln von Runtime-Unterschieden
| Thema | Docker | Podman (Rootful & Rootless) |
| :--- | :--- | :--- |
| **API-Zugriff** | Docker Engine API über Unix-Socket | Docker-kompatible REST-API über `podman.sock` |
| **Compose-Aufruf** | `docker compose -f compose.yaml ...` | `podman compose -f compose.yaml ...` (alternativ `podman-compose`) |
| **Netzwerk / Privilegierte Ports** | Ports `< 1024` standardmäßig möglich | Rootless: Ports `< 1024` erfordern `net.ipv4.ip_unprivileged_port_start` |
| **Volume-Pfade** | `/var/lib/docker/volumes/<name>/_data` | Rootless: `~/.local/share/containers/storage/volumes/<name>/_data` |
| **UID/GID & SELinux** | Standard Host-UIDs (sofern kein userns-remap) | User-Namespaces (`subuid`/`subgid`); `:Z` / `:z` Mount-Labels bei SELinux |

> **Hinweis:** Für Volume-Backups ermittelt der Adapter den tatsächlichen Host-Pfad eines Volumes per `Inspect` (`Mountpoint`), sodass Restic und File-Checks ohne hartcodierte Docker-Pfade funktionieren.

---

## 3. Stack-Dateisystem-Konventionen (Portabilität)

Um Stacks nahtlos zwischen Servern bewegen zu können, gilt auf jedem Agent ein einheitliches Layout unterhalb von `STACKS_DIR`:
- Docker / Rootful: Standard `/opt/pierward/stacks/`
- Rootless Podman: Standard `~/.local/share/pierward/stacks/`

```text
<STACKS_DIR>/
└── <stack-name>/
    ├── compose.yaml            # Vom Hub bereitgestellt (Benutzerdatei, bleibt unangetastet)
    ├── compose.pierward.yaml  # Optional: automatisch generierte Netzwerk-/IP-/Label-Overrides
    ├── .env                    # Nur lokal zur Laufzeit, Modus 0600, nie in Git
    └── data/                   # Empfohlenes Verzeichnis für relative Bind-Mounts (./data/...)
```

Beim Deploy und Stop führt der Agent Compose immer mit `-f compose.yaml` (und falls vorhanden `-f compose.pierward.yaml`) aus (siehe [Netzwerkverwaltung & IPAM](networking.md)).

### Portabilitäts-Linter
Vor dem Speichern oder Ausrollen prüft der Hub (und warnt in der Web-UI) folgende Punkte:
- **Absolute Host-Pfade** in `volumes:` (z. B. `/mnt/disk1/media:/media`) → Warnung `ABS_HOST_PATH` (*„Erschwert Migration/Failover; relative Pfade `./data/...` oder Named Volumes bevorzugen“*).
- **Feste Host-IP-Bindings** (z. B. `192.168.1.10:8080:80`) → Warnung `HOST_IP_BINDING`.
- **Hardware-Devices** (`/dev/dri`, USB-Passthrough) → Hinweis `DEVICE_PASSTHROUGH` beim Migrations-Check.

---

## 4. Schnittstelle für Migration (A → B) & 1-Klick-Failover

### 4.1 Geplante Migration (`Server A → Server B`)

```mermaid
sequenceDiagram
    participant UI as "Web-UI / Hub"
    participant A as "Agent A (Quelle)"
    participant R as "Restic Storage"
    participant B as "Agent B (Ziel)"

    UI->>B: Pre-Flight-Check (Arch, freie Ports, Runtime, UID/GID)
    B-->>UI: Check OK
    UI->>A: stack.stop (sauberes Herunterfahren)
    A-->>UI: Gestoppt
    UI->>A: backup.run (letzter inkrementeller Snapshot + DB-Dump)
    A->>R: Snapshot schreiben
    A-->>UI: Snapshot ID
    UI->>B: stack.deploy (Konfig + .env anlegen, noch nicht starten)
    UI->>B: backup.restore (Snapshot ID in Ziel-Volumes)
    R->>B: Daten wiederherstellen
    B-->>UI: Restore OK
    UI->>B: stack.deploy (Start + Healthcheck)
    B-->>UI: Healthy
    UI->>UI: Post-Migration-Webhook (z. B. DNS / Reverse Proxy)
    UI->>A: stack.remove (altes Deployment deaktivieren)
```

### 4.2 Pre-Flight-Check-Ergebnis
Der Hub prüft vor Beginn einer Migration:
1. **Architektur:** Stimmt `target.arch` mit `source.arch` überein (oder unterstützt das Image Multi-Arch)?
2. **Port-Kollisionen:** Abgleich von `UsedHostPorts` auf Ziel-Agent B gegen alle veröffentlichten Ports des Stacks.
3. **Netzwerk- & Runtime-Hinweise:** Prüfung aller zugewiesenen logischen Netzwerke auf vorhandene `agent_bindings` auf Agent B, Rootful-Prüfung bei `macvlan`/`ipvlan` sowie Wechsel `Docker ↔ Rootless Podman` (Warnung bei privilegierten Ports `< 1024`, automatische UID/GID-Korrektur beim Restore über `chown`/Podman `unshare`).
4. **Backup-Ziel erreichbar:** Verifizierung, dass Agent B Zugriff auf dasselbe Restic-Repository hat.

### 4.3 1-Klick-Failover bei Ausfall von Server A
Ist Agent A `offline`, überspringt der Workflow die Schritte auf Agent A:
1. Pre-Flight-Check auf Ziel-Agent B.
2. Ausrollen von `compose.yaml` + entschlüsselter `.env` aus dem Hub/Git-Stand.
3. Einspielen des **letzten erfolgreichen Restic-Snapshots** (inkl. letztem DB-Dump) auf Agent B.
4. Start + Healthcheck + optionaler Post-Migration-Webhook.
5. Wird Agent A später wieder online, verhindert der Hub anhand des geänderten `stack_deployments.agent_id` automatisch ein unkontrolliertes Mitlaufen des alten Stacks (Hub weist Agent A an, den veralteten Stack zu stoppen, um Split-Brain auszuschließen).

### 4.4 Post-Migration-Webhook Payload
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
