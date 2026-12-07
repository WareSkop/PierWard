# PierWard — Deployment, Installation & Self-Update

Dieses Dokument spezifiziert die Ziel-Deployment-Architektur von **PierWard**, die Container-Anforderungen für den **Agent**, das native Cross-Plattform-Deployment des **Proxy-Agents** (inkl. Windows) sowie den automatischen **Agent-Self-Update-Ablauf (Variante A: Ephemeral One-Shot-Helper)**.

---

## 1. Ziel-Deployment-Matrix

| Komponente | Primäres Deployment | Alternativen | Zielplattformen |
| :--- | :--- | :--- | :--- |
| **Hub (`cmd/hub`)** | Docker-/Podman-Container (hinter TLS-Reverse-Proxy) | Statisches Single-Binary (`systemd`), optional `--standalone` | `linux/amd64`, `linux/arm64` |
| **Agent (`cmd/agent`)** | **Docker-/Podman-Container** (kleines Multi-Arch-Image, ~30–60 MB) | Statisches Single-Binary (`systemd` / `systemd --user` für Rootless Podman) | `linux/amd64`, `linux/arm64` |
| **Proxy-Agent (`cmd/proxy`, Phase 6)** | **Natives statisches Single-Binary** (`CGO_ENABLED=0`, keine externen Bibliotheken/DLLs) | — | `windows/amd64`, `linux/amd64`, `linux/arm64`, `darwin/arm64` |

```mermaid
flowchart LR
    Hub["Hub (Container oder Binary)"]
    ProxyWin["Proxy-Agent (Windows-Dienst .exe)"]
    ProxyLin["Proxy-Agent (Linux systemd Binary)"]
    AgentDocker["Agent (Docker/Podman Container)"]
    AgentRootless["Agent (Rootless Podman Optional-Binary)"]

    AgentDocker -->|"Outbound WSS"| Hub
    AgentRootless -->|"Outbound WSS"| ProxyLin
    ProxyLin -->|"Multiplexed WSS"| Hub
    ProxyWin -->|"Multiplexed WSS"| Hub
```

---

## 2. Hub-Deployment (`cmd/hub`)

Der **Hub** bündelt das Go-Backend und die kompilierte Svelte-5-Web-UI (`go:embed` in `web/dist/`) in einem einzigen Binary bzw. Container-Image.

- **Container-Betrieb ([Dockerfile.hub](../Dockerfile.hub), [deploy/compose.hub.yaml](../deploy/compose.hub.yaml)):**
  - Persistentes Volume auf `/data` für `pierward.db` (SQLite WAL), komprimierte Logs (`data/logs/`) und den Git-Arbeitsklon.
  - Betrieb hinter einem Reverse Proxy (Caddy, Traefik, Nginx) mit **TLS 1.3 / HTTPS** und WebSocket-Upgrade (`wss://`) auf Port `8090`.
  - Konfiguration über Flags oder Umgebungsvariablen: `PIERWARD_LISTEN` (`:8090`), `PIERWARD_DATA_DIR` (`./data` bzw. `/data` im Container), `PIERWARD_PUBLIC_URL`, `PIERWARD_AGENT_IMAGE`, `PIERWARD_STANDALONE`, `PIERWARD_STACKS_DIR`, `PIERWARD_SOCKET`, `PIERWARD_MOCK_RUNTIME`, `PIERWARD_MAX_IMAGE_UPLOAD_MB` (Default `10240`), `PIERWARD_REGISTRY_PROXY_MODE` (`agent-only|auth|open|off`, Default `agent-only`), `PIERWARD_LOG_LEVEL` (`debug|info|warn|error`), `PIERWARD_LOG_FILE` (Default `<data-dir>/hub.log`, `none` deaktiviert Datei-Logging), `PIERWARD_LOG_FORMAT` (`text|json`).
  - Konfiguration von `--public-url` / `PIERWARD_PUBLIC_URL=https://hub.example.org`, damit generierte Enrollment-Befehle direkt die externe `wss://`-Adresse (`wss://hub.example.org/api/v1/agent/ws`) verwenden.
- **Single-Binary (`systemd`):**
  - Geplantes Template `pierward-hub.service` (Phase 6) mit dediziertem Systembenutzer und Schreibrechten auf `/var/lib/pierward`.
  - Multi-Arch-Builds (`linux/amd64`, `linux/arm64`) über `make build-release` (`CGO_ENABLED=0`) oder `make docker-hub` / `make docker-agent` im [Makefile](../Makefile).
- **Standalone-Modus (`--standalone`):**
  - Startet einen lokalen Agent im selben Prozess über einen In-Memory-Pipe-Transport (`protocol.NewPipePair`), ideal für einzelne Server ohne separates Agent-Setup.

---

## 3. Agent-Deployment (`cmd/agent`)

### 3.1 Primäres Deployment: Docker-/Podman-Container

Auf Container-Hosts ist Docker oder Podman bereits vorhanden. Der Agent wird daher standardmäßig als schlanker Alpine-basierter Multi-Arch-Container (`linux/amd64`, `linux/arm64`) ausgeliefert, der neben `pierward-agent` die benötigten CLI-Werkzeuge (`docker-cli` + `compose`-Plugin bzw. Podman-CLI-Anbindung sowie `restic` für Phase 3) enthält.

#### Die 4 zwingenden Container-Anforderungen

1. **Identischer `STACKS_DIR`-Pfad auf Host und im Container:**
   Führt der Agent im Container `docker compose up` gegen den gemounteten Host-Socket aus, löst der Host-Daemon relative Bind-Mounts (`./data/...`) anhand des übergebenen Pfades auf dem Host auf. Deshalb muss `STACKS_DIR` im Container **exakt denselben Pfad** wie auf dem Host besitzen (z. B. `/opt/pierward/stacks:/opt/pierward/stacks`).
2. **`network_mode: host` (empfohlen):**
   Der Agent öffnet **keine** eingehenden Ports (ausschließlich Outbound-WSS zum Hub). Mit `network_mode: host` sieht `ListHostInterfaces()` direkt die realen Host-Netzwerkschnittstellen (z. B. `eth0`, `enp3s0`, VLANs) für `macvlan`/`ipvlan`-Netzwerke statt nur der isolierten Container-Bridge.
3. **Persistentes Agent-Daten-Volume (`/data`):**
   Das beim Enrollment vom Hub ausgestellte dauerhafte Agent-Token wird mit Dateirechten `0600` im Volume abgelegt (z. B. `/data/agent-state.json`). Dadurch überlebt der Agent Container-Neustarts und Self-Updates ohne erneutes Enrollment.
4. **Sockets, Host-Metriken & Restic-Backups:**
   - **Container-Socket:** Mount von `/var/run/docker.sock:/var/run/docker.sock` (bzw. `/run/podman/podman.sock`).
   - **Host-Metriken (`gopsutil`):** Optionale Read-Only-Mounts `/proc:/host/proc:ro` und `/sys:/host/sys:ro`.
   - **Lokale/SMB/NFS-Backup-Mounts:** Einbindung mit Mount-Propagation `:rslave` (z. B. `/mnt/backups:/mnt/backups:rslave`), damit der Pflicht-Mountpoint-Check (`/proc/self/mountinfo`) ein ausgefallenes Netzlaufwerk zuverlässig erkennt.
   - **Named-Volume-Backups (Phase 3):** Entweder über den Volume-Root-Mount oder bevorzugt portabel (auch für Rootless Podman) über einen vom Agent kurzzeitig gestarteten Backup-Helper-Container mit dem jeweiligen Ziel-Volume.

#### Referenz-`compose.yaml` für den Container-Agent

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
      PIERWARD_ENROLL_TOKEN: "<einmal-enrollment-token>" # Nach Erststart in /data persistiert
      PIERWARD_DATA_DIR: "/data"
      PIERWARD_STACKS_DIR: "/opt/pierward/stacks"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - pierward_agent_data:/data
      - /opt/pierward/stacks:/opt/pierward/stacks
      - /proc:/host/proc:ro
      - /sys:/host/sys:ro
      # Optional für SMB/NFS-Backup-Ziele:
      # - /mnt/backups:/mnt/backups:rslave

volumes:
  pierward_agent_data:
```

#### Enrollment-One-Liner (`docker run`)

In der Web-UI (*Agents → Enrollment-Befehl erzeugen*) bzw. über `POST /api/v1/agents/enroll-token` erzeugt der Hub ein einmaliges, 24 Stunden gültiges Enrollment-Token und einen fertigen Startbefehl für die Container-Installation:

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
  -e PIERWARD_ENROLL_TOKEN="<einmal-enrollment-token>" \
  ghcr.io/pierward/pierward-agent:latest
```

- **Hub-Flags & Umgebungsvariablen (Observability):**
  - `--prometheus` / `PIERWARD_PROMETHEUS` (Default `false`): Schaltet `GET /metrics` frei.
  - `--prometheus-token` / `PIERWARD_PROMETHEUS_TOKEN`: Optionales Bearer-Token für `/metrics`.
  - `--otlp-logs-url` / `PIERWARD_OTLP_LOGS_URL` & `--otlp-metrics-url` / `PIERWARD_OTLP_METRICS_URL`: Optionale OTLP/HTTP-JSON-Exportziele.
- **Agent-Flag:** `--telemetry-interval` / `PIERWARD_TELEMETRY_INTERVAL` (Default `15s`, `0s` zum Deaktivieren).

> **Umsetzungsstand:** Alle Bestandteile von Phase 5 & Phase 6 sind implementiert: Token-Persistierung (`/data/agent-state.json`, `0600`), alle `PIERWARD_*`-Variablen, `Dockerfile.hub` / `Dockerfile.agent`, **Variante A Container-Self-Update** (`pierward-agent self-update-container` inkl. `<name>-rollback` Auto-Rollback) und atomares Binary-Self-Update mit SHA256-Prüfung, der **Proxy-Agent (`cmd/proxy`)** inkl. Windows-Dienst (`service install` / `service uninstall`) sowie die Systemd-Templates unter [deploy/systemd/](../deploy/systemd/) und das Installationsskript [deploy/install.sh](../deploy/install.sh). Web-UI-Tabs: **Docker Container**, **Docker Compose**, **Natives Binary** und **Proxy-Agent (DMZ / Windows)**.

### 3.2 Optionales natives Binary (`systemd` / Rootless Podman)

Für Hosts, auf denen kein Container für den Agent gewünscht ist (z. B. **Rootless Podman** ohne Root-Socket-Freigabe), steht `pierward-agent` weiterhin als einzelnes statisches Go-Binary bereit:
- Systemweiter Betrieb über `pierward-agent.service` (`systemd`) oder benutzerbezogen via `systemctl --user enable --now pierward-agent`.
- Automatische Socket-Discovery für `$XDG_RUNTIME_DIR/podman/podman.sock` und lokales `STACKS_DIR` unter `~/.local/share/pierward/stacks`.

---

## 4. Automatische Agent-Updates — Variante A (Ephemeral One-Shot-Helper)

Für containerisierte Agents wird bewusst **kein dauerhaft laufender zweiter Updater-Container** eingesetzt. Stattdessen nutzt PierWard **Variante A (Ephemeral One-Shot-Helper)**: Der laufende Agent zieht bei einem Update das neue Agent-Image und startet genau dieses neue Image kurzzeitig als Wegwerf-Container (`--rm`), um den laufenden Agent sicher auszutauschen.

### Vorteile von Variante A
- **Kein dauerhafter Ressourcen-Overhead:** Kein zweiter ständig laufender Container/Prozess im Hintergrund.
- **Keine separate Updater-Wartung:** Es gibt keine zweite Codebasis bzw. kein zweites Image, das unabhängig aktuell gehalten werden müsste.
- **Immer aktuelle Update-Logik:** Die Austausch- und Migrationslogik (`self-update-container`) stammt direkt aus dem neuen Ziel-Image.

### Update-Policy für Agents

Jeder Agent kann im Hub einer Update-Policy zugeordnet werden:
- `mode`: `off` | `notify` | `auto`
- `maintenance_window`: Optionales Zeitfenster (Cron / Uhrzeit) für automatische Agent-Updates
- `rollback_timeout_sec`: Wartezeit bis zur Bestätigung der neuen Agent-Version (Standard: `60 s`)

### Ablauf des Container-Self-Updates

```mermaid
sequenceDiagram
    participant Hub as "Hub"
    participant Old as "Alter Agent-Container"
    participant Reg as "Registry / Hub Image-Mirror"
    participant Helper as "One-Shot-Helper (neues Image, --rm)"
    participant New as "Neuer Agent-Container"

    Hub->>Old: agent.self_update (target_version, image_ref, expected_digest)
    Old->>Reg: Image pullen (oder Tar-Stream über Hub/Proxy)
    Old->>Old: expected_digest verifizieren
    Old->>Helper: Container starten (--rm, Socket + /data Mount)
    Helper->>Old: Container-Config per Inspect sichern
    Helper->>Old: Umbenennen in "<name>-rollback" & stoppen
    Helper->>New: Neuen Container mit identischer Config & neuem Image starten
    New->>Hub: WSS Connect + agent.hello (neue agent_version)
    New->>Helper: Ready-Marker in /data schreiben
    alt Start & Reconnect innerhalb rollback_timeout_sec erfolgreich
        Helper->>Old: "<name>-rollback" entfernen
        Helper-->>Helper: Sauber beenden (--rm räumt auf)
    else Timeout, Startfehler oder Crash-Loop
        Helper->>New: Defekten Container stoppen & entfernen
        Helper->>Old: "<name>-rollback" zurückbenennen & starten
        Old->>Hub: agent.hello + Update-Status "rolled_back"
    end
```

### Schrittweise Spezifikation (`self-update-container`)
1. **Erkennung / Auslösung:** Der Hub erkennt anhand von `agent.hello` (`agent_version`, `deploy_mode`, `os`, `arch`) eine veraltete Agent-Version (oder ein Admin startet das Update in der Web-UI über `POST /api/v1/agents/{id}/self-update`).
2. **RPC-Auftrag (`agent.self_update`):** Der Hub sendet `target_version`, `image_ref`, `expected_digest`, `rollback_timeout_sec` sowie optional eine über den Hub bzw. Proxy-Agent erreichbare Image-Tar-URL (`image_tar_url`) für isolierte Netze ohne direkten Registry-Zugriff.
3. **Pull & Digest-Prüfung:** Der laufende Agent prüft `deploy_mode == "container"`, ermittelt seine eigene Container-ID, lädt das neue Image und verifiziert exakt den `expected_digest`.
4. **Start des One-Shot-Helpers:** Der Agent startet aus dem **neuen** Image einen kurzlebigen Container (`--rm`, Name `pierward-agent-updater-<shortid>`) mit gemountetem Container-Socket und demselben `/data`-Volume:
   ```text
   pierward-agent self-update-container \
     --target-container <agent-container-id> \
     --new-image <image@sha256:...> \
     --timeout 60
   ```
5. **Konfigurationsübernahme & Umschaltung:** Der Helper liest via Runtime-Inspect alle Parameter des laufenden Agents aus (Mounts inkl. `STACKS_DIR` & `/data`, Umgebungsvariablen, `network_mode`, Labels, Restart-Policy, User/Group), benennt den alten Container in `<name>-rollback` um, stoppt ihn und erzeugt mit exakt derselben Konfiguration den neuen Container aus `<image@sha256:...>`. Laufende Stack-Container bleiben dabei unberührt.
6. **Health- & Reconnect-Prüfung:** Der Helper wartet bis `rollback_timeout_sec`, ob der neue Container ohne Crash-Loop läuft und sich erfolgreich beim Hub zurückmeldet (signalisiert über Status-/Heartbeat-Datei im gemeinsamen `/data`-Volume sowie Container-Status).
7. **Abschluss oder Rollback:**
   - **Erfolg:** Der Helper entfernt `<name>-rollback` und beendet sich (`--rm` löscht den Helper-Container automatisch).
   - **Fehler:** Der Helper stoppt und löscht den neuen Container, benennt `<name>-rollback` wieder in `<name>` um und startet die alte Version. Diese meldet dem Hub den Status `rolled_back` inkl. Fehlerursache.

### Self-Update für native Binaries (Proxy-Agent & nativer Agent)

Für native Single-Binary-Installationen (`deploy_mode == "binary"`, also insbesondere den **Proxy-Agent** unter Windows/Linux sowie optionale native Agents) greift ebenfalls `agent.self_update`:
1. Download des Plattform-Binaries direkt über den Hub (funktioniert auch ohne direkten Internetzugang) oder ein signiertes Release.
2. Prüfung der **SHA256-Prüfsumme** und einer **Ed25519-Signatur**.
3. Sicherung des laufenden Binaries als `.prev` und atomarer Austausch auf Disk (unter Windows via temporärer Umbenennung des laufenden `.exe`-Handles).
4. Geordneter Dienst-Neustart durch `systemd` (`Restart=always`) bzw. den Windows Service Manager; bei ausbleibendem Reconnect innerhalb des Rollback-Timeouts Zurücksetzen auf `.prev`.

---

## 5. Proxy-Agent-Deployment (`cmd/proxy`, Phase 6)

Der **Proxy-Agent** vermittelt als schlanker Relay in DMZs, Außenstellen oder isolierten VLANs zwischen lokalen Agents und dem zentralen Hub.

### Eigenschaften als natives Go-Binary
- **Zero-Dependencies:** Kompiliert mit `CGO_ENABLED=0` zu einem einzigen statischen Binary ohne externe Bibliotheken, Laufzeitumgebungen oder DLLs.
- **Unterstützte Ziele:** `windows/amd64` (`pierward-proxy.exe`), `linux/amd64`, `linux/arm64`, `darwin/arm64`.

### Betrieb unter Windows & Linux
- **Windows:**
  - Läuft wahlweise interaktiv oder als nativer **Windows-Dienst** (über `golang.org/x/sys/windows/svc`).
  - Geplante Dienst-Kommandos: `pierward-proxy service install` / `pierward-proxy service uninstall` sowie Konfiguration per YAML-Datei oder Umgebungsvariablen.
- **Linux:**
  - Betrieb über das Systemd-Template `pierward-proxy.service` mit dediziertem unprivilegiertem Benutzer.
- **Netzwerk & Sicherheit:**
  - Baut ausschließlich eine **ausgehende `wss://`-Verbindung** zum Hub auf (keine eingehende Port-Öffnung am Hub-Standort nötig).
  - Akzeptiert im lokalen/isolierten Netz ausgehende `wss://`-Verbindungen von Agents und leitet `Envelope`-Nachrichten anhand von `target_id`/`source_id` weiter; die Agent-Authentifizierung erfolgt Ende-zu-Ende am Hub ([Hub-Agent-Protokoll](interfaces/hub-agent-protocol.md)).

---

## 6. Air-Gapped / Offline Image-Transfer (inkl. Proxy-Agent)

Auf Ziel-Hosts ohne Internet- oder Registry-Zugang (direkt oder hinter einem Proxy-Agent) stehen folgende Wege zur Verfügung:
1. **Eingebauter OCI v2 Pull-Through Registry-Proxy (`/v2/...`) für das Agent-Bootstrap:** Sowohl der Hub als auch der Proxy-Agent (über seinen bestehenden WSS-Tunnel zum Hub — **ohne Docker-Daemon auf Hub oder Proxy**) stellen eine read-only OCI v2 Registry bereit. Im Standardmodus `agent-only` (`--registry-proxy-mode agent-only`) lässt sich das Agent-Image direkt ohne `docker login` vom Proxy bzw. Hub ziehen (`docker run -d ... <proxy-host>:8443/pierward-agent:latest`), während beliebige weitere Images (`<proxy-host>:8443/<upstream>/<repo>:<tag>`) ein gültiges Enrollment-/Agent-Token per `docker login` erfordern. *Hinweis für Docker-Daemons ohne TLS:* Läuft der Proxy im LAN per Plain HTTP oder selbstsigniertem Zertifikat, muss auf dem Docker-Host in `/etc/docker/daemon.json` einmalig `"insecure-registries": ["<proxy-host>:8443"]` (bzw. die interne CA) eingetragen werden.
2. **Hub-Registry-Push (manuell & automatisch):** Der Hub greift zentral auf konfigurierte OCI-Registries zu (`GET/POST /api/v1/registries`), erkennt veraltete Images auf jedem Agent (`POST /api/v1/agents/{id}/images/check-updates`), lädt neue Images als `docker load`-TAR-Stream (`PullImageTar`) und pusht sie gechunkt über `Envelope` (transparent über den Proxy-Agent) direkt in `POST /images/load` des Ziel-Daemons (`POST /api/v1/agents/{id}/images/push` oder automatisch via Update-Policy `image_delivery: "hub_push"`).
3. **Manueller Archiv-Upload:** `.tar`, `.tar.gz`, `.tgz` oder `.tar.zst` (aus `docker save` / `podman save`) lassen sich über die Web-UI oder `POST /api/v1/agents/{id}/images/load` ohne Zwischenspeicherung durch Hub und Proxy auf den Agent streamen (Limit konfigurierbar über `--max-image-upload-mb` / `PIERWARD_MAX_IMAGE_UPLOAD_MB`).
