package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"pierward/internal/backup"
	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/runtime"
	"pierward/internal/telemetry"
	"pierward/internal/updater"
	"pierward/internal/version"

	"github.com/gorilla/websocket"
)

var AgentVersion = version.Version

type Config struct {
	AgentID            string
	AgentName          string
	AgentDescription   string
	DeployMode         string
	ContainerID        string
	HubURL             string
	HubURLConfigured   bool
	Token              string
	StacksDir          string
	DataDir            string
	Adapter            runtime.RuntimeAdapter
	BackupRunner       *backup.ResticRunner
	RegistryClient     *updater.RegistryClient
	HealthPollInterval  time.Duration
	TelemetryInterval   time.Duration
	LogDiscoverInterval time.Duration
	LogFlushInterval    time.Duration
	OfflineBufferBytes  int
	ProcRoot           string
	// OnTokenUpdated is called if an enrollment token is exchanged for a persistent agent token.
	OnTokenUpdated func(newToken string)
	// OnUpstreamUpdated is called after an upstream Hub/Proxy switch commits.
	OnUpstreamUpdated func(newURL, newToken string)
	// SelfUpdateLauncher optionally overrides container/binary self-update execution in tests.
	SelfUpdateLauncher func(ctx context.Context, payload protocol.AgentSelfUpdatePayload) (protocol.AgentSelfUpdateResult, error)
	// OnRestartRequested optionally overrides process restart after binary self-update in tests.
	OnRestartRequested func()
}

type pendingUpstreamSwitch struct {
	previousURL   string
	previousToken string
	targetURL     string
	targetToken   string
	deadline      time.Time
	timeoutSec    int
	lastErr       string
	stacks        []protocol.MigratedStackPayload
}

type upstreamFallbackReport struct {
	targetURL string
	message   string
	failedAt  string
}

type Agent struct {
	cfg             Config
	RingBuffer      *telemetry.RingBuffer
	imageUploads    *imageUploadManager
	backupTransfers *backupTransferManager
	volumeFiles     *volumeFileManager

	mu               sync.Mutex
	streams          map[string]context.CancelFunc
	dispMu           sync.RWMutex
	activeDisp       *protocol.Dispatcher
	statMu           sync.Mutex
	prevProcStat     *telemetry.ProcStatSample
	token            string
	tokenMu          sync.RWMutex
	upstreamMu       sync.Mutex
	agentID          string
	agentName        string
	agentDescription string
	preserveName     bool
	hubURL           string
	hubURLConfigured bool
	sessionCancel    context.CancelFunc
	sessionTr        protocol.Transport
	pendingSwitch    *pendingUpstreamSwitch
	fallbackReport   *upstreamFallbackReport
	pendingStacks    []protocol.MigratedStackPayload
	localIP          string
	standalone       bool
}

func New(cfg Config) *Agent {
	if cfg.AgentName == "" {
		if h, err := os.Hostname(); err == nil {
			cfg.AgentName = h
		} else {
			cfg.AgentName = cfg.AgentID
		}
	}
	if cfg.BackupRunner == nil {
		cfg.BackupRunner = backup.NewResticRunner("")
	}
	if cfg.RegistryClient == nil {
		cfg.RegistryClient = updater.NewRegistryClient()
	}
	return &Agent{
		cfg:              cfg,
		RingBuffer:       telemetry.NewRingBuffer(cfg.OfflineBufferBytes),
		imageUploads:     newImageUploadManager(cfg.Adapter),
		backupTransfers:  newBackupTransferManager(),
		volumeFiles:      newVolumeFileManager(),
		streams:          make(map[string]context.CancelFunc),
		token:            cfg.Token,
		agentID:          strings.TrimSpace(cfg.AgentID),
		agentName:        strings.TrimSpace(cfg.AgentName),
		agentDescription: strings.TrimSpace(cfg.AgentDescription),
		preserveName:     cfg.HubURLConfigured,
		hubURL:           strings.TrimSpace(cfg.HubURL),
		hubURLConfigured: cfg.HubURLConfigured,
	}
}

func (a *Agent) currentAgentID() string {
	a.upstreamMu.Lock()
	defer a.upstreamMu.Unlock()
	if a.agentID != "" {
		return a.agentID
	}
	return a.cfg.AgentID
}

func (a *Agent) currentAgentName() string {
	a.upstreamMu.Lock()
	defer a.upstreamMu.Unlock()
	if a.agentName != "" {
		return a.agentName
	}
	return a.cfg.AgentName
}

func (a *Agent) currentAgentDescription() string {
	a.upstreamMu.Lock()
	defer a.upstreamMu.Unlock()
	return a.agentDescription
}

func (a *Agent) shouldPreserveName() bool {
	a.upstreamMu.Lock()
	defer a.upstreamMu.Unlock()
	return a.preserveName
}

func (a *Agent) currentHubURL() string {
	a.upstreamMu.Lock()
	defer a.upstreamMu.Unlock()
	return a.hubURL
}

func (a *Agent) currentToken() string {
	a.tokenMu.RLock()
	defer a.tokenMu.RUnlock()
	return a.token
}

func formatDialError(resp *http.Response, err error) string {
	if resp != nil {
		msg := fmt.Sprintf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			msg += " — provide a valid enrollment token from the target Hub"
		}
		return msg
	}
	if err == nil {
		return "unknown dial error"
	}
	return err.Error()
}

func isTimeoutLikeError(errStr string) bool {
	lower := strings.ToLower(errStr)
	return strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "deadline exceeded") ||
		strings.Contains(lower, "timed out")
}

func (a *Agent) setSessionCancel(cancel context.CancelFunc) {
	a.upstreamMu.Lock()
	a.sessionCancel = cancel
	a.upstreamMu.Unlock()
}

func (a *Agent) setSessionTransport(tr protocol.Transport) {
	a.upstreamMu.Lock()
	a.sessionTr = tr
	a.upstreamMu.Unlock()
}

func (a *Agent) cancelActiveSession() {
	a.upstreamMu.Lock()
	cancel := a.sessionCancel
	tr := a.sessionTr
	a.upstreamMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if tr != nil {
		_ = tr.Close()
	}
}

func (a *Agent) persistState(hubURL string, configured bool, tok string) {
	if strings.TrimSpace(a.cfg.DataDir) == "" {
		return
	}
	_ = SaveState(a.cfg.DataDir, State{
		AgentID:          a.currentAgentID(),
		AgentName:        a.currentAgentName(),
		AgentDescription: a.currentAgentDescription(),
		HubURL:           hubURL,
		HubURLConfigured: configured,
		AgentToken:       tok,
	})
}

// Run connects to the Hub via WebSocket with exponential backoff + jitter until ctx is canceled.
func (a *Agent) Run(ctx context.Context) error {
	backoff := 1 * time.Second
	const maxBackoff = 60 * time.Second

	for {
		a.upstreamMu.Lock()
		pending := a.pendingSwitch
		if pending != nil && !time.Now().Before(pending.deadline) {
			reason := strings.TrimSpace(pending.lastErr)
			if reason == "" {
				reason = "connection timed out"
			}
			a.hubURL = pending.previousURL
			a.tokenMu.Lock()
			a.token = pending.previousToken
			a.tokenMu.Unlock()
			a.fallbackReport = &upstreamFallbackReport{
				targetURL: protocol.SanitizeUpstreamURL(pending.targetURL),
				message:   fmt.Sprintf("Target Hub/Proxy %s was unreachable within %ds; rolled back to previous Hub (%s)", protocol.SanitizeUpstreamURL(pending.targetURL), pending.timeoutSec, reason),
				failedAt:  time.Now().UTC().Format(time.RFC3339),
			}
			a.pendingSwitch = nil
			pending = nil
			backoff = 1 * time.Second
			slog.Warn("upstream switch timed out; rolled back to previous hub", "hub_url", a.hubURL, "error", reason)
		}
		a.upstreamMu.Unlock()

		sessCtx, sessCancel := context.WithCancel(ctx)
		a.setSessionCancel(sessCancel)
		err := a.connectOnce(sessCtx)
		sessCancel()
		a.setSessionCancel(nil)

		if ctx.Err() != nil {
			return ctx.Err()
		}

		// If the session was canceled intentionally to trigger an immediate upstream switch, reconnect without delay.
		a.upstreamMu.Lock()
		activePending := a.pendingSwitch
		if activePending != nil && err != nil {
			errStr := err.Error()
			if activePending.lastErr == "" || !isTimeoutLikeError(errStr) || isTimeoutLikeError(activePending.lastErr) {
				activePending.lastErr = errStr
			}
		}
		a.upstreamMu.Unlock()

		if err != nil {
			if activePending != nil && (errors.Is(err, context.Canceled) || sessCtx.Err() != nil) {
				backoff = 1 * time.Second
				continue
			}
			waitBackoff := backoff
			if activePending != nil && waitBackoff > 2*time.Second {
				waitBackoff = 2 * time.Second
			}
			jitter := time.Duration(float64(waitBackoff) * (0.8 + rand.Float64()*0.4))
			if activePending != nil {
				rem := time.Until(activePending.deadline)
				if rem <= 0 {
					continue
				}
				if jitter > rem {
					jitter = rem + 10*time.Millisecond
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(jitter):
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}
		backoff = 1 * time.Second
	}
}

func (a *Agent) connectOnce(ctx context.Context) error {
	targetURL := a.currentHubURL()
	tok := a.currentToken()
	dialTimeout := 10 * time.Second

	a.upstreamMu.Lock()
	if a.pendingSwitch != nil {
		targetURL = a.pendingSwitch.targetURL
		if a.pendingSwitch.targetToken != "" {
			tok = a.pendingSwitch.targetToken
		}
		rem := time.Until(a.pendingSwitch.deadline)
		if rem < 500*time.Millisecond {
			a.upstreamMu.Unlock()
			return errors.New("upstream switch deadline exceeded")
		}
		if rem < dialTimeout {
			dialTimeout = rem
		}
	}
	a.upstreamMu.Unlock()

	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+tok)
	headers.Set("X-PierWard-Agent-ID", a.currentAgentID())
	headers.Set("X-PierWard-Protocol-Version", "1")

	dialer := websocket.Dialer{HandshakeTimeout: dialTimeout}
	dialCtx, dialCancel := context.WithTimeout(ctx, dialTimeout)
	conn, resp, err := dialer.DialContext(dialCtx, targetURL, headers)
	dialCancel()
	if err != nil {
		return fmt.Errorf("dial hub ws: %s", formatDialError(resp, err))
	}
	a.setLocalIP(extractLocalConnIP(conn.LocalAddr()))
	tr := protocol.NewWSTransport(conn)
	a.setSessionTransport(tr)
	defer func() {
		a.setSessionTransport(nil)
		_ = tr.Close()
	}()
	return a.RunWithTransport(ctx, tr)
}

func (a *Agent) setLocalIP(ip string) {
	a.mu.Lock()
	a.localIP = ip
	a.mu.Unlock()
}

func (a *Agent) getLocalIP() string {
	a.mu.Lock()
	ip := a.localIP
	a.mu.Unlock()
	return ip
}

func isDockerOrVirtualInterface(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, prefix := range []string{
		"lo", "docker", "br-", "veth", "cni", "podman", "flannel", "cali", "virbr", "lxcbr", "kube",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func isIPOnVirtualInterface(ip net.IP) bool {
	if ip == nil {
		return false
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, ifc := range ifaces {
		if !isDockerOrVirtualInterface(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ifIP net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ifIP = v.IP
			case *net.IPAddr:
				ifIP = v.IP
			}
			if ifIP != nil && ifIP.Equal(ip) {
				return true
			}
		}
	}
	return false
}

func extractLocalConnIP(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	var ip net.IP
	if ta, ok := addr.(*net.TCPAddr); ok {
		ip = ta.IP
	} else if ua, ok := addr.(*net.UDPAddr); ok {
		ip = ua.IP
	} else {
		host, _, err := net.SplitHostPort(addr.String())
		if err != nil {
			host = addr.String()
		}
		ip = net.ParseIP(strings.TrimSpace(host))
	}
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return ""
	}
	if isIPOnVirtualInterface(ip) {
		return ""
	}
	return ip.String()
}

func detectPrimaryHostIP() string {
	conn, err := net.DialTimeout("udp4", "1.1.1.1:80", 500*time.Millisecond)
	if err == nil {
		ip := extractLocalConnIP(conn.LocalAddr())
		_ = conn.Close()
		if ip != "" {
			return ip
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isDockerOrVirtualInterface(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || v4.IsUnspecified() {
				continue
			}
			return v4.String()
		}
	}
	return ""
}

// RunWithTransport runs the Agent protocol loop over any Transport (WebSocket or PipeTransport).
func (a *Agent) RunWithTransport(ctx context.Context, tr protocol.Transport) error {
	disp := protocol.NewDispatcher(a.currentAgentID(), tr)
	a.registerHandlers(ctx, disp)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer a.stopAllStreams()
	defer func() {
		if a.imageUploads != nil {
			a.imageUploads.AbortAll()
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		errCh <- disp.Run(runCtx)
	}()

	info, err := a.cfg.Adapter.Info(runCtx)
	if err != nil {
		return fmt.Errorf("query runtime info: %w", err)
	}

	resticVer, _ := a.cfg.BackupRunner.Version(runCtx)

	hostname := strings.TrimSpace(info.Hostname)
	if hostname == "" {
		if h, hErr := os.Hostname(); hErr == nil {
			hostname = strings.TrimSpace(h)
		}
	}
	ipAddr := a.getLocalIP()
	if ipAddr == "" {
		ipAddr = detectPrimaryHostIP()
	}

	a.upstreamMu.Lock()
	activeHubURL := a.hubURL
	if a.pendingSwitch != nil {
		activeHubURL = a.pendingSwitch.targetURL
	}
	fb := a.fallbackReport
	a.upstreamMu.Unlock()

	helloPayload := protocol.AgentHelloPayload{
		AgentName:         a.currentAgentName(),
		AgentDescription:  a.currentAgentDescription(),
		PreserveAgentName: a.shouldPreserveName(),
		AgentVersion:      AgentVersion,
		DeployMode:      a.cfg.DeployMode,
		ContainerID:     a.cfg.ContainerID,
		Hostname:        hostname,
		IPAddress:       ipAddr,
		OS:              info.OS,
		Arch:            info.Arch,
		Runtime:         string(info.Kind),
		RuntimeVersion:  info.Version,
		Rootless:        info.Rootless,
		ComposeProvider: info.ComposeProvider,
		ResticVersion:   resticVer,
		StacksDir:       a.cfg.StacksDir,
		HubURL:          protocol.SanitizeUpstreamURL(activeHubURL),
	}
	if fb != nil {
		helloPayload.UpstreamFallbackError = fb.message
		helloPayload.UpstreamFallbackTarget = fb.targetURL
		helloPayload.UpstreamFallbackAt = fb.failedAt
	}

	var welcome protocol.AgentWelcomePayload
	err = disp.CallRPC(runCtx, "hub", protocol.TypeAgentHello, helloPayload, &welcome)
	if err != nil {
		return fmt.Errorf("agent.hello failed: %w", err)
	}

	var switchedURL, switchedTok string
	var stacksToImport []protocol.MigratedStackPayload
	idChanged := false
	a.upstreamMu.Lock()
	a.fallbackReport = nil
	if wID := strings.TrimSpace(welcome.AgentID); wID != "" && wID != a.agentID {
		a.agentID = wID
		idChanged = true
	}
	if a.pendingSwitch != nil && activeHubURL == a.pendingSwitch.targetURL {
		a.hubURL = a.pendingSwitch.targetURL
		a.hubURLConfigured = true
		nextTok := strings.TrimSpace(welcome.AgentToken)
		if nextTok == "" {
			nextTok = a.pendingSwitch.targetToken
		}
		if nextTok != "" {
			a.tokenMu.Lock()
			a.token = nextTok
			a.tokenMu.Unlock()
		}
		switchedURL = a.hubURL
		switchedTok = a.currentToken()
		stacksToImport = a.pendingSwitch.stacks
		a.pendingSwitch = nil
	} else if len(a.pendingStacks) > 0 && activeHubURL == a.hubURL {
		stacksToImport = a.pendingStacks
		a.pendingStacks = nil
	}
	configured := a.hubURLConfigured
	curURL := a.hubURL
	a.upstreamMu.Unlock()

	if switchedURL != "" {
		a.persistState(switchedURL, true, switchedTok)
		if a.cfg.OnUpstreamUpdated != nil {
			a.cfg.OnUpstreamUpdated(switchedURL, switchedTok)
		}
	} else if welcome.AgentToken != "" {
		a.tokenMu.Lock()
		a.token = welcome.AgentToken
		a.tokenMu.Unlock()
		if a.cfg.OnTokenUpdated != nil {
			a.cfg.OnTokenUpdated(welcome.AgentToken)
		} else {
			a.persistState(curURL, configured, welcome.AgentToken)
		}
	} else if idChanged {
		a.persistState(curURL, configured, a.currentToken())
	}
	// Automatically synchronize PierWard-managed stacks stored on the Agent's disk (plus any explicit migration stacks) to the Hub.
	allStacks := a.collectStacksForSync(stacksToImport, len(stacksToImport) > 0 || configured)
	if len(allStacks) > 0 {
		syncStacks := allStacks
		logging.SafeGo(slog.Default(), "agent-sync-local-stacks", func() {
			impCtx, impCancel := context.WithTimeout(runCtx, 20*time.Second)
			defer impCancel()
			if impErr := disp.CallRPC(impCtx, "hub", protocol.TypeAgentImportStacks, protocol.AgentImportStacksPayload{Stacks: syncStacks}, nil); impErr != nil {
				slog.Debug("local stack sync skipped or failed", "error", impErr)
			}
		})
	}
	if a.cfg.DataDir != "" {
		_ = updater.WriteReadyMarker(a.cfg.DataDir, AgentVersion)
	}

	hbInterval := 15 * time.Second
	if welcome.HeartbeatIntervalMs > 0 {
		hbInterval = time.Duration(welcome.HeartbeatIntervalMs) * time.Millisecond
	}
	ticker := time.NewTicker(hbInterval)
	defer ticker.Stop()

	a.dispMu.Lock()
	a.activeDisp = disp
	a.dispMu.Unlock()
	defer func() {
		a.dispMu.Lock()
		if a.activeDisp == disp {
			a.activeDisp = nil
		}
		a.dispMu.Unlock()
	}()

	logging.SafeGo(slog.Default(), "agent-telemetry-drain", func() {
		a.DrainOfflineBuffer(runCtx)
	})

	if a.cfg.TelemetryInterval > 0 {
		logging.SafeGo(slog.Default(), "agent-telemetry-loop", func() {
			tTicker := time.NewTicker(a.cfg.TelemetryInterval)
			defer tTicker.Stop()
			for {
				select {
				case <-runCtx.Done():
					return
				case <-tTicker.C:
					_ = a.CollectAndSendMetrics(runCtx)
					a.DrainOfflineBuffer(runCtx)
				}
			}
		})
		if a.cfg.Adapter != nil {
			logging.SafeGo(slog.Default(), "agent-log-collector", func() {
				a.runLogCollector(runCtx)
			})
		}
	}

	for {
		select {
		case <-runCtx.Done():
			return runCtx.Err()
		case rErr := <-errCh:
			return rErr
		case <-ticker.C:
			hb, err := protocol.NewEnvelope(a.currentAgentID(), "hub", protocol.TypeAgentHeartbeat, protocol.HeartbeatPayload{
				SentAt:      time.Now().UTC(),
				BufferBytes: a.RingBuffer.UsedBytes(),
			})
			if err == nil {
				if err := disp.Send(runCtx, hb); err != nil {
					return err
				}
			}
		}
	}
}

func (a *Agent) registerHandlers(rootCtx context.Context, disp *protocol.Dispatcher) {
	disp.Handle(protocol.TypeStackList, func(ctx context.Context, _ protocol.Envelope) (any, error) {
		return a.cfg.Adapter.ListStacks(ctx)
	})

	disp.Handle(protocol.TypeStackDeploy, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.StackDeployPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		deployReq := runtime.DeployStackRequest{
			StackName:    p.StackName,
			ComposeYAML:  p.ComposeYAML,
			OverrideYAML: p.OverrideYAML,
			EnvContent:   p.EnvContent,
			PullBeforeUp: p.Pull,
		}
		var (
			res runtime.DeployStackResult
			err error
		)
		if sd, ok := a.cfg.Adapter.(runtime.StreamingDeployer); ok && req.StreamID != "" {
			res, err = sd.DeployStackStream(ctx, deployReq, func(line string) {
				env, eErr := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeStackOutput, protocol.StackOutputPayload{
					StackName: p.StackName,
					Stream:    "compose",
					Line:      line,
					Timestamp: time.Now().UTC(),
				})
				if eErr == nil {
					env.StreamID = req.StreamID
					_ = disp.Send(ctx, env)
				}
			})
		} else {
			res, err = a.cfg.Adapter.DeployStack(ctx, deployReq)
		}
		if err == nil {
			a.markManagedStackOnDisk(p.StackName)
			logging.SafeGo(slog.Default(), "post-deploy-metrics", func() {
				mCtx, cancel := context.WithTimeout(rootCtx, 15*time.Second)
				defer cancel()
				_ = a.CollectAndSendMetrics(mCtx)
			})
		}
		return res, err
	})

	disp.Handle(protocol.TypeStackStop, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.StackStopPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		timeout := time.Duration(p.TimeoutSec) * time.Second
		if sd, ok := a.cfg.Adapter.(runtime.StreamingDeployer); ok && req.StreamID != "" {
			err := sd.StopStackStream(ctx, p.StackName, timeout, func(line string) {
				env, eErr := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeStackOutput, protocol.StackOutputPayload{
					StackName: p.StackName,
					Stream:    "compose",
					Line:      line,
					Timestamp: time.Now().UTC(),
				})
				if eErr == nil {
					env.StreamID = req.StreamID
					_ = disp.Send(ctx, env)
				}
			})
			return map[string]any{"stopped": err == nil}, err
		}
		return map[string]any{"stopped": true}, a.cfg.Adapter.StopStack(ctx, p.StackName, timeout)
	})

	disp.Handle(protocol.TypeStackRemove, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.StackRemovePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return map[string]any{"removed": true}, a.cfg.Adapter.RemoveStack(ctx, p.StackName, p.RemoveVolumes)
	})

	disp.Handle(protocol.TypeStackEffective, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.StackEffectivePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		yml, err := a.cfg.Adapter.RenderEffectiveCompose(ctx, p.StackName)
		if err != nil {
			return nil, err
		}
		return map[string]string{"effective_compose": yml}, nil
	})

	disp.Handle(protocol.TypeContainerList, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ContainerListPayload
		_ = protocol.DecodePayload(req, &p)
		return a.cfg.Adapter.ListContainers(ctx, p.StackName)
	})

	disp.Handle(protocol.TypeContainerAction, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ContainerActionPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, a.cfg.Adapter.ContainerAction(ctx, p.ContainerID, runtime.ContainerAction(p.Action))
	})

	disp.Handle(protocol.TypeContainerInspect, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ContainerInspectPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.cfg.Adapter.InspectContainer(ctx, p.ContainerID)
	})

	disp.Handle(protocol.TypeContainerRename, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ContainerRenamePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		la, ok := a.cfg.Adapter.(runtime.ContainerLifecycleAdapter)
		if !ok {
			return nil, fmt.Errorf("runtime adapter does not support container rename")
		}
		return map[string]any{"ok": true}, la.RenameContainer(ctx, p.ContainerID, p.NewName)
	})

	disp.Handle(protocol.TypeContainerRemove, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ContainerRemovePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		la, ok := a.cfg.Adapter.(runtime.ContainerLifecycleAdapter)
		if !ok {
			return nil, fmt.Errorf("runtime adapter does not support container remove")
		}
		return map[string]any{"ok": true}, la.RemoveContainer(ctx, p.ContainerID, p.Force)
	})

	disp.Handle(protocol.TypeHostPorts, func(ctx context.Context, _ protocol.Envelope) (any, error) {
		return a.cfg.Adapter.UsedHostPorts(ctx)
	})

	disp.Handle(protocol.TypeHostInterfaces, func(ctx context.Context, _ protocol.Envelope) (any, error) {
		return a.cfg.Adapter.ListHostInterfaces(ctx)
	})

	disp.Handle(protocol.TypeNetworkList, func(ctx context.Context, _ protocol.Envelope) (any, error) {
		return a.cfg.Adapter.ListNetworks(ctx)
	})

	disp.Handle(protocol.TypeNetworkEnsure, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.NetworkEnsurePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		err := a.cfg.Adapter.EnsureNetwork(ctx, runtime.NetworkSpec{
			Name:            p.Name,
			Driver:          p.Driver,
			IPvLANMode:      p.IPvLANMode,
			Subnet:          p.Subnet,
			Gateway:         p.Gateway,
			IPRange:         p.IPRange,
			ParentInterface: p.ParentInterface,
			VLANID:          p.VLANID,
			Internal:        p.Internal,
		})
		return map[string]any{"ok": err == nil}, err
	})

	disp.Handle(protocol.TypeNetworkRemove, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.NetworkRemovePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, a.cfg.Adapter.RemoveNetwork(ctx, p.Name)
	})

	disp.Handle(protocol.TypeVolumeList, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeListPayload
		if len(req.Payload) > 0 {
			_ = protocol.DecodePayload(req, &p)
		}
		return a.cfg.Adapter.ListVolumes(ctx, p.StackFilter)
	})

	disp.Handle(protocol.TypeVolumeCreate, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeCreatePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		mgr, ok := a.cfg.Adapter.(runtime.VolumeManager)
		if !ok {
			return nil, errors.New("volume creation not supported by runtime adapter")
		}
		return mgr.CreateVolume(ctx, runtime.VolumeCreateSpec{
			Name:       p.Name,
			Driver:     p.Driver,
			DriverOpts: p.DriverOpts,
			Labels:     p.Labels,
		})
	})

	disp.Handle(protocol.TypeVolumeRemove, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeRemovePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		mgr, ok := a.cfg.Adapter.(runtime.VolumeManager)
		if !ok {
			return nil, errors.New("volume removal not supported by runtime adapter")
		}
		if err := mgr.RemoveVolume(ctx, p.Name, p.Force); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true}, nil
	})

	disp.Handle(protocol.TypeVolumePrune, func(ctx context.Context, _ protocol.Envelope) (any, error) {
		mgr, ok := a.cfg.Adapter.(runtime.VolumeManager)
		if !ok {
			return nil, errors.New("volume prune not supported by runtime adapter")
		}
		return mgr.PruneVolumes(ctx)
	})

	disp.Handle(protocol.TypeVolumeFilesList, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeFilesListPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.ListFiles(ctx, a.cfg.Adapter, a.helperImageForVolume(ctx), p)
	})

	disp.Handle(protocol.TypeVolumeFileRead, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeFileReadPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.ReadFile(ctx, a.cfg.Adapter, a.helperImageForVolume(ctx), p)
	})

	disp.Handle(protocol.TypeVolumeFileWrite, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeFileWritePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.WriteFile(ctx, a.cfg.Adapter, a.helperImageForVolume(ctx), p)
	})

	disp.Handle(protocol.TypeVolumeFileMkdir, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeFileMkdirPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.Mkdir(ctx, a.cfg.Adapter, a.helperImageForVolume(ctx), p)
	})

	disp.Handle(protocol.TypeVolumeFileDelete, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeFileDeletePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.Delete(ctx, a.cfg.Adapter, a.helperImageForVolume(ctx), p)
	})

	disp.Handle(protocol.TypeVolumeDownloadStart, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeDownloadStartPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.StartDownload(ctx, a.cfg.Adapter, a.helperImageForVolume(ctx), p)
	})

	disp.Handle(protocol.TypeVolumeDownloadChunk, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeDownloadChunkPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.ReadDownloadChunk(ctx, p)
	})

	disp.Handle(protocol.TypeVolumeDownloadAbort, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeDownloadAbortPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.AbortDownload(p)
	})

	disp.Handle(protocol.TypeVolumeUploadStart, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeUploadStartPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.StartUpload(ctx, a.cfg.Adapter, a.helperImageForVolume(ctx), p)
	})

	disp.Handle(protocol.TypeVolumeUploadChunk, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeUploadChunkPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.WriteUploadChunk(p)
	})

	disp.Handle(protocol.TypeVolumeUploadFinish, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeUploadFinishPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.FinishUpload(ctx, p)
	})

	disp.Handle(protocol.TypeVolumeUploadAbort, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.VolumeUploadAbortPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.volumeFiles.AbortUpload(p)
	})

	disp.Handle(protocol.TypeLogsSubscribe, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.LogsSubscribePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		streamID := req.StreamID
		if streamID == "" {
			streamID = req.ID
		}
		tail := p.Tail
		if tail <= 0 {
			tail = 100
		}
		streamCtx, cancel := context.WithCancel(rootCtx)
		a.mu.Lock()
		if old, ok := a.streams[streamID]; ok {
			old()
		}
		a.streams[streamID] = cancel
		a.mu.Unlock()

		go a.pumpLogs(streamCtx, disp, streamID, p.ContainerID, tail)
		return map[string]string{"stream_id": streamID}, nil
	})

	disp.Handle(protocol.TypeLogsUnsubscribe, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.LogsUnsubscribePayload
		_ = protocol.DecodePayload(req, &p)
		id := p.StreamID
		if id == "" {
			id = req.StreamID
		}
		a.mu.Lock()
		if cancel, ok := a.streams[id]; ok {
			cancel()
			delete(a.streams, id)
		}
		a.mu.Unlock()
		return map[string]any{"ok": true}, nil
	})

	disp.Handle(protocol.TypeExecStart, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ExecStartPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		execAdapter, ok := a.cfg.Adapter.(runtime.InteractiveExecAdapter)
		if !ok {
			return nil, fmt.Errorf("interactive exec is not supported by this runtime adapter")
		}
		streamID := strings.TrimSpace(req.StreamID)
		if streamID == "" {
			return nil, fmt.Errorf("stream_id is required for exec.start")
		}
		sess, err := execAdapter.ExecInteractive(ctx, p.ContainerID, p.Cmd, p.Rows, p.Cols)
		if err != nil {
			return nil, err
		}

		execCtx, cancel := context.WithCancel(rootCtx)
		inCh := make(chan protocol.Envelope, 64)
		disp.OnStream(streamID, inCh)

		a.mu.Lock()
		if old, exists := a.streams[streamID]; exists {
			old()
		}
		a.streams[streamID] = cancel
		a.mu.Unlock()

		logging.SafeGo(slog.Default(), "agent-exec-"+streamID, func() {
			a.pumpExec(execCtx, cancel, disp, streamID, sess, inCh)
		})
		return map[string]string{"stream_id": streamID}, nil
	})

	disp.Handle(protocol.TypeBackupTest, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupTestPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.cfg.BackupRunner.TestTarget(ctx, p.Target)
	})

	disp.Handle(protocol.TypeBackupRun, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupRunPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.newBackupEngine(ctx).RunStackBackup(ctx, p)
	})

	disp.Handle(protocol.TypeBackupHubPullStart, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupHubPullStartPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.backupTransfers.StartPull(ctx, a.newBackupEngine(ctx), p)
	})

	disp.Handle(protocol.TypeBackupHubPullChunk, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupHubPullChunkPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.backupTransfers.ReadPullChunk(ctx, p)
	})

	disp.Handle(protocol.TypeBackupHubPullAbort, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupHubPullAbortPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.backupTransfers.AbortPull(p)
	})

	disp.Handle(protocol.TypeBackupHubRestoreStart, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupHubRestoreStartPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.backupTransfers.StartRestore(ctx, a.newBackupEngine(ctx), p)
	})

	disp.Handle(protocol.TypeBackupHubRestoreChunk, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupHubRestoreChunkPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.backupTransfers.WriteRestoreChunk(p)
	})

	disp.Handle(protocol.TypeBackupHubRestoreFinish, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupHubRestoreFinishPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		var onProgress backup.RestoreProgressFunc
		if req.StreamID != "" {
			onProgress = func(stage, message string, percent int) {
				env, eErr := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeBackupRestoreProgress, protocol.BackupRestoreProgressPayload{
					Stage:     stage,
					Message:   message,
					Percent:   percent,
					Timestamp: time.Now().UTC(),
				})
				if eErr == nil {
					env.StreamID = req.StreamID
					_ = disp.Send(ctx, env)
				}
			}
		}
		return a.backupTransfers.FinishRestore(ctx, p, onProgress)
	})

	disp.Handle(protocol.TypeBackupHubRestoreAbort, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupHubRestoreAbortPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.backupTransfers.AbortRestore(p)
	})

	disp.Handle(protocol.TypeBackupSnapshots, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupSnapshotsPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.cfg.BackupRunner.ListSnapshots(ctx, p.Target, p.StackName)
	})

	disp.Handle(protocol.TypeBackupRestore, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupRestorePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		var onProgress backup.RestoreProgressFunc
		if req.StreamID != "" {
			onProgress = func(stage, message string, percent int) {
				env, eErr := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeBackupRestoreProgress, protocol.BackupRestoreProgressPayload{
					Stage:     stage,
					Message:   message,
					Percent:   percent,
					Timestamp: time.Now().UTC(),
				})
				if eErr == nil {
					env.StreamID = req.StreamID
					_ = disp.Send(ctx, env)
				}
			}
		}
		if strings.EqualFold(strings.TrimSpace(p.Mode), "container") {
			return a.newBackupEngine(ctx).RestoreResticToStack(ctx, p, onProgress)
		}
		started := time.Now()
		eng := a.newBackupEngine(ctx)
		if len(p.Hooks) > 0 {
			if _, err := eng.RunHooks(ctx, "pre_restore", backup.HookExecContext{
				StackName:         p.StackName,
				AgentID:           a.cfg.AgentID,
				EnvContent:        p.EnvContent,
				RestoreTargetPath: p.TargetPath,
			}, p.Hooks); err != nil {
				return nil, err
			}
		}
		if onProgress != nil {
			onProgress("restoring", fmt.Sprintf("Restoring snapshot %s to %s...", p.SnapshotID, p.TargetPath), 30)
		}
		out, err := a.cfg.BackupRunner.Restore(ctx, p.Target, p.SnapshotID, p.TargetPath, p.IncludePaths)
		if err != nil {
			return nil, err
		}
		if len(p.Hooks) > 0 {
			if _, err := eng.RunHooks(ctx, "post_restore", backup.HookExecContext{
				StackName:         p.StackName,
				AgentID:           a.cfg.AgentID,
				EnvContent:        p.EnvContent,
				RestoreTargetPath: p.TargetPath,
			}, p.Hooks); err != nil {
				return nil, err
			}
		}
		if onProgress != nil {
			onProgress("completed", fmt.Sprintf("Restored snapshot %s to %s.", p.SnapshotID, p.TargetPath), 100)
		}
		return protocol.BackupRestoreResult{
			SnapshotID: p.SnapshotID,
			TargetPath: p.TargetPath,
			Mode:       "folder",
			Restored:   true,
			Output:     out,
			DurationMs: time.Since(started).Milliseconds(),
		}, nil
	})

	disp.Handle(protocol.TypeBackupMaintenance, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.BackupMaintenancePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		started := time.Now()
		var (
			out string
			err error
		)
		switch p.Action {
		case "forget":
			out, err = a.cfg.BackupRunner.ForgetPrune(ctx, p.Target, p.StackName, p.Retention)
		case "check":
			out, err = a.cfg.BackupRunner.Check(ctx, p.Target, p.ReadDataSubset)
		case "unlock":
			out, err = a.cfg.BackupRunner.Unlock(ctx, p.Target)
		default:
			return nil, fmt.Errorf("unsupported maintenance action %q", p.Action)
		}
		if err != nil {
			return nil, err
		}
		return protocol.BackupMaintenanceResult{
			Action:     p.Action,
			Output:     out,
			DurationMs: time.Since(started).Milliseconds(),
		}, nil
	})

	disp.Handle(protocol.TypeUpdateCheck, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.UpdateCheckPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		eng := updater.NewEngine(a.cfg.RegistryClient, a.cfg.Adapter, slog.Default(), a.cfg.HealthPollInterval)
		return eng.CheckStackUpdates(ctx, p)
	})

	disp.Handle(protocol.TypeUpdateApply, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.UpdateApplyPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		eng := updater.NewEngine(a.cfg.RegistryClient, a.cfg.Adapter, slog.Default(), a.cfg.HealthPollInterval)
		return eng.ApplyStackUpdates(ctx, p)
	})

	disp.Handle(protocol.TypeImageList, func(ctx context.Context, _ protocol.Envelope) (any, error) {
		return a.cfg.Adapter.ListImages(ctx)
	})

	disp.Handle(protocol.TypeImageRemove, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ImageRemovePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return map[string]any{"removed": true}, a.cfg.Adapter.RemoveImage(ctx, p.ImageID, p.Force)
	})

	disp.Handle(protocol.TypeImageUploadStart, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ImageUploadStartPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.imageUploads.Start(rootCtx, p)
	})

	disp.Handle(protocol.TypeImageUploadChunk, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ImageUploadChunkPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.imageUploads.WriteChunk(ctx, p)
	})

	disp.Handle(protocol.TypeImageUploadFinish, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ImageUploadFinishPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return a.imageUploads.Finish(ctx, p)
	})

	disp.Handle(protocol.TypeImageUploadAbort, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ImageUploadAbortPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		return map[string]any{"aborted": true}, a.imageUploads.Abort(p.UploadID, p.Reason)
	})

	disp.Handle(protocol.TypeAgentSelfUpdate, func(ctx context.Context, req protocol.Envelope) (any, error) {
		var p protocol.AgentSelfUpdatePayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		if a.cfg.SelfUpdateLauncher != nil {
			return a.cfg.SelfUpdateLauncher(ctx, p)
		}
		return a.performSelfUpdate(ctx, p)
	})

	disp.Handle(protocol.TypeAgentUpdateMetadata, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.AgentUpdateMetadataPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		a.upstreamMu.Lock()
		if name := strings.TrimSpace(p.Name); name != "" {
			a.agentName = name
			a.preserveName = true
		}
		a.agentDescription = strings.TrimSpace(p.Description)
		curURL := a.hubURL
		configured := a.hubURLConfigured
		a.upstreamMu.Unlock()

		a.persistState(curURL, configured, a.currentToken())
		return map[string]any{"ok": true}, nil
	})

	disp.Handle(protocol.TypeAgentReconfigureUpstream, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ReconfigureUpstreamPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		targetURL, err := protocol.NormalizeUpstreamWSURL(p.TargetURL, "agent", "ws", "8090")
		if err != nil {
			return nil, err
		}
		timeoutSec := p.FallbackTimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = 120
		}
		if timeoutSec > 600 {
			timeoutSec = 600
		}

		a.upstreamMu.Lock()
		if name := strings.TrimSpace(p.AgentName); name != "" {
			a.agentName = name
			a.preserveName = true
		}
		if p.AgentDescription != "" {
			a.agentDescription = strings.TrimSpace(p.AgentDescription)
		}
		a.upstreamMu.Unlock()

		if len(p.Stacks) > 0 {
			a.persistMigratedStacksToDisk(p.Stacks)
		}

		prevURL := a.currentHubURL()
		prevTok := a.currentToken()
		nextTok := strings.TrimSpace(p.Token)
		if nextTok == "" {
			nextTok = prevTok
		}

		if p.RemoveFromOldHub {
			logging.SafeGo(slog.Default(), "agent-migration-probe", func() {
				a.runMigrationProbe(rootCtx, disp, targetURL, nextTok, timeoutSec, p.Stacks)
			})
			return protocol.ReconfigureUpstreamResult{
				Accepted:           true,
				PreviousURL:        protocol.SanitizeUpstreamURL(prevURL),
				TargetURL:          protocol.SanitizeUpstreamURL(targetURL),
				FallbackTimeoutSec: timeoutSec,
				Message:            "Probing target Hub and migrating stacks; will keep current Hub if unreachable",
			}, nil
		}

		a.upstreamMu.Lock()
		a.pendingSwitch = &pendingUpstreamSwitch{
			previousURL:   prevURL,
			previousToken: prevTok,
			targetURL:     targetURL,
			targetToken:   nextTok,
			deadline:      time.Now().Add(time.Duration(timeoutSec) * time.Second),
			timeoutSec:    timeoutSec,
			stacks:        p.Stacks,
		}
		a.fallbackReport = nil
		a.upstreamMu.Unlock()

		logging.SafeGo(slog.Default(), "agent-upstream-switch", func() {
			time.Sleep(150 * time.Millisecond)
			a.cancelActiveSession()
		})

		return protocol.ReconfigureUpstreamResult{
			Accepted:           true,
			PreviousURL:        protocol.SanitizeUpstreamURL(prevURL),
			TargetURL:          protocol.SanitizeUpstreamURL(targetURL),
			FallbackTimeoutSec: timeoutSec,
			Message:            "Switching upstream; will roll back automatically if unreachable",
		}, nil
	})

	disp.Handle(protocol.TypeAgentHTTPRequest, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.AgentHTTPRequestPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		streamID := strings.TrimSpace(req.StreamID)
		if streamID == "" {
			return nil, fmt.Errorf("stream_id is required for agent.http.request")
		}
		parsed, err := url.Parse(strings.TrimSpace(p.TargetURL))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return nil, fmt.Errorf("invalid target_url %q", p.TargetURL)
		}
		logging.SafeGo(slog.Default(), "agent-http-tunnel-"+streamID, func() {
			a.executeTunneledHTTP(rootCtx, disp, streamID, p)
		})
		return map[string]any{"accepted": true}, nil
	})
}

func isHopByHopHeader(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailers", "transfer-encoding", "upgrade", "host":
		return true
	}
	return false
}

func (a *Agent) executeTunneledHTTP(rootCtx context.Context, disp *protocol.Dispatcher, streamID string, p protocol.AgentHTTPRequestPayload) {
	reqCtx, cancel := context.WithTimeout(rootCtx, 2*time.Minute)
	defer cancel()

	abortCh := make(chan protocol.Envelope, 4)
	disp.OnStream(streamID, abortCh)
	defer disp.OffStream(streamID)

	go func() {
		for {
			select {
			case <-reqCtx.Done():
				return
			case env, ok := <-abortCh:
				if !ok {
					return
				}
				if env.Type == protocol.TypeAgentHTTPAbort {
					cancel()
					return
				}
			}
		}
	}()

	sendEnd := func(errMsg string) {
		if env, err := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeAgentHTTPEnd, protocol.AgentHTTPEndPayload{
			Error: errMsg,
		}); err == nil {
			env.StreamID = streamID
			_ = disp.Send(context.Background(), env)
		}
	}

	method := strings.TrimSpace(p.Method)
	if method == "" {
		method = http.MethodGet
	}
	httpReq, err := http.NewRequestWithContext(reqCtx, method, p.TargetURL, bytes.NewReader(p.Body))
	if err != nil {
		sendEnd(err.Error())
		return
	}
	for k, vals := range p.Headers {
		if isHopByHopHeader(k) {
			continue
		}
		for _, v := range vals {
			httpReq.Header.Add(k, v)
		}
	}

	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		sendEnd(err.Error())
		return
	}
	defer resp.Body.Close()

	headEnv, err := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeAgentHTTPHead, protocol.AgentHTTPHeadPayload{
		StatusCode: resp.StatusCode,
		Headers:    resp.Header,
	})
	if err != nil {
		sendEnd(err.Error())
		return
	}
	headEnv.StreamID = streamID
	if err := disp.Send(reqCtx, headEnv); err != nil {
		return
	}

	buf := make([]byte, 64*1024)
	var seq uint64
	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			chunkEnv, cErr := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeAgentHTTPChunk, protocol.AgentHTTPChunkPayload{
				Seq:  seq,
				Data: append([]byte(nil), buf[:n]...),
			})
			if cErr != nil {
				sendEnd(cErr.Error())
				return
			}
			chunkEnv.StreamID = streamID
			if sErr := disp.Send(reqCtx, chunkEnv); sErr != nil {
				return
			}
			seq++
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				sendEnd("")
			} else {
				sendEnd(rErr.Error())
			}
			return
		}
	}
}

func (a *Agent) performSelfUpdate(ctx context.Context, p protocol.AgentSelfUpdatePayload) (protocol.AgentSelfUpdateResult, error) {
	mode := a.cfg.DeployMode
	if mode == "" {
		mode = "binary"
	}
	timeoutSec := p.RollbackTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 60
	}

	if mode == "container" {
		if strings.TrimSpace(p.ImageRef) == "" {
			return protocol.AgentSelfUpdateResult{}, fmt.Errorf("image_ref is required for container self-update")
		}
		targetCID := strings.TrimSpace(a.cfg.ContainerID)
		if targetCID == "" {
			return protocol.AgentSelfUpdateResult{}, fmt.Errorf("container_id unknown for container self-update")
		}
		if !p.SkipPull {
			if err := a.cfg.Adapter.PullImage(ctx, p.ImageRef, nil); err != nil {
				return protocol.AgentSelfUpdateResult{AgentID: a.cfg.AgentID, DeployMode: mode, Status: "failed", Message: err.Error()}, err
			}
		}
		ops, err := updater.DetectCLIContainerOps()
		if err != nil {
			return protocol.AgentSelfUpdateResult{AgentID: a.cfg.AgentID, DeployMode: mode, Status: "failed", Message: err.Error()}, err
		}
		helperArgs := []string{
			"run", "--rm", "-d",
			"--name", "pierward-agent-updater-" + targetCID[:min(8, len(targetCID))],
			"--volumes-from", targetCID,
			p.ImageRef, "self-update-container",
			"--target-container", targetCID,
			"--new-image", p.ImageRef,
			"--target-version", p.TargetVersion,
			"--data-dir", a.cfg.DataDir,
			"--timeout", fmt.Sprintf("%d", timeoutSec),
		}
		out, err := exec.CommandContext(ctx, ops.Binary, helperArgs...).CombinedOutput()
		if err != nil {
			msg := fmt.Sprintf("launch one-shot updater helper: %v (%s)", err, strings.TrimSpace(string(out)))
			return protocol.AgentSelfUpdateResult{AgentID: a.cfg.AgentID, DeployMode: mode, Status: "failed", Message: msg}, fmt.Errorf("%s", msg)
		}
		return protocol.AgentSelfUpdateResult{
			AgentID:    a.cfg.AgentID,
			DeployMode: mode,
			Status:     "scheduled",
			Message:    "Variante A one-shot helper launched: " + strings.TrimSpace(string(out)),
		}, nil
	}

	if strings.TrimSpace(p.BinaryURL) == "" {
		return protocol.AgentSelfUpdateResult{}, fmt.Errorf("binary_url is required for binary self-update")
	}
	exePath, err := os.Executable()
	if err != nil {
		return protocol.AgentSelfUpdateResult{}, err
	}
	downloadURL := updater.ResolveUpdateURL(a.currentHubURL(), p.BinaryURL)
	headers := http.Header{}
	if tok := strings.TrimSpace(a.currentToken()); tok != "" {
		headers.Set("Authorization", "Bearer "+tok)
	}
	if strings.TrimSpace(a.cfg.AgentID) != "" {
		headers.Set("X-PierWard-Agent-ID", a.cfg.AgentID)
	}
	if err := updater.ApplyBinarySelfUpdateWithHeaders(ctx, exePath, downloadURL, p.ExpectedSHA256, headers); err != nil {
		return protocol.AgentSelfUpdateResult{AgentID: a.cfg.AgentID, DeployMode: mode, Status: "failed", Message: err.Error()}, err
	}
	if a.cfg.OnRestartRequested != nil {
		a.cfg.OnRestartRequested()
	} else {
		updater.ScheduleSelfRestart(1500*time.Millisecond, "", nil)
	}
	return protocol.AgentSelfUpdateResult{
		AgentID:    a.cfg.AgentID,
		DeployMode: mode,
		Status:     "scheduled",
		Message:    "binary updated atomically; restarting agent",
	}, nil
}

func (a *Agent) pumpLogs(ctx context.Context, disp *protocol.Dispatcher, streamID, containerID string, tail int) {
	defer func() {
		a.mu.Lock()
		delete(a.streams, streamID)
		a.mu.Unlock()
	}()
	rc, err := a.cfg.Adapter.StreamLogs(ctx, runtime.LogStreamRequest{
		ContainerID: containerID,
		Follow:      true,
		Timestamps:  true,
		Tail:        tail,
	})
	if err != nil {
		return
	}
	defer rc.Close()

	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := cleanDockerLogPrefix(scanner.Text())
		env, err := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeLogsStream, protocol.LogLinePayload{
			ContainerID: containerID,
			Stream:      "stdout",
			Timestamp:   time.Now().UTC(),
			Line:        line,
		})
		if err != nil {
			return
		}
		env.StreamID = streamID
		if err := disp.Send(ctx, env); err != nil {
			return
		}
	}
}

func (a *Agent) pumpExec(ctx context.Context, cancel context.CancelFunc, disp *protocol.Dispatcher, streamID string, sess runtime.ExecSession, inCh <-chan protocol.Envelope) {
	defer func() {
		cancel()
		_ = sess.Close()
		disp.OffStream(streamID)
		a.mu.Lock()
		delete(a.streams, streamID)
		a.mu.Unlock()
	}()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer cancel()
		buf := make([]byte, 4096)
		for {
			n, err := sess.Read(buf)
			if n > 0 {
				env, eErr := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeExecOutput, protocol.ExecOutputPayload{
					Data: string(buf[:n]),
				})
				if eErr == nil {
					env.StreamID = streamID
					if sErr := disp.Send(ctx, env); sErr != nil {
						return
					}
				}
			}
			if err != nil {
				outPayload := protocol.ExecOutputPayload{Closed: true}
				if ctx.Err() == nil && !errors.Is(err, io.EOF) {
					outPayload.Error = err.Error()
				}
				if env, eErr := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeExecOutput, outPayload); eErr == nil {
					env.StreamID = streamID
					_ = disp.Send(context.Background(), env)
				}
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			_ = sess.Close()
			wg.Wait()
			return
		case env, ok := <-inCh:
			if !ok {
				_ = sess.Close()
				wg.Wait()
				return
			}
			switch env.Type {
			case protocol.TypeExecInput:
				var p protocol.ExecInputPayload
				if err := protocol.DecodePayload(env, &p); err == nil && p.Data != "" {
					if _, wErr := sess.Write([]byte(p.Data)); wErr != nil {
						cancel()
					}
				}
			case protocol.TypeExecResize:
				var p protocol.ExecResizePayload
				if err := protocol.DecodePayload(env, &p); err == nil {
					_ = sess.Resize(ctx, p.Rows, p.Cols)
				}
			case protocol.TypeExecClose:
				cancel()
			}
		}
	}
}

func (a *Agent) stopAllStreams() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, cancel := range a.streams {
		cancel()
		delete(a.streams, id)
	}
}

// cleanDockerLogPrefix strips Docker multiplexed 8-byte binary frame headers if present.
func cleanDockerLogPrefix(s string) string {
	if len(s) >= 8 && (s[0] == 1 || s[0] == 2) && s[1] == 0 && s[2] == 0 && s[3] == 0 {
		return strings.TrimRight(s[8:], "\r\n")
	}
	return strings.TrimRight(s, "\r\n")
}

func (a *Agent) helperImageForVolume(ctx context.Context) string {
	if a.cfg.ContainerID != "" && a.cfg.Adapter != nil {
		if ins, err := a.cfg.Adapter.InspectContainer(ctx, a.cfg.ContainerID); err == nil {
			if strings.TrimSpace(ins.Image) != "" {
				return strings.TrimSpace(ins.Image)
			}
			if strings.TrimSpace(ins.ImageID) != "" {
				return strings.TrimSpace(ins.ImageID)
			}
		}
	}
	return ""
}

func (a *Agent) newBackupEngine(ctx context.Context) *backup.Engine {
	eng := backup.NewEngine(a.cfg.BackupRunner, a.cfg.Adapter, a.cfg.StacksDir, slog.Default())
	eng.HelperImage = a.helperImageForVolume(ctx)
	return eng
}

// SendLogsBatch dispatches a container log batch to the Hub, falling back to RingBuffer while offline.
func (a *Agent) SendLogsBatch(ctx context.Context, entries []protocol.LogBatchEntry) error {
	if len(entries) == 0 {
		return nil
	}
	env, err := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeLogsBatch, protocol.LogsBatchPayload{
		Entries: entries,
	})
	if err != nil {
		return err
	}
	return a.sendOrBuffer(ctx, env)
}

// SendMetricsBatch dispatches host and container metrics to the Hub, falling back to RingBuffer while offline.
func (a *Agent) SendMetricsBatch(ctx context.Context, payload protocol.MetricsBatchPayload) error {
	env, err := protocol.NewEnvelope(a.cfg.AgentID, "hub", protocol.TypeMetricsBatch, payload)
	if err != nil {
		return err
	}
	return a.sendOrBuffer(ctx, env)
}

func (a *Agent) sendOrBuffer(ctx context.Context, env protocol.Envelope) error {
	a.dispMu.RLock()
	disp := a.activeDisp
	a.dispMu.RUnlock()

	if disp == nil {
		a.RingBuffer.Push(env)
		return nil
	}
	if err := disp.Send(ctx, env); err != nil {
		a.RingBuffer.Push(env)
		return err
	}
	return nil
}

// DrainOfflineBuffer flushes queued offline telemetry envelopes in FIFO batches when connected.
func (a *Agent) DrainOfflineBuffer(ctx context.Context) {
	a.dispMu.RLock()
	disp := a.activeDisp
	a.dispMu.RUnlock()
	if disp == nil || a.RingBuffer == nil {
		return
	}

	for {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		batch := a.RingBuffer.PopBatch(10)
		if len(batch) == 0 {
			return
		}
		for i, env := range batch {
			if err := disp.Send(ctx, env); err != nil {
				a.RingBuffer.RequeueFront(batch[i:])
				return
			}
		}
		// Light pacing on reconnect drain to avoid saturating the WebSocket control frame.
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// CollectAndSendMetrics samples host CPU/load/memory/disk and running container stats and forwards them.
func (a *Agent) CollectAndSendMetrics(ctx context.Context) error {
	a.statMu.Lock()
	prev := a.prevProcStat
	a.statMu.Unlock()

	hostSample, nextStat, err := telemetry.CollectHostMetrics(ctx, a.cfg.ProcRoot, "/", prev)
	if err != nil {
		return err
	}
	if nextStat.Valid {
		a.statMu.Lock()
		a.prevProcStat = &nextStat
		a.statMu.Unlock()
	}

	var containerSamples []protocol.ContainerMetricSample
	if a.cfg.Adapter != nil {
		containers, lErr := a.cfg.Adapter.ListContainers(ctx, "")
		if lErr == nil {
			for _, c := range containers {
				if c.State != "" && c.State != "running" {
					continue
				}
				stats, sErr := a.cfg.Adapter.ContainerStats(ctx, c.ID)
				if sErr != nil {
					continue
				}
				ts := stats.Timestamp
				if ts.IsZero() {
					ts = time.Now().UTC()
				}
				containerSamples = append(containerSamples, protocol.ContainerMetricSample{
					ContainerID:   c.ID,
					ContainerName: c.Name,
					StackName:     c.Stack,
					Timestamp:     ts.UTC().Format(time.RFC3339Nano),
					CPUPercent:    stats.CPUPercent,
					MemUsageBytes: int64(stats.MemUsageBytes),
					MemLimitBytes: int64(stats.MemLimitBytes),
					NetRxBytes:    int64(stats.NetRxBytes),
					NetTxBytes:    int64(stats.NetTxBytes),
					BlkReadBytes:  int64(stats.BlkReadBytes),
					BlkWriteBytes: int64(stats.BlkWriteBytes),
					PIDs:          int(stats.PIDs),
				})
			}
		}
	}

	return a.SendMetricsBatch(ctx, protocol.MetricsBatchPayload{
		Host:       hostSample,
		Containers: containerSamples,
	})
}

const managedStackMarkerFile = ".pierward-stack.json"

func (a *Agent) markManagedStackOnDisk(stackName string) {
	stacksDir := strings.TrimSpace(a.cfg.StacksDir)
	name := strings.TrimSpace(stackName)
	if stacksDir == "" || name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") {
		return
	}
	dir := filepath.Join(stacksDir, name)
	if _, err := os.Stat(dir); err != nil {
		return
	}
	marker := fmt.Sprintf("{\"name\":%q,\"managed\":true,\"updated_at\":%q}\n", name, time.Now().UTC().Format(time.RFC3339))
	_ = os.WriteFile(filepath.Join(dir, managedStackMarkerFile), []byte(marker), 0o600)
}

func (a *Agent) persistMigratedStacksToDisk(stacks []protocol.MigratedStackPayload) {
	stacksDir := strings.TrimSpace(a.cfg.StacksDir)
	if stacksDir == "" {
		return
	}
	for _, st := range stacks {
		name := strings.TrimSpace(st.Name)
		if name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") || strings.TrimSpace(st.ComposeYAML) == "" {
			continue
		}
		dir := filepath.Join(stacksDir, name)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			continue
		}
		composePath := filepath.Join(dir, "compose.yaml")
		if _, err := os.Stat(composePath); errors.Is(err, os.ErrNotExist) {
			_ = os.WriteFile(composePath, []byte(st.ComposeYAML), 0o640)
		}
		if st.EnvPlaintext != "" {
			envPath := filepath.Join(dir, ".env")
			if _, err := os.Stat(envPath); errors.Is(err, os.ErrNotExist) {
				_ = os.WriteFile(envPath, []byte(st.EnvPlaintext), 0o600)
			}
		}
		a.markManagedStackOnDisk(name)
	}
}

func (a *Agent) collectStacksForMigration(provided []protocol.MigratedStackPayload) []protocol.MigratedStackPayload {
	return a.collectStacksForSync(provided, true)
}

func (a *Agent) collectStacksForSync(provided []protocol.MigratedStackPayload, includeUnmarked bool) []protocol.MigratedStackPayload {
	out := make([]protocol.MigratedStackPayload, 0, len(provided))
	seen := make(map[string]bool, len(provided))
	for _, st := range provided {
		name := strings.TrimSpace(st.Name)
		if name == "" || strings.TrimSpace(st.ComposeYAML) == "" {
			continue
		}
		seen[name] = true
		out = append(out, st)
	}

	stacksDir := strings.TrimSpace(a.cfg.StacksDir)
	if stacksDir == "" {
		return out
	}
	entries, err := os.ReadDir(stacksDir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := strings.TrimSpace(entry.Name())
		if name == "" || strings.HasPrefix(name, ".") || seen[name] {
			continue
		}
		if !includeUnmarked {
			if _, mErr := os.Stat(filepath.Join(stacksDir, name, managedStackMarkerFile)); mErr != nil {
				continue
			}
		}
		composePath := filepath.Join(stacksDir, name, "compose.yaml")
		composeBytes, err := os.ReadFile(composePath)
		if err != nil || strings.TrimSpace(string(composeBytes)) == "" {
			continue
		}
		var envStr string
		if envBytes, eErr := os.ReadFile(filepath.Join(stacksDir, name, ".env")); eErr == nil {
			envStr = string(envBytes)
		}
		seen[name] = true
		out = append(out, protocol.MigratedStackPayload{
			Name:         name,
			ComposeYAML:  string(composeBytes),
			EnvPlaintext: envStr,
			State:        "running",
		})
	}
	return out
}

func (a *Agent) runMigrationProbe(
	ctx context.Context,
	oldDisp *protocol.Dispatcher,
	targetURL string,
	targetToken string,
	timeoutSec int,
	providedStacks []protocol.MigratedStackPayload,
) {
	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	sanitizedTarget := protocol.SanitizeUpstreamURL(targetURL)
	var lastErr string

	for {
		if ctx.Err() != nil {
			return
		}
		rem := time.Until(deadline)
		if rem < 500*time.Millisecond {
			break
		}

		dialTimeout := 10 * time.Second
		if rem < dialTimeout {
			dialTimeout = rem
		}

		headers := http.Header{}
		headers.Set("Authorization", "Bearer "+targetToken)
		headers.Set("X-PierWard-Agent-ID", a.currentAgentID())
		headers.Set("X-PierWard-Protocol-Version", "1")

		dialer := websocket.Dialer{HandshakeTimeout: dialTimeout}
		dialCtx, dialCancel := context.WithTimeout(ctx, dialTimeout)
		conn, resp, dErr := dialer.DialContext(dialCtx, targetURL, headers)
		dialCancel()
		if dErr != nil {
			errStr := fmt.Sprintf("dial target Hub: %s", formatDialError(resp, dErr))
			if lastErr == "" || !isTimeoutLikeError(errStr) || isTimeoutLikeError(lastErr) {
				lastErr = errStr
			}
			wait := 2 * time.Second
			if r := time.Until(deadline); r > 0 && wait > r {
				wait = r
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			continue
		}

		localIP := extractLocalConnIP(conn.LocalAddr())
		if localIP == "" {
			localIP = detectPrimaryHostIP()
		}
		probeTr := protocol.NewWSTransport(conn)
		probeDisp := protocol.NewDispatcher(a.currentAgentID(), probeTr)
		probeCtx, probeCancel := context.WithCancel(ctx)
		go func() { _ = probeDisp.Run(probeCtx) }()

		var info runtime.RuntimeInfo
		if a.cfg.Adapter != nil {
			info, _ = a.cfg.Adapter.Info(probeCtx)
		}
		hostname := strings.TrimSpace(info.Hostname)
		if hostname == "" {
			if h, hErr := os.Hostname(); hErr == nil {
				hostname = strings.TrimSpace(h)
			}
		}
		resticVer, _ := a.cfg.BackupRunner.Version(probeCtx)

		var welcome protocol.AgentWelcomePayload
		helloErr := probeDisp.CallRPC(probeCtx, "hub", protocol.TypeAgentHello, protocol.AgentHelloPayload{
			AgentName:         a.currentAgentName(),
			AgentDescription:  a.currentAgentDescription(),
			PreserveAgentName: true,
			AgentVersion:      AgentVersion,
			DeployMode:      a.cfg.DeployMode,
			ContainerID:     a.cfg.ContainerID,
			Hostname:        hostname,
			IPAddress:       localIP,
			OS:              info.OS,
			Arch:            info.Arch,
			Runtime:         string(info.Kind),
			RuntimeVersion:  info.Version,
			Rootless:        info.Rootless,
			ComposeProvider: info.ComposeProvider,
			ResticVersion:   resticVer,
			StacksDir:       a.cfg.StacksDir,
			HubURL:          sanitizedTarget,
		}, &welcome)
		if helloErr != nil {
			probeCancel()
			_ = probeTr.Close()
			errStr := fmt.Sprintf("agent.hello on target Hub failed: %v", helloErr)
			if lastErr == "" || !isTimeoutLikeError(errStr) || isTimeoutLikeError(lastErr) {
				lastErr = errStr
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}

		finalID := a.currentAgentID()
		if wID := strings.TrimSpace(welcome.AgentID); wID != "" {
			finalID = wID
		}
		finalTok := targetToken
		if wTok := strings.TrimSpace(welcome.AgentToken); wTok != "" {
			finalTok = wTok
		}

		stacks := a.collectStacksForMigration(providedStacks)
		if len(stacks) > 0 {
			impCtx, impCancel := context.WithTimeout(probeCtx, 15*time.Second)
			if impErr := probeDisp.CallRPC(impCtx, "hub", protocol.TypeAgentImportStacks, protocol.AgentImportStacksPayload{
				Stacks: stacks,
			}, nil); impErr != nil {
				slog.Warn("failed to import stacks to target Hub during migration", "error", impErr)
			}
			impCancel()
		}

		probeCancel()
		_ = probeTr.Close()

		a.upstreamMu.Lock()
		a.agentID = finalID
		a.hubURL = targetURL
		a.hubURLConfigured = true
		a.preserveName = true
		a.pendingSwitch = nil
		a.fallbackReport = nil
		a.upstreamMu.Unlock()

		a.tokenMu.Lock()
		a.token = finalTok
		a.tokenMu.Unlock()

		a.persistState(targetURL, true, finalTok)
		if a.cfg.OnUpstreamUpdated != nil {
			a.cfg.OnUpstreamUpdated(targetURL, finalTok)
		}

		for attempt := 0; attempt < 2; attempt++ {
			notifyCtx, notifyCancel := context.WithTimeout(ctx, 5*time.Second)
			nErr := oldDisp.CallRPC(notifyCtx, "hub", protocol.TypeAgentUpstreamSwitched, protocol.AgentUpstreamSwitchedPayload{
				TargetURL:        sanitizedTarget,
				RemoveFromOldHub: true,
			}, nil)
			notifyCancel()
			if nErr == nil {
				break
			}
			slog.Warn("notify old hub of completed migration failed", "attempt", attempt+1, "error", nErr)
			time.Sleep(200 * time.Millisecond)
		}

		a.cancelActiveSession()
		return
	}

	if lastErr == "" {
		lastErr = "connection timed out"
	}
	errMsg := fmt.Sprintf("Target Hub %s was unreachable within %ds; stayed on current Hub (%s)", sanitizedTarget, timeoutSec, lastErr)
	slog.Warn("agent migration probe timed out; keeping current hub", "target_url", sanitizedTarget, "error", lastErr)
	if env, err := protocol.NewEnvelope(a.currentAgentID(), "hub", protocol.TypeAgentUpstreamError, protocol.AgentUpstreamErrorPayload{
		TargetURL: sanitizedTarget,
		Message:   errMsg,
		FailedAt:  time.Now().UTC().Format(time.RFC3339),
	}); err == nil {
		_ = oldDisp.Send(ctx, env)
	}
}
