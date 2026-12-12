<script lang="ts">
  import {
    api,
    type Agent,
    type ContainerInfo,
    type LogRecord,
    type LogRetentionPolicy,
    type LogRetentionStats,
    type MetricPoint,
  } from '../lib/api';
  import MetricMiniChart, { type MetricBucketPoint } from './MetricMiniChart.svelte';

  let { agents = [] }: { agents: Agent[] } = $props();

  let tab = $state<'logs' | 'metrics' | 'retention'>('logs');
  let errMsg = $state('');

  // Log Explorer
  let logAgent = $state('');
  let logStack = $state('');
  let logContainer = $state('');
  let logStream = $state('');
  let logSearch = $state('');
  let logLimit = $state(200);
  let logLoading = $state(false);
  let logEntries = $state<LogRecord[]>([]);
  let stackNames = $state<string[]>([]);

  $effect(() => {
    api
      .listStacks()
      .then((res) => {
        stackNames = Array.from(new Set((res.stacks ?? []).map((s) => s.name))).sort();
      })
      .catch(() => {});
  });

  // Retention
  let policies = $state<LogRetentionPolicy[]>([]);
  let defaultMaxAgeDays = $state(30);
  let defaultMaxSizeMB = $state(1024);
  let policyAgent = $state('*');
  let policyAgeDays = $state(30);
  let policySizeMB = $state(1024);
  let retentionStats = $state<LogRetentionStats | null>(null);

  // Metrics
  let metricAgent = $state('');
  let metricContainers = $state<ContainerInfo[]>([]);
  let metricContainer = $state('');
  let metricResolution = $state<'raw' | 'rollup'>('raw');
  let metricRange = $state('15m');
  let metricPoints = $state<MetricPoint[]>([]);
  let metricsLoading = $state(false);
  let autoRefresh = $state(true);
  let lastUpdated = $state('');

  $effect(() => {
    if (!metricAgent && agents.length > 0) {
      metricAgent = agents[0].id;
    }
  });

  $effect(() => {
    const ag = metricAgent;
    if (ag) {
      loadAgentContainersForMetrics(ag);
      if (tab === 'metrics') {
        loadMetrics(true);
      }
    }
  });

  $effect(() => {
    if (tab === 'logs') {
      searchLogs(true);
    } else if (tab === 'metrics' && metricAgent) {
      loadMetrics(true);
    } else if (tab === 'retention') {
      loadRetention();
    }
  });

  $effect(() => {
    if (!autoRefresh) return;
    const timer = setInterval(() => {
      if (tab === 'metrics' && metricAgent && !metricsLoading) {
        loadMetrics(true);
      } else if (tab === 'logs' && !logLoading) {
        searchLogs(true);
      }
    }, 10000);
    return () => clearInterval(timer);
  });

  async function searchLogs(silent = false) {
    if (!silent) errMsg = '';
    logLoading = true;
    try {
      const res = await api.queryLogs({
        agent_id: logAgent,
        stack: logStack,
        container: logContainer,
        stream: logStream,
        search: logSearch,
        limit: logLimit,
      });
      logEntries = res.entries ?? [];
      lastUpdated = new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
    } catch (e: any) {
      if (!silent) errMsg = e.message ?? 'Log search failed';
    } finally {
      logLoading = false;
    }
  }

  async function loadRetention() {
    errMsg = '';
    try {
      const res = await api.getLogRetention();
      policies = res.policies ?? [];
      defaultMaxAgeDays = res.default_max_age_days;
      defaultMaxSizeMB = res.default_max_size_mb;
    } catch (e: any) {
      errMsg = e.message ?? 'Failed to load retention policies';
    }
  }

  async function saveRetention() {
    errMsg = '';
    try {
      await api.saveLogRetention({
        agent_id: policyAgent || '*',
        max_age_days: Number(policyAgeDays) || 30,
        max_size_mb: Number(policySizeMB) || 1024,
      });
      await loadRetention();
    } catch (e: any) {
      errMsg = e.message ?? 'Failed to save';
    }
  }

  async function runRetention() {
    errMsg = '';
    try {
      const res = await api.runLogRetention();
      retentionStats = res.stats;
    } catch (e: any) {
      errMsg = e.message ?? 'Retention run failed';
    }
  }

  async function loadAgentContainersForMetrics(agentId: string) {
    metricContainers = [];
    metricContainer = '';
    if (!agentId) return;
    try {
      const res = await api.listAgentContainers(agentId);
      metricContainers = res.containers ?? [];
    } catch {
      metricContainers = [];
    }
  }

  async function loadMetrics(silent = false) {
    if (!metricAgent) return;
    if (!silent) errMsg = '';
    metricsLoading = true;
    try {
      const res = metricContainer
        ? await api.getContainerMetrics(metricAgent, metricContainer, metricResolution, metricRange)
        : await api.getHostMetrics(metricAgent, metricResolution, metricRange);
      metricPoints = res.points ?? [];
      lastUpdated = new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
    } catch (e: any) {
      if (!silent) errMsg = e.message ?? 'Failed to load metrics';
    } finally {
      metricsLoading = false;
    }
  }

  function formatBytes(bytes: number): string {
    if (!bytes || bytes <= 0) return '0 B';
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
    let idx = 0;
    let val = bytes;
    while (val >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx++;
    }
    return `${val.toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`;
  }

  function formatTimeLabel(iso: string): string {
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso.slice(11, 16);
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }

  let latestPoint = $derived(metricPoints.length > 0 ? metricPoints[metricPoints.length - 1] : null);

  let cpuBuckets = $derived.by((): MetricBucketPoint[] => {
    if (metricPoints.length === 0) return [];
    if (metricResolution === 'rollup') {
      return metricPoints.map((p) => ({
        label: formatTimeLabel(p.timestamp || ''),
        avg: p.cpu_percent,
        max: p.cpu_max_percent ?? p.cpu_percent,
        samples: p.sample_count,
      }));
    }
    const groups = new Map<string, { label: string; sum: number; max: number; count: number }>();
    for (const p of metricPoints) {
      const ts = p.timestamp || '';
      const d = new Date(ts);
      const key = Number.isNaN(d.getTime())
        ? ts.slice(0, 16)
        : `${d.getUTCFullYear()}-${d.getUTCMonth()}-${d.getUTCDate()}-${d.getUTCHours()}-${d.getUTCMinutes()}`;
      const label = formatTimeLabel(ts);
      const cur = groups.get(key);
      if (!cur) {
        groups.set(key, { label, sum: p.cpu_percent, max: p.cpu_percent, count: 1 });
      } else {
        cur.sum += p.cpu_percent;
        if (p.cpu_percent > cur.max) cur.max = p.cpu_percent;
        cur.count++;
      }
    }
    return Array.from(groups.values()).map((g) => ({
      label: g.label,
      avg: g.sum / g.count,
      max: g.max,
      samples: g.count,
    }));
  });

  let memBuckets = $derived.by((): MetricBucketPoint[] => {
    if (metricPoints.length === 0) return [];
    if (metricResolution === 'rollup') {
      return metricPoints.map((p) => ({
        label: formatTimeLabel(p.timestamp || ''),
        avg: p.mem_used_bytes,
        max: p.mem_max_bytes ?? p.mem_used_bytes,
        samples: p.sample_count,
      }));
    }
    const groups = new Map<string, { label: string; sum: number; max: number; count: number }>();
    for (const p of metricPoints) {
      const ts = p.timestamp || '';
      const d = new Date(ts);
      const key = Number.isNaN(d.getTime())
        ? ts.slice(0, 16)
        : `${d.getUTCFullYear()}-${d.getUTCMonth()}-${d.getUTCDate()}-${d.getUTCHours()}-${d.getUTCMinutes()}`;
      const label = formatTimeLabel(ts);
      const cur = groups.get(key);
      if (!cur) {
        groups.set(key, { label, sum: p.mem_used_bytes, max: p.mem_used_bytes, count: 1 });
      } else {
        cur.sum += p.mem_used_bytes;
        if (p.mem_used_bytes > cur.max) cur.max = p.mem_used_bytes;
        cur.count++;
      }
    }
    return Array.from(groups.values()).map((g) => ({
      label: g.label,
      avg: g.sum / g.count,
      max: g.max,
      samples: g.count,
    }));
  });
</script>

<div class="space-y-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h1 class="text-lg font-semibold text-white">Logs &amp; Metrics</h1>
      <p class="text-xs text-slate-400">Zstd log archive, retention policies, and host/container telemetry</p>
    </div>
    <div class="flex flex-wrap items-center gap-3">
      <label class="flex items-center gap-1.5 text-xs text-slate-300 cursor-pointer">
        <input type="checkbox" bind:checked={autoRefresh} class="rounded border-slate-600 bg-slate-900" />
        <span>Live refresh (10s)</span>
      </label>
      {#if lastUpdated}
        <span class="text-[11px] text-slate-500">Updated: {lastUpdated}</span>
      {/if}
      <div class="flex gap-1.5 bg-slate-900 border border-slate-800 rounded-xl p-1">
        <button
          onclick={() => {
            tab = 'logs';
            searchLogs();
          }}
          class="px-3 py-1.5 rounded-lg text-xs font-medium {tab === 'logs' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-white'}"
        >
          Log Explorer
        </button>
        <button
          onclick={() => {
            tab = 'metrics';
            loadMetrics();
          }}
          class="px-3 py-1.5 rounded-lg text-xs font-medium {tab === 'metrics' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-white'}"
        >
          Metrics
        </button>
        <button
          onclick={() => {
            tab = 'retention';
            loadRetention();
          }}
          class="px-3 py-1.5 rounded-lg text-xs font-medium {tab === 'retention' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-white'}"
        >
          Log Retention
        </button>
      </div>
    </div>
  </div>

  {#if errMsg}
    <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-300">{errMsg}</div>
  {/if}

  {#if tab === 'logs'}
    <div class="rounded-xl border border-slate-800 bg-slate-900/70 p-4 space-y-4">
      <div class="grid grid-cols-2 sm:grid-cols-6 gap-2.5 text-xs">
        <select bind:value={logAgent} class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200">
          <option value="">All Agents</option>
          {#each agents as a}
            <option value={a.id}>{a.name} ({a.id})</option>
          {/each}
        </select>
        <input list="obs-stack-list" bind:value={logStack} placeholder="Stack (e.g. _standalone)" class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <datalist id="obs-stack-list">
          <option value="_standalone"></option>
          {#each stackNames as sn}
            <option value={sn}></option>
          {/each}
        </datalist>
        <input bind:value={logContainer} placeholder="Container" class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <select bind:value={logStream} class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200">
          <option value="">All Streams</option>
          <option value="stdout">stdout</option>
          <option value="stderr">stderr</option>
        </select>
        <input bind:value={logSearch} placeholder="Regex / Search..." class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <div class="flex gap-2">
          <button
            onclick={searchLogs}
            disabled={logLoading}
            class="flex-1 rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 font-medium text-white disabled:opacity-50"
          >
            {logLoading ? 'Searching...' : 'Search'}
          </button>
          <a
            href={api.downloadLogsUrl({
              agent_id: logAgent,
              stack: logStack,
              container: logContainer,
              stream: logStream,
              search: logSearch,
              limit: logLimit,
            })}
            download="pierward-logs.txt"
            class="rounded-lg border border-slate-700 hover:bg-slate-800 px-3 py-1.5 text-slate-300"
          >
            Export
          </a>
        </div>
      </div>

      <div class="rounded-lg bg-slate-950 border border-slate-800 p-3 h-[calc(100vh-17.5rem)] min-h-[420px] overflow-y-auto font-mono text-[11px] space-y-1">
        {#if logEntries.length === 0}
          <div class="text-slate-500 py-6 text-center">No log entries found for this filter.</div>
        {:else}
          {#each logEntries as entry}
            <div class="flex gap-2 leading-relaxed {entry.stream === 'stderr' ? 'text-rose-300' : 'text-slate-200'}">
              <span class="text-slate-500 shrink-0">{entry.timestamp.slice(0, 19).replace('T', ' ')}</span>
              <span class="px-1 rounded bg-slate-800 text-slate-300 shrink-0">{entry.stream}</span>
              <span class="text-sky-400 shrink-0">{entry.stack_name || '_standalone'}/{entry.container_name}</span>
              <span class="break-all">{entry.line}</span>
            </div>
          {/each}
        {/if}
      </div>
    </div>
  {:else if tab === 'metrics'}
    <div class="rounded-xl border border-slate-800 bg-slate-900/70 p-4 space-y-4">
      <div class="flex flex-wrap items-center gap-2.5 text-xs">
        <select
          bind:value={metricAgent}
          onchange={() => {
            loadAgentContainersForMetrics(metricAgent);
            loadMetrics();
          }}
          class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200"
        >
          <option value="">Select agent...</option>
          {#each agents as a}
            <option value={a.id}>{a.name} ({a.id})</option>
          {/each}
        </select>
        <select
          bind:value={metricContainer}
          onchange={loadMetrics}
          class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200"
        >
          <option value="">Host Overview</option>
          {#each metricContainers as c}
            <option value={c.id}>{c.name} ({c.stack || 'standalone'})</option>
          {/each}
        </select>
        <select bind:value={metricResolution} onchange={loadMetrics} class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200">
          <option value="raw">Raw (15s)</option>
          <option value="rollup">5-min Rollup</option>
        </select>
        <select bind:value={metricRange} onchange={() => loadMetrics()} class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200">
          <option value="15m">Last 15m</option>
          <option value="1h">Last 1h</option>
          <option value="6h">Last 6h</option>
          <option value="24h">Last 24h</option>
          <option value="7d">Last 7 days</option>
        </select>
        <button onclick={() => loadMetrics()} disabled={metricsLoading} class="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 font-medium text-white">
          {metricsLoading ? 'Loading...' : 'Refresh'}
        </button>
      </div>

      {#if latestPoint}
        <div class="grid grid-cols-2 sm:grid-cols-4 gap-3 text-xs">
          <div class="rounded-lg bg-slate-950 border border-slate-800 p-3">
            <div class="text-slate-400">CPU</div>
            <div class="text-lg font-semibold text-sky-300 mt-0.5">{latestPoint.cpu_percent.toFixed(1)} %</div>
          </div>
          <div class="rounded-lg bg-slate-950 border border-slate-800 p-3">
            <div class="text-slate-400">RAM</div>
            <div class="text-lg font-semibold text-emerald-300 mt-0.5">
              {formatBytes(latestPoint.mem_used_bytes)}
              {#if latestPoint.mem_total_bytes > 0}
                <span class="text-xs font-normal text-slate-400">/ {formatBytes(latestPoint.mem_total_bytes)}</span>
              {/if}
            </div>
          </div>
          <div class="rounded-lg bg-slate-950 border border-slate-800 p-3">
            <div class="text-slate-400">{metricContainer ? 'PIDs' : 'Disk'}</div>
            <div class="text-lg font-semibold text-amber-300 mt-0.5">
              {#if metricContainer}
                {latestPoint.pids ?? 0}
              {:else}
                {formatBytes(latestPoint.disk_used_bytes)} / {formatBytes(latestPoint.disk_total_bytes)}
              {/if}
            </div>
          </div>
          <div class="rounded-lg bg-slate-950 border border-slate-800 p-3">
            <div class="text-slate-400">{metricContainer ? 'Network (RX / TX)' : 'Load (1m)'}</div>
            <div class="text-sm font-semibold text-purple-300 mt-1">
              {#if metricContainer}
                {formatBytes(latestPoint.net_rx_bytes ?? 0)} / {formatBytes(latestPoint.net_tx_bytes ?? 0)}
              {:else}
                {(latestPoint.load1 ?? 0).toFixed(2)}
              {/if}
            </div>
          </div>
        </div>
      {/if}

      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <MetricMiniChart
          title="CPU Usage (%) — per minute (Avg Blue / Max Red)"
          unit="percent"
          height={120}
          buckets={cpuBuckets}
        />
        <MetricMiniChart
          title="RAM Usage — per minute (Avg Blue / Max Red)"
          unit="bytes"
          height={120}
          buckets={memBuckets}
        />
      </div>
    </div>
  {:else}
    <div class="rounded-xl border border-slate-800 bg-slate-900/70 p-4 space-y-4 text-xs">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="text-slate-300">
          Default: <strong>{defaultMaxAgeDays} days</strong> / <strong>{defaultMaxSizeMB} MiB</strong> per agent
        </div>
        <button onclick={runRetention} class="rounded-lg border border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20 px-3 py-1.5 text-amber-300 font-medium">
          Run Retention Now
        </button>
      </div>

      {#if retentionStats}
        <div class="rounded-lg border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-emerald-300">
          Cleaned up: {retentionStats.deleted_files} file(s) deleted ({formatBytes(retentionStats.freed_bytes)} freed,
          {formatBytes(retentionStats.remaining_bytes)} remaining).
        </div>
      {/if}

      <div class="grid grid-cols-1 sm:grid-cols-4 gap-2.5">
        <select bind:value={policyAgent} class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200">
          <option value="*">* (All Agents)</option>
          {#each agents as a}
            <option value={a.id}>{a.name} ({a.id})</option>
          {/each}
        </select>
        <input type="number" bind:value={policyAgeDays} min="1" placeholder="Max Age (days)" class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <input type="number" bind:value={policySizeMB} min="1" placeholder="Max Size (MiB)" class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <button onclick={saveRetention} class="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 font-medium text-white">Save Policy</button>
      </div>

      <div class="overflow-x-auto">
        <table class="w-full text-left border-collapse">
          <thead>
            <tr class="border-b border-slate-800 text-slate-400">
              <th class="py-2 pr-3">Agent</th>
              <th class="py-2 pr-3">Max Age</th>
              <th class="py-2 pr-3">Max Size</th>
              <th class="py-2">Updated</th>
            </tr>
          </thead>
          <tbody>
            {#each policies as p}
              <tr class="border-b border-slate-800/60 text-slate-200">
                <td class="py-2 pr-3 font-mono">{p.agent_id}</td>
                <td class="py-2 pr-3">{p.max_age_days} days</td>
                <td class="py-2 pr-3">{p.max_size_mb} MiB</td>
                <td class="py-2 text-slate-400">{p.updated_at}</td>
              </tr>
            {:else}
              <tr>
                <td colspan="4" class="py-4 text-center text-slate-500">No custom retention policies saved.</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>
  {/if}
</div>
