# Schnittstelle: Automatische Image-Updates & Rollback

Dieses Dokument spezifiziert die Update-Erkennung per OCI-Registry-Digest-Check, das Policy-Schema sowie den sicheren Update- und Rollback-Ablauf (`internal/updater`).

---

## 1. OCI-Registry-Digest-Check (ohne Image-Pull)

Um Bandbreite zu sparen und Registry-Rate-Limits (z. B. Docker Hub) zu schonen, lädt PierWard beim Prüfen auf Updates **keine** Layer herunter.

### Prüfablauf
1. **Lokalen Digest ermitteln:** Über `InspectContainer` bzw. Image-Inspect liest der Agent den aktuellen `RepoDigest` (z. B. `sha256:abc123...`) sowie das konfigurierte Image-Tag (z. B. `ghcr.io/immich-app/immich-server:v1.118.0` oder `nginx:1.27`).
2. **Registry-Auth (falls nötig):** Auswertung von `WWW-Authenticate: Bearer realm="...",service="...",scope="repository:...:pull"` (inkl. hinterlegter Registry-Credentials für private Registries).
3. **Manifest-Anfrage:** `HEAD` (Fallback `GET`) auf `/v2/<repo>/manifests/<tag>` mit Accept-Headern:
   - `application/vnd.oci.image.index.v1+json`
   - `application/vnd.docker.distribution.manifest.list.v2+json`
   - `application/vnd.oci.image.manifest.v1+json`
   - `application/vnd.docker.distribution.manifest.v2+json`
4. **Vergleich:** `Docker-Content-Digest` der Antwort (bei Multi-Arch-Index Auflösung auf die `arch`/`os` des Agents) wird mit dem lokalen `RepoDigest` verglichen.
5. **Caching & Jitter:** ETag-Caching und gestaffelte Check-Zeiten mit Zufalls-Jitter zwischen mehreren Agents.

---

## 2. Update-Policy-Schema

Jeder Stack besitzt eine konfigurierbare Update-Policy (gespeichert in SQLite und als `updates`-Block in `stack.yaml` im Git):

```yaml
updates:
  mode: "auto"                  # off | notify | auto
  image_delivery: "agent_pull"  # agent_pull | hub_push (Hub zieht & pusht via Envelope/Proxy)
  schedule: "0 4 * * *"         # Cron-Ausdruck für Digest-Checks / Auto-Updates
  tag_policy:
    strategy: "same_tag"        # same_tag | semver_patch | semver_minor
    allow_prerelease: false
  pre_update_backup: true       # Führt vor Auto-Update ein inkrementelles Backup aus
  healthcheck_timeout_sec: 120  # Wartezeit bis neuer Container als gesund gilt
  auto_rollback: true           # Bei Fehler automatisch auf old_digest / old_image_id zurückrollen
  exclude_services:             # Empfohlener Standard: Datenbanken nicht automatisch updaten
    - postgres
    - mariadb
    - redis
```

> **Sicherheitshinweis:** Services mit erkannter Datenbank-Konfiguration (`pierward.backup.db.type`) werden in der Web-UI standardmäßig für `exclude_services` vorgeschlagen, um ungewollte Major-Schema-Sprünge zu verhindern.

---

## 3. Update- & Rollback-Ablauf

```mermaid
sequenceDiagram
    participant Hub as "Hub Scheduler"
    participant Agent as "Agent"
    participant Reg as "OCI Registry"
    participant Backup as "Restic Engine"

    Hub->>Agent: update.check (Stack + Policy)
    Agent->>Reg: HEAD /v2/.../manifests/<tag>
    Reg-->>Agent: Neuer Digest (sha256:new)
    Agent-->>Hub: Update verfügbar (old -> new)
    alt mode == "notify"
        Hub->>Hub: Benachrichtigung senden & Badge in UI setzen
    else mode == "auto"
        opt pre_update_backup == true
            Hub->>Agent: backup.run (trigger="pre_update")
            Agent->>Backup: Snapshot + DB-Dump sichern
            Backup-->>Agent: Snapshot OK
        end
        Hub->>Agent: update.apply (old_digest merken)
        Agent->>Reg: Pull neues Image (new_digest)
        Agent->>Agent: Compose Up für Service
        Agent->>Agent: Warte auf Running + Healthcheck (timeout)
        alt Container healthy
            Agent-->>Hub: update_event (status="updated")
        else Start fehlgeschlagen oder unhealthy
            Agent->>Agent: Rollback auf Image@old_digest + Compose Up
            Agent-->>Hub: update_event (status="rolled_back")
            Hub->>Hub: Kritische Benachrichtigung senden
        end
    end
```

### Rollback-Garantie
- Vor dem Pull (bzw. Hub-Push) merkt sich der Agent exakt den bisherigen `RepoDigest` (`image@sha256:old`) sowie bei `docker load`-Images ohne `RepoDigest` zusätzlich die lokale `ImageID` (`sha256:...`).
- Scheitert `compose up` oder liefert der Container innerhalb von `healthcheck_timeout_sec` den Status `unhealthy` / `exited` / Crash-Loop (`RestartCount` steigt), stellt der Agent die vorherige Image-Referenz sofort wieder her (lokal noch vorhandenes Image bzw. `ImageID`, ohne Internetzugriff).
- Falls vorher ein `pre_update_backup` lief und Datenmigrationen stattgefunden haben, verweist der Alert zusätzlich direkt auf die erstellte Pre-Update-Snapshot-ID für einen möglichen Daten-Rollback.

---

## 3a. Hub-Registry-Zugriff & Hub-Push (`image_delivery: "hub_push"`)

Für Ziel-Hosts ohne Internetzugang oder Registry-Route (insbesondere hinter einem **Proxy-Agent**) unterstützt PierWard den zentralen **Hub-Push**:
1. **Zentrale Registry-Credentials (`registries`):** Der Hub verwaltet Zugangsdaten privater und öffentlicher OCI-Registries (`age`-verschlüsselt in SQLite, optional `plain_http` und `insecure_skip_tls`).
2. **Update-Erkennung ohne Agent-Internet:**
   - Für Stacks mit `image_delivery: "hub_push"` sowie beim Ad-hoc-Check pro Agent (`POST /api/v1/agents/{id}/images/check-updates`) fragt der Hub lediglich die lokalen Container-/Image-Metadaten (`RepoDigests` + `ImageID`) vom Agent ab und führt den Manifest-Vergleich (`ManifestDigest` bzw. `ConfigDigest`) für die `OS/Arch`-Plattform des Agents direkt gegen die Registry durch.
   - Da `docker load` (`POST /images/load`) oft keine `RepoDigests` setzt, vergleicht der Hub `ImageID == ConfigDigest`, um falsch-positive Update-Meldungen zuverlässig auszuschließen.
3. **Manueller & automatischer Hub-Push:**
   - Der Hub streamt Manifest, Config und Layer-Blobs per reinem Go-OCI-Client (`PullImageTar`, mit SHA-256-Prüfung pro Blob) als `docker load`-kompatibles TAR direkt in den gechunkten `image.upload.*`-Kanal (transparent durch den Proxy-Agent) auf den Agent.
   - Im Modus `mode: "auto"` + `image_delivery: "hub_push"` pusht der Hub nach einem optionalen Pre-Update-Backup zunächst alle neuen Images auf den Agent und löst anschließend `update.apply` mit `skip_pull: true` aus (Compose-Redeploy mit Healthcheck und lokalem Rollback).

---

## 4. Abgrenzung: Agent- & Proxy-Self-Update

Dieses Dokument spezifiziert ausschließlich automatische Updates der verwalteten **Container-Stack-Images**. Automatische Updates des **PierWard-Agents** selbst (**Variante A: Ephemeral One-Shot-Helper** für Container-Agents) sowie des **Proxy-Agents** (signiertes Binary-Self-Update inkl. Windows) sind separat in [Deployment, Installation & Self-Update](../deployment.md) definiert.
