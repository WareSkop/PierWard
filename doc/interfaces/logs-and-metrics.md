# Schnittstelle: Zentrale Logs, Metriken & Observability

Dieses Dokument definiert die Erfassung, Übertragung, zentrale Speicherung, automatische Bereinigung (Retention) sowie den optionalen Export von **Container-Logs** und **Host-/Container-Metriken** (`internal/telemetry`).

---

## 1. Log-Pipeline (Agent → Hub)

### 1.1 Erfassung & Batching im Agent
- Der Agent abonniert für alle laufenden (und neu startenden) Container den Log-Stream über `RuntimeAdapter.StreamLogs` (`Follow: true`, `Timestamps: true`, `Since: last_checkpoint`).
- Jede Log-Zeile wird normalisiert:
  - `ts`: UTC Timestamp (`RFC3339Nano`)
  - `stream`: `"stdout"` oder `"stderr"`
  - `msg`: Log-Text (mit Größenlimit pro Zeile, z. B. 64 KB)
  - `agent_id`, `stack`, `service`, `container_id`, `container_name`
- **Batching & Kompression:** Der Agent sammelt Zeilen bis max. **5 Sekunden** oder **256 KB** unkomprimiert, komprimiert den Batch mit `zstd` und sendet ihn als `logs.batch` über die bestehende WSS-Verbindung.
- **Offline-Puffer:** Bei Verbindungsabbruch greift der konfigurierbare Ringpuffer (Standard 32 MB inkl. Metriken).

### 1.2 Zentrale Speicherung im Hub
Logs werden strukturiert als tägliche, `zstd`-komprimierte JSONL-Dateien (oder Plain-Text mit Header) abgelegt:

```text
data/logs/
└── <agent_id>/
    └── <stack_name>/          # "_standalone" für Container ohne Compose-Stack
        └── <container_name>/
            ├── 2026-12-01.log.zst
            └── 2026-12-02.log.zst
```

- **Live-Tail:** Öffnet ein Benutzer die Log-Ansicht in der Web-UI, öffnet der Hub zusätzlich einen direkten `logs.subscribe`-Stream (`logs.stream`) zum Agent für verzögerungsfreie Echtzeit-Ausgabe.
- **Historische Suche & Download:** `/api/v1/logs/query` liest die relevanten Tagesdateien streaming-basiert (`zstd.NewReader`), filtert nach Zeitraum, `stream` (`stdout`/`stderr`) und Suchbegriff/Regex.

### 1.3 Automatische Log-Retention (Auto-Löschung)
Konfigurierbar **global** sowie **pro Stack** in SQLite (`log_retention_policies`) und `pierward.yaml` / `stack.yaml`:

```yaml
logging:
  retention:
    max_age_days: 14      # Alle Logfiles älter als 14 Tage löschen
    max_size_mb: 500      # Maximale Summe aller Logfiles pro Container
    cleanup_cron: "15 * * * *"
```

Der periodische Cleanup-Job im Hub prüft stündlich:
1. Alle Tagesdateien, deren Datum älter als `today - max_age_days` ist, werden gelöscht.
2. Übersteigt die Gesamtgröße pro `<container_name>` den Wert `max_size_mb`, werden die ältesten Tagesdateien (und bei Bedarf rotierte Teil-Segmente des aktuellen Tages) gelöscht, bis das Limit wieder unterschritten ist.

---

## 2. Metrik-Pipeline (Agent → Hub)

### 2.1 Erfasste Metriken (Intervall: Standard 15 s)
- **Container-Metriken** (via `RuntimeAdapter.ContainerStats`):
  - `cpu_percent` (normalisiert auf verfügbare Host-Cores)
  - `mem_usage_bytes`, `mem_limit_bytes`, `mem_percent`
  - `net_rx_bytes_total`, `net_tx_bytes_total` (monotone Zähler + berechnete Rate)
  - `blk_read_bytes_total`, `blk_write_bytes_total`
  - `pids`
- **Host-Metriken** (Pure-Go Collector über `/host/proc` bzw. `/proc` und `syscall.Statfs` ohne CGO/externe Abhängigkeit):
  - `cpu_percent`, `load1`, `load5`, `load15`
  - `mem_used_bytes`, `mem_total_bytes`
  - `disk_used_bytes`, `disk_total_bytes`

### 2.2 Speicherung & Downsampling in SQLite
Um die SQLite-Datenbank klein und schnell zu halten:
1. **`metric_samples_raw`:** Nimmt alle 15-Sekunden-Samples auf (`agent_id`, `scope`, `target_id`, CPU, Load, RAM, Disk, Net, Block-I/O, PIDs). **Retention: 24 Stunden**.
2. **Automatisches Rollup (alle 5 Minuten):** Aggregiert abgeschlossene 5-Minuten-Buckets je Ziel in **`metric_samples_rollup`** (`cpu_avg`, `cpu_max`, `mem_used_avg`, `mem_used_max`, `net_rx_rate_bps`, `net_tx_rate_bps`). **Retention: 30 Tage**.
3. **Automatisches Cleanup:** Löscht abgelaufene Zeilen in `metric_samples_raw` (älter 24 h) und `metric_samples_rollup` (älter 30 Tage) periodisch per `DELETE`.

---

## 3. Optionale Interoperabilität (Grafana Alloy / Prometheus / Loki)

PierWard benötigt standardmäßig **keinen** zusätzlichen Agent wie Grafana Alloy auf den Servern — der eigene Go-Agent deckt Logs und Metriken über die ohnehin bestehende WSS-Verbindung (inkl. Proxy-Agent-Support) vollständig ab.

Für Nutzer, die dennoch bestehende Grafana-/Prometheus-/Loki-Infrastrukturen anbinden möchten, bietet der Hub zwei optionale Schnittstellen:

1. **Prometheus `/metrics`-Endpoint (Pull):**
   - Aktivierbar via `--prometheus` (`PIERWARD_PROMETHEUS=true`) und optionalem Bearer-Token `--prometheus-token` (`PIERWARD_PROMETHEUS_TOKEN`).
   - Exportiert u. a. `pierward_agent_up`, `pierward_host_cpu_percent`, `pierward_host_load1`, `pierward_host_memory_*`, `pierward_host_disk_*`, `pierward_container_cpu_percent`, `pierward_container_memory_*`, `pierward_container_network_*`, `pierward_container_block_*` und `pierward_container_pids`.
   - Kann direkt von **Prometheus**, **VictoriaMetrics** oder **Grafana Alloy** (als Scraper gegen den Hub) abgegriffen werden.
2. **OTLP-Forwarder (Push aus dem Hub):**
   - Konfigurierbar über `--otlp-logs-url` (`PIERWARD_OTLP_LOGS_URL`) und `--otlp-metrics-url` (`PIERWARD_OTLP_METRICS_URL`) im OTLP/HTTP-JSON-Format (`resourceLogs` / `resourceMetrics`).
   - Leitet eingehende Log- und Metrik-Batches zentral vom Hub weiter (z. B. an Loki, Alloy oder OpenTelemetry Collector), ohne dass auf den Zielservern ein zweiter Agent installiert werden muss.
