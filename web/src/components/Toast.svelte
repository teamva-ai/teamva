<script lang="ts">
  import { dismissToast, pauseToast, resumeToast, toastList } from "../lib/toast.svelte";
  import { t } from "../lib/i18n.svelte";
  import { CheckCircle2, Info, X, XCircle } from "lucide-svelte";

  const toasts = toastList();

  const borderClasses: Record<string, string> = {
    success: "border-success/35",
    error: "border-danger/40",
    info: "border-border"
  };

  const iconClasses: Record<string, string> = {
    success: "text-success",
    error: "text-danger",
    info: "text-secondary"
  };

  function portal(node: HTMLElement) {
    document.body.append(node);
    return {
      destroy() {
        node.remove();
      }
    };
  }
</script>

{#if toasts.length > 0}
  <div
    use:portal
    class="pointer-events-none fixed bottom-5 right-5 z-[200] flex max-w-[380px] flex-col gap-2 max-md:bottom-20 max-md:left-4 max-md:right-4 max-md:max-w-none"
    aria-live="polite"
  >
    {#each toasts as toast (toast.id)}
      <div
        class="pointer-events-auto flex animate-[toast-in_0.18s_ease-out] items-start gap-2.5 rounded-md border bg-surface px-3.5 py-3 text-sm text-text shadow-raised {borderClasses[toast.kind] ?? 'border-border'}"
        role={toast.kind === "error" ? "alert" : "status"}
        onmouseenter={() => pauseToast(toast.id)}
        onmouseleave={() => resumeToast(toast.id)}
        onfocusin={() => pauseToast(toast.id)}
        onfocusout={() => resumeToast(toast.id)}
      >
        <span class="mt-0.5 shrink-0 {iconClasses[toast.kind] ?? 'text-secondary'}" aria-hidden="true">
          {#if toast.kind === "success"}<CheckCircle2 size={16} />
          {:else if toast.kind === "error"}<XCircle size={16} />
          {:else}<Info size={16} />{/if}
        </span>
        <span class="min-w-0 flex-1 select-text break-words leading-snug text-text">{toast.message}</span>
        <button
          type="button"
          class="-mr-1 -mt-0.5 inline-grid size-6 shrink-0 cursor-pointer place-items-center rounded-sm text-muted transition-colors hover:bg-surface-hover hover:text-text"
          aria-label={t("common.close")}
          title={t("common.close")}
          onclick={() => dismissToast(toast.id)}
        >
          <X size={14} aria-hidden="true" />
        </button>
      </div>
    {/each}
  </div>
{/if}
