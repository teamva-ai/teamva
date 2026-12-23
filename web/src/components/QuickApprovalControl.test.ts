import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import QuickApprovalControl from "./QuickApprovalControl.svelte";
import { applyLocale } from "../lib/i18n.svelte";
import type { UserPreferences } from "../lib/types";

describe("QuickApprovalControl dropdown menu", () => {
  afterEach(() => {
    cleanup();
    applyLocale("en-US", false);
  });
  it("opens a menu instead of blind-cycling on click and applies chosen approval mode", async () => {
    applyLocale("zh-CN", false);
    const onChangeMode = vi.fn(async () => ({
      user_id: "u1",
      locale: "zh-CN",
      locale_explicit: true,
      theme: "system",
      allow_write: false,
      approval_mode: "supervised",
      version: 2
    } as UserPreferences));

    render(QuickApprovalControl, {
      props: {
        mode: "full_access",
        onChangeMode
      }
    });

    const trigger = screen.getByRole("button");
    await fireEvent.click(trigger);

    // Clicking the trigger must NOT blind-cycle mode before the user picks an option.
    expect(onChangeMode).not.toHaveBeenCalled();
    expect(screen.getByRole("menu")).toBeTruthy();

    const options = screen.getAllByRole("menuitemradio");
    expect(options).toHaveLength(3);

    await fireEvent.click(options[2]);
    expect(onChangeMode).toHaveBeenCalledWith({ approval_mode: "supervised" });
    expect(screen.queryByRole("menu")).toBeNull();
  });
});
