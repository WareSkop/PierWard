# AGENTS.md — Verbindliche Arbeitsanweisung für PierWard

Dieses Dokument ist der zentrale Einstiegspunkt für alle AI-Agents und Entwickler, die an **PierWard** arbeiten. Es definiert die Kernprinzipien, Architektur-Invarianten, geplante Code-Struktur, Entwicklungsregeln sowie die vollständige Dokumentations-Landkarte.

---

## 1. Projektübersicht & Kernprinzipien

**PierWard** ist eine schlanke, ressourcenschonende Plattform zur Verwaltung von **Docker-** und **Podman-Stacks** (ähnlich zu Dockge), erweitert um:
- **Hub & Agent-Architektur** mit optionalem Standalone-Modus und späterem **Proxy-/Relay-Agent** für isolierte Netze,
- **Git-Versionierung** aller Stack- und Konfigurationsdateien inkl. **`age`-verschlüsselter Secrets** (`.env.age`) für 1-Key-Disaster-Recovery,
- **Restic-Backups** mit konsistenten **Datenbank-Dump-Hooks** (PostgreSQL, MySQL/MariaDB, SQLite, MongoDB, Redis) oder koordiniertem Cold-Backup,
- **Automatische Image-Updates** per OCI-Registry-Digest-Check inkl. Pre-Update-Backup und Healthcheck-Rollback,
- **Zentrale Log- & Metrik-Verwaltung** im Hub mit konfigurierbarer Auto-Retention sowie optionaler Prometheus/OTLP-Anbindung,
- **Portabilität** für geplante Stack-Migrationen (`Server A → Server B`) und 1-Klick-Snapshot-Failover.

### Leitprinzipien
1. **Schlank & Single-Binary:** Go (`1.23+`) für Hub, Agent und (später) Proxy-Agent; Svelte 5 Web-UI per `go:embed` direkt im Hub-Binary eingebettet. Keine schweren Laufzeit-Abhängigkeiten auf Container-Hosts.
2. **Sicherheit vor Komfort:** Keine offenen Ports auf Zielservern, keine Klartext-Secrets im Git oder in Logs, keine Heißkopien aktiver Datenbank-Dateien.
3. **Host-Unabhängigkeit:** Stacks gehören logisch nicht hart zu einem Host, sondern tragen nur eine Referenz auf `agent_id`.

---

## 2. Verbindliche Architektur-Invarianten (NIEMALS brechen)

Jede Implementierung, Änderung oder Erweiterung muss folgende Invarianten einhalten:

1. **Outbound-Only-Verbindungen:** Agents (und später Proxy-Agents) bauen **immer** eine ausgehende `wss://`-Verbindung zum Hub auf. Der Hub öffnet niemals aktive TCP-Verbindungen zu einem Agent.
2. **Routing-fähiges Envelope-Protokoll:** Alle Nachrichten zwischen Hub, Proxy-Agent und Agent verwenden das einheitliche `Envelope`-Format (`source_id`, `target_id`, `correlation_id`, `hop_count`, `type`, `payload`). Direkte, nicht-routingfähige Spezialprotokolle sind verboten.
3. **Keine Klartext-Secrets in Git oder Logs:** `.env`-Dateien, Restic-Passwörter, Registry-Tokens und Webhook-Secrets dürfen **niemals** unverschlüsselt ins Git-Repository oder in Log-Ausgaben gelangen. Für Git wird ausschließlich natives `filippo.io/age` (`.env.age`, `secrets.age`) verwendet; der `age`-Private-Key wird niemals im Git gespeichert.
4. **Keine heißen Datenbank-File-Backups:** Datenbank-Volumes dürfen niemals im laufenden Betrieb ohne konsistenten Dump-Hook (`pg_dump`/`pg_dumpall`, `mariadb-dump`/`mysqldump`, `sqlite3 .backup`, `mongodump`, `redis-cli BGSAVE`) oder koordinierten Cold-Stop (`stop` von App → DB) gesichert werden.
5. **Keine doppelte Kompression vor Restic:** Datenbank-Dumps werden **unkomprimiert** an Restic übergeben, um Deduplizierung und Restic-eigene `zstd`-Kompression nicht zu zerstören.
6. **Mountpoint-Pflichtprüfung bei lokalen/Netzwerk-Mounts:** Vor jedem Restic-Lauf auf ein `local`-, `smb`- oder `nfs`-Ziel muss geprüft werden, ob der Zielpfad ein aktiver Mountpoint ist (und ggf. die Marker-Datei `.pierward-backup-target` existiert). Bei Fehlschlag harter Abbruch — niemals die lokale Root-Disk vollschreiben.
7. **Portabilität von Stacks:** Stack-Definitionen nutzen relative Bind-Mounts (`./data/...`) oder Named Volumes. Absolute Host-Pfade lösen mindestens eine Lint-Warnung in der UI aus.
8. **Compose-Override statt Zerstörung von `compose.yaml` & zentrales IPAM:** Die vom Benutzer gepflegte `compose.yaml` wird niemals maschinell umgeschrieben. Hub-generierte Netzwerk-, IP- und Label-Erweiterungen werden deterministisch in `compose.pierward.yaml` erzeugt und beim Deploy über `-f compose.yaml -f compose.pierward.yaml` angewendet. Statische IP-Adressen für verwaltete Netze werden ausschließlich kollisionsfrei über das zentrale Hub-IPAM vergeben.
9. **Schnittstellen-First-Regel:** Jede Änderung an API-Endpunkten, WebSocket-Nachrichten, DB-Tabellen, Git-Layout, Backup-Labels oder Policy-Schemas muss **zuerst** im entsprechenden Dokument unter `doc/interfaces/` nachgezogen werden, bevor Code geändert wird.
10. **Dokumentations-Aktualitätspflicht (Living Documentation):** Sobald sich Funktionen, APIs, WebSocket-/Envelope-Nachrichten, CLI-Flags, Konfigurationsformate, Datenmodelle, Architektur, Deployment-/Update-Abläufe oder die Projektstruktur ändern, **muss** die betroffene Dokumentation (`AGENTS.md`, `doc/README.md`, `doc/architecture.md`, `doc/roadmap-and-plan.md`, `doc/interfaces/*.md`) **immer im selben Arbeitsschritt** mitangepasst werden. Eine Aufgabe gilt erst dann als abgeschlossen, wenn Code und Dokumentation vollständig synchron und aktuell sind.
11. **Crash-Freiheit & Defensives Fehlerhandling:** Alle externen Eingaben, Dateisystem-, Git-, DB-, Netzwerk- und JSON-/YAML-Operationen müssen vollständig validiert und abgefangen werden. HTTP-Handler und Hintergrund-Goroutinen laufen mit Panic-Recovery, sodass unerwartete Fehler oder korrupte Daten niemals zum Absturz von Hub oder Agent führen.
12. **Strukturiertes Multi-Level-Logging & Logfiles:** Hub und Agent nutzen `internal/logging` (`log/slog`) mit einstellbaren Detailstufen (`debug`, `info`, `warn`, `error`), rotierenden Logfiles (`0600`) und automatischem Secret-Redactor.
13. **Versionierung & Git-Tags (`MAJOR.MINOR.PATCH`):**
   - Die Startversion beginnt mit `0.1.0` (Git-Tag `v0.1.0`).
   - **Bei jedem regulären Commit** muss die 3. Stelle (`PATCH`) um `1` erhöht werden (z. B. `0.2.0` → `0.2.1`), in `VERSION` sowie den Versionskonstanten (`HubVersion` in `internal/hub/api.go`, `AgentVersion` in `internal/agent/agent.go`, `ProxyVersion` in `internal/proxy/proxy.go`, `web/package.json`, `web/src/App.svelte`) synchron nachgezogen und mit dem Git-Tag `vX.Y.Z` versehen werden.
   - **Immer wenn eine neue Version angefordert wird**, wird die 3. Stelle (`PATCH`) auf `0` zurückgesetzt und die 2. Stelle (`MINOR`) um `1` erhöht (z. B. `0.2.x` → `0.3.0`), in allen genannten Dateien synchron aktualisiert, committet und als Git-Tag `vX.Y.0` erstellt.

---

## 3. Geplante Repository-Struktur

```text
pierward/
├── AGENTS.md                       # Diese Datei (verbindlicher Einstiegspunkt)
├── VERSION                         # Aktuelle Semantic-Version (MAJOR.MINOR.PATCH)
├── go.mod                          # Go-Modul (Go 1.23+)
├── Makefile / Taskfile.yml         # Build-, Test-, Release- und Docker-Tasks
├── Dockerfile.hub                  # Multi-Stage-Image für den Hub (inkl. UI-Build)
├── Dockerfile.agent                # Multi-Stage-Image für den Container-Agent
├── deploy/                         # Compose-Dateien, install.sh, systemd-Units und Windows-Setup (deploy/windows/)
├── cmd/
│   ├── hub/                        # Hub-Binary (Control Plane + embedded Web-UI)
│   ├── agent/                      # Agent-Binary (Docker/Podman, Backup, Telemetry, Self-Update)
│   └── proxy/                      # Proxy-/Relay-Agent für isolierte Netze (inkl. Windows-Service)
├── internal/
│   ├── agent/                      # Agent-Laufzeit, WSS-Reconnect, RPC-Dispatcher
│   ├── logging/                    # Multi-Level-Logging (slog), Rotation, Secret-Redactor, Panic-Recovery
│   ├── protocol/                   # Envelope, Codec (JSON/zstd), Message-Typen, Auth
│   ├── proxy/                      # Proxy-/Relay-Routing (Envelope-Forwarding, Hop-Limit, Reject-Handling)
│   ├── runtime/                    # RuntimeAdapter + Docker/Podman & Compose Wrapper
│   ├── backup/                     # Restic-Wrapper, Mount-Checks, DB-Dump-Hooks
│   ├── gitstore/                   # Git-Sync-Engine, age-Verschlüsselung & Recovery
│   ├── updater/                    # OCI-Registry-Digest-Check, Policies, Rollback & Agent Self-Update
│   ├── telemetry/                  # zstd-LogStore, Ringpuffer, Host-/Container-Metriken, Prometheus/OTLP
│   └── hub/                        # SQLite-Store, Scheduler, REST/WS-API, Migration, Alerts
├── web/                            # Svelte 5 + TypeScript + Vite + Tailwind CSS
│   └── dist/                       # Gebaute Assets (per go:embed in cmd/hub eingebettet)
└── doc/                            # Gesamte Architektur- & Schnittstellendokumentation
    ├── README.md
    ├── architecture.md
    ├── roadmap-and-plan.md
    ├── deployment.md
    └── interfaces/
        ├── hub-agent-protocol.md
        ├── runtime-adapter.md
        ├── networking.md
        ├── web-api.md
        ├── git-and-secrets.md
        ├── backup-and-db.md
        ├── updates.md
        └── logs-and-metrics.md
```

---

## 4. Entwicklungs- & Code-Konventionen

- **Sprache:** Dokumentation auf Englisch (`README.md`, `doc/`); Code, Bezeichner, Kommentare (soweit technisch), API-Pfade, JSON-/YAML-Felder und Go-Interfaces ebenfalls auf Englisch. **Alle benutzersichtbaren Texte in der gesamten Anwendung** (Web-UI-Labels, Überschriften, Beschreibungen, Tooltips, Platzhalter, Meldungen, Backend-API-Fehlermeldungen, Linter-/Migrations-/Adopt-Hinweise sowie Benachrichtigungen) **müssen immer auf Englisch geschrieben werden.**
- **Go-Standards:**
  - Saubere Fehlerpropagation mit Kontext (`fmt.Errorf("...: %w", err)`), keine stillen Fehler-Drops.
  - `context.Context` als erster Parameter für alle I/O-, Netzwerk-, Subprozess- und DB-Operationen; strikte Timeouts für externe Befehle (`docker`, `podman`, `restic`, `git`).
  - Reine Go-Abhängigkeiten bevorzugen (z. B. `modernc.org/sqlite` ohne CGO, `filippo.io/age` nativ), damit Cross-Compilation (`linux/amd64`, `linux/arm64`) reibungslos bleibt.
  - Externe Prozesse immer über `exec.CommandContext` mit Argument-Slices aufrufen (keine Shell-Interpolation `sh -c` mit Benutzereingaben, um Command Injection auszuschließen).
- **Tests & Verifikation:**
  - **Jede exportierte und kritische interne Funktion muss getestet werden** — inklusive Fehlerpfaden, Grenzfällen, ungültigen/korrupten Eingaben, Konflikten und Panic-Recovery, damit die Software in keinem Zustand abstürzt.
  - Jedes `internal/*`-Paket benötigt umfassende Unit-Tests (mit Mocks/Fakes für Sockets, Registry und Subprozesse) sowie Race-Detector-Läufe (`go test -race ./...`, sofern CGO verfügbar).
  - Für `internal/protocol` und `internal/gitstore` sind Roundtrip-Tests (Serialize/Deserialize, Encrypt/Decrypt) sowie End-to-End-Tests gegen ein echtes lokales Git-Repository Pflicht.
- **Security-Checkliste:**
  - `.env`-Dateien auf dem Agent nur mit Dateirechten `0600` schreiben.
  - Web-UI nutzt HttpOnly/SameSite-Cookies oder kurzlebige Bearer-Tokens; Passwörter werden mit Argon2id gehasht.
  - Alle JSON-Logs und Fehlerantworten durchlaufen einen Secret-Redactor, damit niemals Tokens oder DB-Passwörter geleakt werden.

---

## 5. Dokumentations-Landkarte

Vor Beginn einer Aufgabe im jeweiligen Bereich **müssen** die zugehörigen Dokumente gelesen **und bei jeder Änderung am jeweiligen Bereich zwingend sofort aktualisiert werden**, damit die Dokumentation dauerhaft aktuell bleibt:

| Bereich / Thema | Dokument | Wann lesen / aktualisieren? |
| :--- | :--- | :--- |
| Projektüberblick & Glossar | [doc/README.md](doc/README.md) | Einstieg für neue Entwickler/Agents, neue Fachbegriffe |
| Gesamtarchitektur & Datenmodell | [doc/architecture.md](doc/architecture.md) | Änderungen an Komponenten, Topologie, SQLite-Schema, Security |
| Phasenplan & Arbeitspakete | [doc/roadmap-and-plan.md](doc/roadmap-and-plan.md) | Planung, Reihenfolge und Abnahmekriterien der Phasen 1–6 |
| Deployment, Installation & Self-Update | [doc/deployment.md](doc/deployment.md) | Ziel-Deployment (Hub, Agent-Container, Proxy-Binary inkl. Windows), Token-Persistierung, Self-Update (Variante A) |
| Hub ↔ Agent ↔ Proxy Protokoll | [doc/interfaces/hub-agent-protocol.md](doc/interfaces/hub-agent-protocol.md) | Änderungen an WSS-Verbindung, `Envelope`, RPC-/Stream-Typen, Proxy |
| Docker/Podman Runtime & Migration | [doc/interfaces/runtime-adapter.md](doc/interfaces/runtime-adapter.md) | `RuntimeAdapter`, Rootless Podman, Stack-Layout, Migration/Failover |
| Netzwerkverwaltung, IPAM & Overrides | [doc/interfaces/networking.md](doc/interfaces/networking.md) | `bridge`/`macvlan`/`ipvlan`, IPAM, `compose.pierward.yaml`, `docker run`-Konverter |
| Web-UI REST- & WS-API | [doc/interfaces/web-api.md](doc/interfaces/web-api.md) | Neue/geänderte HTTP-Endpunkte, Fehlerformat, UI-WebSockets |
| Git-Sync & `age`-Secrets | [doc/interfaces/git-and-secrets.md](doc/interfaces/git-and-secrets.md) | Git-Repo-Struktur, `.env.age`, Key-Handling, 1-Key-Recovery |
| Restic-Backups & DB-Konsistenz | [doc/interfaces/backup-and-db.md](doc/interfaces/backup-and-db.md) | Backup-Ziele, Mount-Check, DB-Dump-Presets, Retention, Restore |
| Automatische Image-Updates | [doc/interfaces/updates.md](doc/interfaces/updates.md) | OCI-Digest-Check, Update-Policies, Healthcheck-Rollback |
| Zentrale Logs & Metriken | [doc/interfaces/logs-and-metrics.md](doc/interfaces/logs-and-metrics.md) | Log-Streaming, `.log.zst`, Retention, SQLite-Rollups, Prometheus/OTLP |
