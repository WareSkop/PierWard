package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const stateFileName = "proxy-state.json"

// State stores persistent Proxy identity, upstream Hub URL, and credentials across restarts.
type State struct {
	ProxyID          string `json:"proxy_id"`
	ProxyName        string `json:"proxy_name,omitempty"`
	HubURL           string `json:"hub_url"`
	HubURLConfigured bool   `json:"hub_url_configured,omitempty"`
	ProxyToken       string `json:"proxy_token"`
	UpdatedAt        string `json:"updated_at"`
}

// StateFilePath returns the path to the persistent proxy state file inside dataDir.
func StateFilePath(dataDir string) string {
	return filepath.Join(dataDir, stateFileName)
}

// LoadState reads the persisted Proxy state from dataDir.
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
		return nil, fmt.Errorf("read proxy state: %w", err)
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("parse proxy state: %w", err)
	}
	return &st, nil
}

// SaveState atomically persists the Proxy state with mode 0600 inside dataDir.
func SaveState(dataDir string, st State) error {
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("data-dir is empty")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create proxy data-dir: %w", err)
	}
	if st.UpdatedAt == "" {
		st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal proxy state: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dataDir, "proxy-state-*.tmp")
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
