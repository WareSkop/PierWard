package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pierward/internal/agent"
	"pierward/internal/protocol"
	"pierward/internal/proxy"
	"pierward/internal/runtime"
	"pierward/internal/updater"
)

func TestSystemUpdatesConfigStatusAssetCacheAndChain(t *testing.T) {
	tmp := t.TempDir()
	store, err := OpenStore(filepath.Join(tmp, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	hubAssetName := updater.ExpectedBinaryAssetName("hub", stdruntime.GOOS, stdruntime.GOARCH)
	proxyAssetName := updater.ExpectedBinaryAssetName("proxy", stdruntime.GOOS, stdruntime.GOARCH)
	agentAssetName := updater.ExpectedBinaryAssetName("agent", stdruntime.GOOS, stdruntime.GOARCH)

	hubBytes := []byte("hub-binary-v0.9.0")
	proxyBytes := []byte("proxy-binary-v0.9.0")
	agentBytes := []byte("agent-binary-v0.9.0")
	sumHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}

	var ghURL string
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/WareSkop/PierWard/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{
				"tag_name": "v0.9.0",
				"name": "PierWard v0.9.0",
				"body": "Chain self-update release",
				"html_url": "https://github.com/WareSkop/PierWard/releases/tag/v0.9.0",
				"published_at": "2026-12-07T15:00:00Z",
				"assets": [
					{"name": %q, "browser_download_url": "%s/dl/%s", "size": %d},
					{"name": %q, "browser_download_url": "%s/dl/%s", "size": %d},
					{"name": %q, "browser_download_url": "%s/dl/%s", "size": %d},
					{"name": "checksums.txt", "browser_download_url": "%s/dl/checksums.txt", "size": 256}
				]
			}`,
				hubAssetName, ghURL, hubAssetName, len(hubBytes),
				proxyAssetName, ghURL, proxyAssetName, len(proxyBytes),
				agentAssetName, ghURL, agentAssetName, len(agentBytes),
				ghURL,
			)
		case "/dl/" + hubAssetName:
			_, _ = w.Write(hubBytes)
		case "/dl/" + proxyAssetName:
			_, _ = w.Write(proxyBytes)
		case "/dl/" + agentAssetName:
			_, _ = w.Write(agentBytes)
		case "/dl/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n%s  %s\n%s  %s\n",
				sumHex(hubBytes), hubAssetName,
				sumHex(proxyBytes), proxyAssetName,
				sumHex(agentBytes), agentAssetName,
			)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()
	ghURL = ghSrv.URL

	mgr := NewAgentManager(store)
	var hubRestarted atomic.Bool
	var hubUpdatedVer atomic.Value

	srvObj, handler := NewServerComponents(ServerConfig{
		DataDir:       tmp,
		HubDeployMode: "binary",
		ReleaseClient: &updater.GitHubReleaseClient{
			HTTPClient: ghSrv.Client(),
			APIBaseURL: ghSrv.URL,
		},
		HubSelfUpdateFn: func(_ context.Context, targetVersion, cachedPath, expectedSHA string) error {
			raw, rErr := os.ReadFile(cachedPath)
			if rErr != nil {
				return rErr
			}
			if string(raw) != string(hubBytes) || expectedSHA != sumHex(hubBytes) {
				return fmt.Errorf("unexpected hub staged binary or sha: %s", expectedSHA)
			}
			hubUpdatedVer.Store(targetVersion)
			return nil
		},
		HubRestartFn: func() {
			hubRestarted.Store(true)
		},
	}, store, mgr, nil)
	srvObj.proxyUpdateWait = 3 * time.Second
	srvObj.agentUpdateWait = 3 * time.Second
	srvObj.updatePollInterval = 20 * time.Millisecond
	srvObj.hubReconnectGrace = 50 * time.Millisecond

	hubSrv := httptest.NewServer(handler)
	defer hubSrv.Close()

	cl := &http.Client{}
	setupResp, err := cl.Post(hubSrv.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	if err != nil {
		t.Fatal(err)
	}
	cookies := setupResp.Cookies()
	setupResp.Body.Close()

	doJSON := func(method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, hubSrv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, dErr := cl.Do(req)
		if dErr != nil {
			t.Fatalf("%s %s: %v", method, path, dErr)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	// Enroll a Proxy and an Agent behind it
	_, proxyEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"dmz-proxy"}`)
	proxyID := proxyEnroll["agent_id"].(string)
	proxyTok := proxyEnroll["token"].(string)

	_, agentEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"edge-node"}`)
	agentID := agentEnroll["agent_id"].(string)
	agentTok := agentEnroll["token"].(string)

	var proxyUpdatePayload atomic.Value
	prx, err := proxy.New(proxy.Config{
		ProxyID: proxyID,
		Name:    "dmz-proxy",
		HubURL:  strings.Replace(hubSrv.URL, "http://", "ws://", 1) + "/api/v1/proxy/ws",
		Token:   proxyTok,
		SelfUpdateLauncher: func(_ context.Context, p protocol.AgentSelfUpdatePayload) (protocol.AgentSelfUpdateResult, error) {
			proxyUpdatePayload.Store(p)
			return protocol.AgentSelfUpdateResult{AgentID: proxyID, DeployMode: "proxy", Status: "updated", Message: "proxy mocked updated"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	prxSrv := httptest.NewServer(prx.Handler())
	defer prxSrv.Close()

	prxCtx, prxCancel := context.WithCancel(context.Background())
	defer prxCancel()
	go func() { _ = prx.Run(prxCtx) }()

	var agentUpdatePayload atomic.Value
	var persistedAgentTok atomic.Value
	agentDataDir := filepath.Join(tmp, "agent-data")
	ag := agent.New(agent.Config{
		AgentID:    agentID,
		AgentName:  "edge-node",
		DeployMode: "binary",
		HubURL:     strings.Replace(prxSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:      agentTok,
		StacksDir:  filepath.Join(tmp, "stacks"),
		DataDir:    agentDataDir,
		Adapter:    runtime.NewMockAdapter(),
		OnTokenUpdated: func(newTok string) {
			persistedAgentTok.Store(newTok)
			_ = agent.SaveState(agentDataDir, agent.State{
				AgentID:    agentID,
				AgentName:  "edge-node",
				HubURL:     strings.Replace(prxSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
				AgentToken: newTok,
			})
		},
		SelfUpdateLauncher: func(_ context.Context, p protocol.AgentSelfUpdatePayload) (protocol.AgentSelfUpdateResult, error) {
			agentUpdatePayload.Store(p)
			return protocol.AgentSelfUpdateResult{AgentID: agentID, DeployMode: "binary", Status: "updated", Message: "agent mocked updated"}, nil
		},
	})
	agCtx, agCancel := context.WithCancel(context.Background())
	defer agCancel()
	go func() { _ = ag.Run(agCtx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, aOut := doJSON(http.MethodGet, "/api/v1/agents", "")
		raw, _ := json.Marshal(aOut)
		if strings.Contains(string(raw), proxyID) && strings.Contains(string(raw), agentID) && strings.Count(string(raw), `"status":"online"`) >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 1. Save ONLY the repository URL
	r, statusOut := doJSON(http.MethodPut, "/api/v1/system/updates/config", `{"github_repo":"https://github.com/WareSkop/PierWard"}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("save system update config failed: %d %+v", r.StatusCode, statusOut)
	}
	if int(statusOut["updates_available_count"].(float64)) != 3 {
		t.Fatalf("expected 3 updates available (hub, proxy, agent), got %+v", statusOut["updates_available_count"])
	}
	hubObj := statusOut["hub"].(map[string]any)
	if hubObj["update_available"] != true || hubObj["asset_available"] != true {
		t.Fatalf("expected hub update+asset available, got %+v", hubObj)
	}

	// 2. Test authenticated release asset download (401 without creds, 200 with admin cookie on Hub, 200 via Proxy HTTP tunnel with agent token)
	unauthResp, _ := cl.Get(hubSrv.URL + "/api/v1/system/release-assets/" + proxyAssetName)
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated release asset download, got %d", unauthResp.StatusCode)
	}

	adminAssetReq, _ := http.NewRequest(http.MethodGet, hubSrv.URL+"/api/v1/system/release-assets/"+proxyAssetName, nil)
	for _, c := range cookies {
		adminAssetReq.AddCookie(c)
	}
	adminAssetResp, err := cl.Do(adminAssetReq)
	if err != nil {
		t.Fatalf("admin release-asset request: %v", err)
	}
	adminAssetBody, _ := io.ReadAll(adminAssetResp.Body)
	adminAssetResp.Body.Close()
	if adminAssetResp.StatusCode != http.StatusOK || string(adminAssetBody) != string(proxyBytes) {
		t.Fatalf("unexpected admin asset response: status=%d body=%q", adminAssetResp.StatusCode, string(adminAssetBody))
	}

	// Wait until persistent agent token has been exchanged & stored
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && persistedAgentTok.Load() == nil {
		time.Sleep(20 * time.Millisecond)
	}

	// Download via Proxy HTTP tunnel using the enrolled agent's persistent bearer token
	agState, err := agent.LoadState(agentDataDir)
	if err != nil || agState.AgentToken == "" {
		t.Fatalf("expected persisted agent token, got state=%+v err=%v", agState, err)
	}
	agReq, _ := http.NewRequest(http.MethodGet, prxSrv.URL+"/api/v1/system/release-assets/"+agentAssetName, nil)
	agReq.Header.Set("Authorization", "Bearer "+agState.AgentToken)
	agReq.Header.Set("X-PierWard-Agent-ID", agentID)
	tunnelResp, err := cl.Do(agReq)
	if err != nil {
		t.Fatalf("tunneled release-asset request: %v", err)
	}
	tunnelBody, _ := io.ReadAll(tunnelResp.Body)
	tunnelResp.Body.Close()
	if tunnelResp.StatusCode != http.StatusOK || string(tunnelBody) != string(agentBytes) || tunnelResp.Header.Get("X-Checksum-SHA256") != sumHex(agentBytes) {
		t.Fatalf("unexpected tunneled asset response: status=%d body=%q sha=%q", tunnelResp.StatusCode, string(tunnelBody), tunnelResp.Header.Get("X-Checksum-SHA256"))
	}

	// 3. Trigger full chain update (Hub -> Proxy -> Agent)
	r, applyOut := doJSON(http.MethodPost, "/api/v1/system/updates/apply", `{"scope":"chain"}`)
	if r.StatusCode != http.StatusAccepted {
		t.Fatalf("apply chain update failed: %d %+v", r.StatusCode, applyOut)
	}
	jobID := applyOut["job"].(map[string]any)["id"].(string)

	// Wait for Hub phase to complete staging + trigger restart
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && !hubRestarted.Load() {
		time.Sleep(20 * time.Millisecond)
	}
	if !hubRestarted.Load() || hubUpdatedVer.Load() != "0.9.0" {
		t.Fatalf("expected hub self-update + restart triggered, restarted=%v ver=%v", hubRestarted.Load(), hubUpdatedVer.Load())
	}

	// Verify active job is persisted in SQLite at phase=hub so restart resumes it
	persisted, err := store.GetSystemUpdateJob(context.Background(), jobID)
	if err != nil || persisted.Status != "running" || persisted.CurrentPhase != "hub" {
		t.Fatalf("expected persisted running hub-phase job, got %+v err=%v", persisted, err)
	}

	// 4. Simulate Hub process coming back on v0.9.0 and resuming the job (Proxy -> Agent)
	origHubVer := HubVersion
	HubVersion = "0.9.0"
	defer func() { HubVersion = origHubVer }()

	srvObj.ResumePendingSystemUpdateJob(context.Background())

	finalJob, err := store.GetSystemUpdateJob(context.Background(), jobID)
	if err != nil {
		t.Fatalf("GetSystemUpdateJob: %v", err)
	}
	if finalJob.Status != "completed" || finalJob.CurrentPhase != "done" {
		t.Fatalf("expected completed job after resume, got %+v", finalJob)
	}
	for _, st := range finalJob.Steps {
		if st.Status != "updated" {
			t.Fatalf("expected step %s (%s) updated, got %+v", st.Name, st.Role, st)
		}
	}

	pxP, ok := proxyUpdatePayload.Load().(protocol.AgentSelfUpdatePayload)
	if !ok || pxP.ExpectedSHA256 != sumHex(proxyBytes) || !strings.HasSuffix(pxP.BinaryURL, proxyAssetName) {
		t.Fatalf("unexpected proxy self-update payload: %+v ok=%v", pxP, ok)
	}
	agP, ok := agentUpdatePayload.Load().(protocol.AgentSelfUpdatePayload)
	if !ok || agP.ExpectedSHA256 != sumHex(agentBytes) || !strings.HasSuffix(agP.BinaryURL, agentAssetName) {
		t.Fatalf("unexpected agent self-update payload: %+v ok=%v", agP, ok)
	}
}
