<script lang="ts">
  import { Button } from "../ui";
  import { X, XCircle } from "lucide-svelte";
  import { t } from "../lib/i18n.svelte";
  import { APIError } from "../lib/api";

  let { error, onRetry, onDismiss }: { error: unknown; onRetry?: () => void; onDismiss?: () => void } = $props();

  let remaining = $state(0);

  $effect(() => {
    const retryAfter = error instanceof APIError && error.retryAfter && error.retryAfter > 0
      ? Math.ceil(error.retryAfter)
      : 0;
    remaining = retryAfter;
    if (retryAfter <= 0) return;
    const timer = setInterval(() => {
      remaining = Math.max(0, remaining - 1);
      if (remaining <= 0) clearInterval(timer);
    }, 1000);
    return () => clearInterval(timer);
  });

  let message = $derived.by(() => {
    let text = error instanceof Error ? error.message : t("errors.unknown");
    if (remaining > 0) {
      text += t("errors.retryAfter", { seconds: remaining });
    }
    return text;
  });
</script>

<div
  class="mx-auto mb-4 flex max-w-[1120px] items-start gap-3 rounded-sm border border-danger/30 bg-danger-subtle px-4 py-3 text-sm text-danger"
  role="alert"
>
  <XCircle size={17} class="mt-0.5 shrink-0" aria-hidden="true" />
  <p class="min-w-0 flex-1 leading-relaxed">{message}</p>
  {#if onRetry || onDismiss}
    <div class="ml-auto flex shrink-0 items-center gap-1.5">
      {#if onRetry}
        <Button controlSize="sm" type="button" disabled={remaining > 0} onclick={onRetry}>
          {remaining > 0 ? `${t("common.retry")} (${remaining}s)` : t("common.retry")}
        </Button>
      {/if}
      {#if onDismiss}
        <Button
          icon
          variant="ghost"
          controlSize="sm"
          type="button"
          class="text-danger hover:text-danger"
          aria-label={t("common.close")}
          onclick={onDismiss}
        >
          <X size={14} aria-hidden="true" />
        </Button>
      {/if}
    </div>
  {/if}
</div>
