<script lang="ts">
  import { createMutation, createQuery } from "@tanstack/svelte-query";
  import {
    AlertTriangle,
    ArrowLeft,
    ArrowRight,
    Bot,
    CheckCircle2,
    ChevronDown,
    ChevronUp,
    FolderGit2,
    FolderPlus,
    GitBranch,
    KeyRound,
    RefreshCw,
    Sparkles,
    Users,
    X
  } from "lucide-svelte";
  import { onDestroy, tick } from "svelte";
  import { api } from "../lib/api";
  import { providerName } from "../lib/helpers";
  import { t } from "../lib/i18n.svelte";
  import { clearOnboardingRequest } from "../lib/onboardingOverlay.svelte";
  import { queryClient } from "../lib/query";
  import { navigate } from "../lib/router.svelte";
  import { isAgentConfigured, isGeneralAgent, serviceModels } from "../lib/agents";
  import type {
    Agent,
    AgentService,
    Computer,
    Onboarding as OnboardingState,
    Page,
    Project,
    ProjectResource
  } from "../lib/types";
  import { Button, Field, Modal } from "../ui";
  import ModelPicker from "../ui/ModelPicker.svelte";
  import DirectoryPicker from "../components/DirectoryPicker.svelte";
  import ErrorNotice from "../components/ErrorNotice.svelte";
  import ModelAPISetup, { type ConfiguredModelProvider } from "../components/ModelAPISetup.svelte";
  import ProgrammingToolsPanel from "../components/ProgrammingToolsPanel.svelte";

  let { computer }: { computer: Computer } = $props();

  let step = $state(0);
  let alive = true;
  onDestroy(() => {
    alive = false;
  });

  // Step 2: Model configuration state for Lumi
  let selectedServiceId = $state("");
  let selectedModel = $state("");
  let selectionTouched = $state(false);
  let showCliDiagnostics = $state(false);
  let apiModalOpen = $state(false);
  let apiBusy = $state(false);
  let skipModelConfirmOpen = $state(false);
  let skipConfirmEl = $state<HTMLDivElement>();
  let modelSaveError = $state<unknown>(undefined);

  // Step 3: Optional first workspace folder state
  let pickedFolderPath = $state("");
  let folderBusy = $state(false);
  let removingResourceId = $state("");
  let folderError = $state<unknown>(undefined);

  const steps = $derived([
    t("onboarding.stepWelcome"),
    t("onboarding.stepModel"),
    t("onboarding.stepWorkspace")
  ]);

  const servicesQuery = createQuery<Page<AgentService>>(() => ({
    queryKey: ["agent-services", computer.id],
    queryFn: () => api<Page<AgentService>>(`/computers/${computer.id}/agent-services`)
  }));

  const agentsQuery = createQuery<Page<Agent>>(() => ({
    queryKey: ["agents", computer.id],
    queryFn: () => api<Page<Agent>>(`/computers/${computer.id}/agents`)
  }));

  const projectsQuery = createQuery<Page<Project>>(() => ({
    queryKey: ["projects", computer.id],
    queryFn: () => api<Page<Project>>(`/projects?computer_id=${encodeURIComponent(computer.id)}`)
  }));

  const defaultProject = $derived(
    projectsQuery.data?.items.find((p) => p.is_default) ?? projectsQuery.data?.items[0]
  );

  const resourcesQuery = createQuery<Page<ProjectResource>>(() => ({
    queryKey: ["resources", defaultProject?.id],
    queryFn: () => api<Page<ProjectResource>>(`/projects/${defaultProject!.id}/resources`),
    enabled: Boolean(defaultProject?.id)
  }));

  const services = $derived(servicesQuery.data?.items ?? []);
  const readyServices = $derived(
    services.filter((item) => item.status === "ready" && item.login_status === "authenticated")
  );
  const lumi = $derived((agentsQuery.data?.items ?? []).find((a) => isGeneralAgent(a)));
  const lumiConfigured = $derived(Boolean(lumi && isAgentConfigured(lumi)));

  const selectedService = $derived(
    readyServices.find((item) => item.id === selectedServiceId) ??
      services.find((item) => item.id === selectedServiceId)
  );
  const selectedServiceModels = $derived(serviceModels(selectedService));
  const canSaveModel = $derived(
    Boolean(selectedService && selectedService.status === "ready" && selectedService.login_status === "authenticated" && selectedModel.trim())
  );
  const saveModelDisabledReason = $derived.by(() => {
    if (canSaveModel || lumiConfigured) return undefined;
    if (readyServices.length === 0) return t("onboarding.noReadyEngines");
    if (!selectedService) return t("onboarding.readyEnginesTitle");
    if (!selectedModel.trim()) return t("onboarding.chooseModelForLumi");
    return undefined;
  });

  const localDirectories = $derived(
    (resourcesQuery.data?.items ?? []).filter(
      (r) => r.kind === "code_directory" || r.kind === "document_directory"
    )
  );

  // Auto-select Lumi's existing configuration or first ready service & model.
  $effect(() => {
    if (selectionTouched) return;
    if (lumi && lumi.agent_service_id && lumi.model) {
      selectedServiceId = lumi.agent_service_id;
      selectedModel = lumi.model;
      return;
    }
    if (!selectedServiceId && readyServices.length > 0) {
      const preferred =
        readyServices.find((s) => s.provider === "opencode" && serviceModels(s).length > 0) ??
        readyServices.find((s) => serviceModels(s).length > 0) ??
        readyServices[0];
      selectedServiceId = preferred.id;
      selectedModel = serviceModels(preferred)[0] ?? "";
    }
  });

  function chooseService(svc: AgentService) {
    selectionTouched = true;
    skipModelConfirmOpen = false;
    modelSaveError = undefined;
    selectedServiceId = svc.id;
    const models = serviceModels(svc);
    if (!models.includes(selectedModel)) {
      selectedModel = models[0] ?? "";
    }
  }

  const saveLumiModel = createMutation<Agent, Error, void>(() => ({
    mutationFn: async () => {
      if (!lumi) throw new Error(t("common.error"));
      if (!selectedService || !selectedModel.trim()) throw new Error(t("common.error"));
      return api<Agent>(`/agents/${lumi.id}`, {
        method: "PATCH",
        body: {
          expected_version: lumi.version,
          agent_service_id: selectedService.id,
          model: selectedModel.trim()
        }
      });
    },
    onSuccess: async () => {
      modelSaveError = undefined;
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["agents"] }),
        queryClient.invalidateQueries({ queryKey: ["agents-all"] }),
        queryClient.invalidateQueries({ queryKey: ["work-assistant"] }),
        queryClient.invalidateQueries({ queryKey: ["onboarding"] })
      ]);
      step = 2;
    },
    onError: (err) => {
      modelSaveError = err;
    }
  }));

  async function handleModelProviderSaved(saved: ConfiguredModelProvider) {
    apiModalOpen = false;
    await queryClient.invalidateQueries({ queryKey: ["agent-services", computer.id] });
    const refreshed = await api<Page<AgentService>>(`/computers/${computer.id}/agent-services`);
    queryClient.setQueryData(["agent-services", computer.id], refreshed);
    const opencodeSvc = refreshed.items.find((s) => s.provider === "opencode");
    if (opencodeSvc) {
      selectionTouched = true;
      skipModelConfirmOpen = false;
      selectedServiceId = opencodeSvc.id;
      selectedModel = saved.model_ref || saved.model;
    }
  }

  async function redetectServices() {
    await queryClient.invalidateQueries({ queryKey: ["agent-services", computer.id] });
  }

  async function connectPickedFolder(): Promise<boolean> {
    if (!defaultProject || !pickedFolderPath.trim() || folderBusy) return false;
    const projectId = defaultProject.id;
    const targetComputerId = computer.id;
    folderBusy = true;
    folderError = undefined;
    try {
      const pathValue = pickedFolderPath.trim();
      const baseName = pathValue.replace(/[\\/]+$/, "").split(/[\\/]/).filter(Boolean).pop() || pathValue;
      const reg = await api<{ command_id: string }>(`/computers/${targetComputerId}/resource-register`, {
        body: { path: pathValue }
      });
      let resolvedPath = pathValue;
      if (reg?.command_id) {
        for (let i = 0; i < 30; i += 1) {
          const cmd = await api<{ status: string; result?: { path?: string } }>(
            `/computers/${targetComputerId}/directory-list/${reg.command_id}`
          );
          if (cmd.status === "completed") {
            if (cmd.result?.path) resolvedPath = cmd.result.path;
            break;
          }
          if (cmd.status === "failed" || cmd.status === "expired") {
            throw new Error(t("resources.pickerRegisterFailed"));
          }
          await new Promise((r) => setTimeout(r, 100));
        }
      }
      const created = await api<ProjectResource>(`/projects/${projectId}/resources`, {
        body: { kind: "code_directory", name: baseName, path: resolvedPath }
      });
      await api(`/projects/${projectId}/resources/${created.id}/validate`, {
        body: { expected_version: created.version }
      });
      pickedFolderPath = "";
      await queryClient.invalidateQueries({ queryKey: ["resources", projectId] });
      return true;
    } catch (err) {
      folderError = err;
      return false;
    } finally {
      folderBusy = false;
    }
  }

  async function removeConnectedFolder(resource: ProjectResource) {
    if (!defaultProject || removingResourceId) return;
    const projectId = defaultProject.id;
    removingResourceId = resource.id;
    folderError = undefined;
    try {
      await api(`/projects/${projectId}/resources/${resource.id}?expected_version=${resource.version}`, {
        method: "DELETE"
      });
      await queryClient.invalidateQueries({ queryKey: ["resources", projectId] });
    } catch (err) {
      folderError = err;
    } finally {
      removingResourceId = "";
    }
  }

  async function handleEnterWorkspace() {
    if (pickedFolderPath.trim()) {
      const ok = await connectPickedFolder();
      if (!ok) return;
    }
    dismiss.mutate("/workbench");
  }

  const dismiss = createMutation<OnboardingState, Error, string>(() => ({
    mutationFn: () => api("/system/onboarding", { method: "PUT", body: { dismissed: true } }),
    onSuccess: (value, target) => {
      queryClient.setQueryData(["onboarding"], value);
      clearOnboardingRequest();
      navigate(target, { replace: true });
    }
  }));

  function handleStep1Continue() {
    if (canSaveModel && lumi) {
      // Skip redundant PATCH if Lumi already uses this exact service + model.
      if (lumi.agent_service_id === selectedServiceId && lumi.model === selectedModel.trim()) {
        step = 2;
      } else {
        saveLumiModel.mutate();
      }
    } else if (lumiConfigured) {
      step = 2;
    }
  }

  $effect(() => {
    if (!skipModelConfirmOpen) return;
    void tick().then(() => {
      if (typeof skipConfirmEl?.scrollIntoView === "function") {
        skipConfirmEl.scrollIntoView({ block: "nearest", behavior: "smooth" });
      }
    });
  });

  $effect(() => {
    const currentStep = step;
    void tick().then(() => {
      if (alive && currentStep === step) {
        document
          .querySelector<HTMLElement>("[data-onboarding-dialog] [data-onboarding-step] h2")
          ?.focus({ preventScroll: true });
      }
    });
  });
</script>

<Modal
  title={t("onboarding.title")}
  description={t("onboarding.subtitle")}
  dismissible={false}
  onClose={() => {}}
  maxWidth={780}
  layer={90}
  centered
  class="max-h-[calc(100dvh-32px)] flex flex-col"
  initialFocus="[data-onboarding-step] h2"
  data-onboarding-dialog
>
  {#snippet headerExtra()}
    <ol class="mt-4 flex flex-wrap items-center justify-center gap-2 text-xs" aria-label={t("onboarding.title")}>
      {#each steps as label, index (label)}
        <li class="flex items-center gap-2" aria-current={step === index ? "step" : undefined}>
          <span
            class="grid size-5 shrink-0 place-items-center rounded-full border {step > index
              ? 'border-success text-success'
              : step === index
                ? 'border-accent text-accent'
                : 'border-border text-muted'}"
          >
            {#if step > index}<CheckCircle2 size={12} />{:else}{index + 1}{/if}
          </span>
          <span class={step === index ? "font-medium text-text" : "text-muted"}>{label}</span>
          {#if index < steps.length - 1}
            <span class="h-px w-6 bg-border max-sm:w-3" aria-hidden="true"></span>
          {/if}
        </li>
      {/each}
    </ol>
  {/snippet}

  <div data-onboarding-step class="py-2">
    {#if dismiss.error}<ErrorNotice error={dismiss.error} />{/if}

    {#if step === 0}
      <!-- Step 1: Welcome & 3-Step Workflow -->
      <section class="grid gap-5 py-2">
        <div class="mx-auto max-w-[560px] text-center">
          <div class="mx-auto mb-3 grid size-11 place-items-center rounded-xl bg-accent-subtle text-accent">
            <Sparkles size={22} />
          </div>
          <h2 tabindex="-1" class="text-lg font-semibold tracking-tight text-text">
            {t("onboarding.welcomeHeadline")}
          </h2>
          <p class="mt-2 text-sm leading-relaxed text-text-secondary">
            {t("onboarding.welcomeSubhead")}
          </p>
        </div>

        <div class="grid grid-cols-3 gap-3 max-md:grid-cols-1">
          <div class="rounded-lg border border-border bg-surface-subtle p-4">
            <FolderGit2 size={18} class="mb-2.5 text-accent" />
            <h3 class="text-sm font-semibold text-text">{t("onboarding.welcomeCard1Title")}</h3>
            <p class="mt-1.5 text-xs leading-relaxed text-text-secondary">
              {t("onboarding.welcomeCard1Desc")}
            </p>
          </div>
          <div class="rounded-lg border border-border bg-surface-subtle p-4">
            <Users size={18} class="mb-2.5 text-accent" />
            <h3 class="text-sm font-semibold text-text">{t("onboarding.welcomeCard2Title")}</h3>
            <p class="mt-1.5 text-xs leading-relaxed text-text-secondary">
              {t("onboarding.welcomeCard2Desc")}
            </p>
          </div>
          <div class="rounded-lg border border-border bg-surface-subtle p-4">
            <GitBranch size={18} class="mb-2.5 text-accent" />
            <h3 class="text-sm font-semibold text-text">{t("onboarding.welcomeCard3Title")}</h3>
            <p class="mt-1.5 text-xs leading-relaxed text-text-secondary">
              {t("onboarding.welcomeCard3Desc")}
            </p>
          </div>
        </div>
      </section>
    {:else if step === 1}
      <!-- Step 2: Configure Lumi Model (Explicit Skip Confirmation Required) -->
      <section class="grid gap-4 py-1">
        <div class="text-center">
          <h2 tabindex="-1" class="flex items-center justify-center gap-2 text-md font-semibold text-text">
            <Bot size={18} class="text-accent" />
            {t("onboarding.modelHeading")}
          </h2>
          <p class="mt-1 text-xs leading-relaxed text-text-secondary">
            {t("onboarding.modelSubhead")}
          </p>
        </div>

        {#if modelSaveError}
          <ErrorNotice error={modelSaveError} />
        {/if}

        {#if lumiConfigured && lumi}
          <div class="flex items-center gap-2 rounded-lg border border-success/35 bg-success-subtle px-3.5 py-2.5 text-xs text-success">
            <CheckCircle2 size={15} class="shrink-0" />
            <span>
              {t("onboarding.lumiAlreadyReady", {
                provider: providerName(services.find((s) => s.id === lumi.agent_service_id)?.provider ?? ""),
                model: lumi.model ?? ""
              })}
            </span>
          </div>
        {/if}

        {#if readyServices.length > 0}
          <div class="grid gap-2">
            <div class="flex items-center justify-between">
              <span class="text-xs font-semibold text-text-secondary">{t("onboarding.readyEnginesTitle")}</span>
              <div class="flex items-center gap-2">
                <Button type="button" controlSize="sm" variant="ghost" loading={servicesQuery.isFetching} disabled={servicesQuery.isFetching} onclick={redetectServices}>
                  <RefreshCw size={12} />{t("onboarding.redetectCli")}
                </Button>
                <Button type="button" controlSize="sm" variant="secondary" onclick={() => { apiModalOpen = true; }}>
                  <KeyRound size={12} />{t("onboarding.configureApiKeyBtn")}
                </Button>
              </div>
            </div>
            <div class="grid grid-cols-2 gap-2 max-sm:grid-cols-1">
              {#each readyServices as svc (svc.id)}
                {@const active = selectedServiceId === svc.id}
                <button
                  type="button"
                  aria-pressed={active}
                  class="flex cursor-pointer items-center justify-between gap-2 rounded-lg border px-3.5 py-2.5 text-left transition {active
                    ? 'border-accent bg-accent-subtle/60 text-text'
                    : 'border-border bg-surface hover:bg-surface-subtle text-text-secondary'}"
                  onclick={() => chooseService(svc)}
                >
                  <span class="min-w-0">
                    <strong class="block truncate text-sm font-semibold text-text">{providerName(svc.provider)}</strong>
                    <span class="block truncate text-2xs text-muted">
                      {svc.provider_version || svc.provider}
                    </span>
                  </span>
                  {#if active}
                    <CheckCircle2 size={16} class="shrink-0 text-accent" />
                  {/if}
                </button>
              {/each}
            </div>
          </div>

          {#if selectedService}
            <Field label={t("onboarding.chooseModelForLumi")}>
              <ModelPicker
                bind:value={selectedModel}
                models={selectedServiceModels}
                placeholder={t("onboarding.model")}
              />
            </Field>
          {/if}
        {:else}
          <div class="grid gap-3 rounded-lg border border-border bg-surface-subtle p-4 text-center">
            <p class="m-0 text-xs leading-relaxed text-text-secondary">{t("onboarding.noReadyEngines")}</p>
            <div class="flex flex-wrap items-center justify-center gap-2">
              <Button type="button" variant="primary" onclick={() => { apiModalOpen = true; }}>
                <KeyRound size={14} />{t("onboarding.configureApiKeyBtn")}
              </Button>
              <Button type="button" variant="secondary" loading={servicesQuery.isFetching} disabled={servicesQuery.isFetching} onclick={redetectServices}>
                <RefreshCw size={14} />{t("onboarding.redetectCli")}
              </Button>
            </div>
          </div>
        {/if}

        <!-- Collapsible full CLI diagnostics -->
        <div class="border-t border-border pt-2">
          <button
            type="button"
            class="flex w-full cursor-pointer items-center justify-between rounded-sm py-1 text-xs font-medium text-muted hover:text-text"
            onclick={() => { showCliDiagnostics = !showCliDiagnostics; }}
          >
            <span>{showCliDiagnostics ? t("onboarding.hideCliDetails") : t("onboarding.showCliDetails")}</span>
            {#if showCliDiagnostics}<ChevronUp size={14} />{:else}<ChevronDown size={14} />{/if}
          </button>
          {#if showCliDiagnostics}
            <div class="mt-2">
              <ProgrammingToolsPanel {computer} autoDetect />
            </div>
          {/if}
        </div>

        <!-- Explicit confirmation panel when user chooses to skip model setup -->
        {#if skipModelConfirmOpen}
          <div
            bind:this={skipConfirmEl}
            role="alert"
            class="grid gap-2.5 rounded-lg border border-warning/50 bg-warning-subtle p-3.5 text-xs"
            data-skip-model-confirm
          >
            <div class="flex items-start gap-2">
              <AlertTriangle size={15} class="mt-0.5 shrink-0 text-warning" />
              <div class="grid gap-1">
                <strong class="font-semibold text-text">{t("onboarding.skipModelConfirmTitle")}</strong>
                <p class="m-0 leading-relaxed text-text-secondary">{t("onboarding.skipModelConfirmDesc")}</p>
              </div>
            </div>
            <div class="flex flex-wrap justify-end gap-2">
              <Button type="button" controlSize="sm" variant="secondary" onclick={() => { skipModelConfirmOpen = false; }}>
                {t("onboarding.skipModelCancelBtn")}
              </Button>
              <Button
                type="button"
                controlSize="sm"
                variant="danger"
                onclick={() => {
                  skipModelConfirmOpen = false;
                  step = 2;
                }}
              >
                {t("onboarding.skipModelConfirmBtn")}
              </Button>
            </div>
          </div>
        {/if}
      </section>
    {:else}
      <!-- Step 3: Optional First Workspace Folder -->
      <section class="grid gap-4 py-1">
        <div class="text-center">
          <h2 tabindex="-1" class="flex items-center justify-center gap-2 text-md font-semibold text-text">
            <FolderPlus size={18} class="text-accent" />
            {t("onboarding.workspaceHeading")}
          </h2>
          <p class="mt-1 text-xs leading-relaxed text-text-secondary">
            {t("onboarding.workspaceSubhead")}
          </p>
        </div>

        {#if folderError}
          <ErrorNotice error={folderError} />
        {/if}

        {#if localDirectories.length > 0}
          <div class="flex flex-wrap items-center gap-1.5 rounded-lg border border-success/35 bg-success-subtle px-3 py-2 text-xs text-success">
            <CheckCircle2 size={14} class="shrink-0" />
            <span class="font-medium">{t("onboarding.workspaceAdded", { count: localDirectories.length })}</span>
            {#each localDirectories as dir (dir.id)}
              <span class="inline-flex items-center gap-1 rounded bg-surface px-1.5 py-0.5 text-2xs text-text">
                <span>{dir.name}</span>
                <button
                  type="button"
                  class="inline-grid size-4 cursor-pointer place-items-center rounded-sm text-muted transition-colors hover:bg-surface-hover hover:text-danger disabled:opacity-50"
                  aria-label={`${t("common.delete")} ${dir.name}`}
                  title={t("common.delete")}
                  disabled={Boolean(removingResourceId)}
                  onclick={() => void removeConnectedFolder(dir)}
                >
                  <X size={11} aria-hidden="true" />
                </button>
              </span>
            {/each}
          </div>
        {/if}

        {#if defaultProject}
          <div class="grid gap-2.5">
            <DirectoryPicker
              computerId={computer.id}
              selectedPath={pickedFolderPath}
              onSelect={(p) => { pickedFolderPath = p; }}
            />
            {#if pickedFolderPath}
              <div class="flex items-center justify-between gap-2 rounded-md border border-border bg-surface-subtle px-3 py-2 text-xs">
                <span class="min-w-0 truncate font-mono text-text">{pickedFolderPath}</span>
                <Button type="button" controlSize="sm" variant="primary" loading={folderBusy} onclick={connectPickedFolder}>
                  {t("onboarding.workspaceAddBtn")}
                </Button>
              </div>
            {/if}
          </div>
        {/if}
      </section>
    {/if}
  </div>

  {#snippet footer()}
    <div class="flex flex-wrap items-center justify-between gap-2">
      {#if step === 0}
        <span></span>
        <Button variant="primary" onclick={() => { step = 1; }}>
          {t("onboarding.startSetup")}<ArrowRight size={14} />
        </Button>
      {:else if step === 1}
        <Button disabled={saveLumiModel.isPending} onclick={() => { skipModelConfirmOpen = false; step = 0; }}>
          <ArrowLeft size={14} />{t("onboarding.back")}
        </Button>
        <Button
          variant="ghost"
          disabled={saveLumiModel.isPending}
          onclick={() => { skipModelConfirmOpen = true; }}
        >
          {t("onboarding.skipModelLink")}
        </Button>
        <Button
          variant="primary"
          loading={saveLumiModel.isPending}
          disabled={!canSaveModel && !lumiConfigured}
          title={saveModelDisabledReason}
          onclick={handleStep1Continue}
        >
          {t("onboarding.saveModelAndContinue")}<ArrowRight size={14} />
        </Button>
      {:else}
        <Button disabled={dismiss.isPending || folderBusy} onclick={() => { step = 1; }}>
          <ArrowLeft size={14} />{t("onboarding.back")}
        </Button>
        {#if localDirectories.length === 0}
          <Button variant="ghost" disabled={dismiss.isPending || folderBusy} onclick={() => dismiss.mutate("/workbench")}>
            {t("onboarding.workspaceSkipBtn")}
          </Button>
        {/if}
        <Button variant="primary" loading={dismiss.isPending || folderBusy} disabled={dismiss.isPending || folderBusy} onclick={() => void handleEnterWorkspace()}>
          {t("onboarding.enterWorkspace")}<ArrowRight size={14} />
        </Button>
      {/if}
    </div>
  {/snippet}
</Modal>

{#if apiModalOpen}
  <Modal
    title={t("onboarding.stepAPI")}
    description={t("onboarding.apiDescription")}
    onClose={() => { if (!apiBusy) apiModalOpen = false; }}
    closeDisabled={apiBusy}
    maxWidth={600}
    layer={100}
    centered
  >
    <ModelAPISetup
      onSaved={handleModelProviderSaved}
      onReadyChange={() => {}}
      onBusyChange={(busy) => { apiBusy = busy; }}
    />
  </Modal>
{/if}
