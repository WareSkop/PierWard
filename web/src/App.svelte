<script lang="ts">
  import { api, type Agent, type NetworkRecord, type User } from './lib/api';
  import AuthView from './components/AuthView.svelte';
  import StacksView from './components/StacksView.svelte';
  import AgentsView from './components/AgentsView.svelte';
  import NetworksView from './components/NetworksView.svelte';
  import GitSecretsView from './components/GitSecretsView.svelte';
  import BackupsView from './components/BackupsView.svelte';
  import UpdatesView from './components/UpdatesView.svelte';
  import ObservabilityView from './components/ObservabilityView.svelte';
  import ContainerConsole from './components/ContainerConsole.svelte';

  const urlParams = new URLSearchParams(location.search);
  const consoleMode = urlParams.get('console') === '1';
  const consoleAgentId = urlParams.get('agent') ?? '';
  const consoleContainerId = urlParams.get('container') ?? '';
  const consoleStackName = urlParams.get('stack') ?? '';
  const consoleContainerName = urlParams.get('name') ?? '';

  let loading = $state(true);
  let setupRequired = $state(false);
  let user = $state<User | null>(null);
  let version = $state('0.4.1');

  let view = $state<'stacks' | 'agents' | 'networks' | 'backups' | 'updates' | 'observability' | 'git'>('stacks');
  let agents = $state<Agent[]>([]);
  let networks = $state<NetworkRecord[]>([]);
  let systemUpdatesCount = $state(0);

  async function init() {
    loading = true;
    try {
      const h = await api.health();
      setupRequired = h.setup_required;
      version = h.version;
      if (!setupRequired) {
        try {
          const me = await api.me();
          user = me.user;
          await refreshShared();
        } catch {
          user = null;
        }
      }
    } finally {
      loading = false;
    }
  }

  async function refreshShared() {
    const [aRes, nRes, sysRes] = await Promise.all([
      api.listAgents(),
      api.listNetworks(),
      api.systemUpdatesStatus().catch(() => null),
    ]);
    agents = aRes.agents ?? [];
    networks = nRes.networks ?? [];
    if (sysRes) {
      systemUpdatesCount = sysRes.updates_available_count ?? 0;
    }
  }

  async function handleSystemUpdated() {
    try {
      const h = await api.health();
      version = h.version;
    } catch {
      // ignore transient reload error
    }
    await refreshShared();
  }

  async function onAuthenticated(u: User) {
    user = u;
    setupRequired = false;
    await refreshShared();
  }

  async function logout() {
    await api.logout();
    user = null;
  }

  $effect(() => {
    init();
  });
</script>

{#if loading}
  <div class="min-h-screen flex items-center justify-center text-sm text-slate-400">Loading PierWard...</div>
{:else if !user}
  <AuthView {setupRequired} {onAuthenticated} />
{:else if consoleMode}
  <ContainerConsole
    agentId={consoleAgentId}
    containerId={consoleContainerId}
    stackName={consoleStackName}
    containerName={consoleContainerName}
  />
{:else}
  <div class="min-h-screen flex flex-col">
    <header class="border-b border-slate-800 bg-slate-900/80 backdrop-blur">
      <div class="max-w-7xl mx-auto px-4 sm:px-6 h-14 flex items-center justify-between gap-4">
        <div class="flex items-center gap-6">
          <div class="flex items-center gap-2 font-semibold text-white">
            <span class="h-2.5 w-2.5 rounded-full bg-sky-400 shadow-[0_0_10px_rgba(56,189,248,0.8)]"></span>
            PierWard <span class="text-[11px] font-normal text-slate-400">v{version}</span>
          </div>
          <nav class="flex gap-1">
            <button
              onclick={() => (view = 'stacks')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'stacks' ? 'bg-sky-500/15 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800'}"
            >
              Stacks
            </button>
            <button
              onclick={() => (view = 'agents')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'agents' ? 'bg-sky-500/15 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800'}"
            >
              Agents ({agents.length})
            </button>
            <button
              onclick={() => (view = 'networks')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'networks' ? 'bg-sky-500/15 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800'}"
            >
              Networks &amp; IPAM ({networks.length})
            </button>
            <button
              onclick={() => (view = 'backups')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'backups' ? 'bg-sky-500/15 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800'}"
            >
              Backups
            </button>
            <button
              onclick={() => (view = 'updates')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition flex items-center gap-1.5 {view === 'updates' ? 'bg-sky-500/15 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800'}"
            >
              Updates
              {#if systemUpdatesCount > 0}
                <span class="rounded-full bg-amber-500/25 border border-amber-400/40 px-1.5 py-0.2 text-[10px] font-semibold text-amber-200">
                  {systemUpdatesCount}
                </span>
              {/if}
            </button>
            <button
              onclick={() => (view = 'observability')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'observability' ? 'bg-sky-500/15 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800'}"
            >
              Logs &amp; Metrics
            </button>
            <button
              onclick={() => (view = 'git')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'git' ? 'bg-sky-500/15 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800'}"
            >
              Git & Secrets
            </button>
          </nav>
        </div>

        <div class="flex items-center gap-3 text-xs">
          <span class="text-slate-400">{user.username}</span>
          <button onclick={logout} class="rounded-lg border border-slate-700 px-2.5 py-1 text-slate-300 hover:bg-slate-800">
            Sign out
          </button>
        </div>
      </div>
    </header>

    <main class="flex-1 max-w-7xl w-full mx-auto px-4 sm:px-6 py-6">
      {#if view === 'stacks'}
        <StacksView {agents} {networks} onAgentsChanged={refreshShared} />
      {:else if view === 'agents'}
        <AgentsView {agents} onChanged={refreshShared} />
      {:else if view === 'networks'}
        <NetworksView {agents} {networks} onChanged={refreshShared} />
      {:else if view === 'backups'}
        <BackupsView {agents} />
      {:else if view === 'updates'}
        <UpdatesView onSystemUpdated={handleSystemUpdated} />
      {:else if view === 'observability'}
        <ObservabilityView {agents} />
      {:else}
        <GitSecretsView onRecovered={refreshShared} />
      {/if}
    </main>
  </div>
{/if}
