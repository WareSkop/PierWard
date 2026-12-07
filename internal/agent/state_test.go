package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadStateMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "does-not-exist")
	st, err := LoadState(dir)
	if err != nil {
		t.Fatalf("LoadState on missing dir returned error: %v", err)
	}
	if st == nil || st.AgentToken != "" || st.AgentID != "" {
		t.Fatalf("expected empty state, got %+v", st)
	}
}

func TestSaveAndLoadStatePermissions(t *testing.T) {
	dir := t.TempDir()
	want := State{
		AgentID:    "agent-1234",
		AgentName:  "homeserver-01",
		HubURL:     "wss://hub.example.org/api/v1/agent/ws",
		AgentToken: "super-secret-agent-token",
	}
	if err := SaveState(dir, want); err != nil {
		t.Fatalf("SaveState failed: %v", err)
	}

	path := StateFilePath(dir)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state file failed: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected state file mode 0600, got %04o", perm)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir failed: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("unexpected leftover temp file: %s", e.Name())
		}
	}

	got, err := LoadState(dir)
	if err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	if got.AgentID != want.AgentID || got.AgentName != want.AgentName || got.HubURL != want.HubURL || got.AgentToken != want.AgentToken {
		t.Fatalf("roundtrip mismatch: got=%+v want=%+v", got, want)
	}
	if got.UpdatedAt == "" {
		t.Fatal("expected UpdatedAt to be populated")
	}
}

func TestDetectDeployMode(t *testing.T) {
	id64 := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	cases := []struct {
		name      string
		envMode   string
		envCID    string
		hasMarker bool
		cgroup    string
		mountinfo string
		hostname  string
		wantMode  string
		wantCID   string
	}{
		{
			name:     "plain binary host",
			hostname: "my-server",
			wantMode: "binary",
			wantCID:  "",
		},
		{
			name:      "linux systemd host with docker installed",
			cgroup:    "0::/system.slice/pierward-hub.service\n",
			mountinfo: "120 25 259:2 / /var/lib/docker/overlay2/abc/merged rw\n121 25 0:4 / /run/docker/netns/default rw\n",
			hostname:  "dockertest",
			wantMode:  "binary",
			wantCID:   "",
		},
		{
			name:      "dockerenv with cgroup 64-hex id",
			hasMarker: true,
			cgroup:    "0::/system.slice/docker-" + id64 + ".scope\n",
			hostname:  "my-container",
			wantMode:  "container",
			wantCID:   id64,
		},
		{
			name:      "mountinfo docker container id",
			mountinfo: "100 90 0:42 /var/lib/docker/containers/" + id64 + "/hostname /etc/hostname rw\n",
			hostname:  "other",
			wantMode:  "container",
			wantCID:   id64,
		},
		{
			name:      "hostname 12-hex fallback inside container",
			hasMarker: true,
			hostname:  "a1b2c3d4e5f6",
			wantMode:  "container",
			wantCID:   "a1b2c3d4e5f6",
		},
		{
			name:     "explicit env container override",
			envMode:  "container",
			envCID:   "explicit-cid-99",
			hostname: "not-hex",
			wantMode: "container",
			wantCID:  "explicit-cid-99",
		},
		{
			name:      "explicit env binary override wins over marker",
			envMode:   "binary",
			envCID:    "should-be-ignored",
			hasMarker: true,
			cgroup:    "0::/docker/" + id64,
			wantMode:  "binary",
			wantCID:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode, cid := detectDeployModeFrom(tc.envMode, tc.envCID, tc.hasMarker, tc.cgroup, tc.mountinfo, tc.hostname)
			if mode != tc.wantMode || cid != tc.wantCID {
				t.Fatalf("got (%q, %q), want (%q, %q)", mode, cid, tc.wantMode, tc.wantCID)
			}
		})
	}
}
