<script lang="ts">
  import {
    api,
    type Agent,
    type AgentImageUpdateItem,
    type HostInterface,
    type ImageInfo,
    type SystemComponentStatus,
    type SystemUpdatesStatus,
  } from '../lib/api';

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
  let updateMsg = $state('');
  let interfacesByAgent = $state<Record<string, HostInterface[]>>({});
  let openImagePanels = $state<Record<string, boolean>>({});
  let imagesByAgent = $state<Record<string, ImageInfo[]>>({});
  let imageUpdatesByAgent = $state<Record<string, Record<string, AgentImageUpdateItem>>>({});
  let pushRefByAgent = $state<Record<string, string>>({});
  let uploadProgressByAgent = $state<Record<string, { pct: number; filename: string }>>({});
  let abortByAgent: Record<string, () => void> = {};
  let busyAgentAction = $state('');
  let error = $state('');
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

  async function loadInterfaces(agentId: string) {
    try {
      const res = await api.agentInterfaces(agentId);
      interfacesByAgent = { ...interfacesByAgent, [agentId]: res.interfaces ?? [] };
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load interfaces';
    }
  }

  async function removeAgent(id: string) {
    if (!confirm('Really remove this agent?')) return;
    await api.deleteAgent(id);
    onChanged();
  }

  async function triggerSelfUpdate(id: string) {
    error = '';
    updateMsg = '';
    try {
      if (sysStatus?.config?.github_repo) {
        const res = await api.applySystemUpdates({ scope: 'single', target_id: id });
        updateMsg = `System update started for ${id} → v${res.job.target_version} (Job ${res.job.id}).`;
        await loadSystemUpdateStatus();
        onChanged();
        return;
      }
      const res = await api.selfUpdateAgent(id, { target_version: 'latest' });
      updateMsg = `Agent ${id}: ${res.result.status}${res.result.message ? ' — ' + res.result.message : ''}`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Self-update failed';
    }
  }

  async function toggleImagesPanel(agentId: string) {
    const nextOpen = !openImagePanels[agentId];
    openImagePanels = { ...openImagePanels, [agentId]: nextOpen };
    if (nextOpen) {
      await loadAgentImages(agentId);
    }
  }

  async function loadAgentImages(agentId: string) {
    error = '';
    try {
      const res = await api.listAgentImages(agentId);
      imagesByAgent = { ...imagesByAgent, [agentId]: res.images ?? [] };
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load images';
    }
  }

  async function checkAgentUpdates(agentId: string) {
    busyAgentAction = 'check:' + agentId;
    error = '';
    updateMsg = '';
    try {
      const res = await api.checkAgentImageUpdates(agentId);
      const map: Record<string, AgentImageUpdateItem> = {};
      for (const item of res.images ?? []) {
        map[item.repo_tag] = item;
      }
      imageUpdatesByAgent = { ...imageUpdatesByAgent, [agentId]: map };
      await loadAgentImages(agentId);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Update check failed';
    } finally {
      busyAgentAction = '';
    }
  }

  async function pushImageToAgent(agentId: string, refOverride = '') {
    const ref = (refOverride || pushRefByAgent[agentId] || '').trim();
    if (!ref) return;
    busyAgentAction = 'push:' + agentId;
    error = '';
    updateMsg = '';
    try {
      const res = await api.pushAgentImage(agentId, { image_ref: ref });
      const loaded = res.result?.loaded_images ?? [];
      updateMsg = `Image pushed to ${agentId}: ${loaded.join(', ') || ref}`;
      if (!refOverride) {
        pushRefByAgent = { ...pushRefByAgent, [agentId]: '' };
      }
      await loadAgentImages(agentId);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Image push failed';
    } finally {
      busyAgentAction = '';
    }
  }

  async function handleFileSelected(agentId: string, ev: Event) {
    const input = ev.target as HTMLInputElement;
    const file = input.files?.[0];
    if (!file) return;
    error = '';
    updateMsg = '';
    uploadProgressByAgent = { ...uploadProgressByAgent, [agentId]: { pct: 0, filename: file.name } };
    const handle = api.uploadAgentImage(agentId, file, (pct) => {
      uploadProgressByAgent = { ...uploadProgressByAgent, [agentId]: { pct, filename: file.name } };
    });
    abortByAgent[agentId] = handle.abort;
    try {
      const res = await handle.promise;
      updateMsg = `Archive ${file.name} loaded: ${(res.loaded_images ?? []).join(', ') || 'OK'}`;
      await loadAgentImages(agentId);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Image upload failed';
    } finally {
      delete abortByAgent[agentId];
      const next = { ...uploadProgressByAgent };
      delete next[agentId];
      uploadProgressByAgent = next;
      input.value = '';
    }
  }

  async function removeImage(agentId: string, imageId: string) {
    if (!confirm(`Really remove image ${imageId} from agent?`)) return;
    error = '';
    try {
      await api.removeAgentImage(agentId, imageId, false);
      await loadAgentImages(agentId);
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
    {#if updateMsg}
      <div class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-300">{updateMsg}</div>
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
    {#each agents as ag}
      <div class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-3">
        <div class="flex items-center justify-between">
          <div>
            <h3 class="font-semibold text-white">{ag.name}</h3>
            <div class="text-xs text-slate-400 font-mono">{ag.id}</div>
          </div>
          <span class="rounded-full border px-2.5 py-0.5 text-xs {ag.status === 'online'
            ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300'
            : 'border-slate-700 bg-slate-800 text-slate-400'}">
            {ag.status}
          </span>
        </div>

        <div class="grid grid-cols-2 gap-2 text-xs text-slate-300">
          <div>Runtime: <strong class="text-white">{ag.runtime_type || '-'}</strong></div>
          <div>Rootless: <strong class="text-white">{ag.rootless ? 'Yes' : 'No'}</strong></div>
          <div>Arch: <strong class="text-white">{ag.os}/{ag.arch}</strong></div>
          <div>Mode: <strong class="text-white">{String(ag.capabilities?.deploy_mode || '-')}</strong></div>
          <div>
            Version: <strong class="text-white">{String(ag.capabilities?.agent_version || '-')}</strong>
            {#if componentUpdatesById[ag.id]?.update_available}
              <span class="ml-1.5 rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-200">
                Update available (v{componentUpdatesById[ag.id].latest_version})
              </span>
            {/if}
          </div>
          <div>Last seen: <span class="text-slate-400">{ag.last_seen_at ? ag.last_seen_at.slice(0, 19).replace('T', ' ') : '-'}</span></div>
          {#if ag.proxy_agent_id}
            <div class="col-span-2">
              Routing: <span class="rounded bg-violet-500/15 px-2 py-0.5 text-[11px] text-violet-300">via Proxy {ag.proxy_agent_id}</span>
            </div>
          {/if}
        </div>

        {#if interfacesByAgent[ag.id]}
          <div class="rounded-lg border border-slate-800 bg-slate-950 p-2.5 space-y-1 text-xs">
            <div class="font-medium text-slate-300">Host Interfaces:</div>
            {#each interfacesByAgent[ag.id] as ifc}
              <div class="text-slate-400"><code>{ifc.name}</code> — {(ifc.addresses ?? []).join(', ') || 'no IP'}</div>
            {/each}
          </div>
        {/if}

        <div class="flex flex-wrap gap-2 pt-1">
          {#if ag.status === 'online'}
            <button onclick={() => loadInterfaces(ag.id)} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-xs text-slate-200">
              Fetch Interfaces
            </button>
            {#if ag.runtime_type !== 'proxy'}
              <button onclick={() => toggleImagesPanel(ag.id)} class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 hover:bg-emerald-500/20 px-3 py-1.5 text-xs text-emerald-300">
                {openImagePanels[ag.id] ? 'Hide Images' : 'Images / Push & Upload'}
              </button>
            {/if}
            <button onclick={() => triggerSelfUpdate(ag.id)} class="rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 px-3 py-1.5 text-xs text-sky-300">
              Self-Update
            </button>
          {/if}
          <button onclick={() => removeAgent(ag.id)} class="rounded-lg border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-3 py-1.5 text-xs text-rose-300">
            Remove
          </button>
        </div>

        {#if openImagePanels[ag.id] && ag.status === 'online' && ag.runtime_type !== 'proxy'}
          <div class="rounded-xl border border-slate-800 bg-slate-950 p-3.5 space-y-3 text-xs">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <strong class="text-white">Local Images &amp; Offline Transfer</strong>
              <button
                onclick={() => checkAgentUpdates(ag.id)}
                disabled={busyAgentAction === 'check:' + ag.id}
                class="rounded border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 px-2.5 py-1 text-sky-300 disabled:opacity-50"
              >
                {busyAgentAction === 'check:' + ag.id ? 'Checking...' : 'Check Updates'}
              </button>
            </div>

            <div class="flex flex-wrap gap-2">
              <input
                value={pushRefByAgent[ag.id] ?? ''}
                oninput={(e) => (pushRefByAgent = { ...pushRefByAgent, [ag.id]: (e.target as HTMLInputElement).value })}
                placeholder="Push image from Hub (e.g. nginx:alpine)"
                class="flex-1 min-w-44 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-slate-100 font-mono"
              />
              <button
                onclick={() => pushImageToAgent(ag.id)}
                disabled={busyAgentAction === 'push:' + ag.id}
                class="rounded-lg bg-emerald-500 hover:bg-emerald-400 disabled:opacity-50 px-3 py-1.5 font-semibold text-slate-950"
              >
                {busyAgentAction === 'push:' + ag.id ? 'Pushing...' : 'Push from Hub'}
              </button>
            </div>

            <div class="space-y-1.5 rounded-lg border border-dashed border-slate-700 bg-slate-900/50 p-2.5">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="text-slate-300">Upload archive (<code>.tar</code>, <code>.tar.gz</code>, <code>.tar.zst</code>):</span>
                <input
                  type="file"
                  accept=".tar,.gz,.tgz,.zst,.tzst"
                  onchange={(ev) => handleFileSelected(ag.id, ev)}
                  class="text-[11px] text-slate-300 file:mr-2 file:rounded file:border-0 file:bg-slate-800 file:px-2.5 file:py-1 file:text-xs file:text-slate-200 hover:file:bg-slate-700"
                />
              </div>
              <div class="text-[11px] text-slate-500 font-mono">
                Tip: docker save &lt;image:tag&gt; | gzip &gt; image.tar.gz
              </div>
              {#if uploadProgressByAgent[ag.id]}
                <div class="space-y-1 pt-1">
                  <div class="flex items-center justify-between text-[11px] text-sky-300">
                    <span>{uploadProgressByAgent[ag.id].filename}: {uploadProgressByAgent[ag.id].pct}%</span>
                    <button onclick={() => abortByAgent[ag.id]?.()} class="text-rose-300 hover:underline">Cancel</button>
                  </div>
                  <div class="h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
                    <div class="h-full bg-sky-400 transition-all" style="width: {uploadProgressByAgent[ag.id].pct}%"></div>
                  </div>
                </div>
              {/if}
            </div>

            {#if (imagesByAgent[ag.id] ?? []).length === 0}
              <div class="text-slate-400">No local images loaded.</div>
            {:else}
              <div class="space-y-1 max-h-56 overflow-y-auto">
                {#each imagesByAgent[ag.id] as img}
                  {@const primaryTag = img.repo_tags?.[0] || img.id.slice(0, 19)}
                  {@const upd = img.repo_tags?.[0] ? imageUpdatesByAgent[ag.id]?.[img.repo_tags[0]] : undefined}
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
                          onclick={() => pushImageToAgent(ag.id, img.repo_tags![0])}
                          disabled={busyAgentAction === 'push:' + ag.id}
                          class="rounded border border-emerald-500/40 bg-emerald-500/15 hover:bg-emerald-500/25 px-2 py-0.5 text-emerald-200"
                        >
                          Push Update
                        </button>
                      {/if}
                      <button
                        onclick={() => removeImage(ag.id, img.id)}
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
    {/each}
  </div>
</div>
