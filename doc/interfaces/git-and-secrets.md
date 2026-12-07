# Schnittstelle: Git-Versionierung, `age`-Secrets & 1-Key-Recovery

Dieses Dokument beschreibt die Struktur des Git-Repositories, die native **`age`-Verschlüsselung** (`filippo.io/age`) sowie den Ablauf für Auto-Commits, Rollbacks und 1-Key-Disaster-Recovery (`internal/gitstore`).

---

## 1. Struktur des Git-Repositories

Alle Konfigurationen von PierWard liegen deklarativ und versioniert in einem gemeinsamen Git-Repository:

```text
pierward-config-repo/
├── .gitignore                  # Blockiert *.env, *.key, *.pem, data/, *.db
├── pierward.yaml              # Globale Hub-Einstellungen (Telemetry-Retention, Alerts)
├── age-recipients.txt          # Öffentliche age-Schlüssel (age1...) für Verschlüsselung
├── agents/
│   ├── homeserver-01.yaml      # Agent-Metadaten (Name, Runtime, Labels — keine Tokens)
│   └── nas-backup.yaml
├── networks/
│   ├── lan_net.yaml            # Logische Netzwerke (Driver, Subnetz, IP-Pool, Agent-Bindings)
│   └── apps_internal.yaml
├── stacks/
│   ├── nextcloud/
│   │   ├── stack.yaml          # Ziel-Agent, Netzwerk-/IP-Zuweisung, Backup- & Update-Policy
│   │   ├── compose.yaml        # Docker/Podman Compose-Definition (unverändert)
│   │   └── .env.age            # Mit age verschlüsselte .env-Datei
│   └── caddy/
│       ├── stack.yaml
│       ├── compose.yaml
│       └── .env.age
└── backup-targets/
    └── nas-restic.yaml.age     # Verschlüsselte Restic-Target-Definition inkl. Repo-Passwort
```

### Beispiel `stacks/<name>/stack.yaml`
```yaml
schema_version: 1
name: nextcloud
agent_id: homeserver-01
network_assignments:            # Grundlage für deterministisch generiertes compose.pierward.yaml
  app:
    - network: lan_net
      ipv4_address: "192.168.1.201"
    - network: apps_internal
      ipv4_address: "172.25.0.10"
backup:
  enabled: true
  target: nas-restic
  schedule: "0 3 * * *"
  keep_daily: 7
  keep_weekly: 4
  keep_monthly: 6
updates:
  mode: notify
  schedule: "0 4 * * *"
  pre_update_backup: true
  auto_rollback: true
```

> **Hinweis:** `compose.pierward.yaml` wird im Git-Repo nicht eingecheckt (`.gitignore`), da sie jederzeit deterministisch aus `stack.yaml` und `networks/*.yaml` neu erzeugt wird.

---

## 2. Verschlüsselungs-Spezifikation (`age`)

### Prinzip
- Eingesetzt wird ausschließlich die native Go-Bibliothek `filippo.io/age` (X25519).
- **Public Key (`age1...`):** Wird in `age-recipients.txt` im Git gespeichert. Jeder Hub kann damit jederzeit neue oder geänderte Secrets verschlüsseln.
- **Private Key (`AGE-SECRET-KEY-1...`):** Wird **niemals** ins Git-Repository geschrieben. Der Administrator sichert diesen einzigen Schlüssel im Passwortmanager (z. B. KeePassXC, Bitwarden).
- **Laufzeit im Hub:** Für automatische Deploys und Restores ohne manuelle Eingabe nach Neustarts speichert der Hub den Schlüssel optional in einer geschützten lokalen Datei (`<data-dir>/age.key`, Dateirechte `0600`, außerhalb des Git-Repos) — oder der Admin entsperrt ihn nach Hub-Start einmalig im RAM über `POST /api/v1/secrets/import-key`. Ist der Private Key gesperrt, schlägt ein Deploy von Stacks mit verschlüsselten Secrets sauber mit `423 AGE_KEY_LOCKED` fehl.

### Was wird verschlüsselt?
1. Alle `.env`-Dateien der Stacks → `stacks/<name>/.env.age` (ASCII-armored PEM oder binär; empfohlen **ASCII-armored**, um saubere Git-Diffs zu behalten).
2. Alle Restic-Backup-Ziele & Zugangsdaten (Repo-Passwort, SFTP-Key/Passwort, REST-Credentials) → `backup-targets/<name>.yaml.age`.
3. Private Registry-Credentials und Alert-Webhook-Secrets → `secrets.yaml.age`.

### Pre-Commit-Secret-Guard (Invarianten-Schutz)
Bevor `internal/gitstore` einen `git commit` ausführt, läuft verpflichtend ein lokaler Validator:
- Prüft auf verbotene Dateinamen (`.env`, `*.key`, `id_rsa`, `id_ed25519`, `*.pem`).
- Scannt geänderte Klartext-Dateien (z. B. `compose.yaml`) heuristisch auf verdächtige Muster (`AGE-SECRET-KEY-`, unreferenzierte Passwort-Literals) und warnt bzw. blockiert bei Verstößen.
- Verifiziert, dass `.gitignore` alle Ausschlussregeln enthält.

---

## 3. Git-Workflows & Commit-Konventionen

- **Auto-Commit:** Jede Änderung über die Web-UI (Stack anlegen/bearbeiten, Policy ändern, Target anlegen) schreibt die Dateien in das lokale Arbeitsverzeichnis des Repos, führt den Pre-Commit-Guard aus, erstellt einen Commit und pusht (wenn Auto-Push aktiv ist) zum Remote.
- **Commit-Message-Format:**
  - `stack(nextcloud): update compose.yaml and .env.age [by admin]`
  - `policy(caddy): enable auto-update with pre-backup [by admin]`
  - `agent(homeserver-01): register metadata`
- **Rollback:** Über `/api/v1/git/rollback` lädt der Hub den Zustand eines ausgewählten Commits (gesamter Stack oder nur `compose.yaml`/`.env.age`), erstellt einen **neuen Vorwärts-Commit** (`revert(nextcloud): restore from <short-sha>`), damit die Git-Historie linear bleibt, und bietet direkt das erneute `stack.deploy` an.
- **Konfliktbehandlung:** Schlägt `git pull --rebase` vor einem Push wegen externer Änderungen fehl, bricht der Hub den Rebase sauber via `git rebase --abort` ab, markiert den Git-Status in der UI als `conflict` und zeigt die betroffenen Dateien an.

---

## 4. 1-Key-Disaster-Recovery-Ablauf

Wenn der alte Server komplett ausfällt, reicht ein frisches System + Git-Repo-URL + **ein einziger `age`-Private-Key**:

```mermaid
sequenceDiagram
    participant Admin as "Administrator"
    participant NewHub as "Neuer Hub"
    participant Git as "Git-Repository"
    participant Agent as "Neuer Agent"
    participant Restic as "Restic Backup-Storage"

    Admin->>NewHub: Startet frischen Hub und öffnet Recovery-Wizard
    Admin->>NewHub: Gibt Git-URL (+ SSH/PAT) und AGE-SECRET-KEY ein
    NewHub->>Git: Klont Konfig-Repository
    NewHub->>NewHub: Entschlüsselt backup-targets/*.yaml.age und stacks/*/.env.age
    NewHub->>NewHub: Stellt Stacks, Policies & Targets in SQLite wieder her
    Admin->>Agent: Startet Agent auf Ersatz-Hardware & verbindet mit Hub
    NewHub->>Agent: Spielt Stack-Konfigs + letzten Restic-Snapshot ein
    Restic->>Agent: Stellt Volumes & DB-Dumps wieder her
    Agent-->>NewHub: Stacks laufen wieder
```
