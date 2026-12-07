package runtime

import "time"

type RuntimeKind string

const (
	RuntimeDocker RuntimeKind = "docker"
	RuntimePodman RuntimeKind = "podman"
	RuntimeMock   RuntimeKind = "mock"
)

type ContainerAction string

const (
	ActionStart   ContainerAction = "start"
	ActionStop    ContainerAction = "stop"
	ActionRestart ContainerAction = "restart"
	ActionPause   ContainerAction = "pause"
	ActionUnpause ContainerAction = "unpause"
)

type RuntimeInfo struct {
	Kind            RuntimeKind `json:"kind"`
	Version         string      `json:"version"`
	SocketPath      string      `json:"socket_path"`
	Rootless        bool        `json:"rootless"`
	ComposeProvider string      `json:"compose_provider"`
	OS              string      `json:"os"`
	Arch            string      `json:"arch"`
}

type StackSummary struct {
	Name       string `json:"name"`
	Status     string `json:"status"` // running | partial | stopped
	Containers int    `json:"containers"`
	Running    int    `json:"running"`
	Path       string `json:"path"`
}

type DeployStackRequest struct {
	StackName          string        `json:"stack_name"`
	ComposeYAML        string        `json:"compose_yaml"`
	OverrideYAML       string        `json:"override_yaml,omitempty"`
	EnvContent         string        `json:"env_content,omitempty"`
	PullBeforeUp       bool          `json:"pull_before_up,omitempty"`
	WaitHealthyTimeout time.Duration `json:"wait_healthy_timeout,omitempty"`
}

type DeployStackResult struct {
	StackName  string `json:"stack_name"`
	Output     string `json:"output"`
	DurationMs int64  `json:"duration_ms"`
}

type ContainerInfo struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Image      string            `json:"image"`
	Stack      string            `json:"stack,omitempty"`
	Service    string            `json:"service,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	State      string            `json:"state"`
	Status     string            `json:"status"`
	Health     string            `json:"health,omitempty"`
	Ports      []HostPortBinding `json:"ports,omitempty"`
}

type MountInfo struct {
	Type        string `json:"type"` // volume | bind | tmpfs
	Name        string `json:"name,omitempty"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	RW          bool   `json:"rw"`
}

type ContainerInspect struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Image        string            `json:"image"`
	ImageID      string            `json:"image_id,omitempty"`
	RepoDigests  []string          `json:"repo_digests,omitempty"`
	State        string            `json:"state"`
	HealthStatus string            `json:"health_status"`
	Mounts       []MountInfo       `json:"mounts,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
}

type ImageInfo struct {
	ID          string   `json:"id"`
	RepoTags    []string `json:"repo_tags,omitempty"`
	RepoDigests []string `json:"repo_digests,omitempty"`
	Size        int64    `json:"size"`
	Created     int64    `json:"created"`
}

type ImageLoadResult struct {
	LoadedImages     []string `json:"loaded_images,omitempty"`
	Output           string   `json:"output,omitempty"`
	BytesTransferred int64    `json:"bytes_transferred"`
	DurationMs       int64    `json:"duration_ms"`
}

type ExecRequest struct {
	ContainerID string   `json:"container_id"`
	Cmd         []string `json:"cmd"`
	Env         []string `json:"env,omitempty"`
}

type ExecResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

type LogStreamRequest struct {
	ContainerID string `json:"container_id"`
	Follow      bool   `json:"follow"`
	Timestamps  bool   `json:"timestamps"`
	Tail        int    `json:"tail,omitempty"`
	Since       string `json:"since,omitempty"`
}

type ContainerStatsSample struct {
	ContainerID   string    `json:"container_id"`
	Timestamp     time.Time `json:"timestamp"`
	CPUPercent    float64   `json:"cpu_percent"`
	MemUsageBytes uint64    `json:"mem_usage_bytes"`
	MemLimitBytes uint64    `json:"mem_limit_bytes"`
	NetRxBytes    uint64    `json:"net_rx_bytes"`
	NetTxBytes    uint64    `json:"net_tx_bytes"`
	BlkReadBytes  uint64    `json:"blk_read_bytes"`
	BlkWriteBytes uint64    `json:"blk_write_bytes"`
	PIDs          uint64    `json:"pids"`
}

type VolumeInfo struct {
	Name       string            `json:"name"`
	Driver     string            `json:"driver"`
	Mountpoint string            `json:"mountpoint"`
	Labels     map[string]string `json:"labels,omitempty"`
}

type RegistryAuth struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Token    string `json:"token,omitempty"`
}

type HostPortBinding struct {
	Protocol      string `json:"protocol"` // tcp | udp
	HostIP        string `json:"host_ip"`
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port,omitempty"`
	ContainerName string `json:"container_name"`
}

type NetworkInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Driver   string `json:"driver"`
	Subnet   string `json:"subnet,omitempty"`
	Gateway  string `json:"gateway,omitempty"`
	Internal bool   `json:"internal"`
}

type NetworkSpec struct {
	Name            string `json:"name"`
	Driver          string `json:"driver"` // bridge | macvlan | ipvlan
	IPvLANMode      string `json:"ipvlan_mode,omitempty"`
	Subnet          string `json:"subnet"`
	Gateway         string `json:"gateway,omitempty"`
	IPRange         string `json:"ip_range,omitempty"`
	ParentInterface string `json:"parent_interface,omitempty"`
	VLANID          int    `json:"vlan_id,omitempty"`
	Internal        bool   `json:"internal,omitempty"`
}

type HostInterface struct {
	Name      string   `json:"name"`
	MAC       string   `json:"mac,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
	Up        bool     `json:"up"`
}

type PortabilityWarning struct {
	Code    string `json:"code"`
	Service string `json:"service,omitempty"`
	Detail  string `json:"detail"`
	Message string `json:"message"`
}

type NetworkAssignment struct {
	Network     string `json:"network" yaml:"network"`
	IPv4Address string `json:"ipv4_address,omitempty" yaml:"ipv4_address,omitempty"`
}
