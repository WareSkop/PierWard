package hub

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

func TestInstallProxyScriptRendersValidBashAndDefaults(t *testing.T) {
	srv := &Server{cfg: ServerConfig{PublicHubURL: "https://hub.example.org"}}
	req := httptest.NewRequest(http.MethodGet, "http://192.168.1.44:8090/api/v1/install/proxy.sh", nil)
	req.Host = "192.168.1.44:8090"
	rec := httptest.NewRecorder()

	srv.handleInstallProxyScript(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, "#!/usr/bin/env bash") {
		t.Fatalf("expected bash shebang, got %q", body[:min(40, len(body))])
	}
	if !strings.Contains(body, "DEFAULT_HUB_HTTP='http://192.168.1.44:8090'") {
		t.Fatalf("expected request host default hub HTTP URL (ignoring hub.example.org placeholder), body snippet: %s", body[:min(400, len(body))])
	}
	if !strings.Contains(body, "/api/v1/install/proxy-binary?arch=") {
		t.Fatal("expected script to download binary from Hub /api/v1/install/proxy-binary")
	}
	if !strings.Contains(body, `BIN_DIR="/opt/pierward/bin"`) {
		t.Fatal("expected script to install proxy binary into /opt/pierward/bin for self-update writability")
	}
	if !strings.Contains(body, `chown "${SERVICE_USER}:${SERVICE_USER}" "${BIN_PATH}"`) {
		t.Fatal("expected script to chown proxy binary to service user")
	}

	if bashPath, err := exec.LookPath("bash"); err == nil {
		cmd := exec.Command(bashPath, "-n")
		cmd.Stdin = strings.NewReader(body)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generated proxy.sh failed `bash -n` syntax check: %v\n%s", err, string(out))
		}
	}
}

func TestDeriveProxyAgentWSURLPrefersExplicitListenBindIP(t *testing.T) {
	// Dual-NIC proxy: Hub sees 192.168.1.43, but proxy explicitly listens on 10.0.0.1:8443 for Agents.
	px := AgentRecord{
		ID:        "proxy-01",
		IPAddress: "192.168.1.43",
		Capabilities: map[string]any{
			"listen_addr": "10.0.0.1:8443",
			"tls_enabled": false,
		},
	}
	got, err := deriveProxyAgentWSURL(px, "")
	if err != nil {
		t.Fatalf("deriveProxyAgentWSURL failed: %v", err)
	}
	if got != "ws://10.0.0.1:8443/api/v1/agent/ws" {
		t.Fatalf("expected explicit listen bind IP 10.0.0.1:8443, got %q", got)
	}

	// Wildcard listen_addr ":8443" falls back to proxy.IPAddress.
	pxWildcard := AgentRecord{
		ID:        "proxy-02",
		IPAddress: "192.168.1.43",
		Capabilities: map[string]any{
			"listen_addr": ":8443",
			"tls_enabled": true,
		},
	}
	got2, err := deriveProxyAgentWSURL(pxWildcard, "")
	if err != nil {
		t.Fatalf("deriveProxyAgentWSURL wildcard failed: %v", err)
	}
	if got2 != "wss://192.168.1.43:8443/api/v1/agent/ws" {
		t.Fatalf("expected fallback to proxy IP wss://192.168.1.43:8443/api/v1/agent/ws, got %q", got2)
	}
}
