package runtime

import (
	"bufio"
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
	"sync"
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
	if ei, err := a.client.Info(ctx); err == nil {
		info.Hostname = strings.TrimSpace(ei.Name)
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
	return a.runComposeStream(ctx, dir, nil, args...)
}

func splitComposeLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (a *LocalAdapter) runComposeStream(ctx context.Context, dir string, onLine func(string), args ...string) (string, error) {
	effectiveArgs := make([]string, 0, len(args)+2)
	if a.kind == RuntimeDocker && len(args) > 0 && args[0] == a.composeSub {
		effectiveArgs = append(effectiveArgs, args[0], "--progress", "plain")
		effectiveArgs = append(effectiveArgs, args[1:]...)
	} else {
		effectiveArgs = append(effectiveArgs, args...)
	}

	cmd := exec.CommandContext(ctx, a.composeBin, effectiveArgs...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "DOCKER_HOST=unix://"+a.socketPath, "COMPOSE_ANSI=never")

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	var out bytes.Buffer
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 16*1024), 512*1024)
		scanner.Split(splitComposeLines)
		for scanner.Scan() {
			line := strings.TrimRight(scanner.Text(), " \t\r\n")
			if strings.TrimSpace(line) == "" {
				continue
			}
			out.WriteString(line)
			out.WriteByte('\n')
			if onLine != nil {
				onLine(line)
			}
		}
	}()

	err := cmd.Run()
	_ = pw.Close()
	<-doneCh
	_ = pr.Close()

	if err != nil {
		return out.String(), fmt.Errorf("%s %s failed: %w: %s", a.composeBin, strings.Join(effectiveArgs, " "), err, strings.TrimSpace(out.String()))
	}
	return out.String(), nil
}

func normalizeComposeProject(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func containerMatchesStack(c ContainerInfo, stackName, stacksDir string) bool {
	if stackName == "" {
		return false
	}
	if c.Stack == stackName || strings.EqualFold(c.Stack, stackName) {
		return true
	}
	if normStack := normalizeComposeProject(stackName); normStack != "" {
		if normC := normalizeComposeProject(c.Stack); normC != "" && normC == normStack {
			return true
		}
	}
	if c.WorkingDir != "" && stacksDir != "" {
		expectedDir := filepath.Clean(filepath.Join(stacksDir, stackName))
		if filepath.Clean(c.WorkingDir) == expectedDir {
			return true
		}
	}
	return false
}

func (a *LocalAdapter) ListStacks(ctx context.Context) ([]StackSummary, error) {
	entries, err := os.ReadDir(a.stacksDir)
	if err != nil {
		return nil, err
	}
	containers, _ := a.client.ListContainers(ctx, true)

	out := make([]StackSummary, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(a.stacksDir, entry.Name())
		if _, err := os.Stat(filepath.Join(dir, "compose.yaml")); err != nil {
			continue
		}
		var cs []ContainerInfo
		for _, c := range containers {
			if containerMatchesStack(c, entry.Name(), a.stacksDir) {
				cs = append(cs, c)
			}
		}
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
	return a.DeployStackStream(ctx, req, nil)
}

func (a *LocalAdapter) DeployStackStream(ctx context.Context, req DeployStackRequest, onLine func(string)) (DeployStackResult, error) {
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
		out, err := a.runComposeStream(ctx, dir, onLine, a.composeArgs(dir, "pull")...)
		combined.WriteString(out)
		if err != nil {
			return DeployStackResult{StackName: req.StackName, Output: combined.String()}, err
		}
	}
	out, err := a.runComposeStream(ctx, dir, onLine, a.composeArgs(dir, "up", "-d", "--remove-orphans")...)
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
	return a.StopStackStream(ctx, stackName, timeout, nil)
}

func (a *LocalAdapter) StopStackStream(ctx context.Context, stackName string, timeout time.Duration, onLine func(string)) error {
	dir, err := a.stackDir(stackName)
	if err != nil {
		return err
	}
	extra := []string{"stop"}
	if timeout > 0 {
		extra = append(extra, "-t", fmt.Sprintf("%d", int(timeout.Seconds())))
	}
	_, err = a.runComposeStream(ctx, dir, onLine, a.composeArgs(dir, extra...)...)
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
		if containerMatchesStack(c, stackFilter, a.stacksDir) {
			filtered = append(filtered, c)
		}
	}
	return filtered, nil
}

func (a *LocalAdapter) InspectContainer(ctx context.Context, containerID string) (ContainerInspect, error) {
	res, err := a.client.InspectContainer(ctx, containerID)
	if err != nil {
		return ContainerInspect{}, err
	}
	imgRef := res.ImageID
	if imgRef == "" {
		imgRef = res.Image
	}
	if imgRef != "" {
		if imgEnv, repoDigests, iErr := a.client.InspectImage(ctx, imgRef); iErr == nil {
			res.ImageEnv = imgEnv
			if len(res.RepoDigests) == 0 {
				res.RepoDigests = repoDigests
			}
		}
	}
	return res, nil
}

func (a *LocalAdapter) RenameContainer(ctx context.Context, containerID, newName string) error {
	return a.client.RenameContainer(ctx, containerID, newName)
}

func (a *LocalAdapter) RemoveContainer(ctx context.Context, containerID string, force bool) error {
	return a.client.RemoveContainer(ctx, containerID, force)
}

func (a *LocalAdapter) ContainerAction(ctx context.Context, containerID string, action ContainerAction) error {
	return a.client.ContainerAction(ctx, containerID, action)
}

func (a *LocalAdapter) Exec(_ context.Context, _ ExecRequest) (ExecResult, error) {
	return ExecResult{}, errors.New("exec not implemented in phase 1")
}

func (a *LocalAdapter) ExecInteractive(ctx context.Context, containerID string, cmd []string, rows, cols int) (ExecSession, error) {
	return a.client.ExecInteractive(ctx, containerID, cmd, rows, cols)
}

func (a *LocalAdapter) StreamLogs(ctx context.Context, req LogStreamRequest) (io.ReadCloser, error) {
	return a.client.StreamLogs(ctx, req)
}

func (a *LocalAdapter) ContainerStats(ctx context.Context, containerID string) (ContainerStatsSample, error) {
	return a.client.ContainerStats(ctx, containerID)
}

func (a *LocalAdapter) ListVolumes(ctx context.Context, stackFilter string) ([]VolumeInfo, error) {
	vols, err := a.client.ListVolumes(ctx)
	if err != nil {
		return nil, err
	}

	usedBy := make(map[string][]string)
	volStack := make(map[string]string)
	if containers, cErr := a.client.ListContainers(ctx, true); cErr == nil {
		for _, c := range containers {
			ins, iErr := a.client.InspectContainer(ctx, c.ID)
			if iErr != nil {
				continue
			}
			for _, m := range ins.Mounts {
				if m.Type == "volume" && strings.TrimSpace(m.Name) != "" {
					usedBy[m.Name] = append(usedBy[m.Name], c.Name)
					if volStack[m.Name] == "" && c.Stack != "" {
						volStack[m.Name] = c.Stack
					}
				}
			}
		}
	}

	normalizedFilter := normalizeComposeProject(stackFilter)
	out := make([]VolumeInfo, 0, len(vols))
	for _, v := range vols {
		if cs := usedBy[v.Name]; len(cs) > 0 {
			sort.Strings(cs)
			v.InUse = true
			v.Containers = cs
		}
		if v.Stack == "" {
			v.Stack = volStack[v.Name]
		}
		if stackFilter != "" && !strings.EqualFold(v.Stack, stackFilter) && (normalizedFilter == "" || !strings.EqualFold(v.Stack, normalizedFilter)) {
			continue
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (a *LocalAdapter) CreateVolume(ctx context.Context, spec VolumeCreateSpec) (VolumeInfo, error) {
	spec.Name = strings.TrimSpace(spec.Name)
	if spec.Name == "" {
		return VolumeInfo{}, errors.New("volume name is required")
	}
	return a.client.CreateVolume(ctx, spec)
}

func (a *LocalAdapter) RemoveVolume(ctx context.Context, name string, force bool) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("volume name is required")
	}
	return a.client.RemoveVolume(ctx, name, force)
}

func (a *LocalAdapter) PruneVolumes(ctx context.Context) (VolumePruneResult, error) {
	return a.client.PruneVolumes(ctx)
}

func (a *LocalAdapter) ArchiveVolume(ctx context.Context, volumeName, helperImage string) (io.ReadCloser, error) {
	vol := strings.TrimSpace(volumeName)
	if vol == "" || strings.ContainsAny(vol, `/\:`+" \t\r\n\x00") || strings.Contains(vol, "..") {
		return nil, fmt.Errorf("invalid volume name %q", volumeName)
	}

	img := strings.TrimSpace(helperImage)
	if img == "" {
		img = a.pickHelperImage(ctx)
	}

	cmd := exec.CommandContext(ctx, a.composeBin,
		"run", "--rm", "-i",
		"-v", vol+":/volume:ro",
		"--entrypoint", "tar",
		img,
		"-cf", "-", "-C", "/volume", ".",
	)
	cmd.Env = append(os.Environ(), "DOCKER_HOST=unix://"+a.socketPath)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("archive volume %q stdout pipe: %w", vol, err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start archive helper for volume %q: %w", vol, err)
	}

	return &cmdTarStream{
		rc:         stdout,
		cmd:        cmd,
		stderr:     &stderr,
		volumeName: vol,
	}, nil
}

// RunVolumeShell executes a shell command inside a helper container mounted to volumeName at /volume.
func (a *LocalAdapter) RunVolumeShell(ctx context.Context, volumeName, helperImage, script string, stdin io.Reader, args ...string) ([]byte, error) {
	vol := strings.TrimSpace(volumeName)
	if vol == "" || strings.ContainsAny(vol, `/\:`+" \t\r\n\x00") || strings.Contains(vol, "..") {
		return nil, fmt.Errorf("invalid volume name %q", volumeName)
	}
	img := strings.TrimSpace(helperImage)
	if img == "" {
		img = a.pickHelperImage(ctx)
	}
	cmdArgs := []string{
		"run", "--rm", "-i",
		"-v", vol + ":/volume",
		"--entrypoint", "sh",
		img,
		"-c", script, "--",
	}
	cmdArgs = append(cmdArgs, args...)
	cmd := exec.CommandContext(ctx, a.composeBin, cmdArgs...)
	cmd.Env = append(os.Environ(), "DOCKER_HOST=unix://"+a.socketPath)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("volume shell (%s): %w: %s", vol, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func (a *LocalAdapter) pickHelperImage(ctx context.Context) string {
	imgs, err := a.client.ListImages(ctx)
	if err == nil {
		for _, keyword := range []string{"pierward-agent", "alpine", "busybox"} {
			for _, im := range imgs {
				for _, tag := range im.RepoTags {
					if strings.Contains(strings.ToLower(tag), keyword) && !strings.HasSuffix(tag, ":<none>") {
						return tag
					}
				}
			}
		}
	}
	return "alpine:3.21"
}

type cmdTarStream struct {
	rc         io.ReadCloser
	cmd        *exec.Cmd
	stderr     *bytes.Buffer
	volumeName string
	waitOnce   sync.Once
	waitErr    error
}

func (s *cmdTarStream) wait() error {
	s.waitOnce.Do(func() {
		s.waitErr = s.cmd.Wait()
	})
	return s.waitErr
}

func (s *cmdTarStream) Read(p []byte) (int, error) {
	n, err := s.rc.Read(p)
	if err == io.EOF {
		if wErr := s.wait(); wErr != nil {
			msg := strings.TrimSpace(s.stderr.String())
			if msg != "" {
				return n, fmt.Errorf("archive volume %q: %w: %s", s.volumeName, wErr, msg)
			}
			return n, fmt.Errorf("archive volume %q: %w", s.volumeName, wErr)
		}
	}
	return n, err
}

func (s *cmdTarStream) Close() error {
	closeErr := s.rc.Close()
	_ = s.wait()
	return closeErr
}

func (a *LocalAdapter) ListImages(ctx context.Context) ([]ImageInfo, error) {
	return a.client.ListImages(ctx)
}

func (a *LocalAdapter) PullImage(ctx context.Context, imageRef string, auth *RegistryAuth) error {
	return a.client.PullImage(ctx, imageRef, auth)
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
