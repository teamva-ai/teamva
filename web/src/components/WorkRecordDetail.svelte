<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { ArrowUpRight, Check, Copy } from "lucide-svelte";
  import { onDestroy } from "svelte";
  import { api } from "../lib/api";
  import { localeInfo, t } from "../lib/i18n.svelte";
  import { navigate } from "../lib/router.svelte";
  import { toastSuccess } from "../lib/toast.svelte";
  import type { WorkDetail, WorkRecord } from "../lib/workRecords";
  import { Button } from "../ui";
  import ErrorNotice from "./ErrorNotice.svelte";

  let { id }: { id: string } = $props();
  const detail = createQuery<WorkDetail>(() => ({
    queryKey: ["work-detail", id],
    queryFn: () => api(`/work-records/${encodeURIComponent(id)}`),
    refetchInterval: 5000
  }));

  let copiedKey = $state("");
  let copiedTimer: ReturnType<typeof setTimeout> | undefined;
  onDestroy(() => {
    if (copiedTimer) clearTimeout(copiedTimer);
  });

  const json = (value: unknown) => JSON.stringify(value, null, 2);

  function isEmptyPayload(value: unknown): boolean {
    if (value === null || value === undefined || value === "") return true;
    if (Array.isArray(value)) return value.length === 0;
    if (typeof value === "object") return Object.keys(value as Record<string, unknown>).length === 0;
    return false;
  }

  async function copyJson(key: string, value: unknown) {
    try {
      await navigator.clipboard.writeText(json(value));
      copiedKey = key;
      if (copiedTimer) clearTimeout(copiedTimer);
      copiedTimer = setTimeout(() => { copiedKey = ""; }, 1800);
      toastSuccess(t("common.copied"));
    } catch {
      // Ignore clipboard failures in restricted contexts.
    }
  }

  function formatRecordTime(value: string): string {
    const d = new Date(value);
    return Number.isFinite(d.getTime()) ? d.toLocaleString(localeInfo.value) : value;
  }

  function kindLabel(kind: string): string {
    return (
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
    )[kind] ?? kind;
  }

  function formatAction(record: Pick<WorkRecord, "action" | "object_type" | "kind">): string {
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
          stop: "stop"
        } as Record<string, string>
      )[verb] ?? verb;
    const label = t(`work.${key}`);
    const kind = kindLabel(record.object_type);
    return label.startsWith("work.") ? record.action : `${label} · ${kind || record.kind}`;
  }

  function actorLabel(actorType: string): string {
    if (actorType === "user") return t("issues.you");
    if (actorType === "agent") return t("issues.agent");
    return t("logs.system");
  }
</script>

<div class="grid min-w-0 gap-4 bg-surface-subtle p-4 text-xs" data-work-detail={id}>
  {#if detail.error}<ErrorNotice error={detail.error} />{/if}
  {#if detail.data}
    <div class="grid grid-cols-2 gap-3 max-lg:grid-cols-1">
      {#each [["before", t("work.before"), detail.data.record.before], ["after", t("work.after"), detail.data.record.after]] as const as [sectionKey, title, values]}
        {@const empty = isEmptyPayload(values)}
        <section class="min-w-0">
          <div class="mb-2 flex items-center justify-between gap-2">
            <h3 class="font-semibold">{title}</h3>
            {#if !empty}
              <Button
                type="button"
                controlSize="sm"
                variant="ghost"
                onclick={() => { void copyJson(sectionKey, values); }}
              >
                {#if copiedKey === sectionKey}<Check size={12} class="text-success" />{t("fileBrowser.copied")}{:else}<Copy size={12} />{t("fileBrowser.copy")}{/if}
              </Button>
            {/if}
          </div>
          {#if empty}
            <p class="m-0 text-muted">—</p>
          {:else}
            <pre
              class="max-h-64 overflow-auto whitespace-pre-wrap break-all rounded border border-border bg-surface p-3">{json(
                values
              )}</pre>
          {/if}
        </section>
      {/each}
    </div>
    <section>
      <h3 class="mb-2 font-semibold">{t("work.related")}</h3>
      <div class="flex flex-wrap gap-2">
        {#each detail.data.links as link (`${link.kind}:${link.id}`)}
          <button
            type="button"
            class="group inline-flex max-w-full items-start gap-2 rounded border border-border bg-surface px-3 py-2 text-left transition-colors enabled:cursor-pointer enabled:hover:border-accent enabled:hover:bg-surface-hover disabled:cursor-not-allowed disabled:opacity-60"
            disabled={link.deleted}
            onclick={() => navigate(link.url)}
          >
            <span class="min-w-0 flex-1">
              <span class="block break-all font-medium">{kindLabel(link.kind)} · {link.title || link.id}</span>
              <code class="break-all text-muted">{link.id}</code>
              {#if link.deleted}<span class="block text-warning">{t("work.deleted")}</span>{/if}
            </span>
            {#if !link.deleted}
              <ArrowUpRight size={13} class="mt-0.5 shrink-0 text-muted transition-colors group-hover:text-accent" aria-hidden="true" />
            {/if}
          </button>
        {/each}
      </div>
    </section>
    <details>
      <summary class="cursor-pointer font-semibold">{t("work.detail")} · {t("work.metadata")}</summary>
      <div class="mt-2 grid gap-1.5">
        <div class="flex justify-end">
          <Button
            type="button"
            controlSize="sm"
            variant="ghost"
            onclick={() => { void copyJson("metadata", detail.data?.record); }}
          >
            {#if copiedKey === "metadata"}<Check size={12} class="text-success" />{t("fileBrowser.copied")}{:else}<Copy size={12} />{t("fileBrowser.copy")}{/if}
          </Button>
        </div>
        <pre
          class="max-h-80 overflow-auto whitespace-pre-wrap break-all rounded border border-border bg-surface p-3">{json(
            detail.data.record
          )}</pre>
      </div>
    </details>
    <section>
      <h3 class="mb-2 font-semibold">{t("work.followups")} · {detail.data.children.length}</h3>
      <ol class="grid gap-2">
        {#each detail.data.children as child (child.id)}<li
            class="rounded border border-border bg-surface p-2"
          >
            <div class="flex flex-wrap gap-2">
              <time>{formatRecordTime(child.occurred_at)}</time><strong title={child.action}
                >{formatAction(child)}</strong
              ><span class="text-muted">{actorLabel(child.actor_type)}</span><span>{child.title}</span>
            </div>
            <code class="break-all text-muted">{child.object_id} · {child.id}</code>
            <details>
              <summary class="cursor-pointer">{t("work.detail")}</summary>
              <pre class="max-h-64 overflow-auto whitespace-pre-wrap break-all">{json(child)}</pre>
            </details>
          </li>{/each}
      </ol>
    </section>
  {:else}<p>{t("common.loading")}</p>{/if}
</div>
