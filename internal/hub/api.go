package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"pierward/internal/gitstore"
	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/runtime"
	"pierward/internal/telemetry"
	"pierward/internal/updater"
	"pierward/internal/version"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

var HubVersion = version.Version

const defaultAgentImage = "ghcr.io/wareskop/pierward-agent:latest"

type ServerConfig struct {
	PublicHubURL        string
	AgentImage          string
	DataDir             string
	KeyStore            *gitstore.KeyStore
	GitEngine           *gitstore.Engine
	LogStore            *telemetry.LogStore
	RegistryClient      *updater.RegistryClient
	ReleaseClient       *updater.GitHubReleaseClient
	DefaultReleaseRepo  string
	HubDeployMode       string
	HubContainerID      string
	HubRestartFn        func()
	HubSelfUpdateFn     func(ctx context.Context, targetVersion, cachedBinaryPath, expectedSHA256 string) error
	MaxImageUploadBytes int64
	RegistryProxyMode   string
	PrometheusEnabled   bool
	PrometheusToken     string
	OTLPLogsURL         string
	OTLPMetricsURL      string
	Logger              *slog.Logger
}

type Server struct {
	cfg                ServerConfig
	store              *Store
	agents             *AgentManager
	keys               *gitstore.KeyStore
	git                *gitstore.Engine
	logStore           *telemetry.LogStore
	otlp               *telemetry.OTLPForwarder
	logger             *slog.Logger
	uiFS               fs.FS
	upgrader           websocket.Upgrader
	sysUpdateMu        sync.Mutex
	hubDeployMode      string
	hubContainerID     string
	proxyUpdateWait    time.Duration
	agentUpdateWait    time.Duration
	updatePollInterval time.Duration
	hubReconnectGrace  time.Duration
}

func NewServer(cfg ServerConfig, store *Store, agents *AgentManager, uiFS fs.FS) http.Handler {
	_, handler := NewServerComponents(cfg, store, agents, uiFS)
	return handler
}

func (s *Server) StartBackupScheduler(ctx context.Context) {
	sched := NewBackupScheduler(s.store, s.logger, func(runCtx context.Context, policy BackupPolicyRecord, trigger string) {
		if _, err := s.executeBackupPolicy(runCtx, policy, trigger); err != nil {
			s.logger.Error("scheduled backup failed", "policy_id", policy.ID, "stack_id", policy.StackID, "error", err)
		}
	})
	sched.Start(ctx)
}

func (s *Server) StartUpdateScheduler(ctx context.Context) {
	sched := NewUpdateScheduler(s.store, s.logger, func(runCtx context.Context, policy UpdatePolicyRecord) {
		st, err := s.store.GetStack(runCtx, policy.StackID)
		if err != nil {
			return
		}
		_ = s.decryptStackEnv(&st)
		if _, err := s.checkUpdatesForStack(runCtx, st, policy); err != nil {
			s.logger.Warn("scheduled update check failed", "stack", st.Name, "error", err)
		}
	})
	sched.Start(ctx)
}

func NewServerComponents(cfg ServerConfig, store *Store, agents *AgentManager, uiFS fs.FS) (*Server, http.Handler) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	keys := cfg.KeyStore
	if keys == nil {
		keyPath := ""
		if strings.TrimSpace(cfg.DataDir) != "" {
			keyPath = filepath.Join(cfg.DataDir, "age.key")
		}
		var kErr error
		keys, kErr = gitstore.NewKeyStore(keyPath)
		if kErr != nil {
			logger.Warn("failed to load age key file, starting without persisted private key", "error", kErr)
			keys, _ = gitstore.NewKeyStore("")
		}
	}
	gitEng := cfg.GitEngine
	if gitEng == nil && strings.TrimSpace(cfg.DataDir) != "" {
		gitEng = gitstore.NewEngine(gitstore.Config{
			RepoDir: filepath.Join(cfg.DataDir, "git-repo"),
		})
	}
	logSt := cfg.LogStore
	if logSt == nil && strings.TrimSpace(cfg.DataDir) != "" {
		var lErr error
		logSt, lErr = telemetry.NewLogStore(filepath.Join(cfg.DataDir, "logs"), logger)
		if lErr != nil {
			logger.Warn("failed to initialize compressed log store", "error", lErr)
		}
	}
	otlpFwd := telemetry.NewOTLPForwarder(cfg.OTLPLogsURL, cfg.OTLPMetricsURL, logger)

	hubMode := strings.TrimSpace(cfg.HubDeployMode)
	hubCID := strings.TrimSpace(cfg.HubContainerID)
	if hubMode == "" {
		hubMode, hubCID = updater.DetectDeployMode()
	}

	s := &Server{
		cfg:                cfg,
		store:              store,
		agents:             agents,
		keys:               keys,
		git:                gitEng,
		logStore:           logSt,
		otlp:               otlpFwd,
		logger:             logger,
		uiFS:               uiFS,
		hubDeployMode:      hubMode,
		hubContainerID:     hubCID,
		proxyUpdateWait:    90 * time.Second,
		agentUpdateWait:    120 * time.Second,
		updatePollInterval: 2 * time.Second,
		hubReconnectGrace:  25 * time.Second,
		upgrader: websocket.Upgrader{
			CheckOrigin: func(_ *http.Request) bool { return true },
		},
	}
	if store != nil {
		_ = store.ResetAllAgentsOffline(context.Background())
	}
	if agents != nil {
		agents.SetTelemetryHandlers(s.handleIncomingLogsBatch, s.handleIncomingMetricsBatch)
		agents.SetStackImportHandler(s.handleImportMigratedStacks)
		agents.SetAgentMigratedAwayHandler(s.handleAgentMigratedAway)
		agents.SetHTTPTunnelHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/v1/system/release-assets/") {
				s.handleDownloadReleaseAsset(w, r)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/v1/system/agent-image-tar") {
				s.handleDownloadAgentImageTar(w, r)
				return
			}
			s.handleRegistryV2(w, r)
		}))
	}
	s.restoreGitEngineFromStore()

	mux := http.NewServeMux()
	// Public / Health / Auth
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/install/proxy.sh", s.handleInstallProxyScript)
	mux.HandleFunc("GET /api/v1/install/proxy-binary", s.handleDownloadProxyBinary)
	mux.HandleFunc("POST /api/v1/auth/setup", s.handleAuthSetup)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("GET /api/v1/auth/me", s.requireAuth(s.handleAuthMe))

	// Agent & Proxy WS (authenticated via Agent/Enrollment Token)
	mux.HandleFunc("GET /api/v1/agent/ws", s.handleAgentWS)
	mux.HandleFunc("GET /api/v1/proxy/ws", s.handleProxyWS)

	// Agents
	mux.HandleFunc("GET /api/v1/agents", s.requireAuth(s.handleListAgents))
	mux.HandleFunc("POST /api/v1/agents/enroll-token", s.requireAuth(s.handleCreateEnrollToken))
	mux.HandleFunc("POST /api/v1/agents/remote-install", s.requireAuth(s.handleRemoteInstallAgent))
	mux.HandleFunc("GET /api/v1/system/agent-image-tar", s.handleDownloadAgentImageTar)
	mux.HandleFunc("GET /api/v1/agents/{id}", s.requireAuth(s.handleGetAgent))
	mux.HandleFunc("PATCH /api/v1/agents/{id}", s.requireAuth(s.handlePatchAgent))
	mux.HandleFunc("POST /api/v1/agents/{id}/upstream", s.requireAuth(s.handleReconfigureAgentUpstream))
	mux.HandleFunc("DELETE /api/v1/agents/{id}/upstream-error", s.requireAuth(s.handleDismissAgentUpstreamError))
	mux.HandleFunc("POST /api/v1/agents/{id}/self-update", s.requireAuth(s.handleAgentSelfUpdate))
	mux.HandleFunc("DELETE /api/v1/agents/{id}", s.requireAuth(s.handleDeleteAgent))
	mux.HandleFunc("GET /api/v1/agents/{id}/interfaces", s.requireAuth(s.handleAgentInterfaces))
	mux.HandleFunc("GET /api/v1/agents/{id}/containers", s.requireAuth(s.handleListContainers))
	mux.HandleFunc("GET /api/v1/containers/unmanaged", s.requireAuth(s.handleListUnmanagedContainers))
	mux.HandleFunc("POST /api/v1/agents/{id}/containers/{cid}/action", s.requireAuth(s.handleContainerAction))
	mux.HandleFunc("GET /api/v1/agents/{id}/containers/{cid}/inspect", s.requireAuth(s.handleContainerInspect))
	mux.HandleFunc("POST /api/v1/agents/{id}/containers/adopt/preview", s.requireAuth(s.handleAdoptPreview))
	mux.HandleFunc("POST /api/v1/agents/{id}/containers/adopt/apply", s.requireAuth(s.handleAdoptApply))
	mux.HandleFunc("GET /api/v1/agents/{id}/images", s.requireAuth(s.handleListAgentImages))
	mux.HandleFunc("POST /api/v1/agents/{id}/images/check-updates", s.requireAuth(s.handleCheckAgentImageUpdates))
	mux.HandleFunc("POST /api/v1/agents/{id}/images/push", s.requireAuth(s.handlePushAgentImage))
	mux.HandleFunc("POST /api/v1/agents/{id}/images/load", s.requireAuth(s.handleLoadAgentImage))
	mux.HandleFunc("DELETE /api/v1/agents/{id}/images/{imageId}", s.requireAuth(s.handleRemoveAgentImage))
	mux.HandleFunc("GET /api/v1/agents/{id}/volumes", s.requireAuth(s.handleListAgentVolumes))
	mux.HandleFunc("POST /api/v1/agents/{id}/volumes", s.requireAuth(s.handleCreateAgentVolume))
	mux.HandleFunc("DELETE /api/v1/agents/{id}/volumes/{name}", s.requireAuth(s.handleDeleteAgentVolume))
	mux.HandleFunc("POST /api/v1/agents/{id}/volumes/prune", s.requireAuth(s.handlePruneAgentVolumes))
	mux.HandleFunc("GET /api/v1/agents/{id}/volumes/{name}/files", s.requireAuth(s.handleListVolumeFiles))
	mux.HandleFunc("GET /api/v1/agents/{id}/volumes/{name}/file", s.requireAuth(s.handleReadVolumeFile))
	mux.HandleFunc("PUT /api/v1/agents/{id}/volumes/{name}/file", s.requireAuth(s.handleWriteVolumeFile))
	mux.HandleFunc("POST /api/v1/agents/{id}/volumes/{name}/mkdir", s.requireAuth(s.handleMkdirVolumeFile))
	mux.HandleFunc("DELETE /api/v1/agents/{id}/volumes/{name}/files", s.requireAuth(s.handleDeleteVolumeFile))
	mux.HandleFunc("GET /api/v1/agents/{id}/volumes/{name}/download", s.requireAuth(s.handleDownloadVolumePath))
	mux.HandleFunc("POST /api/v1/agents/{id}/volumes/{name}/upload", s.requireAuth(s.handleUploadVolumeFiles))

	// Stacks
	mux.HandleFunc("GET /api/v1/stacks", s.requireAuth(s.handleListStacks))
	mux.HandleFunc("POST /api/v1/stacks", s.requireAuth(s.handleCreateStack))
	mux.HandleFunc("GET /api/v1/stacks/{id}", s.requireAuth(s.handleGetStack))
	mux.HandleFunc("PUT /api/v1/stacks/{id}", s.requireAuth(s.handleUpdateStack))
	mux.HandleFunc("DELETE /api/v1/stacks/{id}", s.requireAuth(s.handleDeleteStack))
	mux.HandleFunc("POST /api/v1/stacks/{id}/deploy", s.requireAuth(s.handleDeployStack))
	mux.HandleFunc("POST /api/v1/stacks/{id}/stop", s.requireAuth(s.handleStopStack))
	mux.HandleFunc("POST /api/v1/stacks/{id}/restart", s.requireAuth(s.handleRestartStack))
	mux.HandleFunc("POST /api/v1/stacks/{id}/migrate", s.requireAuth(s.handleMigrateStack))
	mux.HandleFunc("POST /api/v1/stacks/{id}/failover", s.requireAuth(s.handleFailoverStack))
	mux.HandleFunc("GET /api/v1/stacks/{id}/effective-compose", s.requireAuth(s.handleEffectiveCompose))
	mux.HandleFunc("PUT /api/v1/stacks/{id}/weblinks", s.requireAuth(s.handlePutStackWeblinks))
	mux.HandleFunc("/api/v1/stacks/{id}/links/{linkId}/proxy", s.requireAuth(s.handleProxyStackWeblinkRedirect))
	mux.HandleFunc("/api/v1/stacks/{id}/links/{linkId}/proxy/{rest...}", s.requireAuth(s.handleProxyStackWeblink))

	// Networks & IPAM
	mux.HandleFunc("GET /api/v1/networks", s.requireAuth(s.handleListNetworks))
	mux.HandleFunc("POST /api/v1/networks", s.requireAuth(s.handleCreateNetwork))
	mux.HandleFunc("PUT /api/v1/networks/{id}", s.requireAuth(s.handleUpdateNetwork))
	mux.HandleFunc("DELETE /api/v1/networks/{id}", s.requireAuth(s.handleDeleteNetwork))
	mux.HandleFunc("GET /api/v1/networks/{id}/allocations", s.requireAuth(s.handleListAllocations))
	mux.HandleFunc("POST /api/v1/networks/{id}/allocations", s.requireAuth(s.handleCreateAllocation))
	mux.HandleFunc("DELETE /api/v1/networks/{id}/allocations/{allocId}", s.requireAuth(s.handleDeleteAllocation))

	// Git & Secrets (age)
	mux.HandleFunc("GET /api/v1/git/config", s.requireAuth(s.handleGetGitConfig))
	mux.HandleFunc("PUT /api/v1/git/config", s.requireAuth(s.handleSaveGitConfig))
	mux.HandleFunc("POST /api/v1/git/sync", s.requireAuth(s.handleGitSync))
	mux.HandleFunc("GET /api/v1/git/history", s.requireAuth(s.handleGitHistory))
	mux.HandleFunc("GET /api/v1/git/diff", s.requireAuth(s.handleGitDiff))
	mux.HandleFunc("POST /api/v1/git/rollback", s.requireAuth(s.handleGitRollback))
	mux.HandleFunc("GET /api/v1/secrets/key-status", s.requireAuth(s.handleSecretsKeyStatus))
	mux.HandleFunc("POST /api/v1/secrets/generate-key", s.requireAuth(s.handleGenerateAgeKey))
	mux.HandleFunc("POST /api/v1/secrets/import-key", s.requireAuth(s.handleImportAgeKey))
	mux.HandleFunc("POST /api/v1/secrets/recover", s.requireAuth(s.handleRecoverFromGit))

	// Backups, Restore & Alerts
	mux.HandleFunc("GET /api/v1/backup/targets", s.requireAuth(s.handleListBackupTargets))
	mux.HandleFunc("POST /api/v1/backup/targets", s.requireAuth(s.handleCreateBackupTarget))
	mux.HandleFunc("PUT /api/v1/backup/targets/{id}", s.requireAuth(s.handleUpdateBackupTarget))
	mux.HandleFunc("DELETE /api/v1/backup/targets/{id}", s.requireAuth(s.handleDeleteBackupTarget))
	mux.HandleFunc("POST /api/v1/backup/targets/{id}/test", s.requireAuth(s.handleTestBackupTarget))
	mux.HandleFunc("GET /api/v1/backup/policies", s.requireAuth(s.handleListBackupPolicies))
	mux.HandleFunc("POST /api/v1/backup/policies", s.requireAuth(s.handleCreateBackupPolicy))
	mux.HandleFunc("PUT /api/v1/backup/policies/{id}", s.requireAuth(s.handleUpdateBackupPolicy))
	mux.HandleFunc("DELETE /api/v1/backup/policies/{id}", s.requireAuth(s.handleDeleteBackupPolicy))
	mux.HandleFunc("GET /api/v1/backup/scripts", s.requireAuth(s.handleListScriptTemplates))
	mux.HandleFunc("POST /api/v1/backup/scripts", s.requireAuth(s.handleCreateScriptTemplate))
	mux.HandleFunc("POST /api/v1/backup/scripts/seed", s.requireAuth(s.handleSeedScriptTemplates))
	mux.HandleFunc("GET /api/v1/backup/scripts/{id}", s.requireAuth(s.handleGetScriptTemplate))
	mux.HandleFunc("PUT /api/v1/backup/scripts/{id}", s.requireAuth(s.handleUpdateScriptTemplate))
	mux.HandleFunc("DELETE /api/v1/backup/scripts/{id}", s.requireAuth(s.handleDeleteScriptTemplate))
	mux.HandleFunc("GET /api/v1/backup/runs", s.requireAuth(s.handleListBackupRuns))
	mux.HandleFunc("POST /api/v1/backup/run-now", s.requireAuth(s.handleBackupRunNow))
	mux.HandleFunc("GET /api/v1/backup/snapshots", s.requireAuth(s.handleListBackupSnapshots))
	mux.HandleFunc("POST /api/v1/backup/restore", s.requireAuth(s.handleBackupRestore))
	mux.HandleFunc("POST /api/v1/backup/maintenance", s.requireAuth(s.handleBackupMaintenance))
	mux.HandleFunc("GET /api/v1/notifications/channels", s.requireAuth(s.handleListNotificationChannels))
	mux.HandleFunc("POST /api/v1/notifications/channels", s.requireAuth(s.handleCreateNotificationChannel))
	mux.HandleFunc("DELETE /api/v1/notifications/channels/{id}", s.requireAuth(s.handleDeleteNotificationChannel))
	mux.HandleFunc("POST /api/v1/notifications/test", s.requireAuth(s.handleTestNotificationChannel))

	// Image Updates & OCI Registries
	mux.HandleFunc("GET /api/v1/updates/policies", s.requireAuth(s.handleListUpdatePolicies))
	mux.HandleFunc("PUT /api/v1/updates/policies/{stackId}", s.requireAuth(s.handlePutUpdatePolicy))
	mux.HandleFunc("DELETE /api/v1/updates/policies/{stackId}", s.requireAuth(s.handleDeleteUpdatePolicy))
	mux.HandleFunc("POST /api/v1/updates/check", s.requireAuth(s.handleCheckUpdates))
	mux.HandleFunc("POST /api/v1/updates/apply", s.requireAuth(s.handleApplyUpdates))
	mux.HandleFunc("GET /api/v1/updates/history", s.requireAuth(s.handleListUpdateHistory))
	mux.HandleFunc("GET /api/v1/registries", s.requireAuth(s.handleListRegistries))
	mux.HandleFunc("POST /api/v1/registries", s.requireAuth(s.handleCreateRegistry))
	mux.HandleFunc("PUT /api/v1/registries/{id}", s.requireAuth(s.handleUpdateRegistry))
	mux.HandleFunc("DELETE /api/v1/registries/{id}", s.requireAuth(s.handleDeleteRegistry))
	mux.HandleFunc("POST /api/v1/registries/{id}/test", s.requireAuth(s.handleTestRegistry))

	// System Self-Updates (GitHub Releases & Hub -> Proxy -> Agents Chain)
	mux.HandleFunc("GET /api/v1/system/updates/status", s.requireAuth(s.handleGetSystemUpdatesStatus))
	mux.HandleFunc("PUT /api/v1/system/updates/config", s.requireAuth(s.handleSaveSystemUpdateConfig))
	mux.HandleFunc("POST /api/v1/system/updates/check", s.requireAuth(s.handleCheckSystemUpdates))
	mux.HandleFunc("POST /api/v1/system/updates/apply", s.requireAuth(s.handleApplySystemUpdates))
	mux.HandleFunc("GET /api/v1/system/updates/jobs", s.requireAuth(s.handleListSystemUpdateJobs))
	mux.HandleFunc("GET /api/v1/system/release-assets/{name}", s.handleDownloadReleaseAsset)

	// Logs & Metrics (Observability)
	mux.HandleFunc("GET /api/v1/logs/query", s.requireAuth(s.handleLogsQuery))
	mux.HandleFunc("GET /api/v1/logs/download", s.requireAuth(s.handleLogsDownload))
	mux.HandleFunc("GET /api/v1/logs/retention", s.requireAuth(s.handleGetLogRetention))
	mux.HandleFunc("PUT /api/v1/logs/retention", s.requireAuth(s.handlePutLogRetention))
	mux.HandleFunc("POST /api/v1/logs/retention/run", s.requireAuth(s.handleRunLogRetention))
	mux.HandleFunc("GET /api/v1/metrics/host/{agentId}", s.requireAuth(s.handleGetHostMetrics))
	mux.HandleFunc("GET /api/v1/metrics/container/{agentId}/{cid}", s.requireAuth(s.handleGetContainerMetrics))
	mux.HandleFunc("GET /metrics", s.handlePrometheusMetrics)

	// Tools
	mux.HandleFunc("POST /api/v1/tools/convert-docker-run", s.requireAuth(s.handleConvertDockerRun))

	// UI WebSockets
	mux.HandleFunc("GET /api/v1/ws/events", s.requireAuth(s.handleUIEventsWS))
	mux.HandleFunc("GET /api/v1/ws/logs/{agentId}/{containerId}", s.requireAuth(s.handleUILogsWS))
	mux.HandleFunc("GET /api/v1/ws/stacks/{id}/action", s.requireAuth(s.handleUIStackActionWS))
	mux.HandleFunc("GET /api/v1/ws/exec/{agentId}/{containerId}", s.requireAuth(s.handleUIExecWS))
	mux.HandleFunc("GET /api/v1/ws/backup/restore", s.requireAuth(s.handleBackupRestoreWS))

	// OCI v2 Pull-Through Registry Proxy (read-only)
	mux.HandleFunc("/v2/", s.handleRegistryV2)

	// Embedded Web UI (SPA fallback)
	mux.HandleFunc("/", s.handleSPA)

	return s, logging.RequestLoggerMiddleware(s.logger, logging.RecoverMiddleware(s.logger, mux))
}

type apiErrorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details any    `json:"details,omitempty"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string, details any) {
	var body apiErrorBody
	body.Error.Code = code
	body.Error.Message = message
	body.Error.Details = details
	writeJSON(w, status, body)
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

type ctxKeyUser struct{}

func (s *Server) authenticateRequest(r *http.Request) (User, bool) {
	var rawTok string
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		rawTok = c.Value
	} else if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		rawTok = strings.TrimPrefix(auth, "Bearer ")
	}
	if rawTok == "" {
		return User{}, false
	}
	u, err := s.store.GetSessionUser(r.Context(), HashToken(rawTok))
	if err != nil {
		return User{}, false
	}
	return u, true
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := s.authenticateRequest(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required", nil)
			return
		}
		ctx := context.WithValue(r.Context(), ctxKeyUser{}, u)
		next(w, r.WithContext(ctx))
	}
}

func userFromContext(r *http.Request) User {
	u, _ := r.Context().Value(ctxKeyUser{}).(User)
	return u
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	cnt, err := s.store.UserCount(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        HubVersion,
		"setup_required": cnt == 0,
	})
}

func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	cnt, err := s.store.UserCount(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if cnt > 0 {
		writeError(w, http.StatusConflict, "ALREADY_INITIALIZED", "Admin user already exists", nil)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "Username is required", nil)
		return
	}
	hash, err := HashPassword(req.Password)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PASSWORD", err.Error(), nil)
		return
	}
	u, err := s.store.CreateUser(r.Context(), req.Username, hash, "admin")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	tok, err := GenerateRandomToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "TOKEN_ERROR", err.Error(), nil)
		return
	}
	if err := s.store.CreateSession(r.Context(), HashToken(tok), u.ID, time.Now().UTC().Add(sessionDuration)); err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	SetSessionCookie(w, r, tok)
	s.store.RecordAudit(r.Context(), u.Username, "auth.setup", "users", nil)
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	u, err := s.store.GetUserByUsername(r.Context(), strings.TrimSpace(req.Username))
	if err != nil || !VerifyPassword(req.Password, u.PasswordHash) {
		writeError(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Invalid username or password", nil)
		return
	}
	tok, err := GenerateRandomToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "TOKEN_ERROR", err.Error(), nil)
		return
	}
	if err := s.store.CreateSession(r.Context(), HashToken(tok), u.ID, time.Now().UTC().Add(sessionDuration)); err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	SetSessionCookie(w, r, tok)
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		_ = s.store.DeleteSession(r.Context(), HashToken(c.Value))
	}
	ClearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"user": userFromContext(r)})
}

func (s *Server) authenticateAgentCredential(ctx context.Context, headerID, rawToken, defaultRuntime string) (resolvedID, initialName, issuedToken string, err error) {
	tokenHash := HashToken(rawToken)
	existing, gErr := s.store.GetAgent(ctx, headerID)
	if gErr == nil && existing.TokenHash == tokenHash {
		return headerID, existing.Name, "", nil
	}
	// Fallback for agents migrated prior to v0.7.2 that kept sending their old headerID alongside the new Hub token.
	if byTok, tErr := s.store.GetAgentByTokenHash(ctx, tokenHash); tErr == nil && byTok.ID != "" {
		return byTok.ID, byTok.Name, "", nil
	}

	enrolledID, enrolledName, eErr := s.store.ConsumeEnrollmentToken(ctx, tokenHash)
	if eErr != nil {
		return "", "", "", errors.New("agent token rejected")
	}
	resolvedID = headerID
	if enrolledID != "" && enrolledID != headerID {
		resolvedID = enrolledID
	}
	initialName = enrolledName
	newTok, tokErr := GenerateRandomToken(32)
	if tokErr != nil {
		return "", "", "", tokErr
	}
	_ = s.store.UpsertAgent(ctx, AgentRecord{
		ID:          resolvedID,
		Name:        initialName,
		Status:      "online",
		RuntimeType: defaultRuntime,
		TokenHash:   HashToken(newTok),
		LastSeenAt:  time.Now().UTC().Format(time.RFC3339),
	})
	return resolvedID, initialName, newTok, nil
}

func (s *Server) authenticateProxyInboundAgent(ctx context.Context, agentID, rawToken string) (resolvedID, initialName, issuedToken string, err error) {
	return s.authenticateAgentCredential(ctx, agentID, rawToken, "")
}

func extractRequestClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if ip := net.ParseIP(first); ip != nil {
			return ip.String()
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if ip := net.ParseIP(xri); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return ""
}

func (s *Server) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	agentID := strings.TrimSpace(r.Header.Get("X-PierWard-Agent-ID"))
	authHdr := r.Header.Get("Authorization")
	if !strings.HasPrefix(authHdr, "Bearer ") || agentID == "" {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Missing agent credentials", nil)
		return
	}
	rawToken := strings.TrimPrefix(authHdr, "Bearer ")
	resolvedID, initialName, issuedToken, err := s.authenticateAgentCredential(r.Context(), agentID, rawToken, "")
	if err != nil {
		writeError(w, http.StatusUnauthorized, "INVALID_AGENT_TOKEN", "Agent token rejected", nil)
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	tr := protocol.NewWSTransport(conn)
	defer tr.Close()

	_ = s.store.UpdateAgentProxyID(r.Context(), resolvedID, "")
	_ = s.agents.AttachTransportWithRemoteIP(r.Context(), resolvedID, initialName, issuedToken, extractRequestClientIP(r), tr)
}

func (s *Server) handleProxyWS(w http.ResponseWriter, r *http.Request) {
	proxyID := strings.TrimSpace(r.Header.Get("X-PierWard-Proxy-ID"))
	authHdr := r.Header.Get("Authorization")
	if !strings.HasPrefix(authHdr, "Bearer ") || proxyID == "" {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Missing proxy credentials", nil)
		return
	}
	rawToken := strings.TrimPrefix(authHdr, "Bearer ")
	resolvedID, initialName, issuedToken, err := s.authenticateAgentCredential(r.Context(), proxyID, rawToken, "proxy")
	if err != nil {
		writeError(w, http.StatusUnauthorized, "INVALID_PROXY_TOKEN", "Proxy token rejected", nil)
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	tr := protocol.NewWSTransport(conn)
	defer tr.Close()

	_ = s.agents.AttachProxyTransportWithTokenAndRemoteIP(r.Context(), resolvedID, initialName, issuedToken, extractRequestClientIP(r), tr, s.authenticateProxyInboundAgent)
}

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := s.store.ListAgents(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if s.agents != nil {
		for i := range agents {
			if _, ok := s.agents.GetConnected(agents[i].ID); ok {
				agents[i].Status = "online"
			} else {
				agents[i].Status = "offline"
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents})
}

func buildAgentWSURL(publicURL string, r *http.Request) string {
	if pub := strings.TrimSpace(publicURL); pub != "" {
		switch {
		case strings.HasPrefix(pub, "https://"):
			pub = "wss://" + strings.TrimPrefix(pub, "https://")
		case strings.HasPrefix(pub, "http://"):
			pub = "ws://" + strings.TrimPrefix(pub, "http://")
		}
		pub = strings.TrimRight(pub, "/")
		if strings.HasSuffix(pub, "/api/v1/agent/ws") {
			return pub
		}
		return pub + "/api/v1/agent/ws"
	}

	scheme := "ws"
	if r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
		scheme = "wss"
	}
	host := "localhost:8090"
	if r != nil && r.Host != "" {
		host = r.Host
	}
	return fmt.Sprintf("%s://%s/api/v1/agent/ws", scheme, host)
}

func (s *Server) handleCreateEnrollToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AgentName string `json:"agent_name"`
		ProxyURL  string `json:"proxy_url"`
		Platform  string `json:"platform"`
	}
	_ = decodeJSON(r, &req)
	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	switch platform {
	case "", "auto":
		platform = ""
	case "linux/amd64", "linux/arm64", "linux/arm/v7":
	default:
		writeError(w, http.StatusBadRequest, "INVALID_PLATFORM", "Supported platforms: auto, linux/amd64, linux/arm64, linux/arm/v7", nil)
		return
	}
	agentID := "agent-" + uuid.NewString()[:8]
	agentName := strings.TrimSpace(req.AgentName)
	if agentName == "" {
		agentName = agentID
	}
	rawTok, err := GenerateRandomToken(24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "TOKEN_ERROR", err.Error(), nil)
		return
	}
	expires := time.Now().UTC().Add(24 * time.Hour)
	if err := s.store.CreateEnrollmentToken(r.Context(), HashToken(rawTok), agentID, agentName, expires); err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	hubWS := buildAgentWSURL(s.cfg.PublicHubURL, r)
	agentImage := strings.TrimSpace(s.cfg.AgentImage)
	if agentImage == "" || agentImage == defaultAgentImage {
		if sysCfg, cErr := s.store.GetSystemUpdateConfig(r.Context()); cErr == nil && strings.TrimSpace(sysCfg.GitHubRepo) != "" {
			if owner, _, _, pErr := updater.ParseGitHubRepo(sysCfg.GitHubRepo); pErr == nil {
				agentImage = fmt.Sprintf("ghcr.io/%s/pierward-agent:latest", strings.ToLower(owner))
			}
		}
	}
	if agentImage == "" {
		agentImage = defaultAgentImage
	}

	dockerPlatformFlag := ""
	composePlatformLine := ""
	if platform != "" {
		dockerPlatformFlag = fmt.Sprintf("  --platform %s \\\n", platform)
		composePlatformLine = fmt.Sprintf("    platform: %s\n", platform)
	}

	dockerCmd := fmt.Sprintf(
		"docker run -d \\\n  --name pierward-agent \\\n  --restart unless-stopped \\\n%s  --network host \\\n  -v /var/run/docker.sock:/var/run/docker.sock \\\n  -v pierward_agent_data:/data \\\n  -v /opt/pierward/stacks:/opt/pierward/stacks \\\n  -e PIERWARD_HUB_URL=%q \\\n  -e PIERWARD_AGENT_ID=%q \\\n  -e PIERWARD_AGENT_NAME=%q \\\n  -e PIERWARD_ENROLL_TOKEN=%q \\\n  %s",
		dockerPlatformFlag, hubWS, agentID, agentName, rawTok, agentImage,
	)

	proxyBase := strings.TrimRight(strings.TrimSpace(req.ProxyURL), "/")
	if proxyBase == "" {
		proxyBase = "http://<proxy-host>:8443"
	}
	proxyWSBase := proxyBase
	switch {
	case strings.HasPrefix(proxyWSBase, "https://"):
		proxyWSBase = "wss://" + strings.TrimPrefix(proxyWSBase, "https://")
	case strings.HasPrefix(proxyWSBase, "http://"):
		proxyWSBase = "ws://" + strings.TrimPrefix(proxyWSBase, "http://")
	case !strings.HasPrefix(proxyWSBase, "ws://") && !strings.HasPrefix(proxyWSBase, "wss://"):
		proxyWSBase = "ws://" + proxyWSBase
	}
	proxyAgentWS := strings.TrimRight(proxyWSBase, "/") + "/api/v1/agent/ws"
	proxyHost := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(proxyBase, "https://"), "http://"), "wss://"), "ws://")
	if idx := strings.IndexByte(proxyHost, '/'); idx >= 0 {
		proxyHost = proxyHost[:idx]
	}
	if proxyHost == "" {
		proxyHost = "<proxy-host>:8443"
	}
	proxyAgentImg := proxyHost + "/pierward-agent:latest"
	proxyDockerCmd := fmt.Sprintf(
		"docker run -d \\\n  --name pierward-agent \\\n  --restart unless-stopped \\\n%s  --network host \\\n  -v /var/run/docker.sock:/var/run/docker.sock \\\n  -v pierward_agent_data:/data \\\n  -v /opt/pierward/stacks:/opt/pierward/stacks \\\n  -e PIERWARD_HUB_URL=%q \\\n  -e PIERWARD_AGENT_ID=%q \\\n  -e PIERWARD_AGENT_NAME=%q \\\n  -e PIERWARD_ENROLL_TOKEN=%q \\\n  %s",
		dockerPlatformFlag, proxyAgentWS, agentID, agentName, rawTok, proxyAgentImg,
	)

	composeYAML := fmt.Sprintf(`services:
  pierward-agent:
    image: %s
%s    container_name: pierward-agent
    restart: unless-stopped
    network_mode: host
    environment:
      PIERWARD_HUB_URL: %q
      PIERWARD_AGENT_ID: %q
      PIERWARD_AGENT_NAME: %q
      PIERWARD_ENROLL_TOKEN: %q
      PIERWARD_DATA_DIR: "/data"
      PIERWARD_STACKS_DIR: "/opt/pierward/stacks"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - pierward_agent_data:/data
      - /opt/pierward/stacks:/opt/pierward/stacks
      - /proc:/host/proc:ro
      - /sys:/host/sys:ro

volumes:
  pierward_agent_data:`, agentImage, composePlatformLine, hubWS, agentID, agentName, rawTok)

	binaryCmd := fmt.Sprintf(`pierward-agent --hub-url %s --agent-id %s --agent-name %q --token %s`, hubWS, agentID, agentName, rawTok)
	hubHTTPBase := hubHTTPBaseFromRequest(s.cfg.PublicHubURL, r)
	proxyWS := strings.Replace(strings.Replace(hubHTTPBase, "https://", "wss://", 1), "http://", "ws://", 1) + "/api/v1/proxy/ws"
	proxyCmd := fmt.Sprintf(`pierward-proxy --hub-url %s --proxy-id %s --proxy-name %q --token %s --listen :8443`, proxyWS, agentID, agentName, rawTok)
	proxyInstallCmd := fmt.Sprintf(
		`curl -fsSL %s | sudo PIERWARD_HUB_URL=%q PIERWARD_PROXY_ID=%q PIERWARD_PROXY_NAME=%q PIERWARD_TOKEN=%q bash`,
		hubHTTPBase+"/api/v1/install/proxy.sh", proxyWS, agentID, agentName, rawTok,
	)

	writeJSON(w, http.StatusCreated, map[string]any{
		"agent_id":              agentID,
		"agent_name":            agentName,
		"platform":              platform,
		"token":                 rawTok,
		"expires_at":            expires.Format(time.RFC3339),
		"command":               dockerCmd,
		"docker_command":        dockerCmd,
		"proxy_docker_command":  proxyDockerCmd,
		"compose_yaml":          composeYAML,
		"binary_command":        binaryCmd,
		"proxy_command":         proxyCmd,
		"proxy_install_command": proxyInstallCmd,
	})
}

func (s *Server) handleGetAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ag, err := s.store.GetAgent(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	var ports []runtime.HostPortBinding
	if s.agents != nil {
		if _, ok := s.agents.GetConnected(id); ok {
			ag.Status = "online"
			callCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			_ = s.agents.CallAgent(callCtx, id, protocol.TypeHostPorts, nil, &ports)
		} else {
			ag.Status = "offline"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": ag, "ports": ports})
}

func (s *Server) handlePatchAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if req.Name == nil && req.Description == nil {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "At least one of name or description is required", nil)
		return
	}
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "Agent name must not be empty", nil)
			return
		}
		req.Name = &trimmed
	}
	if req.Description != nil {
		trimmed := strings.TrimSpace(*req.Description)
		req.Description = &trimmed
	}
	if err := s.store.UpdateAgentMetadata(r.Context(), id, req.Name, req.Description); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
			return
		}
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	ag, _ := s.store.GetAgent(r.Context(), id)
	if _, online := s.agents.GetConnected(id); online {
		metaPayload := protocol.AgentUpdateMetadataPayload{
			Name:        ag.Name,
			Description: ag.Description,
		}
		logging.SafeGo(s.logger, "sync-agent-metadata-"+id, func() {
			mCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.agents.CallAgent(mCtx, id, protocol.TypeAgentUpdateMetadata, metaPayload, nil)
		})
	}
	s.agents.Broadcast("agent.updated", map[string]any{"agent": ag})
	writeJSON(w, http.StatusOK, map[string]any{"agent": ag})
}

func (s *Server) handleReconfigureAgentUpstream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ag, err := s.store.GetAgent(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if _, ok := s.agents.GetConnected(id); !ok {
		writeError(w, http.StatusConflict, "AGENT_OFFLINE", "Agent or Proxy must be online to reconfigure its upstream address", nil)
		return
	}

	var req struct {
		Target             string `json:"target"`
		TargetType         string `json:"target_type"` // "hub" | "proxy"
		Token              string `json:"token"`
		UseTLS             *bool  `json:"use_tls"`
		FallbackTimeoutSec int    `json:"fallback_timeout_sec"`
		RemoveFromOldHub   *bool  `json:"remove_from_old_hub"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}

	endpointKind := "agent"
	if strings.EqualFold(ag.RuntimeType, "proxy") {
		endpointKind = "proxy"
	}

	defaultScheme := "ws"
	if req.UseTLS != nil {
		if *req.UseTLS {
			defaultScheme = "wss"
		}
	} else if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		defaultScheme = "wss"
	}

	defaultPort := "8090"
	if strings.EqualFold(strings.TrimSpace(req.TargetType), "proxy") && endpointKind == "agent" {
		defaultPort = "8443"
	} else if _, port, splitErr := net.SplitHostPort(strings.TrimSpace(r.Host)); splitErr == nil && port != "" {
		defaultPort = port
	}

	targetURL, nErr := protocol.NormalizeUpstreamWSURL(req.Target, endpointKind, defaultScheme, defaultPort)
	if nErr != nil {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", nErr.Error(), nil)
		return
	}

	timeoutSec := req.FallbackTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 120
	}

	removeFromOldHub := false
	if req.RemoveFromOldHub != nil {
		removeFromOldHub = *req.RemoveFromOldHub
	} else if !strings.EqualFold(strings.TrimSpace(req.TargetType), "proxy") {
		if parsedTarget, pErr := url.Parse(targetURL); pErr == nil && !strings.EqualFold(parsedTarget.Host, strings.TrimSpace(r.Host)) {
			removeFromOldHub = true
		}
	}

	var migratedStacks []protocol.MigratedStackPayload
	if !strings.EqualFold(ag.RuntimeType, "proxy") {
		if allStacks, sErr := s.store.ListStacks(r.Context()); sErr == nil {
			for _, st := range allStacks {
				if st.AgentID != id {
					continue
				}
				_ = s.decryptStackEnv(&st)
				migratedStacks = append(migratedStacks, protocol.MigratedStackPayload{
					Name:         st.Name,
					ComposeYAML:  st.ComposeYAML,
					EnvPlaintext: st.EnvPlaintext,
					State:        st.State,
				})
			}
		}
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var out protocol.ReconfigureUpstreamResult
	err = s.agents.CallAgent(callCtx, id, protocol.TypeAgentReconfigureUpstream, protocol.ReconfigureUpstreamPayload{
		TargetURL:          targetURL,
		Token:              strings.TrimSpace(req.Token),
		FallbackTimeoutSec: timeoutSec,
		RemoveFromOldHub:   removeFromOldHub,
		AgentName:          ag.Name,
		AgentDescription:   ag.Description,
		Stacks:             migratedStacks,
	}, &out)
	if err != nil {
		writeError(w, http.StatusBadGateway, "UPSTREAM_RECONFIGURE_FAILED", err.Error(), nil)
		return
	}

	sanitizedTarget := protocol.SanitizeUpstreamURL(targetURL)
	_ = s.store.UpdateAgentCapabilities(r.Context(), id, func(caps map[string]any) {
		delete(caps, "upstream_error")
		caps["upstream_switch"] = map[string]any{
			"state":                "switching",
			"target_url":           sanitizedTarget,
			"started_at":           time.Now().UTC().Format(time.RFC3339),
			"fallback_timeout_sec": out.FallbackTimeoutSec,
		}
	})
	s.agents.Broadcast("agent.upstream_switching", map[string]any{
		"agent_id":   id,
		"target_url": sanitizedTarget,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"result":     out,
		"target_url": sanitizedTarget,
	})
}

func (s *Server) handleDismissAgentUpstreamError(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.store.UpdateAgentCapabilities(r.Context(), id, func(caps map[string]any) {
		delete(caps, "upstream_error")
		delete(caps, "upstream_switch")
	})
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	ag, _ := s.store.GetAgent(r.Context(), id)
	s.agents.Broadcast("agent.updated", map[string]any{"agent": ag})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleImportMigratedStacks(ctx context.Context, agentID string, payload protocol.AgentImportStacksPayload) (protocol.AgentImportStacksResult, error) {
	var res protocol.AgentImportStacksResult
	existingByName := make(map[string]StackRecord)
	if existing, err := s.store.ListStacks(ctx); err == nil {
		for _, ex := range existing {
			existingByName[ex.Name] = ex
		}
	}
	for _, st := range payload.Stacks {
		name := strings.TrimSpace(st.Name)
		if name == "" || strings.TrimSpace(st.ComposeYAML) == "" {
			continue
		}
		stackID := ""
		if ex, exists := existingByName[name]; exists {
			// Skip only if currently owned by a DIFFERENT online agent.
			// If owned by the same agent or an offline/stale agent (e.g. migrating back to an earlier Hub), reassign it!
			if ex.AgentID != agentID {
				if _, otherOnline := s.agents.GetConnected(ex.AgentID); otherOnline {
					res.Skipped = append(res.Skipped, name)
					continue
				}
			}
			stackID = ex.ID
		}
		warnings := runtime.LintCompose(st.ComposeYAML)
		envPlain, envAge, encErr := s.encryptStackEnv(st.EnvPlaintext)
		if encErr != nil {
			return res, encErr
		}
		state := strings.TrimSpace(st.State)
		if state == "" {
			state = "running"
		}
		saved, err := s.store.UpsertStack(ctx, StackRecord{
			ID:                  stackID,
			Name:                name,
			AgentID:             agentID,
			State:               state,
			ComposeYAML:         st.ComposeYAML,
			EnvPlaintext:        envPlain,
			EnvAgeBlob:          envAge,
			PortabilityWarnings: warnings,
		})
		if err != nil {
			res.Skipped = append(res.Skipped, name)
			continue
		}
		s.syncStackToGit(ctx, "migration:"+agentID, "migrate-import", &saved)
		s.store.RecordAudit(ctx, "migration:"+agentID, "stack.import", name, map[string]any{"agent_id": agentID})
		s.agents.Broadcast("stack.updated", map[string]any{"stack_id": saved.ID, "name": saved.Name})
		res.Imported = append(res.Imported, name)
	}
	return res, nil
}

func (s *Server) handleAgentMigratedAway(ctx context.Context, agentID string, targetURL string) error {
	if err := s.store.DeleteAgentForMigration(ctx, agentID); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	s.store.RecordAudit(ctx, "migration:"+agentID, "agent.migrated_away", agentID, map[string]any{
		"target_url": protocol.SanitizeUpstreamURL(targetURL),
	})
	s.agents.Broadcast("agent.deleted", map[string]any{"agent_id": agentID})
	s.agents.Broadcast("stack.updated", map[string]any{"agent_id": agentID})
	return nil
}

func (s *Server) handleAgentSelfUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req protocol.AgentSelfUpdatePayload
	if r.Body != nil {
		_ = decodeJSON(r, &req)
	}
	if req.TargetVersion == "" {
		req.TargetVersion = "latest"
	}
	if req.ImageRef == "" && req.BinaryURL == "" {
		req.ImageRef = s.cfg.AgentImage
		if req.ImageRef == "" {
			req.ImageRef = defaultAgentImage
		}
	}
	var out protocol.AgentSelfUpdateResult
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	if err := s.agents.CallAgent(ctx, id, protocol.TypeAgentSelfUpdate, req, &out); err != nil {
		writeError(w, http.StatusBadGateway, "SELF_UPDATE_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": out})
}

func (s *Server) handleDeleteAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	force := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("force")), "true") || strings.TrimSpace(r.URL.Query().Get("force")) == "1"
	var err error
	if force {
		err = s.store.DeleteAgentForMigration(r.Context(), id)
	} else {
		err = s.store.DeleteAgent(r.Context(), id)
	}
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Agent not found", nil)
			return
		}
		writeError(w, http.StatusConflict, "AGENT_IN_USE", err.Error(), nil)
		return
	}
	s.agents.Broadcast("agent.deleted", map[string]any{"agent_id": id})
	if force {
		s.agents.Broadcast("stack.updated", map[string]any{"agent_id": id})
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleAgentInterfaces(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var ifaces []runtime.HostInterface
	callCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.agents.CallAgent(callCtx, id, protocol.TypeHostInterfaces, nil, &ifaces); err != nil {
		writeError(w, http.StatusBadGateway, "AGENT_RPC_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"interfaces": ifaces})
}

func (s *Server) handleListContainers(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	stack := r.URL.Query().Get("stack")
	var cs []runtime.ContainerInfo
	callCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.agents.CallAgent(callCtx, id, protocol.TypeContainerList, protocol.ContainerListPayload{StackName: stack}, &cs); err != nil {
		writeError(w, http.StatusBadGateway, "AGENT_RPC_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"containers": cs})
}

func (s *Server) handleContainerAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cid := r.PathValue("cid")
	var req struct {
		Action string `json:"action"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var res map[string]any
	if err := s.agents.CallAgent(callCtx, id, protocol.TypeContainerAction, protocol.ContainerActionPayload{
		ContainerID: cid,
		Action:      req.Action,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "AGENT_RPC_FAILED", err.Error(), nil)
		return
	}
	s.agents.Broadcast("container.action", map[string]any{"agent_id": id, "container_id": cid, "action": req.Action})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleContainerInspect(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cid := r.PathValue("cid")
	callCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var inspect runtime.ContainerInspect
	if err := s.agents.CallAgent(callCtx, id, protocol.TypeContainerInspect, protocol.ContainerInspectPayload{ContainerID: cid}, &inspect); err != nil {
		writeError(w, http.StatusBadGateway, "AGENT_RPC_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"inspect": inspect})
}

func (s *Server) handleListStacks(w http.ResponseWriter, r *http.Request) {
	stacks, err := s.store.ListStacks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stacks": stacks})
}

type stackWriteRequest struct {
	Name         string `json:"name"`
	AgentID      string `json:"agent_id"`
	ComposeYAML  string `json:"compose_yaml"`
	EnvPlaintext string `json:"env_plaintext"`
	Allocations  []struct {
		NetworkID   string `json:"network_id"`
		ServiceName string `json:"service_name"`
		IPv4Address string `json:"ipv4_address"` // Optional: auto-assign if empty
	} `json:"allocations,omitempty"`
}

func (s *Server) handleCreateStack(w http.ResponseWriter, r *http.Request) {
	var req stackWriteRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || req.AgentID == "" || strings.TrimSpace(req.ComposeYAML) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "name, agent_id, and compose_yaml are required", nil)
		return
	}
	if _, err := s.store.GetAgent(r.Context(), req.AgentID); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_AGENT", "Referenced agent does not exist", nil)
		return
	}
	warnings := runtime.LintCompose(req.ComposeYAML)
	envPlain, envAge, encErr := s.encryptStackEnv(req.EnvPlaintext)
	if encErr != nil {
		writeError(w, http.StatusInternalServerError, "SECRET_ENCRYPT_FAILED", encErr.Error(), nil)
		return
	}
	st, err := s.store.UpsertStack(r.Context(), StackRecord{
		Name:                req.Name,
		AgentID:             req.AgentID,
		State:               "draft",
		ComposeYAML:         req.ComposeYAML,
		EnvPlaintext:        envPlain,
		EnvAgeBlob:          envAge,
		PortabilityWarnings: warnings,
	})
	if err != nil {
		writeError(w, http.StatusConflict, "STACK_CREATE_FAILED", err.Error(), nil)
		return
	}
	for _, al := range req.Allocations {
		if _, err := s.allocateIPForStack(r.Context(), al.NetworkID, st.ID, al.ServiceName, al.IPv4Address); err != nil {
			writeError(w, http.StatusConflict, "IPAM_ALLOCATION_FAILED", err.Error(), nil)
			return
		}
	}
	st, _ = s.store.GetStack(r.Context(), st.ID)
	actor := userFromContext(r).Username
	s.syncStackToGit(r.Context(), actor, "create", &st)
	_ = s.decryptStackEnv(&st)
	s.store.RecordAudit(r.Context(), actor, "stack.create", st.Name, nil)
	writeJSON(w, http.StatusCreated, map[string]any{"stack": st})
}

func (s *Server) handleGetStack(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, err := s.store.GetStack(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if dErr := s.decryptStackEnv(&st); dErr != nil {
		s.logger.Warn("unable to decrypt stack env for view", "stack", st.Name, "error", dErr)
	}
	var containers []runtime.ContainerInfo
	var hostIPs []string
	if _, ok := s.agents.GetConnected(st.AgentID); ok {
		callCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		_ = s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeContainerList, protocol.ContainerListPayload{StackName: st.Name}, &containers)

		var ifaces []runtime.HostInterface
		if iErr := s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeHostInterfaces, nil, &ifaces); iErr == nil {
			seenIP := make(map[string]bool)
			for _, iface := range ifaces {
				for _, rawAddr := range iface.Addresses {
					ipStr := strings.TrimSpace(rawAddr)
					if idx := strings.IndexByte(ipStr, '/'); idx > 0 {
						ipStr = ipStr[:idx]
					}
					ip := net.ParseIP(ipStr)
					if ip == nil || ip.IsLoopback() || ip.To4() == nil {
						continue
					}
					v4 := ip.To4().String()
					if !seenIP[v4] {
						seenIP[v4] = true
						hostIPs = append(hostIPs, v4)
					}
				}
			}
		}
	}
	stats, _ := s.store.LatestContainerMetricsForAgent(r.Context(), st.AgentID)
	history, _ := s.store.ContainerMinuteHistoryForAgent(r.Context(), st.AgentID, 15)
	writeJSON(w, http.StatusOK, map[string]any{
		"stack":             st,
		"containers":        containers,
		"container_stats":   stats,
		"container_history": history,
		"agent_host_ips":    hostIPs,
	})
}

func (s *Server) handleUpdateStack(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetStack(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	var req stackWriteRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	if req.Name != "" {
		existing.Name = strings.TrimSpace(req.Name)
	}
	if req.AgentID != "" {
		existing.AgentID = req.AgentID
	}
	if req.ComposeYAML != "" {
		existing.ComposeYAML = req.ComposeYAML
	}
	envPlain, envAge, encErr := s.encryptStackEnv(req.EnvPlaintext)
	if encErr != nil {
		writeError(w, http.StatusInternalServerError, "SECRET_ENCRYPT_FAILED", encErr.Error(), nil)
		return
	}
	existing.EnvPlaintext = envPlain
	existing.EnvAgeBlob = envAge
	existing.PortabilityWarnings = runtime.LintCompose(existing.ComposeYAML)

	updated, err := s.store.UpsertStack(r.Context(), existing)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	actor := userFromContext(r).Username
	s.syncStackToGit(r.Context(), actor, "update", &updated)
	_ = s.decryptStackEnv(&updated)
	s.store.RecordAudit(r.Context(), actor, "stack.update", updated.Name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"stack": updated})
}

func (s *Server) handleDeleteStack(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, err := s.store.GetStack(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	removeVols := r.URL.Query().Get("remove_volumes") == "true"
	if _, ok := s.agents.GetConnected(st.AgentID); ok && st.State != "draft" {
		callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var res map[string]any
		_ = s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeStackRemove, protocol.StackRemovePayload{
			StackName:     st.Name,
			RemoveVolumes: removeVols,
		}, &res)
	}
	if err := s.store.DeleteStack(r.Context(), st.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	actor := userFromContext(r).Username
	s.deleteStackFromGit(r.Context(), actor, st.Name)
	s.store.RecordAudit(r.Context(), actor, "stack.delete", st.Name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleDeployStack(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, err := s.store.GetStack(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	ag, err := s.store.GetAgent(r.Context(), st.AgentID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_AGENT", err.Error(), nil)
		return
	}

	if err := s.decryptStackEnv(&st); err != nil {
		writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", err.Error(), nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()

	// Ensure all referenced IPAM networks exist on the target agent first.
	ensuredNets := make(map[string]bool)
	for _, alloc := range st.Allocations {
		if ensuredNets[alloc.NetworkID] {
			continue
		}
		netRec, nErr := s.store.GetNetwork(r.Context(), alloc.NetworkID)
		if nErr != nil {
			writeError(w, http.StatusBadRequest, "NETWORK_NOT_FOUND", nErr.Error(), nil)
			return
		}
		if (netRec.Driver == "macvlan" || netRec.Driver == "ipvlan") && ag.Rootless {
			writeError(w, http.StatusBadRequest, "ROOTLESS_INCOMPATIBLE",
				fmt.Sprintf("Network %q (%s) requires rootful Docker/Podman, but agent %q runs rootless.", netRec.Name, netRec.Driver, ag.Name), nil)
			return
		}
		parentIface := netRec.AgentBindings[st.AgentID]
		if (netRec.Driver == "macvlan" || netRec.Driver == "ipvlan") && parentIface == "" {
			writeError(w, http.StatusBadRequest, "MISSING_INTERFACE_BINDING",
				fmt.Sprintf("Host interface binding is missing for network %q on agent %q.", netRec.Name, ag.Name), nil)
			return
		}
		var netRes map[string]any
		if err := s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeNetworkEnsure, protocol.NetworkEnsurePayload{
			Name:            netRec.Name,
			Driver:          netRec.Driver,
			IPvLANMode:      netRec.IPvLANMode,
			Subnet:          netRec.Subnet,
			Gateway:         netRec.Gateway,
			IPRange:         netRec.IPRange,
			ParentInterface: parentIface,
			VLANID:          netRec.VLANID,
			Internal:        netRec.Internal,
		}, &netRes); err != nil {
			writeError(w, http.StatusBadGateway, "NETWORK_ENSURE_FAILED", err.Error(), nil)
			return
		}
		ensuredNets[alloc.NetworkID] = true
	}

	var result runtime.DeployStackResult
	if err := s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeStackDeploy, protocol.StackDeployPayload{
		StackName:    st.Name,
		ComposeYAML:  st.ComposeYAML,
		OverrideYAML: st.OverrideYAML,
		EnvContent:   st.EnvPlaintext,
		Pull:         r.URL.Query().Get("pull") == "true",
	}, &result); err != nil {
		_ = s.store.UpdateStackDeploymentState(r.Context(), st.ID, "error", st.LastDeployedAt)
		writeError(w, http.StatusBadGateway, "DEPLOY_FAILED", err.Error(), nil)
		return
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	_ = s.store.UpdateStackDeploymentState(r.Context(), st.ID, "running", nowStr)
	s.agents.Broadcast("stack.status", map[string]any{"stack_id": st.ID, "state": "running"})
	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "stack.deploy", st.Name, nil)

	updated, _ := s.store.GetStack(r.Context(), st.ID)
	writeJSON(w, http.StatusOK, map[string]any{"stack": updated, "result": result})
}

func (s *Server) handleStopStack(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, err := s.store.GetStack(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	callCtx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	var res map[string]any
	if err := s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeStackStop, protocol.StackStopPayload{
		StackName:  st.Name,
		TimeoutSec: 15,
	}, &res); err != nil {
		writeError(w, http.StatusBadGateway, "STOP_FAILED", err.Error(), nil)
		return
	}
	_ = s.store.UpdateStackDeploymentState(r.Context(), st.ID, "stopped", st.LastDeployedAt)
	s.agents.Broadcast("stack.status", map[string]any{"stack_id": st.ID, "state": "stopped"})
	updated, _ := s.store.GetStack(r.Context(), st.ID)
	writeJSON(w, http.StatusOK, map[string]any{"stack": updated})
}

func (s *Server) handleRestartStack(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, err := s.store.GetStack(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if err := s.decryptStackEnv(&st); err != nil {
		writeError(w, http.StatusLocked, "AGE_KEY_LOCKED", err.Error(), nil)
		return
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	var stopRes map[string]any
	_ = s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeStackStop, protocol.StackStopPayload{StackName: st.Name, TimeoutSec: 10}, &stopRes)
	var depRes runtime.DeployStackResult
	if err := s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeStackDeploy, protocol.StackDeployPayload{
		StackName:    st.Name,
		ComposeYAML:  st.ComposeYAML,
		OverrideYAML: st.OverrideYAML,
		EnvContent:   st.EnvPlaintext,
	}, &depRes); err != nil {
		writeError(w, http.StatusBadGateway, "RESTART_FAILED", err.Error(), nil)
		return
	}
	_ = s.store.UpdateStackDeploymentState(r.Context(), st.ID, "running", time.Now().UTC().Format(time.RFC3339))
	s.agents.Broadcast("stack.status", map[string]any{"stack_id": st.ID, "state": "running"})
	updated, _ := s.store.GetStack(r.Context(), st.ID)
	writeJSON(w, http.StatusOK, map[string]any{"stack": updated, "result": depRes})
}

func (s *Server) handleEffectiveCompose(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, err := s.store.GetStack(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	if _, ok := s.agents.GetConnected(st.AgentID); ok && st.State != "draft" {
		callCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		var res struct {
			EffectiveCompose string `json:"effective_compose"`
		}
		if err := s.agents.CallAgent(callCtx, st.AgentID, protocol.TypeStackEffective, protocol.StackEffectivePayload{
			StackName: st.Name,
		}, &res); err == nil && res.EffectiveCompose != "" {
			writeJSON(w, http.StatusOK, map[string]any{
				"effective_compose": res.EffectiveCompose,
				"override_yaml":     st.OverrideYAML,
			})
			return
		}
	}

	preview := st.ComposeYAML
	if strings.TrimSpace(st.OverrideYAML) != "" {
		preview += "\n# --- compose.pierward.yaml (Override) ---\n" + st.OverrideYAML
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"effective_compose": preview,
		"override_yaml":     st.OverrideYAML,
	})
}

func (s *Server) handleListNetworks(w http.ResponseWriter, r *http.Request) {
	nets, err := s.store.ListNetworks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"networks": nets})
}

func (s *Server) handleCreateNetwork(w http.ResponseWriter, r *http.Request) {
	var req NetworkRecord
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if err := ValidateNetworkSpec(req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_NETWORK_SPEC", err.Error(), nil)
		return
	}
	created, err := s.store.UpsertNetwork(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusConflict, "NETWORK_CREATE_FAILED", err.Error(), nil)
		return
	}
	s.syncNetworkToGit(r.Context(), userFromContext(r).Username, "create", created)
	writeJSON(w, http.StatusCreated, map[string]any{"network": created})
}

func (s *Server) handleUpdateNetwork(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetNetwork(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Network not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	var req NetworkRecord
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.ID = existing.ID
	if req.Name == "" {
		req.Name = existing.Name
	}
	if req.Driver == "" {
		req.Driver = existing.Driver
	}
	if req.Subnet == "" {
		req.Subnet = existing.Subnet
	}
	if err := ValidateNetworkSpec(req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_NETWORK_SPEC", err.Error(), nil)
		return
	}
	updated, err := s.store.UpsertNetwork(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	s.syncNetworkToGit(r.Context(), userFromContext(r).Username, "update", updated)
	writeJSON(w, http.StatusOK, map[string]any{"network": updated})
}

func (s *Server) handleDeleteNetwork(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, _ := s.store.GetNetwork(r.Context(), id)
	if err := s.store.DeleteNetwork(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Network not found", nil)
			return
		}
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	if existing.Name != "" {
		s.deleteNetworkFromGit(r.Context(), userFromContext(r).Username, existing.Name)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleListAllocations(w http.ResponseWriter, r *http.Request) {
	netID := r.PathValue("id")
	n, err := s.store.GetNetwork(r.Context(), netID)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Network not found", nil)
		return
	}
	allocs, err := s.store.ListAllocationsByNetwork(r.Context(), n.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"allocations": allocs})
}

func (s *Server) handleCreateAllocation(w http.ResponseWriter, r *http.Request) {
	netID := r.PathValue("id")
	var req struct {
		StackID     string `json:"stack_id"`
		ServiceName string `json:"service_name"`
		IPv4Address string `json:"ipv4_address"` // Empty = auto-assign next free IP
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	alloc, err := s.allocateIPForStack(r.Context(), netID, req.StackID, req.ServiceName, req.IPv4Address)
	if err != nil {
		writeError(w, http.StatusConflict, "IPAM_ALLOCATION_FAILED", err.Error(), nil)
		return
	}
	if st, gErr := s.store.GetStack(r.Context(), req.StackID); gErr == nil {
		s.syncStackToGit(r.Context(), userFromContext(r).Username, "update-ipam", &st)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"allocation": alloc})
}

func (s *Server) allocateIPForStack(ctx context.Context, netID, stackID, serviceName, requestedIP string) (IPAllocationRecord, error) {
	if stackID == "" || strings.TrimSpace(serviceName) == "" {
		return IPAllocationRecord{}, errors.New("stack_id and service_name are required")
	}
	n, err := s.store.GetNetwork(ctx, netID)
	if err != nil {
		return IPAllocationRecord{}, err
	}
	if _, err := s.store.GetStack(ctx, stackID); err != nil {
		return IPAllocationRecord{}, fmt.Errorf("stack not found: %w", err)
	}
	existing, err := s.store.ListAllocationsByNetwork(ctx, n.ID)
	if err != nil {
		return IPAllocationRecord{}, err
	}
	ipStr := strings.TrimSpace(requestedIP)
	if ipStr == "" {
		ipStr, err = NextFreeIP(n, existing)
		if err != nil {
			return IPAllocationRecord{}, err
		}
	} else {
		if _, err := ValidateIPInPool(n, ipStr); err != nil {
			return IPAllocationRecord{}, err
		}
	}
	return s.store.CreateAllocation(ctx, IPAllocationRecord{
		NetworkID:   n.ID,
		NetworkName: n.Name,
		StackID:     stackID,
		ServiceName: strings.TrimSpace(serviceName),
		IPv4Address: ipStr,
	})
}

func (s *Server) handleDeleteAllocation(w http.ResponseWriter, r *http.Request) {
	netID := r.PathValue("id")
	allocID := r.PathValue("allocId")
	if err := s.store.DeleteAllocation(r.Context(), netID, allocID); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Allocation not found", nil)
			return
		}
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleConvertDockerRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command string `json:"command"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	yml, err := runtime.ConvertDockerRun(req.Command)
	if err != nil {
		writeError(w, http.StatusBadRequest, "CONVERSION_FAILED", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"compose_yaml": yml})
}

func (s *Server) handleUIEventsWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	ch, unsub := s.agents.SubscribeEvents()
	defer unsub()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-done:
			return
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := conn.WriteJSON(ev); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleUILogsWS(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agentId")
	containerID := r.PathValue("containerId")
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	ch, cleanup, err := s.agents.SubscribeContainerLogs(r.Context(), agentID, containerID, 100)
	if err != nil {
		_ = conn.WriteJSON(map[string]any{"error": err.Error()})
		return
	}
	defer cleanup()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-done:
			return
		case <-r.Context().Done():
			return
		case line, ok := <-ch:
			if !ok {
				return
			}
			if err := conn.WriteJSON(map[string]any{
				"ts":     line.Timestamp.Format(time.RFC3339),
				"stream": line.Stream,
				"line":   line.Line,
			}); err != nil {
				return
			}
		}
	}
}

type stackActionEnsureErr struct {
	code string
	err  error
}

func (s *Server) ensureStackIPAMNetworks(ctx context.Context, st StackRecord, ag AgentRecord, onStatus func(string)) *stackActionEnsureErr {
	ensuredNets := make(map[string]bool)
	for _, alloc := range st.Allocations {
		if ensuredNets[alloc.NetworkID] {
			continue
		}
		netRec, nErr := s.store.GetNetwork(ctx, alloc.NetworkID)
		if nErr != nil {
			return &stackActionEnsureErr{code: "NETWORK_NOT_FOUND", err: nErr}
		}
		if (netRec.Driver == "macvlan" || netRec.Driver == "ipvlan") && ag.Rootless {
			return &stackActionEnsureErr{
				code: "ROOTLESS_INCOMPATIBLE",
				err:  fmt.Errorf("Network %q (%s) requires rootful Docker/Podman, but agent %q runs rootless.", netRec.Name, netRec.Driver, ag.Name),
			}
		}
		parentIface := netRec.AgentBindings[st.AgentID]
		if (netRec.Driver == "macvlan" || netRec.Driver == "ipvlan") && parentIface == "" {
			return &stackActionEnsureErr{
				code: "MISSING_INTERFACE_BINDING",
				err:  fmt.Errorf("Host interface binding is missing for network %q on agent %q.", netRec.Name, ag.Name),
			}
		}
		if onStatus != nil {
			onStatus(fmt.Sprintf("Ensuring IPAM network %q (%s)...", netRec.Name, netRec.Driver))
		}
		var netRes map[string]any
		if err := s.agents.CallAgent(ctx, st.AgentID, protocol.TypeNetworkEnsure, protocol.NetworkEnsurePayload{
			Name:            netRec.Name,
			Driver:          netRec.Driver,
			IPvLANMode:      netRec.IPvLANMode,
			Subnet:          netRec.Subnet,
			Gateway:         netRec.Gateway,
			IPRange:         netRec.IPRange,
			ParentInterface: parentIface,
			VLANID:          netRec.VLANID,
			Internal:        netRec.Internal,
		}, &netRes); err != nil {
			return &stackActionEnsureErr{code: "NETWORK_ENSURE_FAILED", err: err}
		}
		ensuredNets[alloc.NetworkID] = true
	}
	return nil
}

func (s *Server) handleUIStackActionWS(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	if action == "" {
		action = "deploy"
	}
	pull := r.URL.Query().Get("pull") == "true"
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
	sendDone := func(ok bool, st *StackRecord, errMsg string, durationMs int64) {
		sendJSON(map[string]any{
			"type":        "done",
			"ok":          ok,
			"stack":       st,
			"error":       errMsg,
			"duration_ms": durationMs,
		})
	}
	sendLine := func(line string) {
		sendJSON(map[string]any{
			"type": "output",
			"ts":   time.Now().UTC().Format("15:04:05"),
			"line": line,
		})
	}

	if action != "deploy" && action != "stop" && action != "restart" {
		sendDone(false, nil, fmt.Sprintf("Unbekannte Aktion: %s", action), 0)
		return
	}

	st, err := s.store.GetStack(r.Context(), id)
	if err != nil {
		sendDone(false, nil, "Stack nicht gefunden", 0)
		return
	}
	ag, err := s.store.GetAgent(r.Context(), st.AgentID)
	if err != nil {
		sendDone(false, nil, err.Error(), 0)
		return
	}

	opCtx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	// Detect browser disconnect
	go func() {
		for {
			if _, _, rErr := conn.ReadMessage(); rErr != nil {
				cancel()
				return
			}
		}
	}()

	onOutput := func(p protocol.StackOutputPayload) {
		ts := p.Timestamp
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		sendJSON(map[string]any{
			"type": "output",
			"ts":   ts.Format("15:04:05"),
			"line": p.Line,
		})
	}

	switch action {
	case "stop":
		sendJSON(map[string]any{"type": "status", "message": fmt.Sprintf("Stoppe Stack %q...", st.Name)})
		var stopRes map[string]any
		if err := s.agents.CallAgentWithOutput(opCtx, st.AgentID, protocol.TypeStackStop, protocol.StackStopPayload{
			StackName:  st.Name,
			TimeoutSec: 15,
		}, &stopRes, onOutput); err != nil {
			sendDone(false, nil, err.Error(), 0)
			return
		}
		_ = s.store.UpdateStackDeploymentState(r.Context(), st.ID, "stopped", st.LastDeployedAt)
		s.agents.Broadcast("stack.status", map[string]any{"stack_id": st.ID, "state": "stopped"})
		updated, _ := s.store.GetStack(r.Context(), st.ID)
		sendDone(true, &updated, "", 0)

	case "deploy", "restart":
		if err := s.decryptStackEnv(&st); err != nil {
			sendDone(false, nil, err.Error(), 0)
			return
		}
		if action == "restart" {
			sendJSON(map[string]any{"type": "status", "message": fmt.Sprintf("Stoppe Stack %q vor Neustart...", st.Name)})
			var stopRes map[string]any
			_ = s.agents.CallAgentWithOutput(opCtx, st.AgentID, protocol.TypeStackStop, protocol.StackStopPayload{
				StackName:  st.Name,
				TimeoutSec: 10,
			}, &stopRes, onOutput)
		}
		if eErr := s.ensureStackIPAMNetworks(opCtx, st, ag, sendLine); eErr != nil {
			sendDone(false, nil, eErr.err.Error(), 0)
			return
		}
		if pull {
			sendJSON(map[string]any{"type": "status", "message": fmt.Sprintf("Pulling images for %q and deploying stack...", st.Name)})
		} else {
			sendJSON(map[string]any{"type": "status", "message": fmt.Sprintf("Deploye Stack %q...", st.Name)})
		}
		var result runtime.DeployStackResult
		if err := s.agents.CallAgentWithOutput(opCtx, st.AgentID, protocol.TypeStackDeploy, protocol.StackDeployPayload{
			StackName:    st.Name,
			ComposeYAML:  st.ComposeYAML,
			OverrideYAML: st.OverrideYAML,
			EnvContent:   st.EnvPlaintext,
			Pull:         pull,
		}, &result, onOutput); err != nil {
			_ = s.store.UpdateStackDeploymentState(r.Context(), st.ID, "error", st.LastDeployedAt)
			sendDone(false, nil, err.Error(), 0)
			return
		}
		nowStr := time.Now().UTC().Format(time.RFC3339)
		_ = s.store.UpdateStackDeploymentState(r.Context(), st.ID, "running", nowStr)
		s.agents.Broadcast("stack.status", map[string]any{"stack_id": st.ID, "state": "running"})
		s.store.RecordAudit(r.Context(), actor, "stack."+action, st.Name, nil)
		updated, _ := s.store.GetStack(r.Context(), st.ID)
		sendDone(true, &updated, "", result.DurationMs)
	}
}

func (s *Server) handleUIExecWS(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agentId")
	containerID := r.PathValue("containerId")
	q := r.URL.Query()
	shell := strings.TrimSpace(q.Get("shell"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	cols, _ := strconv.Atoi(q.Get("cols"))
	if rows <= 0 {
		rows = 24
	}
	if cols <= 0 {
		cols = 80
	}

	var cmd []string
	switch shell {
	case "bash", "/bin/bash":
		cmd = []string{"/bin/bash"}
	case "sh", "/bin/sh":
		cmd = []string{"/bin/sh"}
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	outCh, sendInput, resize, cleanup, err := s.agents.OpenContainerExec(r.Context(), agentID, containerID, cmd, rows, cols)
	if err != nil {
		_ = conn.WriteJSON(map[string]any{"type": "error", "error": err.Error()})
		return
	}
	defer cleanup()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			var msg struct {
				Type string `json:"type"`
				Data string `json:"data"`
				Rows int    `json:"rows"`
				Cols int    `json:"cols"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			switch msg.Type {
			case "input":
				if msg.Data != "" {
					_ = sendInput(msg.Data)
				}
			case "resize":
				if msg.Rows > 0 && msg.Cols > 0 {
					_ = resize(msg.Rows, msg.Cols)
				}
			}
		}
	}()

	for {
		select {
		case <-done:
			return
		case <-r.Context().Done():
			return
		case out, ok := <-outCh:
			if !ok {
				_ = conn.WriteJSON(map[string]any{"type": "closed"})
				return
			}
			if out.Data != "" {
				if err := conn.WriteJSON(map[string]any{"type": "output", "data": out.Data}); err != nil {
					return
				}
			}
			if out.Error != "" {
				_ = conn.WriteJSON(map[string]any{"type": "error", "error": out.Error})
			}
	if out.Closed {
				_ = conn.WriteJSON(map[string]any{"type": "closed"})
				return
			}
		}
	}
}

func (s *Server) handlePutStackWeblinks(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Weblinks []StackWeblink `json:"weblinks"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	saved, err := s.store.UpdateStackWeblinks(r.Context(), id, body.Weblinks)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_WEBLINKS", err.Error(), nil)
		return
	}
	actor := "system"
	if u := userFromContext(r); u.Username != "" {
		actor = u.Username
	}
	s.store.RecordAudit(r.Context(), actor, "stack.weblinks.update", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"weblinks": saved})
}

func (s *Server) handleProxyStackWeblinkRedirect(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	linkID := r.PathValue("linkId")
	target := "/api/v1/stacks/" + url.PathEscape(id) + "/links/" + url.PathEscape(linkID) + "/proxy/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusTemporaryRedirect)
}

func isHopByHopHTTPHeader(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailers", "transfer-encoding", "upgrade", "host":
		return true
	}
	return false
}

func stripSessionCookieHeader(rawCookies []string) []string {
	var out []string
	for _, headerVal := range rawCookies {
		parts := strings.Split(headerVal, ";")
		var kept []string
		for _, part := range parts {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" || strings.HasPrefix(trimmed, "pierward_session=") {
				continue
			}
			kept = append(kept, trimmed)
		}
		if len(kept) > 0 {
			out = append(out, strings.Join(kept, "; "))
		}
	}
	return out
}

func (s *Server) handleProxyStackWeblink(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	linkID := r.PathValue("linkId")
	rest := r.PathValue("rest")

	st, err := s.store.GetStack(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	var targetLink *StackWeblink
	for i := range st.Weblinks {
		if st.Weblinks[i].ID == linkID {
			targetLink = &st.Weblinks[i]
			break
		}
	}
	if targetLink == nil {
		writeError(w, http.StatusNotFound, "WEBLINK_NOT_FOUND", "Weblink not found", nil)
		return
	}

	baseURL, err := url.Parse(targetLink.URL)
	if err != nil || (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" {
		writeError(w, http.StatusBadRequest, "INVALID_WEBLINK_URL", "Invalid weblink target URL", nil)
		return
	}

	targetURL := *baseURL
	basePath := strings.TrimRight(baseURL.Path, "/")
	if rest != "" {
		targetURL.Path = basePath + "/" + strings.TrimLeft(rest, "/")
	} else if baseURL.Path == "" {
		targetURL.Path = "/"
	}
	if r.URL.RawQuery != "" {
		targetURL.RawQuery = r.URL.RawQuery
	} else if rest != "" {
		targetURL.RawQuery = ""
	}

	const maxProxyReqBody = 16 * 1024 * 1024
	var reqBody []byte
	if r.Body != nil {
		reqBody, err = io.ReadAll(io.LimitReader(r.Body, maxProxyReqBody+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error(), nil)
			return
		}
		if len(reqBody) > maxProxyReqBody {
			writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Request body exceeds 16 MB limit", nil)
			return
		}
	}

	fwdHeaders := make(map[string][]string)
	for k, vals := range r.Header {
		if isHopByHopHTTPHeader(k) {
			continue
		}
		if strings.EqualFold(k, "Cookie") {
			filtered := stripSessionCookieHeader(vals)
			if len(filtered) > 0 {
				fwdHeaders[k] = filtered
			}
			continue
		}
		fwdHeaders[k] = append([]string(nil), vals...)
	}

	proxyPrefix := "/api/v1/stacks/" + url.PathEscape(st.ID) + "/links/" + url.PathEscape(linkID) + "/proxy"
	headSent := false
	flusher, _ := w.(http.Flusher)

	err = s.agents.ProxyHTTPToAgent(
		r.Context(),
		st.AgentID,
		protocol.AgentHTTPRequestPayload{
			Method:    r.Method,
			TargetURL: targetURL.String(),
			Headers:   fwdHeaders,
			Body:      reqBody,
		},
		func(head protocol.AgentHTTPHeadPayload) error {
			headSent = true
			for k, vals := range head.Headers {
				if isHopByHopHTTPHeader(k) || strings.EqualFold(k, "Content-Length") {
					continue
				}
				if strings.EqualFold(k, "Location") && len(vals) > 0 {
					loc := vals[0]
					if strings.HasPrefix(loc, "/") {
						loc = proxyPrefix + loc
					} else if lu, lErr := url.Parse(loc); lErr == nil && lu.Scheme == baseURL.Scheme && lu.Host == baseURL.Host {
						rewritten := proxyPrefix + "/" + strings.TrimLeft(lu.Path, "/")
						if lu.RawQuery != "" {
							rewritten += "?" + lu.RawQuery
						}
						loc = rewritten
					}
					w.Header().Set("Location", loc)
					continue
				}
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(head.StatusCode)
			return nil
		},
		func(chunk []byte) error {
			if _, wErr := w.Write(chunk); wErr != nil {
				return wErr
			}
			if flusher != nil {
				flusher.Flush()
			}
			return nil
		},
	)
	if err != nil && !headSent {
		writeError(w, http.StatusBadGateway, "PROXY_TUNNEL_FAILED", err.Error(), nil)
	}
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if s.uiFS == nil {
		http.NotFound(w, r)
		return
	}
	clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if clean == "" || clean == "." {
		clean = "index.html"
	}
	if _, err := fs.Stat(s.uiFS, clean); err != nil {
		clean = "index.html"
	}
	data, err := fs.ReadFile(s.uiFS, clean)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.HasSuffix(clean, ".html"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case strings.HasSuffix(clean, ".js"):
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	case strings.HasSuffix(clean, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(clean, ".svg"):
		w.Header().Set("Content-Type", "image/svg+xml")
	case strings.HasSuffix(clean, ".png"):
		w.Header().Set("Content-Type", "image/png")
	case strings.HasSuffix(clean, ".ico"):
		w.Header().Set("Content-Type", "image/x-icon")
	case strings.HasSuffix(clean, ".webmanifest"):
		w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	case strings.HasSuffix(clean, ".json"):
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
