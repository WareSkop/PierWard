<script lang="ts">
  import { api, type VolumeFileEntry } from '../lib/api';
  import { toast } from '../lib/toast.svelte';

  interface Props {
    agentId: string;
    agentName: string;
    volumeName: string;
    backLabel?: string;
    onBack: () => void;
  }

  let { agentId, agentName, volumeName, backLabel = '← Back to Volumes', onBack }: Props = $props();

  let currentPath = $state('');
  let entries = $state<VolumeFileEntry[]>([]);
  let loading = $state(false);
  let error = $state('');
  let notice = $state('');

  // Inline create file / folder bar
  let createMode = $state<'' | 'file' | 'folder'>('');
  let createName = $state('');
  let creating = $state(false);

  // Upload state
  let fileInputEl = $state<HTMLInputElement | null>(null);
  let folderInputEl = $state<HTMLInputElement | null>(null);
  let uploading = $state(false);
  let uploadStatus = $state('');

  // Editor state
  let openFilePath = $state('');
  let editorContent = $state('');
  let originalContent = $state('');
  let openFileSize = $state(0);
  let openFileBinary = $state(false);
  let loadingFile = $state(false);
  let savingFile = $state(false);
  let isDirty = $derived(openFilePath !== '' && !openFileBinary && editorContent !== originalContent);

  let breadcrumbs = $derived.by(() => {
    if (!currentPath) return [] as { label: string; path: string }[];
    const parts = currentPath.split('/').filter(Boolean);
    return parts.map((part, idx) => ({
      label: part,
      path: parts.slice(0, idx + 1).join('/'),
    }));
  });

  function formatSize(bytes: number): string {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  }

  async function loadDir(path = currentPath) {
    loading = true;
    error = '';
    try {
      const res = await api.listVolumeFiles(agentId, volumeName, path);
      currentPath = res.path ?? '';
      entries = res.entries ?? [];
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to list volume directory';
    } finally {
      loading = false;
    }
  }

  function navigateTo(path: string) {
    void loadDir(path);
  }

  function navigateUp() {
    if (!currentPath) return;
    const parts = currentPath.split('/').filter(Boolean);
    parts.pop();
    void loadDir(parts.join('/'));
  }

  async function openEntry(entry: VolumeFileEntry) {
    if (entry.is_dir) {
      void loadDir(entry.path);
      return;
    }
    if (isDirty && !confirm(`Discard unsaved changes in "${openFilePath}"?`)) {
      return;
    }
    loadingFile = true;
    error = '';
    try {
      const res = await api.readVolumeFile(agentId, volumeName, entry.path);
      openFilePath = res.path;
      openFileSize = res.size;
      openFileBinary = res.is_binary;
      editorContent = res.content ?? '';
      originalContent = res.content ?? '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to open file';
    } finally {
      loadingFile = false;
    }
  }

  async function saveOpenFile() {
    if (!openFilePath || openFileBinary) return;
    savingFile = true;
    error = '';
    notice = '';
    try {
      const res = await api.writeVolumeFile(agentId, volumeName, openFilePath, editorContent, true);
      originalContent = editorContent;
      openFileSize = res.file.size;
      notice = `Saved "${openFilePath}" (${formatSize(res.file.size)}).`;
      await loadDir(currentPath);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to save file';
    } finally {
      savingFile = false;
    }
  }

  function closeEditor() {
    if (isDirty && !confirm(`Discard unsaved changes in "${openFilePath}"?`)) {
      return;
    }
    openFilePath = '';
    editorContent = '';
    originalContent = '';
    openFileBinary = false;
  }

  async function submitCreate(e: Event) {
    e.preventDefault();
    const name = createName.trim().replace(/^\/+/, '');
    if (!name) return;
    const targetPath = currentPath ? `${currentPath}/${name}` : name;
    creating = true;
    error = '';
    notice = '';
    try {
      if (createMode === 'folder') {
        await api.mkdirVolumeFile(agentId, volumeName, targetPath);
        notice = `Folder "${targetPath}" created.`;
        createMode = '';
        createName = '';
        await loadDir(currentPath);
      } else if (createMode === 'file') {
        await api.writeVolumeFile(agentId, volumeName, targetPath, '', true);
        createMode = '';
        createName = '';
        await loadDir(currentPath);
        openFilePath = targetPath;
        editorContent = '';
        originalContent = '';
        openFileSize = 0;
        openFileBinary = false;
        notice = `File "${targetPath}" created.`;
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Create failed';
    } finally {
      creating = false;
    }
  }

  async function removeEntry(entry: VolumeFileEntry) {
    const msg = entry.is_dir
      ? `Delete folder "${entry.name}" and ALL its contents? This cannot be undone.`
      : `Delete file "${entry.name}"? This cannot be undone.`;
    if (!confirm(msg)) return;
    error = '';
    notice = '';
    try {
      await api.deleteVolumeFile(agentId, volumeName, entry.path, entry.is_dir);
      if (openFilePath === entry.path || (entry.is_dir && openFilePath.startsWith(entry.path + '/'))) {
        openFilePath = '';
        editorContent = '';
        originalContent = '';
      }
      notice = `Deleted "${entry.name}".`;
      await loadDir(currentPath);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Delete failed';
    }
  }

  async function handleFileSelection(e: Event, isFolder: boolean) {
    const input = e.currentTarget as HTMLInputElement;
    const list = input.files;
    if (!list || list.length === 0) return;

    const items: { file: File; relativePath: string }[] = [];
    for (let i = 0; i < list.length; i++) {
      const f = list[i];
      const rel = isFolder && f.webkitRelativePath ? f.webkitRelativePath : f.name;
      items.push({ file: f, relativePath: rel });
    }
    input.value = '';

    uploading = true;
    uploadStatus = `Uploading ${items.length} file(s)...`;
    error = '';
    notice = '';
    try {
      const res = await api.uploadVolumeFiles(agentId, volumeName, currentPath, items);
      notice = `Uploaded ${res.uploaded?.length ?? items.length} file(s).`;
      await loadDir(currentPath);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Upload failed';
    } finally {
      uploading = false;
      uploadStatus = '';
    }
  }

  function handleEditorKeydown(e: KeyboardEvent) {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
      e.preventDefault();
      void saveOpenFile();
      return;
    }
    if (e.key === 'Tab') {
      e.preventDefault();
      const ta = e.currentTarget as HTMLTextAreaElement;
      const start = ta.selectionStart;
      const end = ta.selectionEnd;
      editorContent = editorContent.slice(0, start) + '  ' + editorContent.slice(end);
      queueMicrotask(() => {
        ta.selectionStart = ta.selectionEnd = start + 2;
      });
    }
  }

  $effect(() => {
    void agentId;
    void volumeName;
    currentPath = '';
    openFilePath = '';
    void loadDir('');
  });

  $effect(() => {
    if (error) toast.error(error);
  });

  $effect(() => {
    if (notice) toast.success(notice);
  });
</script>

<div class="space-y-4">
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-3">
        <button
          onclick={onBack}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-xs text-slate-200"
        >
          {backLabel}
        </button>
        <div>
          <h2 class="text-base font-semibold text-white font-mono">{volumeName}</h2>
          <p class="text-[11px] text-slate-400">Agent: {agentName || agentId}</p>
        </div>
      </div>

      <div class="flex flex-wrap items-center gap-2 text-xs">
        <button
          onclick={() => {
            createMode = createMode === 'file' ? '' : 'file';
            createName = '';
          }}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-slate-200"
        >
          + New File
        </button>
        <button
          onclick={() => {
            createMode = createMode === 'folder' ? '' : 'folder';
            createName = '';
          }}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-slate-200"
        >
          + New Folder
        </button>
        <button
          onclick={() => fileInputEl?.click()}
          disabled={uploading}
          class="rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 disabled:opacity-50 px-3 py-1.5 text-sky-200"
        >
          Upload Files
        </button>
        <button
          onclick={() => folderInputEl?.click()}
          disabled={uploading}
          class="rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 disabled:opacity-50 px-3 py-1.5 text-sky-200"
        >
          Upload Folder
        </button>
        <a
          href={api.volumeDownloadUrl(agentId, volumeName, currentPath)}
          class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 hover:bg-emerald-500/20 px-3 py-1.5 text-emerald-200"
        >
          Download Folder (.tar.gz)
        </a>
        <button
          onclick={() => loadDir(currentPath)}
          disabled={loading}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 disabled:opacity-50 px-3 py-1.5 text-slate-200"
        >
          {loading ? 'Loading...' : 'Refresh'}
        </button>
      </div>
    </div>

    <input
      bind:this={fileInputEl}
      type="file"
      multiple
      class="hidden"
      onchange={(e) => handleFileSelection(e, false)}
    />
    <input
      bind:this={folderInputEl}
      type="file"
      multiple
      webkitdirectory
      class="hidden"
      onchange={(e) => handleFileSelection(e, true)}
    />

    <!-- Breadcrumbs -->
    <div class="flex flex-wrap items-center gap-1.5 rounded-xl border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
      <button
        onclick={navigateUp}
        disabled={!currentPath}
        class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 disabled:opacity-40 px-2 py-0.5 text-slate-300"
      >
        ↑ Up
      </button>
      <button
        onclick={() => navigateTo('')}
        class="px-1.5 py-0.5 rounded font-mono {currentPath === '' ? 'text-sky-300 font-semibold' : 'text-slate-300 hover:text-white'}"
      >
        /
      </button>
      {#each breadcrumbs as bc}
        <span class="text-slate-600">/</span>
        <button
          onclick={() => navigateTo(bc.path)}
          class="px-1.5 py-0.5 rounded font-mono {bc.path === currentPath ? 'text-sky-300 font-semibold' : 'text-slate-300 hover:text-white'}"
        >
          {bc.label}
        </button>
      {/each}
    </div>

    {#if createMode}
      <form onsubmit={submitCreate} class="flex flex-wrap items-end gap-2 rounded-xl border border-sky-500/30 bg-slate-950 p-3 text-xs">
        <div class="flex-1 min-w-56 space-y-1">
          <label for="vol-create-name" class="block text-[11px] font-medium text-slate-400">
            {createMode === 'folder' ? 'New Folder Name (or relative path)' : 'New File Name (or relative path)'}
          </label>
          <input
            id="vol-create-name"
            bind:value={createName}
            required
            placeholder={createMode === 'folder' ? 'e.g. conf.d' : 'e.g. config.yaml'}
            class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100 font-mono"
          />
        </div>
        <button
          type="submit"
          disabled={creating || !createName.trim()}
          class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-50 px-3.5 py-1.5 font-semibold text-slate-950"
        >
          {creating ? 'Creating...' : 'Create'}
        </button>
        <button
          type="button"
          onclick={() => {
            createMode = '';
            createName = '';
          }}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-slate-300"
        >
          Cancel
        </button>
      </form>
    {/if}

    {#if uploadStatus}
      <div class="rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-2 text-xs text-sky-200">{uploadStatus}</div>
    {/if}
    {#if error}
      <div class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>
    {/if}
    {#if notice}
      <div class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-300">{notice}</div>
    {/if}

    <div class="grid grid-cols-1 {openFilePath ? 'lg:grid-cols-12' : ''} gap-4">
      <!-- File List -->
      <div class="{openFilePath ? 'lg:col-span-5' : ''} space-y-1.5">
        {#if loading && entries.length === 0}
          <p class="text-xs text-slate-400 py-4">Loading directory...</p>
        {:else if entries.length === 0}
          <div class="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-400">
            This directory is empty. Create a file/folder or upload files above.
          </div>
        {:else}
          {#each entries as entry (entry.path)}
            <div
              class="flex flex-wrap items-center justify-between gap-2 rounded-xl border px-3 py-2 text-xs transition {openFilePath === entry.path
                ? 'border-sky-500/60 bg-slate-900'
                : 'border-slate-800 bg-slate-950 hover:border-slate-700'}"
            >
              <button
                onclick={() => openEntry(entry)}
                class="flex items-center gap-2 min-w-0 flex-1 text-left"
              >
                <span class="shrink-0 text-sm">{entry.is_dir ? '📁' : '📄'}</span>
                <span class="font-mono truncate {entry.is_dir ? 'text-sky-300 font-semibold' : 'text-slate-100'}">
                  {entry.name}
                </span>
              </button>

              <div class="flex items-center gap-2 shrink-0">
                {#if !entry.is_dir}
                  <span class="text-[11px] text-slate-500 font-mono">{formatSize(entry.size)}</span>
                {/if}
                <button
                  onclick={() => openEntry(entry)}
                  class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2 py-0.5 text-[11px] text-slate-200"
                >
                  {entry.is_dir ? 'Open' : 'Edit'}
                </button>
                <a
                  href={api.volumeDownloadUrl(agentId, volumeName, entry.path)}
                  class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2 py-0.5 text-[11px] text-slate-200"
                >
                  Download
                </a>
                <button
                  onclick={() => removeEntry(entry)}
                  class="rounded border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-2 py-0.5 text-[11px] text-rose-300"
                >
                  Delete
                </button>
              </div>
            </div>
          {/each}
        {/if}
      </div>

      <!-- File Editor -->
      {#if openFilePath}
        <div class="lg:col-span-7 rounded-xl border border-slate-800 bg-slate-950 p-4 space-y-3 flex flex-col">
          <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-2.5">
            <div class="flex flex-wrap items-center gap-2 min-w-0">
              <strong class="text-xs font-mono text-white truncate">{openFilePath}</strong>
              <span class="text-[11px] text-slate-500 font-mono">{formatSize(openFileSize)}</span>
              {#if isDirty}
                <span class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-200">Unsaved</span>
              {/if}
            </div>
            <div class="flex items-center gap-2 text-xs">
              {#if !openFileBinary}
                <button
                  onclick={saveOpenFile}
                  disabled={savingFile || !isDirty}
                  class="rounded-lg bg-emerald-500 hover:bg-emerald-400 disabled:opacity-40 px-3 py-1 font-semibold text-slate-950"
                >
                  {savingFile ? 'Saving...' : 'Save (Ctrl+S)'}
                </button>
              {/if}
              <a
                href={api.volumeDownloadUrl(agentId, volumeName, openFilePath)}
                class="rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200"
              >
                Download
              </a>
              <button
                onclick={closeEditor}
                class="rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-300"
              >
                Close
              </button>
            </div>
          </div>

          {#if loadingFile}
            <p class="text-xs text-slate-400 py-6">Loading file...</p>
          {:else if openFileBinary}
            <div class="rounded-lg border border-slate-800 bg-slate-900/60 p-6 text-center space-y-3 text-xs">
              <p class="text-slate-300">Binary file detected ({formatSize(openFileSize)}). Cannot edit as plain text.</p>
              <a
                href={api.volumeDownloadUrl(agentId, volumeName, openFilePath)}
                class="inline-block rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-1.5 font-semibold text-slate-950"
              >
                Download File
              </a>
            </div>
          {:else}
            <textarea
              bind:value={editorContent}
              onkeydown={handleEditorKeydown}
              spellcheck="false"
              rows="22"
              class="w-full flex-1 rounded-lg border border-slate-800 bg-slate-950 p-3 text-xs font-mono text-slate-100 leading-relaxed focus:outline-none focus:border-sky-500/60"
            ></textarea>
          {/if}
        </div>
      {/if}
    </div>
  </section>
</div>
