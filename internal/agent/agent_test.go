package agent

import (
	"context"
	"net"
	"testing"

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
