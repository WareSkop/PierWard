package updater

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"pierward/internal/protocol"
)

const acceptManifestHeaders = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

var bearerParamRe = regexp.MustCompile(`([a-zA-Z_]+)="([^"]*)"`)

// ImageReference represents a normalized OCI image reference.
type ImageReference struct {
	Registry   string
	Repository string
	Tag        string
	Digest     string
	Raw        string
}

// RepoPath returns "<registry>/<repository>" (omitting docker.io prefix only if originally omitted is not required).
func (r ImageReference) RepoPath() string {
	return r.Registry + "/" + r.Repository
}

// WithTag returns a formatted image reference string for targetTag.
func (r ImageReference) WithTag(targetTag string) string {
	if targetTag == "" {
		targetTag = r.Tag
	}
	if r.Registry == "registry-1.docker.io" {
		repo := strings.TrimPrefix(r.Repository, "library/")
		return repo + ":" + targetTag
	}
	return r.Registry + "/" + r.Repository + ":" + targetTag
}

// DisplayTag returns a normalized image:tag string suitable for docker load manifest RepoTags.
func (r ImageReference) DisplayTag() string {
	raw := strings.TrimSpace(r.Raw)
	if raw == "" {
		return r.WithTag(r.Tag)
	}
	if at := strings.IndexByte(raw, '@'); at >= 0 {
		raw = raw[:at]
	}
	lastSlash := strings.LastIndexByte(raw, '/')
	lastColon := strings.LastIndexByte(raw, ':')
	if lastColon <= lastSlash && r.Tag != "" {
		return raw + ":" + r.Tag
	}
	return raw
}

// ParseImageRef parses an image string into normalized Registry, Repository, Tag, and optional Digest.
func ParseImageRef(ref string) (ImageReference, error) {
	raw := strings.TrimSpace(ref)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n\x00") {
		return ImageReference{}, fmt.Errorf("invalid image reference %q", ref)
	}

	out := ImageReference{Raw: raw}
	work := raw

	if at := strings.IndexByte(work, '@'); at >= 0 {
		out.Digest = strings.TrimSpace(work[at+1:])
		work = work[:at]
	}

	// Split tag (: after last /)
	lastSlash := strings.LastIndexByte(work, '/')
	lastColon := strings.LastIndexByte(work, ':')
	if lastColon > lastSlash {
		out.Tag = work[lastColon+1:]
		work = work[:lastColon]
	}

	firstSlash := strings.IndexByte(work, '/')
	if firstSlash == -1 {
		out.Registry = "registry-1.docker.io"
		out.Repository = "library/" + work
	} else {
		firstPart := work[:firstSlash]
		if strings.ContainsAny(firstPart, ".:") || firstPart == "localhost" {
			if firstPart == "docker.io" || firstPart == "index.docker.io" {
				firstPart = "registry-1.docker.io"
			}
			out.Registry = firstPart
			out.Repository = work[firstSlash+1:]
			if out.Registry == "registry-1.docker.io" && !strings.Contains(out.Repository, "/") {
				out.Repository = "library/" + out.Repository
			}
		} else {
			out.Registry = "registry-1.docker.io"
			out.Repository = work
		}
	}

	if out.Repository == "" {
		return ImageReference{}, fmt.Errorf("empty repository in image reference %q", ref)
	}
	if out.Tag == "" && out.Digest == "" {
		out.Tag = "latest"
	}
	return out, nil
}

// ParseBearerChallenge parses a WWW-Authenticate Bearer header.
func ParseBearerChallenge(header string) (realm, service, scope string, ok bool) {
	h := strings.TrimSpace(header)
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return "", "", "", false
	}
	matches := bearerParamRe.FindAllStringSubmatch(h[7:], -1)
	for _, m := range matches {
		switch strings.ToLower(m[1]) {
		case "realm":
			realm = m[2]
		case "service":
			service = m[2]
		case "scope":
			scope = m[2]
		}
	}
	return realm, service, scope, realm != ""
}

type cachedManifest struct {
	etag   string
	digest string
}

// RegistryClient queries OCI Distribution v2 endpoints for manifest digests and tags without pulling layers.
type RegistryClient struct {
	HTTPClient     *http.Client
	SchemeOverride string

	mu    sync.RWMutex
	cache map[string]cachedManifest
}

// NewRegistryClient creates a RegistryClient with a 15-second HTTP timeout and ETag cache.
func NewRegistryClient() *RegistryClient {
	return &RegistryClient{
		HTTPClient: &http.Client{Timeout: 15 * time.Second},
		cache:      make(map[string]cachedManifest),
	}
}

func (c *RegistryClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

type ManifestLayer struct {
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	MediaType string `json:"mediaType,omitempty"`
}

type ManifestInfo struct {
	ManifestDigest string          `json:"manifest_digest"`
	ConfigDigest   string          `json:"config_digest,omitempty"`
	MediaType      string          `json:"media_type,omitempty"`
	Layers         []ManifestLayer `json:"layers,omitempty"`
}

func (c *RegistryClient) httpClientFor(creds *protocol.RegistryCredentials, stream bool) *http.Client {
	base := c.httpClient()
	var tr http.RoundTripper = http.DefaultTransport
	if base.Transport != nil {
		tr = base.Transport
	}
	if creds != nil && creds.InsecureSkipTLS {
		if ht, ok := tr.(*http.Transport); ok {
			cloned := ht.Clone()
			if cloned.TLSClientConfig == nil {
				cloned.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
			} else {
				tlsCfg := cloned.TLSClientConfig.Clone()
				tlsCfg.InsecureSkipVerify = true //nolint:gosec
				cloned.TLSClientConfig = tlsCfg
			}
			tr = cloned
		} else {
			tr = &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
			}
		}
	}
	timeout := base.Timeout
	if stream {
		timeout = 0 // streaming blob downloads rely on ctx cancellation
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
}

func (c *RegistryClient) baseURLFor(registry string, creds *protocol.RegistryCredentials) string {
	scheme := "https"
	if c.SchemeOverride != "" {
		scheme = c.SchemeOverride
	} else if creds != nil && creds.PlainHTTP {
		scheme = "http"
	} else if strings.HasPrefix(registry, "localhost") || strings.HasPrefix(registry, "127.0.0.1") || strings.HasPrefix(registry, "[::1]") {
		scheme = "http"
	}
	return scheme + "://" + registry
}

func (c *RegistryClient) baseURL(registry string) string {
	return c.baseURLFor(registry, nil)
}

// ResolveDigest fetches the manifest digest for ref (resolving multi-arch manifest lists for osName/arch) without pulling layers.
func (c *RegistryClient) ResolveDigest(ctx context.Context, ref ImageReference, osName, arch string, creds *protocol.RegistryCredentials) (string, error) {
	target := ref.Tag
	if target == "" {
		target = ref.Digest
	}
	if target == "" {
		return "", errors.New("image reference has neither tag nor digest")
	}

	osName = normalizeOS(osName)
	arch = normalizeArch(arch)
	cacheKey := fmt.Sprintf("%s/%s:%s|%s/%s", ref.Registry, ref.Repository, target, osName, arch)
	manifestURL := fmt.Sprintf("%s/v2/%s/manifests/%s", c.baseURLFor(ref.Registry, creds), ref.Repository, url.PathEscape(target))

	c.mu.RLock()
	cached, hasCache := c.cache[cacheKey]
	c.mu.RUnlock()

	headers := http.Header{}
	headers.Set("Accept", acceptManifestHeaders)
	if hasCache && cached.etag != "" {
		headers.Set("If-None-Match", cached.etag)
	}

	resp, body, err := c.doWithAuth(ctx, http.MethodHead, manifestURL, headers, creds)
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusNotModified && hasCache && cached.digest != "" {
		return cached.digest, nil
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isList := strings.Contains(ct, "manifest.list") || strings.Contains(ct, "image.index")

	// Fallback to GET if HEAD is unsupported (405) or if a multi-arch list needs platform resolution
	if resp.StatusCode == http.StatusMethodNotAllowed || isList || resp.Header.Get("Docker-Content-Digest") == "" {
		getHeaders := http.Header{}
		getHeaders.Set("Accept", acceptManifestHeaders)
		resp, body, err = c.doWithAuth(ctx, http.MethodGet, manifestURL, getHeaders, creds)
		if err != nil {
			return "", err
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("registry manifest request returned HTTP %d", resp.StatusCode)
	}

	digest := strings.TrimSpace(resp.Header.Get("Docker-Content-Digest"))
	ct = strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "manifest.list") || strings.Contains(ct, "image.index") || looksLikeManifestList(body) {
		if platDigest := resolvePlatformDigest(body, osName, arch); platDigest != "" {
			digest = platDigest
		}
	}
	if digest == "" && len(body) > 0 {
		sum := sha256.Sum256(body)
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	if digest == "" {
		return "", errors.New("registry response did not include a manifest digest")
	}

	etag := strings.TrimSpace(resp.Header.Get("ETag"))
	if etag == "" {
		etag = digest
	}
	c.mu.Lock()
	if c.cache == nil {
		c.cache = make(map[string]cachedManifest)
	}
	c.cache[cacheKey] = cachedManifest{etag: etag, digest: digest}
	c.mu.Unlock()

	return digest, nil
}

// ResolveManifestInfo resolves the platform-specific manifest digest, config digest, and layer descriptors.
func (c *RegistryClient) ResolveManifestInfo(ctx context.Context, ref ImageReference, osName, arch string, creds *protocol.RegistryCredentials) (ManifestInfo, error) {
	target := ref.Tag
	if target == "" {
		target = ref.Digest
	}
	if target == "" {
		return ManifestInfo{}, errors.New("image reference has neither tag nor digest")
	}

	osName = normalizeOS(osName)
	arch = normalizeArch(arch)
	base := c.baseURLFor(ref.Registry, creds)
	manifestURL := fmt.Sprintf("%s/v2/%s/manifests/%s", base, ref.Repository, url.PathEscape(target))

	headers := http.Header{}
	headers.Set("Accept", acceptManifestHeaders)
	resp, body, err := c.doWithAuth(ctx, http.MethodGet, manifestURL, headers, creds)
	if err != nil {
		return ManifestInfo{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ManifestInfo{}, fmt.Errorf("registry manifest request returned HTTP %d", resp.StatusCode)
	}

	digest := strings.TrimSpace(resp.Header.Get("Docker-Content-Digest"))
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "manifest.list") || strings.Contains(ct, "image.index") || looksLikeManifestList(body) {
		platDigest := resolvePlatformDigest(body, osName, arch)
		if platDigest == "" {
			return ManifestInfo{}, fmt.Errorf("no manifest found for platform %s/%s", osName, arch)
		}
		platURL := fmt.Sprintf("%s/v2/%s/manifests/%s", base, ref.Repository, url.PathEscape(platDigest))
		pResp, pBody, pErr := c.doWithAuth(ctx, http.MethodGet, platURL, headers, creds)
		if pErr != nil {
			return ManifestInfo{}, pErr
		}
		if pResp.StatusCode < 200 || pResp.StatusCode >= 300 {
			return ManifestInfo{}, fmt.Errorf("registry platform manifest request returned HTTP %d", pResp.StatusCode)
		}
		body = pBody
		if d := strings.TrimSpace(pResp.Header.Get("Docker-Content-Digest")); d != "" {
			digest = d
		} else {
			digest = platDigest
		}
		ct = strings.ToLower(pResp.Header.Get("Content-Type"))
	}

	if digest == "" && len(body) > 0 {
		sum := sha256.Sum256(body)
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}

	var parsedManifest struct {
		MediaType string `json:"mediaType"`
		Config    struct {
			Digest string `json:"digest"`
		} `json:"config"`
		Layers []ManifestLayer `json:"layers"`
	}
	if err := json.Unmarshal(body, &parsedManifest); err != nil {
		return ManifestInfo{}, fmt.Errorf("parse oci manifest: %w", err)
	}
	if parsedManifest.MediaType == "" {
		parsedManifest.MediaType = ct
	}
	if parsedManifest.Config.Digest == "" {
		return ManifestInfo{}, errors.New("oci manifest missing config digest")
	}

	return ManifestInfo{
		ManifestDigest: digest,
		ConfigDigest:   parsedManifest.Config.Digest,
		MediaType:      parsedManifest.MediaType,
		Layers:         parsedManifest.Layers,
	}, nil
}

// Ping checks connectivity and authentication against an OCI Distribution v2 registry endpoint.
func (c *RegistryClient) Ping(ctx context.Context, registryHost string, creds *protocol.RegistryCredentials) error {
	host := strings.TrimSpace(registryHost)
	if host == "" {
		return errors.New("registry host is required")
	}
	if strings.EqualFold(host, "docker.io") || strings.EqualFold(host, "index.docker.io") {
		host = "registry-1.docker.io"
	}
	pingURL := fmt.Sprintf("%s/v2/", c.baseURLFor(host, creds))
	resp, _, err := c.doWithAuth(ctx, http.MethodGet, pingURL, http.Header{}, creds)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("registry authentication failed (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("registry ping returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// PullImageTar streams an OCI image from the registry directly as a Docker/Podman `docker load` compatible tar archive.
func (c *RegistryClient) PullImageTar(ctx context.Context, ref ImageReference, osName, arch string, creds *protocol.RegistryCredentials, w io.Writer) (ManifestInfo, error) {
	if w == nil {
		return ManifestInfo{}, errors.New("tar output writer is nil")
	}
	info, err := c.ResolveManifestInfo(ctx, ref, osName, arch, creds)
	if err != nil {
		return ManifestInfo{}, err
	}
	base := c.baseURLFor(ref.Registry, creds)

	// 1. Fetch & verify image config JSON blob
	cfgURL := fmt.Sprintf("%s/v2/%s/blobs/%s", base, ref.Repository, url.PathEscape(info.ConfigDigest))
	cfgResp, cfgBody, err := c.doWithAuth(ctx, http.MethodGet, cfgURL, http.Header{}, creds)
	if err != nil {
		return ManifestInfo{}, fmt.Errorf("fetch config blob: %w", err)
	}
	if cfgResp.StatusCode < 200 || cfgResp.StatusCode >= 300 {
		return ManifestInfo{}, fmt.Errorf("fetch config blob returned HTTP %d", cfgResp.StatusCode)
	}
	if err := verifyDigestBytes(info.ConfigDigest, cfgBody); err != nil {
		return ManifestInfo{}, fmt.Errorf("config blob digest mismatch: %w", err)
	}

	tw := tar.NewWriter(w)
	now := time.Now().UTC()

	cfgHex := strings.TrimPrefix(info.ConfigDigest, "sha256:")
	cfgFileName := cfgHex + ".json"
	if err := tw.WriteHeader(&tar.Header{
		Name:    cfgFileName,
		Mode:    0o644,
		Size:    int64(len(cfgBody)),
		ModTime: now,
	}); err != nil {
		return ManifestInfo{}, fmt.Errorf("write config tar header: %w", err)
	}
	if _, err := tw.Write(cfgBody); err != nil {
		return ManifestInfo{}, fmt.Errorf("write config tar body: %w", err)
	}

	// 2. Stream & verify each layer blob directly into tar
	layerFiles := make([]string, 0, len(info.Layers))
	for _, layer := range info.Layers {
		layerHex := strings.TrimPrefix(layer.Digest, "sha256:")
		layerName := layerHex + ".tar"
		layerFiles = append(layerFiles, layerName)

		blobURL := fmt.Sprintf("%s/v2/%s/blobs/%s", base, ref.Repository, url.PathEscape(layer.Digest))
		resp, sErr := c.doStreamWithAuth(ctx, blobURL, creds)
		if sErr != nil {
			return ManifestInfo{}, fmt.Errorf("fetch layer %s: %w", layer.Digest, sErr)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			return ManifestInfo{}, fmt.Errorf("fetch layer %s returned HTTP %d", layer.Digest, resp.StatusCode)
		}

		layerSize := layer.Size
		if layerSize <= 0 && resp.ContentLength > 0 {
			layerSize = resp.ContentLength
		}

		if layerSize > 0 {
			err := func() error {
				defer resp.Body.Close()
				if err := tw.WriteHeader(&tar.Header{
					Name:    layerName,
					Mode:    0o644,
					Size:    layerSize,
					ModTime: now,
				}); err != nil {
					return err
				}
				h := sha256.New()
				n, err := io.Copy(tw, io.TeeReader(resp.Body, h))
				if err != nil {
					return err
				}
				if n != layerSize {
					return fmt.Errorf("layer %s size mismatch: got %d, expected %d", layer.Digest, n, layerSize)
				}
				gotDigest := "sha256:" + hex.EncodeToString(h.Sum(nil))
				if strings.HasPrefix(layer.Digest, "sha256:") && !strings.EqualFold(gotDigest, layer.Digest) {
					return fmt.Errorf("layer digest mismatch: got %s, want %s", gotDigest, layer.Digest)
				}
				return nil
			}()
			if err != nil {
				return ManifestInfo{}, fmt.Errorf("stream layer %s: %w", layer.Digest, err)
			}
		} else {
			// Fallback if neither manifest nor Content-Length provided size
			err := func() error {
				defer resp.Body.Close()
				tmp, tErr := os.CreateTemp("", "pierward-layer-*")
				if tErr != nil {
					return tErr
				}
				tmpPath := tmp.Name()
				defer os.Remove(tmpPath)
				defer tmp.Close()

				h := sha256.New()
				n, cErr := io.Copy(tmp, io.TeeReader(resp.Body, h))
				if cErr != nil {
					return cErr
				}
				gotDigest := "sha256:" + hex.EncodeToString(h.Sum(nil))
				if strings.HasPrefix(layer.Digest, "sha256:") && !strings.EqualFold(gotDigest, layer.Digest) {
					return fmt.Errorf("layer digest mismatch: got %s, want %s", gotDigest, layer.Digest)
				}
				if _, sErr := tmp.Seek(0, io.SeekStart); sErr != nil {
					return sErr
				}
				if err := tw.WriteHeader(&tar.Header{
					Name:    layerName,
					Mode:    0o644,
					Size:    n,
					ModTime: now,
				}); err != nil {
					return err
				}
				_, cErr = io.Copy(tw, tmp)
				return cErr
			}()
			if err != nil {
				return ManifestInfo{}, fmt.Errorf("buffer layer %s: %w", layer.Digest, err)
			}
		}
	}

	// 3. Write Docker-save manifest.json
	manifestPayload := []struct {
		Config   string   `json:"Config"`
		RepoTags []string `json:"RepoTags"`
		Layers   []string `json:"Layers"`
	}{
		{
			Config:   cfgFileName,
			RepoTags: []string{ref.DisplayTag()},
			Layers:   layerFiles,
		},
	}
	manifestBytes, err := json.Marshal(manifestPayload)
	if err != nil {
		return ManifestInfo{}, err
	}
	if err := tw.WriteHeader(&tar.Header{
		Name:    "manifest.json",
		Mode:    0o644,
		Size:    int64(len(manifestBytes)),
		ModTime: now,
	}); err != nil {
		return ManifestInfo{}, fmt.Errorf("write manifest.json header: %w", err)
	}
	if _, err := tw.Write(manifestBytes); err != nil {
		return ManifestInfo{}, fmt.Errorf("write manifest.json body: %w", err)
	}
	if err := tw.Close(); err != nil {
		return ManifestInfo{}, fmt.Errorf("finalize image tar: %w", err)
	}
	return info, nil
}

func verifyDigestBytes(expected string, data []byte) error {
	if !strings.HasPrefix(expected, "sha256:") {
		return nil
	}
	sum := sha256.Sum256(data)
	got := "sha256:" + hex.EncodeToString(sum[:])
	if !strings.EqualFold(got, expected) {
		return fmt.Errorf("got %s, want %s", got, expected)
	}
	return nil
}

// ListTags queries /v2/<repo>/tags/list on the OCI registry.
func (c *RegistryClient) ListTags(ctx context.Context, ref ImageReference, creds *protocol.RegistryCredentials) ([]string, error) {
	tagsURL := fmt.Sprintf("%s/v2/%s/tags/list", c.baseURLFor(ref.Registry, creds), ref.Repository)
	resp, body, err := c.doWithAuth(ctx, http.MethodGet, tagsURL, http.Header{}, creds)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("registry tags request returned HTTP %d", resp.StatusCode)
	}
	var out struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("parse tags list: %w", err)
	}
	return out.Tags, nil
}

func (c *RegistryClient) doWithAuth(ctx context.Context, method, targetURL string, headers http.Header, creds *protocol.RegistryCredentials) (*http.Response, []byte, error) {
	resp, body, err := c.doSingle(ctx, method, targetURL, headers, creds, "")
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, body, nil
	}

	chal := resp.Header.Get("WWW-Authenticate")
	realm, service, scope, ok := ParseBearerChallenge(chal)
	if !ok {
		return resp, body, nil
	}
	tok, tErr := c.fetchBearerToken(ctx, realm, service, scope, creds)
	if tErr != nil {
		return resp, body, fmt.Errorf("bearer auth failed: %w", tErr)
	}
	return c.doSingle(ctx, method, targetURL, headers, nil, tok)
}

// DoUpstreamRequest executes a streaming GET or HEAD request against an OCI Distribution v2 registry,
// transparently handling Basic and Bearer WWW-Authenticate challenges without capping the response body.
// The caller is responsible for closing resp.Body.
func (c *RegistryClient) DoUpstreamRequest(ctx context.Context, method, registryHost, pathAndQuery, acceptHeader string, creds *protocol.RegistryCredentials) (*http.Response, error) {
	if method != http.MethodGet && method != http.MethodHead {
		return nil, fmt.Errorf("unsupported registry proxy method %q", method)
	}
	targetURL := c.baseURLFor(registryHost, creds) + pathAndQuery
	client := c.httpClientFor(creds, true)

	req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
	if err != nil {
		return nil, err
	}
	if acceptHeader != "" {
		req.Header.Set("Accept", acceptHeader)
	}
	applyAuthHeaders(req, creds, "")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}

	chal := resp.Header.Get("WWW-Authenticate")
	realm, service, scope, ok := ParseBearerChallenge(chal)
	if !ok {
		return resp, nil
	}
	tok, tErr := c.fetchBearerToken(ctx, realm, service, scope, creds)
	if tErr != nil {
		return resp, nil
	}
	_ = resp.Body.Close()

	req2, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
	if err != nil {
		return nil, err
	}
	if acceptHeader != "" {
		req2.Header.Set("Accept", acceptHeader)
	}
	applyAuthHeaders(req2, nil, tok)
	return client.Do(req2)
}

func (c *RegistryClient) doStreamWithAuth(ctx context.Context, targetURL string, creds *protocol.RegistryCredentials) (*http.Response, error) {
	client := c.httpClientFor(creds, true)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	applyAuthHeaders(req, creds, "")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	chal := resp.Header.Get("WWW-Authenticate")
	resp.Body.Close()

	realm, service, scope, ok := ParseBearerChallenge(chal)
	if !ok {
		return nil, errors.New("registry returned 401 without supported Bearer challenge")
	}
	tok, tErr := c.fetchBearerToken(ctx, realm, service, scope, creds)
	if tErr != nil {
		return nil, fmt.Errorf("bearer auth failed: %w", tErr)
	}
	req2, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	applyAuthHeaders(req2, nil, tok)
	return client.Do(req2)
}

func applyAuthHeaders(req *http.Request, creds *protocol.RegistryCredentials, bearerToken string) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	} else if creds != nil {
		if creds.Token != "" {
			req.Header.Set("Authorization", "Bearer "+creds.Token)
		} else if creds.Username != "" || creds.Password != "" {
			basic := base64.StdEncoding.EncodeToString([]byte(creds.Username + ":" + creds.Password))
			req.Header.Set("Authorization", "Basic "+basic)
		}
	}
}

func (c *RegistryClient) doSingle(ctx context.Context, method, targetURL string, headers http.Header, creds *protocol.RegistryCredentials, bearerToken string) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
	if err != nil {
		return nil, nil, err
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	applyAuthHeaders(req, creds, bearerToken)

	resp, err := c.httpClientFor(creds, false).Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp, nil, err
	}
	return resp, body, nil
}

func (c *RegistryClient) fetchBearerToken(ctx context.Context, realm, service, scope string, creds *protocol.RegistryCredentials) (string, error) {
	u, err := url.Parse(realm)
	if err != nil {
		return "", fmt.Errorf("invalid bearer realm %q: %w", realm, err)
	}
	q := u.Query()
	if service != "" {
		q.Set("service", service)
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	u.RawQuery = q.Encode()

	_, body, err := c.doSingle(ctx, http.MethodGet, u.String(), http.Header{}, creds, "")
	if err != nil {
		return "", err
	}
	var tokResp struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil {
		return "", fmt.Errorf("parse bearer token response: %w", err)
	}
	tok := tokResp.Token
	if tok == "" {
		tok = tokResp.AccessToken
	}
	if tok == "" {
		return "", errors.New("registry auth endpoint returned empty token")
	}
	return tok, nil
}

func looksLikeManifestList(body []byte) bool {
	return len(body) > 0 && strings.Contains(string(body), `"manifests"`)
}

func resolvePlatformDigest(body []byte, osName, arch string) string {
	var idx struct {
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(body, &idx); err != nil {
		return ""
	}
	for _, m := range idx.Manifests {
		if strings.EqualFold(m.Platform.OS, osName) && strings.EqualFold(m.Platform.Architecture, arch) && m.Digest != "" {
			return m.Digest
		}
	}
	return ""
}

func normalizeOS(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "linux"
	}
	return s
}

func normalizeArch(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "", "x86_64":
		return "amd64"
	case "aarch64":
		return "arm64"
	default:
		return s
	}
}
