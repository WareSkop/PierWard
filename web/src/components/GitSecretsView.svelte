<script lang="ts">
  import { api, type GitCommit, type GitConfig, type KeyStatus } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import { copyToClipboard } from '../lib/clipboard';

  interface Props {
    onRecovered: () => Promise<void> | void;
  }

  let { onRecovered }: Props = $props();

  let subTab = $state<'sync' | 'keys' | 'recovery'>('sync');
  let stackNames = $state<string[]>([]);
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

  $effect(() => {
    api
      .listStacks()
      .then((res) => {
        stackNames = Array.from(new Set((res.stacks ?? []).map((s) => s.name))).sort();
      })
      .catch(() => {});
  });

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
      error = err instanceof Error ? err.message : 'Failed to load Git/Secrets status';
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
      notice = 'New age keypair generated. Save the private key in your password manager now!';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to generate key';
    }
  }

  async function copyPrivateKey() {
    if (!generatedPrivateKey) return;
    try {
      await copyToClipboard(generatedPrivateKey);
      copiedKey = true;
      setTimeout(() => {
        copiedKey = false;
      }, 2000);
    } catch {
      error = 'Failed to write to clipboard';
    }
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
      notice = 'age key imported/unlocked successfully.';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Key import failed';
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
      notice = res.sync_warning ? `Saved (Sync warning: ${res.sync_warning})` : 'Git configuration saved and synced.';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Git configuration failed';
    }
  }

  async function handleSyncNow() {
    error = '';
    notice = '';
    try {
      const res = await api.gitSync();
      gitCfg = res.config;
      notice = 'Git repository synced.';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Git sync failed';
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
      error = err instanceof Error ? err.message : 'Failed to load diff';
    }
  }

  async function handleRollback(sha: string) {
    const stack = rollbackStackName.trim() || stackFilter.trim();
    if (!stack) {
      error = 'Please specify a stack name for rollback first.';
      return;
    }
    if (!confirm(`Roll back stack "${stack}" to commit ${sha.slice(0, 7)}?`)) return;
    error = '';
    notice = '';
    try {
      const res = await api.gitRollback(stack, sha);
      notice = `Rollback for "${stack}" applied as forward commit ${res.commit_sha.slice(0, 7)}.`;
      await onRecovered();
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Rollback failed';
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
      notice = `1-Key Recovery completed: ${res.recovered_stacks} stack(s), ${res.recovered_networks} network(s), ${res.recovered_agents} agent(s) restored.`;
      await onRecovered();
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Recovery failed';
    }
  }

  $effect(() => {
    loadAll();
  });

  $effect(() => {
    if (error) toast.error(error);
  });

  $effect(() => {
    if (notice) toast.success(notice);
  });
</script>

<div class="space-y-5">
  <div class="flex flex-wrap gap-1 rounded-xl border border-slate-800 bg-slate-900/70 p-1 text-xs w-fit">
    <button
      type="button"
      onclick={() => (subTab = 'sync')}
      class="rounded-lg px-3 py-1.5 font-medium transition {subTab === 'sync'
        ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
        : 'text-slate-400 hover:text-white'}"
    >
      Git Sync &amp; History
    </button>
    <button
      type="button"
      onclick={() => (subTab = 'keys')}
      class="rounded-lg px-3 py-1.5 font-medium transition {subTab === 'keys'
        ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
        : 'text-slate-400 hover:text-white'}"
    >
      age Encryption
    </button>
    <button
      type="button"
      onclick={() => (subTab = 'recovery')}
      class="rounded-lg px-3 py-1.5 font-medium transition {subTab === 'recovery'
        ? 'bg-amber-500/20 text-amber-300 border border-amber-500/40'
        : 'text-slate-400 hover:text-white'}"
    >
      Disaster Recovery
    </button>
  </div>

  {#if error}
    <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-300">{error}</div>
  {/if}
  {#if notice}
    <div class="rounded-xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-xs text-emerald-300">{notice}</div>
  {/if}

  {#if subTab === 'keys'}
  <!-- 1. age Key Management -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-white">age Encryption (Secrets)</h2>
        <p class="text-xs text-slate-400">
          Stack <code>.env</code> files are encrypted with <code>filippo.io/age</code> before being stored in SQLite or committed as <code>.env.age</code> to Git.
        </p>
      </div>
      <div class="flex items-center gap-2 text-xs">
        <span class="rounded-full border px-2.5 py-0.5 {keyStatus.has_public_key ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300' : 'border-amber-500/40 bg-amber-500/15 text-amber-300'}">
          Public Key: {keyStatus.has_public_key ? 'Active' : 'Missing'}
        </span>
        <span class="rounded-full border px-2.5 py-0.5 {keyStatus.has_private_key ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300' : 'border-slate-700 bg-slate-800 text-slate-300'}">
          Private Key: {keyStatus.has_private_key ? (keyStatus.persisted ? 'Unlocked (0600)' : 'RAM') : 'Locked'}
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
        Generate New age Keypair
      </button>
    </div>

    {#if generatedPrivateKey}
      <div class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3.5 space-y-2">
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs font-semibold text-amber-200">One-Time Private Key (never store in Git — back up now!):</span>
          <button onclick={copyPrivateKey} class="rounded border border-amber-400/40 px-2.5 py-1 text-xs text-amber-100 hover:bg-amber-500/20">
            {copiedKey ? 'Copied!' : 'Copy'}
          </button>
        </div>
        <pre class="text-xs text-amber-100 overflow-x-auto select-all">{generatedPrivateKey}</pre>
      </div>
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-[1fr_auto_auto] gap-2 items-center pt-2 border-t border-slate-800">
      <input
        type="password"
        bind:value={importPrivateKey}
        placeholder="Paste AGE-SECRET-KEY-1... to unlock/import"
        class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-slate-100 font-mono"
      />
      <label class="flex items-center gap-1.5 text-xs text-slate-300">
        <input type="checkbox" bind:checked={importPersist} class="rounded border-slate-700" />
        Save locally (0600)
      </label>
      <button onclick={handleImportKey} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3.5 py-2 text-xs text-slate-100">
        Import / Unlock
      </button>
    </div>
  </section>
  {:else if subTab === 'sync'}
  <!-- 2. Git Sync Configuration -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div>
        <h2 class="text-base font-semibold text-white">Git Repository &amp; Auto-Sync</h2>
        <p class="text-xs text-slate-400">Versions all stacks, networks, and encrypted <code>.env.age</code> files incl. pre-commit secret guard.</p>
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
        Merge/rebase conflict detected in: {gitCfg.conflict_files.join(', ')}
      </div>
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
      <label class="space-y-1 md:col-span-2">
        <span class="text-slate-400">Remote URL (HTTPS or SSH)</span>
        <input bind:value={gitCfg.remote_url} placeholder="https://github.com/org/pierward-config.git" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      </label>
      <label class="space-y-1">
        <span class="text-slate-400">Branch</span>
        <input bind:value={gitCfg.branch} placeholder="main" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      </label>

      <label class="space-y-1">
        <span class="text-slate-400">Authentication</span>
        <select bind:value={gitCfg.auth_type} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
          <option value="none">None / Local</option>
          <option value="https_pat">HTTPS PAT / Token</option>
          <option value="ssh_key">SSH Private Key</option>
        </select>
      </label>

      {#if gitCfg.auth_type === 'https_pat'}
        <label class="space-y-1">
          <span class="text-slate-400">HTTPS Username</span>
          <input bind:value={gitCfg.https_username} placeholder="git" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </label>
        <label class="space-y-1">
          <span class="text-slate-400">Personal Access Token {gitCfg.has_credentials ? '(saved)' : ''}</span>
          <input type="password" bind:value={patInput} placeholder="ghp_..." class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </label>
      {:else if gitCfg.auth_type === 'ssh_key'}
        <label class="space-y-1 md:col-span-2">
          <span class="text-slate-400">SSH Private Key {gitCfg.has_credentials ? '(saved)' : ''}</span>
          <textarea bind:value={sshKeyInput} rows="3" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"></textarea>
        </label>
      {/if}
    </div>

    <div class="flex flex-wrap items-center justify-between gap-3">
      <label class="flex items-center gap-2 text-xs text-slate-300">
        <input type="checkbox" bind:checked={gitCfg.auto_push} />
        Auto-push on every change
      </label>
      <div class="flex gap-2">
        <button onclick={handleSaveGit} class="rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-2 text-xs font-semibold text-slate-950">
          Save Configuration
        </button>
        <button onclick={handleSyncNow} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3.5 py-2 text-xs text-slate-100">
          Sync Now
        </button>
      </div>
    </div>
  </section>

  <!-- 3. Commit History, Diff & Rollback -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="text-base font-semibold text-white">Commit History, Diff &amp; Stack Rollback</h2>
      <div class="flex flex-wrap gap-2">
        <input list="git-stack-list" bind:value={stackFilter} placeholder="Filter stack (e.g. caddy)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-slate-100" />
        <input list="git-stack-list" bind:value={rollbackStackName} placeholder="Target stack for rollback" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-slate-100" />
        <datalist id="git-stack-list">
          {#each stackNames as sn}
            <option value={sn}></option>
          {/each}
        </datalist>
        <button onclick={loadAll} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-xs text-slate-200">
          Refresh
        </button>
      </div>
    </div>

    {#if loading}
      <div class="text-xs text-slate-400">Loading history...</div>
    {:else if commits.length === 0}
      <div class="text-xs text-slate-400">No Git commits yet.</div>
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
          <span>Diff for {selectedDiffSHA.slice(0, 7)}</span>
          <button onclick={() => (selectedDiff = '')} class="text-slate-300 hover:text-white">Close</button>
        </div>
        <pre class="text-[11px] text-slate-200 overflow-x-auto max-h-80">{selectedDiff}</pre>
      </div>
    {/if}
  </section>
  {:else}
  <!-- 4. 1-Key Disaster Recovery -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div>
      <h2 class="text-base font-semibold text-white">1-Key Disaster Recovery</h2>
      <p class="text-xs text-slate-400">
        Restores all networks, stacks, and encrypted <code>.env.age</code> secrets on a fresh Hub using only the Git URL and an <code>AGE-SECRET-KEY-1...</code>.
      </p>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
      <label class="space-y-1 md:col-span-2">
        <span class="text-slate-400">Git Repository URL</span>
        <input bind:value={recURL} placeholder="https://github.com/org/pierward-config.git" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      </label>
      <label class="space-y-1">
        <span class="text-slate-400">Branch</span>
        <input bind:value={recBranch} placeholder="main" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      </label>
      <label class="space-y-1">
        <span class="text-slate-400">Auth Type</span>
        <select bind:value={recAuthType} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
          <option value="none">None / Local</option>
          <option value="https_pat">HTTPS PAT</option>
          <option value="ssh_key">SSH Private Key</option>
        </select>
      </label>
      {#if recAuthType === 'https_pat'}
        <label class="space-y-1">
          <span class="text-slate-400">Username</span>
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
        <span class="text-slate-400">age Private Key</span>
        <input type="password" bind:value={recAgeKey} placeholder="AGE-SECRET-KEY-1..." class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
      </label>
    </div>

    <div class="flex flex-wrap items-center justify-between gap-2">
      <label class="flex items-center gap-2 text-xs text-slate-300">
        <input type="checkbox" bind:checked={recPersist} />
        Save recovered key on Hub (0600)
      </label>
      <button onclick={handleRecover} class="rounded-lg bg-emerald-500 hover:bg-emerald-400 px-4 py-2 text-xs font-semibold text-slate-950">
        Recover Environment from Git
      </button>
    </div>
  </section>
  {/if}
</div>
