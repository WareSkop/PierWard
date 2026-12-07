package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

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
