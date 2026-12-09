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
      error = err instanceof Error ? err.message : 'Sign-in failed';
    } finally {
      busy = false;
    }
  }
</script>

<div class="min-h-screen flex items-center justify-center p-4 bg-[#0B1120] bg-[radial-gradient(ellipse_at_top,rgba(56,189,248,0.10),transparent_60%)]">
  <div class="w-full max-w-md rounded-2xl border border-[#1E293B] bg-[#0F172A]/95 p-8 shadow-2xl shadow-[#0B1120]/80">
    <div class="mb-6 text-center">
      <img
        src="/icons/logo-header.png"
        alt="PierWard"
        class="h-16 sm:h-20 w-auto object-contain mx-auto mb-4"
      />
      <h1 class="text-2xl font-semibold tracking-tight text-[#F8FAFC]">
        {setupRequired ? 'Initial Setup — Admin Account' : 'Sign In'}
      </h1>
      <p class="mt-1 text-sm text-[#94A3B8]">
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
        <label for="username" class="block text-xs font-medium text-[#94A3B8] mb-1">Username</label>
        <input
          id="username"
          type="text"
          bind:value={username}
          required
          class="w-full rounded-lg border border-[#1E293B] bg-[#0B1120] px-3 py-2 text-sm text-[#F8FAFC] focus:border-[#38BDF8] focus:outline-none"
        />
      </div>
      <div>
        <label for="password" class="block text-xs font-medium text-[#94A3B8] mb-1">Password</label>
        <input
          id="password"
          type="password"
          bind:value={password}
          required
          minlength="8"
          class="w-full rounded-lg border border-[#1E293B] bg-[#0B1120] px-3 py-2 text-sm text-[#F8FAFC] focus:border-[#38BDF8] focus:outline-none"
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
