<script lang="ts">
  import { api, type User } from '../lib/api';
  import { theme } from '../lib/theme.svelte';
  import Icon from './Icon.svelte';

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
      error = err instanceof Error ? err.message : 'Sign-in failed';
    } finally {
      busy = false;
    }
  }
</script>

<div class="relative min-h-screen flex items-center justify-center p-4 bg-[var(--pw-bg-canvas)] bg-[radial-gradient(ellipse_at_top,rgba(56,189,248,0.12),transparent_60%)]">
  <button
    type="button"
    onclick={() => theme.toggle()}
    title={theme.isDark ? 'Switch to Light Mode' : 'Switch to Dark Mode'}
    aria-label={theme.isDark ? 'Switch to Light Mode' : 'Switch to Dark Mode'}
    class="absolute top-4 right-4 inline-flex items-center gap-1.5 rounded-lg border border-[var(--pw-border)] bg-[var(--pw-bg-surface)] px-3 py-1.5 text-xs font-medium text-[var(--pw-text-secondary)] hover:text-[var(--pw-text-primary)] transition"
  >
    <Icon name={theme.isDark ? 'sun' : 'moon'} size={14} />
    <span>{theme.isDark ? 'Light' : 'Dark'}</span>
  </button>

  <div class="w-full max-w-md rounded-2xl border border-[var(--pw-border)] bg-[var(--pw-bg-surface)] p-8 shadow-2xl">
    <div class="mb-6 text-center">
      <img
        src="/icons/logo-header.png"
        alt="PierWard"
        class="h-16 sm:h-20 w-auto object-contain mx-auto mb-4"
      />
      <h1 class="text-2xl font-semibold tracking-tight text-[var(--pw-text-primary)]">
        {setupRequired ? 'Initial Setup — Admin Account' : 'Sign In'}
      </h1>
      <p class="mt-1 text-sm text-[var(--pw-text-secondary)]">
        {setupRequired
          ? 'Create the first administrator account (minimum 8-character password).'
          : 'Sign in to manage stacks, agents, and networks.'}
      </p>
    </div>

    {#if error}
      <div class="mb-4 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-sm text-rose-300">
        {error}
      </div>
    {/if}

    <form onsubmit={submit} class="space-y-4">
      <div>
        <label for="username" class="block text-xs font-medium text-[var(--pw-text-secondary)] mb-1">Username</label>
        <input
          id="username"
          type="text"
          bind:value={username}
          required
          class="w-full rounded-lg border border-[var(--pw-border)] bg-[var(--pw-bg-canvas)] px-3 py-2 text-sm text-[var(--pw-text-primary)] focus:border-[var(--pw-accent)] focus:outline-none"
        />
      </div>
      <div>
        <label for="password" class="block text-xs font-medium text-[var(--pw-text-secondary)] mb-1">Password</label>
        <input
          id="password"
          type="password"
          bind:value={password}
          required
          minlength="8"
          class="w-full rounded-lg border border-[var(--pw-border)] bg-[var(--pw-bg-canvas)] px-3 py-2 text-sm text-[var(--pw-text-primary)] focus:border-[var(--pw-accent)] focus:outline-none"
        />
      </div>
      <button
        type="submit"
        disabled={busy}
        class="w-full rounded-lg bg-[#38BDF8] px-4 py-2.5 text-sm font-semibold text-[#0B1120] hover:bg-[#0EA5E9] disabled:opacity-50 transition"
      >
        {busy ? 'Please wait...' : setupRequired ? 'Create Admin & Sign In' : 'Sign In'}
      </button>
    </form>
  </div>
</div>
