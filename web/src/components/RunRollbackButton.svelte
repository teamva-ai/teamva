<script lang="ts">
  import { LoaderCircle, RotateCcw } from "lucide-svelte";
  import { api, APIError } from "../lib/api";
  import { formatTime } from "../lib/helpers";
  import { t } from "../lib/i18n.svelte";
  import { queryClient } from "../lib/query";
  import { Button } from "../ui";
  import Modal from "../ui/Modal.svelte";

  let {
    runId,
    runTimestamp = "",
    runSummary = "",
    disabled = false
  }: {
    runId: string;
    runTimestamp?: string;
    runSummary?: string;
    disabled?: boolean;
  } = $props();

  let confirmOpen = $state(false);
  let busy = $state(false);
  let warningMessage = $state("");
  let needsCrossAgentConfirm = $state(false);
  let needsForceDirty = $state(false);
  let doneNotice = $state("");
  let errNotice = $state("");

  const summaryPreview = $derived.by(() => {
    const firstLine = runSummary.trim().split(/\r?\n/)[0]?.trim() ?? "";
    if (!firstLine) return "";
    return firstLine.length > 100 ? `${firstLine.slice(0, 100)}…` : firstLine;
  });
  const isEscalated = $derived(needsCrossAgentConfirm || needsForceDirty);
  const confirmButtonLabel = $derived(
    isEscalated ? `${t("gitOps.rollbackAction")} · ${t("common.confirm")}` : t("gitOps.rollbackAction")
  );

  async function executeRollback() {
    if (busy || !runId) return;
    busy = true;
    errNotice = "";
    try {
      await api(`/runs/${encodeURIComponent(runId)}/checkpoint/rollback`, {
        method: "POST",
        body: {
          confirm_cross_agent: needsCrossAgentConfirm,
          force: needsForceDirty
        }
      });
      confirmOpen = false;
      needsCrossAgentConfirm = false;
      needsForceDirty = false;
      warningMessage = "";
      doneNotice = t("gitOps.rollbackDone");
      void queryClient.invalidateQueries({ queryKey: ["git"] });
      void queryClient.invalidateQueries({ queryKey: ["run-git-changes"] });
      void queryClient.invalidateQueries({ queryKey: ["instance-git-changes"] });
      setTimeout(() => (doneNotice = ""), 3500);
    } catch (err) {
      if (err instanceof APIError && err.status === 409) {
        if (err.code === "cross_agent_rollback_confirm") {
          needsCrossAgentConfirm = true;
          warningMessage = err.message;
          busy = false;
          return;
        }
        if (err.code === "checkpoint_shared_dirty") {
          needsForceDirty = true;
          warningMessage = t("gitOps.rollbackSharedDirtyWarn");
          busy = false;
          return;
        }
      }
      errNotice = err instanceof APIError ? err.message : String(err);
    } finally {
      busy = false;
    }
  }
</script>

{#if runId}
  <button
    type="button"
    class="inline-flex cursor-pointer items-center gap-1 rounded border-0 bg-transparent px-1.5 py-0.5 text-2xs text-muted transition hover:bg-surface-hover hover:text-text disabled:cursor-not-allowed disabled:opacity-40"
    title={t("gitOps.rollbackHint")}
    {disabled}
    onclick={() => {
      errNotice = "";
      warningMessage = "";
      needsCrossAgentConfirm = false;
      needsForceDirty = false;
      confirmOpen = true;
    }}
  >
    <RotateCcw size={11} />
    <span>{doneNotice || t("gitOps.rollbackShort")}</span>
  </button>
{/if}

{#if confirmOpen}
  <Modal
    title={t("gitOps.rollbackTitle")}
    closeDisabled={busy}
    initialFocus="[data-rollback-cancel]"
    onClose={() => { if (!busy) confirmOpen = false; }}
    maxWidth={440}
    centered
  >
    <div class="grid gap-3 text-xs leading-relaxed text-text-secondary">
      <p class="m-0">{t("gitOps.rollbackConfirmBody")}</p>
      {#if runTimestamp || summaryPreview || runId}
        <div class="grid gap-1 rounded-md border border-border bg-surface-subtle px-3 py-2 text-2xs">
          {#if runTimestamp}
            <span class="font-medium text-text">{formatTime(runTimestamp)}</span>
          {:else}
            <span class="font-mono text-muted">{runId}</span>
          {/if}
          {#if summaryPreview}
            <p class="m-0 line-clamp-2 break-words text-muted">{summaryPreview}</p>
          {/if}
        </div>
      {/if}
      {#if warningMessage}
        <p role="alert" class="m-0 rounded-md border border-warning/40 bg-warning-subtle px-3 py-2 text-warning">
          {warningMessage}
        </p>
      {/if}
      {#if errNotice}
        <p role="alert" class="m-0 rounded-md border border-danger/40 bg-danger-subtle px-3 py-2 text-danger">
          {errNotice}
        </p>
      {/if}
    </div>
    {#snippet footer()}
      <div class="flex justify-end gap-2">
        <Button type="button" data-rollback-cancel controlSize="sm" disabled={busy} onclick={() => (confirmOpen = false)}>
          {t("common.cancel")}
        </Button>
        <Button variant="danger" type="button" controlSize="sm" disabled={busy} onclick={executeRollback}>
          {#if busy}<LoaderCircle size={13} class="animate-spin" />{:else}<RotateCcw size={13} />{/if}
          {confirmButtonLabel}
        </Button>
      </div>
    {/snippet}
  </Modal>
{/if}
