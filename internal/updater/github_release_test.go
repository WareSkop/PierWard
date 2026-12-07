package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestParseGitHubRepo(t *testing.T) {
	cases := []struct {
		in      string
		owner   string
		repo    string
		canon   string
		wantErr bool
	}{
		{"https://github.com/WareSkop/PierWard", "WareSkop", "PierWard", "https://github.com/WareSkop/PierWard", false},
		{"https://github.com/WareSkop/PierWard.git/", "WareSkop", "PierWard", "https://github.com/WareSkop/PierWard", false},
		{"github.com/WareSkop/PierWard", "WareSkop", "PierWard", "https://github.com/WareSkop/PierWard", false},
		{"git@github.com:WareSkop/PierWard.git", "WareSkop", "PierWard", "https://github.com/WareSkop/PierWard", false},
		{"WareSkop/PierWard", "WareSkop", "PierWard", "https://github.com/WareSkop/PierWard", false},
		{"https://gitlab.com/WareSkop/PierWard", "", "", "", true},
		{"invalid", "", "", "", true},
		{"", "", "", "", true},
	}
	for _, tc := range cases {
		owner, repo, canon, err := ParseGitHubRepo(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("ParseGitHubRepo(%q) expected error, got %s/%s", tc.in, owner, repo)
			}
			continue
		}
		if err != nil {
			t.Fatalf("ParseGitHubRepo(%q): %v", tc.in, err)
		}
		if owner != tc.owner || repo != tc.repo || canon != tc.canon {
			t.Fatalf("ParseGitHubRepo(%q) = (%q,%q,%q), want (%q,%q,%q)", tc.in, owner, repo, canon, tc.owner, tc.repo, tc.canon)
		}
	}
}

func TestExpectedBinaryAssetNameAndIsNewerVersion(t *testing.T) {
	if got := ExpectedBinaryAssetName("hub", "linux", "amd64"); got != "pierward-hub-linux-amd64" {
		t.Fatalf("unexpected linux hub asset: %s", got)
	}
	if got := ExpectedBinaryAssetName("proxy", "windows", "amd64"); got != "pierward-proxy-windows-amd64.exe" {
		t.Fatalf("unexpected windows proxy asset: %s", got)
	}
	if !IsNewerVersion("0.2.3", "0.2.4") {
		t.Fatal("expected 0.2.4 > 0.2.3")
	}
	if !IsNewerVersion("v0.2.3", "v0.3.0") {
		t.Fatal("expected v0.3.0 > v0.2.3")
	}
	if IsNewerVersion("0.2.3", "0.2.3") {
		t.Fatal("expected 0.2.3 == 0.2.3")
	}
	if IsNewerVersion("0.3.0", "0.2.9") {
		t.Fatal("expected 0.2.9 not newer than 0.3.0")
	}
}

func TestFetchLatestReleaseAndChecksums(t *testing.T) {
	binData := []byte("fake-hub-binary-payload")
	sum := sha256.Sum256(binData)
	sumHex := hex.EncodeToString(sum[:])

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/WareSkop/PierWard/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{
				"tag_name": "v0.2.4",
				"name": "PierWard v0.2.4",
				"body": "Release notes here",
				"html_url": "https://github.com/WareSkop/PierWard/releases/tag/v0.2.4",
				"published_at": "2026-12-07T15:00:00Z",
				"assets": [
					{"name": "pierward-hub-linux-amd64", "browser_download_url": "%s/dl/pierward-hub-linux-amd64", "size": %d},
					{"name": "checksums.txt", "browser_download_url": "%s/dl/checksums.txt", "size": 128}
				]
			}`, srvURL, len(binData), srvURL)
		case "/dl/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  pierward-hub-linux-amd64\n", sumHex)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	client := &GitHubReleaseClient{
		HTTPClient: srv.Client(),
		APIBaseURL: srv.URL,
	}
	rel, err := client.FetchLatestRelease(context.Background(), "https://github.com/WareSkop/PierWard")
	if err != nil {
		t.Fatalf("FetchLatestRelease: %v", err)
	}
	if rel.Version != "0.2.4" || rel.TagName != "v0.2.4" {
		t.Fatalf("unexpected release version: %+v", rel)
	}
	if rel.HubImage != "ghcr.io/wareskop/pierward-hub:0.2.4" || rel.AgentImage != "ghcr.io/wareskop/pierward-agent:0.2.4" {
		t.Fatalf("unexpected derived images: hub=%s agent=%s", rel.HubImage, rel.AgentImage)
	}
	asset, ok := rel.Assets["pierward-hub-linux-amd64"]
	if !ok || asset.SHA256 != sumHex {
		t.Fatalf("expected asset with sha256 %s, got %+v ok=%v", sumHex, asset, ok)
	}
}

func TestResolveUpdateURL(t *testing.T) {
	if got := ResolveUpdateURL("wss://hub.example.org/api/v1/agent/ws", "/api/v1/system/release-assets/a"); got != "https://hub.example.org/api/v1/system/release-assets/a" {
		t.Fatalf("unexpected resolved wss URL: %s", got)
	}
	if got := ResolveUpdateURL("ws://127.0.0.1:8090/api/v1/proxy/ws", "/api/v1/system/release-assets/b"); got != "http://127.0.0.1:8090/api/v1/system/release-assets/b" {
		t.Fatalf("unexpected resolved ws URL: %s", got)
	}
	if got := ResolveUpdateURL("wss://hub.example.org/ws", "https://cdn.example.org/bin"); got != "https://cdn.example.org/bin" {
		t.Fatalf("expected absolute URL preserved, got %s", got)
	}
}

func TestApplyBinarySelfUpdateFromFileAndHeaders(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "pierward-hub")
	_ = os.WriteFile(exe, []byte("v1"), 0o755)

	cached := filepath.Join(dir, "cached-bin")
	v2 := []byte("v2-binary-data")
	_ = os.WriteFile(cached, v2, 0o644)
	sum := sha256.Sum256(v2)
	sumHex := hex.EncodeToString(sum[:])

	if err := ApplyBinarySelfUpdateFromFile(exe, cached, "0000"); err == nil {
		t.Fatal("expected sha256 mismatch error")
	}
	if err := ApplyBinarySelfUpdateFromFile(exe, cached, sumHex); err != nil {
		t.Fatalf("ApplyBinarySelfUpdateFromFile: %v", err)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != string(v2) {
		t.Fatalf("unexpected binary content: %q", string(got))
	}
	CleanupOldBinary(exe)
	if _, err := os.Stat(exe + ".prev"); !os.IsNotExist(err) {
		t.Fatalf("expected .prev cleaned up, stat err=%v", err)
	}

	var seenAuth, seenAgent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenAgent = r.Header.Get("X-PierWard-Agent-ID")
		_, _ = w.Write([]byte("v3-binary-data"))
	}))
	defer srv.Close()

	v3Sum := sha256.Sum256([]byte("v3-binary-data"))
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer tok-123")
	hdr.Set("X-PierWard-Agent-ID", "agent-1")
	if err := ApplyBinarySelfUpdateWithHeaders(context.Background(), exe, srv.URL, hex.EncodeToString(v3Sum[:]), hdr); err != nil {
		t.Fatalf("ApplyBinarySelfUpdateWithHeaders: %v", err)
	}
	if seenAuth != "Bearer tok-123" || seenAgent != "agent-1" {
		t.Fatalf("expected headers forwarded, got auth=%q agent=%q", seenAuth, seenAgent)
	}
}
