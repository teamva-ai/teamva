import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { applyLocale, t } from "../lib/i18n.svelte";
import { queryClient } from "../lib/query";
import ConsolePageTestHost from "../test/ConsolePageTestHost.svelte";
import Onboarding from "./Onboarding.svelte";

const now = "2026-10-22T00:00:00Z";
const computer = {
  id: "computer-test",
  version: 1,
  created_at: now,
  updated_at: now,
  user_id: "user-test",
  name: "This Mac",
  platform: "darwin",
  architecture: "arm64",
  fingerprint: "test",
  computer_use_enabled: false,
  status: "online"
};
const service = {
  id: "service-opencode",
  computer_id: computer.id,
  provider: "opencode",
  provider_version: "2.0.18",
  status: "ready",
  login_status: "authenticated",
  capabilities: { read_only: true, file_bridge: true, models: ["native/default"] }
};
const defaultProject = {
  id: "proj-default",
  computer_id: computer.id,
  name: "默认项目",
  is_default: true,
  version: 1,
  created_at: now,
  updated_at: now
};

function mock(options: { hasReadyService?: boolean; configured?: boolean; failDismiss?: boolean } = {}) {
  const calls: Array<{ path: string; method: string; body?: unknown }> = [];
  let failDismiss = options.failDismiss;
  const hasReady = options.hasReadyService ?? true;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      const method = init?.method ?? "GET";
      calls.push({ path, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      let data: unknown = { items: [] };
      if (path.endsWith("/computers")) data = { items: [computer] };
      else if (path.endsWith("/agent-services")) data = { items: hasReady ? [service] : [] };
      else if (path.endsWith("/agents") && method === "GET") {
        data = {
          items: [
            {
              id: "agt-lumi",
              name: "Lumi",
              version: 1,
              computer_id: computer.id,
              agent_service_id: options.configured ? service.id : "",
              model: options.configured ? "native/default" : "",
              current_revision_id: options.configured ? "revision-lumi" : "",
              system_role: "general"
            }
          ]
        };
      } else if (path.endsWith("/agents/agt-lumi") && method === "PATCH") {
        const body = init?.body ? JSON.parse(String(init.body)) : {};
        data = {
          id: "agt-lumi",
          name: "Lumi",
          version: 2,
          computer_id: computer.id,
          agent_service_id: body.agent_service_id,
          model: body.model,
          current_revision_id: "revision-lumi-2",
          system_role: "general"
        };
      } else if (path.includes("/projects") && !path.includes("/resources")) {
        data = { items: [defaultProject] };
      } else if (path.endsWith("/system/onboarding")) {
        if (failDismiss) return new Response(JSON.stringify({ error: { code: "service_unavailable" } }), { status: 503 });
        data = { needed: false, dismissed: true };
      }
      return new Response(JSON.stringify({ data }), { headers: { "Content-Type": "application/json" } });
    })
  );
  return { calls, recover: () => { failDismiss = false; } };
}

beforeEach(() => applyLocale("en-US"));
afterEach(() => {
  cleanup();
  queryClient.clear();
  vi.unstubAllGlobals();
  window.history.replaceState({}, "", "/");
});

describe("3-step onboarding with Lumi model configuration and explicit skip confirmation", () => {
  it("guides through Welcome -> Model setup (saves Lumi via PATCH) -> Workspace -> /workbench", async () => {
    const { calls } = mock({ hasReadyService: true, configured: false });
    render(ConsolePageTestHost, { page: Onboarding });

    // Step 1: Welcome
    await screen.findByRole("heading", { name: t("onboarding.welcomeHeadline") });
    expect(screen.getAllByRole("listitem").filter((item) => item.closest("ol"))).toHaveLength(3);
    await fireEvent.click(screen.getByRole("button", { name: t("onboarding.startSetup") }));

    // Step 2: Configure Lumi model
    await screen.findByRole("heading", { name: t("onboarding.modelHeading") });
    const saveBtn = screen.getByRole("button", { name: t("onboarding.saveModelAndContinue") });
    await waitFor(() => expect(saveBtn).toBeEnabled());
    await fireEvent.click(saveBtn);

    // Step 3: Connect folder -> Finish to /workbench
    await screen.findByRole("heading", { name: t("onboarding.workspaceHeading") });
    const patchCall = calls.find((c) => c.path.endsWith("/agents/agt-lumi") && c.method === "PATCH");
    expect(patchCall).toBeDefined();
    expect(patchCall?.body).toMatchObject({ agent_service_id: service.id, model: "native/default" });

    await fireEvent.click(screen.getByRole("button", { name: t("onboarding.enterWorkspace") }));
    await waitFor(() => expect(window.location.pathname).toBe("/workbench"));
    expect(calls.some((c) => c.path.endsWith("/system/onboarding") && c.method === "PUT")).toBe(true);
  });

  it("blocks Save when no ready engine exists and requires explicit confirmation to skip model setup", async () => {
    const { calls } = mock({ hasReadyService: false, configured: false });
    render(ConsolePageTestHost, { page: Onboarding });
    await screen.findByRole("heading", { name: t("onboarding.welcomeHeadline") });
    await fireEvent.click(screen.getByRole("button", { name: t("onboarding.startSetup") }));

    await screen.findByRole("heading", { name: t("onboarding.modelHeading") });
    expect(screen.getByRole("button", { name: t("onboarding.saveModelAndContinue") })).toBeDisabled();

    // Clicking "Skip for now, browse only" must show explicit confirmation instead of skipping immediately
    await fireEvent.click(screen.getByRole("button", { name: t("onboarding.skipModelLink") }));
    expect(screen.getByText(t("onboarding.skipModelConfirmTitle"))).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: t("onboarding.modelHeading") })).toBeInTheDocument();

    // Confirm skip advances to Step 3 without mutating Lumi
    await fireEvent.click(screen.getByRole("button", { name: t("onboarding.skipModelConfirmBtn") }));
    await screen.findByRole("heading", { name: t("onboarding.workspaceHeading") });
    expect(calls.some((c) => c.method === "PATCH")).toBe(false);
  });

  it("keeps focus, traps Tab, restores inert background, and does not treat Escape as Skip", async () => {
    const { calls } = mock();
    const opener = document.createElement("button");
    document.body.append(opener);
    opener.focus();
    const view = render(ConsolePageTestHost, { page: Onboarding });
    try {
      const heading = await screen.findByRole("heading", { name: t("onboarding.welcomeHeadline") });
      await waitFor(() => expect(heading).toHaveFocus());
      expect(opener).toHaveAttribute("inert");
      const dialog = screen.getByRole("dialog");
      const focusables = [...dialog.querySelectorAll<HTMLElement>("a[href],button,input,select,textarea")].filter(
        (element) => !element.matches(":disabled") && element.tabIndex >= 0
      );
      const first = focusables[0];
      const last = focusables.at(-1)!;
      last.focus();
      await fireEvent.keyDown(last, { key: "Tab" });
      expect(first).toHaveFocus();
      first.focus();
      await fireEvent.keyDown(first, { key: "Tab", shiftKey: true });
      expect(last).toHaveFocus();
      await fireEvent.keyDown(last, { key: "Escape" });
      await fireEvent.mouseDown(dialog.parentElement!);
      expect(calls.some((call) => call.path.endsWith("/system/onboarding"))).toBe(false);
    } finally {
      view.unmount();
      expect(opener).not.toHaveAttribute("inert");
      expect(opener).toHaveFocus();
      opener.remove();
    }
  });

  it("keeps the guide open if completion cannot be persisted and allows retry", async () => {
    const state = mock({ failDismiss: true, configured: true });
    render(ConsolePageTestHost, { page: Onboarding });
    await screen.findByRole("heading", { name: t("onboarding.welcomeHeadline") });
    await fireEvent.click(screen.getByRole("button", { name: t("onboarding.startSetup") }));
    await screen.findByRole("heading", { name: t("onboarding.modelHeading") });
    await waitFor(() => expect(screen.getByRole("button", { name: t("onboarding.saveModelAndContinue") })).toBeEnabled());
    await fireEvent.click(screen.getByRole("button", { name: t("onboarding.saveModelAndContinue") }));
    await screen.findByRole("heading", { name: t("onboarding.workspaceHeading") });
    await fireEvent.click(screen.getByRole("button", { name: t("onboarding.enterWorkspace") }));
    await screen.findByRole("alert");
    expect(window.location.pathname).not.toBe("/workbench");
    state.recover();
    await fireEvent.click(screen.getByRole("button", { name: t("onboarding.enterWorkspace") }));
    await waitFor(() => expect(window.location.pathname).toBe("/workbench"));
  });
});
