<script lang="ts">
  import { createMutation, createQuery } from "@tanstack/svelte-query";
  import { onDestroy } from "svelte";
  import { Check, Copy, ExternalLink, Eye, EyeOff, LoaderCircle } from "lucide-svelte";
  import { api } from "../lib/api";
  import { queryClient } from "../lib/query";
  import { t } from "../lib/i18n.svelte";
  import { toastError, toastSuccess } from "../lib/toast.svelte";
  import { Button, Field, Input, Switch } from "../ui";
  import ErrorNotice from "./ErrorNotice.svelte";
  import type { RelayConfigView } from "../lib/types";

  const KEEP_SECRET = "__TEAMVA_KEEP_SECRET__";

  const relayQuery = createQuery<RelayConfigView>(() => ({
    queryKey: ["relay-config"],
    queryFn: () => api<RelayConfigView>("/system/relay"),
    refetchInterval: 5000
  }));

  let enabled = $state(false);
  let relayUrl = $state("");
  let tunnelId = $state("");
  let hostToken = $state("");
  let passphrase = $state("");
  let showPassphrase = $state(false);
  let showToken = $state(false);
  let hydrated = $state(false);
  let saveError = $state("");
  let saveNotice = $state("");
  let copiedKind = $state<"" | "cmd" | "url">("");
  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  let cmdCodeEl = $state<HTMLElement>();
  let urlCodeEl = $state<HTMLElement>();

  onDestroy(() => {
    clearTimeout(copyTimer);
  });

  $effect(() => {
    const data = relayQuery.data;
    if (data && !hydrated) {
      enabled = data.enabled;
      relayUrl = data.relay_url;
      tunnelId = data.tunnel_id;
      hydrated = true;
    }
  });

  const hasUnsavedChanges = $derived.by(() => {
    const data = relayQuery.data;
    if (!data || !hydrated) return false;
    return (
      enabled !== data.enabled ||
      relayUrl.trim() !== (data.relay_url ?? "").trim() ||
      tunnelId.trim() !== (data.tunnel_id ?? "").trim() ||
      hostToken.trim() !== "" ||
      passphrase !== ""
    );
  });

  function clearSaveFeedback() {
    saveNotice = "";
    saveError = "";
  }

  const saveMutation = createMutation(() => ({
    mutationFn: () =>
      api<RelayConfigView>("/system/relay", {
        method: "PUT",
        body: {
          enabled,
          relay_url: relayUrl.trim(),
          tunnel_id: tunnelId.trim(),
          host_token: hostToken.trim() ? hostToken.trim() : relayQuery.data?.host_token_set ? KEEP_SECRET : "",
          passphrase: passphrase ? passphrase : relayQuery.data?.passphrase_set ? KEEP_SECRET : ""
        }
      }),
    onSuccess: (updated) => {
      saveError = "";
      saveNotice = updated.enabled ? t("settings.relaySavedEnabled") : t("settings.relaySavedDisabled");
      hostToken = "";
      passphrase = "";
      queryClient.setQueryData(["relay-config"], updated);
      toastSuccess(saveNotice);
    },
    onError: (err) => {
      saveNotice = "";
      saveError = err instanceof Error ? err.message : String(err);
    }
  }));

  function shellQuote(value: string): string {
    return `'${value.replace(/'/g, `'\\''`)}'`;
  }

  const clientCommand = $derived(
    relayQuery.data?.relay_url && relayQuery.data?.tunnel_id
      ? `teamva-relay client --relay ${shellQuote(relayQuery.data.relay_url)} --tunnel ${shellQuote(relayQuery.data.tunnel_id)} --passphrase '<passphrase>' --listen 127.0.0.1:41721`
      : ""
  );

  const browserConnectUrl = $derived.by(() => {
    const raw = relayQuery.data?.relay_url?.trim();
    const tid = relayQuery.data?.tunnel_id?.trim();
    if (!raw || !tid) return "";
    const httpBase = raw
      .replace(/\/+$/, "")
      .replace(/^wss:/, "https:")
      .replace(/^ws:/, "http:");
    return `${httpBase}/relay?tunnel=${encodeURIComponent(tid)}`;
  });

  function selectCodeElement(el?: HTMLElement) {
    if (!el || typeof window === "undefined") return;
    const selection = window.getSelection();
    if (!selection) return;
    const range = document.createRange();
    range.selectNodeContents(el);
    selection.removeAllRanges();
    selection.addRange(range);
  }

  async function copyText(text: string, kind: "cmd" | "url") {
    clearTimeout(copyTimer);
    try {
      await navigator.clipboard.writeText(text);
      copiedKind = kind;
      toastSuccess(t("settings.relayCopied"));
      copyTimer = setTimeout(() => {
        if (copiedKind === kind) copiedKind = "";
      }, 2000);
    } catch {
      selectCodeElement(kind === "cmd" ? cmdCodeEl : urlCodeEl);
      toastError(t("settings.networkAccessCopyHint"));
    }
  }
</script>

<section class="py-5">
  <div class="mb-4">
    <h2 class="mb-1 text-md font-semibold tracking-[-0.01em]">{t("settings.relayTitle")}</h2>
    <p class="text-pretty text-sm leading-[1.5] text-text-secondary">
      {t("settings.relayDesc")}
    </p>
  </div>

  {#if relayQuery.isLoading}
    <p class="flex items-center gap-2 text-xs text-muted">
      <LoaderCircle size={14} class="animate-spin" />
      {t("common.loading")}
    </p>
  {:else if relayQuery.error}
    <ErrorNotice error={relayQuery.error} onRetry={() => void relayQuery.refetch()} />
  {:else if relayQuery.data}
    <div class="mb-4 flex flex-wrap items-center gap-3 text-xs text-text-secondary">
      <span>
        {t("settings.relayStatusLabel")}
        {#if relayQuery.data.connected}
          <strong class="text-success">
            {t("settings.relayStatusConnected")} ({relayQuery.data.active_clients})
          </strong>
        {:else if relayQuery.data.enabled}
          <strong class="text-warning">{t("settings.relayStatusReconnecting")}</strong>
        {:else}
          <span>{t("settings.relayStatusDisabled")}</span>
        {/if}
      </span>
      {#if relayQuery.data.last_error}
        <span class="text-warning">{relayQuery.data.last_error}</span>
      {/if}
    </div>

    {#if !relayQuery.data.can_manage}
      <p class="mb-3 text-2xs text-muted">{t("settings.networkAccessLocalOnly")}</p>
    {/if}

    <form
      class="grid max-w-[640px] gap-3"
      onsubmit={(e) => {
        e.preventDefault();
        saveMutation.mutate();
      }}
    >
      <label class="flex cursor-pointer items-center gap-3 text-sm font-medium">
        <Switch
          type="checkbox"
          role="switch"
          checked={enabled}
          onchange={(e) => {
            enabled = e.currentTarget.checked;
            clearSaveFeedback();
          }}
          disabled={!relayQuery.data.can_manage}
        />
        {t("settings.relayEnableToggle")}
      </label>

      <Field label={t("settings.relayUrl")} hint={t("settings.relayUrlHint")}>
        <Input
          bind:value={relayUrl}
          oninput={clearSaveFeedback}
          placeholder="wss://relay.example.com:8443"
          disabled={!relayQuery.data.can_manage}
        />
      </Field>

      <Field label={t("settings.relayTunnelId")} hint={t("settings.relayTunnelIdHint")}>
        <Input
          bind:value={tunnelId}
          oninput={clearSaveFeedback}
          placeholder="my-home-teamva"
          disabled={!relayQuery.data.can_manage}
        />
      </Field>

      <Field label={t("settings.relayHostToken")} hint={t("settings.relayHostTokenHint")}>
        <div class="flex items-center gap-2">
          <Input
            type={showToken ? "text" : "password"}
            bind:value={hostToken}
            oninput={clearSaveFeedback}
            placeholder={relayQuery.data.host_token_set ? t("settings.relayKeepSecret") : ""}
            disabled={!relayQuery.data.can_manage}
            class="min-w-0 flex-1"
          />
          <Button
            icon
            controlSize="md"
            type="button"
            aria-label={showToken ? t("settings.networkAccessHide") : t("settings.networkAccessShow")}
            title={showToken ? t("settings.networkAccessHide") : t("settings.networkAccessShow")}
            aria-pressed={showToken}
            onpointerdown={(event) => event.preventDefault()}
            onclick={() => (showToken = !showToken)}
          >
            {#if showToken}<EyeOff size={14} />{:else}<Eye size={14} />{/if}
          </Button>
        </div>
      </Field>

      <Field label={t("settings.relayPassphrase")} hint={t("settings.relayPassphraseHint")}>
        <div class="flex items-center gap-2">
          <Input
            type={showPassphrase ? "text" : "password"}
            bind:value={passphrase}
            oninput={clearSaveFeedback}
            placeholder={relayQuery.data.passphrase_set ? t("settings.relayKeepSecret") : ""}
            disabled={!relayQuery.data.can_manage}
            class="min-w-0 flex-1"
          />
          <Button
            icon
            controlSize="md"
            type="button"
            aria-label={showPassphrase ? t("settings.networkAccessHide") : t("settings.networkAccessShow")}
            title={showPassphrase ? t("settings.networkAccessHide") : t("settings.networkAccessShow")}
            aria-pressed={showPassphrase}
            onpointerdown={(event) => event.preventDefault()}
            onclick={() => (showPassphrase = !showPassphrase)}
          >
            {#if showPassphrase}<EyeOff size={14} />{:else}<Eye size={14} />{/if}
          </Button>
        </div>
      </Field>

      {#if saveError}<p role="alert" class="text-2xs text-danger">{saveError}</p>{/if}
      {#if saveNotice}<p role="status" class="text-2xs text-success">{saveNotice}</p>{/if}

      {#if relayQuery.data.can_manage}
        <div class="flex flex-wrap items-center justify-end gap-3">
          {#if hasUnsavedChanges && !saveMutation.isPending}
            <span class="text-2xs text-warning">{t("appearance.previewing")}</span>
          {/if}
          <Button
            type="submit"
            variant="primary"
            loading={saveMutation.isPending}
            disabled={saveMutation.isPending}
          >
            {saveMutation.isPending ? t("settingsAutoSave.saving") : t("settings.relaySave")}
          </Button>
        </div>
      {/if}
    </form>

    {#if relayQuery.data.enabled && clientCommand}
      <div class="mt-5 grid max-w-[640px] gap-3 rounded-lg border border-border bg-subtle p-3.5 text-2xs text-text-secondary">
        <div>
          <div class="mb-1 flex items-center justify-between gap-2">
            <span class="font-medium text-text">{t("settings.relayClientCmdTitle")}</span>
            <Button type="button" controlSize="sm" onclick={() => void copyText(clientCommand, "cmd")}>
              {#if copiedKind === "cmd"}<Check size={12} class="text-success" />{:else}<Copy size={12} />{/if}
              {copiedKind === "cmd" ? t("settings.relayCopied") : t("settings.relayCopy")}
            </Button>
          </div>
          <code bind:this={cmdCodeEl} class="block select-text break-all">{clientCommand}</code>
          <p class="mt-1.5 text-2xs text-muted">
            <code>&lt;passphrase&gt;</code> — {t("settings.relayPassphrase")} ({t("settings.relayPassphraseHint")})
          </p>
        </div>
        {#if browserConnectUrl}
          <div class="border-t border-border pt-2.5">
            <div class="mb-1 flex items-center justify-between gap-2">
              <span class="font-medium text-text">{t("settings.relayBrowserUrlTitle")}</span>
              <div class="flex items-center gap-1.5">
                <a
                  href={browserConnectUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  class="inline-flex h-7 items-center gap-1 rounded-md border border-border bg-surface px-2 text-2xs font-medium text-text-secondary transition-colors hover:bg-surface-hover hover:text-text"
                >
                  <ExternalLink size={12} />{t("settings.relayConnectAction")}
                </a>
                <Button type="button" controlSize="sm" onclick={() => void copyText(browserConnectUrl, "url")}>
                  {#if copiedKind === "url"}<Check size={12} class="text-success" />{:else}<Copy size={12} />{/if}
                  {copiedKind === "url" ? t("settings.relayCopied") : t("settings.relayCopy")}
                </Button>
              </div>
            </div>
            <code bind:this={urlCodeEl} class="block select-text break-all">{browserConnectUrl}</code>
          </div>
        {/if}
      </div>
    {/if}
  {/if}
</section>
