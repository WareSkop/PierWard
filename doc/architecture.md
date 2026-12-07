# PierWard — Gesamtarchitektur & Datenmodell

Dieses Dokument beschreibt die Systemarchitektur, die Komponenten, das SQLite-Datenmodell, die Sicherheitsarchitektur sowie Querschnittsthemen wie Migration und Failover von **PierWard**.

---

## 1. Systemtopologie

PierWard folgt einer klaren Trennung zwischen **Control Plane (Hub)** und **Data Plane (Agent)**. Optional kann der Hub im **Standalone-Modus** mit einem lokal eingebetteten Agent auf demselben Host betrieben werden.

```mermaid
flowchart LR
    Browser["Browser / Admin"] -->|"HTTPS + WSS"| Hub["Hub (Go + Svelte UI)"]
    Hub -->|"SQLite (WAL)"| DB[("pierward.db")]
    Hub -->|"zstd Logfiles"| Logs[("data/logs/")]
    Hub -->|"Git + age Secrets"| GitRepo[("Git-Repository")]
    Hub -.->|"Optional: /metrics / OTLP"| ExtObs["Grafana / Alloy / Prometheus"]

    AgentA["Agent A (Docker)"] -->|"Outbound WSS"| Hub
    AgentB["Agent B (Podman rootless)"] -->|"Outbound WSS"| Hub

    subgraph IsolatedNet["Isoliertes Netzwerk (Phase 6)"]
        AgentC["Agent C (Docker)"]
        AgentD["Agent D (Podman)"]
    end

    AgentC -->|"Outbound WSS"| Proxy["Proxy-Agent (Relay)"]
    AgentD -->|"Outbound WSS"| Proxy
    Proxy -->|"Multiplexed WSS"| Hub

    AgentA -->|"restic (SFTP / REST / Mount)"| BackupStore[("Netzwerklaufwerk / Restic Repo")]
    AgentB -->|"restic (SFTP / REST / Mount)"| BackupStore
    AgentC -->|"restic"| BackupStore
```

### Design-Entscheidungen der Topologie
1. **Agent-initiierte Verbindungen:** Jeder Agent öffnet eine ausgehende `wss://`-Verbindung zum Hub. Auf Container-Hosts müssen keine eingehenden Ports freigegeben werden.
2. **Proxy-Fähigkeit ab Tag 1:** Da alle Nachrichten über ein routing-fähiges `Envelope`-Protokoll laufen ([Hub-Agent-Protokoll](interfaces/hub-agent-protocol.md)), lässt sich ein **Proxy-Agent** in Phase 6 transparent zwischen isolierte Agents und den Hub schalten.
3. **Direkter Backup-Pfad:** Restic-Datenströme laufen direkt vom Agent zum Backup-Ziel (SFTP, Restic REST-Server oder verifizierter Netzwerk-Mount), nicht als Flaschenhals über den Hub.

---

## 2. Komponenten & Verantwortlichkeiten

### 2.1 Hub (`cmd/hub`, `internal/hub`, `internal/gitstore`, `web/`)
Der Hub ist die zentrale Steuerungs- und Beobachtungseinheit:
- **HTTP/WSS-Server & Embedded UI:** Liefert die kompilierte Svelte-5-Web-UI (`go:embed`) aus und stellt die REST-/WebSocket-API unter `/api/v1` bereit ([Web-API](interfaces/web-api.md)).
- **Agent-Registry & Router:** Verwaltet verbundene Agents und Proxy-Agents, hält Routing-Tabellen und korreliert asynchrone RPC-Aufrufe über `correlation_id`.
- **State & SQLite (`modernc.org/sqlite`):** Speichert Agents, Stacks, Policies, Job-Verläufe, Audit-Events und downsampled Metriken ohne CGO-Abhängigkeit im WAL-Modus.
- **Scheduler:** Steuert zeitgesteuerte Backups, `restic check`/`prune`, Registry-Digest-Checks und Log-/Metrik-Retention.
- **Git- & Secret-Engine (`internal/gitstore`):** Synchronisiert Stack- und Policy-Konfigurationen automatisch mit einem Git-Repository und ver-/entschlüsselt Secrets per nativem `filippo.io/age` ([Git & Secrets](interfaces/git-and-secrets.md)).
- **Netzwerkverwaltung, IPAM & Override-Generator:** Verwaltet logische `bridge`-, `macvlan`- und `ipvlan`-Netzwerke mit kollisionsfreier IP-Vergabe und erzeugt deterministisch `compose.pierward.yaml` ([Netzwerkverwaltung & IPAM](interfaces/networking.md)).
- **Log- & Metrik-Store (`internal/telemetry`):** Empfängt komprimierte Log- und Metrik-Batches von Agents, schreibt tägliche `.log.zst`-Dateien, führt Rollups durch und bereinigt alte Daten automatisch ([Logs & Metriken](interfaces/logs-and-metrics.md)).
- **Alerting:** Sendet Benachrichtigungen (Webhook, Ntfy, Discord, E-Mail/SMTP) bei fehlgeschlagenen Backups, Healthcheck-Rollbacks oder getrennten Agents.

### 2.2 Agent (`cmd/agent`, `internal/runtime`, `internal/backup`, `internal/updater`, `internal/telemetry`)
Der Agent ist ein leichtgewichtiges Go-Binary (~15–30 MB RAM) auf jedem Container-Host:
- **WSS-Client & Offline-Puffer:** Hält die persistente Verbindung zum Hub (Reconnect mit Exponential Backoff + Jitter) und puffert Logs/Metriken größenbegrenzt im lokalen Ringpuffer.
- **Runtime-Adapter (`internal/runtime`):** Kapselt Docker- und Podman-Sockets (Rootful & Rootless) sowie `docker compose` / `podman compose` ([Runtime-Adapter](interfaces/runtime-adapter.md)).
- **Backup- & DB-Hook-Runner (`internal/backup`):** Führt Mountpoint-Checks, konsistente DB-Dumps (oder geordnete Cold-Stops) und `restic`-Operationen aus ([Backups & Datenbanken](interfaces/backup-and-db.md)).
- **Registry-Checker (`internal/updater`):** Prüft OCI-Manifest-Digests gegen lokale `RepoDigests`, zieht Updates, verifiziert Healthchecks und führt bei Bedarf ein Rollback durch ([Image-Updates](interfaces/updates.md)).
- **Telemetry-Collector (`internal/telemetry`):** Streamt Container-Logs (`/logs`) sowie Container- (`/stats`) und Host-Metriken (`gopsutil`) gebatcht und zstd-komprimiert an den Hub.

### 2.3 Proxy-Agent (`cmd/proxy`, Phase 6)
- Empfängt ausgehende `wss://`-Verbindungen von Agents in abgeschotteten Teilnetzen (z. B. VLAN/DMZ ohne direkten Zugriff auf den Hub).
- Multiplext Envelopes anhand von `target_id` / `source_id` über eine eigene ausgehende Verbindung zum Hub.
- Prüft keine Klartext-Payloads und hält keine langfristigen Secrets — Agents authentifizieren sich Ende-zu-Ende am Hub.

### 2.4 Standalone-Modus
- Wird der Hub mit `--standalone` (oder Konfig-Flag `hub.standalone: true`) gestartet, läuft ein lokaler Agent im selben Prozess (über einen In-Memory-Channel-Transport des `Envelope`-Interfaces) oder per Loopback. Die gesamte Architektur und alle APIs bleiben identisch, sodass später jederzeit externe Agents ergänzt werden können.

---

## 3. Geplante Paketstruktur

```text
internal/
├── protocol/   # Envelope, Codec (JSON/zstd), Message-Typen, Token/mTLS-Auth
├── runtime/    # RuntimeAdapter, Docker/Podman Socket Client, Compose Runner, Port-Scan
├── backup/     # Restic CLI Wrapper, Mountpoint-Validator, DB-Dump-Presets, Lock-Handling
├── gitstore/   # Git CLI / go-git Sync, age Encrypt/Decrypt, Pre-Commit-Secret-Guard
├── updater/    # OCI Distribution Client, SemVer/Tag-Filter, Healthcheck & Rollback
├── telemetry/  # Log/Stats Collector, Offline Ringbuffer, zstd Log-Store, Rollup, OTLP/Prom
└── hub/        # SQLite Migrations & Repositories, Scheduler, Migration/Failover Orchestrator, API
```

---

## 4. Kern-Datenmodell (SQLite, WAL-Modus)

Alle persistenten Metadaten im Hub liegen in SQLite (`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;`).

| Tabelle | Zweck & Schlüsselfelder |
| :--- | :--- |
| `users` | Web-UI-Benutzer (`id`, `username`, `password_hash` Argon2id, `role`, `created_at`) |
| `agents` | Registrierte Hosts (`id`, `name`, `status`, `os`, `arch`, `runtime_type`, `rootless`, `proxy_agent_id`, `token_hash`, `last_seen_at`, `capabilities_json`) |
| `stacks` | Host-unabhängige Stack-Definitionen (`id`, `name`, `compose_yaml`, `env_age_blob`, `stack_meta_yaml`, `git_commit_sha`, `updated_at`) |
| `stack_deployments` | Aktuelle Zuordnung eines Stacks zu einem Agent (`id`, `stack_id`, `agent_id`, `deploy_path`, `state`, `last_deployed_at`, `portability_warnings_json`) |
| `networks` | Logische Netzwerke (`id`, `name`, `driver`, `subnet`, `gateway`, `ip_range`, `vlan_id`, `internal`, `agent_bindings_json`) |
| `ip_allocations` | Zentrale IPAM-Zuweisungen (`id`, `network_id`, `stack_id`, `service_name`, `ipv4_address`, `mac_address`, `UNIQUE(network_id, ipv4_address)`) |
| `backup_targets` | Restic-Ziele (`id`, `name`, `type` [`sftp`\|`rest`\|`local`\|`smb`\|`nfs`], `uri`, `marker_file`, `credentials_age_blob`, `created_at`) |
| `backup_policies` | Regeln pro Stack (`id`, `stack_id`, `target_id`, `schedule_cron`, `strategy_overrides_json`, `excludes_json`, `keep_daily`, `keep_weekly`, `keep_monthly`, `enabled`) |
| `backup_runs` | Verlauf aller Läufe (`id`, `policy_id`, `stack_id`, `agent_id`, `trigger` [`scheduled`\|`manual`\|`pre_update`\|`migration`], `status`, `snapshot_id`, `bytes_added`, `duration_ms`, `error_message`, `started_at`, `finished_at`) |
| `update_policies` | Update-Regeln pro Stack (`id`, `stack_id`, `mode` [`off`\|`notify`\|`auto`], `image_delivery` [`agent_pull`\|`hub_push`], `schedule_cron`, `tag_filter`, `pre_update_backup`, `healthcheck_timeout_sec`, `auto_rollback`, `exclude_services_json`) |
| `registries` | Zentrale OCI-Registry-Zugangsdaten im Hub (`id`, `name`, `registry_host`, `username`, `secret_age_blob`, `plain_http`, `insecure_skip_tls`, `created_at`, `updated_at`) |
| `update_events` | Erkannte/ausgeführte Updates (`id`, `stack_id`, `service_name`, `image_ref`, `old_digest`, `new_digest`, `status` [`available`\|`updated`\|`rolled_back`\|`failed`], `created_at`) |
| `metric_samples_raw` | Rohmetriken (Default 24 h Retention): `ts`, `agent_id`, `container_id` (leer = Host), `cpu_pct`, `mem_bytes`, `net_rx`, `net_tx`, `blk_read`, `blk_write`, `disk_used` |
| `metric_samples_rollup` | 5-Minuten-Rollups (`ts_bucket`, `agent_id`, `container_id`, `cpu_avg`, `cpu_max`, `mem_avg`, `mem_max`, `net_rx_rate`, `net_tx_rate`, `disk_used`) |
| `log_retention_policies` | Löschregeln für Logs (`id`, `scope` [`global`\|`stack`], `stack_id`, `max_age_days`, `max_size_mb`) |
| `audit_events` | Nachvollziehbarkeit sicherheitsrelevanter Aktionen (`id`, `actor`, `action`, `resource`, `details_json`, `created_at`) |

---

## 5. Sicherheitsarchitektur

- **Transport-Sicherheit:** Ausschließlich TLS 1.3 / HTTPS und WSS. Agents authentifizieren sich beim Enrollment über einmalige zeitbegrenzte Enrollment-Tokens und erhalten anschließend ein langlebiges Agent-Token (optional zusätzlich mTLS-Client-Zertifikate).
- **Web-UI-Authentifizierung:** Passwörter mit Argon2id, Sessions über signierte `HttpOnly; SameSite=Strict`-Cookies (oder kurzlebige Bearer-Tokens für API/CLI-Aufrufe).
- **Secret-Lifecycle:**
  1. Nutzer pflegt `.env` oder Restic-Zugangsdaten in der Web-UI.
  2. Hub verschlüsselt die Secrets sofort mit dem `age`-Public-Key (`age1...`) für die Ablage im Git und in SQLite.
  3. Zur Laufzeit (z. B. beim Deploy oder Backup) entschlüsselt der Hub (oder bei lokal hinterlegtem Key der Agent) die Daten im Arbeitsspeicher und überträgt sie ausschließlich über den verschlüsselten WSS-Kanal.
  4. Auf dem Agent existiert die entschlüsselte `.env` nur im Stack-Verzeichnis mit `0600` (sofern Docker/Podman Compose sie benötigt); sie wird niemals ins Git zurückgeschrieben.
- **Least-Privilege:** Unterstützung für **Rootless Podman** ohne Root-Rechte auf dem Host; Agent-Prozess benötigt lediglich Zugriff auf den jeweiligen Container-Socket und das konfigurierte `STACKS_DIR`.

---

## 6. Querschnittsthemen: Migration, Failover & Resilienz

- **Geplante Migration (`Server A → Server B`):** Da Stacks logisch nicht an Server gebunden sind, orchestriert der Hub eine 5-stufige Sequenz (Pre-Flight-Checks auf Ziel-Agent → Stop + Abschluss-Backup auf A → Config-Deploy auf B → Restic-Restore auf B → Start + Healthcheck auf B → optionaler Post-Migration-Webhook → Deaktivierung auf A). Details siehe [Runtime-Adapter](interfaces/runtime-adapter.md).
- **1-Klick-Failover bei Totalausfall von Server A:** Hub deployt die Stack-Konfig aus Git auf Server B, spielt den letzten Restic-Snapshot vom gemeinsamen Netzwerk-Backup-Ziel ein und startet den Stack. Kein komplexer Cluster-Storage, kein Split-Brain.
- **Verbindungsabbruch Hub ↔ Agent:** Laufende Container und geplante/begonnene Backups arbeiten weiter; Logs und Metriken landen im größenbegrenzten Ringpuffer des Agents und werden beim Reconnect nachgeliefert.
