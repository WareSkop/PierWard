package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	stdruntime "runtime"
	"sort"
	"strings"
	"time"
)

// LocalAdapter implements RuntimeAdapter against a local Docker or Podman socket + compose CLI.
type LocalAdapter struct {
	kind       RuntimeKind
	socketPath string
	rootless   bool
	stacksDir  string
	composeBin string
	composeSub string
	client     *SocketClient
}

func NewLocalAdapter(kind RuntimeKind, socketPath string, rootless bool, stacksDir string) (*LocalAdapter, error) {
	if stacksDir == "" {
		return nil, errors.New("stacksDir is required")
	}
	if err := os.MkdirAll(stacksDir, 0o750); err != nil {
		return nil, fmt.Errorf("create stacksDir: %w", err)
	}
	composeBin := "docker"
	composeSub := "compose"
	if kind == RuntimePodman {
		composeBin = "podman"
	}
	return &LocalAdapter{
		kind:       kind,
		socketPath: socketPath,
		rootless:   rootless,
		stacksDir:  stacksDir,
		composeBin: composeBin,
		composeSub: composeSub,
		client:     NewSocketClient(socketPath),
	}, nil
}

func (a *LocalAdapter) Info(ctx context.Context) (RuntimeInfo, error) {
	info := RuntimeInfo{
		Kind:            a.kind,
		SocketPath:      a.socketPath,
		Rootless:        a.rootless,
		ComposeProvider: a.composeBin + " " + a.composeSub,
		OS:              stdruntime.GOOS,
		Arch:            stdruntime.GOARCH,
	}
	if v, err := a.client.Version(ctx); err == nil {
		info.Version = v.Version
	}
	return info, nil
}

func (a *LocalAdapter) stackDir(stackName string) (string, error) {
	if stackName == "" || strings.Contains(stackName, "/") || strings.Contains(stackName, "..") {
		return "", fmt.Errorf("invalid stack name %q", stackName)
	}
	return filepath.Join(a.stacksDir, stackName), nil
}

func (a *LocalAdapter) composeArgs(dir string, extra ...string) []string {
	args := []string{a.composeSub, "-f", filepath.Join(dir, "compose.yaml")}
	overridePath := filepath.Join(dir, "compose.pierward.yaml")
	if _, err := os.Stat(overridePath); err == nil {
		args = append(args, "-f", overridePath)
	}
	return append(args, extra...)
}

func (a *LocalAdapter) runCompose(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, a.composeBin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "DOCKER_HOST=unix://"+a.socketPath)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("%s %s failed: %w: %s", a.composeBin, strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return out.String(), nil
}

func (a *LocalAdapter) ListStacks(ctx context.Context) ([]StackSummary, error) {
	entries, err := os.ReadDir(a.stacksDir)
	if err != nil {
		return nil, err
	}
	containers, _ := a.client.ListContainers(ctx, true)
	byStack := make(map[string][]ContainerInfo)
	for _, c := range containers {
		if c.Stack != "" {
			byStack[c.Stack] = append(byStack[c.Stack], c)
		}
	}

	out := make([]StackSummary, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(a.stacksDir, entry.Name())
		if _, err := os.Stat(filepath.Join(dir, "compose.yaml")); err != nil {
			continue
		}
		cs := byStack[entry.Name()]
		running := 0
		for _, c := range cs {
			if c.State == "running" {
				running++
			}
		}
		status := "stopped"
		if len(cs) > 0 && running == len(cs) {
			status = "running"
		} else if running > 0 {
			status = "partial"
		}
		out = append(out, StackSummary{
			Name:       entry.Name(),
			Status:     status,
			Containers: len(cs),
			Running:    running,
			Path:       dir,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (a *LocalAdapter) DeployStack(ctx context.Context, req DeployStackRequest) (DeployStackResult, error) {
	start := time.Now()
	dir, err := a.stackDir(req.StackName)
	if err != nil {
		return DeployStackResult{}, err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return DeployStackResult{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(req.ComposeYAML), 0o640); err != nil {
		return DeployStackResult{}, err
	}

	overridePath := filepath.Join(dir, "compose.pierward.yaml")
	if strings.TrimSpace(req.OverrideYAML) != "" {
		if err := os.WriteFile(overridePath, []byte(req.OverrideYAML), 0o640); err != nil {
			return DeployStackResult{}, err
		}
	} else {
		_ = os.Remove(overridePath)
	}

	envPath := filepath.Join(dir, ".env")
	if req.EnvContent != "" {
		if err := os.WriteFile(envPath, []byte(req.EnvContent), 0o600); err != nil {
			return DeployStackResult{}, err
		}
	} else {
		_ = os.Remove(envPath)
	}

	var combined bytes.Buffer
	if req.PullBeforeUp {
		out, err := a.runCompose(ctx, dir, a.composeArgs(dir, "pull")...)
		combined.WriteString(out)
		if err != nil {
			return DeployStackResult{StackName: req.StackName, Output: combined.String()}, err
		}
	}
	out, err := a.runCompose(ctx, dir, a.composeArgs(dir, "up", "-d", "--remove-orphans")...)
	combined.WriteString(out)
	if err != nil {
		return DeployStackResult{StackName: req.StackName, Output: combined.String()}, err
	}
	return DeployStackResult{
		StackName:  req.StackName,
		Output:     combined.String(),
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func (a *LocalAdapter) StopStack(ctx context.Context, stackName string, timeout time.Duration) error {
	dir, err := a.stackDir(stackName)
	if err != nil {
		return err
	}
	extra := []string{"stop"}
	if timeout > 0 {
		extra = append(extra, "-t", fmt.Sprintf("%d", int(timeout.Seconds())))
	}
	_, err = a.runCompose(ctx, dir, a.composeArgs(dir, extra...)...)
	return err
}

func (a *LocalAdapter) RemoveStack(ctx context.Context, stackName string, removeVolumes bool) error {
	dir, err := a.stackDir(stackName)
	if err != nil {
		return err
	}
	extra := []string{"down"}
	if removeVolumes {
		extra = append(extra, "-v")
	}
	_, err = a.runCompose(ctx, dir, a.composeArgs(dir, extra...)...)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func (a *LocalAdapter) ListContainers(ctx context.Context, stackFilter string) ([]ContainerInfo, error) {
	all, err := a.client.ListContainers(ctx, true)
	if err != nil {
		return nil, err
	}
	if stackFilter == "" {
		return all, nil
	}
	filtered := make([]ContainerInfo, 0)
	for _, c := range all {
		if c.Stack == stackFilter {
			filtered = append(filtered, c)
		}
	}
	return filtered, nil
}

func (a *LocalAdapter) InspectContainer(ctx context.Context, containerID string) (ContainerInspect, error) {
	return a.client.InspectContainer(ctx, containerID)
}

func (a *LocalAdapter) ContainerAction(ctx context.Context, containerID string, action ContainerAction) error {
	return a.client.ContainerAction(ctx, containerID, action)
}

func (a *LocalAdapter) Exec(_ context.Context, _ ExecRequest) (ExecResult, error) {
	return ExecResult{}, errors.New("exec not implemented in phase 1")
}

func (a *LocalAdapter) StreamLogs(ctx context.Context, req LogStreamRequest) (io.ReadCloser, error) {
	return a.client.StreamLogs(ctx, req)
}

func (a *LocalAdapter) ContainerStats(_ context.Context, _ string) (ContainerStatsSample, error) {
	return ContainerStatsSample{}, errors.New("stats not implemented in phase 1")
}

func (a *LocalAdapter) ListVolumes(ctx context.Context, _ string) ([]VolumeInfo, error) {
	return a.client.ListVolumes(ctx)
}

func (a *LocalAdapter) ListImages(ctx context.Context) ([]ImageInfo, error) {
	return a.client.ListImages(ctx)
}

func (a *LocalAdapter) PullImage(_ context.Context, _ string, _ *RegistryAuth) error {
	return errors.New("pull image not implemented in phase 1")
}

func (a *LocalAdapter) LoadImage(ctx context.Context, archive io.Reader) (ImageLoadResult, error) {
	return a.client.LoadImage(ctx, archive)
}

func (a *LocalAdapter) RemoveImage(ctx context.Context, imageID string, force bool) error {
	return a.client.RemoveImage(ctx, imageID, force)
}

func (a *LocalAdapter) UsedHostPorts(ctx context.Context) ([]HostPortBinding, error) {
	containers, err := a.client.ListContainers(ctx, false)
	if err != nil {
		return nil, err
	}
	var ports []HostPortBinding
	for _, c := range containers {
		ports = append(ports, c.Ports...)
	}
	return ports, nil
}

func (a *LocalAdapter) ListNetworks(ctx context.Context) ([]NetworkInfo, error) {
	return a.client.ListNetworks(ctx)
}

func (a *LocalAdapter) EnsureNetwork(ctx context.Context, spec NetworkSpec) error {
	if (spec.Driver == "macvlan" || spec.Driver == "ipvlan") && a.rootless {
		return fmt.Errorf("driver %s requires rootful runtime", spec.Driver)
	}
	existing, err := a.client.ListNetworks(ctx)
	if err != nil {
		return err
	}
	for _, n := range existing {
		if n.Name == spec.Name {
			return nil
		}
	}
	return a.client.CreateNetwork(ctx, spec)
}

func (a *LocalAdapter) RemoveNetwork(ctx context.Context, networkName string) error {
	return a.client.RemoveNetwork(ctx, networkName)
}

func (a *LocalAdapter) ListHostInterfaces(_ context.Context) ([]HostInterface, error) {
	return listHostInterfaces()
}

func (a *LocalAdapter) RenderEffectiveCompose(ctx context.Context, stackName string) (string, error) {
	dir, err := a.stackDir(stackName)
	if err != nil {
		return "", err
	}
	return a.runCompose(ctx, dir, a.composeArgs(dir, "config")...)
}

func listHostInterfaces() ([]HostInterface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]HostInterface, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if strings.HasPrefix(iface.Name, "veth") || strings.HasPrefix(iface.Name, "br-") || strings.HasPrefix(iface.Name, "docker") {
			continue
		}
		addrs, _ := iface.Addrs()
		addrStrings := make([]string, 0, len(addrs))
		for _, ad := range addrs {
			addrStrings = append(addrStrings, ad.String())
		}
		out = append(out, HostInterface{
			Name:      iface.Name,
			MAC:       iface.HardwareAddr.String(),
			Addresses: addrStrings,
			Up:        iface.Flags&net.FlagUp != 0,
		})
	}
	return out, nil
}
