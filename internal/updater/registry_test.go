package updater

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"pierward/internal/protocol"
)

func TestParseImageRefAndBearerChallenge(t *testing.T) {
	cases := []struct {
		in      string
		reg     string
		repo    string
		tag     string
		digest  string
		wantErr bool
	}{
		{in: "nginx", reg: "registry-1.docker.io", repo: "library/nginx", tag: "latest"},
		{in: "nginx:1.27", reg: "registry-1.docker.io", repo: "library/nginx", tag: "1.27"},
		{in: "user/app:v2", reg: "registry-1.docker.io", repo: "user/app", tag: "v2"},
		{in: "ghcr.io/immich-app/immich-server:v1.118.0", reg: "ghcr.io", repo: "immich-app/immich-server", tag: "v1.118.0"},
		{in: "localhost:5000/myimg@sha256:abc123", reg: "localhost:5000", repo: "myimg", digest: "sha256:abc123"},
		{in: "", wantErr: true},
		{in: "bad image", wantErr: true},
	}
	for _, tc := range cases {
		ref, err := ParseImageRef(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ParseImageRef(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
		}
		if tc.wantErr {
			continue
		}
		if ref.Registry != tc.reg || ref.Repository != tc.repo || ref.Tag != tc.tag || ref.Digest != tc.digest {
			t.Fatalf("ParseImageRef(%q) got %+v", tc.in, ref)
		}
	}

	realm, svc, scope, ok := ParseBearerChallenge(`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/nginx:pull"`)
	if !ok || realm != "https://auth.docker.io/token" || svc != "registry.docker.io" || scope != "repository:library/nginx:pull" {
		t.Fatalf("ParseBearerChallenge unexpected: %q %q %q %v", realm, svc, scope, ok)
	}
	if _, _, _, ok := ParseBearerChallenge("Basic realm=x"); ok {
		t.Fatal("expected Basic challenge to return ok=false")
	}
}

func TestRegistryClientBearerMultiArchAndCache(t *testing.T) {
	var headCalls atomic.Int32
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if r.Header.Get("Authorization") != "Basic dXNlcjpwYXNz" { // user:pass
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "valid-jwt"})
		case "/v2/org/multi/manifests/1.0":
			if r.Header.Get("Authorization") != "Bearer valid-jwt" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+srvURL+`/token",service="mockreg",scope="repository:org/multi:pull"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Method == http.MethodHead {
				headCalls.Add(1)
				if r.Header.Get("If-None-Match") == `"etag-multi"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
				w.Header().Set("Docker-Content-Digest", "sha256:indexdigest")
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
			w.Header().Set("ETag", `"etag-multi"`)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"manifests": []map[string]any{
					{"digest": "sha256:amd64digest", "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
					{"digest": "sha256:arm64digest", "platform": map[string]string{"os": "linux", "architecture": "arm64"}},
				},
			})
		case "/v2/org/multi/tags/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"tags": []string{"1.0", "1.1", "1.2"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	regHost := strings.TrimPrefix(srv.URL, "http://")
	client := NewRegistryClient()
	client.SchemeOverride = "http"

	ref, _ := ParseImageRef(regHost + "/org/multi:1.0")
	creds := &protocol.RegistryCredentials{Registry: regHost, Username: "user", Password: "pass"}

	// Multi-arch arm64 lookup with Bearer auth
	digArm, err := client.ResolveDigest(context.Background(), ref, "linux", "aarch64", creds)
	if err != nil || digArm != "sha256:arm64digest" {
		t.Fatalf("ResolveDigest arm64 got (%q, %v)", digArm, err)
	}
	// Second lookup hits ETag 304 cache
	digArmCached, err := client.ResolveDigest(context.Background(), ref, "linux", "arm64", creds)
	if err != nil || digArmCached != "sha256:arm64digest" {
		t.Fatalf("ResolveDigest cached got (%q, %v)", digArmCached, err)
	}
	if headCalls.Load() < 2 {
		t.Fatalf("expected HEAD ETag check, got %d HEAD calls", headCalls.Load())
	}

	// ListTags
	tags, err := client.ListTags(context.Background(), ref, creds)
	if err != nil || len(tags) != 3 {
		t.Fatalf("ListTags got (%v, %v)", tags, err)
	}
}

func TestRegistryPingAndPullImageTar(t *testing.T) {
	cfgBytes := []byte(`{"architecture":"amd64","os":"linux"}`)
	cfgSum := sha256.Sum256(cfgBytes)
	cfgDigest := "sha256:" + hex.EncodeToString(cfgSum[:])

	layerBytes := []byte("fake-layer-tar-stream-payload")
	layerSum := sha256.Sum256(layerBytes)
	layerDigest := "sha256:" + hex.EncodeToString(layerSum[:])

	manifestBody, _ := json.Marshal(map[string]any{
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
	mSum := sha256.Sum256(manifestBody)
	platManifestDigest := "sha256:" + hex.EncodeToString(mSum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/org/app/manifests/1.0":
			w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"manifests": []map[string]any{
					{"digest": platManifestDigest, "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
				},
			})
		case "/v2/org/app/manifests/" + platManifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", platManifestDigest)
			_, _ = w.Write(manifestBody)
		case "/v2/org/app/blobs/" + cfgDigest:
			_, _ = w.Write(cfgBytes)
		case "/v2/org/app/blobs/" + layerDigest:
			_, _ = w.Write(layerBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	regHost := strings.TrimPrefix(srv.URL, "http://")
	client := NewRegistryClient()
	creds := &protocol.RegistryCredentials{Registry: regHost, PlainHTTP: true}

	if err := client.Ping(context.Background(), regHost, creds); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	ref, err := ParseImageRef(regHost + "/org/app:1.0")
	if err != nil {
		t.Fatal(err)
	}

	var tarBuf bytes.Buffer
	info, err := client.PullImageTar(context.Background(), ref, "linux", "amd64", creds, &tarBuf)
	if err != nil {
		t.Fatalf("PullImageTar failed: %v", err)
	}
	if info.ManifestDigest != platManifestDigest || info.ConfigDigest != cfgDigest {
		t.Fatalf("unexpected ManifestInfo: %+v", info)
	}

	// Verify tar contains config JSON, layer tar, and manifest.json
	entries := map[string][]byte{}
	tr := tar.NewReader(&tarBuf)
	for {
		hdr, tErr := tr.Next()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			t.Fatalf("read pulled tar: %v", tErr)
		}
		b, _ := io.ReadAll(tr)
		entries[hdr.Name] = b
	}
	if _, ok := entries["manifest.json"]; !ok {
		t.Fatalf("pulled tar missing manifest.json: %v", entries)
	}
	if !bytes.Equal(entries[strings.TrimPrefix(cfgDigest, "sha256:")+".json"], cfgBytes) {
		t.Fatalf("config blob mismatch in tar")
	}
	if !bytes.Equal(entries[strings.TrimPrefix(layerDigest, "sha256:")+".tar"], layerBytes) {
		t.Fatalf("layer blob mismatch in tar")
	}
}
