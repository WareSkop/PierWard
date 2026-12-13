package hub

import (
	"net/http"
	"testing"
)

func TestResolveRemoteHubWSURL(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "http://192.168.1.49:8090/api/v1/agents/remote-install", nil)
	req.Host = "192.168.1.49:8090"

	// 1. Placeholder compose.hub.yaml PublicHubURL should be ignored in favor of actual request Host.
	srvPlaceholder := &Server{cfg: ServerConfig{PublicHubURL: "https://hub.example.org"}}
	got, err := srvPlaceholder.resolveRemoteHubWSURL("", "192.168.1.91", req)
	if err != nil {
		t.Fatalf("resolveRemoteHubWSURL placeholder failed: %v", err)
	}
	if got != "ws://192.168.1.49:8090/api/v1/agent/ws" {
		t.Fatalf("expected request host ws URL when placeholder is set, got %q", got)
	}

	// 2. Real PublicHubURL should be preserved and normalized.
	srvReal := &Server{cfg: ServerConfig{PublicHubURL: "https://pierward.myhome.lan"}}
	got, err = srvReal.resolveRemoteHubWSURL("", "192.168.1.91", req)
	if err != nil {
		t.Fatalf("resolveRemoteHubWSURL real public url failed: %v", err)
	}
	if got != "wss://pierward.myhome.lan/api/v1/agent/ws" {
		t.Fatalf("expected real public wss URL, got %q", got)
	}

	// 3. Explicit override from UI always wins and gets normalized.
	got, err = srvReal.resolveRemoteHubWSURL("192.168.1.44:8090", "192.168.1.91", req)
	if err != nil {
		t.Fatalf("resolveRemoteHubWSURL override failed: %v", err)
	}
	if got != "ws://192.168.1.44:8090/api/v1/agent/ws" {
		t.Fatalf("expected normalized override URL, got %q", got)
	}
}
