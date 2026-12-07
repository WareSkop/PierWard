# Schnittstelle: Restic-Backups & konsistente Datenbank-Backups

Dieses Dokument spezifiziert die Backup-Engine (`internal/backup`) auf Basis von **Restic** sowie die Regeln für konsistente Datenbank-Backups, Mountpoint-Prüfungen, Retention und Restore.

---

## 1. Backup-Ziel-Typen (Restic-Backends)

| Typ | Restic URI-Schema | Besonderheiten & Empfehlung |
| :--- | :--- | :--- |
| **`rest`** *(Empfohlen)* | `rest:https://user:pass@backup.lan:8000/repo` | Restic REST-Server. Unterstützt **Append-Only-Modus** (ein kompromittierter Agent kann alte Backups nicht löschen/verschlüsseln). |
| **`sftp`** *(Empfohlen)* | `sftp:user@nas.lan:/volume1/pierward-backups` | Sehr robust über SSH, keine Mount-Probleme. |
| **`smb` / `nfs` / `local`** | `/mnt/nas-backups/pierward` | **Pflicht-Mountpoint-Check!** Darf nur laufen, wenn Ziel tatsächlich gemountet ist. |

### Pflicht-Mountpoint-Prüfung (Invarianten-Schutz)
Bei den Zieltypen `local`, `smb` und `nfs` führt der Agent **vor jedem** `restic`-Aufruf folgende Prüfungen durch:
1. Prüfen über Kernel-Mount-Info (`/proc/self/mountinfo` bzw. `stat` Parent vs. Target Device-ID), dass `mount_root` ein aktiver Mountpoint ist (bei `smb`/`nfs` Pflicht; bei `local` optional konfigurierbar).
2. Falls eine `marker_file` konfiguriert ist (Standard: `.pierward-backup-target`), prüfen, ob diese Datei lesbar existiert.
3. Schlägt eine Prüfung fehl → **harter Abbruch** (`BACKUP_TARGET_NOT_MOUNTED`) + Alert. Es wird niemals auf ein ungemountetes Verzeichnis (lokale Root-Disk) gesichert.

---

## 2. Volume-Erkennung & Excludes

Vor einem Backup eines Stacks ermittelt der Agent automatisch alle zu sichernden Pfade:
1. Alle **Named Volumes** des Stacks (über `InspectContainer` → `Mountpoint` auf dem Host).
2. Alle relativen/absoluten **Bind-Mounts** des Stacks.
3. Das Stack-Verzeichnis selbst (`compose.yaml`, entschlüsselte `.env` als doppelte Absicherung im verschlüsselten Restic-Repo).
4. **Automatische Exclude-Logik:**
   - Volumes von Services mit Strategie `dump` (deren rohe DB-Dateien nicht heiß gesichert werden sollen, sofern getrennt vom App-Volume) können optional ausgeschlossen werden, um korrupte Rohdaten-Kopien im Snapshot zu vermeiden.
   - Benutzerdefinierte Glob-Excludes (z. B. `**/cache/**`, `**/*.tmp`, `**/node_modules/**`).

---

## 3. Konsistente Datenbank-Backups

Ein direktes Kopieren aktiver DB-Dateien führt bei laufenden Datenbanken zu inkonsistenten oder korrupten Backups. PierWard unterstützt daher pro Service eine explizite **Backup-Strategie**.

### Konfiguration via Web-UI oder Compose-Labels
Labels haben Vorrang oder können in der Web-UI überschrieben werden:

```yaml
services:
  postgres:
    image: postgres:16
    labels:
      pierward.backup.strategy: "dump"          # dump | stop | none
      pierward.backup.db.type: "postgres"       # postgres | mariadb | mysql | sqlite | mongodb | redis
      pierward.backup.db.user: "postgres"
      pierward.backup.db.password_env: "POSTGRES_PASSWORD"
      pierward.backup.db.name: "all"            # "all" oder spezifischer DB-Name
      pierward.backup.exclude_volume: "true"    # Roh-Volume beim Dump-Backup auslassen
```

### Unterstützte DB-Dump-Presets & Exakte Kommandos

> **Wichtige Invariante:** Dumps werden **unkomprimiert** erzeugt und an Restic übergeben. Doppelte Kompression (`gzip`) verhindert Restic-Deduplizierung; Restic komprimiert selbst effizient mit `zstd`.

| DB-Typ | Strategie / Befehl im Container (`exec`) | Besonderheiten |
| :--- | :--- | :--- |
| **PostgreSQL** | `pg_dumpall -U "$DB_USER"` oder `pg_dump -U "$DB_USER" --format=plain --no-owner "$DB_NAME"` | `PGPASSWORD` wird über Env an `exec` übergeben (nicht in CLI-Args!). |
| **MariaDB / MySQL** | `mariadb-dump` (Fallback `mysqldump`) `--single-transaction --routines --triggers --events -u "$DB_USER" --all-databases` | `--single-transaction` garantiert konsistenten InnoDB-Snapshot ohne Table-Locks. |
| **SQLite** | `sqlite3 "$DB_PATH" ".dump"` | Erzeugt transaktionalen SQL-Dump ohne `cp` auf aktive WAL-Dateien; direkter `--stdin`-Stream in Restic. |
| **MongoDB** | `mongodump --archive --username "$DB_USER" --password "$DB_PASS" --authenticationDatabase admin` | Unkomprimierter Archive-Stream (`--gzip` bewusst weglassen). |
| **Redis** | `redis-cli --no-auth-warning --rdb -` | Streamt RDB-Snapshot direkt unkomprimiert in Restic (`REDISCLI_AUTH` via Env). |

### Streaming vs. Staging & Fehlerprüfung
- **Bevorzugt (`--stdin`):** Der Dump wird direkt per Pipe in `restic backup --stdin --stdin-filename <stack>/<service>.sql` gestreamt (kein doppelter Plattenplatzbedarf).
- **Strikte Fehlerprüfung:** Agent überwacht **beide** Exit-Codes (Dump-Prozess im Container **und** Restic-Prozess) unabhängig voneinander sowie `stderr` und konfigurierte Timeouts (Standard `30 min`). Schlägt der Dump fehl, bricht das gesamte Backup als `failed` ab und löst keinen erfolgreichen Snapshot vorzutäuschen aus.

### Cold Backup (`strategy: stop`)
Für Services ohne Dump-Tool (z. B. Embedded-DBs, bestimmte Key-Value-Stores):
1. Abhängige App-Container des Stacks stoppen (in umgekehrter `depends_on`-Reihenfolge).
2. DB-/Ziel-Container stoppen.
3. `restic backup` über die Volumes ausführen.
4. Container in korrekter `depends_on`-Reihenfolge wieder starten und Healthcheck prüfen.

---

## 4. Backup-Ablauf, Tags, Retention & Integrität

### Restic-Tagging
Jeder Snapshot erhält strukturierte Tags, damit Snapshots eindeutig einem Stack zugeordnet und bei Migration/Failover wiedergefunden werden können:
- `--tag "pierward"`
- `--tag "stack:<stack_name>"`
- `--tag "agent:<agent_id>"`
- `--tag "trigger:<scheduled|manual|pre_update|migration>"`

### Retention & Pruning (`restic forget --prune`)
Konfigurierbare GFS-Regeln pro Policy:
```json
{
  "keep_daily": 7,
  "keep_weekly": 4,
  "keep_monthly": 6,
  "prune": true
}
```
> **Hinweis für Append-Only-REST-Server:** Bei aktiviertem Append-Only-Modus kann ein Agent kein `forget --prune` ausführen; dies läuft dann über einen dedizierten Maintenance-Host mit Vollzugriff.

### Integritätsprüfung & Lock-Handling
- Geplanter wöchentlicher Job: `restic check --read-data-subset=5%` (oder konfigurierbarer Prozentsatz).
- Passwort-Übergabe an Restic erfolgt ausschließlich über Umgebungsvariablen (`RESTIC_PASSWORD`), niemals über Kommandozeilen-Parameter.
- **Lock-Handling:** Schlägt ein Backup wegen eines Stale-Locks fehl, meldet der Agent `BACKUP_REPO_LOCKED` mit Lock-Alter und Host-Info an die Web-UI. Ein `restic unlock` wird **nur** nach expliziter Admin-Bestätigung (oder konfigurierbarem Max-Lock-Alter > 12 h) ausgeführt.

---

## 5. Restore-Schnittstelle (`backup.restore`)

Unterstützt zwei Modi:
1. **Volume-/File-Restore:** `restic restore <snapshot_id> --target <zielpfad>` (entweder in ein Staging-Verzeichnis zum Download in der UI oder direkt in die Stack-Volumes bei gestoppten Containern; bei Rootless Podman inkl. UID/GID-Mapping-Anpassung).
2. **DB-Restore-Unterstützung:** Für gesicherte `--stdin`-Dumps wird der Dump extrahiert und optional (mit expliziter Bestätigung) in den frisch gestarteten DB-Container zurückgespielt (`psql`, `mariadb`, `mongorestore`).
