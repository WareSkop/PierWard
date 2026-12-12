package runtime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

type mockStackState struct {
	name         string
	composeYAML  string
	overrideYAML string
	envContent   string
	running      bool
	containers   []ContainerInfo
	imageIDs     map[string]string
}

type mockUnmanagedContainer struct {
	info    ContainerInfo
	inspect ContainerInspect
}

// MockAdapter implements RuntimeAdapter in memory for unit tests and --mock-runtime demos.
type MockAdapter struct {
	mu          sync.RWMutex
	kind        RuntimeKind
	rootless    bool
	volumesRoot string
	stacks      map[string]*mockStackState
	unmanaged  map[string]*mockUnmanagedContainer
	networks   map[string]NetworkInfo
	volumes    map[string]VolumeInfo
	images     map[string]ImageInfo
	interfaces []HostInterface
}

func NewMockAdapter() *MockAdapter {
	return &MockAdapter{
		kind:      RuntimeMock,
		rootless:  false,
		stacks:    make(map[string]*mockStackState),
		unmanaged: make(map[string]*mockUnmanagedContainer),
		networks: map[string]NetworkInfo{
			"bridge": {ID: "net-bridge", Name: "bridge", Driver: "bridge", Subnet: "172.17.0.0/16", Gateway: "172.17.0.1"},
		},
		images: make(map[string]ImageInfo),
		interfaces: []HostInterface{
			{Name: "eth0", MAC: "52:54:00:12:34:56", Addresses: []string{"192.168.1.41/24"}, Up: true},
			{Name: "enp3s0", MAC: "52:54:00:12:34:57", Addresses: []string{"10.10.0.10/24"}, Up: true},
		},
	}
}

// AddUnmanagedContainer registers a pre-existing external container for tests and demos.
func (m *MockAdapter) AddUnmanagedContainer(info ContainerInfo, inspect ContainerInspect) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inspect.ID == "" {
		inspect.ID = info.ID
	}
	if inspect.Name == "" {
		inspect.Name = info.Name
	}
	if inspect.Image == "" {
		inspect.Image = info.Image
	}
	if inspect.State == "" {
		inspect.State = info.State
	}
	m.unmanaged[info.ID] = &mockUnmanagedContainer{info: info, inspect: inspect}
}

func (m *MockAdapter) Info(_ context.Context) (RuntimeInfo, error) {
	return RuntimeInfo{
		Kind:            m.kind,
		Version:         "mock-27.0.0",
		SocketPath:      "mock://local",
		Rootless:        m.rootless,
		ComposeProvider: "mock compose",
		OS:              stdruntime.GOOS,
		Arch:            stdruntime.GOARCH,
	}, nil
}

func (m *MockAdapter) ListStacks(_ context.Context) ([]StackSummary, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]StackSummary, 0, len(m.stacks))
	for _, s := range m.stacks {
		status := "stopped"
		running := 0
		for _, c := range s.containers {
			if c.State == "running" {
				running++
			}
		}
		if len(s.containers) > 0 && running == len(s.containers) {
			status = "running"
		}
		out = append(out, StackSummary{
			Name:       s.name,
			Status:     status,
			Containers: len(s.containers),
			Running:    running,
			Path:       "/mock/stacks/" + s.name,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MockAdapter) DeployStack(_ context.Context, req DeployStackRequest) (DeployStackResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var parsed struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	_ = yaml.Unmarshal([]byte(req.ComposeYAML), &parsed)

	cs := make([]ContainerInfo, 0, len(parsed.Services))
	imgIDs := make(map[string]string)
	for svcName, svc := range parsed.Services {
		img := svc.Image
		if img == "" {
			img = "alpine:latest"
		}
		cid := fmt.Sprintf("mock-%s-%s", req.StackName, svcName)
		cs = append(cs, ContainerInfo{
			ID:      cid,
			Name:    fmt.Sprintf("%s-%s-1", req.StackName, svcName),
			Image:   img,
			Stack:   req.StackName,
			Service: svcName,
			State:   "running",
			Status:  "Up 1 second (healthy)",
			Health:  "healthy",
		})
		for _, stored := range m.images {
			for _, t := range stored.RepoTags {
				if t == img {
					imgIDs[cid] = stored.ID
					break
				}
			}
			if imgIDs[cid] != "" {
				break
			}
		}
	}
	if len(cs) == 0 {
		cs = append(cs, ContainerInfo{
			ID:      "mock-" + req.StackName + "-app",
			Name:    req.StackName + "-app-1",
			Image:   "nginx:alpine",
			Stack:   req.StackName,
			Service: "app",
			State:   "running",
			Status:  "Up 1 second",
		})
	}

	m.stacks[req.StackName] = &mockStackState{
		name:         req.StackName,
		composeYAML:  req.ComposeYAML,
		overrideYAML: req.OverrideYAML,
		envContent:   req.EnvContent,
		running:      true,
		containers:   cs,
		imageIDs:     imgIDs,
	}
	return DeployStackResult{
		StackName:  req.StackName,
		Output:     fmt.Sprintf("Mock deployed stack %s (%d containers running)\n", req.StackName, len(cs)),
		DurationMs: 12,
	}, nil
}

func (m *MockAdapter) StopStack(_ context.Context, stackName string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.stacks[stackName]
	if !ok {
		return fmt.Errorf("stack %q not found", stackName)
	}
	s.running = false
	for i := range s.containers {
		s.containers[i].State = "exited"
		s.containers[i].Status = "Exited (0) just now"
	}
	return nil
}

func (m *MockAdapter) RemoveStack(_ context.Context, stackName string, _ bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.stacks, stackName)
	return nil
}

func (m *MockAdapter) ListContainers(_ context.Context, stackFilter string) ([]ContainerInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []ContainerInfo
	for _, s := range m.stacks {
		if stackFilter != "" && s.name != stackFilter {
			continue
		}
		out = append(out, s.containers...)
	}
	if stackFilter == "" {
		for _, u := range m.unmanaged {
			out = append(out, u.info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MockAdapter) InspectContainer(_ context.Context, containerID string) (ContainerInspect, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, s := range m.stacks {
		for _, c := range s.containers {
			if c.ID == containerID || c.Name == containerID {
				imageID := s.imageIDs[c.ID]
				var repoDigests []string
				if imageID != "" {
					if img, ok := m.images[imageID]; ok {
						repoDigests = append([]string(nil), img.RepoDigests...)
					}
				} else {
					for _, img := range m.images {
						for _, tag := range img.RepoTags {
							if tag == c.Image {
								imageID = img.ID
								repoDigests = append([]string(nil), img.RepoDigests...)
								break
							}
						}
						if imageID != "" {
							break
						}
					}
				}
				return ContainerInspect{
					ID:           c.ID,
					Name:         c.Name,
					Image:        c.Image,
					ImageID:      imageID,
					RepoDigests:  repoDigests,
					State:        c.State,
					HealthStatus: "healthy",
				}, nil
			}
		}
	}
	for _, u := range m.unmanaged {
		if u.info.ID == containerID || u.info.Name == containerID {
			return u.inspect, nil
		}
	}
	return ContainerInspect{}, fmt.Errorf("container %q not found", containerID)
}

func (m *MockAdapter) RenameContainer(_ context.Context, containerID, newName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(newName) == "" {
		return errors.New("new container name is required")
	}
	for _, u := range m.unmanaged {
		if u.info.ID == containerID || u.info.Name == containerID {
			u.info.Name = newName
			u.inspect.Name = newName
			return nil
		}
	}
	for _, s := range m.stacks {
		for i := range s.containers {
			if s.containers[i].ID == containerID || s.containers[i].Name == containerID {
				s.containers[i].Name = newName
				return nil
			}
		}
	}
	return fmt.Errorf("container %q not found", containerID)
}

func (m *MockAdapter) RemoveContainer(_ context.Context, containerID string, _ bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, u := range m.unmanaged {
		if u.info.ID == containerID || u.info.Name == containerID {
			delete(m.unmanaged, id)
			return nil
		}
	}
	for _, s := range m.stacks {
		for i := range s.containers {
			if s.containers[i].ID == containerID || s.containers[i].Name == containerID {
				s.containers = append(s.containers[:i], s.containers[i+1:]...)
				return nil
			}
		}
	}
	return fmt.Errorf("container %q not found", containerID)
}

func (m *MockAdapter) ContainerAction(_ context.Context, containerID string, action ContainerAction) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.stacks {
		for i := range s.containers {
			if s.containers[i].ID == containerID || s.containers[i].Name == containerID {
				switch action {
				case ActionStart, ActionRestart, ActionUnpause:
					s.containers[i].State = "running"
					s.containers[i].Status = "Up just now"
				case ActionStop:
					s.containers[i].State = "exited"
					s.containers[i].Status = "Exited (0)"
				case ActionPause:
					s.containers[i].State = "paused"
					s.containers[i].Status = "Paused"
				}
				return nil
			}
		}
	}
	for _, u := range m.unmanaged {
		if u.info.ID == containerID || u.info.Name == containerID {
			switch action {
			case ActionStart, ActionRestart, ActionUnpause:
				u.info.State = "running"
				u.info.Status = "Up just now"
				u.inspect.State = "running"
			case ActionStop:
				u.info.State = "exited"
				u.info.Status = "Exited (0)"
				u.inspect.State = "exited"
			case ActionPause:
				u.info.State = "paused"
				u.info.Status = "Paused"
				u.inspect.State = "paused"
			}
			return nil
		}
	}
	return fmt.Errorf("container %q not found", containerID)
}

func (m *MockAdapter) Exec(_ context.Context, _ ExecRequest) (ExecResult, error) {
	return ExecResult{ExitCode: 0, Stdout: "mock exec ok\n"}, nil
}

func (m *MockAdapter) StreamLogs(ctx context.Context, req LogStreamRequest) (io.ReadCloser, error) {
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		lines := []string{
			fmt.Sprintf("%s [mock] starting container %s", time.Now().UTC().Format(time.RFC3339), req.ContainerID),
			fmt.Sprintf("%s [mock] listening on configured ports", time.Now().UTC().Format(time.RFC3339)),
			fmt.Sprintf("%s [mock] healthcheck status: healthy", time.Now().UTC().Format(time.RFC3339)),
		}
		for _, l := range lines {
			if _, err := fmt.Fprintln(pw, l); err != nil {
				return
			}
		}
		if !req.Follow {
			return
		}
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case t := <-ticker.C:
				if _, err := fmt.Fprintf(pw, "%s [mock] heartbeat from %s\n", t.UTC().Format(time.RFC3339), req.ContainerID); err != nil {
					return
				}
			}
		}
	}()
	return pr, nil
}

func (m *MockAdapter) ContainerStats(_ context.Context, containerID string) (ContainerStatsSample, error) {
	return ContainerStatsSample{ContainerID: containerID, Timestamp: time.Now().UTC()}, nil
}

func (m *MockAdapter) ListVolumes(_ context.Context, stackFilter string) ([]VolumeInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]VolumeInfo, 0, len(m.volumes))
	for _, v := range m.volumes {
		if stackFilter != "" && !strings.EqualFold(v.Stack, stackFilter) {
			continue
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MockAdapter) ensureVolumesRootLocked() string {
	if m.volumesRoot == "" {
		dir, err := os.MkdirTemp("", "pierward-mock-vols-*")
		if err == nil {
			m.volumesRoot = dir
		}
	}
	return m.volumesRoot
}

func (m *MockAdapter) CreateVolume(_ context.Context, spec VolumeCreateSpec) (VolumeInfo, error) {
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		return VolumeInfo{}, errors.New("volume name is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.volumes == nil {
		m.volumes = make(map[string]VolumeInfo)
	}
	drv := strings.TrimSpace(spec.Driver)
	if drv == "" {
		drv = "local"
	}
	mountpoint := "/var/lib/docker/volumes/" + name + "/_data"
	if root := m.ensureVolumesRootLocked(); root != "" {
		volDir := filepath.Join(root, filepath.Base(name))
		if err := os.MkdirAll(volDir, 0o755); err == nil {
			mountpoint = volDir
		}
	}
	v := VolumeInfo{
		Name:       name,
		Driver:     drv,
		Mountpoint: mountpoint,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Labels:     spec.Labels,
	}
	if spec.Labels != nil {
		v.Stack = spec.Labels["com.docker.compose.project"]
	}
	m.volumes[name] = v
	return v, nil
}

func (m *MockAdapter) RemoveVolume(_ context.Context, name string, force bool) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("volume name is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.volumes[name]
	if !ok {
		return fmt.Errorf("volume %q not found", name)
	}
	if v.InUse && !force {
		return fmt.Errorf("volume %q is in use", name)
	}
	delete(m.volumes, name)
	return nil
}

func (m *MockAdapter) PruneVolumes(_ context.Context) (VolumePruneResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	deleted := make([]string, 0)
	for name, v := range m.volumes {
		if !v.InUse {
			delete(m.volumes, name)
			deleted = append(deleted, name)
		}
	}
	sort.Strings(deleted)
	return VolumePruneResult{VolumesDeleted: deleted, SpaceReclaimed: int64(len(deleted)) * 1024}, nil
}

func (m *MockAdapter) ListImages(_ context.Context) ([]ImageInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ImageInfo, 0, len(m.images))
	for _, img := range m.images {
		out = append(out, img)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created != out[j].Created {
			return out[i].Created > out[j].Created
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MockAdapter) PullImage(_ context.Context, imageRef string, _ *RegistryAuth) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sum := sha256.Sum256([]byte(imageRef))
	id := "sha256:" + hex.EncodeToString(sum[:])
	m.images[id] = ImageInfo{
		ID:       id,
		RepoTags: []string{imageRef},
		Size:     1024,
		Created:  time.Now().UTC().Unix(),
	}
	return nil
}

func (m *MockAdapter) LoadImage(_ context.Context, archive io.Reader) (ImageLoadResult, error) {
	started := time.Now()
	if archive == nil {
		return ImageLoadResult{}, errors.New("archive is nil")
	}
	raw, err := io.ReadAll(archive)
	if err != nil {
		return ImageLoadResult{}, err
	}
	if len(raw) == 0 {
		return ImageLoadResult{}, errors.New("empty image archive")
	}

	tarBytes := raw
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, gErr := gzip.NewReader(bytes.NewReader(raw))
		if gErr != nil {
			return ImageLoadResult{}, fmt.Errorf("invalid gzip image archive: %w", gErr)
		}
		defer gz.Close()
		decompressed, dErr := io.ReadAll(gz)
		if dErr != nil {
			return ImageLoadResult{}, fmt.Errorf("decompress gzip image archive: %w", dErr)
		}
		tarBytes = decompressed
	}

	type manifestItem struct {
		Config   string   `json:"Config"`
		RepoTags []string `json:"RepoTags"`
	}
	var manifest []manifestItem
	tr := tar.NewReader(bytes.NewReader(tarBytes))
	for {
		hdr, tErr := tr.Next()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			break
		}
		if strings.TrimPrefix(hdr.Name, "./") == "manifest.json" {
			data, rErr := io.ReadAll(io.LimitReader(tr, 4<<20))
			if rErr == nil {
				_ = json.Unmarshal(data, &manifest)
			}
			break
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	var loaded []string
	var outLines []string
	now := time.Now().UTC().Unix()
	if len(manifest) > 0 {
		for _, item := range manifest {
			cfgID := strings.TrimSuffix(strings.TrimPrefix(item.Config, "blobs/sha256/"), ".json")
			if len(cfgID) == 64 {
				cfgID = "sha256:" + cfgID
			} else {
				sum := sha256.Sum256(tarBytes)
				cfgID = "sha256:" + hex.EncodeToString(sum[:])
			}
			tags := item.RepoTags
			if len(tags) == 0 {
				tags = []string{"mock-loaded:latest"}
			}
			// Remove duplicate tags from older images so tag points to newest loaded image
			for existingID, existingImg := range m.images {
				if existingID == cfgID {
					continue
				}
				kept := existingImg.RepoTags[:0]
				for _, et := range existingImg.RepoTags {
					dup := false
					for _, nt := range tags {
						if et == nt {
							dup = true
							break
						}
					}
					if !dup {
						kept = append(kept, et)
					}
				}
				existingImg.RepoTags = kept
				m.images[existingID] = existingImg
			}
			m.images[cfgID] = ImageInfo{
				ID:       cfgID,
				RepoTags: append([]string(nil), tags...),
				Size:     int64(len(tarBytes)),
				Created:  now,
			}
			for _, t := range tags {
				loaded = append(loaded, t)
				outLines = append(outLines, "Loaded image: "+t)
			}
		}
	} else {
		sum := sha256.Sum256(tarBytes)
		id := "sha256:" + hex.EncodeToString(sum[:])
		tag := "mock-loaded:" + hex.EncodeToString(sum[:4])
		m.images[id] = ImageInfo{
			ID:       id,
			RepoTags: []string{tag},
			Size:     int64(len(tarBytes)),
			Created:  now,
		}
		loaded = append(loaded, tag)
		outLines = append(outLines, "Loaded image: "+tag)
	}

	return ImageLoadResult{
		LoadedImages:     loaded,
		Output:           strings.Join(outLines, "\n"),
		BytesTransferred: int64(len(raw)),
		DurationMs:       time.Since(started).Milliseconds(),
	}, nil
}

func (m *MockAdapter) RemoveImage(_ context.Context, imageID string, _ bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.images[imageID]; ok {
		delete(m.images, imageID)
		return nil
	}
	for id, img := range m.images {
		for _, tag := range img.RepoTags {
			if tag == imageID {
				delete(m.images, id)
				return nil
			}
		}
	}
	return fmt.Errorf("image %q not found", imageID)
}

func (m *MockAdapter) UsedHostPorts(_ context.Context) ([]HostPortBinding, error) {
	return []HostPortBinding{}, nil
}

func (m *MockAdapter) ListNetworks(_ context.Context) ([]NetworkInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]NetworkInfo, 0, len(m.networks))
	for _, n := range m.networks {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MockAdapter) EnsureNetwork(_ context.Context, spec NetworkSpec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if (spec.Driver == "macvlan" || spec.Driver == "ipvlan") && m.rootless {
		return fmt.Errorf("driver %s requires rootful runtime", spec.Driver)
	}
	m.networks[spec.Name] = NetworkInfo{
		ID:       "mock-net-" + spec.Name,
		Name:     spec.Name,
		Driver:   spec.Driver,
		Subnet:   spec.Subnet,
		Gateway:  spec.Gateway,
		Internal: spec.Internal,
	}
	return nil
}

func (m *MockAdapter) RemoveNetwork(_ context.Context, networkName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.networks, networkName)
	return nil
}

func (m *MockAdapter) ListHostInterfaces(_ context.Context) ([]HostInterface, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]HostInterface, len(m.interfaces))
	copy(out, m.interfaces)
	return out, nil
}

func (m *MockAdapter) RenderEffectiveCompose(_ context.Context, stackName string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.stacks[stackName]
	if !ok {
		return "", fmt.Errorf("stack %q not found", stackName)
	}
	if strings.TrimSpace(s.overrideYAML) == "" {
		return s.composeYAML, nil
	}
	return s.composeYAML + "\n# --- merged compose.pierward.yaml ---\n" + s.overrideYAML, nil
}
