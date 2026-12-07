package main

import (
	"context"
	"flag"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"pierward/internal/agent"
	"pierward/internal/gitstore"
	"pierward/internal/hub"
	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/runtime"
	"pierward/web"
)

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return false
	}
	b, err := strconv.ParseBool(v)
	return err == nil && b
}

func envInt64(key string, fallback int64) int64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func main() {
	var (
		listenAddr  = flag.String("listen", envOr("PIERWARD_LISTEN", ":8090"), "HTTP/WSS listen address")
		dataDir     = flag.String("data-dir", envOr("PIERWARD_DATA_DIR", "./data"), "Hub data directory (SQLite DB, local stacks)")
		publicURL   = flag.String("public-url", envOr("PIERWARD_PUBLIC_URL", ""), "Public Hub URL for agent enrollment commands")
		agentImage  = flag.String("agent-image", envOr("PIERWARD_AGENT_IMAGE", "ghcr.io/pierward/pierward-agent:latest"), "Container image reference for agent enrollment snippets")
		standalone  = flag.Bool("standalone", envBool("PIERWARD_STANDALONE"), "Run an embedded local Agent in-process")
		stacksDir   = flag.String("stacks-dir", envOr("PIERWARD_STACKS_DIR", ""), "Stacks directory for standalone agent (defaults to <data-dir>/stacks)")
		socketPath  = flag.String("socket", envOr("PIERWARD_SOCKET", ""), "Explicit Docker/Podman socket path for standalone mode")
		mockRuntime  = flag.Bool("mock-runtime", envBool("PIERWARD_MOCK_RUNTIME"), "Use mock container runtime in standalone mode (for dev/testing without Docker/Podman)")
		maxImgMB     = flag.Int64("max-image-upload-mb", envInt64("PIERWARD_MAX_IMAGE_UPLOAD_MB", 10240), "Maximum offline image upload size in MiB")
		regProxyMode = flag.String("registry-proxy-mode", envOr("PIERWARD_REGISTRY_PROXY_MODE", "agent-only"), "Built-in OCI /v2/ pull-through proxy mode (agent-only, auth, open, off)")
		logLevel     = flag.String("log-level", envOr("PIERWARD_LOG_LEVEL", "info"), "Log level (debug, info, warn, error)")
		logFile      = flag.String("log-file", envOr("PIERWARD_LOG_FILE", ""), "Log file path (default <data-dir>/hub.log, 'none' to disable)")
		logFormat    = flag.String("log-format", envOr("PIERWARD_LOG_FORMAT", "text"), "Log format (text, json)")
		promEnabled  = flag.Bool("prometheus", envBool("PIERWARD_PROMETHEUS"), "Expose Prometheus /metrics endpoint")
		promToken    = flag.String("prometheus-token", envOr("PIERWARD_PROMETHEUS_TOKEN", ""), "Optional Bearer token for Prometheus /metrics")
		otlpLogsURL  = flag.String("otlp-logs-url", envOr("PIERWARD_OTLP_LOGS_URL", ""), "Optional OTLP/HTTP JSON logs forwarding URL")
		otlpMetricsU = flag.String("otlp-metrics-url", envOr("PIERWARD_OTLP_METRICS_URL", ""), "Optional OTLP/HTTP JSON metrics forwarding URL")
	)
	flag.Parse()

	if err := os.MkdirAll(*dataDir, 0o750); err != nil {
		slog.Error("create data-dir failed", "error", err)
		os.Exit(1)
	}

	resolvedLogFile := strings.TrimSpace(*logFile)
	if resolvedLogFile == "" {
		resolvedLogFile = filepath.Join(*dataDir, "hub.log")
	}
	logger, err := logging.Setup(logging.Config{
		Level:     *logLevel,
		Format:    *logFormat,
		FilePath:  resolvedLogFile,
		Component: "hub",
	})
	if err != nil {
		slog.Error("init logger failed", "error", err)
		os.Exit(1)
	}
	defer logger.Close()
	log := logger.Slog()

	store, err := hub.OpenStore(filepath.Join(*dataDir, "pierward.db"))
	if err != nil {
		log.Error("open store failed", "error", err)
		os.Exit(1)
	}
	defer store.Close()

	keyStore, err := gitstore.NewKeyStore(filepath.Join(*dataDir, "age.key"))
	if err != nil {
		log.Warn("load persisted age key failed, continuing unlocked-empty", "error", err)
		keyStore, _ = gitstore.NewKeyStore("")
	}
	gitEngine := gitstore.NewEngine(gitstore.Config{
		RepoDir: filepath.Join(*dataDir, "git-repo"),
	})

	mgr := hub.NewAgentManager(store)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *standalone {
		sDir := *stacksDir
		if sDir == "" {
			sDir = filepath.Join(*dataDir, "stacks")
		}
		adapter, err := buildStandaloneAdapter(*mockRuntime, *socketPath, sDir)
		if err != nil {
			log.Error("init standalone runtime failed", "error", err)
			os.Exit(1)
		}
		hubTr, agentTr := protocol.NewPipePair(128)
		localAgentID := "local-agent"
		hostname, _ := os.Hostname()
		if hostname == "" {
			hostname = "local-host"
		}
		deployMode, containerID := agent.DetectDeployMode()

		logging.SafeGo(log, "standalone-hub-attach", func() {
			if aErr := mgr.AttachTransport(ctx, localAgentID, hostname, "", hubTr); aErr != nil && ctx.Err() == nil {
				log.Warn("standalone hub transport ended", "error", aErr)
			}
		})
		ag := agent.New(agent.Config{
			AgentID:           localAgentID,
			AgentName:         hostname,
			DeployMode:        deployMode,
			ContainerID:       containerID,
			StacksDir:         sDir,
			Adapter:           adapter,
			TelemetryInterval: 15 * time.Second,
		})
		logging.SafeGo(log, "standalone-agent-run", func() {
			if aErr := ag.RunWithTransport(ctx, agentTr); aErr != nil && ctx.Err() == nil {
				log.Warn("standalone agent stopped", "error", aErr)
			}
		})
	}

	uiFS, err := fs.Sub(web.DistFS, "dist")
	if err != nil {
		log.Error("mount embedded ui failed", "error", err)
		os.Exit(1)
	}

	srvObj, handler := hub.NewServerComponents(hub.ServerConfig{
		PublicHubURL:        *publicURL,
		AgentImage:          *agentImage,
		DataDir:             *dataDir,
		KeyStore:            keyStore,
		GitEngine:           gitEngine,
		MaxImageUploadBytes: *maxImgMB * 1024 * 1024,
		RegistryProxyMode:   *regProxyMode,
		PrometheusEnabled:   *promEnabled,
		PrometheusToken:     *promToken,
		OTLPLogsURL:         *otlpLogsURL,
		OTLPMetricsURL:      *otlpMetricsU,
		Logger:              log,
	}, store, mgr, uiFS)
	srvObj.StartBackupScheduler(ctx)
	srvObj.StartUpdateScheduler(ctx)
	srvObj.StartTelemetryMaintenance(ctx)
	srv := &http.Server{
		Addr:              *listenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	logging.SafeGo(log, "http-server", func() {
		log.Info("PierWard Hub listening",
			"addr", *listenAddr,
			"standalone", *standalone,
			"mock", *mockRuntime,
			"log_level", logger.Level(),
			"log_file", resolvedLogFile,
		)
		if sErr := srv.ListenAndServe(); sErr != nil && sErr != http.ErrServerClosed {
			log.Error("http server error", "error", sErr)
			stop()
		}
	})

	<-ctx.Done()
	log.Info("shutting down PierWard Hub")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

func buildStandaloneAdapter(mock bool, explicitSocket, stacksDir string) (runtime.RuntimeAdapter, error) {
	if mock {
		return runtime.NewMockAdapter(), nil
	}
	kind, sock, rootless, err := runtime.DiscoverSocket(explicitSocket)
	if err != nil {
		return nil, err
	}
	return runtime.NewLocalAdapter(kind, sock, rootless, stacksDir)
}
