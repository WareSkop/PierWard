<script lang="ts">
  import { api, type User } from '../lib/api';

  interface Props {
    setupRequired: boolean;
    onAuthenticated: (user: User) => void;
  }

  let { setupRequired, onAuthenticated }: Props = $props();

  let username = $state('admin');
  let password = $state('');
  let error = $state('');
  let busy = $state(false);

  async function submit(e: Event) {
    e.preventDefault();
    error = '';
    busy = true;
    try {
      const res = setupRequired
        ? await api.setup(username, password)
        : await api.login(username, password);
      onAuthenticated(res.user);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Anmeldung fehlgeschlagen';
    } finally {
      busy = false;
    }
  }
</script>

<div class="min-h-screen flex items-center justify-center p-4 bg-gradient-to-br from-slate-950 via-slate-900 to-slate-950">
  <div class="w-full max-w-md rounded-2xl border border-slate-800 bg-slate-900/90 p-8 shadow-2xl shadow-sky-950/30">
    <div class="mb-6">
      <div class="inline-flex items-center gap-2 rounded-full bg-sky-500/10 border border-sky-500/30 px-3 py-1 text-xs font-medium text-sky-300 mb-3">
        PierWard Hub
      </div>
      <h1 class="text-2xl font-semibold tracking-tight text-white">
        {setupRequired ? 'Ersteinrichtung — Admin-Konto' : 'Anmelden'}
      </h1>
      <p class="mt-1 text-sm text-slate-400">
        {setupRequired
          ? 'Lege das erste Administrator-Konto fest (mindestens 8 Zeichen Passwort).'
          : 'Melde dich an, um Stacks, Agents und Netzwerke zu verwalten.'}
      </p>
    </div>

    {#if error}
      <div class="mb-4 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-sm text-rose-300">
        {error}
      </div>
    {/if}

    <form onsubmit={submit} class="space-y-4">
      <div>
        <label for="username" class="block text-xs font-medium text-slate-300 mb-1">Benutzername</label>
        <input
          id="username"
          type="text"
          bind:value={username}
          required
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100 focus:border-sky-500 focus:outline-none"
        />
      </div>
      <div>
        <label for="password" class="block text-xs font-medium text-slate-300 mb-1">Passwort</label>
        <input
          id="password"
          type="password"
          bind:value={password}
          required
          minlength="8"
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100 focus:border-sky-500 focus:outline-none"
        />
      </div>
      <button
        type="submit"
        disabled={busy}
        class="w-full rounded-lg bg-sky-500 px-4 py-2.5 text-sm font-medium text-slate-950 hover:bg-sky-400 disabled:opacity-50 transition"
      >
        {busy ? 'Bitte warten...' : setupRequired ? 'Admin erstellen & anmelden' : 'Anmelden'}
      </button>
    </form>
  </div>
</div>
