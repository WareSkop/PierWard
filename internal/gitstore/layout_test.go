package gitstore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateName(t *testing.T) {
	valid := []string{"nextcloud", "app-01", "lan_net", "stack.v1"}
	for _, v := range valid {
		if err := ValidateName(v); err != nil {
			t.Fatalf("ValidateName(%q) unexpected error: %v", v, err)
		}
	}

	invalid := []string{"", " ", ".", "..", ".hidden", "../escape", "a/b", `a\b`, "bad\x00name", "bad name"}
	for _, v := range invalid {
		if err := ValidateName(v); err == nil {
			t.Fatalf("ValidateName(%q) expected error", v)
		}
	}
}

func TestLayoutWriteReadAndDelete(t *testing.T) {
	dir := t.TempDir()
	kp, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}

	if err := WritePierWardConfig(dir, PierWardConfig{UpdatedAt: "2026-12-02T22:00:00Z"}); err != nil {
		t.Fatalf("WritePierWardConfig: %v", err)
	}
	if err := WriteRecipientsFile(dir, []string{kp.PublicKey}); err != nil {
		t.Fatalf("WriteRecipientsFile: %v", err)
	}
	if err := WriteRecipientsFile(dir, []string{"invalid-key"}); err == nil {
		t.Fatal("expected WriteRecipientsFile to reject invalid key")
	}

	if err := WriteAgentFile(dir, AgentMeta{ID: "agent-01", Name: "node-1", OS: "linux", Arch: "amd64", RuntimeType: "docker"}); err != nil {
		t.Fatalf("WriteAgentFile: %v", err)
	}
	if err := WriteAgentFile(dir, AgentMeta{ID: "../evil"}); err == nil {
		t.Fatal("expected WriteAgentFile path traversal error")
	}

	if err := WriteNetworkFile(dir, NetworkMeta{ID: "net-1", Name: "apps_internal", Driver: "bridge", Subnet: "172.25.0.0/24"}); err != nil {
		t.Fatalf("WriteNetworkFile: %v", err)
	}

	envCipher, _ := EncryptArmor("SECRET=abc", kp.PublicKey)
	if err := WriteStackFiles(dir, StackMeta{
		ID:      "st-1",
		Name:    "web",
		AgentID: "agent-01",
		NetworkAssignments: map[string][]StackNetworkAssignment{
			"app": {{Network: "apps_internal", IPv4Address: "172.25.0.10"}},
		},
	}, "services:\n  app:\n    image: nginx:alpine\n", envCipher); err != nil {
		t.Fatalf("WriteStackFiles: %v", err)
	}

	snap, err := ReadRepoSnapshot(dir)
	if err != nil {
		t.Fatalf("ReadRepoSnapshot: %v", err)
	}
	if snap.Config == nil || snap.Config.SchemaVersion != 1 {
		t.Fatalf("unexpected config: %+v", snap.Config)
	}
	if len(snap.Recipients) != 1 || snap.Recipients[0] != kp.PublicKey {
		t.Fatalf("unexpected recipients: %+v", snap.Recipients)
	}
	if len(snap.Agents) != 1 || len(snap.Networks) != 1 || len(snap.Stacks) != 1 {
		t.Fatalf("unexpected counts: agents=%d networks=%d stacks=%d", len(snap.Agents), len(snap.Networks), len(snap.Stacks))
	}
	if snap.Stacks[0].EnvAgeBlob == "" {
		t.Fatal("expected EnvAgeBlob in snapshot")
	}

	// Clearing envAgeBlob removes .env.age cleanly
	if err := WriteStackFiles(dir, snap.Stacks[0].Meta, snap.Stacks[0].ComposeYAML, ""); err != nil {
		t.Fatalf("WriteStackFiles clear env: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stacks", "web", ".env.age")); !os.IsNotExist(err) {
		t.Fatalf("expected .env.age to be removed, err=%v", err)
	}

	// Delete stack & network
	if err := DeleteStackFiles(dir, "web"); err != nil {
		t.Fatalf("DeleteStackFiles: %v", err)
	}
	if err := DeleteNetworkFile(dir, "apps_internal"); err != nil {
		t.Fatalf("DeleteNetworkFile: %v", err)
	}
	if err := DeleteNetworkFile(dir, "nonexistent"); err != nil {
		t.Fatalf("DeleteNetworkFile missing should be idempotent, got: %v", err)
	}

	// Corrupt YAML must return error instead of panic
	_ = os.WriteFile(filepath.Join(dir, "pierward.yaml"), []byte("schema_version: [unclosed\n"), 0o644)
	if _, err := ReadRepoSnapshot(dir); err == nil {
		t.Fatal("expected ReadRepoSnapshot error on invalid YAML")
	}
}
