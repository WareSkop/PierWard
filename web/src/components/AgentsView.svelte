<script lang="ts">
  import {
    api,
    type Agent,
    type SystemComponentStatus,
    type SystemUpdatesStatus,
  } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import AgentDetailCard from './AgentDetailCard.svelte';

  interface Props {
    agents: Agent[];
    onChanged: () => void;
  }

  type EnrollMode = 'docker' | 'via_proxy' | 'compose' | 'binary' | 'proxy';

  let { agents, onChanged }: Props = $props();

  let newAgentName = $state('');
  let enrollProxyUrl = $state('');
  let enrollPlatform = $state('');
  let enrollMode = $state<EnrollMode>('docker');
  let enrollDocker = $state('');
  let enrollViaProxy = $state('');
  let enrollCompose = $state('');
  let enrollBinary = $state('');
  let enrollProxy = $state('');
  let enrollExpiry = $state('');
  let copied = $state(false);
  let error = $state('');

  $effect(() => {
    if (error) toast.error(error);
  });
  let sysStatus = $state<SystemUpdatesStatus | null>(null);
  let componentUpdatesById = $derived.by(() => {
    const map: Record<string, SystemComponentStatus> = {};
    for (const p of sysStatus?.proxies ?? []) map[p.id] = p;
    for (const a of sysStatus?.agents ?? []) map[a.id] = a;
    return map;
  });

  async function loadSystemUpdateStatus() {
    try {
      sysStatus = await api.systemUpdatesStatus();
    } catch {
      // optional
    }
  }

  $effect(() => {
    agents.length;
    loadSystemUpdateStatus();
  });

  let activeEnrollText = $derived(
    enrollMode === 'docker'
      ? enrollDocker
      : enrollMode === 'via_proxy'
        ? enrollViaProxy
        : enrollMode === 'compose'
          ? enrollCompose
          : enrollMode === 'binary'
            ? enrollBinary
            : enrollProxy,
  );

  async function generateEnroll() {
    error = '';
    copied = false;
    try {
      const res = await api.createEnrollToken(newAgentName.trim() || 'remote-node', enrollProxyUrl.trim(), enrollPlatform);
      enrollDocker = res.docker_command || res.command;
      enrollViaProxy = res.proxy_docker_command || '';
      enrollCompose = res.compose_yaml || '';
      enrollBinary = res.binary_command || res.command;
      enrollProxy = res.proxy_command || '';
      enrollExpiry = res.expires_at;
      newAgentName = '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to generate token';
    }
  }

  async function copyActiveSnippet() {
    if (!activeEnrollText) return;
    try {
      await navigator.clipboard.writeText(activeEnrollText);
      copied = true;
      setTimeout(() => {
        copied = false;
      }, 2000);
    } catch {
      error = 'Failed to write to clipboard';
    }
  }
</script>

<div class="space-y-6">
  <div class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <h2 class="text-base font-semibold text-white">Connect New Server Agent</h2>
    <p class="text-xs text-slate-400">
      Agents connect outbound to the Hub via WebSocket — no open ports are required on target servers.
    </p>
    <div class="flex flex-wrap gap-2">
      <input
        bind:value={newAgentName}
        placeholder="Agent name (e.g. homeserver-02)"
        class="flex-1 min-w-56 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100"
      />
      <input
        bind:value={enrollProxyUrl}
        placeholder="Optional: Proxy URL (e.g. http://192.168.10.5:8443)"
        class="flex-1 min-w-56 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100 font-mono"
      />
      <select
        bind:value={enrollPlatform}
        aria-label="Target Platform"
        class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100"
      >
        <option value="">Platform: Auto (Host Default)</option>
        <option value="linux/amd64">linux/amd64 (x86_64)</option>
        <option value="linux/arm64">linux/arm64 (ARM64 / aarch64)</option>
        <option value="linux/arm/v7">linux/arm/v7 (ARM 32-bit)</option>
      </select>
      <button onclick={generateEnroll} class="rounded-lg bg-sky-500 hover:bg-sky-400 px-4 py-2 text-xs font-semibold text-slate-950">
        Generate Enrollment Command
      </button>
    </div>

    {#if error}
      <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
    {/if}

    {#if enrollDocker}
      <div class="rounded-xl border border-sky-500/30 bg-slate-950 p-3.5 space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex flex-wrap gap-1.5">
            <button
              onclick={() => {
                enrollMode = 'docker';
                copied = false;
              }}
              class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'docker'
                ? 'bg-sky-500 text-slate-950'
                : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
            >
              Docker Container
            </button>
            <button
              onclick={() => {
                enrollMode = 'via_proxy';
                copied = false;
              }}
              class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'via_proxy'
                ? 'bg-sky-500 text-slate-950'
                : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
            >
              Via Proxy (Air-Gapped)
            </button>
            <button
              onclick={() => {
                enrollMode = 'compose';
                copied = false;
              }}
              class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'compose'
                ? 'bg-sky-500 text-slate-950'
                : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
            >
              Docker Compose
            </button>
            <button
              onclick={() => {
                enrollMode = 'binary';
                copied = false;
              }}
              class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'binary'
                ? 'bg-sky-500 text-slate-950'
                : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
            >
              Native Binary
            </button>
            <button
              onclick={() => {
                enrollMode = 'proxy';
                copied = false;
              }}
              class="rounded-md px-2.5 py-1 text-xs font-medium {enrollMode === 'proxy'
                ? 'bg-sky-500 text-slate-950'
                : 'border border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'}"
            >
              Proxy-Agent (DMZ / Windows)
            </button>
          </div>
          <button
            onclick={copyActiveSnippet}
            class="rounded-md border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-xs text-slate-200"
          >
            {copied ? 'Copied!' : 'Copy'}
          </button>
        </div>

        <div class="text-[11px] text-sky-300">
          One-time enrollment token (valid until {enrollExpiry} — persisted locally in /data after first start):
        </div>
        <pre class="text-xs text-slate-100 overflow-x-auto select-all">{activeEnrollText}</pre>
        {#if enrollMode === 'via_proxy'}
          <div class="text-[11px] text-amber-300/90">
            Note for Docker without a valid TLS certificate on the proxy: add <code>"insecure-registries": ["&lt;proxy-host&gt;:8443"]</code> once in <code>/etc/docker/daemon.json</code> and reload Docker.
          </div>
        {/if}
      </div>
    {/if}
  </div>

  <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
    {#each agents as ag (ag.id)}
      <AgentDetailCard
        agent={ag}
        componentUpdate={componentUpdatesById[ag.id]}
        hasGithubRepo={Boolean(sysStatus?.config?.github_repo)}
        {onChanged}
        onSystemUpdateTriggered={loadSystemUpdateStatus}
      />
    {/each}
  </div>
</div>
