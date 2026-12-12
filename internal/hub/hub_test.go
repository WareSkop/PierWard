package hub

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"pierward/internal/agent"
	"pierward/internal/backup"
	"pierward/internal/gitstore"
	"pierward/internal/logging"
	"pierward/internal/protocol"
	"pierward/internal/proxy"
	"pierward/internal/runtime"
	"pierward/internal/updater"

	"github.com/gorilla/websocket"
)

func TestIPAMValidationAndAllocation(t *testing.T) {
	n := NetworkRecord{
		ID:      "net-1",
		Name:    "lan_net",
		Driver:  "macvlan",
		Subnet:  "192.168.1.0/24",
		Gateway: "192.168.1.1",
		IPRange: "192.168.1.200/29", // .200 - .207
	}
	if err := ValidateNetworkSpec(n); err != nil {
		t.Fatalf("ValidateNetworkSpec failed: %v", err)
	}
	if _, err := ValidateIPInPool(n, "192.168.1.1"); err == nil {
		t.Fatal("expected gateway IP conflict")
	}
	if _, err := ValidateIPInPool(n, "192.168.1.50"); err == nil {
		t.Fatal("expected outside ip_range error")
	}
	if _, err := ValidateIPInPool(n, "192.168.1.201"); err != nil {
		t.Fatalf("expected valid pool IP, got %v", err)
	}

	next, err := NextFreeIP(n, []IPAllocationRecord{
		{IPv4Address: "192.168.1.200"},
	})
	if err != nil {
		t.Fatalf("NextFreeIP failed: %v", err)
	}
	if next != "192.168.1.201" {
		t.Fatalf("expected 192.168.1.201, got %s", next)
	}
}

func TestHubEndToEndStandaloneAndWebSocket(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore failed: %v", err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	ui := fstest.MapFS{
		"index.html": {Data: []byte("<html><body>PierWard UI</body></html>")},
	}
	srv := httptest.NewServer(NewServer(ServerConfig{}, store, mgr, ui))
	defer srv.Close()

	// 1. Health shows setup_required=true
	resp, err := http.Get(srv.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET health failed: %v", err)
	}
	var health map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&health)
	resp.Body.Close()
	if health["setup_required"] != true {
		t.Fatalf("expected setup_required=true, got %+v", health)
	}

	// 2. Setup admin and retain cookie
	client := &http.Client{}
	setupBody := bytes.NewBufferString(`{"username":"admin","password":"supersecretpassword"}`)
	resp, err = client.Post(srv.URL+"/api/v1/auth/setup", "application/json", setupBody)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: status=%v err=%v", resp.StatusCode, err)
	}
	cookies := resp.Cookies()
	resp.Body.Close()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie")
	}

	doAuthJSON := func(method, path, body string) (*http.Response, map[string]any) {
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

	// 3. Create enrollment token and connect real WS agent
	r, enrollOut := doAuthJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"ws-node"}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("enroll-token failed: %d %+v", r.StatusCode, enrollOut)
	}
	if cmd, _ := enrollOut["docker_command"].(string); !strings.Contains(cmd, "docker run") {
		t.Fatalf("expected docker_command to contain 'docker run', got %q", cmd)
	}
	if comp, _ := enrollOut["compose_yaml"].(string); !strings.Contains(comp, "pierward-agent:") {
		t.Fatalf("expected compose_yaml to contain pierward-agent service, got %q", comp)
	}
	if binCmd, _ := enrollOut["binary_command"].(string); !strings.Contains(binCmd, "pierward-agent --hub-url") {
		t.Fatalf("expected binary_command, got %q", binCmd)
	}

	agentID := enrollOut["agent_id"].(string)
	enrollTok := enrollOut["token"].(string)
	persistedTokCh := make(chan string, 1)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/agent/ws"
	ag := agent.New(agent.Config{
		AgentID:     agentID,
		AgentName:   "ws-node",
		DeployMode:  "container",
		ContainerID: "abcdef123456",
		HubURL:      wsURL,
		Token:       enrollTok,
		StacksDir:   "/mock/stacks",
		Adapter:     runtime.NewMockAdapter(),
		OnTokenUpdated: func(newTok string) {
			select {
			case persistedTokCh <- newTok:
			default:
			}
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = ag.Run(ctx) }()

	// Wait for agent to come online and inspect capabilities
	var gotCaps map[string]any
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, agentsOut := doAuthJSON(http.MethodGet, "/api/v1/agents", "")
		list := agentsOut["agents"].([]any)
		if len(list) > 0 && list[0].(map[string]any)["status"] == "online" {
			gotCaps, _ = list[0].(map[string]any)["capabilities"].(map[string]any)
			if gotCaps["deploy_mode"] == "container" {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if gotCaps["deploy_mode"] != "container" || gotCaps["container_id"] != "abcdef123456" {
		cancel()
		t.Fatalf("expected container deploy_mode/container_id in capabilities, got %+v", gotCaps)
	}

	var persistentTok string
	select {
	case persistentTok = <-persistedTokCh:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("timed out waiting for persistent agent token")
	}
	if persistentTok == "" || persistentTok == enrollTok {
		cancel()
		t.Fatalf("expected exchanged persistent token, got %q", persistentTok)
	}

	// 4. Create managed network & stack, assign IP, deploy, check effective compose
	r, netOut := doAuthJSON(http.MethodPost, "/api/v1/networks", `{"name":"apps_internal","driver":"bridge","subnet":"172.25.0.0/24","gateway":"172.25.0.1","ip_range":"172.25.0.10/28"}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create network failed: %d %+v", r.StatusCode, netOut)
	}
	netID := netOut["network"].(map[string]any)["id"].(string)

	stackPayload := `{
		"name": "demo-app",
		"agent_id": "` + agentID + `",
		"compose_yaml": "services:\n  web:\n    image: nginx:alpine\n",
		"allocations": [{"network_id": "` + netID + `", "service_name": "web"}]
	}`
	r, stackOut := doAuthJSON(http.MethodPost, "/api/v1/stacks", stackPayload)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create stack failed: %d %+v", r.StatusCode, stackOut)
	}
	stackID := stackOut["stack"].(map[string]any)["id"].(string)

	// Duplicate IP allocation must fail (409)
	r, _ = doAuthJSON(http.MethodPost, "/api/v1/networks/"+netID+"/allocations", `{"stack_id":"`+stackID+`","service_name":"web2","ipv4_address":"172.25.0.1"}`)
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for gateway collision, got %d", r.StatusCode)
	}

	// Deploy stack via WS agent
	r, depOut := doAuthJSON(http.MethodPost, "/api/v1/stacks/"+stackID+"/deploy", "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("deploy failed: %d %+v", r.StatusCode, depOut)
	}

	// Effective compose preview includes override
	r, effOut := doAuthJSON(http.MethodGet, "/api/v1/stacks/"+stackID+"/effective-compose", "")
	if r.StatusCode != http.StatusOK || !strings.Contains(effOut["effective_compose"].(string), "apps_internal") {
		t.Fatalf("effective-compose failed: %d %+v", r.StatusCode, effOut)
	}

	// Verify PipeTransport standalone also works
	hubTr, agentTr := protocol.NewPipePair(16)
	defer hubTr.Close()
	defer agentTr.Close()

	// Disconnect first agent and verify reconnect using persistent token (simulating container restart)
	cancel()
	offlineDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(offlineDeadline) {
		_, agentsOut := doAuthJSON(http.MethodGet, "/api/v1/agents", "")
		list := agentsOut["agents"].([]any)
		if len(list) > 0 && list[0].(map[string]any)["status"] == "offline" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ag2 := agent.New(agent.Config{
		AgentID:     agentID,
		AgentName:   "ws-node",
		DeployMode:  "container",
		ContainerID: "abcdef123456",
		HubURL:      wsURL,
		Token:       persistentTok,
		StacksDir:   "/mock/stacks",
		Adapter:     runtime.NewMockAdapter(),
	})
	go func() { _ = ag2.Run(ctx2) }()

	reconnected := false
	reconnectDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(reconnectDeadline) {
		_, agentsOut := doAuthJSON(http.MethodGet, "/api/v1/agents", "")
		list := agentsOut["agents"].([]any)
		if len(list) > 0 && list[0].(map[string]any)["status"] == "online" {
			reconnected = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !reconnected {
		t.Fatal("agent failed to reconnect using persisted token")
	}
}

func TestBuildAgentWSURL(t *testing.T) {
	if got := buildAgentWSURL("https://hub.example.org/", nil); got != "wss://hub.example.org/api/v1/agent/ws" {
		t.Fatalf("unexpected https conversion: %s", got)
	}
	if got := buildAgentWSURL("http://hub.local:8090", nil); got != "ws://hub.local:8090/api/v1/agent/ws" {
		t.Fatalf("unexpected http conversion: %s", got)
	}
	if got := buildAgentWSURL("wss://hub.example.org/api/v1/agent/ws", nil); got != "wss://hub.example.org/api/v1/agent/ws" {
		t.Fatalf("unexpected wss passthrough: %s", got)
	}

	req := httptest.NewRequest(http.MethodPost, "http://hub.internal:8090/api/v1/agents/enroll-token", nil)
	req.TLS = &tls.ConnectionState{}
	if got := buildAgentWSURL("", req); got != "wss://hub.internal:8090/api/v1/agent/ws" {
		t.Fatalf("unexpected request fallback: %s", got)
	}
}

func TestHubGitSecretsRollbackAndRecovery(t *testing.T) {
	// 1. Setup bare remote git repo
	bareDir := filepath.Join(t.TempDir(), "bare.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", bareDir).CombinedOutput(); err != nil {
		t.Fatalf("init bare repo: %v (%s)", err, string(out))
	}

	// 2. Hub 1 with real DataDir (age.key + git-repo) and Logger
	dataDir1 := t.TempDir()
	logger1, err := logging.Setup(logging.Config{
		Level:    "debug",
		Format:   "json",
		FilePath: filepath.Join(dataDir1, "hub.log"),
	})
	if err != nil {
		t.Fatalf("logging.Setup: %v", err)
	}
	defer logger1.Close()

	store1, err := OpenStore(filepath.Join(dataDir1, "pierward.db"))
	if err != nil {
		t.Fatalf("OpenStore 1: %v", err)
	}
	defer store1.Close()

	mgr1 := NewAgentManager(store1)
	srv1 := httptest.NewServer(NewServer(ServerConfig{
		DataDir: dataDir1,
		Logger:  logger1.Slog(),
	}, store1, mgr1, nil))
	defer srv1.Close()

	// Helper for Hub 1 auth
	setupAndCookies := func(baseURL string) (*http.Client, []*http.Cookie) {
		cl := &http.Client{}
		resp, err := cl.Post(baseURL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
		if err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("setup failed: status=%v err=%v", resp.StatusCode, err)
		}
		ck := resp.Cookies()
		resp.Body.Close()
		return cl, ck
	}
	doJSON := func(cl *http.Client, ck []*http.Cookie, baseURL, method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, baseURL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range ck {
			req.AddCookie(c)
		}
		r, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	cl1, ck1 := setupAndCookies(srv1.URL)

	// Verify RecoverMiddleware catches panics cleanly
	panicHandler := logging.RecoverMiddleware(logger1.Slog(), http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		panic("simulated hub panic")
	}))
	rr := httptest.NewRecorder()
	panicHandler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if rr.Code != http.StatusInternalServerError || !strings.Contains(rr.Body.String(), "INTERNAL_ERROR") {
		t.Fatalf("expected HTTP 500 INTERNAL_ERROR, got %d %s", rr.Code, rr.Body.String())
	}

	// Register an agent
	_ = store1.UpsertAgent(context.Background(), AgentRecord{
		ID:     "agent-1",
		Name:   "node-1",
		Status: "online",
	})

	// Generate age key pair & verify key-status never exposes private key
	r, keyOut := doJSON(cl1, ck1, srv1.URL, http.MethodPost, "/api/v1/secrets/generate-key", `{"persist":true}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("generate-key failed: %d %+v", r.StatusCode, keyOut)
	}
	privKey, _ := keyOut["private_key"].(string)
	if !strings.HasPrefix(privKey, "AGE-SECRET-KEY-1") {
		t.Fatalf("expected AGE-SECRET-KEY-1..., got %q", privKey)
	}
	r, statusOut := doJSON(cl1, ck1, srv1.URL, http.MethodGet, "/api/v1/secrets/key-status", "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("key-status failed: %d", r.StatusCode)
	}
	if strings.Contains(statusOut["status"].(map[string]any)["public_key"].(string), "SECRET") {
		t.Fatal("private key leaked into key-status")
	}

	// Configure Git remote + AutoPush
	r, gitOut := doJSON(cl1, ck1, srv1.URL, http.MethodPut, "/api/v1/git/config",
		`{"remote_url":"`+bareDir+`","branch":"main","auth_type":"none","auto_push":true}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("git/config failed: %d %+v", r.StatusCode, gitOut)
	}

	// Create network & stack with secret env
	r, netOut := doJSON(cl1, ck1, srv1.URL, http.MethodPost, "/api/v1/networks",
		`{"name":"apps_net","driver":"bridge","subnet":"172.26.0.0/24","gateway":"172.26.0.1"}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create network failed: %d %+v", r.StatusCode, netOut)
	}
	netID := netOut["network"].(map[string]any)["id"].(string)

	r, stOut := doJSON(cl1, ck1, srv1.URL, http.MethodPost, "/api/v1/stacks", `{
		"name":"nextcloud",
		"agent_id":"agent-1",
		"compose_yaml":"services:\n  app:\n    image: nextcloud:29\n",
		"env_plaintext":"DB_PASS=v1_secret\n",
		"allocations":[{"network_id":"`+netID+`","service_name":"app","ipv4_address":"172.26.0.10"}]
	}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create stack failed: %d %+v", r.StatusCode, stOut)
	}
	stackID := stOut["stack"].(map[string]any)["id"].(string)

	// Verify SQLite stores ONLY encrypted env_age_blob and empty env_plaintext
	rawRec, err := store1.GetStack(context.Background(), stackID)
	if err != nil {
		t.Fatalf("store1.GetStack: %v", err)
	}
	if rawRec.EnvPlaintext != "" || rawRec.EnvAgeBlob == "" {
		t.Fatalf("expected encrypted env_age_blob and empty env_plaintext in SQLite, got plain=%q blobLen=%d", rawRec.EnvPlaintext, len(rawRec.EnvAgeBlob))
	}

	// Update stack to v2
	r, _ = doJSON(cl1, ck1, srv1.URL, http.MethodPut, "/api/v1/stacks/"+stackID, `{
		"compose_yaml":"services:\n  app:\n    image: nextcloud:30\n",
		"env_plaintext":"DB_PASS=v2_secret\n"
	}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("update stack failed: %d", r.StatusCode)
	}

	// Check history & diff
	r, histOut := doJSON(cl1, ck1, srv1.URL, http.MethodGet, "/api/v1/git/history?stack=nextcloud", "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("git/history failed: %d %+v", r.StatusCode, histOut)
	}
	commits := histOut["commits"].([]any)
	if len(commits) < 2 {
		t.Fatalf("expected at least 2 commits for nextcloud, got %d", len(commits))
	}
	latestSHA := commits[0].(map[string]any)["sha"].(string)
	v1SHA := commits[len(commits)-1].(map[string]any)["sha"].(string)

	r, diffOut := doJSON(cl1, ck1, srv1.URL, http.MethodGet, "/api/v1/git/diff?sha="+latestSHA, "")
	if r.StatusCode != http.StatusOK || !strings.Contains(diffOut["diff"].(string), "nextcloud:30") {
		t.Fatalf("git/diff failed: %d %+v", r.StatusCode, diffOut)
	}

	// Rollback nextcloud back to v1SHA and verify both Git & SQLite restore v1
	r, rbOut := doJSON(cl1, ck1, srv1.URL, http.MethodPost, "/api/v1/git/rollback",
		`{"stack_name":"nextcloud","commit_sha":"`+v1SHA+`"}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("git/rollback failed: %d %+v", r.StatusCode, rbOut)
	}
	r, gotAfterRB := doJSON(cl1, ck1, srv1.URL, http.MethodGet, "/api/v1/stacks/"+stackID, "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("get stack after rollback failed: %d", r.StatusCode)
	}
	stAfterRB := gotAfterRB["stack"].(map[string]any)
	if !strings.Contains(stAfterRB["compose_yaml"].(string), "nextcloud:29") || stAfterRB["env_plaintext"].(string) != "DB_PASS=v1_secret\n" {
		t.Fatalf("expected v1 compose & decrypted v1 env after rollback, got %+v", stAfterRB)
	}

	// Explicit Git Sync pushes rollback commit to bareDir
	r, _ = doJSON(cl1, ck1, srv1.URL, http.MethodPost, "/api/v1/git/sync", "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("git/sync failed: %d", r.StatusCode)
	}

	// 3. Fresh Hub 2 -> 1-Key-Disaster-Recovery from bareDir + privKey alone!
	dataDir2 := t.TempDir()
	store2, err := OpenStore(filepath.Join(dataDir2, "pierward.db"))
	if err != nil {
		t.Fatalf("OpenStore 2: %v", err)
	}
	defer store2.Close()

	ks2, _ := gitstore.NewKeyStore(filepath.Join(dataDir2, "age.key"))
	eng2 := gitstore.NewEngine(gitstore.Config{RepoDir: filepath.Join(dataDir2, "git-repo")})
	mgr2 := NewAgentManager(store2)
	srv2 := httptest.NewServer(NewServer(ServerConfig{
		DataDir:   dataDir2,
		KeyStore:  ks2,
		GitEngine: eng2,
		Logger:    logger1.Slog(),
	}, store2, mgr2, nil))
	defer srv2.Close()

	cl2, ck2 := setupAndCookies(srv2.URL)
	r, recOut := doJSON(cl2, ck2, srv2.URL, http.MethodPost, "/api/v1/secrets/recover", `{
		"git_url":"`+bareDir+`",
		"branch":"main",
		"auth_type":"none",
		"age_private_key":"`+privKey+`",
		"persist_key":true
	}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("1-key recovery failed: %d %+v", r.StatusCode, recOut)
	}
	if recOut["recovered_stacks"].(float64) != 1 || recOut["recovered_networks"].(float64) != 1 {
		t.Fatalf("unexpected recovery counts: %+v", recOut)
	}

	// Verify recovered stack has decrypted v1 env & IPAM allocation
	r, recStackOut := doJSON(cl2, ck2, srv2.URL, http.MethodGet, "/api/v1/stacks/nextcloud", "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("get recovered stack failed: %d %+v", r.StatusCode, recStackOut)
	}
	recStack := recStackOut["stack"].(map[string]any)
	if recStack["env_plaintext"] != "DB_PASS=v1_secret\n" || !strings.Contains(recStack["compose_yaml"].(string), "nextcloud:29") {
		t.Fatalf("recovered stack mismatch: %+v", recStack)
	}

	// Locking KeyStore blocks stack deploy cleanly with 423 Locked, and import-key unlocks it again
	ks2.Lock()
	r, lockOut := doJSON(cl2, ck2, srv2.URL, http.MethodPost, "/api/v1/stacks/nextcloud/deploy", "")
	if r.StatusCode != http.StatusLocked {
		t.Fatalf("expected HTTP 423 Locked when deploying with locked key, got %d %+v", r.StatusCode, lockOut)
	}
	r, _ = doJSON(cl2, ck2, srv2.URL, http.MethodPost, "/api/v1/secrets/import-key", `{"private_key":"`+privKey+`","persist":false}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("import-key unlock failed: %d", r.StatusCode)
	}
}

func TestHubBackupTargetsPoliciesRunRestoreAndAlerts(t *testing.T) {
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "restic")
	stateDir := filepath.Join(tmp, "restic-state")
	_ = os.MkdirAll(stateDir, 0o755)
	fakeScript := `#!/bin/sh
set -eu
STATE="` + stateDir + `"
CMD="${1:-}"
case "$CMD" in
  version) echo "restic 0.17.1" ;;
  cat)
    if [ -f "$STATE/inited" ]; then exit 0; fi
    exit 10
    ;;
  init) touch "$STATE/inited" ;;
  backup)
    if [ -f "$STATE/fail" ]; then
      echo "simulated backup failure" >&2
      exit 1
    fi
    echo '{"message_type":"summary","snapshot_id":"deadbeef1234","data_added":2048,"files_new":2}'
    ;;
  snapshots)
    echo '[{"id":"deadbeef12345678","short_id":"deadbeef","time":"2026-12-02T22:20:00Z","hostname":"node-1","tags":["pierward","stack:demo"],"paths":["/tmp/stacks/demo"]}]'
    ;;
  restore) echo "restored snapshot" ;;
  forget) echo "pruned" ;;
  check) echo "no errors found" ;;
  unlock) echo "unlocked" ;;
esac
`
	if err := os.WriteFile(fakeBin, []byte(fakeScript), 0o755); err != nil {
		t.Fatalf("write fake restic: %v", err)
	}

	// Webhook alert receiver
	var alertMu sync.Mutex
	var alerts []string
	alertSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		alertMu.Lock()
		alerts = append(alerts, string(b))
		alertMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer alertSrv.Close()

	dataDir := filepath.Join(tmp, "hub-data")
	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	srv := httptest.NewServer(NewServer(ServerConfig{DataDir: dataDir}, store, mgr, nil))
	defer srv.Close()

	cl := &http.Client{}
	resp, _ := cl.Post(srv.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	cookies := resp.Cookies()
	resp.Body.Close()

	doJSON := func(method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	// Generate age key first (required for encrypted backup target credentials)
	r, _ := doJSON(http.MethodPost, "/api/v1/secrets/generate-key", `{"persist":true}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("generate-key failed: %d", r.StatusCode)
	}

	// Connect real WS agent with fake restic runner & local stacksDir
	r, enrollOut := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"backup-node"}`)
	agentID := enrollOut["agent_id"].(string)
	enrollTok := enrollOut["token"].(string)

	stacksDir := filepath.Join(tmp, "stacks")
	_ = os.MkdirAll(filepath.Join(stacksDir, "demo"), 0o755)
	_ = os.WriteFile(filepath.Join(stacksDir, "demo", "compose.yaml"), []byte("services:\n  web:\n    image: nginx:alpine\n"), 0o644)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/agent/ws"
	ag := agent.New(agent.Config{
		AgentID:      agentID,
		AgentName:    "backup-node",
		HubURL:       wsURL,
		Token:        enrollTok,
		StacksDir:    stacksDir,
		Adapter:      runtime.NewMockAdapter(),
		BackupRunner: backup.NewResticRunner(fakeBin),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ag.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, aOut := doJSON(http.MethodGet, "/api/v1/agents", "")
		list := aOut["agents"].([]any)
		if len(list) > 0 && list[0].(map[string]any)["status"] == "online" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Create stack
	r, stOut := doJSON(http.MethodPost, "/api/v1/stacks", `{"name":"demo","agent_id":"`+agentID+`","compose_yaml":"services:\n  web:\n    image: nginx:alpine\n"}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create stack failed: %d %+v", r.StatusCode, stOut)
	}
	stackID := stOut["stack"].(map[string]any)["id"].(string)

	// Create backup target & test it
	r, tgtOut := doJSON(http.MethodPost, "/api/v1/backup/targets", `{
		"name":"nas-rest",
		"type":"rest",
		"uri":"rest:https://nas.lan:8000/repo",
		"restic_password":"super-repo-password"
	}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create backup target failed: %d %+v", r.StatusCode, tgtOut)
	}
	targetID := tgtOut["target"].(map[string]any)["id"].(string)

	r, testOut := doJSON(http.MethodPost, "/api/v1/backup/targets/"+targetID+"/test", `{}`)
	if r.StatusCode != http.StatusOK || testOut["result"].(map[string]any)["ok"] != true {
		t.Fatalf("test backup target failed: %d %+v", r.StatusCode, testOut)
	}

	// Create backup policy & run backup now
	r, polOut := doJSON(http.MethodPost, "/api/v1/backup/policies", `{
		"stack_id":"`+stackID+`",
		"target_id":"`+targetID+`",
		"schedule_cron":"0 3 * * *",
		"keep_daily":7,
		"keep_weekly":4,
		"keep_monthly":6,
		"prune":true,
		"enabled":true
	}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create policy failed: %d %+v", r.StatusCode, polOut)
	}
	policyID := polOut["policy"].(map[string]any)["id"].(string)

	r, runOut := doJSON(http.MethodPost, "/api/v1/backup/run-now", `{"policy_id":"`+policyID+`"}`)
	if r.StatusCode != http.StatusOK || runOut["run"].(map[string]any)["snapshot_id"] != "deadbeef1234" {
		t.Fatalf("run-now failed: %d %+v", r.StatusCode, runOut)
	}

	// Verify run history, snapshot browser, restore, and maintenance check
	r, runsOut := doJSON(http.MethodGet, "/api/v1/backup/runs?stack_id="+stackID, "")
	if r.StatusCode != http.StatusOK || len(runsOut["runs"].([]any)) != 1 {
		t.Fatalf("list runs failed: %d %+v", r.StatusCode, runsOut)
	}
	r, snapsOut := doJSON(http.MethodGet, "/api/v1/backup/snapshots?target_id="+targetID+"&stack_id="+stackID, "")
	if r.StatusCode != http.StatusOK || len(snapsOut["snapshots"].([]any)) != 1 {
		t.Fatalf("list snapshots failed: %d %+v", r.StatusCode, snapsOut)
	}

	restoreDir := filepath.Join(tmp, "restore-out")
	r, restOut := doJSON(http.MethodPost, "/api/v1/backup/restore", `{
		"agent_id":"`+agentID+`",
		"target_id":"`+targetID+`",
		"snapshot_id":"deadbeef",
		"target_path":"`+restoreDir+`"
	}`)
	if r.StatusCode != http.StatusOK || restOut["result"].(map[string]any)["restored"] != true {
		t.Fatalf("restore failed: %d %+v", r.StatusCode, restOut)
	}

	r, maintOut := doJSON(http.MethodPost, "/api/v1/backup/maintenance", `{
		"agent_id":"`+agentID+`",
		"target_id":"`+targetID+`",
		"action":"check",
		"read_data_subset":"5%"
	}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("maintenance check failed: %d %+v", r.StatusCode, maintOut)
	}

	// Create notification channel & verify failure alert fires automatically when backup fails
	r, chOut := doJSON(http.MethodPost, "/api/v1/notifications/channels", `{
		"name":"ops-hook",
		"type":"webhook",
		"endpoint":"`+alertSrv.URL+`"
	}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create notification channel failed: %d %+v", r.StatusCode, chOut)
	}
	_ = os.WriteFile(filepath.Join(stateDir, "fail"), []byte("1"), 0o644)
	r, _ = doJSON(http.MethodPost, "/api/v1/backup/run-now", `{"policy_id":"`+policyID+`"}`)
	if r.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 on failed backup, got %d", r.StatusCode)
	}
	alertMu.Lock()
	defer alertMu.Unlock()
	if len(alerts) != 1 || !strings.Contains(alerts[0], "PierWard Backup fehlgeschlagen: demo") {
		t.Fatalf("expected automatic failure alert, got %+v", alerts)
	}
}

type hubUpdateMockAdapter struct {
	*runtime.MockAdapter
	mu         sync.Mutex
	failHealth bool
	oldDigest  string
	newDigest  string
	repo       string
}

func (a *hubUpdateMockAdapter) InspectContainer(ctx context.Context, cid string) (runtime.ContainerInspect, error) {
	ins, err := a.MockAdapter.InspectContainer(ctx, cid)
	if err != nil {
		return ins, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.Contains(cid, "app") {
		ins.RepoDigests = []string{a.repo + "@" + a.oldDigest}
		if a.failHealth {
			ins.HealthStatus = "unhealthy"
		}
	}
	return ins, nil
}

func (a *hubUpdateMockAdapter) DeployStack(ctx context.Context, req runtime.DeployStackRequest) (runtime.DeployStackResult, error) {
	res, err := a.MockAdapter.DeployStack(ctx, req)
	if err != nil {
		return res, err
	}
	a.mu.Lock()
	if strings.Contains(req.ComposeYAML, "@"+a.oldDigest) {
		a.failHealth = false
	}
	a.mu.Unlock()
	return res, nil
}

func TestHubUpdatesCheckPreBackupApplyAndRollback(t *testing.T) {
	tmp := t.TempDir()

	// Fake restic for pre-update backup
	fakeRestic := filepath.Join(tmp, "restic")
	resticScript := `#!/bin/sh
set -eu
case "${1:-}" in
  version) echo "restic 0.17.1" ;;
  cat) exit 0 ;;
  init) ;;
  backup) echo '{"message_type":"summary","snapshot_id":"preup112233","data_added":512,"files_new":1}' ;;
  forget) ;;
esac
`
	_ = os.WriteFile(fakeRestic, []byte(resticScript), 0o755)

	// Mock OCI registry
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/team/web/manifests/1.0" {
			w.Header().Set("Docker-Content-Digest", "sha256:new999")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer regSrv.Close()
	regHost := strings.TrimPrefix(regSrv.URL, "http://")

	// Mock alert webhook
	var alertMu sync.Mutex
	var alerts []string
	alertSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		alertMu.Lock()
		alerts = append(alerts, string(b))
		alertMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer alertSrv.Close()

	dataDir := filepath.Join(tmp, "hub-data")
	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	srv := httptest.NewServer(NewServer(ServerConfig{DataDir: dataDir}, store, mgr, nil))
	defer srv.Close()

	cl := &http.Client{}
	resp, _ := cl.Post(srv.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	cookies := resp.Cookies()
	resp.Body.Close()

	doJSON := func(method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	_, _ = doJSON(http.MethodPost, "/api/v1/secrets/generate-key", `{"persist":true}`)
	_, _ = doJSON(http.MethodPost, "/api/v1/notifications/channels", `{"name":"ops","type":"webhook","endpoint":"`+alertSrv.URL+`"}`)

	_, enrollOut := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"upd-node"}`)
	agentID := enrollOut["agent_id"].(string)
	enrollTok := enrollOut["token"].(string)

	stacksDir := filepath.Join(tmp, "stacks")
	_ = os.MkdirAll(filepath.Join(stacksDir, "webapp"), 0o755)
	composeYAML := "services:\n  app:\n    image: " + regHost + "/team/web:1.0\n"
	_ = os.WriteFile(filepath.Join(stacksDir, "webapp", "compose.yaml"), []byte(composeYAML), 0o644)

	adapter := &hubUpdateMockAdapter{
		MockAdapter: runtime.NewMockAdapter(),
		oldDigest:   "sha256:old111",
		newDigest:   "sha256:new999",
		repo:        regHost + "/team/web",
	}
	regClient := updater.NewRegistryClient()
	regClient.SchemeOverride = "http"

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/agent/ws"
	ag := agent.New(agent.Config{
		AgentID:            agentID,
		AgentName:          "upd-node",
		HubURL:             wsURL,
		Token:              enrollTok,
		StacksDir:          stacksDir,
		Adapter:            adapter,
		BackupRunner:       backup.NewResticRunner(fakeRestic),
		RegistryClient:     regClient,
		HealthPollInterval: 10 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ag.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, aOut := doJSON(http.MethodGet, "/api/v1/agents", "")
		list := aOut["agents"].([]any)
		if len(list) > 0 && list[0].(map[string]any)["status"] == "online" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	r, stOut := doJSON(http.MethodPost, "/api/v1/stacks", `{"name":"webapp","agent_id":"`+agentID+`","compose_yaml":`+func() string { b, _ := json.Marshal(composeYAML); return string(b) }()+`}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create stack failed: %d %+v", r.StatusCode, stOut)
	}
	stackID := stOut["stack"].(map[string]any)["id"].(string)
	_, _ = doJSON(http.MethodPost, "/api/v1/stacks/"+stackID+"/deploy", "")

	// Backup target + policy for pre-update backup
	_, tgtOut := doJSON(http.MethodPost, "/api/v1/backup/targets", `{"name":"preup-repo","type":"rest","uri":"rest:https://nas/repo","restic_password":"pw"}`)
	targetID := tgtOut["target"].(map[string]any)["id"].(string)
	_, _ = doJSON(http.MethodPost, "/api/v1/backup/policies", `{"stack_id":"`+stackID+`","target_id":"`+targetID+`","enabled":true,"keep_daily":7}`)

	// Update policy with pre_update_backup=true & auto_rollback=true
	r, _ = doJSON(http.MethodPut, "/api/v1/updates/policies/"+stackID, `{
		"mode":"notify",
		"schedule_cron":"0 4 * * *",
		"tag_strategy":"same_tag",
		"pre_update_backup":true,
		"auto_rollback":true,
		"healthcheck_timeout_sec":5
	}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("put update policy failed: %d", r.StatusCode)
	}

	// 1. Check updates detects available new digest
	r, chkOut := doJSON(http.MethodPost, "/api/v1/updates/check", `{"stack_id":"`+stackID+`"}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("updates/check failed: %d %+v", r.StatusCode, chkOut)
	}
	results := chkOut["results"].([]any)
	svcs := results[0].(map[string]any)["services"].([]any)
	if svcs[0].(map[string]any)["update_available"] != true {
		t.Fatalf("expected update_available=true, got %+v", svcs[0])
	}

	// 2. Apply updates with unhealthy container -> triggers pre-update backup, rollback, and alert with snapshot ID
	adapter.mu.Lock()
	adapter.failHealth = true
	adapter.mu.Unlock()
	r, appOut := doJSON(http.MethodPost, "/api/v1/updates/apply", `{"stack_id":"`+stackID+`","services":["app"]}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("updates/apply failed: %d %+v", r.StatusCode, appOut)
	}
	outcomes := appOut["result"].(map[string]any)["outcomes"].([]any)
	if outcomes[0].(map[string]any)["status"] != "rolled_back" {
		t.Fatalf("expected rolled_back outcome, got %+v", outcomes[0])
	}

	// Verify pre-update backup run recorded & rollback alert includes preup112233
	_, runsOut := doJSON(http.MethodGet, "/api/v1/backup/runs?stack_id="+stackID, "")
	if len(runsOut["runs"].([]any)) == 0 {
		t.Fatal("expected pre_update backup run to be recorded")
	}
	_, histOut := doJSON(http.MethodGet, "/api/v1/updates/history?stack_id="+stackID, "")
	if len(histOut["events"].([]any)) < 2 {
		t.Fatalf("expected available + rolled_back update events, got %+v", histOut)
	}

	alertMu.Lock()
	defer alertMu.Unlock()
	foundRBAlert := false
	for _, al := range alerts {
		if strings.Contains(al, "Update rollback triggered") && strings.Contains(al, "preup112233") {
			foundRBAlert = true
		}
	}
	if !foundRBAlert {
		t.Fatalf("expected rollback alert referencing preup112233, got %+v", alerts)
	}

	// Verify DELETE /api/v1/updates/policies/{stackId} removes the policy and returns 404 on repeat
	r, polListOut := doJSON(http.MethodGet, "/api/v1/updates/policies", "")
	if r.StatusCode != http.StatusOK || len(polListOut["policies"].([]any)) == 0 {
		t.Fatalf("expected at least 1 update policy before delete, got %d %+v", r.StatusCode, polListOut)
	}
	r, delOut := doJSON(http.MethodDelete, "/api/v1/updates/policies/"+stackID, "")
	if r.StatusCode != http.StatusOK || delOut["deleted"] != true {
		t.Fatalf("delete update policy failed: %d %+v", r.StatusCode, delOut)
	}
	r, _ = doJSON(http.MethodDelete, "/api/v1/updates/policies/"+stackID, "")
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on second delete update policy, got %d", r.StatusCode)
	}
}

func TestHubTelemetryLogsRetentionRollupAndPrometheus(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")

	var otlpMu sync.Mutex
	otlpLogsCount := 0
	otlpMetricsCount := 0
	otlpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otlpMu.Lock()
		switch r.URL.Path {
		case "/v1/logs":
			otlpLogsCount++
		case "/v1/metrics":
			otlpMetricsCount++
		}
		otlpMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer otlpSrv.Close()

	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	srvObj, handler := NewServerComponents(ServerConfig{
		DataDir:           dataDir,
		PrometheusEnabled: true,
		PrometheusToken:   "prom-secret",
		OTLPLogsURL:       otlpSrv.URL + "/v1/logs",
		OTLPMetricsURL:    otlpSrv.URL + "/v1/metrics",
	}, store, mgr, nil)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	cl := &http.Client{}
	resp, _ := cl.Post(srv.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	cookies := resp.Cookies()
	resp.Body.Close()

	doReq := func(method, path, body string) (*http.Response, []byte) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return r, b
	}

	_, enrollBody := doReq(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"obs-node"}`)
	var enrollOut map[string]any
	_ = json.Unmarshal(enrollBody, &enrollOut)
	agentID := enrollOut["agent_id"].(string)
	enrollTok := enrollOut["token"].(string)

	mock := runtime.NewMockAdapter()
	_, _ = mock.DeployStack(context.Background(), runtime.DeployStackRequest{
		StackName:   "web",
		ComposeYAML: "services:\n  api:\n    image: nginx:alpine\n",
	})
	ag := agent.New(agent.Config{
		AgentID:   agentID,
		AgentName: "obs-node",
		HubURL:    strings.Replace(srv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     enrollTok,
		Adapter:   mock,
	})
	agCtx, agCancel := context.WithCancel(context.Background())
	defer agCancel()
	go func() { _ = ag.Run(agCtx) }()

	// Wait for agent online
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, b := doReq(http.MethodGet, "/api/v1/agents", "")
		if strings.Contains(string(b), `"status":"online"`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	now := time.Now().UTC()
	oldTS := now.Add(-45 * 24 * time.Hour).Format(time.RFC3339Nano)
	freshTS := now.Format(time.RFC3339Nano)

	// Send logs batch (one aged 45d archive + two fresh lines)
	if err := ag.SendLogsBatch(agCtx, []protocol.LogBatchEntry{
		{ContainerID: "c-api", ContainerName: "api", StackName: "web", Stream: "stdout", Timestamp: oldTS, Line: "very old diagnostic line"},
		{ContainerID: "c-api", ContainerName: "api", StackName: "web", Stream: "stdout", Timestamp: freshTS, Line: "started listener on :8080"},
		{ContainerID: "c-api", ContainerName: "api", StackName: "web", Stream: "stderr", Timestamp: freshTS, Line: "ERROR failed upstream handshake"},
	}); err != nil {
		t.Fatalf("SendLogsBatch: %v", err)
	}

	// Send two metrics batches in a completed past 5-minute window + one recent batch
	pastBucket := now.Add(-15 * time.Minute).Truncate(5 * time.Minute)
	if err := ag.SendMetricsBatch(agCtx, protocol.MetricsBatchPayload{
		Host: protocol.HostMetricSample{
			Timestamp: pastBucket.Add(10 * time.Second).Format(time.RFC3339Nano),
			CPUPercent: 20, Load1: 0.4, MemTotalBytes: 8192, MemUsedBytes: 2048, DiskTotalBytes: 10000, DiskUsedBytes: 4000,
		},
		Containers: []protocol.ContainerMetricSample{
			{ContainerID: "c-api", ContainerName: "api", StackName: "web", Timestamp: pastBucket.Add(10 * time.Second).Format(time.RFC3339Nano), CPUPercent: 10, MemUsageBytes: 256, MemLimitBytes: 1024, NetRxBytes: 1000, NetTxBytes: 500, PIDs: 3},
		},
	}); err != nil {
		t.Fatalf("SendMetricsBatch 1: %v", err)
	}
	if err := ag.SendMetricsBatch(agCtx, protocol.MetricsBatchPayload{
		Host: protocol.HostMetricSample{
			Timestamp: pastBucket.Add(70 * time.Second).Format(time.RFC3339Nano),
			CPUPercent: 40, Load1: 0.8, MemTotalBytes: 8192, MemUsedBytes: 4096, DiskTotalBytes: 10000, DiskUsedBytes: 4000,
		},
		Containers: []protocol.ContainerMetricSample{
			{ContainerID: "c-api", ContainerName: "api", StackName: "web", Timestamp: pastBucket.Add(70 * time.Second).Format(time.RFC3339Nano), CPUPercent: 30, MemUsageBytes: 512, MemLimitBytes: 1024, NetRxBytes: 7000, NetTxBytes: 3500, PIDs: 4},
		},
	}); err != nil {
		t.Fatalf("SendMetricsBatch 2: %v", err)
	}
	if err := ag.SendMetricsBatch(agCtx, protocol.MetricsBatchPayload{
		Host: protocol.HostMetricSample{
			Timestamp: freshTS,
			CPUPercent: 15, Load1: 0.2, MemTotalBytes: 8192, MemUsedBytes: 3072, DiskTotalBytes: 10000, DiskUsedBytes: 4000,
		},
		Containers: []protocol.ContainerMetricSample{
			{ContainerID: "c-api", ContainerName: "api", StackName: "web", Timestamp: freshTS, CPUPercent: 5.5, MemUsageBytes: 300, MemLimitBytes: 1024, NetRxBytes: 7100, NetTxBytes: 3600, PIDs: 4},
		},
	}); err != nil {
		t.Fatalf("SendMetricsBatch 3: %v", err)
	}

	// Wait until telemetry is persisted in hub
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, qb := doReq(http.MethodGet, "/api/v1/logs/query?agent_id="+agentID, "")
		_, mb := doReq(http.MethodGet, "/api/v1/metrics/host/"+agentID+"?from=2h", "")
		if strings.Contains(string(qb), "started listener") && strings.Contains(string(mb), `"load1":0.2`) {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Verify regex filter & invalid regex rejection
	rBad, _ := doReq(http.MethodGet, "/api/v1/logs/query?search=%5Bunclosed", "")
	if rBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid regex, got %d", rBad.StatusCode)
	}
	_, qMatch := doReq(http.MethodGet, "/api/v1/logs/query?agent_id="+agentID+"&stream=stderr&search=upstream", "")
	if !strings.Contains(string(qMatch), "ERROR failed upstream handshake") || strings.Contains(string(qMatch), "started listener") {
		t.Fatalf("unexpected log query output: %s", string(qMatch))
	}

	// Verify plain-text log download
	rDL, bDL := doReq(http.MethodGet, "/api/v1/logs/download?agent_id="+agentID+"&stream=stdout", "")
	if rDL.StatusCode != http.StatusOK || !strings.Contains(string(bDL), "started listener") {
		t.Fatalf("unexpected download response %d: %s", rDL.StatusCode, string(bDL))
	}

	// Put retention policy (30 days) and run retention -> deletes 45d archive, keeps today's
	rPut, _ := doReq(http.MethodPut, "/api/v1/logs/retention", `{"agent_id":"`+agentID+`","max_age_days":30,"max_size_mb":100}`)
	if rPut.StatusCode != http.StatusOK {
		t.Fatalf("PUT retention failed: %d", rPut.StatusCode)
	}
	_, runRet := doReq(http.MethodPost, "/api/v1/logs/retention/run", "")
	if !strings.Contains(string(runRet), `"deleted_files":1`) {
		t.Fatalf("expected 1 old archive deleted by retention, got %s", string(runRet))
	}
	_, qAfterRet := doReq(http.MethodGet, "/api/v1/logs/query?agent_id="+agentID, "")
	if strings.Contains(string(qAfterRet), "very old diagnostic line") || !strings.Contains(string(qAfterRet), "started listener") {
		t.Fatalf("expected old line purged and fresh kept, got %s", string(qAfterRet))
	}

	// Run telemetry maintenance (5-min rollup) and verify raw vs rollup metrics
	srvObj.RunTelemetryMaintenanceOnce(context.Background(), now)
	_, rollBody := doReq(http.MethodGet, "/api/v1/metrics/host/"+agentID+"?resolution=rollup&from=2h", "")
	var rollOut struct {
		Points []MetricPoint `json:"points"`
	}
	_ = json.Unmarshal(rollBody, &rollOut)
	if len(rollOut.Points) != 1 || rollOut.Points[0].CPUPercent != 30 || rollOut.Points[0].CPUMaxPercent != 40 {
		t.Fatalf("expected 1 rollup point with avg=30 max=40, got %+v", rollOut.Points)
	}

	_, contRollBody := doReq(http.MethodGet, "/api/v1/metrics/container/"+agentID+"/c-api?resolution=rollup&from=2h", "")
	if !strings.Contains(string(contRollBody), `"net_rx_rate_bps":100`) {
		t.Fatalf("expected container net rx rate 100 B/s (6000B / 60s), got %s", string(contRollBody))
	}

	// Verify Prometheus /metrics auth & payload
	rPromUnauth, _ := doReq(http.MethodGet, "/metrics", "")
	if rPromUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without Bearer token on /metrics, got %d", rPromUnauth.StatusCode)
	}
	reqProm, _ := http.NewRequest(http.MethodGet, srv.URL+"/metrics", nil)
	reqProm.Header.Set("Authorization", "Bearer prom-secret")
	respProm, err := cl.Do(reqProm)
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	promBytes, _ := io.ReadAll(respProm.Body)
	respProm.Body.Close()
	promText := string(promBytes)
	if respProm.StatusCode != http.StatusOK ||
		!strings.Contains(promText, `pierward_agent_up{agent_id="`+agentID+`"`) ||
		!strings.Contains(promText, `pierward_host_cpu_percent{agent_id="`+agentID+`"`) ||
		!strings.Contains(promText, `pierward_container_cpu_percent{agent_id="`+agentID+`",stack="web",container="api"}`) {
		t.Fatalf("unexpected Prometheus /metrics output (%d):\n%s", respProm.StatusCode, promText)
	}

	// Verify OTLP forwarder delivered logs & metrics
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		otlpMu.Lock()
		ok := otlpLogsCount >= 1 && otlpMetricsCount >= 1
		otlpMu.Unlock()
		if ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	otlpMu.Lock()
	defer otlpMu.Unlock()
	if otlpLogsCount < 1 || otlpMetricsCount < 1 {
		t.Fatalf("expected OTLP forwarder to send logs & metrics, got logs=%d metrics=%d", otlpLogsCount, otlpMetricsCount)
	}
}

func TestHubProxyRelayAgentEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")

	// Fake restic for relayed backup run
	fakeRestic := filepath.Join(tmp, "restic")
	_ = os.WriteFile(fakeRestic, []byte(`#!/bin/sh
case "${1:-}" in
  version) echo "restic 0.17.1" ;;
  cat) exit 0 ;;
  init) ;;
  backup) echo '{"message_type":"summary","snapshot_id":"proxysnap1","data_added":256,"files_new":2}' ;;
esac
`), 0o755)

	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	hubSrv := httptest.NewServer(NewServer(ServerConfig{DataDir: dataDir, AgentImage: "ghcr.io/pierward/pierward-agent:0.2.0"}, store, mgr, nil))
	defer hubSrv.Close()

	cl := &http.Client{}
	resp, _ := cl.Post(hubSrv.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	cookies := resp.Cookies()
	resp.Body.Close()

	doJSON := func(method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, hubSrv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	_, _ = doJSON(http.MethodPost, "/api/v1/secrets/generate-key", `{"persist":true}`)

	// Create enrollment tokens for Proxy and Downstream Agent
	_, proxyEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"dmz-proxy"}`)
	proxyID := proxyEnroll["agent_id"].(string)
	proxyTok := proxyEnroll["token"].(string)
	if !strings.Contains(proxyEnroll["proxy_command"].(string), "pierward-proxy") {
		t.Fatalf("expected proxy_command in enroll response, got %+v", proxyEnroll)
	}

	_, agentEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"isolated-node"}`)
	agentID := agentEnroll["agent_id"].(string)
	agentTok := agentEnroll["token"].(string)

	// Start Proxy-Agent HTTP/WS server & connect outbound to Hub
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

	// Wait for proxy registered online at Hub
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, listOut := doJSON(http.MethodGet, "/api/v1/agents", "")
		raw, _ := json.Marshal(listOut)
		if strings.Contains(string(raw), `"runtime_type":"proxy"`) && strings.Contains(string(raw), `"status":"online"`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify unauthorized downstream agent token is rejected & kicked by Hub/Proxy
	badAgent := agent.New(agent.Config{
		AgentID: agentID,
		HubURL:  strings.Replace(prxSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:   "wrong-token",
		Adapter: runtime.NewMockAdapter(),
	})
	badCtx, badCancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	_ = badAgent.Run(badCtx)
	badCancel()
	_, afterBad := doJSON(http.MethodGet, "/api/v1/agents/"+agentID, "")
	if afterBad["agent"] != nil {
		if m, ok := afterBad["agent"].(map[string]any); ok && m["status"] == "online" {
			t.Fatalf("unauthorized downstream agent must not appear online")
		}
	}

	// Connect real downstream Agent through Proxy-Agent
	var updatedVersion string
	relayStacksDir := filepath.Join(tmp, "stacks-proxy")
	_ = os.MkdirAll(filepath.Join(relayStacksDir, "relay-app", "data"), 0o755)
	_ = os.WriteFile(filepath.Join(relayStacksDir, "relay-app", "data", "state.txt"), []byte("proxy-data"), 0o644)

	mock := runtime.NewMockAdapter()
	relayAgent := agent.New(agent.Config{
		AgentID:      agentID,
		AgentName:    "isolated-node",
		DeployMode:   "container",
		ContainerID:  "cid-relay-agent",
		HubURL:       strings.Replace(prxSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:        agentTok,
		StacksDir:    relayStacksDir,
		Adapter:      mock,
		BackupRunner: backup.NewResticRunner(fakeRestic),
		SelfUpdateLauncher: func(_ context.Context, p protocol.AgentSelfUpdatePayload) (protocol.AgentSelfUpdateResult, error) {
			updatedVersion = p.TargetVersion
			return protocol.AgentSelfUpdateResult{AgentID: agentID, DeployMode: "container", Status: "scheduled"}, nil
		},
	})
	agCtx, agCancel := context.WithCancel(context.Background())
	defer agCancel()
	go func() { _ = relayAgent.Run(agCtx) }()

	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, getOut := doJSON(http.MethodGet, "/api/v1/agents/"+agentID, "")
		if agObj, ok := getOut["agent"].(map[string]any); ok && agObj["status"] == "online" {
			if agObj["proxy_agent_id"] != proxyID {
				t.Fatalf("expected proxy_agent_id=%s on relayed agent, got %+v", proxyID, agObj)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 1. Create & deploy Stack transparently through Proxy
	r, stackOut := doJSON(http.MethodPost, "/api/v1/stacks", `{
		"name":"relay-app",
		"agent_id":"`+agentID+`",
		"compose_yaml":"services:\n  web:\n    image: nginx:alpine\n"
	}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create stack failed: %d %+v", r.StatusCode, stackOut)
	}
	stackID := stackOut["stack"].(map[string]any)["id"].(string)

	r, depOut := doJSON(http.MethodPost, "/api/v1/stacks/"+stackID+"/deploy", "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("deploy through proxy failed: %d %+v", r.StatusCode, depOut)
	}

	// 2. Live logs WebSocket stream through Proxy
	_, cList := doJSON(http.MethodGet, "/api/v1/agents/"+agentID+"/containers", "")
	cArr := cList["containers"].([]any)
	cid := cArr[0].(map[string]any)["id"].(string)

	wsURL := strings.Replace(hubSrv.URL, "http://", "ws://", 1) + "/api/v1/ws/logs/" + agentID + "/" + cid
	hdr := http.Header{}
	for _, c := range cookies {
		hdr.Add("Cookie", c.Name+"="+c.Value)
	}
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial UI logs WS over proxy: %v", err)
	}
	var logMsg map[string]any
	_ = wsConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := wsConn.ReadJSON(&logMsg); err != nil || logMsg["line"] == nil {
		t.Fatalf("expected live log line over proxy WS, got %+v err=%v", logMsg, err)
	}
	_ = wsConn.Close()

	// 3. Backup run transparently through Proxy
	r, tgtOut := doJSON(http.MethodPost, "/api/v1/backup/targets", `{
		"name":"proxy-repo",
		"type":"rest",
		"uri":"rest:http://127.0.0.1:9999/",
		"restic_password":"secret"
	}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create backup target: %d %+v", r.StatusCode, tgtOut)
	}
	tgtID := tgtOut["target"].(map[string]any)["id"].(string)

	r, runOut := doJSON(http.MethodPost, "/api/v1/backup/run-now", `{"stack_id":"`+stackID+`","target_id":"`+tgtID+`"}`)
	if r.StatusCode != http.StatusOK || runOut["run"].(map[string]any)["snapshot_id"] != "proxysnap1" {
		t.Fatalf("backup run through proxy failed: %d %+v", r.StatusCode, runOut)
	}

	// 4. Agent Self-Update RPC transparently through Proxy
	r, updOut := doJSON(http.MethodPost, "/api/v1/agents/"+agentID+"/self-update", `{"target_version":"0.2.0","image_ref":"ghcr.io/pierward/pierward-agent:0.2.0"}`)
	if r.StatusCode != http.StatusOK || updatedVersion != "0.2.0" {
		t.Fatalf("self-update through proxy failed: %d %+v updatedVersion=%s", r.StatusCode, updOut, updatedVersion)
	}
}

type migrationMockAdapter struct {
	runtime.RuntimeAdapter
	arch         string
	runtimeKind  runtime.RuntimeKind
	rootless     bool
	usedPorts    []runtime.HostPortBinding
}

func (m *migrationMockAdapter) Info(ctx context.Context) (runtime.RuntimeInfo, error) {
	info, err := m.RuntimeAdapter.Info(ctx)
	if m.arch != "" {
		info.Arch = m.arch
	}
	if m.runtimeKind != "" {
		info.Kind = m.runtimeKind
	}
	info.Rootless = m.rootless
	return info, err
}

func (m *migrationMockAdapter) UsedHostPorts(ctx context.Context) ([]runtime.HostPortBinding, error) {
	if m.usedPorts != nil {
		return m.usedPorts, nil
	}
	return m.RuntimeAdapter.UsedHostPorts(ctx)
}

func TestHubStackMigrationAndFailover(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")
	restoreDir := filepath.Join(tmp, "restored-volume")
	failoverRestoreDir := filepath.Join(tmp, "failover-volume")

	// Fake restic that snapshots and deterministically writes restored data payload
	fakeRestic := filepath.Join(tmp, "restic")
	_ = os.WriteFile(fakeRestic, []byte(`#!/bin/sh
set -eu
case "${1:-}" in
  version) echo "restic 0.17.1" ;;
  cat) exit 0 ;;
  init) ;;
  backup) echo '{"message_type":"summary","snapshot_id":"deadbeef99","data_added":1024,"files_new":3}' ;;
  restore)
    shift
    TARGET=""
    for arg in "$@"; do
      case "${PREV:-}" in
        --target) TARGET="$arg" ;;
      esac
      PREV="$arg"
    done
    mkdir -p "$TARGET"
    echo "consistent-app-state-v1" > "$TARGET/app.db"
    echo '{"message_type":"summary","total_files":3}'
    ;;
esac
`), 0o755)

	var whMu sync.Mutex
	var webhooks []string
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		whMu.Lock()
		webhooks = append(webhooks, string(b))
		whMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	hubSrv := httptest.NewServer(NewServer(ServerConfig{DataDir: dataDir}, store, mgr, nil))
	defer hubSrv.Close()

	cl := &http.Client{}
	resp, _ := cl.Post(hubSrv.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	cookies := resp.Cookies()
	resp.Body.Close()

	doJSON := func(method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, hubSrv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	_, _ = doJSON(http.MethodPost, "/api/v1/secrets/generate-key", `{"persist":true}`)
	_, _ = doJSON(http.MethodPost, "/api/v1/git/config", `{}`)
	_, _ = doJSON(http.MethodPut, "/api/v1/git/config", `{"remote_url":"","branch":"main","auth_type":"none","auto_push":false}`)

	// Enroll Agent A (Docker rootful amd64) and Agent B (Podman rootless arm64)
	_, eA := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"docker-src"}`)
	idA, tokA := eA["agent_id"].(string), eA["token"].(string)

	_, eB := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"podman-dst"}`)
	idB, tokB := eB["agent_id"].(string), eB["token"].(string)

	adA := &migrationMockAdapter{RuntimeAdapter: runtime.NewMockAdapter(), arch: "amd64", runtimeKind: runtime.RuntimeDocker, rootless: false}
	adB := &migrationMockAdapter{
		RuntimeAdapter: runtime.NewMockAdapter(),
		arch:           "arm64",
		runtimeKind:    runtime.RuntimePodman,
		rootless:       true,
		usedPorts:      []runtime.HostPortBinding{{HostPort: 8085, Protocol: "tcp", ContainerName: "existing-conflict"}},
	}

	wsURL := strings.Replace(hubSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws"
	stacksDirA := filepath.Join(tmp, "stacks-a")
	_ = os.MkdirAll(filepath.Join(stacksDirA, "shop-stack", "data"), 0o755)
	_ = os.WriteFile(filepath.Join(stacksDirA, "shop-stack", "data", "app.db"), []byte("consistent-app-state-v1"), 0o644)

	agA := agent.New(agent.Config{AgentID: idA, AgentName: "docker-src", HubURL: wsURL, Token: tokA, StacksDir: stacksDirA, Adapter: adA, BackupRunner: backup.NewResticRunner(fakeRestic)})
	agB := agent.New(agent.Config{AgentID: idB, AgentName: "podman-dst", HubURL: wsURL, Token: tokB, StacksDir: filepath.Join(tmp, "stacks-b"), Adapter: adB, BackupRunner: backup.NewResticRunner(fakeRestic)})

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	go func() { _ = agA.Run(ctxA) }()
	go func() { _ = agB.Run(ctxB) }()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, aOut := doJSON(http.MethodGet, "/api/v1/agents", "")
		raw, _ := json.Marshal(aOut)
		if strings.Contains(string(raw), idA) && strings.Contains(string(raw), idB) && strings.Count(string(raw), `"status":"online"`) >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Create backup target + stack exposing 8085 on Agent A
	_, tgtOut := doJSON(http.MethodPost, "/api/v1/backup/targets", `{"name":"shared-repo","type":"rest","uri":"rest:http://127.0.0.1:8000/","restic_password":"pw"}`)
	tgtID := tgtOut["target"].(map[string]any)["id"].(string)

	_, stOut := doJSON(http.MethodPost, "/api/v1/stacks", `{
		"name":"shop-stack",
		"agent_id":"`+idA+`",
		"compose_yaml":"services:\n  web:\n    image: nginx:alpine\n    ports:\n      - \"8085:80\"\n"
	}`)
	stackID := stOut["stack"].(map[string]any)["id"].(string)
	_, _ = doJSON(http.MethodPost, "/api/v1/stacks/"+stackID+"/deploy", "")

	// 1. Dry-run preflight catches port conflict (8085) + emits arch & rootless Podman warnings
	rDry, dryOut := doJSON(http.MethodPost, "/api/v1/stacks/"+stackID+"/migrate", `{"target_agent_id":"`+idB+`","dry_run":true}`)
	if rDry.StatusCode != http.StatusOK {
		t.Fatalf("dry run failed: %d %+v", rDry.StatusCode, dryOut)
	}
	pf := dryOut["preflight"].(map[string]any)
	if pf["ok"] != false || len(pf["errors"].([]any)) == 0 || len(pf["warnings"].([]any)) < 2 {
		t.Fatalf("expected preflight port conflict + arch/podman warnings, got %+v", pf)
	}

	// Resolve port conflict on Target B and execute full 5-step Migration (Docker -> Podman)
	adB.usedPorts = []runtime.HostPortBinding{}
	rMig, migOut := doJSON(http.MethodPost, "/api/v1/stacks/"+stackID+"/migrate", `{
		"target_agent_id":"`+idB+`",
		"target_id":"`+tgtID+`",
		"target_path":"`+restoreDir+`",
		"post_webhook_url":"`+whSrv.URL+`"
	}`)
	if rMig.StatusCode != http.StatusOK {
		t.Fatalf("migrate failed: %d %+v", rMig.StatusCode, migOut)
	}
	if migOut["snapshot_id"] != "deadbeef99" {
		t.Fatalf("expected migration snapshot deadbeef99, got %+v", migOut)
	}
	if migOut["stack"].(map[string]any)["agent_id"] != idB {
		t.Fatalf("expected stack reassigned to %s, got %+v", idB, migOut["stack"])
	}
	restoredData, err := os.ReadFile(filepath.Join(restoreDir, "app.db"))
	if err != nil || !strings.Contains(string(restoredData), "consistent-app-state-v1") {
		t.Fatalf("expected consistent restored volume data at %s, got %q err=%v", restoreDir, string(restoredData), err)
	}

	// Verify post-migration webhook delivered
	whMu.Lock()
	if len(webhooks) == 0 || !strings.Contains(webhooks[0], "stack.migrated") {
		whMu.Unlock()
		t.Fatalf("expected stack.migrated webhook, got %+v", webhooks)
	}
	whMu.Unlock()

	// 2. Simulate Target B going offline -> 1-Click Failover back onto Agent A using snapshot
	cancelB()
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, getB := doJSON(http.MethodGet, "/api/v1/agents/"+idB, "")
		if getB["agent"].(map[string]any)["status"] == "offline" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	rFO, foOut := doJSON(http.MethodPost, "/api/v1/stacks/"+stackID+"/failover", `{
		"target_agent_id":"`+idA+`",
		"target_id":"`+tgtID+`",
		"snapshot_id":"latest",
		"target_path":"`+failoverRestoreDir+`"
	}`)
	if rFO.StatusCode != http.StatusOK {
		t.Fatalf("failover failed: %d %+v", rFO.StatusCode, foOut)
	}
	if foOut["stack"].(map[string]any)["agent_id"] != idA {
		t.Fatalf("expected failover stack on %s, got %+v", idA, foOut["stack"])
	}
	foData, err := os.ReadFile(filepath.Join(failoverRestoreDir, "app.db"))
	if err != nil || !strings.Contains(string(foData), "consistent-app-state-v1") {
		t.Fatalf("expected failover restored data at %s, got %q err=%v", failoverRestoreDir, string(foData), err)
	}
}

func TestHubRegistriesImagePushUploadAndProxyAutoUpdate(t *testing.T) {
	// 1. Mock OCI Registry v2 serving v1 and switchable to v2
	makeImage := func(tagVer string) (cfgBytes, layerBytes, manifestBytes []byte, cfgDigest, layerDigest, manifestDigest string) {
		cfgBytes = []byte(`{"architecture":"amd64","os":"linux","version":"` + tagVer + `"}`)
		cs := sha256.Sum256(cfgBytes)
		cfgDigest = "sha256:" + hex.EncodeToString(cs[:])

		layerBytes = bytes.Repeat([]byte("layer-"+tagVer+"-"), 32*1024) // ~384 KiB -> multi-chunk over proxy
		ls := sha256.Sum256(layerBytes)
		layerDigest = "sha256:" + hex.EncodeToString(ls[:])

		manifestBytes, _ = json.Marshal(map[string]any{
			"schemaVersion": 2,
			"mediaType":     "application/vnd.oci.image.manifest.v1+json",
			"config": map[string]any{
				"mediaType": "application/vnd.oci.image.config.v1+json",
				"digest":    cfgDigest,
				"size":      len(cfgBytes),
			},
			"layers": []map[string]any{
				{
					"mediaType": "application/vnd.oci.image.layer.v1.tar",
					"digest":    layerDigest,
					"size":      len(layerBytes),
				},
			},
		})
		ms := sha256.Sum256(manifestBytes)
		manifestDigest = "sha256:" + hex.EncodeToString(ms[:])
		return
	}

	v1Cfg, v1Layer, v1Man, v1CfgDig, v1LayerDig, v1ManDig := makeImage("v1")
	v2Cfg, v2Layer, v2Man, v2CfgDig, v2LayerDig, v2ManDig := makeImage("v2")
	var useV2 atomic.Bool

	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "robot" || pass != "topsecret-reg-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		cfg, layer, man, cfgD, layerD, manD := v1Cfg, v1Layer, v1Man, v1CfgDig, v1LayerDig, v1ManDig
		if useV2.Load() {
			cfg, layer, man, cfgD, layerD, manD = v2Cfg, v2Layer, v2Man, v2CfgDig, v2LayerDig, v2ManDig
		}
		switch r.URL.Path {
		case "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/team/app/manifests/1.0", "/v2/team/app/manifests/" + manD:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", manD)
			_, _ = w.Write(man)
		case "/v2/team/app/blobs/" + cfgD:
			_, _ = w.Write(cfg)
		case "/v2/team/app/blobs/" + layerD:
			_, _ = w.Write(layer)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer regSrv.Close()
	regHost := strings.TrimPrefix(regSrv.URL, "http://")

	// 2. Start Hub + Proxy-Agent + Isolated Agent (MockAdapter)
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")
	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	hubSrv := httptest.NewServer(NewServer(ServerConfig{DataDir: dataDir}, store, mgr, nil))
	defer hubSrv.Close()

	cl := &http.Client{}
	resp, _ := cl.Post(hubSrv.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	cookies := resp.Cookies()
	resp.Body.Close()

	doJSON := func(method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, hubSrv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	_, _ = doJSON(http.MethodPost, "/api/v1/secrets/generate-key", `{"persist":true}`)

	_, proxyEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"dmz-proxy"}`)
	proxyID := proxyEnroll["agent_id"].(string)
	proxyTok := proxyEnroll["token"].(string)

	_, agentEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"airgap-node"}`)
	agentID := agentEnroll["agent_id"].(string)
	agentTok := agentEnroll["token"].(string)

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

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, listOut := doJSON(http.MethodGet, "/api/v1/agents", "")
		raw, _ := json.Marshal(listOut)
		if strings.Contains(string(raw), `"runtime_type":"proxy"`) && strings.Contains(string(raw), `"status":"online"`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mock := runtime.NewMockAdapter()
	ag := agent.New(agent.Config{
		AgentID:   agentID,
		AgentName: "airgap-node",
		HubURL:    strings.Replace(prxSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     agentTok,
		StacksDir: filepath.Join(tmp, "stacks"),
		Adapter:   mock,
	})
	agCtx, agCancel := context.WithCancel(context.Background())
	defer agCancel()
	go func() { _ = ag.Run(agCtx) }()

	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, gOut := doJSON(http.MethodGet, "/api/v1/agents/"+agentID, "")
		if m, ok := gOut["agent"].(map[string]any); ok && m["status"] == "online" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 3. Create & test OCI Registry on Hub (secret encrypted with age and masked)
	rReg, regOut := doJSON(http.MethodPost, "/api/v1/registries", `{
		"name":"corp-reg",
		"registry_host":"`+regHost+`",
		"username":"robot",
		"secret":"topsecret-reg-token",
		"plain_http":true
	}`)
	if rReg.StatusCode != http.StatusCreated {
		t.Fatalf("create registry failed: %d %+v", rReg.StatusCode, regOut)
	}
	regID := regOut["registry"].(map[string]any)["id"].(string)
	regJSON, _ := json.Marshal(regOut)
	if strings.Contains(string(regJSON), "topsecret-reg-token") || regOut["registry"].(map[string]any)["has_secret"] != true {
		t.Fatalf("registry secret leaked or has_secret missing: %s", string(regJSON))
	}

	rTest, testOut := doJSON(http.MethodPost, "/api/v1/registries/"+regID+"/test", "")
	if rTest.StatusCode != http.StatusOK || testOut["ok"] != true {
		t.Fatalf("registry test failed: %d %+v", rTest.StatusCode, testOut)
	}

	// 4. Manual Push via Hub -> Proxy -> Agent
	imgRef := regHost + "/team/app:1.0"
	rPush, pushOut := doJSON(http.MethodPost, "/api/v1/agents/"+agentID+"/images/push", `{"image_ref":"`+imgRef+`"}`)
	if rPush.StatusCode != http.StatusOK {
		t.Fatalf("manual push failed: %d %+v", rPush.StatusCode, pushOut)
	}

	rList, listOut := doJSON(http.MethodGet, "/api/v1/agents/"+agentID+"/images", "")
	if rList.StatusCode != http.StatusOK || !strings.Contains(func() string { b, _ := json.Marshal(listOut); return string(b) }(), imgRef) {
		t.Fatalf("list agent images missing pushed ref: %d %+v", rList.StatusCode, listOut)
	}

	// Check-updates right after push must recognize ConfigDigest == ImageID -> up to date!
	rChk, chkOut := doJSON(http.MethodPost, "/api/v1/agents/"+agentID+"/images/check-updates", "")
	if rChk.StatusCode != http.StatusOK {
		t.Fatalf("check-updates failed: %d %+v", rChk.StatusCode, chkOut)
	}
	chkImgs := chkOut["images"].([]any)
	if len(chkImgs) != 1 || chkImgs[0].(map[string]any)["update_available"] != false {
		t.Fatalf("expected pushed image to be up_to_date via ConfigDigest==ImageID, got %+v", chkOut)
	}

	// 5. Manual .tar.gz archive upload (multipart/form-data) through Proxy -> Agent
	var rawTar bytes.Buffer
	tw := tar.NewWriter(&rawTar)
	cfgUp := []byte(`{"architecture":"amd64"}`)
	cfgUpSum := sha256.Sum256(cfgUp)
	cfgUpName := hex.EncodeToString(cfgUpSum[:]) + ".json"
	manUp := `[{"Config":"` + cfgUpName + `","RepoTags":["offline-upload/tool:2.0"],"Layers":[]}]`
	_ = tw.WriteHeader(&tar.Header{Name: cfgUpName, Mode: 0o644, Size: int64(len(cfgUp))})
	_, _ = tw.Write(cfgUp)
	_ = tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(manUp))})
	_, _ = tw.Write([]byte(manUp))
	_ = tw.Close()

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(rawTar.Bytes())
	_ = gw.Close()

	var mpBody bytes.Buffer
	mw := multipart.NewWriter(&mpBody)
	fw, _ := mw.CreateFormFile("file", "tool.tar.gz")
	_, _ = fw.Write(gzBuf.Bytes())
	_ = mw.Close()

	mpReq, _ := http.NewRequest(http.MethodPost, hubSrv.URL+"/api/v1/agents/"+agentID+"/images/load", &mpBody)
	mpReq.Header.Set("Content-Type", mw.FormDataContentType())
	for _, c := range cookies {
		mpReq.AddCookie(c)
	}
	mpResp, err := cl.Do(mpReq)
	if err != nil {
		t.Fatalf("multipart upload failed: %v", err)
	}
	var mpOut map[string]any
	_ = json.NewDecoder(mpResp.Body).Decode(&mpOut)
	mpResp.Body.Close()
	if mpResp.StatusCode != http.StatusOK {
		t.Fatalf("multipart load returned %d: %+v", mpResp.StatusCode, mpOut)
	}
	mpJSON, _ := json.Marshal(mpOut)
	if !strings.Contains(string(mpJSON), "offline-upload/tool:2.0") {
		t.Fatalf("expected loaded image offline-upload/tool:2.0, got %s", string(mpJSON))
	}

	// 6. Auto-Update with image_delivery = "hub_push" through Proxy
	_, stOut := doJSON(http.MethodPost, "/api/v1/stacks", `{
		"name":"airgap-stack",
		"agent_id":"`+agentID+`",
		"compose_yaml":"services:\n  app:\n    image: `+imgRef+`\n"
	}`)
	stackID := stOut["stack"].(map[string]any)["id"].(string)
	rDep, depOut := doJSON(http.MethodPost, "/api/v1/stacks/"+stackID+"/deploy", "")
	if rDep.StatusCode != http.StatusOK {
		t.Fatalf("deploy stack failed: %d %+v", rDep.StatusCode, depOut)
	}

	rPol, polOut := doJSON(http.MethodPut, "/api/v1/updates/policies/"+stackID, `{
		"mode":"auto",
		"image_delivery":"hub_push",
		"tag_strategy":"same_tag",
		"pre_update_backup":false,
		"auto_rollback":true
	}`)
	if rPol.StatusCode != http.StatusOK || polOut["policy"].(map[string]any)["image_delivery"] != "hub_push" {
		t.Fatalf("save hub_push update policy failed: %d %+v", rPol.StatusCode, polOut)
	}

	// Flip registry to v2 and trigger update check -> Hub detects, pushes v2 over Proxy, and applies with SkipPull
	useV2.Store(true)
	rUpdChk, updChkOut := doJSON(http.MethodPost, "/api/v1/updates/check", `{"stack_id":"`+stackID+`"}`)
	if rUpdChk.StatusCode != http.StatusOK {
		t.Fatalf("hub_push update check failed: %d %+v", rUpdChk.StatusCode, updChkOut)
	}
	results := updChkOut["results"].([]any)
	if len(results) != 1 || results[0].(map[string]any)["services"].([]any)[0].(map[string]any)["update_available"] != true {
		t.Fatalf("expected update_available=true for v2, got %+v", updChkOut)
	}

	// Verify update_events recorded status="updated"
	_, histOut := doJSON(http.MethodGet, "/api/v1/updates/history?stack_id="+stackID, "")
	histJSON, _ := json.Marshal(histOut)
	if !strings.Contains(string(histJSON), `"status":"updated"`) {
		t.Fatalf("expected status=updated in history after auto hub_push, got %s", string(histJSON))
	}

	// Verify subsequent check-updates sees v2 is now installed on the agent!
	_, chkAfter := doJSON(http.MethodPost, "/api/v1/agents/"+agentID+"/images/check-updates", "")
	for _, rawItem := range chkAfter["images"].([]any) {
		it := rawItem.(map[string]any)
		if it["repo_tag"] == imgRef && it["update_available"] != false {
			t.Fatalf("expected %s to be up_to_date after hub_push auto update, got %+v", imgRef, it)
		}
	}
}

func TestRegistryPullThroughProxyDirectAndViaProxyAgent(t *testing.T) {
	agentBlob := bytes.Repeat([]byte("agent-layer-bytes-"), 24*1024) // > 400 KiB -> multi-chunk WSS tunnel
	agentBlobSum := sha256.Sum256(agentBlob)
	agentBlobDigest := "sha256:" + hex.EncodeToString(agentBlobSum[:])
	agentManifest := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[{"digest":"` + agentBlobDigest + `"}]}`)
	agentManSum := sha256.Sum256(agentManifest)
	agentManDigest := "sha256:" + hex.EncodeToString(agentManSum[:])

	privManifest := []byte(`{"schemaVersion":2,"private":true}`)
	privSum := sha256.Sum256(privManifest)
	privManDigest := "sha256:" + hex.EncodeToString(privSum[:])

	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/pierward/pierward-agent/manifests/latest":
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", agentManDigest)
			if r.Method != http.MethodHead {
				_, _ = w.Write(agentManifest)
			}
		case "/v2/pierward/pierward-agent/blobs/" + agentBlobDigest:
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Docker-Content-Digest", agentBlobDigest)
			if r.Method != http.MethodHead {
				_, _ = w.Write(agentBlob)
			}
		case "/v2/team/private/manifests/1.0":
			u, p, ok := r.BasicAuth()
			if !ok || u != "robot" || p != "reg-pass" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", privManDigest)
			if r.Method != http.MethodHead {
				_, _ = w.Write(privManifest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer regSrv.Close()
	regHost := strings.TrimPrefix(regSrv.URL, "http://")

	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")
	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	hubSrv := httptest.NewServer(NewServer(ServerConfig{
		DataDir:           dataDir,
		AgentImage:        regHost + "/pierward/pierward-agent:latest",
		RegistryProxyMode: "agent-only",
	}, store, mgr, nil))
	defer hubSrv.Close()

	cl := &http.Client{}
	resp, _ := cl.Post(hubSrv.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	cookies := resp.Cookies()
	resp.Body.Close()

	doJSON := func(method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, hubSrv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	_, _ = doJSON(http.MethodPost, "/api/v1/secrets/generate-key", `{"persist":true}`)
	_, _ = doJSON(http.MethodPost, "/api/v1/registries", `{
		"name":"priv-reg",
		"registry_host":"`+regHost+`",
		"username":"robot",
		"secret":"reg-pass",
		"plain_http":true
	}`)

	// Start Proxy-Agent connected to Hub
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

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, listOut := doJSON(http.MethodGet, "/api/v1/agents", "")
		raw, _ := json.Marshal(listOut)
		if strings.Contains(string(raw), `"runtime_type":"proxy"`) && strings.Contains(string(raw), `"status":"online"`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Create enrollment token with proxy_url and verify proxy_docker_command snippet
	rEnr, agentEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"airgap-docker","proxy_url":"`+prxSrv.URL+`"}`)
	if rEnr.StatusCode != http.StatusCreated {
		t.Fatalf("enroll-token failed: %d %+v", rEnr.StatusCode, agentEnroll)
	}
	agentID := agentEnroll["agent_id"].(string)
	agentTok := agentEnroll["token"].(string)
	prxHost := strings.TrimPrefix(prxSrv.URL, "http://")
	proxyDockerCmd, _ := agentEnroll["proxy_docker_command"].(string)
	if !strings.Contains(proxyDockerCmd, prxHost+"/pierward-agent:latest") {
		t.Fatalf("expected proxy_docker_command to reference %s/pierward-agent:latest, got %q", prxHost, proxyDockerCmd)
	}

	// Verify /v2/ ping, manifest, and multi-chunk blob through BOTH Hub and Proxy-Agent
	for _, baseURL := range []string{hubSrv.URL, prxSrv.URL} {
		pingResp, pErr := cl.Get(baseURL + "/v2/")
		if pErr != nil {
			t.Fatalf("%s /v2/ failed: %v", baseURL, pErr)
		}
		pingResp.Body.Close()
		if pingResp.StatusCode != http.StatusOK || pingResp.Header.Get("Docker-Distribution-Api-Version") != "registry/2.0" {
			t.Fatalf("%s /v2/ unexpected response: %d hdr=%v", baseURL, pingResp.StatusCode, pingResp.Header)
		}

		// Read-only enforcement: POST /v2/... must be 405
		postResp, _ := cl.Post(baseURL+"/v2/pierward-agent/blobs/uploads/", "application/octet-stream", nil)
		postResp.Body.Close()
		if postResp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s expected 405 on POST /v2/, got %d", baseURL, postResp.StatusCode)
		}

		// Unauthenticated pull of pierward-agent succeeds in agent-only mode
		manResp, mErr := cl.Get(baseURL + "/v2/pierward-agent/manifests/latest")
		if mErr != nil {
			t.Fatalf("%s manifest get failed: %v", baseURL, mErr)
		}
		gotMan, _ := io.ReadAll(manResp.Body)
		manResp.Body.Close()
		if manResp.StatusCode != http.StatusOK || !bytes.Equal(gotMan, agentManifest) || manResp.Header.Get("Docker-Content-Digest") != agentManDigest {
			t.Fatalf("%s manifest mismatch: code=%d digest=%q len=%d", baseURL, manResp.StatusCode, manResp.Header.Get("Docker-Content-Digest"), len(gotMan))
		}

		blobResp, bErr := cl.Get(baseURL + "/v2/pierward-agent/blobs/" + agentBlobDigest)
		if bErr != nil {
			t.Fatalf("%s blob get failed: %v", baseURL, bErr)
		}
		gotBlob, _ := io.ReadAll(blobResp.Body)
		blobResp.Body.Close()
		if blobResp.StatusCode != http.StatusOK || !bytes.Equal(gotBlob, agentBlob) {
			t.Fatalf("%s blob mismatch: code=%d gotLen=%d wantLen=%d", baseURL, blobResp.StatusCode, len(gotBlob), len(agentBlob))
		}

		// Non-agent repo requires auth in agent-only mode
		unauthResp, _ := cl.Get(baseURL + "/v2/" + regHost + "/team/private/manifests/1.0")
		unauthResp.Body.Close()
		if unauthResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s expected 401 for unauthenticated non-agent repo, got %d", baseURL, unauthResp.StatusCode)
		}

		// Authenticated pull with enrollment token succeeds AND does not consume enrollment token
		authReq, _ := http.NewRequest(http.MethodGet, baseURL+"/v2/"+regHost+"/team/private/manifests/1.0", nil)
		authReq.SetBasicAuth("pierward", agentTok)
		authResp, aErr := cl.Do(authReq)
		if aErr != nil {
			t.Fatalf("%s auth pull failed: %v", baseURL, aErr)
		}
		gotPriv, _ := io.ReadAll(authResp.Body)
		authResp.Body.Close()
		if authResp.StatusCode != http.StatusOK || !bytes.Equal(gotPriv, privManifest) {
			t.Fatalf("%s auth private manifest mismatch: code=%d body=%q", baseURL, authResp.StatusCode, string(gotPriv))
		}
	}

	// Verify the enrollment token was NOT consumed by registry auth -> agent can still enroll via proxy!
	ag := agent.New(agent.Config{
		AgentID:   agentID,
		AgentName: "airgap-docker",
		HubURL:    strings.Replace(prxSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     agentTok,
		StacksDir: filepath.Join(tmp, "stacks"),
		Adapter:   runtime.NewMockAdapter(),
	})
	agCtx, agCancel := context.WithCancel(context.Background())
	defer agCancel()
	go func() { _ = ag.Run(agCtx) }()

	deadline = time.Now().Add(4 * time.Second)
	enrolled := false
	for time.Now().Before(deadline) {
		_, gOut := doJSON(http.MethodGet, "/api/v1/agents/"+agentID, "")
		if m, ok := gOut["agent"].(map[string]any); ok && m["status"] == "online" {
			enrolled = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !enrolled {
		t.Fatalf("expected agent %s to enroll successfully after registry pull used enrollment token", agentID)
	}
}

func TestGetStackIncludesContainerStatsAndStreamingOutput(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")
	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	handler := NewServer(ServerConfig{
		DataDir: dataDir,
	}, store, mgr, nil)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	cl := &http.Client{Timeout: 5 * time.Second}
	setupResp, err := cl.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	cookies := setupResp.Cookies()
	setupResp.Body.Close()

	doJSON := func(method, path, body string) (*http.Response, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	_, enOut := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"stats-node"}`)
	agentID := enOut["agent_id"].(string)
	token := enOut["token"].(string)

	ag := agent.New(agent.Config{
		AgentID:   agentID,
		AgentName: "stats-node",
		HubURL:    strings.Replace(ts.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     token,
		StacksDir: filepath.Join(tmp, "stacks"),
		Adapter:   runtime.NewMockAdapter(),
	})
	agCtx, agCancel := context.WithCancel(context.Background())
	defer agCancel()
	go func() { _ = ag.Run(agCtx) }()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, gOut := doJSON(http.MethodGet, "/api/v1/agents/"+agentID, "")
		if m, ok := gOut["agent"].(map[string]any); ok && m["status"] == "online" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	_, stOut := doJSON(http.MethodPost, "/api/v1/stacks", `{"name":"demo","agent_id":"`+agentID+`","compose_yaml":"services:\n  web:\n    image: nginx:alpine\n"}`)
	stackID := stOut["stack"].(map[string]any)["id"].(string)

	// Deploy via CallAgentWithOutput
	var depRes runtime.DeployStackResult
	if err := mgr.CallAgentWithOutput(context.Background(), agentID, protocol.TypeStackDeploy, protocol.StackDeployPayload{
		StackName:   "demo",
		ComposeYAML: "services:\n  web:\n    image: nginx:alpine\n",
	}, &depRes, func(protocol.StackOutputPayload) {}); err != nil {
		t.Fatalf("CallAgentWithOutput failed: %v", err)
	}

	// Send container metric sample
	nowTS := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second).Format(time.RFC3339Nano)
	if err := ag.SendMetricsBatch(agCtx, protocol.MetricsBatchPayload{
		Host: protocol.HostMetricSample{Timestamp: nowTS, CPUPercent: 10},
		Containers: []protocol.ContainerMetricSample{
			{
				ContainerID:   "mock-demo-web",
				ContainerName: "demo-web-1",
				StackName:     "demo",
				Timestamp:     nowTS,
				CPUPercent:    12.5,
				MemUsageBytes: 64 * 1024 * 1024,
				MemLimitBytes: 512 * 1024 * 1024,
				PIDs:          4,
			},
		},
	}); err != nil {
		t.Fatalf("SendMetricsBatch 1: %v", err)
	}
	if err := ag.SendMetricsBatch(agCtx, protocol.MetricsBatchPayload{
		Host: protocol.HostMetricSample{Timestamp: nowTS, CPUPercent: 15},
		Containers: []protocol.ContainerMetricSample{
			{
				ContainerID:   "mock-demo-web",
				ContainerName: "demo-web-1",
				StackName:     "demo",
				Timestamp:     nowTS,
				CPUPercent:    27.5,
				MemUsageBytes: 128 * 1024 * 1024,
				MemLimitBytes: 512 * 1024 * 1024,
				PIDs:          4,
			},
		},
	}); err != nil {
		t.Fatalf("SendMetricsBatch 2: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, stackResp := doJSON(http.MethodGet, "/api/v1/stacks/"+stackID, "")
		statsMap, hasStats := stackResp["container_stats"].(map[string]any)
		histMap, hasHist := stackResp["container_history"].(map[string]any)
		if hasStats && hasHist {
			if _, hasC := statsMap["mock-demo-web"]; hasC {
				if rawBuckets, ok := histMap["mock-demo-web"].([]any); ok && len(rawBuckets) == 15 {
					last := rawBuckets[14].(map[string]any)
					if last["samples"].(float64) >= 2 && last["cpu_max"].(float64) == 27.5 && last["cpu_avg"].(float64) > 0 {
						return
					}
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	_, lastStackResp := doJSON(http.MethodGet, "/api/v1/stacks/"+stackID, "")
	t.Fatalf("expected GET /api/v1/stacks/%s to include container_stats and 15-minute container_history for mock-demo-web; got stats=%v hist=%v", stackID, lastStackResp["container_stats"], lastStackResp["container_history"])
}

func TestStackWeblinksAndProxyTunnel(t *testing.T) {
	// Simulated container HTTP backend reachable only from the Agent.
	targetApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("root-ok"))
		case "/app/sub":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("sub-ok:" + r.URL.Query().Get("k")))
		case "/app/echo":
			b, _ := io.ReadAll(r.Body)
			_, _ = w.Write([]byte("echo:" + string(b)))
		case "/app/redirect":
			http.Redirect(w, r, "/login", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer targetApp.Close()

	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")
	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	handler := NewServer(ServerConfig{DataDir: dataDir}, store, mgr, nil)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	cl := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	setupResp, err := cl.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	cookies := setupResp.Cookies()
	setupResp.Body.Close()

	doReq := func(method, path, body string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, raw
	}

	_, enRaw := doReq(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"tunnel-node"}`)
	var enOut map[string]any
	_ = json.Unmarshal(enRaw, &enOut)
	agentID := enOut["agent_id"].(string)
	token := enOut["token"].(string)

	ag := agent.New(agent.Config{
		AgentID:   agentID,
		AgentName: "tunnel-node",
		HubURL:    strings.Replace(ts.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     token,
		StacksDir: filepath.Join(tmp, "stacks"),
		Adapter:   runtime.NewMockAdapter(),
	})
	agCtx, agCancel := context.WithCancel(context.Background())
	defer agCancel()
	go func() { _ = ag.Run(agCtx) }()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, b := doReq(http.MethodGet, "/api/v1/agents/"+agentID, "")
		if strings.Contains(string(b), `"status":"online"`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	_, stRaw := doReq(http.MethodPost, "/api/v1/stacks", `{"name":"webstack","agent_id":"`+agentID+`","compose_yaml":"services:\n  web:\n    image: nginx:alpine\n"}`)
	var stOut map[string]any
	_ = json.Unmarshal(stRaw, &stOut)
	stackID := stOut["stack"].(map[string]any)["id"].(string)

	putBody := `{"weblinks":[{"id":"lnk-1","label":"App UI","url":"` + targetApp.URL + `/app","via_proxy":true}]}`
	putResp, putRaw := doReq(http.MethodPut, "/api/v1/stacks/"+stackID+"/weblinks", putBody)
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT weblinks failed (%d): %s", putResp.StatusCode, string(putRaw))
	}

	// GET root via proxy
	r1, b1 := doReq(http.MethodGet, "/api/v1/stacks/"+stackID+"/links/lnk-1/proxy/", "")
	if r1.StatusCode != http.StatusOK || string(b1) != "root-ok" {
		t.Fatalf("unexpected proxy root response: code=%d body=%q", r1.StatusCode, string(b1))
	}

	// GET subpath + query via proxy
	r2, b2 := doReq(http.MethodGet, "/api/v1/stacks/"+stackID+"/links/lnk-1/proxy/sub?k=hello", "")
	if r2.StatusCode != http.StatusOK || string(b2) != "sub-ok:hello" {
		t.Fatalf("unexpected proxy subpath response: code=%d body=%q", r2.StatusCode, string(b2))
	}

	// POST body via proxy
	r3, b3 := doReq(http.MethodPost, "/api/v1/stacks/"+stackID+"/links/lnk-1/proxy/echo", "payload-123")
	if r3.StatusCode != http.StatusOK || string(b3) != "echo:payload-123" {
		t.Fatalf("unexpected proxy POST response: code=%d body=%q", r3.StatusCode, string(b3))
	}

	// Redirect Location rewriting via proxy
	r4, _ := doReq(http.MethodGet, "/api/v1/stacks/"+stackID+"/links/lnk-1/proxy/redirect", "")
	expectedLoc := "/api/v1/stacks/" + stackID + "/links/lnk-1/proxy/login"
	if r4.StatusCode != http.StatusFound || r4.Header.Get("Location") != expectedLoc {
		t.Fatalf("unexpected redirect rewrite: code=%d loc=%q (want %q)", r4.StatusCode, r4.Header.Get("Location"), expectedLoc)
	}
}

func TestHubAgentVolumesCRUDAndPrune(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")
	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	handler := NewServer(ServerConfig{DataDir: dataDir}, store, mgr, nil)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	cl := &http.Client{Timeout: 5 * time.Second}
	setupResp, err := cl.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	cookies := setupResp.Cookies()
	setupResp.Body.Close()

	doReq := func(method, path, body string) (*http.Response, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp, out
	}

	_, enOut := doReq(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"vol-node"}`)
	agentID := enOut["agent_id"].(string)
	token := enOut["token"].(string)

	ag := agent.New(agent.Config{
		AgentID:   agentID,
		AgentName: "vol-node",
		HubURL:    strings.Replace(ts.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     token,
		StacksDir: filepath.Join(tmp, "stacks"),
		Adapter:   runtime.NewMockAdapter(),
	})
	agCtx, agCancel := context.WithCancel(context.Background())
	defer agCancel()
	go func() { _ = ag.Run(agCtx) }()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, aOut := doReq(http.MethodGet, "/api/v1/agents/"+agentID, "")
		if agMap, ok := aOut["agent"].(map[string]any); ok && agMap["status"] == "online" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Create two volumes
	r, c1 := doReq(http.MethodPost, "/api/v1/agents/"+agentID+"/volumes", `{"name":"vol_alpha","driver":"local"}`)
	if r.StatusCode != http.StatusCreated || c1["volume"].(map[string]any)["name"] != "vol_alpha" {
		t.Fatalf("create vol_alpha failed: %d %+v", r.StatusCode, c1)
	}
	r, _ = doReq(http.MethodPost, "/api/v1/agents/"+agentID+"/volumes", `{"name":"vol_beta"}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create vol_beta failed: %d", r.StatusCode)
	}

	// List volumes
	r, listOut := doReq(http.MethodGet, "/api/v1/agents/"+agentID+"/volumes", "")
	if r.StatusCode != http.StatusOK || len(listOut["volumes"].([]any)) != 2 {
		t.Fatalf("expected 2 volumes, got %d %+v", r.StatusCode, listOut)
	}

	// Delete one volume
	r, delOut := doReq(http.MethodDelete, "/api/v1/agents/"+agentID+"/volumes/vol_alpha", "")
	if r.StatusCode != http.StatusOK || delOut["deleted"] != true {
		t.Fatalf("delete vol_alpha failed: %d %+v", r.StatusCode, delOut)
	}

	// Prune remaining unused volume
	r, pruneOut := doReq(http.MethodPost, "/api/v1/agents/"+agentID+"/volumes/prune", "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("prune volumes failed: %d %+v", r.StatusCode, pruneOut)
	}
	pruned := pruneOut["result"].(map[string]any)["volumes_deleted"].([]any)
	if len(pruned) != 1 || pruned[0] != "vol_beta" {
		t.Fatalf("expected vol_beta to be pruned, got %+v", pruneOut)
	}
}
