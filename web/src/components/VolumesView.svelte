<script lang="ts">
  import { api, type Agent, type VolumeInfo } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import VolumeFileBrowser from './VolumeFileBrowser.svelte';
  import Icon from './Icon.svelte';

  interface Props {
    agents: Agent[];
    initialAgentId?: string;
    initialVolumeName?: string;
    initialReturnStack?: { id: string; name: string } | null;
    onInitialConsumed?: () => void;
    onBackToStack?: (stackId: string) => void;
  }

  let {
    agents,
    initialAgentId = '',
    initialVolumeName = '',
    initialReturnStack = null,
    onInitialConsumed,
    onBackToStack,
  }: Props = $props();

  let onlineAgents = $derived(agents.filter((a) => a.status === 'online' && a.runtime_type !== 'proxy'));
  let selectedAgentId = $state('');
  let browsingVolume = $state('');
  let returnStack = $state<{ id: string; name: string } | null>(null);
  let volumes = $state<VolumeInfo[]>([]);
  let loading = $state(false);
  let pruning = $state(false);
  let creating = $state(false);
  let deletingName = $state('');
  let search = $state('');
  let statusFilter = $state<'all' | 'in_use' | 'unused'>('all');
  let error = $state('');
  let notice = $state('');

  // Create form
  let showCreateModal = $state(false);
  let newName = $state('');
  let newDriver = $state('local');
  let newDriverOpts = $state('');

  $effect(() => {
    if (initialAgentId && initialVolumeName) {
      selectedAgentId = initialAgentId;
      browsingVolume = initialVolumeName;
      returnStack = initialReturnStack ?? null;
      onInitialConsumed?.();
    } else if (!selectedAgentId && onlineAgents.length > 0) {
      selectedAgentId = onlineAgents[0].id;
    }
  });

  $effect(() => {
    if (selectedAgentId) {
      void loadVolumes();
    } else {
      volumes = [];
    }
  });

  $effect(() => {
    if (error) toast.error(error);
  });

  $effect(() => {
    if (notice) toast.success(notice);
  });

  let filteredVolumes = $derived(
    volumes.filter((v) => {
      if (statusFilter === 'in_use' && !v.in_use) return false;
      if (statusFilter === 'unused' && v.in_use) return false;
      const q = search.trim().toLowerCase();
      if (!q) return true;
      return (
        v.name.toLowerCase().includes(q) ||
        (v.stack ?? '').toLowerCase().includes(q) ||
        v.mountpoint.toLowerCase().includes(q) ||
        (v.containers ?? []).some((c) => c.toLowerCase().includes(q))
      );
    }),
  );

  let usedCount = $derived(volumes.filter((v) => v.in_use).length);
  let unusedCount = $derived(volumes.length - usedCount);

  async function loadVolumes() {
    if (!selectedAgentId) return;
    loading = true;
    error = '';
    try {
      const res = await api.listAgentVolumes(selectedAgentId);
      volumes = res.volumes ?? [];
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load volumes';
    } finally {
      loading = false;
    }
  }

  function parseDriverOpts(raw: string): Record<string, string> {
    const out: Record<string, string> = {};
    for (const part of raw.split(/[\n,]/)) {
      const trimmed = part.trim();
      if (!trimmed) continue;
      const eq = trimmed.indexOf('=');
      if (eq <= 0) continue;
      out[trimmed.slice(0, eq).trim()] = trimmed.slice(eq + 1).trim();
    }
    return out;
  }

  async function createVolume(e: Event) {
    e.preventDefault();
    if (!selectedAgentId || !newName.trim()) return;
    creating = true;
    error = '';
    notice = '';
    try {
      const driverOpts = parseDriverOpts(newDriverOpts);
      await api.createAgentVolume(selectedAgentId, {
        name: newName.trim(),
        driver: newDriver.trim() || 'local',
        driver_opts: Object.keys(driverOpts).length > 0 ? driverOpts : undefined,
      });
      notice = `Volume "${newName.trim()}" created.`;
      newName = '';
      newDriverOpts = '';
      showCreateModal = false;
      await loadVolumes();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to create volume';
    } finally {
      creating = false;
    }
  }

  async function removeVolume(vol: VolumeInfo, force = false) {
    if (!selectedAgentId) return;
    const msg = vol.in_use
      ? `Volume "${vol.name}" is currently attached to ${vol.containers?.join(', ') || 'a container'}. Force delete anyway?`
      : `Delete unused volume "${vol.name}"? All data inside this volume will be permanently lost.`;
    if (!confirm(msg)) return;
    deletingName = vol.name;
    error = '';
    notice = '';
    try {
      await api.deleteAgentVolume(selectedAgentId, vol.name, force || vol.in_use);
      notice = `Volume "${vol.name}" deleted.`;
      await loadVolumes();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to delete volume';
    } finally {
      deletingName = '';
    }
  }

  async function pruneUnused() {
    if (!selectedAgentId) return;
    if (!confirm(`Prune all ${unusedCount} unused volume(s) on this agent? All data in unused volumes will be permanently lost.`)) {
      return;
    }
    pruning = true;
    error = '';
    notice = '';
    try {
      const res = await api.pruneAgentVolumes(selectedAgentId);
      const count = res.result?.volumes_deleted?.length ?? 0;
      const mb = ((res.result?.space_reclaimed ?? 0) / (1024 * 1024)).toFixed(1);
      notice = `Pruned ${count} unused volume(s), reclaimed ${mb} MB.`;
      await loadVolumes();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to prune volumes';
    } finally {
      pruning = false;
    }
  }
</script>

<div class="space-y-6">
{#if browsingVolume && selectedAgentId}
  <VolumeFileBrowser
    agentId={selectedAgentId}
    agentName={agents.find((a) => a.id === selectedAgentId)?.name || selectedAgentId}
    volumeName={browsingVolume}
    backLabel={returnStack ? `← Back to Stack (${returnStack.name})` : '← Back to Volumes'}
    onBack={() => {
      browsingVolume = '';
      if (returnStack && onBackToStack) {
        const id = returnStack.id;
        returnStack = null;
        onBackToStack(id);
      }
    }}
  />
{:else}
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-white">Docker / Podman Volumes (per Agent)</h2>
        <p class="text-xs text-slate-400">
          Inspect named volumes, see which stack or container uses them, create external volumes, or prune unused volumes.
        </p>
      </div>
      <div class="flex flex-wrap items-center gap-2 text-xs">
        <button
          type="button"
          onclick={() => (showCreateModal = true)}
          disabled={!selectedAgentId}
          class="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-50 px-3 py-2 font-semibold text-slate-950"
        >
          <Icon name="plus" size={14} />
          <span>New Volume</span>
        </button>
        <button
          onclick={loadVolumes}
          disabled={!selectedAgentId || loading}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 disabled:opacity-50 px-3 py-2 text-slate-200"
        >
          {loading ? 'Refreshing...' : 'Refresh'}
        </button>
        <button
          onclick={pruneUnused}
          disabled={!selectedAgentId || pruning || unusedCount === 0}
          title="Removes all volumes on the selected agent that are not attached to any container."
          class="rounded-lg border border-rose-500/40 bg-rose-500/15 hover:bg-rose-500/25 disabled:opacity-50 px-3 py-2 font-semibold text-rose-200"
        >
          {pruning ? 'Pruning...' : `Prune Unused (${unusedCount})`}
        </button>
      </div>
    </div>

    {#if error}
      <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
    {/if}
    {#if notice}
      <div class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-300">{notice}</div>
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-4 gap-3 text-xs">
      <div class="space-y-1">
        <label
          for="vol-agent"
          title="Select the online host/agent whose Docker or Podman volumes you want to manage."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Agent
        </label>
        <select
          id="vol-agent"
          bind:value={selectedAgentId}
          title="Select the online host/agent whose Docker or Podman volumes you want to manage."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          {#if onlineAgents.length === 0}
            <option value="">No online runtime agents</option>
          {:else}
            {#each onlineAgents as ag}
              <option value={ag.id}>{ag.name} ({ag.runtime_type})</option>
            {/each}
          {/if}
        </select>
      </div>

      <div class="space-y-1 md:col-span-2">
        <label
          for="vol-search"
          title="Filter volumes by name, stack, container name, or host mountpoint path."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Search
        </label>
        <input
          id="vol-search"
          bind:value={search}
          placeholder="Filter by volume name, stack, container, or mountpoint..."
          title="Filter volumes by name, stack, container name, or host mountpoint path."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        />
      </div>

      <div class="space-y-1">
        <span
          title="Filter by whether the volume is currently mounted by at least one container."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Usage Status
        </span>
        <div class="grid grid-cols-3 gap-1 rounded-lg border border-slate-700 bg-slate-950 p-1 text-[11px] font-medium">
          <button
            type="button"
            onclick={() => (statusFilter = 'all')}
            class="rounded-md px-2 py-1 transition {statusFilter === 'all'
              ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
              : 'text-slate-400 hover:text-slate-200'}"
          >
            All ({volumes.length})
          </button>
          <button
            type="button"
            onclick={() => (statusFilter = 'in_use')}
            class="rounded-md px-2 py-1 transition {statusFilter === 'in_use'
              ? 'bg-emerald-500/20 text-emerald-300 border border-emerald-500/40'
              : 'text-slate-400 hover:text-slate-200'}"
          >
            In Use ({usedCount})
          </button>
          <button
            type="button"
            onclick={() => (statusFilter = 'unused')}
            class="rounded-md px-2 py-1 transition {statusFilter === 'unused'
              ? 'bg-amber-500/20 text-amber-300 border border-amber-500/40'
              : 'text-slate-400 hover:text-slate-200'}"
          >
            Unused ({unusedCount})
          </button>
        </div>
      </div>
    </div>
  </section>

  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-3">
    <div class="flex items-center justify-between text-xs">
      <h3 class="font-semibold text-white">Volumes ({filteredVolumes.length})</h3>
    </div>

    {#if !selectedAgentId}
      <p class="text-xs text-slate-400">No online runtime agent selected.</p>
    {:else if loading && volumes.length === 0}
      <p class="text-xs text-slate-400">Loading volumes...</p>
    {:else if filteredVolumes.length === 0}
      <p class="text-xs text-slate-400">No volumes match the current filter.</p>
    {:else}
      <div class="space-y-2">
        {#each filteredVolumes as vol}
          <div class="rounded-xl border border-slate-800 bg-slate-950 px-4 py-3 text-xs flex flex-wrap items-center justify-between gap-3">
            <div class="space-y-1 min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <strong class="text-white font-mono">{vol.name}</strong>
                <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[11px] text-slate-300">{vol.driver}</span>
                {#if vol.in_use}
                  <span class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[11px] font-semibold text-emerald-300">In Use</span>
                {:else}
                  <span class="rounded bg-amber-500/15 px-1.5 py-0.5 text-[11px] font-semibold text-amber-200">Unused</span>
                {/if}
                {#if vol.stack}
                  <span class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[11px] text-sky-300">Stack: {vol.stack}</span>
                {/if}
              </div>
              <div class="font-mono text-[11px] text-slate-400 break-all">{vol.mountpoint}</div>
              {#if vol.containers?.length}
                <div class="text-[11px] text-slate-300">
                  Containers: <span class="font-mono text-slate-200">{vol.containers.join(', ')}</span>
                </div>
              {/if}
            </div>
            <div class="flex items-center gap-2">
              {#if vol.created_at}
                <span class="text-[11px] text-slate-500 hidden sm:inline">{vol.created_at.slice(0, 19).replace('T', ' ')}</span>
              {/if}
              <button
                onclick={() => {
                  returnStack = null;
                  browsingVolume = vol.name;
                }}
                class="rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 px-2.5 py-1 text-sky-200 font-medium"
              >
                Open Files
              </button>
              <button
                onclick={() => removeVolume(vol, false)}
                disabled={deletingName === vol.name}
                class="rounded-lg border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 disabled:opacity-50 px-2.5 py-1 text-rose-300"
              >
                {deletingName === vol.name ? 'Deleting...' : 'Delete'}
              </button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>
{/if}
</div>

{#if showCreateModal}
  <div role="dialog" aria-modal="true" aria-label="Create Volume" class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-xs p-4">
    <form onsubmit={createVolume} class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl text-xs">
      <div class="flex items-center justify-between">
        <h2 class="text-base font-semibold text-white">Create Named Volume</h2>
        <button
          type="button"
          onclick={() => (showCreateModal = false)}
          aria-label="Close modal"
          class="rounded-lg p-1.5 text-slate-400 hover:text-white hover:bg-slate-800"
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="space-y-3">
        <div class="space-y-1">
          <label for="vol-new-name" class="block text-[11px] font-medium text-slate-400">Volume Name</label>
          <input
            id="vol-new-name"
            bind:value={newName}
            required
            placeholder="e.g. shared_media"
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
          />
        </div>

        <div class="space-y-1">
          <label for="vol-new-driver" class="block text-[11px] font-medium text-slate-400">Driver</label>
          <input
            id="vol-new-driver"
            bind:value={newDriver}
            placeholder="local"
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
          />
        </div>

        <div class="space-y-1">
          <label for="vol-new-opts" class="block text-[11px] font-medium text-slate-400">Driver Options (optional)</label>
          <input
            id="vol-new-opts"
            bind:value={newDriverOpts}
            placeholder="key=value, key2=value2"
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
          />
        </div>
      </div>

      <div class="flex justify-end gap-2 pt-2">
        <button
          type="button"
          onclick={() => (showCreateModal = false)}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-4 py-2 text-slate-200"
        >
          Cancel
        </button>
        <button
          type="submit"
          disabled={!selectedAgentId || creating || !newName.trim()}
          class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-50 px-4 py-2 font-semibold text-slate-950"
        >
          {creating ? 'Creating...' : 'Create Volume'}
        </button>
      </div>
    </form>
  </div>
{/if}
