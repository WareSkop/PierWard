package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"pierward/internal/logging"
	"pierward/internal/proxy"
	"pierward/internal/updater"
)

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func defaultProxyID() string {
	h, err := os.Hostname()
	if err != nil || strings.TrimSpace(h) == "" {
		return "proxy-relay"
	}
	return "proxy-" + strings.ToLower(strings.TrimSpace(h))
}

func main() {
	updater.CleanupOldBinary("")
	if len(os.Args) > 1 && os.Args[1] == "service" {
		if err := handleServiceSubcommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "service command error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	var (
		hubURL      = flag.String("hub-url", envOr("PIERWARD_HUB_URL", ""), "Hub Proxy WebSocket URL (e.g. wss://hub.example.org/api/v1/proxy/ws)")
		token       = flag.String("token", envOr("PIERWARD_TOKEN", envOr("PIERWARD_ENROLL_TOKEN", "")), "Proxy authentication or enrollment token")
		proxyID     = flag.String("proxy-id", envOr("PIERWARD_PROXY_ID", defaultProxyID()), "Unique Proxy-Agent ID")
		proxyName   = flag.String("proxy-name", envOr("PIERWARD_PROXY_NAME", ""), "Human-readable Proxy name")
		listenAddr  = flag.String("listen", envOr("PIERWARD_LISTEN", ":8443"), "Downstream Agent WebSocket listen address")
		tlsCertFile = flag.String("tls-cert", envOr("PIERWARD_TLS_CERT", ""), "Optional TLS certificate file for downstream agents")
		tlsKeyFile  = flag.String("tls-key", envOr("PIERWARD_TLS_KEY", ""), "Optional TLS private key file for downstream agents")
		dataDir     = flag.String("data-dir", envOr("PIERWARD_DATA_DIR", ""), "Local directory for logs/state")
		logLevel    = flag.String("log-level", envOr("PIERWARD_LOG_LEVEL", "info"), "Log level (debug, info, warn, error)")
		logFile     = flag.String("log-file", envOr("PIERWARD_LOG_FILE", ""), "Log file path (default <data-dir>/proxy.log, 'none' to disable)")
		logFormat   = flag.String("log-format", envOr("PIERWARD_LOG_FORMAT", "text"), "Log format (text, json)")
	)
	flag.Parse()

	dDir := strings.TrimSpace(*dataDir)
	if dDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dDir = filepath.Join(home, ".local", "share", "pierward", "proxy")
		} else {
			dDir = "."
		}
	}
	_ = os.MkdirAll(dDir, 0o750)

	resolvedLogFile := strings.TrimSpace(*logFile)
	if resolvedLogFile == "" {
		resolvedLogFile = filepath.Join(dDir, "proxy.log")
	}

	logger, err := logging.Setup(logging.Config{
		Level:     *logLevel,
		Format:    *logFormat,
		FilePath:  resolvedLogFile,
		Component: "proxy",
	})
	if err != nil {
		slog.Error("init logger failed", "error", err)
		os.Exit(1)
	}
	defer logger.Close()
	log := logger.Slog()

	if strings.TrimSpace(*hubURL) == "" || strings.TrimSpace(*token) == "" {
		log.Error("hub-url and token are required")
		os.Exit(1)
	}

	cfg := proxy.Config{
		ProxyID:     *proxyID,
		Name:        *proxyName,
		HubURL:      *hubURL,
		Token:       *token,
		ListenAddr:  *listenAddr,
		TLSCertFile: *tlsCertFile,
		TLSKeyFile:  *tlsKeyFile,
		Logger:      log,
	}

	runFn := func(ctx context.Context) error {
		p, err := proxy.New(cfg)
		if err != nil {
			return err
		}
		log.Info("PierWard Proxy-Agent starting", "proxy_id", cfg.ProxyID, "listen", cfg.ListenAddr, "hub_url", cfg.HubURL)
		return p.Run(ctx)
	}

	if handled, sErr := runAsWindowsServiceIfNeeded(runFn); handled {
		if sErr != nil {
			log.Error("windows service exited with error", "error", sErr)
			os.Exit(1)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := runFn(ctx); err != nil && ctx.Err() == nil {
		log.Error("proxy exited with error", "error", err)
		os.Exit(1)
	}
}
