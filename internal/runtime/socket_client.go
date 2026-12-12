package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SocketClient speaks the Docker-compatible Engine HTTP API over a Unix domain socket.
type SocketClient struct {
	socketPath string
	httpClient *http.Client
}

func NewSocketClient(socketPath string) *SocketClient {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &SocketClient{
		socketPath: socketPath,
		httpClient: &http.Client{Transport: tr},
	}
}

func (c *SocketClient) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request body: %w", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.httpClient.Do(req)
}

func (c *SocketClient) doJSON(ctx context.Context, method, path string, body any, dst any) error {
	resp, err := c.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("engine api %s %s failed (%d): %s", method, path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if dst != nil {
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			return fmt.Errorf("decode engine response %s: %w", path, err)
		}
	}
	return nil
}

type engineVersionResp struct {
	Version string `json:"Version"`
	Os      string `json:"Os"`
	Arch    string `json:"Arch"`
}

func (c *SocketClient) Version(ctx context.Context) (engineVersionResp, error) {
	var res engineVersionResp
	err := c.doJSON(ctx, http.MethodGet, "/version", nil, &res)
	return res, err
}

type engineInfoResp struct {
	Name string `json:"Name"`
}

func (c *SocketClient) Info(ctx context.Context) (engineInfoResp, error) {
	var res engineInfoResp
	err := c.doJSON(ctx, http.MethodGet, "/info", nil, &res)
	return res, err
}

type engineContainer struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
	Ports  []struct {
		IP          string `json:"IP"`
		PrivatePort int    `json:"PrivatePort"`
		PublicPort  int    `json:"PublicPort"`
		Type        string `json:"Type"`
	} `json:"Ports"`
}

func (c *SocketClient) ListContainers(ctx context.Context, all bool) ([]ContainerInfo, error) {
	path := "/containers/json"
	if all {
		path += "?all=1"
	}
	var raw []engineContainer
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]ContainerInfo, 0, len(raw))
	for _, rc := range raw {
		name := ""
		if len(rc.Names) > 0 {
			name = strings.TrimPrefix(rc.Names[0], "/")
		}
		stack := rc.Labels["com.docker.compose.project"]
		if stack == "" {
			stack = rc.Labels["io.podman.compose.project"]
		}
		service := rc.Labels["com.docker.compose.service"]
		if service == "" {
			service = rc.Labels["io.podman.compose.service"]
		}
		workingDir := rc.Labels["com.docker.compose.project.working_dir"]
		if workingDir == "" {
			workingDir = rc.Labels["io.podman.compose.project.working_dir"]
		}
		configFiles := rc.Labels["com.docker.compose.project.config_files"]
		if configFiles == "" {
			configFiles = rc.Labels["io.podman.compose.project.config_files"]
		}
		envFile := rc.Labels["com.docker.compose.project.environment_file"]
		if envFile == "" {
			envFile = rc.Labels["io.podman.compose.project.environment_file"]
		}
		ports := make([]HostPortBinding, 0, len(rc.Ports))
		for _, p := range rc.Ports {
			if p.PublicPort > 0 {
				ports = append(ports, HostPortBinding{
					Protocol:      p.Type,
					HostIP:        p.IP,
					HostPort:      p.PublicPort,
					ContainerPort: p.PrivatePort,
					ContainerName: name,
				})
			}
		}
		out = append(out, ContainerInfo{
			ID:          rc.ID,
			Name:        name,
			Image:       rc.Image,
			Stack:       stack,
			Service:     service,
			WorkingDir:  workingDir,
			ConfigFiles: configFiles,
			EnvFile:     envFile,
			State:       strings.ToLower(rc.State),
			Status:      rc.Status,
			Ports:       ports,
		})
	}
	return out, nil
}

type engineInspectResp struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Image  string `json:"Image"`
	Config struct {
		Hostname    string            `json:"Hostname"`
		User        string            `json:"User"`
		Tty         bool              `json:"Tty"`
		OpenStdin   bool              `json:"OpenStdin"`
		Env         []string          `json:"Env"`
		Cmd         []string          `json:"Cmd"`
		Image       string            `json:"Image"`
		WorkingDir  string            `json:"WorkingDir"`
		Entrypoint  []string          `json:"Entrypoint"`
		Labels      map[string]string `json:"Labels"`
		StopSignal  string            `json:"StopSignal"`
		Healthcheck *struct {
			Test        []string `json:"Test"`
			Interval    int64    `json:"Interval"`
			Timeout     int64    `json:"Timeout"`
			StartPeriod int64    `json:"StartPeriod"`
			Retries     int      `json:"Retries"`
		} `json:"Healthcheck"`
	} `json:"Config"`
	HostConfig struct {
		NetworkMode   string `json:"NetworkMode"`
		RestartPolicy struct {
			Name              string `json:"Name"`
			MaximumRetryCount int    `json:"MaximumRetryCount"`
		} `json:"RestartPolicy"`
		Privileged  bool              `json:"Privileged"`
		CapAdd      []string          `json:"CapAdd"`
		CapDrop     []string          `json:"CapDrop"`
		ExtraHosts  []string          `json:"ExtraHosts"`
		DNS         []string          `json:"Dns"`
		ShmSize     int64             `json:"ShmSize"`
		Memory      int64             `json:"Memory"`
		NanoCPUs    int64             `json:"NanoCpus"`
		SecurityOpt []string          `json:"SecurityOpt"`
		Sysctls     map[string]string `json:"Sysctls"`
		Tmpfs       map[string]string `json:"Tmpfs"`
		Devices     []struct {
			PathOnHost        string `json:"PathOnHost"`
			PathInContainer   string `json:"PathInContainer"`
			CgroupPermissions string `json:"CgroupPermissions"`
		} `json:"Devices"`
		LogConfig struct {
			Type   string            `json:"Type"`
			Config map[string]string `json:"Config"`
		} `json:"LogConfig"`
		PortBindings map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"PortBindings"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]struct {
			NetworkID  string   `json:"NetworkID"`
			IPAddress  string   `json:"IPAddress"`
			Gateway    string   `json:"Gateway"`
			MacAddress string   `json:"MacAddress"`
			Aliases    []string `json:"Aliases"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
	State struct {
		Status string `json:"Status"`
		Health *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
}

func (c *SocketClient) InspectContainer(ctx context.Context, id string) (ContainerInspect, error) {
	var raw engineInspectResp
	if err := c.doJSON(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, &raw); err != nil {
		return ContainerInspect{}, err
	}
	name := strings.TrimPrefix(raw.Name, "/")
	health := "none"
	if raw.State.Health != nil && raw.State.Health.Status != "" {
		health = strings.ToLower(raw.State.Health.Status)
	}
	mounts := make([]MountInfo, 0, len(raw.Mounts))
	for _, m := range raw.Mounts {
		mounts = append(mounts, MountInfo{
			Type:        m.Type,
			Name:        m.Name,
			Source:      m.Source,
			Destination: m.Destination,
			RW:          m.RW,
		})
	}
	var ports []HostPortBinding
	for containerPortProto, bindings := range raw.HostConfig.PortBindings {
		parts := strings.SplitN(containerPortProto, "/", 2)
		cPort, _ := strconv.Atoi(parts[0])
		proto := "tcp"
		if len(parts) == 2 && parts[1] != "" {
			proto = parts[1]
		}
		for _, b := range bindings {
			hPort, _ := strconv.Atoi(b.HostPort)
			if hPort > 0 || cPort > 0 {
				ports = append(ports, HostPortBinding{
					Protocol:      proto,
					HostIP:        b.HostIP,
					HostPort:      hPort,
					ContainerPort: cPort,
					ContainerName: name,
				})
			}
		}
	}
	sort.Slice(ports, func(i, j int) bool {
		if ports[i].HostPort != ports[j].HostPort {
			return ports[i].HostPort < ports[j].HostPort
		}
		if ports[i].ContainerPort != ports[j].ContainerPort {
			return ports[i].ContainerPort < ports[j].ContainerPort
		}
		return ports[i].Protocol < ports[j].Protocol
	})

	var networks map[string]ContainerNetworkEndpoint
	if len(raw.NetworkSettings.Networks) > 0 {
		networks = make(map[string]ContainerNetworkEndpoint, len(raw.NetworkSettings.Networks))
		for netName, ep := range raw.NetworkSettings.Networks {
			networks[netName] = ContainerNetworkEndpoint{
				NetworkID:  ep.NetworkID,
				IPAddress:  ep.IPAddress,
				Gateway:    ep.Gateway,
				MacAddress: ep.MacAddress,
				Aliases:    ep.Aliases,
			}
		}
	}

	var devices []DeviceMapping
	for _, d := range raw.HostConfig.Devices {
		devices = append(devices, DeviceMapping{
			PathOnHost:        d.PathOnHost,
			PathInContainer:   d.PathInContainer,
			CgroupPermissions: d.CgroupPermissions,
		})
	}

	var hc *HealthcheckConfig
	if raw.Config.Healthcheck != nil && len(raw.Config.Healthcheck.Test) > 0 {
		hc = &HealthcheckConfig{
			Test:          raw.Config.Healthcheck.Test,
			IntervalNs:    raw.Config.Healthcheck.Interval,
			TimeoutNs:     raw.Config.Healthcheck.Timeout,
			StartPeriodNs: raw.Config.Healthcheck.StartPeriod,
			Retries:       raw.Config.Healthcheck.Retries,
		}
	}

	labels := raw.Config.Labels
	composeProject := labels["com.docker.compose.project"]
	if composeProject == "" {
		composeProject = labels["io.podman.compose.project"]
	}
	composeService := labels["com.docker.compose.service"]
	if composeService == "" {
		composeService = labels["io.podman.compose.service"]
	}
	composeWorkingDir := labels["com.docker.compose.project.working_dir"]
	if composeWorkingDir == "" {
		composeWorkingDir = labels["io.podman.compose.project.working_dir"]
	}
	composeConfigFiles := labels["com.docker.compose.project.config_files"]
	if composeConfigFiles == "" {
		composeConfigFiles = labels["io.podman.compose.project.config_files"]
	}
	composeEnvFile := labels["com.docker.compose.project.environment_file"]
	if composeEnvFile == "" {
		composeEnvFile = labels["io.podman.compose.project.environment_file"]
	}

	return ContainerInspect{
		ID:                 raw.ID,
		Name:               name,
		Image:              raw.Config.Image,
		ImageID:            raw.Image,
		State:              strings.ToLower(raw.State.Status),
		HealthStatus:       health,
		Mounts:             mounts,
		Labels:             labels,
		Env:                raw.Config.Env,
		Cmd:                raw.Config.Cmd,
		Entrypoint:         raw.Config.Entrypoint,
		WorkingDir:         raw.Config.WorkingDir,
		User:               raw.Config.User,
		Hostname:           raw.Config.Hostname,
		Tty:                raw.Config.Tty,
		OpenStdin:          raw.Config.OpenStdin,
		StopSignal:         raw.Config.StopSignal,
		RestartPolicy:      raw.HostConfig.RestartPolicy.Name,
		RestartMaxRetry:    raw.HostConfig.RestartPolicy.MaximumRetryCount,
		NetworkMode:        raw.HostConfig.NetworkMode,
		Ports:              ports,
		Networks:           networks,
		ExtraHosts:         raw.HostConfig.ExtraHosts,
		DNS:                raw.HostConfig.DNS,
		Devices:            devices,
		CapAdd:             raw.HostConfig.CapAdd,
		CapDrop:            raw.HostConfig.CapDrop,
		Privileged:         raw.HostConfig.Privileged,
		ShmSize:            raw.HostConfig.ShmSize,
		MemoryBytes:        raw.HostConfig.Memory,
		NanoCPUs:           raw.HostConfig.NanoCPUs,
		Tmpfs:              raw.HostConfig.Tmpfs,
		Healthcheck:        hc,
		LogDriver:          raw.HostConfig.LogConfig.Type,
		LogOpts:            raw.HostConfig.LogConfig.Config,
		SecurityOpt:        raw.HostConfig.SecurityOpt,
		Sysctls:            raw.HostConfig.Sysctls,
		ComposeProject:     composeProject,
		ComposeService:     composeService,
		ComposeWorkingDir:  composeWorkingDir,
		ComposeConfigFiles: composeConfigFiles,
		ComposeEnvFile:     composeEnvFile,
	}, nil
}

type engineImageInspectResp struct {
	RepoDigests []string `json:"RepoDigests"`
	Config      struct {
		Env []string `json:"Env"`
	} `json:"Config"`
}

func (c *SocketClient) InspectImage(ctx context.Context, imageIDOrRef string) ([]string, []string, error) {
	if strings.TrimSpace(imageIDOrRef) == "" {
		return nil, nil, errors.New("empty image reference")
	}
	var raw engineImageInspectResp
	if err := c.doJSON(ctx, http.MethodGet, "/images/"+url.PathEscape(imageIDOrRef)+"/json", nil, &raw); err != nil {
		return nil, nil, err
	}
	return raw.Config.Env, raw.RepoDigests, nil
}

func (c *SocketClient) RenameContainer(ctx context.Context, id, newName string) error {
	if strings.TrimSpace(newName) == "" {
		return errors.New("new container name is required")
	}
	endpoint := fmt.Sprintf("/containers/%s/rename?name=%s", url.PathEscape(id), url.QueryEscape(newName))
	return c.doJSON(ctx, http.MethodPost, endpoint, nil, nil)
}

func (c *SocketClient) RemoveContainer(ctx context.Context, id string, force bool) error {
	endpoint := fmt.Sprintf("/containers/%s", url.PathEscape(id))
	if force {
		endpoint += "?force=1"
	}
	return c.doJSON(ctx, http.MethodDelete, endpoint, nil, nil)
}

func (c *SocketClient) ContainerAction(ctx context.Context, id string, action ContainerAction) error {
	var endpoint string
	switch action {
	case ActionStart, ActionStop, ActionRestart, ActionPause, ActionUnpause:
		endpoint = fmt.Sprintf("/containers/%s/%s", url.PathEscape(id), string(action))
	default:
		return fmt.Errorf("unsupported container action %q", action)
	}
	return c.doJSON(ctx, http.MethodPost, endpoint, nil, nil)
}

func (c *SocketClient) StreamLogs(ctx context.Context, req LogStreamRequest) (io.ReadCloser, error) {
	q := url.Values{}
	q.Set("stdout", "1")
	q.Set("stderr", "1")
	if req.Follow {
		q.Set("follow", "1")
	}
	if req.Timestamps {
		q.Set("timestamps", "1")
	}
	if req.Tail > 0 {
		q.Set("tail", fmt.Sprintf("%d", req.Tail))
	}
	if req.Since != "" {
		q.Set("since", req.Since)
	}
	path := fmt.Sprintf("/containers/%s/logs?%s", url.PathEscape(req.ContainerID), q.Encode())
	resp, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		resp.Body.Close()
		return nil, fmt.Errorf("logs stream failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return resp.Body, nil
}

type engineVolumeItem struct {
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	Mountpoint string            `json:"Mountpoint"`
	CreatedAt  string            `json:"CreatedAt"`
	Labels     map[string]string `json:"Labels"`
}

type engineVolumeResp struct {
	Volumes []engineVolumeItem `json:"Volumes"`
}

func (c *SocketClient) ListVolumes(ctx context.Context) ([]VolumeInfo, error) {
	var raw engineVolumeResp
	if err := c.doJSON(ctx, http.MethodGet, "/volumes", nil, &raw); err != nil {
		return nil, err
	}
	out := make([]VolumeInfo, 0, len(raw.Volumes))
	for _, v := range raw.Volumes {
		stack := ""
		if v.Labels != nil {
			stack = strings.TrimSpace(v.Labels["com.docker.compose.project"])
		}
		out = append(out, VolumeInfo{
			Name:       v.Name,
			Driver:     v.Driver,
			Mountpoint: v.Mountpoint,
			CreatedAt:  v.CreatedAt,
			Stack:      stack,
			Labels:     v.Labels,
		})
	}
	return out, nil
}

func (c *SocketClient) CreateVolume(ctx context.Context, spec VolumeCreateSpec) (VolumeInfo, error) {
	body := map[string]any{
		"Name": spec.Name,
	}
	if strings.TrimSpace(spec.Driver) != "" {
		body["Driver"] = strings.TrimSpace(spec.Driver)
	}
	if len(spec.DriverOpts) > 0 {
		body["DriverOpts"] = spec.DriverOpts
	}
	if len(spec.Labels) > 0 {
		body["Labels"] = spec.Labels
	}
	var raw engineVolumeItem
	if err := c.doJSON(ctx, http.MethodPost, "/volumes/create", body, &raw); err != nil {
		return VolumeInfo{}, err
	}
	stack := ""
	if raw.Labels != nil {
		stack = strings.TrimSpace(raw.Labels["com.docker.compose.project"])
	}
	return VolumeInfo{
		Name:       raw.Name,
		Driver:     raw.Driver,
		Mountpoint: raw.Mountpoint,
		CreatedAt:  raw.CreatedAt,
		Stack:      stack,
		Labels:     raw.Labels,
	}, nil
}

func (c *SocketClient) RemoveVolume(ctx context.Context, name string, force bool) error {
	path := "/volumes/" + url.PathEscape(name)
	if force {
		path += "?force=true"
	}
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

func (c *SocketClient) PruneVolumes(ctx context.Context) (VolumePruneResult, error) {
	var raw struct {
		VolumesDeleted []string `json:"VolumesDeleted"`
		SpaceReclaimed int64    `json:"SpaceReclaimed"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/volumes/prune", nil, &raw); err != nil {
		return VolumePruneResult{}, err
	}
	deleted := raw.VolumesDeleted
	if deleted == nil {
		deleted = []string{}
	}
	return VolumePruneResult{
		VolumesDeleted: deleted,
		SpaceReclaimed: raw.SpaceReclaimed,
	}, nil
}

type engineNetwork struct {
	ID       string `json:"Id"`
	Name     string `json:"Name"`
	Driver   string `json:"Driver"`
	Internal bool   `json:"Internal"`
	IPAM     struct {
		Config []struct {
			Subnet  string `json:"Subnet"`
			Gateway string `json:"Gateway"`
		} `json:"Config"`
	} `json:"IPAM"`
}

func (c *SocketClient) ListNetworks(ctx context.Context) ([]NetworkInfo, error) {
	var raw []engineNetwork
	if err := c.doJSON(ctx, http.MethodGet, "/networks", nil, &raw); err != nil {
		return nil, err
	}
	out := make([]NetworkInfo, 0, len(raw))
	for _, n := range raw {
		ni := NetworkInfo{
			ID:       n.ID,
			Name:     n.Name,
			Driver:   n.Driver,
			Internal: n.Internal,
		}
		if len(n.IPAM.Config) > 0 {
			ni.Subnet = n.IPAM.Config[0].Subnet
			ni.Gateway = n.IPAM.Config[0].Gateway
		}
		out = append(out, ni)
	}
	return out, nil
}

func (c *SocketClient) CreateNetwork(ctx context.Context, spec NetworkSpec) error {
	ipamCfg := map[string]any{
		"Subnet": spec.Subnet,
	}
	if spec.Gateway != "" {
		ipamCfg["Gateway"] = spec.Gateway
	}
	if spec.IPRange != "" {
		ipamCfg["IPRange"] = spec.IPRange
	}

	opts := map[string]string{}
	if spec.ParentInterface != "" {
		parent := spec.ParentInterface
		if spec.VLANID > 0 {
			parent = fmt.Sprintf("%s.%d", parent, spec.VLANID)
		}
		opts["parent"] = parent
	}
	if spec.Driver == "ipvlan" && spec.IPvLANMode != "" {
		opts["ipvlan_mode"] = spec.IPvLANMode
	}

	body := map[string]any{
		"Name":           spec.Name,
		"Driver":         spec.Driver,
		"CheckDuplicate": true,
		"Internal":       spec.Internal,
		"Options":        opts,
		"IPAM": map[string]any{
			"Driver": "default",
			"Config": []any{ipamCfg},
		},
	}
	return c.doJSON(ctx, http.MethodPost, "/networks/create", body, nil)
}

func (c *SocketClient) RemoveNetwork(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodDelete, "/networks/"+url.PathEscape(name), nil, nil)
}

type engineImageResp struct {
	ID          string   `json:"Id"`
	RepoTags    []string `json:"RepoTags"`
	RepoDigests []string `json:"RepoDigests"`
	Size        int64    `json:"Size"`
	Created     int64    `json:"Created"`
}

func (c *SocketClient) ListImages(ctx context.Context) ([]ImageInfo, error) {
	var raw []engineImageResp
	if err := c.doJSON(ctx, http.MethodGet, "/images/json", nil, &raw); err != nil {
		return nil, err
	}
	out := make([]ImageInfo, 0, len(raw))
	for _, img := range raw {
		out = append(out, ImageInfo{
			ID:          img.ID,
			RepoTags:    img.RepoTags,
			RepoDigests: img.RepoDigests,
			Size:        img.Size,
			Created:     img.Created,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created != out[j].Created {
			return out[i].Created > out[j].Created
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (cr *countingReader) Read(p []byte) (int, error) {
	n, err := cr.r.Read(p)
	cr.n += int64(n)
	return n, err
}

func (c *SocketClient) LoadImage(ctx context.Context, archive io.Reader) (ImageLoadResult, error) {
	started := time.Now()
	if archive == nil {
		return ImageLoadResult{}, errors.New("image archive reader is nil")
	}
	cr := &countingReader{r: archive}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/images/load?quiet=0", cr)
	if err != nil {
		return ImageLoadResult{}, err
	}
	req.Header.Set("Content-Type", "application/x-tar")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ImageLoadResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ImageLoadResult{BytesTransferred: cr.n, DurationMs: time.Since(started).Milliseconds()},
			fmt.Errorf("engine api POST /images/load failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var (
		outBuf       strings.Builder
		loadedImages []string
	)
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev struct {
			Stream      string `json:"stream"`
			Status      string `json:"status"`
			Error       string `json:"error"`
			ErrorDetail *struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if jErr := json.Unmarshal([]byte(line), &ev); jErr != nil {
			outBuf.WriteString(line)
			outBuf.WriteByte('\n')
			continue
		}
		if ev.ErrorDetail != nil && strings.TrimSpace(ev.ErrorDetail.Message) != "" {
			return ImageLoadResult{
				LoadedImages:     loadedImages,
				Output:           outBuf.String(),
				BytesTransferred: cr.n,
				DurationMs:       time.Since(started).Milliseconds(),
			}, errors.New(strings.TrimSpace(ev.ErrorDetail.Message))
		}
		if strings.TrimSpace(ev.Error) != "" {
			return ImageLoadResult{
				LoadedImages:     loadedImages,
				Output:           outBuf.String(),
				BytesTransferred: cr.n,
				DurationMs:       time.Since(started).Milliseconds(),
			}, errors.New(strings.TrimSpace(ev.Error))
		}
		msg := ev.Stream
		if msg == "" {
			msg = ev.Status
		}
		if msg != "" {
			outBuf.WriteString(msg)
			if !strings.HasSuffix(msg, "\n") {
				outBuf.WriteByte('\n')
			}
			for _, sub := range strings.Split(msg, "\n") {
				sub = strings.TrimSpace(sub)
				if strings.HasPrefix(sub, "Loaded image: ") {
					loadedImages = append(loadedImages, strings.TrimSpace(strings.TrimPrefix(sub, "Loaded image: ")))
				} else if strings.HasPrefix(sub, "Loaded image ID: ") {
					loadedImages = append(loadedImages, strings.TrimSpace(strings.TrimPrefix(sub, "Loaded image ID: ")))
				}
			}
		}
	}
	if sErr := scanner.Err(); sErr != nil {
		return ImageLoadResult{
			LoadedImages:     loadedImages,
			Output:           outBuf.String(),
			BytesTransferred: cr.n,
			DurationMs:       time.Since(started).Milliseconds(),
		}, fmt.Errorf("read /images/load response: %w", sErr)
	}

	return ImageLoadResult{
		LoadedImages:     loadedImages,
		Output:           strings.TrimSpace(outBuf.String()),
		BytesTransferred: cr.n,
		DurationMs:       time.Since(started).Milliseconds(),
	}, nil
}

func (c *SocketClient) RemoveImage(ctx context.Context, imageID string, force bool) error {
	imageID = strings.TrimSpace(imageID)
	if imageID == "" {
		return errors.New("imageID is required")
	}
	path := "/images/" + url.PathEscape(imageID)
	if force {
		path += "?force=1"
	}
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

func (c *SocketClient) PullImage(ctx context.Context, imageRef string, auth *RegistryAuth) error {
	imageRef = strings.TrimSpace(imageRef)
	if imageRef == "" {
		return errors.New("imageRef is required")
	}

	endpoint := "http://unix/images/create?fromImage=" + url.QueryEscape(imageRef)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	if auth != nil {
		authMap := map[string]string{}
		if auth.Username != "" {
			authMap["username"] = auth.Username
		}
		if auth.Password != "" {
			authMap["password"] = auth.Password
		}
		if auth.Token != "" {
			authMap["identitytoken"] = auth.Token
		}
		if len(authMap) > 0 {
			if raw, mErr := json.Marshal(authMap); mErr == nil {
				req.Header.Set("X-Registry-Auth", base64.StdEncoding.EncodeToString(raw))
			}
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("engine api POST /images/create failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 16*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev struct {
			Error       string `json:"error"`
			ErrorDetail *struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if jErr := json.Unmarshal([]byte(line), &ev); jErr != nil {
			continue
		}
		if ev.ErrorDetail != nil && strings.TrimSpace(ev.ErrorDetail.Message) != "" {
			return errors.New(strings.TrimSpace(ev.ErrorDetail.Message))
		}
		if strings.TrimSpace(ev.Error) != "" {
			return errors.New(strings.TrimSpace(ev.Error))
		}
	}
	if sErr := scanner.Err(); sErr != nil {
		return fmt.Errorf("read /images/create response: %w", sErr)
	}
	return nil
}

type engineContainerStatsResp struct {
	Read     time.Time `json:"read"`
	CPUStats struct {
		CPUUsage struct {
			TotalUsage  uint64   `json:"total_usage"`
			PercpuUsage []uint64 `json:"percpu_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs     uint64 `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
	BlkioStats struct {
		IoServiceBytesRecursive []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
	PidsStats struct {
		Current uint64 `json:"current"`
	} `json:"pids_stats"`
}

func (c *SocketClient) ContainerStats(ctx context.Context, id string) (ContainerStatsSample, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ContainerStatsSample{}, errors.New("container id is required")
	}
	var raw engineContainerStatsResp
	path := fmt.Sprintf("/containers/%s/stats?stream=false", url.PathEscape(id))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return ContainerStatsSample{}, err
	}

	var cpuPercent float64
	if raw.CPUStats.CPUUsage.TotalUsage > raw.PreCPUStats.CPUUsage.TotalUsage &&
		raw.CPUStats.SystemCPUUsage > raw.PreCPUStats.SystemCPUUsage {
		cpuDelta := float64(raw.CPUStats.CPUUsage.TotalUsage - raw.PreCPUStats.CPUUsage.TotalUsage)
		sysDelta := float64(raw.CPUStats.SystemCPUUsage - raw.PreCPUStats.SystemCPUUsage)
		onlineCPUs := raw.CPUStats.OnlineCPUs
		if onlineCPUs == 0 {
			onlineCPUs = uint64(len(raw.CPUStats.CPUUsage.PercpuUsage))
		}
		if onlineCPUs == 0 {
			onlineCPUs = 1
		}
		cpuPercent = (cpuDelta / sysDelta) * float64(onlineCPUs) * 100.0
		if cpuPercent < 0 {
			cpuPercent = 0
		}
	}

	var cache uint64
	if v, ok := raw.MemoryStats.Stats["inactive_file"]; ok {
		cache = v
	} else if v, ok := raw.MemoryStats.Stats["cache"]; ok {
		cache = v
	}
	memUsage := uint64(0)
	if raw.MemoryStats.Usage > cache {
		memUsage = raw.MemoryStats.Usage - cache
	}

	var netRx, netTx uint64
	for _, n := range raw.Networks {
		netRx += n.RxBytes
		netTx += n.TxBytes
	}

	var blkRead, blkWrite uint64
	for _, entry := range raw.BlkioStats.IoServiceBytesRecursive {
		switch strings.ToLower(entry.Op) {
		case "read":
			blkRead += entry.Value
		case "write":
			blkWrite += entry.Value
		}
	}

	ts := raw.Read
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return ContainerStatsSample{
		ContainerID:   id,
		Timestamp:     ts.UTC(),
		CPUPercent:    cpuPercent,
		MemUsageBytes: memUsage,
		MemLimitBytes: raw.MemoryStats.Limit,
		NetRxBytes:    netRx,
		NetTxBytes:    netTx,
		BlkReadBytes:  blkRead,
		BlkWriteBytes: blkWrite,
		PIDs:          raw.PidsStats.Current,
	}, nil
}

type socketExecSession struct {
	client *SocketClient
	execID string
	conn   net.Conn
	reader *bufio.Reader
}

func (s *socketExecSession) Read(p []byte) (int, error) {
	return s.reader.Read(p)
}

func (s *socketExecSession) Write(p []byte) (int, error) {
	return s.conn.Write(p)
}

func (s *socketExecSession) Close() error {
	return s.conn.Close()
}

func (s *socketExecSession) Resize(ctx context.Context, rows, cols int) error {
	if rows <= 0 || cols <= 0 {
		return nil
	}
	path := fmt.Sprintf("/exec/%s/resize?h=%d&w=%d", url.PathEscape(s.execID), rows, cols)
	return s.client.doJSON(ctx, http.MethodPost, path, nil, nil)
}

func (c *SocketClient) ExecInteractive(ctx context.Context, containerID string, cmd []string, rows, cols int) (ExecSession, error) {
	containerID = strings.TrimSpace(containerID)
	if containerID == "" {
		return nil, errors.New("container id is required")
	}
	if len(cmd) == 0 {
		cmd = []string{"/bin/sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash; else exec sh; fi"}
	}
	var createResp struct {
		ID string `json:"Id"`
	}
	createBody := map[string]any{
		"AttachStdin":  true,
		"AttachStdout": true,
		"AttachStderr": true,
		"Tty":          true,
		"Cmd":          cmd,
	}
	if err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/containers/%s/exec", url.PathEscape(containerID)), createBody, &createResp); err != nil {
		return nil, err
	}
	if strings.TrimSpace(createResp.ID) == "" {
		return nil, errors.New("engine returned empty exec id")
	}

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return nil, fmt.Errorf("dial engine socket for exec: %w", err)
	}

	startPayload, _ := json.Marshal(map[string]any{
		"Detach": false,
		"Tty":    true,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/exec/"+url.PathEscape(createResp.ID)+"/start", bytes.NewReader(startPayload))
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	req.ContentLength = int64(len(startPayload))

	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write exec start request: %w", err)
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read exec start response: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("exec start failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	sess := &socketExecSession{
		client: c,
		execID: createResp.ID,
		conn:   conn,
		reader: br,
	}
	if rows > 0 && cols > 0 {
		_ = sess.Resize(ctx, rows, cols)
	}
	return sess, nil
}
