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
	Hostname        string      `json:"hostname,omitempty"`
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
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Image       string            `json:"image"`
	Stack       string            `json:"stack,omitempty"`
	Service     string            `json:"service,omitempty"`
	WorkingDir  string            `json:"working_dir,omitempty"`
	ConfigFiles string            `json:"config_files,omitempty"`
	EnvFile     string            `json:"env_file,omitempty"`
	State       string            `json:"state"`
	Status      string            `json:"status"`
	Health      string            `json:"health,omitempty"`
	Ports       []HostPortBinding `json:"ports,omitempty"`
}

type MountInfo struct {
	Type        string `json:"type"` // volume | bind | tmpfs
	Name        string `json:"name,omitempty"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	RW          bool   `json:"rw"`
}

type ContainerNetworkEndpoint struct {
	NetworkID  string   `json:"network_id,omitempty"`
	IPAddress  string   `json:"ip_address,omitempty"`
	Gateway    string   `json:"gateway,omitempty"`
	MacAddress string   `json:"mac_address,omitempty"`
	Aliases    []string `json:"aliases,omitempty"`
}

type HealthcheckConfig struct {
	Test          []string `json:"test,omitempty"`
	IntervalNs    int64    `json:"interval_ns,omitempty"`
	TimeoutNs     int64    `json:"timeout_ns,omitempty"`
	StartPeriodNs int64    `json:"start_period_ns,omitempty"`
	Retries       int      `json:"retries,omitempty"`
}

type DeviceMapping struct {
	PathOnHost        string `json:"path_on_host"`
	PathInContainer   string `json:"path_in_container"`
	CgroupPermissions string `json:"cgroup_permissions,omitempty"`
}

type ContainerInspect struct {
	ID                 string                              `json:"id"`
	Name               string                              `json:"name"`
	Image              string                              `json:"image"`
	ImageID            string                              `json:"image_id,omitempty"`
	RepoDigests        []string                            `json:"repo_digests,omitempty"`
	State              string                              `json:"state"`
	HealthStatus       string                              `json:"health_status"`
	Mounts             []MountInfo                         `json:"mounts,omitempty"`
	Labels             map[string]string                   `json:"labels,omitempty"`
	Env                []string                            `json:"env,omitempty"`
	ImageEnv           []string                            `json:"image_env,omitempty"`
	Cmd                []string                            `json:"cmd,omitempty"`
	Entrypoint         []string                            `json:"entrypoint,omitempty"`
	WorkingDir         string                              `json:"working_dir,omitempty"`
	User               string                              `json:"user,omitempty"`
	Hostname           string                              `json:"hostname,omitempty"`
	Tty                bool                                `json:"tty,omitempty"`
	OpenStdin          bool                                `json:"open_stdin,omitempty"`
	StopSignal         string                              `json:"stop_signal,omitempty"`
	RestartPolicy      string                              `json:"restart_policy,omitempty"`
	RestartMaxRetry    int                                 `json:"restart_max_retry,omitempty"`
	NetworkMode        string                              `json:"network_mode,omitempty"`
	Ports              []HostPortBinding                   `json:"ports,omitempty"`
	Networks           map[string]ContainerNetworkEndpoint `json:"networks,omitempty"`
	ExtraHosts         []string                            `json:"extra_hosts,omitempty"`
	DNS                []string                            `json:"dns,omitempty"`
	Devices            []DeviceMapping                     `json:"devices,omitempty"`
	CapAdd             []string                            `json:"cap_add,omitempty"`
	CapDrop            []string                            `json:"cap_drop,omitempty"`
	Privileged         bool                                `json:"privileged,omitempty"`
	ShmSize            int64                               `json:"shm_size,omitempty"`
	MemoryBytes        int64                               `json:"memory_bytes,omitempty"`
	NanoCPUs           int64                               `json:"nano_cpus,omitempty"`
	Tmpfs              map[string]string                   `json:"tmpfs,omitempty"`
	Healthcheck        *HealthcheckConfig                  `json:"healthcheck,omitempty"`
	LogDriver          string                              `json:"log_driver,omitempty"`
	LogOpts            map[string]string                   `json:"log_opts,omitempty"`
	SecurityOpt        []string                            `json:"security_opt,omitempty"`
	Sysctls            map[string]string                   `json:"sysctls,omitempty"`
	ComposeProject     string                              `json:"compose_project,omitempty"`
	ComposeService     string                              `json:"compose_service,omitempty"`
	ComposeWorkingDir  string                              `json:"compose_working_dir,omitempty"`
	ComposeConfigFiles string                              `json:"compose_config_files,omitempty"`
	ComposeEnvFile     string                              `json:"compose_env_file,omitempty"`
}

type AdoptEnvFileHint struct {
	Status      string `json:"status"` // detected | probable | unknown
	Path        string `json:"path,omitempty"`
	ConfigFiles string `json:"config_files,omitempty"`
	WorkingDir  string `json:"working_dir,omitempty"`
	Explanation string `json:"explanation"`
}

type AdoptEnvVar struct {
	Key     string `json:"key"`
	Value   string `json:"value"`
	Service string `json:"service"`
	Source  string `json:"source"` // container | image_default
}

type AdoptManualItem struct {
	Code        string `json:"code"`
	Severity    string `json:"severity"` // info | warning | critical
	Title       string `json:"title"`
	Description string `json:"description"`
	Service     string `json:"service,omitempty"`
}

type AdoptPreviewResult struct {
	StackName           string               `json:"stack_name"`
	ComposeYAML         string               `json:"compose_yaml"`
	EnvPlaintext        string               `json:"env_plaintext"`
	EnvFileHints        []AdoptEnvFileHint   `json:"env_file_hints,omitempty"`
	ExtractedEnv        []AdoptEnvVar        `json:"extracted_env,omitempty"`
	ImageDefaultEnv     []AdoptEnvVar        `json:"image_default_env,omitempty"`
	ResolvedHints       []AdoptManualItem    `json:"resolved_hints,omitempty"`
	ManualChecklist     []AdoptManualItem    `json:"manual_checklist,omitempty"`
	PortabilityWarnings []PortabilityWarning `json:"portability_warnings,omitempty"`
	ExternalNetworks    []string             `json:"external_networks,omitempty"`
	ExternalVolumes     []string             `json:"external_volumes,omitempty"`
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
	CreatedAt  string            `json:"created_at,omitempty"`
	Stack      string            `json:"stack,omitempty"`
	InUse      bool              `json:"in_use"`
	Containers []string          `json:"containers,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

type VolumeCreateSpec struct {
	Name       string            `json:"name"`
	Driver     string            `json:"driver,omitempty"`
	DriverOpts map[string]string `json:"driver_opts,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

type VolumePruneResult struct {
	VolumesDeleted []string `json:"volumes_deleted"`
	SpaceReclaimed int64    `json:"space_reclaimed"`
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
