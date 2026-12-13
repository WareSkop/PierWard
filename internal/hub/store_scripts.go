package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (s *Store) ListScriptTemplates(ctx context.Context) ([]ScriptTemplateRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, description, category, target, shell, script, params_json, timeout_sec, is_builtin, created_at, updated_at
		FROM script_templates
		ORDER BY is_builtin DESC, category ASC, name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ScriptTemplateRecord, 0)
	for rows.Next() {
		var rec ScriptTemplateRecord
		var paramsStr string
		var builtinInt int
		if err := rows.Scan(
			&rec.ID, &rec.Name, &rec.Description, &rec.Category, &rec.Target,
			&rec.Shell, &rec.Script, &paramsStr, &rec.TimeoutSec, &builtinInt,
			&rec.CreatedAt, &rec.UpdatedAt,
		); err != nil {
			return nil, err
		}
		rec.IsBuiltin = builtinInt != 0
		_ = json.Unmarshal([]byte(paramsStr), &rec.Params)
		if rec.Params == nil {
			rec.Params = []ScriptParamDef{}
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) GetScriptTemplate(ctx context.Context, id string) (ScriptTemplateRecord, error) {
	var rec ScriptTemplateRecord
	var paramsStr string
	var builtinInt int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, category, target, shell, script, params_json, timeout_sec, is_builtin, created_at, updated_at
		FROM script_templates
		WHERE id = ?
	`, id).Scan(
		&rec.ID, &rec.Name, &rec.Description, &rec.Category, &rec.Target,
		&rec.Shell, &rec.Script, &paramsStr, &rec.TimeoutSec, &builtinInt,
		&rec.CreatedAt, &rec.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return rec, ErrNotFound
	}
	if err != nil {
		return rec, err
	}
	rec.IsBuiltin = builtinInt != 0
	_ = json.Unmarshal([]byte(paramsStr), &rec.Params)
	if rec.Params == nil {
		rec.Params = []ScriptParamDef{}
	}
	return rec, nil
}

func (s *Store) UpsertScriptTemplate(ctx context.Context, rec ScriptTemplateRecord) (ScriptTemplateRecord, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	if rec.CreatedAt == "" {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	if strings.TrimSpace(rec.Shell) == "" {
		rec.Shell = "/bin/sh"
	}
	if rec.TimeoutSec <= 0 {
		rec.TimeoutSec = 300
	}
	if strings.TrimSpace(rec.Category) == "" {
		rec.Category = "custom"
	}
	if strings.TrimSpace(rec.Target) == "" {
		rec.Target = "host"
	}
	if rec.Params == nil {
		rec.Params = []ScriptParamDef{}
	}
	paramsJSON, _ := json.Marshal(rec.Params)

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO script_templates (id, name, description, category, target, shell, script, params_json, timeout_sec, is_builtin, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			description = excluded.description,
			category = excluded.category,
			target = excluded.target,
			shell = excluded.shell,
			script = excluded.script,
			params_json = excluded.params_json,
			timeout_sec = excluded.timeout_sec,
			updated_at = excluded.updated_at
	`, rec.ID, rec.Name, rec.Description, rec.Category, rec.Target, rec.Shell, rec.Script, string(paramsJSON), rec.TimeoutSec, boolToInt(rec.IsBuiltin), rec.CreatedAt, rec.UpdatedAt)
	if err != nil {
		return rec, err
	}
	return s.GetScriptTemplate(ctx, rec.ID)
}

func (s *Store) DeleteScriptTemplate(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM script_templates WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SeedBuiltinScriptTemplates inserts default example script templates if they do not yet exist.
func (s *Store) SeedBuiltinScriptTemplates(ctx context.Context) (int, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	builtins := []ScriptTemplateRecord{
		{
			ID:          "builtin-postgres-dump-volume",
			Name:        "PostgreSQL Dump to /backup Volume",
			Description: "Dumps PostgreSQL inside the assigned container into a mounted /backup volume without hardcoding container names.",
			Category:    "postgres",
			Target:      "container",
			Shell:       "/bin/sh",
			TimeoutSec:  600,
			IsBuiltin:   true,
			Params: []ScriptParamDef{
				{Name: "DUMP_DIR", DefaultValue: "/backup", Description: "Target directory inside the container (e.g. named volume mount)"},
				{Name: "DB_USER", DefaultValue: "postgres", Description: "PostgreSQL user (falls back to $POSTGRES_USER from .env)"},
				{Name: "DB_NAME", DefaultValue: "all", Description: "'all' for pg_dumpall or a specific database name"},
			},
			Script: `set -eu
DUMP_DIR="${DUMP_DIR:-/backup}"
DB_USER="${DB_USER:-${POSTGRES_USER:-postgres}}"
DB_NAME="${DB_NAME:-all}"
export PGPASSWORD="${POSTGRES_PASSWORD:-${PGPASSWORD:-}}"
mkdir -p "$DUMP_DIR"
OUT_FILE="$DUMP_DIR/${PIERWARD_SERVICE_NAME:-postgres}.sql"
if [ "$DB_NAME" = "all" ]; then
  pg_dumpall -U "$DB_USER" > "$OUT_FILE"
else
  pg_dump -U "$DB_USER" --clean --if-exists --no-owner "$DB_NAME" > "$OUT_FILE"
fi
echo "PostgreSQL dump written to $OUT_FILE"`,
		},
		{
			ID:          "builtin-postgres-restore-volume",
			Name:        "PostgreSQL Restore from /backup Volume",
			Description: "Waits for PostgreSQL readiness and restores the SQL dump from the /backup volume inside the assigned container.",
			Category:    "postgres",
			Target:      "container",
			Shell:       "/bin/sh",
			TimeoutSec:  900,
			IsBuiltin:   true,
			Params: []ScriptParamDef{
				{Name: "DUMP_DIR", DefaultValue: "/backup", Description: "Directory inside the container containing the dump file"},
				{Name: "DB_USER", DefaultValue: "postgres", Description: "PostgreSQL user (falls back to $POSTGRES_USER from .env)"},
				{Name: "DB_NAME", DefaultValue: "postgres", Description: "Target database for psql import"},
			},
			Script: `set -eu
DUMP_DIR="${DUMP_DIR:-/backup}"
DB_USER="${DB_USER:-${POSTGRES_USER:-postgres}}"
DB_NAME="${DB_NAME:-postgres}"
export PGPASSWORD="${POSTGRES_PASSWORD:-${PGPASSWORD:-}}"
DUMP_FILE="$DUMP_DIR/${PIERWARD_SERVICE_NAME:-postgres}.sql"
[ -f "$DUMP_FILE" ] || { echo "Dump file not found: $DUMP_FILE" >&2; exit 1; }
i=0
until pg_isready -U "$DB_USER" >/dev/null 2>&1; do
  i=$((i+1))
  [ "$i" -ge 30 ] && { echo "PostgreSQL did not become ready in time" >&2; exit 1; }
  sleep 1
done
psql -v ON_ERROR_STOP=1 -U "$DB_USER" -d "$DB_NAME" -f "$DUMP_FILE"
echo "PostgreSQL restore completed from $DUMP_FILE"`,
		},
		{
			ID:          "builtin-postgres-host-dump",
			Name:        "PostgreSQL Dump via Agent Host",
			Description: "Runs on the Agent host and invokes docker/podman exec against the bound container using PIERWARD_RUNTIME and PIERWARD_CONTAINER_NAME.",
			Category:    "postgres",
			Target:      "host",
			Shell:       "/bin/sh",
			TimeoutSec:  600,
			IsBuiltin:   true,
			Params: []ScriptParamDef{
				{Name: "DUMP_DIR", DefaultValue: "./backups", Description: "Output directory on the Agent host (relative to stack dir or absolute)"},
				{Name: "DB_USER", DefaultValue: "postgres", Description: "PostgreSQL user"},
			},
			Script: `set -eu
DUMP_DIR="${DUMP_DIR:-./backups}"
DB_USER="${DB_USER:-${POSTGRES_USER:-postgres}}"
PASS="${POSTGRES_PASSWORD:-${PGPASSWORD:-}}"
mkdir -p "$DUMP_DIR"
OUT_FILE="$DUMP_DIR/${PIERWARD_STACK_NAME}_${PIERWARD_SERVICE_NAME}.sql"
"$PIERWARD_RUNTIME" exec -e "PGPASSWORD=$PASS" "$PIERWARD_CONTAINER_NAME" pg_dumpall -U "$DB_USER" > "$OUT_FILE"
echo "Host-level dump written to $OUT_FILE"`,
		},
		{
			ID:          "builtin-mariadb-dump-volume",
			Name:        "MariaDB / MySQL Dump to /backup Volume",
			Description: "Creates a consistent transactional SQL dump inside the assigned MariaDB/MySQL container into /backup.",
			Category:    "mariadb",
			Target:      "container",
			Shell:       "/bin/sh",
			TimeoutSec:  600,
			IsBuiltin:   true,
			Params: []ScriptParamDef{
				{Name: "DUMP_DIR", DefaultValue: "/backup", Description: "Target directory inside the container"},
				{Name: "DB_USER", DefaultValue: "root", Description: "Database user"},
				{Name: "DB_NAME", DefaultValue: "all", Description: "'all' for --all-databases or a specific database name"},
			},
			Script: `set -eu
DUMP_DIR="${DUMP_DIR:-/backup}"
DB_USER="${DB_USER:-root}"
DB_NAME="${DB_NAME:-all}"
export MYSQL_PWD="${MARIADB_ROOT_PASSWORD:-${MYSQL_ROOT_PASSWORD:-${MARIADB_PASSWORD:-${MYSQL_PASSWORD:-}}}}"
DUMP_BIN="$(command -v mariadb-dump || command -v mysqldump)"
mkdir -p "$DUMP_DIR"
OUT_FILE="$DUMP_DIR/${PIERWARD_SERVICE_NAME:-db}.sql"
if [ "$DB_NAME" = "all" ]; then
  "$DUMP_BIN" --single-transaction --routines --triggers --events -u "$DB_USER" --all-databases > "$OUT_FILE"
else
  "$DUMP_BIN" --single-transaction --routines --triggers --events -u "$DB_USER" "$DB_NAME" > "$OUT_FILE"
fi
echo "MariaDB/MySQL dump written to $OUT_FILE"`,
		},
		{
			ID:          "builtin-mariadb-restore-volume",
			Name:        "MariaDB / MySQL Restore from /backup Volume",
			Description: "Waits for MariaDB/MySQL readiness and imports the SQL dump from /backup inside the assigned container.",
			Category:    "mariadb",
			Target:      "container",
			Shell:       "/bin/sh",
			TimeoutSec:  900,
			IsBuiltin:   true,
			Params: []ScriptParamDef{
				{Name: "DUMP_DIR", DefaultValue: "/backup", Description: "Directory inside the container containing the dump file"},
				{Name: "DB_USER", DefaultValue: "root", Description: "Database user"},
			},
			Script: `set -eu
DUMP_DIR="${DUMP_DIR:-/backup}"
DB_USER="${DB_USER:-root}"
export MYSQL_PWD="${MARIADB_ROOT_PASSWORD:-${MYSQL_ROOT_PASSWORD:-${MARIADB_PASSWORD:-${MYSQL_PASSWORD:-}}}}"
CLI_BIN="$(command -v mariadb || command -v mysql)"
ADMIN_BIN="$(command -v mariadb-admin || command -v mysqladmin)"
DUMP_FILE="$DUMP_DIR/${PIERWARD_SERVICE_NAME:-db}.sql"
[ -f "$DUMP_FILE" ] || { echo "Dump file not found: $DUMP_FILE" >&2; exit 1; }
i=0
until "$ADMIN_BIN" ping -u "$DB_USER" --silent >/dev/null 2>&1; do
  i=$((i+1))
  [ "$i" -ge 30 ] && { echo "MariaDB/MySQL did not become ready in time" >&2; exit 1; }
  sleep 1
done
"$CLI_BIN" -u "$DB_USER" < "$DUMP_FILE"
echo "MariaDB/MySQL restore completed from $DUMP_FILE"`,
		},
		{
			ID:          "builtin-cleanup-dump-volume",
			Name:        "Cleanup Dump File (Post-Backup)",
			Description: "Removes temporary SQL dump files in /backup after the backup finishes.",
			Category:    "maintenance",
			Target:      "container",
			Shell:       "/bin/sh",
			TimeoutSec:  60,
			IsBuiltin:   true,
			Params: []ScriptParamDef{
				{Name: "DUMP_DIR", DefaultValue: "/backup", Description: "Directory inside the container"},
			},
			Script: `set -eu
DUMP_DIR="${DUMP_DIR:-/backup}"
DUMP_FILE="$DUMP_DIR/${PIERWARD_SERVICE_NAME:-db}.sql"
if [ -f "$DUMP_FILE" ]; then
  rm -f "$DUMP_FILE"
  echo "Removed temporary dump $DUMP_FILE"
fi`,
		},
	}

	inserted := 0
	for _, b := range builtins {
		paramsJSON, _ := json.Marshal(b.Params)
		res, err := s.db.ExecContext(ctx, `
			INSERT OR IGNORE INTO script_templates
				(id, name, description, category, target, shell, script, params_json, timeout_sec, is_builtin, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
		`, b.ID, b.Name, b.Description, b.Category, b.Target, b.Shell, b.Script, string(paramsJSON), b.TimeoutSec, now, now)
		if err != nil {
			return inserted, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	return inserted, nil
}
