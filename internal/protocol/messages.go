package protocol

import (
	"encoding/json"
	"time"
)

const (
	TypeAgentHello       = "agent.hello"
	TypeAgentWelcome     = "agent.welcome"
	TypeAgentHeartbeat   = "agent.heartbeat"
	TypeStackList        = "stack.list"
	TypeStackDeploy      = "stack.deploy"
	TypeStackStop        = "stack.stop"
	TypeStackRemove      = "stack.remove"
	TypeStackEffective   = "stack.effective"
	TypeStackOutput      = "stack.output"
	TypeContainerList    = "container.list"
	TypeContainerAction  = "container.action"
	TypeContainerInspect = "container.inspect"
	TypeContainerRename  = "container.rename"
	TypeContainerRemove  = "container.remove"
	TypeExecStart        = "exec.start"
	TypeExecInput        = "exec.input"
	TypeExecOutput       = "exec.output"
	TypeExecResize       = "exec.resize"
	TypeExecClose        = "exec.close"
	TypeHostPorts        = "host.ports"
	TypeHostInterfaces   = "host.interfaces"
	TypeNetworkList      = "network.list"
	TypeNetworkEnsure    = "network.ensure"
	TypeNetworkRemove    = "network.remove"
	TypeVolumeList          = "volume.list"
	TypeVolumeCreate        = "volume.create"
	TypeVolumeRemove        = "volume.remove"
	TypeVolumePrune         = "volume.prune"
	TypeVolumeFilesList     = "volume.files.list"
	TypeVolumeFileRead      = "volume.file.read"
	TypeVolumeFileWrite     = "volume.file.write"
	TypeVolumeFileMkdir     = "volume.file.mkdir"
	TypeVolumeFileDelete    = "volume.file.delete"
	TypeVolumeDownloadStart = "volume.file.download.start"
	TypeVolumeDownloadChunk = "volume.file.download.chunk"
	TypeVolumeDownloadAbort = "volume.file.download.abort"
	TypeVolumeUploadStart   = "volume.file.upload.start"
	TypeVolumeUploadChunk   = "volume.file.upload.chunk"
	TypeVolumeUploadFinish  = "volume.file.upload.finish"
	TypeVolumeUploadAbort   = "volume.file.upload.abort"
	TypeLogsSubscribe     = "logs.subscribe"
	TypeLogsUnsubscribe   = "logs.unsubscribe"
	TypeLogsStream        = "logs.stream"
	TypeLogsBatch         = "logs.batch"
	TypeMetricsBatch      = "metrics.batch"
	TypeBackupTest             = "backup.test"
	TypeBackupRun              = "backup.run"
	TypeBackupSnapshots        = "backup.snapshots"
	TypeBackupRestore          = "backup.restore"
	TypeBackupMaintenance      = "backup.maintenance"
	TypeBackupHubPullStart     = "backup.hub.pull.start"
	TypeBackupHubPullChunk     = "backup.hub.pull.chunk"
	TypeBackupHubPullAbort     = "backup.hub.pull.abort"
	TypeBackupHubRestoreStart  = "backup.hub.restore.start"
	TypeBackupHubRestoreChunk  = "backup.hub.restore.chunk"
	TypeBackupHubRestoreFinish = "backup.hub.restore.finish"
	TypeBackupHubRestoreAbort  = "backup.hub.restore.abort"
	TypeBackupRestoreProgress  = "backup.restore.progress"
	TypeUpdateCheck       = "update.check"
	TypeUpdateApply       = "update.apply"
	TypeImageList         = "image.list"
	TypeImageRemove       = "image.remove"
	TypeImageUploadStart  = "image.upload.start"
	TypeImageUploadChunk  = "image.upload.chunk"
	TypeImageUploadFinish = "image.upload.finish"
	TypeImageUploadAbort  = "image.upload.abort"
	TypeProxyRegister            = "proxy.register"
	TypeProxyWelcome             = "proxy.welcome"
	TypeProxyAgentStatus         = "proxy.agent_status"
	TypeProxyRouteError          = "proxy.route_error"
	TypeProxyHTTPRequest         = "proxy.http.request"
	TypeProxyHTTPHead            = "proxy.http.head"
	TypeProxyHTTPChunk           = "proxy.http.chunk"
	TypeProxyHTTPEnd             = "proxy.http.end"
	TypeProxyHTTPAbort           = "proxy.http.abort"
	TypeAgentSelfUpdate          = "agent.self_update"
	TypeAgentReconfigureUpstream = "agent.reconfigure_upstream"
	TypeAgentImportStacks        = "agent.import_stacks"
	TypeAgentUpdateMetadata      = "agent.update_metadata"
	TypeAgentUpstreamSwitched    = "agent.upstream_switched"
	TypeAgentUpstreamError       = "agent.upstream_error"
	TypeProxyRemoteInstallAgent  = "proxy.remote_install_agent"
	TypeAgentHTTPRequest         = "agent.http.request"
	TypeAgentHTTPHead            = "agent.http.head"
	TypeAgentHTTPChunk           = "agent.http.chunk"
	TypeAgentHTTPEnd             = "agent.http.end"
	TypeAgentHTTPAbort           = "agent.http.abort"
)

// ResultType returns the canonical RPC response message type for a request type.
func ResultType(reqType string) string {
	return reqType + ".result"
}

type AgentHelloPayload struct {
	AgentName              string `json:"agent_name"`
	AgentDescription       string `json:"agent_description,omitempty"`
	PreserveAgentName      bool   `json:"preserve_agent_name,omitempty"`
	AgentVersion           string `json:"agent_version"`
	DeployMode      string `json:"deploy_mode,omitempty"`  // "container" | "binary"
	ContainerID     string `json:"container_id,omitempty"` // Container ID when deploy_mode == "container"
	Hostname        string `json:"hostname,omitempty"`
	IPAddress       string `json:"ip_address,omitempty"`
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	Runtime         string `json:"runtime"`
	RuntimeVersion  string `json:"runtime_version"`
	Rootless        bool   `json:"rootless"`
	ComposeProvider string `json:"compose_provider"`
	ResticVersion          string `json:"restic_version,omitempty"`
	StacksDir              string `json:"stacks_dir"`
	HubURL                 string `json:"hub_url,omitempty"`
	UpstreamFallbackError  string `json:"upstream_fallback_error,omitempty"`
	UpstreamFallbackTarget string `json:"upstream_fallback_target,omitempty"`
	UpstreamFallbackAt     string `json:"upstream_fallback_at,omitempty"`
}

type AgentWelcomePayload struct {
	AgentID             string `json:"agent_id"`
	AgentToken          string `json:"agent_token,omitempty"` // Issued once during enrollment exchange
	HeartbeatIntervalMs int    `json:"heartbeat_interval_ms"`
}

type HeartbeatPayload struct {
	SentAt      time.Time `json:"sent_at"`
	BufferBytes int       `json:"buffer_bytes,omitempty"`
}

type ErrorInfo struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type RPCResult struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   *ErrorInfo      `json:"error,omitempty"`
}

type StackDeployPayload struct {
	StackName    string `json:"stack_name"`
	ComposeYAML  string `json:"compose_yaml"`
	OverrideYAML string `json:"override_yaml,omitempty"`
	EnvContent   string `json:"env_content,omitempty"`
	Pull         bool   `json:"pull,omitempty"`
}

type StackStopPayload struct {
	StackName  string `json:"stack_name"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
}

type StackRemovePayload struct {
	StackName     string `json:"stack_name"`
	RemoveVolumes bool   `json:"remove_volumes,omitempty"`
}

type StackEffectivePayload struct {
	StackName    string `json:"stack_name"`
	ComposeYAML  string `json:"compose_yaml"`
	OverrideYAML string `json:"override_yaml,omitempty"`
	EnvContent   string `json:"env_content,omitempty"`
}

type ContainerListPayload struct {
	StackName string `json:"stack_name,omitempty"`
}

type ContainerActionPayload struct {
	ContainerID string `json:"container_id"`
	Action      string `json:"action"`
}

type ContainerInspectPayload struct {
	ContainerID string `json:"container_id"`
}

type ContainerRenamePayload struct {
	ContainerID string `json:"container_id"`
	NewName     string `json:"new_name"`
}

type ContainerRemovePayload struct {
	ContainerID string `json:"container_id"`
	Force       bool   `json:"force,omitempty"`
}

type NetworkEnsurePayload struct {
	Name            string `json:"name"`
	Driver          string `json:"driver"`
	IPvLANMode      string `json:"ipvlan_mode,omitempty"`
	Subnet          string `json:"subnet"`
	Gateway         string `json:"gateway,omitempty"`
	IPRange         string `json:"ip_range,omitempty"`
	ParentInterface string `json:"parent_interface,omitempty"`
	VLANID          int    `json:"vlan_id,omitempty"`
	Internal        bool   `json:"internal,omitempty"`
}

type NetworkRemovePayload struct {
	Name string `json:"name"`
}

type LogsSubscribePayload struct {
	ContainerID string `json:"container_id"`
	Tail        int    `json:"tail,omitempty"`
}

type LogsUnsubscribePayload struct {
	StreamID string `json:"stream_id"`
}

type LogLinePayload struct {
	ContainerID string    `json:"container_id"`
	Stream      string    `json:"stream"` // stdout | stderr
	Timestamp   time.Time `json:"ts"`
	Line        string    `json:"line"`
}

type BackupTargetConfig struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Type              string `json:"type"` // sftp | rest | local | smb | nfs | hub
	URI               string `json:"uri"`
	MountRoot         string `json:"mount_root,omitempty"`
	MarkerFile        string `json:"marker_file,omitempty"`
	RequireMountpoint bool   `json:"require_mountpoint,omitempty"`
	ResticPassword    string `json:"restic_password"`
	SFTPKey           string `json:"sftp_key,omitempty"`
	RESTUsername      string `json:"rest_username,omitempty"`
	RESTPassword      string `json:"rest_password,omitempty"`
}

type BackupServiceStrategy struct {
	Service       string `json:"service"`
	Strategy      string `json:"strategy"` // dump | stop | none
	DBType        string `json:"db_type,omitempty"`
	DBUser        string `json:"db_user,omitempty"`
	DBPasswordEnv string `json:"db_password_env,omitempty"`
	DBName        string `json:"db_name,omitempty"`
	DBPath        string `json:"db_path,omitempty"`
	ExcludeVolume bool   `json:"exclude_volume,omitempty"`
}

type BackupRetentionPolicy struct {
	KeepDaily   int  `json:"keep_daily,omitempty"`
	KeepWeekly  int  `json:"keep_weekly,omitempty"`
	KeepMonthly int  `json:"keep_monthly,omitempty"`
	Prune       bool `json:"prune,omitempty"`
}

type BackupTestPayload struct {
	Target BackupTargetConfig `json:"target"`
}

type BackupTestResult struct {
	OK              bool   `json:"ok"`
	ResticVersion   string `json:"restic_version,omitempty"`
	RepoInitialized bool   `json:"repo_initialized"`
	MountVerified   bool   `json:"mount_verified"`
	Message         string `json:"message,omitempty"`
}

type BackupHookSpec struct {
	ID         string            `json:"id,omitempty"`
	Name       string            `json:"name"`
	Phase      string            `json:"phase"`                 // pre_backup | post_backup | pre_restore | post_restore
	Target     string            `json:"target"`                // host | container
	Service    string            `json:"service,omitempty"`
	Shell      string            `json:"shell,omitempty"`       // default "/bin/sh"
	Script     string            `json:"script"`
	Params     map[string]string `json:"params,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"` // default 300
	RunOnError bool              `json:"run_on_error,omitempty"`
}

type BackupRunPayload struct {
	StackName   string                  `json:"stack_name"`
	AgentID     string                  `json:"agent_id"`
	Trigger     string                  `json:"trigger"` // scheduled | manual | pre_update | migration
	Target      BackupTargetConfig      `json:"target"`
	ComposeYAML string                  `json:"compose_yaml,omitempty"`
	EnvContent  string                  `json:"env_content,omitempty"`
	Strategies  []BackupServiceStrategy `json:"strategies,omitempty"`
	Hooks       []BackupHookSpec        `json:"hooks,omitempty"`
	Excludes    []string                `json:"excludes,omitempty"`
	Retention   BackupRetentionPolicy   `json:"retention,omitempty"`
	TimeoutSec  int                     `json:"timeout_sec,omitempty"`
}

type BackupRunResult struct {
	SnapshotID     string   `json:"snapshot_id,omitempty"`
	DumpSnapshotIDs []string `json:"dump_snapshot_ids,omitempty"`
	BytesAdded     int64    `json:"bytes_added"`
	FilesNew       int64    `json:"files_new,omitempty"`
	DurationMs     int64    `json:"duration_ms"`
	Output         string   `json:"output,omitempty"`
	Warnings       []string `json:"warnings,omitempty"`
}

type BackupSnapshotsPayload struct {
	Target    BackupTargetConfig `json:"target"`
	StackName string             `json:"stack_name,omitempty"`
}

type BackupSnapshotInfo struct {
	ID       string   `json:"id"`
	ShortID  string   `json:"short_id"`
	Time     string   `json:"time"`
	Hostname string   `json:"hostname"`
	Tags     []string `json:"tags,omitempty"`
	Paths    []string `json:"paths,omitempty"`
}

type BackupRestorePayload struct {
	Target       BackupTargetConfig `json:"target"`
	SnapshotID   string             `json:"snapshot_id"`
	TargetPath   string             `json:"target_path"`
	Mode         string             `json:"mode,omitempty"` // "folder" | "container"
	ComposeYAML  string             `json:"compose_yaml,omitempty"`
	EnvContent   string             `json:"env_content,omitempty"`
	Hooks        []BackupHookSpec   `json:"hooks,omitempty"`
	IncludePaths []string           `json:"include_paths,omitempty"`
	StackName    string             `json:"stack_name,omitempty"`
}

type BackupRestoreResult struct {
	SnapshotID          string   `json:"snapshot_id"`
	TargetPath          string   `json:"target_path"`
	Mode                string   `json:"mode,omitempty"`
	Restored            bool     `json:"restored"`
	RestoredPaths       []string `json:"restored_paths,omitempty"`
	RestoredVolumes     []string `json:"restored_volumes,omitempty"`
	RestartedContainers []string `json:"restarted_containers,omitempty"`
	Warnings            []string `json:"warnings,omitempty"`
	Output              string   `json:"output,omitempty"`
	DurationMs          int64    `json:"duration_ms"`
}

// BackupRestoreProgressPayload streams restore progress updates from Agent to Hub.
type BackupRestoreProgressPayload struct {
	Stage     string    `json:"stage"`
	Message   string    `json:"message"`
	Percent   int       `json:"percent"`
	Current   int64     `json:"current,omitempty"`
	Total     int64     `json:"total,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

type BackupMaintenancePayload struct {
	Target         BackupTargetConfig    `json:"target"`
	Action         string                `json:"action"` // forget | check | unlock
	StackName      string                `json:"stack_name,omitempty"`
	Retention      BackupRetentionPolicy `json:"retention,omitempty"`
	ReadDataSubset string                `json:"read_data_subset,omitempty"`
}

type BackupMaintenanceResult struct {
	Action     string `json:"action"`
	Output     string `json:"output,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

type RegistryCredentials struct {
	Registry        string `json:"registry"`
	Username        string `json:"username,omitempty"`
	Password        string `json:"password,omitempty"`
	Token           string `json:"token,omitempty"`
	PlainHTTP       bool   `json:"plain_http,omitempty"`
	InsecureSkipTLS bool   `json:"insecure_skip_tls,omitempty"`
}

type UpdateCheckPayload struct {
	StackName       string                `json:"stack_name"`
	ComposeYAML     string                `json:"compose_yaml,omitempty"`
	ExcludeServices []string              `json:"exclude_services,omitempty"`
	TagStrategy     string                `json:"tag_strategy,omitempty"` // same_tag | semver_patch | semver_minor
	AllowPrerelease bool                  `json:"allow_prerelease,omitempty"`
	Credentials     []RegistryCredentials `json:"credentials,omitempty"`
}

type ServiceUpdateCandidate struct {
	ServiceName     string `json:"service_name"`
	ContainerID     string `json:"container_id,omitempty"`
	ImageRef        string `json:"image_ref"`
	TargetImageRef  string `json:"target_image_ref,omitempty"`
	LocalDigest     string `json:"local_digest,omitempty"`
	RemoteDigest    string `json:"remote_digest,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	Skipped         bool   `json:"skipped,omitempty"`
	SkipReason      string `json:"skip_reason,omitempty"`
	Error           string `json:"error,omitempty"`
}

type UpdateCheckResult struct {
	StackName string                   `json:"stack_name"`
	Services  []ServiceUpdateCandidate `json:"services"`
	CheckedAt string                   `json:"checked_at"`
}

type UpdateApplyPayload struct {
	StackName             string                `json:"stack_name"`
	ComposeYAML           string                `json:"compose_yaml"`
	OverrideYAML          string                `json:"override_yaml,omitempty"`
	EnvContent            string                `json:"env_content,omitempty"`
	Services              []string              `json:"services,omitempty"`
	ExcludeServices       []string              `json:"exclude_services,omitempty"`
	HealthcheckTimeoutSec int                   `json:"healthcheck_timeout_sec,omitempty"`
	AutoRollback          bool                  `json:"auto_rollback"`
	SkipPull              bool                  `json:"skip_pull,omitempty"`
	Credentials           []RegistryCredentials `json:"credentials,omitempty"`
}

type ServiceUpdateOutcome struct {
	ServiceName string `json:"service_name"`
	ImageRef    string `json:"image_ref"`
	OldDigest   string `json:"old_digest,omitempty"`
	NewDigest   string `json:"new_digest,omitempty"`
	Status      string `json:"status"` // updated | rolled_back | failed | up_to_date | skipped
	Message     string `json:"message,omitempty"`
}

type UpdateApplyResult struct {
	StackName  string                 `json:"stack_name"`
	Outcomes   []ServiceUpdateOutcome `json:"outcomes"`
	DurationMs int64                  `json:"duration_ms"`
}

// LogBatchEntry represents a single persisted container log line in a compressed batch.
type LogBatchEntry struct {
	ContainerID   string `json:"container_id"`
	ContainerName string `json:"container_name"`
	StackName     string `json:"stack_name"`
	Stream        string `json:"stream"`
	Timestamp     string `json:"timestamp"`
	Line          string `json:"line"`
}

// LogsBatchPayload transports a batch of container log lines from an agent to the hub.
type LogsBatchPayload struct {
	Entries []LogBatchEntry `json:"entries"`
}

// HostMetricSample captures host-level CPU, memory, and disk telemetry at a point in time.
type HostMetricSample struct {
	Timestamp      string  `json:"timestamp"`
	CPUPercent     float64 `json:"cpu_percent"`
	Load1          float64 `json:"load1"`
	Load5          float64 `json:"load5"`
	Load15         float64 `json:"load15"`
	MemTotalBytes  int64   `json:"mem_total_bytes"`
	MemUsedBytes   int64   `json:"mem_used_bytes"`
	DiskTotalBytes int64   `json:"disk_total_bytes"`
	DiskUsedBytes  int64   `json:"disk_used_bytes"`
}

// ContainerMetricSample captures per-container resource usage metrics.
type ContainerMetricSample struct {
	ContainerID   string  `json:"container_id"`
	ContainerName string  `json:"container_name"`
	StackName     string  `json:"stack_name"`
	Timestamp     string  `json:"timestamp"`
	CPUPercent    float64 `json:"cpu_percent"`
	MemUsageBytes int64   `json:"mem_usage_bytes"`
	MemLimitBytes int64   `json:"mem_limit_bytes"`
	NetRxBytes    int64   `json:"net_rx_bytes"`
	NetTxBytes    int64   `json:"net_tx_bytes"`
	BlkReadBytes  int64   `json:"blk_read_bytes"`
	BlkWriteBytes int64   `json:"blk_write_bytes"`
	PIDs          int     `json:"pids"`
}

// MetricsBatchPayload transports periodic host and container metric samples from an agent to the hub.
type MetricsBatchPayload struct {
	Host       HostMetricSample        `json:"host"`
	Containers []ContainerMetricSample `json:"containers"`
}

// ProxyRegisterPayload announces a Proxy-Agent relay to the Hub.
type ProxyRegisterPayload struct {
	ProxyID                string `json:"proxy_id"`
	Name                   string `json:"name"`
	Description            string `json:"description,omitempty"`
	PreserveProxyName      bool   `json:"preserve_proxy_name,omitempty"`
	Version                string `json:"version"`
	Hostname               string `json:"hostname,omitempty"`
	IPAddress              string `json:"ip_address,omitempty"`
	OS                     string `json:"os"`
	Arch                   string `json:"arch"`
	HubURL                 string `json:"hub_url,omitempty"`
	ListenAddr             string `json:"listen_addr,omitempty"`
	TLSEnabled             bool   `json:"tls_enabled,omitempty"`
	UpstreamFallbackError  string `json:"upstream_fallback_error,omitempty"`
	UpstreamFallbackTarget string `json:"upstream_fallback_target,omitempty"`
	UpstreamFallbackAt     string `json:"upstream_fallback_at,omitempty"`
}

// ProxyWelcomePayload confirms Proxy registration and delivers an issued persistent token on enrollment.
type ProxyWelcomePayload struct {
	ProxyID    string `json:"proxy_id"`
	ProxyToken string `json:"proxy_token,omitempty"`
}

// MigratedStackPayload carries a managed stack definition and decrypted .env during Hub-to-Hub migration.
type MigratedStackPayload struct {
	Name         string `json:"name"`
	ComposeYAML  string `json:"compose_yaml"`
	EnvPlaintext string `json:"env_plaintext,omitempty"`
	State        string `json:"state,omitempty"`
}

// AgentImportStacksPayload sends managed stacks from an Agent to a new Hub after migration.
type AgentImportStacksPayload struct {
	Stacks []MigratedStackPayload `json:"stacks"`
}

// AgentImportStacksResult reports which stacks were imported or skipped on the new Hub.
type AgentImportStacksResult struct {
	Imported []string `json:"imported"`
	Skipped  []string `json:"skipped"`
}

// AgentUpstreamSwitchedPayload notifies the old Hub that the Agent or Proxy successfully registered on the new Hub.
type AgentUpstreamSwitchedPayload struct {
	TargetURL        string `json:"target_url"`
	RemoveFromOldHub bool   `json:"remove_from_old_hub"`
}

// AgentUpstreamErrorPayload reports a failed upstream probe/migration while keeping the old Hub connection alive.
type AgentUpstreamErrorPayload struct {
	TargetURL string `json:"target_url"`
	Message   string `json:"message"`
	FailedAt  string `json:"failed_at"`
}

// AgentUpdateMetadataPayload syncs display name and description from Hub to Agent/Proxy.
type AgentUpdateMetadataPayload struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// ProxyRemoteInstallPayload instructs a Proxy-Agent to remotely install pierward-agent over SSH.
type ProxyRemoteInstallPayload struct {
	Host                 string `json:"host"`
	Port                 int    `json:"port,omitempty"`
	Username             string `json:"username"`
	AuthMethod           string `json:"auth_method"` // "password" | "key"
	Password             string `json:"password,omitempty"`
	PrivateKey           string `json:"private_key,omitempty"`
	PrivateKeyPassphrase string `json:"private_key_passphrase,omitempty"`
	UseSudo              bool   `json:"use_sudo,omitempty"`
	AgentID              string `json:"agent_id"`
	AgentName            string `json:"agent_name,omitempty"`
	StacksDir            string `json:"stacks_dir,omitempty"`
	ReplaceExisting      bool   `json:"replace_existing,omitempty"`
	HubURL               string `json:"hub_url"`
	EnrollToken          string `json:"enroll_token"`
	ImageRef             string `json:"image_ref,omitempty"`
	ImageTarPath         string `json:"image_tar_path"`
}

// ProxyRemoteInstallResult reports the outcome of a remote SSH installation.
type ProxyRemoteInstallResult struct {
	AgentID         string   `json:"agent_id"`
	AgentName       string   `json:"agent_name"`
	TargetHost      string   `json:"target_host"`
	Arch            string   `json:"arch"`
	DockerVersion   string   `json:"docker_version,omitempty"`
	ContainerID     string   `json:"container_id,omitempty"`
	Connected       bool     `json:"connected"`
	ContainerStatus string   `json:"container_status,omitempty"`
	ContainerLogs   string   `json:"container_logs,omitempty"`
	Steps           []string `json:"steps"`
}

// ReconfigureUpstreamPayload instructs an Agent or Proxy to switch its upstream Hub or Proxy URL.
type ReconfigureUpstreamPayload struct {
	TargetURL          string                 `json:"target_url"`
	Token              string                 `json:"token,omitempty"`
	FallbackTimeoutSec int                    `json:"fallback_timeout_sec,omitempty"`
	RemoveFromOldHub   bool                   `json:"remove_from_old_hub,omitempty"`
	AgentName          string                 `json:"agent_name,omitempty"`
	AgentDescription   string                 `json:"agent_description,omitempty"`
	Stacks             []MigratedStackPayload `json:"stacks,omitempty"`
}

// ReconfigureUpstreamResult acknowledges an upstream switch request before the session reconnects.
type ReconfigureUpstreamResult struct {
	Accepted           bool   `json:"accepted"`
	PreviousURL        string `json:"previous_url"`
	TargetURL          string `json:"target_url"`
	FallbackTimeoutSec int    `json:"fallback_timeout_sec"`
	Message            string `json:"message,omitempty"`
}

// ProxyAgentStatusPayload notifies the Hub when a downstream agent connects or disconnects at a proxy.
type ProxyAgentStatusPayload struct {
	ProxyID   string `json:"proxy_id"`
	AgentID   string `json:"agent_id"`
	Status    string `json:"status"` // connected | disconnected
	AuthToken string `json:"auth_token,omitempty"`
	RemoteIP  string `json:"remote_ip,omitempty"`
}

// ProxyRouteErrorPayload signals a hop-limit violation, unreachable downstream agent, or auth rejection.
type ProxyRouteErrorPayload struct {
	TargetID string `json:"target_id"`
	SourceID string `json:"source_id"`
	Reason   string `json:"reason"`
	HopCount int    `json:"hop_count"`
}

// AgentSelfUpdatePayload triggers a Variante A container self-update or signed binary self-update on an Agent.
type AgentSelfUpdatePayload struct {
	TargetVersion      string `json:"target_version"`
	ImageRef           string `json:"image_ref,omitempty"`
	ExpectedDigest     string `json:"expected_digest,omitempty"`
	BinaryURL          string `json:"binary_url,omitempty"`
	ExpectedSHA256     string `json:"expected_sha256,omitempty"`
	RollbackTimeoutSec int    `json:"rollback_timeout_sec,omitempty"`
	ImageTarURL        string `json:"image_tar_url,omitempty"`
	SkipPull           bool   `json:"skip_pull,omitempty"`
}

// AgentSelfUpdateResult reports the outcome of an initiated or synchronous self-update step.
type AgentSelfUpdateResult struct {
	AgentID    string `json:"agent_id"`
	DeployMode string `json:"deploy_mode"`
	Status     string `json:"status"` // scheduled | updated | rolled_back | failed
	Message    string `json:"message,omitempty"`
}

// ImageListPayload requests the list of container images stored on an Agent.
type ImageListPayload struct{}

// ImageRemovePayload requests removal of a local container image on an Agent.
type ImageRemovePayload struct {
	ImageID string `json:"image_id"`
	Force   bool   `json:"force,omitempty"`
}

// ImageUploadStartPayload initializes a streaming chunked image upload into Docker/Podman /images/load.
type ImageUploadStartPayload struct {
	UploadID      string `json:"upload_id"`
	Filename      string `json:"filename,omitempty"`
	TotalBytes    int64  `json:"total_bytes,omitempty"`
	ChunkSize     int    `json:"chunk_size,omitempty"`
	ArchiveFormat string `json:"archive_format,omitempty"` // auto | tar | gzip | zstd
}

// ImageUploadChunkPayload transports a single ordered chunk of an image archive.
type ImageUploadChunkPayload struct {
	UploadID   string `json:"upload_id"`
	Seq        uint64 `json:"seq"`
	Data       []byte `json:"data"`
	SHA256     string `json:"sha256"`
	Compressed bool   `json:"compressed,omitempty"`
}

// ImageUploadFinishPayload closes an image upload stream and verifies expected chunk count and overall SHA-256.
type ImageUploadFinishPayload struct {
	UploadID       string `json:"upload_id"`
	TotalChunks    uint64 `json:"total_chunks"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

// ImageUploadAbortPayload cancels an active image upload session.
type ImageUploadAbortPayload struct {
	UploadID string `json:"upload_id"`
	Reason   string `json:"reason,omitempty"`
}

// ImageUploadAck confirms ordered receipt of an image chunk for end-to-end backpressure.
type ImageUploadAck struct {
	UploadID      string `json:"upload_id"`
	Seq           uint64 `json:"seq"`
	BytesReceived int64  `json:"bytes_received"`
}

// ImageUploadResult reports the images loaded by Docker/Podman after a completed upload.
type ImageUploadResult struct {
	UploadID         string   `json:"upload_id"`
	LoadedImages     []string `json:"loaded_images,omitempty"`
	Output           string   `json:"output,omitempty"`
	BytesTransferred int64    `json:"bytes_transferred"`
	SHA256           string   `json:"sha256,omitempty"`
	DurationMs       int64    `json:"duration_ms"`
}

// ProxyHTTPRequestPayload tunnels a read-only /v2/ OCI registry or release-asset HTTP request from Proxy-Agent to Hub.
type ProxyHTTPRequestPayload struct {
	Method        string `json:"method"`
	Path          string `json:"path"`
	RawQuery      string `json:"raw_query,omitempty"`
	Accept        string `json:"accept,omitempty"`
	Authorization string `json:"authorization,omitempty"`
	AgentID       string `json:"agent_id,omitempty"`
}

// ProxyHTTPHeadPayload returns the HTTP status code and headers for a tunneled /v2/ response.
type ProxyHTTPHeadPayload struct {
	StatusCode int               `json:"status_code"`
	Headers    map[string]string `json:"headers,omitempty"`
}

// ProxyHTTPChunkPayload streams an ordered chunk of a tunneled /v2/ HTTP response body.
type ProxyHTTPChunkPayload struct {
	Seq  uint64 `json:"seq"`
	Data []byte `json:"data"`
}

// ProxyHTTPEndPayload marks the completion (or terminal stream error) of a tunneled /v2/ response.
type ProxyHTTPEndPayload struct {
	Error string `json:"error,omitempty"`
}

// ProxyHTTPAbortPayload cancels an in-flight tunneled /v2/ response when the downstream client disconnects.
type ProxyHTTPAbortPayload struct {
	Reason string `json:"reason,omitempty"`
}

// StackOutputPayload streams a single compose stdout/stderr line during stack deploy or stop.
type StackOutputPayload struct {
	StackName string    `json:"stack_name"`
	Stream    string    `json:"stream,omitempty"`
	Line      string    `json:"line"`
	Timestamp time.Time `json:"timestamp"`
}

// ExecStartPayload initiates an interactive TTY shell session inside a container.
type ExecStartPayload struct {
	ContainerID string   `json:"container_id"`
	Cmd         []string `json:"cmd,omitempty"`
	Rows        int      `json:"rows,omitempty"`
	Cols        int      `json:"cols,omitempty"`
}

// ExecInputPayload sends raw stdin bytes to an active interactive exec session.
type ExecInputPayload struct {
	Data string `json:"data"`
}

// ExecOutputPayload streams stdout/stderr bytes or completion state from an active exec session.
type ExecOutputPayload struct {
	Data   string `json:"data,omitempty"`
	Closed bool   `json:"closed,omitempty"`
	Error  string `json:"error,omitempty"`
}

// ExecResizePayload resizes the TTY of an active interactive exec session.
type ExecResizePayload struct {
	Rows int `json:"rows"`
	Cols int `json:"cols"`
}

// ExecClosePayload closes an active interactive exec session.
type ExecClosePayload struct {
	StreamID string `json:"stream_id"`
}

// AgentHTTPRequestPayload tunnels an HTTP request from Hub (optionally via Proxy-Agent) to a container reachable by the Agent.
type AgentHTTPRequestPayload struct {
	Method    string              `json:"method"`
	TargetURL string              `json:"target_url"`
	Headers   map[string][]string `json:"headers,omitempty"`
	Body      []byte              `json:"body,omitempty"`
}

// AgentHTTPHeadPayload returns the HTTP status code and headers for a tunneled container HTTP response.
type AgentHTTPHeadPayload struct {
	StatusCode int                 `json:"status_code"`
	Headers    map[string][]string `json:"headers,omitempty"`
}

// AgentHTTPChunkPayload streams an ordered chunk of a tunneled container HTTP response body.
type AgentHTTPChunkPayload struct {
	Seq  uint64 `json:"seq"`
	Data []byte `json:"data"`
}

// AgentHTTPEndPayload marks the completion (or terminal error) of a tunneled container HTTP response.
type AgentHTTPEndPayload struct {
	Error string `json:"error,omitempty"`
}

// AgentHTTPAbortPayload cancels an in-flight tunneled container HTTP request.
type AgentHTTPAbortPayload struct {
	Reason string `json:"reason,omitempty"`
}

// VolumeListPayload optionally filters volumes by stack name.
type VolumeListPayload struct {
	StackFilter string `json:"stack_filter,omitempty"`
}

// VolumeCreatePayload creates a new named volume on the target Agent.
type VolumeCreatePayload struct {
	Name       string            `json:"name"`
	Driver     string            `json:"driver,omitempty"`
	DriverOpts map[string]string `json:"driver_opts,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

// VolumeRemovePayload deletes a named volume on the target Agent.
type VolumeRemovePayload struct {
	Name  string `json:"name"`
	Force bool   `json:"force,omitempty"`
}

// BackupHubPullStartPayload starts a streamed .tar.zst stack backup pull from the Agent to the Hub.
type BackupHubPullStartPayload struct {
	TransferID  string                  `json:"transfer_id"`
	StackName   string                  `json:"stack_name"`
	AgentID     string                  `json:"agent_id"`
	Trigger     string                  `json:"trigger"`
	ComposeYAML string                  `json:"compose_yaml,omitempty"`
	EnvContent  string                  `json:"env_content,omitempty"`
	Strategies  []BackupServiceStrategy `json:"strategies,omitempty"`
	Hooks       []BackupHookSpec        `json:"hooks,omitempty"`
	Excludes    []string                `json:"excludes,omitempty"`
}

// BackupHubPullStartResult confirms that the Agent started streaming the stack archive.
type BackupHubPullStartResult struct {
	TransferID string `json:"transfer_id"`
	Started    bool   `json:"started"`
}

// BackupHubPullChunkPayload requests the next archive chunk from an active Hub pull session.
type BackupHubPullChunkPayload struct {
	TransferID string `json:"transfer_id"`
	MaxBytes   int    `json:"max_bytes,omitempty"`
}

// BackupHubPullChunkResult returns a base64-encoded chunk (and final metadata when EOF is true).
type BackupHubPullChunkResult struct {
	TransferID string   `json:"transfer_id"`
	Seq        uint64   `json:"seq"`
	DataBase64 string   `json:"data_base64,omitempty"`
	EOF        bool     `json:"eof"`
	SHA256     string   `json:"sha256,omitempty"`
	BytesTotal int64    `json:"bytes_total,omitempty"`
	FilesCount int64    `json:"files_count,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	Volumes    []string `json:"volumes,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
}

// BackupHubPullAbortPayload aborts an active Hub pull transfer on the Agent.
type BackupHubPullAbortPayload struct {
	TransferID string `json:"transfer_id"`
	Reason     string `json:"reason,omitempty"`
}

// BackupHubRestoreStartPayload starts a streamed .tar.zst restore from the Hub to the Agent.
type BackupHubRestoreStartPayload struct {
	TransferID     string           `json:"transfer_id"`
	SnapshotID     string           `json:"snapshot_id"`
	TargetPath     string           `json:"target_path"`
	Mode           string           `json:"mode,omitempty"` // "folder" | "container"
	StackName      string           `json:"stack_name,omitempty"`
	ComposeYAML    string           `json:"compose_yaml,omitempty"`
	EnvContent     string           `json:"env_content,omitempty"`
	Hooks          []BackupHookSpec `json:"hooks,omitempty"`
	ArchivePaths   []string         `json:"archive_paths,omitempty"`
	ArchiveVolumes []string         `json:"archive_volumes,omitempty"`
}

// BackupHubRestoreChunkPayload delivers a base64-encoded chunk of a Hub backup archive to the Agent.
type BackupHubRestoreChunkPayload struct {
	TransferID string `json:"transfer_id"`
	Seq        uint64 `json:"seq"`
	DataBase64 string `json:"data_base64"`
}

// BackupHubRestoreFinishPayload finalizes a Hub restore stream and verifies its SHA-256 digest.
type BackupHubRestoreFinishPayload struct {
	TransferID     string `json:"transfer_id"`
	ExpectedSHA256 string `json:"expected_sha256"`
	TotalBytes     int64  `json:"total_bytes"`
}

// BackupHubRestoreAbortPayload cancels an in-progress Hub restore stream on the Agent.
type BackupHubRestoreAbortPayload struct {
	TransferID string `json:"transfer_id"`
	Reason     string `json:"reason,omitempty"`
}

// VolumeFileEntry describes a file or directory inside a container volume.
type VolumeFileEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsDir     bool   `json:"is_dir"`
	IsSymlink bool   `json:"is_symlink,omitempty"`
	Size      int64  `json:"size"`
	Mode      string `json:"mode"`
	ModTime   string `json:"mod_time"`
}

// VolumeFilesListPayload lists directory entries inside a volume.
type VolumeFilesListPayload struct {
	Volume string `json:"volume"`
	Path   string `json:"path,omitempty"`
}

// VolumeFilesListResult returns directory entries for a volume path.
type VolumeFilesListResult struct {
	Volume  string            `json:"volume"`
	Path    string            `json:"path"`
	Entries []VolumeFileEntry `json:"entries"`
}

// VolumeFileReadPayload reads a file inside a volume.
type VolumeFileReadPayload struct {
	Volume   string `json:"volume"`
	Path     string `json:"path"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// VolumeFileReadResult returns file contents (base64) and binary indicator.
type VolumeFileReadResult struct {
	Path          string `json:"path"`
	ContentBase64 string `json:"content_base64"`
	Size          int64  `json:"size"`
	IsBinary      bool   `json:"is_binary"`
}

// VolumeFileWritePayload writes (or overwrites) a file inside a volume.
type VolumeFileWritePayload struct {
	Volume        string `json:"volume"`
	Path          string `json:"path"`
	ContentBase64 string `json:"content_base64"`
	CreateDirs    bool   `json:"create_dirs,omitempty"`
}

// VolumeFileWriteResult confirms the written file path and byte size.
type VolumeFileWriteResult struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// VolumeFileMkdirPayload creates a directory (and parents) inside a volume.
type VolumeFileMkdirPayload struct {
	Volume string `json:"volume"`
	Path   string `json:"path"`
}

// VolumeFileDeletePayload deletes a file or directory inside a volume.
type VolumeFileDeletePayload struct {
	Volume    string `json:"volume"`
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

// VolumeDownloadStartPayload starts streaming a file or directory (.tar.gz) from a volume.
type VolumeDownloadStartPayload struct {
	TransferID string `json:"transfer_id"`
	Volume     string `json:"volume"`
	Path       string `json:"path,omitempty"`
}

// VolumeDownloadStartResult returns download metadata before chunk streaming begins.
type VolumeDownloadStartResult struct {
	TransferID  string `json:"transfer_id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	IsArchive   bool   `json:"is_archive"`
}

// VolumeDownloadChunkPayload requests the next chunk of an active volume download.
type VolumeDownloadChunkPayload struct {
	TransferID string `json:"transfer_id"`
	MaxBytes   int    `json:"max_bytes,omitempty"`
}

// VolumeDownloadChunkResult returns a base64-encoded chunk of a volume download.
type VolumeDownloadChunkResult struct {
	TransferID string `json:"transfer_id"`
	Seq        uint64 `json:"seq"`
	DataBase64 string `json:"data_base64,omitempty"`
	EOF        bool   `json:"eof"`
	BytesTotal int64  `json:"bytes_total,omitempty"`
}

// VolumeDownloadAbortPayload cancels an active volume download.
type VolumeDownloadAbortPayload struct {
	TransferID string `json:"transfer_id"`
}

// VolumeUploadStartPayload starts a chunked file upload into a volume.
type VolumeUploadStartPayload struct {
	TransferID string `json:"transfer_id"`
	Volume     string `json:"volume"`
	Path       string `json:"path"`
	CreateDirs bool   `json:"create_dirs,omitempty"`
}

// VolumeUploadChunkPayload delivers an ordered base64 chunk for a volume upload.
type VolumeUploadChunkPayload struct {
	TransferID string `json:"transfer_id"`
	Seq        uint64 `json:"seq"`
	DataBase64 string `json:"data_base64"`
}

// VolumeUploadFinishPayload finalizes a volume file upload.
type VolumeUploadFinishPayload struct {
	TransferID string `json:"transfer_id"`
}

// VolumeUploadAbortPayload cancels an in-progress volume upload.
type VolumeUploadAbortPayload struct {
	TransferID string `json:"transfer_id"`
}
