package gitstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// PierWardConfig represents top-level hub metadata stored in pierward.yaml.
type PierWardConfig struct {
	SchemaVersion int    `yaml:"schema_version"`
	UpdatedAt     string `yaml:"updated_at,omitempty"`
}

// AgentMeta represents declarative agent metadata (never secrets/tokens) in agents/<id>.yaml.
type AgentMeta struct {
	ID          string `yaml:"id"`
	Name        string `yaml:"name"`
	OS          string `yaml:"os,omitempty"`
	Arch        string `yaml:"arch,omitempty"`
	RuntimeType string `yaml:"runtime_type,omitempty"`
	Rootless    bool   `yaml:"rootless,omitempty"`
}

// NetworkMeta represents a logical managed network in networks/<name>.yaml.
type NetworkMeta struct {
	ID            string            `yaml:"id,omitempty"`
	Name          string            `yaml:"name"`
	Driver        string            `yaml:"driver"`
	IPvLANMode    string            `yaml:"ipvlan_mode,omitempty"`
	Subnet        string            `yaml:"subnet"`
	Gateway       string            `yaml:"gateway,omitempty"`
	IPRange       string            `yaml:"ip_range,omitempty"`
	VLANID        int               `yaml:"vlan_id,omitempty"`
	Internal      bool              `yaml:"internal,omitempty"`
	AgentBindings map[string]string `yaml:"agent_bindings,omitempty"`
}

// StackNetworkAssignment stores static IPAM bindings per service inside stacks/<name>/stack.yaml.
type StackNetworkAssignment struct {
	Network     string `yaml:"network"`
	IPv4Address string `yaml:"ipv4_address,omitempty"`
}

// StackMeta represents declarative stack metadata in stacks/<name>/stack.yaml.
type StackMeta struct {
	SchemaVersion      int                                 `yaml:"schema_version"`
	ID                 string                              `yaml:"id,omitempty"`
	Name               string                              `yaml:"name"`
	AgentID            string                              `yaml:"agent_id"`
	NetworkAssignments map[string][]StackNetworkAssignment `yaml:"network_assignments,omitempty"`
}

// RecoveredStack holds a complete stack loaded from the Git repository (with optional decrypted .env).
type RecoveredStack struct {
	Meta         StackMeta
	ComposeYAML  string
	EnvAgeBlob   string
	EnvPlaintext string
}

// RepoSnapshot holds all declarative entities read from a Git repository working tree.
type RepoSnapshot struct {
	Config     *PierWardConfig
	Recipients []string
	Agents     []AgentMeta
	Networks   []NetworkMeta
	Stacks     []RecoveredStack
}

// ValidateName ensures stack, network, or agent file stems cannot escape their directory.
func ValidateName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return errors.New("name must not be empty")
	}
	if trimmed != name {
		return errors.New("name must not contain leading or trailing whitespace")
	}
	if trimmed == "." || trimmed == ".." || strings.HasPrefix(trimmed, ".") {
		return fmt.Errorf("invalid name %q", name)
	}
	if strings.ContainsAny(trimmed, `/\`) || strings.Contains(trimmed, "..") {
		return fmt.Errorf("invalid path characters in name %q", name)
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c < 32 || c == 127 {
			return fmt.Errorf("control character in name %q", name)
		}
		valid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !valid {
			return fmt.Errorf("unsupported character %q in name %q", c, name)
		}
	}
	return nil
}

// WritePierWardConfig writes pierward.yaml inside repoDir.
func WritePierWardConfig(repoDir string, cfg PierWardConfig) error {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = 1
	}
	return writeYAMLFile(filepath.Join(repoDir, "pierward.yaml"), cfg)
}

// WriteRecipientsFile writes public age recipients (age1...) to age-recipients.txt.
func WriteRecipientsFile(repoDir string, recipients []string) error {
	var valid []string
	for _, r := range recipients {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if err := ValidatePublicKey(r); err != nil {
			return err
		}
		valid = append(valid, r)
	}
	content := strings.Join(valid, "\n")
	if content != "" {
		content += "\n"
	}
	return os.WriteFile(filepath.Join(repoDir, "age-recipients.txt"), []byte(content), 0o644)
}

// WriteAgentFile writes agents/<id>.yaml (never containing tokens).
func WriteAgentFile(repoDir string, meta AgentMeta) error {
	if err := ValidateName(meta.ID); err != nil {
		return fmt.Errorf("invalid agent id: %w", err)
	}
	return writeYAMLFile(filepath.Join(repoDir, "agents", meta.ID+".yaml"), meta)
}

// WriteNetworkFile writes networks/<name>.yaml.
func WriteNetworkFile(repoDir string, net NetworkMeta) error {
	if err := ValidateName(net.Name); err != nil {
		return fmt.Errorf("invalid network name: %w", err)
	}
	return writeYAMLFile(filepath.Join(repoDir, "networks", net.Name+".yaml"), net)
}

// DeleteNetworkFile removes networks/<name>.yaml if it exists.
func DeleteNetworkFile(repoDir, name string) error {
	if err := ValidateName(name); err != nil {
		return fmt.Errorf("invalid network name: %w", err)
	}
	err := os.Remove(filepath.Join(repoDir, "networks", name+".yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// WriteStackFiles writes stacks/<name>/{stack.yaml, compose.yaml, .env.age}.
// Plaintext .env is never written to the Git working directory.
func WriteStackFiles(repoDir string, meta StackMeta, composeYAML, envAgeBlob string) error {
	if err := ValidateName(meta.Name); err != nil {
		return fmt.Errorf("invalid stack name: %w", err)
	}
	if meta.SchemaVersion == 0 {
		meta.SchemaVersion = 1
	}
	stackDir := filepath.Join(repoDir, "stacks", meta.Name)
	if err := os.MkdirAll(stackDir, 0o755); err != nil {
		return fmt.Errorf("create stack dir: %w", err)
	}
	if err := writeYAMLFile(filepath.Join(stackDir, "stack.yaml"), meta); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stackDir, "compose.yaml"), []byte(composeYAML), 0o644); err != nil {
		return fmt.Errorf("write compose.yaml: %w", err)
	}
	envAgePath := filepath.Join(stackDir, ".env.age")
	if strings.TrimSpace(envAgeBlob) != "" {
		if err := os.WriteFile(envAgePath, []byte(envAgeBlob), 0o644); err != nil {
			return fmt.Errorf("write .env.age: %w", err)
		}
	} else if err := os.Remove(envAgePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove obsolete .env.age: %w", err)
	}
	return nil
}

// DeleteStackFiles removes stacks/<name>/ from the Git working directory.
func DeleteStackFiles(repoDir, name string) error {
	if err := ValidateName(name); err != nil {
		return fmt.Errorf("invalid stack name: %w", err)
	}
	return os.RemoveAll(filepath.Join(repoDir, "stacks", name))
}

// ReadRepoSnapshot loads all declarative configs, agents, networks, and stacks from repoDir.
func ReadRepoSnapshot(repoDir string) (*RepoSnapshot, error) {
	if strings.TrimSpace(repoDir) == "" {
		return nil, errors.New("repo directory is empty")
	}
	snap := &RepoSnapshot{}

	if b, err := os.ReadFile(filepath.Join(repoDir, "pierward.yaml")); err == nil {
		var cfg PierWardConfig
		if uErr := yaml.Unmarshal(b, &cfg); uErr != nil {
			return nil, fmt.Errorf("parse pierward.yaml: %w", uErr)
		}
		snap.Config = &cfg
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read pierward.yaml: %w", err)
	}

	if b, err := os.ReadFile(filepath.Join(repoDir, "age-recipients.txt")); err == nil {
		for _, ln := range strings.Split(string(b), "\n") {
			if t := strings.TrimSpace(ln); t != "" {
				snap.Recipients = append(snap.Recipients, t)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read age-recipients.txt: %w", err)
	}

	// Agents
	agentEntries, err := os.ReadDir(filepath.Join(repoDir, "agents"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read agents dir: %w", err)
	}
	for _, entry := range agentEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		b, rErr := os.ReadFile(filepath.Join(repoDir, "agents", entry.Name()))
		if rErr != nil {
			return nil, rErr
		}
		var am AgentMeta
		if uErr := yaml.Unmarshal(b, &am); uErr != nil {
			return nil, fmt.Errorf("parse agent %s: %w", entry.Name(), uErr)
		}
		snap.Agents = append(snap.Agents, am)
	}

	// Networks
	netEntries, err := os.ReadDir(filepath.Join(repoDir, "networks"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read networks dir: %w", err)
	}
	for _, entry := range netEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		b, rErr := os.ReadFile(filepath.Join(repoDir, "networks", entry.Name()))
		if rErr != nil {
			return nil, rErr
		}
		var nm NetworkMeta
		if uErr := yaml.Unmarshal(b, &nm); uErr != nil {
			return nil, fmt.Errorf("parse network %s: %w", entry.Name(), uErr)
		}
		snap.Networks = append(snap.Networks, nm)
	}

	// Stacks
	stackEntries, err := os.ReadDir(filepath.Join(repoDir, "stacks"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read stacks dir: %w", err)
	}
	for _, entry := range stackEntries {
		if !entry.IsDir() {
			continue
		}
		sDir := filepath.Join(repoDir, "stacks", entry.Name())
		metaBytes, rErr := os.ReadFile(filepath.Join(sDir, "stack.yaml"))
		if rErr != nil {
			if errors.Is(rErr, os.ErrNotExist) {
				continue
			}
			return nil, rErr
		}
		var sm StackMeta
		if uErr := yaml.Unmarshal(metaBytes, &sm); uErr != nil {
			return nil, fmt.Errorf("parse stack %s/stack.yaml: %w", entry.Name(), uErr)
		}
		if sm.Name == "" {
			sm.Name = entry.Name()
		}
		compBytes, cErr := os.ReadFile(filepath.Join(sDir, "compose.yaml"))
		if cErr != nil && !errors.Is(cErr, os.ErrNotExist) {
			return nil, fmt.Errorf("read stack %s/compose.yaml: %w", entry.Name(), cErr)
		}
		envAgeBytes, eErr := os.ReadFile(filepath.Join(sDir, ".env.age"))
		if eErr != nil && !errors.Is(eErr, os.ErrNotExist) {
			return nil, fmt.Errorf("read stack %s/.env.age: %w", entry.Name(), eErr)
		}
		snap.Stacks = append(snap.Stacks, RecoveredStack{
			Meta:        sm,
			ComposeYAML: string(compBytes),
			EnvAgeBlob:  string(envAgeBytes),
		})
	}

	return snap, nil
}

func writeYAMLFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create dir for %s: %w", path, err)
	}
	b, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal yaml %s: %w", path, err)
	}
	return os.WriteFile(path, b, 0o644)
}
