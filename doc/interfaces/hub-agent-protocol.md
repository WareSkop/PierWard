# Schnittstelle: Hub ↔ Agent ↔ Proxy-Agent Protokoll

Dieses Dokument spezifiziert das Transport-, Routing- und Nachrichtenprotokoll zwischen **Hub**, **Agent** und **Proxy-Agent** (`internal/protocol`, `internal/proxy`).

---

## 1. Verbindungsaufbau & Authentifizierung

### Transport
- **Protokoll:** Ausgehende WebSocket-Verbindung über TLS (`wss://<hub-host>:<port>/api/v1/agent/ws` für Agents bzw. `/api/v1/proxy/ws` für Proxy-Agents).
- **Richtung:** Immer **Agent → Hub** bzw. **Agent → Proxy-Agent → Hub**. Der Hub baut niemals ausgehende TCP-Verbindungen zu Agents auf.
- **Standalone-Modus:** Nutzt dasselbe `Envelope`-Protokoll über einen In-Memory-Channel-Transport (kein TCP/TLS-Overhead nötig).

### Handshake-Header & Authentifizierung
Beim WebSocket-Upgrade sendet der Agent bzw. Proxy:
- `Authorization: Bearer <agent_token>` (bei Erstregistrierung über einmaliges `<enrollment_token>`)
- `X-PierWard-Agent-ID: <uuid>` (bzw. `X-PierWard-Proxy-ID: <proxy_id>` auf `/api/v1/proxy/ws`)
- `X-PierWard-Protocol-Version: 1`
- Optional bei mTLS: Client-Zertifikat auf TLS-Ebene.

Unmittelbar nach Verbindungsaufbau sendet der Agent `agent.hello` mit seinen Capabilities (inkl. optionalem `deploy_mode` (`"container"` | `"binary"`) und `container_id` für Self-Updates, siehe [Deployment & Self-Update](../deployment.md)):

```json
{
  "agent_name": "homeserver-01",
  "agent_version": "0.1.0",
  "deploy_mode": "container",
  "container_id": "a1b2c3d4e5f6",
  "os": "linux",
  "arch": "amd64",
  "runtime": "podman",
  "runtime_version": "5.2.0",
  "rootless": true,
  "compose_provider": "podman compose",
  "restic_version": "0.17.1",
  "stacks_dir": "/home/podman/.local/share/pierward/stacks"
}
```

### Reconnect-Verhalten
- Exponential Backoff mit Jitter: Start bei `1 s`, Verdopplung bis max. `60 s`, ±20 % Jitter.
- Heartbeat via `agent.heartbeat` alle `15 s`; bleiben `3` Heartbeats aus (`45 s`), markiert der Hub den Agent als `offline`.

---

## 2. Einheitliches Envelope-Format

Jede Nachricht im System — ob direkt oder über einen Proxy-Agent geleitet — wird in einem `Envelope` gekapselt:

### Go-Struktur (`internal/protocol/envelope.go`)
```go
package protocol

import (
    "encoding/json"
    "time"
)

type Encoding string

const (
    EncodingJSON     Encoding = "json"
    EncodingZstdJSON Encoding = "zstd+json"
)

type Envelope struct {
    Version       int             `json:"version"`                  // Aktuell: 1
    ID            string          `json:"id"`                       // Eindeutige UUIDv7 dieser Nachricht
    CorrelationID string          `json:"correlation_id,omitempty"` // Verknüpft RPC-Response / Stream mit Request
    StreamID      string          `json:"stream_id,omitempty"`      // Multiplex-ID für laufende Streams
    SourceID      string          `json:"source_id"`                // "hub" oder agent_id / proxy_id
    TargetID      string          `json:"target_id"`                // "hub" oder agent_id
    HopCount      int             `json:"hop_count"`                // Schutz gegen Routing-Schleifen (Max: 4)
    Timestamp     time.Time       `json:"timestamp"`                // UTC RFC3339Nano
    Type          string          `json:"type"`                     // z. B. "stack.deploy"
    Encoding      Encoding        `json:"encoding"`                 // "json" oder "zstd+json"
    Payload       json.RawMessage `json:"payload"`                  // JSON-Objekt oder Base64-zstd-Payload
}
```

### Beispiel (JSON)
```json
{
  "version": 1,
  "id": "01938a4f-7c10-7000-8000-000000000042",
  "correlation_id": "01938a4f-7c00-7000-8000-000000000041",
  "source_id": "agent-home-01",
  "target_id": "hub",
  "hop_count": 1,
  "timestamp": "2026-12-02T20:20:00Z",
  "type": "stack.deploy.result",
  "encoding": "json",
  "payload": {
    "stack_name": "caddy",
    "success": true,
    "duration_ms": 1840
  }
}
```

---

## 3. Nachrichtentypen

### 3.1 Control & Lifecycle
| Typ | Richtung | Beschreibung |
| :--- | :--- | :--- |
| `agent.hello` | Agent → Hub | Capabilities, Runtime-Info, Host-Metadaten nach Connect |
| `agent.welcome` | Hub → Agent | Bestätigung, zugewiesene Config (Telemetry-Intervall, Log-Level) |
| `agent.heartbeat` | Bidirektional | Keepalive inkl. aktueller Zeit & Pufferfüllstand |
| `agent.capabilities` | Agent → Hub | Update bei geänderter Runtime-/Restic-Version |
| `proxy.register` | Proxy → Hub | Proxy-Agent meldet sich als Relay an |
| `proxy.agent_status` | Proxy → Hub | Proxy meldet Connect/Disconnect eines nachgelagerten Agents |
| `proxy.route_error` | Proxy → Sender | Ziel-Agent nicht erreichbar oder `hop_count` überschritten |

### 3.2 RPC Request / Response (`<action>` & `<action>.result`)
Jeder Request enthält `id`; die Antwort setzt `correlation_id = request.id`. Bei Fehlern enthält das Result-Payload `{ "success": false, "error": { "code": "...", "message": "..." } }`.

| Typ | Richtung | Kerninhalt / Zweck |
| :--- | :--- | :--- |
| `stack.list` | Hub → Agent | Alle bekannten Compose-Stacks & Container-Zustände abfragen |
| `stack.deploy` | Hub → Agent | `stack_name`, `compose_yaml`, optional `override_yaml` (`compose.pierward.yaml`), entschlüsselte `env_content`, `pull: bool` |
| `stack.stop` | Hub → Agent | `stack_name`, `timeout_sec` |
| `stack.remove` | Hub → Agent | `stack_name`, `remove_volumes: bool` (Standard `false`) |
| `container.action` | Hub → Agent | `container_id`, `action` (`start`\|`stop`\|`restart`\|`pause`\|`unpause`) |
| `container.inspect` | Hub → Agent | Liefert Runtime-Inspect-JSON inkl. `RepoDigests`, Mounts & Health |
| `host.ports` | Hub → Agent | Alle aktuell belegten Host-TCP/UDP-Ports für Migrations-Checks |
| `host.interfaces` | Hub → Agent | Verfügbare Host-Netzwerkschnittstellen für `macvlan`/`ipvlan`-Bindings |
| `network.list` | Hub → Agent | Bestehende Container-Netzwerke inkl. Subnetz/Treiber abfragen |
| `network.ensure` | Hub → Agent | Verwaltetes `bridge`/`macvlan`/`ipvlan`-Netzwerk mit IPAM-Parametern anlegen/abgleichen |
| `network.remove` | Hub → Agent | Verwaltetes Netzwerk auf dem Host entfernen |
| `backup.test` | Hub → Agent | Target-Mountpoint, Restic-Version und Repository-Init prüfen |
| `backup.run` | Hub → Agent | Backup-Job-Definition (Target-Credentials, Strategie, DB-Hooks, Excludes) |
| `backup.snapshots` | Hub → Agent | Restic-Snapshots für ein Target/Stack abfragen |
| `backup.restore` | Hub → Agent | Snapshot-ID, Ziel-Stack-Pfad, optionale DB-Restore-Anweisung |
| `backup.maintenance` | Hub → Agent | `forget --prune`, `check` oder `unlock` (nur explizit) |
| `update.check` | Hub → Agent | Lokale Image-Digests melden oder Digest-Check auslösen |
| `update.apply` | Hub → Agent | Stack/Service mit neuem Image neu ausrollen inkl. Healthcheck/Rollback (`skip_pull` optional für Hub-Push) |
| `image.list` | Hub → Agent | Alle lokal auf dem Agent vorhandenen Container-Images inkl. Tags, Digests und Größe abfragen |
| `image.remove` | Hub → Agent | Lokales Container-Image auf dem Agent entfernen (`image_id`, `force`) |
| `image.upload.start` | Hub → Agent | Startet einen gechunkten Image-Stream (`upload_id`, `filename`, `total_bytes`, `chunk_size`, `archive_format`) in `POST /images/load` |
| `image.upload.chunk` | Hub → Agent | Überträgt einen geordneten 256-KiB-Chunk (`upload_id`, `seq`, `data`, `sha256`, `compressed`) mit ACK-Backpressure |
| `image.upload.finish` | Hub → Agent | Schließt die Upload-Pipe (`upload_id`, `total_chunks`, `expected_sha256`) und liefert `loaded_images` |
| `image.upload.abort` | Hub → Agent | Bricht einen laufenden Image-Upload kontrolliert ab (`upload_id`, `reason`) |
| `agent.self_update` | Hub → Agent | Agent-/Proxy-Self-Update auslösen (Variante A One-Shot-Helper bei Container-Agent bzw. signiertes Binary-Update; siehe [Deployment & Self-Update](../deployment.md)) |

### 3.3 Streaming (`stream_id` Multiplexing)
| Typ | Richtung | Beschreibung |
| :--- | :--- | :--- |
| `logs.subscribe` / `logs.unsubscribe` | Hub → Agent | Live-Log-Stream für einen Container starten/beenden (`stream_id`) |
| `logs.stream` | Agent → Hub | Echtzeit-Logzeilen für aktives Live-Tail in der Web-UI |
| `logs.batch` | Agent → Hub | Periodisch gebündelte & zstd-komprimierte Logs zur Hub-Speicherung |
| `metrics.batch` | Agent → Hub | Periodisch gebündelte Host- & Container-Metriken (`zstd+json`) |
| `exec.open` / `exec.tty` / `exec.close` | Bidirektional | Optionales interaktives Web-Terminal (`stdin`/`stdout`/Resize) |
| `task.progress` | Agent → Hub | Fortschrittsmeldungen langlaufender Jobs (Pull, Backup, Restore) |
| `proxy.http.request` | Proxy → Hub | Read-only OCI-Registry-Tunnel-Anfrage (`GET`/`HEAD` auf `/v2/...`) über bestehende WSS-Verbindung (`stream_id`) |
| `proxy.http.head` | Hub → Proxy | HTTP-Statuscode und Header der getunnelten Registry-Antwort (`stream_id`) |
| `proxy.http.chunk` | Hub → Proxy | Geordneter 256-KiB-Response-Chunk (`seq`, `data`) für den Registry-Stream |
| `proxy.http.end` | Hub → Proxy | Sauberes Ende (oder Fehler) des getunnelten HTTP-Response-Streams |
| `proxy.http.abort` | Proxy → Hub | Abbruchsignal an den Hub, wenn der lokale HTTP-Client (z. B. Docker) den Pull abbricht |

---

## 4. Proxy-/Relay-Agent-Architektur (Phase 6)

Der Proxy-Agent ermöglicht die Verwaltung von Agents in abgeschotteten Netzen ohne direkte Route zum Hub.

```mermaid
sequenceDiagram
    participant A as "Agent C (Isoliertes Netz)"
    participant P as "Proxy-Agent (DMZ / Brücke)"
    participant H as "Hub (Control Plane)"

    P->>H: WSS Connect + proxy.register (Proxy-Token)
    A->>P: WSS Connect + Authorization (Agent-C-Token)
    P->>H: Forward Envelope (agent.hello, source_id="agent-c", hop_count+1)
    H->>H: Prüft Agent-C-Token Ende-zu-Ende
    H-->>P: Envelope (agent.welcome, target_id="agent-c")
    P-->>A: Forward Envelope (target_id="agent-c")
    Note over A,H: Ab hier transparentes RPC- & Stream-Routing
    H->>P: stack.deploy (target_id="agent-c")
    P->>A: Forward stack.deploy
    A-->>P: stack.deploy.result (target_id="hub")
    P-->>H: Forward stack.deploy.result
```

### Routing-Regeln im Proxy-Agent
1. Proxy verwaltet eine lokale Map `agent_id -> WebSocketConn`.
2. Eingehende Nachricht von einem Agent mit `target_id == "hub"`: `hop_count` inkrementieren (`> 4` → `proxy.route_error` und verwerfen), unverändert über die Hub-WSS-Verbindung senden.
3. Eingehende Nachricht vom Hub mit `target_id != "hub"`: `hop_count` inkrementieren, in lokaler Map nach `target_id` suchen und zustellen; fehlt der Agent, `proxy.route_error` an Hub senden.
4. **Sicherheit:** Der Proxy terminiert zwar die Transport-TLS-Verbindung für Agents im LAN, **das Agent-Token wird jedoch vom Hub beim `agent.hello` geprüft**. Ein kompromittierter Proxy kann sich nicht als Agent ausgeben, solange mTLS oder signierte Agent-Challenges aktiv sind.

---

## 5. Offline-Puffer & Backpressure

- **Ringpuffer im Agent:** Bei Verbindungsverlust zum Hub puffert der Agent `logs.batch` und `metrics.batch` im Speicher (konfigurierbares Limit, Standard: **32 MB** oder max. **15 Minuten**, älteste Batches werden nach FIFO verdrängt; Verdrängungen werden als `dropped_count` gezählt).
- **Wiederverbindung:** Nach erfolgreichem `agent.welcome` leert der Agent den Ringpuffer gedrosselt (z. B. max. 10 Batches/s), um den Hub nach einem Massen-Reconnect nicht zu überlasten.
- **RPC-Timeouts:** Jeder RPC-Call trägt ein Deadline-Limit (Standard `30 s` für Status/Inspect, `15 min` für Deploy/Pull, `2 h` für Backups).

---

## 6. Gechunkter Binär-Image-Transfer (Air-Gapped & Proxy-fähig)

Um Docker-/Podman-Images ohne direkten Internet- oder Registry-Zugang auf den Ziel-Agent (und transparent durch einen **Proxy-Agent**) zu laden, nutzt PierWard eine geordnete RPC-Pipeline auf Basis des `Envelope`-Formats:

1. **Initialisierung (`image.upload.start`):** Der Agent öffnet eine `io.Pipe` gegen den lokalen Engine-Endpoint `POST /images/load?quiet=0` (mit automatischer On-the-Fly-`zstd`-Dekomprimierung bei `.tar.zst`-Archiven).
2. **Sequentielle Chunks (`image.upload.chunk`):** Der Hub sendet `256 KiB` große Chunks mit monoton steigender Sequenznummer (`seq = 0, 1, ...`), Per-Chunk-SHA-256 sowie optionaler `zstd`-Transportkompression (`compressed: true` bei unkomprimierten `.tar`-Streams). Jeder Chunk wird per korreliertem `image.upload.chunk.result` (`ImageUploadAck`) bestätigt. Das garantiert strikte Byte-Reihenfolge, verlustfreies End-to-End-Backpressure und < 1 MB RAM-Puffer im Proxy-Agent, während `agent.heartbeat` (alle `15 s`) jederzeit ungestört bleibt.
3. **Abschluss (`image.upload.finish`) / Abbruch (`image.upload.abort`):** Der Agent verifiziert `total_chunks` sowie die Gesamt-SHA-256-Prüfsumme, schließt die Pipe und liefert die geladenen Image-Tags (`loaded_images`) zurück. Bei WebSocket-Verlust oder HTTP-Client-Abbruch werden aktive Uploads über `AbortAll()`/`image.upload.abort` sofort bereinigt.

---

## 7. OCI-Registry-Tunnel über Proxy-Agent (`proxy.http.*`)

Für das Agent-Erst-Bootstrap auf isolierten Docker-Hosts (ohne eigenen Docker-Daemon oder Internetzugang auf Proxy und Hub) tunnelt der Proxy-Agent eingehende read-only `GET`/`HEAD`-Anfragen auf `/v2/...` über seine bestehende ausgehende `wss://`-Verbindung an den Hub:

1. Proxy sendet `proxy.http.request` (`method`, `path`, `raw_query`, `accept`, `authorization`) mit frischer `stream_id` an `"hub"`.
2. Hub prüft strikt, dass ausschließlich `GET`/`HEAD` auf `/v2/...` zugelassen sind, wendet die konfigurierte Policy (`agent-only` | `auth` | `open` | `off`) an und streamt Manifest oder Blob aus der Upstream-Registry via `proxy.http.head` + geordnete `256 KiB` `proxy.http.chunk`-Frames + `proxy.http.end` zurück.
3. Bricht Docker die HTTP-Verbindung vorzeitig ab, sendet der Proxy `proxy.http.abort`, sodass der Hub den Upstream-Download sofort beendet.
