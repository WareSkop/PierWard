package hub

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"pierward/internal/agent"
	"pierward/internal/proxy"
	"pierward/internal/runtime"
)

func setupVolumeFilesTestClient(t *testing.T, srvURL string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	resp, err := client.Post(srvURL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"password123"}`))
	if err != nil {
		t.Fatalf("setup auth: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("auth setup status %d", resp.StatusCode)
	}
	return client
}

func TestVolumeFilesDirectAndViaProxy(t *testing.T) {
	_, _, hubSrv, _ := setupHubTestHTTP(t)
	// Reuse setupHubTestHTTP's already-initialized auth by logging in with a fresh cookie jar
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	loginResp, err := client.Post(hubSrv.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"admin","password":"password123"}`))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login status %d", loginResp.StatusCode)
	}

	doJSON := func(method, path, body string) (int, map[string]any) {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, hubSrv.URL+path, rdr)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// Enroll direct agent
	_, directEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"vol-direct"}`)
	directAgentID := directEnroll["agent_id"].(string)
	directTok := directEnroll["token"].(string)

	directAgent := agent.New(agent.Config{
		AgentID:   directAgentID,
		AgentName: "vol-direct",
		HubURL:    strings.Replace(hubSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     directTok,
		Adapter:   runtime.NewMockAdapter(),
	})
	dCtx, dCancel := context.WithCancel(context.Background())
	defer dCancel()
	go func() { _ = directAgent.Run(dCtx) }()
	waitAgentOnline(t, doJSON, directAgentID)

	// 1. Create volume
	code, _ := doJSON(http.MethodPost, "/api/v1/agents/"+directAgentID+"/volumes", `{"name":"app_config","driver":"local"}`)
	if code != http.StatusCreated {
		t.Fatalf("create volume status %d", code)
	}

	// 2. Mkdir + Write + Read + Edit
	code, _ = doJSON(http.MethodPost, "/api/v1/agents/"+directAgentID+"/volumes/app_config/mkdir", `{"path":"conf.d"}`)
	if code != http.StatusCreated {
		t.Fatalf("mkdir status %d", code)
	}
	code, _ = doJSON(http.MethodPut, "/api/v1/agents/"+directAgentID+"/volumes/app_config/file", `{"path":"conf.d/app.ini","content":"port = 8080\n","create_dirs":true}`)
	if code != http.StatusOK {
		t.Fatalf("write file status %d", code)
	}
	code, listOut := doJSON(http.MethodGet, "/api/v1/agents/"+directAgentID+"/volumes/app_config/files?path=conf.d", "")
	if code != http.StatusOK || len(listOut["entries"].([]any)) != 1 {
		t.Fatalf("list files failed (%d): %+v", code, listOut)
	}
	code, readOut := doJSON(http.MethodGet, "/api/v1/agents/"+directAgentID+"/volumes/app_config/file?path=conf.d/app.ini", "")
	if code != http.StatusOK || readOut["content"] != "port = 8080\n" {
		t.Fatalf("read file mismatch (%d): %+v", code, readOut)
	}

	// Edit file
	code, _ = doJSON(http.MethodPut, "/api/v1/agents/"+directAgentID+"/volumes/app_config/file", `{"path":"conf.d/app.ini","content":"port = 9090\n"}`)
	if code != http.StatusOK {
		t.Fatalf("edit file status %d", code)
	}

	// 3. Path traversal rejection
	code, _ = doJSON(http.MethodGet, "/api/v1/agents/"+directAgentID+"/volumes/app_config/file?path=../etc/passwd", "")
	if code < 400 {
		t.Fatalf("expected error for path traversal, got %d", code)
	}

	// 4. Multipart folder upload (preserving relative_paths)
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	_ = mw.WriteField("dir", "uploaded")
	_ = mw.WriteField("relative_paths", "nested/hello.txt")
	fw, _ := mw.CreateFormFile("files", "hello.txt")
	_, _ = fw.Write([]byte("hello-folder-upload"))
	_ = mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, hubSrv.URL+"/api/v1/agents/"+directAgentID+"/volumes/app_config/upload", &bodyBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := client.Do(upReq)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	_ = upResp.Body.Close()
	if upResp.StatusCode != http.StatusOK {
		t.Fatalf("upload status %d", upResp.StatusCode)
	}

	code, readUp := doJSON(http.MethodGet, "/api/v1/agents/"+directAgentID+"/volumes/app_config/file?path=uploaded/nested/hello.txt", "")
	if code != http.StatusOK || readUp["content"] != "hello-folder-upload" {
		t.Fatalf("uploaded file mismatch (%d): %+v", code, readUp)
	}

	// 5. Download single file
	dlResp, err := client.Get(hubSrv.URL + "/api/v1/agents/" + directAgentID + "/volumes/app_config/download?path=conf.d/app.ini")
	if err != nil {
		t.Fatalf("download file: %v", err)
	}
	dlBytes, _ := io.ReadAll(dlResp.Body)
	_ = dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK || string(dlBytes) != "port = 9090\n" {
		t.Fatalf("download file mismatch (%d): %q", dlResp.StatusCode, string(dlBytes))
	}

	// 6. Download folder as .tar.gz
	tarResp, err := client.Get(hubSrv.URL + "/api/v1/agents/" + directAgentID + "/volumes/app_config/download?path=uploaded")
	if err != nil {
		t.Fatalf("download folder: %v", err)
	}
	tarBytes, _ := io.ReadAll(tarResp.Body)
	_ = tarResp.Body.Close()
	if tarResp.StatusCode != http.StatusOK {
		t.Fatalf("download folder status %d", tarResp.StatusCode)
	}
	gr, err := gzip.NewReader(bytes.NewReader(tarBytes))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	tr := tar.NewReader(gr)
	foundNested := false
	for {
		hdr, tErr := tr.Next()
		if tErr == io.EOF {
			break
		}
		if tErr != nil {
			t.Fatalf("tar next: %v", tErr)
		}
		if hdr.Name == "nested/hello.txt" {
			foundNested = true
		}
	}
	_ = gr.Close()
	if !foundNested {
		t.Fatal("expected nested/hello.txt inside downloaded folder .tar.gz")
	}

	// 7. Delete file
	code, _ = doJSON(http.MethodDelete, "/api/v1/agents/"+directAgentID+"/volumes/app_config/files?path=uploaded&recursive=true", "")
	if code != http.StatusOK {
		t.Fatalf("delete folder status %d", code)
	}

	// 8. Proxied Agent -> Proxy -> Hub volume file operations
	_, proxyEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"vol-proxy"}`)
	proxyID := proxyEnroll["agent_id"].(string)
	proxyTok := proxyEnroll["token"].(string)

	prx, err := proxy.New(proxy.Config{
		ProxyID: proxyID,
		Name:    "vol-proxy",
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

	_, proxiedEnroll := doJSON(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"vol-proxied-agent"}`)
	proxiedID := proxiedEnroll["agent_id"].(string)
	proxiedTok := proxiedEnroll["token"].(string)

	proxiedAgent := agent.New(agent.Config{
		AgentID:   proxiedID,
		AgentName: "vol-proxied-agent",
		HubURL:    strings.Replace(prxSrv.URL, "http://", "ws://", 1) + "/api/v1/agent/ws",
		Token:     proxiedTok,
		Adapter:   runtime.NewMockAdapter(),
	})
	pCtx, pCancel := context.WithCancel(context.Background())
	defer pCancel()
	go func() { _ = proxiedAgent.Run(pCtx) }()
	waitAgentOnline(t, doJSON, proxiedID)

	code, _ = doJSON(http.MethodPost, "/api/v1/agents/"+proxiedID+"/volumes", `{"name":"proxy_vol","driver":"local"}`)
	if code != http.StatusCreated {
		t.Fatalf("proxied create volume status %d", code)
	}
	code, _ = doJSON(http.MethodPost, "/api/v1/agents/"+proxiedID+"/volumes/proxy_vol/mkdir", `{"path":"sub"}`)
	if code != http.StatusCreated {
		t.Fatalf("proxied mkdir status %d", code)
	}
	code, _ = doJSON(http.MethodPut, "/api/v1/agents/"+proxiedID+"/volumes/proxy_vol/file", `{"path":"settings.yml","content":"mode: proxy\n"}`)
	if code != http.StatusOK {
		t.Fatalf("proxied write file status %d", code)
	}
	code, pRead := doJSON(http.MethodGet, "/api/v1/agents/"+proxiedID+"/volumes/proxy_vol/file?path=settings.yml", "")
	if code != http.StatusOK || pRead["content"] != "mode: proxy\n" {
		t.Fatalf("proxied read file mismatch (%d): %+v", code, pRead)
	}

	// Proxied multipart folder upload
	var pBody bytes.Buffer
	pmw := multipart.NewWriter(&pBody)
	_ = pmw.WriteField("dir", "sub")
	_ = pmw.WriteField("relative_paths", "deep/cfg.json")
	pfw, _ := pmw.CreateFormFile("files", "cfg.json")
	_, _ = pfw.Write([]byte(`{"proxy":true}`))
	_ = pmw.Close()
	pUpReq, _ := http.NewRequest(http.MethodPost, hubSrv.URL+"/api/v1/agents/"+proxiedID+"/volumes/proxy_vol/upload", &pBody)
	pUpReq.Header.Set("Content-Type", pmw.FormDataContentType())
	pUpResp, err := client.Do(pUpReq)
	if err != nil {
		t.Fatalf("proxied upload: %v", err)
	}
	_ = pUpResp.Body.Close()
	if pUpResp.StatusCode != http.StatusOK {
		t.Fatalf("proxied upload status %d", pUpResp.StatusCode)
	}

	// Proxied single-file download
	pDlResp, err := client.Get(hubSrv.URL + "/api/v1/agents/" + proxiedID + "/volumes/proxy_vol/download?path=sub/deep/cfg.json")
	if err != nil {
		t.Fatalf("proxied download file: %v", err)
	}
	pDlBytes, _ := io.ReadAll(pDlResp.Body)
	_ = pDlResp.Body.Close()
	if pDlResp.StatusCode != http.StatusOK || string(pDlBytes) != `{"proxy":true}` {
		t.Fatalf("proxied download file mismatch (%d): %q", pDlResp.StatusCode, string(pDlBytes))
	}

	// Proxied folder .tar.gz download
	pTarResp, err := client.Get(hubSrv.URL + "/api/v1/agents/" + proxiedID + "/volumes/proxy_vol/download?path=sub")
	if err != nil {
		t.Fatalf("proxied download folder: %v", err)
	}
	pTarBytes, _ := io.ReadAll(pTarResp.Body)
	_ = pTarResp.Body.Close()
	if pTarResp.StatusCode != http.StatusOK {
		t.Fatalf("proxied download folder status %d", pTarResp.StatusCode)
	}
	pgr, err := gzip.NewReader(bytes.NewReader(pTarBytes))
	if err != nil {
		t.Fatalf("proxied gzip reader: %v", err)
	}
	ptr := tar.NewReader(pgr)
	pFound := false
	for {
		hdr, tErr := ptr.Next()
		if tErr == io.EOF {
			break
		}
		if tErr != nil {
			t.Fatalf("proxied tar next: %v", tErr)
		}
		if hdr.Name == "deep/cfg.json" {
			pFound = true
		}
	}
	_ = pgr.Close()
	if !pFound {
		t.Fatal("expected deep/cfg.json inside proxied folder .tar.gz")
	}

	// Proxied delete
	code, _ = doJSON(http.MethodDelete, "/api/v1/agents/"+proxiedID+"/volumes/proxy_vol/files?path=sub&recursive=true", "")
	if code != http.StatusOK {
		t.Fatalf("proxied delete status %d", code)
	}
}
