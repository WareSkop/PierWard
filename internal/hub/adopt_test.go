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

	"pierward/internal/agent"
	"pierward/internal/runtime"
)

func TestUnmanagedContainersAndAdoptFlow(t *testing.T) {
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

	doAuth := func(method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	_, enrollOut := doAuth(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"adopt-node"}`)
	agentID := enrollOut["agent_id"].(string)
	enrollTok := enrollOut["token"].(string)

	mockAdapter := runtime.NewMockAdapter()
	// Add a managed stack container via DeployStack (DB stack record created after agent connects)
	_, _ = mockAdapter.DeployStack(context.Background(), runtime.DeployStackRequest{
		StackName:   "managed-stack",
		ComposeYAML: "services:\n  web:\n    image: nginx:alpine\n",
	})

	// Add an unmanaged external container + pierward-agent self container
	mockAdapter.AddUnmanagedContainer(
		runtime.ContainerInfo{
			ID:     "ext-redis-1",
			Name:   "legacy-redis",
			Image:  "redis:7-alpine",
			State:  "running",
			Status: "Up 2 days",
			Ports:  []runtime.HostPortBinding{{Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 6379, ContainerPort: 6379, ContainerName: "legacy-redis"}},
		},
		runtime.ContainerInspect{
			ID:            "ext-redis-1",
			Name:          "legacy-redis",
			Image:         "redis:7-alpine",
			RepoDigests:   []string{"redis@sha256:1234"},
			State:         "running",
			RestartPolicy: "unless-stopped",
			Env:           []string{"PATH=/usr/local/bin", "REDIS_PASSWORD=secret"},
			ImageEnv:      []string{"PATH=/usr/local/bin"},
			Mounts:        []runtime.MountInfo{{Type: "volume", Name: "redis_data", Destination: "/data", RW: true}},
			Ports:         []runtime.HostPortBinding{{Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 6379, ContainerPort: 6379}},
		},
	)
	mockAdapter.AddUnmanagedContainer(
		runtime.ContainerInfo{
			ID:     "self-agent-id",
			Name:   "pierward-agent",
			Image:  "ghcr.io/wareskop/pierward-agent:latest",
			State:  "running",
			Status: "Up 1 hour",
		},
		runtime.ContainerInspect{ID: "self-agent-id", Name: "pierward-agent", Image: "ghcr.io/wareskop/pierward-agent:latest", State: "running"},
	)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/agent/ws"
	ag := agent.New(agent.Config{
		AgentID:     agentID,
		AgentName:   "adopt-node",
		DeployMode:  "container",
		ContainerID: "self-agent-id",
		HubURL:      wsURL,
		Token:       enrollTok,
		StacksDir:   "/mock/stacks",
		Adapter:     mockAdapter,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ag.Run(ctx) }()

	// Wait for agent online
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, agentsOut := doAuth(http.MethodGet, "/api/v1/agents", "")
		list := agentsOut["agents"].([]any)
		if len(list) > 0 && list[0].(map[string]any)["status"] == "online" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	_, stackCreateOut := doAuth(http.MethodPost, "/api/v1/stacks", `{"name":"managed-stack","agent_id":"`+agentID+`","compose_yaml":"services:\n  web:\n    image: nginx:alpine\n"}`)
	if stackCreateOut["stack"] == nil {
		t.Fatalf("expected managed stack creation: %+v", stackCreateOut)
	}

	// 1. List unmanaged containers: should exclude managed-stack and include legacy-redis & pierward-agent (marked is_pierward_self)
	r, unmOut := doAuth(http.MethodGet, "/api/v1/containers/unmanaged", "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("unmanaged list failed: %d %+v", r.StatusCode, unmOut)
	}
	unmList := unmOut["containers"].([]any)
	if len(unmList) != 2 {
		t.Fatalf("expected 2 unmanaged containers, got %d: %+v", len(unmList), unmList)
	}
	foundLegacy := false
	foundSelf := false
	for _, raw := range unmList {
		item := raw.(map[string]any)
		if item["name"] == "legacy-redis" {
			foundLegacy = true
			if item["is_pierward_self"] == true {
				t.Fatalf("legacy-redis should not be marked is_pierward_self")
			}
		}
		if item["name"] == "pierward-agent" {
			foundSelf = true
			if item["is_pierward_self"] != true {
				t.Fatalf("pierward-agent should be marked is_pierward_self")
			}
		}
	}
	if !foundLegacy || !foundSelf {
		t.Fatalf("missing expected unmanaged containers: %+v", unmList)
	}

	// 2. Adopt Preview
	r, prevOut := doAuth(http.MethodPost, "/api/v1/agents/"+agentID+"/containers/adopt/preview", `{"container_ids":["ext-redis-1"],"stack_name":"redis-adopted"}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("adopt preview failed: %d %+v", r.StatusCode, prevOut)
	}
	preview := prevOut["preview"].(map[string]any)
	composeYAML := preview["compose_yaml"].(string)
	envPlain := preview["env_plaintext"].(string)
	if !strings.Contains(composeYAML, "redis:7-alpine") || !strings.Contains(envPlain, "REDIS_PASSWORD=secret") {
		t.Fatalf("unexpected preview compose/env:\n%s\n---\n%s", composeYAML, envPlain)
	}

	// 3. Adopt Apply with stop_old + remove_old + deploy
	applyBody, _ := json.Marshal(map[string]any{
		"stack_name":    "redis-adopted",
		"container_ids": []string{"ext-redis-1"},
		"compose_yaml":  composeYAML,
		"env_plaintext": envPlain,
		"stop_old":      true,
		"remove_old":    true,
		"deploy":        true,
	})
	r, applyOut := doAuth(http.MethodPost, "/api/v1/agents/"+agentID+"/containers/adopt/apply", string(applyBody))
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("adopt apply failed: %d %+v", r.StatusCode, applyOut)
	}
	adoptedStack := applyOut["stack"].(map[string]any)
	if adoptedStack["name"] != "redis-adopted" || adoptedStack["state"] != "running" {
		t.Fatalf("unexpected adopted stack: %+v", adoptedStack)
	}
	cutover := applyOut["cutover"].(map[string]any)
	if cutover["stopped_old"] != true || cutover["removed_old"] != true {
		t.Fatalf("unexpected cutover result: %+v", cutover)
	}

	// 4. Unmanaged list should now only have pierward-agent (legacy-redis was removed)
	_, unmAfter := doAuth(http.MethodGet, "/api/v1/containers/unmanaged", "")
	unmAfterList := unmAfter["containers"].([]any)
	if len(unmAfterList) != 1 || unmAfterList[0].(map[string]any)["name"] != "pierward-agent" {
		t.Fatalf("expected only pierward-agent left in unmanaged, got %+v", unmAfterList)
	}
}
