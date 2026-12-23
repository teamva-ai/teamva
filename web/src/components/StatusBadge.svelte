<script lang="ts">
  import { statusLabel, statusTone } from "../lib/helpers";

  let { status }: { status: string } = $props();

  const toneClasses = {
    running: "bg-running-subtle text-running",
    warning: "bg-warning-subtle text-warning",
    success: "bg-success-subtle text-success",
    danger: "bg-danger-subtle text-danger",
    neutral: "bg-surface-hover text-secondary"
  } satisfies Record<ReturnType<typeof statusTone>, string>;

  const tone = $derived(statusTone(status));
</script>

<span
  class="inline-flex min-h-6 items-center gap-1.5 rounded-sm px-[9px] text-xs font-semibold tabular-nums {toneClasses[tone]}"
>
  <span
    class="size-1.5 shrink-0 rounded-full bg-current {tone === 'running'
      ? 'animate-pulse motion-reduce:animate-none'
      : tone === 'neutral'
        ? 'opacity-60'
        : ''}"
    aria-hidden="true"
  ></span>
  {statusLabel(status)}
</span>
