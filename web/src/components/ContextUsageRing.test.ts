import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it } from "vitest";
import ContextUsageRing from "./ContextUsageRing.svelte";
import { applyLocale } from "../lib/i18n.svelte";
import type { RunEvent } from "../lib/types";

describe("ContextUsageRing component", () => {
  afterEach(() => {
    cleanup();
    applyLocale("en-US", false);
  });
  it("renders the ring percentage and opens the PI-Desktop usage breakdown popover on click", async () => {
    applyLocale("zh-CN", false);
    const events: RunEvent[] = [
      {
        id: "e1",
        run_id: "r1",
        seq: 1,
        event_type: "provider.tool",
        occurred_at: "2026-12-22T00:00:00Z",
        payload: { id: "t1", tool: "read_file", input: { path: "README.md" }, output: "ok" }
      },
      {
        id: "e2",
        run_id: "r1",
        seq: 2,
        event_type: "usage.updated",
        occurred_at: "2026-12-22T00:00:05Z",
        payload: {
          provider_id: "antigravity",
          _meta: {
            antigravity: {
              turnUsage: {
                inputTokens: 25_000,
                cachedReadTokens: 75_000,
                cachedWriteTokens: 0,
                outputTokens: 500,
                thoughtTokens: 150,
                totalTokens: 100_500
              }
            }
          }
        }
      }
    ];

    render(ContextUsageRing, { props: { events, model: "gemini-4-hydrogen-low", focusRunId: "r1" } });
    const trigger = screen.getByRole("button");
    expect(trigger.textContent).toContain("10%");

    await fireEvent.click(trigger);
    const dialog = screen.getByRole("dialog");
    expect(dialog).toBeTruthy();
    expect(dialog.parentElement).toBe(document.body);
    expect(screen.getByText("上下文窗口")).toBeTruthy();
    expect(screen.getByText("缓存命中率")).toBeTruthy();
    expect(screen.getByText("本次请求明细")).toBeTruthy();
    const requestTab = screen.getByRole("tab", { name: "最近请求" });
    const sessionTab = screen.getByRole("tab", { name: "会话累计" });
    expect(requestTab.getAttribute("aria-selected")).toBe("true");
    await fireEvent.click(sessionTab);
    expect(screen.getByText("累计 Token 消耗")).toBeTruthy();

    let bubbleReachedParent = false;
    const bubbleSpy = () => { bubbleReachedParent = true; };
    window.addEventListener("keydown", bubbleSpy);
    try {
      await fireEvent.keyDown(dialog, { key: "Escape" });
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(bubbleReachedParent).toBe(false);
    } finally {
      window.removeEventListener("keydown", bubbleSpy);
    }
  });
});
