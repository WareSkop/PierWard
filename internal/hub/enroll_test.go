package hub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestEnrollTokenPlatformSelection(t *testing.T) {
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
	resp, err := client.Post(srv.URL+"/api/v1/auth/setup", "application/json", bytes.NewBufferString(`{"username":"admin","password":"supersecretpassword"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	cookies := resp.Cookies()
	resp.Body.Close()

	doEnroll := func(body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/agents/enroll-token", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("enroll-token failed: %v", err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	// 1. Default / omitted platform
	r, out := doEnroll(`{"agent_name":"auto-node"}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %+v", r.StatusCode, out)
	}
	if strings.Contains(out["docker_command"].(string), "--platform") {
		t.Fatalf("did not expect --platform for default/auto, got %s", out["docker_command"])
	}
	if strings.Contains(out["compose_yaml"].(string), "platform:") {
		t.Fatalf("did not expect platform: in compose for default/auto, got %s", out["compose_yaml"])
	}

	// 2. Explicit linux/arm64 platform
	r, out = doEnroll(`{"agent_name":"odroid","proxy_url":"http://192.168.10.5:8443","platform":"linux/arm64"}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %+v", r.StatusCode, out)
	}
	if out["platform"] != "linux/arm64" {
		t.Fatalf("expected platform=linux/arm64, got %v", out["platform"])
	}
	if !strings.Contains(out["docker_command"].(string), "--platform linux/arm64") {
		t.Fatalf("expected --platform linux/arm64 in docker_command, got %s", out["docker_command"])
	}
	if !strings.Contains(out["proxy_docker_command"].(string), "--platform linux/arm64") {
		t.Fatalf("expected --platform linux/arm64 in proxy_docker_command, got %s", out["proxy_docker_command"])
	}
	if !strings.Contains(out["compose_yaml"].(string), "    platform: linux/arm64\n") {
		t.Fatalf("expected platform: linux/arm64 in compose_yaml, got %s", out["compose_yaml"])
	}

	// 3. Invalid platform rejected
	r, out = doEnroll(`{"agent_name":"bad","platform":"linux/mips64"}`)
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid platform, got %d: %+v", r.StatusCode, out)
	}
}
