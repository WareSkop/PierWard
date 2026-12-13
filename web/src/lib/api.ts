export interface User {
  id: string;
  username: string;
  role: string;
}

export interface Agent {
  id: string;
  name: string;
  description?: string;
  hostname?: string;
  ip_address?: string;
  status: string;
  os: string;
  arch: string;
  runtime_type: string;
  rootless: boolean;
  proxy_agent_id?: string;
  last_seen_at: string;
  capabilities?: Record<string, unknown>;
}

export interface ReconfigureUpstreamRequest {
  target: string;
  target_type?: 'hub' | 'proxy';
  token?: string;
  use_tls?: boolean;
  fallback_timeout_sec?: number;
  remove_from_old_hub?: boolean;
}

export interface ReconfigureUpstreamResponse {
  target_url: string;
  result: {
    accepted: boolean;
    previous_url: string;
    target_url: string;
    fallback_timeout_sec: number;
    message?: string;
  };
}

export interface RemoteInstallRequest {
  host: string;
  port?: number;
  username: string;
  auth_method: 'password' | 'key';
  password?: string;
  private_key?: string;
  private_key_passphrase?: string;
  use_sudo?: boolean;
  agent_name?: string;
  stacks_dir?: string;
  replace_existing?: boolean;
  hub_url?: string;
  proxy_id?: string;
  proxy_url?: string;
}

export interface RemoteInstallResponse {
  hub_url: string;
  result: {
    agent_id: string;
    agent_name: string;
    target_host: string;
    arch: string;
    docker_version?: string;
    container_id?: string;
    connected: boolean;
    container_status?: string;
    container_logs?: string;
    steps: string[];
  };
}

export interface HostInterface {
  name: string;
  mac?: string;
  addresses?: string[];
  up: boolean;
}

export interface VolumeInfo {
  name: string;
  driver: string;
  mountpoint: string;
  created_at?: string;
  stack?: string;
  in_use: boolean;
  containers?: string[];
  labels?: Record<string, string>;
}

export interface VolumePruneResult {
  volumes_deleted: string[];
  space_reclaimed: number;
}

export interface VolumeFileEntry {
  name: string;
  path: string;
  is_dir: boolean;
  is_symlink?: boolean;
  size: number;
  mode: string;
  mod_time: string;
}

export interface PortabilityWarning {
  code: string;
  service?: string;
  detail: string;
  message: string;
}

export interface IPAllocation {
  id: string;
  network_id: string;
  network_name?: string;
  stack_id: string;
  stack_name?: string;
  service_name: string;
  ipv4_address: string;
}

export interface StackWeblink {
  id: string;
  label: string;
  url: string;
  via_proxy: boolean;
}

export interface Stack {
  id: string;
  name: string;
  agent_id: string;
  agent_name?: string;
  state: string;
  compose_yaml: string;
  env_plaintext?: string;
  override_yaml?: string;
  portability_warnings: PortabilityWarning[];
  allocations?: IPAllocation[];
  weblinks?: StackWeblink[];
  last_deployed_at?: string;
  updated_at: string;
}

export interface HostPortBinding {
  protocol: string;
  host_ip: string;
  host_port: number;
  container_port?: number;
  container_name: string;
}

export interface ContainerInfo {
  id: string;
  name: string;
  image: string;
  stack?: string;
  service?: string;
  working_dir?: string;
  config_files?: string;
  env_file?: string;
  state: string;
  status: string;
  health?: string;
  ports?: HostPortBinding[];
}

export interface UnmanagedContainer extends ContainerInfo {
  agent_id: string;
  agent_name: string;
  compose_project?: string;
  is_pierward_self: boolean;
}

export interface AdoptEnvFileHint {
  status: 'detected' | 'probable' | 'unknown';
  path?: string;
  config_files?: string;
  working_dir?: string;
  explanation: string;
}

export interface AdoptEnvVar {
  key: string;
  value: string;
  service: string;
  source: 'container' | 'image_default';
}

export interface AdoptManualItem {
  code: string;
  severity: 'info' | 'warning' | 'critical';
  title: string;
  description: string;
  service?: string;
}

export interface AdoptPreviewResult {
  stack_name: string;
  compose_yaml: string;
  env_plaintext: string;
  env_file_hints?: AdoptEnvFileHint[];
  extracted_env?: AdoptEnvVar[];
  image_default_env?: AdoptEnvVar[];
  resolved_hints?: AdoptManualItem[];
  manual_checklist?: AdoptManualItem[];
  portability_warnings?: PortabilityWarning[];
  external_networks?: string[];
  external_volumes?: string[];
}

export interface AdoptApplyRequest {
  stack_name: string;
  container_ids: string[];
  compose_yaml: string;
  env_plaintext: string;
  stop_old: boolean;
  remove_old: boolean;
  deploy: boolean;
}

export interface AdoptApplyResponse {
  stack: Stack;
  cutover: {
    stopped_old: boolean;
    removed_old: boolean;
    backup_names?: string[];
  };
}

export interface ContainerStats {
  container_id: string;
  container_name?: string;
  stack_name?: string;
  ts: string;
  cpu_percent: number;
  mem_usage_bytes: number;
  mem_limit_bytes: number;
  pids: number;
}

export interface ContainerMinuteBucket {
  minute: string;
  cpu_avg: number;
  cpu_max: number;
  mem_avg: number;
  mem_max: number;
  mem_limit: number;
  samples: number;
}

export interface NetworkRecord {
  id: string;
  name: string;
  driver: 'bridge' | 'macvlan' | 'ipvlan';
  ipvlan_mode?: string;
  subnet: string;
  gateway?: string;
  ip_range?: string;
  vlan_id?: number;
  internal: boolean;
  agent_bindings: Record<string, string>;
}

export interface KeyStatus {
  has_public_key: boolean;
  has_private_key: boolean;
  public_key?: string;
  persisted: boolean;
}

export interface GitConfig {
  remote_url: string;
  branch: string;
  auth_type: 'none' | 'https_pat' | 'ssh_key';
  https_username?: string;
  has_credentials: boolean;
  auto_push: boolean;
  status: string;
  last_commit_sha?: string;
  last_sync_at?: string;
  last_error?: string;
  conflict_files?: string[];
  updated_at?: string;
}

export interface GitCommit {
  sha: string;
  short_sha: string;
  author: string;
  date: string;
  message: string;
}

export interface BackupTarget {
  id: string;
  name: string;
  type: 'rest' | 'sftp' | 'smb' | 'nfs' | 'local' | 'hub';
  uri: string;
  mount_root?: string;
  marker_file?: string;
  require_mountpoint: boolean;
  has_credentials: boolean;
  created_at: string;
}

export interface ScriptParamDef {
  name: string;
  default_value?: string;
  description?: string;
}

export interface ScriptTemplate {
  id: string;
  name: string;
  description: string;
  category: string;
  target: 'host' | 'container';
  shell: string;
  script: string;
  params: ScriptParamDef[];
  timeout_sec: number;
  is_builtin: boolean;
  created_at: string;
  updated_at: string;
}

export interface BackupHookBinding {
  id: string;
  template_id: string;
  phase: 'pre_backup' | 'post_backup' | 'pre_restore' | 'post_restore';
  service?: string;
  params?: Record<string, string>;
  timeout_sec?: number;
  run_on_error?: boolean;
  enabled: boolean;
}

export interface BackupPolicy {
  id: string;
  stack_id: string;
  stack_name?: string;
  target_id: string;
  target_name?: string;
  schedule_cron: string;
  strategy_overrides: {
    service: string;
    strategy: 'dump' | 'stop' | 'none';
    db_type?: string;
    db_user?: string;
    db_password_env?: string;
    db_name?: string;
    db_path?: string;
    exclude_volume?: boolean;
  }[];
  hooks?: BackupHookBinding[];
  excludes: string[];
  keep_daily: number;
  keep_weekly: number;
  keep_monthly: number;
  prune: boolean;
  enabled: boolean;
  last_run_at?: string;
}

export interface BackupRun {
  id: string;
  policy_id?: string;
  stack_id: string;
  stack_name: string;
  agent_id: string;
  target_id: string;
  trigger: string;
  status: string;
  snapshot_id?: string;
  bytes_added: number;
  duration_ms: number;
  error_message?: string;
  started_at: string;
  finished_at?: string;
}

export interface BackupSnapshot {
  id: string;
  short_id: string;
  time: string;
  hostname: string;
  tags?: string[];
  paths?: string[];
}

export interface NotificationChannel {
  id: string;
  name: string;
  type: 'webhook' | 'ntfy' | 'discord';
  endpoint: string;
  has_credentials: boolean;
  enabled: boolean;
  created_at: string;
}

export interface UpdatePolicy {
  id?: string;
  stack_id: string;
  stack_name?: string;
  mode: 'off' | 'notify' | 'auto';
  image_delivery?: 'agent_pull' | 'hub_push';
  schedule_cron: string;
  tag_strategy: 'same_tag' | 'semver_patch' | 'semver_minor';
  allow_prerelease: boolean;
  pre_update_backup: boolean;
  healthcheck_timeout_sec: number;
  auto_rollback: boolean;
  exclude_services: string[];
  last_checked_at?: string;
}

export interface RegistryRecord {
  id: string;
  name: string;
  registry_host: string;
  username: string;
  has_secret: boolean;
  plain_http: boolean;
  insecure_skip_tls: boolean;
  created_at: string;
  updated_at: string;
}

export interface ImageInfo {
  id: string;
  repo_tags?: string[];
  repo_digests?: string[];
  size: number;
  created: number;
}

export interface AgentImageUpdateItem {
  image_id: string;
  repo_tag: string;
  size: number;
  local_digest?: string;
  remote_digest?: string;
  remote_config_digest?: string;
  update_available: boolean;
  error?: string;
}

export interface ImageLoadResult {
  upload_id: string;
  loaded_images?: string[];
  output?: string;
  bytes_transferred: number;
  sha256?: string;
  duration_ms: number;
}

export interface ServiceUpdateCandidate {
  service_name: string;
  image_ref: string;
  target_image_ref?: string;
  local_digest?: string;
  remote_digest?: string;
  update_available: boolean;
  skipped?: boolean;
  skip_reason?: string;
  error?: string;
}

export interface UpdateCheckResult {
  stack_name: string;
  services: ServiceUpdateCandidate[];
  checked_at: string;
}

export interface UpdateEvent {
  id: string;
  stack_id: string;
  stack_name: string;
  service_name: string;
  image_ref: string;
  old_digest?: string;
  new_digest?: string;
  status: string;
  message?: string;
  created_at: string;
}

export interface SystemUpdateConfig {
  github_repo: string;
  check_interval_min: number;
  latest_version: string;
  latest_tag: string;
  release_url: string;
  release_notes: string;
  last_checked_at: string;
  last_error: string;
  updated_at: string;
}

export interface GitHubReleaseInfo {
  repo_url: string;
  owner: string;
  repo: string;
  tag_name: string;
  version: string;
  name: string;
  body: string;
  html_url: string;
  published_at: string;
  hub_image: string;
  agent_image: string;
}

export interface SystemHubStatus {
  current_version: string;
  latest_version?: string;
  update_available: boolean;
  deploy_mode: string;
  os: string;
  arch: string;
  can_self_update: boolean;
  self_update_note?: string;
  asset_name?: string;
  asset_available: boolean;
  image_ref?: string;
}

export interface SystemComponentStatus {
  id: string;
  name: string;
  role: 'proxy' | 'agent';
  status: string;
  deploy_mode: string;
  os: string;
  arch: string;
  proxy_agent_id?: string;
  current_version: string;
  latest_version?: string;
  update_available: boolean;
  asset_available: boolean;
  asset_name?: string;
  image_ref?: string;
  note?: string;
}

export interface SystemUpdateStep {
  id: string;
  role: 'hub' | 'proxy' | 'agent';
  name: string;
  deploy_mode?: string;
  os?: string;
  arch?: string;
  proxy_agent_id?: string;
  from_version: string;
  target_version: string;
  status: 'pending' | 'updating' | 'reconnecting' | 'updated' | 'failed' | 'skipped' | 'manual_required';
  message?: string;
  updated_at?: string;
}

export interface SystemUpdateJob {
  id: string;
  target_version: string;
  target_tag: string;
  status: 'running' | 'completed' | 'partial' | 'failed';
  current_phase: string;
  include_hub: boolean;
  steps: SystemUpdateStep[];
  error_message?: string;
  started_by?: string;
  started_at: string;
  finished_at?: string;
  updated_at: string;
}

export interface SystemUpdatesStatus {
  config: SystemUpdateConfig;
  release?: GitHubReleaseInfo;
  hub: SystemHubStatus;
  proxies: SystemComponentStatus[];
  agents: SystemComponentStatus[];
  updates_available_count: number;
  active_job?: SystemUpdateJob;
  recent_jobs: SystemUpdateJob[];
}

export interface LogRecord {
  agent_id: string;
  stack_name: string;
  container_name: string;
  container_id?: string;
  stream: string;
  timestamp: string;
  line: string;
}

export interface LogRetentionPolicy {
  agent_id: string;
  max_age_days: number;
  max_size_mb: number;
  updated_at?: string;
}

export interface LogRetentionStats {
  deleted_files: number;
  freed_bytes: number;
  remaining_bytes: number;
}

export interface MetricPoint {
  timestamp: string;
  resolution: 'raw' | 'rollup';
  cpu_percent: number;
  cpu_max_percent?: number;
  load1?: number;
  mem_used_bytes: number;
  mem_max_bytes?: number;
  mem_total_bytes: number;
  disk_used_bytes: number;
  disk_total_bytes: number;
  net_rx_bytes?: number;
  net_tx_bytes?: number;
  net_rx_rate_bps?: number;
  net_tx_rate_bps?: number;
  blk_read_bytes?: number;
  blk_write_bytes?: number;
  pids?: number;
  sample_count?: number;
}

export class ApiError extends Error {
  code: string;
  constructor(code: string, message: string) {
    super(message);
    this.code = code;
  }
}

async function req<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    credentials: 'include',
    headers: {
      'Content-Type': 'application/json',
      ...(init?.headers ?? {}),
    },
    ...init,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    const err = data?.error;
    throw new ApiError(err?.code ?? 'HTTP_ERROR', err?.message ?? `HTTP ${res.status}`);
  }
  return data as T;
}

export const api = {
  health: () => req<{ status: string; version: string; setup_required: boolean }>('/api/v1/health'),
  setup: (username: string, password: string) =>
    req<{ user: User }>('/api/v1/auth/setup', { method: 'POST', body: JSON.stringify({ username, password }) }),
  login: (username: string, password: string) =>
    req<{ user: User }>('/api/v1/auth/login', { method: 'POST', body: JSON.stringify({ username, password }) }),
  logout: () => req<{ ok: boolean }>('/api/v1/auth/logout', { method: 'POST' }),
  me: () => req<{ user: User }>('/api/v1/auth/me'),

  listAgents: () => req<{ agents: Agent[] }>('/api/v1/agents'),
  updateAgent: (agentId: string, payload: { name?: string; description?: string }) =>
    req<{ agent: Agent }>(`/api/v1/agents/${encodeURIComponent(agentId)}`, {
      method: 'PATCH',
      body: JSON.stringify(payload),
    }),
  deleteAgent: (agentId: string, force = true) =>
    req<{ deleted: boolean }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}${force ? '?force=true' : ''}`,
      { method: 'DELETE' },
    ),
  remoteInstallAgent: (payload: RemoteInstallRequest) =>
    req<RemoteInstallResponse>('/api/v1/agents/remote-install', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  createEnrollToken: (agent_name: string, proxy_url = '', platform = '') =>
    req<{
      agent_id: string;
      agent_name: string;
      platform?: string;
      token: string;
      expires_at: string;
      command: string;
      docker_command?: string;
      proxy_docker_command?: string;
      compose_yaml?: string;
      binary_command?: string;
      proxy_command?: string;
      proxy_install_command?: string;
    }>('/api/v1/agents/enroll-token', { method: 'POST', body: JSON.stringify({ agent_name, proxy_url, platform }) }),
  selfUpdateAgent: (agentId: string, payload: { target_version?: string; image_ref?: string } = {}) =>
    req<{ result: { agent_id: string; deploy_mode: string; status: string; message?: string } }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/self-update`,
      { method: 'POST', body: JSON.stringify(payload) },
    ),
  reconfigureAgentUpstream: (agentId: string, payload: ReconfigureUpstreamRequest) =>
    req<ReconfigureUpstreamResponse>(`/api/v1/agents/${encodeURIComponent(agentId)}/upstream`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  dismissAgentUpstreamError: (agentId: string) =>
    req<{ ok: boolean }>(`/api/v1/agents/${encodeURIComponent(agentId)}/upstream-error`, {
      method: 'DELETE',
    }),
  agentInterfaces: (agentId: string) =>
    req<{ interfaces: HostInterface[] }>(`/api/v1/agents/${encodeURIComponent(agentId)}/interfaces`),
  listAgentVolumes: (agentId: string, stackFilter = '') => {
    const q = stackFilter ? `?stack=${encodeURIComponent(stackFilter)}` : '';
    return req<{ volumes: VolumeInfo[] }>(`/api/v1/agents/${encodeURIComponent(agentId)}/volumes${q}`);
  },
  createAgentVolume: (
    agentId: string,
    payload: { name: string; driver?: string; driver_opts?: Record<string, string>; labels?: Record<string, string> },
  ) =>
    req<{ volume: VolumeInfo }>(`/api/v1/agents/${encodeURIComponent(agentId)}/volumes`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  deleteAgentVolume: (agentId: string, name: string, force = false) =>
    req<{ deleted: boolean }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/volumes/${encodeURIComponent(name)}?force=${force}`,
      { method: 'DELETE' },
    ),
  pruneAgentVolumes: (agentId: string) =>
    req<{ result: VolumePruneResult }>(`/api/v1/agents/${encodeURIComponent(agentId)}/volumes/prune`, {
      method: 'POST',
    }),
  listVolumeFiles: (agentId: string, volumeName: string, path = '') => {
    const q = path ? `?path=${encodeURIComponent(path)}` : '';
    return req<{ volume: string; path: string; entries: VolumeFileEntry[] }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/volumes/${encodeURIComponent(volumeName)}/files${q}`,
    );
  },
  readVolumeFile: (agentId: string, volumeName: string, path: string) =>
    req<{ path: string; size: number; is_binary: boolean; content: string; content_base64: string }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/volumes/${encodeURIComponent(volumeName)}/file?path=${encodeURIComponent(path)}`,
    ),
  writeVolumeFile: (agentId: string, volumeName: string, path: string, content: string, create_dirs = true) =>
    req<{ file: { path: string; size: number } }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/volumes/${encodeURIComponent(volumeName)}/file`,
      { method: 'PUT', body: JSON.stringify({ path, content, create_dirs }) },
    ),
  mkdirVolumeFile: (agentId: string, volumeName: string, path: string) =>
    req<{ path: string; created: boolean }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/volumes/${encodeURIComponent(volumeName)}/mkdir`,
      { method: 'POST', body: JSON.stringify({ path }) },
    ),
  deleteVolumeFile: (agentId: string, volumeName: string, path: string, recursive = false) =>
    req<{ path: string; deleted: boolean }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/volumes/${encodeURIComponent(volumeName)}/files?path=${encodeURIComponent(path)}&recursive=${recursive}`,
      { method: 'DELETE' },
    ),
  volumeDownloadUrl: (agentId: string, volumeName: string, path = '') => {
    const q = path ? `?path=${encodeURIComponent(path)}` : '';
    return `/api/v1/agents/${encodeURIComponent(agentId)}/volumes/${encodeURIComponent(volumeName)}/download${q}`;
  },
  uploadVolumeFiles: async (
    agentId: string,
    volumeName: string,
    dir: string,
    items: { file: File; relativePath: string }[],
  ): Promise<{ uploaded: { path: string; size: number }[] }> => {
    const fd = new FormData();
    fd.append('dir', dir);
    for (const item of items) {
      fd.append('relative_paths', item.relativePath);
      fd.append('files', item.file, item.file.name);
    }
    const res = await fetch(
      `/api/v1/agents/${encodeURIComponent(agentId)}/volumes/${encodeURIComponent(volumeName)}/upload`,
      { method: 'POST', credentials: 'include', body: fd },
    );
    const text = await res.text();
    const data = text ? JSON.parse(text) : {};
    if (!res.ok) {
      throw new Error(data?.error?.message || `Upload failed (${res.status})`);
    }
    return data;
  },
  containerAction: (agentId: string, cid: string, action: string) =>
    req<{ ok: boolean }>(`/api/v1/agents/${encodeURIComponent(agentId)}/containers/${encodeURIComponent(cid)}/action`, {
      method: 'POST',
      body: JSON.stringify({ action }),
    }),
  listUnmanagedContainers: () => req<{ containers: UnmanagedContainer[] }>('/api/v1/containers/unmanaged'),
  adoptPreview: (agentId: string, containerIds: string[], stackName = '') =>
    req<{ preview: AdoptPreviewResult }>(`/api/v1/agents/${encodeURIComponent(agentId)}/containers/adopt/preview`, {
      method: 'POST',
      body: JSON.stringify({ container_ids: containerIds, stack_name: stackName }),
    }),
  adoptApply: (agentId: string, payload: AdoptApplyRequest) =>
    req<AdoptApplyResponse>(`/api/v1/agents/${encodeURIComponent(agentId)}/containers/adopt/apply`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  listStacks: () => req<{ stacks: Stack[] }>('/api/v1/stacks'),
  getStack: (id: string) =>
    req<{
      stack: Stack;
      containers: ContainerInfo[];
      container_stats?: Record<string, ContainerStats>;
      container_history?: Record<string, ContainerMinuteBucket[]>;
      agent_host_ips?: string[];
    }>(`/api/v1/stacks/${encodeURIComponent(id)}`),
  saveStackWeblinks: (id: string, weblinks: StackWeblink[]) =>
    req<{ weblinks: StackWeblink[] }>(`/api/v1/stacks/${encodeURIComponent(id)}/weblinks`, {
      method: 'PUT',
      body: JSON.stringify({ weblinks }),
    }),
  createStack: (payload: {
    name: string;
    agent_id: string;
    compose_yaml: string;
    env_plaintext?: string;
    allocations?: { network_id: string; service_name: string; ipv4_address?: string }[];
  }) => req<{ stack: Stack }>('/api/v1/stacks', { method: 'POST', body: JSON.stringify(payload) }),
  updateStack: (id: string, payload: { name?: string; agent_id?: string; compose_yaml?: string; env_plaintext?: string }) =>
    req<{ stack: Stack }>(`/api/v1/stacks/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(payload) }),
  deleteStack: (id: string, removeVolumes = false) =>
    req<{ deleted: boolean }>(`/api/v1/stacks/${encodeURIComponent(id)}?remove_volumes=${removeVolumes}`, { method: 'DELETE' }),
  deployStack: (id: string) => req<{ stack: Stack }>(`/api/v1/stacks/${encodeURIComponent(id)}/deploy`, { method: 'POST' }),
  stopStack: (id: string) => req<{ stack: Stack }>(`/api/v1/stacks/${encodeURIComponent(id)}/stop`, { method: 'POST' }),
  restartStack: (id: string) => req<{ stack: Stack }>(`/api/v1/stacks/${encodeURIComponent(id)}/restart`, { method: 'POST' }),
  migrateStack: (
    id: string,
    payload: { target_agent_id: string; dry_run?: boolean; target_id?: string; target_path?: string; post_webhook_url?: string },
  ) =>
    req<{
      dry_run?: boolean;
      preflight: { ok: boolean; errors: string[]; warnings: string[]; checked_ports?: number[] };
      snapshot_id?: string;
      steps?: { step: string; status: string; message?: string }[];
      stack?: Stack;
    }>(`/api/v1/stacks/${encodeURIComponent(id)}/migrate`, { method: 'POST', body: JSON.stringify(payload) }),
  failoverStack: (
    id: string,
    payload: { target_agent_id: string; target_id?: string; snapshot_id?: string; target_path?: string; post_webhook_url?: string },
  ) =>
    req<{
      preflight: { ok: boolean; errors: string[]; warnings: string[] };
      snapshot_id?: string;
      stack?: Stack;
    }>(`/api/v1/stacks/${encodeURIComponent(id)}/failover`, { method: 'POST', body: JSON.stringify(payload) }),
  effectiveCompose: (id: string) =>
    req<{ effective_compose: string; override_yaml: string }>(`/api/v1/stacks/${encodeURIComponent(id)}/effective-compose`),

  listNetworks: () => req<{ networks: NetworkRecord[] }>('/api/v1/networks'),
  createNetwork: (payload: Omit<NetworkRecord, 'id'>) =>
    req<{ network: NetworkRecord }>('/api/v1/networks', { method: 'POST', body: JSON.stringify(payload) }),
  updateNetwork: (id: string, payload: Partial<NetworkRecord>) =>
    req<{ network: NetworkRecord }>(`/api/v1/networks/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(payload) }),
  deleteNetwork: (id: string) => req<{ deleted: boolean }>(`/api/v1/networks/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  listAllocations: (networkId: string) =>
    req<{ allocations: IPAllocation[] }>(`/api/v1/networks/${encodeURIComponent(networkId)}/allocations`),
  createAllocation: (networkId: string, payload: { stack_id: string; service_name: string; ipv4_address?: string }) =>
    req<{ allocation: IPAllocation }>(`/api/v1/networks/${encodeURIComponent(networkId)}/allocations`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  deleteAllocation: (networkId: string, allocId: string) =>
    req<{ deleted: boolean }>(`/api/v1/networks/${encodeURIComponent(networkId)}/allocations/${encodeURIComponent(allocId)}`, {
      method: 'DELETE',
    }),

  convertDockerRun: (command: string) =>
    req<{ compose_yaml: string }>('/api/v1/tools/convert-docker-run', {
      method: 'POST',
      body: JSON.stringify({ command }),
    }),

  gitConfig: () => req<{ config: GitConfig }>('/api/v1/git/config'),
  saveGitConfig: (payload: {
    remote_url: string;
    branch: string;
    auth_type: 'none' | 'https_pat' | 'ssh_key';
    https_username?: string;
    https_pat?: string;
    ssh_private_key?: string;
    auto_push: boolean;
  }) => req<{ config: GitConfig; sync_warning?: string }>('/api/v1/git/config', { method: 'PUT', body: JSON.stringify(payload) }),
  gitSync: () => req<{ config: GitConfig }>('/api/v1/git/sync', { method: 'POST' }),
  gitHistory: (stack = '', limit = 50) => {
    const params = new URLSearchParams({ limit: String(limit) });
    if (stack) params.set('stack', stack);
    return req<{ commits: GitCommit[] }>(`/api/v1/git/history?${params.toString()}`);
  },
  gitDiff: (sha: string) => req<{ sha: string; diff: string }>(`/api/v1/git/diff?sha=${encodeURIComponent(sha)}`),
  gitRollback: (stack_name: string, commit_sha: string) =>
    req<{ commit_sha: string; stack?: Stack }>('/api/v1/git/rollback', {
      method: 'POST',
      body: JSON.stringify({ stack_name, commit_sha }),
    }),

  secretsKeyStatus: () => req<{ status: KeyStatus }>('/api/v1/secrets/key-status'),
  generateAgeKey: (persist = true) =>
    req<{ public_key: string; private_key: string; status: KeyStatus }>('/api/v1/secrets/generate-key', {
      method: 'POST',
      body: JSON.stringify({ persist }),
    }),
  importAgeKey: (payload: { public_key?: string; private_key?: string; persist?: boolean }) =>
    req<{ status: KeyStatus }>('/api/v1/secrets/import-key', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  recoverFromGit: (payload: {
    git_url: string;
    branch?: string;
    auth_type?: 'none' | 'https_pat' | 'ssh_key';
    https_username?: string;
    https_pat?: string;
    ssh_private_key?: string;
    age_private_key: string;
    persist_key?: boolean;
  }) =>
    req<{ recovered_stacks: number; recovered_networks: number; recovered_agents: number; key_status: KeyStatus }>(
      '/api/v1/secrets/recover',
      { method: 'POST', body: JSON.stringify(payload) },
    ),

  listBackupTargets: () => req<{ targets: BackupTarget[] }>('/api/v1/backup/targets'),
  createBackupTarget: (payload: {
    name: string;
    type: 'rest' | 'sftp' | 'smb' | 'nfs' | 'local' | 'hub';
    uri: string;
    mount_root?: string;
    marker_file?: string;
    require_mountpoint?: boolean;
    restic_password?: string;
    sftp_key?: string;
    rest_username?: string;
    rest_password?: string;
  }) => req<{ target: BackupTarget }>('/api/v1/backup/targets', { method: 'POST', body: JSON.stringify(payload) }),
  deleteBackupTarget: (id: string) =>
    req<{ deleted: boolean }>(`/api/v1/backup/targets/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  testBackupTarget: (id: string, agent_id?: string) =>
    req<{ result: { ok: boolean; restic_version?: string; repo_initialized: boolean; mount_verified: boolean; message?: string } }>(
      `/api/v1/backup/targets/${encodeURIComponent(id)}/test`,
      { method: 'POST', body: JSON.stringify({ agent_id }) },
    ),

  listBackupPolicies: () => req<{ policies: BackupPolicy[] }>('/api/v1/backup/policies'),
  createBackupPolicy: (payload: Partial<BackupPolicy> & { stack_id: string; target_id: string }) =>
    req<{ policy: BackupPolicy }>('/api/v1/backup/policies', { method: 'POST', body: JSON.stringify(payload) }),
  updateBackupPolicy: (id: string, payload: Partial<BackupPolicy>) =>
    req<{ policy: BackupPolicy }>(`/api/v1/backup/policies/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(payload) }),
  deleteBackupPolicy: (id: string) =>
    req<{ deleted: boolean }>(`/api/v1/backup/policies/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  listScriptTemplates: () => req<{ scripts: ScriptTemplate[] }>('/api/v1/backup/scripts'),
  createScriptTemplate: (payload: {
    name: string;
    description?: string;
    category?: string;
    target: 'host' | 'container';
    shell?: string;
    script: string;
    params?: ScriptParamDef[];
    timeout_sec?: number;
  }) => req<{ script: ScriptTemplate }>('/api/v1/backup/scripts', { method: 'POST', body: JSON.stringify(payload) }),
  updateScriptTemplate: (
    id: string,
    payload: {
      name: string;
      description?: string;
      category?: string;
      target: 'host' | 'container';
      shell?: string;
      script: string;
      params?: ScriptParamDef[];
      timeout_sec?: number;
    },
  ) => req<{ script: ScriptTemplate }>(`/api/v1/backup/scripts/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(payload) }),
  deleteScriptTemplate: (id: string) =>
    req<{ deleted: boolean }>(`/api/v1/backup/scripts/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  seedScriptTemplates: () =>
    req<{ inserted: number; scripts: ScriptTemplate[] }>('/api/v1/backup/scripts/seed', { method: 'POST', body: '{}' }),

  listBackupRuns: (stack_id = '', status = '') => {
    const p = new URLSearchParams();
    if (stack_id) p.set('stack_id', stack_id);
    if (status) p.set('status', status);
    return req<{ runs: BackupRun[] }>(`/api/v1/backup/runs?${p.toString()}`);
  },
  runBackupNow: (payload: { policy_id?: string; stack_id?: string; target_id?: string }) =>
    req<{ run: BackupRun }>('/api/v1/backup/run-now', { method: 'POST', body: JSON.stringify(payload) }),
  listBackupSnapshots: (target_id: string, stack_id = '', agent_id = '') => {
    const p = new URLSearchParams({ target_id });
    if (stack_id) p.set('stack_id', stack_id);
    if (agent_id) p.set('agent_id', agent_id);
    return req<{ snapshots: BackupSnapshot[] }>(`/api/v1/backup/snapshots?${p.toString()}`);
  },
  restoreBackup: (payload: {
    agent_id?: string;
    target_id: string;
    snapshot_id: string;
    mode?: 'folder' | 'container';
    target_path?: string;
    stack_id?: string;
    stack_name?: string;
    policy_id?: string;
    skip_hooks?: boolean;
    hooks?: BackupHookBinding[];
    include_paths?: string[];
  }) =>
    req<{
      result: {
        snapshot_id: string;
        target_path: string;
        mode?: string;
        restored: boolean;
        restored_paths?: string[];
        restored_volumes?: string[];
        restarted_containers?: string[];
        warnings?: string[];
        output?: string;
      };
    }>('/api/v1/backup/restore', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  backupRestoreWsURL: (params: {
    agent_id?: string;
    target_id: string;
    snapshot_id: string;
    mode: 'folder' | 'container';
    target_path?: string;
    stack_id?: string;
    stack_name?: string;
    policy_id?: string;
    skip_hooks?: boolean;
  }) => {
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const q = new URLSearchParams({
      target_id: params.target_id,
      snapshot_id: params.snapshot_id,
      mode: params.mode,
    });
    if (params.agent_id) q.set('agent_id', params.agent_id);
    if (params.target_path) q.set('target_path', params.target_path);
    if (params.stack_id) q.set('stack_id', params.stack_id);
    if (params.stack_name) q.set('stack_name', params.stack_name);
    if (params.policy_id) q.set('policy_id', params.policy_id);
    if (params.skip_hooks) q.set('skip_hooks', 'true');
    return `${proto}//${location.host}/api/v1/ws/backup/restore?${q.toString()}`;
  },
  backupMaintenance: (payload: {
    agent_id?: string;
    target_id: string;
    action: 'forget' | 'check' | 'unlock';
    stack_name?: string;
    read_data_subset?: string;
  }) => req<{ result: { action: string; output?: string } }>('/api/v1/backup/maintenance', {
    method: 'POST',
    body: JSON.stringify(payload),
  }),

  listNotificationChannels: () => req<{ channels: NotificationChannel[] }>('/api/v1/notifications/channels'),
  createNotificationChannel: (payload: {
    name: string;
    type: 'webhook' | 'ntfy' | 'discord';
    endpoint: string;
    secret?: string;
  }) => req<{ channel: NotificationChannel }>('/api/v1/notifications/channels', {
    method: 'POST',
    body: JSON.stringify(payload),
  }),
  deleteNotificationChannel: (id: string) =>
    req<{ deleted: boolean }>(`/api/v1/notifications/channels/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  testNotificationChannel: (channel_id: string) =>
    req<{ sent: boolean }>('/api/v1/notifications/test', { method: 'POST', body: JSON.stringify({ channel_id }) }),

  listUpdatePolicies: () => req<{ policies: UpdatePolicy[] }>('/api/v1/updates/policies'),
  saveUpdatePolicy: (stackId: string, payload: Partial<UpdatePolicy>) =>
    req<{ policy: UpdatePolicy }>(`/api/v1/updates/policies/${encodeURIComponent(stackId)}`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteUpdatePolicy: (stackId: string) =>
    req<{ deleted: boolean }>(`/api/v1/updates/policies/${encodeURIComponent(stackId)}`, {
      method: 'DELETE',
    }),
  checkUpdates: (stack_id = '') =>
    req<{ results: UpdateCheckResult[] }>('/api/v1/updates/check', {
      method: 'POST',
      body: JSON.stringify({ stack_id }),
    }),
  applyUpdates: (stack_id: string, services: string[] = []) =>
    req<{ result: { stack_name: string; outcomes: { service_name: string; status: string; message?: string }[] } }>(
      '/api/v1/updates/apply',
      { method: 'POST', body: JSON.stringify({ stack_id, services }) },
    ),
  listUpdateHistory: (stack_id = '') => {
    const q = stack_id ? `?stack_id=${encodeURIComponent(stack_id)}` : '';
    return req<{ events: UpdateEvent[] }>(`/api/v1/updates/history${q}`);
  },

  systemUpdatesStatus: () => req<SystemUpdatesStatus>('/api/v1/system/updates/status'),
  saveSystemUpdateConfig: (payload: { github_repo: string; check_interval_min?: number }) =>
    req<SystemUpdatesStatus>('/api/v1/system/updates/config', { method: 'PUT', body: JSON.stringify(payload) }),
  checkSystemUpdates: () => req<SystemUpdatesStatus>('/api/v1/system/updates/check', { method: 'POST' }),
  applySystemUpdates: (payload: {
    scope?: 'chain' | 'chain_without_hub' | 'hub' | 'proxies' | 'agents' | 'single';
    target_id?: string;
    force?: boolean;
  }) => req<{ job: SystemUpdateJob }>('/api/v1/system/updates/apply', { method: 'POST', body: JSON.stringify(payload) }),
  listSystemUpdateJobs: () => req<{ jobs: SystemUpdateJob[] }>('/api/v1/system/updates/jobs'),

  listRegistries: () => req<{ registries: RegistryRecord[] }>('/api/v1/registries'),
  createRegistry: (payload: {
    name: string;
    registry_host: string;
    username?: string;
    secret?: string;
    plain_http?: boolean;
    insecure_skip_tls?: boolean;
  }) => req<{ registry: RegistryRecord }>('/api/v1/registries', { method: 'POST', body: JSON.stringify(payload) }),
  updateRegistry: (
    id: string,
    payload: {
      name?: string;
      registry_host?: string;
      username?: string;
      secret?: string;
      plain_http?: boolean;
      insecure_skip_tls?: boolean;
    },
  ) =>
    req<{ registry: RegistryRecord }>(`/api/v1/registries/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteRegistry: (id: string) =>
    req<{ deleted: boolean }>(`/api/v1/registries/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  testRegistry: (id: string) =>
    req<{ ok: boolean; message?: string }>(`/api/v1/registries/${encodeURIComponent(id)}/test`, { method: 'POST' }),

  listAgentImages: (agentId: string) =>
    req<{ images: ImageInfo[] }>(`/api/v1/agents/${encodeURIComponent(agentId)}/images`),
  checkAgentImageUpdates: (agentId: string) =>
    req<{ agent_id: string; checked_at: string; images: AgentImageUpdateItem[] }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/images/check-updates`,
      { method: 'POST' },
    ),
  pushAgentImage: (agentId: string, payload: { image_ref?: string; image_refs?: string[] }) =>
    req<{ result?: ImageLoadResult; results: ImageLoadResult[] }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/images/push`,
      { method: 'POST', body: JSON.stringify(payload) },
    ),
  removeAgentImage: (agentId: string, imageId: string, force = false) =>
    req<{ removed: boolean }>(
      `/api/v1/agents/${encodeURIComponent(agentId)}/images/${encodeURIComponent(imageId)}?force=${force}`,
      { method: 'DELETE' },
    ),
  uploadAgentImage: (
    agentId: string,
    file: File,
    onProgress?: (pct: number, loaded: number, total: number) => void,
  ): { promise: Promise<ImageLoadResult>; abort: () => void } => {
    const xhr = new XMLHttpRequest();
    const promise = new Promise<ImageLoadResult>((resolve, reject) => {
      xhr.open('POST', `/api/v1/agents/${encodeURIComponent(agentId)}/images/load`);
      xhr.withCredentials = true;
      xhr.upload.onprogress = (ev) => {
        if (onProgress) {
          const total = ev.lengthComputable ? ev.total : file.size;
          const pct = total > 0 ? Math.min(100, Math.round((ev.loaded / total) * 100)) : 0;
          onProgress(pct, ev.loaded, total);
        }
      };
      xhr.onload = () => {
        try {
          const data = JSON.parse(xhr.responseText || '{}');
          if (xhr.status >= 200 && xhr.status < 300) {
            resolve(data.result as ImageLoadResult);
          } else {
            reject(new ApiError(data?.error?.code ?? 'HTTP_ERROR', data?.error?.message ?? `HTTP ${xhr.status}`));
          }
        } catch {
          reject(new ApiError('HTTP_ERROR', `HTTP ${xhr.status}`));
        }
      };
      xhr.onerror = () => reject(new ApiError('NETWORK_ERROR', 'Netzwerkfehler beim Image-Upload'));
      xhr.onabort = () => reject(new ApiError('ABORTED', 'Image-Upload abgebrochen'));
      const form = new FormData();
      form.append('file', file);
      xhr.send(form);
    });
    return { promise, abort: () => xhr.abort() };
  },

  queryLogs: (params: {
    agent_id?: string;
    stack?: string;
    container?: string;
    stream?: string;
    search?: string;
    from?: string;
    to?: string;
    limit?: number;
  }) => {
    const qs = new URLSearchParams();
    if (params.agent_id) qs.set('agent_id', params.agent_id);
    if (params.stack) qs.set('stack', params.stack);
    if (params.container) qs.set('container', params.container);
    if (params.stream) qs.set('stream', params.stream);
    if (params.search) qs.set('search', params.search);
    if (params.from) qs.set('from', params.from);
    if (params.to) qs.set('to', params.to);
    if (params.limit) qs.set('limit', String(params.limit));
    return req<{ entries: LogRecord[]; count: number }>(`/api/v1/logs/query?${qs.toString()}`);
  },
  downloadLogsUrl: (params: {
    agent_id?: string;
    stack?: string;
    container?: string;
    stream?: string;
    search?: string;
    from?: string;
    to?: string;
    limit?: number;
  }) => {
    const qs = new URLSearchParams();
    if (params.agent_id) qs.set('agent_id', params.agent_id);
    if (params.stack) qs.set('stack', params.stack);
    if (params.container) qs.set('container', params.container);
    if (params.stream) qs.set('stream', params.stream);
    if (params.search) qs.set('search', params.search);
    if (params.from) qs.set('from', params.from);
    if (params.to) qs.set('to', params.to);
    if (params.limit) qs.set('limit', String(params.limit));
    return `/api/v1/logs/download?${qs.toString()}`;
  },
  getLogRetention: () =>
    req<{ policies: LogRetentionPolicy[]; default_max_age_days: number; default_max_size_mb: number }>(
      '/api/v1/logs/retention',
    ),
  saveLogRetention: (payload: { agent_id: string; max_age_days: number; max_size_mb: number }) =>
    req<{ policy: LogRetentionPolicy }>('/api/v1/logs/retention', {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  runLogRetention: () => req<{ stats: LogRetentionStats }>('/api/v1/logs/retention/run', { method: 'POST' }),
  getHostMetrics: (agentId: string, resolution: 'raw' | 'rollup' = 'raw', from = '1h') =>
    req<{ agent_id: string; resolution: string; points: MetricPoint[] }>(
      `/api/v1/metrics/host/${encodeURIComponent(agentId)}?resolution=${resolution}&from=${encodeURIComponent(from)}`,
    ),
  getContainerMetrics: (agentId: string, cid: string, resolution: 'raw' | 'rollup' = 'raw', from = '1h') =>
    req<{ agent_id: string; container_id: string; resolution: string; points: MetricPoint[] }>(
      `/api/v1/metrics/container/${encodeURIComponent(agentId)}/${encodeURIComponent(cid)}?resolution=${resolution}&from=${encodeURIComponent(from)}`,
    ),
};
