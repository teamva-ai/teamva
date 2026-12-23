<script lang="ts">
  import { ArrowLeftRight, CircleAlert, Zap } from "lucide-svelte";
  import {
    calculateCacheRate,
    contextOccupancyTokens,
    formatCompactTokenCount,
    summarizeRunContextUsage,
    type UsageSnapshot
  } from "../lib/contextUsage";
  import { localeInfo, t } from "../lib/i18n.svelte";
  import type { RunEvent } from "../lib/types";

  const CONTEXT_RING_RADIUS = 9;
  const CONTEXT_RING_CIRCUMFERENCE = 2 * Math.PI * CONTEXT_RING_RADIUS;

  let {
    events = [],
    model = "",
    focusRunId = "",
    compact = false
  }: {
    events: readonly RunEvent[];
    model?: string;
    focusRunId?: string;
    compact?: boolean;
  } = $props();

  let open = $state(false);
  let scope = $state<"request" | "turn" | "session">("request");
  let displayMode = $state<"used" | "remaining">("used");
  let rootEl = $state<HTMLDivElement | null>(null);
  let triggerEl = $state<HTMLButtonElement | null>(null);
  let popoverEl = $state<HTMLDivElement | null>(null);
  let pos = $state<{ top: number; left: number } | null>(null);

  function portal(node: HTMLElement) {
    if (typeof document !== "undefined") {
      document.body.appendChild(node);
    }
    return {
      destroy() {
        node.remove();
      }
    };
  }

  const summary = $derived(summarizeRunContextUsage(events, { model, focusRunId }));
  const numFmt = $derived(new Intl.NumberFormat(localeInfo.value));
  const pctFmt = $derived(
    new Intl.NumberFormat(localeInfo.value, { style: "percent", maximumFractionDigits: 1 })
  );

  const leadingPercent = $derived(
    displayMode === "used" ? summary.context.usedPercent : summary.context.remainingPercent
  );
  const leadingTokens = $derived(
    displayMode === "used" ? summary.context.usedTokens : summary.context.remainingTokens
  );
  const leadingRatio = $derived(
    displayMode === "used" ? summary.context.usedRatio : summary.context.remainingRatio
  );

  const ringColorClass = $derived(
    summary.context.level === "critical"
      ? "text-danger"
      : summary.context.level === "warning"
        ? "text-warning"
        : "text-accent"
  );

  const selectedUsage: UsageSnapshot = $derived(
    scope === "request" ? summary.lastRequest : scope === "turn" ? summary.turn : summary.session
  );
  const selectedInputTotal = $derived(
    selectedUsage.inputTokens + selectedUsage.cacheReadTokens + selectedUsage.cacheWriteTokens
  );
  const selectedCacheRate = $derived(calculateCacheRate(selectedUsage));
  const turnTotal = $derived(contextOccupancyTokens(summary.turn));

  function updatePosition() {
    if (!triggerEl || !popoverEl || typeof window === "undefined") return;
    const rect = triggerEl.getBoundingClientRect();
    const popRect = popoverEl.getBoundingClientRect();
    const margin = 12;
    const width = popRect.width || 310;
    const height = popRect.height || 340;
    let left = rect.right - width;
    if (left < margin) left = margin;
    if (left + width > window.innerWidth - margin) {
      left = Math.max(margin, window.innerWidth - width - margin);
    }
    let top = rect.bottom + 8;
    if (top + height > window.innerHeight - margin) {
      top = Math.max(margin, rect.top - height - 8);
    }
    pos = { top, left };
  }

  function toggle() {
    open = !open;
    if (!open) pos = null;
  }

  $effect(() => {
    if (!open || typeof window === "undefined") return;
    updatePosition();
    const raf = requestAnimationFrame(updatePosition);
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (!target) return;
      if (rootEl?.contains(target) || triggerEl?.contains(target) || popoverEl?.contains(target)) return;
      open = false;
      pos = null;
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        open = false;
        pos = null;
        triggerEl?.focus();
      }
    };
    const onResize = () => updatePosition();
    window.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("keydown", onKeyDown, true);
    window.addEventListener("resize", onResize);
    window.addEventListener("scroll", onResize, true);
    return () => {
      cancelAnimationFrame(raf);
      window.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("keydown", onKeyDown, true);
      window.removeEventListener("resize", onResize);
      window.removeEventListener("scroll", onResize, true);
    };
  });
</script>

{#if summary.hasUsage}
  <div bind:this={rootEl} class="relative inline-flex items-center" data-context-usage-ring data-level={summary.context.level}>
    <button
      bind:this={triggerEl}
      type="button"
      class="inline-flex items-center gap-1.5 rounded-full border border-border bg-subtle px-2 py-0.5 text-2xs font-medium text-text-secondary transition hover:border-accent hover:text-text {compact ? 'h-6' : 'h-7'}"
      aria-haspopup="dialog"
      aria-expanded={open}
      title={t("contextUsage.triggerTitle", {
        percent: leadingPercent,
        tokens: formatCompactTokenCount(leadingTokens)
      })}
      onclick={toggle}
    >
      <svg
        class="size-4 -rotate-90 {ringColorClass}"
        viewBox="0 0 24 24"
        aria-hidden="true"
      >
        <circle
          cx="12"
          cy="12"
          r={CONTEXT_RING_RADIUS}
          fill="none"
          stroke="currentColor"
          stroke-opacity="0.2"
          stroke-width="2.6"
        />
        <circle
          cx="12"
          cy="12"
          r={CONTEXT_RING_RADIUS}
          fill="none"
          stroke="currentColor"
          stroke-width="2.6"
          stroke-linecap="round"
          stroke-dasharray={CONTEXT_RING_CIRCUMFERENCE}
          stroke-dashoffset={CONTEXT_RING_CIRCUMFERENCE * (1 - leadingRatio)}
        />
      </svg>
      <span class="tabular-nums">{leadingPercent}%</span>
    </button>

    {#if open}
      <div
        bind:this={popoverEl}
        use:portal
        role="dialog"
        aria-label={t("contextUsage.title")}
        class="fixed z-50 w-[312px] max-w-[calc(100vw-24px)] rounded-xl border border-border bg-surface p-3.5 text-xs text-text shadow-2xl"
        style={pos ? `top:${pos.top}px;left:${pos.left}px;` : "visibility:hidden;top:0;left:0;"}
      >
        <!-- Heading + display mode toggle -->
        <div class="flex items-baseline justify-between gap-2">
          <button
            type="button"
            class="-ml-1.5 inline-flex cursor-pointer items-center gap-1.5 rounded-md border-0 bg-transparent px-1.5 py-0.5 text-left text-sm font-semibold text-text underline decoration-border-strong decoration-dashed underline-offset-4 transition hover:bg-subtle hover:text-accent hover:decoration-accent"
            title={t("contextUsage.toggleDisplayHint")}
            onclick={() => (displayMode = displayMode === "used" ? "remaining" : "used")}
          >
            <span>
              {displayMode === "used"
                ? t("contextUsage.usedSummary", { count: formatCompactTokenCount(leadingTokens) })
                : t("contextUsage.remainingSummary", { count: formatCompactTokenCount(leadingTokens) })}
            </span>
            <ArrowLeftRight size={12} class="shrink-0 text-text-muted" aria-hidden="true" />
          </button>
          <strong class="text-sm font-semibold tabular-nums {ringColorClass}">{leadingPercent}%</strong>
        </div>

        <!-- Context window row + capacity bar -->
        <div class="mt-2 flex items-center justify-between gap-2 text-2xs text-text-secondary">
          <span>{t("contextUsage.contextWindow")}</span>
          <span class="tabular-nums font-medium text-text">
            {formatCompactTokenCount(summary.context.usedTokens)} / {summary.contextWindowEstimated ? "≈ " : ""}{formatCompactTokenCount(summary.contextWindow)}
            <span class="ml-1 text-text-muted">({summary.context.usedPercent}%)</span>
          </span>
        </div>
        <div class="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-subtle" aria-hidden="true">
          <div
            class="h-full rounded-full transition-all {summary.context.level === 'critical' ? 'bg-danger' : summary.context.level === 'warning' ? 'bg-warning' : 'bg-accent'}"
            style={`width:${Math.min(summary.context.usedPercent, 100)}%`}
          ></div>
        </div>
        {#if summary.context.level === "warning" || summary.context.level === "critical"}
          <p
            class="mt-2 flex items-start gap-1.5 rounded-md border px-2 py-1.5 text-[11px] leading-snug {summary.context.level === 'critical' ? 'border-danger/35 bg-danger-subtle text-danger' : 'border-warning/35 bg-warning-subtle text-warning'}"
            role="status"
          >
            <CircleAlert size={13} class="mt-0.5 shrink-0" aria-hidden="true" />
            <span>{t("issues.sessionCompacting")} · {t("issues.sessionCompactingDesc")}</span>
          </p>
        {/if}

        <!-- KPIs: Turn total + Throughput -->
        <div class="mt-3 grid grid-cols-2 gap-2 rounded-lg border border-border/70 bg-subtle/60 p-2">
          <div>
            <div class="text-2xs text-text-muted">{t("contextUsage.turnTotal")}</div>
            <div class="mt-0.5 text-xs font-semibold tabular-nums">{formatCompactTokenCount(turnTotal)}</div>
          </div>
          <div>
            <div class="text-2xs text-text-muted">{t("contextUsage.throughput")}</div>
            <div class="mt-0.5 text-xs font-semibold tabular-nums">
              {summary.throughputTokPerSec !== undefined
                ? `${summary.throughputTokPerSec.toFixed(1)} tok/s`
                : "—"}
            </div>
          </div>
        </div>

        <!-- Scope segmented control -->
        <div class="mt-3 grid grid-cols-3 gap-1 rounded-lg bg-subtle p-0.5 text-2xs" role="tablist" aria-label={t("contextUsage.scopeLabel")}>
          {#each ([
            ["request", t("contextUsage.scopeRequest")],
            ["turn", t("contextUsage.scopeTurn")],
            ["session", t("contextUsage.scopeSession")]
          ] as const) as [key, label]}
            <button
              type="button"
              role="tab"
              aria-selected={scope === key}
              class="rounded-md px-2 py-1 font-medium transition {scope === key ? 'bg-surface text-text shadow-xs' : 'text-text-muted hover:text-text'}"
              onclick={() => (scope = key)}
            >
              {label}
            </button>
          {/each}
        </div>

        <!-- Detailed token buckets (PI-Desktop UsageDetails style) -->
        <div class="mt-3 space-y-2 border-t border-border/70 pt-2.5 text-2xs">
          <div class="flex items-center justify-between">
            <span class="font-medium text-text-secondary">
              {scope === "request" ? t("contextUsage.detailsHeading") : t("contextUsage.detailsCumulativeHeading")}
            </span>
            <span class="tabular-nums">
              <span class="mr-1 text-text-muted">{t("contextUsage.total")}</span>
              <strong class="text-xs text-text">{numFmt.format(selectedUsage.totalTokens)}</strong>
            </span>
          </div>

          <!-- Input bucket -->
          <div class="space-y-1">
            <div class="flex items-center justify-between">
              <span class="inline-flex items-center gap-1.5 text-text-secondary">
                <span class="size-1.5 rounded-full bg-accent"></span>{t("contextUsage.input")}
              </span>
              <span class="tabular-nums font-medium">{numFmt.format(selectedInputTotal)}</span>
            </div>
            {#if selectedUsage.cacheReadTokens > 0 || selectedUsage.cacheWriteTokens > 0}
              <div class="flex items-center justify-between pl-3 text-text-muted">
                <span class="inline-flex items-center gap-1.5">
                  <span class="size-1.5 rounded-full bg-success"></span>{t("contextUsage.cacheRead")}
                </span>
                <span class="tabular-nums">{numFmt.format(selectedUsage.cacheReadTokens)}</span>
              </div>
              <div class="flex items-center justify-between pl-3 text-text-muted">
                <span class="inline-flex items-center gap-1.5">
                  <span class="size-1.5 rounded-full bg-warning"></span>{t("contextUsage.cacheMiss")}
                </span>
                <span class="tabular-nums">{numFmt.format(selectedUsage.inputTokens)}</span>
              </div>
              {#if selectedUsage.cacheWriteTokens > 0}
                <div class="flex items-center justify-between pl-3 text-text-muted">
                  <span class="inline-flex items-center gap-1.5">
                    <span class="size-1.5 rounded-full bg-info"></span>{t("contextUsage.cacheWrite")}
                  </span>
                  <span class="tabular-nums">{numFmt.format(selectedUsage.cacheWriteTokens)}</span>
                </div>
              {/if}
            {/if}
          </div>

          <!-- Output bucket -->
          <div class="space-y-1">
            <div class="flex items-center justify-between">
              <span class="inline-flex items-center gap-1.5 text-text-secondary">
                <span class="size-1.5 rounded-full bg-info"></span>{t("contextUsage.output")}
              </span>
              <span class="tabular-nums font-medium">{numFmt.format(selectedUsage.outputTokens)}</span>
            </div>
            {#if selectedUsage.reasoningTokens > 0 && selectedUsage.reasoningTokens <= selectedUsage.outputTokens}
              <div class="flex items-center justify-between pl-3 text-text-muted">
                <span>{t("contextUsage.reasoning")}</span>
                <span class="tabular-nums">{numFmt.format(selectedUsage.reasoningTokens)}</span>
              </div>
              <div class="flex items-center justify-between pl-3 text-text-muted">
                <span>{t("contextUsage.reply")}</span>
                <span class="tabular-nums">{numFmt.format(selectedUsage.outputTokens - selectedUsage.reasoningTokens)}</span>
              </div>
            {/if}
          </div>

          <!-- Cache hit bar -->
          {#if selectedCacheRate !== undefined && selectedInputTotal > 0}
            <div class="space-y-1 border-t border-border/60 pt-2">
              <div class="flex items-center justify-between">
                <span class="inline-flex items-center gap-1 text-text-secondary">
                  <Zap size={11} class="text-success" />{t("contextUsage.cacheRate")}
                </span>
                <strong class="tabular-nums text-success">{pctFmt.format(selectedCacheRate / 100)}</strong>
              </div>
              <div class="flex h-1.5 w-full overflow-hidden rounded-full bg-subtle" aria-hidden="true">
                {#if selectedUsage.cacheReadTokens > 0}
                  <span class="bg-success" style={`flex-grow:${selectedUsage.cacheReadTokens}`}></span>
                {/if}
                {#if selectedUsage.cacheWriteTokens > 0}
                  <span class="bg-info" style={`flex-grow:${selectedUsage.cacheWriteTokens}`}></span>
                {/if}
                {#if selectedUsage.inputTokens > 0}
                  <span class="bg-warning/75" style={`flex-grow:${selectedUsage.inputTokens}`}></span>
                {/if}
              </div>
            </div>
          {/if}

          <!-- Tool calls footprint -->
          <div class="flex items-center justify-between border-t border-border/60 pt-2 text-text-muted">
            <span>{t("contextUsage.tools")}</span>
            <span class="tabular-nums text-text-secondary">
              {summary.tools.calls > 0
                ? t("contextUsage.toolsSummary", {
                    calls: summary.tools.calls,
                    tokens: formatCompactTokenCount(summary.tools.estimatedTokens)
                  })
                : t("contextUsage.noTools")}
            </span>
          </div>
        </div>
      </div>
    {/if}
  </div>
{/if}
