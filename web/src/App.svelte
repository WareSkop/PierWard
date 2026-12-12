<script lang="ts">
  import { api, type Agent, type NetworkRecord, type User } from './lib/api';
  import AuthView from './components/AuthView.svelte';
  import StacksView from './components/StacksView.svelte';
  import AgentsView from './components/AgentsView.svelte';
  import NetworksView from './components/NetworksView.svelte';
  import VolumesView from './components/VolumesView.svelte';
  import GitSecretsView from './components/GitSecretsView.svelte';
  import BackupsView from './components/BackupsView.svelte';
  import UpdatesView from './components/UpdatesView.svelte';
  import ObservabilityView from './components/ObservabilityView.svelte';
  import ContainerConsole from './components/ContainerConsole.svelte';
  import PierWardLogo from './components/PierWardLogo.svelte';
  import ToastHost from './components/ToastHost.svelte';

  const urlParams = new URLSearchParams(location.search);
  const consoleMode = urlParams.get('console') === '1';
  const consoleAgentId = urlParams.get('agent') ?? '';
  const consoleContainerId = urlParams.get('container') ?? '';
  const consoleStackName = urlParams.get('stack') ?? '';
  const consoleContainerName = urlParams.get('name') ?? '';

  let loading = $state(true);
  let setupRequired = $state(false);
  let user = $state<User | null>(null);
  let version = $state('0.5.2');

  let view = $state<'stacks' | 'agents' | 'networks' | 'volumes' | 'backups' | 'updates' | 'observability' | 'git'>('stacks');
  let openVolumeTarget = $state<{ agentId: string; volumeName: string; fromStack?: { id: string; name: string } } | null>(null);
  let returnStackId = $state<string | null>(null);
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
  <div class="min-h-screen flex flex-col items-center justify-center gap-3 bg-[#0B1120] text-sm text-[#94A3B8]">
    <PierWardLogo variant="icon" size={32} />
    <span>Loading PierWard...</span>
  </div>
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
  <div class="min-h-screen flex flex-col bg-[#0B1120] text-[#F8FAFC]">
    <header class="border-b border-[#1E293B] bg-[#0F172A]/90 backdrop-blur">
      <div class="w-full px-4 sm:px-6 h-14 flex items-center justify-between gap-4">
        <div class="flex items-center gap-6">
          <div class="flex items-center gap-2">
            <span class="sm:hidden"><PierWardLogo variant="icon" size={32} /></span>
            <span class="hidden sm:inline-flex"><PierWardLogo variant="full" size={32} /></span>
            <span class="text-[11px] font-normal text-[#64748B]">v{version}</span>
          </div>
          <nav class="flex gap-1">
            <button
              onclick={() => (view = 'stacks')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'stacks' ? 'bg-[#38BDF8]/15 text-[#38BDF8] border border-[#38BDF8]/35' : 'text-[#94A3B8] hover:text-[#F8FAFC] hover:bg-[#1E293B]/60'}"
            >
              Stacks
            </button>
            <button
              onclick={() => (view = 'agents')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'agents' ? 'bg-[#38BDF8]/15 text-[#38BDF8] border border-[#38BDF8]/35' : 'text-[#94A3B8] hover:text-[#F8FAFC] hover:bg-[#1E293B]/60'}"
            >
              Agents ({agents.length})
            </button>
            <button
              onclick={() => (view = 'networks')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'networks' ? 'bg-[#38BDF8]/15 text-[#38BDF8] border border-[#38BDF8]/35' : 'text-[#94A3B8] hover:text-[#F8FAFC] hover:bg-[#1E293B]/60'}"
            >
              Networks &amp; IPAM ({networks.length})
            </button>
            <button
              onclick={() => {
                openVolumeTarget = null;
                view = 'volumes';
              }}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'volumes' ? 'bg-[#38BDF8]/15 text-[#38BDF8] border border-[#38BDF8]/35' : 'text-[#94A3B8] hover:text-[#F8FAFC] hover:bg-[#1E293B]/60'}"
            >
              Volumes
            </button>
            <button
              onclick={() => (view = 'backups')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'backups' ? 'bg-[#38BDF8]/15 text-[#38BDF8] border border-[#38BDF8]/35' : 'text-[#94A3B8] hover:text-[#F8FAFC] hover:bg-[#1E293B]/60'}"
            >
              Backups
            </button>
            <button
              onclick={() => (view = 'updates')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition flex items-center gap-1.5 {view === 'updates' ? 'bg-[#38BDF8]/15 text-[#38BDF8] border border-[#38BDF8]/35' : 'text-[#94A3B8] hover:text-[#F8FAFC] hover:bg-[#1E293B]/60'}"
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
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'observability' ? 'bg-[#38BDF8]/15 text-[#38BDF8] border border-[#38BDF8]/35' : 'text-[#94A3B8] hover:text-[#F8FAFC] hover:bg-[#1E293B]/60'}"
            >
              Logs &amp; Metrics
            </button>
            <button
              onclick={() => (view = 'git')}
              class="px-3 py-1.5 rounded-lg text-xs font-medium transition {view === 'git' ? 'bg-[#38BDF8]/15 text-[#38BDF8] border border-[#38BDF8]/35' : 'text-[#94A3B8] hover:text-[#F8FAFC] hover:bg-[#1E293B]/60'}"
            >
              Git & Secrets
            </button>
          </nav>
        </div>

        <div class="flex items-center gap-3 text-xs">
          <span class="text-[#94A3B8]">{user.username}</span>
          <button onclick={logout} class="rounded-lg border border-[#1E293B] px-2.5 py-1 text-[#94A3B8] hover:text-[#F8FAFC] hover:bg-[#1E293B]/60">
            Sign out
          </button>
        </div>
      </div>
    </header>

    <main class="flex-1 w-full px-4 sm:px-6 py-6">
      {#if view === 'stacks'}
        <StacksView
          {agents}
          {networks}
          initialStackId={returnStackId}
          onInitialStackConsumed={() => (returnStackId = null)}
          onAgentsChanged={refreshShared}
          onOpenVolume={(agentId, volumeName, fromStack) => {
            openVolumeTarget = { agentId, volumeName, fromStack };
            view = 'volumes';
          }}
        />
      {:else if view === 'agents'}
        <AgentsView {agents} onChanged={refreshShared} />
      {:else if view === 'networks'}
        <NetworksView {agents} {networks} onChanged={refreshShared} />
      {:else if view === 'volumes'}
        <VolumesView
          {agents}
          initialAgentId={openVolumeTarget?.agentId}
          initialVolumeName={openVolumeTarget?.volumeName}
          initialReturnStack={openVolumeTarget?.fromStack ?? null}
          onInitialConsumed={() => (openVolumeTarget = null)}
          onBackToStack={(stackId) => {
            returnStackId = stackId;
            view = 'stacks';
          }}
        />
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
<ToastHost />
