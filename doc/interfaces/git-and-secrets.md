# Interface: Git Versioning, `age` Secrets & 1-Key Recovery

This document describes the Git repository layout, native **`age` encryption** (`filippo.io/age`), and workflows for auto-commits, rollbacks, and 1-key disaster recovery (`internal/gitstore`).

---

## 1. Git Repository Structure

All PierWard configurations are stored declaratively and versioned in a shared Git repository:

```text
pierward-config-repo/
├── .gitignore                  # Blocks *.env, *.key, *.pem, data/, *.db
├── pierward.yaml               # Global Hub settings (telemetry retention, alerts)
├── age-recipients.txt          # Public age keys (age1...) for encryption
├── agents/
│   ├── homeserver-01.yaml      # Agent metadata (name, runtime, labels — no tokens)
│   └── nas-backup.yaml
├── networks/
│   ├── lan_net.yaml            # Logical networks (driver, subnet, IP pool, agent bindings)
│   └── apps_internal.yaml
├── stacks/
│   ├── nextcloud/
│   │   ├── stack.yaml          # Target agent, network/IP assignments, backup & update policies
│   │   ├── compose.yaml        # Docker/Podman Compose definition (unmodified)
│   │   └── .env.age            # age-encrypted .env file
│   └── caddy/
│       ├── stack.yaml
│       ├── compose.yaml
│       └── .env.age
└── backup-targets/
    └── nas-restic.yaml.age     # Encrypted Restic target definition incl. repo password
```

### Example `stacks/<name>/stack.yaml`
```yaml
schema_version: 1
name: nextcloud
agent_id: homeserver-01
network_assignments:            # Basis for deterministically generated compose.pierward.yaml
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

> **Note:** `compose.pierward.yaml` is excluded from Git (`.gitignore`) because it is deterministically regenerated from `stack.yaml` and `networks/*.yaml`.

---

## 2. Encryption Specification (`age`)

### Principle
- Uses only native Go `filippo.io/age` (X25519).
- **Public Key (`age1...`):** Stored in `age-recipients.txt` in Git. The Hub can encrypt new or updated secrets at any time.
- **Private Key (`AGE-SECRET-KEY-1...`):** **Never** written to the Git repository. Store this single key securely in a password manager (e.g., KeePassXC, Bitwarden).
- **Hub Runtime:** For unattended deploys and backups across restarts, the Hub optionally persists the key in a protected local file (`<data-dir>/age.key`, mode `0600`, outside the Git repo), or the admin unlocks it in RAM after startup via `POST /api/v1/secrets/import-key`. If the private key is locked, deploying stacks with encrypted secrets cleanly fails with `423 AGE_KEY_LOCKED`.

### What Gets Encrypted?
1. All stack `.env` files → `stacks/<name>/.env.age` (ASCII-armored for clean Git diffs).
2. All Restic backup targets & credentials (repo password, SFTP key/password, REST credentials) → `backup-targets/<name>.yaml.age`.
3. Private OCI registry credentials (`registries.secret_age_blob`) and alert webhook secrets.

### Pre-Commit Secret Guard (Invariant Protection)
Before `internal/gitstore` runs `git commit`, a mandatory local validator:
- Rejects forbidden filenames (`.env`, `*.key`, `id_rsa`, `id_ed25519`, `*.pem`).
- Heuristically scans modified plaintext files (e.g., `compose.yaml`) for suspicious patterns (`AGE-SECRET-KEY-`, unreferenced credential literals) and blocks violations.
- Verifies `.gitignore` retains all exclusion rules.

---

## 3. Git Workflows & Commit Conventions

- **Auto-Commit:** Every change in the web UI (create/edit stack, update policy, backup target) writes files to the Hub's local repo clone, runs the pre-commit guard, commits, and pushes to remote if auto-push is enabled.
- **Commit Message Format:**
  - `stack(nextcloud): update compose.yaml and .env.age [by admin]`
  - `policy(caddy): enable auto-update with pre-backup [by admin]`
  - `agent(homeserver-01): register metadata`
- **Rollback:** Via `/api/v1/git/rollback`, the Hub loads a selected commit state, creates a **new forward commit** (`revert(nextcloud): restore from <short-sha>`) to keep history linear, and allows immediate re-deployment.
- **Conflict Handling:** If `git pull --rebase` encounters external edits, the Hub aborts the rebase cleanly (`git rebase --abort`), marks Git status as `conflict`, and lists the conflicting files in the UI.

---

## 4. 1-Key Disaster Recovery Flow

If the old server is completely lost, all you need is a fresh host, the Git repo URL, and **one `age` private key**:

```mermaid
sequenceDiagram
    participant Admin as "Administrator"
    participant NewHub as "New Hub"
    participant Git as "Git Repository"
    participant Agent as "New Agent"
    participant Restic as "Restic Backup Storage"

    Admin->>NewHub: Start fresh Hub and open Recovery Wizard
    Admin->>NewHub: Provide Git URL (+ SSH/PAT) and AGE-SECRET-KEY
    NewHub->>Git: Clone config repository
    NewHub->>NewHub: Decrypt backup-targets/*.yaml.age and stacks/*/.env.age
    NewHub->>NewHub: Restore stacks, policies & targets into SQLite
    Admin->>Agent: Start Agent on replacement host & connect to Hub
    NewHub->>Agent: Deploy stack configs + restore latest Restic snapshot
    Restic->>Agent: Restore volumes & DB dumps
    Agent-->>NewHub: Stacks are back online
```
