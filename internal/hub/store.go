package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
	"pierward/internal/telemetry"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db *sql.DB
}

func OpenStore(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite WAL works best with a single writer or bounded pool.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	if err := ensureColumn(db, "stacks", "env_age_blob", "TEXT NOT NULL DEFAULT ''"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate stacks.env_age_blob: %w", err)
	}
	if err := ensureColumn(db, "stacks", "weblinks_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate stacks.weblinks_json: %w", err)
	}
	if err := ensureColumn(db, "update_policies", "image_delivery", "TEXT NOT NULL DEFAULT 'agent_pull'"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate update_policies.image_delivery: %w", err)
	}
	if err := ensureColumn(db, "agents", "description", "TEXT NOT NULL DEFAULT ''"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate agents.description: %w", err)
	}
	if err := ensureColumn(db, "agents", "hostname", "TEXT NOT NULL DEFAULT ''"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate agents.hostname: %w", err)
	}
	if err := ensureColumn(db, "agents", "ip_address", "TEXT NOT NULL DEFAULT ''"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate agents.ip_address: %w", err)
	}
	if err := ensureColumn(db, "backup_policies", "hooks_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate backup_policies.hooks_json: %w", err)
	}
	st := &Store{db: db}
	var tmplCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM script_templates").Scan(&tmplCount); err == nil && tmplCount == 0 {
		_, _ = st.SeedBuiltinScriptTemplates(context.Background())
	}
	return st, nil
}

func ensureColumn(db *sql.DB, table, column, def string) error {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = db.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + def)
	return err
}

func (s *Store) Close() error {
	return s.db.Close()
}

type User struct {
	ID           string `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"-"`
	Role         string `json:"role"`
	CreatedAt    string `json:"created_at"`
}

func (s *Store) UserCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) CreateUser(ctx context.Context, username, passwordHash, role string) (User, error) {
	u := User{
		ID:           uuid.NewString(),
		Username:     username,
		PasswordHash: passwordHash,
		Role:         role,
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (id, username, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?)`,
		u.ID, u.Username, u.PasswordHash, u.Role, u.CreatedAt)
	return u, err
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, password_hash, role, created_at FROM users WHERE username = ?`, username).
		Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

func (s *Store) CreateSession(ctx context.Context, tokenHash, userID string, expiresAt time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		tokenHash, userID, expiresAt.UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339))
	return err
}

func (s *Store) GetSessionUser(ctx context.Context, tokenHash string) (User, error) {
	var u User
	var expStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT u.id, u.username, u.password_hash, u.role, u.created_at, s.expires_at
		 FROM sessions s JOIN users u ON s.user_id = u.id WHERE s.token_hash = ?`, tokenHash).
		Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.CreatedAt, &expStr)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	if exp, err := time.Parse(time.RFC3339, expStr); err == nil && time.Now().UTC().After(exp) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
		return User{}, ErrNotFound
	}
	return u, nil
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

type AgentRecord struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	Hostname     string         `json:"hostname"`
	IPAddress    string         `json:"ip_address"`
	Status       string         `json:"status"`
	OS           string         `json:"os"`
	Arch         string         `json:"arch"`
	RuntimeType  string         `json:"runtime_type"`
	Rootless     bool           `json:"rootless"`
	ProxyAgentID string         `json:"proxy_agent_id,omitempty"`
	TokenHash    string         `json:"-"`
	LastSeenAt   string         `json:"last_seen_at"`
	Capabilities map[string]any `json:"capabilities,omitempty"`
}

func (s *Store) UpsertAgent(ctx context.Context, a AgentRecord) error {
	capsBytes, _ := json.Marshal(a.Capabilities)
	rootlessInt := 0
	if a.Rootless {
		rootlessInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agents (id, name, description, hostname, ip_address, status, os, arch, runtime_type, rootless, proxy_agent_id, token_hash, last_seen_at, capabilities_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = CASE WHEN agents.name = '' OR agents.name = agents.id THEN COALESCE(NULLIF(excluded.name, ''), agents.name) ELSE agents.name END,
			description = CASE WHEN agents.description = '' THEN excluded.description ELSE agents.description END,
			hostname = COALESCE(NULLIF(excluded.hostname, ''), agents.hostname),
			ip_address = COALESCE(NULLIF(excluded.ip_address, ''), agents.ip_address),
			status = excluded.status,
			os = excluded.os,
			arch = excluded.arch,
			runtime_type = excluded.runtime_type,
			rootless = excluded.rootless,
			last_seen_at = excluded.last_seen_at,
			capabilities_json = excluded.capabilities_json,
			proxy_agent_id = COALESCE(NULLIF(excluded.proxy_agent_id, ''), agents.proxy_agent_id),
			token_hash = COALESCE(NULLIF(excluded.token_hash, ''), agents.token_hash)
	`, a.ID, a.Name, a.Description, a.Hostname, a.IPAddress, a.Status, a.OS, a.Arch, a.RuntimeType, rootlessInt, a.ProxyAgentID, a.TokenHash, a.LastSeenAt, string(capsBytes))
	return err
}

func (s *Store) UpdateAgentProxyID(ctx context.Context, id, proxyAgentID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agents SET proxy_agent_id = ? WHERE id = ?`, proxyAgentID, id)
	return err
}

func (s *Store) UpdateAgentCapabilities(ctx context.Context, id string, mutate func(caps map[string]any)) error {
	ag, err := s.GetAgent(ctx, id)
	if err != nil {
		return err
	}
	caps := make(map[string]any, len(ag.Capabilities))
	for k, v := range ag.Capabilities {
		caps[k] = v
	}
	if mutate != nil {
		mutate(caps)
	}
	capsBytes, err := json.Marshal(caps)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE agents SET capabilities_json = ? WHERE id = ?`, string(capsBytes), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateAgentStatus(ctx context.Context, id, status string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agents SET status = ?, last_seen_at = ? WHERE id = ?`,
		status, time.Now().UTC().Format(time.RFC3339), id)
	return err
}

func (s *Store) UpdateAgentName(ctx context.Context, id, name string) error {
	return s.UpdateAgentMetadata(ctx, id, &name, nil)
}

func (s *Store) UpdateAgentMetadata(ctx context.Context, id string, name *string, description *string) error {
	setClauses := make([]string, 0, 2)
	args := make([]any, 0, 3)
	if name != nil {
		setClauses = append(setClauses, "name = ?")
		args = append(args, *name)
	}
	if description != nil {
		setClauses = append(setClauses, "description = ?")
		args = append(args, *description)
	}
	if len(setClauses) == 0 {
		return nil
	}
	args = append(args, id)
	res, err := s.db.ExecContext(ctx, "UPDATE agents SET "+strings.Join(setClauses, ", ")+" WHERE id = ?", args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetAgent(ctx context.Context, id string) (AgentRecord, error) {
	var a AgentRecord
	var rootlessInt int
	var capsStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, description, hostname, ip_address, status, os, arch, runtime_type, rootless, proxy_agent_id, token_hash, last_seen_at, capabilities_json
		 FROM agents WHERE id = ?`, id).
		Scan(&a.ID, &a.Name, &a.Description, &a.Hostname, &a.IPAddress, &a.Status, &a.OS, &a.Arch, &a.RuntimeType, &rootlessInt, &a.ProxyAgentID, &a.TokenHash, &a.LastSeenAt, &capsStr)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.Rootless = rootlessInt != 0
	_ = json.Unmarshal([]byte(capsStr), &a.Capabilities)
	return a, nil
}

func (s *Store) GetAgentByTokenHash(ctx context.Context, tokenHash string) (AgentRecord, error) {
	var a AgentRecord
	if strings.TrimSpace(tokenHash) == "" {
		return a, ErrNotFound
	}
	var rootlessInt int
	var capsStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, description, hostname, ip_address, status, os, arch, runtime_type, rootless, proxy_agent_id, token_hash, last_seen_at, capabilities_json
		 FROM agents WHERE token_hash = ?`, tokenHash).
		Scan(&a.ID, &a.Name, &a.Description, &a.Hostname, &a.IPAddress, &a.Status, &a.OS, &a.Arch, &a.RuntimeType, &rootlessInt, &a.ProxyAgentID, &a.TokenHash, &a.LastSeenAt, &capsStr)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.Rootless = rootlessInt != 0
	_ = json.Unmarshal([]byte(capsStr), &a.Capabilities)
	return a, nil
}

func (s *Store) ResetAllAgentsOffline(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agents SET status = 'offline' WHERE status != 'offline'`)
	return err
}

func (s *Store) ListAgents(ctx context.Context) ([]AgentRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, description, hostname, ip_address, status, os, arch, runtime_type, rootless, proxy_agent_id, last_seen_at, capabilities_json
		 FROM agents ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AgentRecord, 0)
	for rows.Next() {
		var a AgentRecord
		var rootlessInt int
		var capsStr string
		if err := rows.Scan(&a.ID, &a.Name, &a.Description, &a.Hostname, &a.IPAddress, &a.Status, &a.OS, &a.Arch, &a.RuntimeType, &rootlessInt, &a.ProxyAgentID, &a.LastSeenAt, &capsStr); err != nil {
			return nil, err
		}
		a.Rootless = rootlessInt != 0
		_ = json.Unmarshal([]byte(capsStr), &a.Capabilities)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAgent(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM agents WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAgentForMigration removes an Agent and its migrated stack records in a single transaction.
func (s *Store) DeleteAgentForMigration(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM stacks WHERE id IN (SELECT stack_id FROM stack_deployments WHERE agent_id = ?)`, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM agents WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (s *Store) CreateEnrollmentToken(ctx context.Context, tokenHash, agentID, agentName string, expiresAt time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO enrollment_tokens (token_hash, agent_id, agent_name, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`,
		tokenHash, agentID, agentName, expiresAt.UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339))
	return err
}

func (s *Store) ConsumeEnrollmentToken(ctx context.Context, tokenHash string) (agentID, agentName string, err error) {
	var expStr, usedAt string
	err = s.db.QueryRowContext(ctx,
		`SELECT agent_id, agent_name, expires_at, used_at FROM enrollment_tokens WHERE token_hash = ?`, tokenHash).
		Scan(&agentID, &agentName, &expStr, &usedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if usedAt != "" {
		return "", "", errors.New("enrollment token already used")
	}
	if exp, pErr := time.Parse(time.RFC3339, expStr); pErr == nil && time.Now().UTC().After(exp) {
		return "", "", errors.New("enrollment token expired")
	}
	_, err = s.db.ExecContext(ctx, `UPDATE enrollment_tokens SET used_at = ? WHERE token_hash = ?`,
		time.Now().UTC().Format(time.RFC3339), tokenHash)
	return agentID, agentName, err
}

// ValidateRegistryToken checks whether tokenHash matches either an active agent token
// or an unused, unexpired enrollment token without consuming it.
func (s *Store) ValidateRegistryToken(ctx context.Context, tokenHash string) (bool, error) {
	if tokenHash == "" {
		return false, nil
	}
	var dummy int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM agents WHERE token_hash = ? LIMIT 1`, tokenHash).Scan(&dummy)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	var expStr, usedAt string
	err = s.db.QueryRowContext(ctx,
		`SELECT expires_at, used_at FROM enrollment_tokens WHERE token_hash = ? LIMIT 1`, tokenHash).
		Scan(&expStr, &usedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if usedAt != "" {
		return false, nil
	}
	if exp, pErr := time.Parse(time.RFC3339, expStr); pErr == nil && time.Now().UTC().After(exp) {
		return false, nil
	}
	return true, nil
}

type StackWeblink struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	URL      string `json:"url"`
	ViaProxy bool   `json:"via_proxy"`
}

type StackRecord struct {
	ID                  string                       `json:"id"`
	Name                string                       `json:"name"`
	AgentID             string                       `json:"agent_id"`
	AgentName           string                       `json:"agent_name,omitempty"`
	State               string                       `json:"state"`
	ComposeYAML         string                       `json:"compose_yaml"`
	EnvPlaintext        string                       `json:"env_plaintext,omitempty"`
	EnvAgeBlob          string                       `json:"-"`
	HasSecrets          bool                         `json:"has_secrets,omitempty"`
	GitCommitSHA        string                       `json:"git_commit_sha,omitempty"`
	OverrideYAML        string                       `json:"override_yaml,omitempty"`
	PortabilityWarnings []runtime.PortabilityWarning `json:"portability_warnings"`
	Allocations         []IPAllocationRecord         `json:"allocations,omitempty"`
	Weblinks            []StackWeblink               `json:"weblinks"`
	LastDeployedAt      string                       `json:"last_deployed_at,omitempty"`
	UpdatedAt           string                       `json:"updated_at"`
}

func (s *Store) UpsertStack(ctx context.Context, st StackRecord) (StackRecord, error) {
	if st.ID == "" {
		st.ID = uuid.NewString()
	}
	if st.State == "" {
		st.State = "draft"
	}
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	warnBytes, _ := json.Marshal(st.PortabilityWarnings)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return st, err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO stacks (id, name, compose_yaml, env_plaintext, env_age_blob, git_commit_sha, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			compose_yaml = excluded.compose_yaml,
			env_plaintext = excluded.env_plaintext,
			env_age_blob = excluded.env_age_blob,
			git_commit_sha = CASE WHEN excluded.git_commit_sha <> '' THEN excluded.git_commit_sha ELSE stacks.git_commit_sha END,
			updated_at = excluded.updated_at
	`, st.ID, st.Name, st.ComposeYAML, st.EnvPlaintext, st.EnvAgeBlob, st.GitCommitSHA, st.UpdatedAt)
	if err != nil {
		return st, err
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO stack_deployments (id, stack_id, agent_id, state, last_deployed_at, portability_warnings_json)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(stack_id) DO UPDATE SET
			agent_id = excluded.agent_id,
			state = excluded.state,
			portability_warnings_json = excluded.portability_warnings_json
	`, uuid.NewString(), st.ID, st.AgentID, st.State, st.LastDeployedAt, string(warnBytes))
	if err != nil {
		return st, err
	}

	if err := tx.Commit(); err != nil {
		return st, err
	}
	return s.GetStack(ctx, st.ID)
}

func (s *Store) UpdateStackDeploymentState(ctx context.Context, stackID, state, deployedAt string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE stack_deployments SET state = ?, last_deployed_at = ? WHERE stack_id = ?`,
		state, deployedAt, stackID)
	return err
}

func (s *Store) UpdateStackAgent(ctx context.Context, stackID, agentID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE stack_deployments SET agent_id = ? WHERE stack_id = ?`,
		agentID, stackID)
	return err
}

func (s *Store) UpdateStackGitCommit(ctx context.Context, stackID, sha string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE stacks SET git_commit_sha = ? WHERE id = ?`,
		sha, stackID)
	return err
}

func (s *Store) UpdateStackWeblinks(ctx context.Context, stackID string, links []StackWeblink) ([]StackWeblink, error) {
	cleaned := make([]StackWeblink, 0, len(links))
	for _, l := range links {
		rawURL := strings.TrimSpace(l.URL)
		if rawURL == "" {
			continue
		}
		parsed, err := url.Parse(rawURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return nil, fmt.Errorf("invalid weblink URL %q (only http:// or https:// allowed)", rawURL)
		}
		id := strings.TrimSpace(l.ID)
		if id == "" {
			id = uuid.NewString()
		}
		label := strings.TrimSpace(l.Label)
		if label == "" {
			label = parsed.Host
		}
		cleaned = append(cleaned, StackWeblink{
			ID:       id,
			Label:    label,
			URL:      rawURL,
			ViaProxy: l.ViaProxy,
		})
	}
	rawJSON, err := json.Marshal(cleaned)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.ExecContext(ctx, `UPDATE stacks SET weblinks_json = ?, updated_at = ? WHERE id = ?`, string(rawJSON), now, stackID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return cleaned, nil
}

func (s *Store) GetStack(ctx context.Context, id string) (StackRecord, error) {
	var st StackRecord
	var warnStr string
	var linksStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT s.id, s.name, d.agent_id, COALESCE(a.name, ''), d.state, s.compose_yaml, s.env_plaintext, s.env_age_blob, s.git_commit_sha, d.last_deployed_at, d.portability_warnings_json, COALESCE(s.weblinks_json, '[]'), s.updated_at
		FROM stacks s
		JOIN stack_deployments d ON d.stack_id = s.id
		LEFT JOIN agents a ON a.id = d.agent_id
		WHERE s.id = ? OR s.name = ?
	`, id, id).Scan(&st.ID, &st.Name, &st.AgentID, &st.AgentName, &st.State, &st.ComposeYAML, &st.EnvPlaintext, &st.EnvAgeBlob, &st.GitCommitSHA, &st.LastDeployedAt, &warnStr, &linksStr, &st.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return st, ErrNotFound
	}
	if err != nil {
		return st, err
	}
	st.HasSecrets = st.EnvAgeBlob != "" || st.EnvPlaintext != ""
	_ = json.Unmarshal([]byte(warnStr), &st.PortabilityWarnings)
	if st.PortabilityWarnings == nil {
		st.PortabilityWarnings = []runtime.PortabilityWarning{}
	}
	_ = json.Unmarshal([]byte(linksStr), &st.Weblinks)
	if st.Weblinks == nil {
		st.Weblinks = []StackWeblink{}
	}
	allocs, err := s.ListAllocationsByStack(ctx, st.ID)
	if err == nil {
		st.Allocations = allocs
		st.OverrideYAML = buildOverrideYAMLFromAllocs(allocs)
	}
	return st, nil
}

func (s *Store) ListStacks(ctx context.Context) ([]StackRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.name, d.agent_id, COALESCE(a.name, ''), d.state, s.compose_yaml, (s.env_age_blob <> '' OR s.env_plaintext <> ''), s.git_commit_sha, d.last_deployed_at, d.portability_warnings_json, COALESCE(s.weblinks_json, '[]'), s.updated_at
		FROM stacks s
		JOIN stack_deployments d ON d.stack_id = s.id
		LEFT JOIN agents a ON a.id = d.agent_id
		ORDER BY s.name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]StackRecord, 0)
	for rows.Next() {
		var st StackRecord
		var warnStr string
		var linksStr string
		if err := rows.Scan(&st.ID, &st.Name, &st.AgentID, &st.AgentName, &st.State, &st.ComposeYAML, &st.HasSecrets, &st.GitCommitSHA, &st.LastDeployedAt, &warnStr, &linksStr, &st.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(warnStr), &st.PortabilityWarnings)
		if st.PortabilityWarnings == nil {
			st.PortabilityWarnings = []runtime.PortabilityWarning{}
		}
		_ = json.Unmarshal([]byte(linksStr), &st.Weblinks)
		if st.Weblinks == nil {
			st.Weblinks = []StackWeblink{}
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ListStacksWithSecrets returns all stacks including their env_plaintext and env_age_blob for key migration and Git sync.
func (s *Store) ListStacksWithSecrets(ctx context.Context) ([]StackRecord, error) {
	list, err := s.ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]StackRecord, 0, len(list))
	for _, item := range list {
		full, gErr := s.GetStack(ctx, item.ID)
		if gErr == nil {
			out = append(out, full)
		}
	}
	return out, nil
}

func (s *Store) DeleteStack(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM stacks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

type NetworkRecord struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Driver        string            `json:"driver"`
	IPvLANMode    string            `json:"ipvlan_mode,omitempty"`
	Subnet        string            `json:"subnet"`
	Gateway       string            `json:"gateway,omitempty"`
	IPRange       string            `json:"ip_range,omitempty"`
	VLANID        int               `json:"vlan_id,omitempty"`
	Internal      bool              `json:"internal"`
	AgentBindings map[string]string `json:"agent_bindings"`
}

type IPAllocationRecord struct {
	ID          string `json:"id"`
	NetworkID   string `json:"network_id"`
	NetworkName string `json:"network_name,omitempty"`
	StackID     string `json:"stack_id"`
	StackName   string `json:"stack_name,omitempty"`
	ServiceName string `json:"service_name"`
	IPv4Address string `json:"ipv4_address"`
	MACAddress  string `json:"mac_address,omitempty"`
}

func (s *Store) UpsertNetwork(ctx context.Context, n NetworkRecord) (NetworkRecord, error) {
	if n.ID == "" {
		n.ID = uuid.NewString()
	}
	if n.AgentBindings == nil {
		n.AgentBindings = map[string]string{}
	}
	bindingsBytes, _ := json.Marshal(n.AgentBindings)
	internalInt := 0
	if n.Internal {
		internalInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO networks (id, name, driver, ipvlan_mode, subnet, gateway, ip_range, vlan_id, internal, agent_bindings_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			driver = excluded.driver,
			ipvlan_mode = excluded.ipvlan_mode,
			subnet = excluded.subnet,
			gateway = excluded.gateway,
			ip_range = excluded.ip_range,
			vlan_id = excluded.vlan_id,
			internal = excluded.internal,
			agent_bindings_json = excluded.agent_bindings_json
	`, n.ID, n.Name, n.Driver, n.IPvLANMode, n.Subnet, n.Gateway, n.IPRange, n.VLANID, internalInt, string(bindingsBytes))
	if err != nil {
		return n, err
	}
	return s.GetNetwork(ctx, n.ID)
}

func (s *Store) GetNetwork(ctx context.Context, idOrName string) (NetworkRecord, error) {
	var n NetworkRecord
	var internalInt int
	var bindingsStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, driver, ipvlan_mode, subnet, gateway, ip_range, vlan_id, internal, agent_bindings_json
		FROM networks WHERE id = ? OR name = ?
	`, idOrName, idOrName).Scan(&n.ID, &n.Name, &n.Driver, &n.IPvLANMode, &n.Subnet, &n.Gateway, &n.IPRange, &n.VLANID, &internalInt, &bindingsStr)
	if errors.Is(err, sql.ErrNoRows) {
		return n, ErrNotFound
	}
	if err != nil {
		return n, err
	}
	n.Internal = internalInt != 0
	_ = json.Unmarshal([]byte(bindingsStr), &n.AgentBindings)
	if n.AgentBindings == nil {
		n.AgentBindings = map[string]string{}
	}
	return n, nil
}

func (s *Store) ListNetworks(ctx context.Context) ([]NetworkRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, driver, ipvlan_mode, subnet, gateway, ip_range, vlan_id, internal, agent_bindings_json
		FROM networks ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]NetworkRecord, 0)
	for rows.Next() {
		var n NetworkRecord
		var internalInt int
		var bindingsStr string
		if err := rows.Scan(&n.ID, &n.Name, &n.Driver, &n.IPvLANMode, &n.Subnet, &n.Gateway, &n.IPRange, &n.VLANID, &internalInt, &bindingsStr); err != nil {
			return nil, err
		}
		n.Internal = internalInt != 0
		_ = json.Unmarshal([]byte(bindingsStr), &n.AgentBindings)
		if n.AgentBindings == nil {
			n.AgentBindings = map[string]string{}
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) DeleteNetwork(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM networks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CreateAllocation(ctx context.Context, a IPAllocationRecord) (IPAllocationRecord, error) {
	if a.ID == "" {
		a.ID = uuid.NewString()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO ip_allocations (id, network_id, stack_id, service_name, ipv4_address, mac_address)
		VALUES (?, ?, ?, ?, ?, ?)
	`, a.ID, a.NetworkID, a.StackID, a.ServiceName, a.IPv4Address, a.MACAddress)
	return a, err
}

func (s *Store) ListAllocationsByNetwork(ctx context.Context, networkID string) ([]IPAllocationRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.network_id, n.name, a.stack_id, COALESCE(s.name, ''), a.service_name, a.ipv4_address, a.mac_address
		FROM ip_allocations a
		JOIN networks n ON n.id = a.network_id
		LEFT JOIN stacks s ON s.id = a.stack_id
		WHERE a.network_id = ?
		ORDER BY a.ipv4_address
	`, networkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]IPAllocationRecord, 0)
	for rows.Next() {
		var r IPAllocationRecord
		if err := rows.Scan(&r.ID, &r.NetworkID, &r.NetworkName, &r.StackID, &r.StackName, &r.ServiceName, &r.IPv4Address, &r.MACAddress); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ListAllocationsByStack(ctx context.Context, stackID string) ([]IPAllocationRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.network_id, n.name, a.stack_id, COALESCE(s.name, ''), a.service_name, a.ipv4_address, a.mac_address
		FROM ip_allocations a
		JOIN networks n ON n.id = a.network_id
		LEFT JOIN stacks s ON s.id = a.stack_id
		WHERE a.stack_id = ?
		ORDER BY a.service_name, n.name
	`, stackID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]IPAllocationRecord, 0)
	for rows.Next() {
		var r IPAllocationRecord
		if err := rows.Scan(&r.ID, &r.NetworkID, &r.NetworkName, &r.StackID, &r.StackName, &r.ServiceName, &r.IPv4Address, &r.MACAddress); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAllocation(ctx context.Context, networkID, allocID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM ip_allocations WHERE id = ? AND network_id = ?`, allocID, networkID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) RecordAudit(ctx context.Context, actor, action, resource string, details any) {
	b, _ := json.Marshal(details)
	_, _ = s.db.ExecContext(ctx,
		`INSERT INTO audit_events (id, actor, action, resource, details_json, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), actor, action, resource, string(b), time.Now().UTC().Format(time.RFC3339))
}

type GitConfigRecord struct {
	RemoteURL          string   `json:"remote_url"`
	Branch             string   `json:"branch"`
	AuthType           string   `json:"auth_type"`
	HTTPSUsername      string   `json:"https_username,omitempty"`
	CredentialsAgeBlob string   `json:"-"`
	HasCredentials     bool     `json:"has_credentials"`
	AutoPush           bool     `json:"auto_push"`
	Status             string   `json:"status"`
	LastCommitSHA      string   `json:"last_commit_sha,omitempty"`
	LastSyncAt         string   `json:"last_sync_at,omitempty"`
	LastError          string   `json:"last_error,omitempty"`
	ConflictFiles      []string `json:"conflict_files,omitempty"`
	UpdatedAt          string   `json:"updated_at,omitempty"`
}

func (s *Store) GetGitConfig(ctx context.Context) (GitConfigRecord, error) {
	cfg := GitConfigRecord{
		Branch:   "main",
		AuthType: "none",
		Status:   "unconfigured",
	}
	var autoPushInt int
	var conflictsStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT remote_url, branch, auth_type, https_username, credentials_age_blob, auto_push, status, last_commit_sha, last_sync_at, last_error, conflict_files_json, updated_at
		FROM git_config WHERE id = 1
	`).Scan(&cfg.RemoteURL, &cfg.Branch, &cfg.AuthType, &cfg.HTTPSUsername, &cfg.CredentialsAgeBlob, &autoPushInt, &cfg.Status, &cfg.LastCommitSHA, &cfg.LastSyncAt, &cfg.LastError, &conflictsStr, &cfg.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	cfg.AutoPush = autoPushInt != 0
	cfg.HasCredentials = cfg.CredentialsAgeBlob != ""
	_ = json.Unmarshal([]byte(conflictsStr), &cfg.ConflictFiles)
	return cfg, nil
}

func (s *Store) SaveGitConfig(ctx context.Context, cfg GitConfigRecord) error {
	if cfg.Branch == "" {
		cfg.Branch = "main"
	}
	if cfg.AuthType == "" {
		cfg.AuthType = "none"
	}
	if cfg.Status == "" {
		cfg.Status = "unconfigured"
	}
	cfg.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	conflictsJSON, _ := json.Marshal(cfg.ConflictFiles)
	if cfg.ConflictFiles == nil {
		conflictsJSON = []byte("[]")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO git_config (id, remote_url, branch, auth_type, https_username, credentials_age_blob, auto_push, status, last_commit_sha, last_sync_at, last_error, conflict_files_json, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			remote_url = excluded.remote_url,
			branch = excluded.branch,
			auth_type = excluded.auth_type,
			https_username = excluded.https_username,
			credentials_age_blob = excluded.credentials_age_blob,
			auto_push = excluded.auto_push,
			status = excluded.status,
			last_commit_sha = excluded.last_commit_sha,
			last_sync_at = excluded.last_sync_at,
			last_error = excluded.last_error,
			conflict_files_json = excluded.conflict_files_json,
			updated_at = excluded.updated_at
	`, cfg.RemoteURL, cfg.Branch, cfg.AuthType, cfg.HTTPSUsername, cfg.CredentialsAgeBlob, boolToInt(cfg.AutoPush), cfg.Status, cfg.LastCommitSHA, cfg.LastSyncAt, cfg.LastError, string(conflictsJSON), cfg.UpdatedAt)
	return err
}

type BackupTargetRecord struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Type               string `json:"type"`
	URI                string `json:"uri"`
	MountRoot          string `json:"mount_root,omitempty"`
	MarkerFile         string `json:"marker_file,omitempty"`
	RequireMountpoint  bool   `json:"require_mountpoint"`
	CredentialsAgeBlob string `json:"-"`
	HasCredentials     bool   `json:"has_credentials"`
	CreatedAt          string `json:"created_at"`
}

func (s *Store) UpsertBackupTarget(ctx context.Context, t BackupTargetRecord) (BackupTargetRecord, error) {
	if t.ID == "" {
		t.ID = uuid.NewString()
	}
	if t.CreatedAt == "" {
		t.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO backup_targets (id, name, type, uri, mount_root, marker_file, require_mountpoint, credentials_age_blob, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			type = excluded.type,
			uri = excluded.uri,
			mount_root = excluded.mount_root,
			marker_file = excluded.marker_file,
			require_mountpoint = excluded.require_mountpoint,
			credentials_age_blob = CASE WHEN excluded.credentials_age_blob <> '' THEN excluded.credentials_age_blob ELSE backup_targets.credentials_age_blob END
	`, t.ID, t.Name, t.Type, t.URI, t.MountRoot, t.MarkerFile, boolToInt(t.RequireMountpoint), t.CredentialsAgeBlob, t.CreatedAt)
	if err != nil {
		return t, err
	}
	return s.GetBackupTarget(ctx, t.ID)
}

func (s *Store) GetBackupTarget(ctx context.Context, id string) (BackupTargetRecord, error) {
	var t BackupTargetRecord
	var reqMP int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, type, uri, mount_root, marker_file, require_mountpoint, credentials_age_blob, created_at
		FROM backup_targets WHERE id = ? OR name = ?
	`, id, id).Scan(&t.ID, &t.Name, &t.Type, &t.URI, &t.MountRoot, &t.MarkerFile, &reqMP, &t.CredentialsAgeBlob, &t.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	t.RequireMountpoint = reqMP != 0
	t.HasCredentials = t.CredentialsAgeBlob != ""
	return t, nil
}

func (s *Store) ListBackupTargets(ctx context.Context) ([]BackupTargetRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, type, uri, mount_root, marker_file, require_mountpoint, credentials_age_blob, created_at
		FROM backup_targets ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BackupTargetRecord, 0)
	for rows.Next() {
		var t BackupTargetRecord
		var reqMP int
		if err := rows.Scan(&t.ID, &t.Name, &t.Type, &t.URI, &t.MountRoot, &t.MarkerFile, &reqMP, &t.CredentialsAgeBlob, &t.CreatedAt); err != nil {
			return nil, err
		}
		t.RequireMountpoint = reqMP != 0
		t.HasCredentials = t.CredentialsAgeBlob != ""
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteBackupTarget(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM backup_targets WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

type ScriptParamDef struct {
	Name         string `json:"name"`
	DefaultValue string `json:"default_value,omitempty"`
	Description  string `json:"description,omitempty"`
}

type ScriptTemplateRecord struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Category    string           `json:"category"` // postgres | mariadb | custom | ...
	Target      string           `json:"target"`   // host | container
	Shell       string           `json:"shell"`
	Script      string           `json:"script"`
	Params      []ScriptParamDef `json:"params"`
	TimeoutSec  int              `json:"timeout_sec"`
	IsBuiltin   bool             `json:"is_builtin"`
	CreatedAt   string           `json:"created_at"`
	UpdatedAt   string           `json:"updated_at"`
}

type BackupHookBinding struct {
	ID         string            `json:"id"`
	TemplateID string            `json:"template_id"`
	Phase      string            `json:"phase"` // pre_backup | post_backup | pre_restore | post_restore
	Service    string            `json:"service,omitempty"`
	Params     map[string]string `json:"params,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
	RunOnError bool              `json:"run_on_error,omitempty"`
	Enabled    bool              `json:"enabled"`
}

type BackupPolicyRecord struct {
	ID                string                           `json:"id"`
	StackID           string                           `json:"stack_id"`
	StackName         string                           `json:"stack_name,omitempty"`
	TargetID          string                           `json:"target_id"`
	TargetName        string                           `json:"target_name,omitempty"`
	ScheduleCron      string                           `json:"schedule_cron"`
	StrategyOverrides []protocol.BackupServiceStrategy `json:"strategy_overrides"`
	Hooks             []BackupHookBinding              `json:"hooks"`
	Excludes          []string                         `json:"excludes"`
	KeepDaily         int                              `json:"keep_daily"`
	KeepWeekly        int                              `json:"keep_weekly"`
	KeepMonthly       int                              `json:"keep_monthly"`
	Prune             bool                             `json:"prune"`
	Enabled           bool                             `json:"enabled"`
	LastRunAt         string                           `json:"last_run_at,omitempty"`
	CreatedAt         string                           `json:"created_at"`
}

func (s *Store) UpsertBackupPolicy(ctx context.Context, p BackupPolicyRecord) (BackupPolicyRecord, error) {
	if p.ID == "" {
		p.ID = uuid.NewString()
	}
	if p.CreatedAt == "" {
		p.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if p.StrategyOverrides == nil {
		p.StrategyOverrides = []protocol.BackupServiceStrategy{}
	}
	if p.Hooks == nil {
		p.Hooks = []BackupHookBinding{}
	}
	if p.Excludes == nil {
		p.Excludes = []string{}
	}
	stratJSON, _ := json.Marshal(p.StrategyOverrides)
	hooksJSON, _ := json.Marshal(p.Hooks)
	exJSON, _ := json.Marshal(p.Excludes)

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO backup_policies (id, stack_id, target_id, schedule_cron, strategy_overrides_json, hooks_json, excludes_json, keep_daily, keep_weekly, keep_monthly, prune, enabled, last_run_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			stack_id = excluded.stack_id,
			target_id = excluded.target_id,
			schedule_cron = excluded.schedule_cron,
			strategy_overrides_json = excluded.strategy_overrides_json,
			hooks_json = excluded.hooks_json,
			excludes_json = excluded.excludes_json,
			keep_daily = excluded.keep_daily,
			keep_weekly = excluded.keep_weekly,
			keep_monthly = excluded.keep_monthly,
			prune = excluded.prune,
			enabled = excluded.enabled
	`, p.ID, p.StackID, p.TargetID, p.ScheduleCron, string(stratJSON), string(hooksJSON), string(exJSON), p.KeepDaily, p.KeepWeekly, p.KeepMonthly, boolToInt(p.Prune), boolToInt(p.Enabled), p.LastRunAt, p.CreatedAt)
	if err != nil {
		return p, err
	}
	return s.GetBackupPolicy(ctx, p.ID)
}

func (s *Store) GetBackupPolicy(ctx context.Context, id string) (BackupPolicyRecord, error) {
	var p BackupPolicyRecord
	var stratStr, hooksStr, exStr string
	var pruneInt, enabledInt int
	err := s.db.QueryRowContext(ctx, `
		SELECT bp.id, bp.stack_id, COALESCE(s.name, ''), bp.target_id, COALESCE(bt.name, ''), bp.schedule_cron,
		       bp.strategy_overrides_json, bp.hooks_json, bp.excludes_json, bp.keep_daily, bp.keep_weekly, bp.keep_monthly, bp.prune, bp.enabled, bp.last_run_at, bp.created_at
		FROM backup_policies bp
		LEFT JOIN stacks s ON s.id = bp.stack_id
		LEFT JOIN backup_targets bt ON bt.id = bp.target_id
		WHERE bp.id = ?
	`, id).Scan(&p.ID, &p.StackID, &p.StackName, &p.TargetID, &p.TargetName, &p.ScheduleCron, &stratStr, &hooksStr, &exStr, &p.KeepDaily, &p.KeepWeekly, &p.KeepMonthly, &pruneInt, &enabledInt, &p.LastRunAt, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.Prune = pruneInt != 0
	p.Enabled = enabledInt != 0
	_ = json.Unmarshal([]byte(stratStr), &p.StrategyOverrides)
	_ = json.Unmarshal([]byte(hooksStr), &p.Hooks)
	_ = json.Unmarshal([]byte(exStr), &p.Excludes)
	if p.StrategyOverrides == nil {
		p.StrategyOverrides = []protocol.BackupServiceStrategy{}
	}
	if p.Hooks == nil {
		p.Hooks = []BackupHookBinding{}
	}
	if p.Excludes == nil {
		p.Excludes = []string{}
	}
	return p, nil
}

func (s *Store) ListBackupPolicies(ctx context.Context) ([]BackupPolicyRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT bp.id, bp.stack_id, COALESCE(s.name, ''), bp.target_id, COALESCE(bt.name, ''), bp.schedule_cron,
		       bp.strategy_overrides_json, bp.hooks_json, bp.excludes_json, bp.keep_daily, bp.keep_weekly, bp.keep_monthly, bp.prune, bp.enabled, bp.last_run_at, bp.created_at
		FROM backup_policies bp
		LEFT JOIN stacks s ON s.id = bp.stack_id
		LEFT JOIN backup_targets bt ON bt.id = bp.target_id
		ORDER BY s.name, bp.created_at
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BackupPolicyRecord, 0)
	for rows.Next() {
		var p BackupPolicyRecord
		var stratStr, hooksStr, exStr string
		var pruneInt, enabledInt int
		if err := rows.Scan(&p.ID, &p.StackID, &p.StackName, &p.TargetID, &p.TargetName, &p.ScheduleCron, &stratStr, &hooksStr, &exStr, &p.KeepDaily, &p.KeepWeekly, &p.KeepMonthly, &pruneInt, &enabledInt, &p.LastRunAt, &p.CreatedAt); err != nil {
			return nil, err
		}
		p.Prune = pruneInt != 0
		p.Enabled = enabledInt != 0
		_ = json.Unmarshal([]byte(stratStr), &p.StrategyOverrides)
		_ = json.Unmarshal([]byte(hooksStr), &p.Hooks)
		_ = json.Unmarshal([]byte(exStr), &p.Excludes)
		if p.StrategyOverrides == nil {
			p.StrategyOverrides = []protocol.BackupServiceStrategy{}
		}
		if p.Hooks == nil {
			p.Hooks = []BackupHookBinding{}
		}
		if p.Excludes == nil {
			p.Excludes = []string{}
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) UpdateBackupPolicyLastRun(ctx context.Context, policyID, lastRunAt string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE backup_policies SET last_run_at = ? WHERE id = ?`, lastRunAt, policyID)
	return err
}

func (s *Store) DeleteBackupPolicy(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM backup_policies WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

type BackupRunRecord struct {
	ID           string `json:"id"`
	PolicyID     string `json:"policy_id,omitempty"`
	StackID      string `json:"stack_id"`
	StackName    string `json:"stack_name"`
	AgentID      string `json:"agent_id"`
	TargetID     string `json:"target_id"`
	Trigger      string `json:"trigger"`
	Status       string `json:"status"` // running | success | failed
	SnapshotID   string `json:"snapshot_id,omitempty"`
	BytesAdded   int64  `json:"bytes_added"`
	DurationMs   int64  `json:"duration_ms"`
	ErrorMessage string `json:"error_message,omitempty"`
	StartedAt    string `json:"started_at"`
	FinishedAt   string `json:"finished_at,omitempty"`
}

func (s *Store) CreateBackupRun(ctx context.Context, r BackupRunRecord) (BackupRunRecord, error) {
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	if r.StartedAt == "" {
		r.StartedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO backup_runs (id, policy_id, stack_id, stack_name, agent_id, target_id, trigger, status, snapshot_id, bytes_added, duration_ms, error_message, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, r.ID, r.PolicyID, r.StackID, r.StackName, r.AgentID, r.TargetID, r.Trigger, r.Status, r.SnapshotID, r.BytesAdded, r.DurationMs, r.ErrorMessage, r.StartedAt, r.FinishedAt)
	return r, err
}

func (s *Store) FinishBackupRun(ctx context.Context, r BackupRunRecord) error {
	if r.FinishedAt == "" {
		r.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE backup_runs
		SET status = ?, snapshot_id = ?, bytes_added = ?, duration_ms = ?, error_message = ?, finished_at = ?
		WHERE id = ?
	`, r.Status, r.SnapshotID, r.BytesAdded, r.DurationMs, r.ErrorMessage, r.FinishedAt, r.ID)
	return err
}

func (s *Store) ListBackupRuns(ctx context.Context, stackID, status string, limit int) ([]BackupRunRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT id, policy_id, stack_id, stack_name, agent_id, target_id, trigger, status, snapshot_id, bytes_added, duration_ms, error_message, started_at, finished_at FROM backup_runs WHERE 1=1`
	var args []any
	if stackID != "" {
		query += ` AND stack_id = ?`
		args = append(args, stackID)
	}
	if status != "" {
		query += ` AND status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY started_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BackupRunRecord, 0)
	for rows.Next() {
		var r BackupRunRecord
		if err := rows.Scan(&r.ID, &r.PolicyID, &r.StackID, &r.StackName, &r.AgentID, &r.TargetID, &r.Trigger, &r.Status, &r.SnapshotID, &r.BytesAdded, &r.DurationMs, &r.ErrorMessage, &r.StartedAt, &r.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type NotificationChannelRecord struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Type               string `json:"type"` // webhook | ntfy | discord
	Endpoint           string `json:"endpoint"`
	CredentialsAgeBlob string `json:"-"`
	HasCredentials     bool   `json:"has_credentials"`
	Enabled            bool   `json:"enabled"`
	CreatedAt          string `json:"created_at"`
}

func (s *Store) CreateNotificationChannel(ctx context.Context, ch NotificationChannelRecord) (NotificationChannelRecord, error) {
	if ch.ID == "" {
		ch.ID = uuid.NewString()
	}
	if ch.CreatedAt == "" {
		ch.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO notification_channels (id, name, type, endpoint, credentials_age_blob, enabled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, ch.ID, ch.Name, ch.Type, ch.Endpoint, ch.CredentialsAgeBlob, boolToInt(ch.Enabled), ch.CreatedAt)
	if err != nil {
		return ch, err
	}
	ch.HasCredentials = ch.CredentialsAgeBlob != ""
	return ch, nil
}

func (s *Store) ListNotificationChannels(ctx context.Context) ([]NotificationChannelRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, type, endpoint, credentials_age_blob, enabled, created_at
		FROM notification_channels ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]NotificationChannelRecord, 0)
	for rows.Next() {
		var c NotificationChannelRecord
		var en int
		if err := rows.Scan(&c.ID, &c.Name, &c.Type, &c.Endpoint, &c.CredentialsAgeBlob, &en, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.Enabled = en != 0
		c.HasCredentials = c.CredentialsAgeBlob != ""
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) DeleteNotificationChannel(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notification_channels WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

type UpdatePolicyRecord struct {
	ID                    string   `json:"id"`
	StackID               string   `json:"stack_id"`
	StackName             string   `json:"stack_name,omitempty"`
	Mode                  string   `json:"mode"`           // off | notify | auto
	ImageDelivery         string   `json:"image_delivery"` // agent_pull | hub_push
	ScheduleCron          string   `json:"schedule_cron"`
	TagStrategy           string   `json:"tag_strategy"` // same_tag | semver_patch | semver_minor
	AllowPrerelease       bool     `json:"allow_prerelease"`
	PreUpdateBackup       bool     `json:"pre_update_backup"`
	HealthcheckTimeoutSec int      `json:"healthcheck_timeout_sec"`
	AutoRollback          bool     `json:"auto_rollback"`
	ExcludeServices       []string `json:"exclude_services"`
	LastCheckedAt         string   `json:"last_checked_at,omitempty"`
	UpdatedAt             string   `json:"updated_at"`
}

func (s *Store) UpsertUpdatePolicy(ctx context.Context, p UpdatePolicyRecord) (UpdatePolicyRecord, error) {
	if p.ID == "" {
		p.ID = uuid.NewString()
	}
	if p.Mode == "" {
		p.Mode = "notify"
	}
	if p.ImageDelivery == "" {
		p.ImageDelivery = "agent_pull"
	}
	if p.TagStrategy == "" {
		p.TagStrategy = "same_tag"
	}
	if p.HealthcheckTimeoutSec <= 0 {
		p.HealthcheckTimeoutSec = 120
	}
	if p.ExcludeServices == nil {
		p.ExcludeServices = []string{}
	}
	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	exJSON, _ := json.Marshal(p.ExcludeServices)

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO update_policies (id, stack_id, mode, image_delivery, schedule_cron, tag_strategy, allow_prerelease, pre_update_backup, healthcheck_timeout_sec, auto_rollback, exclude_services_json, last_checked_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(stack_id) DO UPDATE SET
			mode = excluded.mode,
			image_delivery = excluded.image_delivery,
			schedule_cron = excluded.schedule_cron,
			tag_strategy = excluded.tag_strategy,
			allow_prerelease = excluded.allow_prerelease,
			pre_update_backup = excluded.pre_update_backup,
			healthcheck_timeout_sec = excluded.healthcheck_timeout_sec,
			auto_rollback = excluded.auto_rollback,
			exclude_services_json = excluded.exclude_services_json,
			updated_at = excluded.updated_at
	`, p.ID, p.StackID, p.Mode, p.ImageDelivery, p.ScheduleCron, p.TagStrategy, boolToInt(p.AllowPrerelease), boolToInt(p.PreUpdateBackup), p.HealthcheckTimeoutSec, boolToInt(p.AutoRollback), string(exJSON), p.LastCheckedAt, p.UpdatedAt)
	if err != nil {
		return p, err
	}
	return s.GetUpdatePolicy(ctx, p.StackID)
}

func (s *Store) GetUpdatePolicy(ctx context.Context, stackID string) (UpdatePolicyRecord, error) {
	var p UpdatePolicyRecord
	var exStr string
	var allowPre, preBak, autoRB int
	err := s.db.QueryRowContext(ctx, `
		SELECT up.id, up.stack_id, COALESCE(s.name, ''), up.mode, up.image_delivery, up.schedule_cron, up.tag_strategy,
		       up.allow_prerelease, up.pre_update_backup, up.healthcheck_timeout_sec, up.auto_rollback,
		       up.exclude_services_json, up.last_checked_at, up.updated_at
		FROM update_policies up
		LEFT JOIN stacks s ON s.id = up.stack_id
		WHERE up.stack_id = ?
	`, stackID).Scan(&p.ID, &p.StackID, &p.StackName, &p.Mode, &p.ImageDelivery, &p.ScheduleCron, &p.TagStrategy, &allowPre, &preBak, &p.HealthcheckTimeoutSec, &autoRB, &exStr, &p.LastCheckedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	if p.ImageDelivery == "" {
		p.ImageDelivery = "agent_pull"
	}
	p.AllowPrerelease = allowPre != 0
	p.PreUpdateBackup = preBak != 0
	p.AutoRollback = autoRB != 0
	_ = json.Unmarshal([]byte(exStr), &p.ExcludeServices)
	if p.ExcludeServices == nil {
		p.ExcludeServices = []string{}
	}
	return p, nil
}

func (s *Store) ListUpdatePolicies(ctx context.Context) ([]UpdatePolicyRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT up.id, up.stack_id, COALESCE(s.name, ''), up.mode, up.image_delivery, up.schedule_cron, up.tag_strategy,
		       up.allow_prerelease, up.pre_update_backup, up.healthcheck_timeout_sec, up.auto_rollback,
		       up.exclude_services_json, up.last_checked_at, up.updated_at
		FROM update_policies up
		LEFT JOIN stacks s ON s.id = up.stack_id
		ORDER BY s.name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UpdatePolicyRecord, 0)
	for rows.Next() {
		var p UpdatePolicyRecord
		var exStr string
		var allowPre, preBak, autoRB int
		if err := rows.Scan(&p.ID, &p.StackID, &p.StackName, &p.Mode, &p.ImageDelivery, &p.ScheduleCron, &p.TagStrategy, &allowPre, &preBak, &p.HealthcheckTimeoutSec, &autoRB, &exStr, &p.LastCheckedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		if p.ImageDelivery == "" {
			p.ImageDelivery = "agent_pull"
		}
		p.AllowPrerelease = allowPre != 0
		p.PreUpdateBackup = preBak != 0
		p.AutoRollback = autoRB != 0
		_ = json.Unmarshal([]byte(exStr), &p.ExcludeServices)
		if p.ExcludeServices == nil {
			p.ExcludeServices = []string{}
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeleteUpdatePolicy(ctx context.Context, stackID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM update_policies WHERE stack_id = ?`, stackID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

type RegistryRecord struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	RegistryHost    string `json:"registry_host"`
	Username        string `json:"username"`
	SecretAgeBlob   string `json:"-"`
	HasSecret       bool   `json:"has_secret"`
	PlainHTTP       bool   `json:"plain_http"`
	InsecureSkipTLS bool   `json:"insecure_skip_tls"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

func (s *Store) UpsertRegistry(ctx context.Context, r RegistryRecord) (RegistryRecord, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	if r.CreatedAt == "" {
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO registries (id, name, registry_host, username, secret_age_blob, plain_http, insecure_skip_tls, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			registry_host = excluded.registry_host,
			username = excluded.username,
			secret_age_blob = excluded.secret_age_blob,
			plain_http = excluded.plain_http,
			insecure_skip_tls = excluded.insecure_skip_tls,
			updated_at = excluded.updated_at
	`, r.ID, r.Name, r.RegistryHost, r.Username, r.SecretAgeBlob, boolToInt(r.PlainHTTP), boolToInt(r.InsecureSkipTLS), r.CreatedAt, r.UpdatedAt)
	if err != nil {
		return r, err
	}
	return s.GetRegistry(ctx, r.ID)
}

func (s *Store) GetRegistry(ctx context.Context, id string) (RegistryRecord, error) {
	var r RegistryRecord
	var plainHTTP, skipTLS int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, registry_host, username, secret_age_blob, plain_http, insecure_skip_tls, created_at, updated_at
		FROM registries WHERE id = ?
	`, id).Scan(&r.ID, &r.Name, &r.RegistryHost, &r.Username, &r.SecretAgeBlob, &plainHTTP, &skipTLS, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.HasSecret = r.SecretAgeBlob != ""
	r.PlainHTTP = plainHTTP != 0
	r.InsecureSkipTLS = skipTLS != 0
	return r, nil
}

func (s *Store) ListRegistries(ctx context.Context) ([]RegistryRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, registry_host, username, secret_age_blob, plain_http, insecure_skip_tls, created_at, updated_at
		FROM registries ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RegistryRecord, 0)
	for rows.Next() {
		var r RegistryRecord
		var plainHTTP, skipTLS int
		if err := rows.Scan(&r.ID, &r.Name, &r.RegistryHost, &r.Username, &r.SecretAgeBlob, &plainHTTP, &skipTLS, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.HasSecret = r.SecretAgeBlob != ""
		r.PlainHTTP = plainHTTP != 0
		r.InsecureSkipTLS = skipTLS != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteRegistry(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM registries WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateUpdatePolicyLastCheck(ctx context.Context, stackID, checkedAt string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE update_policies SET last_checked_at = ? WHERE stack_id = ?`, checkedAt, stackID)
	return err
}

type UpdateEventRecord struct {
	ID          string `json:"id"`
	StackID     string `json:"stack_id"`
	StackName   string `json:"stack_name"`
	ServiceName string `json:"service_name"`
	ImageRef    string `json:"image_ref"`
	OldDigest   string `json:"old_digest,omitempty"`
	NewDigest   string `json:"new_digest,omitempty"`
	Status      string `json:"status"` // available | updated | rolled_back | failed
	Message     string `json:"message,omitempty"`
	CreatedAt   string `json:"created_at"`
}

func (s *Store) RecordUpdateEvent(ctx context.Context, ev UpdateEventRecord) (UpdateEventRecord, error) {
	if ev.ID == "" {
		ev.ID = uuid.NewString()
	}
	if ev.CreatedAt == "" {
		ev.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO update_events (id, stack_id, stack_name, service_name, image_ref, old_digest, new_digest, status, message, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, ev.ID, ev.StackID, ev.StackName, ev.ServiceName, ev.ImageRef, ev.OldDigest, ev.NewDigest, ev.Status, ev.Message, ev.CreatedAt)
	return ev, err
}

func (s *Store) ListUpdateEvents(ctx context.Context, stackID string, limit int) ([]UpdateEventRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT id, stack_id, stack_name, service_name, image_ref, old_digest, new_digest, status, message, created_at FROM update_events WHERE 1=1`
	var args []any
	if stackID != "" {
		query += ` AND stack_id = ?`
		args = append(args, stackID)
	}
	query += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UpdateEventRecord, 0)
	for rows.Next() {
		var ev UpdateEventRecord
		if err := rows.Scan(&ev.ID, &ev.StackID, &ev.StackName, &ev.ServiceName, &ev.ImageRef, &ev.OldDigest, &ev.NewDigest, &ev.Status, &ev.Message, &ev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func buildOverrideYAMLFromAllocs(allocs []IPAllocationRecord) string {
	if len(allocs) == 0 {
		return ""
	}
	bySvc := make(map[string][]runtime.NetworkAssignment)
	for _, a := range allocs {
		bySvc[a.ServiceName] = append(bySvc[a.ServiceName], runtime.NetworkAssignment{
			Network:     a.NetworkName,
			IPv4Address: a.IPv4Address,
		})
	}
	yml, _ := runtime.GenerateOverrideYAML(bySvc, nil)
	return yml
}

const sqliteMetricTimeLayout = "2006-01-02T15:04:05.000Z"

func normalizeMetricTS(raw string) time.Time {
	if raw != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

// MetricPoint is a unified raw or 5-minute rollup telemetry point returned by Store metric queries.
type MetricPoint struct {
	Timestamp      string  `json:"timestamp"`
	Resolution     string  `json:"resolution"` // raw | rollup
	CPUPercent     float64 `json:"cpu_percent"`
	CPUMaxPercent  float64 `json:"cpu_max_percent,omitempty"`
	Load1          float64 `json:"load1,omitempty"`
	MemUsedBytes   int64   `json:"mem_used_bytes"`
	MemMaxBytes    int64   `json:"mem_max_bytes,omitempty"`
	MemTotalBytes  int64   `json:"mem_total_bytes"`
	DiskUsedBytes  int64   `json:"disk_used_bytes"`
	DiskTotalBytes int64   `json:"disk_total_bytes"`
	NetRxBytes     int64   `json:"net_rx_bytes,omitempty"`
	NetTxBytes     int64   `json:"net_tx_bytes,omitempty"`
	NetRxRateBps   float64 `json:"net_rx_rate_bps,omitempty"`
	NetTxRateBps   float64 `json:"net_tx_rate_bps,omitempty"`
	BlkReadBytes   int64   `json:"blk_read_bytes,omitempty"`
	BlkWriteBytes  int64   `json:"blk_write_bytes,omitempty"`
	PIDs           int     `json:"pids,omitempty"`
	SampleCount    int     `json:"sample_count,omitempty"`
}

// InsertMetricsBatch persists a host + containers telemetry batch inside a single transaction.
func (s *Store) InsertMetricsBatch(ctx context.Context, agentID string, batch protocol.MetricsBatchPayload) error {
	if agentID == "" {
		return errors.New("agentID is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO metric_samples_raw (
			agent_id, scope, target_id, stack_name, container_name, ts,
			cpu_percent, load1, mem_used_bytes, mem_total_bytes,
			disk_used_bytes, disk_total_bytes, net_rx_bytes, net_tx_bytes,
			blk_read_bytes, blk_write_bytes, pids
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()

	hostTS := normalizeMetricTS(batch.Host.Timestamp).Format(sqliteMetricTimeLayout)
	if _, err := stmt.ExecContext(ctx,
		agentID, "host", "host", "", "", hostTS,
		batch.Host.CPUPercent, batch.Host.Load1,
		batch.Host.MemUsedBytes, batch.Host.MemTotalBytes,
		batch.Host.DiskUsedBytes, batch.Host.DiskTotalBytes,
		0, 0, 0, 0, 0,
	); err != nil {
		return err
	}

	for _, c := range batch.Containers {
		if c.ContainerID == "" {
			continue
		}
		cTS := normalizeMetricTS(c.Timestamp).Format(sqliteMetricTimeLayout)
		if _, err := stmt.ExecContext(ctx,
			agentID, "container", c.ContainerID, c.StackName, c.ContainerName, cTS,
			c.CPUPercent, 0,
			c.MemUsageBytes, c.MemLimitBytes,
			0, 0,
			c.NetRxBytes, c.NetTxBytes,
			c.BlkReadBytes, c.BlkWriteBytes, c.PIDs,
		); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// ListHostMetrics returns time-ordered host telemetry points for an agent ("raw" or "rollup").
func (s *Store) ListHostMetrics(ctx context.Context, agentID string, from, to time.Time, resolution string) ([]MetricPoint, error) {
	return s.listMetrics(ctx, agentID, "host", "host", from, to, resolution)
}

// ListContainerMetrics returns time-ordered container telemetry points for an agent container ("raw" or "rollup").
func (s *Store) ListContainerMetrics(ctx context.Context, agentID, containerID string, from, to time.Time, resolution string) ([]MetricPoint, error) {
	return s.listMetrics(ctx, agentID, "container", containerID, from, to, resolution)
}

func (s *Store) listMetrics(ctx context.Context, agentID, scope, targetID string, from, to time.Time, resolution string) ([]MetricPoint, error) {
	if agentID == "" || targetID == "" {
		return nil, errors.New("agentID and targetID are required")
	}
	if from.IsZero() {
		from = time.Now().UTC().Add(-1 * time.Hour)
	}
	if to.IsZero() {
		to = time.Now().UTC().Add(1 * time.Minute)
	}
	fromStr := from.UTC().Format(sqliteMetricTimeLayout)
	toStr := to.UTC().Format(sqliteMetricTimeLayout)

	if resolution == "rollup" {
		rows, err := s.db.QueryContext(ctx, `
			SELECT bucket_ts, cpu_avg, cpu_max, mem_used_avg, mem_used_max, mem_total_bytes,
			       disk_used_bytes, disk_total_bytes, net_rx_rate_bps, net_tx_rate_bps, sample_count
			FROM metric_samples_rollup
			WHERE agent_id = ? AND scope = ? AND target_id = ? AND bucket_ts >= ? AND bucket_ts <= ?
			ORDER BY bucket_ts ASC
			LIMIT 2000
		`, agentID, scope, targetID, fromStr, toStr)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		out := make([]MetricPoint, 0)
		for rows.Next() {
			var p MetricPoint
			p.Resolution = "rollup"
			if err := rows.Scan(
				&p.Timestamp, &p.CPUPercent, &p.CPUMaxPercent, &p.MemUsedBytes, &p.MemMaxBytes,
				&p.MemTotalBytes, &p.DiskUsedBytes, &p.DiskTotalBytes,
				&p.NetRxRateBps, &p.NetTxRateBps, &p.SampleCount,
			); err != nil {
				return nil, err
			}
			out = append(out, p)
		}
		return out, rows.Err()
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT ts, cpu_percent, load1, mem_used_bytes, mem_total_bytes,
		       disk_used_bytes, disk_total_bytes, net_rx_bytes, net_tx_bytes,
		       blk_read_bytes, blk_write_bytes, pids
		FROM metric_samples_raw
		WHERE agent_id = ? AND scope = ? AND target_id = ? AND ts >= ? AND ts <= ?
		ORDER BY ts ASC
		LIMIT 2000
	`, agentID, scope, targetID, fromStr, toStr)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]MetricPoint, 0)
	for rows.Next() {
		var p MetricPoint
		p.Resolution = "raw"
		if err := rows.Scan(
			&p.Timestamp, &p.CPUPercent, &p.Load1, &p.MemUsedBytes, &p.MemTotalBytes,
			&p.DiskUsedBytes, &p.DiskTotalBytes, &p.NetRxBytes, &p.NetTxBytes,
			&p.BlkReadBytes, &p.BlkWriteBytes, &p.PIDs,
		); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

type rollupBucketKey struct {
	agentID  string
	scope    string
	targetID string
	bucketTS string
}

type rollupAcc struct {
	stackName     string
	containerName string
	cpuSum        float64
	cpuMax        float64
	memSum        int64
	memMax        int64
	memTotalMax   int64
	diskUsedMax   int64
	diskTotalMax  int64
	firstTS       time.Time
	lastTS        time.Time
	firstRx       int64
	lastRx        int64
	firstTx       int64
	lastTx        int64
	count         int
}

// RollupMetrics aggregates completed 5-minute windows of metric_samples_raw before cutoff into metric_samples_rollup.
func (s *Store) RollupMetrics(ctx context.Context, cutoff time.Time) (int, error) {
	bucketCutoff := cutoff.UTC().Truncate(5 * time.Minute)
	rows, err := s.db.QueryContext(ctx, `
		SELECT agent_id, scope, target_id, stack_name, container_name, ts,
		       cpu_percent, mem_used_bytes, mem_total_bytes, disk_used_bytes, disk_total_bytes,
		       net_rx_bytes, net_tx_bytes
		FROM metric_samples_raw
		WHERE ts < ?
		ORDER BY ts ASC
	`, bucketCutoff.Format(sqliteMetricTimeLayout))
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()

	buckets := make(map[rollupBucketKey]*rollupAcc)
	for rows.Next() {
		var (
			agentID, scope, targetID, stackName, containerName, tsStr string
			cpu                                                       float64
			memUsed, memTotal, diskUsed, diskTotal, netRx, netTx      int64
		)
		if err := rows.Scan(
			&agentID, &scope, &targetID, &stackName, &containerName, &tsStr,
			&cpu, &memUsed, &memTotal, &diskUsed, &diskTotal, &netRx, &netTx,
		); err != nil {
			return 0, err
		}
		t := normalizeMetricTS(tsStr)
		bTS := t.Truncate(5 * time.Minute).Format(sqliteMetricTimeLayout)
		k := rollupBucketKey{agentID: agentID, scope: scope, targetID: targetID, bucketTS: bTS}

		acc, exists := buckets[k]
		if !exists {
			buckets[k] = &rollupAcc{
				stackName:     stackName,
				containerName: containerName,
				cpuSum:        cpu,
				cpuMax:        cpu,
				memSum:        memUsed,
				memMax:        memUsed,
				memTotalMax:   memTotal,
				diskUsedMax:   diskUsed,
				diskTotalMax:  diskTotal,
				firstTS:       t,
				lastTS:        t,
				firstRx:       netRx,
				lastRx:        netRx,
				firstTx:       netTx,
				lastTx:        netTx,
				count:         1,
			}
			continue
		}
		acc.count++
		acc.cpuSum += cpu
		if cpu > acc.cpuMax {
			acc.cpuMax = cpu
		}
		acc.memSum += memUsed
		if memUsed > acc.memMax {
			acc.memMax = memUsed
		}
		if memTotal > acc.memTotalMax {
			acc.memTotalMax = memTotal
		}
		if diskUsed > acc.diskUsedMax {
			acc.diskUsedMax = diskUsed
		}
		if diskTotal > acc.diskTotalMax {
			acc.diskTotalMax = diskTotal
		}
		if stackName != "" {
			acc.stackName = stackName
		}
		if containerName != "" {
			acc.containerName = containerName
		}
		acc.lastTS = t
		acc.lastRx = netRx
		acc.lastTx = netTx
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	_ = rows.Close()

	if len(buckets) == 0 {
		return 0, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO metric_samples_rollup (
			agent_id, scope, target_id, stack_name, container_name, bucket_ts,
			cpu_avg, cpu_max, mem_used_avg, mem_used_max, mem_total_bytes,
			disk_used_bytes, disk_total_bytes, net_rx_rate_bps, net_tx_rate_bps, sample_count
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(agent_id, scope, target_id, bucket_ts) DO UPDATE SET
			stack_name = excluded.stack_name,
			container_name = excluded.container_name,
			cpu_avg = excluded.cpu_avg,
			cpu_max = excluded.cpu_max,
			mem_used_avg = excluded.mem_used_avg,
			mem_used_max = excluded.mem_used_max,
			mem_total_bytes = excluded.mem_total_bytes,
			disk_used_bytes = excluded.disk_used_bytes,
			disk_total_bytes = excluded.disk_total_bytes,
			net_rx_rate_bps = excluded.net_rx_rate_bps,
			net_tx_rate_bps = excluded.net_tx_rate_bps,
			sample_count = excluded.sample_count
	`)
	if err != nil {
		return 0, err
	}
	defer func() { _ = stmt.Close() }()

	upserted := 0
	for k, acc := range buckets {
		spanSec := acc.lastTS.Sub(acc.firstTS).Seconds()
		var rxRate, txRate float64
		if spanSec > 0 {
			if acc.lastRx >= acc.firstRx {
				rxRate = float64(acc.lastRx-acc.firstRx) / spanSec
			}
			if acc.lastTx >= acc.firstTx {
				txRate = float64(acc.lastTx-acc.firstTx) / spanSec
			}
		}
		if _, err := stmt.ExecContext(ctx,
			k.agentID, k.scope, k.targetID, acc.stackName, acc.containerName, k.bucketTS,
			acc.cpuSum/float64(acc.count), acc.cpuMax,
			acc.memSum/int64(acc.count), acc.memMax, acc.memTotalMax,
			acc.diskUsedMax, acc.diskTotalMax,
			rxRate, txRate, acc.count,
		); err != nil {
			return upserted, err
		}
		upserted++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return upserted, nil
}

// PruneOldMetrics deletes expired raw (24h default) and rollup (30d default) telemetry rows.
func (s *Store) PruneOldMetrics(ctx context.Context, rawCutoff, rollupCutoff time.Time) (int64, int64, error) {
	r1, err := s.db.ExecContext(ctx, `DELETE FROM metric_samples_raw WHERE ts < ?`, rawCutoff.UTC().Format(sqliteMetricTimeLayout))
	if err != nil {
		return 0, 0, err
	}
	rawDeleted, _ := r1.RowsAffected()

	r2, err := s.db.ExecContext(ctx, `DELETE FROM metric_samples_rollup WHERE bucket_ts < ?`, rollupCutoff.UTC().Format(sqliteMetricTimeLayout))
	if err != nil {
		return rawDeleted, 0, err
	}
	rollupDeleted, _ := r2.RowsAffected()
	return rawDeleted, rollupDeleted, nil
}

// LatestTelemetrySnapshots returns the most recent host and container metric samples for Prometheus export.
func (s *Store) LatestTelemetrySnapshots(ctx context.Context) ([]telemetry.PrometheusHostSnapshot, []telemetry.PrometheusContainerSnapshot, error) {
	agents, err := s.ListAgents(ctx)
	if err != nil {
		return nil, nil, err
	}

	hosts := make([]telemetry.PrometheusHostSnapshot, 0, len(agents))
	for _, ag := range agents {
		snap := telemetry.PrometheusHostSnapshot{
			AgentID:  ag.ID,
			Hostname: ag.Name,
			Status:   ag.Status,
		}
		var ts string
		row := s.db.QueryRowContext(ctx, `
			SELECT ts, cpu_percent, load1, mem_used_bytes, mem_total_bytes, disk_used_bytes, disk_total_bytes
			FROM metric_samples_raw
			WHERE agent_id = ? AND scope = 'host' AND target_id = 'host'
			ORDER BY ts DESC LIMIT 1
		`, ag.ID)
		_ = row.Scan(
			&ts, &snap.Metrics.CPUPercent, &snap.Metrics.Load1,
			&snap.Metrics.MemUsedBytes, &snap.Metrics.MemTotalBytes,
			&snap.Metrics.DiskUsedBytes, &snap.Metrics.DiskTotalBytes,
		)
		snap.Metrics.Timestamp = ts
		hosts = append(hosts, snap)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT m.agent_id, m.target_id, m.stack_name, m.container_name, m.ts,
		       m.cpu_percent, m.mem_used_bytes, m.mem_total_bytes,
		       m.net_rx_bytes, m.net_tx_bytes, m.blk_read_bytes, m.blk_write_bytes, m.pids
		FROM metric_samples_raw m
		INNER JOIN (
			SELECT agent_id, target_id, MAX(id) AS max_id
			FROM metric_samples_raw
			WHERE scope = 'container'
			GROUP BY agent_id, target_id
		) latest ON m.id = latest.max_id
		ORDER BY m.agent_id, m.container_name
	`)
	if err != nil {
		return hosts, nil, err
	}
	defer func() { _ = rows.Close() }()

	var containers []telemetry.PrometheusContainerSnapshot
	for rows.Next() {
		var cs telemetry.PrometheusContainerSnapshot
		if err := rows.Scan(
			&cs.AgentID, &cs.Metrics.ContainerID, &cs.Metrics.StackName, &cs.Metrics.ContainerName, &cs.Metrics.Timestamp,
			&cs.Metrics.CPUPercent, &cs.Metrics.MemUsageBytes, &cs.Metrics.MemLimitBytes,
			&cs.Metrics.NetRxBytes, &cs.Metrics.NetTxBytes,
			&cs.Metrics.BlkReadBytes, &cs.Metrics.BlkWriteBytes, &cs.Metrics.PIDs,
		); err != nil {
			return hosts, nil, err
		}
		containers = append(containers, cs)
	}
	return hosts, containers, rows.Err()
}

type ContainerMetricSnapshot struct {
	ContainerID   string  `json:"container_id"`
	ContainerName string  `json:"container_name"`
	StackName     string  `json:"stack_name,omitempty"`
	Timestamp     string  `json:"ts"`
	CPUPercent    float64 `json:"cpu_percent"`
	MemUsageBytes int64   `json:"mem_usage_bytes"`
	MemLimitBytes int64   `json:"mem_limit_bytes"`
	PIDs          int64   `json:"pids"`
}

func (s *Store) LatestContainerMetricsForAgent(ctx context.Context, agentID string) (map[string]ContainerMetricSnapshot, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.target_id, m.container_name, m.stack_name, m.ts,
		       m.cpu_percent, m.mem_used_bytes, m.mem_total_bytes, m.pids
		FROM metric_samples_raw m
		INNER JOIN (
			SELECT target_id, MAX(id) AS max_id
			FROM metric_samples_raw
			WHERE agent_id = ? AND scope = 'container'
			GROUP BY target_id
		) latest ON m.id = latest.max_id
	`, agentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]ContainerMetricSnapshot)
	for rows.Next() {
		var snap ContainerMetricSnapshot
		if err := rows.Scan(
			&snap.ContainerID, &snap.ContainerName, &snap.StackName, &snap.Timestamp,
			&snap.CPUPercent, &snap.MemUsageBytes, &snap.MemLimitBytes, &snap.PIDs,
		); err != nil {
			return nil, err
		}
		out[snap.ContainerID] = snap
	}
	return out, rows.Err()
}

type ContainerMinuteBucket struct {
	Minute   string  `json:"minute"`
	CPUAvg   float64 `json:"cpu_avg"`
	CPUMax   float64 `json:"cpu_max"`
	MemAvg   int64   `json:"mem_avg"`
	MemMax   int64   `json:"mem_max"`
	MemLimit int64   `json:"mem_limit"`
	Samples  int     `json:"samples"`
}

func (s *Store) ContainerMinuteHistoryForAgent(ctx context.Context, agentID string, minutes int) (map[string][]ContainerMinuteBucket, error) {
	if minutes <= 0 {
		minutes = 15
	}
	endMin := time.Now().UTC().Truncate(time.Minute)
	startMin := endMin.Add(-time.Duration(minutes-1) * time.Minute)
	startStr := startMin.Format(sqliteMetricTimeLayout)

	rows, err := s.db.QueryContext(ctx, `
		SELECT target_id, ts, cpu_percent, mem_used_bytes, mem_total_bytes
		FROM metric_samples_raw
		WHERE agent_id = ? AND scope = 'container' AND ts >= ?
		ORDER BY ts ASC
	`, agentID, startStr)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	type acc struct {
		cpuSum   float64
		cpuMax   float64
		memSum   int64
		memMax   int64
		memLimit int64
		samples  int
	}
	byContainer := make(map[string][]acc)
	for rows.Next() {
		var cid, tsRaw string
		var cpu float64
		var memUsed, memTotal int64
		if err := rows.Scan(&cid, &tsRaw, &cpu, &memUsed, &memTotal); err != nil {
			return nil, err
		}
		t := normalizeMetricTS(tsRaw).UTC().Truncate(time.Minute)
		idx := int(t.Sub(startMin) / time.Minute)
		if idx < 0 || idx >= minutes {
			continue
		}
		slots, ok := byContainer[cid]
		if !ok {
			slots = make([]acc, minutes)
			byContainer[cid] = slots
		}
		cur := &slots[idx]
		cur.cpuSum += cpu
		if cur.samples == 0 || cpu > cur.cpuMax {
			cur.cpuMax = cpu
		}
		cur.memSum += memUsed
		if cur.samples == 0 || memUsed > cur.memMax {
			cur.memMax = memUsed
		}
		if memTotal > cur.memLimit {
			cur.memLimit = memTotal
		}
		cur.samples++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make(map[string][]ContainerMinuteBucket, len(byContainer))
	for cid, slots := range byContainer {
		buckets := make([]ContainerMinuteBucket, minutes)
		for i := 0; i < minutes; i++ {
			slotTime := startMin.Add(time.Duration(i) * time.Minute)
			b := ContainerMinuteBucket{
				Minute:   slotTime.Format(time.RFC3339),
				MemLimit: slots[i].memLimit,
				Samples:  slots[i].samples,
			}
			if slots[i].samples > 0 {
				b.CPUAvg = slots[i].cpuSum / float64(slots[i].samples)
				b.CPUMax = slots[i].cpuMax
				b.MemAvg = slots[i].memSum / int64(slots[i].samples)
				b.MemMax = slots[i].memMax
			}
			buckets[i] = b
		}
		out[cid] = buckets
	}
	return out, nil
}

// ListLogRetentionPolicies returns all saved per-agent log retention policies plus "*" default.
func (s *Store) ListLogRetentionPolicies(ctx context.Context) ([]telemetry.RetentionPolicy, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT agent_id, max_age_days, max_size_mb, updated_at
		FROM log_retention_policies
		ORDER BY agent_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]telemetry.RetentionPolicy, 0)
	for rows.Next() {
		var p telemetry.RetentionPolicy
		if err := rows.Scan(&p.AgentID, &p.MaxAgeDays, &p.MaxSizeMB, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpsertLogRetentionPolicy stores or updates a retention policy for an agentID (or "*").
func (s *Store) UpsertLogRetentionPolicy(ctx context.Context, p telemetry.RetentionPolicy) (telemetry.RetentionPolicy, error) {
	if p.AgentID == "" {
		p.AgentID = "*"
	}
	if p.MaxAgeDays <= 0 {
		p.MaxAgeDays = telemetry.DefaultLogMaxAgeDays
	}
	if p.MaxSizeMB <= 0 {
		p.MaxSizeMB = telemetry.DefaultLogMaxSizeMB
	}
	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO log_retention_policies (agent_id, max_age_days, max_size_mb, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(agent_id) DO UPDATE SET
			max_age_days = excluded.max_age_days,
			max_size_mb = excluded.max_size_mb,
			updated_at = excluded.updated_at
	`, p.AgentID, p.MaxAgeDays, p.MaxSizeMB, p.UpdatedAt)
	return p, err
}

// SystemUpdateConfigRecord stores the singleton GitHub repository update configuration and cached latest release.
type SystemUpdateConfigRecord struct {
	GitHubRepo       string `json:"github_repo"`
	CheckIntervalMin int    `json:"check_interval_min"`
	LatestVersion    string `json:"latest_version"`
	LatestTag        string `json:"latest_tag"`
	ReleaseURL       string `json:"release_url"`
	ReleaseNotes     string `json:"release_notes"`
	ReleaseJSON      string `json:"-"`
	LastCheckedAt    string `json:"last_checked_at"`
	LastError        string `json:"last_error"`
	UpdatedAt        string `json:"updated_at"`
}

// SystemUpdateStep tracks a single component update within a SystemUpdateJobRecord.
type SystemUpdateStep struct {
	ID            string `json:"id"`
	Role          string `json:"role"` // hub | proxy | agent
	Name          string `json:"name"`
	DeployMode    string `json:"deploy_mode,omitempty"`
	OS            string `json:"os,omitempty"`
	Arch          string `json:"arch,omitempty"`
	ProxyAgentID  string `json:"proxy_agent_id,omitempty"`
	FromVersion   string `json:"from_version"`
	TargetVersion string `json:"target_version"`
	Status        string `json:"status"` // pending | updating | reconnecting | updated | failed | skipped | manual_required
	Message       string `json:"message,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// SystemUpdateJobRecord tracks an orchestrated Hub -> Proxy -> Agents update job across restarts.
type SystemUpdateJobRecord struct {
	ID            string             `json:"id"`
	TargetVersion string             `json:"target_version"`
	TargetTag     string             `json:"target_tag"`
	Status        string             `json:"status"`        // running | completed | partial | failed
	CurrentPhase  string             `json:"current_phase"` // hub | proxies | agents | done
	IncludeHub    bool               `json:"include_hub"`
	Steps         []SystemUpdateStep `json:"steps"`
	ErrorMessage  string             `json:"error_message,omitempty"`
	StartedBy     string             `json:"started_by,omitempty"`
	StartedAt     string             `json:"started_at"`
	FinishedAt    string             `json:"finished_at,omitempty"`
	UpdatedAt     string             `json:"updated_at"`
}

// GetSystemUpdateConfig loads the singleton system update config, returning defaults if unconfigured.
func (s *Store) GetSystemUpdateConfig(ctx context.Context) (SystemUpdateConfigRecord, error) {
	cfg := SystemUpdateConfigRecord{CheckIntervalMin: 360}
	err := s.db.QueryRowContext(ctx, `
		SELECT github_repo, check_interval_min, latest_version, latest_tag, release_url, release_notes, release_json, last_checked_at, last_error, updated_at
		FROM system_update_config WHERE id = 1
	`).Scan(
		&cfg.GitHubRepo, &cfg.CheckIntervalMin, &cfg.LatestVersion, &cfg.LatestTag,
		&cfg.ReleaseURL, &cfg.ReleaseNotes, &cfg.ReleaseJSON, &cfg.LastCheckedAt,
		&cfg.LastError, &cfg.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if cfg.CheckIntervalMin <= 0 {
		cfg.CheckIntervalMin = 360
	}
	return cfg, err
}

// UpsertSystemUpdateConfig saves the singleton system update config.
func (s *Store) UpsertSystemUpdateConfig(ctx context.Context, cfg SystemUpdateConfigRecord) (SystemUpdateConfigRecord, error) {
	if cfg.CheckIntervalMin <= 0 {
		cfg.CheckIntervalMin = 360
	}
	cfg.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO system_update_config (
			id, github_repo, check_interval_min, latest_version, latest_tag, release_url, release_notes, release_json, last_checked_at, last_error, updated_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			github_repo = excluded.github_repo,
			check_interval_min = excluded.check_interval_min,
			latest_version = excluded.latest_version,
			latest_tag = excluded.latest_tag,
			release_url = excluded.release_url,
			release_notes = excluded.release_notes,
			release_json = excluded.release_json,
			last_checked_at = excluded.last_checked_at,
			last_error = excluded.last_error,
			updated_at = excluded.updated_at
	`, cfg.GitHubRepo, cfg.CheckIntervalMin, cfg.LatestVersion, cfg.LatestTag, cfg.ReleaseURL, cfg.ReleaseNotes, cfg.ReleaseJSON, cfg.LastCheckedAt, cfg.LastError, cfg.UpdatedAt)
	return cfg, err
}

// CreateSystemUpdateJob inserts a new system update job record.
func (s *Store) CreateSystemUpdateJob(ctx context.Context, job SystemUpdateJobRecord) (SystemUpdateJobRecord, error) {
	if job.ID == "" {
		job.ID = uuid.NewString()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if job.StartedAt == "" {
		job.StartedAt = now
	}
	job.UpdatedAt = now
	if job.Steps == nil {
		job.Steps = []SystemUpdateStep{}
	}
	stepsJSON, err := json.Marshal(job.Steps)
	if err != nil {
		return job, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO system_update_jobs (
			id, target_version, target_tag, status, current_phase, include_hub, steps_json, error_message, started_by, started_at, finished_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, job.ID, job.TargetVersion, job.TargetTag, job.Status, job.CurrentPhase, boolToInt(job.IncludeHub), string(stepsJSON), job.ErrorMessage, job.StartedBy, job.StartedAt, job.FinishedAt, job.UpdatedAt)
	return job, err
}

// UpdateSystemUpdateJob persists status, phase, and step updates for an existing job.
func (s *Store) UpdateSystemUpdateJob(ctx context.Context, job SystemUpdateJobRecord) (SystemUpdateJobRecord, error) {
	job.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if job.Steps == nil {
		job.Steps = []SystemUpdateStep{}
	}
	stepsJSON, err := json.Marshal(job.Steps)
	if err != nil {
		return job, err
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE system_update_jobs
		SET status = ?, current_phase = ?, include_hub = ?, steps_json = ?, error_message = ?, finished_at = ?, updated_at = ?
		WHERE id = ?
	`, job.Status, job.CurrentPhase, boolToInt(job.IncludeHub), string(stepsJSON), job.ErrorMessage, job.FinishedAt, job.UpdatedAt, job.ID)
	return job, err
}

func scanSystemUpdateJob(scanner interface{ Scan(dest ...any) error }) (SystemUpdateJobRecord, error) {
	var (
		job       SystemUpdateJobRecord
		incHub    int
		stepsJSON string
	)
	if err := scanner.Scan(
		&job.ID, &job.TargetVersion, &job.TargetTag, &job.Status, &job.CurrentPhase,
		&incHub, &stepsJSON, &job.ErrorMessage, &job.StartedBy, &job.StartedAt, &job.FinishedAt, &job.UpdatedAt,
	); err != nil {
		return SystemUpdateJobRecord{}, err
	}
	job.IncludeHub = incHub != 0
	if stepsJSON != "" {
		_ = json.Unmarshal([]byte(stepsJSON), &job.Steps)
	}
	if job.Steps == nil {
		job.Steps = []SystemUpdateStep{}
	}
	return job, nil
}

// GetSystemUpdateJob retrieves a system update job by ID.
func (s *Store) GetSystemUpdateJob(ctx context.Context, id string) (SystemUpdateJobRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, target_version, target_tag, status, current_phase, include_hub, steps_json, error_message, started_by, started_at, finished_at, updated_at
		FROM system_update_jobs WHERE id = ?
	`, id)
	job, err := scanSystemUpdateJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SystemUpdateJobRecord{}, ErrNotFound
	}
	return job, err
}

// GetActiveSystemUpdateJob returns the most recent running system update job, if any.
func (s *Store) GetActiveSystemUpdateJob(ctx context.Context) (SystemUpdateJobRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, target_version, target_tag, status, current_phase, include_hub, steps_json, error_message, started_by, started_at, finished_at, updated_at
		FROM system_update_jobs WHERE status = 'running' ORDER BY started_at DESC LIMIT 1
	`)
	job, err := scanSystemUpdateJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SystemUpdateJobRecord{}, ErrNotFound
	}
	return job, err
}

// ListSystemUpdateJobs lists recent system update jobs ordered newest first.
func (s *Store) ListSystemUpdateJobs(ctx context.Context, limit int) ([]SystemUpdateJobRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, target_version, target_tag, status, current_phase, include_hub, steps_json, error_message, started_by, started_at, finished_at, updated_at
		FROM system_update_jobs ORDER BY started_at DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]SystemUpdateJobRecord, 0)
	for rows.Next() {
		job, err := scanSystemUpdateJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}
