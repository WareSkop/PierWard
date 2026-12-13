<script lang="ts">
  import { api, type Agent, type SystemComponentStatus } from '../lib/api';
  import { toast } from '../lib/toast.svelte';

  interface Props {
    proxy: Agent;
    downstreamAgents?: Agent[];
    componentUpdate?: SystemComponentStatus;
    hasGithubRepo?: boolean;
    onChanged?: () => void | Promise<void>;
    onDeleted?: (proxyId: string) => void | Promise<void>;
    onSystemUpdateTriggered?: () => void | Promise<void>;
    onRemoteInstall?: (proxyId: string) => void;
  }

  let {
    proxy,
    downstreamAgents = [],
    componentUpdate,
    hasGithubRepo = false,
    onChanged,
    onDeleted,
    onSystemUpdateTriggered,
    onRemoteInstall,
  }: Props = $props();

  let editing = $state(false);
  let editName = $state('');
  let editDescription = $state('');
  let savingMeta = $state(false);

  let showUpstreamForm = $state(false);
  let upstreamTarget = $state('');
  let upstreamToken = $state('');
  let upstreamUseTLS = $state(typeof location !== 'undefined' && location.protocol === 'https:');
  let removeFromOldHub = $state(true);
  let switchingUpstream = $state(false);

  let updateMsg = $state('');
  let error = $state('');

  $effect(() => {
    if (error) toast.error(error);
  });

  let lastProxyId = '';
  $effect(() => {
    const id = proxy.id;
    if (id !== lastProxyId) {
      lastProxyId = id;
      editing = false;
      showUpstreamForm = false;
      upstreamTarget = '';
      upstreamToken = '';
      updateMsg = '';
      error = '';
    }
  });

  let upstreamSwitch = $derived(
    proxy.capabilities?.upstream_switch as { state?: string; target_url?: string; started_at?: string } | undefined,
  );
  let upstreamError = $derived(
    proxy.capabilities?.upstream_error as { target_url?: string; message?: string; failed_at?: string } | undefined,
  );
  let hasExplicitScheme = $derived(/^(wss?|https?):\/\//i.test(upstreamTarget.trim()));

  function startEdit() {
    editName = proxy.name || '';
    editDescription = proxy.description || '';
    editing = true;
    error = '';
    updateMsg = '';
  }

  function cancelEdit() {
    editing = false;
    error = '';
  }

  async function saveMetadata() {
    const trimmedName = editName.trim();
    if (!trimmedName) {
      error = 'Proxy name is required';
      return;
    }
    savingMeta = true;
    error = '';
    updateMsg = '';
    try {
      await api.updateAgent(proxy.id, {
        name: trimmedName,
        description: editDescription.trim(),
      });
      editing = false;
      updateMsg = 'Proxy details updated';
      await onChanged?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to update proxy';
    } finally {
      savingMeta = false;
    }
  }

  function openUpstreamForm() {
    upstreamTarget = '';
    upstreamToken = '';
    upstreamUseTLS = typeof location !== 'undefined' && location.protocol === 'https:';
    removeFromOldHub = true;
    showUpstreamForm = true;
    error = '';
    updateMsg = '';
  }

  async function submitUpstreamSwitch() {
    const trimmed = upstreamTarget.trim();
    if (!trimmed) {
      error = 'Target Hub IP, host:port, or URL is required';
      return;
    }
    switchingUpstream = true;
    error = '';
    updateMsg = '';
    try {
      const res = await api.reconfigureAgentUpstream(proxy.id, {
        target: trimmed,
        target_type: 'hub',
        token: upstreamToken.trim() || undefined,
        use_tls: hasExplicitScheme ? undefined : upstreamUseTLS,
        fallback_timeout_sec: 120,
        remove_from_old_hub: removeFromOldHub,
      });
      showUpstreamForm = false;
      updateMsg = `Switching upstream Hub to ${res.target_url}. Automatically rolling back after 2 minutes if unreachable.`;
      toast.success(`Hub switch started for ${proxy.name}`);
      await onChanged?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to reconfigure upstream Hub';
    } finally {
      switchingUpstream = false;
    }
  }

  async function dismissUpstreamError() {
    error = '';
    try {
      await api.dismissAgentUpstreamError(proxy.id);
      await onChanged?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to dismiss error';
    }
  }

  async function triggerSelfUpdate() {
    error = '';
    updateMsg = '';
    try {
      if (hasGithubRepo) {
        const res = await api.applySystemUpdates({ scope: 'single', target_id: proxy.id });
        updateMsg = `System update started for ${proxy.id} → v${res.job.target_version} (Job ${res.job.id}).`;
        await onSystemUpdateTriggered?.();
        await onChanged?.();
        return;
      }
      const res = await api.selfUpdateAgent(proxy.id, { target_version: 'latest' });
      updateMsg = `Proxy ${proxy.id}: ${res.result.status}${res.result.message ? ' — ' + res.result.message : ''}`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Self-update failed';
    }
  }

  async function removeProxy() {
    if (!confirm('Really remove this proxy?')) return;
    error = '';
    try {
      await api.deleteAgent(proxy.id, true);
      await onDeleted?.(proxy.id);
      await onChanged?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to remove proxy';
    }
  }
</script>

<div class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-3">
  <div class="flex items-start justify-between gap-3">
    <div class="min-w-0 flex-1">
      <h3 class="font-semibold text-white truncate">{proxy.name}</h3>
      <div class="text-xs text-slate-400 font-mono truncate">{proxy.id}</div>
      {#if proxy.description && !editing}
        <p class="mt-1 text-xs text-slate-300 whitespace-pre-line">{proxy.description}</p>
      {/if}
    </div>
    <span
      class="rounded-full border px-2.5 py-0.5 text-xs shrink-0 {proxy.status === 'online'
        ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300'
        : 'border-slate-700 bg-slate-800 text-slate-400'}"
    >
      {proxy.status}
    </span>
  </div>

  {#if error}
    <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
  {/if}
  {#if updateMsg}
    <div class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-300">{updateMsg}</div>
  {/if}
  {#if upstreamSwitch?.state === 'switching'}
    <div class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-200">
      Switching upstream Hub to <code class="font-mono">{upstreamSwitch.target_url}</code> — waiting for reconnect (auto-rollback after 2 minutes if unreachable).
    </div>
  {/if}
  {#if upstreamError?.message}
    <div class="flex items-start justify-between gap-3 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-200">
      <div class="space-y-0.5">
        <div class="font-semibold text-rose-300">Hub Switch Failed (Rolled Back)</div>
        <div>{upstreamError.message}</div>
      </div>
      <button
        type="button"
        onclick={dismissUpstreamError}
        class="shrink-0 rounded border border-rose-400/40 bg-rose-500/20 hover:bg-rose-500/30 px-2 py-0.5 text-[11px] text-rose-100"
      >
        Dismiss
      </button>
    </div>
  {/if}

  {#if editing}
    <div class="rounded-xl border border-slate-700/80 bg-slate-950 p-3 space-y-2.5 text-xs">
      <div>
        <label class="block text-[11px] text-slate-400 mb-1" for="proxy-name-{proxy.id}">Name</label>
        <input
          id="proxy-name-{proxy.id}"
          bind:value={editName}
          placeholder="Proxy name"
          class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
        />
      </div>
      <div>
        <label class="block text-[11px] text-slate-400 mb-1" for="proxy-desc-{proxy.id}">Description</label>
        <textarea
          id="proxy-desc-{proxy.id}"
          rows="2"
          bind:value={editDescription}
          placeholder="Optional description (e.g. DMZ, branch office, VLAN)"
          class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
        ></textarea>
      </div>
      <label class="inline-flex items-center gap-2 text-[11px] text-slate-300 cursor-pointer">
        <input type="checkbox" bind:checked={removeFromOldHub} class="rounded border-slate-600 bg-slate-900" />
        <span>Remove proxy from this Hub after successful migration</span>
      </label>

      <div class="flex justify-end gap-2">
        <button
          type="button"
          onclick={cancelEdit}
          disabled={savingMeta}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1 text-slate-300"
        >
          Cancel
        </button>
        <button
          type="button"
          onclick={saveMetadata}
          disabled={savingMeta || !editName.trim()}
          class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-40 px-3 py-1 font-semibold text-slate-950"
        >
          {savingMeta ? 'Saving...' : 'Save'}
        </button>
      </div>
    </div>
  {/if}

  <div class="grid grid-cols-2 gap-2 text-xs text-slate-300">
    <div>Node Name: <strong class="text-white font-mono">{proxy.hostname || '-'}</strong></div>
    <div>IP Address: <strong class="text-white font-mono">{proxy.ip_address || '-'}</strong></div>
    <div>Listen Address: <strong class="text-white font-mono">{String(proxy.capabilities?.listen_addr || ':8443')}</strong></div>
    <div>Downstream TLS: <strong class="text-white">{proxy.capabilities?.tls_enabled ? 'Enabled' : 'Disabled'}</strong></div>
    <div>Arch: <strong class="text-white">{proxy.os}/{proxy.arch}</strong></div>
    <div>
      Version: <strong class="text-white">{String(proxy.capabilities?.agent_version || '-')}</strong>
      {#if componentUpdate?.update_available}
        <span class="ml-1.5 rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-200">
          Update available (v{componentUpdate.latest_version})
        </span>
      {/if}
    </div>
    <div>Last seen: <span class="text-slate-400">{proxy.last_seen_at ? proxy.last_seen_at.slice(0, 19).replace('T', ' ') : '-'}</span></div>
    <div>Connected Agents: <strong class="text-white">{downstreamAgents.length}</strong></div>
    {#if proxy.capabilities?.hub_url}
      <div class="col-span-2">
        Upstream Hub URL: <code class="font-mono text-sky-300">{String(proxy.capabilities.hub_url)}</code>
      </div>
    {/if}
  </div>

  {#if downstreamAgents.length > 0}
    <div class="rounded-xl border border-slate-800 bg-slate-950 p-3 space-y-1.5 text-xs">
      <div class="text-[11px] font-medium text-slate-400">Relayed Agents ({downstreamAgents.length})</div>
      <div class="flex flex-wrap gap-2">
        {#each downstreamAgents as dag (dag.id)}
          <span class="inline-flex items-center gap-1.5 rounded-lg border border-slate-800 bg-slate-900 px-2 py-1 text-[11px]">
            <span class="h-1.5 w-1.5 rounded-full {dag.status === 'online' ? 'bg-emerald-400' : 'bg-slate-500'}"></span>
            <span class="text-slate-200 font-medium">{dag.name}</span>
            {#if dag.ip_address}
              <span class="font-mono text-slate-400">{dag.ip_address}</span>
            {/if}
          </span>
        {/each}
      </div>
    </div>
  {/if}

  {#if showUpstreamForm}
    <div class="rounded-xl border border-sky-500/35 bg-slate-950 p-3.5 space-y-3 text-xs">
      <div class="flex items-center justify-between gap-2">
        <strong class="text-white">Change Upstream Hub</strong>
        <span class="text-[11px] text-slate-400">Auto-rollback after 2 minutes if unreachable</span>
      </div>

      <div>
        <label class="block text-[11px] text-slate-400 mb-1" for="proxy-upstream-target-{proxy.id}">
          Target Hub IP, Host:Port, or URL
        </label>
        <input
          id="proxy-upstream-target-{proxy.id}"
          bind:value={upstreamTarget}
          placeholder="e.g. 192.168.10.10 or wss://hub.example.org"
          class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs font-mono text-slate-100 focus:border-sky-500 focus:outline-none"
        />
      </div>

      {#if !hasExplicitScheme}
        <label class="inline-flex items-center gap-2 text-[11px] text-slate-300 cursor-pointer">
          <input type="checkbox" bind:checked={upstreamUseTLS} class="rounded border-slate-600 bg-slate-900" />
          <span>Use TLS (<code class="font-mono">wss://</code>)</span>
        </label>
      {/if}

      <div>
        <label class="block text-[11px] text-slate-400 mb-1" for="proxy-upstream-token-{proxy.id}">
          Enrollment Token (optional)
        </label>
        <input
          id="proxy-upstream-token-{proxy.id}"
          bind:value={upstreamToken}
          placeholder="Leave empty to keep existing proxy token (same Hub or failover Hub)"
          class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs font-mono text-slate-100 focus:border-sky-500 focus:outline-none"
        />
        <p class="mt-1 text-[11px] text-slate-500">
          Only required when moving to a separate Hub instance with a different database.
        </p>
      </div>

      <label class="inline-flex items-center gap-2 text-[11px] text-slate-300 cursor-pointer">
        <input type="checkbox" bind:checked={removeFromOldHub} class="rounded border-slate-600 bg-slate-900" />
        <span>Remove proxy from this Hub after successful migration</span>
      </label>

      <div class="flex justify-end gap-2">
        <button
          type="button"
          onclick={() => (showUpstreamForm = false)}
          disabled={switchingUpstream}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1 text-slate-300"
        >
          Cancel
        </button>
        <button
          type="button"
          onclick={submitUpstreamSwitch}
          disabled={switchingUpstream || !upstreamTarget.trim()}
          class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-40 px-3 py-1 font-semibold text-slate-950"
        >
          {switchingUpstream ? 'Applying...' : 'Apply & Switch'}
        </button>
      </div>
    </div>
  {/if}

  <div class="flex flex-wrap gap-2 pt-1">
    <button
      type="button"
      onclick={() => (editing ? cancelEdit() : startEdit())}
      class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-xs text-slate-200"
    >
      {editing ? 'Close Edit' : 'Edit'}
    </button>
    {#if proxy.status === 'online'}
      {#if onRemoteInstall}
        <button
          type="button"
          onclick={() => onRemoteInstall(proxy.id)}
          class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 hover:bg-emerald-500/20 px-3 py-1.5 text-xs text-emerald-300"
        >
          Remote Install Agent
        </button>
      {/if}
      <button
        type="button"
        onclick={() => (showUpstreamForm ? (showUpstreamForm = false) : openUpstreamForm())}
        class="rounded-lg border border-violet-500/40 bg-violet-500/10 hover:bg-violet-500/20 px-3 py-1.5 text-xs text-violet-300"
      >
        {showUpstreamForm ? 'Close Hub Config' : 'Change Hub'}
      </button>
      <button onclick={triggerSelfUpdate} class="rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 px-3 py-1.5 text-xs text-sky-300">
        Self-Update
      </button>
    {/if}
    <button onclick={removeProxy} class="rounded-lg border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-3 py-1.5 text-xs text-rose-300">
      Remove
    </button>
  </div>
</div>
