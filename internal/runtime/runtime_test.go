package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLintCompose(t *testing.T) {
	compose := `
services:
  app:
    image: nginx:alpine
    volumes:
      - /mnt/disk1/data:/data
      - ./local:/local
    ports:
      - "192.168.1.10:8080:80"
      - "8443:443"
    devices:
      - /dev/dri:/dev/dri
`
	warnings := LintCompose(compose)
	if len(warnings) != 3 {
		t.Fatalf("expected 3 warnings, got %d: %+v", len(warnings), warnings)
	}
	codes := map[string]bool{}
	for _, w := range warnings {
		codes[w.Code] = true
	}
	for _, want := range []string{"ABS_HOST_PATH", "HOST_IP_BINDING", "DEVICE_PASSTHROUGH"} {
		if !codes[want] {
			t.Errorf("missing expected warning code %s", want)
		}
	}
}

func TestGenerateOverrideYAML(t *testing.T) {
	empty, err := GenerateOverrideYAML(nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if empty != "" {
		t.Fatalf("expected empty override for no assignments, got %q", empty)
	}

	out, err := GenerateOverrideYAML(map[string][]NetworkAssignment{
		"pihole": {
			{Network: "lan_net", IPv4Address: "192.168.1.201"},
			{Network: "apps_internal", IPv4Address: "172.25.0.10"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("GenerateOverrideYAML failed: %v", err)
	}
	if !strings.Contains(out, "external: true") || !strings.Contains(out, "192.168.1.201") {
		t.Fatalf("unexpected override yaml:\n%s", out)
	}

	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid generated yaml: %v", err)
	}
}

func TestConvertDockerRun(t *testing.T) {
	cmd := `docker run -d --name pihole -p 53:53/tcp -p 8080:80 -v ./etc-pihole:/etc/pihole -e TZ=Europe/Berlin --network lan_net --restart unless-stopped pihole/pihole:latest`
	yml, err := ConvertDockerRun(cmd)
	if err != nil {
		t.Fatalf("ConvertDockerRun failed: %v", err)
	}
	if !strings.Contains(yml, "pihole/pihole:latest") || !strings.Contains(yml, "external: true") || !strings.Contains(yml, "TZ=Europe/Berlin") {
		t.Fatalf("unexpected converted compose:\n%s", yml)
	}
}

func TestDiscoverSocketAndSocketClient(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "test.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix failed: %v", err)
	}
	defer ln.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"Version": "27.3.1", "Os": "linux", "Arch": "amd64"})
	})
	mux.HandleFunc("/containers/json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"Id":     "c1",
				"Names":  []string{"/web-app-1"},
				"Image":  "nginx:alpine",
				"State":  "running",
				"Status": "Up 2 minutes",
				"Labels": map[string]string{"com.docker.compose.project": "web", "com.docker.compose.service": "app"},
				"Ports":  []map[string]any{{"IP": "0.0.0.0", "PrivatePort": 80, "PublicPort": 8080, "Type": "tcp"}},
			},
		})
	})
	mux.HandleFunc("/containers/c1/json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id":     "c1",
			"Name":   "/web-app-1",
			"Image":  "sha256:cfg1234",
			"Config": map[string]any{"Image": "nginx:alpine"},
			"State":  map[string]any{"Status": "running"},
		})
	})
	mux.HandleFunc("/images/json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"Id": "sha256:cfg1234", "RepoTags": []string{"nginx:alpine"}, "Size": 12345, "Created": 1700000000},
		})
	})
	mux.HandleFunc("/images/load", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "FAIL_ENGINE") {
			_, _ = w.Write([]byte(`{"errorDetail":{"message":"corrupt tar archive"}}` + "\n"))
			return
		}
		_, _ = w.Write([]byte(`{"stream":"Loaded image: offline-app:1.0\n"}` + "\n"))
	})
	mux.HandleFunc("/images/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	kind, discovered, _, err := DiscoverSocket("unix://" + sockPath)
	if err != nil {
		t.Fatalf("DiscoverSocket failed: %v", err)
	}
	if kind != RuntimeDocker || discovered != sockPath {
		t.Fatalf("unexpected discovery: kind=%s path=%s", kind, discovered)
	}

	client := NewSocketClient(discovered)
	v, err := client.Version(context.Background())
	if err != nil || v.Version != "27.3.1" {
		t.Fatalf("Version failed: v=%+v err=%v", v, err)
	}
	cs, err := client.ListContainers(context.Background(), true)
	if err != nil || len(cs) != 1 || cs[0].Stack != "web" || len(cs[0].Ports) != 1 {
		t.Fatalf("ListContainers failed: cs=%+v err=%v", cs, err)
	}
	ins, err := client.InspectContainer(context.Background(), "c1")
	if err != nil || ins.ImageID != "sha256:cfg1234" {
		t.Fatalf("InspectContainer failed: ins=%+v err=%v", ins, err)
	}
	imgs, err := client.ListImages(context.Background())
	if err != nil || len(imgs) != 1 || imgs[0].ID != "sha256:cfg1234" {
		t.Fatalf("ListImages failed: imgs=%+v err=%v", imgs, err)
	}

	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	_ = tw.WriteHeader(&tar.Header{Name: "hello.txt", Mode: 0o644, Size: 5})
	_, _ = tw.Write([]byte("hello"))
	_ = tw.Close()

	loadRes, err := client.LoadImage(context.Background(), &tarBuf)
	if err != nil || len(loadRes.LoadedImages) != 1 || loadRes.LoadedImages[0] != "offline-app:1.0" {
		t.Fatalf("LoadImage failed: res=%+v err=%v", loadRes, err)
	}
	if _, err := client.LoadImage(context.Background(), strings.NewReader("FAIL_ENGINE")); err == nil {
		t.Fatalf("expected error from NDJSON errorDetail")
	}
	if err := client.RemoveImage(context.Background(), "sha256:cfg1234", true); err != nil {
		t.Fatalf("RemoveImage failed: %v", err)
	}
}

func TestContainerMatchesStack(t *testing.T) {
	stacksDir := "/opt/pierward/stacks"
	if !containerMatchesStack(ContainerInfo{Stack: "MyApp"}, "myapp", stacksDir) {
		t.Fatalf("expected case-insensitive match")
	}
	if !containerMatchesStack(ContainerInfo{Stack: "myapp-1"}, "My.App-1", stacksDir) {
		t.Fatalf("expected normalized compose project match")
	}
	if !containerMatchesStack(ContainerInfo{Stack: "custom", WorkingDir: "/opt/pierward/stacks/myapp/"}, "myapp", stacksDir) {
		t.Fatalf("expected working_dir fallback match")
	}
	if containerMatchesStack(ContainerInfo{Stack: "other", WorkingDir: "/opt/pierward/stacks/other"}, "myapp", stacksDir) {
		t.Fatalf("did not expect unrelated container to match")
	}
}

func TestSocketClientContainerStats(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "stats.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/containers/c1/stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"read":"2026-12-07T21:00:00Z",
			"cpu_stats":{"cpu_usage":{"total_usage":300000000,"percpu_usage":[150000000,150000000]},"system_cpu_usage":1000000000,"online_cpus":2},
			"precpu_stats":{"cpu_usage":{"total_usage":100000000},"system_cpu_usage":0},
			"memory_stats":{"usage":104857600,"limit":536870912,"stats":{"inactive_file":4194304}},
			"networks":{"eth0":{"rx_bytes":1200,"tx_bytes":800}},
			"blkio_stats":{"io_service_bytes_recursive":[{"op":"Read","value":4096},{"op":"Write","value":2048}]},
			"pids_stats":{"current":12}
		}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	client := NewSocketClient(sock)
	sample, err := client.ContainerStats(context.Background(), "c1")
	if err != nil {
		t.Fatalf("ContainerStats failed: %v", err)
	}
	// (200M / 1000M) * 2 * 100 = 40.0%
	if sample.CPUPercent < 39.9 || sample.CPUPercent > 40.1 {
		t.Fatalf("unexpected CPUPercent: %.2f", sample.CPUPercent)
	}
	if sample.MemUsageBytes != 100663296 || sample.MemLimitBytes != 536870912 {
		t.Fatalf("unexpected memory stats: usage=%d limit=%d", sample.MemUsageBytes, sample.MemLimitBytes)
	}
	if sample.NetRxBytes != 1200 || sample.NetTxBytes != 800 || sample.BlkReadBytes != 4096 || sample.BlkWriteBytes != 2048 || sample.PIDs != 12 {
		t.Fatalf("unexpected io/pids stats: %+v", sample)
	}
}

func TestSocketClientPullImage(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "pull.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	var gotAuthHeader string
	mux := http.NewServeMux()
	mux.HandleFunc("/images/create", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		gotAuthHeader = r.Header.Get("X-Registry-Auth")
		img := r.URL.Query().Get("fromImage")
		switch img {
		case "ghcr.io/wareskop/pierward-agent:0.2.6":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"Pulling from wareskop/pierward-agent","id":"0.2.6"}` + "\n" + `{"status":"Status: Downloaded newer image"}` + "\n"))
		case "ghcr.io/wareskop/fail:bad":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"errorDetail":{"message":"manifest unknown"}}` + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	client := NewSocketClient(sock)
	if err := client.PullImage(context.Background(), "ghcr.io/wareskop/pierward-agent:0.2.6", &RegistryAuth{
		Username: "alice",
		Password: "secret",
	}); err != nil {
		t.Fatalf("PullImage failed: %v", err)
	}
	if gotAuthHeader == "" {
		t.Fatalf("expected X-Registry-Auth header to be set")
	}

	if err := client.PullImage(context.Background(), "ghcr.io/wareskop/fail:bad", nil); err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatalf("expected manifest unknown error, got: %v", err)
	}

	if err := client.PullImage(context.Background(), "ghcr.io/wareskop/missing:1.0", nil); err == nil {
		t.Fatalf("expected error on 404 from /images/create")
	}
}
