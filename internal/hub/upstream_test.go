package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"pierward/internal/agent"
	"pierward/internal/protocol"
	"pierward/internal/runtime"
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

func TestEndToEndTwoHubAgentMigrationRoundTripAndForceDelete(t *testing.T) {
	setupHub := func(t *testing.T) (*Store, *AgentManager, *httptest.Server, []*http.Cookie) {
		t.Helper()
		st, err := OpenStore(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		mgr := NewAgentManager(st)
		ui := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}
		srv := httptest.NewServer(NewServer(ServerConfig{}, st, mgr, ui))
		t.Cleanup(srv.Close)

		c := &http.Client{}
		r, err := c.Post(srv.URL+"/api/v1/auth/setup", "application/json", bytes.NewBufferString(`{"username":"admin","password":"supersecretpassword"}`))
		if err != nil || r.StatusCode != http.StatusCreated {
			t.Fatalf("hub setup failed: %v", err)
		}
		cookies := r.Cookies()
		r.Body.Close()
		return st, mgr, srv, cookies
	}

	doAuthJSON := func(t *testing.T, method, url string, cookies []*http.Cookie, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, url, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	store1, mgr1, srv1, cookies1 := setupHub(t)
	store2, mgr2, srv2, cookies2 := setupHub(t)

	// Enroll agent on Hub 1
	status, enroll1 := doAuthJSON(t, http.MethodPost, srv1.URL+"/api/v1/agents/enroll-token", cookies1, `{"agent_name":"odroid-prod"}`)
	if status != http.StatusCreated {
		t.Fatalf("enroll hub1 failed: %d %+v", status, enroll1)
	}
	agID1 := enroll1["agent_id"].(string)
	tok1 := enroll1["token"].(string)

	dataDir := t.TempDir()
	stacksDir := t.TempDir()
	// Pre-create a stack directory on the agent's local disk
	appADir := filepath.Join(stacksDir, "app-a")
	_ = os.MkdirAll(appADir, 0o750)
	_ = os.WriteFile(filepath.Join(appADir, "compose.yaml"), []byte("services:\n  web:\n    image: nginx:alpine\n"), 0o640)
	_ = os.WriteFile(filepath.Join(appADir, ".env"), []byte("APP_ENV=prod\n"), 0o600)

	hub1WS := "ws" + strings.TrimPrefix(srv1.URL, "http") + "/api/v1/agent/ws"
	hub2WS := "ws" + strings.TrimPrefix(srv2.URL, "http") + "/api/v1/agent/ws"

	ag := agent.New(agent.Config{
		AgentID:   agID1,
		AgentName: "odroid-prod",
		HubURL:    hub1WS,
		Token:     tok1,
		DataDir:   dataDir,
		StacksDir: stacksDir,
		Adapter:   runtime.NewMockAdapter(),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ag.Run(ctx) }()

	waitOnline := func(mgr *AgentManager, store *Store, wantName string) string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			list, _ := store.ListAgents(ctx)
			for _, a := range list {
				if _, ok := mgr.GetConnected(a.ID); ok && (wantName == "" || a.Name == wantName) {
					return a.ID
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for agent %q to come online", wantName)
		return ""
	}

	waitOnline(mgr1, store1, "odroid-prod")

	// Rename agent on Hub 1 and verify Hub 1 syncs name + description to agent.
	stCode, _ := doAuthJSON(t, http.MethodPatch, srv1.URL+"/api/v1/agents/"+agID1, cookies1, `{"name":"odroid-renamed","description":"ARM homelab node"}`)
	if stCode != http.StatusOK {
		t.Fatalf("PATCH agent failed: %d", stCode)
	}
	time.Sleep(150 * time.Millisecond)

	// Wait for local stack app-a to sync on Hub 1, plus create stack app-b on Hub 1.
	_, _ = store1.UpsertStack(ctx, StackRecord{
		Name:         "app-b",
		AgentID:      agID1,
		State:        "running",
		ComposeYAML:  "services:\n  redis:\n    image: redis:7\n",
		EnvPlaintext: "REDIS_PASS=secret\n",
	})

	// Create a Migration Token on Hub 2 (notice generic placeholder name "migrated-agent").
	stCode, enroll2 := doAuthJSON(t, http.MethodPost, srv2.URL+"/api/v1/agents/enroll-token", cookies2, `{"agent_name":"migrated-agent"}`)
	if stCode != http.StatusCreated {
		t.Fatalf("enroll hub2 failed: %d", stCode)
	}
	migTok2 := enroll2["token"].(string)

	// Migrate Agent from Hub 1 -> Hub 2
	body12, _ := json.Marshal(map[string]any{
		"target":              hub2WS,
		"target_type":         "hub",
		"token":               migTok2,
		"remove_from_old_hub": true,
		"fallback_timeout_sec": 10,
	})
	stCode, res12 := doAuthJSON(t, http.MethodPost, srv1.URL+"/api/v1/agents/"+agID1+"/upstream", cookies1, string(body12))
	if stCode != http.StatusOK {
		t.Fatalf("migrate 1->2 failed: %d %+v", stCode, res12)
	}

	// Verify agent arrives on Hub 2 with EXACT name "odroid-renamed", description, and BOTH stacks!
	agID2 := waitOnline(mgr2, store2, "odroid-renamed")
	agOn2, _ := store2.GetAgent(ctx, agID2)
	if agOn2.Name != "odroid-renamed" || agOn2.Description != "ARM homelab node" {
		t.Fatalf("agent metadata not preserved on Hub 2: %+v", agOn2)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		stacks2, _ := store2.ListStacks(ctx)
		if len(stacks2) == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	stacks2, _ := store2.ListStacks(ctx)
	if len(stacks2) != 2 {
		t.Fatalf("expected 2 migrated stacks on Hub 2, got %+v", stacks2)
	}

	// Verify Hub 1 deleted both the agent AND its stacks!
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		agents1, _ := store1.ListAgents(ctx)
		stacks1, _ := store1.ListStacks(ctx)
		if len(agents1) == 0 && len(stacks1) == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if a1, _ := store1.ListAgents(ctx); len(a1) != 0 {
		t.Fatalf("expected Hub 1 to have 0 agents after migration, got %+v", a1)
	}
	if s1, _ := store1.ListStacks(ctx); len(s1) != 0 {
		t.Fatalf("expected Hub 1 to have 0 stacks after migration, got %+v", s1)
	}

	// Now migrate BACK from Hub 2 -> Hub 1!
	stCode, enrollBack := doAuthJSON(t, http.MethodPost, srv1.URL+"/api/v1/agents/enroll-token", cookies1, `{"agent_name":"migrated-agent"}`)
	if stCode != http.StatusCreated {
		t.Fatalf("enroll back hub1 failed: %d", stCode)
	}
	body21, _ := json.Marshal(map[string]any{
		"target":              hub1WS,
		"target_type":         "hub",
		"token":               enrollBack["token"].(string),
		"remove_from_old_hub": true,
		"fallback_timeout_sec": 10,
	})
	stCode, res21 := doAuthJSON(t, http.MethodPost, srv2.URL+"/api/v1/agents/"+agID2+"/upstream", cookies2, string(body21))
	if stCode != http.StatusOK {
		t.Fatalf("migrate 2->1 failed: %d %+v", stCode, res21)
	}

	agIDBack := waitOnline(mgr1, store1, "odroid-renamed")
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s1, _ := store1.ListStacks(ctx)
		a2, _ := store2.ListAgents(ctx)
		if len(s1) == 2 && len(a2) == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if s1, _ := store1.ListStacks(ctx); len(s1) != 2 {
		t.Fatalf("expected 2 stacks back on Hub 1, got %+v", s1)
	}
	if a2, _ := store2.ListAgents(ctx); len(a2) != 0 {
		t.Fatalf("expected Hub 2 to have 0 agents after moving back, got %+v", a2)
	}

	// Test DELETE /api/v1/agents/{id}?force=true removes agent + its stacks cleanly.
	cancel()
	stCode, delOut := doAuthJSON(t, http.MethodDelete, srv1.URL+"/api/v1/agents/"+agIDBack+"?force=true", cookies1, "")
	if stCode != http.StatusOK || delOut["deleted"] != true {
		t.Fatalf("force DELETE agent failed: %d %+v", stCode, delOut)
	}
	if a1, _ := store1.ListAgents(ctx); len(a1) != 0 {
		t.Fatalf("expected 0 agents after force delete, got %+v", a1)
	}
}
