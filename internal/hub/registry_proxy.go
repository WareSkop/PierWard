package hub

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"pierward/internal/updater"
)

const (
	registryProxyModeAgentOnly = "agent-only"
	registryProxyModeAuth      = "auth"
	registryProxyModeOpen      = "open"
	registryProxyModeOff       = "off"
)

func (s *Server) registryProxyMode() string {
	switch strings.ToLower(strings.TrimSpace(s.cfg.RegistryProxyMode)) {
	case "", registryProxyModeAgentOnly:
		return registryProxyModeAgentOnly
	case registryProxyModeAuth:
		return registryProxyModeAuth
	case registryProxyModeOpen:
		return registryProxyModeOpen
	case registryProxyModeOff:
		return registryProxyModeOff
	default:
		return registryProxyModeAgentOnly
	}
}

func (s *Server) agentImageRef() string {
	if ref := strings.TrimSpace(s.cfg.AgentImage); ref != "" {
		return ref
	}
	return defaultAgentImage
}

func parseV2Path(urlPath string) (kind, repo, ref string, ok bool) {
	if urlPath == "/v2" || urlPath == "/v2/" {
		return "ping", "", "", true
	}
	if !strings.HasPrefix(urlPath, "/v2/") {
		return "", "", "", false
	}
	rest := strings.TrimPrefix(urlPath, "/v2/")
	if idx := strings.LastIndex(rest, "/manifests/"); idx > 0 {
		repo = strings.Trim(rest[:idx], "/")
		ref = strings.TrimSpace(rest[idx+len("/manifests/"):])
		if repo != "" && ref != "" && !strings.Contains(ref, "/") {
			return "manifests", repo, ref, true
		}
		return "", "", "", false
	}
	if idx := strings.LastIndex(rest, "/blobs/"); idx > 0 {
		repo = strings.Trim(rest[:idx], "/")
		ref = strings.TrimSpace(rest[idx+len("/blobs/"):])
		if repo != "" && ref != "" && !strings.Contains(ref, "/") {
			return "blobs", repo, ref, true
		}
		return "", "", "", false
	}
	return "", "", "", false
}

func (s *Server) resolveUpstreamRepo(repo string) (upstreamHost, upstreamRepo string, isAgentImage bool, err error) {
	agentRef, aErr := updater.ParseImageRef(s.agentImageRef())
	if aErr != nil {
		return "", "", false, fmt.Errorf("invalid configured agent_image: %w", aErr)
	}
	if repo == "pierward-agent" {
		return agentRef.Registry, agentRef.Repository, true, nil
	}
	parsed, pErr := updater.ParseImageRef(repo + ":latest")
	if pErr != nil {
		return "", "", false, pErr
	}
	isAgent := strings.EqualFold(parsed.Registry, agentRef.Registry) && parsed.Repository == agentRef.Repository
	return parsed.Registry, parsed.Repository, isAgent, nil
}

func extractRegistryAuthToken(r *http.Request) string {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if hdr == "" {
		return ""
	}
	if strings.HasPrefix(hdr, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer "))
	}
	if strings.HasPrefix(hdr, "Basic ") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(hdr, "Basic ")))
		if err != nil {
			return ""
		}
		parts := strings.SplitN(string(raw), ":", 2)
		if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
			return strings.TrimSpace(parts[1])
		}
		return strings.TrimSpace(parts[0])
	}
	return ""
}

func writeRegistryUnauthorized(w http.ResponseWriter, code, message string) {
	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	w.Header().Set("WWW-Authenticate", `Basic realm="PierWard Registry"`)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = fmt.Fprintf(w, `{"errors":[{"code":%q,"message":%q}]}`, code, message)
}

func writeRegistryError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"errors":[{"code":%q,"message":%q}]}`, code, message)
}

// handleRegistryV2 implements a read-only OCI Distribution v2 pull-through registry proxy.
func (s *Server) handleRegistryV2(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeRegistryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "registry proxy is read-only (GET/HEAD only)")
		return
	}

	mode := s.registryProxyMode()
	if mode == registryProxyModeOff {
		writeRegistryError(w, http.StatusNotFound, "DISABLED", "registry proxy is disabled")
		return
	}

	kind, repo, ref, ok := parseV2Path(r.URL.Path)
	if !ok {
		writeRegistryError(w, http.StatusNotFound, "NAME_UNKNOWN", "unsupported /v2/ path")
		return
	}

	checkAuth := func() bool {
		tok := extractRegistryAuthToken(r)
		if tok == "" {
			return false
		}
		valid, err := s.store.ValidateRegistryToken(r.Context(), HashToken(tok))
		return err == nil && valid
	}

	if kind == "ping" {
		if mode == registryProxyModeAuth && !checkAuth() {
			writeRegistryUnauthorized(w, "UNAUTHORIZED", "authentication required")
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{}`))
		}
		return
	}

	upstreamHost, upstreamRepo, isAgentImg, err := s.resolveUpstreamRepo(repo)
	if err != nil {
		writeRegistryError(w, http.StatusBadRequest, "NAME_INVALID", err.Error())
		return
	}

	switch mode {
	case registryProxyModeOpen:
		// Open pull-through allowed
	case registryProxyModeAgentOnly:
		if !isAgentImg && !checkAuth() {
			writeRegistryUnauthorized(w, "UNAUTHORIZED", "non-agent repositories require a valid PierWard enrollment or agent token")
			return
		}
	case registryProxyModeAuth:
		if !checkAuth() {
			writeRegistryUnauthorized(w, "UNAUTHORIZED", "authentication required")
			return
		}
	}

	creds := s.loadRegistryCredentials(r.Context())
	regCreds := findRegistryCreds(upstreamHost, creds)

	upstreamPath := fmt.Sprintf("/v2/%s/%s/%s", upstreamRepo, kind, url.PathEscape(ref))
	if r.URL.RawQuery != "" {
		upstreamPath += "?" + r.URL.RawQuery
	}

	resp, err := s.registryClient().DoUpstreamRequest(r.Context(), r.Method, upstreamHost, upstreamPath, r.Header.Get("Accept"), regCreds)
	if err != nil {
		writeRegistryError(w, http.StatusBadGateway, "UPSTREAM_UNREACHABLE", err.Error())
		return
	}
	defer resp.Body.Close()

	for _, hdr := range []string{"Content-Type", "Content-Length", "Docker-Content-Digest", "ETag"} {
		if v := resp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodGet {
		_, _ = io.Copy(w, resp.Body)
	}
}
