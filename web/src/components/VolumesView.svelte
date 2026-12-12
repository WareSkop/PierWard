<script lang="ts">
  import { api, type Agent, type VolumeInfo } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import VolumeFileBrowser from './VolumeFileBrowser.svelte';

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
        <label
          for="vol-status"
          title="Filter by whether the volume is currently mounted by at least one container."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Usage Status
        </label>
        <select
          id="vol-status"
          bind:value={statusFilter}
          title="Filter by whether the volume is currently mounted by at least one container."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          <option value="all">All ({volumes.length})</option>
          <option value="in_use">In Use ({usedCount})</option>
          <option value="unused">Unused ({unusedCount})</option>
        </select>
      </div>
    </div>

    <form onsubmit={createVolume} class="grid grid-cols-1 md:grid-cols-4 gap-3 pt-2 border-t border-slate-800/80 text-xs">
      <div class="space-y-1">
        <label
          for="vol-new-name"
          title="Name of the new named volume on the selected agent (e.g. shared_media)."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          New Volume Name
        </label>
        <input
          id="vol-new-name"
          bind:value={newName}
          required
          placeholder="e.g. shared_media"
          title="Name of the new named volume on the selected agent (e.g. shared_media)."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
        />
      </div>

      <div class="space-y-1">
        <label
          for="vol-new-driver"
          title="Docker/Podman volume driver (usually 'local')."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Driver
        </label>
        <input
          id="vol-new-driver"
          bind:value={newDriver}
          placeholder="local"
          title="Docker/Podman volume driver (usually 'local')."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
        />
      </div>

      <div class="space-y-1">
        <label
          for="vol-new-opts"
          title="Optional comma-separated driver options as key=value (e.g. type=nfs, o=addr=10.0.0.5,rw, device=:/export)."
          class="block text-[11px] font-medium text-slate-400 cursor-help"
        >
          Driver Options (optional)
        </label>
        <input
          id="vol-new-opts"
          bind:value={newDriverOpts}
          placeholder="key=value, key2=value2"
          title="Optional comma-separated driver options as key=value (e.g. type=nfs, o=addr=10.0.0.5,rw, device=:/export)."
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
        />
      </div>

      <div class="flex items-end">
        <button
          type="submit"
          disabled={!selectedAgentId || creating || !newName.trim()}
          class="w-full rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-50 px-3 py-2 font-semibold text-slate-950"
        >
          {creating ? 'Creating...' : 'Create Volume'}
        </button>
      </div>
    </form>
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
