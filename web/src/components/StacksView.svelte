<script lang="ts">
  import { api, type Agent, type ContainerInfo, type ContainerMinuteBucket, type ContainerStats, type NetworkRecord, type Stack, type StackWeblink, type UnmanagedContainer } from '../lib/api';
  import NewStackModal from './NewStackModal.svelte';
  import AdoptContainerModal from './AdoptContainerModal.svelte';
  import MetricMiniChart from './MetricMiniChart.svelte';

  interface Props {
    agents: Agent[];
    networks: NetworkRecord[];
  }

  let { agents, networks }: Props = $props();

  let stacks = $state<Stack[]>([]);
  let selected = $state<Stack | null>(null);
  let unmanaged = $state<UnmanagedContainer[]>([]);
  let selectedExternalKey = $state<string | null>(null);
  let adoptTarget = $state<{ agentId: string; agentName: string; containers: UnmanagedContainer[]; initialStackName: string } | null>(null);
  let containers = $state<ContainerInfo[]>([]);
  let containerStats = $state<Record<string, ContainerStats>>({});
  let containerHistory = $state<Record<string, ContainerMinuteBucket[]>>({});
  let agentHostIPs = $state<string[]>([]);
  let editCompose = $state('');
  let editEnv = $state('');
  let effectivePreview = $state('');
  let editorTab = $state<'compose' | 'env' | 'effective'>('compose');
  let showConfig = $state(false);
  let showNewModal = $state(false);
  let busy = $state(false);
  let feedback = $state('');
  let error = $state('');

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
    for (const c of containers) {
      for (const p of c.ports ?? []) {
        if (!p.host_port || p.host_port <= 0) continue;
        const scheme = [443, 3443, 8443, 9443].includes(p.host_port) ? 'https' : 'http';
        const isWildcard = !p.host_ip || p.host_ip === '0.0.0.0' || p.host_ip === '::';
        const targetIPs = isWildcard ? ips : [p.host_ip];
        for (const ip of targetIPs) {
          const url = `${scheme}://${ip}:${p.host_port}`;
          add(`${c.name} — ${url} (Port ${p.host_port})`, url);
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

  const externalGroups = $derived.by(() => {
    const map = new Map<string, ExternalGroup>();
    for (const c of unmanaged) {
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

  export async function reload() {
    const [res, unmRes] = await Promise.all([
      api.listStacks(),
      api.listUnmanagedContainers().catch(() => ({ containers: [] as UnmanagedContainer[] })),
    ]);
    stacks = res.stacks ?? [];
    unmanaged = unmRes.containers ?? [];
    if (selected) {
      const stillThere = stacks.find((s) => s.id === selected?.id);
      if (stillThere) {
        await selectStack(stillThere.id);
      } else {
        selected = null;
      }
    } else if (!selectedExternalKey && stacks.length > 0) {
      await selectStack(stacks[0].id);
    }
  }

  function selectExternalGroup(key: string) {
    selected = null;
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
      error = err instanceof Error ? err.message : 'Container-Aktion fehlgeschlagen';
    } finally {
      busy = false;
    }
  }

  async function selectStack(id: string) {
    selectedExternalKey = null;
    error = '';
    try {
      const res = await api.getStack(id);
      selected = res.stack;
      containers = res.containers ?? [];
      containerStats = res.container_stats ?? {};
      containerHistory = res.container_history ?? {};
      agentHostIPs = res.agent_host_ips ?? [];
      editCompose = res.stack.compose_yaml;
      editEnv = res.stack.env_plaintext ?? '';
      const eff = await api.effectiveCompose(id);
      effectivePreview = eff.effective_compose;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Stack konnte nicht geladen werden';
    }
  }

  $effect(() => {
    reload();
    const timer = setInterval(() => {
      if (selected && !busy && !actionRunning) {
        api.getStack(selected.id).then((res) => {
          if (selected && res.stack.id === selected.id) {
            selected = res.stack;
            containers = res.containers ?? [];
            containerStats = res.container_stats ?? {};
            containerHistory = res.container_history ?? {};
            agentHostIPs = res.agent_host_ips ?? [];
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
      feedback = 'Gespeichert';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Speichern fehlgeschlagen';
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
        ? 'Stoppe Stack...'
        : pull
          ? 'Lade Images herunter und deploye Stack...'
          : action === 'restart'
            ? 'Starte Stack neu...'
            : 'Deploye Stack...';
    error = '';
    feedback = '';

    try {
      if (action === 'deploy' || action === 'restart') {
        await api.updateStack(stackId, { compose_yaml: editCompose, env_plaintext: editEnv });
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Speichern vor Aktion fehlgeschlagen';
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
                ? 'Stack gestoppt'
                : msg.duration_ms
                  ? `Fertig in ${(msg.duration_ms / 1000).toFixed(1)}s`
                  : 'Fertig';
            feedback = action === 'stop' ? 'Stack gestoppt' : action === 'restart' ? 'Stack neu gestartet' : 'Stack deployed';
            await reload();
          } else {
            actionStatus = 'Fehlgeschlagen';
            error = msg.error || `${action} fehlgeschlagen`;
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
        actionStatus = 'Verbindungsfehler';
        error = 'WebSocket-Verbindung zur Stack-Ausgabe fehlgeschlagen';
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
    if (!selected || !confirm(`Stack "${selected.name}" wirklich löschen?`)) return;
    busy = true;
    try {
      await api.deleteStack(selected.id);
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
      error = err instanceof Error ? err.message : 'IP-Zuweisung fehlgeschlagen';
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
      error = err instanceof Error ? err.message : 'Weblink konnte nicht gespeichert werden';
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
      error = err instanceof Error ? err.message : 'Weblink konnte nicht gelöscht werden';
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
      error = err instanceof Error ? err.message : 'Pre-Flight-Check fehlgeschlagen';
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
      feedback = 'Stack erfolgreich migriert';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Migration fehlgeschlagen';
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
      feedback = '1-Klick-Failover ausgeführt';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failover fehlgeschlagen';
    } finally {
      busy = false;
    }
  }
</script>

<div class="grid grid-cols-1 lg:grid-cols-12 gap-5">
  <aside class="lg:col-span-4 space-y-3">
    <div class="flex items-center justify-between">
      <h2 class="text-sm font-semibold text-slate-200 uppercase tracking-wider">Stacks ({stacks.length})</h2>
      <button
        onclick={() => (showNewModal = true)}
        disabled={agents.length === 0}
        class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-40 px-3 py-1.5 text-xs font-semibold text-slate-950"
      >
        + Stack
      </button>
    </div>

    {#if stacks.length === 0}
      <div class="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-400">
        Noch keine Stacks vorhanden. Klicke auf „+ Stack“, um den ersten Dienst anzulegen.
      </div>
    {:else}
      <div class="space-y-2">
        {#each stacks as st}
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

    <div class="pt-3 border-t border-slate-800/80 space-y-2">
      <div class="flex items-center justify-between">
        <h2 class="text-xs font-semibold text-slate-300 uppercase tracking-wider">Externe Container ({unmanaged.length})</h2>
        <button
          onclick={() => reload()}
          class="text-[11px] text-slate-400 hover:text-slate-200"
          title="Containerliste aktualisieren"
        >
          ↻ Aktualisieren
        </button>
      </div>
      {#if externalGroups.length === 0}
        <div class="rounded-xl border border-dashed border-slate-800/80 p-4 text-center text-[11px] text-slate-500">
          Keine nicht-verwalteten Container auf verbundenen Agents gefunden.
        </div>
      {:else}
        <div class="space-y-2">
          {#each externalGroups as grp}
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
                  Extern ({runningCount}/{grp.containers.length})
                </span>
              </div>
              <div class="mt-1 flex items-center justify-between text-[11px] text-slate-400">
                <span>Agent: {grp.agentName}</span>
                {#if grp.composeProject}
                  <span class="text-slate-500">Compose-Projekt</span>
                {/if}
              </div>
            </button>
          {/each}
        </div>
      {/if}
    </div>
  </aside>

  <section class="lg:col-span-8 space-y-4">
    {#if selected}
      <div class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <div class="flex items-center gap-2">
              <h1 class="text-xl font-semibold text-white">{selected.name}</h1>
              <span class="rounded-full border px-2.5 py-0.5 text-xs {stateBadge(selected.state)}">{selected.state}</span>
            </div>
            <p class="text-xs text-slate-400 mt-0.5">Agent: {selected.agent_name || selected.agent_id}</p>
          </div>
          <div class="flex flex-wrap gap-2">
            <button onclick={deploySelected} disabled={busy} class="rounded-lg bg-emerald-500 hover:bg-emerald-400 disabled:opacity-40 px-3 py-1.5 text-xs font-semibold text-slate-950">Deploy</button>
            <button onclick={pullAndDeploySelected} disabled={busy} class="rounded-lg border border-emerald-500/40 bg-emerald-500/15 hover:bg-emerald-500/25 disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-emerald-300">Pull &amp; Deploy</button>
            <button onclick={restartSelected} disabled={busy} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 disabled:opacity-40 px-3 py-1.5 text-xs text-slate-200">Restart</button>
            <button onclick={stopSelected} disabled={busy} class="rounded-lg border border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20 disabled:opacity-40 px-3 py-1.5 text-xs text-amber-300">Stop</button>
            <button onclick={deleteSelected} disabled={busy} class="rounded-lg border border-rose-500/40 bg-rose-500/10 hover:bg-rose-500/20 disabled:opacity-40 px-3 py-1.5 text-xs text-rose-300">Löschen</button>
            <button
              onclick={() => (showConfig = !showConfig)}
              class="rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 px-3 py-1.5 text-xs font-medium text-sky-300"
            >
              {showConfig ? '▴ Konfiguration einklappen' : '▾ Konfiguration (compose.yaml)'}
            </button>
          </div>
        </div>

        {#if feedback}
          <div class="rounded-lg border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-300">{feedback}</div>
        {/if}
        {#if error}
          <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
        {/if}

        {#if showActionOutput}
          <div class="rounded-xl border border-slate-800 bg-black p-3 space-y-2">
            <div class="flex items-center justify-between text-xs">
              <div class="flex items-center gap-2 text-slate-300">
                {#if actionRunning}
                  <span class="inline-block h-2.5 w-2.5 rounded-full bg-emerald-400 animate-ping"></span>
                {/if}
                <span class="font-medium">Docker-Ausgabe:</span>
                <span class="text-slate-400">{actionStatus}</span>
              </div>
              <div class="flex items-center gap-3">
                <button onclick={() => (actionLines = [])} class="text-slate-400 hover:text-slate-200">Leeren</button>
                <button onclick={() => (showActionOutput = false)} class="text-rose-400 hover:text-rose-300">Schließen</button>
              </div>
            </div>
            <pre
              bind:this={actionOutputEl}
              class="text-[11px] leading-relaxed text-emerald-100/90 max-h-60 overflow-y-auto whitespace-pre-wrap font-mono"
            >{actionLines.join('\n') || 'Warte auf Docker-Ausgabe...'}</pre>
          </div>
        {/if}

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
                      <span class="rounded-full border border-emerald-500/30 bg-emerald-500/10 px-2 py-0.5 text-[10px] text-emerald-300">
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
                      Bearbeiten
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
            <div class="text-xs text-slate-500">Noch keine Weblinks hinterlegt.</div>
          {/if}

          {#if showWeblinkForm}
            <div class="rounded-xl border border-slate-800 bg-slate-950/80 p-3 space-y-2.5 text-xs">
              {#if weblinkPresets.length > 0}
                <div>
                  <label class="block text-[11px] text-slate-400 mb-1">Vorauswahl (IP + freigegebene Ports)</label>
                  <select
                    bind:value={weblinkPresetUrl}
                    onchange={onSelectWeblinkPreset}
                    class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-200"
                  >
                    <option value="">Manuell oder Port-Vorschlag wählen...</option>
                    {#each weblinkPresets as preset}
                      <option value={preset.url}>{preset.label}</option>
                    {/each}
                  </select>
                </div>
              {/if}
              <div class="grid grid-cols-1 md:grid-cols-2 gap-2">
                <div>
                  <label class="block text-[11px] text-slate-400 mb-1">Bezeichnung</label>
                  <input
                    bind:value={weblinkLabel}
                    placeholder="z. B. Admin UI"
                    class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-white"
                  />
                </div>
                <div>
                  <label class="block text-[11px] text-slate-400 mb-1">URL (inkl. optionalem Subpfad)</label>
                  <input
                    bind:value={weblinkUrl}
                    placeholder="http://192.168.1.50:8080/admin"
                    class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-sky-200 font-mono"
                  />
                </div>
              </div>
              <div class="flex flex-wrap items-center justify-between gap-2 pt-1">
                <label class="flex items-center gap-2 text-xs text-slate-300 cursor-pointer">
                  <input type="checkbox" bind:checked={weblinkViaProxy} class="rounded border-slate-600 bg-slate-900" />
                  <span>Über PierWard-Proxy tunneln (für isolierte/Proxy-Hosts)</span>
                </label>
                <div class="flex gap-2">
                  <button
                    onclick={() => (showWeblinkForm = false)}
                    disabled={weblinkBusy}
                    class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1 text-slate-300"
                  >
                    Abbrechen
                  </button>
                  <button
                    onclick={saveWeblinkForm}
                    disabled={weblinkBusy || !weblinkUrl.trim()}
                    class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-40 px-3 py-1 font-semibold text-slate-950"
                  >
                    Speichern
                  </button>
                </div>
              </div>
            </div>
          {/if}
        </div>

        <!-- Container, Metriken, Console & Live-Logs -->
        <div class="space-y-2">
          <div class="text-xs font-semibold text-slate-300 uppercase tracking-wider">Container ({containers.length})</div>
          {#if containers.length === 0}
            <div class="text-xs text-slate-500">Keine laufenden/erkannten Container (nach Deploy sichtbar).</div>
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
          <div class="rounded-xl border border-slate-800 bg-black p-3 space-y-2">
            <div class="flex items-center justify-between text-xs text-slate-400">
              <span>Live-Log-Stream: <code class="text-sky-300">{logContainerId}</code></span>
              <button onclick={() => { logSocket?.close(); logContainerId = ''; }} class="text-rose-400">Schließen</button>
            </div>
            <pre class="text-[11px] leading-relaxed text-slate-200 max-h-56 overflow-y-auto whitespace-pre-wrap">{logLines.join('\n') || 'Warte auf Logzeilen...'}</pre>
          </div>
        {/if}

        {#if showConfig}
          <div class="space-y-4 pt-2 border-t border-slate-800">
            {#if selected.portability_warnings?.length > 0}
              <div class="rounded-xl border border-amber-500/30 bg-amber-500/10 p-3 space-y-1">
                <div class="text-xs font-semibold text-amber-300">Portabilitäts-Hinweise</div>
                {#each selected.portability_warnings as w}
                  <div class="text-xs text-amber-200/90">• [{w.code}] {w.message}</div>
                {/each}
              </div>
            {/if}

            <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-2">
              <div class="flex gap-2">
                <button onclick={() => (editorTab = 'compose')} class="px-3 py-1 rounded-lg text-xs {editorTab === 'compose' ? 'bg-sky-500 text-slate-950 font-semibold' : 'bg-slate-800 text-slate-300'}">compose.yaml</button>
                <button onclick={() => (editorTab = 'env')} class="px-3 py-1 rounded-lg text-xs {editorTab === 'env' ? 'bg-sky-500 text-slate-950 font-semibold' : 'bg-slate-800 text-slate-300'}">.env</button>
                <button onclick={() => (editorTab = 'effective')} class="px-3 py-1 rounded-lg text-xs {editorTab === 'effective' ? 'bg-sky-500 text-slate-950 font-semibold' : 'bg-slate-800 text-slate-300'}">Effektive Compose-Vorschau</button>
              </div>
              <button onclick={saveStack} disabled={busy} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 disabled:opacity-40 px-3 py-1 text-xs text-slate-200">Speichern</button>
            </div>

            {#if editorTab === 'compose'}
              <textarea rows="12" bind:value={editCompose} class="w-full rounded-xl border border-slate-800 bg-slate-950 p-3 text-xs text-sky-100 focus:border-sky-500 focus:outline-none font-mono"></textarea>
            {:else if editorTab === 'env'}
              <textarea rows="8" bind:value={editEnv} placeholder="KEY=VALUE" class="w-full rounded-xl border border-slate-800 bg-slate-950 p-3 text-xs text-slate-200 focus:border-sky-500 focus:outline-none font-mono"></textarea>
            {:else}
              <pre class="w-full rounded-xl border border-slate-800 bg-slate-950 p-3 text-xs text-emerald-200 overflow-x-auto max-h-80">{effectivePreview}</pre>
            {/if}

            <!-- IPAM Zuweisungen -->
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
              <div class="text-xs font-semibold text-slate-300 uppercase tracking-wider">Netzwerk- &amp; IPAM-Zuweisungen</div>
              {#if selected.allocations && selected.allocations.length > 0}
                <div class="space-y-1.5">
                  {#each selected.allocations as al}
                    <div class="flex items-center justify-between rounded-lg bg-slate-900 border border-slate-800 px-3 py-1.5 text-xs">
                      <span><strong class="text-white">{al.service_name}</strong> → {al.network_name} (<code class="text-sky-300">{al.ipv4_address}</code>)</span>
                      <button onclick={() => removeAlloc(al.network_id, al.id)} class="text-rose-400 hover:text-rose-300">Entfernen</button>
                    </div>
                  {/each}
                </div>
              {/if}
              {#if networks.length > 0}
                <div class="grid grid-cols-1 md:grid-cols-4 gap-2">
                  <select bind:value={allocNetId} class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs">
                    <option value="">Netzwerk wählen...</option>
                    {#each networks as n}
                      <option value={n.id}>{n.name} ({n.driver})</option>
                    {/each}
                  </select>
                  <input bind:value={allocSvc} placeholder="Service" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs" />
                  <input bind:value={allocIP} placeholder="IP (leer = auto)" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs" />
                  <button onclick={assignIP} disabled={!allocNetId} class="rounded-lg bg-sky-500/20 border border-sky-500/40 text-sky-300 hover:bg-sky-500/30 px-3 py-1.5 text-xs font-medium disabled:opacity-40">
                    IP zuweisen
                  </button>
                </div>
              {/if}
            </div>

            <!-- Migration & 1-Klick-Failover -->
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
              <div class="text-xs font-semibold text-slate-300 uppercase tracking-wider">Migration &amp; 1-Klick-Failover</div>
              <div class="flex flex-wrap gap-2 items-center text-xs">
                <select bind:value={migTargetAgent} class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5">
                  <option value="">Ziel-Agent wählen...</option>
                  {#each agents.filter((a) => a.id !== selected?.agent_id && a.runtime_type !== 'proxy') as a}
                    <option value={a.id}>{a.name} ({a.os}/{a.arch}, {a.status})</option>
                  {/each}
                </select>
                <button onclick={runPreflight} disabled={!migTargetAgent || busy} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-slate-200 disabled:opacity-40">
                  Pre-Flight (Dry-Run)
                </button>
                <button onclick={executeMigration} disabled={!migTargetAgent || busy} class="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 font-medium text-white disabled:opacity-40">
                  Migrieren
                </button>
                <button onclick={executeFailover} disabled={!migTargetAgent || busy} class="rounded-lg border border-amber-500/40 bg-amber-500/15 hover:bg-amber-500/25 px-3 py-1.5 font-medium text-amber-300 disabled:opacity-40">
                  1-Klick-Failover
                </button>
              </div>
              {#if migPreflight}
                <div class="rounded-lg border p-2.5 text-xs space-y-1 {migPreflight.ok ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-200' : 'border-rose-500/40 bg-rose-500/10 text-rose-200'}">
                  <div class="font-semibold">{migPreflight.ok ? 'Pre-Flight OK' : 'Pre-Flight fehlgeschlagen'}</div>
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
    {:else if selectedExternal}
      <div class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <div class="flex items-center gap-2">
              <h1 class="text-xl font-semibold text-white">{selectedExternal.label}</h1>
              <span class="rounded-full border border-amber-500/40 bg-amber-500/10 px-2.5 py-0.5 text-xs text-amber-300">
                Nicht von PierWard verwaltet
              </span>
            </div>
            <p class="text-xs text-slate-400 mt-0.5">
              Agent: {selectedExternal.agentName}
              {#if selectedExternal.composeProject}
                · Compose-Projekt: <code class="font-mono text-slate-300">{selectedExternal.composeProject}</code>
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
            In PierWard migrieren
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
                    <span class="rounded-full border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 text-[10px] text-sky-300">PierWard-Systemcontainer</span>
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
                      Einzeln migrieren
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
          <div class="rounded-xl border border-slate-800 bg-black p-3 space-y-2">
            <div class="flex items-center justify-between text-xs text-slate-400">
              <span>Live-Logs: {logContainerId.slice(0, 12)}</span>
              <button onclick={() => { logSocket?.close(); logContainerId = ''; }} class="text-rose-400 hover:text-rose-300">Schließen</button>
            </div>
            <pre class="text-[11px] leading-relaxed text-slate-200 max-h-60 overflow-y-auto whitespace-pre-wrap font-mono">{logLines.join('\n') || 'Warte auf Logzeilen...'}</pre>
          </div>
        {/if}
      </div>
    {:else}
      <div class="rounded-2xl border border-slate-800 bg-slate-900/40 p-12 text-center text-sm text-slate-400">
        Wähle links einen Stack oder externen Container aus, oder lege einen neuen Stack an.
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
