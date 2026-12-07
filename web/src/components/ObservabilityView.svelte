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
  let metricRange = $state('1h');
  let metricPoints = $state<MetricPoint[]>([]);
  let metricsLoading = $state(false);

  $effect(() => {
    if (!metricAgent && agents.length > 0) {
      metricAgent = agents[0].id;
    }
  });

  async function searchLogs() {
    errMsg = '';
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
    } catch (e: any) {
      errMsg = e.message ?? 'Log-Suche fehlgeschlagen';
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
      errMsg = e.message ?? 'Retention-Policies konnten nicht geladen werden';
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
      errMsg = e.message ?? 'Speichern fehlgeschlagen';
    }
  }

  async function runRetention() {
    errMsg = '';
    try {
      const res = await api.runLogRetention();
      retentionStats = res.stats;
    } catch (e: any) {
      errMsg = e.message ?? 'Retention-Lauf fehlgeschlagen';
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

  async function loadMetrics() {
    if (!metricAgent) return;
    errMsg = '';
    metricsLoading = true;
    try {
      const res = metricContainer
        ? await api.getContainerMetrics(metricAgent, metricContainer, metricResolution, metricRange)
        : await api.getHostMetrics(metricAgent, metricResolution, metricRange);
      metricPoints = res.points ?? [];
    } catch (e: any) {
      errMsg = e.message ?? 'Metriken konnten nicht geladen werden';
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

  function buildPolyline(values: number[], maxVal: number, w = 520, h = 110): string {
    if (values.length === 0) return '';
    const cap = maxVal > 0 ? maxVal : 1;
    if (values.length === 1) {
      const y = h - Math.min(1, Math.max(0, values[0] / cap)) * (h - 14) - 7;
      return `0,${y.toFixed(1)} ${w},${y.toFixed(1)}`;
    }
    return values
      .map((v, i) => {
        const x = (i / (values.length - 1)) * w;
        const norm = Math.min(1, Math.max(0, v / cap));
        const y = h - norm * (h - 14) - 7;
        return `${x.toFixed(1)},${y.toFixed(1)}`;
      })
      .join(' ');
  }

  let latestPoint = $derived(metricPoints.length > 0 ? metricPoints[metricPoints.length - 1] : null);
  let cpuSeries = $derived(metricPoints.map((p) => p.cpu_percent));
  let memPercentSeries = $derived(
    metricPoints.map((p) => (p.mem_total_bytes > 0 ? (p.mem_used_bytes / p.mem_total_bytes) * 100 : 0)),
  );
</script>

<div class="space-y-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h1 class="text-lg font-semibold text-white">Logs &amp; Metriken</h1>
      <p class="text-xs text-slate-400">Zstd-Log-Archiv, Retention-Policies und Host-/Container-Telemetrie</p>
    </div>
    <div class="flex gap-1.5 bg-slate-900 border border-slate-800 rounded-xl p-1">
      <button
        onclick={() => {
          tab = 'logs';
          searchLogs();
        }}
        class="px-3 py-1.5 rounded-lg text-xs font-medium {tab === 'logs' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-white'}"
      >
        Log-Explorer
      </button>
      <button
        onclick={() => {
          tab = 'metrics';
          loadMetrics();
        }}
        class="px-3 py-1.5 rounded-lg text-xs font-medium {tab === 'metrics' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-white'}"
      >
        Metriken
      </button>
      <button
        onclick={() => {
          tab = 'retention';
          loadRetention();
        }}
        class="px-3 py-1.5 rounded-lg text-xs font-medium {tab === 'retention' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-white'}"
      >
        Log-Retention
      </button>
    </div>
  </div>

  {#if errMsg}
    <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-300">{errMsg}</div>
  {/if}

  {#if tab === 'logs'}
    <div class="rounded-xl border border-slate-800 bg-slate-900/70 p-4 space-y-4">
      <div class="grid grid-cols-2 sm:grid-cols-6 gap-2.5 text-xs">
        <select bind:value={logAgent} class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200">
          <option value="">Alle Agents</option>
          {#each agents as a}
            <option value={a.id}>{a.name} ({a.id})</option>
          {/each}
        </select>
        <input bind:value={logStack} placeholder="Stack (z.B. _standalone)" class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <input bind:value={logContainer} placeholder="Container" class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <select bind:value={logStream} class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200">
          <option value="">Alle Streams</option>
          <option value="stdout">stdout</option>
          <option value="stderr">stderr</option>
        </select>
        <input bind:value={logSearch} placeholder="Regex / Suche..." class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <div class="flex gap-2">
          <button
            onclick={searchLogs}
            disabled={logLoading}
            class="flex-1 rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 font-medium text-white disabled:opacity-50"
          >
            {logLoading ? 'Suche...' : 'Suchen'}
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

      <div class="rounded-lg bg-slate-950 border border-slate-800 p-3 max-h-[420px] overflow-y-auto font-mono text-[11px] space-y-1">
        {#if logEntries.length === 0}
          <div class="text-slate-500 py-6 text-center">Keine Log-Einträge für diesen Filter gefunden.</div>
        {:else}
          {#each logEntries as entry}
            <div class="flex gap-2 leading-relaxed {entry.stream === 'stderr' ? 'text-rose-300' : 'text-slate-300'}">
              <span class="text-slate-500 shrink-0">{entry.timestamp.slice(0, 19).replace('T', ' ')}</span>
              <span class="px-1 rounded bg-slate-800 text-slate-400 shrink-0">{entry.stream}</span>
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
          <option value="">Agent wählen...</option>
          {#each agents as a}
            <option value={a.id}>{a.name} ({a.id})</option>
          {/each}
        </select>
        <select
          bind:value={metricContainer}
          onchange={loadMetrics}
          class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200"
        >
          <option value="">Host-Übersicht</option>
          {#each metricContainers as c}
            <option value={c.id}>{c.name} ({c.stack || 'standalone'})</option>
          {/each}
        </select>
        <select bind:value={metricResolution} onchange={loadMetrics} class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200">
          <option value="raw">Rohdaten (15s)</option>
          <option value="rollup">5-Min. Rollup</option>
        </select>
        <select bind:value={metricRange} onchange={loadMetrics} class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200">
          <option value="1h">Letzte 1h</option>
          <option value="6h">Letzte 6h</option>
          <option value="24h">Letzte 24h</option>
          <option value="7d">Letzte 7 Tage</option>
        </select>
        <button onclick={loadMetrics} disabled={metricsLoading} class="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 font-medium text-white">
          {metricsLoading ? 'Lade...' : 'Aktualisieren'}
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
            <div class="text-slate-400">{metricContainer ? 'Netzwerk (RX / TX)' : 'Load (1m)'}</div>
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
        <div class="rounded-lg bg-slate-950 border border-slate-800 p-3 space-y-2">
          <div class="flex justify-between text-xs text-slate-400">
            <span>CPU Auslastung (%)</span>
            <span>{metricPoints.length} Punkte</span>
          </div>
          <svg viewBox="0 0 520 110" class="w-full h-28 bg-slate-900/50 rounded">
            {#if cpuSeries.length > 0}
              <polyline fill="none" stroke="#38bdf8" stroke-width="2" points={buildPolyline(cpuSeries, 100)} />
            {/if}
          </svg>
        </div>
        <div class="rounded-lg bg-slate-950 border border-slate-800 p-3 space-y-2">
          <div class="flex justify-between text-xs text-slate-400">
            <span>RAM Auslastung (%)</span>
            <span>Max 100 %</span>
          </div>
          <svg viewBox="0 0 520 110" class="w-full h-28 bg-slate-900/50 rounded">
            {#if memPercentSeries.length > 0}
              <polyline fill="none" stroke="#34d399" stroke-width="2" points={buildPolyline(memPercentSeries, 100)} />
            {/if}
          </svg>
        </div>
      </div>
    </div>
  {:else}
    <div class="rounded-xl border border-slate-800 bg-slate-900/70 p-4 space-y-4 text-xs">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="text-slate-300">
          Standard: <strong>{defaultMaxAgeDays} Tage</strong> / <strong>{defaultMaxSizeMB} MiB</strong> pro Agent
        </div>
        <button onclick={runRetention} class="rounded-lg border border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20 px-3 py-1.5 text-amber-300 font-medium">
          Retention jetzt ausführen
        </button>
      </div>

      {#if retentionStats}
        <div class="rounded-lg border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-emerald-300">
          Bereinigt: {retentionStats.deleted_files} Dateien gelöscht ({formatBytes(retentionStats.freed_bytes)} freigegeben,
          {formatBytes(retentionStats.remaining_bytes)} verbleibend).
        </div>
      {/if}

      <div class="grid grid-cols-1 sm:grid-cols-4 gap-2.5">
        <input bind:value={policyAgent} placeholder="Agent ID oder *" class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <input type="number" bind:value={policyAgeDays} min="1" placeholder="Max Alter (Tage)" class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <input type="number" bind:value={policySizeMB} min="1" placeholder="Max Größe (MiB)" class="rounded-lg bg-slate-950 border border-slate-700 px-2.5 py-1.5 text-slate-200" />
        <button onclick={saveRetention} class="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 font-medium text-white">Policy speichern</button>
      </div>

      <div class="overflow-x-auto">
        <table class="w-full text-left border-collapse">
          <thead>
            <tr class="border-b border-slate-800 text-slate-400">
              <th class="py-2 pr-3">Agent</th>
              <th class="py-2 pr-3">Max Alter</th>
              <th class="py-2 pr-3">Max Größe</th>
              <th class="py-2">Aktualisiert</th>
            </tr>
          </thead>
          <tbody>
            {#each policies as p}
              <tr class="border-b border-slate-800/60 text-slate-200">
                <td class="py-2 pr-3 font-mono">{p.agent_id}</td>
                <td class="py-2 pr-3">{p.max_age_days} Tage</td>
                <td class="py-2 pr-3">{p.max_size_mb} MiB</td>
                <td class="py-2 text-slate-400">{p.updated_at}</td>
              </tr>
            {:else}
              <tr>
                <td colspan="4" class="py-4 text-center text-slate-500">Keine benutzerdefinierten Retention-Policies gespeichert.</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>
  {/if}
</div>
