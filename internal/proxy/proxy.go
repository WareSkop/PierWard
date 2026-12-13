package proxy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/remoteinstall"
	"pierward/internal/updater"
	"pierward/internal/version"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// ProxyVersion identifies the build version reported in proxy.register.
var ProxyVersion = version.Version

// Config configures the PierWard Proxy-/Relay-Agent.
type Config struct {
	ProxyID            string
	Name               string
	HubURL             string
	HubURLConfigured   bool
	Token              string
	ListenAddr         string
	TLSCertFile        string
	TLSKeyFile         string
	DataDir            string
	LogFile            string
	Logger             *slog.Logger
	OnUpstreamUpdated  func(newURL, newToken string)
	SelfUpdateLauncher func(ctx context.Context, payload protocol.AgentSelfUpdatePayload) (protocol.AgentSelfUpdateResult, error)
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
}

type upstreamFallbackReport struct {
	targetURL string
	message   string
	failedAt  string
}

type downstreamAgent struct {
	id     string
	tr     protocol.Transport
	sendMu sync.Mutex
}

func (a *downstreamAgent) send(ctx context.Context, env protocol.Envelope) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	return a.tr.Send(ctx, env)
}

type httpTunnelSlot struct {
	ch     chan protocol.Envelope
	closed chan struct{}
	once   sync.Once
}

func (s *httpTunnelSlot) close() {
	s.once.Do(func() { close(s.closed) })
}

// Proxy relays PierWard protocol Envelopes between isolated downstream Agents and a central Hub.
type Proxy struct {
	cfg    Config
	logger *slog.Logger

	hubMu            sync.RWMutex
	hubTr            protocol.Transport
	hubSend          sync.Mutex
	hubLocalIP       string
	upstreamMu       sync.Mutex
	proxyID          string
	proxyName        string
	proxyDescription string
	preserveName     bool
	hubURL           string
	hubURLConfigured bool
	token            string
	hubSessionCancel context.CancelFunc
	pendingSwitch    *pendingUpstreamSwitch
	fallbackReport   *upstreamFallbackReport

	agentsMu sync.RWMutex
	agents   map[string]*downstreamAgent

	httpMu      sync.Mutex
	httpStreams map[string]*httpTunnelSlot

	upgrader websocket.Upgrader
}

// New constructs a Proxy instance with validated defaults.
func New(cfg Config) (*Proxy, error) {
	cfg.ProxyID = strings.TrimSpace(cfg.ProxyID)
	if cfg.ProxyID == "" {
		return nil, errors.New("proxy_id is required")
	}
	if strings.TrimSpace(cfg.Name) == "" {
		if h, err := os.Hostname(); err == nil && h != "" {
			cfg.Name = h
		} else {
			cfg.Name = cfg.ProxyID
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Proxy{
		cfg:              cfg,
		logger:           logger,
		proxyID:          strings.TrimSpace(cfg.ProxyID),
		proxyName:        strings.TrimSpace(cfg.Name),
		preserveName:     cfg.HubURLConfigured,
		hubURL:           strings.TrimSpace(cfg.HubURL),
		hubURLConfigured: cfg.HubURLConfigured,
		token:            strings.TrimSpace(cfg.Token),
		agents:           make(map[string]*downstreamAgent),
		httpStreams:      make(map[string]*httpTunnelSlot),
		upgrader: websocket.Upgrader{
			CheckOrigin: func(_ *http.Request) bool { return true },
		},
	}, nil
}

func (p *Proxy) currentProxyID() string {
	p.upstreamMu.Lock()
	defer p.upstreamMu.Unlock()
	if p.proxyID != "" {
		return p.proxyID
	}
	return p.cfg.ProxyID
}

func (p *Proxy) currentProxyName() string {
	p.upstreamMu.Lock()
	defer p.upstreamMu.Unlock()
	if p.proxyName != "" {
		return p.proxyName
	}
	return p.cfg.Name
}

func (p *Proxy) currentProxyDescription() string {
	p.upstreamMu.Lock()
	defer p.upstreamMu.Unlock()
	return p.proxyDescription
}

func (p *Proxy) shouldPreserveName() bool {
	p.upstreamMu.Lock()
	defer p.upstreamMu.Unlock()
	return p.preserveName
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

func (p *Proxy) currentHubURL() string {
	p.upstreamMu.Lock()
	defer p.upstreamMu.Unlock()
	return p.hubURL
}

func (p *Proxy) currentToken() string {
	p.upstreamMu.Lock()
	defer p.upstreamMu.Unlock()
	return p.token
}

func (p *Proxy) setHubSessionCancel(cancel context.CancelFunc) {
	p.upstreamMu.Lock()
	p.hubSessionCancel = cancel
	p.upstreamMu.Unlock()
}

func (p *Proxy) cancelHubSession() {
	p.upstreamMu.Lock()
	cancel := p.hubSessionCancel
	p.upstreamMu.Unlock()
	if cancel != nil {
		cancel()
	}
	p.hubMu.RLock()
	tr := p.hubTr
	p.hubMu.RUnlock()
	if tr != nil {
		_ = tr.Close()
	}
}

func (p *Proxy) persistState(hubURL string, configured bool, tok string) {
	if strings.TrimSpace(p.cfg.DataDir) == "" {
		return
	}
	_ = SaveState(p.cfg.DataDir, State{
		ProxyID:          p.currentProxyID(),
		ProxyName:        p.currentProxyName(),
		HubURL:           hubURL,
		HubURLConfigured: configured,
		ProxyToken:       tok,
	})
}

// Handler returns the HTTP handler for local downstream agent WebSocket connections and health checks.
func (p *Proxy) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = fmt.Fprintf(w, `{"ok":true,"proxy_id":%q,"version":%q}`, p.cfg.ProxyID, ProxyVersion)
	})
	mux.HandleFunc("GET /api/v1/agent/ws", p.handleAgentWS)
	mux.HandleFunc("/v2/", p.handleRegistryProxy)
	mux.HandleFunc("/api/v1/system/release-assets/", p.handleRegistryProxy)
	return logging.RecoverMiddleware(p.logger, mux)
}

func (p *Proxy) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	agentID := strings.TrimSpace(r.Header.Get("X-PierWard-Agent-ID"))
	authHdr := r.Header.Get("Authorization")
	if agentID == "" || !strings.HasPrefix(authHdr, "Bearer ") {
		http.Error(w, "missing X-PierWard-Agent-ID or Bearer token", http.StatusUnauthorized)
		return
	}
	authToken := strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
	if authToken == "" {
		http.Error(w, "empty agent bearer token", http.StatusUnauthorized)
		return
	}

	if !p.hasHubConnection() {
		http.Error(w, "upstream hub connection unavailable", http.StatusServiceUnavailable)
		return
	}

	conn, err := p.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	tr := protocol.NewWSTransport(conn)
	defer func() { _ = tr.Close() }()

	if err := p.AcceptAgentTransportWithRemoteIP(r.Context(), agentID, authToken, extractClientIP(r), tr); err != nil {
		p.logger.Debug("downstream agent session closed", "agent_id", agentID, "reason", err)
	}
}

func extractClientIP(r *http.Request) string {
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

func (p *Proxy) hasHubConnection() bool {
	p.hubMu.RLock()
	defer p.hubMu.RUnlock()
	return p.hubTr != nil
}

func (p *Proxy) sendToHub(ctx context.Context, env protocol.Envelope) error {
	p.hubMu.RLock()
	tr := p.hubTr
	p.hubMu.RUnlock()
	if tr == nil {
		return errors.New("hub transport disconnected")
	}
	p.hubSend.Lock()
	defer p.hubSend.Unlock()
	return tr.Send(ctx, env)
}

// Run starts both the local downstream agent WebSocket server (when ListenAddr is set) and the Hub relay loop.
func (p *Proxy) Run(ctx context.Context) error {
	if strings.TrimSpace(p.cfg.ListenAddr) != "" {
		ln, err := net.Listen("tcp", p.cfg.ListenAddr)
		if err != nil {
			return fmt.Errorf("listen %s: %w", p.cfg.ListenAddr, err)
		}
		srv := &http.Server{
			Handler:           p.Handler(),
			ReadHeaderTimeout: 15 * time.Second,
		}
		if p.cfg.TLSCertFile != "" && p.cfg.TLSKeyFile != "" {
			cert, err := tls.LoadX509KeyPair(p.cfg.TLSCertFile, p.cfg.TLSKeyFile)
			if err != nil {
				_ = ln.Close()
				return fmt.Errorf("load tls cert/key: %w", err)
			}
			srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		}

		logging.SafeGo(p.logger, "proxy-http-listener", func() {
			p.logger.Info("Proxy-Agent listening for downstream agents", "addr", p.cfg.ListenAddr, "tls", srv.TLSConfig != nil)
			var serveErr error
			if srv.TLSConfig != nil {
				serveErr = srv.ServeTLS(ln, "", "")
			} else {
				serveErr = srv.Serve(ln)
			}
			if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				p.logger.Error("proxy listener error", "error", serveErr)
			}
		})

		logging.SafeGo(p.logger, "proxy-http-shutdown", func() {
			<-ctx.Done()
			shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shCtx)
		})
	}

	backoff := 1 * time.Second
	const maxBackoff = 60 * time.Second
	for {
		p.upstreamMu.Lock()
		pending := p.pendingSwitch
		if pending != nil && !time.Now().Before(pending.deadline) {
			reason := strings.TrimSpace(pending.lastErr)
			if reason == "" {
				reason = "connection timed out"
			}
			p.hubURL = pending.previousURL
			p.token = pending.previousToken
			p.fallbackReport = &upstreamFallbackReport{
				targetURL: protocol.SanitizeUpstreamURL(pending.targetURL),
				message:   fmt.Sprintf("Target Hub %s was unreachable within %ds; rolled back to previous Hub (%s)", protocol.SanitizeUpstreamURL(pending.targetURL), pending.timeoutSec, reason),
				failedAt:  time.Now().UTC().Format(time.RFC3339),
			}
			p.pendingSwitch = nil
			pending = nil
			backoff = 1 * time.Second
			p.logger.Warn("proxy upstream switch timed out; rolled back to previous hub", "hub_url", p.hubURL, "error", reason)
		}
		p.upstreamMu.Unlock()

		sessCtx, sessCancel := context.WithCancel(ctx)
		p.setHubSessionCancel(sessCancel)
		err := p.connectHubOnce(sessCtx)
		sessCancel()
		p.setHubSessionCancel(nil)

		if ctx.Err() != nil {
			return ctx.Err()
		}

		p.upstreamMu.Lock()
		activePending := p.pendingSwitch
		if activePending != nil && err != nil {
			errStr := err.Error()
			if activePending.lastErr == "" || !isTimeoutLikeError(errStr) || isTimeoutLikeError(activePending.lastErr) {
				activePending.lastErr = errStr
			}
		}
		p.upstreamMu.Unlock()

		if err != nil {
			if activePending != nil && (errors.Is(err, context.Canceled) || sessCtx.Err() != nil) {
				backoff = 1 * time.Second
				continue
			}
			p.logger.Warn("hub relay connection lost, reconnecting", "error", err, "backoff", backoff)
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

func (p *Proxy) connectHubOnce(ctx context.Context) error {
	targetURL := p.currentHubURL()
	tok := p.currentToken()
	dialTimeout := 10 * time.Second

	p.upstreamMu.Lock()
	if p.pendingSwitch != nil {
		targetURL = p.pendingSwitch.targetURL
		if p.pendingSwitch.targetToken != "" {
			tok = p.pendingSwitch.targetToken
		}
		rem := time.Until(p.pendingSwitch.deadline)
		if rem < 500*time.Millisecond {
			p.upstreamMu.Unlock()
			return errors.New("upstream switch deadline exceeded")
		}
		if rem < dialTimeout {
			dialTimeout = rem
		}
	}
	p.upstreamMu.Unlock()

	if strings.TrimSpace(targetURL) == "" {
		return errors.New("hub_url is required")
	}
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+tok)
	headers.Set("X-PierWard-Proxy-ID", p.currentProxyID())
	headers.Set("X-PierWard-Protocol-Version", "1")

	dialer := websocket.Dialer{HandshakeTimeout: dialTimeout}
	dialCtx, dialCancel := context.WithTimeout(ctx, dialTimeout)
	conn, resp, err := dialer.DialContext(dialCtx, targetURL, headers)
	dialCancel()
	if err != nil {
		return fmt.Errorf("dial hub proxy ws: %s", formatDialError(resp, err))
	}
	localIP := ""
	if ta, ok := conn.LocalAddr().(*net.TCPAddr); ok && ta.IP != nil && !ta.IP.IsLoopback() && !ta.IP.IsUnspecified() {
		localIP = ta.IP.String()
	}
	p.hubMu.Lock()
	p.hubLocalIP = localIP
	p.hubMu.Unlock()
	tr := protocol.NewWSTransport(conn)
	defer func() { _ = tr.Close() }()
	return p.RunWithHubTransport(ctx, tr)
}

// RunWithHubTransport sends proxy.register and relays envelopes between Hub and connected downstream agents.
func (p *Proxy) RunWithHubTransport(ctx context.Context, hubTr protocol.Transport) error {
	if hubTr == nil {
		return errors.New("hub transport is nil")
	}

	p.hubMu.Lock()
	p.hubTr = hubTr
	p.hubMu.Unlock()
	defer func() {
		p.hubMu.Lock()
		if p.hubTr == hubTr {
			p.hubTr = nil
		}
		p.hubMu.Unlock()
		p.closeAllDownstream()
		p.closeAllHTTPStreams()
	}()

	hostname, _ := os.Hostname()
	p.hubMu.RLock()
	localIP := p.hubLocalIP
	p.hubMu.RUnlock()

	p.upstreamMu.Lock()
	activeHubURL := p.hubURL
	if p.pendingSwitch != nil {
		activeHubURL = p.pendingSwitch.targetURL
	}
	fb := p.fallbackReport
	p.upstreamMu.Unlock()

	proxyID := p.currentProxyID()
	regPayload := protocol.ProxyRegisterPayload{
		ProxyID:           proxyID,
		Name:              p.currentProxyName(),
		Description:       p.currentProxyDescription(),
		PreserveProxyName: p.shouldPreserveName(),
		Version:           ProxyVersion,
		Hostname:   strings.TrimSpace(hostname),
		IPAddress:  localIP,
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		HubURL:     protocol.SanitizeUpstreamURL(activeHubURL),
		ListenAddr: strings.TrimSpace(p.cfg.ListenAddr),
		TLSEnabled: p.cfg.TLSCertFile != "" && p.cfg.TLSKeyFile != "",
	}
	if fb != nil {
		regPayload.UpstreamFallbackError = fb.message
		regPayload.UpstreamFallbackTarget = fb.targetURL
		regPayload.UpstreamFallbackAt = fb.failedAt
	}

	regEnv, err := protocol.NewEnvelope(proxyID, "hub", protocol.TypeProxyRegister, regPayload)
	if err != nil {
		return err
	}
	if err := p.sendToHub(ctx, regEnv); err != nil {
		return fmt.Errorf("send proxy.register: %w", err)
	}
	p.logger.Info("Proxy-Agent registered with Hub", "proxy_id", proxyID)

	logStreamCtx, cancelLogStream := context.WithCancel(ctx)
	defer cancelLogStream()
	if lf := strings.TrimSpace(p.cfg.LogFile); lf != "" && !strings.EqualFold(lf, "none") {
		logging.SafeGo(p.logger, "proxy-log-streamer", func() {
			p.streamProxyLogFile(logStreamCtx, lf)
		})
	}

	for {
		env, err := hubTr.Receive(ctx)
		if err != nil {
			return err
		}

		if env.Type == protocol.TypeProxyRouteError {
			var routeErr protocol.ProxyRouteErrorPayload
			if dErr := protocol.DecodePayload(env, &routeErr); dErr == nil && routeErr.TargetID != "" {
				p.logger.Warn("hub reported proxy route/auth error", "target_id", routeErr.TargetID, "reason", routeErr.Reason)
				if strings.Contains(strings.ToLower(routeErr.Reason), "unauthorized") {
					p.disconnectAgent(routeErr.TargetID)
				}
			}
			continue
		}

		if env.Type == protocol.TypeProxyHTTPHead || env.Type == protocol.TypeProxyHTTPChunk || env.Type == protocol.TypeProxyHTTPEnd {
			p.deliverHTTPStream(ctx, env)
			continue
		}

		if env.Type == protocol.TypeProxyWelcome {
			var welcome protocol.ProxyWelcomePayload
			_ = protocol.DecodePayload(env, &welcome)
			p.handleProxyWelcome(activeHubURL, welcome)
			continue
		}

		if env.Type == protocol.TypeProxyRemoteInstallAgent {
			reqEnv := env
			logging.SafeGo(p.logger, "proxy-remote-install-agent", func() {
				p.handleRemoteInstallAgent(ctx, reqEnv)
			})
			continue
		}

		targetID := strings.TrimSpace(env.TargetID)
		if targetID == "" {
			continue
		}
		curProxyID := p.currentProxyID()
		if targetID == curProxyID || targetID == p.cfg.ProxyID {
			switch env.Type {
			case protocol.TypeAgentSelfUpdate:
				reqEnv := env
				logging.SafeGo(p.logger, "proxy-self-update", func() {
					p.handleSelfUpdate(ctx, reqEnv)
				})
			case protocol.TypeAgentReconfigureUpstream:
				reqEnv := env
				logging.SafeGo(p.logger, "proxy-reconfigure-upstream", func() {
					p.handleReconfigureUpstream(ctx, reqEnv)
				})
			case protocol.TypeAgentUpdateMetadata:
				reqEnv := env
				logging.SafeGo(p.logger, "proxy-update-metadata", func() {
					p.handleUpdateMetadata(ctx, reqEnv)
				})
			}
			continue
		}

		env.HopCount++
		if env.HopCount > protocol.MaxHopCount {
			p.sendRouteErrorToHub(ctx, targetID, env.SourceID, "hop_count limit exceeded", env.HopCount)
			continue
		}

		p.agentsMu.RLock()
		ds := p.agents[targetID]
		p.agentsMu.RUnlock()
		if ds == nil {
			p.sendRouteErrorToHub(ctx, targetID, env.SourceID, "target agent not connected to proxy", env.HopCount)
			continue
		}

		if err := ds.send(ctx, env); err != nil {
			p.sendRouteErrorToHub(ctx, targetID, env.SourceID, fmt.Sprintf("deliver to agent failed: %v", err), env.HopCount)
		}
	}
}

// AcceptAgentTransport registers a downstream Agent transport and forwards all valid envelopes upstream.
func (p *Proxy) AcceptAgentTransport(ctx context.Context, agentID, authToken string, agentTr protocol.Transport) error {
	return p.AcceptAgentTransportWithRemoteIP(ctx, agentID, authToken, "", agentTr)
}

// AcceptAgentTransportWithRemoteIP registers a downstream Agent transport with its observed peer IP.
func (p *Proxy) AcceptAgentTransportWithRemoteIP(ctx context.Context, agentID, authToken, remoteIP string, agentTr protocol.Transport) error {
	if agentID == "" || authToken == "" || agentTr == nil {
		return errors.New("agentID, authToken, and transport are required")
	}

	ds := &downstreamAgent{id: agentID, tr: agentTr}

	p.agentsMu.Lock()
	if old, exists := p.agents[agentID]; exists {
		_ = old.tr.Close()
	}
	p.agents[agentID] = ds
	p.agentsMu.Unlock()

	defer func() {
		replaced := false
		p.agentsMu.Lock()
		if cur, ok := p.agents[agentID]; ok && cur == ds {
			delete(p.agents, agentID)
		} else {
			replaced = true
		}
		p.agentsMu.Unlock()
		_ = agentTr.Close()
		if !replaced && p.hasHubConnection() {
			discEnv, err := protocol.NewEnvelope(p.cfg.ProxyID, "hub", protocol.TypeProxyAgentStatus, protocol.ProxyAgentStatusPayload{
				ProxyID: p.cfg.ProxyID,
				AgentID: agentID,
				Status:  "disconnected",
			})
			if err == nil {
				_ = p.sendToHub(context.Background(), discEnv)
			}
		}
	}()

	connEnv, err := protocol.NewEnvelope(p.cfg.ProxyID, "hub", protocol.TypeProxyAgentStatus, protocol.ProxyAgentStatusPayload{
		ProxyID:   p.cfg.ProxyID,
		AgentID:   agentID,
		Status:    "connected",
		AuthToken: authToken,
		RemoteIP:  remoteIP,
	})
	if err != nil {
		return err
	}
	if err := p.sendToHub(ctx, connEnv); err != nil {
		return err
	}

	for {
		env, err := agentTr.Receive(ctx)
		if err != nil {
			return err
		}
		if env.SourceID == "" {
			env.SourceID = agentID
		}
		if env.TargetID == "" {
			env.TargetID = "hub"
		}
		env.HopCount++
		if env.HopCount > protocol.MaxHopCount {
			errEnv, eErr := protocol.NewEnvelope(p.cfg.ProxyID, agentID, protocol.TypeProxyRouteError, protocol.ProxyRouteErrorPayload{
				TargetID: env.TargetID,
				SourceID: env.SourceID,
				Reason:   "hop_count limit exceeded",
				HopCount: env.HopCount,
			})
			if eErr == nil {
				_ = ds.send(ctx, errEnv)
			}
			continue
		}

		if err := p.sendToHub(ctx, env); err != nil {
			return err
		}
	}
}

func (p *Proxy) sendRouteErrorToHub(ctx context.Context, targetID, sourceID, reason string, hop int) {
	errEnv, err := protocol.NewEnvelope(p.cfg.ProxyID, "hub", protocol.TypeProxyRouteError, protocol.ProxyRouteErrorPayload{
		TargetID: targetID,
		SourceID: sourceID,
		Reason:   reason,
		HopCount: hop,
	})
	if err == nil {
		_ = p.sendToHub(ctx, errEnv)
	}
}

func (p *Proxy) disconnectAgent(agentID string) {
	p.agentsMu.Lock()
	ds := p.agents[agentID]
	delete(p.agents, agentID)
	p.agentsMu.Unlock()
	if ds != nil {
		_ = ds.tr.Close()
	}
}

func (p *Proxy) closeAllDownstream() {
	p.agentsMu.Lock()
	all := make([]*downstreamAgent, 0, len(p.agents))
	for id, ds := range p.agents {
		all = append(all, ds)
		delete(p.agents, id)
	}
	p.agentsMu.Unlock()
	for _, ds := range all {
		_ = ds.tr.Close()
	}
}

// ConnectedAgentCount returns the number of currently bridged downstream agents.
func (p *Proxy) ConnectedAgentCount() int {
	p.agentsMu.RLock()
	defer p.agentsMu.RUnlock()
	return len(p.agents)
}

func (p *Proxy) registerHTTPStream(streamID string) *httpTunnelSlot {
	slot := &httpTunnelSlot{
		ch:     make(chan protocol.Envelope, 32),
		closed: make(chan struct{}),
	}
	p.httpMu.Lock()
	p.httpStreams[streamID] = slot
	p.httpMu.Unlock()
	return slot
}

func (p *Proxy) unregisterHTTPStream(streamID string) {
	p.httpMu.Lock()
	slot, ok := p.httpStreams[streamID]
	if ok {
		delete(p.httpStreams, streamID)
	}
	p.httpMu.Unlock()
	if ok {
		slot.close()
	}
}

func (p *Proxy) closeAllHTTPStreams() {
	p.httpMu.Lock()
	slots := make([]*httpTunnelSlot, 0, len(p.httpStreams))
	for id, s := range p.httpStreams {
		slots = append(slots, s)
		delete(p.httpStreams, id)
	}
	p.httpMu.Unlock()
	for _, s := range slots {
		s.close()
	}
}

func (p *Proxy) deliverHTTPStream(ctx context.Context, env protocol.Envelope) {
	streamID := strings.TrimSpace(env.StreamID)
	if streamID == "" {
		return
	}
	p.httpMu.Lock()
	slot := p.httpStreams[streamID]
	p.httpMu.Unlock()
	if slot == nil {
		return
	}
	select {
	case slot.ch <- env:
	case <-slot.closed:
	case <-ctx.Done():
	}
}

func (p *Proxy) handleRegistryProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !p.hasHubConnection() {
		http.Error(w, "upstream hub connection unavailable", http.StatusServiceUnavailable)
		return
	}

	streamID := uuid.NewString()
	slot := p.registerHTTPStream(streamID)
	endedCleanly := false
	defer func() {
		p.unregisterHTTPStream(streamID)
		if !endedCleanly && p.hasHubConnection() {
			abEnv, err := protocol.NewEnvelope(p.cfg.ProxyID, "hub", protocol.TypeProxyHTTPAbort, protocol.ProxyHTTPAbortPayload{
				Reason: "downstream http client closed",
			})
			if err == nil {
				abEnv.StreamID = streamID
				_ = p.sendToHub(context.Background(), abEnv)
			}
		}
	}()

	reqEnv, err := protocol.NewEnvelope(p.cfg.ProxyID, "hub", protocol.TypeProxyHTTPRequest, protocol.ProxyHTTPRequestPayload{
		Method:        r.Method,
		Path:          r.URL.Path,
		RawQuery:      r.URL.RawQuery,
		Accept:        r.Header.Get("Accept"),
		Authorization: r.Header.Get("Authorization"),
		AgentID:       r.Header.Get("X-PierWard-Agent-ID"),
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	reqEnv.StreamID = streamID
	if err := p.sendToHub(r.Context(), reqEnv); err != nil {
		http.Error(w, fmt.Sprintf("forward registry request to hub: %v", err), http.StatusBadGateway)
		return
	}

	flusher, _ := w.(http.Flusher)
	headReceived := false

	for {
		select {
		case <-r.Context().Done():
			return
		case <-slot.closed:
			if !headReceived {
				http.Error(w, "upstream hub tunnel closed", http.StatusBadGateway)
			}
			return
		case env := <-slot.ch:
			switch env.Type {
			case protocol.TypeProxyHTTPHead:
				var head protocol.ProxyHTTPHeadPayload
				if dErr := protocol.DecodePayload(env, &head); dErr != nil {
					if !headReceived {
						http.Error(w, "invalid tunneled response head", http.StatusBadGateway)
					}
					return
				}
				for k, v := range head.Headers {
					w.Header().Set(k, v)
				}
				status := head.StatusCode
				if status <= 0 {
					status = http.StatusOK
				}
				w.WriteHeader(status)
				headReceived = true

			case protocol.TypeProxyHTTPChunk:
				var chunk protocol.ProxyHTTPChunkPayload
				if dErr := protocol.DecodePayload(env, &chunk); dErr != nil {
					return
				}
				if !headReceived {
					w.WriteHeader(http.StatusOK)
					headReceived = true
				}
				if len(chunk.Data) > 0 {
					if _, wErr := w.Write(chunk.Data); wErr != nil {
						return
					}
					if flusher != nil {
						flusher.Flush()
					}
				}

			case protocol.TypeProxyHTTPEnd:
				var end protocol.ProxyHTTPEndPayload
				_ = protocol.DecodePayload(env, &end)
				if end.Error != "" && !headReceived {
					http.Error(w, end.Error, http.StatusBadGateway)
				}
				endedCleanly = true
				return
			}
		}
	}
}

func (p *Proxy) handleSelfUpdate(ctx context.Context, req protocol.Envelope) {
	var payload protocol.AgentSelfUpdatePayload
	var rpcRes protocol.RPCResult
	shouldRestart := false

	if err := protocol.DecodePayload(req, &payload); err != nil {
		rpcRes = protocol.RPCResult{
			Success: false,
			Error:   &protocol.ErrorInfo{Code: "INVALID_PAYLOAD", Message: err.Error()},
		}
	} else {
		var (
			res protocol.AgentSelfUpdateResult
			err error
		)
		if p.cfg.SelfUpdateLauncher != nil {
			res, err = p.cfg.SelfUpdateLauncher(ctx, payload)
		} else {
			res, err = p.performSelfUpdate(ctx, payload)
			if err == nil && res.Status == "scheduled" {
				shouldRestart = true
			}
		}
		if err != nil {
			rpcRes = protocol.RPCResult{
				Success: false,
				Error:   &protocol.ErrorInfo{Code: "SELF_UPDATE_FAILED", Message: err.Error()},
			}
		} else {
			raw, mErr := json.Marshal(res)
			if mErr != nil {
				rpcRes = protocol.RPCResult{
					Success: false,
					Error:   &protocol.ErrorInfo{Code: "MARSHAL_ERROR", Message: mErr.Error()},
				}
			} else {
				rpcRes = protocol.RPCResult{Success: true, Data: raw}
			}
		}
	}

	reply, rErr := protocol.NewReply(req, p.cfg.ProxyID, protocol.ResultType(req.Type), rpcRes)
	if rErr == nil {
		_ = p.sendToHub(ctx, reply)
	}
	if shouldRestart {
		if p.cfg.OnRestartRequested != nil {
			p.cfg.OnRestartRequested()
		} else {
			updater.ScheduleSelfRestart(1500*time.Millisecond, "PierWardProxy", nil)
		}
	}
}

func (p *Proxy) performSelfUpdate(ctx context.Context, payload protocol.AgentSelfUpdatePayload) (protocol.AgentSelfUpdateResult, error) {
	if strings.TrimSpace(payload.BinaryURL) == "" {
		return protocol.AgentSelfUpdateResult{}, errors.New("binary_url is required for proxy self-update")
	}
	exePath, err := os.Executable()
	if err != nil {
		return protocol.AgentSelfUpdateResult{}, err
	}
	downloadURL := updater.ResolveUpdateURL(p.currentHubURL(), payload.BinaryURL)
	headers := http.Header{}
	if tok := strings.TrimSpace(p.currentToken()); tok != "" {
		headers.Set("Authorization", "Bearer "+tok)
	}
	if strings.TrimSpace(p.cfg.ProxyID) != "" {
		headers.Set("X-PierWard-Proxy-ID", p.cfg.ProxyID)
	}
	if err := updater.ApplyBinarySelfUpdateWithHeaders(ctx, exePath, downloadURL, payload.ExpectedSHA256, headers); err != nil {
		return protocol.AgentSelfUpdateResult{
			AgentID:    p.cfg.ProxyID,
			DeployMode: "proxy",
			Status:     "failed",
			Message:    err.Error(),
		}, err
	}
	return protocol.AgentSelfUpdateResult{
		AgentID:    p.cfg.ProxyID,
		DeployMode: "proxy",
		Status:     "scheduled",
		Message:    "proxy binary updated atomically; restarting proxy",
	}, nil
}

func (p *Proxy) handleProxyWelcome(connectedURL string, welcome protocol.ProxyWelcomePayload) {
	var switchedURL, switchedTok string
	idChanged := false
	p.upstreamMu.Lock()
	p.fallbackReport = nil
	if wID := strings.TrimSpace(welcome.ProxyID); wID != "" && wID != p.proxyID {
		p.proxyID = wID
		idChanged = true
	}
	if p.pendingSwitch != nil && connectedURL == p.pendingSwitch.targetURL {
		p.hubURL = p.pendingSwitch.targetURL
		p.hubURLConfigured = true
		nextTok := strings.TrimSpace(welcome.ProxyToken)
		if nextTok == "" {
			nextTok = p.pendingSwitch.targetToken
		}
		if nextTok != "" {
			p.token = nextTok
		}
		switchedURL = p.hubURL
		switchedTok = p.token
		p.pendingSwitch = nil
	} else if tok := strings.TrimSpace(welcome.ProxyToken); tok != "" {
		p.token = tok
	}
	curURL := p.hubURL
	configured := p.hubURLConfigured
	curTok := p.token
	p.upstreamMu.Unlock()

	if switchedURL != "" {
		p.persistState(switchedURL, true, switchedTok)
		if p.cfg.OnUpstreamUpdated != nil {
			p.cfg.OnUpstreamUpdated(switchedURL, switchedTok)
		}
	} else if strings.TrimSpace(welcome.ProxyToken) != "" || idChanged {
		p.persistState(curURL, configured, curTok)
	}
}

func (p *Proxy) handleReconfigureUpstream(ctx context.Context, req protocol.Envelope) {
	var payload protocol.ReconfigureUpstreamPayload
	var rpcRes protocol.RPCResult
	startProbe := false
	var probeTargetURL, probeToken string
	var probeTimeoutSec int

	if err := protocol.DecodePayload(req, &payload); err != nil {
		rpcRes = protocol.RPCResult{
			Success: false,
			Error:   &protocol.ErrorInfo{Code: "INVALID_PAYLOAD", Message: err.Error()},
		}
	} else if targetURL, nErr := protocol.NormalizeUpstreamWSURL(payload.TargetURL, "proxy", "ws", "8090"); nErr != nil {
		rpcRes = protocol.RPCResult{
			Success: false,
			Error:   &protocol.ErrorInfo{Code: "INVALID_INPUT", Message: nErr.Error()},
		}
	} else {
		timeoutSec := payload.FallbackTimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = 120
		}
		if timeoutSec > 600 {
			timeoutSec = 600
		}
		p.upstreamMu.Lock()
		if name := strings.TrimSpace(payload.AgentName); name != "" {
			p.proxyName = name
			p.preserveName = true
		}
		if payload.AgentDescription != "" {
			p.proxyDescription = strings.TrimSpace(payload.AgentDescription)
		}
		p.upstreamMu.Unlock()

		prevURL := p.currentHubURL()
		prevTok := p.currentToken()
		nextTok := strings.TrimSpace(payload.Token)
		if nextTok == "" {
			nextTok = prevTok
		}

		if payload.RemoveFromOldHub {
			res := protocol.ReconfigureUpstreamResult{
				Accepted:           true,
				PreviousURL:        protocol.SanitizeUpstreamURL(prevURL),
				TargetURL:          protocol.SanitizeUpstreamURL(targetURL),
				FallbackTimeoutSec: timeoutSec,
				Message:            "Probing target Hub; will keep current Hub if unreachable",
			}
			raw, mErr := json.Marshal(res)
			if mErr != nil {
				rpcRes = protocol.RPCResult{
					Success: false,
					Error:   &protocol.ErrorInfo{Code: "MARSHAL_ERROR", Message: mErr.Error()},
				}
			} else {
				rpcRes = protocol.RPCResult{Success: true, Data: raw}
				startProbe = true
				probeTargetURL = targetURL
				probeToken = nextTok
				probeTimeoutSec = timeoutSec
			}
		} else {
			p.upstreamMu.Lock()
			p.pendingSwitch = &pendingUpstreamSwitch{
				previousURL:   prevURL,
				previousToken: prevTok,
				targetURL:     targetURL,
				targetToken:   nextTok,
				deadline:      time.Now().Add(time.Duration(timeoutSec) * time.Second),
				timeoutSec:    timeoutSec,
			}
			p.fallbackReport = nil
			p.upstreamMu.Unlock()

			res := protocol.ReconfigureUpstreamResult{
				Accepted:           true,
				PreviousURL:        protocol.SanitizeUpstreamURL(prevURL),
				TargetURL:          protocol.SanitizeUpstreamURL(targetURL),
				FallbackTimeoutSec: timeoutSec,
				Message:            "Switching upstream Hub; will roll back automatically if unreachable",
			}
			raw, mErr := json.Marshal(res)
			if mErr != nil {
				rpcRes = protocol.RPCResult{
					Success: false,
					Error:   &protocol.ErrorInfo{Code: "MARSHAL_ERROR", Message: mErr.Error()},
				}
			} else {
				rpcRes = protocol.RPCResult{Success: true, Data: raw}
				logging.SafeGo(p.logger, "proxy-upstream-switch", func() {
					time.Sleep(150 * time.Millisecond)
					p.cancelHubSession()
				})
			}
		}
	}

	reply, rErr := protocol.NewReply(req, p.currentProxyID(), protocol.ResultType(req.Type), rpcRes)
	if rErr == nil {
		_ = p.sendToHub(ctx, reply)
	}
	if startProbe {
		logging.SafeGo(p.logger, "proxy-migration-probe", func() {
			p.runMigrationProbe(ctx, probeTargetURL, probeToken, probeTimeoutSec)
		})
	}
}

func (p *Proxy) runMigrationProbe(ctx context.Context, targetURL, targetToken string, timeoutSec int) {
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
		headers.Set("X-PierWard-Proxy-ID", p.currentProxyID())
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

		localIP := ""
		if ta, ok := conn.LocalAddr().(*net.TCPAddr); ok && ta.IP != nil && !ta.IP.IsLoopback() && !ta.IP.IsUnspecified() {
			localIP = ta.IP.String()
		}
		probeTr := protocol.NewWSTransport(conn)
		hostname, _ := os.Hostname()
		curID := p.currentProxyID()

		regEnv, rErr := protocol.NewEnvelope(curID, "hub", protocol.TypeProxyRegister, protocol.ProxyRegisterPayload{
			ProxyID:           curID,
			Name:              p.currentProxyName(),
			Description:       p.currentProxyDescription(),
			PreserveProxyName: true,
			Version:           ProxyVersion,
			Hostname:   strings.TrimSpace(hostname),
			IPAddress:  localIP,
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			HubURL:     sanitizedTarget,
			ListenAddr: strings.TrimSpace(p.cfg.ListenAddr),
			TLSEnabled: p.cfg.TLSCertFile != "" && p.cfg.TLSKeyFile != "",
		})
		if rErr != nil || probeTr.Send(ctx, regEnv) != nil {
			_ = probeTr.Close()
			continue
		}

		// Wait for proxy.welcome from target Hub (up to 10s).
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		var welcome protocol.ProxyWelcomePayload
		welcomed := false
		for {
			env, recvErr := probeTr.Receive(ctx)
			if recvErr != nil {
				errStr := fmt.Sprintf("wait for proxy.welcome on target Hub: %v", recvErr)
				if lastErr == "" || !isTimeoutLikeError(errStr) || isTimeoutLikeError(lastErr) {
					lastErr = errStr
				}
				break
			}
			if env.Type == protocol.TypeProxyWelcome {
				_ = protocol.DecodePayload(env, &welcome)
				welcomed = true
				break
			}
		}
		_ = probeTr.Close()
		if !welcomed {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}

		finalID := curID
		if wID := strings.TrimSpace(welcome.ProxyID); wID != "" {
			finalID = wID
		}
		finalTok := targetToken
		if wTok := strings.TrimSpace(welcome.ProxyToken); wTok != "" {
			finalTok = wTok
		}

		p.upstreamMu.Lock()
		p.proxyID = finalID
		p.hubURL = targetURL
		p.hubURLConfigured = true
		p.token = finalTok
		p.pendingSwitch = nil
		p.fallbackReport = nil
		p.upstreamMu.Unlock()

		p.persistState(targetURL, true, finalTok)
		if p.cfg.OnUpstreamUpdated != nil {
			p.cfg.OnUpstreamUpdated(targetURL, finalTok)
		}

		if swEnv, sErr := protocol.NewEnvelope(curID, "hub", protocol.TypeAgentUpstreamSwitched, protocol.AgentUpstreamSwitchedPayload{
			TargetURL:        sanitizedTarget,
			RemoveFromOldHub: true,
		}); sErr == nil {
			_ = p.sendToHub(ctx, swEnv)
		}

		p.cancelHubSession()
		return
	}

	if lastErr == "" {
		lastErr = "connection timed out"
	}
	errMsg := fmt.Sprintf("Target Hub %s was unreachable within %ds; stayed on current Hub (%s)", sanitizedTarget, timeoutSec, lastErr)
	p.logger.Warn("proxy migration probe timed out; keeping current hub", "target_url", sanitizedTarget, "error", lastErr)
	if env, err := protocol.NewEnvelope(p.currentProxyID(), "hub", protocol.TypeAgentUpstreamError, protocol.AgentUpstreamErrorPayload{
		TargetURL: sanitizedTarget,
		Message:   errMsg,
		FailedAt:  time.Now().UTC().Format(time.RFC3339),
	}); err == nil {
		_ = p.sendToHub(ctx, env)
	}
}

func (p *Proxy) handleUpdateMetadata(ctx context.Context, req protocol.Envelope) {
	var payload protocol.AgentUpdateMetadataPayload
	var rpcRes protocol.RPCResult
	if err := protocol.DecodePayload(req, &payload); err != nil {
		rpcRes = protocol.RPCResult{
			Success: false,
			Error:   &protocol.ErrorInfo{Code: "INVALID_PAYLOAD", Message: err.Error()},
		}
	} else {
		p.upstreamMu.Lock()
		if name := strings.TrimSpace(payload.Name); name != "" {
			p.proxyName = name
			p.preserveName = true
		}
		p.proxyDescription = strings.TrimSpace(payload.Description)
		curURL := p.hubURL
		configured := p.hubURLConfigured
		curTok := p.token
		p.upstreamMu.Unlock()
		p.persistState(curURL, configured, curTok)
		raw, _ := json.Marshal(map[string]any{"ok": true})
		rpcRes = protocol.RPCResult{Success: true, Data: raw}
	}
	replySourceID := p.currentProxyID()
	if reqTarget := strings.TrimSpace(req.TargetID); reqTarget != "" && reqTarget != "hub" {
		replySourceID = reqTarget
	}
	if reply, rErr := protocol.NewReply(req, replySourceID, protocol.ResultType(req.Type), rpcRes); rErr == nil {
		_ = p.sendToHub(ctx, reply)
	}
}

func (p *Proxy) fetchHubHTTPStream(ctx context.Context, path, rawQuery string) (io.ReadCloser, error) {
	if !p.hasHubConnection() {
		return nil, errors.New("upstream hub connection unavailable")
	}
	streamID := uuid.NewString()
	slot := p.registerHTTPStream(streamID)

	reqEnv, err := protocol.NewEnvelope(p.currentProxyID(), "hub", protocol.TypeProxyHTTPRequest, protocol.ProxyHTTPRequestPayload{
		Method:        http.MethodGet,
		Path:          path,
		RawQuery:      rawQuery,
		Authorization: "Bearer " + p.currentToken(),
		AgentID:       p.currentProxyID(),
	})
	if err != nil {
		p.unregisterHTTPStream(streamID)
		return nil, err
	}
	reqEnv.StreamID = streamID
	if err := p.sendToHub(ctx, reqEnv); err != nil {
		p.unregisterHTTPStream(streamID)
		return nil, fmt.Errorf("request %s from hub: %w", path, err)
	}

	// Wait for HTTP head first so non-200 errors fail fast before starting remote docker load.
	var head protocol.ProxyHTTPHeadPayload
	headReceived := false
	pr, pw := io.Pipe()

	for !headReceived {
		select {
		case <-ctx.Done():
			p.unregisterHTTPStream(streamID)
			_ = pr.Close()
			return nil, ctx.Err()
		case <-slot.closed:
			p.unregisterHTTPStream(streamID)
			_ = pr.Close()
			return nil, errors.New("upstream hub tunnel closed before response head")
		case env := <-slot.ch:
			switch env.Type {
			case protocol.TypeProxyHTTPHead:
				if dErr := protocol.DecodePayload(env, &head); dErr != nil {
					p.unregisterHTTPStream(streamID)
					_ = pr.Close()
					return nil, errors.New("invalid tunneled HTTP head from hub")
				}
				headReceived = true
				if head.StatusCode >= 400 {
					p.unregisterHTTPStream(streamID)
					_ = pr.Close()
					return nil, fmt.Errorf("hub returned HTTP %d for %s", head.StatusCode, path)
				}
			case protocol.TypeProxyHTTPEnd:
				var end protocol.ProxyHTTPEndPayload
				_ = protocol.DecodePayload(env, &end)
				p.unregisterHTTPStream(streamID)
				_ = pr.Close()
				if end.Error != "" {
					return nil, errors.New(end.Error)
				}
				return nil, errors.New("hub ended stream without sending response body")
			}
		}
	}

	logging.SafeGo(p.logger, "proxy-hub-http-stream-"+streamID, func() {
		endedCleanly := false
		defer func() {
			p.unregisterHTTPStream(streamID)
			if !endedCleanly && p.hasHubConnection() {
				if abEnv, aErr := protocol.NewEnvelope(p.currentProxyID(), "hub", protocol.TypeProxyHTTPAbort, protocol.ProxyHTTPAbortPayload{
					Reason: "proxy consumer closed",
				}); aErr == nil {
					abEnv.StreamID = streamID
					_ = p.sendToHub(context.Background(), abEnv)
				}
			}
		}()
		for {
			select {
			case <-ctx.Done():
				_ = pw.CloseWithError(ctx.Err())
				return
			case <-slot.closed:
				_ = pw.CloseWithError(errors.New("hub tunnel closed mid-stream"))
				return
			case env := <-slot.ch:
				switch env.Type {
				case protocol.TypeProxyHTTPChunk:
					var chunk protocol.ProxyHTTPChunkPayload
					if dErr := protocol.DecodePayload(env, &chunk); dErr != nil {
						_ = pw.CloseWithError(dErr)
						return
					}
					if len(chunk.Data) > 0 {
						if _, wErr := pw.Write(chunk.Data); wErr != nil {
							return
						}
					}
				case protocol.TypeProxyHTTPEnd:
					var end protocol.ProxyHTTPEndPayload
					_ = protocol.DecodePayload(env, &end)
					endedCleanly = true
					if end.Error != "" {
						_ = pw.CloseWithError(errors.New(end.Error))
					} else {
						_ = pw.Close()
					}
					return
				}
			}
		}
	})

	return pr, nil
}

func (p *Proxy) handleRemoteInstallAgent(ctx context.Context, req protocol.Envelope) {
	var payload protocol.ProxyRemoteInstallPayload
	var rpcRes protocol.RPCResult

	if err := protocol.DecodePayload(req, &payload); err != nil {
		rpcRes = protocol.RPCResult{
			Success: false,
			Error:   &protocol.ErrorInfo{Code: "INVALID_PAYLOAD", Message: err.Error()},
		}
	} else {
		tarPath := strings.TrimSpace(payload.ImageTarPath)
		if tarPath == "" {
			tarPath = "/api/v1/system/agent-image-tar"
		}
		res, err := remoteinstall.InstallOverSSH(ctx, remoteinstall.Request{
			Host:                 payload.Host,
			Port:                 payload.Port,
			Username:             payload.Username,
			AuthMethod:           payload.AuthMethod,
			Password:             payload.Password,
			PrivateKey:           payload.PrivateKey,
			PrivateKeyPassphrase: payload.PrivateKeyPassphrase,
			UseSudo:              payload.UseSudo,
			AgentID:              payload.AgentID,
			AgentName:            payload.AgentName,
			StacksDir:            payload.StacksDir,
			ReplaceExisting:      payload.ReplaceExisting,
			HubURL:               payload.HubURL,
			EnrollToken:          payload.EnrollToken,
			ImageRef:             payload.ImageRef,
			ConnectTimeout:       2 * time.Second,
		}, func(tCtx context.Context, osName, arch string) (io.ReadCloser, error) {
			q := url.Values{}
			q.Set("os", osName)
			q.Set("arch", arch)
			return p.fetchHubHTTPStream(tCtx, tarPath, q.Encode())
		})
		if err != nil {
			rpcRes = protocol.RPCResult{
				Success: false,
				Error:   &protocol.ErrorInfo{Code: "REMOTE_INSTALL_FAILED", Message: err.Error()},
			}
		} else {
			out := protocol.ProxyRemoteInstallResult{
				AgentID:         res.AgentID,
				AgentName:       res.AgentName,
				TargetHost:      res.TargetHost,
				Arch:            res.Arch,
				DockerVersion:   res.DockerVersion,
				ContainerID:     res.ContainerID,
				Connected:       res.Connected,
				ContainerStatus: res.ContainerStatus,
				ContainerLogs:   res.ContainerLogs,
				Steps:           res.Steps,
			}
			raw, mErr := json.Marshal(out)
			if mErr != nil {
				rpcRes = protocol.RPCResult{
					Success: false,
					Error:   &protocol.ErrorInfo{Code: "MARSHAL_ERROR", Message: mErr.Error()},
				}
			} else {
				rpcRes = protocol.RPCResult{Success: true, Data: raw}
			}
		}
	}

	replySourceID := p.currentProxyID()
	if reqTarget := strings.TrimSpace(req.TargetID); reqTarget != "" && reqTarget != "hub" {
		replySourceID = reqTarget
	}
	if reply, rErr := protocol.NewReply(req, replySourceID, protocol.ResultType(req.Type), rpcRes); rErr == nil {
		_ = p.sendToHub(ctx, reply)
	}
}

func (p *Proxy) streamProxyLogFile(ctx context.Context, path string) {
	const initialTailBytes int64 = 64 * 1024
	const maxBatchEntries = 100

	var offset int64 = -1
	var partial string

	flushOnce := func() {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()

		info, err := f.Stat()
		if err != nil {
			return
		}
		size := info.Size()
		if offset < 0 {
			if size > initialTailBytes {
				offset = size - initialTailBytes
			} else {
				offset = 0
			}
		} else if size < offset {
			// File was truncated or rotated.
			offset = 0
			partial = ""
		}
		if size == offset {
			return
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return
		}
		chunk, err := io.ReadAll(io.LimitReader(f, 256*1024))
		if err != nil || len(chunk) == 0 {
			return
		}
		offset += int64(len(chunk))

		data := partial + string(chunk)
		lines := strings.Split(data, "\n")
		if !strings.HasSuffix(data, "\n") {
			partial = lines[len(lines)-1]
			lines = lines[:len(lines)-1]
		} else {
			partial = ""
			lines = lines[:len(lines)-1]
		}
		if len(lines) == 0 {
			return
		}

		pid := p.currentProxyID()
		nowStr := time.Now().UTC().Format(time.RFC3339Nano)
		batch := make([]protocol.LogBatchEntry, 0, maxBatchEntries)
		sendBatch := func() {
			if len(batch) == 0 {
				return
			}
			env, eErr := protocol.NewEnvelope(pid, "hub", protocol.TypeLogsBatch, protocol.LogsBatchPayload{
				Entries: batch,
			})
			if eErr == nil {
				_ = p.sendToHub(ctx, env)
			}
			batch = make([]protocol.LogBatchEntry, 0, maxBatchEntries)
		}

		for _, line := range lines {
			line = strings.TrimRight(line, "\r")
			if strings.TrimSpace(line) == "" {
				continue
			}
			batch = append(batch, protocol.LogBatchEntry{
				ContainerID:   pid,
				ContainerName: "pierward-proxy",
				StackName:     "_proxy",
				Stream:        "stderr",
				Timestamp:     nowStr,
				Line:          line,
			})
			if len(batch) >= maxBatchEntries {
				sendBatch()
			}
		}
		sendBatch()
	}

	// Brief delay so proxy.welcome can update proxyID before first log batch.
	select {
	case <-ctx.Done():
		return
	case <-time.After(500 * time.Millisecond):
	}
	flushOnce()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			flushOnce()
		}
	}
}
