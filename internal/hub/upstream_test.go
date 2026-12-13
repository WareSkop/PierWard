package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"pierward/internal/protocol"
)

func TestHubUpstreamReconfigureAndErrorDismiss(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore failed: %v", err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	ui := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}
	srv := httptest.NewServer(NewServer(ServerConfig{}, store, mgr, ui))
	defer srv.Close()

	client := &http.Client{}
	setupResp, err := client.Post(srv.URL+"/api/v1/auth/setup", "application/json", bytes.NewBufferString(`{"username":"admin","password":"supersecretpassword"}`))
	if err != nil || setupResp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	cookies := setupResp.Cookies()
	setupResp.Body.Close()

	// Connect an agent over PipePair and simulate proxy_agent_id being set previously.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hubSide, agentSide := protocol.NewPipePair(16)
	defer hubSide.Close()
	defer agentSide.Close()

	go func() {
		_ = mgr.AttachTransport(ctx, "ag-up-1", "ag-up-1", "", hubSide)
	}()

	agentDisp := protocol.NewDispatcher("ag-up-1", agentSide)
	gotReconfig := make(chan protocol.ReconfigureUpstreamPayload, 1)
	agentDisp.Handle(protocol.TypeAgentReconfigureUpstream, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.ReconfigureUpstreamPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		gotReconfig <- p
		return protocol.ReconfigureUpstreamResult{
			Accepted:           true,
			PreviousURL:        "ws://old-hub:8090/api/v1/agent/ws",
			TargetURL:          p.TargetURL,
			FallbackTimeoutSec: p.FallbackTimeoutSec,
		}, nil
	})
	go func() { _ = agentDisp.Run(ctx) }()

	var welcome protocol.AgentWelcomePayload
	if err := agentDisp.CallRPC(ctx, "hub", protocol.TypeAgentHello, protocol.AgentHelloPayload{
		AgentName: "ag-up-1",
		HubURL:    "ws://old-hub:8090/api/v1/agent/ws",
		OS:        "linux",
		Arch:      "amd64",
		Runtime:   "docker",
	}, &welcome); err != nil {
		t.Fatalf("agent.hello failed: %v", err)
	}

	// Call POST /api/v1/agents/ag-up-1/upstream
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/agents/ag-up-1/upstream", strings.NewReader(`{"target":"192.168.10.50","target_type":"proxy","use_tls":false}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST upstream failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if out["target_url"] != "ws://192.168.10.50:8443/api/v1/agent/ws" {
		t.Fatalf("unexpected target_url: %+v", out)
	}

	select {
	case p := <-gotReconfig:
		if p.TargetURL != "ws://192.168.10.50:8443/api/v1/agent/ws" || p.FallbackTimeoutSec != 120 {
			t.Fatalf("unexpected RPC payload: %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for agent.reconfigure_upstream RPC")
	}

	// Verify agent.hello with UpstreamFallbackError persists upstream_error in capabilities.
	if err := agentDisp.CallRPC(ctx, "hub", protocol.TypeAgentHello, protocol.AgentHelloPayload{
		AgentName:              "ag-up-1",
		HubURL:                 "ws://old-hub:8090/api/v1/agent/ws",
		UpstreamFallbackError:  "Target unreachable after 120s",
		UpstreamFallbackTarget: "ws://192.168.10.50:8443/api/v1/agent/ws",
		UpstreamFallbackAt:     time.Now().UTC().Format(time.RFC3339),
		OS:                     "linux",
		Arch:                   "amd64",
		Runtime:                "docker",
	}, &welcome); err != nil {
		t.Fatalf("agent.hello rollback report failed: %v", err)
	}

	ag, err := store.GetAgent(ctx, "ag-up-1")
	if err != nil {
		t.Fatalf("GetAgent failed: %v", err)
	}
	upErr, ok := ag.Capabilities["upstream_error"].(map[string]any)
	if !ok || upErr["message"] != "Target unreachable after 120s" {
		t.Fatalf("expected upstream_error in capabilities, got %+v", ag.Capabilities)
	}

	// Dismiss error via DELETE /api/v1/agents/ag-up-1/upstream-error
	delReq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/agents/ag-up-1/upstream-error", nil)
	for _, c := range cookies {
		delReq.AddCookie(c)
	}
	delResp, err := client.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE upstream-error failed: %v", err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on DELETE, got %d", delResp.StatusCode)
	}

	agAfter, _ := store.GetAgent(ctx, "ag-up-1")
	if _, exists := agAfter.Capabilities["upstream_error"]; exists {
		t.Fatalf("expected upstream_error to be dismissed, got %+v", agAfter.Capabilities)
	}
}

func TestHubImportStacksAndMigrationDelete(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore failed: %v", err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	ui := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}
	_ = NewServer(ServerConfig{}, store, mgr, ui)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hubSide, agentSide := protocol.NewPipePair(16)
	defer hubSide.Close()
	defer agentSide.Close()

	go func() {
		_ = mgr.AttachTransport(ctx, "ag-mig-1", "ag-mig-1", "", hubSide)
	}()

	agentDisp := protocol.NewDispatcher("ag-mig-1", agentSide)
	go func() { _ = agentDisp.Run(ctx) }()

	var welcome protocol.AgentWelcomePayload
	if err := agentDisp.CallRPC(ctx, "hub", protocol.TypeAgentHello, protocol.AgentHelloPayload{
		AgentName: "ag-mig-1",
		HubURL:    "ws://old-hub:8090/api/v1/agent/ws",
		OS:        "linux",
		Arch:      "amd64",
		Runtime:   "docker",
	}, &welcome); err != nil {
		t.Fatalf("agent.hello failed: %v", err)
	}

	var impRes protocol.AgentImportStacksResult
	if err := agentDisp.CallRPC(ctx, "hub", protocol.TypeAgentImportStacks, protocol.AgentImportStacksPayload{
		Stacks: []protocol.MigratedStackPayload{
			{
				Name:         "web-app",
				ComposeYAML:  "services:\n  web:\n    image: nginx:alpine\n",
				EnvPlaintext: "FOO=bar\n",
				State:        "running",
			},
		},
	}, &impRes); err != nil {
		t.Fatalf("agent.import_stacks failed: %v", err)
	}
	if len(impRes.Imported) != 1 || impRes.Imported[0] != "web-app" {
		t.Fatalf("unexpected import result: %+v", impRes)
	}

	stacks, err := store.ListStacks(ctx)
	if err != nil {
		t.Fatalf("ListStacks failed: %v", err)
	}
	if len(stacks) != 1 || stacks[0].Name != "web-app" || stacks[0].AgentID != "ag-mig-1" || stacks[0].State != "running" {
		t.Fatalf("unexpected imported stacks: %+v", stacks)
	}

	// Simulate agent notifying old Hub that it switched away.
	var swOut map[string]any
	if err := agentDisp.CallRPC(ctx, "hub", protocol.TypeAgentUpstreamSwitched, protocol.AgentUpstreamSwitchedPayload{
		TargetURL:        "ws://new-hub:8090/api/v1/agent/ws",
		RemoveFromOldHub: true,
	}, &swOut); err != nil {
		t.Fatalf("agent.upstream_switched failed: %v", err)
	}
	if swOut["removed"] != true {
		t.Fatalf("expected removed=true, got %+v", swOut)
	}

	if _, err := store.GetAgent(ctx, "ag-mig-1"); err == nil {
		t.Fatal("expected ag-mig-1 to be deleted after migration")
	}
	stacksAfter, _ := store.ListStacks(ctx)
	if len(stacksAfter) != 0 {
		t.Fatalf("expected migrated stack web-app to be deleted from old Hub, got %+v", stacksAfter)
	}
}

func TestHubTokenFallbackAndOfflineReconciliation(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore failed: %v", err)
	}
	defer store.Close()

	// Seed an agent marked online in DB from a previous Hub run.
	if err := store.UpsertAgent(context.Background(), AgentRecord{
		ID:          "agent-new-id",
		Name:        "remote-node",
		Status:      "online",
		RuntimeType: "docker",
		TokenHash:   HashToken("persistent-tok-123"),
		LastSeenAt:  time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("UpsertAgent failed: %v", err)
	}

	mgr := NewAgentManager(store)
	ui := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}
	s := NewServer(ServerConfig{}, store, mgr, ui)
	srv := httptest.NewServer(s)
	defer srv.Close()

	// NewServer should have reset stale online status to offline.
	ag, err := store.GetAgent(context.Background(), "agent-new-id")
	if err != nil {
		t.Fatalf("GetAgent failed: %v", err)
	}
	if ag.Status != "offline" {
		t.Fatalf("expected stale online agent to be reset to offline on startup, got %q", ag.Status)
	}

	// Token-hash fallback should resolve old headerID to agent-new-id.
	authSrv := &Server{store: store, agents: mgr}
	resolvedID, resolvedName, issuedTok, err := authSrv.authenticateAgentCredential(context.Background(), "agent-old-id", "persistent-tok-123", "")
	if err != nil {
		t.Fatalf("authenticateAgentCredential fallback failed: %v", err)
	}
	if resolvedID != "agent-new-id" || resolvedName != "remote-node" || issuedTok != "" {
		t.Fatalf("unexpected fallback result: id=%q name=%q tok=%q", resolvedID, resolvedName, issuedTok)
	}
}
