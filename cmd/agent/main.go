package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"pierward/internal/agent"
	"pierward/internal/logging"
	"pierward/internal/runtime"
	"pierward/internal/updater"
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

func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}

func defaultTokenFromEnv() string {
	if v := strings.TrimSpace(os.Getenv("PIERWARD_TOKEN")); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("PIERWARD_ENROLL_TOKEN"))
}

func main() {
	updater.CleanupOldBinary("")
	if len(os.Args) > 1 && os.Args[1] == "self-update-container" {
		if err := runSelfUpdateContainerSubcommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "self-update-container failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	var (
		hubURL      = flag.String("hub-url", envOr("PIERWARD_HUB_URL", ""), "WebSocket URL of PierWard Hub (e.g. wss://hub.lan:8090/api/v1/agent/ws)")
		token       = flag.String("token", defaultTokenFromEnv(), "Agent or enrollment token")
		agentID     = flag.String("agent-id", envOr("PIERWARD_AGENT_ID", ""), "Unique agent ID")
		agentName   = flag.String("agent-name", envOr("PIERWARD_AGENT_NAME", ""), "Human-readable agent name")
		dataDir     = flag.String("data-dir", envOr("PIERWARD_DATA_DIR", ""), "Local directory for persistent agent state")
		socketPath  = flag.String("socket", envOr("PIERWARD_SOCKET", ""), "Explicit Docker/Podman socket path")
		stacksDir   = flag.String("stacks-dir", envOr("PIERWARD_STACKS_DIR", ""), "Local directory for compose stacks")
		mockRuntime = flag.Bool("mock-runtime", envBool("PIERWARD_MOCK_RUNTIME"), "Use mock runtime (for testing)")
		logLevel          = flag.String("log-level", envOr("PIERWARD_LOG_LEVEL", "info"), "Log level (debug, info, warn, error)")
		logFile           = flag.String("log-file", envOr("PIERWARD_LOG_FILE", ""), "Log file path (default <data-dir>/agent.log, 'none' to disable)")
		logFormat         = flag.String("log-format", envOr("PIERWARD_LOG_FORMAT", "text"), "Log format (text, json)")
		telemetryInterval = flag.Duration("telemetry-interval", envDuration("PIERWARD_TELEMETRY_INTERVAL", 15*time.Second), "Host/container metrics push interval (0 to disable)")
	)
	flag.Parse()

	dDir := strings.TrimSpace(*dataDir)
	if dDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dDir = filepath.Join(home, ".local", "share", "pierward", "agent")
		} else {
			dDir = "/var/lib/pierward/agent"
		}
	}

	resolvedLogFile := strings.TrimSpace(*logFile)
	if resolvedLogFile == "" {
		resolvedLogFile = filepath.Join(dDir, "agent.log")
	}
	logger, err := logging.Setup(logging.Config{
		Level:     *logLevel,
		Format:    *logFormat,
		FilePath:  resolvedLogFile,
		Component: "agent",
	})
	if err != nil {
		slog.Error("init logger failed", "error", err)
		os.Exit(1)
	}
	defer logger.Close()
	log := logger.Slog()

	st, err := agent.LoadState(dDir)
	if err != nil {
		log.Warn("could not load persisted agent state", "path", agent.StateFilePath(dDir), "error", err)
		st = &agent.State{}
	}

	finalHubURL := strings.TrimSpace(*hubURL)
	if st.HubURLConfigured && strings.TrimSpace(st.HubURL) != "" {
		finalHubURL = strings.TrimSpace(st.HubURL)
		log.Info("loaded UI-configured upstream hub URL", "hub_url", finalHubURL)
	} else if finalHubURL == "" {
		finalHubURL = st.HubURL
	}
	finalAgentID := strings.TrimSpace(*agentID)
	if st.HubURLConfigured && strings.TrimSpace(st.AgentID) != "" {
		finalAgentID = strings.TrimSpace(st.AgentID)
	} else if finalAgentID == "" {
		finalAgentID = st.AgentID
	}
	finalAgentName := strings.TrimSpace(*agentName)
	if st.HubURLConfigured && strings.TrimSpace(st.AgentName) != "" {
		finalAgentName = strings.TrimSpace(st.AgentName)
	} else if finalAgentName == "" {
		finalAgentName = st.AgentName
	}

	finalToken := strings.TrimSpace(*token)
	if st.AgentToken != "" && (finalAgentID == "" || st.AgentID == finalAgentID) {
		finalToken = st.AgentToken
		log.Info("loaded persistent agent token", "path", agent.StateFilePath(dDir))
	}

	if finalHubURL == "" || finalToken == "" || finalAgentID == "" {
		log.Error("missing required parameters: --hub-url, --token (or persisted state), and --agent-id are required")
		os.Exit(1)
	}

	sDir := strings.TrimSpace(*stacksDir)
	if sDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			sDir = filepath.Join(home, ".local", "share", "pierward", "stacks")
		} else {
			sDir = "/opt/pierward/stacks"
		}
	}

	var rAdapter runtime.RuntimeAdapter
	if *mockRuntime {
		rAdapter = runtime.NewMockAdapter()
	} else {
		kind, sock, rootless, err := runtime.DiscoverSocket(*socketPath)
		if err != nil {
			log.Error("discover container socket failed", "error", err)
			os.Exit(1)
		}
		rAdapter, err = runtime.NewLocalAdapter(kind, sock, rootless, sDir)
		if err != nil {
			log.Error("init runtime adapter failed", "error", err)
			os.Exit(1)
		}
	}

	deployMode, containerID := agent.DetectDeployMode()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ag := agent.New(agent.Config{
		AgentID:          finalAgentID,
		AgentName:        finalAgentName,
		AgentDescription: st.AgentDescription,
		DeployMode:       deployMode,
		ContainerID:      containerID,
		HubURL:           finalHubURL,
		HubURLConfigured: st.HubURLConfigured,
		Token:            finalToken,
		StacksDir:         sDir,
		DataDir:           dDir,
		Adapter:           rAdapter,
		TelemetryInterval: *telemetryInterval,
		OnTokenUpdated: func(newTok string) {
			curSt, _ := agent.LoadState(dDir)
			saveURL := finalHubURL
			saveConfigured := st.HubURLConfigured
			if curSt != nil && strings.TrimSpace(curSt.HubURL) != "" && curSt.HubURLConfigured {
				saveURL = curSt.HubURL
				saveConfigured = true
			}
			if sErr := agent.SaveState(dDir, agent.State{
				AgentID:          finalAgentID,
				AgentName:        finalAgentName,
				HubURL:           saveURL,
				HubURLConfigured: saveConfigured,
				AgentToken:       newTok,
			}); sErr != nil {
				log.Error("failed to persist agent token", "path", agent.StateFilePath(dDir), "error", sErr)
				return
			}
			log.Info("enrollment exchanged and persistent token saved", "path", agent.StateFilePath(dDir), "mode", "0600")
		},
	})

	log.Info("PierWard Agent starting",
		"agent_id", finalAgentID,
		"deploy_mode", deployMode,
		"hub_url", finalHubURL,
		"log_level", logger.Level(),
		"log_file", resolvedLogFile,
	)
	if err := ag.Run(ctx); err != nil && ctx.Err() == nil {
		log.Error("agent exited with error", "error", err)
		os.Exit(1)
	}
}

func runSelfUpdateContainerSubcommand(args []string) error {
	fs := flag.NewFlagSet("self-update-container", flag.ContinueOnError)
	targetCID := fs.String("target-container", "", "Running agent container ID or name")
	newImage := fs.String("new-image", "", "Target agent image reference")
	targetVer := fs.String("target-version", "", "Target agent version")
	dataDir := fs.String("data-dir", "/data", "Shared agent /data volume path")
	timeoutSec := fs.Int("timeout", 60, "Readiness verification timeout in seconds")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ops, err := updater.DetectCLIContainerOps()
	if err != nil {
		return err
	}
	res, err := updater.RunContainerSelfUpdate(context.Background(), ops, updater.ContainerSelfUpdateOptions{
		TargetContainer: *targetCID,
		NewImage:        *newImage,
		TargetVersion:   *targetVer,
		DataDir:         *dataDir,
		Timeout:         time.Duration(*timeoutSec) * time.Second,
	})
	fmt.Printf("status=%s old=%s new=%s msg=%s\n", res.Status, res.OldContainerID, res.NewContainerID, res.Message)
	return err
}
