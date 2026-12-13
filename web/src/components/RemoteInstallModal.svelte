<script lang="ts">
  import { api, type Agent, type RemoteInstallResponse } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import Icon from './Icon.svelte';

  interface Props {
    proxies?: Agent[];
    initialProxyId?: string;
    onClose: () => void;
    onInstalled?: () => void | Promise<void>;
  }

  let { proxies = [], initialProxyId = '', onClose, onInstalled }: Props = $props();

  let host = $state('');
  let port = $state(22);
  let username = $state('root');
  let authMethod = $state<'password' | 'key'>('password');
  let password = $state('');
  let privateKey = $state('');
  let privateKeyPassphrase = $state('');
  let useSudo = $state(false);
  let agentName = $state('');
  let stacksDir = $state('/opt/pierward/stacks');
  let replaceExisting = $state(false);

  let selectedProxyId = $state('');
  let proxyUrlOverride = $state('');

  function isLoopbackHost(h: string): boolean {
    const lower = h.trim().toLowerCase().replace(/^\[|\]$/g, '');
    return lower === '' || lower === 'localhost' || lower === '127.0.0.1' || lower === '::1';
  }

  function defaultDirectHubUrl(): string {
    if (typeof window === 'undefined' || !window.location?.host) return '';
    if (isLoopbackHost(window.location.hostname)) return '';
    const scheme = window.location.protocol === 'https:' ? 'wss' : 'ws';
    return `${scheme}://${window.location.host}/api/v1/agent/ws`;
  }

  let hubUrlOverride = $state(defaultDirectHubUrl());
  let browserIsLoopback = $derived(
    typeof window !== 'undefined' && isLoopbackHost(window.location?.hostname ?? ''),
  );

  let installing = $state(false);
  let error = $state('');
  let installResult = $state<RemoteInstallResponse | null>(null);

  let onlineProxies = $derived(proxies.filter((p) => p.status === 'online'));

  function defaultProxyUrlFor(proxyId: string): string {
    const px = proxies.find((p) => p.id === proxyId);
    if (!px) return '';
    const listenAddr = String(px.capabilities?.listen_addr || ':8443').trim();
    const portMatch = listenAddr.match(/:(\d+)$/);
    const pPort = portMatch ? portMatch[1] : '8443';
    let ip = '';
    if (listenAddr && !listenAddr.startsWith(':')) {
      const hostPart = listenAddr.replace(/:(\d+)$/, '').replace(/^\[|\]$/g, '').trim();
      if (hostPart && hostPart !== '0.0.0.0' && hostPart !== '::' && !isLoopbackHost(hostPart)) {
        ip = hostPart;
      }
    }
    if (!ip) {
      ip = (px.ip_address || px.hostname || '').trim();
    }
    if (!ip) return '';
    const scheme = px.capabilities?.tls_enabled ? 'wss' : 'ws';
    return `${scheme}://${ip}:${pPort}/api/v1/agent/ws`;
  }

  $effect(() => {
    if (initialProxyId) {
      selectedProxyId = initialProxyId;
      proxyUrlOverride = defaultProxyUrlFor(initialProxyId);
    }
  });

  function handleProxyChange(nextId: string) {
    selectedProxyId = nextId;
    proxyUrlOverride = nextId ? defaultProxyUrlFor(nextId) : '';
  }

  async function submitInstall() {
    error = '';
    installResult = null;
    const trimmedHost = host.trim();
    if (!trimmedHost) {
      error = 'Target IP address or hostname is required';
      return;
    }
    if (!username.trim()) {
      error = 'SSH username is required';
      return;
    }
    if (authMethod === 'password' && !password) {
      error = 'SSH password is required';
      return;
    }
    if (authMethod === 'key' && !privateKey.trim()) {
      error = 'SSH private key is required';
      return;
    }

    installing = true;
    try {
      const res = await api.remoteInstallAgent({
        host: trimmedHost,
        port: Number(port) || 22,
        username: username.trim(),
        auth_method: authMethod,
        password: authMethod === 'password' ? password : (useSudo && password ? password : undefined),
        private_key: authMethod === 'key' ? privateKey : undefined,
        private_key_passphrase: authMethod === 'key' && privateKeyPassphrase ? privateKeyPassphrase : undefined,
        use_sudo: useSudo,
        agent_name: agentName.trim() || undefined,
        stacks_dir: stacksDir.trim() || '/opt/pierward/stacks',
        replace_existing: replaceExisting,
        hub_url: !selectedProxyId && hubUrlOverride.trim() ? hubUrlOverride.trim() : undefined,
        proxy_id: selectedProxyId || undefined,
        proxy_url: selectedProxyId && proxyUrlOverride.trim() ? proxyUrlOverride.trim() : undefined,
      });
      installResult = res;
      if (res.result.connected) {
        toast.success(`Agent ${res.result.agent_name} installed and connected from ${res.result.target_host}`);
      } else {
        toast.error(
          `Container started on ${res.result.target_host}, but agent did not register in Hub — inspect logs below`,
        );
      }
      await onInstalled?.();
      setTimeout(() => {
        void onInstalled?.();
      }, 3000);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Remote installation failed';
      toast.error(error);
    } finally {
      installing = false;
    }
  }
</script>

<div role="dialog" aria-modal="true" aria-label="Remote Install Agent" class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-xs p-4">
  <div class="w-full max-w-2xl rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl max-h-[90vh] overflow-y-auto">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-white">Remote Install Agent over SSH</h2>
        <p class="text-xs text-slate-400">
          Connects via SSH, streams the platform-matched <code class="font-mono">pierward-agent</code> image directly from the Hub/Proxy into Docker (no target internet required), and enrolls it automatically.
        </p>
      </div>
      <button
        type="button"
        onclick={onClose}
        aria-label="Close modal"
        class="rounded-lg p-1.5 text-slate-400 hover:text-white hover:bg-slate-800"
      >
        <Icon name="x" size={16} />
      </button>
    </div>

    {#if error}
      <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
    {/if}

    {#if installResult}
      {#if installResult.result.connected}
        <div class="rounded-xl border border-emerald-500/40 bg-emerald-500/10 p-3.5 space-y-2 text-xs text-emerald-200">
          <div class="font-semibold text-emerald-300">
            Installed &amp; connected {installResult.result.agent_name} ({installResult.result.agent_id}) on {installResult.result.target_host} (linux/{installResult.result.arch})
          </div>
          <div class="text-[11px] text-emerald-200/80">
            Upstream URL: <code class="font-mono">{installResult.hub_url}</code>
          </div>
          <ul class="list-disc pl-4 space-y-0.5 text-[11px] font-mono text-emerald-100/90">
            {#each installResult.result.steps as step}
              <li>{step}</li>
            {/each}
          </ul>
        </div>
      {:else}
        <div class="rounded-xl border border-amber-500/50 bg-amber-500/10 p-3.5 space-y-2 text-xs text-amber-200">
          <div class="font-semibold text-amber-300">
            Container started on {installResult.result.target_host}, but agent did not appear in Hub
          </div>
          <div class="text-[11px] text-amber-200/90 space-y-0.5">
            <div>
              Upstream URL used: <code class="font-mono">{installResult.hub_url}</code>
            </div>
            {#if installResult.result.container_status}
              <div>
                Container status: <code class="font-mono">{installResult.result.container_status}</code>
              </div>
            {/if}
          </div>
          <ul class="list-disc pl-4 space-y-0.5 text-[11px] font-mono text-amber-100/90">
            {#each installResult.result.steps as step}
              <li>{step}</li>
            {/each}
          </ul>
          {#if installResult.result.container_logs}
            <div class="space-y-1 pt-1">
              <div class="text-[11px] font-semibold text-amber-300">Container Logs (pierward-agent)</div>
              <pre class="max-h-48 overflow-auto rounded-lg border border-amber-500/30 bg-slate-950/90 p-2.5 font-mono text-[11px] text-slate-200 whitespace-pre-wrap break-all">{installResult.result.container_logs}</pre>
            </div>
          {/if}
          <div class="text-[11px] text-amber-200/80">
            Verify that <code class="font-mono">{installResult.hub_url}</code> is reachable from <code class="font-mono">{installResult.result.target_host}</code> (firewall/IP/port), then enable <strong>Replace existing pierward-agent container</strong> and retry.
          </div>
        </div>
      {/if}
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
      <div class="space-y-1 md:col-span-2">
        <label for="ri-host" class="block text-[11px] font-medium text-slate-400">Target IP Address or Hostname</label>
        <input
          id="ri-host"
          bind:value={host}
          placeholder="e.g. 192.168.1.91"
          disabled={installing}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-slate-100"
        />
      </div>
      <div class="space-y-1">
        <label for="ri-port" class="block text-[11px] font-medium text-slate-400">SSH Port</label>
        <input
          id="ri-port"
          type="number"
          min="1"
          max="65535"
          bind:value={port}
          disabled={installing}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-slate-100"
        />
      </div>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
      <div class="space-y-1">
        <label for="ri-user" class="block text-[11px] font-medium text-slate-400">SSH Username</label>
        <input
          id="ri-user"
          bind:value={username}
          placeholder="root"
          disabled={installing}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-slate-100"
        />
      </div>
      <div class="space-y-1">
        <label for="ri-auth" class="block text-[11px] font-medium text-slate-400">Authentication</label>
        <select
          id="ri-auth"
          bind:value={authMethod}
          disabled={installing}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          <option value="password">Password</option>
          <option value="key">SSH Private Key</option>
        </select>
      </div>
    </div>

    {#if authMethod === 'password'}
      <div class="space-y-1 text-xs">
        <label for="ri-pass" class="block text-[11px] font-medium text-slate-400">SSH Password</label>
        <input
          id="ri-pass"
          type="password"
          bind:value={password}
          placeholder="Password (used only for this installation, never stored)"
          disabled={installing}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        />
      </div>
    {:else}
      <div class="space-y-2 text-xs">
        <div class="space-y-1">
          <label for="ri-key" class="block text-[11px] font-medium text-slate-400">SSH Private Key (PEM / OpenSSH)</label>
          <textarea
            id="ri-key"
            rows="4"
            bind:value={privateKey}
            placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
            disabled={installing}
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-[11px] text-slate-100"
          ></textarea>
        </div>
        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div class="space-y-1">
            <label for="ri-key-pass" class="block text-[11px] font-medium text-slate-400">Key Passphrase (optional)</label>
            <input
              id="ri-key-pass"
              type="password"
              bind:value={privateKeyPassphrase}
              placeholder="Leave empty if unencrypted"
              disabled={installing}
              class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
            />
          </div>
          {#if useSudo}
            <div class="space-y-1">
              <label for="ri-sudo-pass" class="block text-[11px] font-medium text-slate-400">Sudo Password (optional)</label>
              <input
                id="ri-sudo-pass"
                type="password"
                bind:value={password}
                placeholder="Leave empty for passwordless sudo"
                disabled={installing}
                class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
              />
            </div>
          {/if}
        </div>
      </div>
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
      <div class="space-y-1">
        <label for="ri-install-via" class="block text-[11px] font-medium text-slate-400">Install &amp; Connect Via</label>
        <select
          id="ri-install-via"
          value={selectedProxyId}
          onchange={(e) => handleProxyChange((e.target as HTMLSelectElement).value)}
          disabled={installing}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        >
          <option value="">Direct from Hub</option>
          {#each onlineProxies as px (px.id)}
            <option value={px.id}>Proxy: {px.name} ({px.ip_address || px.hostname || px.id})</option>
          {/each}
        </select>
      </div>
      {#if selectedProxyId}
        <div class="space-y-1">
          <label for="ri-proxy-url" class="block text-[11px] font-medium text-slate-400">Proxy Upstream URL (seen by target)</label>
          <input
            id="ri-proxy-url"
            bind:value={proxyUrlOverride}
            placeholder="ws://192.168.10.5:8443/api/v1/agent/ws"
            disabled={installing}
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-slate-100"
          />
        </div>
      {:else}
        <div class="space-y-1">
          <label for="ri-hub-url" class="block text-[11px] font-medium text-slate-400">Hub Upstream URL (seen by target)</label>
          <input
            id="ri-hub-url"
            bind:value={hubUrlOverride}
            placeholder="Auto-detect (e.g. ws://192.168.1.49:8090/api/v1/agent/ws)"
            disabled={installing}
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-slate-100"
          />
          {#if browserIsLoopback && !hubUrlOverride.trim()}
            <div class="text-[10px] text-amber-300/90">
              Opened via localhost — Hub will auto-detect its LAN IP toward the target, or enter the Hub IP/URL explicitly.
            </div>
          {/if}
        </div>
      {/if}
    </div>

    <div class="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
      <div class="space-y-1">
        <label for="ri-agent-name" class="block text-[11px] font-medium text-slate-400">Agent Name (optional)</label>
        <input
          id="ri-agent-name"
          bind:value={agentName}
          placeholder="Defaults to target hostname"
          disabled={installing}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
        />
      </div>
      <div class="space-y-1">
        <label for="ri-stacks-dir" class="block text-[11px] font-medium text-slate-400">Stacks Directory</label>
        <input
          id="ri-stacks-dir"
          bind:value={stacksDir}
          placeholder="/opt/pierward/stacks"
          disabled={installing}
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-slate-100"
        />
      </div>
    </div>

    <div class="flex flex-wrap items-center gap-4 text-xs text-slate-300">
      <label class="inline-flex items-center gap-2 cursor-pointer">
        <input type="checkbox" bind:checked={useSudo} disabled={installing} class="rounded border-slate-600 bg-slate-950" />
        <span>Use <code class="font-mono">sudo</code> for Docker commands</span>
      </label>
      <label class="inline-flex items-center gap-2 cursor-pointer">
        <input type="checkbox" bind:checked={replaceExisting} disabled={installing} class="rounded border-slate-600 bg-slate-950" />
        <span>Replace existing <code class="font-mono">pierward-agent</code> container</span>
      </label>
    </div>

    <div class="flex items-center justify-end gap-2 pt-2 border-t border-slate-800">
      <button
        type="button"
        onclick={onClose}
        disabled={installing}
        class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3.5 py-2 text-xs text-slate-300"
      >
        Close
      </button>
      <button
        type="button"
        onclick={submitInstall}
        disabled={installing || !host.trim()}
        class="rounded-lg bg-emerald-500 hover:bg-emerald-400 disabled:opacity-40 px-4 py-2 text-xs font-semibold text-slate-950"
      >
        {installing ? 'Installing Agent...' : 'Install Agent via SSH'}
      </button>
    </div>
  </div>
</div>
