package protocol

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// NormalizeUpstreamWSURL parses a flexible upstream address (IP, IPv6, host:port, http(s)://, or ws(s)://)
// and normalizes it into a canonical PierWard WebSocket URL for either an "agent" or "proxy" endpoint.
func NormalizeUpstreamWSURL(rawInput, endpointKind, defaultScheme, defaultPort string) (string, error) {
	trimmed := strings.TrimSpace(rawInput)
	if trimmed == "" {
		return "", errors.New("target address is required")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", errors.New("target address must not contain whitespace")
	}

	scheme := strings.ToLower(strings.TrimSpace(defaultScheme))
	if scheme != "ws" && scheme != "wss" {
		scheme = "ws"
	}

	candidate := trimmed
	hasScheme := strings.Contains(candidate, "://")
	if !hasScheme {
		candidate = scheme + "://" + candidate
	}

	u, err := url.Parse(candidate)
	if err != nil {
		return "", fmt.Errorf("invalid target URL: %w", err)
	}

	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
		u.Scheme = strings.ToLower(u.Scheme)
	default:
		return "", fmt.Errorf("unsupported URL scheme %q (expected ws, wss, http, or https)", u.Scheme)
	}

	host := strings.TrimSpace(u.Host)
	if host == "" {
		return "", errors.New("target host is required")
	}

	// If no explicit scheme was provided and no port is present in host, append defaultPort.
	if !hasScheme && strings.TrimSpace(defaultPort) != "" {
		if _, _, splitErr := net.SplitHostPort(host); splitErr != nil {
			// Bare IPv6 without brackets (e.g. "::1") should be bracketed before adding port.
			if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.To4() == nil {
				host = "[" + ip.String() + "]"
			}
			host = net.JoinHostPort(strings.Trim(host, "[]"), strings.TrimSpace(defaultPort))
			u.Host = host
		}
	}

	if u.Hostname() == "" {
		return "", errors.New("target hostname is empty")
	}

	wsPath := "/api/v1/agent/ws"
	if strings.EqualFold(strings.TrimSpace(endpointKind), "proxy") {
		wsPath = "/api/v1/proxy/ws"
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = wsPath
	} else {
		u.Path = strings.TrimRight(u.Path, "/")
	}

	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// SanitizeUpstreamURL strips userinfo, query parameters, and fragments from a WebSocket URL for safe logging/display.
func SanitizeUpstreamURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return trimmed
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
