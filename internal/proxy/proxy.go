package proxy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"pierward/internal/logging"
	"pierward/internal/protocol"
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
	Token              string
	ListenAddr         string
	TLSCertFile        string
	TLSKeyFile         string
	Logger             *slog.Logger
	SelfUpdateLauncher func(ctx context.Context, payload protocol.AgentSelfUpdatePayload) (protocol.AgentSelfUpdateResult, error)
	OnRestartRequested func()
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

	hubMu      sync.RWMutex
	hubTr      protocol.Transport
	hubSend    sync.Mutex
	hubLocalIP string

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
		cfg:         cfg,
		logger:      logger,
		agents:      make(map[string]*downstreamAgent),
		httpStreams: make(map[string]*httpTunnelSlot),
		upgrader: websocket.Upgrader{
			CheckOrigin: func(_ *http.Request) bool { return true },
		},
	}, nil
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
		err := p.connectHubOnce(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			p.logger.Warn("hub relay connection lost, reconnecting", "error", err, "backoff", backoff)
			jitter := time.Duration(float64(backoff) * (0.8 + rand.Float64()*0.4))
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
	if strings.TrimSpace(p.cfg.HubURL) == "" {
		return errors.New("hub_url is required")
	}
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+p.cfg.Token)
	headers.Set("X-PierWard-Proxy-ID", p.cfg.ProxyID)
	headers.Set("X-PierWard-Protocol-Version", "1")

	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, _, err := dialer.DialContext(ctx, p.cfg.HubURL, headers)
	if err != nil {
		return fmt.Errorf("dial hub proxy ws: %w", err)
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

	regEnv, err := protocol.NewEnvelope(p.cfg.ProxyID, "hub", protocol.TypeProxyRegister, protocol.ProxyRegisterPayload{
		ProxyID:   p.cfg.ProxyID,
		Name:      p.cfg.Name,
		Version:   ProxyVersion,
		Hostname:  strings.TrimSpace(hostname),
		IPAddress: localIP,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	})
	if err != nil {
		return err
	}
	if err := p.sendToHub(ctx, regEnv); err != nil {
		return fmt.Errorf("send proxy.register: %w", err)
	}
	p.logger.Info("Proxy-Agent registered with Hub", "proxy_id", p.cfg.ProxyID)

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

		targetID := strings.TrimSpace(env.TargetID)
		if targetID == "" {
			continue
		}
		if targetID == p.cfg.ProxyID {
			if env.Type == protocol.TypeAgentSelfUpdate {
				reqEnv := env
				logging.SafeGo(p.logger, "proxy-self-update", func() {
					p.handleSelfUpdate(ctx, reqEnv)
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
	downloadURL := updater.ResolveUpdateURL(p.cfg.HubURL, payload.BinaryURL)
	headers := http.Header{}
	if strings.TrimSpace(p.cfg.Token) != "" {
		headers.Set("Authorization", "Bearer "+p.cfg.Token)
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
