package updater

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

type fakeUpdaterAdapter struct {
	mu          sync.Mutex
	containers  []runtime.ContainerInfo
	inspects    map[string]runtime.ContainerInspect
	pullCalls   []string
	deployCalls []runtime.DeployStackRequest
	failHealth  bool
}

func (f *fakeUpdaterAdapter) Info(_ context.Context) (runtime.RuntimeInfo, error) {
	return runtime.RuntimeInfo{Kind: runtime.RuntimeMock, OS: "linux", Arch: "amd64"}, nil
}
func (f *fakeUpdaterAdapter) ListStacks(_ context.Context) ([]runtime.StackSummary, error) {
	return nil, nil
}
func (f *fakeUpdaterAdapter) DeployStack(_ context.Context, req runtime.DeployStackRequest) (runtime.DeployStackResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deployCalls = append(f.deployCalls, req)
	isRollback := strings.Contains(req.ComposeYAML, "@sha256:old111")
	for cid, ins := range f.inspects {
		if cid == "c-app" {
			if isRollback {
				ins.State = "running"
				ins.HealthStatus = "healthy"
				ins.RepoDigests = []string{ins.Image + "@sha256:old111"}
			} else if f.failHealth {
				ins.State = "running"
				ins.HealthStatus = "unhealthy"
				ins.RepoDigests = []string{ins.Image + "@sha256:new222"}
			} else {
				ins.State = "running"
				ins.HealthStatus = "healthy"
				ins.RepoDigests = []string{ins.Image + "@sha256:new222"}
			}
			f.inspects[cid] = ins
		}
	}
	return runtime.DeployStackResult{StackName: req.StackName}, nil
}
func (f *fakeUpdaterAdapter) StopStack(_ context.Context, _ string, _ time.Duration) error {
	return nil
}
func (f *fakeUpdaterAdapter) RemoveStack(_ context.Context, _ string, _ bool) error { return nil }
func (f *fakeUpdaterAdapter) ListContainers(_ context.Context, _ string) ([]runtime.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]runtime.ContainerInfo, len(f.containers))
	copy(out, f.containers)
	return out, nil
}
func (f *fakeUpdaterAdapter) InspectContainer(_ context.Context, cid string) (runtime.ContainerInspect, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inspects[cid], nil
}
func (f *fakeUpdaterAdapter) ContainerAction(_ context.Context, _ string, _ runtime.ContainerAction) error {
	return nil
}
func (f *fakeUpdaterAdapter) Exec(_ context.Context, _ runtime.ExecRequest) (runtime.ExecResult, error) {
	return runtime.ExecResult{}, nil
}
func (f *fakeUpdaterAdapter) StreamLogs(_ context.Context, _ runtime.LogStreamRequest) (io.ReadCloser, error) {
	return nil, nil
}
func (f *fakeUpdaterAdapter) ContainerStats(_ context.Context, _ string) (runtime.ContainerStatsSample, error) {
	return runtime.ContainerStatsSample{}, nil
}
func (f *fakeUpdaterAdapter) ListVolumes(_ context.Context, _ string) ([]runtime.VolumeInfo, error) {
	return nil, nil
}
func (f *fakeUpdaterAdapter) ListImages(_ context.Context) ([]runtime.ImageInfo, error) {
	return nil, nil
}
func (f *fakeUpdaterAdapter) PullImage(_ context.Context, imageRef string, _ *runtime.RegistryAuth) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pullCalls = append(f.pullCalls, imageRef)
	return nil
}
func (f *fakeUpdaterAdapter) LoadImage(_ context.Context, _ io.Reader) (runtime.ImageLoadResult, error) {
	return runtime.ImageLoadResult{}, nil
}
func (f *fakeUpdaterAdapter) RemoveImage(_ context.Context, _ string, _ bool) error { return nil }
func (f *fakeUpdaterAdapter) UsedHostPorts(_ context.Context) ([]runtime.HostPortBinding, error) {
	return nil, nil
}
func (f *fakeUpdaterAdapter) ListNetworks(_ context.Context) ([]runtime.NetworkInfo, error) {
	return nil, nil
}
func (f *fakeUpdaterAdapter) EnsureNetwork(_ context.Context, _ runtime.NetworkSpec) error {
	return nil
}
func (f *fakeUpdaterAdapter) RemoveNetwork(_ context.Context, _ string) error { return nil }
func (f *fakeUpdaterAdapter) ListHostInterfaces(_ context.Context) ([]runtime.HostInterface, error) {
	return nil, nil
}
func (f *fakeUpdaterAdapter) RenderEffectiveCompose(_ context.Context, _ string) (string, error) {
	return "", nil
}

func TestEngineCheckApplyAndAutoRollback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/team/app/manifests/1.0.0":
			w.Header().Set("Docker-Content-Digest", "sha256:new222")
			w.WriteHeader(http.StatusOK)
		case "/v2/team/app/manifests/1.0.2":
			w.Header().Set("Docker-Content-Digest", "sha256:patch333")
			w.WriteHeader(http.StatusOK)
		case "/v2/team/app/tags/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"tags": []string{"1.0.0", "1.0.2", "1.1.0"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	regHost := strings.TrimPrefix(srv.URL, "http://")
	regClient := NewRegistryClient()
	regClient.SchemeOverride = "http"

	appImg := regHost + "/team/app:1.0.0"
	dbImg := regHost + "/team/postgres:16"

	adapter := &fakeUpdaterAdapter{
		containers: []runtime.ContainerInfo{
			{ID: "c-app", Name: "demo-app-1", Service: "app", Image: appImg, State: "running"},
			{ID: "c-db", Name: "demo-db-1", Service: "postgres", Image: dbImg, State: "running"},
		},
		inspects: map[string]runtime.ContainerInspect{
			"c-app": {ID: "c-app", Image: appImg, State: "running", HealthStatus: "healthy", RepoDigests: []string{regHost + "/team/app@sha256:old111"}},
			"c-db":  {ID: "c-db", Image: dbImg, State: "running", HealthStatus: "healthy", RepoDigests: []string{regHost + "/team/postgres@sha256:db000"}},
		},
	}
	eng := NewEngine(regClient, adapter, nil, 10*time.Millisecond)

	// 1. CheckStackUpdates detects update on app and skips excluded postgres
	chk, err := eng.CheckStackUpdates(context.Background(), protocol.UpdateCheckPayload{
		StackName:       "demo",
		ExcludeServices: []string{"postgres"},
		TagStrategy:     "semver_patch",
	})
	if err != nil {
		t.Fatalf("CheckStackUpdates failed: %v", err)
	}
	if len(chk.Services) != 2 {
		t.Fatalf("expected 2 services, got %+v", chk.Services)
	}
	if !chk.Services[0].UpdateAvailable || chk.Services[0].RemoteDigest != "sha256:patch333" || !strings.HasSuffix(chk.Services[0].TargetImageRef, ":1.0.2") {
		t.Fatalf("expected patch upgrade candidate for app, got %+v", chk.Services[0])
	}
	if !chk.Services[1].Skipped || chk.Services[1].SkipReason != "excluded_service" {
		t.Fatalf("expected postgres to be excluded, got %+v", chk.Services[1])
	}

	compose := "services:\n  app:\n    image: " + appImg + "\n  postgres:\n    image: " + dbImg + "\n"

	// 2. ApplyStackUpdates unhealthy -> automatic rollback to @sha256:old111
	adapter.failHealth = true
	resRB, err := eng.ApplyStackUpdates(context.Background(), protocol.UpdateApplyPayload{
		StackName:             "demo",
		ComposeYAML:           compose,
		ExcludeServices:       []string{"postgres"},
		HealthcheckTimeoutSec: 5,
		AutoRollback:          true,
	})
	if err != nil {
		t.Fatalf("ApplyStackUpdates (rollback) failed: %v", err)
	}
	var appOutcome protocol.ServiceUpdateOutcome
	for _, o := range resRB.Outcomes {
		if o.ServiceName == "app" {
			appOutcome = o
		}
	}
	if appOutcome.Status != "rolled_back" || appOutcome.OldDigest != "sha256:old111" {
		t.Fatalf("expected rolled_back outcome with old_digest, got %+v", appOutcome)
	}
	if len(adapter.deployCalls) < 2 || !strings.Contains(adapter.deployCalls[len(adapter.deployCalls)-1].ComposeYAML, "@sha256:old111") {
		t.Fatalf("expected rollback deploy with @sha256:old111, got %+v", adapter.deployCalls)
	}

	// 3. ApplyStackUpdates healthy -> updated
	adapter.failHealth = false
	resOK, err := eng.ApplyStackUpdates(context.Background(), protocol.UpdateApplyPayload{
		StackName:             "demo",
		ComposeYAML:           compose,
		ExcludeServices:       []string{"postgres"},
		HealthcheckTimeoutSec: 5,
		AutoRollback:          true,
	})
	if err != nil {
		t.Fatalf("ApplyStackUpdates (healthy) failed: %v", err)
	}
	for _, o := range resOK.Outcomes {
		if o.ServiceName == "app" && o.Status != "updated" {
			t.Fatalf("expected updated status for healthy container, got %+v", o)
		}
	}
}

func TestEngineApplySkipPullAndImageIDRollback(t *testing.T) {
	adapter := &fakeUpdaterAdapter{
		containers: []runtime.ContainerInfo{
			{ID: "c-app", Name: "demo-app-1", Service: "app", Image: "offline/app:1.0", State: "running"},
		},
		inspects: map[string]runtime.ContainerInspect{
			"c-app": {ID: "c-app", Image: "offline/app:1.0", ImageID: "sha256:oldcfg111", State: "running", HealthStatus: "healthy"},
		},
		failHealth: true,
	}
	eng := NewEngine(NewRegistryClient(), adapter, nil, 10*time.Millisecond)
	compose := "services:\n  app:\n    image: offline/app:1.0\n"

	res, err := eng.ApplyStackUpdates(context.Background(), protocol.UpdateApplyPayload{
		StackName:             "demo",
		ComposeYAML:           compose,
		HealthcheckTimeoutSec: 5,
		AutoRollback:          true,
		SkipPull:              true,
	})
	if err != nil {
		t.Fatalf("ApplyStackUpdates SkipPull failed: %v", err)
	}
	if len(adapter.pullCalls) != 0 {
		t.Fatalf("expected zero PullImage calls when SkipPull=true, got %+v", adapter.pullCalls)
	}
	if len(adapter.deployCalls) < 2 || adapter.deployCalls[0].PullBeforeUp {
		t.Fatalf("expected PullBeforeUp=false and rollback deploy, got %+v", adapter.deployCalls)
	}
	if !strings.Contains(adapter.deployCalls[len(adapter.deployCalls)-1].ComposeYAML, "sha256:oldcfg111") {
		t.Fatalf("expected rollback compose to pin old ImageID sha256:oldcfg111, got %s", adapter.deployCalls[len(adapter.deployCalls)-1].ComposeYAML)
	}
	if len(res.Outcomes) != 1 || res.Outcomes[0].Status != "rolled_back" {
		t.Fatalf("expected rolled_back outcome, got %+v", res.Outcomes)
	}
}
