# Interface: Restic Backups & Consistent Database Backups

This document specifies the backup engine (`internal/backup`) built on **Restic**, including rules for consistent database backups, mountpoint verification, retention, and restore.

---

## 1. Backup Target Types (Hub-Pull & Restic Backends)

| Type | URI / Directory | Notes & Recommendation |
| :--- | :--- | :--- |
| **`hub`** *(Zero-Config)* | `./data/backups` (or any path on Hub) | Streams `.tar.zst` archives (stack dir, mounts, DB dumps, named volumes) with SHA-256 verification directly from the Agent to the Hub over WSS (direct or via Proxy-Agent). No Agent-side shares or `restic` required. |
| **`rest`** *(Recommended for Restic)* | `rest:https://user:pass@backup.lan:8000/repo` | Restic REST server. Supports **Append-Only mode** (a compromised agent cannot delete or encrypt older backups). |
| **`sftp`** *(Recommended for Restic)* | `sftp:user@nas.lan:/volume1/pierward-backups` | Robust over SSH with no local mount hazards. |
| **`smb` / `nfs` / `local`** | `/mnt/nas-backups/pierward` | **Mandatory mountpoint check!** Only executes if the target is actually mounted. |

### Mandatory Mountpoint Verification (Invariant Protection)
For `local`, `smb`, and `nfs` targets, the agent performs these checks **before every** `restic` invocation:
1. Verify via kernel mount info (`/proc/self/mountinfo` or `stat` parent vs. target device ID) that `mount_root` is an active mountpoint (mandatory for `smb`/`nfs`; optional for `local`).
2. If a `marker_file` is configured (default: `.pierward-backup-target`), verify that the file exists and is readable.
3. If any check fails → **hard abort** (`BACKUP_TARGET_NOT_MOUNTED`) + alert. Backups never write onto an unmounted local root disk.

---

## 2. Volume Discovery & Excludes

Before backing up a stack, the agent automatically determines all paths to include:
1. All **Named Volumes** of the stack (via `InspectContainer` → host `Mountpoint`).
2. All relative/absolute **Bind Mounts** of the stack.
3. The stack directory itself (`compose.yaml`, decrypted `.env` for encrypted disaster recovery inside Restic).
4. **Automatic Exclude Logic:**
   - Volumes belonging to services with strategy `dump` can optionally be excluded so hot database files are not copied into snapshots.
   - User-defined glob excludes (e.g., `**/cache/**`, `**/*.tmp`, `**/node_modules/**`).

---

## 3. Consistent Database Backups

Copying active database files directly while a database is running produces inconsistent or corrupt backups. PierWard therefore supports an explicit per-service **backup strategy**.

### Configuration via Web UI or Compose Labels
Labels take precedence or can be overridden in the web UI:

```yaml
services:
  postgres:
    image: postgres:16
    labels:
      pierward.backup.strategy: "dump"          # dump | stop | none
      pierward.backup.db.type: "postgres"       # postgres | mariadb | mysql | sqlite | mongodb | redis
      pierward.backup.db.user: "postgres"
      pierward.backup.db.password_env: "POSTGRES_PASSWORD"
      pierward.backup.db.name: "all"            # "all" or specific database name
      pierward.backup.exclude_volume: "true"    # Exclude raw volume during dump backup
```

### Supported DB Dump Presets & Commands

> **Important Invariant:** Dumps are generated **uncompressed** and piped straight into Restic. Double compression (`gzip`) breaks Restic deduplication; Restic already compresses efficiently using `zstd`.

| DB Type | Strategy / In-Container Command (`exec`) | Notes |
| :--- | :--- | :--- |
| **PostgreSQL** | `pg_dumpall -U "$DB_USER"` or `pg_dump -U "$DB_USER" --format=plain --no-owner "$DB_NAME"` | `PGPASSWORD` is passed via `exec` env (never CLI args). |
| **MariaDB / MySQL** | `mariadb-dump` (fallback `mysqldump`) `--single-transaction --routines --triggers --events -u "$DB_USER" --all-databases` | `--single-transaction` ensures a consistent InnoDB snapshot without table locks. |
| **SQLite** | `sqlite3 "$DB_PATH" ".dump"` | Produces a transactional SQL dump without `cp` on active WAL files; streamed via `--stdin`. |
| **MongoDB** | `mongodump --archive --username "$DB_USER" --password "$DB_PASS" --authenticationDatabase admin` | Uncompressed archive stream (`--gzip` intentionally omitted). |
| **Redis** | `redis-cli --no-auth-warning --rdb -` | Streams RDB snapshot directly into Restic (`REDISCLI_AUTH` via env). |

### Streaming vs. Staging & Error Checking
- **Preferred (`--stdin`):** Dumps pipe straight into `restic backup --stdin --stdin-filename <stack>/<service>.sql` (zero duplicate disk space required).
- **Strict Exit-Code Verification:** The agent monitors **both** exit codes (in-container dump process **and** `restic` process) independently, plus `stderr` and configured timeouts (default `30 min`). If the dump fails, the entire backup aborts as `failed`.

### Cold Backup (`strategy: stop`)
For services without dump tooling (e.g., embedded DBs, custom key-value stores):
1. Stop dependent app containers in reverse `depends_on` order.
2. Stop the DB/target container.
3. Run `restic backup` over the volumes.
4. Restart containers in `depends_on` order and check health.

---

## 4. Backup Flow, Tags, Retention & Integrity

### Restic Tagging
Every snapshot receives structured tags so snapshots map cleanly to stacks during migration and failover:
- `--tag "pierward"`
- `--tag "stack:<stack_name>"`
- `--tag "agent:<agent_id>"`
- `--tag "trigger:<scheduled|manual|pre_update|migration>"`

### Retention & Pruning (`restic forget --prune`)
Configurable GFS rules per policy:
```json
{
  "keep_daily": 7,
  "keep_weekly": 4,
  "keep_monthly": 6,
  "prune": true
}
```
> **Note for Append-Only REST Servers:** With Append-Only enabled, an agent cannot run `forget --prune`; run maintenance from a dedicated host with full repository permissions.

### Integrity Checks & Lock Handling
- Scheduled weekly verification: `restic check --read-data-subset=5%` (or configurable percentage).
- Passwords are passed to Restic exclusively via environment variables (`RESTIC_PASSWORD`), never CLI flags.
- **Lock Handling:** If a backup fails due to a stale lock, the agent reports `BACKUP_REPO_LOCKED` with lock age and host info to the UI. `restic unlock` runs only when explicitly invoked via maintenance action.

---

## 5. Restore Interface (`backup.restore` & `backup.hub.restore.*`)

Supports two restore modes with live progress reporting (`backup.restore.progress` / `GET /api/v1/ws/backup/restore`):
1. **Restore to Folder (`mode: "folder"`):**
   - **Restic:** `restic restore <snapshot_id> --target <target_path>`
   - **Hub-Pull Archive:** Streams `.tar.zst` from Hub to Agent and extracts safely into `<target_path>`.
2. **Restore to Container / Stack (`mode: "container"`):**
   - Stops all running containers of the target stack in reverse dependency order (`ComputeColdBackupStopOrder`), with a `defer` safety net to restart stopped containers even on failure.
   - Clears existing contents of the stack directory, restored bind mounts, and named volumes before extracting snapshot files (keeping the mountpoint directories themselves intact).
   - Restores stack files, bind mounts, and named volumes (via direct mountpoint extraction or `VolumeExecHelper` tar stream).
   - Restarts all previously stopped containers in dependency order.
   - **Failure-Safe Container State:** If pre-restore hooks, archive extraction, or volume restoration fails, stopped containers remain stopped. If `post_restore` hooks fail after containers have restarted, the agent stops those containers again to prevent inconsistent state.
3. **DB Restore Support:** Restores `--stdin` dumps and stages them in `<stackDir>/.pierward-restored-dumps` (for Hub-Pull archives) or target path for manual/scripted import (`psql`, `mariadb`, `mongorestore`).

---

## 6. Script Template Library & Backup/Restore Hooks

PierWard supports a reusable **Script Template Library** (`script_templates`) whose scripts can be bound to specific services/containers inside a stack's backup policy (`hooks`). Because hooks are transported inside the standard Hub ↔ Agent `Envelope` payloads, they work identically for direct Agents and Agents behind a **Proxy-Agent**, as well as for both **Hub-Pull** and **Restic** targets.

### Hook Phases
- **`pre_backup`**: Runs before DB dumps, cold stops, and snapshot creation. A non-zero exit code or timeout **aborts the backup** immediately.
- **`post_backup`**: Runs after backup creation (e.g., cleanup of temporary dump files). Optionally configured with `run_on_error: true` to also run when the backup fails; failures are recorded as warnings without invalidating the created snapshot.
- **`pre_restore`**: Runs after stack containers are stopped (in `container` mode) and before files/volumes are overwritten. A failure aborts the restore and keeps containers stopped.
- **`post_restore`**: Runs after files/volumes are restored and containers are restarted (in `container` mode). A failure stops the restarted containers again and marks the restore as failed.

### Execution Targets
- **`host`**: Runs on the Agent machine itself (writes a temporary `0700` script and executes it via `shell`, e.g. `/bin/sh`, in `PIERWARD_STACK_DIR`).
- **`container`**: Runs directly inside the bound service's container via `RuntimeAdapter.Exec` (`<shell> -c <script>`), allowing one generic template (e.g., dumping to `/backup`) to be assigned to multiple containers (`db_1`, `db_2`) without hardcoding container names.

### Injected Environment Variables
Precedence (highest wins): `PIERWARD_*` runtime metadata > Policy/Binding `params` (and template defaults) > decrypted Stack `.env` variables:
- `PIERWARD_HOOK_PHASE`, `PIERWARD_HOOK_NAME`
- `PIERWARD_STACK_NAME`, `PIERWARD_STACK_DIR`, `PIERWARD_AGENT_ID`, `PIERWARD_TRIGGER`
- `PIERWARD_RUNTIME` (`docker` or `podman`)
- `PIERWARD_SERVICE_NAME`, `PIERWARD_CONTAINER_NAME`, `PIERWARD_CONTAINER_ID`
- `PIERWARD_RESTORE_TARGET_PATH` (set during `folder` restores)
