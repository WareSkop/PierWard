<script lang="ts">
  import { api, type GitCommit, type GitConfig, type KeyStatus } from '../lib/api';

  interface Props {
    onRecovered: () => Promise<void> | void;
  }

  let { onRecovered }: Props = $props();

  let loading = $state(true);
  let error = $state('');
  let notice = $state('');

  // age keys
  let keyStatus = $state<KeyStatus>({ has_public_key: false, has_private_key: false, persisted: false });
  let generatedPrivateKey = $state('');
  let copiedKey = $state(false);
  let importPrivateKey = $state('');
  let importPersist = $state(true);

  // Git config & sync
  let gitCfg = $state<GitConfig>({
    remote_url: '',
    branch: 'main',
    auth_type: 'none',
    https_username: '',
    has_credentials: false,
    auto_push: true,
    status: 'unconfigured',
  });
  let patInput = $state('');
  let sshKeyInput = $state('');

  // History, diff, rollback
  let commits = $state<GitCommit[]>([]);
  let stackFilter = $state('');
  let selectedDiffSHA = $state('');
  let selectedDiff = $state('');
  let rollbackStackName = $state('');

  // 1-Key-Recovery
  let recURL = $state('');
  let recBranch = $state('main');
  let recAuthType = $state<'none' | 'https_pat' | 'ssh_key'>('none');
  let recUser = $state('');
  let recPAT = $state('');
  let recSSHKey = $state('');
  let recAgeKey = $state('');
  let recPersist = $state(true);

  async function loadAll() {
    loading = true;
    error = '';
    try {
      const [kRes, gRes, hRes] = await Promise.all([
        api.secretsKeyStatus(),
        api.gitConfig(),
        api.gitHistory(stackFilter.trim(), 30),
      ]);
      keyStatus = kRes.status;
      gitCfg = gRes.config;
      commits = hRes.commits ?? [];
    } catch (err) {
      error = err instanceof Error ? err.message : 'Git/Secrets-Status konnte nicht geladen werden';
    } finally {
      loading = false;
    }
  }

  async function handleGenerateKey() {
    error = '';
    notice = '';
    copiedKey = false;
    try {
      const res = await api.generateAgeKey(true);
      keyStatus = res.status;
      generatedPrivateKey = res.private_key;
      notice = 'Neues age-Schlüsselpaar erzeugt. Bitte Private Key jetzt sicher im Passwortmanager ablegen!';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Schlüssel konnte nicht erzeugt werden';
    }
  }

  async function copyPrivateKey() {
    if (!generatedPrivateKey) return;
    await navigator.clipboard.writeText(generatedPrivateKey);
    copiedKey = true;
    setTimeout(() => {
      copiedKey = false;
    }, 2000);
  }

  async function handleImportKey() {
    error = '';
    notice = '';
    try {
      const res = await api.importAgeKey({
        private_key: importPrivateKey.trim(),
        persist: importPersist,
      });
      keyStatus = res.status;
      importPrivateKey = '';
      notice = 'age-Schlüssel erfolgreich importiert/entsperrt.';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Schlüsselimport fehlgeschlagen';
    }
  }

  async function handleSaveGit() {
    error = '';
    notice = '';
    try {
      const res = await api.saveGitConfig({
        remote_url: gitCfg.remote_url.trim(),
        branch: gitCfg.branch.trim() || 'main',
        auth_type: gitCfg.auth_type,
        https_username: gitCfg.https_username?.trim(),
        https_pat: patInput,
        ssh_private_key: sshKeyInput,
        auto_push: gitCfg.auto_push,
      });
      gitCfg = res.config;
      patInput = '';
      sshKeyInput = '';
      notice = res.sync_warning ? `Gespeichert (Sync-Hinweis: ${res.sync_warning})` : 'Git-Konfiguration gespeichert und synchronisiert.';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Git-Konfiguration fehlgeschlagen';
    }
  }

  async function handleSyncNow() {
    error = '';
    notice = '';
    try {
      const res = await api.gitSync();
      gitCfg = res.config;
      notice = 'Git-Repository synchronisiert.';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Git-Sync fehlgeschlagen';
      await loadAll();
    }
  }

  async function showDiff(sha: string) {
    error = '';
    try {
      const res = await api.gitDiff(sha);
      selectedDiffSHA = res.sha;
      selectedDiff = res.diff;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Diff konnte nicht geladen werden';
    }
  }

  async function handleRollback(sha: string) {
    const stack = rollbackStackName.trim() || stackFilter.trim();
    if (!stack) {
      error = 'Bitte zuerst einen Stack-Namen für das Rollback angeben.';
      return;
    }
    if (!confirm(`Stack "${stack}" auf Commit ${sha.slice(0, 7)} zurücksetzen?`)) return;
    error = '';
    notice = '';
    try {
      const res = await api.gitRollback(stack, sha);
      notice = `Rollback für "${stack}" als Vorwärts-Commit ${res.commit_sha.slice(0, 7)} übernommen.`;
      await onRecovered();
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Rollback fehlgeschlagen';
    }
  }

  async function handleRecover() {
    error = '';
    notice = '';
    try {
      const res = await api.recoverFromGit({
        git_url: recURL.trim(),
        branch: recBranch.trim() || 'main',
        auth_type: recAuthType,
        https_username: recUser.trim(),
        https_pat: recPAT,
        ssh_private_key: recSSHKey,
        age_private_key: recAgeKey.trim(),
        persist_key: recPersist,
      });
      recAgeKey = '';
      recPAT = '';
      recSSHKey = '';
      notice = `1-Key-Recovery abgeschlossen: ${res.recovered_stacks} Stack(s), ${res.recovered_networks} Netzwerk(e), ${res.recovered_agents} Agent(s) wiederhergestellt.`;
      await onRecovered();
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Wiederherstellung fehlgeschlagen';
    }
  }

  $effect(() => {
    loadAll();
  });
</script>

<div class="space-y-6">
  {#if error}
    <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-300">{error}</div>
  {/if}
  {#if notice}
    <div class="rounded-xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-xs text-emerald-300">{notice}</div>
  {/if}

  <!-- 1. age-Schlüsselverwaltung -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-white">age-Verschlüsselung (Secrets)</h2>
        <p class="text-xs text-slate-400">
          Stack-<code>.env</code>-Dateien werden mit <code>filippo.io/age</code> verschlüsselt, bevor sie in SQLite oder als <code>.env.age</code> im Git landen.
        </p>
      </div>
      <div class="flex items-center gap-2 text-xs">
        <span class="rounded-full border px-2.5 py-0.5 {keyStatus.has_public_key ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300' : 'border-amber-500/40 bg-amber-500/15 text-amber-300'}">
          Public Key: {keyStatus.has_public_key ? 'Aktiv' : 'Fehlt'}
        </span>
        <span class="rounded-full border px-2.5 py-0.5 {keyStatus.has_private_key ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300' : 'border-slate-700 bg-slate-800 text-slate-300'}">
          Private Key: {keyStatus.has_private_key ? (keyStatus.persisted ? 'Entsperrt (0600)' : 'RAM') : 'Gesperrt'}
        </span>
      </div>
    </div>

    {#if keyStatus.public_key}
      <div class="rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs text-slate-300 font-mono break-all">
        Public Key: {keyStatus.public_key}
      </div>
    {/if}

    <div class="flex flex-wrap items-center gap-2">
      <button onclick={handleGenerateKey} class="rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-2 text-xs font-semibold text-slate-950">
        Neues age-Schlüsselpaar erzeugen
      </button>
    </div>

    {#if generatedPrivateKey}
      <div class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3.5 space-y-2">
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs font-semibold text-amber-200">Einmaliger Private Key (niemals im Git speichern — jetzt sichern!):</span>
          <button onclick={copyPrivateKey} class="rounded border border-amber-400/40 px-2.5 py-1 text-xs text-amber-100 hover:bg-amber-500/20">
            {copiedKey ? 'Kopiert!' : 'Kopieren'}
          </button>
        </div>
        <pre class="text-xs text-amber-100 overflow-x-auto select-all">{generatedPrivateKey}</pre>
      </div>
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-[1fr_auto_auto] gap-2 items-center pt-2 border-t border-slate-800">
      <input
        type="password"
        bind:value={importPrivateKey}
        placeholder="AGE-SECRET-KEY-1... zum Entsperren/Importieren einfügen"
        class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-slate-100 font-mono"
      />
      <label class="flex items-center gap-1.5 text-xs text-slate-300">
        <input type="checkbox" bind:checked={importPersist} class="rounded border-slate-700" />
        Lokal speichern (0600)
      </label>
      <button onclick={handleImportKey} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3.5 py-2 text-xs text-slate-100">
        Importieren / Entsperren
      </button>
    </div>
  </section>

  <!-- 2. Git-Sync-Konfiguration -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div>
        <h2 class="text-base font-semibold text-white">Git-Repository & Auto-Sync</h2>
        <p class="text-xs text-slate-400">Versioniert alle Stacks, Netzwerke und verschlüsselten <code>.env.age</code>-Dateien inkl. Pre-Commit-Secret-Guard.</p>
      </div>
      <span class="rounded-full border px-2.5 py-0.5 text-xs {gitCfg.status === 'conflict'
        ? 'border-rose-500/40 bg-rose-500/15 text-rose-300'
        : gitCfg.status === 'synced' || gitCfg.status === 'clean'
          ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300'
          : 'border-slate-700 bg-slate-800 text-slate-300'}">
        Status: {gitCfg.status}
      </span>
    </div>

    {#if gitCfg.status === 'conflict' && gitCfg.conflict_files?.length}
      <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-3 text-xs text-rose-200">
        Merge-/Rebase-Konflikt erkannt bei: {gitCfg.conflict_files.join(', ')}
      </div>
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
      <label class="space-y-1 md:col-span-2">
        <span class="text-slate-400">Remote-URL (HTTPS oder SSH)</span>
        <input bind:value={gitCfg.remote_url} placeholder="https://github.com/org/pierward-config.git" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      </label>
      <label class="space-y-1">
        <span class="text-slate-400">Branch</span>
        <input bind:value={gitCfg.branch} placeholder="main" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      </label>

      <label class="space-y-1">
        <span class="text-slate-400">Authentifizierung</span>
        <select bind:value={gitCfg.auth_type} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
          <option value="none">Keine / Lokal</option>
          <option value="https_pat">HTTPS PAT / Token</option>
          <option value="ssh_key">SSH Private Key</option>
        </select>
      </label>

      {#if gitCfg.auth_type === 'https_pat'}
        <label class="space-y-1">
          <span class="text-slate-400">HTTPS Benutzername</span>
          <input bind:value={gitCfg.https_username} placeholder="git" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </label>
        <label class="space-y-1">
          <span class="text-slate-400">Personal Access Token {gitCfg.has_credentials ? '(gespeichert)' : ''}</span>
          <input type="password" bind:value={patInput} placeholder="ghp_..." class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </label>
      {:else if gitCfg.auth_type === 'ssh_key'}
        <label class="space-y-1 md:col-span-2">
          <span class="text-slate-400">SSH Private Key {gitCfg.has_credentials ? '(gespeichert)' : ''}</span>
          <textarea bind:value={sshKeyInput} rows="3" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"></textarea>
        </label>
      {/if}
    </div>

    <div class="flex flex-wrap items-center justify-between gap-3">
      <label class="flex items-center gap-2 text-xs text-slate-300">
        <input type="checkbox" bind:checked={gitCfg.auto_push} />
        Auto-Push bei jeder Änderung
      </label>
      <div class="flex gap-2">
        <button onclick={handleSaveGit} class="rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-2 text-xs font-semibold text-slate-950">
          Konfiguration speichern
        </button>
        <button onclick={handleSyncNow} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3.5 py-2 text-xs text-slate-100">
          Jetzt synchronisieren
        </button>
      </div>
    </div>
  </section>

  <!-- 3. Commit-Historie, Diff & Rollback -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="text-base font-semibold text-white">Commit-Historie, Diff & Stack-Rollback</h2>
      <div class="flex flex-wrap gap-2">
        <input bind:value={stackFilter} placeholder="Filter Stack (z. B. caddy)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-slate-100" />
        <input bind:value={rollbackStackName} placeholder="Ziel-Stack für Rollback" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-slate-100" />
        <button onclick={loadAll} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-xs text-slate-200">
          Aktualisieren
        </button>
      </div>
    </div>

    {#if loading}
      <div class="text-xs text-slate-400">Lade Historie...</div>
    {:else if commits.length === 0}
      <div class="text-xs text-slate-400">Noch keine Git-Commits vorhanden.</div>
    {:else}
      <div class="space-y-2 max-h-72 overflow-y-auto pr-1">
        {#each commits as c}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
            <div class="min-w-0">
              <span class="font-mono text-sky-400">{c.short_sha}</span>
              <span class="ml-2 text-slate-100">{c.message}</span>
              <div class="text-[11px] text-slate-500">{c.author} · {c.date}</div>
            </div>
            <div class="flex gap-1.5">
              <button onclick={() => showDiff(c.sha)} class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200">
                Diff
              </button>
              <button onclick={() => handleRollback(c.sha)} class="rounded border border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20 px-2.5 py-1 text-amber-200">
                Rollback
              </button>
            </div>
          </div>
        {/each}
      </div>
    {/if}

    {#if selectedDiff}
      <div class="rounded-xl border border-slate-800 bg-slate-950 p-3 space-y-1">
        <div class="flex items-center justify-between text-[11px] text-slate-400">
          <span>Diff für {selectedDiffSHA.slice(0, 7)}</span>
          <button onclick={() => (selectedDiff = '')} class="text-slate-300 hover:text-white">Schließen</button>
        </div>
        <pre class="text-[11px] text-slate-200 overflow-x-auto max-h-80">{selectedDiff}</pre>
      </div>
    {/if}
  </section>

  <!-- 4. 1-Key-Disaster-Recovery -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div>
      <h2 class="text-base font-semibold text-white">1-Key-Disaster-Recovery</h2>
      <p class="text-xs text-slate-400">
        Stellt alle Netzwerke, Stacks und verschlüsselten <code>.env.age</code>-Secrets auf einem frischen Hub allein aus Git-URL und einem <code>AGE-SECRET-KEY-1...</code> wieder her.
      </p>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
      <label class="space-y-1 md:col-span-2">
        <span class="text-slate-400">Git-Repository-URL</span>
        <input bind:value={recURL} placeholder="https://github.com/org/pierward-config.git" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      </label>
      <label class="space-y-1">
        <span class="text-slate-400">Branch</span>
        <input bind:value={recBranch} placeholder="main" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      </label>
      <label class="space-y-1">
        <span class="text-slate-400">Auth-Typ</span>
        <select bind:value={recAuthType} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
          <option value="none">Keine / Lokal</option>
          <option value="https_pat">HTTPS PAT</option>
          <option value="ssh_key">SSH Private Key</option>
        </select>
      </label>
      {#if recAuthType === 'https_pat'}
        <label class="space-y-1">
          <span class="text-slate-400">Benutzername</span>
          <input bind:value={recUser} placeholder="git" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </label>
        <label class="space-y-1">
          <span class="text-slate-400">PAT</span>
          <input type="password" bind:value={recPAT} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </label>
      {:else if recAuthType === 'ssh_key'}
        <label class="space-y-1 md:col-span-2">
          <span class="text-slate-400">SSH Private Key</span>
          <textarea bind:value={recSSHKey} rows="2" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"></textarea>
        </label>
      {/if}
      <label class="space-y-1 md:col-span-3">
        <span class="text-slate-400">age-Private-Key</span>
        <input type="password" bind:value={recAgeKey} placeholder="AGE-SECRET-KEY-1..." class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
      </label>
    </div>

    <div class="flex flex-wrap items-center justify-between gap-2">
      <label class="flex items-center gap-2 text-xs text-slate-300">
        <input type="checkbox" bind:checked={recPersist} />
        Wiederhergestellten Key auf dem Hub speichern (0600)
      </label>
      <button onclick={handleRecover} class="rounded-lg bg-emerald-500 hover:bg-emerald-400 px-4 py-2 text-xs font-semibold text-slate-950">
        Umgebung aus Git wiederherstellen
      </button>
    </div>
  </section>
</div>
