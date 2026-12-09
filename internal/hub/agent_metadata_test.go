package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"pierward/internal/runtime"
)

func TestStoreUpdateAgentMetadataAndUpsertPreservation(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.UpsertAgent(ctx, AgentRecord{
		ID:          "agent-1",
		Name:        "node-initial",
		Hostname:    "host-01.lan",
		IPAddress:   "192.168.10.20",
		Status:      "online",
		OS:          "linux",
		Arch:        "amd64",
		RuntimeType: "docker",
	}); err != nil {
		t.Fatalf("UpsertAgent initial: %v", err)
	}

	newName := "custom-prod-node"
	newDesc := "Primary rack server"
	if err := store.UpdateAgentMetadata(ctx, "agent-1", &newName, &newDesc); err != nil {
		t.Fatalf("UpdateAgentMetadata: %v", err)
	}

	got, err := store.GetAgent(ctx, "agent-1")
	if err != nil {
		t.Fatalf("GetAgent: %v", err)
	}
	if got.Name != newName || got.Description != newDesc || got.Hostname != "host-01.lan" || got.IPAddress != "192.168.10.20" {
		t.Fatalf("unexpected agent after metadata update: %+v", got)
	}

	// Reconnect upsert should preserve custom name & description while updating hostname & ip_address
	if err := store.UpsertAgent(ctx, AgentRecord{
		ID:          "agent-1",
		Name:        "node-initial",
		Description: "",
		Hostname:    "host-01-renamed.lan",
		IPAddress:   "192.168.10.21",
		Status:      "online",
		OS:          "linux",
		Arch:        "amd64",
		RuntimeType: "docker",
	}); err != nil {
		t.Fatalf("UpsertAgent reconnect: %v", err)
	}

	afterReconnect, err := store.GetAgent(ctx, "agent-1")
	if err != nil {
		t.Fatalf("GetAgent after reconnect: %v", err)
	}
	if afterReconnect.Name != newName {
		t.Fatalf("expected custom name %q preserved, got %q", newName, afterReconnect.Name)
	}
	if afterReconnect.Description != newDesc {
		t.Fatalf("expected custom description %q preserved, got %q", newDesc, afterReconnect.Description)
	}
	if afterReconnect.Hostname != "host-01-renamed.lan" || afterReconnect.IPAddress != "192.168.10.21" {
		t.Fatalf("expected updated hostname/ip on reconnect, got %+v", afterReconnect)
	}

	// Clearing description should work
	emptyDesc := ""
	if err := store.UpdateAgentMetadata(ctx, "agent-1", nil, &emptyDesc); err != nil {
		t.Fatalf("clear description: %v", err)
	}
	cleared, _ := store.GetAgent(ctx, "agent-1")
	if cleared.Description != "" || cleared.Name != newName {
		t.Fatalf("expected cleared description and unchanged name, got %+v", cleared)
	}

	if err := store.UpdateAgentMetadata(ctx, "missing-agent", &newName, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestPatchAgentAPI(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	_ = store.UpsertAgent(ctx, AgentRecord{
		ID:          "ag-patch-1",
		Name:        "initial",
		Hostname:    "srv-a",
		IPAddress:   "10.0.0.5",
		Status:      "online",
		RuntimeType: "docker",
	})

	mgr := NewAgentManager(store)
	_, handler := NewServerComponents(ServerConfig{DataDir: t.TempDir()}, store, mgr, nil)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	cl := &http.Client{}
	setupResp, err := cl.Post(srv.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"Password123!"}`))
	if err != nil {
		t.Fatalf("auth setup: %v", err)
	}
	ck := setupResp.Cookies()
	_ = setupResp.Body.Close()
	if len(ck) == 0 {
		t.Fatalf("expected session cookie from /api/v1/auth/setup")
	}

	doPatch := func(path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(http.MethodPatch, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range ck {
			req.AddCookie(c)
		}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatalf("PATCH %s failed: %v", path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		return resp, out
	}

	// Valid name + description update
	r, out := doPatch("/api/v1/agents/ag-patch-1",
		`{"name":"  Edge Node  ","description":"  DMZ host  "}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d %+v", r.StatusCode, out)
	}
	ag := out["agent"].(map[string]any)
	if ag["name"] != "Edge Node" || ag["description"] != "DMZ host" {
		t.Fatalf("unexpected patched agent: %+v", ag)
	}

	// Description-only update
	r, out = doPatch("/api/v1/agents/ag-patch-1",
		`{"description":"Updated desc"}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on description-only, got %d %+v", r.StatusCode, out)
	}
	ag = out["agent"].(map[string]any)
	if ag["name"] != "Edge Node" || ag["description"] != "Updated desc" {
		t.Fatalf("unexpected agent after desc-only patch: %+v", ag)
	}

	// Empty name rejected
	r, _ = doPatch("/api/v1/agents/ag-patch-1", `{"name":"   "}`)
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty name, got %d", r.StatusCode)
	}

	// Empty payload rejected
	r, _ = doPatch("/api/v1/agents/ag-patch-1", `{}`)
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty payload, got %d", r.StatusCode)
	}

	// Unknown agent returns 404
	r, _ = doPatch("/api/v1/agents/nonexistent", `{"name":"x"}`)
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown agent, got %d", r.StatusCode)
	}
}

func TestSelectCommunicationIPAndExtractRequestClientIP(t *testing.T) {
	// Prefer non-loopback remote peer IP (e.g., host NAT IP over Docker bridge IP)
	if got := selectCommunicationIP("192.168.10.50", "172.17.0.2"); got != "192.168.10.50" {
		t.Fatalf("expected remote IP 192.168.10.50, got %q", got)
	}
	// Standalone/localhost remote IP falls back to non-loopback reported IP
	if got := selectCommunicationIP("127.0.0.1", "10.20.30.40"); got != "10.20.30.40" {
		t.Fatalf("expected reported IP 10.20.30.40, got %q", got)
	}
	// Both loopback falls back to 127.0.0.1
	if got := selectCommunicationIP("127.0.0.1", ""); got != "127.0.0.1" {
		t.Fatalf("expected 127.0.0.1, got %q", got)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/agent/ws", nil)
	req.RemoteAddr = "172.17.0.1:54321"
	req.Header.Set("X-Forwarded-For", "192.168.50.12, 10.0.0.1")
	if got := extractRequestClientIP(req); got != "192.168.50.12" {
		t.Fatalf("expected XFF first IP 192.168.50.12, got %q", got)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/agent/ws", nil)
	req2.RemoteAddr = "[2001:db8::1]:44321"
	if got := extractRequestClientIP(req2); got != "2001:db8::1" {
		t.Fatalf("expected IPv6 2001:db8::1, got %q", got)
	}
}

func TestIsSelfContainer(t *testing.T) {
	ag := AgentRecord{
		ID:           "ag-1",
		Capabilities: map[string]any{"container_id": "abcdef123456"},
	}

	cases := []struct {
		name string
		c    runtime.ContainerInfo
		want bool
	}{
		{"matching container id", runtime.ContainerInfo{ID: "abcdef1234567890", Name: "custom"}, true},
		{"pierward-agent name", runtime.ContainerInfo{ID: "111", Name: "pierward-agent"}, true},
		{"pierward-agent-01 name", runtime.ContainerInfo{ID: "222", Name: "pierward-agent-01"}, true},
		{"pierward-proxy name", runtime.ContainerInfo{ID: "333", Name: "pierward-proxy"}, true},
		{"pierward-agent image", runtime.ContainerInfo{ID: "444", Name: "my-agent", Image: "ghcr.io/wareskop/pierward-agent:v0.4.0"}, true},
		{"unrelated nginx", runtime.ContainerInfo{ID: "555", Name: "web", Image: "nginx:alpine"}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSelfContainer(tc.c, ag); got != tc.want {
				t.Fatalf("isSelfContainer(%+v) = %v, want %v", tc.c, got, tc.want)
			}
		})
	}
}

func TestHandleSPABrandingContentTypes(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	uiFS := fstest.MapFS{
		"index.html":                {Data: []byte("<!doctype html><html></html>")},
		"favicon.ico":               {Data: []byte{0, 0, 1, 0}},
		"manifest.webmanifest":      {Data: []byte(`{"name":"PierWard"}`)},
		"icons/favicon-32x32.png":   {Data: []byte{0x89, 'P', 'N', 'G'}},
	}

	_, handler := NewServerComponents(ServerConfig{DataDir: t.TempDir()}, store, NewAgentManager(store), uiFS)

	cases := []struct {
		path string
		want string
	}{
		{"/favicon.ico", "image/x-icon"},
		{"/manifest.webmanifest", "application/manifest+json; charset=utf-8"},
		{"/icons/favicon-32x32.png", "image/png"},
	}
	for _, tc := range cases {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", tc.path, rr.Code)
		}
		if got := rr.Header().Get("Content-Type"); got != tc.want {
			t.Fatalf("%s: expected Content-Type %q, got %q", tc.path, tc.want, got)
		}
	}
}
