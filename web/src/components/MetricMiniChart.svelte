<script lang="ts">
  export interface MetricBucketPoint {
    label: string;
    avg: number;
    max: number;
    samples?: number;
  }

  interface Props {
    title?: string;
    buckets: MetricBucketPoint[];
    unit: 'percent' | 'bytes';
    height?: number;
    compact?: boolean;
  }

  let { title = '', buckets = [], unit, height = 110, compact = false }: Props = $props();

  function formatVal(val: number): string {
    if (unit === 'percent') {
      return `${val.toFixed(1)} %`;
    }
    if (!val || val <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let v = val;
    let idx = 0;
    while (v >= 1024 && idx < units.length - 1) {
      v /= 1024;
      idx++;
    }
    return `${v.toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`;
  }

  const svgWidth = $derived(compact ? 220 : 520);
  const svgHeight = $derived(height);

  const scaleMax = $derived.by(() => {
    let peak = 0;
    for (const b of buckets) {
      if (b.max > peak) peak = b.max;
      if (b.avg > peak) peak = b.avg;
    }
    if (unit === 'percent') {
      return Math.max(10, Math.min(100, peak * 1.15));
    }
    return Math.max(1024, peak * 1.15);
  });

  const barLayout = $derived.by(() => {
    const n = buckets.length;
    if (n === 0) return [];
    const padX = 2;
    const padTop = 4;
    const padBottom = 2;
    const usableW = svgWidth - padX * 2;
    const usableH = Math.max(10, svgHeight - padTop - padBottom);
    const step = usableW / n;
    const barW = Math.max(2, step - (n > 20 ? 1.5 : 3));

    return buckets.map((b, idx) => {
      const x = padX + idx * step + (step - barW) / 2;
      const maxNorm = Math.min(1, Math.max(0, b.max / scaleMax));
      const avgNorm = Math.min(1, Math.max(0, b.avg / scaleMax));
      const maxH = maxNorm > 0 ? Math.max(2, maxNorm * usableH) : 0;
      const avgH = avgNorm > 0 ? Math.max(2, avgNorm * usableH) : 0;
      const maxY = svgHeight - padBottom - maxH;
      const avgY = svgHeight - padBottom - avgH;
      return {
        x,
        barW,
        maxY,
        maxH,
        avgY,
        avgH,
        bucket: b,
      };
    });
  });
</script>

<div class="rounded-lg border border-slate-800/90 bg-slate-950/80 {compact ? 'px-2.5 py-1.5' : 'p-3'} space-y-1">
  <div class="flex items-center justify-between gap-2 text-[10px] text-slate-400">
    <span class="font-medium text-slate-300 truncate">{title}</span>
    <div class="flex items-center gap-2 shrink-0">
      <span class="inline-flex items-center gap-1">
        <span class="inline-block h-2 w-2 rounded-xs bg-sky-400"></span>Avg
      </span>
      <span class="inline-flex items-center gap-1">
        <span class="inline-block h-2 w-2 rounded-xs bg-rose-500"></span>Max ({formatVal(scaleMax)})
      </span>
    </div>
  </div>
  <svg
    viewBox="0 0 {svgWidth} {svgHeight}"
    class="w-full rounded bg-slate-900/60"
    style="height: {svgHeight}px;"
  >
    {#if barLayout.length === 0}
      <text x={svgWidth / 2} y={svgHeight / 2 + 3} text-anchor="middle" fill="var(--pw-text-muted)" font-size="10">
        No metrics yet
      </text>
    {:else}
      {#each barLayout as bar}
        <g>
          <title>{bar.bucket.label}: Avg {formatVal(bar.bucket.avg)} | Max {formatVal(bar.bucket.max)}{bar.bucket.samples !== undefined ? ` (${bar.bucket.samples} samples)` : ''}</title>
          <!-- Baseline slot -->
          <rect
            x={bar.x}
            y={svgHeight - 2}
            width={bar.barW}
            height="1"
            fill="var(--pw-border)"
          />
          {#if bar.maxH > 0}
            <!-- Max in red -->
            <rect
              x={bar.x}
              y={bar.maxY}
              width={bar.barW}
              height={bar.maxH}
              rx="1"
              fill="rgba(239, 68, 68, 0.65)"
            />
            <rect
              x={bar.x}
              y={bar.maxY}
              width={bar.barW}
              height="1.5"
              fill="#f87171"
            />
          {/if}
          {#if bar.avgH > 0}
            <!-- Average in blue -->
            <rect
              x={bar.x}
              y={bar.avgY}
              width={bar.barW}
              height={bar.avgH}
              rx="1"
              fill="#38bdf8"
            />
          {/if}
        </g>
      {/each}
    {/if}
  </svg>
</div>
