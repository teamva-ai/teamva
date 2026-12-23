<script lang="ts">
  import { AlertTriangle, Ban, CheckCircle2, Clock3, LoaderCircle, XCircle } from "lucide-svelte";
  import { Button } from "../ui";
  import { t } from "../lib/i18n.svelte";
  import type { IssueWorkItem } from "../lib/types";
  import LiveRunStepHint from "./LiveRunStepHint.svelte";

  let { items, agentName, pending = false, onOpenSession }: {
    items: IssueWorkItem[]; agentName: (id: string) => string; pending?: boolean;
    onOpenSession: (item: IssueWorkItem) => void;
  } = $props();
  const standardStatuses = ["queued", "starting", "running", "waiting_approval", "cancelling", "succeeded", "failed", "cancelled"];
  const workStatuses = ["ready", "waiting_dependencies", "waiting_result", "blocked", "waiting", "interrupted"];
  const activeStatuses = new Set(["queued", "starting", "running", "cancelling"]);
  const pendingStatuses = new Set(["ready", "waiting_dependencies", "waiting_result", "waiting", "interrupted"]);
  const blockedStatuses = new Set(["blocked", "waiting_approval"]);

  function statusLabel(status: string) {
    return standardStatuses.includes(status) ? t(`status.${status}`) : workStatuses.includes(status)
      ? t(`issueWork.${status}`) : t("issueWork.unknownStatus", { status });
  }

  function statusBadgeClass(status: string): string {
    if (activeStatuses.has(status)) return "border border-accent/35 bg-accent-subtle text-accent";
    if (status === "succeeded") return "border border-success/35 bg-success-subtle text-success";
    if (status === "failed") return "border border-danger/35 bg-danger-subtle text-danger";
    if (blockedStatuses.has(status) || pendingStatuses.has(status)) return "border border-warning/35 bg-warning-subtle text-warning";
    return "border border-border bg-surface-hover text-secondary";
  }

  const names = $derived((keys: string[]) => keys.map((key) => items.find((item) => item.key === key)?.title || key).join(", "));
</script>

<ul class="m-0 mt-3 grid list-none gap-2 p-0" aria-label={t("issueWork.title")}>
  {#each items as item (item.key)}
    <li class="grid min-w-0 gap-1 rounded-sm border border-border bg-surface-subtle px-3 py-2" data-work-item-key={item.key} data-work-status={item.status}>
      <div class="flex min-w-0 flex-wrap items-center gap-2 text-xs">
        <strong class="min-w-0 break-words">{item.title}</strong>
        <span class="text-muted">{agentName(item.agent_id)}</span>
        {#if activeStatuses.has(item.status) && item.run_id}
          <LiveRunStepHint runId={item.run_id} />
        {/if}
        <span class="ml-auto inline-flex items-center gap-1 rounded-sm px-2 py-0.5 text-2xs font-medium {statusBadgeClass(item.status)}" role="status">
          {#if activeStatuses.has(item.status)}
            <LoaderCircle size={11} class="shrink-0 animate-spin" aria-hidden="true" />
          {:else if item.status === "succeeded"}
            <CheckCircle2 size={11} class="shrink-0" aria-hidden="true" />
          {:else if item.status === "failed"}
            <XCircle size={11} class="shrink-0" aria-hidden="true" />
          {:else if blockedStatuses.has(item.status)}
            <AlertTriangle size={11} class="shrink-0" aria-hidden="true" />
          {:else if pendingStatuses.has(item.status)}
            <Clock3 size={11} class="shrink-0" aria-hidden="true" />
          {:else}
            <Ban size={11} class="shrink-0" aria-hidden="true" />
          {/if}
          <span>{statusLabel(item.status)}</span>
        </span>
      </div>
      {#if item.after?.length}<p class="m-0 break-words text-2xs text-muted">{t("issueWork.after", { items: names(item.after) })}</p>{/if}
      {#if item.blocked_by?.length}<p class="m-0 break-words text-2xs text-warning">{t("issueWork.blockedBy", { items: names(item.blocked_by) })}</p>{/if}
      {#if item.status_reason === "issue_not_open"}<p class="m-0 text-2xs text-warning">{t("issueWork.issueNotOpen")}</p>{/if}
      {#if item.status_reason === "issue_paused"}<p class="m-0 text-2xs text-warning">{t("issueWork.pausedSession")}</p>{/if}
      {#if item.issue_agent_instance_id}
        <Button controlSize="sm" class="justify-self-start" disabled={pending} onclick={() => onOpenSession(item)}>{t("issues.openAgentSession")}</Button>
      {/if}
    </li>
  {/each}
</ul>
