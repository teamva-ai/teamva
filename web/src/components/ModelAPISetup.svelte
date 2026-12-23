<script lang="ts">
  import { Button, Input, Select } from "../ui";
  import { createQuery } from "@tanstack/svelte-query";
  import { CheckCircle2, Eye, EyeOff, KeyRound, LoaderCircle } from "lucide-svelte";
  import { t } from "../lib/i18n.svelte";
  import { api } from "../lib/api";
  import { queryClient } from "../lib/query";
  import { toastSuccess } from "../lib/toast.svelte";
  import ErrorNotice from "./ErrorNotice.svelte";
  import Field from "../ui/Field.svelte";
  import ModelPicker from "../ui/ModelPicker.svelte";

  export interface ConfiguredModelProvider {
    preset_id: string; name: string; base_url: string; model: string; model_ref: string; key_configured: boolean;
  }
  interface Settings {
    presets: Array<{ id: string; name: string; base_url: string; protocol: string; models: string[] }>;
    configured: ConfiguredModelProvider[];
  }
  let { onSaved, onReadyChange, onBusyChange }: {
    onSaved: (value: ConfiguredModelProvider) => Promise<void>;
    onReadyChange: (ready: boolean) => void;
    onBusyChange: (busy: boolean) => void;
  } = $props();
  const path = "/system/programming-tools/opencode/model-providers";
  const settings = createQuery<Settings>(() => ({ queryKey: ["model-provider-settings", "opencode"], queryFn: () => api(path) }));
  let presetID = $state("");
  let baseURL = $state("");
  let model = $state("");
  let apiKey = $state(""); // Session memory only. Never storage, logs or query data.
  let showApiKey = $state(false);
  let autoSelectedOnce = false;
  let busy = $state<"save" | "test" | "">("");
  let error = $state<unknown>();
  let savedFingerprint = $state("");
  let testResult = $state<{ fingerprint: string; ok: boolean; code: string; duration_ms: number }>();
  const preset = $derived(settings.data?.presets.find((item) => item.id === presetID));
  const configuredList = $derived(settings.data?.configured ?? []);
  const configuredIDs = $derived(new Set(configuredList.map((item) => item.preset_id)));
  const existing = $derived(configuredList.find((item) => item.preset_id === presetID && item.base_url === baseURL.trim().replace(/\/+$/, "")));
  const fingerprint = $derived(JSON.stringify([presetID, baseURL.trim(), model.trim(), apiKey]));
  const ready = $derived(Boolean(presetID && baseURL.trim() && model.trim() && !busy));
  const disabledReason = $derived.by(() => {
    if (busy) return undefined;
    const missing: string[] = [];
    if (!presetID) missing.push(t("onboarding.apiProvider"));
    if (!baseURL.trim()) missing.push(t("onboarding.apiBaseURL"));
    if (!model.trim()) missing.push(t("onboarding.apiModel"));
    return missing.length > 0 ? missing.join(" · ") : undefined;
  });
  const baseUrlHint = $derived.by(() => {
    if (!preset) return undefined;
    const proto = preset.protocol?.trim();
    if (!proto) return undefined;
    const example = preset.base_url ? ` (${preset.base_url})` : "";
    return `${proto}${example}`;
  });
  const modelPlaceholder = $derived(preset?.models[0] ?? "deepseek-chat / gpt-4o");

  $effect(() => { onReadyChange(Boolean(savedFingerprint && savedFingerprint === fingerprint && !busy)); });
  $effect(() => { onBusyChange(Boolean(busy)); });
  $effect(() => {
    if (autoSelectedOnce || presetID || !settings.data) return;
    if (settings.data.configured.length === 1) {
      autoSelectedOnce = true;
      selectPreset(settings.data.configured[0].preset_id);
    }
  });

  function selectPreset(value: string) {
    presetID = value;
    const selected = settings.data?.presets.find((item) => item.id === value);
    const saved = settings.data?.configured.find((item) => item.preset_id === value);
    baseURL = saved?.base_url ?? selected?.base_url ?? "";
    model = saved?.model ?? selected?.models[0] ?? "";
    apiKey = "";
    showApiKey = false;
    error = undefined;
    testResult = undefined;
  }

  async function submit(action: "save" | "test") {
    if (!ready) return;
    const snapshot = { preset_id: presetID, base_url: baseURL.trim(), model: model.trim(), api_key: apiKey };
    const submittedFingerprint = fingerprint;
    busy = action;
    error = undefined;
    try {
      if (action === "test") {
        const result = await api<{ ok: boolean; code: string; duration_ms: number }>(path + "/test", { body: snapshot });
        testResult = { ...result, fingerprint: submittedFingerprint };
      } else {
        const result = await api<ConfiguredModelProvider>(path, { method: "PUT", body: snapshot });
        queryClient.setQueryData<Settings>(["model-provider-settings", "opencode"], (old) => old ? {
          ...old, configured: [...old.configured.filter((item) => item.preset_id !== result.preset_id), result]
        } : old);
        toastSuccess(t("onboarding.generalSaved"));
        await onSaved(result);
        if (fingerprint === submittedFingerprint) {
          apiKey = "";
          showApiKey = false;
          savedFingerprint = JSON.stringify([presetID, baseURL.trim(), model.trim(), ""]);
        }
      }
    } catch (caught) { error = caught; }
    finally { busy = ""; }
  }
  const testCodes = new Set(["success", "authentication_failed", "rate_limited", "request_failed", "unreachable", "timeout", "invalid_response"]);
</script>

<!-- Modal owns the content width and inset; do not add a second form card/inset. -->
<div class="grid min-w-0 w-full gap-4 text-left">
  <p class="text-sm leading-relaxed text-text-secondary">{t("onboarding.apiDescription")}</p>
  {#if settings.error}<ErrorNotice error={settings.error} onRetry={() => void settings.refetch()} />{/if}
  {#if error}<ErrorNotice {error} />{/if}

  {#if configuredList.length > 0}
    <div class="flex flex-wrap items-center gap-1.5" aria-label={t("onboarding.apiProvider")}>
      {#each configuredList as item (item.preset_id)}
        {@const active = presetID === item.preset_id}
        <button
          type="button"
          class="inline-flex cursor-pointer items-center gap-1.5 rounded-full border px-2.5 py-1 text-2xs font-medium transition-colors {active
            ? 'border-accent bg-accent-subtle text-accent'
            : 'border-border bg-surface-subtle text-text-secondary hover:border-border-strong hover:text-text'}"
          aria-pressed={active}
          disabled={Boolean(busy)}
          onclick={() => selectPreset(item.preset_id)}
        >
          <CheckCircle2 size={11} class="shrink-0 text-success" aria-hidden="true" />
          <span class="truncate max-w-[160px]">{item.name || item.preset_id}</span>
        </button>
      {/each}
    </div>
  {/if}

  <form class="grid min-w-0 w-full gap-4" onsubmit={(event) => { event.preventDefault(); void submit("save"); }}>
    <fieldset class="grid min-w-0 gap-4 border-0 p-0" disabled={Boolean(busy) || !settings.data} aria-busy={Boolean(busy)}>
      <Field label={t("onboarding.apiProvider")}>
        <Select aria-label={t("onboarding.apiProvider")} value={presetID} onchange={(event) => selectPreset(event.currentTarget.value)}>
          <option value="">{settings.isLoading ? t("common.loading") : "—"}</option>
          {#each settings.data?.presets ?? [] as item (item.id)}
            {@const label = item.id === "custom" ? t("onboarding.apiCustom") : item.name}
            <option value={item.id}>{configuredIDs.has(item.id) ? `${label} ✓` : label}</option>
          {/each}
        </Select>
      </Field>
      <Field label={t("onboarding.apiBaseURL")} hint={baseUrlHint}>
        <Input type="url" aria-label={t("onboarding.apiBaseURL")} bind:value={baseURL} required maxlength={2048} placeholder="https://api.example.com/v1" />
      </Field>
      <Field label={t("onboarding.apiModel")} hint={t("onboarding.apiModelHint")}>
        <ModelPicker models={preset?.models ?? []} bind:value={model} label={t("onboarding.apiModel")} placeholder={modelPlaceholder} />
      </Field>
      <Field label={t("onboarding.apiKey")}>
        <div class="grid gap-1.5">
          {#if existing?.key_configured}
            <span class="inline-flex w-fit items-center gap-1 rounded-full border border-success/35 bg-success-subtle px-2 py-0.5 text-2xs font-medium text-success">
              <KeyRound size={11} aria-hidden="true" />
              {t("onboarding.apiKeyRetained")}
            </span>
          {/if}
          <div class="flex items-center gap-2">
            <Input
              type={showApiKey ? "text" : "password"}
              aria-label={t("onboarding.apiKey")}
              bind:value={apiKey}
              autocomplete="new-password"
              spellcheck={false}
              maxlength={8192}
              placeholder={existing?.key_configured ? t("onboarding.apiKeyRetained") : ""}
              class="min-w-0 flex-1"
            />
            <Button
              icon
              controlSize="md"
              type="button"
              aria-label={showApiKey ? t("settings.networkAccessHide") : t("settings.networkAccessShow")}
              title={showApiKey ? t("settings.networkAccessHide") : t("settings.networkAccessShow")}
              aria-pressed={showApiKey}
              onpointerdown={(event) => event.preventDefault()}
              onclick={() => (showApiKey = !showApiKey)}
            >
              {#if showApiKey}<EyeOff size={14} />{:else}<Eye size={14} />{/if}
            </Button>
          </div>
        </div>
      </Field>
      <p class="text-2xs leading-relaxed text-muted">{t("onboarding.apiPrivacy")}</p>
      <div class="flex min-w-0 flex-wrap justify-end gap-3">
        <Button type="button" disabled={!ready} title={!ready ? disabledReason : undefined} onclick={() => void submit("test")}>
          {#if busy === "test"}<LoaderCircle size={14} class="animate-spin" />{/if}{t("onboarding.apiTest")}
        </Button>
        <Button type="submit" variant="primary" disabled={!ready} title={!ready ? disabledReason : undefined}>
          {#if busy === "save"}<LoaderCircle size={14} class="animate-spin" />{/if}{t("onboarding.apiSave")}
        </Button>
      </div>
    </fieldset>
  </form>
  {#if testResult?.fingerprint === fingerprint}
    <p role={testResult.ok ? "status" : "alert"} class="text-xs leading-relaxed {testResult.ok ? 'text-success' : 'text-danger'}">
      {t(`onboarding.apiTest_${testCodes.has(testResult.code) ? testResult.code : "request_failed"}`)}
      {#if testResult.ok}
        <span class="ml-1 tabular-nums">({testResult.duration_ms} ms)</span>
        {#if !(savedFingerprint && savedFingerprint === fingerprint)}
          <span class="ml-1.5 text-text-secondary">· {t("onboarding.apiSave")}</span>
        {/if}
      {/if}
    </p>
  {/if}
  {#if savedFingerprint && savedFingerprint === fingerprint && !busy}
    <p class="flex items-center gap-2 text-xs text-success" role="status"><CheckCircle2 size={14} />{t("onboarding.generalSaved")}</p>
  {/if}
</div>
