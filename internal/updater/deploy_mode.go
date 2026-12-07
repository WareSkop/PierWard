package updater

import (
	"os"
	"regexp"
	"strings"
)

var (
	mountContainerIDRe = regexp.MustCompile(`(?:/docker/containers/|/containers/)([0-9a-f]{64})(?:/|$)`)
	hex64Re            = regexp.MustCompile(`([0-9a-f]{64})`)
)

// DetectDeployMode detects whether the current process is running inside a container or as a native binary.
func DetectDeployMode() (mode string, containerID string) {
	envMode := strings.TrimSpace(os.Getenv("PIERWARD_DEPLOY_MODE"))
	envCID := strings.TrimSpace(os.Getenv("PIERWARD_CONTAINER_ID"))

	hasMarker := false
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			hasMarker = true
			break
		}
	}

	cgroupBytes, _ := os.ReadFile("/proc/self/cgroup")
	mountBytes, _ := os.ReadFile("/proc/self/mountinfo")
	hostname, _ := os.Hostname()

	return DetectDeployModeFrom(envMode, envCID, hasMarker, string(cgroupBytes), string(mountBytes), hostname)
}

// DetectDeployModeFrom evaluates container vs. binary mode from explicit probe inputs.
func DetectDeployModeFrom(envMode, envCID string, hasMarker bool, cgroupContent, mountinfoContent, hostname string) (string, string) {
	envMode = strings.ToLower(strings.TrimSpace(envMode))
	envCID = strings.TrimSpace(envCID)

	if envMode == "binary" {
		return "binary", ""
	}

	mountCID := mountinfoContainerID(mountinfoContent)
	inContainer := envMode == "container" || hasMarker || containsContainerMarker(cgroupContent) || mountCID != ""
	if !inContainer {
		return "binary", ""
	}

	if envCID != "" {
		return "container", envCID
	}
	if mountCID != "" {
		return "container", mountCID
	}
	if m := hex64Re.FindStringSubmatch(cgroupContent); len(m) == 2 {
		return "container", m[1]
	}
	hostname = strings.TrimSpace(hostname)
	if isHexString(hostname) && (len(hostname) == 12 || len(hostname) == 64) {
		return "container", hostname
	}
	return "container", ""
}

func mountinfoContainerID(mountinfoContent string) string {
	for _, line := range strings.Split(mountinfoContent, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mountPoint := fields[4]
		if mountPoint != "/etc/hostname" && mountPoint != "/etc/hosts" && mountPoint != "/etc/resolv.conf" {
			continue
		}
		if m := mountContainerIDRe.FindStringSubmatch(fields[3]); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

func containsContainerMarker(s string) bool {
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	for _, marker := range []string{"docker", "containerd", "kubepods", "libpod", "podman", "/containers/"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isHexString(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}
