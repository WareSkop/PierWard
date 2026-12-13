package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"pierward/internal/logging"
	"pierward/internal/protocol"

	"github.com/google/uuid"
)

type UIEvent struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

type ConnectedAgent struct {
	ID         string
	Dispatcher *protocol.Dispatcher
	Transport  protocol.Transport
}

// AgentManager tracks connected agents, routes RPC/streams, and broadcasts UI events.
type AgentManager struct {
	store *Store

	mu                  sync.RWMutex
	agents              map[string]*ConnectedAgent
	subscribers         map[chan UIEvent]struct{}
	onLogsBatch         func(ctx context.Context, agentID string, payload protocol.LogsBatchPayload)
	onMetricsBatch      func(ctx context.Context, agentID string, payload protocol.MetricsBatchPayload)
	onStackImport       func(ctx context.Context, agentID string, payload protocol.AgentImportStacksPayload) (protocol.AgentImportStacksResult, error)
	onAgentMigratedAway func(ctx context.Context, agentID string, targetURL string) error
	httpTunnelHandler   http.Handler
}

func NewAgentManager(store *Store) *AgentManager {
	return &AgentManager{
		store:       store,
		agents:      make(map[string]*ConnectedAgent),
		subscribers: make(map[chan UIEvent]struct{}),
	}
}

// SetHTTPTunnelHandler registers the Hub HTTP handler invoked for proxy-tunneled /v2/ registry requests.
func (m *AgentManager) SetHTTPTunnelHandler(h http.Handler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.httpTunnelHandler = h
}

// SetTelemetryHandlers registers callbacks invoked asynchronously when agents push logs or metrics batches.
func (m *AgentManager) SetTelemetryHandlers(
	onLogs func(ctx context.Context, agentID string, payload protocol.LogsBatchPayload),
	onMetrics func(ctx context.Context, agentID string, payload protocol.MetricsBatchPayload),
) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onLogsBatch = onLogs
	m.onMetricsBatch = onMetrics
}

// SetStackImportHandler registers the callback invoked when a migrating agent sends its stacks to the Hub.
func (m *AgentManager) SetStackImportHandler(fn func(ctx context.Context, agentID string, payload protocol.AgentImportStacksPayload) (protocol.AgentImportStacksResult, error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onStackImport = fn
}

// SetAgentMigratedAwayHandler registers the callback invoked when an agent or proxy confirms migration to another Hub.
func (m *AgentManager) SetAgentMigratedAwayHandler(fn func(ctx context.Context, agentID string, targetURL string) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onAgentMigratedAway = fn
}

func (m *AgentManager) SubscribeEvents() (chan UIEvent, func()) {
	ch := make(chan UIEvent, 64)
	m.mu.Lock()
	m.subscribers[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.subscribers, ch)
		close(ch)
		m.mu.Unlock()
	}
}

func (m *AgentManager) Broadcast(event string, data any) {
	ev := UIEvent{Event: event, Data: data}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for ch := range m.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
}

func selectCommunicationIP(remoteIP, reportedIP string) string {
	rIP := net.ParseIP(strings.TrimSpace(remoteIP))
	repIP := net.ParseIP(strings.TrimSpace(reportedIP))
	if rIP != nil && !rIP.IsLoopback() && !rIP.IsUnspecified() {
		return rIP.String()
	}
	if repIP != nil && !repIP.IsLoopback() && !repIP.IsUnspecified() {
		return repIP.String()
	}
	if rIP != nil {
		return rIP.String()
	}
	if repIP != nil {
		return repIP.String()
	}
	return ""
}

func applyUpstreamCapabilities(existingCaps, newCaps map[string]any, reportedHubURL, fallbackErr, fallbackTarget, fallbackAt string) (hasNewError bool) {
	if sanitized := protocol.SanitizeUpstreamURL(reportedHubURL); sanitized != "" {
		newCaps["hub_url"] = sanitized
	} else if prevURL, ok := existingCaps["hub_url"]; ok {
		newCaps["hub_url"] = prevURL
	}
	if strings.TrimSpace(fallbackErr) != "" {
		if strings.TrimSpace(fallbackAt) == "" {
			fallbackAt = time.Now().UTC().Format(time.RFC3339)
		}
		newCaps["upstream_error"] = map[string]any{
			"target_url": protocol.SanitizeUpstreamURL(fallbackTarget),
			"message":    strings.TrimSpace(fallbackErr),
			"failed_at":  strings.TrimSpace(fallbackAt),
		}
		return true
	}
	if _, switching := existingCaps["upstream_switch"]; !switching {
		if prevErr, ok := existingCaps["upstream_error"]; ok {
			newCaps["upstream_error"] = prevErr
		}
	}
	return false
}

// AttachTransport registers an Agent transport (WebSocket or in-memory PipeTransport) and runs its message loop.
// If issuedToken is non-empty, it is delivered to the Agent in agent.welcome.
func (m *AgentManager) AttachTransport(ctx context.Context, agentID, initialName, issuedToken string, tr protocol.Transport) error {
	return m.AttachTransportWithRemoteIP(ctx, agentID, initialName, issuedToken, "", tr)
}

// AttachTransportWithRemoteIP registers an Agent transport with the observed peer IP of the Hub/Proxy connection.
func (m *AgentManager) AttachTransportWithRemoteIP(ctx context.Context, agentID, initialName, issuedToken, remoteIP string, tr protocol.Transport) error {
	disp := protocol.NewDispatcher("hub", tr)
	ca := &ConnectedAgent{
		ID:         agentID,
		Dispatcher: disp,
		Transport:  tr,
	}

	disp.Handle(protocol.TypeAgentHello, func(hCtx context.Context, req protocol.Envelope) (any, error) {
		var hello protocol.AgentHelloPayload
		if err := protocol.DecodePayload(req, &hello); err != nil {
			return nil, err
		}
		name := hello.AgentName
		if name == "" {
			name = initialName
		}
		if name == "" {
			name = agentID
		}
		caps := map[string]any{
			"agent_version":    hello.AgentVersion,
			"deploy_mode":      hello.DeployMode,
			"container_id":     hello.ContainerID,
			"runtime_version":  hello.RuntimeVersion,
			"compose_provider": hello.ComposeProvider,
			"restic_version":   hello.ResticVersion,
			"stacks_dir":       hello.StacksDir,
		}
		var existingCaps map[string]any
		if existing, gErr := m.store.GetAgent(hCtx, agentID); gErr == nil {
			existingCaps = existing.Capabilities
		}
		hasNewErr := applyUpstreamCapabilities(existingCaps, caps, hello.HubURL, hello.UpstreamFallbackError, hello.UpstreamFallbackTarget, hello.UpstreamFallbackAt)
		_ = m.store.UpsertAgent(hCtx, AgentRecord{
			ID:           agentID,
			Name:         name,
			Description:  strings.TrimSpace(hello.AgentDescription),
			Hostname:     strings.TrimSpace(hello.Hostname),
			IPAddress:    selectCommunicationIP(remoteIP, hello.IPAddress),
			Status:       "online",
			OS:           hello.OS,
			Arch:         hello.Arch,
			RuntimeType:  hello.Runtime,
			Rootless:     hello.Rootless,
			LastSeenAt:   time.Now().UTC().Format(time.RFC3339),
			Capabilities: caps,
		})
		if hello.PreserveAgentName && strings.TrimSpace(hello.AgentName) != "" {
			preservedName := strings.TrimSpace(hello.AgentName)
			var descPtr *string
			if d := strings.TrimSpace(hello.AgentDescription); d != "" {
				descPtr = &d
			}
			_ = m.store.UpdateAgentMetadata(hCtx, agentID, &preservedName, descPtr)
		}
		if hasNewErr {
			m.Broadcast("agent.upstream_error", map[string]any{
				"agent_id": agentID,
				"error":    caps["upstream_error"],
			})
		}
		m.Broadcast("agent.status", map[string]any{"agent_id": agentID, "status": "online"})
		return protocol.AgentWelcomePayload{
			AgentID:             agentID,
			AgentToken:          issuedToken,
			HeartbeatIntervalMs: 15000,
		}, nil
	})

	disp.Handle(protocol.TypeAgentHeartbeat, func(hCtx context.Context, _ protocol.Envelope) (any, error) {
		_ = m.store.UpdateAgentStatus(hCtx, agentID, "online")
		return nil, nil
	})

	disp.Handle(protocol.TypeLogsBatch, func(hCtx context.Context, env protocol.Envelope) (any, error) {
		var p protocol.LogsBatchPayload
		if err := protocol.DecodePayload(env, &p); err != nil {
			return nil, err
		}
		m.mu.RLock()
		fn := m.onLogsBatch
		m.mu.RUnlock()
		if fn != nil {
			fn(hCtx, agentID, p)
		}
		return nil, nil
	})

	disp.Handle(protocol.TypeMetricsBatch, func(hCtx context.Context, env protocol.Envelope) (any, error) {
		var p protocol.MetricsBatchPayload
		if err := protocol.DecodePayload(env, &p); err != nil {
			return nil, err
		}
		m.mu.RLock()
		fn := m.onMetricsBatch
		m.mu.RUnlock()
		if fn != nil {
			fn(hCtx, agentID, p)
		}
		return nil, nil
	})

	disp.Handle(protocol.TypeAgentImportStacks, func(hCtx context.Context, env protocol.Envelope) (any, error) {
		var p protocol.AgentImportStacksPayload
		if err := protocol.DecodePayload(env, &p); err != nil {
			return nil, err
		}
		m.mu.RLock()
		fn := m.onStackImport
		m.mu.RUnlock()
		if fn == nil {
			return protocol.AgentImportStacksResult{}, nil
		}
		return fn(hCtx, agentID, p)
	})

	disp.Handle(protocol.TypeAgentUpstreamSwitched, func(hCtx context.Context, env protocol.Envelope) (any, error) {
		var p protocol.AgentUpstreamSwitchedPayload
		if err := protocol.DecodePayload(env, &p); err != nil {
			return nil, err
		}
		if !p.RemoveFromOldHub {
			return map[string]any{"removed": false}, nil
		}
		m.mu.RLock()
		cur := m.agents[agentID]
		fn := m.onAgentMigratedAway
		m.mu.RUnlock()
		if cur != ca {
			return map[string]any{"removed": false}, nil
		}
		if fn != nil {
			if err := fn(hCtx, agentID, p.TargetURL); err != nil {
				return nil, err
			}
		}
		return map[string]any{"removed": true}, nil
	})

	disp.Handle(protocol.TypeAgentUpstreamError, func(hCtx context.Context, env protocol.Envelope) (any, error) {
		var p protocol.AgentUpstreamErrorPayload
		if err := protocol.DecodePayload(env, &p); err != nil {
			return nil, err
		}
		errObj := map[string]any{
			"target_url": protocol.SanitizeUpstreamURL(p.TargetURL),
			"message":    strings.TrimSpace(p.Message),
			"failed_at":  strings.TrimSpace(p.FailedAt),
		}
		_ = m.store.UpdateAgentCapabilities(hCtx, agentID, func(caps map[string]any) {
			delete(caps, "upstream_switch")
			caps["upstream_error"] = errObj
		})
		m.Broadcast("agent.upstream_error", map[string]any{
			"agent_id": agentID,
			"error":    errObj,
		})
		return nil, nil
	})

	m.mu.Lock()
	if old, ok := m.agents[agentID]; ok {
		_ = old.Transport.Close()
	}
	m.agents[agentID] = ca
	m.mu.Unlock()

	err := disp.Run(ctx)

	m.mu.Lock()
	if cur, ok := m.agents[agentID]; ok && cur == ca {
		delete(m.agents, agentID)
	}
	m.mu.Unlock()

	_ = m.store.UpdateAgentStatus(context.Background(), agentID, "offline")
	m.Broadcast("agent.status", map[string]any{"agent_id": agentID, "status": "offline"})
	return err
}

type bridgedProxyAgent struct {
	agentID   string
	cancel    context.CancelFunc
	proxySide protocol.Transport
}

// ProxyAuthFunc verifies a downstream agent connecting through a Proxy-Agent.
type ProxyAuthFunc func(ctx context.Context, agentID, rawToken string) (resolvedAgentID, initialName, issuedToken string, err error)

// AttachProxyTransport manages a Proxy-Agent connection and bridges each connected downstream agent
// over an isolated in-memory PipePair into AttachTransport so all RPCs and streams work identically.
func (m *AgentManager) AttachProxyTransport(ctx context.Context, proxyID, proxyName string, tr protocol.Transport, authFn ProxyAuthFunc) error {
	return m.AttachProxyTransportWithRemoteIP(ctx, proxyID, proxyName, "", tr, authFn)
}

// AttachProxyTransportWithRemoteIP manages a Proxy-Agent connection with the observed peer IP.
func (m *AgentManager) AttachProxyTransportWithRemoteIP(ctx context.Context, proxyID, proxyName, remoteIP string, tr protocol.Transport, authFn ProxyAuthFunc) error {
	return m.AttachProxyTransportWithTokenAndRemoteIP(ctx, proxyID, proxyName, "", remoteIP, tr, authFn)
}

// AttachProxyTransportWithTokenAndRemoteIP manages a Proxy-Agent connection with an optional issued enrollment token and observed peer IP.
func (m *AgentManager) AttachProxyTransportWithTokenAndRemoteIP(ctx context.Context, proxyID, proxyName, issuedToken, remoteIP string, tr protocol.Transport, authFn ProxyAuthFunc) error {
	if tr == nil {
		return fmt.Errorf("proxy transport is nil")
	}
	var (
		bridgedMu       sync.RWMutex
		bridged         = make(map[string]*bridgedProxyAgent)
		tunnelMu        sync.Mutex
		tunnelCancels   = make(map[string]context.CancelFunc)
		sendMu          sync.Mutex
	)
	sendToProxy := func(sCtx context.Context, env protocol.Envelope) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return tr.Send(sCtx, env)
	}

	proxyHubSide, proxyPipeSide := protocol.NewPipePair(64)
	proxyDisp := protocol.NewDispatcher("hub", proxyHubSide)
	proxyCA := &ConnectedAgent{
		ID:         proxyID,
		Dispatcher: proxyDisp,
		Transport:  proxyHubSide,
	}
	proxyDisp.Handle(protocol.TypeLogsBatch, func(hCtx context.Context, env protocol.Envelope) (any, error) {
		var p protocol.LogsBatchPayload
		if err := protocol.DecodePayload(env, &p); err != nil {
			return nil, err
		}
		m.mu.RLock()
		fn := m.onLogsBatch
		m.mu.RUnlock()
		if fn != nil {
			fn(hCtx, proxyID, p)
		}
		return nil, nil
	})
	proxyDisp.Handle(protocol.TypeAgentUpstreamSwitched, func(hCtx context.Context, env protocol.Envelope) (any, error) {
		var p protocol.AgentUpstreamSwitchedPayload
		if err := protocol.DecodePayload(env, &p); err != nil {
			return nil, err
		}
		if !p.RemoveFromOldHub {
			return map[string]any{"removed": false}, nil
		}
		m.mu.RLock()
		cur := m.agents[proxyID]
		fn := m.onAgentMigratedAway
		m.mu.RUnlock()
		if cur != proxyCA {
			return map[string]any{"removed": false}, nil
		}
		if fn != nil {
			if err := fn(hCtx, proxyID, p.TargetURL); err != nil {
				return nil, err
			}
		}
		return map[string]any{"removed": true}, nil
	})
	proxyDisp.Handle(protocol.TypeAgentUpstreamError, func(hCtx context.Context, env protocol.Envelope) (any, error) {
		var p protocol.AgentUpstreamErrorPayload
		if err := protocol.DecodePayload(env, &p); err != nil {
			return nil, err
		}
		errObj := map[string]any{
			"target_url": protocol.SanitizeUpstreamURL(p.TargetURL),
			"message":    strings.TrimSpace(p.Message),
			"failed_at":  strings.TrimSpace(p.FailedAt),
		}
		_ = m.store.UpdateAgentCapabilities(hCtx, proxyID, func(caps map[string]any) {
			delete(caps, "upstream_switch")
			caps["upstream_error"] = errObj
		})
		m.Broadcast("agent.upstream_error", map[string]any{
			"agent_id": proxyID,
			"error":    errObj,
		})
		return nil, nil
	})
	proxyCtrlCtx, proxyCtrlCancel := context.WithCancel(ctx)

	m.mu.Lock()
	if old, ok := m.agents[proxyID]; ok {
		_ = old.Transport.Close()
	}
	m.agents[proxyID] = proxyCA
	m.mu.Unlock()

	logging.SafeGo(slog.Default(), "proxy-ctrl-disp-"+proxyID, func() {
		_ = proxyDisp.Run(proxyCtrlCtx)
		_ = proxyPipeSide.Close()
	})
	logging.SafeGo(slog.Default(), "proxy-ctrl-egress-"+proxyID, func() {
		for {
			outEnv, rErr := proxyPipeSide.Receive(proxyCtrlCtx)
			if rErr != nil {
				return
			}
			if strings.TrimSpace(outEnv.TargetID) == "" || outEnv.TargetID == "hub" {
				outEnv.TargetID = proxyID
			}
			if sErr := sendToProxy(proxyCtrlCtx, outEnv); sErr != nil {
				return
			}
		}
	})

	cleanupAll := func() {
		proxyCtrlCancel()
		_ = proxyPipeSide.Close()
		m.mu.Lock()
		if cur, ok := m.agents[proxyID]; ok && cur == proxyCA {
			delete(m.agents, proxyID)
		}
		m.mu.Unlock()

		bridgedMu.Lock()
		all := make([]*bridgedProxyAgent, 0, len(bridged))
		for id, b := range bridged {
			all = append(all, b)
			delete(bridged, id)
		}
		bridgedMu.Unlock()
		for _, b := range all {
			b.cancel()
			_ = b.proxySide.Close()
		}
		tunnelMu.Lock()
		tCancels := make([]context.CancelFunc, 0, len(tunnelCancels))
		for id, cancel := range tunnelCancels {
			tCancels = append(tCancels, cancel)
			delete(tunnelCancels, id)
		}
		tunnelMu.Unlock()
		for _, cancel := range tCancels {
			cancel()
		}
		_ = m.store.UpdateAgentStatus(context.Background(), proxyID, "offline")
		m.Broadcast("agent.status", map[string]any{"agent_id": proxyID, "status": "offline"})
	}
	defer cleanupAll()

	closeBridged := func(agentID string) {
		bridgedMu.Lock()
		old, ok := bridged[agentID]
		if ok {
			delete(bridged, agentID)
		}
		bridgedMu.Unlock()
		if ok {
			old.cancel()
			_ = old.proxySide.Close()
		}
	}

	var existingProxyCaps map[string]any
	if existing, gErr := m.store.GetAgent(ctx, proxyID); gErr == nil {
		existingProxyCaps = existing.Capabilities
	}
	initCaps := map[string]any{"deploy_mode": "proxy", "role": "proxy"}
	if prevURL, ok := existingProxyCaps["hub_url"]; ok {
		initCaps["hub_url"] = prevURL
	}
	if prevErr, ok := existingProxyCaps["upstream_error"]; ok {
		initCaps["upstream_error"] = prevErr
	}
	_ = m.store.UpsertAgent(ctx, AgentRecord{
		ID:           proxyID,
		Name:         proxyName,
		IPAddress:    selectCommunicationIP(remoteIP, ""),
		Status:       "online",
		RuntimeType:  "proxy",
		LastSeenAt:   time.Now().UTC().Format(time.RFC3339),
		Capabilities: initCaps,
	})
	m.Broadcast("agent.status", map[string]any{"agent_id": proxyID, "status": "online"})

	for {
		env, err := tr.Receive(ctx)
		if err != nil {
			return err
		}

		switch env.Type {
		case protocol.TypeProxyRegister:
			var reg protocol.ProxyRegisterPayload
			if dErr := protocol.DecodePayload(env, &reg); dErr == nil {
				name := reg.Name
				if name == "" {
					name = proxyName
				}
				caps := map[string]any{
					"agent_version": reg.Version,
					"deploy_mode":   "proxy",
					"role":          "proxy",
					"listen_addr":   strings.TrimSpace(reg.ListenAddr),
					"tls_enabled":   reg.TLSEnabled,
				}
				var curCaps map[string]any
				if existing, gErr := m.store.GetAgent(ctx, proxyID); gErr == nil {
					curCaps = existing.Capabilities
				}
				hasNewErr := applyUpstreamCapabilities(curCaps, caps, reg.HubURL, reg.UpstreamFallbackError, reg.UpstreamFallbackTarget, reg.UpstreamFallbackAt)
				_ = m.store.UpsertAgent(ctx, AgentRecord{
					ID:           proxyID,
					Name:         name,
					Description:  strings.TrimSpace(reg.Description),
					Hostname:     strings.TrimSpace(reg.Hostname),
					IPAddress:    selectCommunicationIP(remoteIP, reg.IPAddress),
					Status:       "online",
					OS:           reg.OS,
					Arch:         reg.Arch,
					RuntimeType:  "proxy",
					LastSeenAt:   time.Now().UTC().Format(time.RFC3339),
					Capabilities: caps,
				})
				if reg.PreserveProxyName && strings.TrimSpace(reg.Name) != "" {
					preservedName := strings.TrimSpace(reg.Name)
					var descPtr *string
					if d := strings.TrimSpace(reg.Description); d != "" {
						descPtr = &d
					}
					_ = m.store.UpdateAgentMetadata(ctx, proxyID, &preservedName, descPtr)
				}
				if hasNewErr {
					m.Broadcast("agent.upstream_error", map[string]any{
						"agent_id": proxyID,
						"error":    caps["upstream_error"],
					})
				}
				m.Broadcast("agent.status", map[string]any{"agent_id": proxyID, "status": "online", "version": reg.Version})

				welcomeEnv, wErr := protocol.NewEnvelope("hub", proxyID, protocol.TypeProxyWelcome, protocol.ProxyWelcomePayload{
					ProxyID:    proxyID,
					ProxyToken: issuedToken,
				})
				if wErr == nil {
					_ = sendToProxy(ctx, welcomeEnv)
					issuedToken = ""
				}
			}

		case protocol.TypeProxyAgentStatus:
			var st protocol.ProxyAgentStatusPayload
			if dErr := protocol.DecodePayload(env, &st); dErr != nil {
				continue
			}
			if strings.EqualFold(st.Status, "disconnected") {
				closeBridged(st.AgentID)
				continue
			}
			if !strings.EqualFold(st.Status, "connected") {
				continue
			}

			resolvedID := st.AgentID
			initialName := st.AgentID
			issuedToken := ""
			if authFn != nil {
				var aErr error
				resolvedID, initialName, issuedToken, aErr = authFn(ctx, st.AgentID, st.AuthToken)
				if aErr != nil {
					errEnv, eErr := protocol.NewEnvelope("hub", proxyID, protocol.TypeProxyRouteError, protocol.ProxyRouteErrorPayload{
						TargetID: st.AgentID,
						SourceID: "hub",
						Reason:   "unauthorized: " + aErr.Error(),
					})
					if eErr == nil {
						_ = sendToProxy(ctx, errEnv)
					}
					continue
				}
			}

			closeBridged(resolvedID)
			_ = m.store.UpdateAgentProxyID(ctx, resolvedID, proxyID)

			hubSide, proxySide := protocol.NewPipePair(128)
			aCtx, aCancel := context.WithCancel(ctx)
			b := &bridgedProxyAgent{
				agentID:   resolvedID,
				cancel:    aCancel,
				proxySide: proxySide,
			}
			bridgedMu.Lock()
			bridged[resolvedID] = b
			bridgedMu.Unlock()

			logging.SafeGo(slog.Default(), "proxy-bridge-attach-"+resolvedID, func() {
				_ = m.AttachTransportWithRemoteIP(aCtx, resolvedID, initialName, issuedToken, st.RemoteIP, hubSide)
				_ = proxySide.Close()
			})

			logging.SafeGo(slog.Default(), "proxy-bridge-egress-"+resolvedID, func() {
				defer closeBridged(resolvedID)
				for {
					outEnv, rErr := proxySide.Receive(aCtx)
					if rErr != nil {
						return
					}
					if strings.TrimSpace(outEnv.TargetID) == "" || outEnv.TargetID == "hub" {
						outEnv.TargetID = resolvedID
					}
					if sErr := sendToProxy(aCtx, outEnv); sErr != nil {
						return
					}
				}
			})

		case protocol.TypeProxyRouteError:
			continue

		case protocol.TypeProxyHTTPRequest:
			var req protocol.ProxyHTTPRequestPayload
			if dErr := protocol.DecodePayload(env, &req); dErr != nil {
				continue
			}
			streamID := strings.TrimSpace(env.StreamID)
			if streamID == "" {
				continue
			}
			m.mu.RLock()
			handler := m.httpTunnelHandler
			m.mu.RUnlock()

			tCtx, tCancel := context.WithCancel(ctx)
			tunnelMu.Lock()
			tunnelCancels[streamID] = tCancel
			tunnelMu.Unlock()

			logging.SafeGo(slog.Default(), "proxy-http-tunnel-"+streamID, func() {
				defer func() {
					tCancel()
					tunnelMu.Lock()
					delete(tunnelCancels, streamID)
					tunnelMu.Unlock()
				}()

				endStream := func(errMsg string) {
					endEnv, eErr := protocol.NewEnvelope("hub", proxyID, protocol.TypeProxyHTTPEnd, protocol.ProxyHTTPEndPayload{Error: errMsg})
					if eErr == nil {
						endEnv.StreamID = streamID
						_ = sendToProxy(context.Background(), endEnv)
					}
				}

				if handler == nil {
					endStream("hub http tunnel handler not configured")
					return
				}
				allowedPath := strings.HasPrefix(req.Path, "/v2") ||
					strings.HasPrefix(req.Path, "/api/v1/system/release-assets/") ||
					strings.HasPrefix(req.Path, "/api/v1/system/agent-image-tar")
				if (req.Method != http.MethodGet && req.Method != http.MethodHead) || !allowedPath {
					endStream("only read-only GET/HEAD /v2/, /api/v1/system/release-assets/, or /api/v1/system/agent-image-tar requests may be tunneled")
					return
				}

				u := &url.URL{Path: req.Path, RawQuery: req.RawQuery}
				httpReq, hErr := http.NewRequestWithContext(tCtx, req.Method, u.String(), bytes.NewReader(nil))
				if hErr != nil {
					endStream(hErr.Error())
					return
				}
				if req.Accept != "" {
					httpReq.Header.Set("Accept", req.Accept)
				}
				if req.Authorization != "" {
					httpReq.Header.Set("Authorization", req.Authorization)
				}
				if req.AgentID != "" {
					httpReq.Header.Set("X-PierWard-Agent-ID", req.AgentID)
				}

				tw := &proxyTunnelResponseWriter{
					ctx:      tCtx,
					proxyID:  proxyID,
					streamID: streamID,
					hdr:      make(http.Header),
					sendFn:   sendToProxy,
				}
				handler.ServeHTTP(tw, httpReq)
				if !tw.headSent {
					tw.WriteHeader(http.StatusOK)
				}
				endStream("")
			})

		case protocol.TypeProxyHTTPAbort:
			streamID := strings.TrimSpace(env.StreamID)
			if streamID == "" {
				continue
			}
			tunnelMu.Lock()
			if c, ok := tunnelCancels[streamID]; ok {
				c()
				delete(tunnelCancels, streamID)
			}
			tunnelMu.Unlock()

		default:
			srcID := strings.TrimSpace(env.SourceID)
			if srcID == "" {
				continue
			}
			if srcID == proxyID {
				_ = proxyPipeSide.Send(ctx, env)
				continue
			}
			bridgedMu.RLock()
			b := bridged[srcID]
			bridgedMu.RUnlock()
			if b != nil {
				_ = b.proxySide.Send(ctx, env)
			}
		}
	}
}

func (m *AgentManager) GetConnected(agentID string) (*ConnectedAgent, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ca, ok := m.agents[agentID]
	return ca, ok
}

func (m *AgentManager) CallAgent(ctx context.Context, agentID, msgType string, payload any, out any) error {
	ca, ok := m.GetConnected(agentID)
	if !ok {
		return fmt.Errorf("agent %q is offline", agentID)
	}
	return ca.Dispatcher.CallRPC(ctx, agentID, msgType, payload, out)
}

func (m *AgentManager) CallAgentWithOutput(
	ctx context.Context,
	agentID, msgType string,
	payload any,
	out any,
	onLine func(protocol.StackOutputPayload),
) error {
	return m.callAgentWithStream(ctx, agentID, msgType, payload, out, func(env protocol.Envelope) {
		if env.Type != protocol.TypeStackOutput || onLine == nil {
			return
		}
		var line protocol.StackOutputPayload
		if err := protocol.DecodePayload(env, &line); err == nil {
			onLine(line)
		}
	})
}

func (m *AgentManager) CallAgentWithRestoreProgress(
	ctx context.Context,
	agentID, msgType string,
	payload any,
	out any,
	onProgress func(protocol.BackupRestoreProgressPayload),
) error {
	return m.callAgentWithStream(ctx, agentID, msgType, payload, out, func(env protocol.Envelope) {
		if env.Type != protocol.TypeBackupRestoreProgress || onProgress == nil {
			return
		}
		var ev protocol.BackupRestoreProgressPayload
		if err := protocol.DecodePayload(env, &ev); err == nil {
			onProgress(ev)
		}
	})
}

func (m *AgentManager) callAgentWithStream(
	ctx context.Context,
	agentID, msgType string,
	payload any,
	out any,
	onStream func(protocol.Envelope),
) error {
	ca, ok := m.GetConnected(agentID)
	if !ok {
		return fmt.Errorf("agent %q is offline", agentID)
	}

	streamID := uuid.NewString()
	rawCh := make(chan protocol.Envelope, 256)
	ca.Dispatcher.OnStream(streamID, rawCh)

	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		for env := range rawCh {
			if onStream != nil {
				onStream(env)
			}
		}
	}()

	reqEnv, err := protocol.NewEnvelope("hub", agentID, msgType, payload)
	if err != nil {
		ca.Dispatcher.OffStream(streamID)
		close(rawCh)
		<-pumpDone
		return err
	}
	reqEnv.StreamID = streamID

	resp, err := ca.Dispatcher.Call(ctx, reqEnv)
	ca.Dispatcher.OffStream(streamID)
	close(rawCh)
	<-pumpDone
	if err != nil {
		return err
	}

	var res protocol.RPCResult
	if err := protocol.DecodePayload(resp, &res); err != nil {
		return err
	}
	if !res.Success {
		if res.Error != nil {
			return fmt.Errorf("%s: %s", res.Error.Code, res.Error.Message)
		}
		return errors.New("rpc failed")
	}
	if out != nil && len(res.Data) > 0 {
		if err := json.Unmarshal(res.Data, out); err != nil {
			return fmt.Errorf("decode rpc data: %w", err)
		}
	}
	return nil
}

func (m *AgentManager) OpenContainerExec(
	ctx context.Context,
	agentID, containerID string,
	cmd []string,
	rows, cols int,
) (<-chan protocol.ExecOutputPayload, func(string) error, func(int, int) error, func(), error) {
	ca, ok := m.GetConnected(agentID)
	if !ok {
		return nil, nil, nil, nil, fmt.Errorf("agent %q is offline", agentID)
	}

	streamID := uuid.NewString()
	rawCh := make(chan protocol.Envelope, 128)
	outCh := make(chan protocol.ExecOutputPayload, 128)
	ca.Dispatcher.OnStream(streamID, rawCh)

	reqEnv, err := protocol.NewEnvelope("hub", agentID, protocol.TypeExecStart, protocol.ExecStartPayload{
		ContainerID: containerID,
		Cmd:         cmd,
		Rows:        rows,
		Cols:        cols,
	})
	if err != nil {
		ca.Dispatcher.OffStream(streamID)
		return nil, nil, nil, nil, err
	}
	reqEnv.StreamID = streamID

	resp, err := ca.Dispatcher.Call(ctx, reqEnv)
	if err != nil {
		ca.Dispatcher.OffStream(streamID)
		return nil, nil, nil, nil, err
	}
	var rpcRes protocol.RPCResult
	if err := protocol.DecodePayload(resp, &rpcRes); err != nil {
		ca.Dispatcher.OffStream(streamID)
		return nil, nil, nil, nil, err
	}
	if !rpcRes.Success {
		ca.Dispatcher.OffStream(streamID)
		if rpcRes.Error != nil {
			return nil, nil, nil, nil, errors.New(rpcRes.Error.Message)
		}
		return nil, nil, nil, nil, errors.New("exec start failed")
	}

	pumpCtx, cancel := context.WithCancel(ctx)
	go func() {
		defer close(outCh)
		for {
			select {
			case <-pumpCtx.Done():
				return
			case env, ok := <-rawCh:
				if !ok {
					return
				}
				if env.Type != protocol.TypeExecOutput {
					continue
				}
				var out protocol.ExecOutputPayload
				if err := protocol.DecodePayload(env, &out); err == nil {
					select {
					case outCh <- out:
					case <-pumpCtx.Done():
						return
					}
					if out.Closed {
						return
					}
				}
			}
		}
	}()

	sendInput := func(data string) error {
		env, err := protocol.NewEnvelope("hub", agentID, protocol.TypeExecInput, protocol.ExecInputPayload{
			Data: data,
		})
		if err != nil {
			return err
		}
		env.StreamID = streamID
		return ca.Dispatcher.Send(ctx, env)
	}

	resize := func(r, c int) error {
		env, err := protocol.NewEnvelope("hub", agentID, protocol.TypeExecResize, protocol.ExecResizePayload{
			Rows: r,
			Cols: c,
		})
		if err != nil {
			return err
		}
		env.StreamID = streamID
		return ca.Dispatcher.Send(ctx, env)
	}

	var closeOnce sync.Once
	cleanup := func() {
		closeOnce.Do(func() {
			cancel()
			ca.Dispatcher.OffStream(streamID)
			closeCtx, cCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cCancel()
			if env, err := protocol.NewEnvelope("hub", agentID, protocol.TypeExecClose, protocol.ExecClosePayload{StreamID: streamID}); err == nil {
				env.StreamID = streamID
				_ = ca.Dispatcher.Send(closeCtx, env)
			}
		})
	}

	return outCh, sendInput, resize, cleanup, nil
}

func (m *AgentManager) ProxyHTTPToAgent(
	ctx context.Context,
	agentID string,
	req protocol.AgentHTTPRequestPayload,
	onHead func(protocol.AgentHTTPHeadPayload) error,
	onChunk func([]byte) error,
) error {
	ca, ok := m.GetConnected(agentID)
	if !ok {
		return fmt.Errorf("agent %q is offline", agentID)
	}

	streamID := uuid.NewString()
	rawCh := make(chan protocol.Envelope, 128)
	ca.Dispatcher.OnStream(streamID, rawCh)
	defer ca.Dispatcher.OffStream(streamID)

	sendAbort := func(reason string) {
		abortCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if abEnv, err := protocol.NewEnvelope("hub", agentID, protocol.TypeAgentHTTPAbort, protocol.AgentHTTPAbortPayload{Reason: reason}); err == nil {
			abEnv.StreamID = streamID
			_ = ca.Dispatcher.Send(abortCtx, abEnv)
		}
	}

	reqEnv, err := protocol.NewEnvelope("hub", agentID, protocol.TypeAgentHTTPRequest, req)
	if err != nil {
		return err
	}
	reqEnv.StreamID = streamID

	resp, err := ca.Dispatcher.Call(ctx, reqEnv)
	if err != nil {
		return err
	}
	var rpcRes protocol.RPCResult
	if err := protocol.DecodePayload(resp, &rpcRes); err != nil {
		return err
	}
	if !rpcRes.Success {
		if rpcRes.Error != nil {
			return errors.New(rpcRes.Error.Message)
		}
		return errors.New("agent http request rejected")
	}

	for {
		select {
		case <-ctx.Done():
			sendAbort("client disconnected")
			return ctx.Err()
		case env, ok := <-rawCh:
			if !ok {
				return errors.New("agent stream closed")
			}
			switch env.Type {
			case protocol.TypeAgentHTTPHead:
				var head protocol.AgentHTTPHeadPayload
				if err := protocol.DecodePayload(env, &head); err != nil {
					sendAbort("decode head failed")
					return err
				}
				if onHead != nil {
					if err := onHead(head); err != nil {
						sendAbort(err.Error())
						return err
					}
				}
			case protocol.TypeAgentHTTPChunk:
				var chunk protocol.AgentHTTPChunkPayload
				if err := protocol.DecodePayload(env, &chunk); err != nil {
					sendAbort("decode chunk failed")
					return err
				}
				if onChunk != nil && len(chunk.Data) > 0 {
					if err := onChunk(chunk.Data); err != nil {
						sendAbort(err.Error())
						return err
					}
				}
			case protocol.TypeAgentHTTPEnd:
				var end protocol.AgentHTTPEndPayload
				if err := protocol.DecodePayload(env, &end); err == nil && end.Error != "" {
					return errors.New(end.Error)
				}
				return nil
			}
		}
	}
}

func (m *AgentManager) SubscribeContainerLogs(ctx context.Context, agentID, containerID string, tail int) (<-chan protocol.LogLinePayload, func(), error) {
	ca, ok := m.GetConnected(agentID)
	if !ok {
		return nil, nil, fmt.Errorf("agent %q is offline", agentID)
	}

	streamID := uuid.NewString()
	rawCh := make(chan protocol.Envelope, 128)
	outCh := make(chan protocol.LogLinePayload, 128)
	ca.Dispatcher.OnStream(streamID, rawCh)

	reqEnv, err := protocol.NewEnvelope("hub", agentID, protocol.TypeLogsSubscribe, protocol.LogsSubscribePayload{
		ContainerID: containerID,
		Tail:        tail,
	})
	if err != nil {
		ca.Dispatcher.OffStream(streamID)
		return nil, nil, err
	}
	reqEnv.StreamID = streamID

	resp, err := ca.Dispatcher.Call(ctx, reqEnv)
	if err != nil {
		ca.Dispatcher.OffStream(streamID)
		return nil, nil, err
	}
	var rpcRes protocol.RPCResult
	if err := protocol.DecodePayload(resp, &rpcRes); err != nil {
		ca.Dispatcher.OffStream(streamID)
		return nil, nil, err
	}
	if !rpcRes.Success {
		ca.Dispatcher.OffStream(streamID)
		if rpcRes.Error != nil {
			return nil, nil, errors.New(rpcRes.Error.Message)
		}
		return nil, nil, errors.New("logs subscribe failed")
	}

	pumpCtx, cancel := context.WithCancel(ctx)
	go func() {
		defer close(outCh)
		for {
			select {
			case <-pumpCtx.Done():
				return
			case env, ok := <-rawCh:
				if !ok {
					return
				}
				var line protocol.LogLinePayload
				if err := protocol.DecodePayload(env, &line); err == nil {
					select {
					case outCh <- line:
					default:
					}
				}
			}
		}
	}()

	cleanup := func() {
		cancel()
		ca.Dispatcher.OffStream(streamID)
		unsubCtx, uCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer uCancel()
		if unsub, err := protocol.NewEnvelope("hub", agentID, protocol.TypeLogsUnsubscribe, protocol.LogsUnsubscribePayload{StreamID: streamID}); err == nil {
			unsub.StreamID = streamID
			_ = ca.Dispatcher.Send(unsubCtx, unsub)
		}
	}
	return outCh, cleanup, nil
}

func MarshalJSONRaw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

const maxTunnelChunkSize = 256 * 1024

type proxyTunnelResponseWriter struct {
	ctx      context.Context
	proxyID  string
	streamID string
	hdr      http.Header
	sendFn   func(context.Context, protocol.Envelope) error
	headSent bool
	seq      uint64
	sendErr  error
}

func (w *proxyTunnelResponseWriter) Header() http.Header {
	return w.hdr
}

func (w *proxyTunnelResponseWriter) WriteHeader(statusCode int) {
	if w.headSent || w.sendErr != nil {
		return
	}
	w.headSent = true
	flat := make(map[string]string, len(w.hdr))
	for k, vals := range w.hdr {
		if len(vals) > 0 {
			flat[k] = vals[0]
		}
	}
	headEnv, err := protocol.NewEnvelope("hub", w.proxyID, protocol.TypeProxyHTTPHead, protocol.ProxyHTTPHeadPayload{
		StatusCode: statusCode,
		Headers:    flat,
	})
	if err != nil {
		w.sendErr = err
		return
	}
	headEnv.StreamID = w.streamID
	w.sendErr = w.sendFn(w.ctx, headEnv)
}

func (w *proxyTunnelResponseWriter) Write(p []byte) (int, error) {
	if !w.headSent {
		w.WriteHeader(http.StatusOK)
	}
	if w.sendErr != nil {
		return 0, w.sendErr
	}
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > maxTunnelChunkSize {
			n = maxTunnelChunkSize
		}
		chunkEnv, err := protocol.NewEnvelope("hub", w.proxyID, protocol.TypeProxyHTTPChunk, protocol.ProxyHTTPChunkPayload{
			Seq:  w.seq,
			Data: append([]byte(nil), p[:n]...),
		})
		if err != nil {
			w.sendErr = err
			return written, err
		}
		chunkEnv.StreamID = w.streamID
		if err := w.sendFn(w.ctx, chunkEnv); err != nil {
			w.sendErr = err
			return written, err
		}
		w.seq++
		written += n
		p = p[n:]
	}
	return written, nil
}

// Compile-time check that proxyTunnelResponseWriter implements http.ResponseWriter.
var _ http.ResponseWriter = (*proxyTunnelResponseWriter)(nil)
var _ = io.Discard
