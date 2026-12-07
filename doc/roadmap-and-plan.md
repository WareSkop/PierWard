# PierWard — Entwicklungs- & Phasenplan

Dieser Plan unterteilt die Entwicklung von **PierWard** in **6 aufeinander aufbauende Phasen** (**Phasen 1–6 vollständig implementiert und verifiziert**). Jede Phase endet mit einem lauffähigen, testbaren Stand.

---

## Übersicht der Phasen

```mermaid
flowchart LR
    P1["Phase 1: Fundament, Protokoll und Runtime"] --> P2["Phase 2: Git-Sync und age-Secrets"]
    P2 --> P3["Phase 3: Restic-Backups und DB-Hooks"]
    P3 --> P4["Phase 4: Automatische Image-Updates"]
    P4 --> P5["Phase 5: Zentrale Logs und Metriken"]
    P5 --> P6["Phase 6: Proxy-Agent, Migration und Polish"]
```

---

## Phase 1 — Fundament, Protokoll & Runtime (MVP)

**Ziel:** Ein lauffähiges System aus Hub + Agent (inkl. Standalone-Modus), das Docker- und Podman-Stacks über eine schlichte Web-UI verwalten kann.

### Arbeitspakete
1. **Repository & Build-Setup:**
   - Go-Workspace/Modul (`go.mod`, Go 1.23+), Verzeichnisstruktur gemäß [AGENTS.md](../AGENTS.md).
   - Svelte 5 + TypeScript + Vite + Tailwind CSS unter `web/`, eingebettet via `go:embed` in `cmd/hub`.
   - SQLite-Setup (`modernc.org/sqlite`, WAL-Modus, Basis-Migrationen).
2. **Hub-Agent-Protokoll (`internal/protocol`):**
   - `Envelope`-Struct, JSON-Codec, `correlation_id`-Request/Response-Dispatcher, Heartbeat und Reconnect-Backoff.
   - Agent-Enrollment-Flow und Token-Authentifizierung über `wss://`.
   - In-Memory-Transport für den Standalone-Modus.
3. **Runtime-Adapter (`internal/runtime`):**
   - Socket-Auto-Discovery für Docker (`/var/run/docker.sock`) und Podman (Rootful & Rootless `$XDG_RUNTIME_DIR/podman/podman.sock`).
   - Implementierung von `RuntimeAdapter`: Stack-Listing, Deploy (`-f compose.yaml -f compose.pierward.yaml up -d`), Stop, Remove, Container-Aktionen (Start/Stop/Restart), Inspect, Live-Log-Stream, Host-Port-Erfassung sowie Netzwerk-/Interface-Verwaltung (`EnsureNetwork`, `ListHostInterfaces`).
   - Portabilitäts-Linter (Warnung bei absoluten Host-Bind-Mounts).
4. **Basis-Web-UI, Container-Assistent & IPAM (`internal/hub`, `web/`):**
   - Admin-Initialisierung & Login (Argon2id + Session-Cookie).
   - Agent-Übersicht (Online/Offline, Runtime, Arch, Host-Interfaces).
   - Stack-Liste, Compose-YAML- & `.env`-Editor (mit Syntax-Highlighting), Formular-Assistent („Container hinzufügen“), `docker run`-Konverter, effektive Compose-Vorschau (`compose config`), Live-Logs und Deploy/Stop-Buttons.
   - Basis-Netzwerkverwaltung & IPAM (`bridge`, `macvlan`, `ipvlan`, Interface-Binding pro Agent, IP-Kollisionsprüfung).

### Abnahmekriterien / Verifikation
- Unit-Tests für `Envelope`-Routing, Codec und Mock-`RuntimeAdapter` (`go test -race ./...`).
- Integrationstest gegen einen lokalen Docker- und/oder Rootless-Podman-Socket: Stack anlegen, starten, Live-Logs in der UI sehen, stoppen und entfernen.
- Standalone-Modus startet als einzelnes Binary und öffnet die Web-UI.

### Risiken & Gegenmaßnahmen
- *Unterschiede zwischen `docker compose` und `podman compose` (Exit-Codes, JSON-Ausgabe):* Frühe Kapselung und Testmatrix für beide Runtimes in `internal/runtime`.

---

## Phase 2 — Git-Versionierung & `age`-Secrets

**Ziel:** Jede Konfigurationsänderung wird automatisch im Git-Repository versioniert; `.env`-Dateien und Secrets sind `age`-verschlüsselt und ermöglichen eine 1-Key-Wiederherstellung.

### Arbeitspakete
1. **`age`-Crypto-Modul (`internal/gitstore`):**
   - Native Ver- und Entschlüsselung mit `filippo.io/age` (Public-Key-Verschlüsselung im Hub, optionaler Private-Key-Import/Verwahrung für automatische Deploys und Recovery).
   - Secret-Scanner (Pre-Commit-Guard), der unverschlüsselte `.env`- oder Key-Dateien vor jedem Commit blockiert.
2. **Git-Sync-Engine:**
   - Verwaltung des lokalen Arbeitsklons im Hub (`init`, `pull --rebase`, `commit`, `push`) über SSH-Key oder HTTPS-PAT.
   - Automatisches Schreiben der Git-Struktur (`pierward.yaml`, `agents/`, `stacks/<name>/compose.yaml`, `.env.age`, `stack.yaml`).
   - Konflikterkennung mit klarer Meldung in der UI.
3. **History, Rollback & 1-Key-Recovery:**
   - API & Web-UI für Commit-Historie pro Stack, Diff-Ansicht und Rollback auf einen früheren Commit.
   - Geführter Recovery-Assistent in der UI / CLI: Git-Repo-URL + ein `age`-Private-Key → vollständige Wiederherstellung aller Stacks & Credentials.

### Abnahmekriterien / Verifikation
- Roundtrip-Tests für `age`-Verschlüsselung und Pre-Commit-Guard (unverschlüsselte `.env` führt zwingend zum Abbruch).
- End-to-End-Test gegen ein lokales Bare-Git-Repo: Stack ändern → automatischer Commit/Push sichtbar → Stack ändern → Rollback auf vorherigen Commit → frischer Hub stellt Stand allein mit Repo + `age`-Key wieder her.

### Risiken & Gegenmaßnahmen
- *Merge-Konflikte bei externen Git-Edits:* Klare Source-of-Truth-Regeln und sauberes Conflict-Flag in der UI statt automatischem Überschreiben.

---

## Phase 3 — Restic-Backups & konsistente DB-Hooks

**Ziel:** Automatisierte, konsistente Backups von Container-Volumes und Datenbanken auf Netzwerklaufwerke/REST/SFTP inkl. Snapshot-Browser und Restore.

### Arbeitspakete
1. **Restic-Wrapper & Ziel-Validierung (`internal/backup`):**
   - Unterstützung für `sftp`, `rest` (Restic REST-Server) sowie `local`/`smb`/`nfs`.
   - Pflicht-Mountpoint-Check + Marker-Datei-Prüfung (`.pierward-backup-target`) vor jedem Lauf bei Mount-Zielen.
   - Repo-Init, `backup`, `snapshots`, `restore`, `forget --prune`, `check`, `unlock`.
2. **Volume-Discovery & DB-Konsistenz:**
   - Automatisches Auslesen von Volumes/Bind-Mounts aus Compose + Inspect.
   - Fertige DB-Dump-Presets (PostgreSQL, MySQL/MariaDB, SQLite, MongoDB, Redis) per `exec` + unkomprimiertem `--stdin`-Streaming in Restic (strikte Exit-Code-Prüfung, Timeouts).
   - Koordinierter Cold-Backup-Modus (`stop` von abhängigen App-Containern vor der DB).
   - Konfiguration über Web-UI und/oder Compose-Labels (`pierward.backup.*`).
3. **Scheduler, Restore-UI & Benachrichtigungen:**
   - Cron-Scheduler im Hub + manuelles „Backup jetzt“.
   - Snapshot-Browser und Restore-Workflow (einzelne Dateien oder gesamter Stack) in der Web-UI.
   - Alerting bei Fehlern (Webhook, Ntfy, Discord, SMTP).

### Abnahmekriterien / Verifikation
- Unit-Tests für Mountpoint-Prüfung (simulierter fehlender Mount bricht hart ab), DB-Command-Builder und GFS-Retention-Flags.
- Integrationstest mit echtem `restic`-Binary und lokalem REST-/SFTP-Repo: Postgres-Container mit Testdaten dumpen + Volumes sichern → Daten löschen → Restore aus Snapshot → Datenbankintegrität prüfen.

### Risiken & Gegenmaßnahmen
- *Stale Restic Locks nach Agent-Absturz:* Kontrolliertes Lock-Erkennen und manuelle/konfigurierbare Unlock-Aktion in der UI (niemals blindes `unlock` bei aktivem anderem Backup).

---

## Phase 4 — Automatische Image-Updates

**Ziel:** Bandbreitenschonende Prüfung auf neue Container-Images per OCI-Registry-Digest sowie sichere, policy-gesteuerte Updates mit automatischem Rollback.

### Arbeitspakete
1. **OCI-Registry-Digest-Client (`internal/updater`):**
   - `HEAD`/`GET` auf OCI-Manifest-Endpunkte inkl. Docker-Hub/GHCR Bearer-Auth und Multi-Arch-Manifest-Lists (`amd64`/`arm64`).
   - Vergleich mit lokalem `RepoDigests` ohne Image-Pull; Respektieren von Rate-Limits & Caching.
2. **Update-Engine & Rollback:**
   - Update-Policies pro Stack (`off`, `notify`, `auto`), Service-Excludes (z. B. Datenbanken standardmäßig ausnehmen), optionales SemVer-/Tag-Filter.
   - Pre-Update-Hook: optionales Restic-Backup vor automatischem Update.
   - Rollback-Mechanismus: Speichern des vorherigen `RepoDigest`; bei fehlgeschlagenem Start oder Healthcheck-Timeout automatisches Zurückrollen auf den alten Digest + Alert.
3. **Web-UI:**
   - Badge für verfügbare Updates in der Stack-Übersicht, Update-Historie und 1-Klick-Update-Button.

### Abnahmekriterien / Verifikation
- Tests gegen eine lokale Mock-OCI-Registry (inkl. Multi-Arch-Manifest-List und simuliertem fehlerhaftem Container nach Update → automatisches Rollback verifiziert).

### Risiken & Gegenmaßnahmen
- *Docker Hub Rate-Limits:* ETag-/Digest-Caching, gestaffelte Check-Intervalle (Jitter) und Unterstützung für Registry-Credentials.

---

## Phase 5 — Zentrale Logs, Metriken & Observability

**Ziel:** Zentrale Speicherung und Auswertung aller Container-Logs und Host-/Container-Metriken im Hub mit automatischer Bereinigung sowie optionalem Export für externe Tools.

### Arbeitspakete
1. **Agent-Collector & Offline-Puffer (`internal/telemetry`):**
   - Log-Streaming über Docker/Podman-Socket (Trennung `stdout`/`stderr`, Timestamps), Batching + zstd-Kompression.
   - Container-Stats + Host-Metriken (`gopsutil`) im konfigurierbaren Intervall (Default 15 s).
   - Größenbegrenzter lokaler Ringpuffer bei Hub-Disconnect.
2. **Hub-Speicher & Retention:**
   - Tägliche Logfiles unter `data/logs/<agent_id>/<stack>/<container>/YYYY-MM-DD.log.zst` + Log-Query-API (Zeitraum, Volltext/Regex, Stream-Filter) & Download.
   - Automatischer Retention-Job (`max_age_days`, `max_size_mb`).
   - Metrik-Speicherung in SQLite (`metric_samples_raw` → automatisches 5-Min.-Rollup in `metric_samples_rollup` → Löschung alter Daten).
3. **UI-Visualisierung & Export:**
   - Log-Explorer und Verlaufscharts (CPU, RAM, Netzwerk, Disk) in der Web-UI.
   - Optionaler Prometheus `/metrics`-Endpoint und OTLP-Forwarder (für Grafana Alloy / Loki / Prometheus).

### Abnahmekriterien / Verifikation
- Last- und Retention-Test: Log-Batches schreiben, per API durchsuchen, Retention auslösen und verifizieren, dass alte/zu große Dateien deterministisch gelöscht werden.
- Verifikation des Downsamplings (Rohdaten → korrekte `min`/`avg`/`max`-Rollups) und des `/metrics`-Prometheus-Outputs.

### Risiken & Gegenmaßnahmen
- *Hohes Log-Aufkommen einzelner Container:* Per-Container-Rate-Limit/Drop-Counter im Agent-Ringpuffer und konfigurierbares `max_size_mb`-Limit im Hub, um Disk-Full-Szenarien zu verhindern.

---

## Phase 6 — Proxy-Agent, Migration & Failover, Deployment-Feinschliff

**Ziel:** Erreichbarkeit isolierter Netzwerke via Proxy-Agent, geführte Stack-Migration/Failover und produktionsreifes Deployment.

### Arbeitspakete
1. **Proxy-/Relay-Agent (`cmd/proxy`):**
   - Outbound-WSS-Verbindung zum Hub, Akzeptieren ausgehender Agent-Verbindungen im isolierten Netz, Envelope-Routing anhand `target_id`/`source_id` inkl. `hop_count`-Prüfung.
   - Ende-zu-Ende-Token-/Zertifikatsprüfung der Agents durch den Hub.
2. **Stack-Migration & 1-Klick-Failover (`internal/hub`):**
   - Pre-Flight-Check (CPU-Architektur, freie Host-Ports auf Ziel-Agent, Runtime-Kompatibilität inkl. Rootful-Prüfung für `macvlan`/`ipvlan`, Netzwerk-Bindings auf Ziel-Agent, UID/GID-Hinweise bei Rootless Podman).
   - Automatisierter 5-Schritt-Migrations-Workflow (Stop + Backup A → Deploy Konfig B → Restic Restore B → Start + Healthcheck B → Post-Migration-Webhook).
   - 1-Klick-Failover-Dialog für ausgefallene Agents.
3. **Deployment & Packaging (Details siehe [deployment.md](deployment.md)):**
   - Multi-Arch-Builds (`linux/amd64`, `linux/arm64` für Hub/Agent; zusätzlich `windows/amd64`, `darwin/arm64` für den Proxy-Agent als statische Go-Binaries ohne CGO).
   - Agent-Container-Image (primäres Deployment auf Container-Hosts) inkl. Token-Persistierung (`/data`) und **Ephemeral One-Shot-Self-Update** (`self-update-container`, Variante A) mit automatischem Rollback.
   - Proxy-Agent als natives Binary inkl. Windows-Dienst-Support und `systemd`-Unit (`pierward-proxy.service`).
   - Hub-Container-Image, `systemd`-Templates (`pierward-hub.service`, `pierward-agent.service`) und Installationsskript.

### Abnahmekriterien / Verifikation
- End-to-End-Test mit Topologie `Agent -> Proxy-Agent -> Hub`: Stack-Deploy, Live-Logs und Backup-Run funktionieren transparent durch den Proxy.
- End-to-End-Migrationstest eines Stacks mit Daten-Volume von Agent A (z. B. Docker) nach Agent B (z. B. Podman) inkl. Datenkonsistenzprüfung.
