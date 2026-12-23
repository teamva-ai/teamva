<script lang="ts">
  import { Check, ChevronDown, Shield, ShieldAlert, ShieldCheck, Unplug } from "lucide-svelte";
  import { tick } from "svelte";
  import { Button, Modal } from "../ui";
  import { getActiveRelay, setActiveRelay, subscribeRelayState } from "../lib/relay";
  import { navigate } from "../lib/router.svelte";
  import { queryClient } from "../lib/query";
  import { t } from "../lib/i18n.svelte";
  import type { ApprovalMode, UserPreferences, UserPreferencesPatch } from "../lib/types";

  let {
    mode = "full_access",
    onChangeMode
  }: {
    mode?: ApprovalMode;
    onChangeMode: (patch: UserPreferencesPatch) => Promise<UserPreferences>;
  } = $props();

  let busy = $state(false);
  let open = $state(false);
  let rootEl = $state<HTMLDivElement | null>(null);
  let triggerEl = $state<HTMLButtonElement | null>(null);
  let menuEl = $state<HTMLDivElement | null>(null);
  let relayConnected = $state(Boolean(getActiveRelay()));
  let confirmDisconnectOpen = $state(false);
  $effect(() =>
    subscribeRelayState(() => {
      relayConnected = Boolean(getActiveRelay());
    })
  );

  function menuItems(): HTMLButtonElement[] {
    if (!menuEl) return [];
    return [...menuEl.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
  }

  function focusMenuItem(index: number) {
    const items = menuItems();
    if (!items.length) return;
    const clamped = ((index % items.length) + items.length) % items.length;
    items[clamped]?.focus({ preventScroll: true });
  }

  function handleTriggerKeyDown(e: KeyboardEvent) {
    if (busy) return;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const targetIndex = e.key === "ArrowUp" ? options.length - 1 : Math.max(0, options.findIndex((item) => item.value === mode));
      if (!open) open = true;
      void tick().then(() => focusMenuItem(targetIndex));
    }
  }

  $effect(() => {
    if (!open || typeof window === "undefined") return;
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (target && rootEl?.contains(target)) return;
      open = false;
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        open = false;
        triggerEl?.focus({ preventScroll: true });
        return;
      }
      if (e.key === "Tab") {
        open = false;
        return;
      }
      if (e.key === "ArrowDown" || e.key === "ArrowUp" || e.key === "Home" || e.key === "End") {
        const items = menuItems();
        if (!items.length) return;
        e.preventDefault();
        const activeIdx = items.indexOf(document.activeElement as HTMLButtonElement);
        if (e.key === "Home") {
          focusMenuItem(0);
        } else if (e.key === "End") {
          focusMenuItem(items.length - 1);
        } else if (e.key === "ArrowDown") {
          focusMenuItem(activeIdx >= 0 ? activeIdx + 1 : 0);
        } else {
          focusMenuItem(activeIdx >= 0 ? activeIdx - 1 : items.length - 1);
        }
      }
    };
    window.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("keydown", onKeyDown, true);
    return () => {
      window.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("keydown", onKeyDown, true);
    };
  });

  const options = $derived([
    {
      value: "full_access" as const,
      title: t("settings.approvalFullAccess"),
      short: t("quickApproval.shortFullAccess"),
      desc: t("quickApproval.descFullAccess")
    },
    {
      value: "auto_edits" as const,
      title: t("settings.approvalAutoEdits"),
      short: t("quickApproval.shortAutoEdits"),
      desc: t("quickApproval.descAutoEdits")
    },
    {
      value: "supervised" as const,
      title: t("settings.approvalSupervised"),
      short: t("quickApproval.shortSupervised"),
      desc: t("quickApproval.descSupervised")
    }
  ]);

  const activeOption = $derived(options.find((item) => item.value === mode) ?? options[0]);

  async function selectMode(next: ApprovalMode) {
    open = false;
    if (busy || next === mode) return;
    busy = true;
    try {
      await onChangeMode({ approval_mode: next });
    } catch {
      // Errors surface via global query/toast handlers.
    } finally {
      busy = false;
    }
  }

  function disconnectRelay() {
    confirmDisconnectOpen = false;
    setActiveRelay(null);
    queryClient.clear();
    navigate("/relay", { replace: true });
  }
</script>

<div bind:this={rootEl} class="relative inline-flex items-center">
  <button
    bind:this={triggerEl}
    type="button"
    class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-border bg-subtle px-2 text-2xs font-medium text-text-secondary transition hover:border-accent hover:text-text disabled:opacity-50"
    title={t("quickApproval.nextRunHint", { title: t("settings.approvalMode"), label: activeOption.title })}
    aria-label={`${t("settings.approvalMode")}: ${activeOption.title}`}
    aria-haspopup="menu"
    aria-expanded={open}
    disabled={busy}
    onclick={() => (open = !open)}
    onkeydown={handleTriggerKeyDown}
  >
    {#if mode === "supervised"}
      <ShieldCheck size={13} class="text-success" />
    {:else if mode === "auto_edits"}
      <Shield size={13} class="text-accent" />
    {:else}
      <ShieldAlert size={13} class="text-warning" />
    {/if}
    <span class="max-lg:hidden">{activeOption.short}</span>
    <ChevronDown size={11} class="text-text-muted max-lg:hidden" />
  </button>

  {#if open}
    <div
      bind:this={menuEl}
      role="menu"
      aria-label={t("settings.approvalMode")}
      class="absolute top-full left-0 z-50 mt-1.5 w-72 max-w-[calc(100vw-24px)] rounded-xl border border-border bg-surface p-1.5 text-xs shadow-2xl max-sm:fixed max-sm:top-13 max-sm:right-3 max-sm:left-3 max-sm:mt-0 max-sm:w-auto"
    >
      <div class="px-2 py-1 text-2xs font-semibold text-text-secondary">
        {t("settings.approvalMode")}
      </div>
      {#each options as opt (opt.value)}
        <button
          type="button"
          role="menuitemradio"
          aria-checked={mode === opt.value}
          class="flex w-full cursor-pointer items-start gap-2 rounded-lg px-2 py-1.5 text-left transition {mode === opt.value ? 'bg-accent-subtle/80 text-text' : 'text-text-secondary hover:bg-subtle'}"
          onclick={() => void selectMode(opt.value)}
        >
          <span class="mt-0.5 shrink-0">
            {#if opt.value === "supervised"}
              <ShieldCheck size={14} class="text-success" />
            {:else if opt.value === "auto_edits"}
              <Shield size={14} class="text-accent" />
            {:else}
              <ShieldAlert size={14} class="text-warning" />
            {/if}
          </span>
          <span class="min-w-0 flex-1">
            <span class="block text-xs font-medium text-text">{opt.title}</span>
            <span class="mt-0.5 block text-2xs leading-snug text-text-muted">{opt.desc}</span>
          </span>
          {#if mode === opt.value}
            <Check size={13} class="mt-0.5 shrink-0 text-accent" />
          {/if}
        </button>
      {/each}
      <div class="mt-1 border-t border-border/70 px-2 pt-1.5 pb-0.5 text-[11px] leading-snug text-text-muted">
        {t("quickApproval.menuNote")}
      </div>
    </div>
  {/if}
</div>

{#if relayConnected}
  <button
    type="button"
    class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-success/40 bg-success/10 px-2 text-2xs font-medium text-success transition hover:bg-success/20"
    title={t("quickApproval.relayActiveTooltip")}
    aria-label={t("quickApproval.disconnectRelayAria")}
    onclick={() => (confirmDisconnectOpen = true)}
  >
    <Unplug size={12} />
    <span>E2E</span>
  </button>
{/if}

{#if confirmDisconnectOpen}
  <Modal
    title={t("quickApproval.disconnectRelayAria")}
    maxWidth={440}
    initialFocus="[data-cancel-relay-disconnect]"
    onClose={() => (confirmDisconnectOpen = false)}
  >
    <p class="m-0 text-sm text-secondary">{t("quickApproval.relayActiveTooltip")}</p>
    {#snippet footer()}
      <div class="flex justify-end gap-2">
        <Button type="button" data-cancel-relay-disconnect onclick={() => (confirmDisconnectOpen = false)}>
          {t("common.cancel")}
        </Button>
        <Button type="button" variant="danger" onclick={disconnectRelay}>
          {t("common.confirm")}
        </Button>
      </div>
    {/snippet}
  </Modal>
{/if}
