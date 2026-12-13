package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"pierward/internal/updater"
)

const stateFileName = "agent-state.json"

// State stores persistent Agent identity and credentials across restarts.
type State struct {
	AgentID          string `json:"agent_id"`
	AgentName        string `json:"agent_name,omitempty"`
	AgentDescription string `json:"agent_description,omitempty"`
	HubURL           string `json:"hub_url"`
	HubURLConfigured bool   `json:"hub_url_configured,omitempty"`
	AgentToken       string `json:"agent_token"`
	UpdatedAt        string `json:"updated_at"`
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
	return updater.DetectDeployMode()
}

func detectDeployModeFrom(envMode, envCID string, hasMarker bool, cgroupContent, mountinfoContent, hostname string) (string, string) {
	return updater.DetectDeployModeFrom(envMode, envCID, hasMarker, cgroupContent, mountinfoContent, hostname)
}
