<script lang="ts">
  import {
    api,
    type Agent,
    type AgentImageUpdateItem,
    type RegistryRecord,
    type Stack,
    type SystemUpdateJob,
    type SystemUpdatesStatus,
    type UpdateCheckResult,
    type UpdateEvent,
    type UpdatePolicy,
  } from '../lib/api';
  import { toast } from '../lib/toast.svelte';

  interface Props {
    onSystemUpdated?: () => void | Promise<void>;
  }

  let { onSystemUpdated }: Props = $props();

  // PierWard System-Updates (Hub -> Proxy -> Agents)
  let sysStatus = $state<SystemUpdatesStatus | null>(null);
  let githubRepoInput = $state('');
  let sysBusy = $state(false);
  let sysChecking = $state(false);
  let hubReconnecting = $state(false);
  let lastPolledJobId = $state('');
  let displayedJob = $derived<SystemUpdateJob | null>(
    sysStatus?.active_job ?? (sysStatus?.recent_jobs?.length ? sysStatus.recent_jobs[0] : null),
  );

  let stacks = $state<Stack[]>([]);
  let agents = $state<Agent[]>([]);
  let policies = $state<UpdatePolicy[]>([]);
  let registries = $state<RegistryRecord[]>([]);
  let checkResults = $state<UpdateCheckResult[]>([]);
  let events = $state<UpdateEvent[]>([]);
  let error = $state('');
  let notice = $state('');
  let checking = $state(false);

  // Policy form
  let selectedStackId = $state('');
  let mode = $state<'off' | 'notify' | 'auto'>('notify');
  let imageDelivery = $state<'agent_pull' | 'hub_push'>('agent_pull');
  let scheduleCron = $state('0 4 * * *');
  let tagStrategy = $state<'same_tag' | 'semver_patch' | 'semver_minor'>('same_tag');
  let allowPrerelease = $state(false);
  let preUpdateBackup = $state(true);
  let autoRollback = $state(true);
  let healthTimeout = $state(120);
  let excludeText = $state('postgres, mariadb, mysql, redis');
  let deletingPolicyStackId = $state('');
  let policyFormEl = $state<HTMLDivElement | null>(null);

  // Registry form
  let regName = $state('');
  let regHost = $state('');
  let regUser = $state('');
  let regSecret = $state('');
  let regPlainHTTP = $state(false);
  let regSkipTLS = $state(false);
  let testingRegId = $state('');

  // Per-agent image updates & Hub push
  let selectedAgentId = $state('');
  let agentImageResults = $state<Record<string, AgentImageUpdateItem[]>>({});
  let checkingAgentImages = $state(false);
  let pushingKey = $state('');
  let manualPushRef = $state('');

  let onlineRuntimeAgents = $derived(agents.filter((a) => a.status === 'online' && a.runtime_type !== 'proxy'));

  async function loadAll() {
    error = '';
    try {
      const [sRes, pRes, hRes, rRes, aRes, sysRes] = await Promise.all([
        api.listStacks(),
        api.listUpdatePolicies(),
        api.listUpdateHistory(),
        api.listRegistries(),
        api.listAgents(),
        api.systemUpdatesStatus(),
      ]);
      stacks = sRes.stacks ?? [];
      policies = pRes.policies ?? [];
      events = hRes.events ?? [];
      registries = rRes.registries ?? [];
      agents = aRes.agents ?? [];
      sysStatus = sysRes;
      if (!githubRepoInput && sysRes.config?.github_repo) {
        githubRepoInput = sysRes.config.github_repo;
      }
      if (!selectedStackId && stacks.length > 0) {
        selectedStackId = stacks[0].id;
        syncFormFromPolicy(selectedStackId);
      }
      if (!selectedAgentId && onlineRuntimeAgents.length > 0) {
        selectedAgentId = onlineRuntimeAgents[0].id;
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load update data';
    }
  }

  async function saveRepoAndCheck() {
    sysBusy = true;
    error = '';
    notice = '';
    try {
      const res = await api.saveSystemUpdateConfig({ github_repo: githubRepoInput.trim() });
      sysStatus = res;
      githubRepoInput = res.config?.github_repo ?? '';
      notice = res.config?.github_repo
        ? res.release
          ? `Repository saved. Latest release: v${res.release.version}.`
          : 'Repository saved.'
        : 'Repository configuration removed.';
      await onSystemUpdated?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to save repository';
    } finally {
      sysBusy = false;
    }
  }

  async function checkSystemUpdatesNow() {
    sysChecking = true;
    error = '';
    notice = '';
    try {
      const res = await api.checkSystemUpdates();
      sysStatus = res;
      notice = res.release
        ? `GitHub release checked: v${res.release.version} (${res.updates_available_count} update(s) available).`
        : 'GitHub release checked.';
      await onSystemUpdated?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'GitHub update check failed';
    } finally {
      sysChecking = false;
    }
  }

  async function triggerSystemUpdate(
    scope: 'chain' | 'chain_without_hub' | 'hub' | 'proxies' | 'agents' | 'single',
    targetId = '',
  ) {
    sysBusy = true;
    error = '';
    notice = '';
    try {
      const res = await api.applySystemUpdates({ scope, target_id: targetId });
      lastPolledJobId = res.job.id;
      if (sysStatus) {
        sysStatus = { ...sysStatus, active_job: res.job };
      }
      notice = `System update started (${res.job.steps.length} component(s) -> v${res.job.target_version}).`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to start system update';
    } finally {
      sysBusy = false;
    }
  }

  function stepStatusClass(status: string): string {
    switch (status) {
      case 'updated':
        return 'bg-emerald-500/15 text-emerald-300';
      case 'failed':
        return 'bg-rose-500/15 text-rose-300';
      case 'manual_required':
        return 'bg-amber-500/20 text-amber-200';
      case 'updating':
      case 'reconnecting':
        return 'bg-sky-500/20 text-sky-300';
      default:
        return 'bg-slate-800 text-slate-300';
    }
  }

  $effect(() => {
    const active = sysStatus?.active_job;
    if (!active || active.status !== 'running') {
      return;
    }
    const timer = setInterval(async () => {
      try {
        const res = await api.systemUpdatesStatus();
        hubReconnecting = false;
        sysStatus = res;
        if (!res.active_job && lastPolledJobId) {
          lastPolledJobId = '';
          await onSystemUpdated?.();
        }
      } catch {
        // Expected temporarily while the Hub restarts during a chain update
        hubReconnecting = true;
      }
    }, 2000);
    return () => clearInterval(timer);
  });

  function syncFormFromPolicy(stackId: string) {
    const found = policies.find((p) => p.stack_id === stackId);
    if (found) {
      mode = found.mode;
      imageDelivery = found.image_delivery === 'hub_push' ? 'hub_push' : 'agent_pull';
      scheduleCron = found.schedule_cron;
      tagStrategy = found.tag_strategy;
      allowPrerelease = found.allow_prerelease;
      preUpdateBackup = found.pre_update_backup;
      autoRollback = found.auto_rollback;
      healthTimeout = found.healthcheck_timeout_sec;
      excludeText = (found.exclude_services ?? []).join(', ');
    } else {
      mode = 'notify';
      imageDelivery = 'agent_pull';
      scheduleCron = '0 4 * * *';
      tagStrategy = 'same_tag';
      allowPrerelease = false;
      preUpdateBackup = true;
      autoRollback = true;
      healthTimeout = 120;
      excludeText = 'postgres, mariadb, mysql, redis';
    }
  }

  function stackLabel(stackId: string, fallback = ''): string {
    return fallback || stacks.find((s) => s.id === stackId)?.name || stackId;
  }

  function editPolicy(pol: UpdatePolicy) {
    selectedStackId = pol.stack_id;
    syncFormFromPolicy(pol.stack_id);
    policyFormEl?.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  }

  async function deletePolicy(pol: UpdatePolicy) {
    deletingPolicyStackId = pol.stack_id;
    error = '';
    notice = '';
    try {
      await api.deleteUpdatePolicy(pol.stack_id);
      notice = `Update policy for "${stackLabel(pol.stack_id, pol.stack_name)}" deleted.`;
      await loadAll();
      syncFormFromPolicy(selectedStackId);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to delete update policy';
    } finally {
      deletingPolicyStackId = '';
    }
  }

  async function savePolicy() {
    if (!selectedStackId) return;
    error = '';
    notice = '';
    try {
      const excludes = excludeText
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean);
      await api.saveUpdatePolicy(selectedStackId, {
        mode,
        image_delivery: imageDelivery,
        schedule_cron: scheduleCron.trim(),
        tag_strategy: tagStrategy,
        allow_prerelease: allowPrerelease,
        pre_update_backup: preUpdateBackup,
        auto_rollback: autoRollback,
        healthcheck_timeout_sec: Number(healthTimeout),
        exclude_services: excludes,
      });
      notice = 'Update policy saved.';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to save update policy';
    }
  }

  async function saveRegistry() {
    if (!regName.trim() || !regHost.trim()) return;
    error = '';
    notice = '';
    try {
      await api.createRegistry({
        name: regName.trim(),
        registry_host: regHost.trim(),
        username: regUser.trim(),
        secret: regSecret,
        plain_http: regPlainHTTP,
        insecure_skip_tls: regSkipTLS,
      });
      regName = '';
      regHost = '';
      regUser = '';
      regSecret = '';
      regPlainHTTP = false;
      regSkipTLS = false;
      notice = 'OCI registry saved.';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to save registry';
    }
  }

  async function testRegistry(id: string) {
    testingRegId = id;
    error = '';
    notice = '';
    try {
      const res = await api.testRegistry(id);
      if (res.ok) {
        notice = res.message || 'Registry reachable.';
      } else {
        error = res.message || 'Registry test failed.';
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Registry test failed';
    } finally {
      testingRegId = '';
    }
  }

  async function deleteRegistry(id: string) {
    if (!confirm('Really remove this registry?')) return;
    error = '';
    try {
      await api.deleteRegistry(id);
      notice = 'Registry removed.';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to delete registry';
    }
  }

  async function checkAgentImages(agentId = '') {
    checkingAgentImages = true;
    error = '';
    notice = '';
    try {
      const targets = agentId ? onlineRuntimeAgents.filter((a) => a.id === agentId) : onlineRuntimeAgents;
      const next = { ...agentImageResults };
      for (const ag of targets) {
        const res = await api.checkAgentImageUpdates(ag.id);
        next[ag.id] = res.images ?? [];
      }
      agentImageResults = next;
      notice = `Image update check completed for ${targets.length} agent(s).`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Agent image check failed';
    } finally {
      checkingAgentImages = false;
    }
  }

  async function pushImagesToAgent(agentId: string, refs: string[]) {
    if (refs.length === 0) return;
    pushingKey = agentId + ':' + refs.join(',');
    error = '';
    notice = '';
    try {
      const res = await api.pushAgentImage(agentId, { image_refs: refs });
      const loaded = (res.results ?? []).flatMap((r) => r.loaded_images ?? []);
      notice = `Image(s) pushed to agent: ${loaded.join(', ') || refs.join(', ')}`;
      await checkAgentImages(agentId);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Image push failed';
    } finally {
      pushingKey = '';
    }
  }

  async function pushManualRef() {
    if (!selectedAgentId || !manualPushRef.trim()) return;
    await pushImagesToAgent(selectedAgentId, [manualPushRef.trim()]);
    manualPushRef = '';
  }

  function formatBytes(n: number): string {
    if (!n || n <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB'];
    let idx = 0;
    let val = n;
    while (val >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx++;
    }
    return `${val.toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`;
  }

  async function runCheck(stackId = '') {
    checking = true;
    error = '';
    notice = '';
    try {
      const res = await api.checkUpdates(stackId);
      checkResults = res.results ?? [];
      notice = `Digest check completed (${checkResults.length} stack(s) checked).`;
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Digest check failed';
    } finally {
      checking = false;
    }
  }

  async function applyUpdate(stackName: string, services: string[] = []) {
    const st = stacks.find((s) => s.name === stackName);
    if (!st) return;
    error = '';
    notice = '';
    try {
      const res = await api.applyUpdates(st.id, services);
      const summary = res.result.outcomes.map((o) => `${o.service_name}: ${o.status}`).join(', ');
      notice = `Update applied for ${stackName} (${summary || 'done'}).`;
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Update failed';
      await loadAll();
    }
  }

  $effect(() => {
    loadAll();
  });

  $effect(() => {
    if (error) toast.error(error);
  });

  $effect(() => {
    if (notice) toast.success(notice);
  });
</script>

<div class="space-y-6">
  {#if error}
    <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-300">{error}</div>
  {/if}
  {#if notice}
    <div class="rounded-xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-xs text-emerald-300">{notice}</div>
  {/if}

  <!-- 0. PierWard System Updates (Hub -> Proxy -> Agents) -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-white">PierWard System Updates (Hub, Proxy &amp; Agents)</h2>
        <p class="text-xs text-slate-400">
          Enter only the GitHub repository URL — the Hub automatically detects new releases for Hub, Proxies, and Agents and triggers chain updates.
        </p>
      </div>
      {#if sysStatus && sysStatus.updates_available_count > 0}
        <div class="flex flex-wrap gap-2">
          <button
            onclick={() => triggerSystemUpdate('chain')}
            disabled={sysBusy || !!sysStatus.active_job}
            class="rounded-lg bg-emerald-500 hover:bg-emerald-400 disabled:opacity-50 px-3.5 py-2 text-xs font-semibold text-slate-950"
          >
            Update Entire Chain (Hub → Proxy → Agents)
          </button>
          {#if sysStatus.proxies.some((p) => p.update_available) || sysStatus.agents.some((a) => a.update_available)}
            <button
              onclick={() => triggerSystemUpdate('chain_without_hub')}
              disabled={sysBusy || !!sysStatus.active_job}
              class="rounded-lg border border-sky-500/40 bg-sky-500/15 hover:bg-sky-500/25 disabled:opacity-50 px-3 py-2 text-xs font-semibold text-sky-200"
            >
              Proxies &amp; Agents Only
            </button>
          {/if}
        </div>
      {/if}
    </div>

    <div class="flex flex-wrap gap-2 text-xs">
      <input
        bind:value={githubRepoInput}
        placeholder="https://github.com/WareSkop/PierWard"
        class="flex-1 min-w-64 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
      />
      <button
        onclick={saveRepoAndCheck}
        disabled={sysBusy}
        class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-50 px-3.5 py-2 font-semibold text-slate-950"
      >
        {sysBusy ? 'Saving...' : 'Save & Check'}
      </button>
      <button
        onclick={checkSystemUpdatesNow}
        disabled={sysChecking || !sysStatus?.config?.github_repo}
        class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 disabled:opacity-50 px-3.5 py-2 text-slate-200"
      >
        {sysChecking ? 'Checking GitHub...' : 'Check Now'}
      </button>
    </div>

    {#if sysStatus?.config?.last_error}
      <div class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-200">
        Last check error: {sysStatus.config.last_error}
      </div>
    {/if}

    {#if sysStatus?.release}
      <div class="rounded-xl border border-slate-800 bg-slate-950 p-3.5 text-xs space-y-2">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex flex-wrap items-center gap-2">
            <span class="font-semibold text-white">Latest GitHub Release: v{sysStatus.release.version}</span>
            <span class="rounded bg-slate-800 px-2 py-0.5 font-mono text-slate-300">{sysStatus.release.tag_name}</span>
            {#if sysStatus.config.last_checked_at}
              <span class="text-slate-500">checked: {sysStatus.config.last_checked_at.slice(0, 19).replace('T', ' ')}</span>
            {/if}
          </div>
          {#if sysStatus.release.html_url}
            <a
              href={sysStatus.release.html_url}
              target="_blank"
              rel="noreferrer"
              class="text-sky-400 hover:text-sky-300 underline"
            >
              Open Release on GitHub
            </a>
          {/if}
        </div>
        {#if sysStatus.release.body}
          <details class="text-slate-400">
            <summary class="cursor-pointer text-slate-300 hover:text-white">Show Release Notes</summary>
            <pre class="mt-2 whitespace-pre-wrap rounded-lg border border-slate-800 bg-slate-900/70 p-2.5 text-[11px] text-slate-300">{sysStatus.release.body}</pre>
          </details>
        {/if}
      </div>
    {/if}

    {#if sysStatus}
      <div class="space-y-1.5 text-xs">
        <!-- Hub -->
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950 px-3.5 py-2.5">
          <div class="flex flex-wrap items-center gap-2">
            <span class="rounded bg-sky-500/20 px-2 py-0.5 text-[11px] font-semibold text-sky-300">Hub</span>
            <strong class="text-white">PierWard Hub</strong>
            <span class="font-mono text-slate-400">{sysStatus.hub.os}/{sysStatus.hub.arch} ({sysStatus.hub.deploy_mode})</span>
            <span class="font-mono text-slate-300">v{sysStatus.hub.current_version}</span>
            {#if sysStatus.hub.latest_version}
              <span class="text-slate-500">→ v{sysStatus.hub.latest_version}</span>
            {/if}
            {#if sysStatus.hub.self_update_note}
              <span class="text-amber-300">{sysStatus.hub.self_update_note}</span>
            {/if}
          </div>
          <div class="flex items-center gap-2">
            {#if sysStatus.hub.update_available}
              <span class="rounded bg-amber-500/20 px-2 py-0.5 text-amber-200">Update available</span>
              {#if sysStatus.hub.can_self_update}
                <button
                  onclick={() => triggerSystemUpdate('hub')}
                  disabled={sysBusy || !!sysStatus?.active_job}
                  class="rounded border border-emerald-500/40 bg-emerald-500/15 hover:bg-emerald-500/25 disabled:opacity-50 px-2.5 py-1 text-emerald-200"
                >
                  Update Hub
                </button>
              {/if}
            {:else if sysStatus.hub.latest_version}
              <span class="rounded bg-emerald-500/15 px-2 py-0.5 text-emerald-300">up to date</span>
            {:else}
              <span class="rounded bg-slate-800 px-2 py-0.5 text-slate-400">unchecked</span>
            {/if}
          </div>
        </div>

        <!-- Proxies -->
        {#each sysStatus.proxies as px}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950 px-3.5 py-2.5">
            <div class="flex flex-wrap items-center gap-2">
              <span class="rounded bg-violet-500/20 px-2 py-0.5 text-[11px] font-semibold text-violet-300">Proxy</span>
              <strong class="text-white">{px.name}</strong>
              <span class="font-mono text-slate-400">{px.os || '?'}/{px.arch || '?'}</span>
              <span class="font-mono text-slate-300">v{px.current_version || '?'}</span>
              {#if px.latest_version}
                <span class="text-slate-500">→ v{px.latest_version}</span>
              {/if}
              <span class="rounded px-1.5 py-0.5 text-[11px] {px.status === 'online' ? 'bg-emerald-500/15 text-emerald-300' : 'bg-slate-800 text-slate-400'}">{px.status}</span>
              {#if px.note}<span class="text-amber-300">{px.note}</span>{/if}
            </div>
            <div class="flex items-center gap-2">
              {#if px.update_available}
                <span class="rounded bg-amber-500/20 px-2 py-0.5 text-amber-200">Update available</span>
                <button
                  onclick={() => triggerSystemUpdate('single', px.id)}
                  disabled={sysBusy || !!sysStatus?.active_job || px.status !== 'online'}
                  class="rounded border border-emerald-500/40 bg-emerald-500/15 hover:bg-emerald-500/25 disabled:opacity-50 px-2.5 py-1 text-emerald-200"
                >
                  Update
                </button>
              {:else if px.latest_version}
                <span class="rounded bg-emerald-500/15 px-2 py-0.5 text-emerald-300">up to date</span>
              {:else}
                <span class="rounded bg-slate-800 px-2 py-0.5 text-slate-400">unchecked</span>
              {/if}
            </div>
          </div>
        {/each}

        <!-- Agents -->
        {#each sysStatus.agents as ag}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950 px-3.5 py-2.5">
            <div class="flex flex-wrap items-center gap-2">
              <span class="rounded bg-emerald-500/20 px-2 py-0.5 text-[11px] font-semibold text-emerald-300">Agent</span>
              <strong class="text-white">{ag.name}</strong>
              <span class="font-mono text-slate-400">{ag.os || '?'}/{ag.arch || '?'} ({ag.deploy_mode})</span>
              {#if ag.proxy_agent_id}
                <span class="rounded bg-violet-500/15 px-2 py-0.5 text-[11px] text-violet-300">via {ag.proxy_agent_id}</span>
              {/if}
              <span class="font-mono text-slate-300">v{ag.current_version || '?'}</span>
              {#if ag.latest_version}
                <span class="text-slate-500">→ v{ag.latest_version}</span>
              {/if}
              <span class="rounded px-1.5 py-0.5 text-[11px] {ag.status === 'online' ? 'bg-emerald-500/15 text-emerald-300' : 'bg-slate-800 text-slate-400'}">{ag.status}</span>
              {#if ag.note}<span class="text-amber-300">{ag.note}</span>{/if}
            </div>
            <div class="flex items-center gap-2">
              {#if ag.update_available}
                <span class="rounded bg-amber-500/20 px-2 py-0.5 text-amber-200">Update available</span>
                <button
                  onclick={() => triggerSystemUpdate('single', ag.id)}
                  disabled={sysBusy || !!sysStatus?.active_job || ag.status !== 'online'}
                  class="rounded border border-emerald-500/40 bg-emerald-500/15 hover:bg-emerald-500/25 disabled:opacity-50 px-2.5 py-1 text-emerald-200"
                >
                  Update
                </button>
              {:else if ag.latest_version}
                <span class="rounded bg-emerald-500/15 px-2 py-0.5 text-emerald-300">up to date</span>
              {:else}
                <span class="rounded bg-slate-800 px-2 py-0.5 text-slate-400">unchecked</span>
              {/if}
            </div>
          </div>
        {/each}
      </div>
    {/if}

    {#if hubReconnecting}
      <div class="rounded-xl border border-sky-500/40 bg-sky-500/10 px-4 py-3 text-xs text-sky-200">
        Hub is restarting — waiting to reconnect and resume the update chain...
      </div>
    {/if}

    {#if displayedJob}
      <div class="rounded-xl border border-slate-800 bg-slate-950 p-3.5 space-y-2 text-xs">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <strong class="text-white">System Update Job → v{displayedJob.target_version}</strong>
            <span class="rounded px-2 py-0.5 {stepStatusClass(displayedJob.status === 'completed' ? 'updated' : displayedJob.status === 'running' ? 'updating' : displayedJob.status)}">
              {displayedJob.status} (Phase: {displayedJob.current_phase})
            </span>
          </div>
          <span class="text-slate-500">{displayedJob.started_at.slice(0, 19).replace('T', ' ')}</span>
        </div>
        {#each displayedJob.steps as st}
          <div class="flex flex-wrap items-center justify-between gap-2 border-t border-slate-900 pt-1.5">
            <div class="flex flex-wrap items-center gap-2">
              <span class="uppercase text-[10px] font-semibold text-slate-400">{st.role}</span>
              <span class="font-semibold text-slate-200">{st.name}</span>
              <span class="font-mono text-slate-400">v{st.from_version || '?'} → v{st.target_version}</span>
              {#if st.message}<span class="text-slate-400">— {st.message}</span>{/if}
            </div>
            <span class="rounded px-2 py-0.5 {stepStatusClass(st.status)}">{st.status}</span>
          </div>
        {/each}
      </div>
    {/if}
  </section>

  <!-- 1. Update Policies -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div>
        <h2 class="text-base font-semibold text-white">Image Update Policies &amp; Digest Checks</h2>
        <p class="text-xs text-slate-400">
          Checks OCI registry digests via <code>HEAD</code> without pulling layers. Supports pre-update backups and automatic healthcheck rollbacks.
        </p>
      </div>
      <button
        onclick={() => runCheck('')}
        disabled={checking}
        class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-50 px-3.5 py-2 text-xs font-semibold text-slate-950"
      >
        {checking ? 'Checking Digests...' : 'Check All Stacks'}
      </button>
    </div>

    <div bind:this={policyFormEl} class="grid grid-cols-1 md:grid-cols-4 gap-3 text-xs">
      <div class="space-y-1">
        <label
          for="policy-stack"
          title="Select the stack this update policy applies to. Each stack has its own schedule and update settings."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Stack
        </label>
        <select
          id="policy-stack"
          bind:value={selectedStackId}
          onchange={() => syncFormFromPolicy(selectedStackId)}
          title="Select the stack this update policy applies to. Each stack has its own schedule and update settings."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          {#each stacks as st}<option value={st.id}>{st.name}</option>{/each}
        </select>
      </div>

      <div class="space-y-1">
        <label
          for="policy-mode"
          title="off: Update checks disabled. notify: Check and alert only without installing. auto: Check and automatically install available updates."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Update Mode
        </label>
        <select
          id="policy-mode"
          bind:value={mode}
          title="off: Update checks disabled. notify: Check and alert only without installing. auto: Check and automatically install available updates."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          <option value="off">Off (off)</option>
          <option value="notify">Notify (notify)</option>
          <option value="auto">Automatic (auto)</option>
        </select>
      </div>

      <div class="space-y-1">
        <label
          for="policy-delivery"
          title="agent_pull: Agent pulls images directly from the OCI registry. hub_push: Hub pulls images and pushes them via WSS/Proxy to air-gapped or isolated agents."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Image Delivery
        </label>
        <select
          id="policy-delivery"
          bind:value={imageDelivery}
          title="agent_pull: Agent pulls images directly from the OCI registry. hub_push: Hub pulls images and pushes them via WSS/Proxy to air-gapped or isolated agents."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          <option value="agent_pull">Agent pulls directly (agent_pull)</option>
          <option value="hub_push">Hub pushes image (hub_push / Air-Gapped &amp; Proxy)</option>
        </select>
      </div>

      <div class="space-y-1">
        <label
          for="policy-tag-strategy"
          title="same_tag: Compares the SHA-256 digest of the current tag (no tag change). semver_patch: Upgrades within MAJOR.MINOR.x (e.g. 1.18.2 -> 1.18.5). semver_minor: Upgrades within MAJOR.x.y (e.g. 1.18.2 -> 1.21.0, no major jumps)."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Tag Strategy
        </label>
        <select
          id="policy-tag-strategy"
          bind:value={tagStrategy}
          title="same_tag: Compares the SHA-256 digest of the current tag (no tag change). semver_patch: Upgrades within MAJOR.MINOR.x (e.g. 1.18.2 -> 1.18.5). semver_minor: Upgrades within MAJOR.x.y (e.g. 1.18.2 -> 1.21.0, no major jumps)."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          <option value="same_tag">Same Tag (Digest Check)</option>
          <option value="semver_patch">SemVer Patch</option>
          <option value="semver_minor">SemVer Minor</option>
        </select>
      </div>

      <div class="space-y-1">
        <label
          for="policy-cron"
          title="5-field Cron schedule in UTC (minute hour day month weekday), e.g. '0 4 * * *' for daily at 04:00 UTC. Leave empty for manual checks only."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Schedule (Cron, UTC)
        </label>
        <input
          id="policy-cron"
          bind:value={scheduleCron}
          placeholder="0 4 * * *"
          title="5-field Cron schedule in UTC (minute hour day month weekday), e.g. '0 4 * * *' for daily at 04:00 UTC. Leave empty for manual checks only."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
        />
      </div>

      <div class="space-y-1 md:col-span-2">
        <label
          for="policy-excludes"
          title="Comma-separated Compose service names to skip during update checks and automatic updates (e.g. postgres, mariadb, mysql, redis)."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Excluded Services
        </label>
        <input
          id="policy-excludes"
          bind:value={excludeText}
          placeholder="postgres, mariadb, mysql, redis"
          title="Comma-separated Compose service names to skip during update checks and automatic updates (e.g. postgres, mariadb, mysql, redis)."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        />
      </div>

      <div class="space-y-1">
        <label
          for="policy-health-timeout"
          title="Maximum wait time in seconds after redeploy for containers to be running and healthy before marking the update as failed or triggering auto-rollback (default: 120s, min: 10s)."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Healthcheck Timeout (s)
        </label>
        <input
          id="policy-health-timeout"
          type="number"
          bind:value={healthTimeout}
          min="10"
          placeholder="120"
          title="Maximum wait time in seconds after redeploy for containers to be running and healthy before marking the update as failed or triggering auto-rollback (default: 120s, min: 10s)."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        />
      </div>

      <button onclick={savePolicy} class="md:col-span-4 rounded-lg border border-sky-500/40 bg-sky-500/15 hover:bg-sky-500/25 px-3 py-2 font-semibold text-sky-200">
        {policies.some((p) => p.stack_id === selectedStackId) ? 'Update Policy' : 'Save Policy'}
      </button>
    </div>

    <div class="flex flex-wrap gap-4 text-xs text-slate-300">
      <label
        class="flex items-center gap-1.5 cursor-help"
        title="Runs this stack's active backup policy before applying an update. If the pre-update backup fails, the update is aborted."
      >
        <input type="checkbox" bind:checked={preUpdateBackup} /> Run pre-update backup
      </label>
      <label
        class="flex items-center gap-1.5 cursor-help"
        title="Automatically reverts failed services back to their previous image digest if the redeploy or healthcheck fails within the timeout."
      >
        <input type="checkbox" bind:checked={autoRollback} /> Auto-rollback on healthcheck failure
      </label>
      <label
        class="flex items-center gap-1.5 cursor-help"
        title="For SemVer Patch / SemVer Minor strategies: allows prerelease tags such as -rc1, -beta, or -alpha to be selected as update targets."
      >
        <input type="checkbox" bind:checked={allowPrerelease} /> Allow prereleases
      </label>
    </div>

    <div class="space-y-2 pt-2 border-t border-slate-800/80">
      <div class="flex items-center justify-between text-xs">
        <h3 class="font-semibold text-slate-200">Configured Update Policies ({policies.length})</h3>
      </div>
      {#if policies.length === 0}
        <p class="text-xs text-slate-400">No image update policies configured yet.</p>
      {:else}
        <div class="space-y-1.5">
          {#each policies as pol}
            <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
              <div class="flex flex-wrap items-center gap-2">
                <strong class="text-white">{stackLabel(pol.stack_id, pol.stack_name)}</strong>
                <span
                  class="rounded px-1.5 py-0.5 text-[11px] font-semibold {pol.mode === 'auto'
                    ? 'bg-emerald-500/15 text-emerald-300'
                    : pol.mode === 'notify'
                      ? 'bg-sky-500/15 text-sky-300'
                      : 'bg-slate-800 text-slate-400'}"
                >
                  {pol.mode}
                </span>
                <span class="font-mono text-slate-300">{pol.tag_strategy}</span>
                <span class="text-slate-400">{pol.image_delivery}</span>
                <span class="font-mono text-sky-300">{pol.schedule_cron || 'manual'}</span>
                <span class="text-slate-400">{pol.healthcheck_timeout_sec}s</span>
                {#if pol.pre_update_backup}
                  <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[11px] text-slate-300">Pre-backup</span>
                {/if}
                {#if pol.auto_rollback}
                  <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[11px] text-slate-300">Auto-rollback</span>
                {/if}
                {#if pol.allow_prerelease}
                  <span class="rounded bg-amber-500/15 px-1.5 py-0.5 text-[11px] text-amber-200">Prereleases</span>
                {/if}
                {#if pol.exclude_services?.length}
                  <span class="text-slate-400">Excluded: <span class="font-mono text-slate-300">{pol.exclude_services.join(', ')}</span></span>
                {/if}
              </div>
              <div class="flex gap-1.5">
                <button
                  onclick={() => editPolicy(pol)}
                  class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200"
                >
                  Edit
                </button>
                <button
                  onclick={() => deletePolicy(pol)}
                  disabled={deletingPolicyStackId === pol.stack_id}
                  class="rounded border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 disabled:opacity-50 px-2.5 py-1 text-rose-300"
                >
                  {deletingPolicyStackId === pol.stack_id ? 'Deleting...' : 'Delete'}
                </button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </div>
  </section>

  <!-- 2. Available Updates -->
  {#if checkResults.length > 0}
    <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-3">
      <h2 class="text-base font-semibold text-white">Digest Check Results</h2>
      {#each checkResults as cr}
        <div class="rounded-xl border border-slate-800 bg-slate-950 p-3.5 space-y-2 text-xs">
          <div class="flex items-center justify-between">
            <strong class="text-white">{cr.stack_name}</strong>
            {#if cr.services?.some((s) => s.update_available)}
              <button
                onclick={() => applyUpdate(cr.stack_name, cr.services.filter((s) => s.update_available).map((s) => s.service_name))}
                class="rounded bg-emerald-500 hover:bg-emerald-400 px-3 py-1 font-semibold text-slate-950"
              >
                Apply 1-Click Update
              </button>
            {/if}
          </div>
          {#each cr.services ?? [] as svc}
            <div class="flex flex-wrap items-center justify-between gap-2 border-t border-slate-900 pt-1.5">
              <div>
                <span class="font-semibold text-slate-200">{svc.service_name}</span>
                <span class="ml-2 font-mono text-slate-400">{svc.target_image_ref || svc.image_ref}</span>
              </div>
              <div>
                {#if svc.skipped}
                  <span class="rounded bg-slate-800 px-2 py-0.5 text-slate-400">skipped ({svc.skip_reason})</span>
                {:else if svc.error}
                  <span class="rounded bg-rose-500/15 px-2 py-0.5 text-rose-300">{svc.error}</span>
                {:else if svc.update_available}
                  <span class="rounded bg-amber-500/20 px-2 py-0.5 text-amber-200">Update available</span>
                {:else}
                  <span class="rounded bg-emerald-500/15 px-2 py-0.5 text-emerald-300">up to date</span>
                {/if}
              </div>
            </div>
          {/each}
        </div>
      {/each}
    </section>
  {/if}

  <!-- 2a. OCI Registries (Hub Access) -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div>
      <h2 class="text-base font-semibold text-white">OCI Registries (Hub Access for Image Checks &amp; Push)</h2>
      <p class="text-xs text-slate-400">
        Credentials for private/internal registries are encrypted with <code>age</code> in the Hub and used for <code>hub_push</code>.
      </p>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-5 gap-2.5 text-xs">
      <input bind:value={regName} placeholder="Name (e.g. internal-harbor)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <input bind:value={regHost} placeholder="Host (e.g. ghcr.io, registry.lan:5000)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <input bind:value={regUser} placeholder="Username (optional)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <input type="password" bind:value={regSecret} placeholder="Password / Token (optional)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <button onclick={saveRegistry} class="rounded-lg bg-sky-500 hover:bg-sky-400 px-3 py-2 font-semibold text-slate-950">
        Add Registry
      </button>
    </div>

    <div class="flex flex-wrap gap-4 text-xs text-slate-300">
      <label class="flex items-center gap-1.5"><input type="checkbox" bind:checked={regPlainHTTP} /> Plain HTTP (no TLS)</label>
      <label class="flex items-center gap-1.5"><input type="checkbox" bind:checked={regSkipTLS} /> Allow self-signed TLS certificates</label>
    </div>

    {#if registries.length > 0}
      <div class="space-y-1.5">
        {#each registries as reg}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
            <div class="flex flex-wrap items-center gap-2">
              <strong class="text-white">{reg.name}</strong>
              <span class="font-mono text-sky-300">{reg.registry_host}</span>
              {#if reg.username}<span class="text-slate-400">User: {reg.username}</span>{/if}
              {#if reg.has_secret}<span class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[11px] text-emerald-300">Secret saved</span>{/if}
              {#if reg.plain_http}<span class="rounded bg-amber-500/15 px-1.5 py-0.5 text-[11px] text-amber-200">HTTP</span>{/if}
              {#if reg.insecure_skip_tls}<span class="rounded bg-amber-500/15 px-1.5 py-0.5 text-[11px] text-amber-200">Skip-TLS</span>{/if}
            </div>
            <div class="flex gap-1.5">
              <button
                onclick={() => testRegistry(reg.id)}
                disabled={testingRegId === reg.id}
                class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200 disabled:opacity-50"
              >
                {testingRegId === reg.id ? 'Testing...' : 'Test'}
              </button>
              <button
                onclick={() => deleteRegistry(reg.id)}
                class="rounded border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-2.5 py-1 text-rose-300"
              >
                Remove
              </button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>

  <!-- 2b. Images & Updates per Agent (Hub-Push) -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div>
        <h2 class="text-base font-semibold text-white">Images &amp; Updates per Agent (Hub-Push)</h2>
        <p class="text-xs text-slate-400">
          Checks from the Hub which local images on your agents are outdated, and pushes updates through a Proxy-Agent if needed.
        </p>
      </div>
      <div class="flex flex-wrap gap-2">
        <button
          onclick={() => checkAgentImages('')}
          disabled={checkingAgentImages || onlineRuntimeAgents.length === 0}
          class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-50 px-3.5 py-2 text-xs font-semibold text-slate-950"
        >
          {checkingAgentImages ? 'Checking Agent Images...' : 'Check All Online Agents'}
        </button>
      </div>
    </div>

    <div class="flex flex-wrap gap-2 text-xs">
      <select bind:value={selectedAgentId} class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
        {#each onlineRuntimeAgents as ag}
          <option value={ag.id}>{ag.name} ({ag.os}/{ag.arch}{ag.proxy_agent_id ? ` via ${ag.proxy_agent_id}` : ''})</option>
        {/each}
      </select>
      <input
        bind:value={manualPushRef}
        placeholder="Push image from Hub (e.g. nginx:alpine)"
        class="flex-1 min-w-56 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
      />
      <button
        onclick={pushManualRef}
        disabled={!selectedAgentId || !manualPushRef.trim() || pushingKey !== ''}
        class="rounded-lg border border-emerald-500/40 bg-emerald-500/15 hover:bg-emerald-500/25 disabled:opacity-50 px-3.5 py-2 font-semibold text-emerald-200"
      >
        {pushingKey ? 'Pushing...' : 'Push Image to Agent'}
      </button>
      <button
        onclick={() => checkAgentImages(selectedAgentId)}
        disabled={!selectedAgentId || checkingAgentImages}
        class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 disabled:opacity-50 px-3 py-2 text-slate-200"
      >
        Check This Agent Only
      </button>
    </div>

    {#each onlineRuntimeAgents as ag}
      {#if agentImageResults[ag.id]}
        {@const outdated = agentImageResults[ag.id].filter((i) => i.update_available).map((i) => i.repo_tag)}
        <div class="rounded-xl border border-slate-800 bg-slate-950 p-3.5 space-y-2 text-xs">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2">
              <strong class="text-white">{ag.name}</strong>
              <span class="font-mono text-slate-400">{ag.os}/{ag.arch}</span>
              {#if ag.proxy_agent_id}
                <span class="rounded bg-violet-500/15 px-2 py-0.5 text-[11px] text-violet-300">via Proxy {ag.proxy_agent_id}</span>
              {/if}
            </div>
            {#if outdated.length > 0}
              <button
                onclick={() => pushImagesToAgent(ag.id, outdated)}
                disabled={pushingKey !== ''}
                class="rounded bg-emerald-500 hover:bg-emerald-400 disabled:opacity-50 px-3 py-1 font-semibold text-slate-950"
              >
                Push All Outdated ({outdated.length})
              </button>
            {/if}
          </div>

          {#if agentImageResults[ag.id].length === 0}
            <div class="text-slate-400">No tagged images found on this agent.</div>
          {:else}
            {#each agentImageResults[ag.id] as img}
              <div class="flex flex-wrap items-center justify-between gap-2 border-t border-slate-900 pt-1.5">
                <div class="flex flex-wrap items-center gap-2">
                  <span class="font-mono text-slate-200">{img.repo_tag}</span>
                  <span class="text-slate-500">{formatBytes(img.size)}</span>
                </div>
                <div class="flex items-center gap-2">
                  {#if img.error}
                    <span class="rounded bg-rose-500/15 px-2 py-0.5 text-rose-300">{img.error}</span>
                  {:else if img.update_available}
                    <span class="rounded bg-amber-500/20 px-2 py-0.5 text-amber-200">Update available</span>
                    <button
                      onclick={() => pushImagesToAgent(ag.id, [img.repo_tag])}
                      disabled={pushingKey !== ''}
                      class="rounded border border-emerald-500/40 bg-emerald-500/15 hover:bg-emerald-500/25 disabled:opacity-50 px-2.5 py-0.5 text-emerald-200"
                    >
                      Push Now
                    </button>
                  {:else}
                    <span class="rounded bg-emerald-500/15 px-2 py-0.5 text-emerald-300">up to date</span>
                  {/if}
                </div>
              </div>
            {/each}
          {/if}
        </div>
      {/if}
    {/each}
  </section>

  <!-- 3. Update & Rollback History -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-3">
    <h2 class="text-base font-semibold text-white">Update &amp; Rollback History</h2>
    {#if events.length === 0}
      <div class="text-xs text-slate-400">No update events yet.</div>
    {:else}
      <div class="space-y-1.5 max-h-72 overflow-y-auto">
        {#each events as ev}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
            <div>
              <strong class="text-white">{ev.stack_name} / {ev.service_name}</strong>
              <span class="ml-2 font-mono text-slate-400">{ev.image_ref}</span>
              {#if ev.message}<div class="text-slate-400">{ev.message}</div>{/if}
            </div>
            <div class="flex items-center gap-2">
              <span class="rounded px-2 py-0.5 {ev.status === 'updated'
                ? 'bg-emerald-500/15 text-emerald-300'
                : ev.status === 'rolled_back' || ev.status === 'failed'
                  ? 'bg-rose-500/15 text-rose-300'
                  : 'bg-amber-500/15 text-amber-200'}">{ev.status}</span>
              <span class="text-slate-500">{ev.created_at.slice(0, 19).replace('T', ' ')}</span>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>
</div>
