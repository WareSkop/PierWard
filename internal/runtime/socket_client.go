package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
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
			ID:      rc.ID,
			Name:    name,
			Image:   rc.Image,
			Stack:   stack,
			Service: service,
			State:   strings.ToLower(rc.State),
			Status:  rc.Status,
			Ports:   ports,
		})
	}
	return out, nil
}

type engineInspectResp struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Image  string `json:"Image"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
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
	return ContainerInspect{
		ID:           raw.ID,
		Name:         strings.TrimPrefix(raw.Name, "/"),
		Image:        raw.Config.Image,
		ImageID:      raw.Image,
		State:        strings.ToLower(raw.State.Status),
		HealthStatus: health,
		Mounts:       mounts,
		Labels:       raw.Config.Labels,
	}, nil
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

type engineVolumeResp struct {
	Volumes []struct {
		Name       string            `json:"Name"`
		Driver     string            `json:"Driver"`
		Mountpoint string            `json:"Mountpoint"`
		Labels     map[string]string `json:"Labels"`
	} `json:"Volumes"`
}

func (c *SocketClient) ListVolumes(ctx context.Context) ([]VolumeInfo, error) {
	var raw engineVolumeResp
	if err := c.doJSON(ctx, http.MethodGet, "/volumes", nil, &raw); err != nil {
		return nil, err
	}
	out := make([]VolumeInfo, 0, len(raw.Volumes))
	for _, v := range raw.Volumes {
		out = append(out, VolumeInfo{
			Name:       v.Name,
			Driver:     v.Driver,
			Mountpoint: v.Mountpoint,
			Labels:     v.Labels,
		})
	}
	return out, nil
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
