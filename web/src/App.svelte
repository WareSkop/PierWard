<script lang="ts">
  import { onMount } from 'svelte';
  import { api, type Agent, type NetworkRecord, type Stack, type User } from './lib/api';
  import { theme } from './lib/theme.svelte';
  import Icon, { type IconName } from './components/Icon.svelte';
  import AuthView from './components/AuthView.svelte';
  import DashboardView from './components/DashboardView.svelte';
  import StacksView from './components/StacksView.svelte';
  import AgentsView from './components/AgentsView.svelte';
  import ProxiesView from './components/ProxiesView.svelte';
  import NetworksView from './components/NetworksView.svelte';
  import VolumesView from './components/VolumesView.svelte';
  import BackupsView from './components/BackupsView.svelte';
  import UpdatesView from './components/UpdatesView.svelte';
  import ObservabilityView from './components/ObservabilityView.svelte';
  import SettingsView from './components/SettingsView.svelte';
  import ContainerConsole from './components/ContainerConsole.svelte';
  import PierWardLogo from './components/PierWardLogo.svelte';
  import ToastHost from './components/ToastHost.svelte';

  type ViewId =
    | 'dashboard'
    | 'stacks'
    | 'agents'
    | 'proxies'
    | 'networks'
    | 'volumes'
    | 'backups'
    | 'updates'
    | 'observability'
    | 'settings';

  const VALID_VIEWS: ViewId[] = [
    'dashboard',
    'stacks',
    'agents',
    'proxies',
    'networks',
    'volumes',
    'backups',
    'updates',
    'observability',
    'settings',
  ];

  function parseHashView(): ViewId {
    const raw = location.hash.replace(/^#\/?/, '').split('?')[0].toLowerCase();
    // Backwards-compatible alias
    if (raw === 'git') return 'settings';
    return VALID_VIEWS.includes(raw as ViewId) ? (raw as ViewId) : 'dashboard';
  }

  const urlParams = new URLSearchParams(location.search);
  const consoleMode = urlParams.get('console') === '1';
  const consoleAgentId = urlParams.get('agent') ?? '';
  const consoleContainerId = urlParams.get('container') ?? '';
  const consoleStackName = urlParams.get('stack') ?? '';
  const consoleContainerName = urlParams.get('name') ?? '';

  let loading = $state(true);
  let setupRequired = $state(false);
  let user = $state<User | null>(null);
  let version = $state('0.7.15');

  let view = $state<ViewId>(parseHashView());
  let sidebarCollapsed = $state(
    typeof localStorage !== 'undefined' && localStorage.getItem('pierward-sidebar-collapsed') === '1',
  );
  let mobileMenuOpen = $state(false);

  // Cross-view navigation targets
  let openVolumeTarget = $state<{ agentId: string; volumeName: string; fromStack?: { id: string; name: string } } | null>(null);
  let returnStackId = $state<string | null>(null);
  let targetAgentId = $state<string | null>(null);
  let targetProxyId = $state<string | null>(null);
  let settingsInitialTab = $state<'git' | 'registries' | 'notifications'>('git');

  let agents = $state<Agent[]>([]);
  let runtimeAgents = $derived(agents.filter((a) => a.runtime_type !== 'proxy'));
  let proxyAgents = $derived(agents.filter((a) => a.runtime_type === 'proxy'));
  let networks = $state<NetworkRecord[]>([]);
  let stacksCache = $state<Stack[]>([]);
  let systemUpdatesCount = $state(0);

  // Command Palette (Ctrl+K)
  let paletteOpen = $state(false);
  let paletteQuery = $state('');
  let paletteInputEl = $state<HTMLInputElement | null>(null);

  interface NavItem {
    id: ViewId;
    label: string;
    icon: IconName;
  }

  const navGroups: { title: string; items: NavItem[] }[] = [
    {
      title: 'Overview',
      items: [{ id: 'dashboard', label: 'Dashboard', icon: 'dashboard' }],
    },
    {
      title: 'Workloads',
      items: [
        { id: 'stacks', label: 'Stacks', icon: 'layers' },
        { id: 'volumes', label: 'Volumes', icon: 'hard-drive' },
      ],
    },
    {
      title: 'Infrastructure',
      items: [
        { id: 'agents', label: 'Agents', icon: 'server' },
        { id: 'proxies', label: 'Proxies', icon: 'globe' },
        { id: 'networks', label: 'Networks & IPAM', icon: 'network' },
      ],
    },
    {
      title: 'Operations',
      items: [
        { id: 'backups', label: 'Backups', icon: 'archive' },
        { id: 'updates', label: 'Updates', icon: 'arrow-up-circle' },
        { id: 'observability', label: 'Logs & Metrics', icon: 'activity' },
      ],
    },
    {
      title: 'System',
      items: [{ id: 'settings', label: 'Settings', icon: 'settings' }],
    },
  ];

  const pageMeta: Record<ViewId, { title: string; subtitle: string }> = {
    dashboard: { title: 'Dashboard', subtitle: 'Infrastructure topology & health overview' },
    stacks: { title: 'Stacks', subtitle: 'Compose workloads & external containers' },
    agents: { title: 'Agents', subtitle: 'Connected container runtime nodes' },
    proxies: { title: 'Proxies', subtitle: 'Relay proxies for isolated networks' },
    networks: { title: 'Networks & IPAM', subtitle: 'Managed bridge, macvlan & ipvlan pools' },
    volumes: { title: 'Volumes', subtitle: 'Named volumes & file browser' },
    backups: { title: 'Backups', subtitle: 'Targets, GFS policies & snapshot restore' },
    updates: { title: 'Updates', subtitle: 'System chain updates & OCI image policies' },
    observability: { title: 'Logs & Metrics', subtitle: 'Zstd log archive, retention & telemetry' },
    settings: { title: 'Settings', subtitle: 'Git sync, age encryption, registries & alerts' },
  };

  function navigateTo(next: ViewId) {
    if (next !== 'volumes') {
      openVolumeTarget = null;
    }
    view = next;
    mobileMenuOpen = false;
    const targetHash = `#/${next}`;
    if (location.hash !== targetHash) {
      location.hash = targetHash;
    }
  }

  function toggleSidebar() {
    sidebarCollapsed = !sidebarCollapsed;
    try {
      localStorage.setItem('pierward-sidebar-collapsed', sidebarCollapsed ? '1' : '0');
    } catch {
      // ignore storage errors
    }
  }

  async function openCommandPalette() {
    paletteQuery = '';
    paletteOpen = true;
    if (stacksCache.length === 0) {
      api
        .listStacks()
        .then((res) => {
          stacksCache = res.stacks ?? [];
        })
        .catch(() => {});
    }
    setTimeout(() => paletteInputEl?.focus(), 20);
  }

  const paletteResults = $derived.by(() => {
    const q = paletteQuery.trim().toLowerCase();
    const results: {
      id: string;
      group: string;
      label: string;
      sub?: string;
      icon: IconName;
      action: () => void;
    }[] = [];

    for (const grp of navGroups) {
      for (const item of grp.items) {
        if (!q || item.label.toLowerCase().includes(q) || grp.title.toLowerCase().includes(q)) {
          results.push({
            id: `nav-${item.id}`,
            group: 'Pages',
            label: item.label,
            sub: pageMeta[item.id].subtitle,
            icon: item.icon,
            action: () => navigateTo(item.id),
          });
        }
      }
    }

    for (const ag of runtimeAgents) {
      if (
        !q ||
        ag.name.toLowerCase().includes(q) ||
        (ag.ip_address ?? '').toLowerCase().includes(q) ||
        ag.id.toLowerCase().includes(q)
      ) {
        results.push({
          id: `ag-${ag.id}`,
          group: 'Agents',
          label: ag.name,
          sub: `${ag.status} · ${ag.ip_address || ag.hostname || ag.os}`,
          icon: 'server',
          action: () => {
            targetAgentId = ag.id;
            navigateTo('agents');
          },
        });
      }
    }

    for (const px of proxyAgents) {
      if (
        !q ||
        px.name.toLowerCase().includes(q) ||
        (px.ip_address ?? '').toLowerCase().includes(q) ||
        px.id.toLowerCase().includes(q)
      ) {
        results.push({
          id: `px-${px.id}`,
          group: 'Proxies',
          label: px.name,
          sub: `${px.status} · ${px.ip_address || px.hostname || px.os}`,
          icon: 'globe',
          action: () => {
            targetProxyId = px.id;
            navigateTo('proxies');
          },
        });
      }
    }

    for (const st of stacksCache) {
      if (!q || st.name.toLowerCase().includes(q) || (st.agent_name ?? '').toLowerCase().includes(q)) {
        results.push({
          id: `st-${st.id}`,
          group: 'Stacks',
          label: st.name,
          sub: `${st.state} · ${st.agent_name || st.agent_id}`,
          icon: 'layers',
          action: () => {
            returnStackId = st.id;
            navigateTo('stacks');
          },
        });
      }
    }

    return results.slice(0, 14);
  });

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
    const [aRes, nRes, sysRes, stRes] = await Promise.all([
      api.listAgents(),
      api.listNetworks(),
      api.systemUpdatesStatus().catch(() => null),
      api.listStacks().catch(() => null),
    ]);
    agents = aRes.agents ?? [];
    networks = nRes.networks ?? [];
    if (sysRes) {
      systemUpdatesCount = sysRes.updates_available_count ?? 0;
    }
    if (stRes) {
      stacksCache = stRes.stacks ?? [];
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

  onMount(() => {
    const onHash = () => {
      view = parseHashView();
    };
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        if (paletteOpen) paletteOpen = false;
        else openCommandPalette();
      } else if (e.key === 'Escape' && paletteOpen) {
        paletteOpen = false;
      }
    };
    window.addEventListener('hashchange', onHash);
    window.addEventListener('keydown', onKey);
    init();
    return () => {
      window.removeEventListener('hashchange', onHash);
      window.removeEventListener('keydown', onKey);
    };
  });
</script>

{#if loading}
  <div class="min-h-screen flex flex-col items-center justify-center gap-3 bg-[var(--pw-bg-canvas)] text-sm text-[var(--pw-text-secondary)]">
    <PierWardLogo variant="icon" size={36} />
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
  <div class="min-h-screen flex bg-[var(--pw-bg-canvas)] text-[var(--pw-text-primary)]">
    <!-- Mobile backdrop -->
    {#if mobileMenuOpen}
      <div
        role="button"
        tabindex="-1"
        aria-label="Close navigation menu"
        onclick={() => (mobileMenuOpen = false)}
        onkeydown={(e) => e.key === 'Escape' && (mobileMenuOpen = false)}
        class="fixed inset-0 z-40 bg-black/50 backdrop-blur-xs lg:hidden"
      ></div>
    {/if}

    <!-- Left Sidebar -->
    <aside
      class="fixed inset-y-0 left-0 z-50 flex flex-col border-r border-slate-800 bg-slate-900 transition-all duration-200 lg:sticky lg:top-0 lg:h-screen {sidebarCollapsed
        ? 'w-16'
        : 'w-60'} {mobileMenuOpen ? 'translate-x-0' : '-translate-x-full lg:translate-x-0'}"
    >
      <!-- Sidebar Header -->
      <div class="h-14 shrink-0 flex items-center justify-between px-3 border-b border-slate-800">
        <button
          type="button"
          onclick={() => navigateTo('dashboard')}
          class="flex items-center gap-2 min-w-0 text-left"
        >
          <PierWardLogo variant={sidebarCollapsed ? 'icon' : 'full'} size={28} />
          {#if !sidebarCollapsed}
            <span class="text-[10px] font-mono text-slate-500">v{version}</span>
          {/if}
        </button>

        <button
          type="button"
          onclick={toggleSidebar}
          title={sidebarCollapsed ? 'Expand sidebar' : 'Collapse sidebar'}
          aria-label={sidebarCollapsed ? 'Expand sidebar' : 'Collapse sidebar'}
          class="hidden lg:inline-flex rounded-lg p-1.5 text-slate-400 hover:text-white hover:bg-slate-800"
        >
          <Icon name={sidebarCollapsed ? 'chevron-right' : 'chevron-left'} size={15} />
        </button>

        <button
          type="button"
          onclick={() => (mobileMenuOpen = false)}
          aria-label="Close menu"
          class="lg:hidden rounded-lg p-1.5 text-slate-400 hover:text-white hover:bg-slate-800"
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <!-- Navigation Groups -->
      <nav class="flex-1 overflow-y-auto px-2.5 py-3 space-y-4">
        {#each navGroups as grp}
          <div class="space-y-1">
            {#if !sidebarCollapsed}
              <div class="px-2.5 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
                {grp.title}
              </div>
            {/if}
            {#each grp.items as item}
              {@const active = view === item.id}
              <button
                type="button"
                onclick={() => navigateTo(item.id)}
                title={sidebarCollapsed ? item.label : undefined}
                class="w-full flex items-center justify-between gap-2 rounded-xl px-2.5 py-2 text-xs font-medium transition {active
                  ? 'bg-sky-500/15 text-sky-300 border border-sky-500/35'
                  : 'text-slate-400 hover:text-slate-100 hover:bg-slate-800/70 border border-transparent'}"
              >
                <span class="flex items-center gap-2.5 min-w-0">
                  <Icon name={item.icon} size={16} />
                  {#if !sidebarCollapsed}
                    <span class="truncate">{item.label}</span>
                  {/if}
                </span>

                {#if !sidebarCollapsed}
                  {#if item.id === 'agents'}
                    <span class="rounded-full bg-slate-800 px-1.5 py-0.2 text-[10px] text-slate-300">{runtimeAgents.length}</span>
                  {:else if item.id === 'proxies'}
                    <span class="rounded-full bg-slate-800 px-1.5 py-0.2 text-[10px] text-slate-300">{proxyAgents.length}</span>
                  {:else if item.id === 'networks'}
                    <span class="rounded-full bg-slate-800 px-1.5 py-0.2 text-[10px] text-slate-300">{networks.length}</span>
                  {:else if item.id === 'updates' && systemUpdatesCount > 0}
                    <span class="rounded-full bg-amber-500/20 border border-amber-400/40 px-1.5 py-0.2 text-[10px] font-semibold text-amber-200">
                      {systemUpdatesCount}
                    </span>
                  {/if}
                {/if}
              </button>
            {/each}
          </div>
        {/each}
      </nav>

      <!-- Sidebar Footer: Theme + User -->
      <div class="shrink-0 border-t border-slate-800 p-2.5 space-y-1.5">
        <button
          type="button"
          onclick={() => theme.toggle()}
          title={theme.isDark ? 'Switch to Light Mode' : 'Switch to Dark Mode'}
          class="w-full flex items-center {sidebarCollapsed ? 'justify-center' : 'justify-between'} gap-2 rounded-xl px-2.5 py-2 text-xs font-medium text-slate-300 hover:bg-slate-800/70 transition"
        >
          <span class="flex items-center gap-2.5">
            <Icon name={theme.isDark ? 'sun' : 'moon'} size={15} class="text-amber-400" />
            {#if !sidebarCollapsed}
              <span>{theme.isDark ? 'Light Mode' : 'Dark Mode'}</span>
            {/if}
          </span>
        </button>

        <div class="flex items-center {sidebarCollapsed ? 'justify-center' : 'justify-between'} gap-2 rounded-xl px-2.5 py-1.5 text-xs text-slate-400">
          {#if !sidebarCollapsed}
            <span class="truncate font-medium text-slate-200">{user.username}</span>
          {/if}
          <button
            type="button"
            onclick={logout}
            title="Sign out"
            aria-label="Sign out"
            class="rounded-lg p-1 text-slate-400 hover:text-rose-300 hover:bg-slate-800"
          >
            <Icon name="log-out" size={15} />
          </button>
        </div>
      </div>
    </aside>

    <!-- Main Content Column -->
    <div class="flex-1 min-w-0 flex flex-col">
      <!-- Slim Topbar -->
      <header class="sticky top-0 z-30 h-14 border-b border-slate-800 bg-slate-900/90 backdrop-blur px-4 sm:px-6 flex items-center justify-between gap-4">
        <div class="flex items-center gap-3 min-w-0">
          <button
            type="button"
            onclick={() => (mobileMenuOpen = true)}
            aria-label="Open navigation menu"
            class="lg:hidden rounded-lg border border-slate-700 p-1.5 text-slate-300 hover:bg-slate-800"
          >
            <Icon name="menu" size={16} />
          </button>
          <div class="min-w-0">
            <div class="text-sm font-semibold text-white truncate">{pageMeta[view].title}</div>
            <div class="hidden sm:block text-[11px] text-slate-400 truncate">{pageMeta[view].subtitle}</div>
          </div>
        </div>

        <div class="flex items-center gap-2 text-xs">
          <button
            type="button"
            onclick={openCommandPalette}
            class="inline-flex items-center gap-2 rounded-xl border border-slate-700 bg-slate-950 hover:border-sky-500/50 px-3 py-1.5 text-slate-400 hover:text-slate-200 transition"
          >
            <Icon name="search" size={13} />
            <span class="hidden sm:inline">Quick Jump...</span>
            <kbd class="hidden md:inline rounded bg-slate-800 px-1.5 py-0.5 text-[10px] font-mono text-slate-400">Ctrl+K</kbd>
          </button>

          <button
            type="button"
            onclick={() => theme.toggle()}
            title={theme.isDark ? 'Switch to Light Mode' : 'Switch to Dark Mode'}
            aria-label="Toggle theme"
            class="rounded-xl border border-slate-700 bg-slate-950 hover:bg-slate-800 p-1.5 text-slate-300 transition"
          >
            <Icon name={theme.isDark ? 'sun' : 'moon'} size={15} />
          </button>
        </div>
      </header>

      <main class="flex-1 w-full px-4 sm:px-6 py-6">
        {#if view === 'dashboard'}
          <DashboardView
            {agents}
            {networks}
            {version}
            onNavigate={(v) => navigateTo(v)}
            onOpenStack={(stackId) => {
              returnStackId = stackId;
              navigateTo('stacks');
            }}
            onOpenAgent={(agentId) => {
              const target = agents.find((a) => a.id === agentId);
              if (target?.runtime_type === 'proxy') {
                targetProxyId = agentId;
                navigateTo('proxies');
              } else {
                targetAgentId = agentId;
                navigateTo('agents');
              }
            }}
            onOpenLogs={() => {
              navigateTo('observability');
            }}
          />
        {:else if view === 'stacks'}
          <StacksView
            {agents}
            {networks}
            initialStackId={returnStackId}
            onInitialStackConsumed={() => (returnStackId = null)}
            onAgentsChanged={refreshShared}
            onOpenVolume={(agentId, volumeName, fromStack) => {
              openVolumeTarget = { agentId, volumeName, fromStack };
              navigateTo('volumes');
            }}
          />
        {:else if view === 'agents'}
          <AgentsView
            {agents}
            initialAgentId={targetAgentId}
            onInitialAgentConsumed={() => (targetAgentId = null)}
            onChanged={refreshShared}
          />
        {:else if view === 'proxies'}
          <ProxiesView
            {agents}
            initialProxyId={targetProxyId}
            onInitialProxyConsumed={() => (targetProxyId = null)}
            onChanged={refreshShared}
          />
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
              navigateTo('stacks');
            }}
          />
        {:else if view === 'backups'}
          <BackupsView {agents} />
        {:else if view === 'updates'}
          <UpdatesView
            onSystemUpdated={handleSystemUpdated}
            onOpenRegistries={() => {
              settingsInitialTab = 'registries';
              navigateTo('settings');
            }}
          />
        {:else if view === 'observability'}
          <ObservabilityView {agents} />
        {:else}
          <SettingsView initialTab={settingsInitialTab} onRecovered={refreshShared} />
        {/if}
      </main>
    </div>
  </div>
{/if}

<!-- Command Palette Modal -->
{#if paletteOpen}
  <div
    role="dialog"
    aria-modal="true"
    aria-label="Quick Jump"
    class="fixed inset-0 z-50 flex items-start justify-center bg-black/60 backdrop-blur-xs pt-20 px-4"
  >
    <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden">
      <div class="flex items-center gap-2.5 border-b border-slate-800 px-4 py-3">
        <Icon name="search" size={16} class="text-slate-400" />
        <input
          bind:this={paletteInputEl}
          bind:value={paletteQuery}
          placeholder="Jump to page, agent, or stack..."
          class="flex-1 bg-transparent text-sm text-white placeholder:text-slate-500 focus:outline-none"
        />
        <button
          type="button"
          onclick={() => (paletteOpen = false)}
          class="rounded px-1.5 py-0.5 text-[11px] text-slate-400 hover:bg-slate-800"
        >
          ESC
        </button>
      </div>
      <div class="max-h-80 overflow-y-auto p-2 space-y-1">
        {#each paletteResults as res (res.id)}
          <button
            type="button"
            onclick={() => {
              paletteOpen = false;
              res.action();
            }}
            class="w-full flex items-center justify-between gap-3 rounded-xl px-3 py-2 text-left text-xs hover:bg-slate-800 transition"
          >
            <div class="flex items-center gap-2.5 min-w-0">
              <Icon name={res.icon} size={14} class="text-sky-400" />
              <div class="min-w-0">
                <div class="font-medium text-white truncate">{res.label}</div>
                {#if res.sub}
                  <div class="text-[11px] text-slate-400 truncate">{res.sub}</div>
                {/if}
              </div>
            </div>
            <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[10px] text-slate-400 shrink-0">{res.group}</span>
          </button>
        {:else}
          <div class="py-8 text-center text-xs text-slate-500">No matching pages, agents, or stacks.</div>
        {/each}
      </div>
    </div>
  </div>
{/if}

<ToastHost />
