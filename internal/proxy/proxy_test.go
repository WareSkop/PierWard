package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"pierward/internal/protocol"
)

func TestNewProxyValidation(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("expected error when proxy_id is empty")
	}
	p, err := New(Config{ProxyID: "proxy-1"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if p.cfg.Name == "" {
		t.Fatal("expected fallback hostname Name")
	}
}

func TestProxyHopLimitRoutingAndDisconnect(t *testing.T) {
	p, err := New(Config{ProxyID: "proxy-dmz", Name: "dmz-relay"})
	if err != nil {
		t.Fatal(err)
	}

	hubSide, proxyHubSide := protocol.NewPipePair(16)
	defer hubSide.Close()
	defer proxyHubSide.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() { _ = p.RunWithHubTransport(ctx, proxyHubSide) }()

	// First envelope from proxy must be proxy.register
	regEnv, err := hubSide.Receive(ctx)
	if err != nil || regEnv.Type != protocol.TypeProxyRegister {
		t.Fatalf("expected proxy.register, got %+v err=%v", regEnv, err)
	}

	// Send envelope from Hub targeting unknown agent -> proxy replies with proxy.route_error
	missingEnv, _ := protocol.NewEnvelope("hub", "agent-missing", protocol.TypeStackList, nil)
	if err := hubSide.Send(ctx, missingEnv); err != nil {
		t.Fatal(err)
	}
	routeErrEnv, err := hubSide.Receive(ctx)
	if err != nil || routeErrEnv.Type != protocol.TypeProxyRouteError {
		t.Fatalf("expected proxy.route_error for missing target, got %+v err=%v", routeErrEnv, err)
	}
	var rePayload protocol.ProxyRouteErrorPayload
	_ = protocol.DecodePayload(routeErrEnv, &rePayload)
	if rePayload.TargetID != "agent-missing" || !strings.Contains(rePayload.Reason, "not connected") {
		t.Fatalf("unexpected route error payload: %+v", rePayload)
	}

	// Connect downstream agent
	agentSide, proxyAgentSide := protocol.NewPipePair(16)
	defer agentSide.Close()
	go func() { _ = p.AcceptAgentTransport(ctx, "agent-c", "tok-c", proxyAgentSide) }()

	// Expect proxy.agent_status connected
	stEnv, err := hubSide.Receive(ctx)
	if err != nil || stEnv.Type != protocol.TypeProxyAgentStatus {
		t.Fatalf("expected proxy.agent_status connected, got %+v err=%v", stEnv, err)
	}
	var st protocol.ProxyAgentStatusPayload
	_ = protocol.DecodePayload(stEnv, &st)
	if st.AgentID != "agent-c" || st.Status != "connected" || st.AuthToken != "tok-c" {
		t.Fatalf("unexpected agent_status: %+v", st)
	}

	// Test HopCount limit from downstream agent
	loopEnv, _ := protocol.NewEnvelope("agent-c", "hub", protocol.TypeStackList, nil)
	loopEnv.HopCount = protocol.MaxHopCount
	if err := agentSide.Send(ctx, loopEnv); err != nil {
		t.Fatal(err)
	}
	agentErrEnv, err := agentSide.Receive(ctx)
	if err != nil || agentErrEnv.Type != protocol.TypeProxyRouteError {
		t.Fatalf("expected agent-side hop_count error, got %+v err=%v", agentErrEnv, err)
	}

	// Valid bidirectional forward Hub -> Agent -> Hub
	fwdEnv, _ := protocol.NewEnvelope("hub", "agent-c", protocol.TypeStackList, nil)
	if err := hubSide.Send(ctx, fwdEnv); err != nil {
		t.Fatal(err)
	}
	gotAtAgent, err := agentSide.Receive(ctx)
	if err != nil || gotAtAgent.ID != fwdEnv.ID || gotAtAgent.HopCount != 1 {
		t.Fatalf("expected forwarded envelope with hop=1, got %+v err=%v", gotAtAgent, err)
	}

	replyEnv, _ := protocol.NewReply(gotAtAgent, "agent-c", protocol.ResultType(protocol.TypeStackList), map[string]any{"ok": true})
	if err := agentSide.Send(ctx, replyEnv); err != nil {
		t.Fatal(err)
	}
	gotAtHub, err := hubSide.Receive(ctx)
	if err != nil || gotAtHub.CorrelationID != fwdEnv.ID || gotAtHub.HopCount != 1 {
		t.Fatalf("expected reply at hub with hop=1, got %+v err=%v", gotAtHub, err)
	}

	// Unauthorized route error from Hub disconnects downstream agent
	unauthEnv, _ := protocol.NewEnvelope("hub", "proxy-dmz", protocol.TypeProxyRouteError, protocol.ProxyRouteErrorPayload{
		TargetID: "agent-c",
		Reason:   "unauthorized: invalid agent token",
	})
	if err := hubSide.Send(ctx, unauthEnv); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && p.ConnectedAgentCount() > 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if p.ConnectedAgentCount() != 0 {
		t.Fatalf("expected unauthorized downstream agent to be disconnected")
	}
}

func TestProxyLargeChunkedStreamAndConcurrentControlMessages(t *testing.T) {
	p, err := New(Config{ProxyID: "proxy-stream", Name: "stream-relay"})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hubSide, proxyHubSide := protocol.NewPipePair(64)
	defer hubSide.Close()
	go func() { _ = p.RunWithHubTransport(ctx, proxyHubSide) }()

	regEnv, err := hubSide.Receive(ctx)
	if err != nil || regEnv.Type != protocol.TypeProxyRegister {
		t.Fatalf("expected proxy.register, got %+v err=%v", regEnv, err)
	}

	agentSide, proxyAgentSide := protocol.NewPipePair(64)
	defer agentSide.Close()
	go func() { _ = p.AcceptAgentTransport(ctx, "agent-img", "tok-img", proxyAgentSide) }()

	stEnv, err := hubSide.Receive(ctx)
	if err != nil || stEnv.Type != protocol.TypeProxyAgentStatus {
		t.Fatalf("expected proxy.agent_status, got %+v err=%v", stEnv, err)
	}

	// Simulate Agent dispatcher echoing chunk ACKs and heartbeats
	go func() {
		var received bytes.Buffer
		for {
			env, rErr := agentSide.Receive(ctx)
			if rErr != nil {
				return
			}
			switch env.Type {
			case protocol.TypeImageUploadChunk:
				var chunk protocol.ImageUploadChunkPayload
				if dErr := protocol.DecodePayload(env, &chunk); dErr != nil {
					return
				}
				received.Write(chunk.Data)
				reply, _ := protocol.NewReply(env, "agent-img", protocol.ResultType(env.Type), protocol.RPCResult{
					Success: true,
					Data:    []byte(`{"upload_id":"u1","seq":0}`),
				})
				_ = agentSide.Send(ctx, reply)
			case protocol.TypeAgentHeartbeat:
				reply, _ := protocol.NewReply(env, "agent-img", protocol.ResultType(env.Type), protocol.RPCResult{Success: true})
				_ = agentSide.Send(ctx, reply)
			}
		}
	}()

	// Send > 1 MiB across 5 chunks while interleaving a heartbeat
	const chunkSz = 256 * 1024
	for seq := uint64(0); seq < 5; seq++ {
		payload := bytes.Repeat([]byte{byte('a' + seq)}, chunkSz)
		sum := sha256.Sum256(payload)
		env, _ := protocol.NewEnvelope("hub", "agent-img", protocol.TypeImageUploadChunk, protocol.ImageUploadChunkPayload{
			UploadID: "u1",
			Seq:      seq,
			Data:     payload,
			SHA256:   hex.EncodeToString(sum[:]),
		})
		if err := hubSide.Send(ctx, env); err != nil {
			t.Fatalf("send chunk %d: %v", seq, err)
		}
		if seq == 2 {
			hb, _ := protocol.NewEnvelope("hub", "agent-img", protocol.TypeAgentHeartbeat, protocol.HeartbeatPayload{SentAt: time.Now().UTC()})
			if err := hubSide.Send(ctx, hb); err != nil {
				t.Fatalf("send concurrent heartbeat: %v", err)
			}
		}
	}

	var ackCount, hbCount int
	for ackCount < 5 || hbCount < 1 {
		resp, rErr := hubSide.Receive(ctx)
		if rErr != nil {
			t.Fatalf("receive through proxy failed: %v", rErr)
		}
		if resp.Type == protocol.ResultType(protocol.TypeImageUploadChunk) {
			ackCount++
		} else if resp.Type == protocol.ResultType(protocol.TypeAgentHeartbeat) {
			hbCount++
		}
	}
}

func TestProxySelfUpdateRPC(t *testing.T) {
	var seenPayload protocol.AgentSelfUpdatePayload
	p, err := New(Config{
		ProxyID: "proxy-self",
		Name:    "self-relay",
		SelfUpdateLauncher: func(_ context.Context, payload protocol.AgentSelfUpdatePayload) (protocol.AgentSelfUpdateResult, error) {
			seenPayload = payload
			return protocol.AgentSelfUpdateResult{
				AgentID:    "proxy-self",
				DeployMode: "proxy",
				Status:     "scheduled",
				Message:    "mock proxy updated",
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hubSide, proxyHubSide := protocol.NewPipePair(16)
	defer hubSide.Close()
	go func() { _ = p.RunWithHubTransport(ctx, proxyHubSide) }()

	regEnv, err := hubSide.Receive(ctx)
	if err != nil || regEnv.Type != protocol.TypeProxyRegister {
		t.Fatalf("expected proxy.register, got %+v err=%v", regEnv, err)
	}

	reqEnv, _ := protocol.NewEnvelope("hub", "proxy-self", protocol.TypeAgentSelfUpdate, protocol.AgentSelfUpdatePayload{
		TargetVersion:  "0.2.4",
		BinaryURL:      "/api/v1/system/release-assets/pierward-proxy-linux-amd64",
		ExpectedSHA256: "abc123",
	})
	if err := hubSide.Send(ctx, reqEnv); err != nil {
		t.Fatal(err)
	}

	replyEnv, err := hubSide.Receive(ctx)
	if err != nil {
		t.Fatalf("receive self-update reply: %v", err)
	}
	if replyEnv.Type != protocol.ResultType(protocol.TypeAgentSelfUpdate) || replyEnv.CorrelationID != reqEnv.ID {
		t.Fatalf("unexpected reply envelope: %+v", replyEnv)
	}
	var rpcRes protocol.RPCResult
	if err := protocol.DecodePayload(replyEnv, &rpcRes); err != nil || !rpcRes.Success {
		t.Fatalf("expected successful RPCResult, got %+v err=%v", rpcRes, err)
	}
	var out protocol.AgentSelfUpdateResult
	if err := json.Unmarshal(rpcRes.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Status != "scheduled" || seenPayload.TargetVersion != "0.2.4" || seenPayload.ExpectedSHA256 != "abc123" {
		t.Fatalf("unexpected result/payload: out=%+v payload=%+v", out, seenPayload)
	}
}

func TestProxyReleaseAssetTunnel(t *testing.T) {
	p, err := New(Config{ProxyID: "proxy-tunnel", Name: "tunnel-relay"})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hubSide, proxyHubSide := protocol.NewPipePair(16)
	defer hubSide.Close()
	go func() { _ = p.RunWithHubTransport(ctx, proxyHubSide) }()

	if _, err := hubSide.Receive(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate Hub handling tunneled release asset GET
	go func() {
		env, rErr := hubSide.Receive(ctx)
		if rErr != nil || env.Type != protocol.TypeProxyHTTPRequest {
			return
		}
		var req protocol.ProxyHTTPRequestPayload
		_ = protocol.DecodePayload(env, &req)
		if req.Path != "/api/v1/system/release-assets/pierward-agent-linux-amd64" || req.AgentID != "ag-1" || req.Authorization != "Bearer tok-ag" {
			head, _ := protocol.NewEnvelope("hub", "proxy-tunnel", protocol.TypeProxyHTTPHead, protocol.ProxyHTTPHeadPayload{StatusCode: http.StatusUnauthorized})
			head.StreamID = env.StreamID
			_ = hubSide.Send(ctx, head)
		} else {
			head, _ := protocol.NewEnvelope("hub", "proxy-tunnel", protocol.TypeProxyHTTPHead, protocol.ProxyHTTPHeadPayload{
				StatusCode: http.StatusOK,
				Headers:    map[string]string{"X-Checksum-SHA256": "deadbeef"},
			})
			head.StreamID = env.StreamID
			_ = hubSide.Send(ctx, head)
			chunk, _ := protocol.NewEnvelope("hub", "proxy-tunnel", protocol.TypeProxyHTTPChunk, protocol.ProxyHTTPChunkPayload{
				Seq:  0,
				Data: []byte("agent-binary-bytes"),
			})
			chunk.StreamID = env.StreamID
			_ = hubSide.Send(ctx, chunk)
		}
		end, _ := protocol.NewEnvelope("hub", "proxy-tunnel", protocol.TypeProxyHTTPEnd, protocol.ProxyHTTPEndPayload{})
		end.StreamID = env.StreamID
		_ = hubSide.Send(ctx, end)
	}()

	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	httpReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/system/release-assets/pierward-agent-linux-amd64", nil)
	httpReq.Header.Set("Authorization", "Bearer tok-ag")
	httpReq.Header.Set("X-PierWard-Agent-ID", "ag-1")
	resp, err := srv.Client().Do(httpReq)
	if err != nil {
		t.Fatalf("GET tunneled asset: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "agent-binary-bytes" || resp.Header.Get("X-Checksum-SHA256") != "deadbeef" {
		t.Fatalf("unexpected tunneled response: status=%d body=%q sha=%q", resp.StatusCode, string(body), resp.Header.Get("X-Checksum-SHA256"))
	}
}

func TestProxyStatePersistence(t *testing.T) {
	dir := t.TempDir()
	st, err := LoadState(dir)
	if err != nil {
		t.Fatalf("LoadState empty: %v", err)
	}
	if st.ProxyID != "" {
		t.Fatalf("expected empty state, got %+v", st)
	}
	err = SaveState(dir, State{
		ProxyID:          "proxy-1",
		ProxyName:        "dmz",
		HubURL:           "wss://hub.example.org/api/v1/proxy/ws",
		HubURLConfigured: true,
		ProxyToken:       "tok-xyz",
	})
	if err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	loaded, err := LoadState(dir)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if loaded.ProxyID != "proxy-1" || !loaded.HubURLConfigured || loaded.ProxyToken != "tok-xyz" {
		t.Fatalf("unexpected loaded state: %+v", loaded)
	}
}

func startMockProxyWSHub(t *testing.T, proxyID, issuedToken string, onRegister func(protocol.ProxyRegisterPayload)) (*httptest.Server, chan protocol.Transport) {
	t.Helper()
	upgrader := websocket.Upgrader{CheckOrigin: func(_ *http.Request) bool { return true }}
	trCh := make(chan protocol.Transport, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		tr := protocol.NewWSTransport(conn)
		trCh <- tr
		for {
			env, err := tr.Receive(r.Context())
			if err != nil {
				_ = tr.Close()
				return
			}
			if env.Type == protocol.TypeProxyRegister {
				var reg protocol.ProxyRegisterPayload
				if protocol.DecodePayload(env, &reg) == nil && onRegister != nil {
					onRegister(reg)
				}
				wEnv, _ := protocol.NewEnvelope("hub", proxyID, protocol.TypeProxyWelcome, protocol.ProxyWelcomePayload{
					ProxyID:    proxyID,
					ProxyToken: issuedToken,
				})
				_ = tr.Send(r.Context(), wEnv)
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv, trCh
}

func TestProxyUpstreamSwitchAndRollback(t *testing.T) {
	dataDir := t.TempDir()
	regOld := make(chan protocol.ProxyRegisterPayload, 4)
	regNew := make(chan protocol.ProxyRegisterPayload, 4)

	oldSrv, oldTrCh := startMockProxyWSHub(t, "proxy-sw", "", func(reg protocol.ProxyRegisterPayload) {
		regOld <- reg
	})
	newSrv, _ := startMockProxyWSHub(t, "proxy-sw", "tok-new-hub", func(reg protocol.ProxyRegisterPayload) {
		regNew <- reg
	})

	oldWS := "ws" + strings.TrimPrefix(oldSrv.URL, "http") + "/api/v1/proxy/ws"
	newWS := "ws" + strings.TrimPrefix(newSrv.URL, "http") + "/api/v1/proxy/ws"

	p, err := New(Config{
		ProxyID: "proxy-sw",
		Name:    "proxy-sw",
		HubURL:  oldWS,
		Token:   "tok-old",
		DataDir: dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = p.Run(ctx) }()

	<-regOld
	hubTr := <-oldTrCh

	reqEnv, _ := protocol.NewEnvelope("hub", "proxy-sw", protocol.TypeAgentReconfigureUpstream, protocol.ReconfigureUpstreamPayload{
		TargetURL:          newWS,
		FallbackTimeoutSec: 5,
	})
	if err := hubTr.Send(ctx, reqEnv); err != nil {
		t.Fatal(err)
	}

	select {
	case r := <-regNew:
		if r.HubURL != newWS {
			t.Fatalf("expected new hub_url %q, got %q", newWS, r.HubURL)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for proxy to register on new hub")
	}

	// Allow proxy.welcome to persist state.
	time.Sleep(150 * time.Millisecond)
	st, err := LoadState(dataDir)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if !st.HubURLConfigured || st.HubURL != newWS || st.ProxyToken != "tok-new-hub" {
		t.Fatalf("unexpected persisted proxy state: %+v", st)
	}

	// Now test rollback when switching to an unreachable hub.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()
	deadWS := "ws://" + deadAddr + "/api/v1/proxy/ws"

	// Wait for new hub transport and send unreachable reconfigure.
	rbOldSrv, rbTrCh := startMockProxyWSHub(t, "proxy-rb", "", func(reg protocol.ProxyRegisterPayload) {
		regOld <- reg
	})
	rbWS := "ws" + strings.TrimPrefix(rbOldSrv.URL, "http") + "/api/v1/proxy/ws"
	p2, err := New(Config{
		ProxyID: "proxy-rb",
		Name:    "proxy-rb",
		HubURL:  rbWS,
		Token:   "tok-rb",
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = p2.Run(ctx) }()
	<-regOld
	rbTr := <-rbTrCh

	rbReq, _ := protocol.NewEnvelope("hub", "proxy-rb", protocol.TypeAgentReconfigureUpstream, protocol.ReconfigureUpstreamPayload{
		TargetURL:          deadWS,
		FallbackTimeoutSec: 1,
	})
	if err := rbTr.Send(ctx, rbReq); err != nil {
		t.Fatal(err)
	}

	select {
	case r := <-regOld:
		if r.UpstreamFallbackError == "" || r.UpstreamFallbackTarget != deadWS {
			t.Fatalf("expected rollback error for %s, got %+v", deadWS, r)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for proxy rollback")
	}
}

func TestProxyWelcomeAdoptsHubAssignedIDAndStreamsLogs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	logPath := dataDir + "/proxy.log"
	if err := os.WriteFile(logPath, []byte("level=INFO msg=\"proxy test log line\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	p, err := New(Config{
		ProxyID: "Proxy-01",
		Name:    "proxy-01",
		HubURL:  "ws://127.0.0.1:8090/api/v1/proxy/ws",
		Token:   "enroll-tok-initial",
		DataDir: dataDir,
		LogFile: logPath,
	})
	if err != nil {
		t.Fatal(err)
	}

	hubSide, proxySide := protocol.NewPipePair(32)
	defer hubSide.Close()
	defer proxySide.Close()

	go func() {
		_ = p.RunWithHubTransport(ctx, proxySide)
	}()

	// 1. Expect proxy.register with initial Proxy-01.
	env, err := hubSide.Receive(ctx)
	if err != nil || env.Type != protocol.TypeProxyRegister {
		t.Fatalf("expected proxy.register, got type=%v err=%v", env.Type, err)
	}

	// 2. Hub replies with proxy.welcome assigning a DIFFERENT ID (agent-0b5d4ffa) and persistent token.
	welcomeEnv, _ := protocol.NewEnvelope("hub", "agent-0b5d4ffa", protocol.TypeProxyWelcome, protocol.ProxyWelcomePayload{
		ProxyID:    "agent-0b5d4ffa",
		ProxyToken: "persistent-proxy-tok",
	})
	if err := hubSide.Send(ctx, welcomeEnv); err != nil {
		t.Fatal(err)
	}

	// 3. Send a proxy.remote_install_agent addressed to agent-0b5d4ffa (invalid payload so it returns immediately with RPC error instead of dialing SSH).
	installReq, _ := protocol.NewEnvelope("hub", "agent-0b5d4ffa", protocol.TypeProxyRemoteInstallAgent, protocol.ProxyRemoteInstallPayload{
		Host: "", // intentionally invalid to verify handler runs and replies immediately
	})
	if err := hubSide.Send(ctx, installReq); err != nil {
		t.Fatal(err)
	}

	gotInstallReply := false
	gotLogBatch := false
	deadline := time.After(4 * time.Second)
	for !gotInstallReply || !gotLogBatch {
		recvCh := make(chan protocol.Envelope, 1)
		go func() {
			if e, rErr := hubSide.Receive(ctx); rErr == nil {
				recvCh <- e
			}
		}()
		select {
		case msg := <-recvCh:
			if msg.Type == protocol.ResultType(protocol.TypeProxyRemoteInstallAgent) {
				if msg.SourceID != "agent-0b5d4ffa" {
					t.Fatalf("expected reply SourceID=agent-0b5d4ffa, got %q", msg.SourceID)
				}
				gotInstallReply = true
			}
			if msg.Type == protocol.TypeLogsBatch {
				var lb protocol.LogsBatchPayload
				if err := protocol.DecodePayload(msg, &lb); err == nil && len(lb.Entries) > 0 && strings.Contains(lb.Entries[0].Line, "proxy test log line") {
					gotLogBatch = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for proxy reply/logs (gotInstallReply=%v, gotLogBatch=%v)", gotInstallReply, gotLogBatch)
		}
	}

	if got := p.currentProxyID(); got != "agent-0b5d4ffa" {
		t.Fatalf("expected adopted proxyID agent-0b5d4ffa, got %q", got)
	}
	if got := p.currentToken(); got != "persistent-proxy-tok" {
		t.Fatalf("expected adopted persistent token, got %q", got)
	}
}
