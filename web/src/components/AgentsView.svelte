<script lang="ts">
  import {
    api,
    type Agent,
    type SystemComponentStatus,
    type SystemUpdatesStatus,
  } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import { copyToClipboard } from '../lib/clipboard';
  import AgentDetailCard from './AgentDetailCard.svelte';
  import RemoteInstallModal from './RemoteInstallModal.svelte';
  import Icon from './Icon.svelte';

  interface Props {
    agents: Agent[];
    initialAgentId?: string | null;
    onInitialAgentConsumed?: () => void;
    onChanged: () => void;
  }

  type EnrollMode = 'docker' | 'via_proxy' | 'compose' | 'binary' | 'proxy';

  let { agents, initialAgentId = null, onInitialAgentConsumed, onChanged }: Props = $props();

  let showEnrollModal = $state(false);
  let showRemoteInstallModal = $state(false);
  let showMigrationTokenModal = $state(false);
  let migrationTokenName = $state('');
  let migrationToken = $state('');
  let migrationTokenExpiry = $state('');
  let copiedMigrationToken = $state(false);
  let generatingMigrationToken = $state(false);

  let newAgentName = $state('');
  let enrollProxyUrl = $state('');
  let enrollPlatform = $state('');
  let enrollMode = $state<EnrollMode>('docker');
  let enrollDocker = $state('');
  let enrollViaProxy = $state('');
  let enrollCompose = $state('');
  let enrollBinary = $state('');
  let enrollProxy = $state('');
  let enrollRawToken = $state('');
  let enrollExpiry = $state('');
  let copied = $state(false);
  let copiedToken = $state(false);
  let error = $state('');

  // List filters & expandable details
  let search = $state('');
  let statusFilter = $state<'all' | 'online' | 'offline'>('all');
  let expandedIds = $state<Record<string, boolean>>({});
  let seenUpstreamErrors = $state<Record<string, string>>({});

  $effect(() => {
    if (error) toast.error(error);
  });

  let sysStatus = $state<SystemUpdatesStatus | null>(null);
  let componentUpdatesById = $derived.by(() => {
    const map: Record<string, SystemComponentStatus> = {};
    for (const p of sysStatus?.proxies ?? []) map[p.id] = p;
    for (const a of sysStatus?.agents ?? []) map[a.id] = a;
    return map;
  });

  let runtimeAgents = $derived(agents.filter((a) => a.runtime_type !== 'proxy'));
  let proxyAgents = $derived(agents.filter((a) => a.runtime_type === 'proxy'));
  let onlineCount = $derived(runtimeAgents.filter((a) => a.status === 'online').length);
  let offlineCount = $derived(runtimeAgents.length - onlineCount);

  let filteredAgents = $derived(
    runtimeAgents.filter((ag) => {
      if (statusFilter === 'online' && ag.status !== 'online') return false;
      if (statusFilter === 'offline' && ag.status === 'online') return false;

      const q = search.trim().toLowerCase();
      if (!q) return true;
      return (
        ag.name.toLowerCase().includes(q) ||
        (ag.ip_address ?? '').toLowerCase().includes(q) ||
        (ag.description ?? '').toLowerCase().includes(q) ||
        (ag.hostname ?? '').toLowerCase().includes(q) ||
        ag.id.toLowerCase().includes(q)
      );
    }),
  );

  $effect(() => {
    const switching = runtimeAgents.some(
      (ag) => (ag.capabilities?.upstream_switch as { state?: string } | undefined)?.state === 'switching',
    );
    if (!switching) return;
    const timer = setInterval(() => {
      onChanged();
    }, 5000);
    return () => clearInterval(timer);
  });

  $effect(() => {
    for (const ag of runtimeAgents) {
      const upErr = ag.capabilities?.upstream_error as { message?: string; failed_at?: string } | undefined;
      if (upErr?.message) {
        const key = upErr.failed_at || upErr.message;
        if (seenUpstreamErrors[ag.id] !== key) {
          seenUpstreamErrors = { ...seenUpstreamErrors, [ag.id]: key };
          toast.error(`${ag.name}: ${upErr.message}`);
        }
      }
    }
  });

  function toggleExpanded(id: string) {
    expandedIds = { ...expandedIds, [id]: !expandedIds[id] };
  }

  async function loadSystemUpdateStatus() {
    try {
      sysStatus = await api.systemUpdatesStatus();
    } catch {
      // optional
    }
  }

  $effect(() => {
    agents.length;
    loadSystemUpdateStatus();
  });

  $effect(() => {
    if (initialAgentId) {
      expandedIds = { ...expandedIds, [initialAgentId]: true };
      onInitialAgentConsumed?.();
    }
  });

  let activeEnrollText = $derived(
    enrollMode === 'docker'
      ? enrollDocker
      : enrollMode === 'via_proxy'
        ? enrollViaProxy
        : enrollMode === 'compose'
          ? enrollCompose
          : enrollMode === 'binary'
            ? enrollBinary
            : enrollProxy,
  );

  async function generateEnroll() {
    error = '';
    copied = false;
    copiedToken = false;
    try {
      const res = await api.createEnrollToken(newAgentName.trim() || 'remote-node', enrollProxyUrl.trim(), enrollPlatform);
      enrollDocker = res.docker_command || res.command;
      enrollViaProxy = res.proxy_docker_command || '';
      enrollCompose = res.compose_yaml || '';
      enrollBinary = res.binary_command || res.command;
      enrollProxy = res.proxy_install_command || res.proxy_command || '';
      enrollRawToken = res.token || '';
      enrollExpiry = res.expires_at;
      newAgentName = '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to generate token';
    }
  }

  async function generateMigrationToken() {
    error = '';
    copiedMigrationToken = false;
    generatingMigrationToken = true;
    try {
      const res = await api.createEnrollToken(migrationTokenName.trim() || 'migrated-agent', '', '');
      migrationToken = res.token || '';
      migrationTokenExpiry = res.expires_at;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to generate migration token';
    } finally {
      generatingMigrationToken = false;
    }
  }

  async function copyMigrationToken() {
    if (!migrationToken) return;
    try {
      await copyToClipboard(migrationToken);
      copiedMigrationToken = true;
      setTimeout(() => {
        copiedMigrationToken = false;
      }, 2000);
    } catch {
      error = 'Failed to write to clipboard';
    }
  }

  async function copyActiveSnippet() {
    if (!activeEnrollText) return;
    try {
      await copyToClipboard(activeEnrollText);
      copied = true;
      setTimeout(() => {
        copied = false;
      }, 2000);
    } catch {
      error = 'Failed to write to clipboard';
    }
  }
</script>

<div class="space-y-6">
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-white">Agents ({filteredAgents.length} / {runtimeAgents.length})</h2>
        <p class="text-xs text-slate-400">
          Filter by name, IP address, or description and expand any row to manage host interfaces, images, upstream Hub/Proxy routing, or updates.
        </p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <button
          type="button"
          onclick={() => (showRemoteInstallModal = true)}
          class="inline-flex items-center gap-1.5 rounded-lg border border-emerald-500/40 bg-emerald-500/10 hover:bg-emerald-500/20 px-3 py-2 text-xs font-semibold text-emerald-300"
        >
          <Icon name="terminal" size={14} />
          <span>Remote Install</span>
        </button>
        <button
          type="button"
          onclick={() => {
            migrationToken = '';
            migrationTokenExpiry = '';
            copiedMigrationToken = false;
            showMigrationTokenModal = true;
            void generateMigrationToken();
          }}
          class="inline-flex items-center gap-1.5 rounded-lg border border-violet-500/40 bg-violet-500/10 hover:bg-violet-500/20 px-3 py-2 text-xs font-semibold text-violet-300"
        >
          <Icon name="key" size={14} />
          <span>Migration Token</span>
        </button>
        <button
          type="button"
          onclick={() => (showEnrollModal = true)}
          class="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-2 text-xs font-semibold text-slate-950"
        >
          <Icon name="plus" size={14} />
          <span>Enroll Agent</span>
        </button>
      </div>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
      <div class="space-y-1 md:col-span-2">
        <label
          for="agent-search"
          title="Filter agents by name, IP address, description, hostname, or agent ID."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Search (Name, IP, Description)
        </label>
        <input
          id="agent-search"
          bind:value={search}
          placeholder="Filter by name, IP address, or description..."
          title="Filter agents by name, IP address, description, hostname, or agent ID."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        />
      </div>

      <div class="space-y-1">
        <label for="agent-status-filter" class="block text-[11px] font-medium text-slate-400">
          Status
        </label>
        <select
          id="agent-status-filter"
          bind:value={statusFilter}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          <option value="all">All ({runtimeAgents.length})</option>
          <option value="online">Online ({onlineCount})</option>
          <option value="offline">Offline ({offlineCount})</option>
        </select>
      </div>
    </div>

    {#if filteredAgents.length === 0}
      <p class="text-xs text-slate-400">No agents match the current filter.</p>
    {:else}
      <div class="space-y-2">
        {#each filteredAgents as ag (ag.id)}
          {@const upd = componentUpdatesById[ag.id]}
          {@const agentVersion = typeof ag.capabilities?.agent_version === 'string' ? ag.capabilities.agent_version : ''}
          {@const isExpanded = Boolean(expandedIds[ag.id])}
          <div class="rounded-xl border border-slate-800 bg-slate-950 px-4 py-3 text-xs space-y-3">
            <div class="flex flex-wrap items-center justify-between gap-3">
              <div class="space-y-1 min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <strong class="text-sm text-white">{ag.name}</strong>
                  <span
                    class="rounded px-2 py-0.5 text-[11px] font-semibold {ag.status === 'online'
                      ? 'bg-emerald-500/15 text-emerald-300'
                      : 'bg-slate-800 text-slate-400'}"
                  >
                    {ag.status}
                  </span>
                  <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[11px] text-slate-300">
                    {ag.runtime_type || 'unknown'}{ag.rootless ? ' (rootless)' : ''}
                  </span>
                  {#if ag.ip_address}
                    <span class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[11px] font-mono text-sky-300">
                      {ag.ip_address}
                    </span>
                  {/if}
                  {#if ag.hostname}
                    <span class="font-mono text-[11px] text-slate-400">{ag.hostname}</span>
                  {/if}
                  {#if ag.proxy_agent_id}
                    <span class="rounded bg-violet-500/15 px-1.5 py-0.5 text-[11px] text-violet-300">
                      via {ag.proxy_agent_id}
                    </span>
                  {/if}
                  {#if agentVersion}
                    <span class="font-mono text-[11px] text-slate-400">v{agentVersion}</span>
                  {/if}
                  {#if upd?.update_available}
                    <span class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[11px] text-amber-200">
                      Update → v{upd.latest_version}
                    </span>
                  {/if}
                </div>
                <div class="flex flex-wrap items-center gap-3 text-[11px] text-slate-400">
                  <span class="font-mono">{ag.id}</span>
                  <span>{ag.os}/{ag.arch}</span>
                  {#if ag.description}
                    <span class="text-slate-300">— {ag.description}</span>
                  {/if}
                </div>
              </div>

              <div class="flex items-center gap-2">
                <button
                  onclick={() => toggleExpanded(ag.id)}
                  class="rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 px-3 py-1.5 text-slate-200"
                >
                  {isExpanded ? 'Hide Details' : 'Details'}
                </button>
              </div>
            </div>

            {#if isExpanded}
              <div class="border-t border-slate-800 pt-3">
                <AgentDetailCard
                  agent={ag}
                  proxies={proxyAgents}
                  componentUpdate={componentUpdatesById[ag.id]}
                  hasGithubRepo={Boolean(sysStatus?.config?.github_repo)}
                  {onChanged}
                  onSystemUpdateTriggered={loadSystemUpdateStatus}
                />
              </div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
  </section>
</div>

{#if showEnrollModal}
  <div role="dialog" aria-modal="true" aria-label="Enroll Agent" class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-xs p-4">
    <div class="w-full max-w-3xl rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl max-h-[90vh] overflow-y-auto">
      <div class="flex items-center justify-between gap-3">
        <div>
          <h2 class="text-base font-semibold text-white">Connect New Server Agent</h2>
          <p class="text-xs text-slate-400">
            Agents connect outbound to the Hub via WebSocket — no open ports are required on target servers.
          </p>
        </div>
        <button
          type="button"
          onclick={() => (showEnrollModal = false)}
          aria-label="Close modal"
          class="rounded-lg p-1.5 text-slate-400 hover:text-white hover:bg-slate-800"
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
        <div class="space-y-1">
          <label for="enroll-agent-name" class="block text-[11px] font-medium text-slate-400">
            Agent Name
          </label>
          <input
            id="enroll-agent-name"
            bind:value={newAgentName}
            placeholder="e.g. homeserver-02"
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100"
          />
        </div>

        <div class="space-y-1">
          <label for="enroll-proxy-url" class="block text-[11px] font-medium text-slate-400">
            Proxy URL (optional)
          </label>
          <input
            id="enroll-proxy-url"
            bind:value={enrollProxyUrl}
            placeholder="e.g. http://192.168.10.5:8443"
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100 font-mono"
          />
        </div>

        <div class="space-y-1">
          <label for="enroll-platform" class="block text-[11px] font-medium text-slate-400">
            Target Platform
          </label>
          <select
            id="enroll-platform"
            bind:value={enrollPlatform}
            aria-label="Target Platform"
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100"
          >
            <option value="">Platform: Auto (Host Default)</option>
            <option value="linux/amd64">linux/amd64 (x86_64)</option>
            <option value="linux/arm64">linux/arm64 (ARM64 / aarch64)</option>
            <option value="linux/arm/v7">linux/arm/v7 (ARM 32-bit)</option>
          </select>
        </div>

        <div class="flex items-end">
          <button onclick={generateEnroll} class="w-full rounded-lg bg-sky-500 hover:bg-sky-400 px-4 py-2 text-xs font-semibold text-slate-950">
            Generate Enrollment Command
          </button>
        </div>
      </div>

      {#if error}
        <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
      {/if}

      {#if enrollDocker}
        <div class="rounded-xl border border-sky-500/30 bg-slate-950 p-3.5 space-y-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap gap-1.5">
              <button
                onclick={() => {
                  enrollMode = 'docker';
                  copied = false;
                }}
                class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'docker'
                  ? 'bg-sky-500 text-slate-950'
                  : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
              >
                Docker Container
              </button>
              <button
                onclick={() => {
                  enrollMode = 'via_proxy';
                  copied = false;
                }}
                class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'via_proxy'
                  ? 'bg-sky-500 text-slate-950'
                  : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
              >
                Via Proxy (Air-Gapped)
              </button>
              <button
                onclick={() => {
                  enrollMode = 'compose';
                  copied = false;
                }}
                class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'compose'
                  ? 'bg-sky-500 text-slate-950'
                  : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
              >
                Docker Compose
              </button>
              <button
                onclick={() => {
                  enrollMode = 'binary';
                  copied = false;
                }}
                class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'binary'
                  ? 'bg-sky-500 text-slate-950'
                  : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
              >
                Native Binary
              </button>
              <button
                onclick={() => {
                  enrollMode = 'proxy';
                  copied = false;
                }}
                class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'proxy'
                  ? 'bg-sky-500 text-slate-950'
                  : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
              >
                Proxy-Agent (DMZ / Windows)
              </button>
            </div>
            <button
              onclick={copyActiveSnippet}
              class="rounded-md border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-xs text-slate-200"
            >
              {copied ? 'Copied!' : 'Copy'}
            </button>
          </div>

          <div class="text-[11px] text-sky-300">
            One-time enrollment token (valid until {enrollExpiry} — persisted locally in /data after first start):
          </div>
          {#if enrollRawToken}
            <div class="flex items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-900 px-2.5 py-1.5 text-xs">
              <code class="font-mono text-emerald-300 truncate select-all">{enrollRawToken}</code>
              <button
                type="button"
                onclick={async () => {
                  try {
                    await copyToClipboard(enrollRawToken);
                    copiedToken = true;
                    setTimeout(() => (copiedToken = false), 2000);
                  } catch {
                    error = 'Failed to write to clipboard';
                  }
                }}
                class="shrink-0 rounded border border-slate-700 bg-slate-800 hover:bg-slate-700 px-2 py-0.5 text-[11px] text-slate-200"
              >
                {copiedToken ? 'Copied!' : 'Copy Token'}
              </button>
            </div>
          {/if}
          <pre class="text-xs text-slate-100 overflow-x-auto select-all">{activeEnrollText}</pre>
          {#if enrollMode === 'via_proxy'}
            <div class="text-[11px] text-amber-300/90">
              Note for Docker without a valid TLS certificate on the proxy: add <code>"insecure-registries": ["&lt;proxy-host&gt;:8443"]</code> once in <code>/etc/docker/daemon.json</code> and reload Docker.
            </div>
          {/if}
        </div>
      {/if}
    </div>
  </div>
{/if}

{#if showMigrationTokenModal}
  <div role="dialog" aria-modal="true" aria-label="Migration Token" class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-xs p-4">
    <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl">
      <div class="flex items-center justify-between gap-3">
        <div>
          <h2 class="text-base font-semibold text-white">Create Migration Token</h2>
          <p class="text-xs text-slate-400">
            Generate a single-use enrollment token to migrate an existing Agent from another Hub onto this Hub.
          </p>
        </div>
        <button
          type="button"
          onclick={() => (showMigrationTokenModal = false)}
          aria-label="Close modal"
          class="rounded-lg p-1.5 text-slate-400 hover:text-white hover:bg-slate-800"
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="flex items-end gap-2 text-xs">
        <div class="flex-1 space-y-1">
          <label for="mig-agent-name" class="block text-[11px] font-medium text-slate-400">
            Agent Name (optional)
          </label>
          <input
            id="mig-agent-name"
            bind:value={migrationTokenName}
            placeholder="e.g. migrated-node"
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100"
          />
        </div>
        <button
          type="button"
          onclick={generateMigrationToken}
          disabled={generatingMigrationToken}
          class="rounded-lg bg-violet-500 hover:bg-violet-400 disabled:opacity-50 px-3.5 py-2 text-xs font-semibold text-slate-950"
        >
          {generatingMigrationToken ? 'Generating...' : 'Regenerate'}
        </button>
      </div>

      {#if migrationToken}
        <div class="space-y-2 rounded-xl border border-slate-800 bg-slate-950 p-3 text-xs">
          <div class="flex items-center justify-between gap-2 text-[11px] text-slate-400">
            <span>Valid until: {migrationTokenExpiry}</span>
            <button
              type="button"
              onclick={copyMigrationToken}
              class="rounded border border-slate-700 bg-slate-800 hover:bg-slate-700 px-2.5 py-1 text-slate-200"
            >
              {copiedMigrationToken ? 'Copied!' : 'Copy Token'}
            </button>
          </div>
          <div class="rounded-lg bg-slate-900 px-3 py-2 font-mono text-xs text-emerald-300 break-all select-all">
            {migrationToken}
          </div>
        </div>
      {/if}
    </div>
  </div>
{/if}

{#if showRemoteInstallModal}
  <RemoteInstallModal
    proxies={proxyAgents}
    onClose={() => (showRemoteInstallModal = false)}
    onInstalled={onChanged}
  />
{/if}
