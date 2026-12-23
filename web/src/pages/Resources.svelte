<script lang="ts">
  import { Button, Input } from "../ui";
  import { createMutation, createQuery } from "@tanstack/svelte-query";
  import {
    Check, ChevronDown, Code2, Copy, ExternalLink, FileText, FolderCheck, FolderOpen, Globe2, LoaderCircle, Plus,
    Pencil, RefreshCw, Search, SquareTerminal, Trash2, X
  } from "lucide-svelte";
  import { onDestroy, tick } from "svelte";
  import { t } from "../lib/i18n.svelte";
  import { api } from "../lib/api";
  import { queryClient } from "../lib/query";
  import { location } from "../lib/router.svelte";
  import { toastSuccess } from "../lib/toast.svelte";
  import type { Page, ProjectResource, ResourceOpener, ResourceOpeners } from "../lib/types";
  import ConfirmDialog from "../components/ConfirmDialog.svelte";
  import DirectoryPicker from "../components/DirectoryPicker.svelte";
  import EmptyState from "../components/EmptyState.svelte";
  import ErrorNotice from "../components/ErrorNotice.svelte";
  import Field from "../ui/Field.svelte";
  import Loading from "../components/Loading.svelte";
  import Modal, { hasOpenModal } from "../ui/Modal.svelte";
  import PageHeader from "../components/PageHeader.svelte";
  import StatusBadge from "../components/StatusBadge.svelte";
  import { formatTime, resourceKindLabel } from "../lib/helpers";
  import { gitRepositoriesQueryKey } from "../lib/gitChanges";
  import RequireProject from "../components/RequireProject.svelte";
  import ResourceFileBrowser from "../components/ResourceFileBrowser.svelte";
  import { isRelayActive, wasRelayMode } from "../lib/relay";
  import { remoteAuth } from "../lib/remoteAuth.svelte";
  import { useConsole } from "./shared.svelte";

  const context = useConsole();
  const project = $derived(context.project);
  const computerId = $derived(context.computer?.id ?? "");
  let browsingResource = $state<ProjectResource | null>(null);
  let pendingDelete = $state<ProjectResource | null>(null);
  let modalKind = $state<ProjectResource["kind"]>("code_directory");
  let modalName = $state("");
  let modalPath = $state("");
  let modalURL = $state("");
  let modalOpen = $state(false);
  let modalSession = $state(0);
  let createPending = $state(false);
  let createError = $state<unknown>(null);
  let activeCreateRequest = 0;
  let createAbortController: AbortController | null = null;
  let requestSequence = 0;
  let editingResource = $state<ProjectResource | null>(null);
  let renameName = $state("");
  let renameSession = $state(0);
  let renamePending = $state(false);
  let renameError = $state<unknown>(null);
  let activeProjectId = $state("");
  let openMenuResource = $state<ProjectResource | null>(null);
  let openMenuPosition = $state<{ left: number; top: number } | null>(null);
  let openMenuEl = $state<HTMLDivElement | null>(null);
  let openMenuTrigger: HTMLElement | null = null;
  let validatingId = $state("");
  let copiedId = $state("");
  let copiedTimer: ReturnType<typeof setTimeout> | undefined;
  let searchQuery = $state("");
  let kindFilter = $state<"all" | ProjectResource["kind"]>("all");

  onDestroy(() => {
    createAbortController?.abort();
    clearTimeout(copiedTimer);
  });

  // 资源类型卡片：图标固定，标题/说明按当前语言在模板里取。
  const resourceTypeOptions = [
    { kind: "code_directory", icon: Code2 },
    { kind: "document_directory", icon: FileText },
    { kind: "url", icon: Globe2 }
  ] as const;

  interface CommandResult {
    status: string;
    result?: unknown;
  }

  async function pollCommand(commandId: string, targetComputerId: string, signal?: AbortSignal): Promise<unknown> {
    const deadline = Date.now() + 10_000;
    while (Date.now() < deadline) {
      if (signal?.aborted) throw new DOMException("Aborted", "AbortError");
      const data = await api<CommandResult>(`/computers/${targetComputerId}/directory-list/${commandId}`, { signal });
      if (data.status === "completed" && data.result !== undefined) return data.result;
      if (data.status === "expired" || data.status === "failed") {
        throw new Error(t("resources.pickerExpired"));
      }
      await new Promise<void>((resolve, reject) => {
        const timer = setTimeout(resolve, 250);
        if (signal) {
          const onAbort = () => {
            clearTimeout(timer);
            reject(new DOMException("Aborted", "AbortError"));
          };
          if (signal.aborted) {
            onAbort();
            return;
          }
          signal.addEventListener("abort", onAbort, { once: true });
        }
      });
    }
    throw new Error(t("resources.pickerTimeout"));
  }

  function resetModal() {
    modalKind = "code_directory";
    modalName = "";
    modalPath = "";
    modalURL = "";
  }

  function openModal() {
    validate.reset();
    openResource.reset();
    modalSession += 1;
    createPending = false;
    createError = null;
    resetModal();
    modalOpen = true;
  }

  function closeModal(force = false) {
    if (createPending && !force) return;
    createAbortController?.abort();
    createAbortController = null;
    modalSession += 1;
    modalOpen = false;
    createPending = false;
    createError = null;
    resetModal();
  }

  function openRename(item: ProjectResource) {
    renameSession += 1;
    editingResource = item;
    renameName = item.name;
    renamePending = false;
    renameError = null;
  }

  function closeRename() {
    renameSession += 1;
    editingResource = null;
    renameName = "";
    renamePending = false;
    renameError = null;
  }

  $effect(() => {
    const id = project?.id ?? "";
    if (id === activeProjectId) return;
    activeProjectId = id;
    browsingResource = null;
    searchQuery = "";
    kindFilter = "all";
    closeModal(true);
    closeRename();
    pendingDelete = null;
    closeOpenMenu();
    validate.reset();
    remove.reset();
    openResource.reset();
  });

  function choosePath(path: string) {
    modalPath = path;
    if (!modalName.trim()) {
      modalName = path.replace(/\/+$/, "").split("/").pop() ?? "";
    }
  }

  // Clear opposite kind's input when switching resource types.
  function chooseKind(kind: ProjectResource["kind"]) {
    if (modalKind === kind) return;
    modalKind = kind;
    modalPath = "";
    modalURL = "";
  }

  function handleKindKeydown(event: KeyboardEvent, index: number) {
    if (!["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown"].includes(event.key)) return;
    event.preventDefault();
    const delta = event.key === "ArrowLeft" || event.key === "ArrowUp" ? -1 : 1;
    const nextIndex = (index + delta + resourceTypeOptions.length) % resourceTypeOptions.length;
    const next = resourceTypeOptions[nextIndex];
    chooseKind(next.kind);
    const group = (event.currentTarget as HTMLElement).closest('[role="radiogroup"]');
    group?.querySelector<HTMLButtonElement>(`[data-kind="${next.kind}"]`)?.focus();
  }

  function isSafeExternalURL(url: string | undefined): url is string {
    return Boolean(url && /^https?:\/\//i.test(url));
  }

  async function copyLocation(item: ProjectResource) {
    const value = item.url || item.path || "";
    if (!value) return;
    try {
      await navigator.clipboard.writeText(value);
      copiedId = item.id;
      clearTimeout(copiedTimer);
      copiedTimer = setTimeout(() => { copiedId = ""; }, 1800);
      toastSuccess(t("common.copied"));
    } catch {
      // Ignore clipboard permission errors.
    }
  }

  function isAbsoluteDirectoryPath(path: string) {
    return path.startsWith("/") || path.startsWith("\\\\") || /^[A-Za-z]:[\\/]/.test(path);
  }

  function displayLocation(item: ProjectResource) {
    return item.url || item.path || "—";
  }

  const resources = createQuery<Page<ProjectResource>>(() => ({
    queryKey: ["resources", project?.id],
    queryFn: () => api<Page<ProjectResource>>(`/projects/${project!.id}/resources`),
    enabled: Boolean(project),
    refetchInterval: (query) =>
      (query.state.data as Page<ProjectResource> | undefined)?.items.some((item) => item.status === "validation_pending")
        ? 1_000 : false
  }));
  const allResources = $derived(resources.data?.items ?? []);
  const filteredResources = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    return allResources.filter((item) => {
      if (kindFilter !== "all" && item.kind !== kindFilter) return false;
      if (!q) return true;
      const hay = `${item.name}\n${item.path ?? ""}\n${item.url ?? ""}`.toLowerCase();
      return hay.includes(q);
    });
  });
  const requestedResourceId = $derived(new URLSearchParams(location.search).get("resource") ?? "");
  let appliedResourceFocus = $state("");
  $effect(() => {
    const id = requestedResourceId;
    const key = `${project?.id ?? ""}:${id}`;
    if (!id) { appliedResourceFocus = ""; return; }
    if (appliedResourceFocus === key || !resources.data?.items.some((item) => item.id === id)) return;
    appliedResourceFocus = key;
    void tick().then(() => {
      if (key !== `${project?.id ?? ""}:${requestedResourceId}`) return;
      const candidates = [...document.querySelectorAll<HTMLElement>("[data-resource-id]")]
        .filter((element) => element.dataset.resourceId === id);
      const target = candidates.find((element) => element.getClientRects().length > 0) ?? candidates[0];
      target?.scrollIntoView?.({ block: "center" });
      target?.focus({ preventScroll: true });
    });
  });
  const resourceMissing = $derived(Boolean(requestedResourceId && resources.isSuccess &&
    !resources.data?.items.some((item) => item.id === requestedResourceId)));
  let observedGitResourceSignature = $state("");
  $effect(() => {
    const signature = (resources.data?.items ?? [])
      .map((item) => `${item.id}:${item.status}:${Boolean(item.git_detected)}`)
      .join("|");
    if (observedGitResourceSignature && signature !== observedGitResourceSignature && project?.id) {
      void queryClient.invalidateQueries({ queryKey: gitRepositoriesQueryKey(project.id) });
    }
    observedGitResourceSignature = signature;
  });

  const hasCodeDirectories = $derived(
    resources.data?.items.some((item) =>
      item.kind === "code_directory" && Boolean(item.path) && isAbsoluteDirectoryPath(item.path ?? "")
    ) ?? false
  );
  const resourceOpeners = createQuery<ResourceOpeners>(() => ({
    queryKey: ["resource-openers", computerId],
    queryFn: () => api<ResourceOpeners>(`/computers/${computerId}/resource-openers`),
    enabled: Boolean(computerId && hasCodeDirectories),
    staleTime: 30_000
  }));

  const validate = createMutation<ProjectResource, Error, { item: ProjectResource; silent?: boolean }>(() => ({
    mutationFn: ({ item }) =>
      api<ProjectResource>(`/projects/${item.project_id}/resources/${item.id}/validate`, {
        body: { expected_version: item.version }
      }),
    onMutate: ({ item }) => {
      validatingId = item.id;
    },
    onSuccess: (item, input) => {
      void queryClient.invalidateQueries({ queryKey: ["resources", item.project_id] });
      void queryClient.invalidateQueries({ queryKey: gitRepositoriesQueryKey(item.project_id) });
      if (!input.silent) toastSuccess(t("resources.validated"));
    },
    onSettled: () => {
      validatingId = "";
    }
  }));

  const remove = createMutation<void, Error, ProjectResource>(() => ({
    mutationFn: (item) =>
      api<void>(`/projects/${item.project_id}/resources/${item.id}?expected_version=${item.version}`, {
        method: "DELETE"
      }),
    onSuccess: (_result, item) => {
      pendingDelete = null;
      queryClient.invalidateQueries({ queryKey: ["resources", item.project_id] });
      queryClient.invalidateQueries({ queryKey: gitRepositoriesQueryKey(item.project_id) });
      toastSuccess(t("resources.deleted"));
    }
  }));

  type CreateResourceInput = {
    projectId: string; computerId: string; kind: ProjectResource["kind"];
    name: string; path: string; url: string; session: number; request: number;
    signal: AbortSignal;
  };
  const createResource = createMutation<ProjectResource, Error, CreateResourceInput>(() => ({
    mutationFn: async (input) => {
      // The picker may take seconds. Switching projects while it resolves must
      // never register the directory under a different project's authorization.
      const { projectId: targetProjectId, computerId: targetComputerId, kind, name, path, url, signal } = input;
      if (kind === "url") {
        return api<ProjectResource>(`/projects/${targetProjectId}/resources`, {
          body: { kind, name, url },
          signal
        });
      }

      const command = await api<{ command_id: string }>(`/computers/${targetComputerId}/resource-register`, {
        body: { path },
        signal
      });
      const result = await pollCommand(command.command_id, targetComputerId, signal) as { path?: string };
      if (!result.path) throw new Error(t("resources.pickerRegisterFailed"));
      return api<ProjectResource>(`/projects/${targetProjectId}/resources`, {
        body: { kind, name, path: result.path },
        signal
      });
    },
    onSuccess: (created, input) => {
      // A reset only resets the observer; it does not cancel the old request.
      if (modalOpen && modalSession === input.session && activeCreateRequest === input.request) closeModal(true);
      queryClient.invalidateQueries({ queryKey: ["resources", input.projectId] });
      queryClient.invalidateQueries({ queryKey: gitRepositoriesQueryKey(input.projectId) });
      toastSuccess(t("resources.added"));
      // Validate the newly added resource immediately so Git repositories are detected automatically.
      if (created.path) validate.mutate({ item: created, silent: true });
    },
    onError: (error, input) => {
      if (error instanceof DOMException && error.name === "AbortError") return;
      if (modalOpen && modalSession === input.session && activeCreateRequest === input.request) createError = error;
    },
    onSettled: (_value, _error, input) => {
      if (modalSession === input.session && activeCreateRequest === input.request) {
        createPending = false;
        createAbortController = null;
      }
    }
  }));

  const canCreateResource = $derived(Boolean(
    (modalKind === "url" || modalName.trim()) && (modalKind === "url" ? modalURL.trim() : modalPath.trim())
  ));

  function submitResource(event: SubmitEvent) {
    event.preventDefault();
    if (!project || createPending || !canCreateResource) return;
    createAbortController?.abort();
    createAbortController = new AbortController();
    activeCreateRequest = ++requestSequence;
    createPending = true;
    createError = null;
    createResource.mutate({
      projectId: project.id, computerId, kind: modalKind, name: modalName.trim(),
      path: modalPath.trim(), url: modalURL.trim(), session: modalSession, request: activeCreateRequest,
      signal: createAbortController.signal
    });
  }

  const rename = createMutation<ProjectResource, Error, { item: ProjectResource; name: string; session: number }>(() => ({
    mutationFn: ({ item, name }) => api(`/projects/${item.project_id}/resources/${encodeURIComponent(item.id)}`, {
      method: "PATCH", body: { name, expected_version: item.version }
    }),
    onSuccess: (_updated, input) => {
      void queryClient.invalidateQueries({ queryKey: ["resources", input.item.project_id] });
      if (renameSession === input.session && editingResource?.id === input.item.id) closeRename();
      toastSuccess(t("programmingTools.executableSaved"));
    },
    onError: (error, input) => {
      if (renameSession === input.session && editingResource?.id === input.item.id) renameError = error;
    },
    onSettled: (_value, _error, input) => {
      if (renameSession === input.session) renamePending = false;
    }
  }));

  const openResource = createMutation<unknown, Error, { resource: ProjectResource; opener: ResourceOpener }>(() => ({
    mutationFn: ({ resource, opener }) => api<unknown>(
      `/projects/${resource.project_id}/resources/${resource.id}/open`,
      { body: { opener_id: opener.id } }
    ),
    onSuccess: () => closeOpenMenu()
  }));

  function toggleOpenMenu(event: MouseEvent, item: ProjectResource) {
    if (openMenuResource?.id === item.id) {
      closeOpenMenu();
      return;
    }
    openResource.reset();
    const trigger = event.currentTarget as HTMLElement;
    openMenuTrigger = trigger;
    const rect = trigger.getBoundingClientRect();
    const width = 240;
    const margin = 12;
    const estimatedHeight = Math.min(
      window.innerHeight - margin * 2,
      (resourceOpeners.data?.items.length ?? 4) * 42 + 96
    );
    let top = rect.bottom + 6;
    if (top + estimatedHeight > window.innerHeight - margin) {
      top = Math.max(
        margin,
        Math.min(window.innerHeight - estimatedHeight - margin, rect.top - estimatedHeight - 6)
      );
    }
    openMenuPosition = {
      left: Math.max(margin, Math.min(window.innerWidth - width - margin, rect.right - width)),
      top: Math.max(margin, top)
    };
    openMenuResource = item;
    void tick().then(() => {
      const firstEnabled = openMenuEl?.querySelector<HTMLButtonElement>('[role="menuitem"]:not([disabled])');
      (firstEnabled ?? openMenuEl)?.focus();
    });
  }

  function closeOpenMenu(restoreFocus = false) {
    const trigger = openMenuTrigger;
    openMenuResource = null;
    openMenuPosition = null;
    openMenuTrigger = null;
    if (restoreFocus) trigger?.focus({ preventScroll: true });
  }

  function handleOpenMenuKeydown(event: KeyboardEvent) {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      closeOpenMenu(true);
      return;
    }
    if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
    const items = [...(openMenuEl?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not([disabled])') ?? [])];
    if (!items.length) return;
    event.preventDefault();
    const currentIndex = items.indexOf(document.activeElement as HTMLButtonElement);
    if (event.key === "Home") {
      items[0].focus();
    } else if (event.key === "End") {
      items[items.length - 1].focus();
    } else if (event.key === "ArrowDown") {
      items[(currentIndex + 1) % items.length].focus();
    } else {
      items[(currentIndex - 1 + items.length) % items.length].focus();
    }
  }

  function openerIcon(kind: string) {
    if (kind === "file_manager") return FolderOpen;
    if (kind === "terminal") return SquareTerminal;
    return Code2;
  }

  const error = $derived(
    resources.error ?? validate.error ?? remove.error ??
    resourceOpeners.error ?? openResource.error
  );
</script>

<svelte:window
  onkeydown={(event) => {
    if (openMenuResource && event.key === "Escape" && !hasOpenModal()) {
      event.preventDefault();
      event.stopPropagation();
      closeOpenMenu(true);
    }
  }}
/>

<RequireProject>
  <div class="flex h-full min-h-0 flex-col">
  <PageHeader
    title={t("resources.title")}
    description={t("resources.desc", { computer: context.computer?.name ?? "" })}
  >
    {#snippet actions()}
      {#if resources.isLoading || (resources.data?.items.length ?? 0) > 0}
        <Button type="button" variant="primary" onclick={openModal}>
          <Plus size={14} />{t("resources.addResource")}
        </Button>
      {/if}
    {/snippet}
  </PageHeader>
  {#if error}
    <div class="flex items-start gap-2 border-b border-border px-5 py-3">
      <div class="min-w-0 flex-1">
        <ErrorNotice {error} onRetry={resources.error ? () => void resources.refetch() : undefined} />
      </div>
      {#if !resources.error && !resourceOpeners.error}
        <Button
          type="button"
          controlSize="sm"
          icon
          variant="ghost"
          aria-label={t("common.close")}
          onclick={() => { validate.reset(); remove.reset(); openResource.reset(); }}
        >
          <X size={14} />
        </Button>
      {/if}
    </div>
  {/if}
  {#if resourceMissing}<p role="status" class="border-b border-border px-5 py-3 text-sm text-warning">{t("resources.notFound")}</p>{/if}
  {#if resources.isLoading}
    <Loading block />
  {:else}
    <section class="min-h-0 flex-1 overflow-y-auto overflow-x-hidden bg-surface">
      <div class="flex items-center justify-between gap-4 border-b border-border px-5 py-4">
        <div>
          <h2 class="m-0 text-md font-semibold tracking-[-0.01em]">{t("resources.resourceList")}</h2>
          <p class="mt-1.5 text-sm leading-[1.5] text-secondary text-pretty">{t("resources.resourceListDesc")}</p>
        </div>
      </div>
      {#if allResources.length > 1}
        <div class="flex flex-wrap items-center gap-2 border-b border-border bg-surface-subtle/50 px-5 py-2.5">
          <label class="relative min-w-[180px] flex-1 max-w-[300px]">
            <span class="sr-only">{t("issues.sessionSearch")}</span>
            <Search size={13} class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-muted" aria-hidden="true" />
            <Input
              controlSize="sm"
              type="search"
              class="!pl-8 !text-xs"
              bind:value={searchQuery}
              placeholder={t("issues.sessionSearch")}
            />
          </label>
          <div class="flex flex-wrap items-center gap-1" role="group" aria-label={t("resources.kind")}>
            {#each [
              ["all", t("runChanges.sourceAll")],
              ["code_directory", t("resourceKind.code_directory")],
              ["document_directory", t("resourceKind.document_directory")],
              ["url", t("resourceKind.url")]
            ] as const as [filterKey, filterLabel]}
              <button
                type="button"
                class="cursor-pointer rounded-full border px-2.5 py-1 text-2xs font-medium transition {kindFilter === filterKey ? 'border-accent/45 bg-accent-subtle text-accent' : 'border-border bg-surface text-secondary hover:text-text'}"
                aria-pressed={kindFilter === filterKey}
                onclick={() => (kindFilter = filterKey)}
              >{filterLabel}</button>
            {/each}
          </div>
        </div>
      {/if}
      {#if !allResources.length}
        <EmptyState title={t("resources.noResources")} description={t("resources.noResourcesDesc")}>
          {#snippet action()}
            <Button type="button" variant="primary" onclick={openModal}>
              <Plus size={14} />{t("resources.addResource")}
            </Button>
          {/snippet}
        </EmptyState>
      {:else if !filteredResources.length}
        <EmptyState title={t("search.noResults")} description={t("search.noResultsDescription")}>
          {#snippet action()}
            <Button type="button" onclick={() => { searchQuery = ""; kindFilter = "all"; }}>
              {t("work.reset")}
            </Button>
          {/snippet}
        </EmptyState>
      {:else}
        <div class="hidden divide-y divide-border max-md:block">
          {#each filteredResources as item (item.id)}
            <article class="grid gap-3 px-4 py-4" class:search-target-flash={requestedResourceId === item.id} data-resource-id={item.id} tabindex="-1">
              <div class="flex min-w-0 items-center gap-2">
                {#if item.kind === "url"}<Globe2 size={16} class="shrink-0" />{:else}<FolderCheck size={16} class="shrink-0" />{/if}
                <strong class="min-w-0 flex-1 break-words text-sm">{item.name}</strong>
                <StatusBadge status={item.status} />
              </div>
              <div class="flex min-w-0 items-center gap-1.5">
                {#if item.kind === "url" && isSafeExternalURL(item.url)}
                  <a
                    href={item.url}
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex min-w-0 flex-1 items-center gap-1 break-all font-mono text-xs text-accent no-underline hover:underline"
                  >
                    <span class="break-all">{item.url}</span>
                    <ExternalLink size={12} class="shrink-0" aria-hidden="true" />
                  </a>
                {:else}
                  <code class="min-w-0 flex-1 break-all text-xs text-secondary">{displayLocation(item)}</code>
                {/if}
                {#if item.url || item.path}
                  <Button
                    type="button"
                    controlSize="sm"
                    variant="ghost"
                    icon
                    title={t("settings.networkAccessCopy")}
                    aria-label={t("settings.networkAccessCopy")}
                    onclick={() => { void copyLocation(item); }}
                  >
                    {#if copiedId === item.id}<Check size={13} class="text-success" />{:else}<Copy size={13} />{/if}
                  </Button>
                {/if}
              </div>
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="text-xs text-muted">{resourceKindLabel(item.kind)}</span>
                <div class="flex flex-wrap items-center gap-2">
                  {#if (item.kind === "code_directory" || item.kind === "document_directory") && item.path && isAbsoluteDirectoryPath(item.path)}
                    <Button type="button" onclick={() => (browsingResource = item)}>
                      <FolderOpen size={14} />{t("resources.browse")}
                    </Button>
                  {/if}
                  {#if item.kind === "code_directory" && item.path && isAbsoluteDirectoryPath(item.path) && !isRelayActive() && !wasRelayMode() && !remoteAuth.active}
                    <Button
                      type="button"
                      disabled={resourceOpeners.isLoading || !resourceOpeners.data}
                      onclick={(event) => toggleOpenMenu(event, item)}
                    >{t("resources.openWith")}</Button>
                  {/if}
                  {#if item.path}<Button type="button" loading={validatingId === item.id} disabled={validate.isPending} onclick={() => { validate.reset(); validate.mutate({ item }); }}>{t("resources.revalidate")}</Button>{/if}
                  <Button type="button" onclick={() => openRename(item)}>{t("common.edit")}</Button>
                  <Button type="button" variant="danger" icon aria-label={t("resources.deleteResource")} disabled={remove.isPending} onclick={() => { remove.reset(); pendingDelete = item; }}><Trash2 size={15} /></Button>
                </div>
              </div>
            </article>
          {/each}
        </div>
        <div class="w-full overflow-x-auto max-md:hidden">
          <table class="w-full border-collapse text-xs">
            <thead>
              <tr>
                <th class="bg-surface-subtle text-[11px] font-semibold uppercase tracking-[0.02em] text-muted">{t("resources.name")}</th>
                <th class="bg-surface-subtle text-[11px] font-semibold uppercase tracking-[0.02em] text-muted">{t("resources.kind")}</th>
                <th class="bg-surface-subtle text-[11px] font-semibold uppercase tracking-[0.02em] text-muted">{t("resources.path")}</th>
                <th class="bg-surface-subtle text-[11px] font-semibold uppercase tracking-[0.02em] text-muted">{t("resources.status")}</th>
                <th class="bg-surface-subtle text-[11px] font-semibold uppercase tracking-[0.02em] text-muted">{t("resources.updatedAt")}</th>
                <th class="bg-surface-subtle text-[11px] font-semibold uppercase tracking-[0.02em] text-muted" aria-label={t("resources.operations")}></th>
              </tr>
            </thead>
            <tbody>
              {#each filteredResources as item (item.id)}
                <tr class:search-target-flash={requestedResourceId === item.id} data-resource-id={item.id} tabindex="-1">
                  <td class="max-w-[260px] border-b border-border px-4 py-3 text-left">
                    <span class="flex min-w-0 items-center gap-2">
                      {#if item.kind === "url"}<Globe2 size={15} class="shrink-0" />{:else}<FolderCheck size={15} class="shrink-0" />{/if}
                      <strong class="min-w-0 truncate" title={item.name}>{item.name}</strong>
                    </span>
                  </td>
                  <td class="border-b border-border px-4 py-3 text-left">{resourceKindLabel(item.kind)}</td>
                  <td class="border-b border-border px-4 py-3 text-left">
                    <div class="flex max-w-[400px] items-center gap-1.5">
                      {#if item.kind === "url" && isSafeExternalURL(item.url)}
                        <a
                          href={item.url}
                          target="_blank"
                          rel="noopener noreferrer"
                          class="inline-flex min-w-0 items-center gap-1 font-mono text-code text-accent no-underline hover:underline"
                          title={item.url}
                        >
                          <span class="truncate">{item.url}</span>
                          <ExternalLink size={12} class="shrink-0" aria-hidden="true" />
                        </a>
                      {:else}
                        <code class="block min-w-0 truncate text-code" title={displayLocation(item)}>{displayLocation(item)}</code>
                      {/if}
                      {#if item.url || item.path}
                        <Button
                          type="button"
                          controlSize="sm"
                          variant="ghost"
                          icon
                          class="shrink-0"
                          title={t("settings.networkAccessCopy")}
                          aria-label={t("settings.networkAccessCopy")}
                          onclick={() => { void copyLocation(item); }}
                        >
                          {#if copiedId === item.id}<Check size={13} class="text-success" />{:else}<Copy size={13} />{/if}
                        </Button>
                      {/if}
                    </div>
                  </td>
                  <td class="border-b border-border px-4 py-3 text-left"><StatusBadge status={item.status} /></td>
                  <td class="border-b border-border px-4 py-3 text-left">{formatTime(item.updated_at)}</td>
                  <td class="border-b border-border px-4 py-3 text-left">
                    <div class="flex items-center justify-end gap-2">
                      {#if (item.kind === "code_directory" || item.kind === "document_directory") && item.path && isAbsoluteDirectoryPath(item.path)}
                        <Button
                          controlSize="sm"
                          type="button"
                          onclick={() => (browsingResource = item)}
                        >
                          <FolderOpen size={14} />
                          {t("resources.browse")}
                        </Button>
                      {/if}
                      {#if item.kind === "code_directory" && item.path && isAbsoluteDirectoryPath(item.path) && !isRelayActive() && !wasRelayMode() && !remoteAuth.active}
                        <Button
                          controlSize="sm"
                          type="button"
                          title={t("resources.openCodeDirectory")}
                          aria-haspopup="menu"
                          aria-expanded={openMenuResource?.id === item.id}
                          disabled={resourceOpeners.isLoading || !resourceOpeners.data}
                          onclick={(event) => toggleOpenMenu(event, item)}
                        >
                          {#if resourceOpeners.isLoading}<LoaderCircle size={14} class="animate-spin" />{:else}<SquareTerminal size={14} />{/if}
                          {t("resources.open")}
                          <ChevronDown size={12} />
                        </Button>
                      {/if}
                      {#if item.path && isAbsoluteDirectoryPath(item.path)}
                        <Button type="button" controlSize="sm" icon title={t("resources.revalidate")} aria-label={t("resources.revalidate")} onclick={() => { validate.reset(); validate.mutate({ item }); }} disabled={validate.isPending}>
                          <RefreshCw size={15} class={validatingId === item.id ? "animate-spin" : ""} />
                        </Button>
                      {/if}
                      <Button type="button" controlSize="sm" icon title={t("common.edit")} aria-label={t("common.edit")} onclick={() => openRename(item)}><Pencil size={15} /></Button>
                      <Button type="button" controlSize="sm" variant="danger" icon title={t("resources.deleteResource")} aria-label={t("resources.deleteResource")} onclick={() => { remove.reset(); pendingDelete = item; }} disabled={remove.isPending}>
                        <Trash2 size={15} />
                      </Button>
                    </div>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </section>
  {/if}

  </div>
  {#if modalOpen}
    <Modal title={t("resources.addTitle")} description={t("resources.addDesc")} closeDisabled={createPending} initialFocus="input" onClose={() => closeModal()}>
      {#if createError}<ErrorNotice error={createError} />{/if}
      <form class="grid gap-4" onsubmit={submitResource}>
        <div class="grid gap-2">
          <span class="text-sm font-semibold text-secondary">{t("resources.resourceType")}</span>
          <div
            class="grid grid-cols-3 gap-2 max-sm:grid-cols-1"
            role="radiogroup"
            aria-label={t("resources.resourceType")}
          >
            {#each resourceTypeOptions as option, index (option.kind)}
              {@const Icon = option.icon}
              <button
                class="grid cursor-pointer content-start gap-1.5 rounded-sm border p-3 text-left transition-colors focus-visible:border-control-focus focus-visible:bg-surface-hover {modalKind ===
                option.kind
                  ? 'border-2 border-accent bg-accent-subtle text-text'
                  : 'border-border bg-surface text-secondary hover:border-border-strong hover:bg-surface-hover'}"
                type="button"
                role="radio"
                tabindex={modalKind === option.kind ? 0 : -1}
                aria-checked={modalKind === option.kind}
                data-kind={option.kind}
                onkeydown={(event) => handleKindKeydown(event, index)}
                onclick={() => chooseKind(option.kind)}
              >
                <span class="inline-flex items-center gap-2">
                  <Icon
                    size={15}
                    class={modalKind === option.kind ? "text-accent" : "text-muted"}
                  />
                  <strong class="text-xs font-semibold">{t(`resourceKind.${option.kind}`)}</strong>
                </span>
                <small class="text-2xs font-normal leading-[1.45] text-muted"
                  >{t(`resources.typeDesc.${option.kind}`)}</small
                >
              </button>
            {/each}
          </div>
        </div>
        <Field label={t("resources.displayName")} hint={modalKind === "url" ? t("resources.urlNameHint") : undefined}>
          <Input bind:value={modalName} required={modalKind !== "url"} maxlength={200}
            placeholder={modalKind === "url" ? t("resources.urlNamePlaceholder") : t("resources.displayName")} />
        </Field>

        {#if modalKind === "url"}
          <Field label={t("resources.urlLabel")} hint={t("resources.urlHint")}>
            <Input type="url" bind:value={modalURL} required placeholder={t("resources.urlPlaceholder")} />
          </Field>
        {:else}
          <Field label={t("resources.pathLabel")} hint={t("resources.pathHint", { computer: context.computer?.name ?? "" })}>
            <DirectoryPicker {computerId} selectedPath={modalPath} onSelect={choosePath} />
          </Field>
        {/if}

        <div class="flex justify-end gap-2">
          <Button type="button" disabled={createPending} onclick={() => closeModal()}>{t("common.cancel")}</Button>
          <Button type="submit" variant="primary" disabled={!canCreateResource || createPending}>
            {#if createPending}<LoaderCircle size={14} class="animate-spin" aria-hidden="true" />{/if}{t("resources.add")}
          </Button>
        </div>
      </form>
    </Modal>
  {/if}

  {#if editingResource}
    <Modal title={t("common.edit")} description={editingResource.name} initialFocus="input" onClose={closeRename}>
      {#if renameError}<ErrorNotice error={renameError} />{/if}
      <form class="grid gap-4" onsubmit={(event) => {
        event.preventDefault();
        if (!editingResource || !renameName.trim() || renamePending) return;
        renamePending = true;
        renameError = null;
        rename.mutate({ item: editingResource, name: renameName.trim(), session: renameSession });
      }}>
        <Field label={t("resources.name")}><Input bind:value={renameName} required disabled={renamePending} /></Field>
        <div class="flex justify-end gap-2">
          <Button type="button" onclick={closeRename}>{t("common.cancel")}</Button>
          <Button type="submit" variant="primary" disabled={!renameName.trim() || renamePending}>{t("common.save")}</Button>
        </div>
      </form>
    </Modal>
  {/if}

  {#if pendingDelete}
    <ConfirmDialog
      title={t("resources.deleteResource")}
      description={t("resources.deleteConfirm", { name: pendingDelete.name })}
      confirmLabel={t("common.delete")}
      busy={remove.isPending}
      error={remove.error}
      onConfirm={() => { if (pendingDelete) remove.mutate(pendingDelete); }}
      onCancel={() => (pendingDelete = null)}
    />
  {/if}

  {#if openMenuResource && openMenuPosition && resourceOpeners.data}
    <button
      class="fixed inset-0 z-40 cursor-default border-0 bg-transparent p-0"
      type="button"
      aria-hidden="true"
      tabindex="-1"
      onclick={() => closeOpenMenu()}
    ></button>
    <div
      bind:this={openMenuEl}
      class="fixed z-50 max-h-[calc(100dvh-24px)] w-[240px] overflow-y-auto rounded-md border border-border bg-surface p-1.5 shadow-raised"
      style={`left:${openMenuPosition.left}px;top:${openMenuPosition.top}px`}
      role="menu"
      tabindex="-1"
      aria-label={t("resources.openWith")}
      onkeydown={handleOpenMenuKeydown}
    >
      <div class="border-b border-border px-2.5 pb-2 pt-1.5">
        <strong class="block truncate text-xs font-semibold">{t("resources.openWith")}</strong>
        <small class="mt-0.5 block truncate text-2xs text-muted" title={openMenuResource.path}>{openMenuResource.name}</small>
      </div>
      <div class="pt-1">
        {#each resourceOpeners.data.items as opener (opener.id)}
          {@const Icon = openerIcon(opener.kind)}
          <button
            class="flex min-h-10 w-full items-center gap-2.5 rounded-sm px-2.5 text-left text-xs transition-colors {opener.available ? 'cursor-pointer text-text hover:bg-surface-hover' : 'cursor-not-allowed text-muted opacity-55'}"
            type="button"
            role="menuitem"
            disabled={!opener.available || openResource.isPending}
            onclick={() => openResource.mutate({ resource: openMenuResource!, opener })}
          >
            {#if openResource.isPending && openResource.variables?.opener.id === opener.id}
              <LoaderCircle size={15} class="shrink-0 animate-spin" />
            {:else}
              <Icon size={15} class="shrink-0" />
            {/if}
            <span class="min-w-0 flex-1 truncate">{opener.name}</span>
            {#if !opener.available}<small class="shrink-0 text-[10px]">{t("resources.notInstalled")}</small>{/if}
          </button>
        {/each}
      </div>
      <p class="border-t border-border px-2.5 pb-1 pt-2 text-[10px] leading-relaxed text-muted">
        {t("resources.terminalCwdHint")}
      </p>
    </div>
  {/if}
  {#if browsingResource && project}
    <ResourceFileBrowser
      open={true}
      projectId={project.id}
      resourceId={browsingResource.id}
      resourceName={browsingResource.name}
      onClose={() => (browsingResource = null)}
    />
  {/if}
</RequireProject>
