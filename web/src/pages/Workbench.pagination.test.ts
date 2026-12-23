import { cleanup, render, screen } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vitest";
import { t } from "../lib/i18n.svelte";
import { queryClient } from "../lib/query";
import ConsolePageTestHost from "../test/ConsolePageTestHost.svelte";
import Workbench from "./Workbench.svelte";

afterEach(() => {
  cleanup();
  queryClient.clear();
  vi.unstubAllGlobals();
  localStorage.clear();
});

it("gracefully degrades when /workbench/overview fails while keeping Lumi Personal Assistant usable", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://teamva.test");
      if (url.pathname === "/v1/workbench/overview") {
        return new Response(JSON.stringify({ error: { code: "not_found" } }), {
          status: 404,
          headers: { "Content-Type": "application/json" }
        });
      }
      if (url.pathname === "/v1/work-assistant") {
        return new Response(
          JSON.stringify({
            data: {
              id: "agent-lumi",
              version: 1,
              created_at: "2026-01-01T00:00:00Z",
              updated_at: "2026-01-01T00:00:00Z",
              name: "Lumi",
              status: "active",
              current_revision_id: "rev-1"
            }
          }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        );
      }
      return new Response(JSON.stringify({ data: { items: [] } }), {
        status: 200,
        headers: { "Content-Type": "application/json" }
      });
    })
  );

  render(ConsolePageTestHost, { page: Workbench });

  expect(
    await screen.findByRole("heading", { name: t("workbench.personal.heroTitle", { agent: "Lumi" }) })
  ).toBeInTheDocument();
  expect(
    screen.getByRole("button", { name: t("workbench.personal.prompt1") })
  ).toBeInTheDocument();
  expect(
    screen.getByRole("region", { name: t("workbench.personal.pulseRegion") })
  ).toBeInTheDocument();
});
