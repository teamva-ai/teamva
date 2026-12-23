<script lang="ts">
  import { Button, Checkbox, DatePicker, Input, Select, Field, FieldGroup } from "../ui";
  import { createMutation, createQuery } from "@tanstack/svelte-query";
  import {
    Calendar,
    ChevronDown,
    ChevronRight,
    Filter,
    RefreshCw,
    Search,
    Trash2,
    X
  } from "lucide-svelte";
  import { api } from "../lib/api";
  import { localeInfo, t } from "../lib/i18n.svelte";
  import { queryClient } from "../lib/query";
  import { location, setQueryParam } from "../lib/router.svelte";
  import {
    formatLocalDateKey,
    localDayRangeISO,
    parseLocalDateKey,
    type WorkCondition,
    type WorkHeatmap as WorkHeatmapData,
    type WorkPage,
    type WorkQuery,
    type WorkRecord
  } from "../lib/workRecords";
  import WorkHeatmap from "../components/WorkHeatmap.svelte";
  import WorkRecordDetail from "../components/WorkRecordDetail.svelte";
  import ConfirmDialog from "../components/ConfirmDialog.svelte";
  import ErrorNotice from "../components/ErrorNotice.svelte";
  import { useConsole } from "./shared.svelte";

  const context = useConsole();
  const tzOffset = new Date().getTimezoneOffset();

  let search = $state("");
  let from = $state("");
  let until = $state("");
  let projectID = $state("");
  let includeChanges = $state(false);
  let includeNavigation = $state(false);
  let selectedDate = $state("");
  let advanced = $state(false);
  let pageSize = $state(50);
  let query = $state<WorkQuery>({
    filter: { join: "and", conditions: [{ field: "kind", operator: "eq", value: "operation" }] },
    limit: 50
  });
  let expanded = $state<string[]>([]);
  let clearQuery = $state<WorkQuery | null>(null);

  const records = createQuery<WorkPage>(() => ({
    queryKey: ["work-records", query],
    queryFn: () => api("/work-records/query", { body: query }),
    refetchInterval: 5000
  }));

  const heatmap = createQuery<WorkHeatmapData>(() => ({
    queryKey: ["work-records-heatmap", projectID, includeChanges, tzOffset],
    queryFn: async () => {
      const params = new URLSearchParams({
        days: "365",
        tz_offset: String(tzOffset),
        include_changes: includeChanges ? "true" : "false"
      });
      if (projectID) params.set("project_id", projectID);
      try {
        const res = await api<Partial<WorkHeatmapData> | null>(
          `/work-records/heatmap?${params.toString()}`
        );
        return {
          days: Array.isArray(res?.days) ? res.days : [],
          total: typeof res?.total === "number" ? res.total : 0,
          active_days: typeof res?.active_days === "number" ? res.active_days : 0,
          current_streak: typeof res?.current_streak === "number" ? res.current_streak : 0,
          start_date: typeof res?.start_date === "string" ? res.start_date : "",
          end_date: typeof res?.end_date === "string" ? res.end_date : ""
        };
      } catch {
        return {
          days: [],
          total: 0,
          active_days: 0,
          current_streak: 0,
          start_date: "",
          end_date: ""
        };
      }
    },
    refetchInterval: 15000
  }));

  const clear = createMutation(() => ({
    mutationFn: () => api("/work-records/clear", { body: { query: clearQuery, confirm: true } }),
    onSuccess: () => {
      clearQuery = null;
      expanded = [];
      void queryClient.invalidateQueries({ queryKey: ["work-records"] });
      void queryClient.invalidateQueries({ queryKey: ["work-records-heatmap"] });
    }
  }));

  function safeISO(value?: string): string | undefined {
    if (!value) return undefined;
    const d = new Date(value);
    return Number.isFinite(d.getTime()) ? d.toISOString() : undefined;
  }

  function extractTopProjectCondition(filter?: WorkCondition): string {
    if (!filter) return "";
    if (filter.field === "project_id" && filter.operator === "eq") {
      return filter.value ?? "";
    }
    if ((!filter.join || filter.join === "and") && filter.conditions) {
      const proj = filter.conditions.find(
        (c) => c.field === "project_id" && c.operator === "eq" && Boolean(c.value)
      );
      if (proj) return proj.value ?? "";
    }
    return "";
  }

  function buildQuery(): WorkQuery {
    const conditions: WorkCondition[] = [];
    if (!includeNavigation && !includeChanges) {
      conditions.push({ field: "kind", operator: "eq", value: "operation" });
    }
    if (projectID) conditions.push({ field: "project_id", operator: "eq", value: projectID });
    return {
      search,
      from: safeISO(from),
      until: safeISO(until),
      include_changes: includeChanges,
      filter: conditions.length ? { join: "and", conditions } : undefined,
      limit: pageSize,
      offset: 0
    };
  }

  const hasAdvancedFilters = $derived(
    Boolean((!selectedDate && (from || until)) || includeChanges || includeNavigation)
  );

  function clearDeepLinkParams() {
    const params = new URLSearchParams(location.search);
    if (params.has("record")) setQueryParam("record", null, true);
    if (params.has("run")) setQueryParam("run", null, true);
    requested = "";
    requestedRun = "";
  }

  function apply() {
    if (selectedDate) {
      const expected = localDayRangeISO(selectedDate);
      if (!expected || safeISO(from) !== expected.from || safeISO(until) !== expected.until) {
        selectedDate = "";
      }
    }
    query = buildQuery();
    clearDeepLinkParams();
  }

  function selectHeatmapDate(date: string) {
    if (!date) {
      selectedDate = "";
      from = "";
      until = "";
      query = buildQuery();
      clearDeepLinkParams();
      return;
    }
    const range = localDayRangeISO(date);
    if (!range) return;
    selectedDate = date;
    from = range.from;
    until = range.until;
    query = buildQuery();
    clearDeepLinkParams();
  }

  function reset() {
    search = "";
    from = "";
    until = "";
    projectID = "";
    includeChanges = false;
    includeNavigation = false;
    selectedDate = "";
    apply();
  }

  function formatRecordTime(value: string): string {
    const d = new Date(value);
    return Number.isFinite(d.getTime()) ? d.toLocaleString(localeInfo.value) : value;
  }

  function formatRecordClock(value: string): string {
    const d = new Date(value);
    return Number.isFinite(d.getTime())
      ? d.toLocaleTimeString(localeInfo.value, {
          hour: "2-digit",
          minute: "2-digit",
          second: "2-digit"
        })
      : value;
  }

  function formatDateHeading(dateKey: string): string {
    const d = parseLocalDateKey(dateKey);
    if (!d) return dateKey;
    return new Intl.DateTimeFormat(localeInfo.value, {
      year: "numeric",
      month: "long",
      day: "numeric",
      weekday: "short"
    }).format(d);
  }

  function recordLocalDateKey(value: string): string {
    const d = new Date(value);
    return Number.isFinite(d.getTime()) ? formatLocalDateKey(d) : "";
  }

  function toggle(id: string) {
    expanded = expanded.includes(id) ? expanded.filter((v) => v !== id) : [...expanded, id];
  }

  let requested = $state("");
  let requestedRun = $state("");
  $effect(() => {
    const params = new URLSearchParams(location.search);
    const id = params.get("record") ?? "";
    if (!id) {
      requested = "";
    } else if (id !== requested) {
      requested = id;
      selectedDate = "";
      query = {
        filter: { field: "id", operator: "eq", value: id },
        include_changes: true,
        limit: 50
      };
      expanded = [id];
    }
    const run = params.get("run") ?? "";
    if (!run) {
      requestedRun = "";
    } else if (!id && run !== requestedRun) {
      requestedRun = run;
      selectedDate = "";
      query = {
        filter: { field: "run_id", operator: "eq", value: run },
        include_changes: true,
        limit: 50
      };
    }
  });

  const projectName = (record: WorkRecord) => {
    if (!record.project_id) return "";
    return context.projects.find((p) => p.id === record.project_id)?.name ?? "";
  };

  function actorLabel(actorType: string): string {
    if (actorType === "user") return t("issues.you");
    if (actorType === "agent") return t("issues.agent");
    return t("logs.system");
  }

  function actorBadgeClass(actorType: string): string {
    if (actorType === "user") {
      return "border-accent/25 bg-accent-subtle text-accent-text";
    }
    if (actorType === "agent") {
      return "border-success/25 bg-success-subtle text-success";
    }
    return "border-border bg-surface-subtle text-muted";
  }

  function outcomeLabel(outcome: string): string {
    const key = `status.${outcome}`;
    const label = t(key);
    return label.startsWith("status.") ? outcome : label;
  }

  const actionLabel = (record: WorkRecord) => {
    const verb = record.action.split(".").at(-1) ?? "";
    const key =
      (
        {
          created: "create",
          create: "create",
          updated: "update",
          update: "update",
          deleted: "delete",
          delete: "delete",
          forked: "fork",
          fork: "fork",
          message: "send",
          send: "send",
          committed: "commit",
          commit: "commit",
          "merge-worktree": "merge",
          worktree_merged: "merge",
          merged: "merge",
          merge: "merge",
          "create-pr": "createPr",
          pr_created: "createPr",
          validated: "validate",
          validate: "validate",
          rolled_back: "rollback",
          rollback: "rollback",
          decided: "decide",
          decide: "decide",
          archived: "archive",
          archive: "archive",
          restored: "restore",
          restore: "restore",
          paused: "pause",
          pause: "pause",
          resumed: "resume",
          resume: "resume",
          cancelled: "cancel",
          canceled: "cancel",
          cancel: "cancel",
          stopped: "stop",
          stop: "stop",
          run: "run",
          ran: "run",
          triggered: "run",
          started: "run"
        } as Record<string, string>
      )[verb] ?? verb;
    const label = t(`work.${key}`);
    const kind =
      (
        {
          issue: t("shell.issues"),
          comment: t("issues.comment"),
          agent: t("work.agent"),
          project: t("work.project"),
          graph: t("shell.conversations"),
          node: t("shell.conversations"),
          resource: t("shell.resources"),
          memory: t("shell.memories"),
          schedule: t("shell.schedules"),
          inspiration: t("inspirations.title"),
          skill: t("mcp.skillsTab"),
          mcp: t("mcp.tab"),
          approval: t("settings.approvalMode"),
          goal: t("issues.goal"),
          checkpoint: t("gitOps.rollbackShort"),
          run: "Run"
        } as Record<string, string>
      )[record.object_type] ?? record.object_type;
    if (label.startsWith("work.")) return record.action;
    const displayKind = kind || record.kind;
    return displayKind ? t("work.actionWithKind", { verb: label, kind: displayKind }) : label;
  };

  function changePageSize(nextSize: number) {
    pageSize = nextSize;
    query = { ...query, limit: nextSize, offset: 0 };
  }

  const activeLimit = $derived(query.limit ?? pageSize);
  const totalRecords = $derived(records.data?.total ?? 0);
  const rangeStart = $derived(totalRecords > 0 ? (query.offset ?? 0) + 1 : 0);
  const rangeEnd = $derived(
    totalRecords > 0
      ? Math.min(totalRecords, (query.offset ?? 0) + (records.data?.items.length ?? 0))
      : 0
  );

  const groupedRecords = $derived.by(() => {
    const items = records.data?.items ?? [];
    if (selectedDate) {
      return [{ dateKey: selectedDate, items }];
    }
    const groups: Array<{ dateKey: string; items: WorkRecord[] }> = [];
    for (const item of items) {
      const dateKey = recordLocalDateKey(item.occurred_at);
      const last = groups.at(-1);
      if (last && last.dateKey === dateKey) {
        last.items.push(item);
      } else {
        groups.push({ dateKey, items: [item] });
      }
    }
    return groups;
  });

  const clearSummary = $derived.by(() => {
    const parts: string[] = [t("work.total", { count: totalRecords })];
    if (query.search?.trim()) parts.push(`${t("work.search")}: ${query.search.trim()}`);
    const appliedProjectId = extractTopProjectCondition(query.filter);
    if (appliedProjectId) {
      const proj = context.projects.find((p) => p.id === appliedProjectId)?.name ?? appliedProjectId;
      parts.push(`${t("work.project")}: ${proj}`);
    }
    if (query.from) parts.push(`${t("work.from")}: ${formatRecordTime(query.from)}`);
    if (query.until) parts.push(`${t("work.until")}: ${formatRecordTime(query.until)}`);
    return parts.join(" · ");
  });
</script>

<div class="flex h-full min-h-0 flex-col" data-work-records>
  <header
    class="flex flex-wrap items-center justify-between gap-3 border-b border-border px-5 py-4"
  >
    <div>
      <h1 class="text-xl font-semibold">{t("work.title")}</h1>
      <p class="mt-1 text-xs text-muted">{t("work.description")}</p>
    </div>
    <div class="flex gap-2">
      <Button
        type="button"
        icon
        aria-label={t("work.refresh")}
        onclick={() => {
          void records.refetch();
          void heatmap.refetch();
        }}><RefreshCw size={15} /></Button
      >
    </div>
  </header>

  <div class="flex min-h-0 flex-1">
    <section class="flex min-h-0 min-w-0 flex-1 flex-col">
      <div class="min-h-0 flex-1 overflow-y-auto">
        <WorkHeatmap
          data={heatmap.data}
          {selectedDate}
          loading={heatmap.isLoading}
          onSelectDate={selectHeatmapDate}
        />

        <form
          class="grid gap-3 border-b border-border px-5 py-4"
          onsubmit={(e) => {
            e.preventDefault();
            apply();
          }}
        >
          <FieldGroup data-field-group="work-search">
            <Field label={t("work.search")}
              ><Input
                bind:value={search}
                placeholder={t("work.search")}
                maxlength={500}
              /></Field
            >
            <Field label={t("work.project")}
              ><Select bind:value={projectID}
                ><option value="">{t("work.allProjects")}</option>{#each context.projects as p}<option
                    value={p.id}>{p.name}</option
                  >{/each}</Select
              ></Field
            >
            {#snippet actions()}
              <Button type="submit" variant="primary" class="text-xs"
                ><Search size={14} />{t("work.apply")}</Button
              >
              <Button
                type="button"
                class="text-xs"
                aria-expanded={advanced}
                onclick={() => (advanced = !advanced)}
                ><Filter size={14} />{t("work.advanced")}{#if hasAdvancedFilters}<span
                    class="size-1.5 rounded-full bg-accent"
                    aria-hidden="true"
                  ></span>{/if}</Button
              >
            {/snippet}
          </FieldGroup>
          {#if advanced}
            <div class="grid gap-3 border-t border-border/60 pt-3">
              <FieldGroup data-field-group="work-dates">
                <Field label={t("work.from")}
                  ><DatePicker type="datetime-local" iso bind:value={from} /></Field
                >
                <Field label={t("work.until")}
                  ><DatePicker type="datetime-local" iso bind:value={until} /></Field
                >
              </FieldGroup>
              <div class="flex flex-wrap items-center justify-between gap-3">
                <div class="flex flex-wrap items-center gap-4">
                  <label class="flex cursor-pointer items-center gap-2 text-xs"
                    ><Checkbox type="checkbox" bind:checked={includeChanges} />{t(
                      "work.changes"
                    )}</label
                  >
                  <label class="flex cursor-pointer items-center gap-2 text-xs"
                    ><Checkbox type="checkbox" bind:checked={includeNavigation} />{t(
                      "work.navigation"
                    )}</label
                  >
                </div>
                <Button type="button" class="text-xs" onclick={reset}>{t("work.reset")}</Button>
              </div>
            </div>
          {/if}
        </form>

        {#if records.error}
          <div class="px-5 pt-3">
            <ErrorNotice error={records.error} />
          </div>
        {/if}

        <div class="px-5 py-4">
          {#if selectedDate}
            <div
              class="mb-3 flex flex-wrap items-center justify-between gap-2 rounded-md border border-accent/30 bg-accent-subtle px-3.5 py-2.5 text-xs"
              data-work-selected-day
            >
              <div class="flex items-center gap-2 font-medium text-text">
                <Calendar size={14} class="shrink-0 text-accent" aria-hidden="true" />
                <span>{t("work.heatmap.selectedDay", { date: selectedDate, count: totalRecords })}</span>
              </div>
              <Button
                type="button"
                controlSize="sm"
                variant="ghost"
                onclick={() => selectHeatmapDate("")}
              >
                <X size={13} />{t("work.heatmap.clearDate")}
              </Button>
            </div>
          {/if}

          {#if !records.isLoading && !records.data?.items.length}
            <div class="rounded-md border border-border bg-surface px-6 py-12 text-center text-xs text-muted">
              {t("work.empty")}
            </div>
          {:else}
            <div class="grid gap-5">
              {#each groupedRecords as group (group.dateKey || "unknown")}
                <section class="grid gap-2">
                  {#if !selectedDate && group.dateKey}
                    <div class="flex items-center gap-2 px-1 text-xs">
                      <h2 class="font-semibold text-text">{formatDateHeading(group.dateKey)}</h2>
                      <span class="rounded-full bg-surface-subtle px-2 py-0.5 text-2xs tabular-nums text-muted">
                        {t("work.heatmap.dayGroupCount", { count: group.items.length })}
                      </span>
                    </div>
                  {/if}

                  <div class="grid gap-2">
                    {#each group.items as record (record.id)}
                      {@const isExpanded = expanded.includes(record.id)}
                      {@const projName = projectName(record)}
                      {@const isAlertOutcome =
                        record.outcome === "failed" || record.outcome === "pending"}
                      <article
                        class="overflow-hidden rounded-md border border-border bg-surface transition-colors hover:border-border-strong"
                        data-work-record={record.id}
                      >
                        <div class="flex items-start justify-between gap-3 px-4 py-3">
                          <div class="min-w-0 flex-1">
                            <div class="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm leading-snug">
                              <span
                                class={`inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-2xs font-medium leading-none ${actorBadgeClass(
                                  record.actor_type
                                )}`}
                              >
                                {actorLabel(record.actor_type)}
                              </span>
                              <span class="text-secondary" title={record.action}>
                                {actionLabel(record)}
                              </span>
                              {#if record.title}
                                <span class="break-words font-medium text-text">
                                  {record.title}
                                </span>
                              {/if}
                            </div>

                            <div class="mt-1.5 flex flex-wrap items-center gap-x-2.5 gap-y-1 text-2xs text-muted">
                              <time
                                class="tabular-nums"
                                datetime={record.occurred_at}
                                title={formatRecordTime(record.occurred_at)}
                              >
                                {group.dateKey && !selectedDate
                                  ? formatRecordClock(record.occurred_at)
                                  : formatRecordTime(record.occurred_at)}
                              </time>
                              {#if projName}
                                <span class="inline-flex items-center rounded bg-surface-subtle px-1.5 py-0.5 text-secondary">
                                  {projName}
                                </span>
                              {/if}
                              {#if isAlertOutcome}
                                <span
                                  class={`inline-flex items-center rounded-full px-2 py-0.5 font-medium ${
                                    record.outcome === "failed"
                                      ? "bg-danger-subtle text-danger"
                                      : "bg-warning-subtle text-warning"
                                  }`}
                                >
                                  {outcomeLabel(record.outcome)}
                                </span>
                              {:else}
                                <span class="inline-flex items-center gap-1 text-muted">
                                  <span
                                    class="inline-block size-1.5 rounded-full bg-success/70"
                                    aria-hidden="true"
                                  ></span>
                                  {outcomeLabel(record.outcome)}
                                </span>
                              {/if}
                            </div>
                          </div>

                          <div class="flex shrink-0 items-center gap-2 pt-0.5">
                            <Button
                              type="button"
                              controlSize="sm"
                              variant="ghost"
                              aria-label={`${t("work.detail")} ${record.id}`}
                              aria-expanded={isExpanded}
                              onclick={() => toggle(record.id)}
                            >
                              {#if isExpanded}
                                <ChevronDown size={13} />
                              {:else}
                                <ChevronRight size={13} />
                              {/if}
                              <span>{t("work.detail")}</span>
                            </Button>
                          </div>
                        </div>

                        {#if isExpanded}
                          <div class="border-t border-border">
                            <WorkRecordDetail id={record.id} />
                          </div>
                        {/if}
                      </article>
                    {/each}
                  </div>
                </section>
              {/each}
            </div>
          {/if}
        </div>
      </div>

      <footer
        class="flex flex-wrap items-center justify-between gap-2 border-t border-border px-5 py-3 text-xs"
      >
        <div class="flex flex-wrap items-center gap-2">
          <span>
            {t("work.total", { count: totalRecords })}
            {#if totalRecords > 0}
              <span class="tabular-nums text-muted">({rangeStart}–{rangeEnd} / {totalRecords})</span>
            {/if}
          </span>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <Select
            class="!w-auto text-xs"
            controlSize="sm"
            aria-label={t("work.total", { count: pageSize })}
            value={String(pageSize)}
            onchange={(e) => changePageSize(Number(e.currentTarget.value))}
          >
            <option value="25">25</option>
            <option value="50">50</option>
            <option value="100">100</option>
          </Select>
          <Button
            type="button"
            variant="danger"
            disabled={!totalRecords}
            onclick={() => {
              clear.reset();
              clearQuery = { ...query, until: query.until || new Date().toISOString() };
            }}><Trash2 size={13} />{t("work.clear")}</Button
          ><Button
            type="button"
            disabled={!query.offset}
            onclick={() =>
              (query = { ...query, offset: Math.max(0, (query.offset ?? 0) - activeLimit) })}
            >{t("work.previous")}</Button
          ><Button
            type="button"
            disabled={(query.offset ?? 0) + activeLimit >= totalRecords}
            onclick={() => (query = { ...query, offset: (query.offset ?? 0) + activeLimit })}
            >{t("work.next")}</Button
          >
        </div>
      </footer>
    </section>
  </div>
</div>

{#if clearQuery}<ConfirmDialog
    title={`${t("work.clear")} · ${clearSummary}`}
    description={t("work.clearHint")}
    confirmLabel={t("work.clear")}
    busy={clear.isPending}
    error={clear.error}
    onConfirm={() => clear.mutate()}
    onCancel={() => (clearQuery = null)}
  />{/if}
