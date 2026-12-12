<script lang="ts">
  import { onMount } from 'svelte';
  import { api, type NotificationChannel, type RegistryRecord } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import GitSecretsView from './GitSecretsView.svelte';
  import Icon from './Icon.svelte';

  interface Props {
    initialTab?: 'git' | 'registries' | 'notifications';
    onRecovered?: () => void;
  }

  let { initialTab = 'git', onRecovered }: Props = $props();

  let tab = $state<'git' | 'registries' | 'notifications'>(initialTab);

  // OCI Registries state
  let registries = $state<RegistryRecord[]>([]);
  let regName = $state('');
  let regHost = $state('');
  let regUser = $state('');
  let regSecret = $state('');
  let regPlainHTTP = $state(false);
  let regSkipTLS = $state(false);
  let testingRegId = $state('');

  // Notification Channels state
  let channels = $state<NotificationChannel[]>([]);
  let chName = $state('');
  let chType = $state<'webhook' | 'ntfy' | 'discord'>('ntfy');
  let chEndpoint = $state('');
  let chSecret = $state('');
  let testingChId = $state('');

  async function loadRegistries() {
    try {
      const res = await api.listRegistries();
      registries = res.registries ?? [];
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'Failed to load OCI registries');
    }
  }

  async function saveRegistry(e: Event) {
    e.preventDefault();
    if (!regName.trim() || !regHost.trim()) return;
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
      toast.success('OCI registry saved');
      await loadRegistries();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'Failed to save registry');
    }
  }

  async function testRegistry(id: string) {
    testingRegId = id;
    try {
      const res = await api.testRegistry(id);
      if (res.ok) toast.success(res.message || 'Registry connection OK');
      else toast.error(res.message || 'Registry test failed');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'Registry test failed');
    } finally {
      testingRegId = '';
    }
  }

  async function deleteRegistry(id: string) {
    if (!confirm('Remove this OCI registry?')) return;
    try {
      await api.deleteRegistry(id);
      await loadRegistries();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'Failed to remove registry');
    }
  }

  async function loadChannels() {
    try {
      const res = await api.listNotificationChannels();
      channels = res.channels ?? [];
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'Failed to load notification channels');
    }
  }

  async function saveChannel(e: Event) {
    e.preventDefault();
    if (!chName.trim() || !chEndpoint.trim()) return;
    try {
      await api.createNotificationChannel({
        name: chName.trim(),
        type: chType,
        endpoint: chEndpoint.trim(),
        secret: chSecret.trim() || undefined,
      });
      chName = '';
      chEndpoint = '';
      chSecret = '';
      toast.success('Notification channel added');
      await loadChannels();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'Failed to create notification channel');
    }
  }

  async function testChannel(id: string) {
    testingChId = id;
    try {
      await api.testNotificationChannel(id);
      toast.success('Test notification sent');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'Test notification failed');
    } finally {
      testingChId = '';
    }
  }

  async function deleteChannel(id: string) {
    if (!confirm('Delete this notification channel?')) return;
    try {
      await api.deleteNotificationChannel(id);
      await loadChannels();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'Failed to delete channel');
    }
  }

  onMount(() => {
    loadRegistries();
    loadChannels();
  });
</script>

<div class="space-y-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h1 class="text-xl font-semibold text-white tracking-tight">Settings</h1>
      <p class="text-xs text-slate-400">
        Manage Git synchronization, age encryption keys, OCI registry credentials, and alert channels.
      </p>
    </div>

    <div class="flex flex-wrap gap-1 rounded-xl border border-slate-800 bg-slate-900 p-1 text-xs">
      <button
        type="button"
        onclick={() => (tab = 'git')}
        class="inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 font-medium transition {tab === 'git'
          ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
          : 'text-slate-400 hover:text-white'}"
      >
        <Icon name="git-branch" size={13} />
        <span>Git &amp; Secrets</span>
      </button>
      <button
        type="button"
        onclick={() => (tab = 'registries')}
        class="inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 font-medium transition {tab === 'registries'
          ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
          : 'text-slate-400 hover:text-white'}"
      >
        <Icon name="box" size={13} />
        <span>OCI Registries ({registries.length})</span>
      </button>
      <button
        type="button"
        onclick={() => (tab = 'notifications')}
        class="inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 font-medium transition {tab === 'notifications'
          ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
          : 'text-slate-400 hover:text-white'}"
      >
        <Icon name="bell" size={13} />
        <span>Notifications ({channels.length})</span>
      </button>
    </div>
  </div>

  {#if tab === 'git'}
    <GitSecretsView {onRecovered} />
  {:else if tab === 'registries'}
    <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
      <div>
        <h2 class="text-base font-semibold text-white">OCI Registries (Hub Access)</h2>
        <p class="text-xs text-slate-400">
          Credentials for private/internal registries are encrypted with <code>age</code> in the Hub and used for digest checks and <code>hub_push</code>.
        </p>
      </div>

      <form onsubmit={saveRegistry} class="space-y-3">
        <div class="grid grid-cols-1 md:grid-cols-5 gap-2.5 text-xs">
          <input bind:value={regName} required placeholder="Name (e.g. harbor)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
          <input bind:value={regHost} required placeholder="Host (e.g. ghcr.io, registry.lan:5000)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
          <input bind:value={regUser} placeholder="Username (optional)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
          <input type="password" bind:value={regSecret} placeholder="Password / Token (optional)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
          <button type="submit" class="rounded-lg bg-sky-500 hover:bg-sky-400 px-3 py-2 font-semibold text-slate-950">
            Add Registry
          </button>
        </div>

        <div class="flex flex-wrap gap-4 text-xs text-slate-300">
          <label class="flex items-center gap-1.5"><input type="checkbox" bind:checked={regPlainHTTP} /> Plain HTTP (no TLS)</label>
          <label class="flex items-center gap-1.5"><input type="checkbox" bind:checked={regSkipTLS} /> Allow self-signed TLS certificates</label>
        </div>
      </form>

      {#if registries.length === 0}
        <p class="text-xs text-slate-400">No custom OCI registries configured.</p>
      {:else}
        <div class="space-y-1.5">
          {#each registries as reg (reg.id)}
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
                  type="button"
                  onclick={() => testRegistry(reg.id)}
                  disabled={testingRegId === reg.id}
                  class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200 disabled:opacity-50"
                >
                  {testingRegId === reg.id ? 'Testing...' : 'Test'}
                </button>
                <button
                  type="button"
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
  {:else}
    <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
      <div>
        <h2 class="text-base font-semibold text-white">Notification Channels</h2>
        <p class="text-xs text-slate-400">
          Receive alerts for failed backups, offline agents, healthcheck rollbacks, and system updates.
        </p>
      </div>

      <form onsubmit={saveChannel} class="grid grid-cols-1 md:grid-cols-5 gap-2.5 text-xs">
        <input bind:value={chName} required placeholder="Name (e.g. Ops Discord)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        <select bind:value={chType} class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
          <option value="ntfy">ntfy</option>
          <option value="discord">Discord Webhook</option>
          <option value="webhook">Generic Webhook</option>
        </select>
        <input bind:value={chEndpoint} required placeholder="https://ntfy.sh/pierward-alerts" class="md:col-span-2 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
        <div class="flex gap-2">
          <input type="password" bind:value={chSecret} placeholder="Secret (opt)" class="min-w-0 flex-1 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
          <button type="submit" class="rounded-lg bg-sky-500 hover:bg-sky-400 px-3 py-2 font-semibold text-slate-950 shrink-0">
            Add
          </button>
        </div>
      </form>

      {#if channels.length === 0}
        <p class="text-xs text-slate-400">No notification channels configured yet.</p>
      {:else}
        <div class="space-y-1.5">
          {#each channels as ch (ch.id)}
            <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
              <div class="flex flex-wrap items-center gap-2 min-w-0">
                <strong class="text-white">{ch.name}</strong>
                <span class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] uppercase text-sky-300">{ch.type}</span>
                <span class="font-mono text-slate-400 truncate max-w-md">{ch.endpoint}</span>
                {#if ch.has_credentials}
                  <span class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] text-emerald-300">Secret saved</span>
                {/if}
              </div>
              <div class="flex gap-1.5">
                <button
                  type="button"
                  onclick={() => testChannel(ch.id)}
                  disabled={testingChId === ch.id}
                  class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200 disabled:opacity-50"
                >
                  {testingChId === ch.id ? 'Sending...' : 'Send Test'}
                </button>
                <button
                  type="button"
                  onclick={() => deleteChannel(ch.id)}
                  class="rounded border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-2.5 py-1 text-rose-300"
                >
                  Delete
                </button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </section>
  {/if}
</div>
