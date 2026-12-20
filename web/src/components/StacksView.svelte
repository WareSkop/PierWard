<script lang="ts">
  import {
    api,
    type Agent,
    type ContainerInfo,
    type ContainerMinuteBucket,
    type ContainerStats,
    type NetworkRecord,
    type Stack,
    type StackWeblink,
    type SystemComponentStatus,
    type SystemUpdatesStatus,
    type UnmanagedContainer,
    type VolumeInfo,
  } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import { stacksViewCache } from '../lib/stacksCache';
  import NewStackModal from './NewStackModal.svelte';
  import AdoptContainerModal from './AdoptContainerModal.svelte';
  import MetricMiniChart from './MetricMiniChart.svelte';
  import AgentDetailCard from './AgentDetailCard.svelte';

  interface Props {
    agents: Agent[];
    networks: NetworkRecord[];
    initialStackId?: string | null;
    onInitialStackConsumed?: () => void;
    onAgentsChanged?: () => void | Promise<void>;
    onOpenVolume?: (agentId: string, volumeName: string, fromStack?: { id: string; name: string }) => void;
  }

  let { agents, networks, initialStackId = null, onInitialStackConsumed, onAgentsChanged, onOpenVolume }: Props = $props();

  const cachedDetail = stacksViewCache.lastSelectedStackId
    ? stacksViewCache.details.get(stacksViewCache.lastSelectedStackId) ?? null
    : null;

  let stacks = $state<Stack[]>(stacksViewCache.stacks);
  let selected = $state<Stack | null>(cachedDetail?.stack ?? null);
  let stackVolumes = $state<VolumeInfo[]>(cachedDetail?.stackVolumes ?? []);
  let selectedAgentId = $state<string | null>(null);
  let unmanaged = $state<UnmanagedContainer[]>(stacksViewCache.unmanaged);
  let loadingStacks = $state(!stacksViewCache.hasLoadedStacks);
  let syncingStacks = $state(false);
  let loadingUnmanaged = $state(!stacksViewCache.hasLoadedUnmanaged);
  let loadingDetail = $state(false);
  let selectRequestSeq = 0;
  let showAgentContainers = $state(false);
  let selectedExternalKey = $state<string | null>(null);
  let adoptTarget = $state<{ agentId: string; agentName: string; containers: UnmanagedContainer[]; initialStackName: string } | null>(null);
  let sysStatus = $state<SystemUpdatesStatus | null>(null);

  const selectedAgent = $derived(
    selectedAgentId ? agents.find((a) => a.id === selectedAgentId) ?? null : null,
  );

  const componentUpdatesById = $derived.by(() => {
    const map: Record<string, SystemComponentStatus> = {};
    for (const p of sysStatus?.proxies ?? []) map[p.id] = p;
    for (const a of sysStatus?.agents ?? []) map[a.id] = a;
    return map;
  });

  async function loadSystemUpdateStatus() {
    try {
      sysStatus = await api.systemUpdatesStatus();
    } catch {
      // optional
    }
  }

  // Sidebar view mode, filter & sorting
  let viewMode = $state<'list' | 'by_agent'>('list');
  let searchQuery = $state('');
  let agentFilter = $state('');
  let sortBy = $state<'name' | 'agent' | 'state' | 'updated'>('name');
  let sortDir = $state<'asc' | 'desc'>('asc');
  let collapsedAgents = $state<Record<string, boolean>>({});
  let containers = $state<ContainerInfo[]>(cachedDetail?.containers ?? []);
  let containerStats = $state<Record<string, ContainerStats>>(cachedDetail?.containerStats ?? {});
  let containerHistory = $state<Record<string, ContainerMinuteBucket[]>>(cachedDetail?.containerHistory ?? {});
  let agentHostIPs = $state<string[]>(cachedDetail?.agentHostIPs ?? []);
  let editCompose = $state(cachedDetail?.stack.compose_yaml ?? '');
  let editEnv = $state(cachedDetail?.stack.env_plaintext ?? '');
  let effectivePreview = $state(cachedDetail?.effectivePreview ?? '');
  let editorTab = $state<'compose' | 'env' | 'effective'>('compose');
  let showConfig = $state(false);
  let sidebarSection = $state<'managed' | 'external'>('managed');
  let detailTab = $state<'overview' | 'volumes' | 'config' | 'network'>('overview');
  let showNewModal = $state(false);
  let busy = $state(false);
  let feedback = $state('');
  let error = $state('');

  $effect(() => {
    if (error) toast.error(error);
  });

  $effect(() => {
    if (feedback) toast.success(feedback);
  });

  // Live Docker / Compose action output
  let actionRunning = $state(false);
  let actionStatus = $state('');
  let actionLines = $state<string[]>([]);
  let showActionOutput = $state(false);
  let actionSocket: WebSocket | null = null;
  let actionOutputEl = $state<HTMLPreElement | null>(null);

  // IPAM assignment quick-add
  let allocNetId = $state('');
  let allocSvc = $state('app');
  let allocIP = $state('');

  // Live logs
  let logContainerId = $state('');
  let logLines = $state<string[]>([]);
  let logSocket: WebSocket | null = null;

  // Migration / Failover
  let migTargetAgent = $state('');
  let migPreflight = $state<{ ok: boolean; errors: string[]; warnings: string[] } | null>(null);

  // Weblinks
  let showWeblinkForm = $state(false);
  let editingWeblinkId = $state('');
  let weblinkPresetUrl = $state('');
  let weblinkLabel = $state('');
  let weblinkUrl = $state('');
  let weblinkViaProxy = $state(false);
  let weblinkBusy = $state(false);

  const selectedAgentIsProxied = $derived(
    Boolean(selected && agents.find((a) => a.id === selected?.agent_id)?.proxy_agent_id),
  );

  const weblinkPresets = $derived.by(() => {
    const items: { label: string; url: string }[] = [];
    const seen = new Set<string>();
    const add = (label: string, url: string) => {
      if (seen.has(url)) return;
      seen.add(url);
      items.push({ label, url });
    };
    const ips = agentHostIPs.length > 0 ? agentHostIPs : ['127.0.0.1'];
    const tlsPorts = [443, 3443, 8443, 9443];
    const fallbackTlsPorts = [443, 8443, 9443];
    for (const c of containers) {
      for (const p of c.ports ?? []) {
        if (!p.host_port || p.host_port <= 0) continue;
        const primaryScheme =
          p.container_port > 0
            ? tlsPorts.includes(p.container_port)
              ? 'https'
              : 'http'
            : fallbackTlsPorts.includes(p.host_port)
              ? 'https'
              : 'http';
        const isWildcard = !p.host_ip || p.host_ip === '0.0.0.0' || p.host_ip === '::';
        const targetIPs = isWildcard ? ips : [p.host_ip];
        for (const ip of targetIPs) {
          const url = `${primaryScheme}://${ip}:${p.host_port}`;
          add(`${c.name} — ${url} (Port ${p.host_port})`, url);
          if (primaryScheme === 'http' && tlsPorts.includes(p.host_port)) {
            const altUrl = `https://${ip}:${p.host_port}`;
            add(`${c.name} — ${altUrl} (Port ${p.host_port}, HTTPS)`, altUrl);
          }
        }
      }
    }
    for (const al of selected?.allocations ?? []) {
      if (!al.ipv4_address) continue;
      const url = `http://${al.ipv4_address}`;
      add(`${al.service_name} (IPAM) — ${url}`, url);
    }
    return items;
  });

  interface ExternalGroup {
    key: string;
    label: string;
    agentId: string;
    agentName: string;
    composeProject: string;
    containers: UnmanagedContainer[];
  }

  const hiddenAgentContainerCount = $derived(
    unmanaged.filter((c) => c.is_pierward_self).length,
  );

  const visibleUnmanagedCount = $derived(
    showAgentContainers ? unmanaged.length : unmanaged.length - hiddenAgentContainerCount,
  );

  const externalGroups = $derived.by(() => {
    const map = new Map<string, ExternalGroup>();
    for (const c of unmanaged) {
      if (!showAgentContainers && c.is_pierward_self) continue;
      const proj = c.compose_project || '';
      const key = proj ? `${c.agent_id}::proj::${proj}` : `${c.agent_id}::cid::${c.id}`;
      let grp = map.get(key);
      if (!grp) {
        grp = {
          key,
          label: proj || c.name,
          agentId: c.agent_id,
          agentName: c.agent_name,
          composeProject: proj,
          containers: [],
        };
        map.set(key, grp);
      }
      grp.containers.push(c);
    }
    return Array.from(map.values());
  });

  const selectedExternal = $derived(
    selectedExternalKey ? externalGroups.find((g) => g.key === selectedExternalKey) ?? null : null,
  );

  const runtimeAgents = $derived.by(() =>
    agents
      .filter((a) => a.runtime_type !== 'proxy')
      .slice()
      .sort((a, b) => a.name.localeCompare(b.name)),
  );

  function compareStacks(a: Stack, b: Stack): number {
    let cmp = 0;
    if (sortBy === 'agent') {
      cmp = (a.agent_name || a.agent_id).localeCompare(b.agent_name || b.agent_id);
    } else if (sortBy === 'state') {
      cmp = (a.state || '').localeCompare(b.state || '');
    } else if (sortBy === 'updated') {
      cmp = (a.updated_at || '').localeCompare(b.updated_at || '');
    }
    if (cmp === 0) {
      cmp = a.name.localeCompare(b.name);
    }
    return sortDir === 'asc' ? cmp : -cmp;
  }

  const filteredStacks = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    return stacks
      .filter((st) => {
        if (agentFilter && st.agent_id !== agentFilter) return false;
        if (!q) return true;
        return (
          st.name.toLowerCase().includes(q) ||
          (st.agent_name || '').toLowerCase().includes(q) ||
          st.agent_id.toLowerCase().includes(q) ||
          (st.state || '').toLowerCase().includes(q)
        );
      })
      .slice()
      .sort(compareStacks);
  });

  const filteredExternalGroups = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    return externalGroups
      .filter((grp) => {
        if (agentFilter && grp.agentId !== agentFilter) return false;
        if (!q) return true;
        if (
          grp.label.toLowerCase().includes(q) ||
          grp.agentName.toLowerCase().includes(q) ||
          grp.agentId.toLowerCase().includes(q) ||
          grp.composeProject.toLowerCase().includes(q)
        ) {
          return true;
        }
        return grp.containers.some(
          (c) => c.name.toLowerCase().includes(q) || c.image.toLowerCase().includes(q),
        );
      })
      .slice()
      .sort((a, b) => {
        const cmp =
          sortBy === 'agent'
            ? a.agentName.localeCompare(b.agentName) || a.label.localeCompare(b.label)
            : a.label.localeCompare(b.label);
        return sortDir === 'asc' ? cmp : -cmp;
      });
  });

  const filteredExternalCount = $derived(
    filteredExternalGroups.reduce((acc, g) => acc + g.containers.length, 0),
  );

  interface AgentStackGroup {
    agentId: string;
    agentName: string;
    hostname: string;
    ipAddress: string;
    description: string;
    status: string;
    runtime: string;
    arch: string;
    stacks: Stack[];
  }

  const agentGroups = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    const map = new Map<string, AgentStackGroup>();

    for (const ag of runtimeAgents) {
      if (agentFilter && ag.id !== agentFilter) continue;
      map.set(ag.id, {
        agentId: ag.id,
        agentName: ag.name || ag.id,
        hostname: ag.hostname || '',
        ipAddress: ag.ip_address || '',
        description: ag.description || '',
        status: ag.status,
        runtime: ag.runtime_type || '-',
        arch: ag.os && ag.arch ? `${ag.os}/${ag.arch}` : ag.arch || '',
        stacks: [],
      });
    }

    for (const st of filteredStacks) {
      let grp = map.get(st.agent_id);
      if (!grp) {
        grp = {
          agentId: st.agent_id,
          agentName: st.agent_name || st.agent_id,
          hostname: '',
          ipAddress: '',
          description: '',
          status: 'unknown',
          runtime: '-',
          arch: '',
          stacks: [],
        };
        map.set(st.agent_id, grp);
      }
      grp.stacks.push(st);
    }

    let groups = Array.from(map.values());
    if (q) {
      groups = groups.filter(
        (g) =>
          g.stacks.length > 0 ||
          g.agentName.toLowerCase().includes(q) ||
          g.agentId.toLowerCase().includes(q) ||
          g.hostname.toLowerCase().includes(q) ||
          g.ipAddress.toLowerCase().includes(q) ||
          g.description.toLowerCase().includes(q),
      );
    }

    groups.sort((a, b) => {
      const cmp = a.agentName.localeCompare(b.agentName);
      return sortBy === 'agent' && sortDir === 'desc' ? -cmp : cmp;
    });
    return groups;
  });

  function toggleAgentCollapse(agentId: string) {
    collapsedAgents = { ...collapsedAgents, [agentId]: !collapsedAgents[agentId] };
  }

  function reloadUnmanaged() {
    loadingUnmanaged = true;
    return api
      .listUnmanagedContainers()
      .then((unmRes) => {
        unmanaged = unmRes.containers ?? [];
        stacksViewCache.unmanaged = unmanaged;
        stacksViewCache.hasLoadedUnmanaged = true;
      })
      .catch(() => {
        if (!stacksViewCache.hasLoadedUnmanaged) {
          unmanaged = [];
        }
      })
      .finally(() => {
        loadingUnmanaged = false;
      });
  }

  export async function reload() {
    if (!stacksViewCache.hasLoadedStacks) {
      loadingStacks = true;
    }
    syncingStacks = true;
    void reloadUnmanaged();
    try {
      const res = await api.listStacks();
      stacks = res.stacks ?? [];
      stacksViewCache.stacks = stacks;
      stacksViewCache.hasLoadedStacks = true;
      loadingStacks = false;

      if (initialStackId) {
        const targetStack = stacks.find((s) => s.id === initialStackId);
        if (targetStack) {
          onInitialStackConsumed?.();
          await selectStack(targetStack.id);
          return;
        }
        onInitialStackConsumed?.();
      }
      if (selected) {
        const stillThere = stacks.find((s) => s.id === selected?.id);
        if (stillThere) {
          await selectStack(stillThere.id);
        } else {
          selected = null;
          stacksViewCache.lastSelectedStackId = null;
        }
      } else if (!selectedExternalKey && !selectedAgentId && stacks.length > 0) {
        const preferred =
          (stacksViewCache.lastSelectedStackId &&
            stacks.find((s) => s.id === stacksViewCache.lastSelectedStackId)) ||
          stacks[0];
        await selectStack(preferred.id);
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load stacks';
    } finally {
      loadingStacks = false;
      syncingStacks = false;
    }
  }

  function selectAgent(agentId: string) {
    selected = null;
    selectedExternalKey = null;
    selectedAgentId = agentId;
    error = '';
    feedback = '';
  }

  function selectExternalGroup(key: string) {
    selected = null;
    selectedAgentId = null;
    selectedExternalKey = key;
    error = '';
    feedback = '';
  }

  async function externalContainerAction(agentId: string, cid: string, action: string) {
    busy = true;
    error = '';
    try {
      await api.containerAction(agentId, cid, action);
      await reload();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Container action failed';
    } finally {
      busy = false;
    }
  }

  async function selectStack(id: string) {
    selectedExternalKey = null;
    selectedAgentId = null;
    error = '';
    stacksViewCache.lastSelectedStackId = id;

    const reqSeq = ++selectRequestSeq;
    const cached = stacksViewCache.details.get(id);
    if (cached) {
      selected = cached.stack;
      containers = cached.containers;
      containerStats = cached.containerStats;
      containerHistory = cached.containerHistory;
      agentHostIPs = cached.agentHostIPs;
      editCompose = cached.stack.compose_yaml;
      editEnv = cached.stack.env_plaintext ?? '';
      effectivePreview = cached.effectivePreview;
      stackVolumes = cached.stackVolumes;
    } else if (selected?.id !== id) {
      selected = null;
    }

    loadingDetail = true;
    try {
      const [res, eff] = await Promise.all([
        api.getStack(id),
        api.effectiveCompose(id).catch(() => ({ effective_compose: cached?.effectivePreview ?? '' })),
      ]);
      if (reqSeq !== selectRequestSeq) return;

      selected = res.stack;
      containers = res.containers ?? [];
      containerStats = res.container_stats ?? {};
      containerHistory = res.container_history ?? {};
      agentHostIPs = res.agent_host_ips ?? [];
      editCompose = res.stack.compose_yaml;
      editEnv = res.stack.env_plaintext ?? '';
      effectivePreview = eff.effective_compose;

      const existingVols = stacksViewCache.details.get(id)?.stackVolumes ?? [];
      stacksViewCache.details.set(id, {
        stack: res.stack,
        containers,
        containerStats,
        containerHistory,
        agentHostIPs,
        effectivePreview,
        stackVolumes: existingVols,
      });

      api
        .listAgentVolumes(res.stack.agent_id, res.stack.name)
        .then((vRes) => {
          const vols = vRes.volumes ?? [];
          const entry = stacksViewCache.details.get(id);
          if (entry) entry.stackVolumes = vols;
          if (selected && selected.id === id) {
            stackVolumes = vols;
          }
        })
        .catch(() => {
          if (selected && selected.id === id) {
            stackVolumes = [];
          }
        });
    } catch (err) {
      if (reqSeq !== selectRequestSeq) return;
      error = err instanceof Error ? err.message : 'Failed to load stack';
    } finally {
      if (reqSeq === selectRequestSeq) {
        loadingDetail = false;
      }
    }
  }

  interface StackVolumeItem {
    name: string;
    kind: 'named' | 'bind';
    target?: string;
    mountpoint?: string;
    inUse?: boolean;
    containers?: string[];
    existsOnAgent: boolean;
  }

  let displayVolumes = $derived.by<StackVolumeItem[]>(() => {
    if (!selected) return [];
    const normalizedProject = selected.name.toLowerCase().replace(/[^a-z0-9_-]/g, '');
    const findExistingVolume = (volKey: string): VolumeInfo | undefined => {
      const keyLower = volKey.toLowerCase();
      const rawPrefixed = `${selected!.name}_${volKey}`.toLowerCase();
      const normPrefixed = normalizedProject ? `${normalizedProject}_${volKey}`.toLowerCase() : rawPrefixed;
      return stackVolumes.find((sv) => {
        const svLower = sv.name.toLowerCase();
        return svLower === keyLower || svLower === rawPrefixed || svLower === normPrefixed;
      });
    };

    const byName = new Map<string, StackVolumeItem>();
    for (const v of stackVolumes) {
      byName.set(v.name, {
        name: v.name,
        kind: 'named',
        mountpoint: v.mountpoint,
        inUse: v.in_use,
        containers: v.containers,
        existsOnAgent: true,
      });
    }

    const lines = (selected.compose_yaml || '').split('\n');
    let inTopVolumes = false;
    let inSvcVolumes = false;
    let svcIndent = -1;
    for (const rawLine of lines) {
      const trimmed = rawLine.trim();
      if (!trimmed || trimmed.startsWith('#')) continue;
      const indent = rawLine.search(/\S/);
      if (indent === 0) {
        inTopVolumes = trimmed === 'volumes:';
        inSvcVolumes = false;
        svcIndent = -1;
        continue;
      }
      if (inTopVolumes && indent === 2 && trimmed.endsWith(':')) {
        const key = trimmed.slice(0, -1).trim();
        if (key && !byName.has(key)) {
          const existing = findExistingVolume(key);
          if (!existing) {
            byName.set(key, { name: key, kind: 'named', existsOnAgent: false });
          }
        }
        continue;
      }
      if (!inTopVolumes && trimmed === 'volumes:') {
        inSvcVolumes = true;
        svcIndent = indent;
        continue;
      }
      if (inSvcVolumes) {
        if (indent <= svcIndent) {
          inSvcVolumes = false;
          continue;
        }
        if (trimmed.startsWith('- ')) {
          const spec = trimmed.slice(2).trim().replace(/^["']|["']$/g, '');
          const colonIdx = spec.indexOf(':');
          if (colonIdx > 0) {
            const src = spec.slice(0, colonIdx).trim();
            const dst = spec.slice(colonIdx + 1).split(':')[0].trim();
            const isBind = src.startsWith('.') || src.startsWith('/') || src.startsWith('~');
            if (isBind) {
              if (!byName.has(src)) {
                byName.set(src, { name: src, kind: 'bind', target: dst, existsOnAgent: false });
              }
            } else {
              const existing = findExistingVolume(src);
              if (existing) {
                const item = byName.get(existing.name);
                if (item) {
                  if (!item.target) {
                    item.target = dst;
                  } else if (!item.target.split(', ').includes(dst)) {
                    item.target = `${item.target}, ${dst}`;
                  }
                }
              } else if (!byName.has(src)) {
                byName.set(src, { name: src, kind: 'named', target: dst, existsOnAgent: false });
              }
            }
          }
        }
      }
    }
    return Array.from(byName.values());
  });

  $effect(() => {
    reload();
    loadSystemUpdateStatus();
    const timer = setInterval(() => {
      if (selected && !busy && !actionRunning) {
        api.getStack(selected.id).then((res) => {
          if (selected && res.stack.id === selected.id) {
            selected = res.stack;
            containers = res.containers ?? [];
            containerStats = res.container_stats ?? {};
            containerHistory = res.container_history ?? {};
            agentHostIPs = res.agent_host_ips ?? [];
            const entry = stacksViewCache.details.get(res.stack.id);
            if (entry) {
              entry.stack = res.stack;
              entry.containers = containers;
              entry.containerStats = containerStats;
              entry.containerHistory = containerHistory;
              entry.agentHostIPs = agentHostIPs;
            }
          }
        }).catch(() => {});
      }
    }, 10000);
    return () => {
      clearInterval(timer);
      logSocket?.close();
      actionSocket?.close();
    };
  });

  async function saveStack() {
    if (!selected) return;
    busy = true;
    error = '';
    feedback = '';
    try {
      await api.updateStack(selected.id, {
        compose_yaml: editCompose,
        env_plaintext: editEnv,
      });
      await selectStack(selected.id);
      feedback = 'Saved';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to save';
    } finally {
      busy = false;
    }
  }

  async function runStackActionStream(action: 'deploy' | 'restart' | 'stop', pull = false) {
    if (!selected) return;
    const stackId = selected.id;
    busy = true;
    actionRunning = true;
    showActionOutput = true;
    actionLines = [];
    actionStatus =
      action === 'stop'
        ? 'Stopping stack...'
        : pull
          ? 'Pulling images and deploying stack...'
          : action === 'restart'
            ? 'Restarting stack...'
            : 'Deploying stack...';
    error = '';
    feedback = '';

    try {
      if (action === 'deploy' || action === 'restart') {
        await api.updateStack(stackId, { compose_yaml: editCompose, env_plaintext: editEnv });
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to save before action';
      busy = false;
      actionRunning = false;
      return;
    }

    actionSocket?.close();
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const q = new URLSearchParams({ action, pull: pull ? 'true' : 'false' });
    const ws = new WebSocket(`${proto}//${location.host}/api/v1/ws/stacks/${encodeURIComponent(stackId)}/action?${q.toString()}`);
    actionSocket = ws;

    let finished = false;
    ws.onmessage = async (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg.type === 'status' && msg.message) {
          actionStatus = msg.message;
        } else if (msg.type === 'output' && msg.line) {
          const line = msg.ts ? `[${msg.ts}] ${msg.line}` : msg.line;
          actionLines = [...actionLines.slice(-800), line];
          queueMicrotask(() => {
            if (actionOutputEl) {
              actionOutputEl.scrollTop = actionOutputEl.scrollHeight;
            }
          });
        } else if (msg.type === 'done') {
          finished = true;
          actionRunning = false;
          busy = false;
          if (msg.ok) {
            actionStatus =
              action === 'stop'
                ? 'Stack stopped'
                : msg.duration_ms
                  ? `Done in ${(msg.duration_ms / 1000).toFixed(1)}s`
                  : 'Done';
            feedback = action === 'stop' ? 'Stack stopped' : action === 'restart' ? 'Stack restarted' : 'Stack deployed';
            await reload();
          } else {
            actionStatus = 'Failed';
            error = msg.error || `${action} failed`;
            await reload();
          }
          ws.close();
        }
      } catch {
        // ignore parse errors
      }
    };

    ws.onerror = () => {
      if (!finished) {
        finished = true;
        actionRunning = false;
        busy = false;
        actionStatus = 'Connection error';
        error = 'WebSocket connection for stack output failed';
      }
    };

    ws.onclose = () => {
      if (!finished) {
        actionRunning = false;
        busy = false;
      }
    };
  }

  function deploySelected() {
    runStackActionStream('deploy', false);
  }

  function pullAndDeploySelected() {
    runStackActionStream('deploy', true);
  }

  function stopSelected() {
    runStackActionStream('stop', false);
  }

  function restartSelected() {
    runStackActionStream('restart', false);
  }

  async function deleteSelected() {
    if (!selected || !confirm(`Really delete stack "${selected.name}"?`)) return;
    busy = true;
    try {
      const deletedId = selected.id;
      await api.deleteStack(deletedId);
      stacksViewCache.details.delete(deletedId);
      if (stacksViewCache.lastSelectedStackId === deletedId) {
        stacksViewCache.lastSelectedStackId = null;
      }
      selected = null;
      await reload();
    } finally {
      busy = false;
    }
  }

  async function assignIP() {
    if (!selected || !allocNetId) return;
    error = '';
    try {
      await api.createAllocation(allocNetId, {
        stack_id: selected.id,
        service_name: allocSvc.trim() || 'app',
        ipv4_address: allocIP.trim() || undefined,
      });
      allocIP = '';
      await selectStack(selected.id);
    } catch (err) {
      error = err instanceof Error ? err.message : 'IP allocation failed';
    }
  }

  async function removeAlloc(netId: string, allocId: string) {
    if (!selected) return;
    await api.deleteAllocation(netId, allocId);
    await selectStack(selected.id);
  }

  function openLogs(agentId: string, cid: string) {
    logSocket?.close();
    logContainerId = cid;
    logLines = [];
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const ws = new WebSocket(`${proto}//${location.host}/api/v1/ws/logs/${encodeURIComponent(agentId)}/${encodeURIComponent(cid)}`);
    ws.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg.line) {
          logLines = [...logLines.slice(-300), `${msg.ts ?? ''} ${msg.line}`];
        } else if (msg.error) {
          logLines = [...logLines, `[error] ${msg.error}`];
        }
      } catch {
        // ignore
      }
    };
    logSocket = ws;
  }

  function openConsole(agentId: string, c: ContainerInfo) {
    if (!selected) return;
    const params = new URLSearchParams({
      console: '1',
      agent: agentId,
      container: c.id,
      stack: selected.name,
      name: c.name,
    });
    window.open(
      `/?${params.toString()}`,
      `pierward-console-${selected.name}-${c.id}`,
      'width=1020,height=660,menubar=no,toolbar=no,location=no,status=no',
    );
  }

  function startAddWeblink() {
    editingWeblinkId = '';
    weblinkPresetUrl = '';
    weblinkLabel = '';
    weblinkUrl = weblinkPresets[0]?.url ?? 'http://';
    weblinkViaProxy = selectedAgentIsProxied;
    showWeblinkForm = true;
  }

  function startEditWeblink(link: StackWeblink) {
    editingWeblinkId = link.id;
    weblinkPresetUrl = '';
    weblinkLabel = link.label;
    weblinkUrl = link.url;
    weblinkViaProxy = link.via_proxy;
    showWeblinkForm = true;
  }

  function onSelectWeblinkPreset() {
    if (!weblinkPresetUrl) return;
    weblinkUrl = weblinkPresetUrl;
    if (!weblinkLabel.trim()) {
      const match = weblinkPresets.find((p) => p.url === weblinkPresetUrl);
      if (match) {
        weblinkLabel = match.label.split(' — ')[0];
      }
    }
  }

  function toggleWeblinkScheme() {
    const trimmed = weblinkUrl.trim();
    if (/^https:\/\//i.test(trimmed)) {
      weblinkUrl = trimmed.replace(/^https:\/\//i, 'http://');
    } else if (/^http:\/\//i.test(trimmed)) {
      weblinkUrl = trimmed.replace(/^http:\/\//i, 'https://');
    } else {
      weblinkUrl = `https://${trimmed}`;
    }
  }

  async function saveWeblinkForm() {
    if (!selected) return;
    const url = weblinkUrl.trim();
    if (!url) return;
    weblinkBusy = true;
    error = '';
    try {
      const existing = selected.weblinks ?? [];
      let next: StackWeblink[];
      if (editingWeblinkId) {
        next = existing.map((l) =>
          l.id === editingWeblinkId
            ? { ...l, label: weblinkLabel.trim() || url, url, via_proxy: weblinkViaProxy }
            : l,
        );
      } else {
        next = [
          ...existing,
          { id: '', label: weblinkLabel.trim() || url, url, via_proxy: weblinkViaProxy },
        ];
      }
      const res = await api.saveStackWeblinks(selected.id, next);
      selected = { ...selected, weblinks: res.weblinks };
      showWeblinkForm = false;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to save weblink';
    } finally {
      weblinkBusy = false;
    }
  }

  async function deleteWeblink(linkId: string) {
    if (!selected) return;
    weblinkBusy = true;
    error = '';
    try {
      const next = (selected.weblinks ?? []).filter((l) => l.id !== linkId);
      const res = await api.saveStackWeblinks(selected.id, next);
      selected = { ...selected, weblinks: res.weblinks };
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to delete weblink';
    } finally {
      weblinkBusy = false;
    }
  }

  function formatBytes(bytes: number): string {
    if (!bytes || bytes <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let val = bytes;
    let idx = 0;
    while (val >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx++;
    }
    return `${val.toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`;
  }

  function formatMinuteLabel(iso: string): string {
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso.slice(11, 16);
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }

  function stateBadge(state: string) {
    if (state === 'running') return 'bg-emerald-500/15 text-emerald-300 border-emerald-500/30';
    if (state === 'error') return 'bg-rose-500/15 text-rose-300 border-rose-500/30';
    return 'bg-slate-800 text-slate-300 border-slate-700';
  }

  async function runPreflight() {
    if (!selected || !migTargetAgent) return;
    error = '';
    migPreflight = null;
    try {
      const res = await api.migrateStack(selected.id, { target_agent_id: migTargetAgent, dry_run: true });
      migPreflight = res.preflight;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Pre-flight check failed';
    }
  }

  async function executeMigration() {
    if (!selected || !migTargetAgent) return;
    busy = true;
    error = '';
    feedback = '';
    try {
      const res = await api.migrateStack(selected.id, { target_agent_id: migTargetAgent });
      migPreflight = res.preflight;
      await reload();
      feedback = 'Stack migrated successfully';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Migration failed';
    } finally {
      busy = false;
    }
  }

  async function executeFailover() {
    if (!selected || !migTargetAgent) return;
    busy = true;
    error = '';
    feedback = '';
    try {
      const res = await api.failoverStack(selected.id, { target_agent_id: migTargetAgent, snapshot_id: 'latest' });
      migPreflight = res.preflight;
      await reload();
      feedback = '1-Click Failover executed';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failover failed';
    } finally {
      busy = false;
    }
  }
</script>

<div class="grid grid-cols-1 lg:grid-cols-12 gap-5">
  <aside class="lg:col-span-4 space-y-3">
    <div class="flex items-center justify-between">
      <div class="flex items-center gap-2">
        <h2 class="text-sm font-semibold text-slate-200 uppercase tracking-wider">
          Stacks ({filteredStacks.length}{filteredStacks.length !== stacks.length ? ` / ${stacks.length}` : ''})
        </h2>
        {#if syncingStacks || loadingUnmanaged}
          <span
            class="inline-flex items-center gap-1 text-[11px] font-normal text-sky-400"
            title="Syncing live status from agents"
          >
            <span class="h-3 w-3 rounded-full border-2 border-sky-400/30 border-t-sky-400 animate-spin"></span>
            <span class="hidden sm:inline">Syncing</span>
          </span>
        {/if}
      </div>
      <button
        onclick={() => (showNewModal = true)}
        disabled={agents.length === 0}
        class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-40 px-3 py-1.5 text-xs font-semibold text-slate-950"
      >
        + Stack
      </button>
    </div>

    <!-- Sidebar Section Switcher: Managed Stacks vs External -->
    <div class="grid grid-cols-2 gap-1 rounded-xl border border-slate-800 bg-slate-900 p-1 text-xs font-medium">
      <button
        type="button"
        onclick={() => (sidebarSection = 'managed')}
        class="rounded-lg px-2.5 py-1.5 transition {sidebarSection === 'managed'
          ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
          : 'text-slate-400 hover:text-slate-200'}"
      >
        Managed ({filteredStacks.length})
      </button>
      <button
        type="button"
        onclick={() => (sidebarSection = 'external')}
        class="rounded-lg px-2.5 py-1.5 transition inline-flex items-center justify-center gap-1.5 {sidebarSection === 'external'
          ? 'bg-amber-500/20 text-amber-300 border border-amber-500/40'
          : 'text-slate-400 hover:text-slate-200'}"
      >
        <span>External ({filteredExternalCount})</span>
        {#if loadingUnmanaged}
          <span class="h-2.5 w-2.5 rounded-full border border-amber-400/30 border-t-amber-300 animate-spin"></span>
        {/if}
      </button>
    </div>

    {#if sidebarSection === 'managed'}
    <!-- View mode, search & sort controls -->
    <div class="space-y-2 rounded-xl border border-slate-800/80 bg-slate-900/50 p-2.5">
      <div class="grid grid-cols-2 gap-1 rounded-lg bg-slate-950 p-1 text-[11px] font-medium">
        <button
          type="button"
          onclick={() => (viewMode = 'list')}
          class="rounded-md px-2 py-1 transition {viewMode === 'list'
            ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
            : 'text-slate-400 hover:text-slate-200'}"
        >
          All Stacks
        </button>
        <button
          type="button"
          onclick={() => (viewMode = 'by_agent')}
          class="rounded-md px-2 py-1 transition {viewMode === 'by_agent'
            ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
            : 'text-slate-400 hover:text-slate-200'}"
        >
          By Agent ({agentGroups.length})
        </button>
      </div>

      <div class="relative">
        <input
          bind:value={searchQuery}
          placeholder="Search stacks or agents..."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 pr-7 text-xs text-slate-100 placeholder:text-slate-500 focus:border-sky-500 focus:outline-none"
        />
        {#if searchQuery}
          <button
            type="button"
            onclick={() => (searchQuery = '')}
            title="Clear search"
            class="absolute right-2 top-1/2 -translate-y-1/2 text-xs text-slate-400 hover:text-white"
          >
            ×
          </button>
        {/if}
      </div>

      <div class="flex items-center gap-1.5 text-[11px]">
        <select
          bind:value={agentFilter}
          aria-label="Filter by agent"
          class="min-w-0 flex-1 rounded-lg border border-slate-700 bg-slate-950 px-2 py-1 text-slate-200 focus:border-sky-500 focus:outline-none"
        >
          <option value="">All Agents</option>
          {#each runtimeAgents as ag}
            <option value={ag.id}>{ag.name}</option>
          {/each}
        </select>
        <select
          bind:value={sortBy}
          aria-label="Sort stacks by"
          class="rounded-lg border border-slate-700 bg-slate-950 px-2 py-1 text-slate-200 focus:border-sky-500 focus:outline-none"
        >
          <option value="name">Sort: Name</option>
          <option value="agent">Sort: Agent</option>
          <option value="state">Sort: Status</option>
          <option value="updated">Sort: Updated</option>
        </select>
        <button
          type="button"
          onclick={() => (sortDir = sortDir === 'asc' ? 'desc' : 'asc')}
          title={sortDir === 'asc' ? 'Ascending' : 'Descending'}
          class="rounded-lg border border-slate-700 bg-slate-950 px-2 py-1 text-slate-200 hover:bg-slate-800"
        >
          {sortDir === 'asc' ? '↑' : '↓'}
        </button>
      </div>
    </div>

    {#if viewMode === 'list'}
      {#if loadingStacks && stacks.length === 0}
        <div class="space-y-2">
          <div class="flex items-center justify-center gap-2 rounded-xl border border-slate-800/80 bg-slate-900/50 py-3 text-xs text-slate-400">
            <span class="h-3.5 w-3.5 rounded-full border-2 border-sky-500/30 border-t-sky-400 animate-spin"></span>
            <span>Loading stacks...</span>
          </div>
          {#each [1, 2, 3] as _}
            <div class="rounded-xl border border-slate-800/60 bg-slate-900/40 p-3.5 space-y-2 animate-pulse">
              <div class="flex items-center justify-between">
                <div class="h-3.5 w-28 rounded bg-slate-800"></div>
                <div class="h-4 w-14 rounded-full bg-slate-800"></div>
              </div>
              <div class="h-3 w-20 rounded bg-slate-800/70"></div>
            </div>
          {/each}
        </div>
      {:else if stacks.length === 0}
        <div class="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-400">
          No stacks yet. Click "+ Stack" to create your first service.
        </div>
      {:else if filteredStacks.length === 0}
        <div class="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-400">
          No matching stacks found.
        </div>
      {:else}
        <div class="space-y-2">
          {#each filteredStacks as st}
            <button
              onclick={() => selectStack(st.id)}
              class="w-full text-left rounded-xl border p-3.5 transition {selected?.id === st.id
                ? 'border-sky-500/60 bg-slate-900'
                : 'border-slate-800/80 bg-slate-900/50 hover:border-slate-700'}"
            >
              <div class="flex items-center justify-between">
                <span class="font-medium text-sm text-white">{st.name}</span>
                <span class="rounded-full border px-2 py-0.5 text-[11px] {stateBadge(st.state)}">{st.state}</span>
              </div>
              <div class="mt-1 text-xs text-slate-400">Agent: {st.agent_name || st.agent_id}</div>
            </button>
          {/each}
        </div>
      {/if}
    {:else}
      {#if agentGroups.length === 0}
        <div class="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-400">
          No matching agents or stacks found.
        </div>
      {:else}
        <div class="space-y-2.5">
          {#each agentGroups as grp}
            {@const isCollapsed = Boolean(collapsedAgents[grp.agentId])}
            {@const isSelectedAgent = selectedAgentId === grp.agentId}
            <div class="rounded-xl border bg-slate-900/50 overflow-hidden transition {isSelectedAgent ? 'border-sky-500/60 bg-slate-900' : 'border-slate-800'}">
              <div class="flex items-center gap-1 px-2 py-2 hover:bg-slate-800/50 transition">
                <button
                  type="button"
                  onclick={() => toggleAgentCollapse(grp.agentId)}
                  aria-label={isCollapsed ? 'Expand agent stacks' : 'Collapse agent stacks'}
                  class="rounded px-1.5 py-1 text-xs text-slate-400 hover:text-white hover:bg-slate-800 shrink-0"
                >
                  {isCollapsed ? '▸' : '▾'}
                </button>
                <button
                  type="button"
                  onclick={() => selectAgent(grp.agentId)}
                  class="flex-1 min-w-0 flex items-center justify-between gap-2 px-1.5 py-0.5 text-left"
                >
                  <div class="min-w-0">
                    <div class="flex items-center gap-2">
                      <span class="font-semibold text-sm text-white truncate">{grp.agentName}</span>
                      <span class="rounded-full border px-1.5 py-0.5 text-[10px] shrink-0 {grp.status === 'online'
                        ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300'
                        : 'border-slate-700 bg-slate-800 text-slate-400'}">
                        {grp.status}
                      </span>
                    </div>
                    {#if grp.hostname || grp.ipAddress || grp.runtime !== '-' || grp.arch}
                      <div class="text-[10px] text-slate-500 truncate">
                        {[grp.hostname, grp.ipAddress, grp.runtime !== '-' ? grp.runtime : '', grp.arch].filter(Boolean).join(' · ')}
                      </div>
                    {/if}
                  </div>
                  <span class="rounded-full bg-slate-800 border border-slate-700 px-2 py-0.5 text-[11px] text-slate-300 shrink-0">
                    {grp.stacks.length} {grp.stacks.length === 1 ? 'stack' : 'stacks'}
                  </span>
                </button>
              </div>

              {#if !isCollapsed}
                <div class="border-t border-slate-800/80 p-2 space-y-1.5 bg-slate-950/40">
                  {#if grp.stacks.length === 0}
                    <div class="px-2 py-2 text-[11px] text-slate-500 italic">No stacks installed on this agent.</div>
                  {:else}
                    {#each grp.stacks as st}
                      <button
                        onclick={() => selectStack(st.id)}
                        class="w-full text-left rounded-lg border px-3 py-2 transition {selected?.id === st.id
                          ? 'border-sky-500/60 bg-slate-900'
                          : 'border-slate-800/80 bg-slate-900/60 hover:border-slate-700'}"
                      >
                        <div class="flex items-center justify-between gap-2">
                          <span class="font-medium text-xs text-white truncate">{st.name}</span>
                          <span class="rounded-full border px-2 py-0.5 text-[10px] shrink-0 {stateBadge(st.state)}">{st.state}</span>
                        </div>
                      </button>
                    {/each}
                  {/if}
                </div>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    {/if}
    {:else}
    <div class="space-y-2.5">
      <div class="flex items-center justify-between">
        <h2 class="text-xs font-semibold text-slate-300 uppercase tracking-wider">
          External Containers ({filteredExternalCount}{filteredExternalCount !== visibleUnmanagedCount ? ` / ${visibleUnmanagedCount}` : ''})
        </h2>
        <button
          onclick={() => reload()}
          class="text-[11px] text-slate-400 hover:text-slate-200"
          title="Refresh container list"
        >
          ↻ Refresh
        </button>
      </div>
      <label class="flex items-center gap-2 text-[11px] text-slate-400 cursor-pointer select-none">
        <input
          type="checkbox"
          bind:checked={showAgentContainers}
          class="rounded border-slate-700 bg-slate-950 text-sky-500 focus:ring-0"
        />
        <span>
          Show agent containers{hiddenAgentContainerCount > 0 ? ` (${hiddenAgentContainerCount})` : ''}
        </span>
      </label>
      {#if loadingUnmanaged && externalGroups.length === 0}
        <div class="flex items-center justify-center gap-2 rounded-xl border border-slate-800/80 bg-slate-900/40 p-5 text-xs text-slate-400">
          <span class="h-3.5 w-3.5 rounded-full border-2 border-amber-400/30 border-t-amber-300 animate-spin"></span>
          <span>Scanning agents for external containers...</span>
        </div>
      {:else if filteredExternalGroups.length === 0}
        <div class="rounded-xl border border-dashed border-slate-800/80 p-4 text-center text-[11px] text-slate-500">
          {externalGroups.length === 0 ? 'No unmanaged containers found on connected agents.' : 'No matching external containers found.'}
        </div>
      {:else}
        <div class="space-y-2">
          {#each filteredExternalGroups as grp}
            {@const runningCount = grp.containers.filter((c) => c.state === 'running').length}
            <button
              onclick={() => selectExternalGroup(grp.key)}
              class="w-full text-left rounded-xl border p-3 transition {selectedExternalKey === grp.key
                ? 'border-amber-500/60 bg-slate-900'
                : 'border-slate-800/80 bg-slate-900/40 hover:border-slate-700'}"
            >
              <div class="flex items-center justify-between gap-2">
                <span class="font-medium text-sm text-slate-100 truncate">{grp.label}</span>
                <span class="rounded-full border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 text-[10px] text-amber-300 shrink-0">
                  External ({runningCount}/{grp.containers.length})
                </span>
              </div>
              <div class="mt-1 flex items-center justify-between text-[11px] text-slate-400">
                <span>Agent: {grp.agentName}</span>
                {#if grp.composeProject}
                  <span class="text-slate-500">Compose Project</span>
                {/if}
              </div>
            </button>
          {/each}
        </div>
      {/if}
    </div>
    {/if}
  </aside>

  <section class="lg:col-span-8 space-y-4">
    {#if selected}
      <div class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <div class="flex items-center gap-2">
              <h1 class="text-xl font-semibold text-white">{selected.name}</h1>
              <span class="rounded-full border px-2.5 py-0.5 text-xs {stateBadge(selected.state)}">{selected.state}</span>
              {#if loadingDetail}
                <span class="inline-flex items-center gap-1 text-[11px] text-slate-400">
                  <span class="h-3 w-3 rounded-full border-2 border-sky-500/30 border-t-sky-400 animate-spin"></span>
                  <span>Syncing...</span>
                </span>
              {/if}
            </div>
            <p class="text-xs text-slate-400 mt-0.5">Agent: {selected.agent_name || selected.agent_id}</p>
          </div>
          <div class="flex flex-wrap gap-2">
            <button onclick={deploySelected} disabled={busy} class="rounded-lg bg-emerald-500 hover:bg-emerald-400 disabled:opacity-40 px-3 py-1.5 text-xs font-semibold text-slate-950">Deploy</button>
            <button onclick={pullAndDeploySelected} disabled={busy} class="rounded-lg border border-emerald-500/40 bg-emerald-500/15 hover:bg-emerald-500/25 disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-emerald-300">Pull &amp; Deploy</button>
            <button onclick={restartSelected} disabled={busy} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 disabled:opacity-40 px-3 py-1.5 text-xs text-slate-200">Restart</button>
            <button onclick={stopSelected} disabled={busy} class="rounded-lg border border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20 disabled:opacity-40 px-3 py-1.5 text-xs text-amber-300">Stop</button>
            <button onclick={deleteSelected} disabled={busy} class="rounded-lg border border-rose-500/40 bg-rose-500/10 hover:bg-rose-500/20 disabled:opacity-40 px-3 py-1.5 text-xs text-rose-300">Delete</button>
          </div>
        </div>

        <!-- Detail Sub-Tabs -->
        <div class="flex flex-wrap gap-1 border-b border-slate-800 pb-2 text-xs">
          <button
            type="button"
            onclick={() => (detailTab = 'overview')}
            class="rounded-lg px-3 py-1.5 font-medium transition {detailTab === 'overview'
              ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
              : 'text-slate-400 hover:text-white'}"
          >
            Overview ({containers.length})
          </button>
          <button
            type="button"
            onclick={() => (detailTab = 'volumes')}
            class="rounded-lg px-3 py-1.5 font-medium transition {detailTab === 'volumes'
              ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
              : 'text-slate-400 hover:text-white'}"
          >
            Volumes ({displayVolumes.length})
          </button>
          <button
            type="button"
            onclick={() => (detailTab = 'config')}
            class="rounded-lg px-3 py-1.5 font-medium transition {detailTab === 'config'
              ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
              : 'text-slate-400 hover:text-white'}"
          >
            Configuration
            {#if (selected.portability_warnings?.length ?? 0) > 0}
              <span class="ml-1 rounded-full bg-amber-500/20 px-1.5 py-0.2 text-[10px] text-amber-200">{selected.portability_warnings.length}</span>
            {/if}
          </button>
          <button
            type="button"
            onclick={() => (detailTab = 'network')}
            class="rounded-lg px-3 py-1.5 font-medium transition {detailTab === 'network'
              ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
              : 'text-slate-400 hover:text-white'}"
          >
            Network &amp; Migration
          </button>
        </div>

        {#if feedback}
          <div class="rounded-lg border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-300">{feedback}</div>
        {/if}
        {#if error}
          <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
        {/if}

        {#if showActionOutput}
          <div class="terminal-surface rounded-xl border border-slate-800 bg-black p-3 space-y-2">
            <div class="flex items-center justify-between text-xs">
              <div class="flex items-center gap-2 text-slate-300">
                {#if actionRunning}
                  <span class="inline-block h-2.5 w-2.5 rounded-full bg-emerald-400 animate-ping"></span>
                {/if}
                <span class="font-medium">Docker Output:</span>
                <span class="text-slate-400">{actionStatus}</span>
              </div>
              <div class="flex items-center gap-3">
                <button onclick={() => (actionLines = [])} class="text-slate-400 hover:text-slate-200">Clear</button>
                <button onclick={() => (showActionOutput = false)} class="text-rose-400 hover:text-rose-300">Close</button>
              </div>
            </div>
            <pre
              bind:this={actionOutputEl}
              class="text-[11px] leading-relaxed text-emerald-100/90 max-h-60 overflow-y-auto whitespace-pre-wrap font-mono"
            >{actionLines.join('\n') || 'Waiting for Docker output...'}</pre>
          </div>
        {/if}

        {#if detailTab === 'overview'}
        <!-- Weblinks -->
        <div class="space-y-2">
          <div class="flex items-center justify-between">
            <div class="text-xs font-semibold text-slate-300 uppercase tracking-wider">
              Weblinks ({selected.weblinks?.length ?? 0})
            </div>
            <button
              onclick={startAddWeblink}
              class="rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 px-2.5 py-1 text-xs font-medium text-sky-300"
            >
              + Link
            </button>
          </div>

          {#if (selected.weblinks?.length ?? 0) > 0}
            <div class="space-y-1.5">
              {#each selected.weblinks ?? [] as link}
                {@const href = link.via_proxy
                  ? `/api/v1/stacks/${encodeURIComponent(selected.id)}/links/${encodeURIComponent(link.id)}/proxy/`
                  : link.url}
                <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/70 px-3 py-2 text-xs">
                  <div class="flex flex-wrap items-center gap-2 min-w-0">
                    <a
                      {href}
                      target="_blank"
                      rel="noopener noreferrer"
                      class="font-medium text-sky-300 hover:text-sky-200 underline underline-offset-2 truncate"
                    >
                      {link.label || link.url} ↗
                    </a>
                    <span class="text-slate-500 truncate">{link.url}</span>
                    {#if link.via_proxy}
                      <span class="rounded-full border border-[#7DD3FC]/40 bg-[#7DD3FC]/10 px-2 py-0.5 text-[10px] text-[#7DD3FC]">
                        Proxy-Tunnel
                      </span>
                    {/if}
                  </div>
                  <div class="flex gap-1.5">
                    <button
                      onclick={() => startEditWeblink(link)}
                      disabled={weblinkBusy}
                      class="rounded border border-slate-700 bg-slate-800 hover:bg-slate-700 px-2 py-0.5 text-slate-300"
                    >
                      Edit
                    </button>
                    <button
                      onclick={() => deleteWeblink(link.id)}
                      disabled={weblinkBusy}
                      class="rounded border border-rose-500/40 bg-rose-500/10 hover:bg-rose-500/20 px-2 py-0.5 text-rose-300"
                    >
                      ×
                    </button>
                  </div>
                </div>
              {/each}
            </div>
          {:else if !showWeblinkForm}
            <div class="text-xs text-slate-500">No weblinks configured yet.</div>
          {/if}

          {#if showWeblinkForm}
            <div class="rounded-xl border border-slate-800 bg-slate-950/80 p-3 space-y-2.5 text-xs">
              {#if weblinkPresets.length > 0}
                <div>
                  <label class="block text-[11px] text-slate-400 mb-1">Preset (IP + exposed ports)</label>
                  <select
                    bind:value={weblinkPresetUrl}
                    onchange={onSelectWeblinkPreset}
                    class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-200"
                  >
                    <option value="">Manual or select a port suggestion...</option>
                    {#each weblinkPresets as preset}
                      <option value={preset.url}>{preset.label}</option>
                    {/each}
                  </select>
                </div>
              {/if}
              <div class="grid grid-cols-1 md:grid-cols-2 gap-2">
                <div>
                  <label class="block text-[11px] text-slate-400 mb-1">Label</label>
                  <input
                    bind:value={weblinkLabel}
                    placeholder="e.g. Admin UI"
                    class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-white"
                  />
                </div>
                <div>
                  <label class="block text-[11px] text-slate-400 mb-1">URL (incl. optional subpath)</label>
                  <div class="flex gap-1.5">
                    <button
                      type="button"
                      onclick={toggleWeblinkScheme}
                      title="Toggle between http:// and https://"
                      class="shrink-0 rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-2 py-1.5 text-[11px] font-mono text-sky-300"
                    >
                      {weblinkUrl.trim().toLowerCase().startsWith('https://') ? 'https://' : 'http://'}
                    </button>
                    <input
                      bind:value={weblinkUrl}
                      placeholder="http://192.168.1.50:8080/admin"
                      class="min-w-0 flex-1 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-sky-200 font-mono"
                    />
                  </div>
                </div>
              </div>
              <div class="flex flex-wrap items-center justify-between gap-2 pt-1">
                <label class="flex items-center gap-2 text-xs text-slate-300 cursor-pointer">
                  <input type="checkbox" bind:checked={weblinkViaProxy} class="rounded border-slate-600 bg-slate-900" />
                  <span>Tunnel via PierWard Proxy (for isolated/proxied hosts)</span>
                </label>
                <div class="flex gap-2">
                  <button
                    onclick={() => (showWeblinkForm = false)}
                    disabled={weblinkBusy}
                    class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1 text-slate-300"
                  >
                    Cancel
                  </button>
                  <button
                    onclick={saveWeblinkForm}
                    disabled={weblinkBusy || !weblinkUrl.trim()}
                    class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-40 px-3 py-1 font-semibold text-slate-950"
                  >
                    Save
                  </button>
                </div>
              </div>
            </div>
          {/if}
        </div>

        <!-- Volumes -->
        {:else if detailTab === 'volumes'}
        <div class="space-y-2">
          <div class="text-xs font-semibold text-slate-300 uppercase tracking-wider">
            Volumes ({displayVolumes.length})
          </div>
          {#if displayVolumes.length === 0}
            <div class="text-xs text-slate-500">No volumes or mounts declared in this stack.</div>
          {:else}
            <div class="grid grid-cols-1 md:grid-cols-2 gap-2">
              {#each displayVolumes as vol (vol.name)}
                <div class="rounded-xl border border-slate-800 bg-slate-950/70 px-3 py-2 text-xs flex items-center justify-between gap-2">
                  <div class="min-w-0 space-y-0.5">
                    <div class="flex flex-wrap items-center gap-1.5">
                      <span class="font-mono font-medium text-white truncate">{vol.name}</span>
                      <span
                        class="rounded px-1.5 py-0.5 text-[10px] {vol.kind === 'named'
                          ? 'bg-sky-500/15 text-sky-300'
                          : 'bg-slate-800 text-slate-300'}"
                      >
                        {vol.kind === 'named' ? 'Named Volume' : 'Bind Mount'}
                      </span>
                      {#if vol.inUse}
                        <span class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] text-emerald-300">In Use</span>
                      {/if}
                    </div>
                    {#if vol.target}
                      <div class="font-mono text-[11px] text-slate-400 truncate">→ {vol.target}</div>
                    {/if}
                    {#if vol.mountpoint}
                      <div class="font-mono text-[10px] text-slate-500 truncate">{vol.mountpoint}</div>
                    {/if}
                  </div>
                  {#if vol.kind === 'named' && onOpenVolume}
                    <button
                      onclick={() => onOpenVolume?.(selected!.agent_id, vol.name, { id: selected!.id, name: selected!.name })}
                      class="shrink-0 rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 px-2.5 py-1 text-[11px] font-medium text-sky-200"
                    >
                      Open Volume →
                    </button>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}
        </div>

        <!-- Container, Metriken, Console & Live-Logs -->
        {/if}
        {#if detailTab === 'overview'}
        <div class="space-y-2">
          <div class="text-xs font-semibold text-slate-300 uppercase tracking-wider">Containers ({containers.length})</div>
          {#if containers.length === 0}
            <div class="text-xs text-slate-500">No running/detected containers (visible after deploy).</div>
          {:else}
            <div class="space-y-2">
              {#each containers as c}
                {@const st = containerStats[c.id]}
                {@const hist = containerHistory[c.id] ?? []}
                <div class="rounded-xl border border-slate-800 bg-slate-950/70 px-3 py-2.5 text-xs space-y-2.5">
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="space-y-1">
                      <div class="flex flex-wrap items-center gap-2">
                        <span class="font-medium text-white">{c.name}</span>
                        <span class="text-slate-400">{c.image}</span>
                        <span class="rounded-full border px-2 py-0.5 text-[10px] {stateBadge(c.state)}">{c.state}</span>
                      </div>
                      <div class="flex flex-wrap items-center gap-2 text-[11px] text-slate-400">
                        <span class="rounded bg-slate-900 border border-slate-800 px-2 py-0.5">
                          CPU: <strong class="text-sky-300">{c.state === 'running' && st ? `${st.cpu_percent.toFixed(1)} %` : '–'}</strong>
                        </span>
                        <span class="rounded bg-slate-900 border border-slate-800 px-2 py-0.5">
                          RAM: <strong class="text-emerald-300">{c.state === 'running' && st
                            ? (st.mem_limit_bytes > 0
                                ? `${formatBytes(st.mem_usage_bytes)} / ${formatBytes(st.mem_limit_bytes)}`
                                : formatBytes(st.mem_usage_bytes))
                            : '–'}</strong>
                        </span>
                      </div>
                    </div>
                    <div class="flex flex-wrap gap-1.5">
                      <button
                        onclick={() => openConsole(selected!.agent_id, c)}
                        disabled={c.state !== 'running'}
                        class="rounded border border-emerald-500/40 bg-emerald-500/10 px-2 py-1 text-emerald-300 hover:bg-emerald-500/20 disabled:opacity-40"
                      >
                        Console
                      </button>
                      <button onclick={() => openLogs(selected!.agent_id, c.id)} class="rounded border border-sky-500/40 bg-sky-500/10 px-2 py-1 text-sky-300 hover:bg-sky-500/20">Live-Logs</button>
                      <button onclick={() => api.containerAction(selected!.agent_id, c.id, 'restart').then(() => selectStack(selected!.id))} class="rounded border border-slate-700 bg-slate-800 px-2 py-1 text-slate-200 hover:bg-slate-700">Restart</button>
                    </div>
                  </div>
                  {#if c.state === 'running' && hist.length > 0}
                    <div class="grid grid-cols-1 sm:grid-cols-2 gap-2">
                      <MetricMiniChart
                        title="CPU (15 Min.)"
                        unit="percent"
                        compact={true}
                        height={42}
                        buckets={hist.map((b) => ({
                          label: formatMinuteLabel(b.minute),
                          avg: b.cpu_avg,
                          max: b.cpu_max,
                          samples: b.samples,
                        }))}
                      />
                      <MetricMiniChart
                        title="RAM (15 Min.)"
                        unit="bytes"
                        compact={true}
                        height={42}
                        buckets={hist.map((b) => ({
                          label: formatMinuteLabel(b.minute),
                          avg: b.mem_avg,
                          max: b.mem_max,
                          samples: b.samples,
                        }))}
                      />
                    </div>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}
        </div>

        {#if logContainerId}
          <div class="terminal-surface rounded-xl border border-slate-800 bg-black p-3 space-y-2">
            <div class="flex items-center justify-between text-xs text-slate-400">
              <span>Live Log Stream: <code class="text-sky-300">{logContainerId}</code></span>
              <button onclick={() => { logSocket?.close(); logContainerId = ''; }} class="text-rose-400">Close</button>
            </div>
            <pre class="text-[11px] leading-relaxed text-slate-200 max-h-56 overflow-y-auto whitespace-pre-wrap">{logLines.join('\n') || 'Waiting for log lines...'}</pre>
          </div>
        {/if}
        {/if}

        {#if detailTab === 'config'}
          <div class="space-y-4">
            {#if selected.portability_warnings?.length > 0}
              <div class="rounded-xl border border-amber-500/30 bg-amber-500/10 p-3 space-y-1">
                <div class="text-xs font-semibold text-amber-300">Portability Warnings</div>
                {#each selected.portability_warnings as w}
                  <div class="text-xs text-amber-200/90">• [{w.code}] {w.message}</div>
                {/each}
              </div>
            {/if}

            <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-2">
              <div class="flex gap-2">
                <button onclick={() => (editorTab = 'compose')} class="px-3 py-1 rounded-lg text-xs {editorTab === 'compose' ? 'bg-sky-500 text-slate-950 font-semibold' : 'bg-slate-800 text-slate-300'}">compose.yaml</button>
                <button onclick={() => (editorTab = 'env')} class="px-3 py-1 rounded-lg text-xs {editorTab === 'env' ? 'bg-sky-500 text-slate-950 font-semibold' : 'bg-slate-800 text-slate-300'}">.env</button>
                <button onclick={() => (editorTab = 'effective')} class="px-3 py-1 rounded-lg text-xs {editorTab === 'effective' ? 'bg-sky-500 text-slate-950 font-semibold' : 'bg-slate-800 text-slate-300'}">Effective Compose Preview</button>
              </div>
              <button onclick={saveStack} disabled={busy} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 disabled:opacity-40 px-3 py-1 text-xs text-slate-200">Save</button>
            </div>

            {#if editorTab === 'compose'}
              <textarea rows="12" bind:value={editCompose} class="w-full rounded-xl border border-slate-800 bg-slate-950 p-3 text-xs text-sky-100 focus:border-sky-500 focus:outline-none font-mono"></textarea>
            {:else if editorTab === 'env'}
              <textarea rows="8" bind:value={editEnv} placeholder="KEY=VALUE" class="w-full rounded-xl border border-slate-800 bg-slate-950 p-3 text-xs text-slate-200 focus:border-sky-500 focus:outline-none font-mono"></textarea>
            {:else}
              <pre class="w-full rounded-xl border border-slate-800 bg-slate-950 p-3 text-xs text-emerald-200 overflow-x-auto max-h-80">{effectivePreview}</pre>
            {/if}
          </div>
        {/if}

        {#if detailTab === 'network'}
          <div class="space-y-4">
            <!-- IPAM Assignments -->
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
              <div class="text-xs font-semibold text-slate-300 uppercase tracking-wider">Network &amp; IPAM Assignments</div>
              {#if selected.allocations && selected.allocations.length > 0}
                <div class="space-y-1.5">
                  {#each selected.allocations as al}
                    <div class="flex items-center justify-between rounded-lg bg-slate-900 border border-slate-800 px-3 py-1.5 text-xs">
                      <span><strong class="text-white">{al.service_name}</strong> → {al.network_name} (<code class="text-sky-300">{al.ipv4_address}</code>)</span>
                      <button onclick={() => removeAlloc(al.network_id, al.id)} class="text-rose-400 hover:text-rose-300">Remove</button>
                    </div>
                  {/each}
                </div>
              {/if}
              {#if networks.length > 0}
                <div class="grid grid-cols-1 md:grid-cols-4 gap-2">
                  <select bind:value={allocNetId} class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs">
                    <option value="">Select network...</option>
                    {#each networks as n}
                      <option value={n.id}>{n.name} ({n.driver})</option>
                    {/each}
                  </select>
                  <input bind:value={allocSvc} placeholder="Service" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs" />
                  <input bind:value={allocIP} placeholder="IP (empty = auto)" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs" />
                  <button onclick={assignIP} disabled={!allocNetId} class="rounded-lg bg-sky-500/20 border border-sky-500/40 text-sky-300 hover:bg-sky-500/30 px-3 py-1.5 text-xs font-medium disabled:opacity-40">
                    Assign IP
                  </button>
                </div>
              {/if}
            </div>

            <!-- Migration & 1-Click Failover -->
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
              <div class="text-xs font-semibold text-slate-300 uppercase tracking-wider">Migration &amp; 1-Click Failover</div>
              <div class="flex flex-wrap gap-2 items-center text-xs">
                <select bind:value={migTargetAgent} class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5">
                  <option value="">Select target agent...</option>
                  {#each agents.filter((a) => a.id !== selected?.agent_id && a.runtime_type !== 'proxy') as a}
                    <option value={a.id}>{a.name} ({a.os}/{a.arch}, {a.status})</option>
                  {/each}
                </select>
                <button onclick={runPreflight} disabled={!migTargetAgent || busy} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-slate-200 disabled:opacity-40">
                  Pre-Flight (Dry-Run)
                </button>
                <button onclick={executeMigration} disabled={!migTargetAgent || busy} class="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 font-medium text-white disabled:opacity-40">
                  Migrate
                </button>
                <button onclick={executeFailover} disabled={!migTargetAgent || busy} class="rounded-lg border border-amber-500/40 bg-amber-500/15 hover:bg-amber-500/25 px-3 py-1.5 font-medium text-amber-300 disabled:opacity-40">
                  1-Click Failover
                </button>
              </div>
              {#if migPreflight}
                <div class="rounded-lg border p-2.5 text-xs space-y-1 {migPreflight.ok ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-200' : 'border-rose-500/40 bg-rose-500/10 text-rose-200'}">
                  <div class="font-semibold">{migPreflight.ok ? 'Pre-Flight OK' : 'Pre-Flight failed'}</div>
                  {#each migPreflight.errors as errLine}
                    <div>✗ {errLine}</div>
                  {/each}
                  {#each migPreflight.warnings as warnLine}
                    <div class="text-amber-300">⚠ {warnLine}</div>
                  {/each}
                </div>
              {/if}
            </div>
          </div>
        {/if}
      </div>
    {:else if selectedAgent}
      <AgentDetailCard
        agent={selectedAgent}
        componentUpdate={componentUpdatesById[selectedAgent.id]}
        hasGithubRepo={Boolean(sysStatus?.config?.github_repo)}
        onChanged={async () => {
          await onAgentsChanged?.();
          await reload();
        }}
        onDeleted={async (id) => {
          if (selectedAgentId === id) {
            selectedAgentId = null;
          }
          await onAgentsChanged?.();
          await reload();
        }}
        onSystemUpdateTriggered={loadSystemUpdateStatus}
      />
    {:else if selectedExternal}
      <div class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <div class="flex items-center gap-2">
              <h1 class="text-xl font-semibold text-white">{selectedExternal.label}</h1>
              <span class="rounded-full border border-amber-500/40 bg-amber-500/10 px-2.5 py-0.5 text-xs text-amber-300">
                Not managed by PierWard
              </span>
            </div>
            <p class="text-xs text-slate-400 mt-0.5">
              Agent: {selectedExternal.agentName}
              {#if selectedExternal.composeProject}
                · Compose Project: <code class="font-mono text-slate-300">{selectedExternal.composeProject}</code>
              {/if}
            </p>
          </div>
          <button
            onclick={() =>
              (adoptTarget = {
                agentId: selectedExternal.agentId,
                agentName: selectedExternal.agentName,
                containers: selectedExternal.containers,
                initialStackName: selectedExternal.label,
              })}
            disabled={selectedExternal.containers.every((c) => c.is_pierward_self)}
            class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-40 px-3.5 py-2 text-xs font-semibold text-slate-950"
          >
            Migrate to PierWard
          </button>
        </div>

        {#if error}
          <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
        {/if}

        <div class="space-y-2">
          {#each selectedExternal.containers as c}
            <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3.5 space-y-2 text-xs">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="flex items-center gap-2 min-w-0">
                  <span class="font-medium text-sm text-white truncate">{c.name}</span>
                  <span class="rounded-full border px-2 py-0.5 text-[11px] {stateBadge(c.state)}">{c.state}</span>
                  {#if c.is_pierward_self}
                    <span class="rounded-full border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 text-[10px] text-sky-300">PierWard System Container</span>
                  {/if}
                </div>
                <div class="flex items-center gap-1.5">
                  {#if !c.is_pierward_self}
                    <button onclick={() => externalContainerAction(c.agent_id, c.id, 'start')} disabled={busy} class="rounded border border-slate-700 px-2 py-1 text-[11px] text-slate-200 hover:bg-slate-800">Start</button>
                    <button onclick={() => externalContainerAction(c.agent_id, c.id, 'restart')} disabled={busy} class="rounded border border-slate-700 px-2 py-1 text-[11px] text-slate-200 hover:bg-slate-800">Restart</button>
                    <button onclick={() => externalContainerAction(c.agent_id, c.id, 'stop')} disabled={busy} class="rounded border border-amber-500/40 px-2 py-1 text-[11px] text-amber-300 hover:bg-amber-500/10">Stop</button>
                  {/if}
                  <button onclick={() => openLogs(c.agent_id, c.id)} class="rounded border border-sky-500/40 px-2 py-1 text-[11px] text-sky-300 hover:bg-sky-500/10">Logs</button>
                  {#if selectedExternal.containers.length > 1 && !c.is_pierward_self}
                    <button
                      onclick={() =>
                        (adoptTarget = {
                          agentId: c.agent_id,
                          agentName: c.agent_name,
                          containers: [c],
                          initialStackName: c.name,
                        })}
                      class="rounded border border-sky-500/40 bg-sky-500/10 px-2 py-1 text-[11px] text-sky-300 hover:bg-sky-500/20"
                    >
                      Migrate Individually
                    </button>
                  {/if}
                </div>
              </div>
              <div class="text-slate-400">
                Image: <code class="font-mono text-slate-300">{c.image}</code> · Status: {c.status}
              </div>
              {#if (c.ports?.length ?? 0) > 0}
                <div class="text-slate-400">
                  Ports: {(c.ports ?? []).map((p) => `${p.host_ip || '0.0.0.0'}:${p.host_port}->${p.container_port}/${p.protocol}`).join(', ')}
                </div>
              {/if}
              {#if c.working_dir || c.env_file}
                <div class="text-slate-500 text-[11px]">
                  {#if c.working_dir}WorkingDir: <code class="font-mono">{c.working_dir}</code>{/if}
                  {#if c.env_file} · Env-File: <code class="font-mono">{c.env_file}</code>{/if}
                </div>
              {/if}
            </div>
          {/each}
        </div>

        {#if logContainerId}
          <div class="terminal-surface rounded-xl border border-slate-800 bg-black p-3 space-y-2">
            <div class="flex items-center justify-between text-xs text-slate-400">
              <span>Live Logs: {logContainerId.slice(0, 12)}</span>
              <button onclick={() => { logSocket?.close(); logContainerId = ''; }} class="text-rose-400 hover:text-rose-300">Close</button>
            </div>
            <pre class="text-[11px] leading-relaxed text-slate-200 max-h-60 overflow-y-auto whitespace-pre-wrap font-mono">{logLines.join('\n') || 'Waiting for log lines...'}</pre>
          </div>
        {/if}
      </div>
    {:else if loadingStacks || loadingDetail}
      <div class="rounded-2xl border border-slate-800 bg-slate-900/40 p-12 flex flex-col items-center justify-center gap-3 text-sm text-slate-400">
        <span class="h-6 w-6 rounded-full border-2 border-sky-500/30 border-t-sky-400 animate-spin"></span>
        <span>{loadingStacks ? 'Loading stacks...' : 'Loading stack details...'}</span>
      </div>
    {:else}
      <div class="rounded-2xl border border-slate-800 bg-slate-900/40 p-12 text-center text-sm text-slate-400">
        Select a stack or external container on the left, or create a new stack.
      </div>
    {/if}
  </section>
</div>

{#if showNewModal}
  <NewStackModal
    {agents}
    {networks}
    onClose={() => (showNewModal = false)}
    onCreated={async (st) => {
      showNewModal = false;
      await reload();
      await selectStack(st.id);
    }}
  />
{/if}

{#if adoptTarget}
  <AdoptContainerModal
    agentId={adoptTarget.agentId}
    agentName={adoptTarget.agentName}
    containers={adoptTarget.containers}
    initialStackName={adoptTarget.initialStackName}
    onClose={() => (adoptTarget = null)}
    onAdopted={async (st) => {
      adoptTarget = null;
      selectedExternalKey = null;
      await reload();
      await selectStack(st.id);
    }}
  />
{/if}
