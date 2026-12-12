<script lang="ts">
  import { onMount, tick } from 'svelte';
  import {
    api,
    type Agent,
    type BackupRun,
    type GitConfig,
    type KeyStatus,
    type MetricPoint,
    type NetworkRecord,
    type Stack,
    type SystemUpdatesStatus,
    type UnmanagedContainer,
    type UpdateEvent,
  } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import Icon from './Icon.svelte';

  type NavView =
    | 'dashboard'
    | 'stacks'
    | 'agents'
    | 'networks'
    | 'volumes'
    | 'backups'
    | 'updates'
    | 'observability'
    | 'settings';

  interface Props {
    agents: Agent[];
    networks: NetworkRecord[];
    version: string;
    onNavigate: (view: NavView) => void;
    onOpenStack: (stackId: string) => void;
    onOpenAgent: (agentId: string) => void;
    onOpenLogs: (agentId?: string, stackName?: string) => void;
  }

  let { agents, networks, version, onNavigate, onOpenStack, onOpenAgent, onOpenLogs }: Props = $props();

  let loading = $state(true);
  let refreshing = $state(false);
  let autoRefresh = $state(true);
  let lastUpdated = $state('');

  let stacks = $state<Stack[]>([]);
  let unmanaged = $state<UnmanagedContainer[]>([]);
  let backupRuns = $state<BackupRun[]>([]);
  let updateEvents = $state<UpdateEvent[]>([]);
  let sysStatus = $state<SystemUpdatesStatus | null>(null);
  let gitCfg = $state<GitConfig | null>(null);
  let keyStatus = $state<KeyStatus | null>(null);
  let hostMetrics = $state<Record<string, MetricPoint | null>>({});

  let topologyMode = $state<'graph' | 'matrix'>('graph');
  let collapsedAgentStacks = $state<Record<string, boolean>>({});
  let selectedNode = $state<{ kind: 'agent'; id: string } | { kind: 'stack'; id: string } | null>(null);
  let busyStackAction = $state('');

  // Dynamic SVG connector lines
  let graphContainerEl = $state<HTMLDivElement | null>(null);
  let hubNodeEl = $state<HTMLDivElement | null>(null);
  let proxyEls = $state<Record<string, HTMLDivElement | null>>({});
  let agentEls = $state<Record<string, HTMLDivElement | null>>({});

  interface ConnectorPath {
    id: string;
    d: string;
    online: boolean;
    viaProxy: boolean;
  }
  let connectorPaths = $state<ConnectorPath[]>([]);

  function registerProxyEl(node: HTMLDivElement, id: string) {
    proxyEls[id] = node;
    return {
      destroy() {
        delete proxyEls[id];
      },
    };
  }

  function registerAgentEl(node: HTMLDivElement, id: string) {
    agentEls[id] = node;
    return {
      destroy() {
        delete agentEls[id];
      },
    };
  }

  async function computeConnectors() {
    await tick();
    if (!graphContainerEl || !hubNodeEl || topologyMode !== 'graph') {
      connectorPaths = [];
      return;
    }
    const base = graphContainerEl.getBoundingClientRect();
    if (base.width === 0 || base.height === 0) return;

    const hubRect = hubNodeEl.getBoundingClientRect();
    const hubRightX = hubRect.right - base.left;
    const hubCenterY = hubRect.top + hubRect.height / 2 - base.top;

    const paths: ConnectorPath[] = [];

    // Hub -> Proxy nodes
    for (const px of proxyAgents) {
      const el = proxyEls[px.id];
      if (!el) continue;
      const r = el.getBoundingClientRect();
      const x1 = hubRightX;
      const y1 = hubCenterY;
      const x2 = r.left - base.left;
      const y2 = r.top + r.height / 2 - base.top;
      const dx = Math.max(24, (x2 - x1) * 0.5);
      paths.push({
        id: `hub-${px.id}`,
        d: `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`,
        online: px.status === 'online',
        viaProxy: true,
      });
    }

    // Hub or Proxy -> Runtime Agents
    for (const ag of runtimeAgents) {
      const el = agentEls[ag.id];
      if (!el) continue;
      const r = el.getBoundingClientRect();
      const x2 = r.left - base.left;
      const y2 = r.top + Math.min(36, r.height / 2) - base.top;

      let x1 = hubRightX;
      let y1 = hubCenterY;
      let viaProxy = false;

      if (ag.proxy_agent_id && proxyEls[ag.proxy_agent_id]) {
        const pr = proxyEls[ag.proxy_agent_id]!.getBoundingClientRect();
        x1 = pr.right - base.left;
        y1 = pr.top + pr.height / 2 - base.top;
        viaProxy = true;
      }

      const dx = Math.max(24, (x2 - x1) * 0.5);
      paths.push({
        id: `src-${ag.id}`,
        d: `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`,
        online: ag.status === 'online',
        viaProxy,
      });
    }

    connectorPaths = paths;
  }

  async function loadAll(quiet = false) {
    if (!quiet) refreshing = true;
    try {
      const [stRes, unRes, brRes, upRes, sysRes, gitRes, keyRes] = await Promise.all([
        api.listStacks().catch(() => ({ stacks: [] })),
        api.listUnmanagedContainers().catch(() => ({ containers: [] })),
        api.listBackupRuns().catch(() => ({ runs: [] })),
        api.listUpdateHistory().catch(() => ({ events: [] })),
        api.systemUpdatesStatus().catch(() => null),
        api.gitConfig().catch(() => null),
        api.secretsKeyStatus().catch(() => null),
      ]);

      stacks = stRes.stacks ?? [];
      unmanaged = (unRes.containers ?? []).filter((c) => !c.is_pierward_self);
      backupRuns = brRes.runs ?? [];
      updateEvents = upRes.events ?? [];
      sysStatus = sysRes;
      gitCfg = gitRes?.config ?? null;
      keyStatus = keyRes?.status ?? null;

      // Initialize collapse state for agents with many stacks (>8)
      const nextCollapsed = { ...collapsedAgentStacks };
      for (const ag of runtimeAgents) {
        if (nextCollapsed[ag.id] === undefined) {
          const count = stacks.filter((s) => s.agent_id === ag.id).length;
          nextCollapsed[ag.id] = count > 8;
        }
      }
      collapsedAgentStacks = nextCollapsed;

      // Fetch latest host metrics for up to 12 online runtime agents
      const onlineRuntime = agents.filter((a) => a.status === 'online' && a.runtime_type !== 'proxy').slice(0, 12);
      const metricResults = await Promise.all(
        onlineRuntime.map(async (ag) => {
          const res = await api.getHostMetrics(ag.id, 'raw', '15m').catch(() => null);
          const pts = res?.points ?? [];
          return [ag.id, pts.length > 0 ? pts[pts.length - 1] : null] as const;
        }),
      );
      const mMap: Record<string, MetricPoint | null> = {};
      for (const [id, pt] of metricResults) {
        mMap[id] = pt;
      }
      hostMetrics = mMap;
      lastUpdated = new Date().toLocaleTimeString();
    } finally {
      loading = false;
      refreshing = false;
      await computeConnectors();
    }
  }

  onMount(() => {
    loadAll();
    const timer = setInterval(() => {
      if (autoRefresh) loadAll(true);
    }, 30000);
    const onResize = () => computeConnectors();
    window.addEventListener('resize', onResize);
    return () => {
      clearInterval(timer);
      window.removeEventListener('resize', onResize);
    };
  });

  $effect(() => {
    // Recompute connectors when agents, stacks, topologyMode, or collapsed state changes
    agents.length;
    stacks.length;
    topologyMode;
    collapsedAgentStacks;
    computeConnectors();
  });

  const proxyAgents = $derived(agents.filter((a) => a.runtime_type === 'proxy'));
  const runtimeAgents = $derived(agents.filter((a) => a.runtime_type !== 'proxy'));
  const onlineAgentsCount = $derived(agents.filter((a) => a.status === 'online').length);
  const offlineAgents = $derived(agents.filter((a) => a.status !== 'online'));

  const runningStacksCount = $derived(stacks.filter((s) => s.state === 'running').length);
  const problemStacks = $derived(stacks.filter((s) => s.state !== 'running'));

  const latestBackupByStack = $derived.by(() => {
    const map: Record<string, BackupRun> = {};
    for (const r of backupRuns) {
      if (!map[r.stack_id]) map[r.stack_id] = r;
    }
    return map;
  });

  const latestUpdateByStack = $derived.by(() => {
    const map: Record<string, UpdateEvent> = {};
    for (const ev of updateEvents) {
      if (!map[ev.stack_id]) map[ev.stack_id] = ev;
    }
    return map;
  });

  const failedBackups = $derived(
    Object.values(latestBackupByStack).filter((r) => r.status === 'failed'),
  );
  const failedUpdates = $derived(
    Object.values(latestUpdateByStack).filter((e) => e.status === 'failed' || e.status === 'rolled_back'),
  );

  const componentUpdateMap = $derived.by(() => {
    const map: Record<string, boolean> = {};
    for (const p of sysStatus?.proxies ?? []) map[p.id] = p.update_available;
    for (const a of sysStatus?.agents ?? []) map[a.id] = a.update_available;
    return map;
  });

  const stacksByAgent = $derived.by(() => {
    const map: Record<string, Stack[]> = {};
    for (const s of stacks) {
      if (!map[s.agent_id]) map[s.agent_id] = [];
      map[s.agent_id].push(s);
    }
    return map;
  });

  const attentionItems = $derived.by(() => {
    const items: {
      id: string;
      severity: 'error' | 'warn';
      title: string;
      detail: string;
      actionLabel: string;
      onClick: () => void;
    }[] = [];

    for (const ag of offlineAgents) {
      items.push({
        id: `offline-${ag.id}`,
        severity: 'error',
        title: `Agent offline: ${ag.name}`,
        detail: ag.ip_address || ag.hostname || ag.id,
        actionLabel: 'Inspect Agent',
        onClick: () => onOpenAgent(ag.id),
      });
    }

    for (const run of failedBackups) {
      items.push({
        id: `backup-${run.id}`,
        severity: 'error',
        title: `Backup failed: ${run.stack_name}`,
        detail: run.error_message || `Started ${formatRelativeTime(run.started_at)}`,
        actionLabel: 'View Backups',
        onClick: () => onNavigate('backups'),
      });
    }

    for (const ev of failedUpdates) {
      items.push({
        id: `upd-${ev.id}`,
        severity: 'warn',
        title: `Update ${ev.status}: ${ev.stack_name}/${ev.service_name}`,
        detail: ev.message || ev.image_ref,
        actionLabel: 'View Updates',
        onClick: () => onNavigate('updates'),
      });
    }

    if (gitCfg?.status === 'conflict') {
      items.push({
        id: 'git-conflict',
        severity: 'error',
        title: 'Git sync conflict detected',
        detail: (gitCfg.conflict_files ?? []).join(', ') || 'Check Git & Secrets settings',
        actionLabel: 'Resolve',
        onClick: () => onNavigate('settings'),
      });
    }

    if (keyStatus && (!keyStatus.has_public_key || !keyStatus.has_private_key)) {
      items.push({
        id: 'age-locked',
        severity: 'warn',
        title: !keyStatus.has_public_key ? 'age encryption key missing' : 'age private key locked',
        detail: 'Unlock or generate an age key in Settings to decrypt .env secrets.',
        actionLabel: 'Open Settings',
        onClick: () => onNavigate('settings'),
      });
    }

    if ((sysStatus?.updates_available_count ?? 0) > 0) {
      items.push({
        id: 'sys-updates',
        severity: 'warn',
        title: `${sysStatus!.updates_available_count} PierWard system update(s) available`,
        detail: sysStatus?.release?.version ? `Latest release: v${sysStatus.release.version}` : 'Review available updates',
        actionLabel: 'Update',
        onClick: () => onNavigate('updates'),
      });
    }

    if (unmanaged.length > 0) {
      items.push({
        id: 'unmanaged',
        severity: 'warn',
        title: `${unmanaged.length} external container(s) detected`,
        detail: 'Not yet managed by PierWard. You can adopt them into Stacks.',
        actionLabel: 'View External',
        onClick: () => onNavigate('stacks'),
      });
    }

    return items;
  });

  const recentActivity = $derived.by(() => {
    const entries: {
      id: string;
      kind: 'backup' | 'update';
      title: string;
      status: string;
      detail: string;
      ts: string;
      ok: boolean;
      bad: boolean;
    }[] = [];

    for (const r of backupRuns.slice(0, 12)) {
      entries.push({
        id: `br-${r.id}`,
        kind: 'backup',
        title: `Backup: ${r.stack_name}`,
        status: r.status,
        detail: r.error_message || `${r.trigger} · ${r.duration_ms} ms`,
        ts: r.started_at,
        ok: r.status === 'success',
        bad: r.status === 'failed',
      });
    }

    for (const u of updateEvents.slice(0, 12)) {
      entries.push({
        id: `up-${u.id}`,
        kind: 'update',
        title: `Update: ${u.stack_name}/${u.service_name}`,
        status: u.status,
        detail: u.message || u.image_ref,
        ts: u.created_at,
        ok: u.status === 'updated',
        bad: u.status === 'failed' || u.status === 'rolled_back',
      });
    }

    entries.sort((a, b) => (a.ts < b.ts ? 1 : a.ts > b.ts ? -1 : 0));
    return entries.slice(0, 10);
  });

  const selectedAgent = $derived(
    selectedNode?.kind === 'agent' ? agents.find((a) => a.id === selectedNode!.id) ?? null : null,
  );
  const selectedStack = $derived(
    selectedNode?.kind === 'stack' ? stacks.find((s) => s.id === selectedNode!.id) ?? null : null,
  );

  function formatBytes(bytes: number): string {
    if (!bytes || bytes <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let v = bytes;
    let i = 0;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i++;
    }
    return `${v.toFixed(i <= 1 ? 0 : 1)} ${units[i]}`;
  }

  function formatRelativeTime(iso?: string): string {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso.slice(0, 16).replace('T', ' ');
    const diffSec = Math.floor((Date.now() - d.getTime()) / 1000);
    if (diffSec < 60) return `${Math.max(0, diffSec)}s ago`;
    if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m ago`;
    if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h ago`;
    return `${Math.floor(diffSec / 86400)}d ago`;
  }

  function stateDotClass(state: string): string {
    if (state === 'running') return 'bg-emerald-400';
    if (state === 'error' || state === 'failed') return 'bg-rose-400';
    if (state === 'partial' || state === 'deploying') return 'bg-amber-400';
    return 'bg-slate-500';
  }

  function toggleAgentStacks(agentId: string) {
    collapsedAgentStacks = {
      ...collapsedAgentStacks,
      [agentId]: !collapsedAgentStacks[agentId],
    };
  }

  async function quickStackAction(stack: Stack, action: 'deploy' | 'restart' | 'stop') {
    busyStackAction = `${stack.id}:${action}`;
    try {
      if (action === 'deploy') await api.deployStack(stack.id);
      else if (action === 'restart') await api.restartStack(stack.id);
      else await api.stopStack(stack.id);
      toast.success(`Stack "${stack.name}" ${action} triggered`);
      await loadAll(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `Failed to ${action} stack`);
    } finally {
      busyStackAction = '';
    }
  }
</script>

<div class="space-y-6">
  <!-- Header & Controls -->
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h1 class="text-xl font-semibold text-white tracking-tight">Infrastructure Overview</h1>
      <p class="text-xs text-slate-400">
        Live topology of Hub, Proxies, Agents, and deployed Stacks including backups, updates, and health alerts.
      </p>
    </div>
    <div class="flex flex-wrap items-center gap-2.5 text-xs">
      <label class="flex items-center gap-1.5 text-slate-300 cursor-pointer select-none">
        <input type="checkbox" bind:checked={autoRefresh} class="rounded border-slate-600 bg-slate-900" />
        <span>Auto-refresh (30s)</span>
      </label>
      {#if lastUpdated}
        <span class="text-[11px] text-slate-500">Updated {lastUpdated}</span>
      {/if}
      <button
        type="button"
        onclick={() => loadAll(false)}
        disabled={refreshing}
        class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 px-3 py-1.5 text-slate-200 disabled:opacity-50"
      >
        <Icon name="refresh-cw" size={13} class={refreshing ? 'animate-spin' : ''} />
        <span>{refreshing ? 'Refreshing...' : 'Refresh'}</span>
      </button>
    </div>
  </div>

  <!-- 1. KPI Summary Strip -->
  <div class="grid grid-cols-2 lg:grid-cols-5 gap-3">
    <button
      type="button"
      onclick={() => onNavigate('agents')}
      class="text-left rounded-2xl border border-slate-800 bg-slate-900/70 hover:border-sky-500/40 p-4 transition space-y-1.5"
    >
      <div class="flex items-center justify-between text-xs text-slate-400">
        <span>Agents</span>
        <Icon name="server" size={15} class={offlineAgents.length > 0 ? 'text-rose-400' : 'text-emerald-400'} />
      </div>
      <div class="text-2xl font-semibold text-white">
        {onlineAgentsCount} <span class="text-sm font-normal text-slate-400">/ {agents.length}</span>
      </div>
      <div class="text-[11px] text-slate-400">
        {offlineAgents.length > 0 ? `${offlineAgents.length} offline` : 'All online'}
        {#if proxyAgents.length > 0} · {proxyAgents.length} proxy{/if}
      </div>
    </button>

    <button
      type="button"
      onclick={() => onNavigate('stacks')}
      class="text-left rounded-2xl border border-slate-800 bg-slate-900/70 hover:border-sky-500/40 p-4 transition space-y-1.5"
    >
      <div class="flex items-center justify-between text-xs text-slate-400">
        <span>Stacks</span>
        <Icon name="layers" size={15} class={problemStacks.length > 0 ? 'text-amber-400' : 'text-sky-400'} />
      </div>
      <div class="text-2xl font-semibold text-white">
        {runningStacksCount} <span class="text-sm font-normal text-slate-400">/ {stacks.length}</span>
      </div>
      <div class="text-[11px] text-slate-400">
        {problemStacks.length > 0 ? `${problemStacks.length} not running` : 'All running'}
        {#if unmanaged.length > 0} · {unmanaged.length} external{/if}
      </div>
    </button>

    <button
      type="button"
      onclick={() => onNavigate('backups')}
      class="text-left rounded-2xl border border-slate-800 bg-slate-900/70 hover:border-sky-500/40 p-4 transition space-y-1.5"
    >
      <div class="flex items-center justify-between text-xs text-slate-400">
        <span>Backups</span>
        <Icon name="archive" size={15} class={failedBackups.length > 0 ? 'text-rose-400' : 'text-emerald-400'} />
      </div>
      <div class="text-2xl font-semibold text-white">
        {backupRuns.filter((r) => r.status === 'success').length}
        <span class="text-sm font-normal text-slate-400">OK</span>
      </div>
      <div class="text-[11px] {failedBackups.length > 0 ? 'text-rose-300' : 'text-slate-400'}">
        {failedBackups.length > 0
          ? `${failedBackups.length} stack(s) failed`
          : backupRuns[0]
            ? `Last run ${formatRelativeTime(backupRuns[0].started_at)}`
            : 'No runs yet'}
      </div>
    </button>

    <button
      type="button"
      onclick={() => onNavigate('updates')}
      class="text-left rounded-2xl border border-slate-800 bg-slate-900/70 hover:border-sky-500/40 p-4 transition space-y-1.5"
    >
      <div class="flex items-center justify-between text-xs text-slate-400">
        <span>Updates</span>
        <Icon
          name="arrow-up-circle"
          size={15}
          class={(sysStatus?.updates_available_count ?? 0) > 0 ? 'text-amber-400' : 'text-sky-400'}
        />
      </div>
      <div class="text-2xl font-semibold text-white">
        {sysStatus?.updates_available_count ?? 0}
        <span class="text-sm font-normal text-slate-400">pending</span>
      </div>
      <div class="text-[11px] {failedUpdates.length > 0 ? 'text-amber-300' : 'text-slate-400'}">
        {failedUpdates.length > 0
          ? `${failedUpdates.length} update alert(s)`
          : sysStatus?.release?.version
            ? `Latest v${sysStatus.release.version}`
            : 'System up to date'}
      </div>
    </button>

    <button
      type="button"
      onclick={() => onNavigate('settings')}
      class="col-span-2 lg:col-span-1 text-left rounded-2xl border border-slate-800 bg-slate-900/70 hover:border-sky-500/40 p-4 transition space-y-1.5"
    >
      <div class="flex items-center justify-between text-xs text-slate-400">
        <span>Git &amp; Secrets</span>
        <Icon
          name="git-branch"
          size={15}
          class={gitCfg?.status === 'conflict' ? 'text-rose-400' : keyStatus?.has_private_key ? 'text-emerald-400' : 'text-amber-400'}
        />
      </div>
      <div class="text-lg font-semibold text-white capitalize truncate">
        {gitCfg?.remote_url ? gitCfg.status || 'configured' : 'Local Only'}
      </div>
      <div class="text-[11px] text-slate-400">
        age key: {keyStatus?.has_private_key ? 'Unlocked' : 'Locked'} · {networks.length} net(s)
      </div>
    </button>
  </div>

  <!-- 2. Infrastructure Topology & Inspector -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-white">Infrastructure Topology</h2>
        <p class="text-xs text-slate-400">
          Click any Agent or Stack node to inspect live health, recent backups, and updates.
        </p>
      </div>
      <div class="flex items-center gap-1 rounded-xl border border-slate-800 bg-slate-950 p-1 text-xs">
        <button
          type="button"
          onclick={() => (topologyMode = 'graph')}
          class="rounded-lg px-3 py-1 font-medium transition {topologyMode === 'graph'
            ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
            : 'text-slate-400 hover:text-white'}"
        >
          Node Graph
        </button>
        <button
          type="button"
          onclick={() => (topologyMode = 'matrix')}
          class="rounded-lg px-3 py-1 font-medium transition {topologyMode === 'matrix'
            ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
            : 'text-slate-400 hover:text-white'}"
        >
          Compact Matrix
        </button>
      </div>
    </div>

    {#if loading}
      <div class="py-12 text-center text-xs text-slate-400">Loading topology...</div>
    {:else if agents.length === 0}
      <div class="rounded-xl border border-dashed border-slate-800 p-10 text-center space-y-3">
        <div class="text-sm text-slate-300">No Agents connected yet.</div>
        <button
          type="button"
          onclick={() => onNavigate('agents')}
          class="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-2 text-xs font-semibold text-slate-950"
        >
          <Icon name="plus" size={14} />
          <span>Enroll First Agent</span>
        </button>
      </div>
    {:else}
      <div class="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        <div class="{selectedNode ? 'xl:col-span-8' : 'xl:col-span-12'} min-w-0">
          {#if topologyMode === 'graph'}
            <div bind:this={graphContainerEl} class="relative rounded-xl border border-slate-800/90 bg-slate-950/60 p-4 overflow-x-auto">
              <!-- SVG Connector Overlay -->
              <svg class="pointer-events-none absolute inset-0 h-full w-full hidden md:block" aria-hidden="true">
                {#each connectorPaths as p (p.id)}
                  <path
                    d={p.d}
                    fill="none"
                    stroke={p.online ? (p.viaProxy ? '#7DD3FC' : '#38BDF8') : '#475569'}
                    stroke-width={p.online ? '2' : '1.5'}
                    stroke-dasharray={p.online ? (p.viaProxy ? '5 4' : undefined) : '4 4'}
                    opacity={p.online ? '0.65' : '0.45'}
                  />
                {/each}
              </svg>

              <div class="relative z-10 grid grid-cols-1 {proxyAgents.length > 0 ? 'md:grid-cols-[200px_200px_1fr]' : 'md:grid-cols-[210px_1fr]'} gap-8 items-start min-w-[300px]">
                <!-- Column 1: Hub Node -->
                <div class="flex flex-col gap-3">
                  <div class="text-[10px] font-semibold uppercase tracking-wider text-slate-500">Control Plane</div>
                  <div
                    bind:this={hubNodeEl}
                    class="rounded-xl border border-sky-500/40 bg-slate-900 p-3.5 shadow-sm space-y-2"
                  >
                    <div class="flex items-center justify-between gap-2">
                      <div class="flex items-center gap-2">
                        <span class="h-2.5 w-2.5 rounded-full bg-emerald-400"></span>
                        <span class="font-semibold text-sm text-white">PierWard Hub</span>
                      </div>
                      <span class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-mono text-sky-300">v{version}</span>
                    </div>
                    <div class="text-[11px] text-slate-400 space-y-0.5">
                      <div>{agents.length} agent(s) · {stacks.length} stack(s)</div>
                      <div>Git: {gitCfg?.remote_url ? gitCfg.status : 'local'}</div>
                    </div>
                    {#if sysStatus?.hub?.update_available}
                      <div class="rounded bg-amber-500/20 px-2 py-0.5 text-[10px] text-amber-200">
                        Update → v{sysStatus.hub.latest_version}
                      </div>
                    {/if}
                  </div>
                </div>

                <!-- Column 2: Proxy Nodes (if any) -->
                {#if proxyAgents.length > 0}
                  <div class="flex flex-col gap-3">
                    <div class="text-[10px] font-semibold uppercase tracking-wider text-slate-500">Proxy Relays ({proxyAgents.length})</div>
                    {#each proxyAgents as px (px.id)}
                      <div
                        use:registerProxyEl={px.id}
                        role="button"
                        tabindex="0"
                        onclick={() => (selectedNode = { kind: 'agent', id: px.id })}
                        onkeydown={(e) => e.key === 'Enter' && (selectedNode = { kind: 'agent', id: px.id })}
                        class="cursor-pointer rounded-xl border p-3 transition space-y-1.5 {selectedNode?.kind === 'agent' && selectedNode.id === px.id
                          ? 'border-sky-400 bg-slate-900 ring-1 ring-sky-400/40'
                          : 'border-violet-500/35 bg-slate-900 hover:border-violet-400/60'}"
                      >
                        <div class="flex items-center justify-between gap-2">
                          <div class="flex items-center gap-2 min-w-0">
                            <span class="h-2 w-2 rounded-full shrink-0 {px.status === 'online' ? 'bg-emerald-400' : 'bg-slate-500'}"></span>
                            <span class="font-semibold text-xs text-white truncate">{px.name}</span>
                          </div>
                          <span class="rounded bg-violet-500/15 px-1.5 py-0.5 text-[10px] text-violet-300">Proxy</span>
                        </div>
                        <div class="text-[11px] font-mono text-slate-400 truncate">{px.ip_address || px.hostname || px.id}</div>
                        {#if componentUpdateMap[px.id]}
                          <div class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-200 inline-block">Update available</div>
                        {/if}
                      </div>
                    {/each}
                  </div>
                {/if}

                <!-- Column 3: Runtime Agents & Attached Stacks -->
                <div class="flex flex-col gap-3">
                  <div class="text-[10px] font-semibold uppercase tracking-wider text-slate-500">
                    Runtime Nodes &amp; Stacks ({runtimeAgents.length})
                  </div>
                  {#each runtimeAgents as ag (ag.id)}
                    {@const agStacks = stacksByAgent[ag.id] ?? []}
                    {@const metric = hostMetrics[ag.id]}
                    {@const memPct = metric && metric.mem_total_bytes > 0 ? Math.min(100, (metric.mem_used_bytes / metric.mem_total_bytes) * 100) : 0}
                    {@const isCollapsed = Boolean(collapsedAgentStacks[ag.id])}
                    {@const runningCount = agStacks.filter((s) => s.state === 'running').length}
                    <div
                      use:registerAgentEl={ag.id}
                      class="rounded-xl border bg-slate-900 transition {selectedNode?.kind === 'agent' && selectedNode.id === ag.id
                        ? 'border-sky-400 ring-1 ring-sky-400/40'
                        : ag.status === 'online'
                          ? 'border-slate-800 hover:border-slate-700'
                          : 'border-rose-500/40'}"
                    >
                      <!-- Agent Header -->
                      <div class="p-3.5 flex flex-wrap items-center justify-between gap-3">
                        <button
                          type="button"
                          onclick={() => (selectedNode = { kind: 'agent', id: ag.id })}
                          class="flex-1 min-w-0 text-left space-y-1"
                        >
                          <div class="flex flex-wrap items-center gap-2">
                            <span class="h-2.5 w-2.5 rounded-full shrink-0 {ag.status === 'online' ? 'bg-emerald-400' : 'bg-rose-400'}"></span>
                            <span class="font-semibold text-sm text-white truncate">{ag.name}</span>
                            <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[10px] text-slate-300">
                              {ag.runtime_type || 'docker'}{ag.rootless ? ' · rootless' : ''}
                            </span>
                            {#if ag.ip_address}
                              <span class="font-mono text-[11px] text-sky-300">{ag.ip_address}</span>
                            {/if}
                            {#if ag.proxy_agent_id}
                              <span class="rounded bg-violet-500/15 px-1.5 py-0.5 text-[10px] text-violet-300">
                                via {ag.proxy_agent_id}
                              </span>
                            {/if}
                            {#if componentUpdateMap[ag.id]}
                              <span class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-200">
                                System Update
                              </span>
                            {/if}
                          </div>

                          {#if metric}
                            <div class="flex flex-wrap items-center gap-4 pt-1 text-[10px] text-slate-400">
                              <div class="flex items-center gap-1.5">
                                <span>CPU</span>
                                <div class="w-16 h-1.5 rounded-full bg-slate-800 overflow-hidden">
                                  <div class="h-full bg-sky-400" style="width: {Math.min(100, metric.cpu_percent).toFixed(0)}%"></div>
                                </div>
                                <span class="font-mono text-slate-300">{metric.cpu_percent.toFixed(0)}%</span>
                              </div>
                              <div class="flex items-center gap-1.5">
                                <span>RAM</span>
                                <div class="w-16 h-1.5 rounded-full bg-slate-800 overflow-hidden">
                                  <div class="h-full bg-emerald-400" style="width: {memPct.toFixed(0)}%"></div>
                                </div>
                                <span class="font-mono text-slate-300">{memPct.toFixed(0)}%</span>
                              </div>
                            </div>
                          {/if}
                        </button>

                        <button
                          type="button"
                          onclick={() => toggleAgentStacks(ag.id)}
                          class="inline-flex items-center gap-1.5 rounded-lg border border-slate-800 bg-slate-950 px-2.5 py-1 text-[11px] text-slate-300 hover:bg-slate-800"
                        >
                          <span>{runningCount}/{agStacks.length} stacks</span>
                          <Icon name={isCollapsed ? 'chevron-right' : 'chevron-down'} size={12} />
                        </button>
                      </div>

                      <!-- Attached Stack Nodes -->
                      {#if !isCollapsed}
                        <div class="border-t border-slate-800/80 bg-slate-950/50 px-3.5 py-2.5">
                          {#if agStacks.length === 0}
                            <div class="text-[11px] text-slate-500 italic">No stacks deployed on this node.</div>
                          {:else}
                            <div class="grid grid-cols-1 sm:grid-cols-2 gap-2">
                              {#each agStacks as st (st.id)}
                                {@const lastBackup = latestBackupByStack[st.id]}
                                {@const lastUpdate = latestUpdateByStack[st.id]}
                                <button
                                  type="button"
                                  onclick={() => (selectedNode = { kind: 'stack', id: st.id })}
                                  class="text-left rounded-lg border px-2.5 py-2 transition flex items-center justify-between gap-2 {selectedNode?.kind === 'stack' && selectedNode.id === st.id
                                    ? 'border-sky-400 bg-slate-900 ring-1 ring-sky-400/40'
                                    : 'border-slate-800 bg-slate-900/70 hover:border-slate-700'}"
                                >
                                  <div class="flex items-center gap-2 min-w-0">
                                    <span class="h-2 w-2 rounded-full shrink-0 {stateDotClass(st.state)}"></span>
                                    <span class="font-medium text-xs text-white truncate">{st.name}</span>
                                  </div>
                                  <div class="flex items-center gap-1.5 shrink-0">
                                    {#if lastBackup}
                                      <span
                                        title="Last backup: {lastBackup.status} ({formatRelativeTime(lastBackup.started_at)})"
                                        class="rounded px-1 py-0.5 text-[10px] {lastBackup.status === 'success'
                                          ? 'bg-emerald-500/15 text-emerald-300'
                                          : 'bg-rose-500/15 text-rose-300'}"
                                      >
                                        B:{lastBackup.status === 'success' ? '✓' : '✗'}
                                      </span>
                                    {/if}
                                    {#if lastUpdate}
                                      <span
                                        title="Last update: {lastUpdate.status} ({formatRelativeTime(lastUpdate.created_at)})"
                                        class="rounded px-1 py-0.5 text-[10px] {lastUpdate.status === 'updated'
                                          ? 'bg-sky-500/15 text-sky-300'
                                          : 'bg-rose-500/15 text-rose-300'}"
                                      >
                                        U:{lastUpdate.status === 'updated' ? '✓' : '!'}
                                      </span>
                                    {/if}
                                    {#if (st.weblinks?.length ?? 0) > 0}
                                      <Icon name="external-link" size={11} class="text-slate-400" />
                                    {/if}
                                  </div>
                                </button>
                              {/each}
                            </div>
                          {/if}
                        </div>
                      {/if}
                    </div>
                  {/each}
                </div>
              </div>
            </div>
          {:else}
            <!-- Compact Matrix View -->
            <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-3">
              {#each runtimeAgents as ag (ag.id)}
                {@const agStacks = stacksByAgent[ag.id] ?? []}
                {@const metric = hostMetrics[ag.id]}
                <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3.5 space-y-2.5">
                  <button
                    type="button"
                    onclick={() => (selectedNode = { kind: 'agent', id: ag.id })}
                    class="w-full text-left flex items-center justify-between gap-2"
                  >
                    <div class="flex items-center gap-2 min-w-0">
                      <span class="h-2.5 w-2.5 rounded-full shrink-0 {ag.status === 'online' ? 'bg-emerald-400' : 'bg-rose-400'}"></span>
                      <span class="font-semibold text-sm text-white truncate">{ag.name}</span>
                    </div>
                    {#if metric}
                      <span class="text-[11px] font-mono text-slate-400">CPU {metric.cpu_percent.toFixed(0)}%</span>
                    {/if}
                  </button>
                  <div class="space-y-1">
                    {#each agStacks as st (st.id)}
                      {@const lastBackup = latestBackupByStack[st.id]}
                      <button
                        type="button"
                        onclick={() => (selectedNode = { kind: 'stack', id: st.id })}
                        class="w-full text-left flex items-center justify-between gap-2 rounded-lg border border-slate-800/80 bg-slate-900/60 hover:border-slate-700 px-2.5 py-1.5 text-xs"
                      >
                        <div class="flex items-center gap-2 min-w-0">
                          <span class="h-1.5 w-1.5 rounded-full {stateDotClass(st.state)}"></span>
                          <span class="text-slate-200 truncate">{st.name}</span>
                        </div>
                        <span class="text-[10px] {lastBackup?.status === 'failed' ? 'text-rose-300' : 'text-slate-400'}">
                          {st.state}
                        </span>
                      </button>
                    {:else}
                      <div class="text-[11px] text-slate-500 italic">No stacks</div>
                    {/each}
                  </div>
                </div>
              {/each}
            </div>
          {/if}
        </div>

        <!-- Right Inspector Drawer/Panel -->
        {#if selectedStack}
          {@const lastBackup = latestBackupByStack[selectedStack.id]}
          {@const lastUpdate = latestUpdateByStack[selectedStack.id]}
          <aside class="xl:col-span-4 rounded-xl border border-sky-500/35 bg-slate-950 p-4 space-y-4 text-xs">
            <div class="flex items-start justify-between gap-2">
              <div class="min-w-0">
                <div class="text-[10px] font-semibold uppercase tracking-wider text-sky-400">Stack Inspector</div>
                <h3 class="text-base font-semibold text-white truncate">{selectedStack.name}</h3>
                <div class="text-slate-400">Agent: {selectedStack.agent_name || selectedStack.agent_id}</div>
              </div>
              <button
                type="button"
                onclick={() => (selectedNode = null)}
                aria-label="Close inspector"
                class="rounded-lg p-1 text-slate-400 hover:text-white hover:bg-slate-800"
              >
                <Icon name="x" size={14} />
              </button>
            </div>

            <div class="grid grid-cols-2 gap-2">
              <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5">
                <div class="text-[10px] text-slate-400">State</div>
                <div class="mt-0.5 font-semibold text-white flex items-center gap-1.5">
                  <span class="h-2 w-2 rounded-full {stateDotClass(selectedStack.state)}"></span>
                  {selectedStack.state}
                </div>
              </div>
              <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5">
                <div class="text-[10px] text-slate-400">Last Backup</div>
                <div class="mt-0.5 font-semibold {lastBackup?.status === 'failed' ? 'text-rose-300' : 'text-white'}">
                  {lastBackup ? `${lastBackup.status} (${formatRelativeTime(lastBackup.started_at)})` : 'None'}
                </div>
              </div>
            </div>

            {#if lastUpdate}
              <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5 space-y-0.5">
                <div class="text-[10px] text-slate-400">Last Update Event</div>
                <div class="font-medium text-slate-200">
                  {lastUpdate.service_name}: {lastUpdate.status} ({formatRelativeTime(lastUpdate.created_at)})
                </div>
                {#if lastUpdate.message}
                  <div class="text-[11px] text-slate-400">{lastUpdate.message}</div>
                {/if}
              </div>
            {/if}

            {#if (selectedStack.weblinks?.length ?? 0) > 0}
              <div class="space-y-1.5">
                <div class="text-[10px] font-semibold uppercase tracking-wider text-slate-400">Weblinks</div>
                {#each selectedStack.weblinks ?? [] as link}
                  {@const href = link.via_proxy
                    ? `/api/v1/stacks/${encodeURIComponent(selectedStack.id)}/links/${encodeURIComponent(link.id)}/proxy/`
                    : link.url}
                  <a
                    {href}
                    target="_blank"
                    rel="noopener noreferrer"
                    class="flex items-center justify-between rounded-lg border border-slate-800 bg-slate-900/70 px-2.5 py-1.5 text-sky-300 hover:border-sky-500/40"
                  >
                    <span class="truncate">{link.label || link.url}</span>
                    <Icon name="external-link" size={12} />
                  </a>
                {/each}
              </div>
            {/if}

            <div class="flex flex-wrap gap-2 pt-2 border-t border-slate-800">
              <button
                type="button"
                onclick={() => onOpenStack(selectedStack.id)}
                class="flex-1 rounded-lg bg-sky-500 hover:bg-sky-400 px-3 py-1.5 font-semibold text-slate-950"
              >
                Open in Stacks
              </button>
              <button
                type="button"
                onclick={() => quickStackAction(selectedStack, 'restart')}
                disabled={busyStackAction !== ''}
                class="rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1.5 text-slate-200 disabled:opacity-50"
              >
                Restart
              </button>
              <button
                type="button"
                onclick={() => onOpenLogs(selectedStack.agent_id, selectedStack.name)}
                class="rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1.5 text-slate-200"
              >
                Logs
              </button>
            </div>
          </aside>
        {:else if selectedAgent}
          {@const metric = hostMetrics[selectedAgent.id]}
          {@const agStacks = stacksByAgent[selectedAgent.id] ?? []}
          <aside class="xl:col-span-4 rounded-xl border border-sky-500/35 bg-slate-950 p-4 space-y-4 text-xs">
            <div class="flex items-start justify-between gap-2">
              <div class="min-w-0">
                <div class="text-[10px] font-semibold uppercase tracking-wider text-sky-400">Agent Inspector</div>
                <h3 class="text-base font-semibold text-white truncate">{selectedAgent.name}</h3>
                <div class="font-mono text-[11px] text-slate-400 truncate">
                  {selectedAgent.ip_address || selectedAgent.hostname || selectedAgent.id}
                </div>
              </div>
              <button
                type="button"
                onclick={() => (selectedNode = null)}
                aria-label="Close inspector"
                class="rounded-lg p-1 text-slate-400 hover:text-white hover:bg-slate-800"
              >
                <Icon name="x" size={14} />
              </button>
            </div>

            <div class="grid grid-cols-2 gap-2">
              <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5">
                <div class="text-[10px] text-slate-400">Status</div>
                <div class="mt-0.5 font-semibold text-white">{selectedAgent.status}</div>
              </div>
              <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5">
                <div class="text-[10px] text-slate-400">Platform</div>
                <div class="mt-0.5 font-semibold text-white">{selectedAgent.os}/{selectedAgent.arch}</div>
              </div>
              {#if metric}
                <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5">
                  <div class="text-[10px] text-slate-400">CPU / Load</div>
                  <div class="mt-0.5 font-semibold text-sky-300">
                    {metric.cpu_percent.toFixed(1)}% · {(metric.load1 ?? 0).toFixed(2)}
                  </div>
                </div>
                <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5">
                  <div class="text-[10px] text-slate-400">Memory</div>
                  <div class="mt-0.5 font-semibold text-emerald-300">
                    {formatBytes(metric.mem_used_bytes)} / {formatBytes(metric.mem_total_bytes)}
                  </div>
                </div>
              {/if}
            </div>

            {#if selectedAgent.runtime_type !== 'proxy'}
              <div class="space-y-1.5">
                <div class="text-[10px] font-semibold uppercase tracking-wider text-slate-400">
                  Deployed Stacks ({agStacks.length})
                </div>
                <div class="space-y-1 max-h-44 overflow-y-auto">
                  {#each agStacks as st (st.id)}
                    <button
                      type="button"
                      onclick={() => onOpenStack(st.id)}
                      class="w-full text-left flex items-center justify-between rounded-lg border border-slate-800 bg-slate-900/70 hover:border-sky-500/40 px-2.5 py-1.5"
                    >
                      <span class="font-medium text-slate-200 truncate">{st.name}</span>
                      <span class="text-[10px] text-slate-400">{st.state}</span>
                    </button>
                  {:else}
                    <div class="text-slate-500 italic">No stacks on this agent.</div>
                  {/each}
                </div>
              </div>
            {/if}

            <div class="flex flex-wrap gap-2 pt-2 border-t border-slate-800">
              <button
                type="button"
                onclick={() => onOpenAgent(selectedAgent.id)}
                class="flex-1 rounded-lg bg-sky-500 hover:bg-sky-400 px-3 py-1.5 font-semibold text-slate-950"
              >
                Manage Agent
              </button>
              <button
                type="button"
                onclick={() => onOpenLogs(selectedAgent.id)}
                class="rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1.5 text-slate-200"
              >
                Logs
              </button>
            </div>
          </aside>
        {/if}
      </div>
    {/if}
  </section>

  <!-- 3. Attention Required & Recent Activity -->
  <div class="grid grid-cols-1 lg:grid-cols-2 gap-5">
    <!-- Attention Required -->
    <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-3">
      <div class="flex items-center justify-between">
        <h2 class="text-base font-semibold text-white">Attention Required</h2>
        <span class="rounded-full px-2 py-0.5 text-[11px] font-medium {attentionItems.length > 0 ? 'bg-amber-500/15 text-amber-300' : 'bg-emerald-500/15 text-emerald-300'}">
          {attentionItems.length}
        </span>
      </div>

      {#if attentionItems.length === 0}
        <div class="rounded-xl border border-emerald-500/25 bg-emerald-500/10 p-4 flex items-center gap-3 text-xs text-emerald-300">
          <Icon name="check-circle" size={18} />
          <span>All agents, backups, updates, and Git syncs look healthy.</span>
        </div>
      {:else}
        <div class="space-y-2 max-h-72 overflow-y-auto pr-1">
          {#each attentionItems as item (item.id)}
            <div class="flex items-center justify-between gap-3 rounded-xl border p-3 text-xs {item.severity === 'error'
              ? 'border-rose-500/35 bg-rose-500/10'
              : 'border-amber-500/35 bg-amber-500/10'}">
              <div class="flex items-start gap-2.5 min-w-0">
                <Icon
                  name={item.severity === 'error' ? 'x-circle' : 'alert-triangle'}
                  size={15}
                  class="mt-0.5 {item.severity === 'error' ? 'text-rose-400' : 'text-amber-400'}"
                />
                <div class="min-w-0">
                  <div class="font-semibold text-white truncate">{item.title}</div>
                  <div class="text-[11px] text-slate-300 truncate">{item.detail}</div>
                </div>
              </div>
              <button
                type="button"
                onclick={item.onClick}
                class="shrink-0 rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-[11px] font-medium text-slate-200"
              >
                {item.actionLabel}
              </button>
            </div>
          {/each}
        </div>
      {/if}
    </section>

    <!-- Recent Activity -->
    <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-3">
      <div class="flex items-center justify-between">
        <h2 class="text-base font-semibold text-white">Recent Activity</h2>
        <span class="text-[11px] text-slate-400">Backups &amp; Updates</span>
      </div>

      {#if recentActivity.length === 0}
        <div class="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-500">
          No backup runs or update events recorded yet.
        </div>
      {:else}
        <div class="space-y-2 max-h-72 overflow-y-auto pr-1">
          {#each recentActivity as act (act.id)}
            <div class="flex items-center justify-between gap-3 rounded-xl border border-slate-800 bg-slate-950/70 px-3 py-2 text-xs">
              <div class="flex items-center gap-2.5 min-w-0">
                <Icon
                  name={act.kind === 'backup' ? 'archive' : 'arrow-up-circle'}
                  size={14}
                  class={act.bad ? 'text-rose-400' : act.ok ? 'text-emerald-400' : 'text-sky-400'}
                />
                <div class="min-w-0">
                  <div class="font-medium text-white truncate">{act.title}</div>
                  <div class="text-[11px] text-slate-400 truncate">{act.detail}</div>
                </div>
              </div>
              <div class="flex items-center gap-2 shrink-0">
                <span class="rounded px-1.5 py-0.5 text-[10px] font-medium {act.bad
                  ? 'bg-rose-500/15 text-rose-300'
                  : act.ok
                    ? 'bg-emerald-500/15 text-emerald-300'
                    : 'bg-amber-500/15 text-amber-300'}">
                  {act.status}
                </span>
                <span class="text-[11px] text-slate-500">{formatRelativeTime(act.ts)}</span>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </section>
  </div>
</div>
