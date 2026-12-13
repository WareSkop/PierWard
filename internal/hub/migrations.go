package hub

const schemaSQL = `
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS users (
    id            TEXT PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role          TEXT NOT NULL DEFAULT 'admin',
    created_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    token_hash TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS agents (
    id                TEXT PRIMARY KEY,
    name              TEXT NOT NULL,
    description       TEXT NOT NULL DEFAULT '',
    hostname          TEXT NOT NULL DEFAULT '',
    ip_address        TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'offline',
    os                TEXT NOT NULL DEFAULT '',
    arch              TEXT NOT NULL DEFAULT '',
    runtime_type      TEXT NOT NULL DEFAULT '',
    rootless          INTEGER NOT NULL DEFAULT 0,
    proxy_agent_id    TEXT NOT NULL DEFAULT '',
    token_hash        TEXT NOT NULL DEFAULT '',
    last_seen_at      TEXT NOT NULL DEFAULT '',
    capabilities_json TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE IF NOT EXISTS enrollment_tokens (
    token_hash TEXT PRIMARY KEY,
    agent_id   TEXT NOT NULL,
    agent_name TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    used_at    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS stacks (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    compose_yaml    TEXT NOT NULL,
    env_plaintext   TEXT NOT NULL DEFAULT '',
    env_age_blob    TEXT NOT NULL DEFAULT '',
    stack_meta_yaml TEXT NOT NULL DEFAULT '',
    git_commit_sha  TEXT NOT NULL DEFAULT '',
    updated_at      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS stack_deployments (
    id                        TEXT PRIMARY KEY,
    stack_id                  TEXT NOT NULL UNIQUE REFERENCES stacks(id) ON DELETE CASCADE,
    agent_id                  TEXT NOT NULL REFERENCES agents(id) ON DELETE RESTRICT,
    deploy_path               TEXT NOT NULL DEFAULT '',
    state                     TEXT NOT NULL DEFAULT 'draft',
    last_deployed_at          TEXT NOT NULL DEFAULT '',
    portability_warnings_json TEXT NOT NULL DEFAULT '[]'
);

CREATE TABLE IF NOT EXISTS networks (
    id                  TEXT PRIMARY KEY,
    name                TEXT NOT NULL UNIQUE,
    driver              TEXT NOT NULL,
    ipvlan_mode         TEXT NOT NULL DEFAULT '',
    subnet              TEXT NOT NULL,
    gateway             TEXT NOT NULL DEFAULT '',
    ip_range            TEXT NOT NULL DEFAULT '',
    vlan_id             INTEGER NOT NULL DEFAULT 0,
    internal            INTEGER NOT NULL DEFAULT 0,
    agent_bindings_json TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE IF NOT EXISTS ip_allocations (
    id           TEXT PRIMARY KEY,
    network_id   TEXT NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
    stack_id     TEXT NOT NULL REFERENCES stacks(id) ON DELETE CASCADE,
    service_name TEXT NOT NULL,
    ipv4_address TEXT NOT NULL,
    mac_address  TEXT NOT NULL DEFAULT '',
    UNIQUE(network_id, ipv4_address)
);

CREATE TABLE IF NOT EXISTS audit_events (
    id           TEXT PRIMARY KEY,
    actor        TEXT NOT NULL,
    action       TEXT NOT NULL,
    resource     TEXT NOT NULL,
    details_json TEXT NOT NULL DEFAULT '{}',
    created_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS git_config (
    id                   INTEGER PRIMARY KEY CHECK(id = 1),
    remote_url           TEXT NOT NULL DEFAULT '',
    branch               TEXT NOT NULL DEFAULT 'main',
    auth_type            TEXT NOT NULL DEFAULT 'none',
    https_username       TEXT NOT NULL DEFAULT '',
    credentials_age_blob TEXT NOT NULL DEFAULT '',
    auto_push            INTEGER NOT NULL DEFAULT 0,
    status               TEXT NOT NULL DEFAULT 'unconfigured',
    last_commit_sha      TEXT NOT NULL DEFAULT '',
    last_sync_at         TEXT NOT NULL DEFAULT '',
    last_error           TEXT NOT NULL DEFAULT '',
    conflict_files_json  TEXT NOT NULL DEFAULT '[]',
    updated_at           TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS backup_targets (
    id                   TEXT PRIMARY KEY,
    name                 TEXT NOT NULL UNIQUE,
    type                 TEXT NOT NULL,
    uri                  TEXT NOT NULL,
    mount_root           TEXT NOT NULL DEFAULT '',
    marker_file          TEXT NOT NULL DEFAULT '',
    require_mountpoint   INTEGER NOT NULL DEFAULT 0,
    credentials_age_blob TEXT NOT NULL DEFAULT '',
    created_at           TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS backup_policies (
    id                      TEXT PRIMARY KEY,
    stack_id                TEXT NOT NULL REFERENCES stacks(id) ON DELETE CASCADE,
    target_id               TEXT NOT NULL REFERENCES backup_targets(id) ON DELETE RESTRICT,
    schedule_cron           TEXT NOT NULL DEFAULT '',
    strategy_overrides_json TEXT NOT NULL DEFAULT '[]',
    hooks_json              TEXT NOT NULL DEFAULT '[]',
    excludes_json           TEXT NOT NULL DEFAULT '[]',
    keep_daily              INTEGER NOT NULL DEFAULT 7,
    keep_weekly             INTEGER NOT NULL DEFAULT 4,
    keep_monthly            INTEGER NOT NULL DEFAULT 6,
    prune                   INTEGER NOT NULL DEFAULT 1,
    enabled                 INTEGER NOT NULL DEFAULT 1,
    last_run_at             TEXT NOT NULL DEFAULT '',
    created_at              TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS script_templates (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    category    TEXT NOT NULL DEFAULT 'custom',
    target      TEXT NOT NULL DEFAULT 'host',
    shell       TEXT NOT NULL DEFAULT '/bin/sh',
    script      TEXT NOT NULL,
    params_json TEXT NOT NULL DEFAULT '[]',
    timeout_sec INTEGER NOT NULL DEFAULT 300,
    is_builtin  INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS backup_runs (
    id            TEXT PRIMARY KEY,
    policy_id     TEXT NOT NULL DEFAULT '',
    stack_id      TEXT NOT NULL,
    stack_name    TEXT NOT NULL DEFAULT '',
    agent_id      TEXT NOT NULL,
    target_id     TEXT NOT NULL,
    trigger       TEXT NOT NULL,
    status        TEXT NOT NULL,
    snapshot_id   TEXT NOT NULL DEFAULT '',
    bytes_added   INTEGER NOT NULL DEFAULT 0,
    duration_ms   INTEGER NOT NULL DEFAULT 0,
    error_message TEXT NOT NULL DEFAULT '',
    started_at    TEXT NOT NULL,
    finished_at   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS notification_channels (
    id                   TEXT PRIMARY KEY,
    name                 TEXT NOT NULL UNIQUE,
    type                 TEXT NOT NULL,
    endpoint             TEXT NOT NULL,
    credentials_age_blob TEXT NOT NULL DEFAULT '',
    enabled              INTEGER NOT NULL DEFAULT 1,
    created_at           TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS update_policies (
    id                      TEXT PRIMARY KEY,
    stack_id                TEXT NOT NULL UNIQUE REFERENCES stacks(id) ON DELETE CASCADE,
    mode                    TEXT NOT NULL DEFAULT 'notify',
    image_delivery          TEXT NOT NULL DEFAULT 'agent_pull',
    schedule_cron           TEXT NOT NULL DEFAULT '0 4 * * *',
    tag_strategy            TEXT NOT NULL DEFAULT 'same_tag',
    allow_prerelease        INTEGER NOT NULL DEFAULT 0,
    pre_update_backup       INTEGER NOT NULL DEFAULT 1,
    healthcheck_timeout_sec INTEGER NOT NULL DEFAULT 120,
    auto_rollback           INTEGER NOT NULL DEFAULT 1,
    exclude_services_json   TEXT NOT NULL DEFAULT '[]',
    last_checked_at         TEXT NOT NULL DEFAULT '',
    updated_at              TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS update_events (
    id            TEXT PRIMARY KEY,
    stack_id      TEXT NOT NULL,
    stack_name    TEXT NOT NULL DEFAULT '',
    service_name  TEXT NOT NULL,
    image_ref     TEXT NOT NULL,
    old_digest    TEXT NOT NULL DEFAULT '',
    new_digest    TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL,
    message       TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS metric_samples_raw (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    agent_id          TEXT NOT NULL,
    scope             TEXT NOT NULL,
    target_id         TEXT NOT NULL,
    stack_name        TEXT NOT NULL DEFAULT '',
    container_name    TEXT NOT NULL DEFAULT '',
    ts                TEXT NOT NULL,
    cpu_percent       REAL NOT NULL DEFAULT 0,
    load1             REAL NOT NULL DEFAULT 0,
    mem_used_bytes    INTEGER NOT NULL DEFAULT 0,
    mem_total_bytes   INTEGER NOT NULL DEFAULT 0,
    disk_used_bytes   INTEGER NOT NULL DEFAULT 0,
    disk_total_bytes  INTEGER NOT NULL DEFAULT 0,
    net_rx_bytes      INTEGER NOT NULL DEFAULT 0,
    net_tx_bytes      INTEGER NOT NULL DEFAULT 0,
    blk_read_bytes    INTEGER NOT NULL DEFAULT 0,
    blk_write_bytes   INTEGER NOT NULL DEFAULT 0,
    pids              INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_metric_raw_lookup ON metric_samples_raw(agent_id, scope, target_id, ts);

CREATE TABLE IF NOT EXISTS metric_samples_rollup (
    agent_id          TEXT NOT NULL,
    scope             TEXT NOT NULL,
    target_id         TEXT NOT NULL,
    stack_name        TEXT NOT NULL DEFAULT '',
    container_name    TEXT NOT NULL DEFAULT '',
    bucket_ts         TEXT NOT NULL,
    cpu_avg           REAL NOT NULL DEFAULT 0,
    cpu_max           REAL NOT NULL DEFAULT 0,
    mem_used_avg      INTEGER NOT NULL DEFAULT 0,
    mem_used_max      INTEGER NOT NULL DEFAULT 0,
    mem_total_bytes   INTEGER NOT NULL DEFAULT 0,
    disk_used_bytes   INTEGER NOT NULL DEFAULT 0,
    disk_total_bytes  INTEGER NOT NULL DEFAULT 0,
    net_rx_rate_bps   REAL NOT NULL DEFAULT 0,
    net_tx_rate_bps   REAL NOT NULL DEFAULT 0,
    sample_count      INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (agent_id, scope, target_id, bucket_ts)
);
CREATE INDEX IF NOT EXISTS idx_metric_rollup_lookup ON metric_samples_rollup(agent_id, scope, target_id, bucket_ts);

CREATE TABLE IF NOT EXISTS log_retention_policies (
    agent_id     TEXT PRIMARY KEY,
    max_age_days INTEGER NOT NULL DEFAULT 30,
    max_size_mb  INTEGER NOT NULL DEFAULT 1024,
    updated_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS registries (
    id                TEXT PRIMARY KEY,
    name              TEXT NOT NULL UNIQUE,
    registry_host     TEXT NOT NULL,
    username          TEXT NOT NULL DEFAULT '',
    secret_age_blob   TEXT NOT NULL DEFAULT '',
    plain_http        INTEGER NOT NULL DEFAULT 0,
    insecure_skip_tls INTEGER NOT NULL DEFAULT 0,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS system_update_config (
    id                 INTEGER PRIMARY KEY CHECK(id = 1),
    github_repo        TEXT NOT NULL DEFAULT '',
    check_interval_min INTEGER NOT NULL DEFAULT 360,
    latest_version     TEXT NOT NULL DEFAULT '',
    latest_tag         TEXT NOT NULL DEFAULT '',
    release_url        TEXT NOT NULL DEFAULT '',
    release_notes      TEXT NOT NULL DEFAULT '',
    release_json       TEXT NOT NULL DEFAULT '',
    last_checked_at    TEXT NOT NULL DEFAULT '',
    last_error         TEXT NOT NULL DEFAULT '',
    updated_at         TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS system_update_jobs (
    id             TEXT PRIMARY KEY,
    target_version TEXT NOT NULL,
    target_tag     TEXT NOT NULL,
    status         TEXT NOT NULL,
    current_phase  TEXT NOT NULL,
    include_hub    INTEGER NOT NULL DEFAULT 0,
    steps_json     TEXT NOT NULL DEFAULT '[]',
    error_message  TEXT NOT NULL DEFAULT '',
    started_by     TEXT NOT NULL DEFAULT '',
    started_at     TEXT NOT NULL,
    finished_at    TEXT NOT NULL DEFAULT '',
    updated_at     TEXT NOT NULL
);
`
