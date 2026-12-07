package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const stateFileName = "agent-state.json"

var (
	mountContainerIDRe = regexp.MustCompile(`(?:/docker/containers/|/containers/)([0-9a-f]{64})(?:/|$)`)
	hex64Re            = regexp.MustCompile(`([0-9a-f]{64})`)
)

// State stores persistent Agent identity and credentials across restarts.
type State struct {
	AgentID    string `json:"agent_id"`
	AgentName  string `json:"agent_name,omitempty"`
	HubURL     string `json:"hub_url"`
	AgentToken string `json:"agent_token"`
	UpdatedAt  string `json:"updated_at"`
}

// StateFilePath returns the path to the persistent agent state file inside dataDir.
func StateFilePath(dataDir string) string {
	return filepath.Join(dataDir, stateFileName)
}

// LoadState reads the persisted Agent state from dataDir.
// Missing directories or files return an empty State without error.
func LoadState(dataDir string) (*State, error) {
	if strings.TrimSpace(dataDir) == "" {
		return &State{}, nil
	}
	b, err := os.ReadFile(StateFilePath(dataDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &State{}, nil
		}
		return nil, fmt.Errorf("read agent state: %w", err)
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("parse agent state: %w", err)
	}
	return &st, nil
}

// SaveState atomically persists the Agent state with mode 0600 inside dataDir.
func SaveState(dataDir string, st State) error {
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("data-dir is empty")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create agent data-dir: %w", err)
	}
	if st.UpdatedAt == "" {
		st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal agent state: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dataDir, "agent-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp state file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state file: %w", err)
	}

	target := StateFilePath(dataDir)
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename state file: %w", err)
	}
	cleanup = false
	if err := os.Chmod(target, 0o600); err != nil {
		return fmt.Errorf("chmod state file: %w", err)
	}
	return nil
}

// DetectDeployMode detects whether the Agent is running inside a container or as a native binary.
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

	return detectDeployModeFrom(envMode, envCID, hasMarker, string(cgroupBytes), string(mountBytes), hostname)
}

func detectDeployModeFrom(envMode, envCID string, hasMarker bool, cgroupContent, mountinfoContent, hostname string) (string, string) {
	envMode = strings.ToLower(strings.TrimSpace(envMode))
	envCID = strings.TrimSpace(envCID)

	if envMode == "binary" {
		return "binary", ""
	}

	inContainer := envMode == "container" || hasMarker || containsContainerMarker(cgroupContent) || containsContainerMarker(mountinfoContent)
	if !inContainer {
		return "binary", ""
	}

	if envCID != "" {
		return "container", envCID
	}
	if m := mountContainerIDRe.FindStringSubmatch(mountinfoContent); len(m) == 2 {
		return "container", m[1]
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
