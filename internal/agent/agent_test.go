package agent

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

func TestIsDockerOrVirtualInterface(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"lo", true},
		{"docker0", true},
		{"br-1234abcd", true},
		{"veth98a7f6", true},
		{"cni-podman0", true},
		{"podman0", true},
		{"flannel.1", true},
		{"cali1234", true},
		{"virbr0", true},
		{"eth0", false},
		{"ens18", false},
		{"enp0s3", false},
		{"wg0", false},
		{"tailscale0", false},
	}

	for _, tc := range cases {
		if got := isDockerOrVirtualInterface(tc.name); got != tc.want {
			t.Fatalf("isDockerOrVirtualInterface(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestExtractLocalConnIP(t *testing.T) {
	if got := extractLocalConnIP(&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1234}); got != "" {
		t.Fatalf("expected loopback IP to be ignored, got %q", got)
	}
	if got := extractLocalConnIP(&net.TCPAddr{IP: net.ParseIP("169.254.1.1"), Port: 1234}); got != "" {
		t.Fatalf("expected link-local IP to be ignored, got %q", got)
	}
	if got := extractLocalConnIP(&net.TCPAddr{IP: net.ParseIP("192.168.10.25"), Port: 1234}); got != "192.168.10.25" {
		t.Fatalf("expected 192.168.10.25, got %q", got)
	}
}

func TestAgentHelloReportsHostnameAndIP(t *testing.T) {
	hubSide, agentSide := protocol.NewPipePair(16)
	ag := New(Config{
		AgentID:   "ag-hello-test",
		AgentName: "ag-hello-test",
		Adapter:   runtime.NewMockAdapter(),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hubDisp := protocol.NewDispatcher("hub", hubSide)
	gotHello := make(chan protocol.AgentHelloPayload, 1)
	hubDisp.Handle(protocol.TypeAgentHello, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.AgentHelloPayload
		if err := protocol.DecodePayload(req, &p); err != nil {
			return nil, err
		}
		gotHello <- p
		return protocol.AgentWelcomePayload{AgentID: "ag-hello-test", HeartbeatIntervalMs: 15000}, nil
	})
	go func() { _ = hubDisp.Run(ctx) }()
	go func() { _ = ag.RunWithTransport(ctx, agentSide) }()

	hello := <-gotHello
	if hello.Hostname == "" {
		t.Fatalf("expected non-empty Hostname in agent.hello, got %+v", hello)
	}
}

func startMockAgentWSHub(t *testing.T, onHello func(protocol.AgentHelloPayload) protocol.AgentWelcomePayload) (*httptest.Server, chan *protocol.Dispatcher) {
	t.Helper()
	upgrader := websocket.Upgrader{CheckOrigin: func(_ *http.Request) bool { return true }}
	dispCh := make(chan *protocol.Dispatcher, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		tr := protocol.NewWSTransport(conn)
		disp := protocol.NewDispatcher("hub", tr)
		disp.Handle(protocol.TypeAgentHello, func(_ context.Context, req protocol.Envelope) (any, error) {
			var p protocol.AgentHelloPayload
			if err := protocol.DecodePayload(req, &p); err != nil {
				return nil, err
			}
			return onHello(p), nil
		})
		dispCh <- disp
		_ = disp.Run(r.Context())
		_ = tr.Close()
	}))
	t.Cleanup(srv.Close)
	return srv, dispCh
}

func TestAgentUpstreamSwitchAndPersistence(t *testing.T) {
	dataDir := t.TempDir()
	helloOld := make(chan protocol.AgentHelloPayload, 2)
	helloNew := make(chan protocol.AgentHelloPayload, 2)

	oldSrv, oldDispCh := startMockAgentWSHub(t, func(p protocol.AgentHelloPayload) protocol.AgentWelcomePayload {
		helloOld <- p
		return protocol.AgentWelcomePayload{AgentID: "ag-switch", HeartbeatIntervalMs: 15000}
	})
	newSrv, _ := startMockAgentWSHub(t, func(p protocol.AgentHelloPayload) protocol.AgentWelcomePayload {
		helloNew <- p
		return protocol.AgentWelcomePayload{AgentID: "ag-switch", AgentToken: "new-tok-123", HeartbeatIntervalMs: 15000}
	})

	oldWS := "ws" + strings.TrimPrefix(oldSrv.URL, "http") + "/api/v1/agent/ws"
	newWS := "ws" + strings.TrimPrefix(newSrv.URL, "http") + "/api/v1/agent/ws"

	switchedCh := make(chan struct{}, 1)
	ag := New(Config{
		AgentID:   "ag-switch",
		AgentName: "ag-switch",
		HubURL:    oldWS,
		Token:     "old-tok",
		DataDir:   dataDir,
		Adapter:   runtime.NewMockAdapter(),
		OnUpstreamUpdated: func(_, _ string) {
			select {
			case switchedCh <- struct{}{}:
			default:
			}
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ag.Run(ctx) }()

	<-helloOld
	disp := <-oldDispCh

	var res protocol.ReconfigureUpstreamResult
	err := disp.CallRPC(ctx, "ag-switch", protocol.TypeAgentReconfigureUpstream, protocol.ReconfigureUpstreamPayload{
		TargetURL:          newWS,
		FallbackTimeoutSec: 5,
	}, &res)
	if err != nil || !res.Accepted {
		t.Fatalf("reconfigure RPC failed: res=%+v err=%v", res, err)
	}

	select {
	case p := <-helloNew:
		if p.HubURL != newWS {
			t.Fatalf("expected new hub_url %q, got %q", newWS, p.HubURL)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for agent to connect to new hub")
	}

	select {
	case <-switchedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for OnUpstreamUpdated callback")
	}

	st, err := LoadState(dataDir)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if !st.HubURLConfigured || st.HubURL != newWS || st.AgentToken != "new-tok-123" {
		t.Fatalf("unexpected persisted state after switch: %+v", st)
	}
}

func TestAgentUpstreamSwitchAutoRollback(t *testing.T) {
	helloCh := make(chan protocol.AgentHelloPayload, 4)
	oldSrv, oldDispCh := startMockAgentWSHub(t, func(p protocol.AgentHelloPayload) protocol.AgentWelcomePayload {
		helloCh <- p
		return protocol.AgentWelcomePayload{AgentID: "ag-rb", HeartbeatIntervalMs: 15000}
	})
	oldWS := "ws" + strings.TrimPrefix(oldSrv.URL, "http") + "/api/v1/agent/ws"

	// Allocate an unused local port so dialing immediately fails.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()
	deadWS := "ws://" + deadAddr + "/api/v1/agent/ws"

	ag := New(Config{
		AgentID:   "ag-rb",
		AgentName: "ag-rb",
		HubURL:    oldWS,
		Token:     "old-tok",
		Adapter:   runtime.NewMockAdapter(),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ag.Run(ctx) }()

	<-helloCh
	disp := <-oldDispCh

	var res protocol.ReconfigureUpstreamResult
	if err := disp.CallRPC(ctx, "ag-rb", protocol.TypeAgentReconfigureUpstream, protocol.ReconfigureUpstreamPayload{
		TargetURL:          deadWS,
		FallbackTimeoutSec: 1,
	}, &res); err != nil || !res.Accepted {
		t.Fatalf("reconfigure RPC failed: res=%+v err=%v", res, err)
	}

	select {
	case rbHello := <-helloCh:
		if rbHello.UpstreamFallbackError == "" || rbHello.UpstreamFallbackTarget != deadWS {
			t.Fatalf("expected fallback error for %s, got %+v", deadWS, rbHello)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for agent rollback to old hub")
	}
}

func TestAgentMigrationProbeImportsStacksAndAdoptsNewID(t *testing.T) {
	dataDir := t.TempDir()
	helloOld := make(chan protocol.AgentHelloPayload, 2)
	helloNew := make(chan protocol.AgentHelloPayload, 2)
	importedCh := make(chan protocol.AgentImportStacksPayload, 1)
	switchedOldCh := make(chan protocol.AgentUpstreamSwitchedPayload, 1)

	oldSrv, oldDispCh := startMockAgentWSHub(t, func(p protocol.AgentHelloPayload) protocol.AgentWelcomePayload {
		helloOld <- p
		return protocol.AgentWelcomePayload{AgentID: "ag-old-id", HeartbeatIntervalMs: 15000}
	})
	oldWS := "ws" + strings.TrimPrefix(oldSrv.URL, "http") + "/api/v1/agent/ws"

	upgrader := websocket.Upgrader{CheckOrigin: func(_ *http.Request) bool { return true }}
	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		tr := protocol.NewWSTransport(conn)
		disp := protocol.NewDispatcher("hub", tr)
		disp.Handle(protocol.TypeAgentHello, func(_ context.Context, req protocol.Envelope) (any, error) {
			var p protocol.AgentHelloPayload
			if err := protocol.DecodePayload(req, &p); err != nil {
				return nil, err
			}
			helloNew <- p
			return protocol.AgentWelcomePayload{
				AgentID:             "ag-new-id",
				AgentToken:          "tok-new-hub",
				HeartbeatIntervalMs: 15000,
			}, nil
		})
		disp.Handle(protocol.TypeAgentImportStacks, func(_ context.Context, req protocol.Envelope) (any, error) {
			var p protocol.AgentImportStacksPayload
			if err := protocol.DecodePayload(req, &p); err != nil {
				return nil, err
			}
			importedCh <- p
			return protocol.AgentImportStacksResult{Imported: []string{"my-stack"}}, nil
		})
		_ = disp.Run(r.Context())
		_ = tr.Close()
	}))
	defer newSrv.Close()
	newWS := "ws" + strings.TrimPrefix(newSrv.URL, "http") + "/api/v1/agent/ws"

	switchedCallback := make(chan struct{}, 1)
	ag := New(Config{
		AgentID:   "ag-old-id",
		AgentName: "ag-mig",
		HubURL:    oldWS,
		Token:     "tok-old",
		DataDir:   dataDir,
		Adapter:   runtime.NewMockAdapter(),
		OnUpstreamUpdated: func(_, _ string) {
			select {
			case switchedCallback <- struct{}{}:
			default:
			}
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ag.Run(ctx) }()

	<-helloOld
	oldDisp := <-oldDispCh
	oldDisp.Handle(protocol.TypeAgentUpstreamSwitched, func(_ context.Context, req protocol.Envelope) (any, error) {
		var p protocol.AgentUpstreamSwitchedPayload
		_ = protocol.DecodePayload(req, &p)
		switchedOldCh <- p
		return map[string]any{"removed": true}, nil
	})

	var res protocol.ReconfigureUpstreamResult
	if err := oldDisp.CallRPC(ctx, "ag-old-id", protocol.TypeAgentReconfigureUpstream, protocol.ReconfigureUpstreamPayload{
		TargetURL:          newWS,
		Token:              "enroll-tok",
		FallbackTimeoutSec: 5,
		RemoveFromOldHub:   true,
		Stacks: []protocol.MigratedStackPayload{
			{Name: "my-stack", ComposeYAML: "services:\n  app:\n    image: alpine\n", EnvPlaintext: "A=1\n"},
		},
	}, &res); err != nil || !res.Accepted {
		t.Fatalf("reconfigure RPC failed: res=%+v err=%v", res, err)
	}

	select {
	case imp := <-importedCh:
		if len(imp.Stacks) != 1 || imp.Stacks[0].Name != "my-stack" {
			t.Fatalf("unexpected imported stacks: %+v", imp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for agent.import_stacks")
	}

	select {
	case sw := <-switchedOldCh:
		if !sw.RemoveFromOldHub || sw.TargetURL != newWS {
			t.Fatalf("unexpected upstream_switched payload: %+v", sw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for agent.upstream_switched")
	}

	select {
	case <-switchedCallback:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for OnUpstreamUpdated")
	}

	st, err := LoadState(dataDir)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if st.AgentID != "ag-new-id" || st.AgentToken != "tok-new-hub" || st.HubURL != newWS || !st.HubURLConfigured {
		t.Fatalf("unexpected persisted state after migration: %+v", st)
	}
}

func TestAgentPreservesHTTP401ErrorOnRollback(t *testing.T) {
	helloCh := make(chan protocol.AgentHelloPayload, 4)
	oldSrv, oldDispCh := startMockAgentWSHub(t, func(p protocol.AgentHelloPayload) protocol.AgentWelcomePayload {
		helloCh <- p
		return protocol.AgentWelcomePayload{AgentID: "ag-401", HeartbeatIntervalMs: 15000}
	})
	oldWS := "ws" + strings.TrimPrefix(oldSrv.URL, "http") + "/api/v1/agent/ws"

	unauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer unauthSrv.Close()
	unauthWS := "ws" + strings.TrimPrefix(unauthSrv.URL, "http") + "/api/v1/agent/ws"

	ag := New(Config{
		AgentID:   "ag-401",
		AgentName: "ag-401",
		HubURL:    oldWS,
		Token:     "old-tok",
		Adapter:   runtime.NewMockAdapter(),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ag.Run(ctx) }()

	<-helloCh
	disp := <-oldDispCh

	var res protocol.ReconfigureUpstreamResult
	if err := disp.CallRPC(ctx, "ag-401", protocol.TypeAgentReconfigureUpstream, protocol.ReconfigureUpstreamPayload{
		TargetURL:          unauthWS,
		FallbackTimeoutSec: 1,
	}, &res); err != nil || !res.Accepted {
		t.Fatalf("reconfigure RPC failed: res=%+v err=%v", res, err)
	}

	select {
	case rbHello := <-helloCh:
		if !strings.Contains(rbHello.UpstreamFallbackError, "HTTP 401") {
			t.Fatalf("expected HTTP 401 in fallback error, got %q", rbHello.UpstreamFallbackError)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for rollback with HTTP 401 error")
	}
}
