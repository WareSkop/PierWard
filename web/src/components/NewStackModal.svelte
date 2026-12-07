<script lang="ts">
  import { api, type Agent, type NetworkRecord, type Stack } from '../lib/api';

  interface Props {
    agents: Agent[];
    networks: NetworkRecord[];
    onClose: () => void;
    onCreated: (stack: Stack) => void;
  }

  let { agents, networks, onClose, onCreated }: Props = $props();

  let tab = $state<'yaml' | 'wizard' | 'converter'>('yaml');
  let name = $state('');
  let agentId = $state(agents[0]?.id ?? '');
  let composeYAML = $state(`services:\n  app:\n    image: nginx:alpine\n    ports:\n      - "8080:80"\n    restart: unless-stopped\n`);
  let envPlaintext = $state('');

  // Wizard fields
  let svcName = $state('app');
  let image = $state('nginx:alpine');
  let portMap = $state('8080:80');
  let volumeMap = $state('./data:/data');
  let envLines = $state('TZ=Europe/Berlin');
  let selectedNetworkId = $state('');
  let staticIP = $state('');

  // Converter fields
  let dockerRunCmd = $state('docker run -d --name whoami -p 8081:80 --restart unless-stopped traefik/whoami');

  let error = $state('');
  let busy = $state(false);

  function buildWizardYAML() {
    const lines = [
      'services:',
      `  ${svcName || 'app'}:`,
      `    image: ${image || 'nginx:alpine'}`,
      '    restart: unless-stopped',
    ];
    if (portMap.trim()) {
      lines.push('    ports:');
      for (const p of portMap.split(',').map((s) => s.trim()).filter(Boolean)) {
        lines.push(`      - "${p}"`);
      }
    }
    if (volumeMap.trim()) {
      lines.push('    volumes:');
      for (const v of volumeMap.split(',').map((s) => s.trim()).filter(Boolean)) {
        lines.push(`      - "${v}"`);
      }
    }
    if (envLines.trim()) {
      lines.push('    environment:');
      for (const e of envLines.split('\n').map((s) => s.trim()).filter(Boolean)) {
        lines.push(`      - "${e}"`);
      }
    }
    return lines.join('\n') + '\n';
  }

  async function convertCmd() {
    error = '';
    busy = true;
    try {
      const res = await api.convertDockerRun(dockerRunCmd);
      composeYAML = res.compose_yaml;
      tab = 'yaml';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Konvertierung fehlgeschlagen';
    } finally {
      busy = false;
    }
  }

  async function submit() {
    error = '';
    busy = true;
    try {
      const finalYAML = tab === 'wizard' ? buildWizardYAML() : composeYAML;
      const allocations =
        selectedNetworkId
          ? [{ network_id: selectedNetworkId, service_name: svcName || 'app', ipv4_address: staticIP.trim() || undefined }]
          : undefined;
      const res = await api.createStack({
        name: name.trim(),
        agent_id: agentId,
        compose_yaml: finalYAML,
        env_plaintext: envPlaintext,
        allocations,
      });
      onCreated(res.stack);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Erstellen fehlgeschlagen';
    } finally {
      busy = false;
    }
  }
</script>

<div class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4">
  <div class="w-full max-w-3xl rounded-2xl border border-slate-800 bg-slate-900 shadow-2xl overflow-hidden">
    <div class="flex items-center justify-between border-b border-slate-800 px-6 py-4">
      <h2 class="text-lg font-semibold text-white">Neuen Stack anlegen</h2>
      <button onclick={onClose} class="text-slate-400 hover:text-white text-sm">Schließen</button>
    </div>

    <div class="p-6 space-y-4 max-h-[82vh] overflow-y-auto">
      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label for="st-name" class="block text-xs font-medium text-slate-300 mb-1">Stack-Name</label>
          <input
            id="st-name"
            bind:value={name}
            placeholder="z. B. caddy"
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100"
          />
        </div>
        <div>
          <label for="st-agent" class="block text-xs font-medium text-slate-300 mb-1">Ziel-Agent</label>
          <select
            id="st-agent"
            bind:value={agentId}
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100"
          >
            {#each agents as ag}
              <option value={ag.id}>{ag.name} ({ag.runtime_type || 'pending'} · {ag.status})</option>
            {/each}
          </select>
        </div>
      </div>

      <div class="flex gap-2 border-b border-slate-800 pb-2">
        <button
          onclick={() => (tab = 'yaml')}
          class="px-3 py-1.5 rounded-lg text-xs font-medium {tab === 'yaml' ? 'bg-sky-500 text-slate-950' : 'bg-slate-800 text-slate-300'}"
        >
          YAML-Editor
        </button>
        <button
          onclick={() => (tab = 'wizard')}
          class="px-3 py-1.5 rounded-lg text-xs font-medium {tab === 'wizard' ? 'bg-sky-500 text-slate-950' : 'bg-slate-800 text-slate-300'}"
        >
          Formular-Assistent
        </button>
        <button
          onclick={() => (tab = 'converter')}
          class="px-3 py-1.5 rounded-lg text-xs font-medium {tab === 'converter' ? 'bg-sky-500 text-slate-950' : 'bg-slate-800 text-slate-300'}"
        >
          docker run → Compose
        </button>
      </div>

      {#if error}
        <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
      {/if}

      {#if tab === 'yaml'}
        <div class="space-y-3">
          <div>
            <label for="yaml-ed" class="block text-xs font-medium text-slate-300 mb-1">compose.yaml</label>
            <textarea
              id="yaml-ed"
              rows="10"
              bind:value={composeYAML}
              class="w-full rounded-lg border border-slate-700 bg-slate-950 p-3 text-xs text-sky-100 focus:border-sky-500 focus:outline-none"
            ></textarea>
          </div>
          <div>
            <label for="env-ed" class="block text-xs font-medium text-slate-300 mb-1">.env (optional)</label>
            <textarea
              id="env-ed"
              rows="3"
              bind:value={envPlaintext}
              placeholder="KEY=VALUE"
              class="w-full rounded-lg border border-slate-700 bg-slate-950 p-3 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
            ></textarea>
          </div>
        </div>
      {:else if tab === 'wizard'}
        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div>
            <label for="w-svc" class="block text-xs text-slate-300 mb-1">Service-Name</label>
            <input id="w-svc" bind:value={svcName} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm" />
          </div>
          <div>
            <label for="w-img" class="block text-xs text-slate-300 mb-1">Image</label>
            <input id="w-img" bind:value={image} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm" />
          </div>
          <div>
            <label for="w-ports" class="block text-xs text-slate-300 mb-1">Ports (kommagetrennt)</label>
            <input id="w-ports" bind:value={portMap} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm" />
          </div>
          <div>
            <label for="w-vols" class="block text-xs text-slate-300 mb-1">Volumes (kommagetrennt)</label>
            <input id="w-vols" bind:value={volumeMap} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm" />
          </div>
          <div class="md:col-span-2">
            <label for="w-env" class="block text-xs text-slate-300 mb-1">Umgebungsvariablen (eine pro Zeile)</label>
            <textarea id="w-env" rows="2" bind:value={envLines} class="w-full rounded-lg border border-slate-700 bg-slate-950 p-2 text-xs"></textarea>
          </div>
        </div>
      {:else}
        <div class="space-y-3">
          <label for="dr-cmd" class="block text-xs text-slate-300">docker run / podman run Befehl einfügen</label>
          <textarea id="dr-cmd" rows="4" bind:value={dockerRunCmd} class="w-full rounded-lg border border-slate-700 bg-slate-950 p-3 text-xs"></textarea>
          <button
            onclick={convertCmd}
            disabled={busy}
            class="rounded-lg bg-slate-800 hover:bg-slate-700 px-3 py-2 text-xs font-medium text-sky-300 border border-slate-700"
          >
            In compose.yaml umwandeln
          </button>
        </div>
      {/if}

      {#if networks.length > 0 && tab !== 'converter'}
        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
          <div class="text-xs font-medium text-slate-300">Optionale IPAM-Netzwerkzuweisung (erzeugt compose.pierward.yaml)</div>
          <div class="grid grid-cols-1 md:grid-cols-3 gap-2">
            <select bind:value={selectedNetworkId} class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs">
              <option value="">Kein verwaltetes Netz</option>
              {#each networks as n}
                <option value={n.id}>{n.name} ({n.driver} · {n.subnet})</option>
              {/each}
            </select>
            <input bind:value={svcName} placeholder="Service-Name (z. B. app)" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs" />
            <input bind:value={staticIP} placeholder="IP (leer = automatisch)" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs" />
          </div>
        </div>
      {/if}
    </div>

    <div class="flex justify-end gap-2 border-t border-slate-800 px-6 py-4 bg-slate-950/40">
      <button onclick={onClose} class="rounded-lg border border-slate-700 px-4 py-2 text-xs text-slate-300 hover:bg-slate-800">Abbrechen</button>
      <button
        onclick={submit}
        disabled={busy || !name.trim() || !agentId}
        class="rounded-lg bg-sky-500 px-4 py-2 text-xs font-semibold text-slate-950 hover:bg-sky-400 disabled:opacity-50"
      >
        {busy ? 'Speichere...' : 'Stack anlegen'}
      </button>
    </div>
  </div>
</div>
