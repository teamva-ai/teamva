<script lang="ts">
  import { Button, Input, Modal, Select, Textarea } from "../ui";
  import { createMutation, createQuery } from "@tanstack/svelte-query";
  import {
    AlertCircle,
    ArrowUp,
    BookOpenText,
    Bot,
    CalendarClock,
    ChevronRight,
    FolderCheck,
    FolderPlus,
    GitBranch,
    GitFork,
    MessageSquareText,
    Pencil,
    Plus,
    Sparkles
  } from "lucide-svelte";
  import { tick } from "svelte";
  import ConfirmDialog from "../components/ConfirmDialog.svelte";
  import DirectoryPicker from "../components/DirectoryPicker.svelte";
  import ErrorNotice from "../components/ErrorNotice.svelte";
  import Link from "../components/Link.svelte";
  import Loading from "../components/Loading.svelte";
  import RequireProject from "../components/RequireProject.svelte";
  import StatusBadge from "../components/StatusBadge.svelte";
  import { isAgentConfigured, isGeneralAgent } from "../lib/agents";
  import { api } from "../lib/api";
  import { formatTime, providerName } from "../lib/helpers";
  import { localeInfo, t } from "../lib/i18n.svelte";
  import { onboardingOverlay, requestOnboarding } from "../lib/onboardingOverlay.svelte";
  import { queryClient } from "../lib/query";
  import { navigate } from "../lib/router.svelte";
  import { scheduleInstantLabel } from "../lib/scheduleConfig";
  import { toastSuccess } from "../lib/toast.svelte";
  import type {
    ConversationGraphDetail,
    ConversationNode,
    Issue,
    MemoryEntry,
    Page,
    Project,
    ProjectResource,
    ScheduledTask
  } from "../lib/types";
  import { useConsole } from "./shared.svelte";

  const context = useConsole();
  const project = $derived(context.project);
  const computerId = $derived(context.computer?.id ?? "");

  type OverviewIssues = Page<Issue> & { recent: Issue[]; total?: number; open_total?: number };
  const issues = createQuery<OverviewIssues>(() => ({
    queryKey: ["issues", project?.id, "overview"],
    queryFn: async ({ queryKey, signal }) => {
      const path = `/projects/${encodeURIComponent(String(queryKey[1]))}/issues?limit=8`;
      const [recent, open] = await Promise.all([
        api<Page<Issue> & { total?: number }>(path, { signal }),
        api<Page<Issue> & { total?: number }>(`${path}&status=open`, { signal })
      ]);
      return {
        items: [...new Map([...open.items, ...recent.items].map((item) => [item.id, item])).values()],
        recent: recent.items,
        total: recent.total,
        open_total: open.total
      };
    },
    enabled: Boolean(project),
    refetchInterval: onboardingOverlay.requested ? false : 4_000
  }));
  const schedules = createQuery<Page<ScheduledTask>>(() => ({
    queryKey: ["schedules", project?.id],
    queryFn: () => api<Page<ScheduledTask>>(`/projects/${project!.id}/scheduled-tasks`),
    enabled: Boolean(project)
  }));
  const resources = createQuery<Page<ProjectResource>>(() => ({
    queryKey: ["resources", project?.id],
    queryFn: () => api<Page<ProjectResource>>(`/projects/${project!.id}/resources`),
    enabled: Boolean(project)
  }));
  const memories = createQuery<Page<MemoryEntry>>(() => ({
    queryKey: ["memories", project?.id],
    queryFn: () => api<Page<MemoryEntry>>(`/projects/${project!.id}/memories`),
    enabled: Boolean(project)
  }));

  function timestamp(value?: string) {
    const parsed = value ? Date.parse(value) : NaN;
    return Number.isFinite(parsed) ? parsed : 0;
  }
  function recentFirst(a: { updated_at: string; id: string }, b: { updated_at: string; id: string }) {
    return timestamp(b.updated_at) - timestamp(a.updated_at) || a.id.localeCompare(b.id);
  }
  function objectTarget(kind: "issue" | "memory" | "resource" | "schedule", id: string) {
    const paths = { issue: "issues", memory: "memories", resource: "resources", schedule: "schedules" };
    return `/${paths[kind]}?${kind}=${encodeURIComponent(id)}`;
  }

  const issueItems = $derived(
    [...(issues.data?.items ?? [])].sort(
      (a, b) => Number(b.status === "open") - Number(a.status === "open") || recentFirst(a, b)
    )
  );
  const openIssueCount = $derived(
    issues.data?.open_total ?? issueItems.filter((item) => item.status === "open").length
  );
  const scheduleItems = $derived(
    [...(schedules.data?.items ?? [])].sort(
      (a, b) =>
        Number(b.enabled) - Number(a.enabled) ||
        (timestamp(a.next_run_at) || Infinity) - (timestamp(b.next_run_at) || Infinity) ||
        recentFirst(a, b)
    )
  );
  const resourceItems = $derived([...(resources.data?.items ?? [])].sort(recentFirst));
  const memoryItems = $derived([...(memories.data?.items ?? [])].sort(recentFirst));
  const recentActivity = $derived(
    [
      ...(issues.data?.recent ?? []).map((item) => ({
        ...item,
        target: objectTarget("issue", item.id),
        label: t("shell.issues"),
        title: item.title?.trim() || t("issues.untitled")
      })),
      ...scheduleItems.map((item) => ({
        ...item,
        target: objectTarget("schedule", item.id),
        label: t("shell.schedules"),
        title: item.name?.trim() || t("search.untitled")
      })),
      ...resourceItems.map((item) => ({
        ...item,
        target: objectTarget("resource", item.id),
        label: t("shell.resources"),
        title: item.name?.trim() || t("search.untitled")
      })),
      ...memoryItems.map((item) => ({
        ...item,
        target: objectTarget("memory", item.id),
        label: t("shell.memories"),
        title: item.title?.trim() || t("search.untitled")
      }))
    ]
      .sort(recentFirst)
      .slice(0, 5)
  );
  const localDirectories = $derived(
    resourceItems.filter((r) => r.kind === "code_directory" || r.kind === "document_directory")
  );
  const hasGitRepo = $derived(
    resourceItems.some((r) => r.kind === "code_directory" && r.git_detected)
  );
  const hasProjectActivity = $derived(
    issueItems.length > 0 || scheduleItems.length > 0 || resourceItems.length > 0 || memoryItems.length > 0
  );

  const loading = $derived(
    [issues.isLoading, schedules.isLoading, resources.isLoading, memories.isLoading].some(Boolean)
  );

  // Agent selection for Launchpad
  const configuredAgents = $derived(
    context.agents.filter((item) => item.status !== "disabled" && isAgentConfigured(item))
  );
  const defaultAgent = $derived(
    configuredAgents.find((item) => isGeneralAgent(item)) ?? configuredAgents[0]
  );
  let chosenAgentId = $state("");
  const activeAgent = $derived(
    configuredAgents.find((item) => item.id === chosenAgentId) ?? defaultAgent
  );
  const activeAgentService = $derived(
    activeAgent ? context.services.find((s) => s.id === activeAgent.agent_service_id) : undefined
  );

  // Launchpad composer state
  type PendingLaunch =
    | { mode: "issue"; projectId: string; issueId: string }
    | { mode: "chat"; projectId: string; graphId: string; graphVersion: number; rootNodeId?: string };
  let launchMode = $state<"issue" | "chat">("issue");
  let promptDraft = $state("");
  let promptTextarea = $state<HTMLTextAreaElement>();
  let launchError = $state<unknown>(undefined);
  let pendingLaunch = $state<PendingLaunch | null>(null);
  let pendingTemplate = $state<string | null>(null);
  let worktreeOverride = $state<boolean | null>(null);
  const worktreeEnabled = $derived(hasGitRepo && (worktreeOverride ?? true));

  function draftStorageKey(projectId: string) {
    return `teamva.workbench.draft.${projectId}`;
  }

  function readDraftFromSession(projectId: string): string {
    try {
      return typeof sessionStorage !== "undefined" ? sessionStorage.getItem(draftStorageKey(projectId)) ?? "" : "";
    } catch {
      return "";
    }
  }

  function writeDraftToSession(projectId: string, value: string) {
    try {
      if (typeof sessionStorage === "undefined") return;
      if (value) sessionStorage.setItem(draftStorageKey(projectId), value);
      else sessionStorage.removeItem(draftStorageKey(projectId));
    } catch {
      // Ignore storage quota or private mode errors.
    }
  }

  // Quick folder picker modal
  let folderModalOpen = $state(false);
  let pickedFolderPath = $state("");
  let folderBusy = $state(false);
  let folderError = $state<unknown>(undefined);

  const quickTemplates = $derived([
    t("onboarding.homeTemplate1"),
    t("onboarding.homeTemplate2"),
    t("onboarding.homeTemplate3")
  ]);

  function applyTemplate(text: string) {
    if (promptDraft.trim() && promptDraft.trim() !== text.trim()) {
      pendingTemplate = text;
      return;
    }
    if (promptDraft !== text) pendingLaunch = null;
    promptDraft = text;
    void tick().then(() => {
      promptTextarea?.focus();
    });
  }

  function confirmApplyTemplate() {
    if (pendingTemplate === null) return;
    if (promptDraft !== pendingTemplate) pendingLaunch = null;
    promptDraft = pendingTemplate;
    pendingTemplate = null;
    void tick().then(() => {
      promptTextarea?.focus();
    });
  }

  const startLaunch = createMutation<void, Error, void>(() => ({
    mutationFn: async () => {
      const text = promptDraft.trim();
      if (!project || !text) return;
      if (!activeAgent) {
        requestOnboarding();
        return;
      }
      const projectId = project.id;
      const agent = activeAgent;
      const mode = launchMode;
      const worktree = worktreeEnabled;
      if (mode === "issue") {
        let issueId =
          pendingLaunch?.mode === "issue" && pendingLaunch.projectId === projectId
            ? pendingLaunch.issueId
            : "";
        if (!issueId) {
          const firstLine = text.split(/\r?\n/)[0]?.trim() ?? text;
          const title = firstLine.length > 64 ? firstLine.slice(0, 64) + "…" : firstLine;
          const issue = await api<Issue>(`/projects/${projectId}/issues`, {
            body: {
              title,
              description: text,
              status: "open",
              worktree_hint: worktree
            }
          });
          issueId = issue.id;
          pendingLaunch = { mode: "issue", projectId, issueId };
          void queryClient.invalidateQueries({ queryKey: ["issues", projectId] });
        }
        await api(`/issues/${issueId}/comments`, {
          body: {
            body: `@${agent.name} ${text}`,
            mentioned_agent_ids: [agent.id]
          }
        });
        pendingLaunch = null;
        if (project?.id === projectId) promptDraft = "";
        writeDraftToSession(projectId, "");
        await queryClient.invalidateQueries({ queryKey: ["issues", projectId] });
        navigate(`/issues?issue=${encodeURIComponent(issueId)}`);
      } else {
        let graphId =
          pendingLaunch?.mode === "chat" && pendingLaunch.projectId === projectId
            ? pendingLaunch.graphId
            : "";
        let graphVersion =
          pendingLaunch?.mode === "chat" && pendingLaunch.projectId === projectId
            ? pendingLaunch.graphVersion
            : 0;
        let rootNodeId =
          pendingLaunch?.mode === "chat" && pendingLaunch.projectId === projectId
            ? pendingLaunch.rootNodeId ?? ""
            : "";
        if (!graphId) {
          const firstLine = text.split(/\r?\n/)[0]?.trim() ?? text;
          const title = firstLine.length > 64 ? firstLine.slice(0, 64) + "…" : firstLine;
          const detail = await api<ConversationGraphDetail>(`/projects/${projectId}/conversation-graphs`, {
            body: { title }
          });
          graphId = detail.graph.id;
          graphVersion = detail.graph.version;
          pendingLaunch = { mode: "chat", projectId, graphId, graphVersion };
          void queryClient.invalidateQueries({ queryKey: ["conversation-graphs", projectId] });
        }
        if (!rootNodeId) {
          const rootNode = await api<ConversationNode>(`/conversation-graphs/${graphId}/root`, {
            body: { agent_id: agent.id, expected_version: graphVersion }
          });
          rootNodeId = rootNode.id;
          pendingLaunch = { mode: "chat", projectId, graphId, graphVersion, rootNodeId };
        }
        await api(`/conversation-nodes/${rootNodeId}/messages`, {
          body: { body: text, expected_agent_id: agent.id },
          headers: { "Idempotency-Key": `launch-${Date.now()}-${Math.random().toString(36).slice(2, 8)}` }
        });
        pendingLaunch = null;
        if (project?.id === projectId) promptDraft = "";
        writeDraftToSession(projectId, "");
        await queryClient.invalidateQueries({ queryKey: ["conversation-graphs", projectId] });
        navigate(`/conversations?graph=${encodeURIComponent(graphId)}`);
      }
    },
    onError: (err) => {
      launchError = err;
    }
  }));

  function submitLaunch() {
    launchError = undefined;
    if (!promptDraft.trim() || startLaunch.isPending) return;
    startLaunch.mutate();
  }

  async function addQuickFolder() {
    if (!project || !computerId || !pickedFolderPath.trim() || folderBusy) return;
    const projectId = project.id;
    const targetComputerId = computerId;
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
      folderModalOpen = false;
      const nextCount = localDirectories.length + 1;
      await queryClient.invalidateQueries({ queryKey: ["resources", projectId] });
      toastSuccess(t("onboarding.workspaceAdded", { count: nextCount }));
    } catch (err) {
      folderError = err;
    } finally {
      folderBusy = false;
    }
  }

  // Project inline editing (preserves default project protection)
  let nameEditing = $state(false);
  let descriptionEditing = $state(false);
  let nameDraft = $state("");
  let descriptionDraft = $state("");
  let nameInput = $state<HTMLInputElement>();
  let descriptionInput = $state<HTMLTextAreaElement>();
  let editingProjectId = $state("");

  $effect(() => {
    if (!project || editingProjectId === project.id) return;
    editingProjectId = project.id;
    nameEditing = false;
    descriptionEditing = false;
    nameDraft = project.name;
    descriptionDraft = project.description ?? "";
    promptDraft = readDraftFromSession(project.id);
    pendingTemplate = null;
    worktreeOverride = null;
    launchError = undefined;
    pendingLaunch = null;
    folderModalOpen = false;
    pickedFolderPath = "";
    folderError = undefined;
    updateProject.reset();
  });

  $effect(() => {
    if (!project || editingProjectId !== project.id) return;
    writeDraftToSession(project.id, promptDraft);
  });

  function applyProjectUpdate(updated: Project) {
    queryClient.setQueryData<Page<Project>>(["projects", computerId], (current) => {
      if (!current) return current;
      return {
        ...current,
        items: current.items.map((item) => (item.id === updated.id ? updated : item))
      };
    });
    queryClient.invalidateQueries({ queryKey: ["projects", computerId] });
  }

  const updateProject = createMutation<Project, Error, { name?: string; description?: string }>(() => ({
    mutationFn: (patch) =>
      api<Project>(`/projects/${project!.id}`, {
        method: "PATCH",
        body: { expected_version: project!.version, ...patch }
      }),
    onSuccess: (updated) => {
      nameDraft = updated.name;
      descriptionDraft = updated.description ?? "";
      nameEditing = false;
      descriptionEditing = false;
      applyProjectUpdate(updated);
    }
  }));

  const error = $derived(
    issues.error ?? schedules.error ?? resources.error ?? memories.error
  );

  function startNameEdit() {
    if (!project || project.is_default || updateProject.isPending) return;
    nameDraft = project.name;
    nameEditing = true;
    void tick().then(() => {
      nameInput?.focus();
      const length = nameInput?.value.length ?? 0;
      nameInput?.setSelectionRange(length, length);
    });
  }

  function commitName() {
    if (!project || project.is_default || !nameEditing || updateProject.isPending) return;
    const value = nameDraft.trim();
    if (!value || value === project.name) {
      nameDraft = project.name;
      nameEditing = false;
      return;
    }
    updateProject.mutate({ name: value });
  }

  function startDescriptionEdit() {
    if (!project || updateProject.isPending) return;
    descriptionDraft = project.description ?? "";
    descriptionEditing = true;
    void tick().then(() => {
      descriptionInput?.focus();
      const length = descriptionInput?.value.length ?? 0;
      descriptionInput?.setSelectionRange(length, length);
    });
  }

  function commitDescription() {
    if (!project || !descriptionEditing || updateProject.isPending) return;
    const value = descriptionDraft.trim();
    if (value === (project.description ?? "").trim()) {
      descriptionEditing = false;
      return;
    }
    updateProject.mutate({ description: value });
  }
</script>

<RequireProject>
  {#if error}
    <div class="p-5"><ErrorNotice {error} /></div>
  {:else if loading}
    <Loading block />
  {:else}
    <div class="min-h-full bg-surface">
      <!-- Top Context Strip -->
      <header class="border-b border-border/70 px-7 py-4 max-md:px-4">
        <div class="mx-auto flex max-w-[980px] flex-wrap items-center justify-between gap-3">
          <div class="min-w-0 flex-1">
            {#if project?.is_default}
              <div class="flex flex-wrap items-center gap-2">
                <h1 class="m-0 min-w-0 break-words text-lg font-semibold text-text">{project.name}</h1>
                <span class="rounded-full border border-border px-2 py-0.5 text-2xs text-muted">{t("defaultProject.badge")}</span>
              </div>
            {:else if nameEditing}
              <Input
                class="!min-h-0 !border-0 !bg-transparent !p-0 text-lg font-semibold !shadow-none focus:!border-transparent"
                bind:ref={nameInput}
                bind:value={nameDraft}
                aria-label={t("settings.projectName")}
                disabled={updateProject.isPending}
                onblur={commitName}
                onkeydown={(event) => {
                  if (event.key === "Enter") {
                    event.preventDefault();
                    (event.currentTarget as HTMLInputElement).blur();
                  } else if (event.key === "Escape") {
                    nameDraft = project?.name ?? "";
                    nameEditing = false;
                  }
                }}
              />
            {:else}
              <button
                class="group/name flex max-w-full cursor-text items-center gap-1.5 border-0 bg-transparent p-0 text-left"
                type="button"
                aria-label={project?.name?.trim() || t("search.untitled")}
                title={t("common.edit")}
                onclick={startNameEdit}
              >
                <h1 class="m-0 min-w-0 break-words text-lg font-semibold text-text">
                  {project?.name?.trim() || t("search.untitled")}
                </h1>
                <Pencil size={12} class="shrink-0 text-muted opacity-0 transition-opacity group-hover/name:opacity-100 group-focus-visible/name:opacity-100" />
              </button>
            {/if}

            {#if descriptionEditing}
              <Textarea
                class="mt-1 !min-h-0 resize-none !border-0 !bg-transparent !p-0 text-xs text-secondary !shadow-none focus:!border-transparent"
                rows={1}
                bind:ref={descriptionInput}
                bind:value={descriptionDraft}
                aria-label={t("settings.description")}
                disabled={updateProject.isPending}
                onblur={commitDescription}
                onkeydown={(event) => {
                  if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
                    event.preventDefault();
                    (event.currentTarget as HTMLTextAreaElement).blur();
                  } else if (event.key === "Escape") {
                    descriptionDraft = project?.description ?? "";
                    descriptionEditing = false;
                  }
                }}
              />
            {:else}
              <button
                class="group/note mt-0.5 flex max-w-[640px] cursor-text items-center gap-1.5 border-0 bg-transparent p-0 text-left"
                type="button"
                aria-label={project?.description?.trim() || t("workbench.noProjectNote")}
                title={t("common.edit")}
                onclick={startDescriptionEdit}
              >
                <p class="m-0 truncate text-xs {project?.description?.trim() ? 'text-secondary' : 'text-muted'}">
                  {project?.description?.trim() || t("workbench.noProjectNote")}
                </p>
                <Pencil size={11} class="shrink-0 text-muted opacity-0 transition-opacity group-hover/note:opacity-100 group-focus-visible/note:opacity-100" />
              </button>
            {/if}
          </div>

          <!-- Context Status Pills -->
          <div class="flex flex-wrap items-center gap-2">
            {#if localDirectories.length > 0}
              <div class="inline-flex items-center gap-1">
                <Link
                  to="/resources"
                  class="inline-flex h-8 items-center gap-1.5 rounded-full border border-border bg-surface-subtle px-3 text-xs text-text-secondary hover:bg-surface-hover hover:text-text"
                >
                  <FolderCheck size={13} class="text-accent" />
                  <span>{t("onboarding.homeFoldersConnected", { count: localDirectories.length })}</span>
                </Link>
                <button
                  type="button"
                  class="inline-grid size-8 cursor-pointer place-items-center rounded-full border border-dashed border-border bg-transparent text-text-secondary transition hover:border-accent hover:text-text"
                  title={t("onboarding.homeAddFolder")}
                  aria-label={t("onboarding.homeAddFolder")}
                  onclick={() => { folderModalOpen = true; }}
                >
                  <Plus size={13} />
                </button>
              </div>
            {:else}
              <button
                type="button"
                class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-full border border-dashed border-border bg-transparent px-3 text-xs text-text-secondary transition hover:border-accent hover:text-text"
                onclick={() => { folderModalOpen = true; }}
              >
                <FolderPlus size={13} class="text-accent" />
                <span>{t("onboarding.homeAddFolder")}</span>
              </button>
            {/if}

            {#if activeAgent}
              <Link
                to="/agents"
                class="inline-flex h-8 items-center gap-1.5 rounded-full border border-border bg-surface-subtle px-3 text-xs text-text-secondary hover:bg-surface-hover hover:text-text"
              >
                <Bot size={13} class="text-accent" />
                <span>{activeAgent.name}{activeAgentService ? ` · ${providerName(activeAgentService.provider)}` : ""}</span>
              </Link>
            {:else}
              <button
                type="button"
                class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-full border border-warning/50 bg-warning-subtle px-3 text-xs font-medium text-warning transition hover:opacity-90"
                onclick={requestOnboarding}
              >
                <AlertCircle size={13} />
                <span>{t("onboarding.homeModelNeeded")}</span>
              </button>
            {/if}
          </div>
        </div>
        {#if updateProject.error}
          <div class="mx-auto mt-3 flex max-w-[980px] items-start gap-2">
            <div class="min-w-0 flex-1">
              <ErrorNotice
                error={updateProject.error}
                onRetry={updateProject.variables ? () => updateProject.mutate(updateProject.variables!) : undefined}
              />
            </div>
            <Button
              type="button"
              controlSize="sm"
              variant="ghost"
              onclick={() => updateProject.reset()}
            >
              {t("common.close")}
            </Button>
          </div>
        {/if}
      </header>

      <!-- Action-First Hero Launchpad -->
      <section class="px-7 pb-8 pt-10 max-md:px-4 max-md:pt-6">
        <div class="mx-auto grid max-w-[740px] gap-5">
          <div class="text-center">
            <h2 class="m-0 text-2xl font-semibold tracking-tight text-text max-md:text-xl">
              {t("onboarding.homeGreeting", { agent: activeAgent?.name ?? "Lumi" })}
            </h2>
          </div>

          {#if launchError}
            <div class="flex items-start gap-2">
              <div class="min-w-0 flex-1">
                <ErrorNotice error={launchError} onRetry={promptDraft.trim() ? submitLaunch : undefined} />
              </div>
              <Button
                type="button"
                controlSize="sm"
                variant="ghost"
                onclick={() => { launchError = undefined; }}
              >
                {t("common.close")}
              </Button>
            </div>
          {/if}

          <div class="rounded-2xl border border-border bg-surface-subtle/60 p-3 shadow-sm transition-colors focus-within:border-accent/60">
            <Textarea
              bind:ref={promptTextarea}
              bind:value={promptDraft}
              rows={3}
              aria-label={t("onboarding.homePlaceholder")}
              placeholder={t("onboarding.homePlaceholder")}
              class="!min-h-[84px] w-full resize-none !border-0 !bg-transparent px-2 py-1 text-sm leading-relaxed text-text !shadow-none"
              oninput={() => {
                if (pendingLaunch) pendingLaunch = null;
              }}
              onkeydown={(event) => {
                if (event.key === "Enter" && !event.shiftKey && !event.isComposing) {
                  event.preventDefault();
                  submitLaunch();
                }
              }}
            />

            <div class="mt-2 flex flex-wrap items-center justify-between gap-2 border-t border-border/60 pt-2.5">
              <div class="flex flex-wrap items-center gap-1.5">
                <div class="inline-flex rounded-lg border border-border bg-surface p-0.5 text-xs" role="group">
                  <button
                    type="button"
                    aria-pressed={launchMode === "issue"}
                    class="inline-flex cursor-pointer items-center gap-1.5 rounded-md px-2.5 py-1 font-medium transition {launchMode === 'issue'
                      ? 'bg-control text-control-text'
                      : 'text-muted hover:text-text'}"
                    title={t("onboarding.homeModeIssueHint")}
                    onclick={() => {
                      if (launchMode !== "issue") pendingLaunch = null;
                      launchMode = "issue";
                    }}
                  >
                    <MessageSquareText size={13} />{t("onboarding.homeModeIssue")}
                  </button>
                  <button
                    type="button"
                    aria-pressed={launchMode === "chat"}
                    class="inline-flex cursor-pointer items-center gap-1.5 rounded-md px-2.5 py-1 font-medium transition {launchMode === 'chat'
                      ? 'bg-control text-control-text'
                      : 'text-muted hover:text-text'}"
                    title={t("onboarding.homeModeChatHint")}
                    onclick={() => {
                      if (launchMode !== "chat") pendingLaunch = null;
                      launchMode = "chat";
                    }}
                  >
                    <GitFork size={13} />{t("onboarding.homeModeChat")}
                  </button>
                </div>

                {#if launchMode === "issue"}
                  <button
                    type="button"
                    aria-pressed={worktreeEnabled}
                    disabled={!hasGitRepo}
                    title={hasGitRepo ? t("issues.worktreeHint") : t("issues.worktreeDisabledHint")}
                    class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border px-2.5 text-xs font-medium transition disabled:cursor-not-allowed disabled:opacity-50 {worktreeEnabled
                      ? 'border-accent/45 bg-accent-subtle text-accent'
                      : 'border-border bg-surface text-muted hover:text-text'}"
                    onclick={() => {
                      if (!hasGitRepo) return;
                      worktreeOverride = !worktreeEnabled;
                    }}
                  >
                    <GitBranch size={13} />{t("issues.worktreeEnabled")}
                  </button>
                {/if}

                {#if configuredAgents.length > 1}
                  <Select
                    controlSize="sm"
                    value={activeAgent?.id ?? ""}
                    aria-label={t("shell.agents")}
                    onchange={(event) => { chosenAgentId = (event.target as HTMLSelectElement).value; }}
                    class="max-w-[160px] text-xs"
                  >
                    {#each configuredAgents as item (item.id)}
                      <option value={item.id}>{item.name}</option>
                    {/each}
                  </Select>
                {/if}
              </div>

              <div class="flex items-center gap-2">
                <span class="text-[11px] text-muted max-sm:hidden">Enter ↵ / Shift+Enter</span>
                <Button
                  type="button"
                  variant="primary"
                  controlSize="sm"
                  loading={startLaunch.isPending}
                  disabled={!promptDraft.trim()}
                  onclick={submitLaunch}
                >
                  {t("onboarding.homeSend")}<ArrowUp size={13} />
                </Button>
              </div>
            </div>
          </div>

          <!-- 3 Quick-Start Templates -->
          <div class="grid grid-cols-3 gap-2.5 max-md:grid-cols-1">
            {#each quickTemplates as tpl (tpl)}
              <button
                type="button"
                class="flex cursor-pointer items-start gap-2 rounded-xl border border-border/80 bg-surface px-3.5 py-3 text-left text-xs leading-relaxed text-text-secondary transition hover:border-accent/50 hover:bg-surface-subtle hover:text-text"
                onclick={() => applyTemplate(tpl)}
              >
                <Sparkles size={13} class="mt-0.5 shrink-0 text-accent" />
                <span>{tpl}</span>
              </button>
            {/each}
          </div>
        </div>
      </section>

      <!-- Progressive Activity Section: only rendered when the project has real items -->
      {#if hasProjectActivity}
        <div class="border-t border-border/70 px-7 py-6 max-md:px-4">
          <nav
            class="mx-auto mb-5 flex max-w-[980px] flex-wrap items-center gap-2"
            aria-label={t("workbench.title")}
          >
            <Link
              to="/issues"
              class="inline-flex items-center gap-1.5 rounded-full border border-border bg-surface-subtle px-3 py-1 text-xs text-text-secondary hover:bg-surface-hover hover:text-text"
            >
              <span>{t("workbench.openTasks")}</span>
              <strong class="font-semibold text-text">{openIssueCount}</strong>
            </Link>
            {#if resourceItems.length > 0}
              <Link
                to="/resources"
                class="inline-flex items-center gap-1.5 rounded-full border border-border bg-surface-subtle px-3 py-1 text-xs text-text-secondary hover:bg-surface-hover hover:text-text"
              >
                <span>{t("shell.resources")}</span>
                <strong class="font-semibold text-text">{resourceItems.length}</strong>
              </Link>
            {/if}
            {#if memoryItems.length > 0}
              <Link
                to="/memories"
                class="inline-flex items-center gap-1.5 rounded-full border border-border bg-surface-subtle px-3 py-1 text-xs text-text-secondary hover:bg-surface-hover hover:text-text"
              >
                <span>{t("shell.memories")}</span>
                <strong class="font-semibold text-text">{memoryItems.length}</strong>
              </Link>
            {/if}
            {#if scheduleItems.length > 0}
              <Link
                to="/schedules"
                class="inline-flex items-center gap-1.5 rounded-full border border-border bg-surface-subtle px-3 py-1 text-xs text-text-secondary hover:bg-surface-hover hover:text-text"
              >
                <span>{t("shell.schedules")}</span>
                <strong class="font-semibold text-text">{scheduleItems.length}</strong>
              </Link>
            {/if}
          </nav>

          <div class="mx-auto grid max-w-[980px] grid-cols-[minmax(0,1.35fr)_minmax(280px,0.85fr)] gap-6 max-lg:grid-cols-1">
            {#if issueItems.length > 0}
              <section class="min-w-0 rounded-xl border border-border bg-surface">
                <Link class="flex min-h-11 items-center gap-2 border-b border-border px-4 hover:bg-surface-subtle" to="/issues">
                  <MessageSquareText size={14} class="text-muted" />
                  <h2 class="min-w-0 flex-1 text-xs font-semibold text-text">{t("onboarding.homeActiveTasks")}</h2>
                  <span class="text-2xs text-muted">{issues.data?.total ?? issueItems.length}</span>
                  <ChevronRight size={14} class="text-muted" />
                </Link>
                {#each issueItems.slice(0, 6) as issue (issue.id)}
                  <Link
                    class="flex min-h-12 min-w-0 items-center gap-3 border-b border-border/70 px-4 py-2 last:border-b-0 hover:bg-surface-subtle"
                    to={objectTarget("issue", issue.id)}
                  >
                    <span class="min-w-0 flex-1">
                      <strong class="block truncate text-sm font-medium text-text">{issue.title?.trim() || t("issues.untitled")}</strong>
                      <time class="text-2xs text-muted">{formatTime(issue.updated_at)}</time>
                    </span>
                    <StatusBadge status={issue.status} />
                  </Link>
                {/each}
              </section>
            {/if}

            <aside class="grid min-w-0 content-start gap-4">
              {#if scheduleItems.length > 0}
                <section class="rounded-xl border border-border bg-surface">
                  <Link class="flex min-h-11 items-center gap-2 border-b border-border px-4 hover:bg-surface-subtle" to="/schedules">
                    <CalendarClock size={14} class="text-muted" />
                    <h2 class="min-w-0 flex-1 text-xs font-semibold text-text">{t("shell.schedules")}</h2>
                    <ChevronRight size={14} class="text-muted" />
                  </Link>
                  {#each scheduleItems.slice(0, 3) as task (task.id)}
                    <Link
                      class="flex min-h-10 items-center gap-2 border-b border-border/70 px-4 py-2 text-xs last:border-b-0 hover:bg-surface-subtle"
                      to={objectTarget("schedule", task.id)}
                    >
                      <span class="min-w-0 flex-1">
                        <span class="block truncate text-text">{task.name?.trim() || t("search.untitled")}</span>
                        <small class="text-2xs text-muted">
                          {t("schedules.nextRun", { time: scheduleInstantLabel(task.next_run_at, task.timezone, localeInfo.value) })}
                        </small>
                      </span>
                      <StatusBadge status={task.enabled ? "enabled" : "disabled"} />
                    </Link>
                  {/each}
                </section>
              {/if}

              {#if recentActivity.length > 0}
                <section class="rounded-xl border border-border bg-surface" aria-label={t("workbench.recentActivity")}>
                  <h2 class="border-b border-border px-4 py-3 text-xs font-semibold text-text">{t("workbench.recentActivity")}</h2>
                  {#each recentActivity as item (item.target)}
                    <Link
                      class="flex min-h-11 items-center gap-2 border-b border-border/70 px-4 py-2 text-xs last:border-b-0 hover:bg-surface-subtle"
                      to={item.target}
                    >
                      <span class="min-w-0 flex-1">
                        <strong class="block truncate font-medium text-text">{item.title}</strong>
                        <small class="text-2xs text-muted">{item.label}</small>
                      </span>
                      <time class="shrink-0 text-2xs text-muted">{formatTime(item.updated_at)}</time>
                    </Link>
                  {/each}
                </section>
              {/if}

              {#if resourceItems.length > 0 || memoryItems.length > 0}
                <div class="grid grid-cols-2 gap-3">
                  {#if resourceItems.length > 0}
                    <section class="rounded-xl border border-border bg-surface">
                      <Link class="flex min-h-10 items-center gap-1.5 border-b border-border px-3.5 hover:bg-surface-subtle" to="/resources">
                        <FolderCheck size={13} class="text-muted" />
                        <h2 class="min-w-0 flex-1 truncate text-xs font-semibold text-text">{t("shell.resources")}</h2>
                      </Link>
                      {#each resourceItems.slice(0, 3) as resource (resource.id)}
                        <Link class="flex min-h-9 items-center border-b border-border/70 px-3.5 text-xs last:border-b-0 hover:bg-surface-subtle" to={objectTarget("resource", resource.id)}>
                          <span class="truncate text-text-secondary">{resource.name?.trim() || t("search.untitled")}</span>
                        </Link>
                      {/each}
                    </section>
                  {/if}
                  {#if memoryItems.length > 0}
                    <section class="rounded-xl border border-border bg-surface">
                      <Link class="flex min-h-10 items-center gap-1.5 border-b border-border px-3.5 hover:bg-surface-subtle" to="/memories">
                        <BookOpenText size={13} class="text-muted" />
                        <h2 class="min-w-0 flex-1 truncate text-xs font-semibold text-text">{t("shell.memories")}</h2>
                      </Link>
                      {#each memoryItems.slice(0, 3) as memory (memory.id)}
                        <Link class="flex min-h-9 items-center border-b border-border/70 px-3.5 text-xs last:border-b-0 hover:bg-surface-subtle" to={objectTarget("memory", memory.id)}>
                          <span class="truncate text-text-secondary">{memory.title?.trim() || t("search.untitled")}</span>
                        </Link>
                      {/each}
                    </section>
                  {/if}
                </div>
              {/if}
            </aside>
          </div>
        </div>
      {/if}
    </div>
  {/if}
</RequireProject>

{#if pendingTemplate !== null}
  <ConfirmDialog
    title={t("common.discardChanges")}
    description={t("common.unsavedChanges")}
    confirmLabel={t("common.confirm")}
    danger={false}
    onConfirm={confirmApplyTemplate}
    onCancel={() => { pendingTemplate = null; }}
  />
{/if}

{#if folderModalOpen && computerId}
  <Modal
    title={t("onboarding.homeAddFolder")}
    onClose={() => { if (!folderBusy) folderModalOpen = false; }}
    closeDisabled={folderBusy}
    maxWidth={600}
    centered
  >
    <div class="grid gap-3">
      {#if folderError}<ErrorNotice error={folderError} />{/if}
      <DirectoryPicker
        {computerId}
        selectedPath={pickedFolderPath}
        onSelect={(p) => { pickedFolderPath = p; }}
      />
      {#if pickedFolderPath}
        <div class="flex items-center justify-between gap-2 rounded-md border border-border bg-surface-subtle px-3 py-2 text-xs">
          <span class="min-w-0 truncate font-mono text-text">{pickedFolderPath}</span>
          <Button type="button" controlSize="sm" variant="primary" loading={folderBusy} onclick={addQuickFolder}>
            {t("onboarding.workspaceAddBtn")}
          </Button>
        </div>
      {/if}
    </div>
  </Modal>
{/if}
