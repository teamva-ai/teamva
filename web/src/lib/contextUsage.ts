import type { RunEvent } from "./types";

export const DEFAULT_CONTEXT_WINDOW = 128_000;

export type UsageSnapshot = {
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
  reasoningTokens: number;
  totalTokens: number;
  contextWindow?: number;
};

export type ContextUsageLevel = "comfortable" | "warning" | "critical";

export type ContextUsageMetrics = {
  usedTokens: number;
  remainingTokens: number;
  usedRatio: number;
  remainingRatio: number;
  usedPercent: number;
  remainingPercent: number;
  level: ContextUsageLevel;
};

export type ToolFootprintSummary = {
  calls: number;
  uniqueTools: number;
  estimatedTokens: number;
};

export type RunContextUsageSummary = {
  hasUsage: boolean;
  lastRequest: UsageSnapshot;
  turn: UsageSnapshot;
  session: UsageSnapshot;
  contextWindow: number;
  contextWindowEstimated: boolean;
  context: ContextUsageMetrics;
  throughputTokPerSec?: number;
  durationMs?: number;
  tools: ToolFootprintSummary;
};

function posInt(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) && value > 0
    ? Math.round(value)
    : 0;
}

function firstPosInt(...values: unknown[]): number {
  for (const value of values) {
    const n = posInt(value);
    if (n > 0) return n;
  }
  return 0;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

export function emptyUsage(): UsageSnapshot {
  return {
    inputTokens: 0,
    outputTokens: 0,
    cacheReadTokens: 0,
    cacheWriteTokens: 0,
    reasoningTokens: 0,
    totalTokens: 0
  };
}

/**
 * Matches PI-Desktop's `turnUsageBreakdown` semantics:
 * `totalTokens` is the sum of input + output + cacheRead + cacheWrite when any
 * bucket is present (reasoning tokens are a sub-bucket of output, never double-counted).
 */
export function normalizeUsageSnapshot(raw: Partial<UsageSnapshot>): UsageSnapshot {
  const inputTokens = posInt(raw.inputTokens);
  const outputTokens = posInt(raw.outputTokens);
  const cacheReadTokens = posInt(raw.cacheReadTokens);
  const cacheWriteTokens = posInt(raw.cacheWriteTokens);
  const reasoningTokens = Math.min(posInt(raw.reasoningTokens), outputTokens || posInt(raw.reasoningTokens));
  const bucketSum = inputTokens + outputTokens + cacheReadTokens + cacheWriteTokens;
  const totalTokens = bucketSum > 0 ? bucketSum : posInt(raw.totalTokens);
  const contextWindow = posInt(raw.contextWindow) || undefined;
  return {
    inputTokens,
    outputTokens,
    cacheReadTokens,
    cacheWriteTokens,
    reasoningTokens,
    totalTokens,
    ...(contextWindow ? { contextWindow } : {})
  };
}

/**
 * Context occupancy for a single model request (matches PI-Desktop `contextOccupancyTokens`).
 */
export function contextOccupancyTokens(usage: UsageSnapshot): number {
  const bucketSum =
    posInt(usage.inputTokens) +
    posInt(usage.cacheReadTokens) +
    posInt(usage.cacheWriteTokens) +
    posInt(usage.outputTokens);
  if (bucketSum > 0) return bucketSum;
  return posInt(usage.totalTokens);
}

export function inferContextWindow(model?: string): number {
  const m = (model ?? "").trim().toLowerCase();
  if (!m) return DEFAULT_CONTEXT_WINDOW;
  if (m.includes("gemini")) return 1_000_000;
  if (m.includes("claude")) return 200_000;
  if (m.includes("gpt-6") || m.includes("gpt-5") || m.includes("codex") || m.includes("o3") || m.includes("o4")) {
    return 200_000;
  }
  if (m.includes("gpt-4.1")) return 1_000_000;
  if (m.includes("gpt-4o")) return 128_000;
  if (m.includes("deepseek") || m.includes("qwen")) return 128_000;
  return DEFAULT_CONTEXT_WINDOW;
}

export function calculateContextUsage(
  usage: UsageSnapshot,
  contextWindow: number
): ContextUsageMetrics {
  const safeWindow = posInt(contextWindow) || DEFAULT_CONTEXT_WINDOW;
  const usedTokens = contextOccupancyTokens(usage);
  const usedRatio = Math.min(1, usedTokens / safeWindow);
  const remainingRatio = 1 - usedRatio;
  const usedPercent = Math.round(usedRatio * 100);
  const remainingPercent = 100 - usedPercent;
  const level: ContextUsageLevel =
    remainingPercent <= 10 ? "critical" : remainingPercent <= 25 ? "warning" : "comfortable";

  return {
    usedTokens,
    remainingTokens: Math.max(0, safeWindow - usedTokens),
    usedRatio,
    remainingRatio,
    usedPercent,
    remainingPercent,
    level
  };
}

/**
 * Matches PI-Desktop `calculateCacheRate`: cacheRead / (input + cacheRead + cacheWrite) * 100.
 */
export function calculateCacheRate(usage: UsageSnapshot): number | undefined {
  const totalInput = usage.inputTokens + usage.cacheReadTokens + usage.cacheWriteTokens;
  if (totalInput <= 0 || (usage.cacheReadTokens === 0 && usage.cacheWriteTokens === 0)) {
    return undefined;
  }
  return (usage.cacheReadTokens / totalInput) * 100;
}

export function calculateTokenRate(outputTokens: number, durationMs?: number): number | undefined {
  if (!durationMs || durationMs < 250 || outputTokens <= 0) return undefined;
  return outputTokens / (durationMs / 1000);
}

export function formatCompactTokenCount(value: number): string {
  const n = Math.max(0, Math.round(value));
  if (n >= 999_500) {
    const m = n / 1_000_000;
    return `${m >= 9.95 ? Math.round(m) : m.toFixed(1)}M`;
  }
  if (n >= 1_000) {
    const k = n / 1_000;
    return `${k >= 99.95 ? Math.round(k) : k.toFixed(1)}k`;
  }
  return String(n);
}

function parseUsageEvent(payload: Record<string, unknown>): {
  usage: UsageSnapshot;
  mode: "delta" | "snapshot";
} | null {
  // 1. Antigravity ACP nested _meta.antigravity.turnUsage
  const meta = asRecord(payload._meta);
  const agy = asRecord(meta?.antigravity);
  const turnUsage = asRecord(agy?.turnUsage);
  if (turnUsage) {
    const rawInput = posInt(turnUsage.inputTokens);
    const cacheRead = posInt(turnUsage.cachedReadTokens ?? turnUsage.cacheReadTokens);
    const cacheWrite = posInt(turnUsage.cachedWriteTokens ?? turnUsage.cacheWriteTokens);
    const output = posInt(turnUsage.outputTokens);
    const thought = posInt(turnUsage.thoughtTokens ?? turnUsage.reasoningTokens);
    const total = posInt(turnUsage.totalTokens);
    const ctxWindow = firstPosInt(payload.size, turnUsage.contextWindow);
    return {
      usage: normalizeUsageSnapshot({
        inputTokens: rawInput,
        outputTokens: output,
        cacheReadTokens: cacheRead,
        cacheWriteTokens: cacheWrite,
        reasoningTokens: thought,
        totalTokens: total,
        contextWindow: ctxWindow || undefined
      }),
      mode: "delta"
    };
  }

  // 2. Codex / OpenCode / generic flat usage payload
  const rawInput = posInt(payload.input_tokens ?? payload.inputTokens);
  const cacheRead = posInt(
    payload.cached_input_tokens ?? payload.cache_read_tokens ?? payload.cacheReadTokens
  );
  const cacheWrite = posInt(payload.cache_write_tokens ?? payload.cacheWriteTokens);
  const output = posInt(payload.output_tokens ?? payload.outputTokens);
  const reasoning = posInt(
    payload.reasoning_output_tokens ?? payload.reasoning_tokens ?? payload.reasoningTokens
  );
  const total = posInt(payload.total_tokens ?? payload.totalTokens ?? payload.used);
  const ctxWindow = firstPosInt(
    payload.model_context_window, payload.context_window, payload.contextWindow, payload.size
  );

  if (rawInput + cacheRead + cacheWrite + output + total === 0) {
    return null;
  }

  // Codex reports input_tokens INCLUDING cached_input_tokens; subtract cacheRead so
  // inputTokens represents uncached (miss) input, matching PI-Desktop's 4-bucket sum.
  const isCodex = payload.provider_id === "codex" || payload.cached_input_tokens !== undefined;
  const uncachedInput = isCodex ? Math.max(0, rawInput - cacheRead) : rawInput;
  const mode: "delta" | "snapshot" =
    payload.accounting_mode === "delta" ? "delta" : "snapshot";

  return {
    usage: normalizeUsageSnapshot({
      inputTokens: uncachedInput,
      outputTokens: output,
      cacheReadTokens: cacheRead,
      cacheWriteTokens: cacheWrite,
      reasoningTokens: reasoning,
      totalTokens: total,
      contextWindow: ctxWindow || undefined
    }),
    mode
  };
}

function addUsage(a: UsageSnapshot, b: UsageSnapshot): UsageSnapshot {
  return normalizeUsageSnapshot({
    inputTokens: a.inputTokens + b.inputTokens,
    outputTokens: a.outputTokens + b.outputTokens,
    cacheReadTokens: a.cacheReadTokens + b.cacheReadTokens,
    cacheWriteTokens: a.cacheWriteTokens + b.cacheWriteTokens,
    reasoningTokens: a.reasoningTokens + b.reasoningTokens,
    totalTokens: a.totalTokens + b.totalTokens,
    contextWindow: firstPosInt(b.contextWindow, a.contextWindow) || undefined
  });
}

function serializedLength(value: unknown): number {
  if (typeof value === "string") return value.length;
  if (value === undefined || value === null) return 0;
  try {
    return JSON.stringify(value)?.length ?? 0;
  } catch {
    return String(value).length;
  }
}

/**
 * Aggregates token usage, context occupancy, throughput, and tool footprint
 * across one or more Teamva runs' event streams using PI-Desktop's calculation rules.
 */
export function summarizeRunContextUsage(
  events: readonly RunEvent[],
  options: { model?: string; focusRunId?: string } = {}
): RunContextUsageSummary {
  let hasUsage = false;
  let overallLastRequest = emptyUsage();
  let targetLastRequest = emptyUsage();
  let hasTargetUsage = false;
  let turn = emptyUsage();
  let session = emptyUsage();
  let overallReportedWindow: number | undefined;
  let targetReportedWindow: number | undefined;

  const perRunLatest = new Map<string, UsageSnapshot>();
  const runStartMs = new Map<string, number>();
  const runEndMs = new Map<string, number>();
  const allSeenTools = new Map<string, { tool: string; chars: number }>();
  const targetSeenTools = new Map<string, { tool: string; chars: number }>();

  // Sort chronologically by occurred_at / seq so latest request is accurate
  const sorted = [...events].sort((a, b) => {
    const ta = Date.parse(a.occurred_at) || 0;
    const tb = Date.parse(b.occurred_at) || 0;
    if (ta !== tb) return ta - tb;
    return a.seq - b.seq;
  });

  // Deduplicate replayed events by (run_id, seq) before summing delta tokens.
  const deduped: RunEvent[] = [];
  const seenEventKeys = new Set<string>();
  for (const ev of sorted) {
    const key = `${ev.run_id}\u0000${ev.seq}`;
    if (seenEventKeys.has(key)) continue;
    seenEventKeys.add(key);
    deduped.push(ev);
  }

  const hasExplicitFocus = Boolean(options.focusRunId);
  const targetRunId = options.focusRunId || deduped.at(-1)?.run_id;

  for (const ev of deduped) {
    const ts = Date.parse(ev.occurred_at);
    if (Number.isFinite(ts) && ts > 0) {
      if (!runStartMs.has(ev.run_id)) runStartMs.set(ev.run_id, ts);
      runEndMs.set(ev.run_id, ts);
    }

    if (ev.event_type === "provider.tool") {
      const p = ev.payload ?? {};
      const key = `${ev.run_id}:${typeof p.id === "string" && p.id ? p.id : ev.id}`;
      const toolName = typeof p.tool === "string" && p.tool ? p.tool : "tool";
      const chars = serializedLength(p.input) + serializedLength(p.output ?? p.error);
      const entry = { tool: toolName, chars };
      allSeenTools.set(key, entry);
      if (ev.run_id === targetRunId) {
        targetSeenTools.set(key, entry);
      }
      continue;
    }

    if (ev.event_type !== "usage.updated") continue;
    const parsed = parseUsageEvent(ev.payload ?? {});
    if (!parsed) continue;

    hasUsage = true;
    if (parsed.usage.contextWindow) {
      overallReportedWindow = parsed.usage.contextWindow;
      if (ev.run_id === targetRunId) {
        targetReportedWindow = parsed.usage.contextWindow;
      }
    }
    overallLastRequest = parsed.usage;
    if (ev.run_id === targetRunId) {
      targetLastRequest = parsed.usage;
      hasTargetUsage = true;
    }

    if (parsed.mode === "delta") {
      session = addUsage(session, parsed.usage);
      if (ev.run_id === targetRunId) {
        turn = addUsage(turn, parsed.usage);
      }
    } else {
      // Snapshot mode: replace latest for that run
      perRunLatest.set(ev.run_id, parsed.usage);
      if (ev.run_id === targetRunId) {
        turn = parsed.usage;
      }
    }
  }

  for (const snap of perRunLatest.values()) {
    session = addUsage(session, snap);
  }

  const lastRequest = hasExplicitFocus
    ? (hasTargetUsage ? targetLastRequest : overallLastRequest)
    : overallLastRequest;
  const reportedWindow = hasExplicitFocus
    ? (firstPosInt(targetReportedWindow, overallReportedWindow) || undefined)
    : overallReportedWindow;
  const seenTools = hasExplicitFocus ? targetSeenTools : allSeenTools;

  const contextWindow = reportedWindow ?? inferContextWindow(options.model);
  const contextWindowEstimated = !reportedWindow;
  const context = calculateContextUsage(lastRequest, contextWindow);

  let durationMs: number | undefined;
  if (targetRunId && runStartMs.has(targetRunId) && runEndMs.has(targetRunId)) {
    const diff = (runEndMs.get(targetRunId) ?? 0) - (runStartMs.get(targetRunId) ?? 0);
    if (diff > 0) durationMs = diff;
  }
  const throughputTokPerSec = calculateTokenRate(turn.outputTokens, durationMs);

  const uniqueToolNames = new Set<string>();
  let toolChars = 0;
  for (const item of seenTools.values()) {
    uniqueToolNames.add(item.tool);
    toolChars += item.chars;
  }

  return {
    hasUsage,
    lastRequest,
    turn,
    session,
    contextWindow,
    contextWindowEstimated,
    context,
    throughputTokPerSec,
    durationMs,
    tools: {
      calls: seenTools.size,
      uniqueTools: uniqueToolNames.size,
      estimatedTokens: Math.ceil(toolChars / 4)
    }
  };
}
