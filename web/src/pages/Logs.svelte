<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { Activity as ActivityIcon, CheckCircle2, XCircle } from "lucide-svelte";
  import { localeInfo, t } from "../lib/i18n.svelte";
  import { api } from "../lib/api";
  import type { AuditEvent, Page } from "../lib/types";
  import EmptyState from "../components/EmptyState.svelte";
  import ErrorNotice from "../components/ErrorNotice.svelte";
  import Loading from "../components/Loading.svelte";
  import PageHeader from "../components/PageHeader.svelte";
  import { auditActionLabel, formatTime } from "../lib/helpers";

  let { embedded = false }: { embedded?: boolean } = $props();
  let expandedIds = $state<string[]>([]);

  function toggleExpanded(id: string) {
    expandedIds = expandedIds.includes(id)
      ? expandedIds.filter((item) => item !== id)
      : [...expandedIds, id];
  }

  const audit = createQuery<Page<AuditEvent>>(() => ({
    queryKey: ["audit", "all"],
    queryFn: () => api<Page<AuditEvent>>("/audit-events"),
    refetchInterval: 5_000
  }));

  const activityIconClass: Record<string, string> = {
    succeeded: "text-success",
    failed: "text-danger"
  };

  function actorLabel(actor: string): string {
    if (actor === "user") return t("issues.you");
    if (actor === "agent") return t("issues.agent");
    return t("logs.system");
  }

  function outcomeLabel(outcome: string): string {
    const label = t(`status.${outcome}`);
    return label === `status.${outcome}` ? outcome : label;
  }

  function formatList(items: string[]): string {
    try {
      return new Intl.ListFormat(localeInfo.value, { style: "short", type: "conjunction" }).format(items);
    } catch {
      return items.join(", ");
    }
  }

  function detailLabel(details: Record<string, unknown>): string {
    const fields = Array.isArray(details.fields)
      ? details.fields.filter((item): item is string => typeof item === "string")
      : [];
    if (fields.length) {
      const fieldLabels: Record<string, string> = {
        locale: t("settings.language"),
        theme: t("settings.theme"),
        allow_write: t("settings.allowWrite")
      };
      return formatList(fields.map((field) => fieldLabels[field] ?? field));
    }
    const message = details.message;
    if (typeof message === "string" && message.trim()) return message;
    return "—";
  }

  function hasExpandableDetails(details: Record<string, unknown>): boolean {
    return Object.keys(details).length > 0;
  }
</script>

{#if !embedded}
  <PageHeader title={t("logs.title")} description={t("logs.desc")} />
{/if}
{#if audit.error}<div class="border-b border-border px-5 py-3">
    <ErrorNotice error={audit.error} />
  </div>{/if}
{#if audit.isLoading}
  <Loading block />
{:else}
  <section class="overflow-hidden bg-surface">
    <div class="flex items-center justify-between gap-4 border-b border-border px-5 py-4">
      <div>
        <h2 class="text-md font-semibold tracking-[-0.01em]">{t("logs.recent")}</h2>
        <p class="mt-1.5 text-sm leading-normal text-pretty text-secondary">
          {t("logs.recentDesc")}
        </p>
      </div>
    </div>
    {#if !audit.data?.items.length}
      <EmptyState title={t("logs.noEvents")} description={t("logs.noEventsDesc")} />
    {:else}
      <ol class="m-0 list-none p-0">
        {#each audit.data.items as event (event.id)}
          {@const expanded = expandedIds.includes(event.id)}
          {@const expandable = hasExpandableDetails(event.details)}
          <li
            class="grid grid-cols-[auto_minmax(0,0.6fr)_minmax(0,1fr)_auto] items-start gap-3 border-b border-border px-5 py-3 text-2xs max-lg:grid-cols-[auto_minmax(0,1fr)]"
          >
            <span class="mt-0.5 {activityIconClass[event.outcome] ?? 'text-warning'}">
              {#if event.outcome === "succeeded"}<CheckCircle2 size={16} />
              {:else if event.outcome === "failed"}<XCircle size={16} />
              {:else}<ActivityIcon size={16} />{/if}
            </span>
            <div class="grid min-w-0 gap-1">
              <strong class="break-words">{auditActionLabel(event.action)}</strong>
              <span class="text-muted"
                >{t("logs.actor", {
                  actor: actorLabel(event.actor_type),
                  outcome: outcomeLabel(event.outcome)
                })}</span
              >
            </div>
            <div class="min-w-0 max-lg:col-start-2">
              {#if expandable}
                <button
                  type="button"
                  class="block w-full cursor-pointer text-left text-secondary transition-colors hover:text-text {expanded ? 'break-words whitespace-normal' : 'overflow-hidden text-ellipsis whitespace-nowrap'}"
                  aria-expanded={expanded}
                  onclick={() => toggleExpanded(event.id)}
                >{detailLabel(event.details)}</button>
                {#if expanded}
                  <pre class="mt-2 max-h-56 overflow-auto whitespace-pre-wrap break-all rounded-sm border border-border bg-surface-subtle p-2 text-[11px] leading-relaxed text-secondary">{JSON.stringify(event.details, null, 2)}</pre>
                {/if}
              {:else}
                <span class="block overflow-hidden text-ellipsis whitespace-nowrap text-secondary">{detailLabel(event.details)}</span>
              {/if}
            </div>
            <time class="whitespace-nowrap text-muted max-lg:col-start-2">{formatTime(event.occurred_at)}</time>
          </li>
        {/each}
      </ol>
    {/if}
  </section>
{/if}
