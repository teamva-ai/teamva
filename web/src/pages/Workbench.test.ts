import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { t } from "../lib/i18n.svelte";
import { queryClient } from "../lib/query";
import type { WorkbenchOverview } from "../lib/types";
import ConsolePageTestHost from "../test/ConsolePageTestHost.svelte";
import Workbench from "./Workbench.svelte";

afterEach(() => {
  cleanup();
  queryClient.clear();
  vi.unstubAllGlobals();
  localStorage.clear();
});

function jsonResponse(data: unknown, status = 200) {
  return new Response(JSON.stringify({ data }), {
    status,
    headers: { "Content-Type": "application/json" }
  });
}

const configuredLumi = {
  id: "agent-lumi",
  version: 1,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
  name: "Lumi",
  status: "active",
  current_revision_id: "rev-lumi-1",
  agent_service_id: "svc-1",
  model: "gpt-5"
};

describe("workbench personal assistant and cross-project pulse bar", () => {
  it("renders cross-project live pulse bar, expands details with issue links, and sends quick prompts to personal scope", async () => {
    const overview: WorkbenchOverview = {
      projects: [
        { id: "proj-a", name: "Alpha", open_issue_count: 2, active_run_count: 1 },
        { id: "proj-b", name: "Beta", open_issue_count: 1, active_run_count: 0 }
      ],
      active_runs: [
        {
          id: "run-1",
          project_id: "proj-a",
          project_name: "Alpha",
          issue_id: "issue-1",
          issue_title: "Refactor API",
          agent_id: "agt-1",
          agent_name: "Coder",
          status: "running",
          created_at: "2026-10-20T01:00:00Z"
        }
      ],
      pending_approvals: [
        {
          id: "apr-1",
          project_id: "proj-a",
          run_id: "run-1",
          tool_name: "shell",
          risk: "high",
          summary: "Run migration",
          created_at: "2026-10-20T01:01:00Z"
        }
      ],
      recent_open_issues: [
        {
          id: "issue-2",
          project_id: "proj-b",
          project_name: "Beta",
          title: "Fix sidebar layout",
          status: "open",
          updated_at: "2026-10-20T02:00:00Z"
        }
      ],
      agents_count: 3,
      configured_agents_count: 2,
      schedules_count: 2,
      enabled_schedules_count: 1
    };

    const createdSessions: unknown[] = [];
    const sentMessages: Array<{ path: string; body: unknown; idempotencyKey: string | null }> = [];
    let sessions: Array<Record<string, unknown>> = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(String(input), "http://teamva.test");
        if (url.pathname === "/v1/workbench/overview") {
          return jsonResponse(overview);
        }
        if (url.pathname === "/v1/work-assistant") {
          return jsonResponse(configuredLumi);
        }
        if (url.pathname === "/v1/work-assistant/sessions" && (!init?.method || init.method === "GET")) {
          expect(url.searchParams.get("scope")).toBe("personal");
          return jsonResponse({ items: sessions });
        }
        if (url.pathname === "/v1/work-assistant/sessions" && init?.method === "POST") {
          const payload = JSON.parse(String(init.body));
          createdSessions.push(payload);
          const created = {
            id: "sess-personal-1",
            agent_id: configuredLumi.id,
            title: payload.title,
            created_at: "2026-10-20T03:00:00Z",
            updated_at: "2026-10-20T03:00:00Z"
          };
          sessions = [created];
          return jsonResponse(created, 201);
        }
        if (url.pathname === "/v1/work-assistant/sessions/sess-personal-1/messages" && init?.method === "POST") {
          const headers = new Headers(init.headers);
          sentMessages.push({
            path: url.pathname,
            body: JSON.parse(String(init.body)),
            idempotencyKey: headers.get("Idempotency-Key")
          });
          return jsonResponse({ id: "run-personal-1", status: "queued" }, 202);
        }
        if (url.pathname.endsWith("/messages")) {
          return jsonResponse({ items: [] });
        }
        return jsonResponse({ items: [] });
      })
    );

    render(ConsolePageTestHost, { page: Workbench });

    const pulseRegion = await screen.findByRole("region", {
      name: t("workbench.personal.pulseRegion")
    });
    expect(
      await within(pulseRegion).findByText(t("workbench.personal.pulseActiveRuns", { count: 1 }))
    ).toBeInTheDocument();
    expect(
      within(pulseRegion).getByText(t("workbench.personal.pulsePendingApprovals", { count: 1 }))
    ).toBeInTheDocument();
    expect(
      within(pulseRegion).getByText(
        t("workbench.personal.pulseOpenIssues", { count: 3, projects: 2 })
      )
    ).toBeInTheDocument();

    // Expand compact live pulse panel and check cross-project deep links.
    await fireEvent.click(
      within(pulseRegion).getByRole("button", { name: t("workbench.personal.pulseExpand") })
    );
    const activeRunLink = await within(pulseRegion).findByRole("link", { name: /Refactor API/ });
    expect(activeRunLink).toHaveAttribute("href", "/issues?project=proj-a&issue=issue-1");
    const openIssueLink = within(pulseRegion).getByRole("link", { name: /Fix sidebar layout/ });
    expect(openIssueLink).toHaveAttribute("href", "/issues?project=proj-b&issue=issue-2");

    // Click a quick prompt chip on the empty welcome hero.
    const promptBtn = await screen.findByRole("button", { name: t("workbench.personal.prompt1") });
    await fireEvent.click(promptBtn);

    await waitFor(() => expect(createdSessions).toHaveLength(1));
    expect(createdSessions[0]).toMatchObject({ scope: "personal" });
    await waitFor(() => expect(sentMessages).toHaveLength(1));
    expect(sentMessages[0].body).toEqual({
      body: t("workbench.personal.prompt1"),
      query: {},
      selected_ids: []
    });
    expect(sentMessages[0].idempotencyKey).toBeTruthy();
    expect(localStorage.getItem("teamva-personal-chat-user-test")).toBe("sess-personal-1");
  });

  it("shows minimal idle pulse bar and unconfigured Lumi banner when no model is configured", async () => {
    const idleOverview: WorkbenchOverview = {
      projects: [{ id: "proj-default", name: "默认项目", is_default: true, open_issue_count: 0, active_run_count: 0 }],
      active_runs: [],
      pending_approvals: [],
      recent_open_issues: [],
      agents_count: 1,
      configured_agents_count: 0,
      schedules_count: 0,
      enabled_schedules_count: 0
    };

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), "http://teamva.test");
        if (url.pathname === "/v1/workbench/overview") return jsonResponse(idleOverview);
        if (url.pathname === "/v1/work-assistant") {
          return jsonResponse({ ...configuredLumi, current_revision_id: "" });
        }
        return jsonResponse({ items: [] });
      })
    );

    render(ConsolePageTestHost, { page: Workbench });

    expect(await screen.findByText(t("workbench.personal.unconfiguredTitle"))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("workbench.personal.openOnboarding") })).toBeInTheDocument();
    const configLinks = screen.getAllByRole("link", { name: t("workbench.personal.configureLumi") });
    expect(configLinks[0]).toHaveAttribute("href", "/agents?agent=agent-lumi");
    expect(
      screen.getByText(t("workbench.personal.pulseReady", { projects: 1, agents: 0 }))
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: t("workbench.personal.pulseExpand") })
    ).not.toBeInTheDocument();
  });

  it("shows session selector when multiple sessions exist and invalidates workbench queries when a run settles", async () => {
    let runStatus = "running";
    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), "http://teamva.test");
        if (url.pathname === "/v1/workbench/overview") {
          return jsonResponse({
            projects: [],
            active_runs: [],
            pending_approvals: [],
            recent_open_issues: [],
            agents_count: 1,
            configured_agents_count: 1,
            schedules_count: 0,
            enabled_schedules_count: 0
          } satisfies WorkbenchOverview);
        }
        if (url.pathname === "/v1/work-assistant") return jsonResponse(configuredLumi);
        if (url.pathname === "/v1/work-assistant/sessions") {
          return jsonResponse({
            items: [
              { id: "s1", agent_id: "agent-lumi", title: "Session 1", created_at: "2026-10-20T01:00:00Z", updated_at: "2026-10-20T01:00:00Z" },
              { id: "s2", agent_id: "agent-lumi", title: "Session 2", created_at: "2026-10-19T01:00:00Z", updated_at: "2026-10-19T01:00:00Z" }
            ]
          });
        }
        if (url.pathname === "/v1/work-assistant/sessions/s1/messages") {
          return jsonResponse({
            items: [
              { id: "m1", session_id: "s1", author_kind: "user", body: "Create agent", run_id: "", status: "succeeded", created_at: "2026-10-20T01:00:00Z" },
              { id: "m2", session_id: "s1", author_kind: "agent", body: runStatus === "succeeded" ? "Done!" : "", run_id: "run-99", status: runStatus, created_at: "2026-10-20T01:00:01Z" }
            ]
          });
        }
        return jsonResponse({ items: [] });
      })
    );

    render(ConsolePageTestHost, { page: Workbench });

    const sessionSelect = await screen.findByRole("combobox", {
      name: t("workbench.personal.sessions")
    });
    expect(sessionSelect).toBeInTheDocument();
    await screen.findByText("Create agent");

    // Transition active run -> terminal and verify cross-project invalidations fire.
    runStatus = "succeeded";
    await queryClient.refetchQueries({ queryKey: ["assistant-messages", "s1"] });

    await waitFor(() => {
      const invalidated = invalidateSpy.mock.calls.map((call) => call[0]?.queryKey);
      expect(invalidated).toEqual(
        expect.arrayContaining([
          ["workbench-overview"],
          ["projects"],
          ["issues"],
          ["agents"],
          ["schedules"],
          ["approvals"]
        ])
      );
    });
  });
});
