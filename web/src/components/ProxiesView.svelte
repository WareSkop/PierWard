<script lang="ts">
  import {
    api,
    type Agent,
    type SystemComponentStatus,
    type SystemUpdatesStatus,
  } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import { copyToClipboard } from '../lib/clipboard';
  import Icon from './Icon.svelte';
  import ProxyDetailCard from './ProxyDetailCard.svelte';
  import RemoteInstallModal from './RemoteInstallModal.svelte';

  interface Props {
    agents: Agent[];
    initialProxyId?: string | null;
    onInitialProxyConsumed?: () => void;
    onChanged: () => void;
  }

  let { agents, initialProxyId = null, onInitialProxyConsumed, onChanged }: Props = $props();

  let showEnrollModal = $state(false);
  let remoteInstallProxyId = $state<string | null>(null);
  let showMigrationTokenModal = $state(false);
  let migrationTokenName = $state('');
  let migrationToken = $state('');
  let migrationTokenExpiry = $state('');
  let copiedMigrationToken = $state(false);
  let generatingMigrationToken = $state(false);

  let newProxyName = $state('');
  let enrollTab = $state<'linux_script' | 'manual_cli'>('linux_script');
  let enrollInstallCommand = $state('');
  let enrollCommand = $state('');
  let enrollRawToken = $state('');
  let enrollExpiry = $state('');
  let copied = $state(false);
  let copiedToken = $state(false);
  let error = $state('');

  let activeEnrollText = $derived(
    enrollTab === 'linux_script' ? enrollInstallCommand || enrollCommand : enrollCommand,
  );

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
    return map;
  });

  let proxies = $derived(agents.filter((a) => a.runtime_type === 'proxy'));
  let runtimeAgents = $derived(agents.filter((a) => a.runtime_type !== 'proxy'));
  let onlineCount = $derived(proxies.filter((p) => p.status === 'online').length);
  let offlineCount = $derived(proxies.length - onlineCount);

  let downstreamByProxy = $derived.by(() => {
    const map: Record<string, Agent[]> = {};
    for (const ag of runtimeAgents) {
      if (ag.proxy_agent_id) {
        if (!map[ag.proxy_agent_id]) map[ag.proxy_agent_id] = [];
        map[ag.proxy_agent_id].push(ag);
      }
    }
    return map;
  });

  let filteredProxies = $derived(
    proxies.filter((px) => {
      if (statusFilter === 'online' && px.status !== 'online') return false;
      if (statusFilter === 'offline' && px.status === 'online') return false;

      const q = search.trim().toLowerCase();
      if (!q) return true;
      return (
        px.name.toLowerCase().includes(q) ||
        (px.ip_address ?? '').toLowerCase().includes(q) ||
        (px.description ?? '').toLowerCase().includes(q) ||
        (px.hostname ?? '').toLowerCase().includes(q) ||
        px.id.toLowerCase().includes(q)
      );
    }),
  );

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
    proxies.length;
    loadSystemUpdateStatus();
  });

  $effect(() => {
    if (initialProxyId) {
      expandedIds = { ...expandedIds, [initialProxyId]: true };
      onInitialProxyConsumed?.();
    }
  });

  $effect(() => {
    const switching = proxies.some(
      (px) => (px.capabilities?.upstream_switch as { state?: string } | undefined)?.state === 'switching',
    );
    if (!switching) return;
    const timer = setInterval(() => {
      onChanged();
    }, 5000);
    return () => clearInterval(timer);
  });

  $effect(() => {
    for (const px of proxies) {
      const upErr = px.capabilities?.upstream_error as { message?: string; failed_at?: string } | undefined;
      if (upErr?.message) {
        const key = upErr.failed_at || upErr.message;
        if (seenUpstreamErrors[px.id] !== key) {
          seenUpstreamErrors = { ...seenUpstreamErrors, [px.id]: key };
          toast.error(`${px.name}: ${upErr.message}`);
        }
      }
    }
  });

  async function generateEnroll() {
    error = '';
    copied = false;
    copiedToken = false;
    try {
      const res = await api.createEnrollToken(newProxyName.trim() || 'proxy-relay', '', '');
      enrollInstallCommand = res.proxy_install_command || '';
      enrollCommand = res.proxy_command || '';
      enrollRawToken = res.token || '';
      enrollExpiry = res.expires_at;
      enrollTab = 'linux_script';
      newProxyName = '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to generate proxy token';
    }
  }

  async function generateMigrationToken() {
    error = '';
    copiedMigrationToken = false;
    generatingMigrationToken = true;
    try {
      const res = await api.createEnrollToken(migrationTokenName.trim() || 'migrated-proxy', '', '');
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

  async function copyCommand() {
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
        <h2 class="text-base font-semibold text-white">Proxies ({filteredProxies.length} / {proxies.length})</h2>
        <p class="text-xs text-slate-400">
          Relay proxies bridge isolated subnets to the Hub. Expand any proxy to inspect relayed agents, reconfigure its upstream Hub, or trigger updates.
        </p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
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
          <span>Enroll Proxy</span>
        </button>
      </div>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
      <div class="space-y-1 md:col-span-2">
        <label
          for="proxy-search"
          title="Filter proxies by name, IP address, description, hostname, or proxy ID."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Search (Name, IP, Description)
        </label>
        <input
          id="proxy-search"
          bind:value={search}
          placeholder="Filter by name, IP address, or description..."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        />
      </div>

      <div class="space-y-1">
        <label for="proxy-status-filter" class="block text-[11px] font-medium text-slate-400">
          Status
        </label>
        <select
          id="proxy-status-filter"
          bind:value={statusFilter}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          <option value="all">All ({proxies.length})</option>
          <option value="online">Online ({onlineCount})</option>
          <option value="offline">Offline ({offlineCount})</option>
        </select>
      </div>
    </div>

    {#if filteredProxies.length === 0}
      <p class="text-xs text-slate-400">No proxies match the current filter.</p>
    {:else}
      <div class="space-y-2">
        {#each filteredProxies as px (px.id)}
          {@const upd = componentUpdatesById[px.id]}
          {@const proxyVersion = typeof px.capabilities?.agent_version === 'string' ? px.capabilities.agent_version : ''}
          {@const downstream = downstreamByProxy[px.id] ?? []}
          {@const isExpanded = Boolean(expandedIds[px.id])}
          <div class="rounded-xl border border-slate-800 bg-slate-950 px-4 py-3 text-xs space-y-3">
            <div class="flex flex-wrap items-center justify-between gap-3">
              <div class="space-y-1 min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <strong class="text-sm text-white">{px.name}</strong>
                  <span
                    class="rounded px-2 py-0.5 text-[11px] font-semibold {px.status === 'online'
                      ? 'bg-emerald-500/15 text-emerald-300'
                      : 'bg-slate-800 text-slate-400'}"
                  >
                    {px.status}
                  </span>
                  <span class="rounded bg-violet-500/15 px-1.5 py-0.5 text-[11px] text-violet-300">
                    {downstream.length} {downstream.length === 1 ? 'agent' : 'agents'}
                  </span>
                  {#if px.ip_address}
                    <span class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[11px] font-mono text-sky-300">
                      {px.ip_address}
                    </span>
                  {/if}
                  {#if px.hostname}
                    <span class="font-mono text-[11px] text-slate-400">{px.hostname}</span>
                  {/if}
                  {#if proxyVersion}
                    <span class="font-mono text-[11px] text-slate-400">v{proxyVersion}</span>
                  {/if}
                  {#if upd?.update_available}
                    <span class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[11px] text-amber-200">
                      Update → v{upd.latest_version}
                    </span>
                  {/if}
                </div>
                <div class="flex flex-wrap items-center gap-3 text-[11px] text-slate-400">
                  <span class="font-mono">{px.id}</span>
                  <span>{px.os}/{px.arch}</span>
                  {#if px.capabilities?.hub_url}
                    <span class="font-mono text-slate-300">Hub: {String(px.capabilities.hub_url)}</span>
                  {/if}
                  {#if px.description}
                    <span class="text-slate-300">— {px.description}</span>
                  {/if}
                </div>
              </div>

              <div class="flex items-center gap-2">
                <button
                  onclick={() => toggleExpanded(px.id)}
                  class="rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 px-3 py-1.5 text-slate-200"
                >
                  {isExpanded ? 'Hide Details' : 'Details'}
                </button>
              </div>
            </div>

            {#if isExpanded}
              <div class="border-t border-slate-800 pt-3">
                <ProxyDetailCard
                  proxy={px}
                  downstreamAgents={downstream}
                  componentUpdate={componentUpdatesById[px.id]}
                  hasGithubRepo={Boolean(sysStatus?.config?.github_repo)}
                  {onChanged}
                  onSystemUpdateTriggered={loadSystemUpdateStatus}
                  onRemoteInstall={(pid) => (remoteInstallProxyId = pid)}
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
  <div role="dialog" aria-modal="true" aria-label="Enroll Proxy" class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-xs p-4">
    <div class="w-full max-w-2xl rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl max-h-[90vh] overflow-y-auto">
      <div class="flex items-center justify-between gap-3">
        <div>
          <h2 class="text-base font-semibold text-white">Connect New Relay Proxy</h2>
          <p class="text-xs text-slate-400">
            Proxy-Agents connect outbound to the Hub via WebSocket and relay isolated subnet agents.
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

      <div class="space-y-1 text-xs">
        <label for="enroll-proxy-name" class="block text-[11px] font-medium text-slate-400">
          Proxy Name
        </label>
        <input
          id="enroll-proxy-name"
          bind:value={newProxyName}
          placeholder="e.g. dmz-proxy-01"
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100"
        />
      </div>

      <div class="flex items-center justify-end gap-2">
        <button
          type="button"
          onclick={generateEnroll}
          class="rounded-lg bg-sky-500 hover:bg-sky-400 px-4 py-2 text-xs font-semibold text-slate-950"
        >
          Generate Enrollment Command
        </button>
      </div>

      {#if enrollCommand || enrollInstallCommand}
        <div class="space-y-2.5 rounded-xl border border-slate-800 bg-slate-950 p-3 text-xs">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="inline-flex rounded-lg border border-slate-800 bg-slate-900 p-0.5 text-[11px]">
              <button
                type="button"
                onclick={() => {
                  enrollTab = 'linux_script';
                  copied = false;
                }}
                class="rounded-md px-2.5 py-1 transition {enrollTab === 'linux_script'
                  ? 'bg-sky-500 text-slate-950 font-semibold'
                  : 'text-slate-400 hover:text-slate-200'}"
              >
                Linux Installer (curl)
              </button>
              <button
                type="button"
                onclick={() => {
                  enrollTab = 'manual_cli';
                  copied = false;
                }}
                class="rounded-md px-2.5 py-1 transition {enrollTab === 'manual_cli'
                  ? 'bg-sky-500 text-slate-950 font-semibold'
                  : 'text-slate-400 hover:text-slate-200'}"
              >
                Manual Binary CLI
              </button>
            </div>
            <div class="flex items-center gap-2">
              <span class="text-[11px] text-slate-400">Valid until: {enrollExpiry}</span>
              <button
                type="button"
                onclick={copyCommand}
                class="rounded border border-slate-700 bg-slate-800 hover:bg-slate-700 px-2.5 py-1 text-[11px] text-slate-200"
              >
                {copied ? 'Copied!' : 'Copy Command'}
              </button>
            </div>
          </div>
          {#if enrollTab === 'linux_script'}
            <p class="text-[11px] text-slate-400">
              Interactive Linux wizard: downloads <code class="font-mono">pierward-proxy</code> directly from this Hub, lets you select the agent-facing network interface (for dual-NIC hosts), configures systemd, and supports in-place upgrades.
            </p>
          {/if}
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
          <pre class="overflow-x-auto rounded-lg bg-slate-900 p-3 font-mono text-[11px] text-sky-300 whitespace-pre-wrap break-all">{activeEnrollText}</pre>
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
          <h2 class="text-base font-semibold text-white">Create Proxy Migration Token</h2>
          <p class="text-xs text-slate-400">
            Generate a single-use enrollment token to migrate an existing Proxy-Agent from another Hub onto this Hub.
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
          <label for="mig-proxy-name" class="block text-[11px] font-medium text-slate-400">
            Proxy Name (optional)
          </label>
          <input
            id="mig-proxy-name"
            bind:value={migrationTokenName}
            placeholder="e.g. migrated-proxy"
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

{#if remoteInstallProxyId !== null}
  <RemoteInstallModal
    {proxies}
    initialProxyId={remoteInstallProxyId}
    onClose={() => (remoteInstallProxyId = null)}
    onInstalled={onChanged}
  />
{/if}
