<script lang="ts">
  import {
    api,
    type Agent,
    type AgentImageUpdateItem,
    type HostInterface,
    type ImageInfo,
    type SystemComponentStatus,
  } from '../lib/api';
  import { toast } from '../lib/toast.svelte';

  interface Props {
    agent: Agent;
    proxies?: Agent[];
    componentUpdate?: SystemComponentStatus;
    hasGithubRepo?: boolean;
    onChanged?: () => void | Promise<void>;
    onDeleted?: (agentId: string) => void | Promise<void>;
    onSystemUpdateTriggered?: () => void | Promise<void>;
  }

  let {
    agent,
    proxies = [],
    componentUpdate,
    hasGithubRepo = false,
    onChanged,
    onDeleted,
    onSystemUpdateTriggered,
  }: Props = $props();

  let editing = $state(false);
  let editName = $state('');
  let editDescription = $state('');
  let savingMeta = $state(false);

  let showUpstreamForm = $state(false);
  let upstreamMode = $state<'hub' | 'proxy'>('hub');
  let selectedProxyId = $state('');
  let upstreamTarget = $state('');
  let upstreamToken = $state('');
  let upstreamUseTLS = $state(typeof location !== 'undefined' && location.protocol === 'https:');
  let removeFromOldHub = $state(true);
  let switchingUpstream = $state(false);

  let interfaces = $state<HostInterface[] | null>(null);
  let showImagesPanel = $state(false);
  let images = $state<ImageInfo[]>([]);
  let imageUpdates = $state<Record<string, AgentImageUpdateItem>>({});
  let pushRef = $state('');
  let uploadProgress = $state<{ pct: number; filename: string } | null>(null);
  let abortUpload: (() => void) | null = null;
  let busyAction = $state('');
  let updateMsg = $state('');
  let error = $state('');

  $effect(() => {
    if (error) toast.error(error);
  });

  let lastAgentId = '';
  $effect(() => {
    const id = agent.id;
    if (id !== lastAgentId) {
      lastAgentId = id;
      editing = false;
      showUpstreamForm = false;
      upstreamTarget = '';
      upstreamToken = '';
      selectedProxyId = '';
      interfaces = null;
      showImagesPanel = false;
      images = [];
      imageUpdates = {};
      pushRef = '';
      uploadProgress = null;
      abortUpload = null;
      busyAction = '';
      updateMsg = '';
      error = '';
    }
  });

  let upstreamSwitch = $derived(
    agent.capabilities?.upstream_switch as { state?: string; target_url?: string; started_at?: string } | undefined,
  );
  let upstreamError = $derived(
    agent.capabilities?.upstream_error as { target_url?: string; message?: string; failed_at?: string } | undefined,
  );
  let hasExplicitScheme = $derived(/^(wss?|https?):\/\//i.test(upstreamTarget.trim()));

  function openUpstreamForm() {
    upstreamMode = agent.proxy_agent_id ? 'proxy' : 'hub';
    selectedProxyId = agent.proxy_agent_id || '';
    upstreamTarget = '';
    upstreamToken = '';
    upstreamUseTLS = typeof location !== 'undefined' && location.protocol === 'https:';
    removeFromOldHub = upstreamMode === 'hub';
    showUpstreamForm = true;
    error = '';
    updateMsg = '';
  }

  function applySelectedProxy(proxyId: string) {
    selectedProxyId = proxyId;
    const px = proxies.find((p) => p.id === proxyId);
    if (!px) return;
    const host = (px.ip_address || px.hostname || '').trim();
    if (!host) return;
    const listenAddr = String(px.capabilities?.listen_addr || ':8443').trim();
    const portMatch = listenAddr.match(/:(\d+)$/);
    const port = portMatch ? portMatch[1] : '8443';
    const tlsEnabled = Boolean(px.capabilities?.tls_enabled);
    upstreamUseTLS = tlsEnabled;
    upstreamTarget = `${host}:${port}`;
  }

  async function submitUpstreamSwitch() {
    const trimmed = upstreamTarget.trim();
    if (!trimmed) {
      error = 'Target IP, host:port, or URL is required';
      return;
    }
    switchingUpstream = true;
    error = '';
    updateMsg = '';
    try {
      const res = await api.reconfigureAgentUpstream(agent.id, {
        target: trimmed,
        target_type: upstreamMode,
        token: upstreamToken.trim() || undefined,
        use_tls: hasExplicitScheme ? undefined : upstreamUseTLS,
        fallback_timeout_sec: 120,
        remove_from_old_hub: upstreamMode === 'hub' ? removeFromOldHub : false,
      });
      showUpstreamForm = false;
      updateMsg = `Switching upstream to ${res.target_url}. Automatically rolling back after 2 minutes if unreachable.`;
      toast.success(`Upstream switch started for ${agent.name}`);
      await onChanged?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to reconfigure upstream';
    } finally {
      switchingUpstream = false;
    }
  }

  async function dismissUpstreamError() {
    error = '';
    try {
      await api.dismissAgentUpstreamError(agent.id);
      await onChanged?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to dismiss error';
    }
  }

  function startEdit() {
    editName = agent.name || '';
    editDescription = agent.description || '';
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
      error = 'Agent name is required';
      return;
    }
    savingMeta = true;
    error = '';
    updateMsg = '';
    try {
      await api.updateAgent(agent.id, {
        name: trimmedName,
        description: editDescription.trim(),
      });
      editing = false;
      updateMsg = 'Agent details updated';
      await onChanged?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to update agent';
    } finally {
      savingMeta = false;
    }
  }

  async function loadInterfaces() {
    error = '';
    try {
      const res = await api.agentInterfaces(agent.id);
      interfaces = res.interfaces ?? [];
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load interfaces';
    }
  }

  async function removeAgent() {
    if (!confirm('Really remove this agent and its stack records from this Hub?')) return;
    error = '';
    try {
      await api.deleteAgent(agent.id, true);
      await onDeleted?.(agent.id);
      await onChanged?.();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to remove agent';
    }
  }

  async function triggerSelfUpdate() {
    error = '';
    updateMsg = '';
    try {
      if (hasGithubRepo) {
        const res = await api.applySystemUpdates({ scope: 'single', target_id: agent.id });
        updateMsg = `System update started for ${agent.id} → v${res.job.target_version} (Job ${res.job.id}).`;
        await onSystemUpdateTriggered?.();
        await onChanged?.();
        return;
      }
      const res = await api.selfUpdateAgent(agent.id, { target_version: 'latest' });
      updateMsg = `Agent ${agent.id}: ${res.result.status}${res.result.message ? ' — ' + res.result.message : ''}`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Self-update failed';
    }
  }

  async function toggleImagesPanel() {
    const nextOpen = !showImagesPanel;
    showImagesPanel = nextOpen;
    if (nextOpen) {
      await loadAgentImages();
    }
  }

  async function loadAgentImages() {
    error = '';
    try {
      const res = await api.listAgentImages(agent.id);
      images = res.images ?? [];
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load images';
    }
  }

  async function checkAgentUpdates() {
    busyAction = 'check';
    error = '';
    updateMsg = '';
    try {
      const res = await api.checkAgentImageUpdates(agent.id);
      const map: Record<string, AgentImageUpdateItem> = {};
      for (const item of res.images ?? []) {
        map[item.repo_tag] = item;
      }
      imageUpdates = map;
      await loadAgentImages();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Update check failed';
    } finally {
      busyAction = '';
    }
  }

  async function pushImageToAgent(refOverride = '') {
    const ref = (refOverride || pushRef || '').trim();
    if (!ref) return;
    busyAction = 'push';
    error = '';
    updateMsg = '';
    try {
      const res = await api.pushAgentImage(agent.id, { image_ref: ref });
      const loaded = res.result?.loaded_images ?? [];
      updateMsg = `Image pushed to ${agent.id}: ${loaded.join(', ') || ref}`;
      if (!refOverride) {
        pushRef = '';
      }
      await loadAgentImages();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Image push failed';
    } finally {
      busyAction = '';
    }
  }

  async function handleFileSelected(ev: Event) {
    const input = ev.target as HTMLInputElement;
    const file = input.files?.[0];
    if (!file) return;
    error = '';
    updateMsg = '';
    uploadProgress = { pct: 0, filename: file.name };
    const handle = api.uploadAgentImage(agent.id, file, (pct) => {
      uploadProgress = { pct, filename: file.name };
    });
    abortUpload = handle.abort;
    try {
      const res = await handle.promise;
      updateMsg = `Archive ${file.name} loaded: ${(res.loaded_images ?? []).join(', ') || 'OK'}`;
      await loadAgentImages();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Image upload failed';
    } finally {
      abortUpload = null;
      uploadProgress = null;
      input.value = '';
    }
  }

  async function removeImage(imageId: string) {
    if (!confirm(`Really remove image ${imageId} from agent?`)) return;
    error = '';
    try {
      await api.removeAgentImage(agent.id, imageId, false);
      await loadAgentImages();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to remove image';
    }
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
</script>

<div class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-3">
  <div class="flex items-start justify-between gap-3">
    <div class="min-w-0 flex-1">
      <h3 class="font-semibold text-white truncate">{agent.name}</h3>
      <div class="text-xs text-slate-400 font-mono truncate">{agent.id}</div>
      {#if agent.description && !editing}
        <p class="mt-1 text-xs text-slate-300 whitespace-pre-line">{agent.description}</p>
      {/if}
    </div>
    <span class="rounded-full border px-2.5 py-0.5 text-xs shrink-0 {agent.status === 'online'
      ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300'
      : 'border-slate-700 bg-slate-800 text-slate-400'}">
      {agent.status}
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
      Switching upstream to <code class="font-mono">{upstreamSwitch.target_url}</code> — waiting for reconnect (auto-rollback after 2 minutes if unreachable).
    </div>
  {/if}
  {#if upstreamError?.message}
    <div class="flex items-start justify-between gap-3 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-200">
      <div class="space-y-0.5">
        <div class="font-semibold text-rose-300">Upstream Switch Failed (Rolled Back)</div>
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
        <label class="block text-[11px] text-slate-400 mb-1" for="agent-name-{agent.id}">Name</label>
        <input
          id="agent-name-{agent.id}"
          bind:value={editName}
          placeholder="Agent name"
          class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
        />
      </div>
      <div>
        <label class="block text-[11px] text-slate-400 mb-1" for="agent-desc-{agent.id}">Description</label>
        <textarea
          id="agent-desc-{agent.id}"
          rows="2"
          bind:value={editDescription}
          placeholder="Optional description (e.g. role, location, hardware notes)"
          class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
        ></textarea>
      </div>
      {#if upstreamMode === 'hub'}
        <label class="inline-flex items-center gap-2 text-[11px] text-slate-300 cursor-pointer">
          <input type="checkbox" bind:checked={removeFromOldHub} class="rounded border-slate-600 bg-slate-900" />
          <span>Remove agent &amp; migrated stacks from this Hub after successful migration</span>
        </label>
      {/if}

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
    <div>Node Name: <strong class="text-white font-mono">{agent.hostname || '-'}</strong></div>
    <div>IP Address: <strong class="text-white font-mono">{agent.ip_address || '-'}</strong></div>
    <div>Runtime: <strong class="text-white">{agent.runtime_type || '-'}</strong></div>
    <div>Rootless: <strong class="text-white">{agent.rootless ? 'Yes' : 'No'}</strong></div>
    <div>Arch: <strong class="text-white">{agent.os}/{agent.arch}</strong></div>
    <div>Mode: <strong class="text-white">{String(agent.capabilities?.deploy_mode || '-')}</strong></div>
    <div>
      Version: <strong class="text-white">{String(agent.capabilities?.agent_version || '-')}</strong>
      {#if componentUpdate?.update_available}
        <span class="ml-1.5 rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-200">
          Update available (v{componentUpdate.latest_version})
        </span>
      {/if}
    </div>
    <div>Last seen: <span class="text-slate-400">{agent.last_seen_at ? agent.last_seen_at.slice(0, 19).replace('T', ' ') : '-'}</span></div>
    {#if agent.capabilities?.hub_url}
      <div class="col-span-2">
        Upstream URL: <code class="font-mono text-sky-300">{String(agent.capabilities.hub_url)}</code>
      </div>
    {/if}
    {#if agent.proxy_agent_id}
      <div class="col-span-2">
        Routing: <span class="rounded bg-violet-500/15 px-2 py-0.5 text-[11px] text-violet-300">via Proxy {agent.proxy_agent_id}</span>
      </div>
    {/if}
  </div>

  {#if showUpstreamForm}
    <div class="rounded-xl border border-sky-500/35 bg-slate-950 p-3.5 space-y-3 text-xs">
      <div class="flex items-center justify-between gap-2">
        <strong class="text-white">Change Upstream Hub / Proxy</strong>
        <span class="text-[11px] text-slate-400">Auto-rollback after 2 minutes if unreachable</span>
      </div>

      <div class="flex flex-wrap gap-2">
        <button
          type="button"
          onclick={() => {
            upstreamMode = 'hub';
            removeFromOldHub = true;
          }}
          class="rounded-lg border px-2.5 py-1 text-xs font-medium {upstreamMode === 'hub'
            ? 'border-sky-500 bg-sky-500/15 text-sky-300'
            : 'border-slate-700 bg-slate-900 text-slate-400 hover:text-slate-200'}"
        >
          Hub (Direct)
        </button>
        <button
          type="button"
          onclick={() => {
            upstreamMode = 'proxy';
            removeFromOldHub = false;
          }}
          class="rounded-lg border px-2.5 py-1 text-xs font-medium {upstreamMode === 'proxy'
            ? 'border-violet-500 bg-violet-500/15 text-violet-300'
            : 'border-slate-700 bg-slate-900 text-slate-400 hover:text-slate-200'}"
        >
          Proxy Relay
        </button>
      </div>

      {#if upstreamMode === 'proxy' && proxies.length > 0}
        <div>
          <label class="block text-[11px] text-slate-400 mb-1" for="agent-proxy-select-{agent.id}">
            Registered Proxy Quick-Select (optional)
          </label>
          <select
            id="agent-proxy-select-{agent.id}"
            value={selectedProxyId}
            onchange={(e) => applySelectedProxy((e.target as HTMLSelectElement).value)}
            class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-100"
          >
            <option value="">-- Select a known proxy or enter IP manually --</option>
            {#each proxies as px (px.id)}
              <option value={px.id}>
                {px.name} ({px.ip_address || px.hostname || px.id}) · {px.status}
              </option>
            {/each}
          </select>
        </div>
      {/if}

      <div>
        <label class="block text-[11px] text-slate-400 mb-1" for="agent-upstream-target-{agent.id}">
          Target {upstreamMode === 'proxy' ? 'Proxy' : 'Hub'} IP, Host:Port, or URL
        </label>
        <input
          id="agent-upstream-target-{agent.id}"
          bind:value={upstreamTarget}
          placeholder={upstreamMode === 'proxy' ? 'e.g. 192.168.10.5 or 192.168.10.5:8443' : 'e.g. 192.168.10.10 or wss://hub.example.org'}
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
        <label class="block text-[11px] text-slate-400 mb-1" for="agent-upstream-token-{agent.id}">
          Enrollment Token (optional)
        </label>
        <input
          id="agent-upstream-token-{agent.id}"
          bind:value={upstreamToken}
          placeholder="Leave empty to keep existing agent token (same Hub or failover Hub)"
          class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs font-mono text-slate-100 focus:border-sky-500 focus:outline-none"
        />
        <p class="mt-1 text-[11px] text-slate-500">
          Only required when moving to a separate Hub instance with a different database.
        </p>
      </div>

      {#if upstreamMode === 'hub'}
        <label class="inline-flex items-center gap-2 text-[11px] text-slate-300 cursor-pointer">
          <input type="checkbox" bind:checked={removeFromOldHub} class="rounded border-slate-600 bg-slate-900" />
          <span>Remove agent &amp; migrated stacks from this Hub after successful migration</span>
        </label>
      {/if}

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

  {#if interfaces}
    <div class="rounded-lg border border-slate-800 bg-slate-950 p-2.5 space-y-1 text-xs">
      <div class="font-medium text-slate-300">Host Interfaces:</div>
      {#each interfaces as ifc}
        <div class="text-slate-400"><code>{ifc.name}</code> — {(ifc.addresses ?? []).join(', ') || 'no IP'}</div>
      {/each}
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
    {#if agent.status === 'online'}
      <button
        type="button"
        onclick={() => (showUpstreamForm ? (showUpstreamForm = false) : openUpstreamForm())}
        class="rounded-lg border border-violet-500/40 bg-violet-500/10 hover:bg-violet-500/20 px-3 py-1.5 text-xs text-violet-300"
      >
        {showUpstreamForm ? 'Close Hub / Proxy' : 'Change Hub / Proxy'}
      </button>
      <button onclick={loadInterfaces} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-xs text-slate-200">
        Fetch Interfaces
      </button>
      {#if agent.runtime_type !== 'proxy'}
        <button onclick={toggleImagesPanel} class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 hover:bg-emerald-500/20 px-3 py-1.5 text-xs text-emerald-300">
          {showImagesPanel ? 'Hide Images' : 'Images / Push & Upload'}
        </button>
      {/if}
      <button onclick={triggerSelfUpdate} class="rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 px-3 py-1.5 text-xs text-sky-300">
        Self-Update
      </button>
    {/if}
    <button onclick={removeAgent} class="rounded-lg border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-3 py-1.5 text-xs text-rose-300">
      Remove
    </button>
  </div>

  {#if showImagesPanel && agent.status === 'online' && agent.runtime_type !== 'proxy'}
    <div class="rounded-xl border border-slate-800 bg-slate-950 p-3.5 space-y-3 text-xs">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <strong class="text-white">Local Images &amp; Offline Transfer</strong>
        <button
          onclick={checkAgentUpdates}
          disabled={busyAction === 'check'}
          class="rounded border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 px-2.5 py-1 text-sky-300 disabled:opacity-50"
        >
          {busyAction === 'check' ? 'Checking...' : 'Check Updates'}
        </button>
      </div>

      <div class="flex flex-wrap gap-2">
        <input
          bind:value={pushRef}
          placeholder="Push image from Hub (e.g. nginx:alpine)"
          class="flex-1 min-w-44 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-slate-100 font-mono"
        />
        <button
          onclick={() => pushImageToAgent()}
          disabled={busyAction === 'push'}
          class="rounded-lg bg-emerald-500 hover:bg-emerald-400 disabled:opacity-50 px-3 py-1.5 font-semibold text-slate-950"
        >
          {busyAction === 'push' ? 'Pushing...' : 'Push from Hub'}
        </button>
      </div>

      <div class="space-y-1.5 rounded-lg border border-dashed border-slate-700 bg-slate-900/50 p-2.5">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-slate-300">Upload archive (<code>.tar</code>, <code>.tar.gz</code>, <code>.tar.zst</code>):</span>
          <input
            type="file"
            accept=".tar,.gz,.tgz,.zst,.tzst"
            onchange={handleFileSelected}
            class="text-[11px] text-slate-300 file:mr-2 file:rounded file:border-0 file:bg-slate-800 file:px-2.5 file:py-1 file:text-xs file:text-slate-200 hover:file:bg-slate-700"
          />
        </div>
        <div class="text-[11px] text-slate-500 font-mono">
          Tip: docker save &lt;image:tag&gt; | gzip &gt; image.tar.gz
        </div>
        {#if uploadProgress}
          <div class="space-y-1 pt-1">
            <div class="flex items-center justify-between text-[11px] text-sky-300">
              <span>{uploadProgress.filename}: {uploadProgress.pct}%</span>
              <button onclick={() => abortUpload?.()} class="text-rose-300 hover:underline">Cancel</button>
            </div>
            <div class="h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
              <div class="h-full bg-sky-400 transition-all" style="width: {uploadProgress.pct}%"></div>
            </div>
          </div>
        {/if}
      </div>

      {#if images.length === 0}
        <div class="text-slate-400">No local images loaded.</div>
      {:else}
        <div class="space-y-1 max-h-56 overflow-y-auto">
          {#each images as img}
            {@const primaryTag = img.repo_tags?.[0] || img.id.slice(0, 19)}
            {@const upd = img.repo_tags?.[0] ? imageUpdates[img.repo_tags[0]] : undefined}
            <div class="flex flex-wrap items-center justify-between gap-2 border-t border-slate-900 pt-1.5">
              <div class="flex flex-wrap items-center gap-2">
                <span class="font-mono text-slate-200">{primaryTag}</span>
                <span class="text-slate-500">{formatBytes(img.size)}</span>
                {#if upd}
                  {#if upd.error}
                    <span class="rounded bg-rose-500/15 px-1.5 py-0.5 text-[11px] text-rose-300">{upd.error}</span>
                  {:else if upd.update_available}
                    <span class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[11px] text-amber-200">Update available</span>
                  {:else}
                    <span class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[11px] text-emerald-300">up to date</span>
                  {/if}
                {/if}
              </div>
              <div class="flex items-center gap-1.5">
                {#if upd?.update_available && img.repo_tags?.[0]}
                  <button
                    onclick={() => pushImageToAgent(img.repo_tags![0])}
                    disabled={busyAction === 'push'}
                    class="rounded border border-emerald-500/40 bg-emerald-500/15 hover:bg-emerald-500/25 px-2 py-0.5 text-emerald-200"
                  >
                    Push Update
                  </button>
                {/if}
                <button
                  onclick={() => removeImage(img.id)}
                  class="rounded border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-2 py-0.5 text-rose-300"
                >
                  Delete
                </button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </div>
  {/if}
</div>
