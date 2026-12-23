<script lang="ts">
  import { Check, ChevronDown, ChevronRight, CircleAlert, LoaderCircle, X } from "lucide-svelte";
  import { api } from "../lib/api";
  import { BoundedRunEventBuffer } from "../lib/activityEvents";
  import { projectRunActivity } from "../lib/runActivityProjection";
  import { compactionPresentation, settledActivityStatus } from "../lib/compaction";
  import { subscribeRunEvents } from "../lib/runEventStream";
  import { diagnosticText, isFailureEvent } from "../lib/runDiagnostics";
  import type { Approval, Page, RunEvent } from "../lib/types";
  import { t } from "../lib/i18n.svelte";
  import { toastError } from "../lib/toast.svelte";
  import { Button } from "../ui";
  import AgentActivityRow from "./AgentActivityRow.svelte";
  import ContextUsageRing from "./ContextUsageRing.svelte";
  import RichText from "./RichText.svelte";

  let { runId, active, publishedBody = "", model = "", onSettled, onUpdate }: {
    runId: string;
    active: boolean;
    publishedBody?: string;
    model?: string;
    onSettled?: () => void;
    onUpdate?: () => void;
  } = $props();
  let opened = $state(false);
  let events = $state<RunEvent[]>([]);
  let evicted = $state(0);
  let streamState = $state("connecting");
  let terminalSeen = $state(false);
  let pendingApprovals = $state<Approval[]>([]);
  let decidingApprovalId = $state("");
  let approvalGeneration = 0;
  const running = $derived(active && !terminalSeen);
  const rec = (value: unknown): Record<string, unknown> => value && typeof value === "object" ? value as Record<string, unknown> : {};
  const str = (value: unknown) => typeof value === "string" ? value : "";
  const json = (value: unknown) => typeof value === "string" ? value : JSON.stringify(value, null, 2);

  function approvalDetail(item: Approval): { primary: string; cwd: string } {
    const action = rec(item.normalized_action);
    const primary =
      str(action.command).trim() ||
      str(action.cmd).trim() ||
      str(action.file_path).trim() ||
      str(action.filePath).trim() ||
      str(action.path).trim() ||
      str(action.summary).trim() ||
      str(action.description).trim() ||
      item.action_kind;
    const cwd = str(action.cwd).trim();
    return { primary, cwd: cwd && cwd !== primary ? cwd : "" };
  }

  async function refreshApprovals(targetRunId = runId) {
    const gen = ++approvalGeneration;
    try {
      const page = await api<Page<Approval>>("/approvals?status=pending");
      if (gen !== approvalGeneration || targetRunId !== runId || terminalSeen) return;
      pendingApprovals = (page.items ?? []).filter((item) => item.run_id === targetRunId && item.status === "pending");
    } catch {
      // Non-fatal; global approval badge remains available.
    }
  }

  async function decide(item: Approval, decision: "approved" | "denied") {
    if (decidingApprovalId) return;
    const targetRunId = runId;
    decidingApprovalId = item.id;
    try {
      await api<Approval>(`/approvals/${encodeURIComponent(item.id)}/decisions`, {
        method: "POST",
        body: {
          expected_version: item.version,
          action_digest: item.action_digest,
          decision,
          scope: "once"
        }
      });
      if (targetRunId === runId) {
        pendingApprovals = pendingApprovals.filter((entry) => entry.id !== item.id);
      }
    } catch (err) {
      toastError(err instanceof Error ? err.message : t("common.error"));
      await refreshApprovals(targetRunId);
    } finally {
      decidingApprovalId = "";
    }
  }

  $effect(() => { if (active) opened = true; });
  $effect(() => { void events.length; void publishedBody; onUpdate?.(); });
  $effect(() => {
    if (!opened || !runId) return;
    const currentRunId = runId;
    approvalGeneration++;
    terminalSeen = false;
    pendingApprovals = [];
    if (active) {
      void refreshApprovals(currentRunId);
    }
    const buffer = new BoundedRunEventBuffer();
    let flushTimer: ReturnType<typeof setTimeout> | undefined;
    const flush = () => { events = buffer.values(); evicted = buffer.evictedCount; flushTimer = undefined; };
    const stop = subscribeRunEvents({
      runId: currentRunId,
      onEvent: (event) => {
        buffer.upsert(event);
        if (event.event_type === "approval.requested") {
          void refreshApprovals(currentRunId);
        }
        if (!flushTimer) flushTimer = setTimeout(flush, 50);
      },
      onState: (state) => { streamState = state; },
      onTerminal: () => {
        approvalGeneration++;
        terminalSeen = true;
        pendingApprovals = [];
        if (flushTimer) clearTimeout(flushTimer);
        flush();
        onSettled?.();
      }
    });
    return () => {
      approvalGeneration++;
      if (flushTimer) clearTimeout(flushTimer);
      stop();
    };
  });

  const rows = $derived.by(() => {
    const materialized = projectRunActivity(events);
    const result: Array<{ id: string; kind: "assistant" | "reasoning" | "tool" | "retry" | "error" | "compaction"; text: string; label: string; detail?: string; status?: string; time: string }> = [];
    for (const event of materialized) {
      const base = { id: event.id, time: event.occurred_at };
      if (event.event_type === "output.delta") {
        const previous = result.at(-1);
        if (previous?.id.startsWith("delta:") && previous.kind === "assistant") previous.text += str(event.payload.text);
        else result.push({ ...base, id: "delta:" + event.id, kind: "assistant", text: str(event.payload.text), label: "" });
      } else if (event.event_type === "output.snapshot") {
        const text = str(event.payload.text), previous = result.at(-1);
        if (previous?.id.startsWith("delta:") && text.startsWith(previous.text)) result.pop();
        if (text) result.push({ ...base, kind: "assistant", text, label: "" });
      } else if (event.event_type === "reasoning.snapshot") {
        result.push({ ...base, kind: "reasoning", label: t("issues.sessionThinking"), text: str(event.payload.text),
          status: settledActivityStatus(str(event.payload.status) || "running", running) });
      } else if (event.event_type === "provider.tool") {
        const state = event.payload, tool = str(state.tool);
        result.push({ ...base, kind: "tool", label: tool === "command" || tool === "bash" ? t("issues.sessionShellCommand") : tool || t("issues.sessionTool"),
          text: str(rec(state.input).summary) || str(rec(state.input).command),
          detail: json({ input: state.input, output: state.output ?? null, error: state.error, exit_code: state.exit_code }),
          status: settledActivityStatus(str(state.status), running) });
      } else if (event.event_type === "context.compaction") {
        const presentation = compactionPresentation(str(event.payload.status), running);
        const message = diagnosticText(event.payload);
        result.push({ ...base, kind: "compaction", ...presentation, ...(message ? { text: message, detail: message } : {}) });
      } else if (event.payload.willRetry === true || isFailureEvent(event)) {
        const retry = event.payload.willRetry === true;
        const message = diagnosticText(event.payload, t("issues.sessionFailed"));
        result.push({ ...base, kind: retry ? "retry" : "error", label: t(retry ? "issues.sessionRetrying" : "issues.sessionFailed"), text: message, detail: message,
          status: retry ? settledActivityStatus("running", running) : "failed" });
      }
    }
    const published = publishedBody.trim();
    let duplicate = -1;
    if (!active && published) {
      for (let index = result.length - 1; index >= 0; index--) {
        if (result[index].kind === "assistant" && result[index].text.trim() === published) {
          duplicate = index;
          break;
        }
      }
    }
    return result.filter((_, index) => index !== duplicate);
  });
</script>

<div class="grid min-w-0 gap-1.5" data-run-activity={runId}>
  <div class="flex min-w-0 items-center justify-between gap-2">
    <button type="button" class="flex items-center gap-1 border-0 bg-transparent p-0 text-left text-2xs text-muted" aria-expanded={opened} onclick={() => { opened = !opened; }}>
      {#if opened}<ChevronDown size={11} />{:else}<ChevronRight size={11} />{/if}{t("issues.sessionOutput")}
    </button>
    <ContextUsageRing {events} {model} focusRunId={runId} compact />
  </div>
  {#if opened}
    {#if evicted}<p role="status" class="m-0 text-2xs text-warning">{t("issues.activityHistoryLimited", { count: evicted })}</p>{/if}
    {#if running && streamState === "retrying"}<span role="status" class="text-2xs text-warning">{t("issues.sessionRetrying")}</span>{/if}
    {#each rows as row (row.id)}
      {#if row.kind === "assistant"}
        <div class="conversation-stream-reply rounded-md border border-border bg-surface-subtle px-2.5 py-1.5 text-text"><RichText text={row.text} /></div>
      {:else}
        <AgentActivityRow kind={row.kind} label={row.label} text={row.text} detail={row.detail} status={row.status} occurredAt={row.time} />
      {/if}
    {/each}
    {#each pendingApprovals as item (item.id)}
      {@const detail = approvalDetail(item)}
      <div class="grid min-w-0 gap-2 overflow-hidden rounded-md border border-warning/35 bg-warning-subtle px-2.5 py-2 text-2xs">
        <div class="flex min-w-0 items-start gap-2">
          <CircleAlert size={13} class="mt-0.5 shrink-0 text-warning" />
          <div class="min-w-0 flex-1">
            <div class="flex flex-wrap items-center gap-1.5">
              <span class="rounded border border-warning/35 bg-surface/70 px-1.5 py-0.5 font-mono text-[10px] text-warning">{item.action_kind}</span>
              {#if detail.cwd}
                <span class="min-w-0 truncate font-mono text-[10px] text-muted" title={detail.cwd}>{detail.cwd}</span>
              {/if}
            </div>
            <code class="mt-1 block max-h-24 overflow-y-auto whitespace-pre-wrap break-all font-mono text-[11px] leading-relaxed text-text">{detail.primary}</code>
          </div>
        </div>
        <div class="flex justify-end gap-1.5">
          <Button controlSize="sm" type="button" disabled={decidingApprovalId === item.id} onclick={() => decide(item, "denied")}>
            <X size={11} />{t("issues.denyAction")}
          </Button>
          <Button variant="primary" controlSize="sm" type="button" disabled={decidingApprovalId === item.id} onclick={() => decide(item, "approved")}>
            <Check size={11} />{t("issues.allowAction")}
          </Button>
        </div>
      </div>
    {/each}
    {#if running}<span class="inline-flex items-center gap-1 text-2xs text-muted"><LoaderCircle size={11} class="animate-spin" />{t("conversations.working")}</span>{/if}
  {/if}
</div>
