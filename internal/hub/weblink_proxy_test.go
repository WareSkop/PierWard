package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"pierward/internal/agent"
	"pierward/internal/runtime"
)

func TestRewriteProxyURL(t *testing.T) {
	prefix := "/api/v1/stacks/stk-1/links/lnk-1/proxy"
	rootBase, _ := url.Parse("http://10.0.0.5:3000")
	subBase, _ := url.Parse("http://10.0.0.5:3000/app")

	cases := []struct {
		name string
		base *url.URL
		in   string
		want string
	}{
		{"root-relative asset", rootBase, "/assets/index-abc.css", prefix + "/assets/index-abc.css"},
		{"root slash", rootBase, "/", prefix + "/"},
		{"root with query and hash", rootBase, "/login?next=%2Fhome#top", prefix + "/login?next=%2Fhome#top"},
		{"same-origin absolute", rootBase, "http://10.0.0.5:3000/static/app.js?v=2", prefix + "/static/app.js?v=2"},
		{"same-origin protocol-relative", rootBase, "//10.0.0.5:3000/img/logo.png", prefix + "/img/logo.png"},
		{"external protocol-relative untouched", rootBase, "//cdn.example.com/lib.js", "//cdn.example.com/lib.js"},
		{"external https untouched", rootBase, "https://fonts.googleapis.com/css2?family=Inter", "https://fonts.googleapis.com/css2?family=Inter"},
		{"relative path untouched", rootBase, "assets/index.css", "assets/index.css"},
		{"dot-relative untouched", rootBase, "./chunk.js", "./chunk.js"},
		{"already prefixed idempotent", rootBase, prefix + "/assets/index.css", prefix + "/assets/index.css"},
		{"hash only untouched", rootBase, "#section-2", "#section-2"},
		{"query only untouched", rootBase, "?tab=journal", "?tab=journal"},
		{"data uri untouched", rootBase, "data:image/svg+xml;base64,PHN2Zz4=", "data:image/svg+xml;base64,PHN2Zz4="},
		{"javascript uri untouched", rootBase, "javascript:void(0)", "javascript:void(0)"},
		{"mailto untouched", rootBase, "mailto:test@example.com", "mailto:test@example.com"},
		{"subpath deduplication exact", subBase, "/app", prefix + "/"},
		{"subpath deduplication child", subBase, "/app/static/app.css", prefix + "/static/app.css"},
		{"subpath deduplication absolute", subBase, "http://10.0.0.5:3000/app/login?a=1", prefix + "/login?a=1"},
		{"subpath non-matching root kept under prefix", subBase, "/login", prefix + "/login"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rewriteProxyURL(tc.in, prefix, tc.base)
			if got != tc.want {
				t.Fatalf("rewriteProxyURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRewriteProxyCSS(t *testing.T) {
	prefix := "/api/v1/stacks/stk-1/links/lnk-1/proxy"
	baseURL, _ := url.Parse("http://10.0.0.5:3000")

	in := `/* url(/ignored/in/comment.png) */
@import "/styles/reset.css";
@import '/styles/theme.css' screen;
@import url("/styles/extra.css");
@font-face {
  src: url(/fonts/inter.woff2) format("woff2"),
       url('/fonts/inter.woff') format("woff"),
       url("http://10.0.0.5:3000/fonts/inter.ttf");
}
.hero {
  background: url("data:image/png;base64,AAAA"), url(https://cdn.example.com/bg.png), url(./local.png);
  content: "url(/not-a-real-url)";
}
`
	got := rewriteProxyCSS(in, prefix, baseURL)

	mustContain := []string{
		`/* url(/ignored/in/comment.png) */`,
		`@import "` + prefix + `/styles/reset.css";`,
		`@import '` + prefix + `/styles/theme.css' screen;`,
		`@import url("` + prefix + `/styles/extra.css");`,
		`url(` + prefix + `/fonts/inter.woff2)`,
		`url('` + prefix + `/fonts/inter.woff')`,
		`url("` + prefix + `/fonts/inter.ttf")`,
		`url("data:image/png;base64,AAAA")`,
		`url(https://cdn.example.com/bg.png)`,
		`url(./local.png)`,
		`content: "url(/not-a-real-url)";`,
	}
	for _, sub := range mustContain {
		if !strings.Contains(got, sub) {
			t.Fatalf("rewritten CSS missing %q\nfull output:\n%s", sub, got)
		}
	}
}

func TestRewriteProxyJS(t *testing.T) {
	prefix := "/api/v1/stacks/stk-1/links/lnk-1/proxy"
	baseURL, _ := url.Parse("http://10.0.0.5:3000")

	in := `// import "/ignored/comment.js"
/* export * from "/ignored/block.js" */
import "/assets/polyfills.js";
import { a, b } from "/assets/vendor.js";
export * from '/assets/shared.js';
const lazy = () => import("/_app/immutable/chunks/page.js");
const rel = () => import("./local.js");
const msg = "copy from '/etc/hosts' and import('/not-real')";
const tpl = ` + "`from '/template/${foo}'`" + `;
const re = /from "\/regex"/g;
obj.from("/not-a-module");
`
	got := rewriteProxyJS(in, prefix, baseURL)

	mustContain := []string{
		`// import "/ignored/comment.js"`,
		`/* export * from "/ignored/block.js" */`,
		`import "` + prefix + `/assets/polyfills.js";`,
		`import { a, b } from "` + prefix + `/assets/vendor.js";`,
		`export * from '` + prefix + `/assets/shared.js';`,
		`import("` + prefix + `/_app/immutable/chunks/page.js")`,
		`import("./local.js")`,
		`const msg = "copy from '/etc/hosts' and import('/not-real')";`,
		"const tpl = `from '/template/${foo}'`;",
		`const re = /from "\/regex"/g;`,
		`obj.from("/not-a-module");`,
	}
	for _, sub := range mustContain {
		if !strings.Contains(got, sub) {
			t.Fatalf("rewritten JS missing %q\nfull output:\n%s", sub, got)
		}
	}
}

func TestRewriteProxyHTML(t *testing.T) {
	prefix := "/api/v1/stacks/stk-1/links/lnk-1/proxy"
	baseURL, _ := url.Parse("http://10.0.0.5:3000")

	in := `<!DOCTYPE html>
<html lang="de">
<head>
  <meta charset="utf-8">
  <meta http-equiv="Content-Security-Policy" content="default-src 'self'">
  <meta http-equiv="refresh" content="5; url=/login">
  <link rel="stylesheet" crossorigin href="/assets/index-123.css" integrity="sha384-abc">
  <script type="module" crossorigin src="/assets/index-456.js" integrity="sha384-def"></script>
  <script type="importmap">{"imports":{"app":"/assets/app.js"}}</script>
  <style>body { background: url('/img/bg.svg'); }</style>
</head>
<body>
  <!--$--><div style="background-image:url(/img/card.png)">
    <a href="/strategien?sort=asc&amp;page=2">Strategien</a>
    <img src="/logo.png" srcset="/logo.png 1x, /logo@2x.png 2x">
    <form action="/api/trades" method="post"></form>
    <a href="https://example.org/docs">External</a>
  </div><!--/$-->
  <script type="module">import("/_app/start.js");</script>
  <script type="application/json">{"href":"/keep-json-intact"}</script>
</body>
</html>`

	got := string(rewriteProxyHTML([]byte(in), prefix, baseURL))

	mustContain := []string{
		`<script data-pierward-proxy="1">`,
		`data-pierward-stripped-csp="Content-Security-Policy"`,
		`content="5; url=` + prefix + `/login"`,
		`href="` + prefix + `/assets/index-123.css"`,
		`src="` + prefix + `/assets/index-456.js"`,
		`{"imports":{"app":"` + prefix + `/assets/app.js"}}`,
		`body { background: url('` + prefix + `/img/bg.svg'); }`,
		`<!--$-->`,
		`<!--/$-->`,
		`style="background-image:url(` + prefix + `/img/card.png)"`,
		`href="` + prefix + `/strategien?sort=asc&amp;page=2"`,
		`src="` + prefix + `/logo.png"`,
		`srcset="` + prefix + `/logo.png 1x, ` + prefix + `/logo@2x.png 2x"`,
		`action="` + prefix + `/api/trades"`,
		`href="https://example.org/docs"`,
		`import("` + prefix + `/_app/start.js");`,
		`{"href":"/keep-json-intact"}`,
	}
	for _, sub := range mustContain {
		if !strings.Contains(got, sub) {
			t.Fatalf("rewritten HTML missing %q\nfull output:\n%s", sub, got)
		}
	}
	if strings.Contains(got, `integrity="sha384-`) {
		t.Fatalf("expected SRI integrity attribute to be stripped on rewritten tags:\n%s", got)
	}
}

func TestRewriteProxyHTMLFragmentDoesNotInjectShim(t *testing.T) {
	prefix := "/api/v1/stacks/stk-1/links/lnk-1/proxy"
	baseURL, _ := url.Parse("http://10.0.0.5:3000")

	frag := `<div class="card"><a href="/item/42">Item 42</a></div>`
	got := string(rewriteProxyHTML([]byte(frag), prefix, baseURL))
	if strings.Contains(got, `data-pierward-proxy`) {
		t.Fatalf("partial HTML fragment should not receive proxy shim script: %s", got)
	}
	want := `<div class="card"><a href="` + prefix + `/item/42">Item 42</a></div>`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRewriteProxySetCookie(t *testing.T) {
	prefix := "/api/v1/stacks/stk-1/links/lnk-1/proxy"

	c1, ok := rewriteProxySetCookie("app_sid=xyz; Path=/; Domain=10.0.0.5; HttpOnly; Secure; SameSite=None", prefix, false)
	if !ok {
		t.Fatal("expected app_sid cookie to be kept")
	}
	if strings.Contains(c1, "Domain=") || strings.Contains(c1, "Secure") || strings.Contains(c1, "SameSite=None") {
		t.Fatalf("unexpected attributes in HTTP rewritten cookie: %q", c1)
	}
	if !strings.Contains(c1, "Path="+prefix+"/") || !strings.Contains(c1, "SameSite=Lax") || !strings.Contains(c1, "HttpOnly") {
		t.Fatalf("missing expected attributes in rewritten cookie: %q", c1)
	}

	c2, ok := rewriteProxySetCookie("app_sid=xyz; Secure; SameSite=None", prefix, true)
	if !ok || !strings.Contains(c2, "Secure") || !strings.Contains(c2, "Path="+prefix+"/") {
		t.Fatalf("expected HTTPS cookie to keep Secure and add scoped Path: %q", c2)
	}

	if _, ok := rewriteProxySetCookie("pierward_session=evil; Path=/", prefix, true); ok {
		t.Fatal("expected pierward_session cookie from upstream to be dropped")
	}
}

func TestStackWeblinkProxyRewritesAssetsGzipAndRefererFallback(t *testing.T) {
	// Simulate a modern SSR/SPA web app (like TradeLog) serving gzipped HTML,
	// root-relative CSS with url(/fonts/...), ES-module JS, and an API endpoint.
	var lastOrigin, lastReferer string
	targetApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastOrigin = r.Header.Get("Origin")
		lastReferer = r.Header.Get("Referer")
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Security-Policy", "default-src 'self'")
			w.Header().Set("Set-Cookie", "tradelog_sid=abc; Path=/; Domain=localhost; HttpOnly")
			var gzBuf bytes.Buffer
			gz := gzip.NewWriter(&gzBuf)
			_, _ = gz.Write([]byte(`<!doctype html><html><head>` +
				`<link rel="stylesheet" href="/assets/app.css" integrity="sha384-xyz">` +
				`<script type="module" src="/assets/app.js"></script>` +
				`</head><body><a href="/strategien">Strategien</a></body></html>`))
			_ = gz.Close()
			_, _ = w.Write(gzBuf.Bytes())
		case "/assets/app.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = w.Write([]byte(`@font-face{src:url('/fonts/inter.woff2')} body{color:#111}`))
		case "/assets/app.js":
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			_, _ = w.Write([]byte(`import { init } from "/assets/chunk.js"; init();`))
		case "/fonts/inter.woff2":
			w.Header().Set("Content-Type", "font/woff2")
			_, _ = w.Write([]byte("WOFF2-BYTES"))
		case "/_next/static/css/escaped.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = w.Write([]byte(`.escaped{background:url(/img/bg.png)}`))
		case "/api/trades":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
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

	uiFS := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>PIERWARD-SPA</body></html>")},
	}
	mgr := NewAgentManager(store)
	handler := NewServer(ServerConfig{DataDir: dataDir}, store, mgr, uiFS)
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

	doReq := func(method, reqPath, body string, extraHeaders map[string]string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+reqPath, strings.NewReader(body))
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, reqPath, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, raw
	}

	_, enRaw := doReq(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"web-node"}`, map[string]string{"Content-Type": "application/json"})
	var enOut map[string]any
	_ = json.Unmarshal(enRaw, &enOut)
	agentID := enOut["agent_id"].(string)
	token := enOut["token"].(string)

	ag := agent.New(agent.Config{
		AgentID:   agentID,
		AgentName: "web-node",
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
		_, b := doReq(http.MethodGet, "/api/v1/agents/"+agentID, "", nil)
		if strings.Contains(string(b), `"status":"online"`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	_, stRaw := doReq(http.MethodPost, "/api/v1/stacks", `{"name":"tradelog","agent_id":"`+agentID+`","compose_yaml":"services:\n  web:\n    image: nginx:alpine\n"}`, map[string]string{"Content-Type": "application/json"})
	var stOut map[string]any
	_ = json.Unmarshal(stRaw, &stOut)
	stackID := stOut["stack"].(map[string]any)["id"].(string)

	putBody := `{"weblinks":[{"id":"lnk-tl","label":"TradeLog","url":"` + targetApp.URL + `","via_proxy":true}]}`
	putResp, putRaw := doReq(http.MethodPut, "/api/v1/stacks/"+stackID+"/weblinks", putBody, map[string]string{"Content-Type": "application/json"})
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT weblinks failed (%d): %s", putResp.StatusCode, string(putRaw))
	}

	proxyPrefix := "/api/v1/stacks/" + stackID + "/links/lnk-tl/proxy"

	// 1. Gzipped HTML root is transparently decompressed, rewritten, CSP stripped, cookie scoped, shim injected
	rHTML, bHTML := doReq(http.MethodGet, proxyPrefix+"/", "", map[string]string{"Accept-Encoding": "gzip, br"})
	if rHTML.StatusCode != http.StatusOK {
		t.Fatalf("HTML GET failed: %d %s", rHTML.StatusCode, string(bHTML))
	}
	if rHTML.Header.Get("Content-Encoding") != "" {
		t.Fatalf("expected Content-Encoding to be removed after rewriting, got %q", rHTML.Header.Get("Content-Encoding"))
	}
	if rHTML.Header.Get("Content-Security-Policy") != "" {
		t.Fatalf("expected upstream CSP to be stripped on rewritten HTML, got %q", rHTML.Header.Get("Content-Security-Policy"))
	}
	setCookie := rHTML.Header.Get("Set-Cookie")
	if !strings.Contains(setCookie, "tradelog_sid=abc") || !strings.Contains(setCookie, "Path="+proxyPrefix+"/") || strings.Contains(setCookie, "Domain=") {
		t.Fatalf("unexpected rewritten Set-Cookie: %q", setCookie)
	}
	htmlStr := string(bHTML)
	if !strings.Contains(htmlStr, `href="`+proxyPrefix+`/assets/app.css"`) ||
		!strings.Contains(htmlStr, `src="`+proxyPrefix+`/assets/app.js"`) ||
		!strings.Contains(htmlStr, `href="`+proxyPrefix+`/strategien"`) ||
		!strings.Contains(htmlStr, `data-pierward-proxy="1"`) ||
		strings.Contains(htmlStr, `integrity=`) {
		t.Fatalf("HTML was not rewritten properly:\n%s", htmlStr)
	}

	// 2. CSS url(...) is rewritten
	rCSS, bCSS := doReq(http.MethodGet, proxyPrefix+"/assets/app.css", "", nil)
	if rCSS.StatusCode != http.StatusOK || !strings.Contains(string(bCSS), `url('`+proxyPrefix+`/fonts/inter.woff2')`) {
		t.Fatalf("CSS rewrite failed (%d): %s", rCSS.StatusCode, string(bCSS))
	}

	// 3. JS ES module import is rewritten
	rJS, bJS := doReq(http.MethodGet, proxyPrefix+"/assets/app.js", "", nil)
	if rJS.StatusCode != http.StatusOK || !strings.Contains(string(bJS), `from "`+proxyPrefix+`/assets/chunk.js"`) {
		t.Fatalf("JS rewrite failed (%d): %s", rJS.StatusCode, string(bJS))
	}

	// 4. Binary font passes through untouched
	rFont, bFont := doReq(http.MethodGet, proxyPrefix+"/fonts/inter.woff2", "", nil)
	if rFont.StatusCode != http.StatusOK || string(bFont) != "WOFF2-BYTES" {
		t.Fatalf("font proxy failed (%d): %q", rFont.StatusCode, string(bFont))
	}

	// 5. Origin & Referer headers are rewritten to target upstream on API requests
	rAPI, bAPI := doReq(http.MethodPost, proxyPrefix+"/api/trades", `{}`, map[string]string{
		"Origin":  ts.URL,
		"Referer": ts.URL + proxyPrefix + "/",
	})
	if rAPI.StatusCode != http.StatusOK || string(bAPI) != `{"ok":true}` {
		t.Fatalf("API POST failed (%d): %s", rAPI.StatusCode, string(bAPI))
	}
	if lastOrigin != targetApp.URL {
		t.Fatalf("expected upstream Origin %q, got %q", targetApp.URL, lastOrigin)
	}
	if lastReferer != targetApp.URL+"/" {
		t.Fatalf("expected upstream Referer %q, got %q", targetApp.URL+"/", lastReferer)
	}

	// 6. Defense-in-depth Referer fallback catches escaped subresource CSS requests instead of serving PierWard SPA
	rEsc, bEsc := doReq(http.MethodGet, "/_next/static/css/escaped.css", "", map[string]string{
		"Referer": ts.URL + proxyPrefix + "/",
	})
	if rEsc.StatusCode != http.StatusOK || !strings.Contains(string(bEsc), `url(`+proxyPrefix+`/img/bg.png)`) {
		t.Fatalf("Referer fallback for escaped CSS failed (%d): %s", rEsc.StatusCode, string(bEsc))
	}

	// 7. Top-level navigate with proxy Referer redirects back under proxyPrefix
	rNav, _ := doReq(http.MethodGet, "/strategien?tab=1", "", map[string]string{
		"Referer":        ts.URL + proxyPrefix + "/",
		"Sec-Fetch-Mode": "navigate",
	})
	if rNav.StatusCode != http.StatusTemporaryRedirect || rNav.Header.Get("Location") != proxyPrefix+"/strategien?tab=1" {
		t.Fatalf("expected navigate Referer redirect to %q, got %d %q", proxyPrefix+"/strategien?tab=1", rNav.StatusCode, rNav.Header.Get("Location"))
	}

	// 8. Without proxy Referer, normal PierWard SPA is served as usual
	rSPA, bSPA := doReq(http.MethodGet, "/stacks", "", nil)
	if rSPA.StatusCode != http.StatusOK || !strings.Contains(string(bSPA), "PIERWARD-SPA") {
		t.Fatalf("expected normal PierWard SPA without proxy Referer, got %d %q", rSPA.StatusCode, string(bSPA))
	}

	// 9. Unauthenticated request with proxy Referer must NOT bypass auth
	unauthReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/_next/static/css/escaped.css", nil)
	unauthReq.Header.Set("Referer", ts.URL+proxyPrefix+"/")
	unauthResp, err := cl.Do(unauthReq)
	if err != nil {
		t.Fatalf("unauth req: %v", err)
	}
	unauthBody, _ := io.ReadAll(unauthResp.Body)
	unauthResp.Body.Close()
	if strings.Contains(string(unauthBody), ".escaped") {
		t.Fatalf("unauthenticated Referer fallback leaked proxied CSS: %s", string(unauthBody))
	}
}

func TestStackWeblinkProxyHTTPSFallbackToHTTPAndCache(t *testing.T) {
	// Plain HTTP backend simulating e.g. Zuber listening on port 3443 without TLS.
	var requestCount int
	targetApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><link rel="stylesheet" href="/app.css"></head><body><h1>Zuber</h1></body></html>`))
		case "/app.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = w.Write([]byte(`body{background:url(/bg.png)}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer targetApp.Close()

	targetParsed, err := url.Parse(targetApp.URL)
	if err != nil {
		t.Fatal(err)
	}
	wrongHTTPSURL := "https://" + targetParsed.Host

	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")
	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	srv, handler := NewServerComponents(ServerConfig{DataDir: dataDir}, store, mgr, nil)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	cl := &http.Client{Timeout: 5 * time.Second}
	setupResp, err := cl.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	cookies := setupResp.Cookies()
	setupResp.Body.Close()

	doReq := func(method, reqPath, body string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+reqPath, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, reqPath, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, raw
	}

	_, enRaw := doReq(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"zuber-node"}`)
	var enOut map[string]any
	_ = json.Unmarshal(enRaw, &enOut)
	agentID := enOut["agent_id"].(string)
	token := enOut["token"].(string)

	ag := agent.New(agent.Config{
		AgentID:   agentID,
		AgentName: "zuber-node",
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

	_, stRaw := doReq(http.MethodPost, "/api/v1/stacks", `{"name":"zuber","agent_id":"`+agentID+`","compose_yaml":"services:\n  web:\n    image: nginx:alpine\n"}`)
	var stOut map[string]any
	_ = json.Unmarshal(stRaw, &stOut)
	stackID := stOut["stack"].(map[string]any)["id"].(string)

	putBody := `{"weblinks":[{"id":"lnk-zuber","label":"Zuber","url":"` + wrongHTTPSURL + `","via_proxy":true}]}`
	putResp, putRaw := doReq(http.MethodPut, "/api/v1/stacks/"+stackID+"/weblinks", putBody)
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT weblinks failed (%d): %s", putResp.StatusCode, string(putRaw))
	}

	proxyPrefix := "/api/v1/stacks/" + stackID + "/links/lnk-zuber/proxy"
	cacheKey := weblinkSchemeCacheKey(stackID, "lnk-zuber", wrongHTTPSURL)

	// Request 1: configured as https:// against plain HTTP server -> falls back to http:// and caches override.
	r1, b1 := doReq(http.MethodGet, proxyPrefix+"/", "")
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after HTTPS->HTTP fallback, got %d: %s", r1.StatusCode, string(b1))
	}
	if !strings.Contains(string(b1), `href="`+proxyPrefix+`/app.css"`) {
		t.Fatalf("expected rewritten CSS link in fallback HTML, got: %s", string(b1))
	}
	if ov, ok := srv.getWeblinkSchemeOverride(cacheKey); !ok || ov != "http" {
		t.Fatalf("expected cached scheme override \"http\", got (%q, %v)", ov, ok)
	}

	// Request 2: uses cached "http" override directly.
	r2, b2 := doReq(http.MethodGet, proxyPrefix+"/app.css", "")
	if r2.StatusCode != http.StatusOK || !strings.Contains(string(b2), `url(`+proxyPrefix+`/bg.png)`) {
		t.Fatalf("expected 200 rewritten CSS on cached request, got %d: %s", r2.StatusCode, string(b2))
	}
	if requestCount != 2 {
		t.Fatalf("expected exactly 2 upstream HTTP requests, got %d", requestCount)
	}

	// Updating stack weblinks clears cached scheme overrides for that stack.
	putResp2, putRaw2 := doReq(http.MethodPut, "/api/v1/stacks/"+stackID+"/weblinks", putBody)
	if putResp2.StatusCode != http.StatusOK {
		t.Fatalf("second PUT weblinks failed (%d): %s", putResp2.StatusCode, string(putRaw2))
	}
	if ov, ok := srv.getWeblinkSchemeOverride(cacheKey); ok {
		t.Fatalf("expected scheme override cache to be cleared after PUT weblinks, still got %q", ov)
	}
}

func TestStackWeblinkProxyHTTPFallbackToHTTPS(t *testing.T) {
	// TLS backend configured with plain http:// in the weblink.
	targetApp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><link rel="stylesheet" href="/secure.css"></head><body><h1>SecureApp</h1></body></html>`))
		case "/secure.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = w.Write([]byte(`body{color:#0f0}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer targetApp.Close()

	targetParsed, err := url.Parse(targetApp.URL)
	if err != nil {
		t.Fatal(err)
	}
	wrongHTTPURL := "http://" + targetParsed.Host

	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hub-data")
	store, err := OpenStore(filepath.Join(dataDir, "pierward.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewAgentManager(store)
	srv, handler := NewServerComponents(ServerConfig{DataDir: dataDir}, store, mgr, nil)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	cl := &http.Client{Timeout: 5 * time.Second}
	setupResp, err := cl.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"username":"admin","password":"supersecretpassword"}`))
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	cookies := setupResp.Cookies()
	setupResp.Body.Close()

	doReq := func(method, reqPath, body string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+reqPath, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, reqPath, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, raw
	}

	_, enRaw := doReq(http.MethodPost, "/api/v1/agents/enroll-token", `{"agent_name":"tls-node"}`)
	var enOut map[string]any
	_ = json.Unmarshal(enRaw, &enOut)
	agentID := enOut["agent_id"].(string)
	token := enOut["token"].(string)

	ag := agent.New(agent.Config{
		AgentID:   agentID,
		AgentName: "tls-node",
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

	_, stRaw := doReq(http.MethodPost, "/api/v1/stacks", `{"name":"secureapp","agent_id":"`+agentID+`","compose_yaml":"services:\n  web:\n    image: nginx:alpine\n"}`)
	var stOut map[string]any
	_ = json.Unmarshal(stRaw, &stOut)
	stackID := stOut["stack"].(map[string]any)["id"].(string)

	putBody := `{"weblinks":[{"id":"lnk-sec","label":"SecureApp","url":"` + wrongHTTPURL + `","via_proxy":true}]}`
	putResp, putRaw := doReq(http.MethodPut, "/api/v1/stacks/"+stackID+"/weblinks", putBody)
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT weblinks failed (%d): %s", putResp.StatusCode, string(putRaw))
	}

	proxyPrefix := "/api/v1/stacks/" + stackID + "/links/lnk-sec/proxy"
	cacheKey := weblinkSchemeCacheKey(stackID, "lnk-sec", wrongHTTPURL)

	// Request: configured as http:// against TLS server -> falls back to https:// and caches override.
	r1, b1 := doReq(http.MethodGet, proxyPrefix+"/", "")
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after HTTP->HTTPS fallback, got %d: %s", r1.StatusCode, string(b1))
	}
	if !strings.Contains(string(b1), `href="`+proxyPrefix+`/secure.css"`) {
		t.Fatalf("expected rewritten CSS link in fallback HTML, got: %s", string(b1))
	}
	if ov, ok := srv.getWeblinkSchemeOverride(cacheKey); !ok || ov != "https" {
		t.Fatalf("expected cached scheme override \"https\", got (%q, %v)", ov, ok)
	}
}
