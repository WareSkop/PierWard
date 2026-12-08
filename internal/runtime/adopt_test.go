package runtime

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBuildAdoptPreview_Empty(t *testing.T) {
	res := BuildAdoptPreview("demo", nil, nil)
	if res.ComposeYAML != "" || res.StackName != "" {
		t.Fatalf("expected empty preview for nil containers, got %+v", res)
	}
}

func TestBuildAdoptPreview_SingleContainerAndEnvDiff(t *testing.T) {
	c := ContainerInspect{
		ID:          "abc123def456",
		Name:        "my_app",
		Image:       "postgres:16-alpine",
		RepoDigests: []string{"postgres@sha256:deadbeef"},
		Env: []string{
			"PATH=/usr/local/sbin:/usr/local/bin",
			"PGDATA=/var/lib/postgresql/data/pgdata", // overridden from image default!
			"POSTGRES_PASSWORD=s3cr3t$with space",
		},
		ImageEnv: []string{
			"PATH=/usr/local/sbin:/usr/local/bin",
			"PGDATA=/var/lib/postgresql/data",
			"LANG=en_US.utf8",
		},
		RestartPolicy: "unless-stopped",
		Ports: []HostPortBinding{
			{Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 5432, ContainerPort: 5432},
		},
		Mounts: []MountInfo{
			{Type: "volume", Name: "pg_data", Destination: "/var/lib/postgresql/data", RW: true},
			{Type: "bind", Source: "/srv/pg/init", Destination: "/docker-entrypoint-initdb.d", RW: false},
		},
		Networks: map[string]ContainerNetworkEndpoint{
			"backend": {IPAddress: "172.28.0.10", Aliases: []string{"db"}},
		},
		Labels: map[string]string{
			"com.docker.compose.project": "ignored",
			"app.tier":                   "database",
		},
	}

	res := BuildAdoptPreview("", []ContainerInspect{c}, []NetworkInfo{{Name: "backend", Subnet: "172.28.0.0/16"}})
	if res.StackName != "my-app" {
		t.Fatalf("expected stack name my-app, got %q", res.StackName)
	}

	// PATH should be filtered out as image default; PGDATA (overridden) and POSTGRES_PASSWORD should be extracted.
	if len(res.ExtractedEnv) != 2 {
		t.Fatalf("expected 2 extracted env vars, got %d: %+v", len(res.ExtractedEnv), res.ExtractedEnv)
	}
	if !strings.Contains(res.EnvPlaintext, "POSTGRES_PASSWORD='s3cr3t$with space'") {
		t.Fatalf("expected single-quoted password in .env, got:\n%s", res.EnvPlaintext)
	}
	if strings.Contains(res.EnvPlaintext, "PATH=") {
		t.Fatalf("image default PATH should not be in .env:\n%s", res.EnvPlaintext)
	}
	if len(res.ImageDefaultEnv) < 2 {
		t.Fatalf("expected image defaults (PATH, LANG) in ImageDefaultEnv, got %+v", res.ImageDefaultEnv)
	}

	// Verify valid YAML and external volume/network declarations.
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(res.ComposeYAML), &parsed); err != nil {
		t.Fatalf("invalid generated compose YAML: %v\n%s", err, res.ComposeYAML)
	}
	if !strings.Contains(res.ComposeYAML, "external: true") || !strings.Contains(res.ComposeYAML, "pg_data") || !strings.Contains(res.ComposeYAML, "backend") {
		t.Fatalf("expected external volume and network in compose:\n%s", res.ComposeYAML)
	}
	if !strings.Contains(res.ComposeYAML, "/srv/pg/init:/docker-entrypoint-initdb.d:ro") {
		t.Fatalf("expected read-only bind mount in compose:\n%s", res.ComposeYAML)
	}
	if strings.Contains(res.ComposeYAML, "com.docker.compose.project") {
		t.Fatalf("internal compose label should be stripped:\n%s", res.ComposeYAML)
	}

	// Unknown .env path for docker run container
	if len(res.EnvFileHints) != 1 || res.EnvFileHints[0].Status != "unknown" {
		t.Fatalf("expected unknown env file hint, got %+v", res.EnvFileHints)
	}

	// Portability warning for absolute host path
	if len(res.PortabilityWarnings) == 0 {
		t.Fatalf("expected ABS_HOST_PATH portability warning")
	}
}

func TestBuildAdoptPreview_MultiContainerCollisionAndEnvHints(t *testing.T) {
	c1 := ContainerInspect{
		ID:                "c1",
		Name:              "stack-web-1",
		Image:             "nginx:alpine",
		ComposeProject:    "mystack",
		ComposeService:    "web",
		ComposeWorkingDir: "/opt/mystack",
		ComposeEnvFile:    "/opt/mystack/.env.prod",
		Env:               []string{"PORT=8080", "SHARED=same"},
	}
	c2 := ContainerInspect{
		ID:                "c2",
		Name:              "stack-api-1",
		Image:             "custom-local-api:dev", // no RepoDigests -> local image warning
		ComposeProject:    "mystack",
		ComposeService:    "api",
		ComposeWorkingDir: "/opt/mystack",
		Env:               []string{"PORT=9000", "SHARED=same"},
		NetworkMode:       "container:c1",
		Mounts: []MountInfo{
			{Type: "volume", Name: strings.Repeat("a", 64), Destination: "/data", RW: true},
		},
	}

	res := BuildAdoptPreview("", []ContainerInspect{c1, c2}, nil)
	if res.StackName != "mystack" {
		t.Fatalf("expected stack name mystack, got %q", res.StackName)
	}
	// PORT differs between web and api -> prefixed in .env
	if !strings.Contains(res.EnvPlaintext, "WEB_PORT=8080") || !strings.Contains(res.EnvPlaintext, "API_PORT=9000") {
		t.Fatalf("expected prefixed PORT keys on collision, got:\n%s", res.EnvPlaintext)
	}
	// SHARED is identical -> not prefixed
	if !strings.Contains(res.EnvPlaintext, "SHARED=same") {
		t.Fatalf("expected unprefixed SHARED key, got:\n%s", res.EnvPlaintext)
	}

	// EnvFileHints: c1 detected, c2 probable
	if len(res.EnvFileHints) != 2 {
		t.Fatalf("expected 2 env file hints, got %d", len(res.EnvFileHints))
	}
	if res.EnvFileHints[0].Status != "detected" || res.EnvFileHints[0].Path != "/opt/mystack/.env.prod" {
		t.Fatalf("unexpected c1 env hint: %+v", res.EnvFileHints[0])
	}
	if res.EnvFileHints[1].Status != "probable" || res.EnvFileHints[1].Path != "/opt/mystack/.env" {
		t.Fatalf("unexpected c2 env hint: %+v", res.EnvFileHints[1])
	}

	// Check dynamic checklist warnings (local image, container network mode, anonymous volume)
	codes := map[string]bool{}
	for _, item := range res.ManualChecklist {
		codes[item.Code] = true
	}
	for _, want := range []string{"LOCAL_IMAGE_NO_DIGEST", "CONTAINER_NETWORK_MODE", "ANONYMOUS_VOLUME", "ENV_SUBSTITUTION_VARS"} {
		if !codes[want] {
			t.Fatalf("expected checklist code %s, got %+v", want, res.ManualChecklist)
		}
	}
}
