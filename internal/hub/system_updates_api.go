package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"time"

	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/updater"
)

type systemHubStatus struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	DeployMode      string `json:"deploy_mode"`
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	CanSelfUpdate   bool   `json:"can_self_update"`
	SelfUpdateNote  string `json:"self_update_note,omitempty"`
	AssetName       string `json:"asset_name,omitempty"`
	AssetAvailable  bool   `json:"asset_available"`
	ImageRef        string `json:"image_ref,omitempty"`
}

type systemComponentStatus struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Role            string `json:"role"` // proxy | agent
	Status          string `json:"status"`
	DeployMode      string `json:"deploy_mode"`
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	ProxyAgentID    string `json:"proxy_agent_id,omitempty"`
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	AssetAvailable  bool   `json:"asset_available"`
	AssetName       string `json:"asset_name,omitempty"`
	ImageRef        string `json:"image_ref,omitempty"`
	Note            string `json:"note,omitempty"`
}

type systemUpdatesStatusResponse struct {
	Config                SystemUpdateConfigRecord `json:"config"`
	Release               *updater.GitHubRelease   `json:"release,omitempty"`
	Hub                   systemHubStatus          `json:"hub"`
	Proxies               []systemComponentStatus  `json:"proxies"`
	Agents                []systemComponentStatus  `json:"agents"`
	UpdatesAvailableCount int                      `json:"updates_available_count"`
	ActiveJob             *SystemUpdateJobRecord   `json:"active_job,omitempty"`
	RecentJobs            []SystemUpdateJobRecord  `json:"recent_jobs"`
}

func (s *Server) releaseClient() *updater.GitHubReleaseClient {
	if s.cfg.ReleaseClient != nil {
		return s.cfg.ReleaseClient
	}
	return updater.NewGitHubReleaseClient()
}

func (s *Server) StartSystemUpdateLoop(ctx context.Context) {
	if repo := strings.TrimSpace(s.cfg.DefaultReleaseRepo); repo != "" {
		if cfg, err := s.store.GetSystemUpdateConfig(ctx); err == nil && strings.TrimSpace(cfg.GitHubRepo) == "" {
			if _, _, canonical, pErr := updater.ParseGitHubRepo(repo); pErr == nil {
				cfg.GitHubRepo = canonical
				_, _ = s.store.UpsertSystemUpdateConfig(ctx, cfg)
			}
		}
	}

	logging.SafeGo(s.logger, "system-update-resume", func() {
		s.ResumePendingSystemUpdateJob(ctx)
	})

	logging.SafeGo(s.logger, "system-update-poller", func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
		s.maybePollGitHubRelease(ctx)

		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.maybePollGitHubRelease(ctx)
			}
		}
	})
}

func (s *Server) maybePollGitHubRelease(ctx context.Context) {
	cfg, err := s.store.GetSystemUpdateConfig(ctx)
	if err != nil || strings.TrimSpace(cfg.GitHubRepo) == "" {
		return
	}
	interval := time.Duration(cfg.CheckIntervalMin) * time.Minute
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	if cfg.LastCheckedAt != "" {
		if last, pErr := time.Parse(time.RFC3339, cfg.LastCheckedAt); pErr == nil {
			if time.Since(last) < interval {
				return
			}
		}
	}
	if _, _, err := s.refreshGitHubRelease(ctx); err != nil {
		s.logger.Debug("periodic GitHub release check failed", "repo", cfg.GitHubRepo, "error", err)
	}
}

func (s *Server) refreshGitHubRelease(ctx context.Context) (SystemUpdateConfigRecord, *updater.GitHubRelease, error) {
	cfg, err := s.store.GetSystemUpdateConfig(ctx)
	if err != nil {
		return cfg, nil, err
	}
	repo := strings.TrimSpace(cfg.GitHubRepo)
	if repo == "" {
		return cfg, nil, errors.New("kein GitHub-Repository konfiguriert")
	}

	checkCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	rel, fErr := s.releaseClient().FetchLatestRelease(checkCtx, repo)
	cfg.LastCheckedAt = time.Now().UTC().Format(time.RFC3339)
	if fErr != nil {
		cfg.LastError = fErr.Error()
		_, _ = s.store.UpsertSystemUpdateConfig(ctx, cfg)
		var cached updater.GitHubRelease
		if cfg.ReleaseJSON != "" && json.Unmarshal([]byte(cfg.ReleaseJSON), &cached) == nil {
			return cfg, &cached, fErr
		}
		return cfg, nil, fErr
	}

	rawJSON, _ := json.Marshal(rel)
	cfg.GitHubRepo = rel.RepoURL
	cfg.LatestVersion = rel.Version
	cfg.LatestTag = rel.TagName
	cfg.ReleaseURL = rel.HTMLURL
	cfg.ReleaseNotes = rel.Body
	cfg.ReleaseJSON = string(rawJSON)
	cfg.LastError = ""
	saved, uErr := s.store.UpsertSystemUpdateConfig(ctx, cfg)
	if uErr != nil {
		return cfg, &rel, uErr
	}
	s.agents.Broadcast("system.updates.checked", map[string]any{
		"latest_version": rel.Version,
		"latest_tag":     rel.TagName,
	})
	return saved, &rel, nil
}

func parseCachedRelease(cfg SystemUpdateConfigRecord) *updater.GitHubRelease {
	if strings.TrimSpace(cfg.ReleaseJSON) == "" {
		return nil
	}
	var rel updater.GitHubRelease
	if err := json.Unmarshal([]byte(cfg.ReleaseJSON), &rel); err != nil {
		return nil
	}
	return &rel
}

func (s *Server) buildSystemUpdatesStatus(ctx context.Context) (systemUpdatesStatusResponse, error) {
	cfg, err := s.store.GetSystemUpdateConfig(ctx)
	if err != nil {
		return systemUpdatesStatusResponse{}, err
	}
	rel := parseCachedRelease(cfg)

	hubMode := s.hubDeployMode
	if hubMode == "" {
		hubMode = "binary"
	}
	hubAsset := updater.ExpectedBinaryAssetName("hub", stdruntime.GOOS, stdruntime.GOARCH)
	hubStatus := systemHubStatus{
		CurrentVersion: HubVersion,
		LatestVersion:  cfg.LatestVersion,
		DeployMode:     hubMode,
		OS:             stdruntime.GOOS,
		Arch:           stdruntime.GOARCH,
		AssetName:      hubAsset,
	}
	if cfg.LatestVersion != "" {
		hubStatus.UpdateAvailable = updater.IsNewerVersion(HubVersion, cfg.LatestVersion)
	}
	if hubMode == "container" {
		if rel != nil {
			hubStatus.ImageRef = rel.HubImage
		}
		if s.hubContainerID != "" && hasContainerSocketAccess() {
			hubStatus.CanSelfUpdate = true
			hubStatus.AssetAvailable = rel != nil && rel.HubImage != ""
		} else {
			hubStatus.CanSelfUpdate = false
			hubStatus.AssetAvailable = rel != nil && rel.HubImage != ""
			hubStatus.SelfUpdateNote = "Container-Hub ohne gemounteten Docker-Socket: Update des Hub-Containers manuell per 'docker compose pull && docker compose up -d' ausführen."
		}
	} else {
		hubStatus.CanSelfUpdate = true
		if rel != nil {
			_, ok := rel.Assets[hubAsset]
			hubStatus.AssetAvailable = ok
			if !ok {
				hubStatus.SelfUpdateNote = fmt.Sprintf("Kein Release-Binary %q im GitHub-Release gefunden.", hubAsset)
			}
		}
	}

	allAgents, err := s.store.ListAgents(ctx)
	if err != nil {
		return systemUpdatesStatusResponse{}, err
	}
	proxies := make([]systemComponentStatus, 0)
	agents := make([]systemComponentStatus, 0)
	updatesCount := 0
	if hubStatus.UpdateAvailable {
		updatesCount++
	}

	for _, ag := range allAgents {
		curVer := stringCap(ag.Capabilities, "agent_version")
		deployMode := stringCap(ag.Capabilities, "deploy_mode")
		role := "agent"
		if ag.RuntimeType == "proxy" || stringCap(ag.Capabilities, "role") == "proxy" || deployMode == "proxy" {
			role = "proxy"
			deployMode = "binary"
		} else if deployMode == "" {
			deployMode = "binary"
		}

		comp := systemComponentStatus{
			ID:             ag.ID,
			Name:           ag.Name,
			Role:           role,
			Status:         ag.Status,
			DeployMode:     deployMode,
			OS:             ag.OS,
			Arch:           ag.Arch,
			ProxyAgentID:   ag.ProxyAgentID,
			CurrentVersion: curVer,
			LatestVersion:  cfg.LatestVersion,
		}
		if cfg.LatestVersion != "" && curVer != "" {
			comp.UpdateAvailable = updater.IsNewerVersion(curVer, cfg.LatestVersion)
		} else if cfg.LatestVersion != "" && curVer == "" {
			comp.UpdateAvailable = true
		}

		if rel != nil {
			if role == "agent" && deployMode == "container" {
				comp.ImageRef = rel.AgentImage
				comp.AssetAvailable = rel.AgentImage != ""
			} else if ag.OS != "" && ag.Arch != "" {
				assetComp := "agent"
				if role == "proxy" {
					assetComp = "proxy"
				}
				comp.AssetName = updater.ExpectedBinaryAssetName(assetComp, ag.OS, ag.Arch)
				_, comp.AssetAvailable = rel.Assets[comp.AssetName]
				if !comp.AssetAvailable {
					comp.Note = fmt.Sprintf("Asset %q fehlt im Release", comp.AssetName)
				}
			} else {
				comp.Note = "Plattform (OS/Arch) noch unbekannt"
			}
		}

		if comp.UpdateAvailable {
			updatesCount++
		}
		if role == "proxy" {
			proxies = append(proxies, comp)
		} else {
			agents = append(agents, comp)
		}
	}

	jobs, err := s.store.ListSystemUpdateJobs(ctx, 15)
	if err != nil {
		return systemUpdatesStatusResponse{}, err
	}
	var activeJob *SystemUpdateJobRecord
	for i := range jobs {
		if jobs[i].Status == "running" {
			cp := jobs[i]
			activeJob = &cp
			break
		}
	}

	return systemUpdatesStatusResponse{
		Config:                cfg,
		Release:               rel,
		Hub:                   hubStatus,
		Proxies:               proxies,
		Agents:                agents,
		UpdatesAvailableCount: updatesCount,
		ActiveJob:             activeJob,
		RecentJobs:            jobs,
	}, nil
}

func stringCap(caps map[string]any, key string) string {
	if caps == nil {
		return ""
	}
	v, ok := caps[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return fmt.Sprint(v)
	}
	return strings.TrimSpace(s)
}

func hasContainerSocketAccess() bool {
	for _, p := range []string{"/var/run/docker.sock", "/run/podman/podman.sock"} {
		if _, err := os.Stat(p); err == nil {
			if _, err := updater.DetectCLIContainerOps(); err == nil {
				return true
			}
		}
	}
	return false
}

func (s *Server) handleGetSystemUpdatesStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.buildSystemUpdatesStatus(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleSaveSystemUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GitHubRepo       string `json:"github_repo"`
		CheckIntervalMin int    `json:"check_interval_min"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}

	cur, err := s.store.GetSystemUpdateConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if req.CheckIntervalMin > 0 {
		cur.CheckIntervalMin = req.CheckIntervalMin
	}

	rawRepo := strings.TrimSpace(req.GitHubRepo)
	if rawRepo == "" {
		cur.GitHubRepo = ""
		cur.LatestVersion = ""
		cur.LatestTag = ""
		cur.ReleaseURL = ""
		cur.ReleaseNotes = ""
		cur.ReleaseJSON = ""
		cur.LastCheckedAt = ""
		cur.LastError = ""
		if _, err := s.store.UpsertSystemUpdateConfig(r.Context(), cur); err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
			return
		}
		status, err := s.buildSystemUpdatesStatus(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
			return
		}
		writeJSON(w, http.StatusOK, status)
		return
	}

	_, _, canonical, pErr := updater.ParseGitHubRepo(rawRepo)
	if pErr != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REPO", pErr.Error(), nil)
		return
	}
	if cur.GitHubRepo != canonical {
		cur.LatestVersion = ""
		cur.LatestTag = ""
		cur.ReleaseURL = ""
		cur.ReleaseNotes = ""
		cur.ReleaseJSON = ""
		cur.LastCheckedAt = ""
		cur.LastError = ""
	}
	cur.GitHubRepo = canonical
	if _, err := s.store.UpsertSystemUpdateConfig(r.Context(), cur); err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	_, _, _ = s.refreshGitHubRelease(r.Context())
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "system_updates.config", canonical, nil)

	status, err := s.buildSystemUpdatesStatus(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleCheckSystemUpdates(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetSystemUpdateConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if strings.TrimSpace(cfg.GitHubRepo) == "" {
		writeError(w, http.StatusBadRequest, "REPO_NOT_CONFIGURED", "Bitte zuerst die GitHub-Repository-Adresse hinterlegen.", nil)
		return
	}

	if _, _, rErr := s.refreshGitHubRelease(r.Context()); rErr != nil {
		writeError(w, http.StatusBadGateway, "GITHUB_CHECK_FAILED", rErr.Error(), nil)
		return
	}
	status, err := s.buildSystemUpdatesStatus(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleListSystemUpdateJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.store.ListSystemUpdateJobs(r.Context(), 30)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (s *Server) handleApplySystemUpdates(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope    string `json:"scope"` // chain | hub | proxies | agents | single | chain_without_hub
		TargetID string `json:"target_id"`
		Force    bool   `json:"force"`
	}
	if r.Body != nil {
		_ = decodeJSON(r, &req)
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "chain"
	}
	switch scope {
	case "chain", "hub", "proxies", "agents", "single", "chain_without_hub":
	default:
		writeError(w, http.StatusBadRequest, "INVALID_SCOPE", "scope must be chain, chain_without_hub, hub, proxies, agents, or single", nil)
		return
	}
	if scope == "single" && strings.TrimSpace(req.TargetID) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "target_id is required when scope=single", nil)
		return
	}

	s.sysUpdateMu.Lock()
	defer s.sysUpdateMu.Unlock()

	if existing, err := s.store.GetActiveSystemUpdateJob(r.Context()); err == nil && existing.ID != "" {
		writeError(w, http.StatusConflict, "UPDATE_IN_PROGRESS", "Es läuft bereits ein System-Update-Job ("+existing.ID+").", map[string]any{"job": existing})
		return
	}

	cfg, err := s.store.GetSystemUpdateConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if strings.TrimSpace(cfg.GitHubRepo) == "" {
		writeError(w, http.StatusBadRequest, "REPO_NOT_CONFIGURED", "Bitte zuerst die GitHub-Repository-Adresse hinterlegen.", nil)
		return
	}
	rel := parseCachedRelease(cfg)
	if rel == nil {
		var rErr error
		cfg, rel, rErr = s.refreshGitHubRelease(r.Context())
		if rErr != nil || rel == nil {
			msg := "GitHub Release konnte nicht geladen werden"
			if rErr != nil {
				msg = rErr.Error()
			}
			writeError(w, http.StatusBadGateway, "GITHUB_CHECK_FAILED", msg, nil)
			return
		}
	}

	status, err := s.buildSystemUpdatesStatus(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	steps := make([]SystemUpdateStep, 0)
	includeHub := false
	addHub := scope == "chain" || scope == "hub" || (scope == "single" && req.TargetID == "hub")
	if addHub && (req.Force || status.Hub.UpdateAvailable) {
		includeHub = true
		steps = append(steps, SystemUpdateStep{
			ID:            "hub",
			Role:          "hub",
			Name:          "PierWard Hub",
			DeployMode:    status.Hub.DeployMode,
			OS:            status.Hub.OS,
			Arch:          status.Hub.Arch,
			FromVersion:   HubVersion,
			TargetVersion: rel.Version,
			Status:        "pending",
		})
	}

	if scope == "chain" || scope == "chain_without_hub" || scope == "proxies" || scope == "single" {
		for _, px := range status.Proxies {
			if scope == "single" && px.ID != req.TargetID {
				continue
			}
			if !req.Force && !px.UpdateAvailable {
				continue
			}
			steps = append(steps, SystemUpdateStep{
				ID:            px.ID,
				Role:          "proxy",
				Name:          px.Name,
				DeployMode:    px.DeployMode,
				OS:            px.OS,
				Arch:          px.Arch,
				FromVersion:   px.CurrentVersion,
				TargetVersion: rel.Version,
				Status:        "pending",
			})
		}
	}

	if scope == "chain" || scope == "chain_without_hub" || scope == "agents" || scope == "single" {
		for _, ag := range status.Agents {
			if scope == "single" && ag.ID != req.TargetID {
				continue
			}
			if !req.Force && !ag.UpdateAvailable {
				continue
			}
			steps = append(steps, SystemUpdateStep{
				ID:            ag.ID,
				Role:          "agent",
				Name:          ag.Name,
				DeployMode:    ag.DeployMode,
				OS:            ag.OS,
				Arch:          ag.Arch,
				ProxyAgentID:  ag.ProxyAgentID,
				FromVersion:   ag.CurrentVersion,
				TargetVersion: rel.Version,
				Status:        "pending",
			})
		}
	}

	if len(steps) == 0 {
		writeError(w, http.StatusBadRequest, "NOTHING_TO_UPDATE", "Alle ausgewählten Komponenten sind bereits auf der neuesten Version v"+rel.Version+".", nil)
		return
	}

	initialPhase := "agents"
	for _, st := range steps {
		if st.Role == "hub" {
			initialPhase = "hub"
			break
		}
		if st.Role == "proxy" {
			initialPhase = "proxies"
		}
	}

	job, err := s.store.CreateSystemUpdateJob(r.Context(), SystemUpdateJobRecord{
		TargetVersion: rel.Version,
		TargetTag:     rel.TagName,
		Status:        "running",
		CurrentPhase:  initialPhase,
		IncludeHub:    includeHub,
		Steps:         steps,
		StartedBy:     userFromContext(r).Username,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "system_updates.apply", rel.TagName, map[string]any{
		"scope":  scope,
		"job_id": job.ID,
		"steps":  len(steps),
	})
	s.agents.Broadcast("system.updates.job", job)

	logging.SafeGo(s.logger, "system-update-job-"+job.ID, func() {
		s.executeSystemUpdateJob(context.Background(), job)
	})

	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

func (s *Server) ensureReleaseAssetCached(ctx context.Context, rel updater.GitHubRelease, assetName string) (localPath, shaHex string, err error) {
	asset, ok := rel.Assets[assetName]
	if !ok || strings.TrimSpace(asset.BrowserDownloadURL) == "" {
		return "", "", fmt.Errorf("release asset %q not found in %s", assetName, rel.TagName)
	}
	baseDir := strings.TrimSpace(s.cfg.DataDir)
	if baseDir == "" {
		baseDir = filepath.Join(os.TempDir(), "pierward-hub")
	}
	cacheDir := filepath.Join(baseDir, "release-cache", sanitizeCacheSegment(rel.TagName))
	if err := os.MkdirAll(cacheDir, 0o750); err != nil {
		return "", "", err
	}
	dstPath := filepath.Join(cacheDir, filepath.Base(assetName))

	if sum, ok := verifyFileSHA256(dstPath, asset.SHA256); ok {
		return dstPath, sum, nil
	}

	httpClient := s.releaseClient().HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.BrowserDownloadURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "PierWard-Hub")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("download release asset %s: %w", assetName, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("download %s returned HTTP %d", assetName, resp.StatusCode)
	}

	tmpPath := dstPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return "", "", err
	}
	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, hasher), resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("stream %s: %w", assetName, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", "", err
	}

	actualSum := hex.EncodeToString(hasher.Sum(nil))
	if want := strings.TrimSpace(asset.SHA256); want != "" && !strings.EqualFold(actualSum, want) {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("sha256 mismatch for %s: got %s want %s", assetName, actualSum, want)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", "", err
	}
	return dstPath, actualSum, nil
}

func verifyFileSHA256(filePath, expected string) (string, bool) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if strings.TrimSpace(expected) != "" && !strings.EqualFold(actual, strings.TrimSpace(expected)) {
		return "", false
	}
	return actual, true
}

func sanitizeCacheSegment(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, "\\", "_")
	s = strings.ReplaceAll(s, "..", "_")
	if s == "" {
		return "latest"
	}
	return s
}

func (s *Server) authenticateReleaseAssetRequest(r *http.Request) bool {
	if _, ok := s.authenticateRequest(r); ok {
		return true
	}
	authHdr := r.Header.Get("Authorization")
	if !strings.HasPrefix(authHdr, "Bearer ") {
		return false
	}
	rawToken := strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
	if rawToken == "" {
		return false
	}
	tokenHash := HashToken(rawToken)
	for _, hdr := range []string{"X-PierWard-Agent-ID", "X-PierWard-Proxy-ID"} {
		if id := strings.TrimSpace(r.Header.Get(hdr)); id != "" {
			if ag, err := s.store.GetAgent(r.Context(), id); err == nil && ag.TokenHash == tokenHash {
				return true
			}
		}
	}
	return false
}

func (s *Server) handleDownloadReleaseAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET or HEAD required", nil)
		return
	}
	if !s.authenticateReleaseAssetRequest(r) {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Valid admin session or agent/proxy bearer token required", nil)
		return
	}

	assetName := strings.TrimSpace(r.PathValue("name"))
	if assetName == "" {
		assetName = strings.TrimPrefix(r.URL.Path, "/api/v1/system/release-assets/")
	}
	assetName = path.Base(strings.TrimSpace(assetName))
	if assetName == "" || assetName == "." || assetName == ".." || strings.Contains(assetName, "/") || strings.Contains(assetName, "\\") {
		writeError(w, http.StatusBadRequest, "INVALID_ASSET", "Invalid release asset name", nil)
		return
	}

	cfg, err := s.store.GetSystemUpdateConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	rel := parseCachedRelease(cfg)
	if rel == nil {
		writeError(w, http.StatusNotFound, "RELEASE_NOT_LOADED", "No GitHub release metadata cached", nil)
		return
	}
	localPath, shaHex, err := s.ensureReleaseAssetCached(r.Context(), *rel, assetName)
	if err != nil {
		writeError(w, http.StatusNotFound, "ASSET_NOT_AVAILABLE", err.Error(), nil)
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Checksum-SHA256", shaHex)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, assetName))
	http.ServeFile(w, r, localPath)
}

func (s *Server) ResumePendingSystemUpdateJob(ctx context.Context) {
	job, err := s.store.GetActiveSystemUpdateJob(ctx)
	if err != nil {
		return
	}
	s.logger.Info("resuming active system update job after startup", "job_id", job.ID, "phase", job.CurrentPhase, "target_version", job.TargetVersion)

	if job.CurrentPhase == "hub" {
		for i := range job.Steps {
			if job.Steps[i].Role != "hub" {
				continue
			}
			if !updater.IsNewerVersion(HubVersion, job.TargetVersion) {
				job.Steps[i].Status = "updated"
				job.Steps[i].Message = "Hub läuft nun auf v" + HubVersion
			} else {
				job.Steps[i].Status = "failed"
				job.Steps[i].Message = fmt.Sprintf("Hub-Neustart abgeschlossen, aber laufende Version ist weiterhin v%s (Ziel: v%s)", HubVersion, job.TargetVersion)
			}
			job.Steps[i].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		}
		job.CurrentPhase = "proxies"
		_, _ = s.store.UpdateSystemUpdateJob(ctx, job)
		s.agents.Broadcast("system.updates.job", job)

		var pendingDownstream []string
		for _, st := range job.Steps {
			if st.Role != "hub" && st.Status == "pending" {
				pendingDownstream = append(pendingDownstream, st.ID)
			}
		}
		if len(pendingDownstream) > 0 {
			s.waitForComponentsOnline(ctx, pendingDownstream, s.hubReconnectGrace)
		}
	}

	s.executeSystemUpdateJob(ctx, job)
}

func (s *Server) executeSystemUpdateJob(ctx context.Context, job SystemUpdateJobRecord) {
	cfg, err := s.store.GetSystemUpdateConfig(ctx)
	if err != nil {
		s.failSystemUpdateJob(ctx, &job, err.Error())
		return
	}
	rel := parseCachedRelease(cfg)
	if rel == nil {
		var rErr error
		_, rel, rErr = s.refreshGitHubRelease(ctx)
		if rErr != nil || rel == nil {
			msg := "GitHub Release-Metadaten nicht verfügbar"
			if rErr != nil {
				msg = rErr.Error()
			}
			s.failSystemUpdateJob(ctx, &job, msg)
			return
		}
	}

	// Phase 1: Hub
	if job.CurrentPhase == "hub" {
		restartingHub := false
		for i := range job.Steps {
			if job.Steps[i].Role != "hub" || job.Steps[i].Status != "pending" {
				continue
			}
			job.Steps[i].Status = "updating"
			job.Steps[i].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			_, _ = s.store.UpdateSystemUpdateJob(ctx, job)
			s.agents.Broadcast("system.updates.job", job)

			if s.hubDeployMode == "container" {
				if s.hubContainerID != "" && hasContainerSocketAccess() {
					if err := s.triggerContainerHubSelfUpdate(ctx, *rel); err != nil {
						job.Steps[i].Status = "failed"
						job.Steps[i].Message = err.Error()
					} else {
						job.Steps[i].Status = "reconnecting"
						job.Steps[i].Message = "Variante-A One-Shot-Helper gestartet; Hub-Container wird ersetzt..."
						restartingHub = true
					}
				} else {
					job.Steps[i].Status = "manual_required"
					job.Steps[i].Message = fmt.Sprintf("Container-Hub ohne gemounteten Docker-Socket: bitte auf dem Host 'docker compose pull && docker compose up -d' mit %s ausführen.", rel.HubImage)
				}
			} else {
				assetName := updater.ExpectedBinaryAssetName("hub", stdruntime.GOOS, stdruntime.GOARCH)
				cachedPath, shaHex, cErr := s.ensureReleaseAssetCached(ctx, *rel, assetName)
				if cErr != nil {
					job.Steps[i].Status = "failed"
					job.Steps[i].Message = cErr.Error()
				} else {
					var applyErr error
					if s.cfg.HubSelfUpdateFn != nil {
						applyErr = s.cfg.HubSelfUpdateFn(ctx, rel.Version, cachedPath, shaHex)
					} else {
						exePath, eErr := os.Executable()
						if eErr != nil {
							applyErr = eErr
						} else {
							applyErr = updater.ApplyBinarySelfUpdateFromFile(exePath, cachedPath, shaHex)
						}
					}
					if applyErr != nil {
						job.Steps[i].Status = "failed"
						job.Steps[i].Message = applyErr.Error()
					} else {
						job.Steps[i].Status = "reconnecting"
						job.Steps[i].Message = "Neues Hub-Binary installiert; Hub startet neu..."
						restartingHub = true
					}
				}
			}
			job.Steps[i].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			_, _ = s.store.UpdateSystemUpdateJob(ctx, job)
			s.agents.Broadcast("system.updates.job", job)
		}

		if restartingHub {
			if s.cfg.HubRestartFn != nil {
				s.cfg.HubRestartFn()
			}
			return
		}
		job.CurrentPhase = "proxies"
		_, _ = s.store.UpdateSystemUpdateJob(ctx, job)
		s.agents.Broadcast("system.updates.job", job)
	}

	// Phase 2: Proxies
	if job.CurrentPhase == "proxies" {
		updatedProxyIDs := make(map[string]bool)
		for i := range job.Steps {
			if ctx.Err() != nil {
				return
			}
			if job.Steps[i].Role != "proxy" || job.Steps[i].Status != "pending" {
				continue
			}
			s.runDownstreamComponentStep(ctx, &job, i, *rel)
			if job.Steps[i].Status == "updated" {
				updatedProxyIDs[job.Steps[i].ID] = true
			}
		}

		if len(updatedProxyIDs) > 0 {
			var downstreamIDs []string
			for _, st := range job.Steps {
				if st.Role == "agent" && st.Status == "pending" && updatedProxyIDs[st.ProxyAgentID] {
					downstreamIDs = append(downstreamIDs, st.ID)
				}
			}
			if len(downstreamIDs) > 0 {
				s.waitForComponentsOnline(ctx, downstreamIDs, s.hubReconnectGrace)
			}
		}

		job.CurrentPhase = "agents"
		_, _ = s.store.UpdateSystemUpdateJob(ctx, job)
		s.agents.Broadcast("system.updates.job", job)
	}

	// Phase 3: Agents
	if job.CurrentPhase == "agents" {
		for i := range job.Steps {
			if ctx.Err() != nil {
				return
			}
			if job.Steps[i].Role != "agent" || job.Steps[i].Status != "pending" {
				continue
			}
			s.runDownstreamComponentStep(ctx, &job, i, *rel)
		}
	}

	s.finalizeSystemUpdateJob(ctx, &job)
}

func (s *Server) triggerContainerHubSelfUpdate(ctx context.Context, rel updater.GitHubRelease) error {
	ops, err := updater.DetectCLIContainerOps()
	if err != nil {
		return err
	}
	pullCmd := exec.CommandContext(ctx, ops.Binary, "pull", rel.HubImage)
	if out, err := pullCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("pull hub image %s: %w (%s)", rel.HubImage, err, strings.TrimSpace(string(out)))
	}
	helperArgs := []string{
		"run", "--rm", "-d",
		"--name", "pierward-hub-updater-" + s.hubContainerID[:min(8, len(s.hubContainerID))],
		"--volumes-from", s.hubContainerID,
		rel.HubImage, "self-update-container",
		"--target-container", s.hubContainerID,
		"--new-image", rel.HubImage,
		"--target-version", rel.Version,
		"--data-dir", s.cfg.DataDir,
		"--timeout", "60",
	}
	out, err := exec.CommandContext(ctx, ops.Binary, helperArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launch hub updater helper: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (s *Server) runDownstreamComponentStep(ctx context.Context, job *SystemUpdateJobRecord, idx int, rel updater.GitHubRelease) {
	step := &job.Steps[idx]
	step.Status = "updating"
	step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
	s.agents.Broadcast("system.updates.job", *job)

	ag, err := s.store.GetAgent(ctx, step.ID)
	if err != nil {
		step.Status = "failed"
		step.Message = err.Error()
		step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
		s.agents.Broadcast("system.updates.job", *job)
		return
	}
	if _, online := s.agents.GetConnected(step.ID); !online {
		step.Status = "failed"
		step.Message = "Komponente ist derzeit offline"
		step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
		s.agents.Broadcast("system.updates.job", *job)
		return
	}

	var payload protocol.AgentSelfUpdatePayload
	payload.TargetVersion = rel.Version
	payload.RollbackTimeoutSec = 90

	deployMode := step.DeployMode
	if deployMode == "" {
		deployMode = stringCap(ag.Capabilities, "deploy_mode")
	}

	if step.Role == "agent" && deployMode == "container" {
		payload.ImageRef = rel.AgentImage
		if ag.ProxyAgentID != "" {
			pushCtx, cancelPush := context.WithTimeout(ctx, 15*time.Minute)
			_, _, pErr := s.pushRegistryImageToAgent(pushCtx, step.ID, rel.AgentImage)
			cancelPush()
			if pErr != nil {
				step.Status = "failed"
				step.Message = fmt.Sprintf("Hub-Push des Agent-Images über Proxy fehlgeschlagen: %v", pErr)
				step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
				s.agents.Broadcast("system.updates.job", *job)
				return
			}
			payload.SkipPull = true
		}
	} else {
		if ag.OS == "" || ag.Arch == "" {
			step.Status = "failed"
			step.Message = "Ziel-Plattform (OS/Arch) der Komponente unbekannt"
			step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
			s.agents.Broadcast("system.updates.job", *job)
			return
		}
		assetComp := "agent"
		if step.Role == "proxy" {
			assetComp = "proxy"
		}
		assetName := updater.ExpectedBinaryAssetName(assetComp, ag.OS, ag.Arch)
		cacheCtx, cancelCache := context.WithTimeout(ctx, 5*time.Minute)
		_, shaHex, cErr := s.ensureReleaseAssetCached(cacheCtx, rel, assetName)
		cancelCache()
		if cErr != nil {
			step.Status = "failed"
			step.Message = cErr.Error()
			step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
			s.agents.Broadcast("system.updates.job", *job)
			return
		}
		payload.BinaryURL = "/api/v1/system/release-assets/" + assetName
		payload.ExpectedSHA256 = shaHex
	}

	callCtx, cancelCall := context.WithTimeout(ctx, 2*time.Minute)
	var out protocol.AgentSelfUpdateResult
	rpcErr := s.agents.CallAgent(callCtx, step.ID, protocol.TypeAgentSelfUpdate, payload, &out)
	cancelCall()

	if rpcErr != nil {
		step.Status = "failed"
		step.Message = rpcErr.Error()
		step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
		s.agents.Broadcast("system.updates.job", *job)
		return
	}

	if out.Status == "failed" {
		step.Status = "failed"
		step.Message = out.Message
		step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
		s.agents.Broadcast("system.updates.job", *job)
		return
	}

	if out.Status == "updated" {
		step.Status = "updated"
		step.Message = out.Message
		step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
		s.agents.Broadcast("system.updates.job", *job)
		return
	}

	step.Status = "reconnecting"
	if out.Message != "" {
		step.Message = out.Message
	} else {
		step.Message = "Warte auf Neustart und Wiederverbindung mit v" + rel.Version + "..."
	}
	step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
	s.agents.Broadcast("system.updates.job", *job)

	waitDur := s.agentUpdateWait
	if step.Role == "proxy" {
		waitDur = s.proxyUpdateWait
	}
	if ok, latestVer := s.waitForComponentVersion(ctx, step.ID, rel.Version, waitDur); ok {
		step.Status = "updated"
		step.Message = fmt.Sprintf("Erfolgreich auf v%s aktualisiert", latestVer)
	} else {
		step.Status = "failed"
		step.Message = fmt.Sprintf("Timeout (%s): Komponente hat sich nicht mit v%s zurückgemeldet (aktuell: %s)", waitDur, rel.Version, latestVer)
	}
	step.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
	s.agents.Broadcast("system.updates.job", *job)
}

func (s *Server) waitForComponentVersion(ctx context.Context, id, targetVersion string, timeout time.Duration) (bool, string) {
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	poll := s.updatePollInterval
	if poll <= 0 {
		poll = 2 * time.Second
	}
	deadline := time.Now().Add(timeout)
	lastVer := ""
	for {
		if ag, err := s.store.GetAgent(ctx, id); err == nil {
			lastVer = stringCap(ag.Capabilities, "agent_version")
			if _, online := s.agents.GetConnected(id); online && ag.Status == "online" && lastVer != "" && !updater.IsNewerVersion(lastVer, targetVersion) {
				return true, lastVer
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false, lastVer
		}
		select {
		case <-ctx.Done():
			return false, lastVer
		case <-time.After(poll):
		}
	}
}

func (s *Server) waitForComponentsOnline(ctx context.Context, ids []string, timeout time.Duration) {
	if len(ids) == 0 || timeout <= 0 {
		return
	}
	poll := s.updatePollInterval
	if poll <= 0 {
		poll = 2 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		allOnline := true
		for _, id := range ids {
			if _, ok := s.agents.GetConnected(id); !ok {
				allOnline = false
				break
			}
		}
		if allOnline || time.Now().After(deadline) || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}

func (s *Server) failSystemUpdateJob(ctx context.Context, job *SystemUpdateJobRecord, msg string) {
	now := time.Now().UTC().Format(time.RFC3339)
	job.Status = "failed"
	job.CurrentPhase = "done"
	job.ErrorMessage = msg
	job.FinishedAt = now
	for i := range job.Steps {
		if job.Steps[i].Status == "pending" || job.Steps[i].Status == "updating" || job.Steps[i].Status == "reconnecting" {
			job.Steps[i].Status = "failed"
			if job.Steps[i].Message == "" {
				job.Steps[i].Message = msg
			}
			job.Steps[i].UpdatedAt = now
		}
	}
	_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
	s.agents.Broadcast("system.updates.job", *job)
}

func (s *Server) finalizeSystemUpdateJob(ctx context.Context, job *SystemUpdateJobRecord) {
	updatedOrSkipped := 0
	failed := 0
	manual := 0
	for _, st := range job.Steps {
		switch st.Status {
		case "updated", "skipped":
			updatedOrSkipped++
		case "manual_required":
			manual++
		default:
			failed++
		}
	}

	switch {
	case failed == 0 && manual == 0:
		job.Status = "completed"
	case updatedOrSkipped > 0 || manual > 0:
		job.Status = "partial"
	default:
		job.Status = "failed"
	}
	job.CurrentPhase = "done"
	job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	_, _ = s.store.UpdateSystemUpdateJob(ctx, *job)
	s.agents.Broadcast("system.updates.job", *job)
}
