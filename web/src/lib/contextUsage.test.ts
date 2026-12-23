import { describe, expect, it } from "vitest";
import {
  calculateCacheRate,
  calculateContextUsage,
  formatCompactTokenCount,
  summarizeRunContextUsage
} from "./contextUsage";
import type { RunEvent } from "./types";

function ev(run_id: string, seq: number, event_type: string, payload: Record<string, unknown>, occurred_at: string): RunEvent {
  return { id: `${run_id}-${seq}`, run_id, seq, event_type, payload, occurred_at };
}

describe("contextUsage (PI-Desktop parity)", () => {
  it("parses Antigravity turnUsage and computes occupancy, cache rate, and tool footprint", () => {
    const events: RunEvent[] = [
      ev("r1", 1, "provider.tool", { id: "t1", tool: "read_file", input: { path: "a.txt" }, output: "hello world" }, "2026-12-22T00:00:00Z"),
      ev("r1", 2, "usage.updated", {
        provider_id: "antigravity",
        _meta: {
          antigravity: {
            turnUsage: {
              inputTokens: 20_000,
              cachedReadTokens: 60_000,
              cachedWriteTokens: 0,
              outputTokens: 1_000,
              thoughtTokens: 400,
              totalTokens: 81_000
            }
          }
        }
      }, "2026-12-22T00:00:10Z")
    ];

    const summary = summarizeRunContextUsage(events, { model: "gemini-4-hydrogen-low", focusRunId: "r1" });
    expect(summary.hasUsage).toBe(true);
    expect(summary.contextWindow).toBe(1_000_000);
    expect(summary.contextWindowEstimated).toBe(true);
    expect(summary.context.usedTokens).toBe(81_000);
    expect(summary.context.usedPercent).toBe(8);
    expect(summary.context.level).toBe("comfortable");
    expect(calculateCacheRate(summary.turn)).toBeCloseTo(75, 1);
    expect(summary.throughputTokPerSec).toBeCloseTo(100, 1);
    expect(summary.tools.calls).toBe(1);
    expect(summary.tools.estimatedTokens).toBeGreaterThan(0);
  });

  it("parses Codex delta usage without double-counting cached_input_tokens", () => {
    const events: RunEvent[] = [
      ev("r1", 1, "usage.updated", {
        provider_id: "codex",
        accounting_mode: "delta",
        input_tokens: 15_000,
        cached_input_tokens: 10_000,
        output_tokens: 500,
        reasoning_output_tokens: 100,
        model_context_window: 200_000
      }, "2026-12-22T00:00:00Z"),
      ev("r2", 1, "usage.updated", {
        provider_id: "codex",
        accounting_mode: "delta",
        input_tokens: 180_000,
        cached_input_tokens: 150_000,
        output_tokens: 2_000,
        model_context_window: 200_000
      }, "2026-12-22T00:00:20Z")
    ];

    const summary = summarizeRunContextUsage(events, { model: "gpt-5.6-luna", focusRunId: "r2" });
    expect(summary.contextWindow).toBe(200_000);
    expect(summary.contextWindowEstimated).toBe(false);
    // Latest request r2: uncached 30k + cached 150k + output 2k = 182k / 200k = 91% used (9% remaining -> critical)
    expect(summary.context.usedTokens).toBe(182_000);
    expect(summary.context.usedPercent).toBe(91);
    expect(summary.context.remainingPercent).toBe(9);
    expect(summary.context.level).toBe("critical");
    expect(summary.session.totalTokens).toBe(15_500 + 182_000);
  });

  it("formats compact token counts and threshold levels accurately", () => {
    expect(formatCompactTokenCount(850)).toBe("850");
    expect(formatCompactTokenCount(12_400)).toBe("12.4k");
    expect(formatCompactTokenCount(99_949)).toBe("99.9k");
    expect(formatCompactTokenCount(99_950)).toBe("100k");
    expect(formatCompactTokenCount(999_499)).toBe("999k");
    expect(formatCompactTokenCount(999_500)).toBe("1.0M");
    expect(formatCompactTokenCount(999_950)).toBe("1.0M");
    expect(formatCompactTokenCount(1_000_000)).toBe("1.0M");
    expect(formatCompactTokenCount(9_950_000)).toBe("10M");
    const warn = calculateContextUsage(
      { inputTokens: 80_000, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0, reasoningTokens: 0, totalTokens: 80_000 },
      100_000
    );
    expect(warn.level).toBe("warning");
  });

  it("scopes lastRequest and tool footprint to focusRunId with fallback when focused run has no usage yet", () => {
    const events: RunEvent[] = [
      ev("r1", 1, "provider.tool", { id: "t1", tool: "read_file", input: "a", output: "b" }, "2026-12-22T00:00:00Z"),
      ev("r1", 2, "usage.updated", { input_tokens: 40_000, output_tokens: 1_000, context_window: 200_000 }, "2026-12-22T00:00:05Z"),
      ev("r2", 1, "provider.tool", { id: "t2", tool: "edit_file", input: "c", output: "d" }, "2026-12-22T00:00:10Z"),
      ev("r2", 2, "provider.tool", { id: "t3", tool: "run_cmd", input: "e", output: "f" }, "2026-12-22T00:00:11Z"),
      ev("r2", 3, "usage.updated", { input_tokens: 120_000, output_tokens: 2_000, context_window: 200_000 }, "2026-12-22T00:00:15Z"),
      ev("r3", 1, "provider.tool", { id: "t4", tool: "grep", input: "g", output: "h" }, "2026-12-22T00:00:20Z")
    ];

    const focusedR1 = summarizeRunContextUsage(events, { focusRunId: "r1" });
    expect(focusedR1.lastRequest.inputTokens).toBe(40_000);
    expect(focusedR1.tools.calls).toBe(1);

    // r3 has tool calls but no usage.updated yet, so lastRequest falls back to latest known usage (r2).
    const focusedR3 = summarizeRunContextUsage(events, { focusRunId: "r3" });
    expect(focusedR3.lastRequest.inputTokens).toBe(120_000);
    expect(focusedR3.tools.calls).toBe(1);
  });
});
