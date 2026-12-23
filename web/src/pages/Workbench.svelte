<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import {
    Activity,
    AlertCircle,
    Bot,
    CalendarClock,
    ChevronDown,
    ChevronUp,
    FolderKanban,
    ListTodo,
    ShieldAlert
  } from "lucide-svelte";
  import Link from "../components/Link.svelte";
  import PersonalAssistant from "../components/PersonalAssistant.svelte";
  import StatusBadge from "../components/StatusBadge.svelte";
  import { api } from "../lib/api";
  import { formatTime } from "../lib/helpers";
  import { t } from "../lib/i18n.svelte";
  import { onboardingOverlay, requestOnboarding } from "../lib/onboardingOverlay.svelte";
  import type { WorkbenchOverview } from "../lib/types";
  import { useConsole } from "./shared.svelte";

  const context = useConsole();
  let pulseExpanded = $state(false);

  const overview = createQuery<WorkbenchOverview | null>(() => ({
    queryKey: ["workbench-overview"],
    queryFn: async ({ signal }) => {
      try {
        return await api<WorkbenchOverview>("/workbench/overview", { signal });
      } catch {
        // Gracefully degrade when the overview endpoint is unavailable.
        return null;
      }
    },
    refetchInterval: onboardingOverlay.requested ? false : 4_000
  }));

  const projects = $derived(overview.data?.projects ?? []);
  const activeRuns = $derived(overview.data?.active_runs ?? []);
  const pendingApprovals = $derived(overview.data?.pending_approvals ?? []);
  const recentOpenIssues = $derived(overview.data?.recent_open_issues ?? []);

  const totalProjects = $derived(
    overview.data ? projects.length : context.projects.length
  );
  const configuredAgentsCount = $derived(
    overview.data ? overview.data.configured_agents_count : 0
  );
  const enabledSchedulesCount = $derived(
    overview.data ? overview.data.enabled_schedules_count : 0
  );
  const openIssueCount = $derived(
    projects.reduce((sum, item) => sum + (item.open_issue_count ?? 0), 0) ||
      recentOpenIssues.length
  );
  const projectsWithOpenIssues = $derived(
    projects.filter((item) => (item.open_issue_count ?? 0) > 0).length ||
      new Set(recentOpenIssues.map((item) => item.project_id)).size
  );

  const hasLiveActivity = $derived(
    activeRuns.length > 0 || pendingApprovals.length > 0 || openIssueCount > 0
  );
  const needsModelSetup = $derived(
    Boolean(overview.data && overview.data.configured_agents_count === 0)
  );

  function issueHref(projectId: string, issueId?: string): string {
    const params = new URLSearchParams();
    if (projectId) params.set("project", projectId);
    if (issueId) params.set("issue", issueId);
    const qs = params.toString();
    return qs ? `/issues?${qs}` : "/issues";
  }
</script>

<div class="flex h-full min-h-0 min-w-0 flex-col bg-surface" data-workbench>
  <!-- Cross-Project Live Pulse Bar -->
  <section
    class="shrink-0 border-b border-border/80 bg-surface-subtle/40 px-5 py-2 max-md:px-4"
    aria-label={t("workbench.personal.pulseRegion")}
    data-workbench-pulse
  >
    <div class="flex min-w-0 flex-wrap items-center justify-between gap-2">
      <div class="flex min-w-0 flex-wrap items-center gap-2">
        {#if hasLiveActivity}
          {#if activeRuns.length > 0}
            <button
              type="button"
              class="inline-flex h-7 cursor-pointer items-center gap-1.5 rounded-full border border-accent/40 bg-accent-subtle px-2.5 text-xs font-medium text-accent transition hover:opacity-90"
              aria-expanded={pulseExpanded}
              onclick={() => {
                pulseExpanded = !pulseExpanded;
              }}
            >
              <span class="size-1.5 rounded-full bg-accent animate-pulse" aria-hidden="true"></span>
              <Activity size={12} />
              <span>{t("workbench.personal.pulseActiveRuns", { count: activeRuns.length })}</span>
            </button>
          {/if}

          {#if pendingApprovals.length > 0}
            <button
              type="button"
              class="inline-flex h-7 cursor-pointer items-center gap-1.5 rounded-full border border-warning/50 bg-warning-subtle px-2.5 text-xs font-medium text-warning transition hover:opacity-90"
              aria-expanded={pulseExpanded}
              onclick={() => {
                pulseExpanded = !pulseExpanded;
              }}
            >
              <ShieldAlert size={12} />
              <span>{t("workbench.personal.pulsePendingApprovals", { count: pendingApprovals.length })}</span>
            </button>
          {/if}

          {#if openIssueCount > 0}
            <button
              type="button"
              class="inline-flex h-7 cursor-pointer items-center gap-1.5 rounded-full border border-border bg-surface px-2.5 text-xs text-text-secondary transition hover:bg-surface-hover hover:text-text"
              aria-expanded={pulseExpanded}
              onclick={() => {
                pulseExpanded = !pulseExpanded;
              }}
            >
              <ListTodo size={12} class="text-accent" />
              <span>
                {t("workbench.personal.pulseOpenIssues", {
                  count: openIssueCount,
                  projects: Math.max(1, projectsWithOpenIssues)
                })}
              </span>
            </button>
          {/if}
        {:else}
          <span class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border/80 bg-surface px-2.5 text-xs text-muted">
            <FolderKanban size={12} />
            <span>
              {t("workbench.personal.pulseReady", {
                projects: totalProjects,
                agents: configuredAgentsCount
              })}
            </span>
          </span>

          {#if enabledSchedulesCount > 0}
            <Link
              to="/schedules"
              class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border/80 bg-surface px-2.5 text-xs text-muted hover:bg-surface-hover hover:text-text"
            >
              <CalendarClock size={12} />
              <span>{t("workbench.personal.pulseSchedules", { count: enabledSchedulesCount })}</span>
            </Link>
          {/if}

          {#if needsModelSetup}
            <button
              type="button"
              class="inline-flex h-7 cursor-pointer items-center gap-1.5 rounded-full border border-warning/50 bg-warning-subtle px-2.5 text-xs font-medium text-warning transition hover:opacity-90"
              onclick={requestOnboarding}
            >
              <AlertCircle size={12} />
              <span>{t("onboarding.homeModelNeeded")}</span>
            </button>
          {/if}
        {/if}
      </div>

      {#if hasLiveActivity}
        <button
          type="button"
          class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border-0 bg-transparent px-2 text-xs text-muted transition hover:bg-surface-hover hover:text-text"
          aria-expanded={pulseExpanded}
          onclick={() => {
            pulseExpanded = !pulseExpanded;
          }}
        >
          <span>{t(pulseExpanded ? "workbench.personal.pulseCollapse" : "workbench.personal.pulseExpand")}</span>
          {#if pulseExpanded}
            <ChevronUp size={13} />
          {:else}
            <ChevronDown size={13} />
          {/if}
        </button>
      {/if}
    </div>

    {#if pulseExpanded && hasLiveActivity}
      <div
        class="mt-2.5 grid grid-cols-3 gap-3 border-t border-border/70 pt-2.5 max-lg:grid-cols-1"
        data-workbench-pulse-panel
      >
        <!-- Active runs -->
        {#if activeRuns.length > 0}
          <div class="min-w-0 rounded-lg border border-border bg-surface p-2.5">
            <h2 class="m-0 mb-2 flex items-center gap-1.5 text-2xs font-semibold uppercase tracking-wide text-muted">
              <Activity size={12} class="text-accent" />{t("workbench.personal.pulseActiveRunsTitle")}
            </h2>
            <ul class="m-0 list-none space-y-1.5 p-0">
              {#each activeRuns.slice(0, 5) as run (run.id)}
                <li class="min-w-0">
                  <Link
                    to={issueHref(run.project_id, run.issue_id)}
                    class="flex items-center justify-between gap-2 rounded-md px-2 py-1.5 text-xs text-text hover:bg-surface-hover"
                  >
                    <span class="min-w-0 truncate">
                      <span class="font-medium">{run.issue_title || run.agent_name || run.id}</span>
                      <span class="ml-1.5 text-2xs text-muted">{run.project_name}</span>
                    </span>
                    <StatusBadge status={run.status} />
                  </Link>
                </li>
              {/each}
            </ul>
          </div>
        {/if}

        <!-- Pending approvals -->
        {#if pendingApprovals.length > 0}
          <div class="min-w-0 rounded-lg border border-warning/40 bg-surface p-2.5">
            <h2 class="m-0 mb-2 flex items-center gap-1.5 text-2xs font-semibold uppercase tracking-wide text-warning">
              <ShieldAlert size={12} />{t("workbench.personal.pulseApprovalsTitle")}
            </h2>
            <ul class="m-0 list-none space-y-1.5 p-0">
              {#each pendingApprovals.slice(0, 5) as item (item.id)}
                <li class="min-w-0">
                  <Link
                    to={issueHref(item.project_id)}
                    class="flex items-center justify-between gap-2 rounded-md px-2 py-1.5 text-xs text-text hover:bg-surface-hover"
                  >
                    <span class="min-w-0 truncate">
                      <span class="font-medium">{item.tool_name}</span>
                      {#if item.summary}
                        <span class="ml-1.5 text-2xs text-muted">{item.summary}</span>
                      {/if}
                    </span>
                    <span class="shrink-0 text-2xs text-warning">{item.risk}</span>
                  </Link>
                </li>
              {/each}
            </ul>
          </div>
        {/if}

        <!-- Recent open issues -->
        {#if recentOpenIssues.length > 0}
          <div class="min-w-0 rounded-lg border border-border bg-surface p-2.5">
            <h2 class="m-0 mb-2 flex items-center gap-1.5 text-2xs font-semibold uppercase tracking-wide text-muted">
              <Bot size={12} class="text-accent" />{t("workbench.personal.pulseOpenIssuesTitle")}
            </h2>
            <ul class="m-0 list-none space-y-1.5 p-0">
              {#each recentOpenIssues.slice(0, 5) as issue (issue.id)}
                <li class="min-w-0">
                  <Link
                    to={issueHref(issue.project_id, issue.id)}
                    class="flex items-center justify-between gap-2 rounded-md px-2 py-1.5 text-xs text-text hover:bg-surface-hover"
                  >
                    <span class="min-w-0 truncate">
                      <span class="font-medium">{issue.title?.trim() || t("issues.untitled")}</span>
                      <span class="ml-1.5 text-2xs text-muted">{issue.project_name}</span>
                    </span>
                    <span class="shrink-0 text-2xs text-muted">{formatTime(issue.updated_at)}</span>
                  </Link>
                </li>
              {/each}
            </ul>
          </div>
        {/if}
      </div>
    {/if}
  </section>

  <!-- Primary Lumi Personal Assistant Chat -->
  <div class="min-h-0 min-w-0 flex-1 overflow-hidden">
    <PersonalAssistant />
  </div>
</div>
