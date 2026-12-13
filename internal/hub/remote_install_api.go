package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/remoteinstall"
	"pierward/internal/updater"

	"github.com/google/uuid"
)

func (s *Server) resolvedAgentImageRef(ctx context.Context) string {
	ref := strings.TrimSpace(s.cfg.AgentImage)
	if ref == "" || ref == defaultAgentImage {
		if s.store != nil {
			if sysCfg, err := s.store.GetSystemUpdateConfig(ctx); err == nil && strings.TrimSpace(sysCfg.GitHubRepo) != "" {
				if owner, _, _, pErr := updater.ParseGitHubRepo(sysCfg.GitHubRepo); pErr == nil {
					ref = fmt.Sprintf("ghcr.io/%s/pierward-agent:latest", strings.ToLower(owner))
				}
			}
		}
	}
	if ref == "" {
		ref = defaultAgentImage
	}
	return ref
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	if h == "" || h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	return false
}

func isPlaceholderHubHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	return h == "hub.example.org" || h == "hub.example.com" || h == "example.org" || h == "example.com"
}

func isVirtualIfaceName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range []string{"lo", "docker", "br-", "veth", "cni", "podman", "flannel", "cali", "virbr", "lxcbr", "kube"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func detectOutboundIPForTarget(targetHost string) string {
	targetHost = strings.TrimSpace(strings.Trim(targetHost, "[]"))
	if targetHost != "" {
		if conn, err := net.DialTimeout("udp4", net.JoinHostPort(targetHost, "80"), 500*time.Millisecond); err == nil {
			defer func() { _ = conn.Close() }()
			if ta, ok := conn.LocalAddr().(*net.UDPAddr); ok && ta.IP != nil && !ta.IP.IsLoopback() && !ta.IP.IsUnspecified() {
				return ta.IP.String()
			}
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || isVirtualIfaceName(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || v4.IsUnspecified() {
				continue
			}
			return v4.String()
		}
	}
	return ""
}

func (s *Server) resolveRemoteHubWSURL(overrideURL, targetHost string, r *http.Request) (string, error) {
	defaultScheme := "ws"
	defaultPort := "8090"
	if r != nil {
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			defaultScheme = "wss"
			defaultPort = "443"
		}
		if _, p, err := net.SplitHostPort(strings.TrimSpace(r.Host)); err == nil && p != "" {
			defaultPort = p
		}
	}

	var rawURL string
	if ov := strings.TrimSpace(overrideURL); ov != "" {
		norm, err := protocol.NormalizeUpstreamWSURL(ov, "agent", defaultScheme, defaultPort)
		if err != nil {
			return "", fmt.Errorf("invalid hub_url: %w", err)
		}
		rawURL = norm
	} else {
		pub := strings.TrimSpace(s.cfg.PublicHubURL)
		if pub != "" {
			if norm, err := protocol.NormalizeUpstreamWSURL(pub, "agent", defaultScheme, defaultPort); err == nil {
				if u, pErr := url.Parse(norm); pErr == nil {
					// Ignore the compose.hub.yaml example placeholder when the real request Host is known.
					if !(isPlaceholderHubHost(u.Hostname()) && r != nil && strings.TrimSpace(r.Host) != "") {
						rawURL = norm
					}
				}
			}
		}
		if rawURL == "" {
			rawURL = buildAgentWSURL("", r)
		}
	}

	if u, err := url.Parse(rawURL); err == nil {
		if isLoopbackHost(u.Hostname()) && !isLoopbackHost(targetHost) {
			if lanIP := detectOutboundIPForTarget(targetHost); lanIP != "" {
				port := u.Port()
				if port == "" {
					port = defaultPort
				}
				u.Host = net.JoinHostPort(lanIP, port)
				rawURL = u.String()
			}
		}
	}
	return rawURL, nil
}

func (s *Server) isAgentRegisteredOnline(ctx context.Context, agentID string) bool {
	if s.agents == nil {
		return false
	}
	if _, online := s.agents.GetConnected(agentID); !online {
		return false
	}
	if s.store == nil {
		return true
	}
	ag, err := s.store.GetAgent(ctx, agentID)
	return err == nil && strings.TrimSpace(ag.RuntimeType) != ""
}

func (s *Server) waitForAgentOnline(ctx context.Context, agentID string, timeout time.Duration) bool {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		if s.isAgentRegisteredOnline(ctx, agentID) {
			return true
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (s *Server) getOrPullAgentImageTar(ctx context.Context, osName, arch string) (io.ReadCloser, string, error) {
	if strings.TrimSpace(osName) == "" {
		osName = "linux"
	}
	arch = strings.ToLower(strings.TrimSpace(arch))
	switch arch {
	case "amd64", "arm64", "arm":
	default:
		return nil, "", fmt.Errorf("unsupported agent image arch %q", arch)
	}

	imageRef := s.resolvedAgentImageRef(ctx)
	cacheDir := filepath.Join(s.cfg.DataDir, "cache")
	if strings.TrimSpace(s.cfg.DataDir) != "" {
		_ = os.MkdirAll(cacheDir, 0o750)
		cacheFile := filepath.Join(cacheDir, fmt.Sprintf("pierward-agent-%s-%s-%s.tar", HubVersion, osName, arch))
		if info, err := os.Stat(cacheFile); err == nil && info.Size() > 1024 {
			f, oErr := os.Open(cacheFile)
			if oErr == nil {
				return f, imageRef, nil
			}
		}

		// Pull into temp file and atomically cache for instant reuse (including air-gapped later installs).
		parsed, err := updater.ParseImageRef(imageRef)
		if err != nil {
			return nil, "", fmt.Errorf("parse agent image ref %q: %w", imageRef, err)
		}
		creds := s.loadRegistryCredentials(ctx)
		regCreds := findRegistryCreds(parsed.Registry, creds)
		client := s.registryClient()

		tmpFile, err := os.CreateTemp(cacheDir, "agent-img-*.tar.tmp")
		if err != nil {
			return nil, "", fmt.Errorf("create temp image tar: %w", err)
		}
		tmpPath := tmpFile.Name()
		cleanup := true
		defer func() {
			if cleanup {
				_ = tmpFile.Close()
				_ = os.Remove(tmpPath)
			}
		}()

		if _, pErr := client.PullImageTar(ctx, parsed, osName, arch, regCreds, tmpFile); pErr != nil {
			return nil, "", fmt.Errorf("pull agent image %s (%s/%s): %w", imageRef, osName, arch, pErr)
		}
		if err := tmpFile.Close(); err != nil {
			return nil, "", err
		}
		if err := os.Rename(tmpPath, cacheFile); err != nil {
			return nil, "", err
		}
		cleanup = false
		f, err := os.Open(cacheFile)
		if err != nil {
			return nil, "", err
		}
		return f, imageRef, nil
	}

	// Fallback streaming without disk cache (when DataDir is empty, e.g. in-memory tests).
	parsed, err := updater.ParseImageRef(imageRef)
	if err != nil {
		return nil, "", err
	}
	creds := s.loadRegistryCredentials(ctx)
	regCreds := findRegistryCreds(parsed.Registry, creds)
	client := s.registryClient()
	pr, pw := io.Pipe()
	go func() {
		_, pErr := client.PullImageTar(ctx, parsed, osName, arch, regCreds, pw)
		if pErr != nil {
			_ = pw.CloseWithError(pErr)
		} else {
			_ = pw.Close()
		}
	}()
	return pr, imageRef, nil
}

func (s *Server) handleDownloadAgentImageTar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET or HEAD required", nil)
		return
	}
	if !s.authenticateReleaseAssetRequest(r) {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Valid admin session or agent/proxy bearer token required", nil)
		return
	}
	osName := strings.TrimSpace(r.URL.Query().Get("os"))
	if osName == "" {
		osName = "linux"
	}
	arch := strings.TrimSpace(r.URL.Query().Get("arch"))
	if arch == "" {
		arch = "amd64"
	}

	stream, imageRef, err := s.getOrPullAgentImageTar(r.Context(), osName, arch)
	if err != nil {
		writeError(w, http.StatusBadGateway, "AGENT_IMAGE_UNAVAILABLE", err.Error(), nil)
		return
	}
	defer func() { _ = stream.Close() }()

	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("X-PierWard-Image-Ref", imageRef)
	if f, ok := stream.(*os.File); ok {
		if st, sErr := f.Stat(); sErr == nil && st.Size() > 0 {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", st.Size()))
		}
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, stream)
}

func deriveProxyAgentWSURL(proxy AgentRecord, overrideURL string) (string, error) {
	if strings.TrimSpace(overrideURL) != "" {
		return protocol.NormalizeUpstreamWSURL(overrideURL, "agent", "ws", "8443")
	}
	port := "8443"
	host := ""
	if la, ok := proxy.Capabilities["listen_addr"].(string); ok {
		la = strings.TrimSpace(la)
		if explicitIP := extractExplicitListenIP(la); explicitIP != "" {
			host = explicitIP
		}
		if _, p, err := net.SplitHostPort(la); err == nil && p != "" {
			port = p
		} else if strings.HasPrefix(la, ":") && len(la) > 1 {
			port = la[1:]
		}
	}
	if host == "" {
		host = strings.TrimSpace(proxy.IPAddress)
	}
	if host == "" {
		host = strings.TrimSpace(proxy.Hostname)
	}
	if host == "" {
		return "", errors.New("proxy has no known IP address or hostname; please enter the Proxy URL manually")
	}
	scheme := "ws"
	if tlsOn, ok := proxy.Capabilities["tls_enabled"].(bool); ok && tlsOn {
		scheme = "wss"
	}
	return protocol.NormalizeUpstreamWSURL(net.JoinHostPort(host, port), "agent", scheme, port)
}

func (s *Server) handleRemoteInstallAgent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Host                 string `json:"host"`
		Port                 int    `json:"port"`
		Username             string `json:"username"`
		AuthMethod           string `json:"auth_method"` // "password" | "key"
		Password             string `json:"password"`
		PrivateKey           string `json:"private_key"`
		PrivateKeyPassphrase string `json:"private_key_passphrase"`
		UseSudo              bool   `json:"use_sudo"`
		AgentName            string `json:"agent_name"`
		StacksDir            string `json:"stacks_dir"`
		ReplaceExisting      bool   `json:"replace_existing"`
		HubURL               string `json:"hub_url"`
		ProxyID              string `json:"proxy_id"`
		ProxyURL             string `json:"proxy_url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
		return
	}
	req.Host = strings.TrimSpace(req.Host)
	if req.Host == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "Target host or IP address is required", nil)
		return
	}

	agentName := strings.TrimSpace(req.AgentName)
	agentID := "agent-" + uuid.NewString()[:8]
	rawTok, err := GenerateRandomToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "TOKEN_ERROR", err.Error(), nil)
		return
	}
	expires := time.Now().UTC().Add(24 * time.Hour)
	if err := s.store.CreateEnrollmentToken(r.Context(), HashToken(rawTok), agentID, agentName, expires); err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	imageRef := s.resolvedAgentImageRef(r.Context())
	proxyID := strings.TrimSpace(req.ProxyID)

	// Install via Proxy-Agent in isolated network
	if proxyID != "" {
		px, gErr := s.store.GetAgent(r.Context(), proxyID)
		if errors.Is(gErr, ErrNotFound) || !strings.EqualFold(px.RuntimeType, "proxy") {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Selected proxy not found", nil)
			return
		}
		if gErr != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", gErr.Error(), nil)
			return
		}
		if _, online := s.agents.GetConnected(proxyID); !online {
			writeError(w, http.StatusConflict, "PROXY_OFFLINE", "Selected proxy must be online to perform a remote installation", nil)
			return
		}
		proxyAgentWS, uErr := deriveProxyAgentWSURL(px, req.ProxyURL)
		if uErr != nil {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", uErr.Error(), nil)
			return
		}

		callCtx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()

		var out protocol.ProxyRemoteInstallResult
		err = s.agents.CallAgent(callCtx, proxyID, protocol.TypeProxyRemoteInstallAgent, protocol.ProxyRemoteInstallPayload{
			Host:                 req.Host,
			Port:                 req.Port,
			Username:             req.Username,
			AuthMethod:           req.AuthMethod,
			Password:             req.Password,
			PrivateKey:           req.PrivateKey,
			PrivateKeyPassphrase: req.PrivateKeyPassphrase,
			UseSudo:              req.UseSudo,
			AgentID:              agentID,
			AgentName:            agentName,
			StacksDir:            req.StacksDir,
			ReplaceExisting:      req.ReplaceExisting,
			HubURL:               proxyAgentWS,
			EnrollToken:          rawTok,
			ImageRef:             imageRef,
			ImageTarPath:         "/api/v1/system/agent-image-tar",
		}, &out)
		if err != nil {
			writeError(w, http.StatusBadGateway, "REMOTE_INSTALL_FAILED", err.Error(), nil)
			return
		}

		if s.waitForAgentOnline(r.Context(), agentID, 15*time.Second) {
			out.Connected = true
			out.ContainerStatus = "running"
			out.Steps = append(out.Steps, "Verified agent connected and registered in Hub via Proxy")
		} else {
			out.Connected = false
			statusNote := out.ContainerStatus
			if statusNote == "" {
				statusNote = "unknown"
			}
			out.Steps = append(out.Steps, fmt.Sprintf("Agent did not register in Hub within 15s (container status: %s)", statusNote))
		}

		s.store.RecordAudit(r.Context(), userFromContext(r).Username, "agent.remote_install", out.AgentID, map[string]any{
			"target_host": out.TargetHost,
			"via_proxy":   proxyID,
			"arch":        out.Arch,
			"connected":   out.Connected,
		})
		writeJSON(w, http.StatusOK, map[string]any{
			"result":  out,
			"hub_url": proxyAgentWS,
		})
		return
	}

	// Direct SSH installation from Hub
	hubWS, uErr := s.resolveRemoteHubWSURL(req.HubURL, req.Host, r)
	if uErr != nil {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", uErr.Error(), nil)
		return
	}
	installCtx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	res, err := remoteinstall.InstallOverSSH(installCtx, remoteinstall.Request{
		Host:                 req.Host,
		Port:                 req.Port,
		Username:             req.Username,
		AuthMethod:           req.AuthMethod,
		Password:             req.Password,
		PrivateKey:           req.PrivateKey,
		PrivateKeyPassphrase: req.PrivateKeyPassphrase,
		UseSudo:              req.UseSudo,
		AgentID:              agentID,
		AgentName:            agentName,
		StacksDir:            req.StacksDir,
		ReplaceExisting:      req.ReplaceExisting,
		HubURL:               hubWS,
		EnrollToken:          rawTok,
		ImageRef:             imageRef,
		ConnectTimeout:       15 * time.Second,
		WaitConnected: func(wCtx context.Context) bool {
			return s.isAgentRegisteredOnline(wCtx, agentID)
		},
	}, func(tCtx context.Context, osName, arch string) (io.ReadCloser, error) {
		stream, _, tErr := s.getOrPullAgentImageTar(tCtx, osName, arch)
		return stream, tErr
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, "REMOTE_INSTALL_FAILED", err.Error(), nil)
		return
	}

	s.store.RecordAudit(r.Context(), userFromContext(r).Username, "agent.remote_install", res.AgentID, map[string]any{
		"target_host": res.TargetHost,
		"arch":        res.Arch,
		"connected":   res.Connected,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"result":  res,
		"hub_url": hubWS,
	})
}
