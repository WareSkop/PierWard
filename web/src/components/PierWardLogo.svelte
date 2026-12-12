<script lang="ts">
  interface Props {
    variant?: 'icon' | 'full';
    size?: number;
    class?: string;
  }

  let { variant = 'full', size = 32, class: className = '' }: Props = $props();

  const textSize = $derived(
    size >= 40 ? 'text-xl' : size >= 28 ? 'text-base' : 'text-sm',
  );
</script>

<span class="inline-flex items-center gap-2.5 select-none {className}">
  <svg
    xmlns="http://www.w3.org/2000/svg"
    viewBox="0 0 128 128"
    width={size}
    height={size}
    fill="none"
    aria-hidden="true"
    class="shrink-0"
  >
    <rect width="128" height="128" rx="28" fill="#0F172A" />
    <!-- Top Hub Cube (Cyan) -->
    <path d="M64 20L86 32.7V58.1L64 70.8L42 58.1V32.7L64 20Z" fill="#38BDF8" />
    <path d="M64 20L86 32.7L64 45.4L42 32.7L64 20Z" fill="#7DD3FC" />
    <path d="M64 45.4L86 32.7V58.1L64 70.8V45.4Z" fill="#0284C7" />
    <!-- Bottom Left Host Cube (Light Slate) -->
    <path d="M38 64L58 75.5V98.5L38 110L18 98.5V75.5L38 64Z" fill="#E2E8F0" />
    <path d="M38 64L58 75.5L38 87L18 75.5L38 64Z" fill="#F8FAFC" />
    <path d="M38 87L58 75.5V98.5L38 110V87Z" fill="#94A3B8" />
    <!-- Bottom Right Host Cube (Steel Slate) -->
    <path d="M90 64L110 75.5V98.5L90 110L70 98.5V75.5L90 64Z" fill="#64748B" />
    <path d="M90 64L110 75.5L90 87L70 75.5L90 64Z" fill="#94A3B8" />
    <path d="M90 87L110 75.5V98.5L90 110V87Z" fill="#475569" />
    <!-- Interlocking Bridges -->
    <path d="M51 50L38 72" stroke="#0F172A" stroke-width="10" stroke-linecap="round" />
    <path d="M51 50L38 72" stroke="#E2E8F0" stroke-width="5" stroke-linecap="round" />
    <path d="M77 50L90 72" stroke="#0F172A" stroke-width="10" stroke-linecap="round" />
    <path d="M77 50L90 72" stroke="#94A3B8" stroke-width="5" stroke-linecap="round" />
    <path d="M50 92H78" stroke="#0F172A" stroke-width="10" stroke-linecap="round" />
    <path d="M50 92H78" stroke="#CBD5E1" stroke-width="5" stroke-linecap="round" />
  </svg>
  {#if variant === 'full'}
    <span class="font-semibold tracking-tight leading-none {textSize}">
      <span class="text-[var(--pw-text-primary)]">Pier</span><span class="text-[#38BDF8]">Ward</span>
    </span>
  {/if}
</span>
