package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pierward/internal/agent"
	"pierward/internal/runtime"

	"pierward/internal/proxy"
)

func setupHubTestHTTP(t *testing.T) (*Store, *AgentManager, *httptest.Server, func(method, path, body string) (int, map[string]any)) {
	t.Helper()
	tmp := t.TempDir()
	store, err := OpenStore(filepath.Join(tmp, "hub.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	agents := NewAgentManager(store)
	_, handler := NewServerComponents(ServerConfig{
		DataDir: tmp,
	}, store, agents, nil)

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	doJSON := func(method, path, body string) (int, map[string]any) {
		var rdr *bytes.Reader
		if body != "" {
			rdr = bytes.NewReader([]byte(body))
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, srv.URL+path, rdr)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("HTTP %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	code, regOut := doJSON(http.MethodPost, "/api/v1/auth/setup", `{"username":"admin","password":"password123"}`)
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("setup failed (%d): %+v", code, regOut)
	}
	return store, agents, srv, doJSON
}

func TestHubBackupDirectAndViaProxy(t *testing.T) {
	store, _, hubSrv, doJSON := setupHubTestHTTP(t)
	tmp := t.TempDir()
	hubBackupDir := filepath.Join(tmp, "hub-backups")

	// 1. Create a Hub backup target WITHOUT age key or restic password
	code, tgtOut := doJSON(http.MethodPost, "/api/v1/backup/targets", `{
		"name": "hub-local",
		"type": "hub",
		"uri": "`+filepath.ToSlash(hubBackupDir)+`"
	}`)
	if code != http.StatusCreated {
		t.Fatalf("create hub target failed (%d): %+v", code, tgtOut)
	}
	targetID := tgtOut["target"].(map[string]any)["id"].(string)

	// 2. Test target without any connected agent
	code, testOut := doJSON(http.MethodPost, "/api/v1/backup/targets/"+targetID+"/test", `{}`)
	if code != http.StatusOK || !testOut["result"].(map[string]any)["ok"].(bool) {
		t.Fatalf("test hub target failed (%d): %+v", code, testOut)
	}

	// 3. Direct Agent -> Hub test
	_, directEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"direct-node"}`)
	directAgentID := directEnroll["agent_id"].(string)
	directTok := directEnroll["token"].(string)

	directStacksDir := filepath.Join(tmp, "direct-stacks")
	if err := os.MkdirAll(filepath.Join(directStacksDir, "app-direct", "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directStacksDir, "app-direct", "compose.yaml"), []byte("services:\n  web:\n    image: nginx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directStacksDir, "app-direct", "data", "note.txt"), []byte("direct-backup-content"), 0o644); err != nil {
		t.Fatal(err)
	}

	directAgent := agent.New(agent.Config{
		AgentID:   directAgentID,
		AgentName: "direct-node",
		HubURL:    strings.Replace(hubSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     directTok,
		StacksDir: directStacksDir,
		Adapter:   runtime.NewMockAdapter(),
	})
	dCtx, dCancel := context.WithCancel(context.Background())
	defer dCancel()
	go func() { _ = directAgent.Run(dCtx) }()

	waitAgentOnline(t, doJSON, directAgentID)

	var stDirect StackRecord
	if existing, lErr := store.ListStacks(context.Background()); lErr == nil {
		for _, ex := range existing {
			if ex.Name == "app-direct" {
				stDirect = ex
				break
			}
		}
	}
	if stDirect.ID == "" {
		var uErr error
		stDirect, uErr = store.UpsertStack(context.Background(), StackRecord{
			Name:        "app-direct",
			AgentID:     directAgentID,
			ComposeYAML: "services:\n  web:\n    image: nginx\n",
		})
		if uErr != nil {
			t.Fatalf("CreateStack direct: %v", uErr)
		}
	}

	// Run Hub backup directly
	code, runOut := doJSON(http.MethodPost, "/api/v1/backup/run-now", `{"stack_id":"`+stDirect.ID+`","target_id":"`+targetID+`"}`)
	if code != http.StatusOK {
		t.Fatalf("direct hub backup failed (%d): %+v", code, runOut)
	}
	snapDirect := runOut["run"].(map[string]any)["snapshot_id"].(string)
	if snapDirect == "" {
		t.Fatalf("expected non-empty snapshot_id")
	}

	// Verify .tar.zst and .meta.json on Hub
	archPath := filepath.Join(hubBackupDir, directAgentID, "app-direct", snapDirect+".tar.zst")
	if _, err := os.Stat(archPath); err != nil {
		t.Fatalf("expected hub archive at %s: %v", archPath, err)
	}

	// List snapshots on Hub
	code, snapsOut := doJSON(http.MethodGet, "/api/v1/backup/snapshots?target_id="+targetID+"&stack_id="+stDirect.ID, "")
	if code != http.StatusOK || len(snapsOut["snapshots"].([]any)) != 1 {
		t.Fatalf("expected 1 snapshot, got (%d): %+v", code, snapsOut)
	}

	// Restore direct backup to a new directory on Agent
	restoreDirectDir := filepath.Join(tmp, "restore-direct")
	code, restOut := doJSON(http.MethodPost, "/api/v1/backup/restore", `{
		"agent_id": "`+directAgentID+`",
		"target_id": "`+targetID+`",
		"snapshot_id": "`+snapDirect+`",
		"target_path": "`+filepath.ToSlash(restoreDirectDir)+`",
		"stack_name": "app-direct"
	}`)
	if code != http.StatusOK || !restOut["result"].(map[string]any)["restored"].(bool) {
		t.Fatalf("direct hub restore failed (%d): %+v", code, restOut)
	}
	gotDirect, err := os.ReadFile(filepath.Join(restoreDirectDir, "stack", "data", "note.txt"))
	if err != nil || string(gotDirect) != "direct-backup-content" {
		t.Fatalf("restored direct file mismatch: err=%v got=%q", err, string(gotDirect))
	}

	// 4. Proxied Agent -> Proxy -> Hub test
	_, proxyEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"dmz-proxy"}`)
	proxyID := proxyEnroll["agent_id"].(string)
	proxyTok := proxyEnroll["token"].(string)

	prx, err := proxy.New(proxy.Config{
		ProxyID: proxyID,
		Name:    "dmz-proxy",
		HubURL:  strings.Replace(hubSrv.URL, "http://", "ws://", 1) + "/api/v1/proxy/ws",
		Token:   proxyTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	prxSrv := httptest.NewServer(prx.Handler())
	defer prxSrv.Close()

	prxCtx, prxCancel := context.WithCancel(context.Background())
	defer prxCancel()
	go func() { _ = prx.Run(prxCtx) }()
	waitAgentOnline(t, doJSON, proxyID)

	_, proxiedEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"proxied-node"}`)
	proxiedAgentID := proxiedEnroll["agent_id"].(string)
	proxiedTok := proxiedEnroll["token"].(string)

	proxiedStacksDir := filepath.Join(tmp, "proxied-stacks")
	if err := os.MkdirAll(filepath.Join(proxiedStacksDir, "app-proxied", "cfg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxiedStacksDir, "app-proxied", "cfg", "secret.conf"), []byte("via-proxy-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	proxiedAgent := agent.New(agent.Config{
		AgentID:   proxiedAgentID,
		AgentName: "proxied-node",
		HubURL:    strings.Replace(prxSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     proxiedTok,
		StacksDir: proxiedStacksDir,
		Adapter:   runtime.NewMockAdapter(),
	})
	pCtx, pCancel := context.WithCancel(context.Background())
	defer pCancel()
	go func() { _ = proxiedAgent.Run(pCtx) }()
	waitAgentOnline(t, doJSON, proxiedAgentID)

	stProxied, err := store.UpsertStack(context.Background(), StackRecord{
		Name:        "app-proxied",
		AgentID:     proxiedAgentID,
		ComposeYAML: "services:\n  api:\n    image: alpine\n",
	})
	if err != nil {
		t.Fatalf("CreateStack proxied: %v", err)
	}

	code, runProxied := doJSON(http.MethodPost, "/api/v1/backup/run-now", `{"stack_id":"`+stProxied.ID+`","target_id":"`+targetID+`"}`)
	if code != http.StatusOK {
		t.Fatalf("proxied hub backup failed (%d): %+v", code, runProxied)
	}
	snapProxied := runProxied["run"].(map[string]any)["snapshot_id"].(string)
	if _, err := os.Stat(filepath.Join(hubBackupDir, proxiedAgentID, "app-proxied", snapProxied+".tar.zst")); err != nil {
		t.Fatalf("expected proxied hub archive on Hub: %v", err)
	}

	restoreProxiedDir := filepath.Join(tmp, "restore-proxied")
	code, restProxied := doJSON(http.MethodPost, "/api/v1/backup/restore", `{
		"agent_id": "`+proxiedAgentID+`",
		"target_id": "`+targetID+`",
		"snapshot_id": "`+snapProxied+`",
		"target_path": "`+filepath.ToSlash(restoreProxiedDir)+`",
		"stack_name": "app-proxied"
	}`)
	if code != http.StatusOK || !restProxied["result"].(map[string]any)["restored"].(bool) {
		t.Fatalf("proxied hub restore failed (%d): %+v", code, restProxied)
	}
	gotProxied, err := os.ReadFile(filepath.Join(restoreProxiedDir, "stack", "cfg", "secret.conf"))
	if err != nil || string(gotProxied) != "via-proxy-payload" {
		t.Fatalf("restored proxied file mismatch: err=%v got=%q", err, string(gotProxied))
	}

	// 5. Maintenance check (SHA-256 verification on Hub without agent_id)
	code, maintOut := doJSON(http.MethodPost, "/api/v1/backup/maintenance", `{
		"target_id": "`+targetID+`",
		"action": "check"
	}`)
	if code != http.StatusOK {
		t.Fatalf("hub maintenance check failed (%d): %+v", code, maintOut)
	}

	// 6. Container restore mode: overwrite modified stack files and wipe stale files
	if err := os.WriteFile(filepath.Join(directStacksDir, "app-direct", "data", "note.txt"), []byte("corrupted-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directStacksDir, "app-direct", "data", "extra-stale.txt"), []byte("should-be-removed"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, restCtr := doJSON(http.MethodPost, "/api/v1/backup/restore", `{
		"target_id": "`+targetID+`",
		"snapshot_id": "`+snapDirect+`",
		"mode": "container",
		"stack_id": "`+stDirect.ID+`"
	}`)
	if code != http.StatusOK || !restCtr["result"].(map[string]any)["restored"].(bool) {
		t.Fatalf("container hub restore failed (%d): %+v", code, restCtr)
	}
	gotCtr, err := os.ReadFile(filepath.Join(directStacksDir, "app-direct", "data", "note.txt"))
	if err != nil || string(gotCtr) != "direct-backup-content" {
		t.Fatalf("container restore file mismatch: err=%v got=%q", err, string(gotCtr))
	}
	if _, err := os.Stat(filepath.Join(directStacksDir, "app-direct", "data", "extra-stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected extra-stale.txt to be wiped on container restore, err=%v", err)
	}
}

func waitAgentOnline(t *testing.T, doJSON func(string, string, string) (int, map[string]any), agentID string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		code, out := doJSON(http.MethodGet, "/api/v1/agents/"+agentID, "")
		if code == http.StatusOK {
			if ag, ok := out["agent"].(map[string]any); ok && ag["status"] == "online" {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("agent %s did not come online in time", agentID)
}
