package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var ErrNoSocketFound = errors.New("no docker or podman socket found")

// DiscoverSocket detects a usable container runtime socket in priority order:
// explicit/DOCKER_HOST -> /var/run/docker.sock -> /run/podman/podman.sock -> $XDG_RUNTIME_DIR/podman/podman.sock.
func DiscoverSocket(explicit string) (RuntimeKind, string, bool, error) {
	candidates := make([]struct {
		kind     RuntimeKind
		path     string
		rootless bool
	}, 0, 4)

	if explicit == "" {
		explicit = os.Getenv("DOCKER_HOST")
	}
	if explicit != "" {
		sockPath := strings.TrimPrefix(explicit, "unix://")
		kind := RuntimeDocker
		rootless := false
		if strings.Contains(strings.ToLower(sockPath), "podman") {
			kind = RuntimePodman
			if strings.Contains(sockPath, "/run/user/") {
				rootless = true
			}
		}
		candidates = append(candidates, struct {
			kind     RuntimeKind
			path     string
			rootless bool
		}{kind: kind, path: sockPath, rootless: rootless})
	} else {
		candidates = append(candidates,
			struct {
				kind     RuntimeKind
				path     string
				rootless bool
			}{kind: RuntimeDocker, path: "/var/run/docker.sock", rootless: false},
			struct {
				kind     RuntimeKind
				path     string
				rootless bool
			}{kind: RuntimePodman, path: "/run/podman/podman.sock", rootless: false},
		)
		if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
			candidates = append(candidates, struct {
				kind     RuntimeKind
				path     string
				rootless bool
			}{
				kind:     RuntimePodman,
				path:     filepath.Join(xdg, "podman", "podman.sock"),
				rootless: true,
			})
		}
	}

	for _, c := range candidates {
		info, err := os.Stat(c.path)
		if err == nil && (info.Mode()&os.ModeSocket != 0 || explicit != "") {
			return c.kind, c.path, c.rootless, nil
		}
	}

	return "", "", false, fmt.Errorf("%w (checked default docker and podman sockets)", ErrNoSocketFound)
}
