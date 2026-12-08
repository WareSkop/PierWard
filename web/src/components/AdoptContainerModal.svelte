<script lang="ts">
  import { api, type AdoptPreviewResult, type Stack, type UnmanagedContainer } from '../lib/api';

  interface Props {
    agentId: string;
    agentName: string;
    containers: UnmanagedContainer[];
    initialStackName?: string;
    onClose: () => void;
    onAdopted: (stack: Stack) => void;
  }

  let { agentId, agentName, containers, initialStackName = '', onClose, onAdopted }: Props = $props();

  let loading = $state(true);
  let busy = $state(false);
  let error = $state('');
  let preview = $state<AdoptPreviewResult | null>(null);

  let stackName = $state(initialStackName);
  let composeYAML = $state('');
  let envPlaintext = $state('');
  let activeTab = $state<'compose' | 'env'>('compose');
  let showImageDefaults = $state(false);

  let stopOld = $state(true);
  let removeOld = $state(false);
  let deployAfter = $state(true);

  const containsSelf = $derived(containers.some((c) => c.is_pierward_self));

  $effect(() => {
    let cancelled = false;
    loading = true;
    error = '';
    api
      .adoptPreview(
        agentId,
        containers.map((c) => c.id),
        initialStackName,
      )
      .then((res) => {
        if (cancelled) return;
        preview = res.preview;
        stackName = res.preview.stack_name || initialStackName;
        composeYAML = res.preview.compose_yaml;
        envPlaintext = res.preview.env_plaintext ?? '';
      })
      .catch((err) => {
        if (cancelled) return;
        error = err instanceof Error ? err.message : 'Vorschau konnte nicht geladen werden';
      })
      .finally(() => {
        if (!cancelled) loading = false;
      });

    return () => {
      cancelled = true;
    };
  });

  function severityStyle(sev: string): string {
    if (sev === 'critical') return 'border-rose-500/40 bg-rose-500/10 text-rose-200';
    if (sev === 'warning') return 'border-amber-500/40 bg-amber-500/10 text-amber-200';
    return 'border-sky-500/30 bg-sky-500/10 text-sky-200';
  }

  async function submitAdopt() {
    if (!stackName.trim() || !composeYAML.trim()) {
      error = 'Stack-Name und compose.yaml dürfen nicht leer sein.';
      return;
    }
    busy = true;
    error = '';
    try {
      const res = await api.adoptApply(agentId, {
        stack_name: stackName.trim(),
        container_ids: containers.map((c) => c.id),
        compose_yaml: composeYAML,
        env_plaintext: envPlaintext,
        stop_old: stopOld && !containsSelf,
        remove_old: stopOld && removeOld && !containsSelf,
        deploy: deployAfter,
      });
      onAdopted(res.stack);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Migration fehlgeschlagen';
    } finally {
      busy = false;
    }
  }
</script>

<div class="fixed inset-0 z-50 flex items-center justify-center bg-black/75 backdrop-blur-sm p-4">
  <div class="w-full max-w-4xl max-h-[92vh] flex flex-col rounded-2xl border border-slate-800 bg-slate-900 shadow-2xl">
    <div class="flex items-center justify-between border-b border-slate-800 px-5 py-4">
      <div>
        <h2 class="text-base font-semibold text-white">Container in PierWard-Stack migrieren</h2>
        <p class="text-xs text-slate-400 mt-0.5">
          Agent: <span class="text-slate-200">{agentName}</span> · {containers.length} Container ausgewählt
        </p>
      </div>
      <button onclick={onClose} class="rounded-lg px-2 py-1 text-slate-400 hover:text-white hover:bg-slate-800 text-sm">✕</button>
    </div>

    <div class="flex-1 overflow-y-auto p-5 space-y-4 text-xs">
      {#if error}
        <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-3.5 py-2.5 text-rose-200">{error}</div>
      {/if}

      {#if containsSelf}
        <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-3.5 py-2.5 text-rose-200">
          Hinweis: Einer der ausgewählten Container ist PierWard selbst. Stoppen/Cutover im laufenden Betrieb ist deaktiviert.
        </div>
      {/if}

      {#if loading}
        <div class="py-12 text-center text-slate-400">Inspiziere Container und generiere Compose-Konfiguration...</div>
      {:else if preview}
        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div>
            <label for="adopt-stack-name" class="block font-medium text-slate-300 mb-1">Ziel-Stack-Name (Verzeichnis in STACKS_DIR)</label>
            <input
              id="adopt-stack-name"
              bind:value={stackName}
              class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
            />
          </div>
          <div>
            <div class="block font-medium text-slate-300 mb-1">Ausgewählte Container</div>
            <div class="flex flex-wrap gap-1.5 pt-1">
              {#each containers as c}
                <span class="rounded-full border border-slate-700 bg-slate-950 px-2.5 py-1 text-[11px] text-slate-200">
                  {c.name} <span class="text-slate-500">({c.image})</span>
                </span>
              {/each}
            </div>
          </div>
        </div>

        <!-- .env Path Detection & Runtime Env -->
        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
          <div class="font-semibold text-slate-200 uppercase tracking-wider text-[11px]">.env-Erkennung &amp; übernommene Umgebungsvariablen</div>

          {#each preview.env_file_hints ?? [] as hint}
            <div class="rounded-lg border px-3 py-2 {hint.status === 'detected'
              ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-200'
              : hint.status === 'probable'
                ? 'border-amber-500/30 bg-amber-500/10 text-amber-200'
                : 'border-slate-700 bg-slate-900 text-slate-300'}">
              <div class="font-medium">
                {#if hint.status === 'detected'}
                  ✓ .env-Pfad erkannt: <code class="font-mono text-emerald-100">{hint.path}</code>
                {:else if hint.status === 'probable'}
                  ~ Vermuteter .env-Pfad: <code class="font-mono text-amber-100">{hint.path}</code>
                {:else}
                  ? .env-Dateipfad unbekannt (Container wurde ohne Compose-env_file-Label gestartet)
                {/if}
              </div>
              <div class="mt-0.5 text-[11px] opacity-90">{hint.explanation}</div>
            </div>
          {/each}

          <div class="space-y-1.5">
            <div class="text-slate-300 font-medium">
              Aus dem Container extrahierte Variablen ({preview.extracted_env?.length ?? 0} — automatisch in .env übernommen):
            </div>
            {#if (preview.extracted_env?.length ?? 0) === 0}
              <div class="text-slate-500 italic">Keine benutzerspezifischen Umgebungsvariablen außerhalb der Image-Defaults gefunden.</div>
            {:else}
              <div class="max-h-32 overflow-y-auto rounded-lg border border-slate-800 bg-slate-900/70 p-2 font-mono text-[11px] space-y-0.5">
                {#each preview.extracted_env ?? [] as ev}
                  <div class="truncate">
                    <span class="text-slate-500">[{ev.service}]</span>
                    <span class="text-sky-300">{ev.key}</span>=<span class="text-slate-200">{ev.value}</span>
                  </div>
                {/each}
              </div>
            {/if}
          </div>

          {#if (preview.image_default_env?.length ?? 0) > 0}
            <div>
              <button
                type="button"
                onclick={() => (showImageDefaults = !showImageDefaults)}
                class="text-sky-400 hover:text-sky-300 text-[11px] font-medium"
              >
                {showImageDefaults ? '▾' : '▸'} Image-Standardvariablen ({preview.image_default_env?.length}) als Referenz anzeigen
              </button>
              {#if showImageDefaults}
                <div class="mt-1.5 max-h-32 overflow-y-auto rounded-lg border border-slate-800 bg-slate-900/50 p-2 font-mono text-[11px] space-y-0.5 text-slate-400">
                  {#each preview.image_default_env ?? [] as iv}
                    <div class="truncate">[{iv.service}] {iv.key}={iv.value || '(leer — ggf. konfigurierbar)'}</div>
                  {/each}
                </div>
              {/if}
            </div>
          {/if}

          {#if (preview.resolved_hints?.length ?? 0) > 0}
            <div class="space-y-1">
              <div class="text-slate-300 font-medium">Aufgelöste Laufzeitwerte (falls vorher über .env-Platzhalter gesetzt):</div>
              <div class="space-y-1">
                {#each preview.resolved_hints ?? [] as rh}
                  <div class="rounded-lg border border-slate-800 bg-slate-900/50 px-2.5 py-1.5 text-[11px] text-slate-300">
                    <span class="font-medium text-slate-200">{rh.title}:</span> {rh.description}
                  </div>
                {/each}
              </div>
            </div>
          {/if}
        </div>

        <!-- Non-migratable checklist & portability warnings -->
        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
          <div class="font-semibold text-slate-200 uppercase tracking-wider text-[11px]">
            Was nicht automatisch übernommen werden kann &amp; manuelle Hinweise
          </div>
          <div class="space-y-1.5">
            {#each preview.manual_checklist ?? [] as item}
              <div class="rounded-lg border px-3 py-2 {severityStyle(item.severity)}">
                <div class="font-medium">{item.title}</div>
                <div class="text-[11px] opacity-90 mt-0.5">{item.description}</div>
              </div>
            {/each}
            {#each preview.portability_warnings ?? [] as pw}
              <div class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-amber-200">
                <div class="font-medium">Portabilitäts-Hinweis ({pw.code})</div>
                <div class="text-[11px] opacity-90 mt-0.5">{pw.message}</div>
              </div>
            {/each}
          </div>
        </div>

        <!-- Compose & .env Editor -->
        <div class="space-y-2">
          <div class="flex items-center gap-2 border-b border-slate-800 pb-2">
            <button
              type="button"
              onclick={() => (activeTab = 'compose')}
              class="rounded-lg px-3 py-1.5 font-medium {activeTab === 'compose' ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40' : 'text-slate-400 hover:text-slate-200'}"
            >
              compose.yaml (bearbeitbar)
            </button>
            <button
              type="button"
              onclick={() => (activeTab = 'env')}
              class="rounded-lg px-3 py-1.5 font-medium {activeTab === 'env' ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40' : 'text-slate-400 hover:text-slate-200'}"
            >
              .env / Secrets (wird mit age verschlüsselt)
            </button>
          </div>
          {#if activeTab === 'compose'}
            <textarea
              bind:value={composeYAML}
              rows="12"
              spellcheck="false"
              class="w-full rounded-xl border border-slate-800 bg-slate-950 p-3 font-mono text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
            ></textarea>
          {:else}
            <textarea
              bind:value={envPlaintext}
              rows="10"
              spellcheck="false"
              placeholder="KEY=VALUE"
              class="w-full rounded-xl border border-slate-800 bg-slate-950 p-3 font-mono text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
            ></textarea>
          {/if}
        </div>

        <!-- Cutover options -->
        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
          <div class="font-semibold text-slate-200 uppercase tracking-wider text-[11px]">Umschalt-Optionen (Cutover)</div>
          <label class="flex items-center gap-2 text-slate-200 cursor-pointer">
            <input type="checkbox" bind:checked={stopOld} disabled={containsSelf} class="rounded border-slate-700 bg-slate-900" />
            <span>Alt-Container stoppen &amp; als Backup umbenennen (automatischer Rollback bei Deploy-Fehler)</span>
          </label>
          <label class="flex items-center gap-2 text-slate-300 cursor-pointer">
            <input type="checkbox" bind:checked={removeOld} disabled={!stopOld || containsSelf} class="rounded border-slate-700 bg-slate-900" />
            <span>Alt-Container nach erfolgreichem Deploy endgültig entfernen</span>
          </label>
          <label class="flex items-center gap-2 text-slate-200 cursor-pointer">
            <input type="checkbox" bind:checked={deployAfter} disabled={containsSelf} class="rounded border-slate-700 bg-slate-900" />
            <span>Stack direkt im STACKS_DIR deployen</span>
          </label>
        </div>
      {/if}
    </div>

    <div class="flex items-center justify-end gap-2 border-t border-slate-800 px-5 py-3.5">
      <button onclick={onClose} disabled={busy} class="rounded-lg border border-slate-700 px-4 py-2 text-xs text-slate-300 hover:bg-slate-800">
        Abbrechen
      </button>
      <button
        onclick={submitAdopt}
        disabled={loading || busy || !preview}
        class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-40 px-4 py-2 text-xs font-semibold text-slate-950"
      >
        {busy ? 'Migriere...' : deployAfter && !containsSelf ? 'Stack übernehmen & deployen' : 'Als Entwurf speichern'}
      </button>
    </div>
  </div>
</div>
