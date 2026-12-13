package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"pierward/internal/gitstore"
	"pierward/internal/protocol"

	"gopkg.in/yaml.v3"
)

type backupTargetSecrets struct {
	ResticPassword string `json:"restic_password" yaml:"restic_password"`
	SFTPKey        string `json:"sftp_key,omitempty" yaml:"sftp_key,omitempty"`
	RESTUsername   string `json:"rest_username,omitempty" yaml:"rest_username,omitempty"`
	RESTPassword   string `json:"rest_password,omitempty" yaml:"rest_password,omitempty"`
}

func (s *Server) encryptBackupTargetSecrets(sec backupTargetSecrets) (string, error) {
	if s.keys == nil || !s.keys.Status().HasPublicKey {
		return "", errors.New("no age public key configured (please generate an age key under Git & Secrets first)")
	}
	raw, err := json.Marshal(sec)
	if err != nil {
		return "", err
	}
	return s.keys.Encrypt(string(raw))
}

func (s *Server) buildProtocolTarget(t BackupTargetRecord) (protocol.BackupTargetConfig, error) {
	cfg := protocol.BackupTargetConfig{
		ID:                t.ID,
		Name:              t.Name,
		Type:              t.Type,
		URI:               t.URI,
		MountRoot:         t.MountRoot,
		MarkerFile:        t.MarkerFile,
		RequireMountpoint: t.RequireMountpoint,
	}
	if t.CredentialsAgeBlob == "" {
		return cfg, nil
	}
	if s.keys == nil || !s.keys.Status().HasPrivateKey {
		return cfg, errors.New("age private key is locked or not configured")
	}
	plain, err := s.keys.Decrypt(t.CredentialsAgeBlob)
	if err != nil {
		return cfg, fmt.Errorf("decrypt backup target credentials: %w", err)
	}
	var sec backupTargetSecrets
	if err := json.Unmarshal([]byte(plain), &sec); err != nil {
		return cfg, fmt.Errorf("parse decrypted backup target credentials: %w", err)
	}
	cfg.ResticPassword = sec.ResticPassword
	cfg.SFTPKey = sec.SFTPKey
	cfg.RESTUsername = sec.RESTUsername
	cfg.RESTPassword = sec.RESTPassword
	return cfg, nil
}

func (s *Server) syncBackupTargetToGit(ctx context.Context, actor string, t BackupTargetRecord, sec *backupTargetSecrets) {
	if s.git == nil || s.keys == nil || !s.keys.Status().HasPublicKey {
		return
	}
	if err := s.git.Init(ctx); err != nil {
		return
	}
	if err := gitstore.ValidateName(t.Name); err != nil {
		return
	}
	doc := map[string]any{
		"id":                 t.ID,
		"name":               t.Name,
		"type":               t.Type,
		"uri":                t.URI,
		"mount_root":         t.MountRoot,
		"marker_file":        t.MarkerFile,
		"require_mountpoint": t.RequireMountpoint,
	}
	if sec != nil {
		doc["credentials"] = sec
	}
	rawYAML, err := yaml.Marshal(doc)
	if err != nil {
		return
	}
	cipher, err := s.keys.Encrypt(string(rawYAML))
	if err != nil {
		return
	}
	targetDir := filepath.Join(s.git.Config().RepoDir, "backup-targets")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return
	}
	if err := os.WriteFile(filepath.Join(targetDir, t.Name+".yaml.age"), []byte(cipher), 0o644); err != nil {
		return
	}
	_, err = s.git.CommitAll(ctx, fmt.Sprintf("backup-target(%s): update [by %s]", t.Name, actor))
	s.persistGitStatus(ctx, err)
}

func (s *Server) handleListBackupTargets(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListBackupTargets(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": list})
}

type backupTargetWriteRequest struct {
	Name              string `json:"name"`
	Type              string `json:"type"`
	URI               string `json:"uri"`
	MountRoot         string `json:"mount_root"`
	MarkerFile        string `json:"marker_file"`
	RequireMountpoint bool   `json:"require_mountpoint"`
	ResticPassword    string `json:"restic_password"`
	SFTPKey           string `json:"sftp_key"`
	RESTUsername      string `json:"rest_username"`
	RESTPassword      string `json:"rest_password"`
}

func (s *Server) handleCreateBackupTarget(w http.ResponseWriter, r *http.Request) {
	var req backupTargetWriteRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Type = strings.ToLower(strings.TrimSpace(req.Type))
	req.URI = strings.TrimSpace(req.URI)
	if req.Type == "hub" {
		if req.URI == "" {
			req.URI = s.defaultHubBackupDir()
		}
		if _, err := s.resolveHubBackupDir(req.URI); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error(), nil)
			return
		}
	}
	if req.Name == "" || req.Type == "" || req.URI == "" || (req.Type != "hub" && strings.TrimSpace(req.ResticPassword) == "") {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "name, type, uri, and restic_password are required", nil)
		return
	}
	switch req.Type {
	case "rest", "sftp", "local", "smb", "nfs", "hub":
	default:
		writeError(w, http.StatusBadRequest, "INVALID_TARGET_TYPE", fmt.Sprintf("Unsupported target type %q", req.Type), nil)
		return
	}

	sec := backupTargetSecrets{
		ResticPassword: req.ResticPassword,
		SFTPKey:        req.SFTPKey,
		RESTUsername:   req.RESTUsername,
		RESTPassword:   req.RESTPassword,
	}
	var blob string
	if req.Type != "hub" || strings.TrimSpace(req.ResticPassword) != "" || req.SFTPKey != "" || req.RESTUsername != "" || req.RESTPassword != "" {
		var err error
		blob, err = s.encryptBackupTargetSecrets(sec)
		if err != nil {
			writeError(w, http.StatusPreconditionFailed, "AGE_KEY_REQUIRED", err.Error(), nil)
			return
		}
	}

	created, err := s.store.UpsertBackupTarget(r.Context(), BackupTargetRecord{
		Name:               req.Name,
		Type:               req.Type,
		URI:                req.URI,
		MountRoot:          strings.TrimSpace(req.MountRoot),
		MarkerFile:         strings.TrimSpace(req.MarkerFile),
		RequireMountpoint:  req.RequireMountpoint,
		CredentialsAgeBlob: blob,
	})
	if err != nil {
		writeError(w, http.StatusConflict, "TARGET_CREATE_FAILED", err.Error(), nil)
		return
	}
	actor := userFromContext(r).Username
	s.syncBackupTargetToGit(r.Context(), actor, created, &sec)
	s.store.RecordAudit(r.Context(), actor, "backup.target.create", created.Name, nil)
	writeJSON(w, http.StatusCreated, map[string]any{"target": created})
}

func (s *Server) handleUpdateBackupTarget(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetBackupTarget(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Backup target not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	var req backupTargetWriteRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if req.Name != "" {
		existing.Name = strings.TrimSpace(req.Name)
	}
	if req.Type != "" {
		nextType := strings.ToLower(strings.TrimSpace(req.Type))
		switch nextType {
		case "rest", "sftp", "local", "smb", "nfs", "hub":
			existing.Type = nextType
		default:
			writeError(w, http.StatusBadRequest, "INVALID_TARGET_TYPE", fmt.Sprintf("Unsupported target type %q", nextType), nil)
			return
		}
	}
	if req.URI != "" {
		existing.URI = strings.TrimSpace(req.URI)
	}
	if existing.Type == "hub" {
		if existing.URI == "" {
			existing.URI = s.defaultHubBackupDir()
		}
		if _, err := s.resolveHubBackupDir(existing.URI); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error(), nil)
			return
		}
	}
	if req.MountRoot != "" {
		existing.MountRoot = strings.TrimSpace(req.MountRoot)
	}
	if req.MarkerFile != "" {
		existing.MarkerFile = strings.TrimSpace(req.MarkerFile)
	}
	existing.RequireMountpoint = req.RequireMountpoint

	var secPtr *backupTargetSecrets
	if req.ResticPassword != "" || req.SFTPKey != "" || req.RESTUsername != "" || req.RESTPassword != "" {
		sec := backupTargetSecrets{
			ResticPassword: req.ResticPassword,
			SFTPKey:        req.SFTPKey,
			RESTUsername:   req.RESTUsername,
			RESTPassword:   req.RESTPassword,
		}
		blob, eErr := s.encryptBackupTargetSecrets(sec)
		if eErr != nil {
			writeError(w, http.StatusPreconditionFailed, "AGE_KEY_REQUIRED", eErr.Error(), nil)
			return
		}
		existing.CredentialsAgeBlob = blob
		secPtr = &sec
	}

	updated, err := s.store.UpsertBackupTarget(r.Context(), existing)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	actor := userFromContext(r).Username
	s.syncBackupTargetToGit(r.Context(), actor, updated, secPtr)
	writeJSON(w, http.StatusOK, map[string]any{"target": updated})
}

func (s *Server) handleDeleteBackupTarget(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteBackupTarget(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Backup target not found", nil)
			return
		}
		writeError(w, http.StatusConflict, "TARGET_DELETE_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleTestBackupTarget(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	tRec, err := s.store.GetBackupTarget(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Backup target not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if tRec.Type == "hub" {
		res, mErr := s.testHubBackupTarget(tRec)
		if mErr != nil {
			writeError(w, http.StatusBadRequest, "BACKUP_TEST_FAILED", mErr.Error(), nil)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": res})
		return
	}
	var req struct {
		AgentID string `json:"agent_id"`
	}
	_ = decodeJSON(r, &req)
	agentID := strings.TrimSpace(req.AgentID)
	if agentID == "" {
		agents, _ := s.store.ListAgents(r.Context())
		for _, a := range agents {
			if a.Status == "online" {
				agentID = a.ID
				break
			}
		}
	}
	if agentID == "" {
		writeError(w, http.StatusBadRequest, "NO_ONLINE_AGENT", "No connected agent available for target test", nil)
		return
	}
	protoTarget, err := s.buildProtocolTarget(tRec)
	if err != nil {
		writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", err.Error(), nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var res protocol.BackupTestResult
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeBackupTest, protocol.BackupTestPayload{Target: protoTarget}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "BACKUP_TEST_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *Server) handleListBackupPolicies(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListBackupPolicies(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": list})
}

func (s *Server) handleCreateBackupPolicy(w http.ResponseWriter, r *http.Request) {
	var req BackupPolicyRecord
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if req.StackID == "" || req.TargetID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "stack_id and target_id are required", nil)
		return
	}
	if strings.TrimSpace(req.ScheduleCron) != "" {
		if _, err := ParseCron(req.ScheduleCron); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_CRON", err.Error(), nil)
			return
		}
	}
	if req.KeepDaily == 0 && req.KeepWeekly == 0 && req.KeepMonthly == 0 {
		req.KeepDaily = 7
		req.KeepWeekly = 4
		req.KeepMonthly = 6
	}
	created, err := s.store.UpsertBackupPolicy(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "POLICY_CREATE_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"policy": created})
}

func (s *Server) handleUpdateBackupPolicy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetBackupPolicy(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Backup policy not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	var req BackupPolicyRecord
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.ID = existing.ID
	req.CreatedAt = existing.CreatedAt
	req.LastRunAt = existing.LastRunAt
	if req.StackID == "" {
		req.StackID = existing.StackID
	}
	if req.TargetID == "" {
		req.TargetID = existing.TargetID
	}
	if strings.TrimSpace(req.ScheduleCron) != "" {
		if _, err := ParseCron(req.ScheduleCron); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_CRON", err.Error(), nil)
			return
		}
	}
	updated, err := s.store.UpsertBackupPolicy(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policy": updated})
}

func (s *Server) handleDeleteBackupPolicy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteBackupPolicy(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Backup policy not found", nil)
			return
		}
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleListBackupRuns(w http.ResponseWriter, r *http.Request) {
	stackID := strings.TrimSpace(r.URL.Query().Get("stack_id"))
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	runs, err := s.store.ListBackupRuns(r.Context(), stackID, status, 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleBackupRunNow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StackID  string `json:"stack_id"`
		PolicyID string `json:"policy_id"`
		TargetID string `json:"target_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}

	var pol BackupPolicyRecord
	if req.PolicyID != "" {
		var err error
		pol, err = s.store.GetBackupPolicy(r.Context(), req.PolicyID)
		if err != nil {
			writeError(w, http.StatusNotFound, "POLICY_NOT_FOUND", "Backup policy not found", nil)
			return
		}
	} else {
		if req.StackID == "" || req.TargetID == "" {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "policy_id or (stack_id + target_id) required", nil)
			return
		}
		pol = BackupPolicyRecord{
			StackID:     req.StackID,
			TargetID:    req.TargetID,
			KeepDaily:   7,
			KeepWeekly:  4,
			KeepMonthly: 6,
			Prune:       true,
			Enabled:     true,
		}
	}

	run, runErr := s.executeBackupPolicy(r.Context(), pol, "manual")
	if runErr != nil {
		writeError(w, http.StatusBadGateway, "BACKUP_RUN_FAILED", runErr.Error(), map[string]any{"run": run})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

func (s *Server) executeBackupPolicy(ctx context.Context, pol BackupPolicyRecord, trigger string) (BackupRunRecord, error) {
	st, err := s.store.GetStack(ctx, pol.StackID)
	if err != nil {
		return BackupRunRecord{}, fmt.Errorf("load stack: %w", err)
	}
	_ = s.decryptStackEnv(&st)

	tRec, err := s.store.GetBackupTarget(ctx, pol.TargetID)
	if err != nil {
		return BackupRunRecord{}, fmt.Errorf("load backup target: %w", err)
	}
	protoTarget, err := s.buildProtocolTarget(tRec)
	if err != nil {
		return BackupRunRecord{}, err
	}

	resolvedHooks, err := s.resolvePolicyHooks(ctx, pol.Hooks)
	if err != nil {
		return BackupRunRecord{}, fmt.Errorf("resolve policy hooks: %w", err)
	}

	run, err := s.store.CreateBackupRun(ctx, BackupRunRecord{
		PolicyID:  pol.ID,
		StackID:   st.ID,
		StackName: st.Name,
		AgentID:   st.AgentID,
		TargetID:  tRec.ID,
		Trigger:   trigger,
		Status:    "running",
	})
	if err != nil {
		return BackupRunRecord{}, err
	}
	s.agents.Broadcast("backup.progress", map[string]any{"run_id": run.ID, "stack_id": st.ID, "status": "running"})

	callCtx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()

	var (
		result protocol.BackupRunResult
		rpcErr error
	)
	if tRec.Type == "hub" {
		result, rpcErr = s.executeHubPullBackup(callCtx, st, tRec, pol, resolvedHooks, trigger)
	} else {
		rpcErr = s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeBackupRun, protocol.BackupRunPayload{
			StackName:   st.Name,
			AgentID:     st.AgentID,
			Trigger:     trigger,
			Target:      protoTarget,
			ComposeYAML: st.ComposeYAML,
			EnvContent:  st.EnvPlaintext,
			Strategies:  pol.StrategyOverrides,
			Hooks:       resolvedHooks,
			Excludes:    pol.Excludes,
			Retention: protocol.BackupRetentionPolicy{
				KeepDaily:   pol.KeepDaily,
				KeepWeekly:  pol.KeepWeekly,
				KeepMonthly: pol.KeepMonthly,
				Prune:       pol.Prune,
			},
		}, &result)
	}

	run.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if rpcErr != nil {
		run.Status = "failed"
		run.ErrorMessage = rpcErr.Error()
		_ = s.store.FinishBackupRun(context.Background(), run)
		s.agents.Broadcast("backup.progress", map[string]any{"run_id": run.ID, "stack_id": st.ID, "status": "failed", "error": rpcErr.Error()})
		s.emitBackupFailureAlert(context.Background(), st, tRec, rpcErr)
		return run, rpcErr
	}

	run.Status = "success"
	run.SnapshotID = result.SnapshotID
	run.BytesAdded = result.BytesAdded
	run.DurationMs = result.DurationMs
	_ = s.store.FinishBackupRun(context.Background(), run)
	s.agents.Broadcast("backup.progress", map[string]any{"run_id": run.ID, "stack_id": st.ID, "status": "success", "snapshot_id": run.SnapshotID})
	return run, nil
}

func (s *Server) emitBackupFailureAlert(ctx context.Context, st StackRecord, target BackupTargetRecord, cause error) {
	channels, err := s.store.ListNotificationChannels(ctx)
	if err != nil {
		return
	}
	ev := AlertEvent{
		Title:     fmt.Sprintf("PierWard Backup fehlgeschlagen: %s", st.Name),
		Severity:  "critical",
		Message:   fmt.Sprintf("Backup for stack %q on target %q (agent %s) failed: %v", st.Name, target.Name, st.AgentID, cause),
		StackName: st.Name,
		AgentID:   st.AgentID,
	}
	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}
		secret := ""
		if ch.CredentialsAgeBlob != "" && s.keys != nil && s.keys.Status().HasPrivateKey {
			secret, _ = s.keys.Decrypt(ch.CredentialsAgeBlob)
		}
		if aErr := SendAlert(ctx, ch, secret, ev); aErr != nil {
			s.logger.Warn("failed to send backup alert", "channel", ch.Name, "error", aErr)
		}
	}
}

func (s *Server) handleListBackupSnapshots(w http.ResponseWriter, r *http.Request) {
	targetID := strings.TrimSpace(r.URL.Query().Get("target_id"))
	stackID := strings.TrimSpace(r.URL.Query().Get("stack_id"))
	agentID := strings.TrimSpace(r.URL.Query().Get("agent_id"))

	if targetID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "target_id is required", nil)
		return
	}
	tRec, err := s.store.GetBackupTarget(r.Context(), targetID)
	if err != nil {
		writeError(w, http.StatusNotFound, "TARGET_NOT_FOUND", "Backup target not found", nil)
		return
	}
	stackName := ""
	if stackID != "" {
		if st, sErr := s.store.GetStack(r.Context(), stackID); sErr == nil {
			stackName = st.Name
			if agentID == "" {
				agentID = st.AgentID
			}
		} else {
			stackName = stackID
		}
	}
	if tRec.Type == "hub" {
		snaps, sErr := s.listHubBackupSnapshots(tRec, stackName)
		if sErr != nil {
			writeError(w, http.StatusBadGateway, "SNAPSHOTS_FAILED", sErr.Error(), nil)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"snapshots": snaps})
		return
	}
	if agentID == "" {
		agents, _ := s.store.ListAgents(r.Context())
		for _, a := range agents {
			if a.Status == "online" {
				agentID = a.ID
				break
			}
		}
	}
	if agentID == "" {
		writeError(w, http.StatusBadRequest, "NO_ONLINE_AGENT", "No connected agent available to fetch snapshots", nil)
		return
	}
	protoTarget, err := s.buildProtocolTarget(tRec)
	if err != nil {
		writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", err.Error(), nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var snaps []protocol.BackupSnapshotInfo
	if err := s.agents.CallAgent(callCtx, agentID, protocol.TypeBackupSnapshots, protocol.BackupSnapshotsPayload{
		Target:    protoTarget,
		StackName: stackName,
	}, &snaps); err != nil {
		writeError(w, http.StatusBadGateway, "SNAPSHOTS_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": snaps})
}

type backupRestoreRequest struct {
	AgentID      string              `json:"agent_id"`
	TargetID     string              `json:"target_id"`
	SnapshotID   string              `json:"snapshot_id"`
	Mode         string              `json:"mode"` // "folder" | "container"
	TargetPath   string              `json:"target_path"`
	IncludePaths []string            `json:"include_paths"`
	StackID      string              `json:"stack_id"`
	StackName    string              `json:"stack_name"`
	PolicyID     string              `json:"policy_id"`
	SkipHooks    bool                `json:"skip_hooks"`
	Hooks        []BackupHookBinding `json:"hooks"`
}

func (s *Server) executeBackupRestore(
	ctx context.Context,
	actor string,
	req backupRestoreRequest,
	onProgress func(protocol.BackupRestoreProgressPayload),
) (protocol.BackupRestoreResult, int, string, error) {
	var res protocol.BackupRestoreResult
	req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
	if req.Mode == "" {
		req.Mode = "folder"
	}
	if req.Mode != "folder" && req.Mode != "container" {
		return res, http.StatusBadRequest, "INVALID_INPUT", fmt.Errorf("unsupported restore mode %q", req.Mode)
	}

	var composeYAML string
	var envContent string
	if strings.TrimSpace(req.StackID) != "" {
		st, err := s.store.GetStack(ctx, strings.TrimSpace(req.StackID))
		if err != nil {
			return res, http.StatusNotFound, "STACK_NOT_FOUND", errors.New("stack not found")
		}
		_ = s.decryptStackEnv(&st)
		if req.AgentID == "" {
			req.AgentID = st.AgentID
		}
		if req.StackName == "" {
			req.StackName = st.Name
		}
		composeYAML = st.ComposeYAML
		envContent = st.EnvPlaintext
	}

	var resolvedHooks []protocol.BackupHookSpec
	if !req.SkipHooks {
		bindings := req.Hooks
		if len(bindings) == 0 && strings.TrimSpace(req.PolicyID) != "" {
			if pol, pErr := s.store.GetBackupPolicy(ctx, strings.TrimSpace(req.PolicyID)); pErr == nil {
				bindings = pol.Hooks
			}
		}
		if len(bindings) == 0 && strings.TrimSpace(req.StackID) != "" {
			if policies, pErr := s.store.ListBackupPolicies(ctx); pErr == nil {
				for _, pol := range policies {
					if pol.StackID == strings.TrimSpace(req.StackID) && (req.TargetID == "" || pol.TargetID == req.TargetID) && len(pol.Hooks) > 0 {
						bindings = pol.Hooks
						break
					}
				}
				if len(bindings) == 0 {
					for _, pol := range policies {
						if pol.StackID == strings.TrimSpace(req.StackID) && len(pol.Hooks) > 0 {
							bindings = pol.Hooks
							break
						}
					}
				}
			}
		}
		if len(bindings) > 0 {
			var hErr error
			resolvedHooks, hErr = s.resolvePolicyHooks(ctx, bindings)
			if hErr != nil {
				return res, http.StatusBadRequest, "INVALID_HOOKS", hErr
			}
		}
	}

	if req.AgentID == "" || req.TargetID == "" || req.SnapshotID == "" {
		return res, http.StatusBadRequest, "INVALID_INPUT", errors.New("agent_id, target_id, and snapshot_id are required")
	}
	if req.Mode == "folder" && strings.TrimSpace(req.TargetPath) == "" {
		return res, http.StatusBadRequest, "INVALID_INPUT", errors.New("target_path is required for folder restore")
	}
	if req.Mode == "container" && strings.TrimSpace(req.StackName) == "" {
		return res, http.StatusBadRequest, "INVALID_INPUT", errors.New("stack_id or stack_name is required for container restore")
	}

	tRec, err := s.store.GetBackupTarget(ctx, req.TargetID)
	if err != nil {
		return res, http.StatusNotFound, "TARGET_NOT_FOUND", errors.New("backup target not found")
	}
	protoTarget, err := s.buildProtocolTarget(tRec)
	if err != nil {
		return res, http.StatusLocked, "AGE_KEY_LOCKED", err
	}

	callCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	if tRec.Type == "hub" {
		var rErr error
		res, rErr = s.restoreHubBackup(callCtx, tRec, req.AgentID, req.SnapshotID, req.TargetPath, req.Mode, req.StackName, composeYAML, envContent, resolvedHooks, onProgress)
		if rErr != nil {
			return res, http.StatusBadGateway, "RESTORE_FAILED", rErr
		}
	} else {
		if err := s.agents.CallAgentWithRestoreProgress(callCtx, req.AgentID, protocol.TypeBackupRestore, protocol.BackupRestorePayload{
			Target:       protoTarget,
			SnapshotID:   req.SnapshotID,
			TargetPath:   req.TargetPath,
			Mode:         req.Mode,
			ComposeYAML:  composeYAML,
			EnvContent:   envContent,
			Hooks:        resolvedHooks,
			IncludePaths: req.IncludePaths,
			StackName:    req.StackName,
		}, &res, onProgress); err != nil {
			return res, http.StatusBadGateway, "RESTORE_FAILED", err
		}
	}

	s.store.RecordAudit(ctx, actor, "backup.restore", req.SnapshotID, map[string]any{
		"agent_id":    req.AgentID,
		"mode":        req.Mode,
		"stack_name":  req.StackName,
		"target_path": res.TargetPath,
	})
	return res, http.StatusOK, "", nil
}

func (s *Server) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	var req backupRestoreRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	res, status, code, err := s.executeBackupRestore(r.Context(), userFromContext(r).Username, req, nil)
	if err != nil {
		writeError(w, status, code, err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *Server) handleBackupRestoreWS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := backupRestoreRequest{
		AgentID:    strings.TrimSpace(q.Get("agent_id")),
		TargetID:   strings.TrimSpace(q.Get("target_id")),
		SnapshotID: strings.TrimSpace(q.Get("snapshot_id")),
		Mode:       strings.TrimSpace(q.Get("mode")),
		TargetPath: strings.TrimSpace(q.Get("target_path")),
		StackID:    strings.TrimSpace(q.Get("stack_id")),
		StackName:  strings.TrimSpace(q.Get("stack_name")),
		PolicyID:   strings.TrimSpace(q.Get("policy_id")),
		SkipHooks:  q.Get("skip_hooks") == "true" || q.Get("skip_hooks") == "1",
	}
	actor := "system"
	if u := userFromContext(r); u.Username != "" {
		actor = u.Username
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	var writeMu sync.Mutex
	sendJSON := func(v any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.WriteJSON(v)
	}

	opCtx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()

	go func() {
		for {
			if _, _, rErr := conn.ReadMessage(); rErr != nil {
				cancel()
				return
			}
		}
	}()

	onProgress := func(p protocol.BackupRestoreProgressPayload) {
		ts := p.Timestamp
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		sendJSON(map[string]any{
			"type":    "progress",
			"stage":   p.Stage,
			"message": p.Message,
			"percent": p.Percent,
			"current": p.Current,
			"total":   p.Total,
			"ts":      ts.Format("15:04:05"),
		})
	}

	res, _, _, err := s.executeBackupRestore(opCtx, actor, req, onProgress)
	if err != nil {
		sendJSON(map[string]any{
			"type":  "done",
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	sendJSON(map[string]any{
		"type":   "done",
		"ok":     true,
		"result": res,
	})
}

func (s *Server) handleBackupMaintenance(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AgentID        string `json:"agent_id"`
		TargetID       string `json:"target_id"`
		Action         string `json:"action"` // forget | check | unlock
		StackName      string `json:"stack_name"`
		ReadDataSubset string `json:"read_data_subset"`
		KeepDaily      int    `json:"keep_daily"`
		KeepWeekly     int    `json:"keep_weekly"`
		KeepMonthly    int    `json:"keep_monthly"`
		Prune          bool   `json:"prune"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if req.TargetID == "" || req.Action == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "target_id and action are required", nil)
		return
	}
	tRec, err := s.store.GetBackupTarget(r.Context(), req.TargetID)
	if err != nil {
		writeError(w, http.StatusNotFound, "TARGET_NOT_FOUND", "Backup target not found", nil)
		return
	}
	if tRec.Type == "hub" {
		res, mErr := s.maintainHubBackupTarget(tRec, req.Action, req.StackName, protocol.BackupRetentionPolicy{
			KeepDaily:   req.KeepDaily,
			KeepWeekly:  req.KeepWeekly,
			KeepMonthly: req.KeepMonthly,
			Prune:       req.Prune,
		})
		if mErr != nil {
			writeError(w, http.StatusBadGateway, "MAINTENANCE_FAILED", mErr.Error(), nil)
			return
		}
		s.store.RecordAudit(r.Context(), userFromContext(r).Username, "backup.maintenance."+req.Action, tRec.Name, nil)
		writeJSON(w, http.StatusOK, map[string]any{"result": res})
		return
	}
	if req.AgentID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "agent_id, target_id, and action are required", nil)
		return
	}
	protoTarget, err := s.buildProtocolTarget(tRec)
	if err != nil {
		writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", err.Error(), nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()
	var res protocol.BackupMaintenanceResult
	if err := s.agents.CallAgent(callCtx, req.AgentID, protocol.TypeBackupMaintenance, protocol.BackupMaintenancePayload{
		Target:         protoTarget,
		Action:         req.Action,
		StackName:      req.StackName,
		ReadDataSubset: req.ReadDataSubset,
		Retention: protocol.BackupRetentionPolicy{
			KeepDaily:   req.KeepDaily,
			KeepWeekly:  req.KeepWeekly,
			KeepMonthly: req.KeepMonthly,
			Prune:       req.Prune,
		},
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "MAINTENANCE_FAILED", err.Error(), nil)
		return
	}
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "backup.maintenance."+req.Action, tRec.Name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *Server) handleListNotificationChannels(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListNotificationChannels(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": list})
}

func (s *Server) handleCreateNotificationChannel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Endpoint string `json:"endpoint"`
		Secret   string `json:"secret"`
		Enabled  *bool  `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Type = strings.ToLower(strings.TrimSpace(req.Type))
	req.Endpoint = strings.TrimSpace(req.Endpoint)
	if req.Name == "" || req.Type == "" || req.Endpoint == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "name, type, and endpoint are required", nil)
		return
	}
	switch req.Type {
	case "webhook", "ntfy", "discord":
	default:
		writeError(w, http.StatusBadRequest, "INVALID_CHANNEL_TYPE", fmt.Sprintf("Unsupported type %q", req.Type), nil)
		return
	}

	credBlob := ""
	if strings.TrimSpace(req.Secret) != "" {
		if s.keys == nil || !s.keys.Status().HasPublicKey {
			writeError(w, http.StatusPreconditionFailed, "AGE_KEY_REQUIRED", "age public key required to store channel secret", nil)
			return
		}
		var eErr error
		credBlob, eErr = s.keys.Encrypt(strings.TrimSpace(req.Secret))
		if eErr != nil {
			writeError(w, http.StatusInternalServerError, "SECRET_ENCRYPT_FAILED", eErr.Error(), nil)
			return
		}
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	ch, err := s.store.CreateNotificationChannel(r.Context(), NotificationChannelRecord{
		Name:               req.Name,
		Type:               req.Type,
		Endpoint:           req.Endpoint,
		CredentialsAgeBlob: credBlob,
		Enabled:            enabled,
	})
	if err != nil {
		writeError(w, http.StatusConflict, "CHANNEL_CREATE_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"channel": ch})
}

func (s *Server) handleDeleteNotificationChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteNotificationChannel(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Channel not found", nil)
			return
		}
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleTestNotificationChannel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ChannelID string `json:"channel_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	channels, err := s.store.ListNotificationChannels(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	var target *NotificationChannelRecord
	for i := range channels {
		if channels[i].ID == req.ChannelID || req.ChannelID == "" {
			target = &channels[i]
			break
		}
	}
	if target == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Notification channel not found", nil)
		return
	}
	secret := ""
	if target.CredentialsAgeBlob != "" && s.keys != nil && s.keys.Status().HasPrivateKey {
		secret, _ = s.keys.Decrypt(target.CredentialsAgeBlob)
	}
	if err := SendAlert(r.Context(), *target, secret, AlertEvent{
		Title:    "PierWard Testbenachrichtigung",
		Severity: "info",
		Message:  "Dies ist ein Test-Alert deines PierWard Hubs.",
	}); err != nil {
		writeError(w, http.StatusBadGateway, "ALERT_TEST_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true})
}
