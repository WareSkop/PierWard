# PierWard — Dokumentation

**PierWard** ist eine schlanke, selbstgehostete Verwaltungsplattform für **Docker-** und **Podman-Compose-Stacks**, inspiriert von der Einfachheit von Dockge und erweitert um verteilte Agents, GitOps-Versionierung mit verschlüsselten Secrets, konsistente Restic-Backups, automatische Image-Updates sowie zentrale Logs und Metriken.

---

## 1. Projektziele & Bewusste Nicht-Ziele

### Ziele
- **Schlank & ressourcensparend:** Zwei kleine Go-Binaries (`hub` + `agent`), eingebettete Svelte-Web-UI, SQLite statt schwerer externer Datenbanken.
- **Docker & Podman gleichberechtigt:** Unterstützung für Docker (Rootful/Rootless) sowie Podman (Rootful & Rootless) über eine einheitliche `RuntimeAdapter`-Abstraktion.
- **Netzwerk-freundlich:** Agents verbinden sich ausgehend (`wss://`) zum Hub — keine offenen Ports auf Zielservern erforderlich, später problemlos über einen **Proxy-Agent** kaskadierbar.
- **Disaster-Recovery-fähig:** Stack-Konfigurationen liegen im Git, Secrets (`age`-verschlüsselt) direkt daneben. Mit **einem einzigen `age`-Private-Key** lässt sich die gesamte Umgebung inklusive Restic-Zugangsdaten wiederherstellen.
- **Konsistente Backups:** Automatische Erkennung von Volumes sowie sichere DB-Dumps (PostgreSQL, MySQL/MariaDB, SQLite, MongoDB, Redis) oder koordinierte Cold-Backups vor Restic-Läufen.
- **Portabilität:** Stacks sind host-unabhängig modelliert, um geplante Migrationen (`Server A → Server B`) und 1-Klick-Snapshot-Failover zu ermöglichen.
- **Netzwerkverwaltung & IPAM:** Verwaltete `bridge`-, `macvlan`- und `ipvlan`-Netzwerke mit zentraler, kollisionsfreier IP-Vergabe sowie sauberen `compose.pierward.yaml`-Overrides, ohne die handgeschriebene `compose.yaml` zu verändern.
- **Zentrale Observability:** Gebündelte Container-Logs (zstd-komprimiert, mit Retention) und Host-/Container-Metriken im Hub, optional exportierbar per Prometheus `/metrics` oder OTLP.

### Bewusste Nicht-Ziele
- **Kein Kubernetes / Swarm / Nomad:** PierWard verwaltet einzelne Container-Hosts auf Basis von Compose-Dateien, keine verteilten Orchestrierungs-Scheduler.
- **Kein synchrones Cluster-Dateisystem (Ceph, DRBD, GlusterFS):** Keine Echtzeit-Blockreplikation; Ausfallsicherheit wird bewusst schlank und ohne Split-Brain-Risiko über häufige inkrementelle Restic-Snapshots gelöst.
- **Kein vollständiger Ersatz für Grafana/Loki im Enterprise-Maßstab:** Eingebaute Logs & Metriken decken den Homelab- und KMU-Betrieb vollständig ab; für komplexe Dashboards stehen Prometheus/OTLP-Schnittstellen bereit.

---

## 2. Inhaltsverzeichnis

### Kern-Dokumentation
- [AGENTS.md](../AGENTS.md) — Verbindliche Arbeitsanweisung, Invarianten und Entwickler-Konventionen
- [Architektur & Datenmodell](architecture.md) — Systemtopologie, Komponenten, SQLite-Schema, Sicherheitsarchitektur
- [Entwicklungs- & Phasenplan](roadmap-and-plan.md) — Phasen 1–6 mit Arbeitspaketen, Abnahmekriterien und Risiken
- [Deployment, Installation & Self-Update](deployment.md) — Deployment-Matrix (Hub, Agent-Container, Proxy-Binary inkl. Windows), Token-Persistierung und Agent-Self-Update (Variante A)

### Schnittstellen-Spezifikationen (`interfaces/`)
- [Hub-Agent-Protokoll](interfaces/hub-agent-protocol.md) — Outbound-WSS, `Envelope`-Format, RPC/Streaming, Proxy-Agent-Routing, Offline-Puffer
- [Runtime-Adapter](interfaces/runtime-adapter.md) — `RuntimeAdapter`-Interface, Docker/Podman, Stack-Layout, Migration & Failover
- [Netzwerkverwaltung & IPAM](interfaces/networking.md) — `bridge`/`macvlan`/`ipvlan`, zentrales IPAM, `compose.pierward.yaml`-Overrides, Container-Assistent
- [Web-API](interfaces/web-api.md) — REST-Endpunkte (`/api/v1`), Fehlerformat, Auth und UI-WebSockets
- [Git & Secrets](interfaces/git-and-secrets.md) — Git-Verzeichnisbaum, `age`-Verschlüsselung, Auto-Commit, 1-Key-Recovery
- [Backups & Datenbanken](interfaces/backup-and-db.md) — Restic-Backends, Mountpoint-Check, DB-Dump-Presets, Retention, Restore
- [Automatische Image-Updates](interfaces/updates.md) — OCI-Registry-Digest-Check, Policies, Pre-Update-Backup, Rollback
- [Zentrale Logs & Metriken](interfaces/logs-and-metrics.md) — Log-Pipeline (`.log.zst`), SQLite-Metrik-Rollups, Retention, Prometheus/OTLP

---

## 3. Glossar

| Begriff | Bedeutung |
| :--- | :--- |
| **Hub** | Zentrale Control Plane von PierWard (Go-Backend + SQLite + eingebettete Svelte-UI). Verwaltet Konfiguration, Zeitpläne, Git-Sync, Logs und Metriken. |
| **Agent** | Schlanker Go-Prozess auf einem Docker-/Podman-Host. Baut eine ausgehende WSS-Verbindung zum Hub auf und führt Stack-, Backup-, Update- und Telemetry-Aufgaben lokal aus. |
| **Proxy-Agent** | Optionaler Relay-Dienst (Phase 6) in einem Brückennetzwerk, der ausgehende WSS-Verbindungen isolierter Agents entgegennimmt und Envelopes über eine eigene Verbindung zum Hub multiplext. |
| **Standalone-Modus** | Betriebsart des Hub, bei der ein lokaler Agent direkt mitläuft, um einen einzelnen Server ohne separates Setup zu verwalten. |
| **Stack** | Logische Anwendungseinheit aus einer `compose.yaml`, optionaler `.env.age` und Metadaten (`stack.yaml`). Im Hub nicht fest an einen Server gebunden. |
| **Envelope** | Einheitlicher JSON/zstd-Nachrichtenumschlag zwischen Hub, Proxy-Agent und Agent mit Routing-Headern (`source_id`, `target_id`, `correlation_id`). |
| **`age`-Master-Key** | Ein einzelner X25519-Schlüssel (`AGE-SECRET-KEY-1...`), mit dem alle verschlüsselten `.env.age`-Dateien und Restic-Zugangsdaten aus dem Git-Repo wiederhergestellt werden können. |
| **RPO / RTO** | *Recovery Point Objective* (maximaler Datenverlust bei Ausfall, entspricht dem Backup-Intervall) und *Recovery Time Objective* (Wiederherstellungszeit beim Failover). |
| **Retention** | Aufbewahrungs- und Löschregeln für Backups (GFS: täglich/wöchentlich/monatlich), Logfiles (Alter/Größe) und Metriken (Rohdaten → 5-Min.-Rollups). |
| **IPAM** | *IP Address Management* — zentrale Verwaltung von Netzwerken, IP-Pools und kollisionsfreien statischen IP-Zuweisungen pro Container/Service. |
| **`macvlan` / `ipvlan`** | Linux-Netzwerktreiber, um Containern eigene IP-Adressen direkt aus dem physischen LAN zuzuweisen (benötigt Rootful Docker oder Rootful Podman). |
| **`compose.pierward.yaml`** | Vom Hub automatisch generierte Compose-Override-Datei für Netzwerk-/IP-Zuweisungen und Labels, damit die manuelle `compose.yaml` unverändert bleibt. |
