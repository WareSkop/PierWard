<script lang="ts">
  import { api, type Agent, type IPAllocation, type NetworkRecord } from '../lib/api';
  import { toast } from '../lib/toast.svelte';

  interface Props {
    agents: Agent[];
    networks: NetworkRecord[];
    onChanged: () => void;
  }

  let { agents, networks, onChanged }: Props = $props();

  let name = $state('');
  let driver = $state<'bridge' | 'macvlan' | 'ipvlan'>('bridge');
  let subnet = $state('172.25.0.0/24');
  let gateway = $state('172.25.0.1');
  let ipRange = $state('172.25.0.10/28');
  let bindingAgentId = $state(agents[0]?.id ?? '');
  let bindingIface = $state('eth0');
  let error = $state('');

  $effect(() => {
    if (error) toast.error(error);
  });
  let allocationsByNet = $state<Record<string, IPAllocation[]>>({});

  async function createNet(e: Event) {
    e.preventDefault();
    error = '';
    try {
      const bindings: Record<string, string> = {};
      if ((driver === 'macvlan' || driver === 'ipvlan') && bindingAgentId && bindingIface.trim()) {
        bindings[bindingAgentId] = bindingIface.trim();
      }
      await api.createNetwork({
        name: name.trim(),
        driver,
        subnet: subnet.trim(),
        gateway: gateway.trim() || undefined,
        ip_range: ipRange.trim() || undefined,
        internal: false,
        agent_bindings: bindings,
      });
      name = '';
      onChanged();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to create network';
    }
  }

  async function loadAllocs(netId: string) {
    const res = await api.listAllocations(netId);
    allocationsByNet = { ...allocationsByNet, [netId]: res.allocations ?? [] };
  }

  async function removeNet(id: string) {
    if (!confirm('Really delete this network?')) return;
    await api.deleteNetwork(id);
    onChanged();
  }
</script>

<div class="space-y-6">
  <form onsubmit={createNet} class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <h2 class="text-base font-semibold text-white">Create Managed Network &amp; IPAM Pool</h2>

    {#if error}
      <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-5 gap-3">
      <div>
        <label for="net-name" class="block text-xs text-slate-300 mb-1">Logical Name</label>
        <input id="net-name" bind:value={name} required placeholder="e.g. apps_internal" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs" />
      </div>
      <div>
        <label for="net-drv" class="block text-xs text-slate-300 mb-1">Driver</label>
        <select id="net-drv" bind:value={driver} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs">
          <option value="bridge">bridge (internal)</option>
          <option value="macvlan">macvlan (LAN IP)</option>
          <option value="ipvlan">ipvlan (LAN IP)</option>
        </select>
      </div>
      <div>
        <label for="net-sub" class="block text-xs text-slate-300 mb-1">Subnet (CIDR)</label>
        <input id="net-sub" bind:value={subnet} required class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs" />
      </div>
      <div>
        <label for="net-gw" class="block text-xs text-slate-300 mb-1">Gateway</label>
        <input id="net-gw" bind:value={gateway} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs" />
      </div>
      <div>
        <label for="net-pool" class="block text-xs text-slate-300 mb-1">IPAM-Pool (CIDR)</label>
        <input id="net-pool" bind:value={ipRange} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs" />
      </div>
    </div>

    {#if driver === 'macvlan' || driver === 'ipvlan'}
      <div class="rounded-xl border border-amber-500/30 bg-amber-500/10 p-3 space-y-2">
        <div class="text-xs text-amber-200">
          <strong>Note:</strong> {driver} requires rootful Docker/Podman and a host interface binding per agent.
        </div>
        <div class="grid grid-cols-1 md:grid-cols-2 gap-2">
          <select bind:value={bindingAgentId} class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs">
            {#each agents as ag}
              <option value={ag.id}>{ag.name} ({ag.rootless ? 'rootless!' : 'rootful'})</option>
            {/each}
          </select>
          <input bind:value={bindingIface} placeholder="Parent interface (e.g. eth0)" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs" />
        </div>
      </div>
    {/if}

    <button type="submit" class="rounded-lg bg-sky-500 hover:bg-sky-400 px-4 py-2 text-xs font-semibold text-slate-950">
      Save Network
    </button>
  </form>

  <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
    {#each networks as net}
      <div class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-3">
        <div class="flex items-center justify-between">
          <div>
            <h3 class="font-semibold text-white">{net.name}</h3>
            <div class="text-xs text-slate-400">{net.driver} · Subnet {net.subnet} {net.ip_range ? `· Pool ${net.ip_range}` : ''}</div>
          </div>
          <button onclick={() => removeNet(net.id)} class="text-xs text-rose-400 hover:text-rose-300">Delete</button>
        </div>

        {#if Object.keys(net.agent_bindings || {}).length > 0}
          <div class="text-xs text-slate-300">
            Bindings:
            {#each Object.entries(net.agent_bindings) as [aid, ifc]}
              <span class="ml-1 rounded bg-slate-800 px-2 py-0.5">{aid}: {ifc}</span>
            {/each}
          </div>
        {/if}

        <button onclick={() => loadAllocs(net.id)} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1 text-xs text-slate-200">
          Show IP Allocations
        </button>

        {#if allocationsByNet[net.id]}
          <div class="rounded-lg border border-slate-800 bg-slate-950 p-2.5 space-y-1 text-xs">
            {#if allocationsByNet[net.id].length === 0}
              <div class="text-slate-500">No IPs assigned.</div>
            {:else}
              {#each allocationsByNet[net.id] as al}
                <div class="flex justify-between">
                  <span><code class="text-sky-300">{al.ipv4_address}</code></span>
                  <span class="text-slate-300">{al.stack_name}/{al.service_name}</span>
                </div>
              {/each}
            {/if}
          </div>
        {/if}
      </div>
    {/each}
  </div>
</div>
