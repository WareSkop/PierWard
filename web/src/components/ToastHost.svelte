<script lang="ts">
  import { fly } from 'svelte/transition';
  import { toast } from '../lib/toast.svelte';
</script>

{#if toast.items.length > 0}
  <div
    class="fixed bottom-5 right-5 z-50 flex flex-col gap-2.5 max-w-md w-[calc(100vw-2.5rem)] pointer-events-none"
    aria-live="polite"
  >
    {#each toast.items as item (item.id)}
      <div
        transition:fly={{ y: 16, duration: 180 }}
        onmouseenter={() => toast.pause(item.id)}
        onmouseleave={() => toast.resume(item.id)}
        role={item.kind === 'error' ? 'alert' : 'status'}
        class="pointer-events-auto bg-slate-950/95 backdrop-blur-md shadow-2xl border rounded-xl px-4 py-3 text-xs flex items-start gap-3 {item.kind === 'error'
          ? 'border-rose-500/50 text-rose-200'
          : item.kind === 'success'
            ? 'border-emerald-500/50 text-emerald-200'
            : 'border-sky-500/50 text-sky-200'}"
      >
        <span
          class="mt-1 h-2 w-2 shrink-0 rounded-full {item.kind === 'error'
            ? 'bg-rose-400'
            : item.kind === 'success'
              ? 'bg-emerald-400'
              : 'bg-sky-400'}"
        ></span>
        <div class="flex-1 min-w-0 break-words leading-relaxed">{item.message}</div>
        <button
          type="button"
          onclick={() => toast.dismiss(item.id)}
          aria-label="Dismiss notification"
          class="shrink-0 text-slate-400 hover:text-slate-100 leading-none px-1 py-0.5 rounded transition"
        >
          ×
        </button>
      </div>
    {/each}
  </div>
{/if}
