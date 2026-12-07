package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"pierward/internal/gitstore"
	"pierward/internal/runtime"
)

type gitCredentialsSecret struct {
	HTTPSPAT      string `json:"https_pat,omitempty"`
	SSHPrivateKey string `json:"ssh_private_key,omitempty"`
}

func (s *Server) restoreGitEngineFromStore() {
	if s.git == nil || s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rec, err := s.store.GetGitConfig(ctx)
	if err != nil {
		s.logger.Warn("failed to load git_config from store", "error", err)
		return
	}
	if rec.RemoteURL == "" && rec.Status == "unconfigured" {
		return
	}
	var creds gitCredentialsSecret
	if rec.CredentialsAgeBlob != "" && s.keys != nil && s.keys.Status().HasPrivateKey {
		if plain, dErr := s.keys.Decrypt(rec.CredentialsAgeBlob); dErr == nil {
			_ = json.Unmarshal([]byte(plain), &creds)
		}
	}
	_ = s.git.Configure(ctx, gitstore.Config{
		RemoteURL:     rec.RemoteURL,
		Branch:        rec.Branch,
		AuthType:      rec.AuthType,
		HTTPSUsername: rec.HTTPSUsername,
		HTTPSPAT:      creds.HTTPSPAT,
		SSHPrivateKey: creds.SSHPrivateKey,
		AutoPush:      rec.AutoPush,
	})
}

func (s *Server) encryptStackEnv(plain string) (envPlaintext string, envAgeBlob string, err error) {
	if plain == "" {
		return "", "", nil
	}
	if s.keys != nil && s.keys.Status().HasPublicKey {
		cipher, eErr := s.keys.Encrypt(plain)
		if eErr != nil {
			return "", "", eErr
		}
		return "", cipher, nil
	}
	return plain, "", nil
}

func (s *Server) decryptStackEnv(st *StackRecord) error {
	if st == nil || st.EnvAgeBlob == "" {
		return nil
	}
	if s.keys == nil || !s.keys.Status().HasPrivateKey {
		return errors.New("age private key is locked or not configured")
	}
	plain, err := s.keys.Decrypt(st.EnvAgeBlob)
	if err != nil {
		return err
	}
	st.EnvPlaintext = plain
	return nil
}

func (s *Server) buildStackMeta(st StackRecord) gitstore.StackMeta {
	assigns := make(map[string][]gitstore.StackNetworkAssignment)
	for _, al := range st.Allocations {
		assigns[al.ServiceName] = append(assigns[al.ServiceName], gitstore.StackNetworkAssignment{
			Network:     al.NetworkName,
			IPv4Address: al.IPv4Address,
		})
	}
	return gitstore.StackMeta{
		SchemaVersion:      1,
		ID:                 st.ID,
		Name:               st.Name,
		AgentID:            st.AgentID,
		NetworkAssignments: assigns,
	}
}

func (s *Server) syncStackToGit(ctx context.Context, actor, action string, st *StackRecord) {
	if s.git == nil || st == nil {
		return
	}
	if err := s.git.Init(ctx); err != nil {
		s.logger.Warn("git init failed during stack sync", "stack", st.Name, "error", err)
		return
	}
	repoDir := s.git.Config().RepoDir
	if s.keys != nil && s.keys.Status().HasPublicKey {
		_ = gitstore.WriteRecipientsFile(repoDir, []string{s.keys.Status().PublicKey})
	}
	if ag, aErr := s.store.GetAgent(ctx, st.AgentID); aErr == nil {
		_ = gitstore.WriteAgentFile(repoDir, gitstore.AgentMeta{
			ID:          ag.ID,
			Name:        ag.Name,
			OS:          ag.OS,
			Arch:        ag.Arch,
			RuntimeType: ag.RuntimeType,
			Rootless:    ag.Rootless,
		})
	}

	envAge := st.EnvAgeBlob
	if envAge == "" && st.EnvPlaintext != "" && s.keys != nil && s.keys.Status().HasPublicKey {
		if enc, eErr := s.keys.Encrypt(st.EnvPlaintext); eErr == nil {
			envAge = enc
		}
	}
	if err := gitstore.WriteStackFiles(repoDir, s.buildStackMeta(*st), st.ComposeYAML, envAge); err != nil {
		s.logger.Warn("write stack files to git failed", "stack", st.Name, "error", err)
		return
	}

	msg := fmt.Sprintf("stack(%s): %s [by %s]", st.Name, action, actor)
	sha, err := s.git.CommitAll(ctx, msg)
	s.persistGitStatus(ctx, err)
	if sha != "" {
		st.GitCommitSHA = sha
		_ = s.store.UpdateStackGitCommit(ctx, st.ID, sha)
	}
}

func (s *Server) deleteStackFromGit(ctx context.Context, actor, stackName string) {
	if s.git == nil || stackName == "" {
		return
	}
	if err := s.git.Init(ctx); err != nil {
		return
	}
	if err := gitstore.DeleteStackFiles(s.git.Config().RepoDir, stackName); err != nil {
		s.logger.Warn("delete stack files from git failed", "stack", stackName, "error", err)
		return
	}
	_, err := s.git.CommitAll(ctx, fmt.Sprintf("stack(%s): delete [by %s]", stackName, actor))
	s.persistGitStatus(ctx, err)
}

func (s *Server) syncNetworkToGit(ctx context.Context, actor, action string, n NetworkRecord) {
	if s.git == nil {
		return
	}
	if err := s.git.Init(ctx); err != nil {
		return
	}
	meta := gitstore.NetworkMeta{
		ID:            n.ID,
		Name:          n.Name,
		Driver:        n.Driver,
		IPvLANMode:    n.IPvLANMode,
		Subnet:        n.Subnet,
		Gateway:       n.Gateway,
		IPRange:       n.IPRange,
		VLANID:        n.VLANID,
		Internal:      n.Internal,
		AgentBindings: n.AgentBindings,
	}
	if err := gitstore.WriteNetworkFile(s.git.Config().RepoDir, meta); err != nil {
		s.logger.Warn("write network file to git failed", "network", n.Name, "error", err)
		return
	}
	_, err := s.git.CommitAll(ctx, fmt.Sprintf("network(%s): %s [by %s]", n.Name, action, actor))
	s.persistGitStatus(ctx, err)
}

func (s *Server) deleteNetworkFromGit(ctx context.Context, actor, netName string) {
	if s.git == nil || netName == "" {
		return
	}
	if err := s.git.Init(ctx); err != nil {
		return
	}
	if err := gitstore.DeleteNetworkFile(s.git.Config().RepoDir, netName); err != nil {
		return
	}
	_, err := s.git.CommitAll(ctx, fmt.Sprintf("network(%s): delete [by %s]", netName, actor))
	s.persistGitStatus(ctx, err)
}

func (s *Server) syncAllToGitRepo(ctx context.Context, actor, msg string) (string, error) {
	if s.git == nil {
		return "", errors.New("git engine not configured")
	}
	if err := s.git.Init(ctx); err != nil {
		return "", err
	}
	repoDir := s.git.Config().RepoDir
	_ = gitstore.WritePierWardConfig(repoDir, gitstore.PierWardConfig{
		SchemaVersion: 1,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	})
	if s.keys != nil && s.keys.Status().HasPublicKey {
		if err := gitstore.WriteRecipientsFile(repoDir, []string{s.keys.Status().PublicKey}); err != nil {
			return "", err
		}
	}

	if agents, err := s.store.ListAgents(ctx); err == nil {
		for _, ag := range agents {
			_ = gitstore.WriteAgentFile(repoDir, gitstore.AgentMeta{
				ID:          ag.ID,
				Name:        ag.Name,
				OS:          ag.OS,
				Arch:        ag.Arch,
				RuntimeType: ag.RuntimeType,
				Rootless:    ag.Rootless,
			})
		}
	}
	if nets, err := s.store.ListNetworks(ctx); err == nil {
		for _, n := range nets {
			_ = gitstore.WriteNetworkFile(repoDir, gitstore.NetworkMeta{
				ID:            n.ID,
				Name:          n.Name,
				Driver:        n.Driver,
				IPvLANMode:    n.IPvLANMode,
				Subnet:        n.Subnet,
				Gateway:       n.Gateway,
				IPRange:       n.IPRange,
				VLANID:        n.VLANID,
				Internal:      n.Internal,
				AgentBindings: n.AgentBindings,
			})
		}
	}
	if stacks, err := s.store.ListStacksWithSecrets(ctx); err == nil {
		for _, st := range stacks {
			_ = gitstore.WriteStackFiles(repoDir, s.buildStackMeta(st), st.ComposeYAML, st.EnvAgeBlob)
		}
	}

	sha, err := s.git.CommitAll(ctx, fmt.Sprintf("%s [by %s]", msg, actor))
	s.persistGitStatus(ctx, err)
	return sha, err
}

func (s *Server) persistGitStatus(ctx context.Context, syncErr error) {
	if s.git == nil || s.store == nil {
		return
	}
	stored, _ := s.store.GetGitConfig(ctx)
	live := s.git.Status(ctx)
	stored.RemoteURL = live.RemoteURL
	stored.Branch = live.Branch
	stored.AuthType = live.AuthType
	stored.AutoPush = live.AutoPush
	stored.Status = live.State
	stored.LastCommitSHA = live.LastCommitSHA
	stored.LastSyncAt = live.LastSyncAt
	stored.ConflictFiles = live.ConflictFiles
	if syncErr != nil {
		stored.LastError = syncErr.Error()
		if errors.Is(syncErr, gitstore.ErrMergeConflict) {
			stored.Status = "conflict"
		} else if stored.Status == "clean" || stored.Status == "unconfigured" {
			stored.Status = "error"
		}
	} else {
		stored.LastError = live.LastError
	}
	_ = s.store.SaveGitConfig(ctx, stored)
}

func (s *Server) handleGetGitConfig(w http.ResponseWriter, r *http.Request) {
	rec, err := s.store.GetGitConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	var live gitstore.Status
	if s.git != nil {
		live = s.git.Status(r.Context())
		if rec.RemoteURL == "" {
			rec.RemoteURL = live.RemoteURL
		}
		if live.LastCommitSHA != "" {
			rec.LastCommitSHA = live.LastCommitSHA
		}
		if live.State != "unconfigured" {
			rec.Status = live.State
		}
		if len(live.ConflictFiles) > 0 {
			rec.ConflictFiles = live.ConflictFiles
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": rec, "live": live})
}

func (s *Server) handleSaveGitConfig(w http.ResponseWriter, r *http.Request) {
	if s.git == nil {
		writeError(w, http.StatusServiceUnavailable, "GIT_UNAVAILABLE", "Git engine not configured", nil)
		return
	}
	var req struct {
		RemoteURL     string `json:"remote_url"`
		Branch        string `json:"branch"`
		AuthType      string `json:"auth_type"`
		HTTPSUsername string `json:"https_username"`
		HTTPSPAT      string `json:"https_pat"`
		SSHPrivateKey string `json:"ssh_private_key"`
		AutoPush      bool   `json:"auto_push"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}

	existing, _ := s.store.GetGitConfig(r.Context())
	var creds gitCredentialsSecret
	if existing.CredentialsAgeBlob != "" && s.keys != nil && s.keys.Status().HasPrivateKey {
		if plain, err := s.keys.Decrypt(existing.CredentialsAgeBlob); err == nil {
			_ = json.Unmarshal([]byte(plain), &creds)
		}
	}
	if req.HTTPSPAT != "" {
		creds.HTTPSPAT = req.HTTPSPAT
	}
	if req.SSHPrivateKey != "" {
		creds.SSHPrivateKey = req.SSHPrivateKey
	}

	cfg := gitstore.Config{
		RepoDir:       s.git.Config().RepoDir,
		RemoteURL:     strings.TrimSpace(req.RemoteURL),
		Branch:        strings.TrimSpace(req.Branch),
		AuthType:      strings.TrimSpace(req.AuthType),
		HTTPSUsername: strings.TrimSpace(req.HTTPSUsername),
		HTTPSPAT:      creds.HTTPSPAT,
		SSHPrivateKey: creds.SSHPrivateKey,
		AutoPush:      req.AutoPush,
	}
	if err := s.git.Configure(r.Context(), cfg); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_GIT_CONFIG", err.Error(), nil)
		return
	}

	credBlob := existing.CredentialsAgeBlob
	if (creds.HTTPSPAT != "" || creds.SSHPrivateKey != "") && s.keys != nil && s.keys.Status().HasPublicKey {
		rawCreds, _ := json.Marshal(creds)
		if enc, err := s.keys.Encrypt(string(rawCreds)); err == nil {
			credBlob = enc
		}
	}
	rec := GitConfigRecord{
		RemoteURL:          s.git.Config().RemoteURL,
		Branch:             s.git.Config().Branch,
		AuthType:           s.git.Config().AuthType,
		HTTPSUsername:      s.git.Config().HTTPSUsername,
		CredentialsAgeBlob: credBlob,
		HasCredentials:     credBlob != "" || creds.HTTPSPAT != "" || creds.SSHPrivateKey != "",
		AutoPush:           req.AutoPush,
		Status:             s.git.Status(r.Context()).State,
		LastCommitSHA:      s.git.Status(r.Context()).LastCommitSHA,
	}
	if err := s.store.SaveGitConfig(r.Context(), rec); err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	actor := userFromContext(r).Username
	_, syncErr := s.syncAllToGitRepo(r.Context(), actor, "chore: configure git repository")
	s.store.RecordAudit(r.Context(), actor, "git.configure", rec.RemoteURL, map[string]any{"auto_push": rec.AutoPush})
	updated, _ := s.store.GetGitConfig(r.Context())
	resp := map[string]any{"config": updated}
	if syncErr != nil {
		resp["sync_warning"] = syncErr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGitSync(w http.ResponseWriter, r *http.Request) {
	if s.git == nil {
		writeError(w, http.StatusServiceUnavailable, "GIT_UNAVAILABLE", "Git engine not configured", nil)
		return
	}
	actor := userFromContext(r).Username
	if _, err := s.syncAllToGitRepo(r.Context(), actor, "chore: manual git sync"); err != nil {
		if errors.Is(err, gitstore.ErrMergeConflict) {
			cfg, _ := s.store.GetGitConfig(r.Context())
			writeError(w, http.StatusConflict, "GIT_CONFLICT", err.Error(), map[string]any{"conflict_files": cfg.ConflictFiles})
			return
		}
		writeError(w, http.StatusBadGateway, "GIT_SYNC_FAILED", err.Error(), nil)
		return
	}
	if s.git.Config().RemoteURL != "" && !s.git.Config().AutoPush {
		if err := s.git.Sync(r.Context()); err != nil {
			s.persistGitStatus(r.Context(), err)
			if errors.Is(err, gitstore.ErrMergeConflict) {
				cfg, _ := s.store.GetGitConfig(r.Context())
				writeError(w, http.StatusConflict, "GIT_CONFLICT", err.Error(), map[string]any{"conflict_files": cfg.ConflictFiles})
				return
			}
			writeError(w, http.StatusBadGateway, "GIT_SYNC_FAILED", err.Error(), nil)
			return
		}
		s.persistGitStatus(r.Context(), nil)
	}
	cfg, _ := s.store.GetGitConfig(r.Context())
	s.store.RecordAudit(r.Context(), actor, "git.sync", cfg.RemoteURL, nil)
	writeJSON(w, http.StatusOK, map[string]any{"config": cfg})
}

func (s *Server) handleGitHistory(w http.ResponseWriter, r *http.Request) {
	if s.git == nil {
		writeJSON(w, http.StatusOK, map[string]any{"commits": []gitstore.CommitInfo{}})
		return
	}
	stackFilter := strings.TrimSpace(r.URL.Query().Get("stack"))
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	commits, err := s.git.History(r.Context(), stackFilter, limit)
	if err != nil {
		writeError(w, http.StatusBadRequest, "GIT_HISTORY_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commits": commits})
}

func (s *Server) handleGitDiff(w http.ResponseWriter, r *http.Request) {
	if s.git == nil {
		writeError(w, http.StatusServiceUnavailable, "GIT_UNAVAILABLE", "Git engine not configured", nil)
		return
	}
	sha := strings.TrimSpace(r.URL.Query().Get("sha"))
	diff, err := s.git.Diff(r.Context(), sha)
	if err != nil {
		status := http.StatusBadRequest
		if !errors.Is(err, gitstore.ErrInvalidCommitSHA) {
			status = http.StatusNotFound
		}
		writeError(w, status, "GIT_DIFF_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sha": sha, "diff": diff})
}

func (s *Server) handleGitRollback(w http.ResponseWriter, r *http.Request) {
	if s.git == nil {
		writeError(w, http.StatusServiceUnavailable, "GIT_UNAVAILABLE", "Git engine not configured", nil)
		return
	}
	var req struct {
		CommitSHA string `json:"commit_sha"`
		StackName string `json:"stack_name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	actor := userFromContext(r).Username
	newSHA, err := s.git.RollbackStack(r.Context(), strings.TrimSpace(req.StackName), strings.TrimSpace(req.CommitSHA), actor)
	s.persistGitStatus(r.Context(), err)
	if err != nil {
		writeError(w, http.StatusBadRequest, "GIT_ROLLBACK_FAILED", err.Error(), nil)
		return
	}

	snap, rErr := gitstore.ReadRepoSnapshot(s.git.Config().RepoDir)
	if rErr != nil {
		writeError(w, http.StatusInternalServerError, "SNAPSHOT_READ_FAILED", rErr.Error(), nil)
		return
	}
	var restored *StackRecord
	for _, rs := range snap.Stacks {
		if rs.Meta.Name != req.StackName {
			continue
		}
		existing, gErr := s.store.GetStack(r.Context(), req.StackName)
		rec := StackRecord{
			Name:                rs.Meta.Name,
			AgentID:             rs.Meta.AgentID,
			State:               "draft",
			ComposeYAML:         rs.ComposeYAML,
			EnvAgeBlob:          rs.EnvAgeBlob,
			GitCommitSHA:        newSHA,
			PortabilityWarnings: runtime.LintCompose(rs.ComposeYAML),
		}
		if gErr == nil {
			rec.ID = existing.ID
			rec.State = existing.State
			rec.LastDeployedAt = existing.LastDeployedAt
		}
		saved, uErr := s.store.UpsertStack(r.Context(), rec)
		if uErr == nil {
			_ = s.decryptStackEnv(&saved)
			restored = &saved
		}
		break
	}
	s.store.RecordAudit(r.Context(), actor, "git.rollback", req.StackName, map[string]any{"from_sha": req.CommitSHA, "new_sha": newSHA})
	writeJSON(w, http.StatusOK, map[string]any{"commit_sha": newSHA, "stack": restored})
}

func (s *Server) handleSecretsKeyStatus(w http.ResponseWriter, _ *http.Request) {
	if s.keys == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": gitstore.KeyStatus{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": s.keys.Status()})
}

func (s *Server) handleGenerateAgeKey(w http.ResponseWriter, r *http.Request) {
	if s.keys == nil {
		writeError(w, http.StatusServiceUnavailable, "KEYSTORE_UNAVAILABLE", "KeyStore not configured", nil)
		return
	}
	var req struct {
		Persist *bool `json:"persist"`
	}
	_ = decodeJSON(r, &req)
	persist := true
	if req.Persist != nil {
		persist = *req.Persist
	}

	// Preserve existing secrets in plaintext before rotating/generating the new key
	existingStacks, _ := s.store.ListStacksWithSecrets(r.Context())
	for i := range existingStacks {
		if existingStacks[i].EnvPlaintext == "" && existingStacks[i].EnvAgeBlob != "" {
			_ = s.decryptStackEnv(&existingStacks[i])
		}
	}

	kp, err := s.keys.GenerateAndSave(persist)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "KEY_GENERATE_FAILED", err.Error(), nil)
		return
	}

	// Encrypt all stack secrets with the new public key and purge plaintext from SQLite
	for _, st := range existingStacks {
		if st.EnvPlaintext != "" {
			enc, eErr := s.keys.Encrypt(st.EnvPlaintext)
			if eErr == nil {
				st.EnvAgeBlob = enc
				st.EnvPlaintext = ""
				_, _ = s.store.UpsertStack(r.Context(), st)
			}
		}
	}

	actor := userFromContext(r).Username
	if s.git != nil {
		_, _ = s.syncAllToGitRepo(r.Context(), actor, "chore(secrets): initialize age recipient key")
	}
	s.store.RecordAudit(r.Context(), actor, "secrets.generate_key", kp.PublicKey, map[string]any{"persisted": persist})
	writeJSON(w, http.StatusCreated, map[string]any{
		"public_key":  kp.PublicKey,
		"private_key": kp.PrivateKey,
		"status":      s.keys.Status(),
	})
}

func (s *Server) handleImportAgeKey(w http.ResponseWriter, r *http.Request) {
	if s.keys == nil {
		writeError(w, http.StatusServiceUnavailable, "KEYSTORE_UNAVAILABLE", "KeyStore not configured", nil)
		return
	}
	var req struct {
		PublicKey  string `json:"public_key"`
		PrivateKey string `json:"private_key"`
		Persist    *bool  `json:"persist"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	persist := false
	if req.Persist != nil {
		persist = *req.Persist
	}
	if err := s.keys.SetKeys(req.PublicKey, req.PrivateKey, persist); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_AGE_KEY", err.Error(), nil)
		return
	}
	s.restoreGitEngineFromStore()
	actor := userFromContext(r).Username
	if s.git != nil {
		_, _ = s.syncAllToGitRepo(r.Context(), actor, "chore(secrets): update age recipient")
	}
	s.store.RecordAudit(r.Context(), actor, "secrets.import_key", s.keys.Status().PublicKey, map[string]any{"persisted": persist})
	writeJSON(w, http.StatusOK, map[string]any{"status": s.keys.Status()})
}

func (s *Server) handleRecoverFromGit(w http.ResponseWriter, r *http.Request) {
	if s.git == nil || s.keys == nil {
		writeError(w, http.StatusServiceUnavailable, "RECOVERY_UNAVAILABLE", "GitEngine or KeyStore not configured", nil)
		return
	}
	var req struct {
		RemoteURL     string `json:"git_url"`
		Branch        string `json:"branch"`
		AuthType      string `json:"auth_type"`
		HTTPSUsername string `json:"https_username"`
		HTTPSPAT      string `json:"https_pat"`
		SSHPrivateKey string `json:"ssh_private_key"`
		AgePrivateKey string `json:"age_private_key"`
		PersistKey    *bool  `json:"persist_key"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if strings.TrimSpace(req.RemoteURL) == "" || strings.TrimSpace(req.AgePrivateKey) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "git_url and age_private_key are required", nil)
		return
	}

	snap, err := s.git.RecoverFromRemote(r.Context(), gitstore.Config{
		RepoDir:       s.git.Config().RepoDir,
		RemoteURL:     req.RemoteURL,
		Branch:        req.Branch,
		AuthType:      req.AuthType,
		HTTPSUsername: req.HTTPSUsername,
		HTTPSPAT:      req.HTTPSPAT,
		SSHPrivateKey: req.SSHPrivateKey,
		AutoPush:      true,
	}, req.AgePrivateKey)
	if err != nil {
		writeError(w, http.StatusBadRequest, "RECOVERY_FAILED", err.Error(), nil)
		return
	}

	persistKey := true
	if req.PersistKey != nil {
		persistKey = *req.PersistKey
	}
	if err := s.keys.SetKeys("", req.AgePrivateKey, persistKey); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_AGE_KEY", err.Error(), nil)
		return
	}

	// 1. Restore Agent metadata (ensure FK targets exist as offline until agents connect)
	knownAgents := make(map[string]bool)
	for _, am := range snap.Agents {
		if _, gErr := s.store.GetAgent(r.Context(), am.ID); errors.Is(gErr, ErrNotFound) {
			_ = s.store.UpsertAgent(r.Context(), AgentRecord{
				ID:          am.ID,
				Name:        am.Name,
				Status:      "offline",
				OS:          am.OS,
				Arch:        am.Arch,
				RuntimeType: am.RuntimeType,
				Rootless:    am.Rootless,
			})
		}
		knownAgents[am.ID] = true
	}

	// 2. Restore Networks
	netByName := make(map[string]NetworkRecord)
	for _, nm := range snap.Networks {
		rec := NetworkRecord{
			ID:            nm.ID,
			Name:          nm.Name,
			Driver:        nm.Driver,
			IPvLANMode:    nm.IPvLANMode,
			Subnet:        nm.Subnet,
			Gateway:       nm.Gateway,
			IPRange:       nm.IPRange,
			VLANID:        nm.VLANID,
			Internal:      nm.Internal,
			AgentBindings: nm.AgentBindings,
		}
		if existing, gErr := s.store.GetNetwork(r.Context(), nm.Name); gErr == nil {
			rec.ID = existing.ID
		}
		savedNet, uErr := s.store.UpsertNetwork(r.Context(), rec)
		if uErr == nil {
			netByName[savedNet.Name] = savedNet
		}
	}

	// 3. Restore Stacks & encrypted secrets + IPAM allocations
	restoredStacks := 0
	for _, rs := range snap.Stacks {
		agentID := rs.Meta.AgentID
		if agentID != "" && !knownAgents[agentID] {
			if _, gErr := s.store.GetAgent(r.Context(), agentID); errors.Is(gErr, ErrNotFound) {
				_ = s.store.UpsertAgent(r.Context(), AgentRecord{
					ID:     agentID,
					Name:   agentID,
					Status: "offline",
				})
			}
			knownAgents[agentID] = true
		}
		stRec := StackRecord{
			ID:                  rs.Meta.ID,
			Name:                rs.Meta.Name,
			AgentID:             agentID,
			State:               "recovered",
			ComposeYAML:         rs.ComposeYAML,
			EnvAgeBlob:          rs.EnvAgeBlob,
			GitCommitSHA:        s.git.Status(r.Context()).LastCommitSHA,
			PortabilityWarnings: runtime.LintCompose(rs.ComposeYAML),
		}
		if existing, gErr := s.store.GetStack(r.Context(), rs.Meta.Name); gErr == nil {
			stRec.ID = existing.ID
		}
		savedSt, uErr := s.store.UpsertStack(r.Context(), stRec)
		if uErr != nil {
			s.logger.Error("failed to restore stack during recovery", "stack", rs.Meta.Name, "error", uErr)
			continue
		}
		for svc, assigns := range rs.Meta.NetworkAssignments {
			for _, asg := range assigns {
				if n, ok := netByName[asg.Network]; ok {
					_, _ = s.allocateIPForStack(r.Context(), n.ID, savedSt.ID, svc, asg.IPv4Address)
				}
			}
		}
		restoredStacks++
	}

	// 4. Persist Git config & encrypted credentials
	var credBlob string
	if req.HTTPSPAT != "" || req.SSHPrivateKey != "" {
		rawCreds, _ := json.Marshal(gitCredentialsSecret{HTTPSPAT: req.HTTPSPAT, SSHPrivateKey: req.SSHPrivateKey})
		credBlob, _ = s.keys.Encrypt(string(rawCreds))
	}
	_ = s.store.SaveGitConfig(r.Context(), GitConfigRecord{
		RemoteURL:          s.git.Config().RemoteURL,
		Branch:             s.git.Config().Branch,
		AuthType:           s.git.Config().AuthType,
		HTTPSUsername:      s.git.Config().HTTPSUsername,
		CredentialsAgeBlob: credBlob,
		HasCredentials:     credBlob != "",
		AutoPush:           true,
		Status:             "synced",
		LastCommitSHA:      s.git.Status(r.Context()).LastCommitSHA,
		LastSyncAt:         time.Now().UTC().Format(time.RFC3339),
	})

	actor := userFromContext(r).Username
	s.store.RecordAudit(r.Context(), actor, "secrets.recover", req.RemoteURL, map[string]any{
		"stacks":   restoredStacks,
		"networks": len(netByName),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"recovered_stacks":   restoredStacks,
		"recovered_networks": len(netByName),
		"recovered_agents":   len(snap.Agents),
		"key_status":         s.keys.Status(),
	})
}
