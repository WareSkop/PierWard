# Schnittstelle: Web-API (REST & WebSockets)

Dieses Dokument definiert die HTTP- und WebSocket-Schnittstelle zwischen der eingebetteten Svelte-Web-UI (sowie optionalen CLI-/Skript-Clients) und dem **Hub** (`internal/hub`).

---

## 1. Allgemeine Konventionen

- **Basis-Pfad:** `/api/v1`
- **Content-Type:** `application/json; charset=utf-8`
- **Authentifizierung:**
  - Web-UI: `HttpOnly; Secure; SameSite=Strict` Session-Cookie (`pierward_session`).
  - API-/Webhook-Clients: `Authorization: Bearer <api_token>`.
- **Einheitliches Fehlerformat:**

```json
{
  "error": {
    "code": "PORT_CONFLICT",
    "message": "Port 8080 ist auf Agent homeserver-02 bereits belegt.",
    "details": {
      "port": 8080,
      "occupied_by": "traefik"
    }
  }
}
```

---

## 2. REST-Endpunkte

### 2.1 Authentifizierung & Setup
| Methode | Pfad | Beschreibung |
| :--- | :--- | :--- |
| `GET` | `/api/v1/health` | Liveness/Readiness (keine Auth; liefert Version & Setup-Status) |
| `POST` | `/api/v1/auth/setup` | Ersteinrichtung des Admin-Users (nur wenn `users` leer ist) |
| `POST` | `/api/v1/auth/login` | Login mit Benutzername & Passwort; setzt Session-Cookie |
| `POST` | `/api/v1/auth/logout` | Session invalidieren |
| `GET` | `/api/v1/auth/me` | Aktuell angemeldeter User & Rolle |

### 2.2 Agents
| Methode | Pfad | Beschreibung |
| :--- | :--- | :--- |
| `GET` | `/api/v1/agents` | Liste aller Agents (Status, Runtime, Arch, Proxy-Zuordnung, letzte Host-Metrik) |
| `POST` | `/api/v1/agents/enroll-token` | Erzeugt zeitbegrenztes Enrollment-Token + Startbefehle (`docker_command`, `compose_yaml`, `binary_command`, `proxy_command`, optional `proxy_docker_command` bei `proxy_url`) |
| `GET` | `/api/v1/agents/{id}` | Detailansicht inkl. Capabilities & belegten Ports |
| `PATCH` | `/api/v1/agents/{id}` | Name, Labels oder Proxy-Zuordnung aktualisieren |
| `POST` | `/api/v1/agents/{id}/self-update` | Löst ein Agent- oder Proxy-Self-Update aus (Details siehe [Deployment & Self-Update](../deployment.md)) |
| `DELETE` | `/api/v1/agents/{id}` | Agent deregistrieren |

### 2.3 Stacks & Container
| Methode | Pfad | Beschreibung |
| :--- | :--- | :--- |
| `GET` | `/api/v1/stacks` | Alle Stacks inkl. Ziel-Agent, Status, Update-Badge & Backup-Status |
| `POST` | `/api/v1/stacks` | Neuen Stack anlegen (`name`, `agent_id`, `compose_yaml`, `env_plaintext`) + Git-Commit |
| `GET` | `/api/v1/stacks/{id}` | Stack-Details inkl. entschlüsselter `.env` (nur für berechtigte UI-Session) & Linter-Warnungen |
| `PUT` | `/api/v1/stacks/{id}` | Compose/Env aktualisieren (verschlüsselt `.env` mit `age`, committet ins Git) |
| `DELETE` | `/api/v1/stacks/{id}` | Stack entfernen (optional `remove_volumes`) |
| `POST` | `/api/v1/stacks/{id}/deploy` | Stack auf zugeordnetem Agent ausrollen / neu starten |
| `POST` | `/api/v1/stacks/{id}/stop` | Stack stoppen |
| `POST` | `/api/v1/stacks/{id}/restart` | Stack neu starten |
| `POST` | `/api/v1/stacks/{id}/migrate` | Geplante Migration auf `{ "target_agent_id": "...", "dry_run": true\|false }` |
| `POST` | `/api/v1/stacks/{id}/failover` | 1-Klick-Failover `{ "target_agent_id": "...", "snapshot_id": "latest" }` |
| `GET` | `/api/v1/agents/{id}/containers` | Container-Liste des Agents |
| `POST` | `/api/v1/agents/{id}/containers/{cid}/action` | `{ "action": "start\|stop\|restart" }` |
| `GET` | `/api/v1/agents/{id}/containers/{cid}/inspect` | Vollständige Inspect-Informationen |
| `GET` | `/api/v1/agents/{id}/images` | Alle lokal auf dem Agent vorhandenen Container-Images auflisten |
| `POST` | `/api/v1/agents/{id}/images/check-updates` | Hub prüft alle lokalen Images des Agents gegen die OCI-Registry auf Updates |
| `POST` | `/api/v1/agents/{id}/images/push` | Hub lädt `{ "image_ref": "..." }` (oder `image_refs`) aus der Registry und pusht es (auch via Proxy) auf den Agent |
| `POST` | `/api/v1/agents/{id}/images/load` | Streaming-Upload eines Image-Archivs (`.tar`, `.tar.gz`, `.tgz`, `.tar.zst` via `multipart/form-data` oder Binary-Body) zum Laden in Docker/Podman |
| `DELETE` | `/api/v1/agents/{id}/images/{imageId}` | Lokales Image auf dem Agent entfernen (optional `?force=true`) |

### 2.4 Git & Secrets (`age`)
| Methode | Pfad | Beschreibung |
| :--- | :--- | :--- |
| `GET` | `/api/v1/git/config` | Git-Remote, Branch, Sync-Status, letzter Commit |
| `PUT` | `/api/v1/git/config` | Remote-URL, Auth (SSH-Key/PAT), Auto-Push-Einstellungen speichern |
| `POST` | `/api/v1/git/sync` | Manuellen Pull/Push auslösen |
| `GET` | `/api/v1/git/history` | Commit-Verlauf (optional gefiltert nach `?stack=...&limit=...`) |
| `GET` | `/api/v1/git/diff` | Liefert den formatierten Commit-Diff für `?sha=<commit_sha>` |
| `POST` | `/api/v1/git/rollback` | `{ "commit_sha": "...", "stack_name": "..." }` |
| `GET` | `/api/v1/secrets/key-status` | Prüft, ob `age`-Public-Key und/oder Private-Key im Hub hinterlegt sind |
| `POST` | `/api/v1/secrets/generate-key` | Erzeugt neues `age`-Schlüsselpaar (zeigt Private Key **einmalig** zur Sicherung) |
| `POST` | `/api/v1/secrets/import-key` | Importiert/entsperrt `age`-Key im RAM oder persistiert ihn geschützt (`0600`) |
| `POST` | `/api/v1/secrets/recover` | 1-Key-Disaster-Recovery mit `{ "git_url": "...", "age_private_key": "..." }` |

### 2.5 Backups & Restore
| Methode | Pfad | Beschreibung |
| :--- | :--- | :--- |
| `GET` | `/api/v1/backup/targets` | Konfigurierte Restic-Ziele (Secrets maskiert) |
| `POST` / `PUT` / `DELETE` | `/api/v1/backup/targets[/{id}]` | Backup-Ziel anlegen, bearbeiten, löschen |
| `POST` | `/api/v1/backup/targets/{id}/test` | Verbindungstest & Mountpoint-/Repo-Check |
| `GET` / `POST` / `PUT` / `DELETE` | `/api/v1/backup/policies[/{id}]` | Backup- & DB-Strategie-Policies pro Stack verwalten |
| `GET` | `/api/v1/backup/runs` | Historie aller Backup-Läufe (Filter: `stack_id`, `status`) |
| `POST` | `/api/v1/backup/run-now` | Sofortiges Backup `{ "stack_id": "...", "policy_id": "..." }` |
| `GET` | `/api/v1/backup/snapshots` | Snapshots für `?target_id=...&stack_id=...` |
| `POST` | `/api/v1/backup/restore` | Restore `{ "agent_id": "...", "target_id": "...", "snapshot_id": "...", "target_path": "..." }` |
| `POST` | `/api/v1/backup/maintenance` | Wartungsaktion (`forget`, `check`, `unlock`) auf einem Target über einen Agent |

### 2.6 Image-Updates & OCI-Registries
| Methode | Pfad | Beschreibung |
| :--- | :--- | :--- |
| `GET` / `PUT` | `/api/v1/updates/policies[/{stackId}]` | Update-Policy (`off`\|`notify`\|`auto`, `image_delivery`: `agent_pull`\|`hub_push`, Cron, Rollback, Excludes) |
| `POST` | `/api/v1/updates/check` | Sofortigen Registry-Digest-Check auslösen (optional pro Stack; bei `hub_push` direkt vom Hub aus) |
| `POST` | `/api/v1/updates/apply` | Verfügbares Update anwenden `{ "stack_id": "...", "services": [...] }` (bei `hub_push` inkl. Image-Push vom Hub) |
| `GET` | `/api/v1/updates/history` | Verlauf durchgeführter Updates & Rollbacks |
| `GET` / `POST` / `PUT` / `DELETE` | `/api/v1/registries[/{id}]` | OCI-Registry-Zugangsdaten im Hub verwalten (Secrets mit `age` verschlüsselt, in Antworten maskiert) |
| `POST` | `/api/v1/registries/{id}/test` | Verbindung und Authentifizierung einer Registry vom Hub aus prüfen |
| `GET` / `HEAD` | `/v2/` | OCI Distribution v2 Ping (`Docker-Distribution-Api-Version: registry/2.0`), auch über Proxy-Agent getunnelt |
| `GET` / `HEAD` | `/v2/{repo...}/manifests/{ref}` | Read-only Pull-Through Manifest-Proxy (Alias `pierward-agent` auf `PIERWARD_AGENT_IMAGE`; Modi: `agent-only`, `auth`, `open`, `off`) |
| `GET` / `HEAD` | `/v2/{repo...}/blobs/{digest}` | Read-only Pull-Through Blob-Streaming aus der Upstream-Registry (inkl. Hub-Registry-Credentials; Enrollment-Tokens werden dabei nicht verbraucht) |

### 2.7 Logs, Metriken & Benachrichtigungen
| Methode | Pfad | Beschreibung |
| :--- | :--- | :--- |
| `GET` | `/api/v1/logs/query` | Log-Suche (`agent_id`, `stack`, `container`, `from`, `to`, `search`, `stream`, `limit`) |
| `GET` | `/api/v1/logs/download` | Download entpackter Logfiles im Plain-Text-Format für einen Filterbereich |
| `GET` / `PUT` | `/api/v1/logs/retention` | Globale (`*`) und Agent-spezifische Log-Retention (`max_age_days`, `max_size_mb`) |
| `POST` | `/api/v1/logs/retention/run` | Löst einen sofortigen Log-Retention-Lauf aus und liefert gelöschte Dateien/Bytes |
| `GET` | `/api/v1/metrics/host/{agentId}` | Zeitreihen für Host-CPU, RAM, Disk (`from`, `to`, `resolution`) |
| `GET` | `/api/v1/metrics/container/{agentId}/{cid}` | Zeitreihen für Container-CPU, RAM, Net, Block-I/O |
| `GET` | `/metrics` | Optionaler Prometheus-Scrape-Endpoint (konfigurierbar) |
| `GET` / `POST` / `DELETE` | `/api/v1/notifications/channels[/{id}]` | Alert-Kanäle (Webhook, Ntfy, Discord, SMTP) |
| `POST` | `/api/v1/notifications/test` | Testbenachrichtigung senden |

### 2.8 Netzwerke, IPAM & Compose-Tools
| Methode | Pfad | Beschreibung |
| :--- | :--- | :--- |
| `GET` / `POST` / `PUT` / `DELETE` | `/api/v1/networks[/{id}]` | Logische Netzwerke (`bridge`, `macvlan`, `ipvlan`) und Agent-Interface-Bindings verwalten |
| `GET` / `POST` / `DELETE` | `/api/v1/networks/{id}/allocations[/{allocId}]` | IPAM-Zuweisungen einsehen, statische IP reservieren (oder nächste freie IP zuweisen) und freigeben |
| `GET` | `/api/v1/agents/{id}/interfaces` | Verfügbare physische/virtuelle Netzwerkkarten des Agents abrufen |
| `GET` | `/api/v1/stacks/{id}/effective-compose` | Liefert die zusammengeführte Compose-Vorschau (`compose.yaml` + `compose.pierward.yaml`) |
| `POST` | `/api/v1/tools/convert-docker-run` | Konvertiert `{ "command": "docker run ..." }` in eine `compose.yaml`-Vorschau |

---

## 3. UI-WebSocket-Endpunkte

| Pfad | Zweck | Nachrichtenformat |
| :--- | :--- | :--- |
| `/api/v1/ws/events` | Globaler UI-Event-Stream (Agent Online/Offline, Stack-Status, Backup/Update/Image-Upload-Progress inkl. `image.upload.progress`) | JSON `{ "event": "...", "data": {...} }` |
| `/api/v1/ws/logs/{agentId}/{containerId}` | Live-Tail eines Containers über Hub → Agent Proxy-Stream | JSON `{ "ts": "...", "stream": "stdout\|stderr", "line": "..." }` |
| `/api/v1/ws/exec/{agentId}/{containerId}` | Optionales interaktives Container-Terminal | Binär/Text Frames + `{ "type": "resize", "cols": 120, "rows": 40 }` |
