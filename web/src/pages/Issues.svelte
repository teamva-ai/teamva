<script lang="ts">
  import { Button, Checkbox, Input, Select, Textarea } from "../ui";
  import { createMutation, createQuery } from "@tanstack/svelte-query";
  import {
    ArrowLeft,
    ChevronLeft,
    ChevronRight,
    CirclePlus,
    GitBranch,
    PanelLeftClose,
    PanelLeftOpen,
    Search,
    ShieldAlert
  } from "lucide-svelte";
  import { t } from "../lib/i18n.svelte";
  import { api } from "../lib/api";
  import { queryClient } from "../lib/query";
  import type {
    Agent, AgentService, Approval, Issue, IssueAgentInstance, Page, ProjectResource, Run
  } from "../lib/types";
  import ErrorNotice from "../components/ErrorNotice.svelte";
  import Field from "../ui/Field.svelte";
  import Loading from "../components/Loading.svelte";
  import Modal from "../ui/Modal.svelte";
  import RequireProject from "../components/RequireProject.svelte";
  import StatusBadge from "../components/StatusBadge.svelte";
  import { formatTime, isTerminal } from "../lib/helpers";
  import { location, setQueryParam } from "../lib/router.svelte";
  import { observeWorkLocation } from "../lib/workNavigation";
  import {
    fetchGitRepositories, gitRepositoriesQueryKey, type GitRepositoriesSnapshot
  } from "../lib/gitChanges";
  import { useConsole } from "./shared.svelte";
  import IssuePanel from "./IssuePanel.svelte";

  const context = useConsole();
  const project = $derived(context.project);

  type IssueListPage = Page<Issue> & { total: number };
  type IssueSort = "updated" | "created" | "status";
  let titleSearch = $state("");
  let debouncedSearch = $state("");
  let statusFilter = $state("");
  let sortBy = $state<IssueSort>("updated");
  let listPage = $state(0);
  const listPageSize = 100;
  $effect(() => {
    const trimmed = titleSearch.trim();
    if (!trimmed) {
      debouncedSearch = "";
      return;
    }
    const timer = window.setTimeout(() => {
      debouncedSearch = trimmed;
    }, 220);
    return () => window.clearTimeout(timer);
  });
  const issues = createQuery<IssueListPage>(() => ({
    queryKey: ["issues", project?.id, { search: debouncedSearch, status: statusFilter, offset: listPage * listPageSize }],
    queryFn: ({ queryKey, signal }) => {
      const filter = queryKey[2] as { search: string; status: string; offset: number };
      const params = new URLSearchParams({ limit: String(listPageSize), offset: String(filter.offset), search: filter.search, status: filter.status });
      return api<IssueListPage>(`/projects/${encodeURIComponent(String(queryKey[1]))}/issues?${params}`, { signal });
    },
    placeholderData: (previous, query) => query?.queryKey[1] === project?.id ? previous : undefined,
    enabled: Boolean(project),
    refetchInterval: 2_000
  }));
  const resources = createQuery<Page<ProjectResource>>(() => ({
    queryKey: ["resources", project?.id],
    queryFn: () => api<Page<ProjectResource>>(`/projects/${project!.id}/resources`),
    enabled: Boolean(project)
  }));
  const agents = createQuery<Page<Agent>>(() => ({
    queryKey: ["agents", context.computer?.id],
    queryFn: () => api<Page<Agent>>(`/computers/${context.computer!.id}/agents`),
    // The error boundary reads .error before an IssuePanel exists. TanStack's
    // tracked-property optimization would then miss an early successful .data
    // update, leaving the later-mounted panel on the old empty result snapshot.
    notifyOnChangeProps: ["data", "error"],
    enabled: Boolean(context.computer)
  }));
  const agentItems = $derived(agents.data?.items ?? []);
  const services = createQuery<Page<AgentService>>(() => ({
    queryKey: ["agent-services", context.computer?.id],
    queryFn: () => api<Page<AgentService>>(`/computers/${context.computer!.id}/agent-services`),
    notifyOnChangeProps: ["data", "error"],
    enabled: Boolean(context.computer)
  }));
  // Repository summaries are only presentation metadata for the session
  // Changes tab. Runs themselves always use the project workspace and never
  // bind to one selected repository.
  const repositories = createQuery<GitRepositoriesSnapshot>(() => ({
    queryKey: gitRepositoriesQueryKey(project?.id ?? ""),
    queryFn: ({ signal }) => fetchGitRepositories(project!.id, { signal }),
    enabled: Boolean(project),
    staleTime: 30_000,
    refetchOnWindowFocus: false
  }));
  const items = $derived((issues.data?.items ?? []).filter((item) => item.project_id === project?.id));
  const statusRank: Record<string, number> = { open: 0, resolved: 1, closed: 2 };
  const sortedItems = $derived.by(() => {
    if (sortBy === "updated") return items;
    return [...items].sort((a, b) => {
      if (sortBy === "created") {
        return (Date.parse(b.created_at) || 0) - (Date.parse(a.created_at) || 0) || a.id.localeCompare(b.id);
      }
      const rankDiff = (statusRank[a.status] ?? 9) - (statusRank[b.status] ?? 9);
      if (rankDiff !== 0) return rankDiff;
      return (Date.parse(b.updated_at) || 0) - (Date.parse(a.updated_at) || 0) || a.id.localeCompare(b.id);
    });
  });
  const total = $derived(issues.data?.total ?? items.length);
  $effect(() => {
    void debouncedSearch;
    void statusFilter;
    listPage = 0;
  });
  function clearFilters() {
    titleSearch = "";
    debouncedSearch = "";
    statusFilter = "";
    listPage = 0;
  }
  $effect(() => {
    if (!issues.isPlaceholderData && listPage * listPageSize >= total) listPage = 0;
  });
  const hasGitRepo = $derived(
    (resources.data?.items ?? []).some(
      (item) => item.kind === "code_directory" && item.git_detected
    )
  );

  // 显式深链优先；只有没有 issue 参数时才沿用默认列表选择。
  let activeId = $state("");
  let mobileDetail = $state(false);
  let wasDesktopViewport =
    typeof window !== "undefined" ? window.innerWidth >= 768 : true;
  let observedProjectId = $state("");

  function syncViewportDetail() {
    if (typeof window === "undefined") return;
    const isDesktop = window.innerWidth >= 768;
    if (wasDesktopViewport && !isDesktop && activeId) {
      mobileDetail = true;
    }
    wasDesktopViewport = isDesktop;
  }
  const requestedIssueId = $derived(new URLSearchParams(location.search).get("issue") ?? "");
  const detailIssueId = $derived(requestedIssueId || activeId);
  const requestedIssue = createQuery<Issue>(() => ({
    queryKey: ["issue-detail", project?.id, detailIssueId],
    queryFn: ({ queryKey, signal }) => api<Issue>(`/issues/${encodeURIComponent(String(queryKey[2]))}`, { signal }),
    enabled: Boolean(project && detailIssueId && issues.isSuccess && !items.some((item) => item.id === detailIssueId)),
    staleTime: 30_000,
    refetchInterval: 2_000
  }));
  $effect(() => {
    const projectId = project?.id ?? "";
    // Project hydration and URL selection must be one transition: a separate
    // project-reset effect can otherwise erase a deep link already applied
    // before the asynchronous ConsoleShell project becomes available.
    if (observedProjectId !== projectId) {
      observedProjectId = projectId;
      activeId = "";
      titleSearch = "";
      debouncedSearch = "";
      statusFilter = "";
      listPage = 0;
    }
    if (!projectId) {
      activeId = "";
    } else if (requestedIssueId) {
      activeId = requestedIssueId;
      mobileDetail = true;
    } else if (!activeId && items.length) {
      activeId = items[0].id;
    }
  });
  const active = $derived(items.find((item) => item.id === activeId) ?? (
    !requestedIssue.isError && requestedIssue.data?.id === activeId && requestedIssue.data.project_id === project?.id ? requestedIssue.data : undefined
  ));
  $effect(() => {
    const selected = items.find((item) => item.id === activeId);
    if (selected) queryClient.setQueryData(["issue-detail", selected.project_id, selected.id], selected);
  });
  $effect(()=>{if(project && issues.isSuccess)observeWorkLocation({project_id:project.id,issue_id:active?.id});});

  // 创建弹窗。
  let createOpen = $state(false);
  // 概览页“新建任务”跳转携带 ?new=1：进入任务页后自动打开创建弹窗，并立即
  // 消费参数（replaceState），刷新或前进/后退不会重复弹出。
  $effect(() => {
    if (new URLSearchParams(location.search).get("new") !== "1") return;
    openCreateIssue();
    setQueryParam("new", null, true);
  });
  let formDescription = $state("");
  let formWorktree = $state(false);
  let listCollapsed = $state(false);
  const pendingApprovals = createQuery<Page<Approval>>(() => ({
    queryKey: ["approvals", "pending", "global"],
    queryFn: ({ signal }) => api<Page<Approval>>("/approvals?status=pending", { signal }),
    retry: false,
    staleTime: 3_000,
    refetchInterval: 5_000
  }));
  const approvalIssueIds = $derived(
    new Set((pendingApprovals.data?.items ?? []).map((a) => a.issue_id).filter(Boolean))
  );
  let runningIssueIds = $state<Set<string>>(new Set());
  function computeRunningIssueIds(): Set<string> {
    const ids = new Set<string>();
    for (const query of queryClient.getQueryCache().getAll()) {
      const key = query.queryKey;
      if (!Array.isArray(key) || typeof key[1] !== "string") continue;
      if (key[0] === "issue-runs") {
        const data = query.state.data as Page<Run> | undefined;
        if (data?.items?.some((run) => !isTerminal(run.status))) ids.add(key[1]);
      } else if (key[0] === "issue-instances") {
        const data = query.state.data as Page<IssueAgentInstance> | undefined;
        if (data?.items?.some((inst) => inst.status === "running")) ids.add(key[1]);
      }
    }
    return ids;
  }
  $effect(() => {
    let scheduled = false;
    const sync = () => {
      scheduled = false;
      const next = computeRunningIssueIds();
      if (next.size !== runningIssueIds.size || [...next].some((id) => !runningIssueIds.has(id))) {
        runningIssueIds = next;
      }
    };
    const unsubscribe = queryClient.getQueryCache().subscribe((event) => {
      if (event?.type !== "updated") return;
      const key = event.query?.queryKey;
      if (Array.isArray(key) && (key[0] === "issue-runs" || key[0] === "issue-instances")) {
        if (!scheduled) {
          scheduled = true;
          queueMicrotask(sync);
        }
      }
    });
    queueMicrotask(sync);
    return unsubscribe;
  });
  function openCreateIssue() {
    createIssue.reset();
    createOpen = true;
  }

  function submitCreateIssue(event: SubmitEvent) {
    event.preventDefault();
    // 标题由服务端默认值和异步命名提供，已有任务仍可随时改名。
    if (createIssue.isPending) return;
    if (!project) return;
    createIssue.mutate({ projectId: project.id, description: formDescription, worktreeHint: formWorktree });
  }

  const createIssue = createMutation<Issue, Error, { projectId: string; description: string; worktreeHint: boolean }>(() => ({
    mutationFn: (input) => api<Issue>(`/projects/${input.projectId}/issues`, {
        body: { description: input.description.trim(), worktree_hint: input.worktreeHint }
      }),
    onSuccess: (item, input) => {
      if (project?.id === input.projectId) {
        if (formDescription === input.description && formWorktree === input.worktreeHint) {
          createOpen = false;
          formDescription = "";
          formWorktree = false;
        }
        activeId = item.id;
        mobileDetail = true;
        setQueryParam("issue", item.id);
      }
      queryClient.setQueryData(["issue-detail", input.projectId, item.id], item);
      queryClient.setQueryData<Page<Issue>>(["issues", input.projectId], (current) => current ? {
        ...current, items: [item, ...current.items.filter((candidate) => candidate.id !== item.id)]
      } : current);
      queryClient.invalidateQueries({ queryKey: ["issues", input.projectId] });
    }
  }));

  function applyIssueUpdate(updated: Issue) {
    queryClient.setQueryData(["issue-detail", updated.project_id, updated.id], updated);
    queryClient.setQueriesData<Page<Issue>>({ queryKey: ["issues", updated.project_id] }, (current) => {
      if (!current) return current;
      return {
        ...current,
        items: current.items.map((item) => item.id === updated.id ? updated : item)
      };
    });
    queryClient.invalidateQueries({ queryKey: ["issues", updated.project_id] });
  }

</script>

<svelte:window onresize={syncViewportDetail} />

<RequireProject>
  <div class="flex h-full min-h-0 flex-col overflow-hidden">
  {#if issues.error || resources.error || agents.error || services.error || repositories.error || requestedIssue.error}
    <div class="shrink-0 px-4 pt-3"><ErrorNotice error={issues.error ?? resources.error ?? agents.error ?? services.error ?? repositories.error ?? requestedIssue.error} onRetry={() => {
      void issues.refetch(); void resources.refetch(); void agents.refetch(); void repositories.refetch();
      void services.refetch();
      if (detailIssueId) void requestedIssue.refetch();
    }} /></div>
  {/if}
  {#if issues.isLoading}
    <Loading block />
  {:else}
    <section class="grid min-h-0 flex-1 {listCollapsed ? 'grid-cols-1' : 'grid-cols-[310px_minmax(0,1fr)]'} overflow-hidden bg-canvas max-md:grid-cols-1" data-testid="issues-master-detail" data-mobile-view={mobileDetail && active ? "detail" : "list"}>
      <aside class="min-h-0 overflow-y-auto overflow-x-hidden border-r border-border bg-surface-subtle max-md:border-r-0 {listCollapsed ? 'md:hidden' : ''} {mobileDetail && active ? 'max-md:hidden' : ''}" aria-label={t("issues.listLabel")}>
        <div class="sticky top-0 z-10 grid gap-3 border-b border-border bg-surface-subtle/95 px-4 py-3 backdrop-blur">
          <div class="flex items-center justify-between gap-2">
            <strong class="text-xs font-semibold">{t("issues.count", { count: total })}</strong>
            <div class="flex items-center gap-1.5">
              <Button controlSize="sm" variant="primary" type="button" onclick={openCreateIssue}>
                <CirclePlus size={14} />{t("issues.newIssue")}
              </Button>
              <button
                type="button"
                class="inline-grid size-7 cursor-pointer place-items-center rounded border-0 bg-transparent text-muted transition hover:bg-surface hover:text-text max-md:hidden"
                title={t("composerTools.collapseList")}
                aria-label={t("composerTools.collapseList")}
                onclick={() => (listCollapsed = true)}
              >
                <PanelLeftClose size={14} />
              </button>
            </div>
          </div>
          <label class="relative block">
            <Search size={13} class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-muted" />
            <Input controlSize="sm" type="search" class="w-full pl-8 text-xs" bind:value={titleSearch} aria-label={`${t("issues.sessionSearch")} · ${t("issues.titleField")}`} placeholder={`${t("issues.sessionSearch")} · ${t("issues.titleField")}`} />
          </label>
          <div class="grid grid-cols-2 gap-1.5">
            <Select controlSize="sm" class="w-full text-xs" bind:value={statusFilter} aria-label={t("issues.status")}>
              <option value="">{t("runChanges.sourceAll")}</option>
              <option value="open">{t("issues.statusOpen")}</option>
              <option value="resolved">{t("issues.statusResolved")}</option>
              <option value="closed">{t("issues.statusClosed")}</option>
            </Select>
            <Select controlSize="sm" class="w-full text-xs" bind:value={sortBy} aria-label={t("work.time")}>
              <option value="updated">{t("workbench.recentActivity")}</option>
              <option value="created">{t("work.create")}</option>
              <option value="status">{t("issues.status")}</option>
            </Select>
          </div>
        </div>
        {#if !sortedItems.length && !titleSearch.trim() && !statusFilter}
          <p class="p-5 text-xs leading-relaxed text-muted">{t("issues.noIssues")}</p>
        {:else}
          {#each sortedItems as item (item.id)}
            <button
              class="grid w-full cursor-pointer gap-2 border-0 border-b border-border bg-transparent px-4 py-3 text-left hover:bg-surface {item.id === activeId ? 'bg-surface shadow-[inset_3px_0_var(--color-accent)]' : ''}"
              type="button"
              aria-current={item.id === activeId ? "page" : undefined}
              onclick={() => {
                activeId = item.id;
                mobileDetail = true;
                setQueryParam("issue", item.id);
                for (const name of ["focus", "comment", "session", "run", "entry"]) setQueryParam(name, null, true);
              }}
            >
              <span class="grid min-w-0 gap-1.5">
                <strong class="line-clamp-2 break-words text-xs font-semibold leading-[1.45]">{item.title || t("issues.untitled")}</strong>
                <small class="flex items-center justify-between gap-2 text-2xs text-muted">
                  <span class="inline-flex items-center gap-1.5">
                    <span>{formatTime(item.updated_at)}</span>
                    {#if item.worktree_hint}
                      <span class="inline-flex items-center text-accent" title={t("issues.worktreeEnabled")}>
                        <GitBranch size={11} />
                      </span>
                    {/if}
                    {#if runningIssueIds.has(item.id)}
                      <span
                        class="inline-block size-2 shrink-0 animate-pulse rounded-full bg-accent"
                        title={t("issues.agentWorking")}
                        aria-label={t("issues.agentWorking")}
                      ></span>
                    {/if}
                    {#if approvalIssueIds.has(item.id)}
                      <span class="inline-flex items-center text-warning" title={t("issues.waitingApproval")}>
                        <ShieldAlert size={12} class="animate-pulse" />
                      </span>
                    {/if}
                  </span>
                  <StatusBadge status={item.status} />
                </small>
              </span>
            </button>
          {/each}
          {#if !sortedItems.length}
            <div class="grid justify-items-start gap-2 p-5 text-xs text-muted">
              <p class="m-0">{t("search.noResults")}</p>
              {#if titleSearch.trim() || statusFilter}
                <Button type="button" controlSize="sm" onclick={clearFilters}>{t("work.reset")}</Button>
              {/if}
            </div>
          {/if}
          {#if total > listPageSize}
            <div class="flex items-center justify-between gap-2 p-3 text-2xs text-muted">
              <Button type="button" controlSize="sm" icon disabled={listPage === 0} aria-label={`${t("issues.listLabel")} −`} onclick={() => listPage--}><ChevronLeft size={14} /></Button>
              <span>{listPage * listPageSize + 1}–{Math.min((listPage + 1) * listPageSize, total)} / {total}</span>
              <Button type="button" controlSize="sm" icon disabled={(listPage + 1) * listPageSize >= total} aria-label={`${t("issues.listLabel")} +`} onclick={() => listPage++}><ChevronRight size={14} /></Button>
            </div>
          {/if}
        {/if}
      </aside>

      <div class="flex min-h-0 min-w-0 flex-col overflow-hidden {!mobileDetail || !active ? 'max-md:hidden' : ''}" data-testid="issue-detail-pane">
        {#if listCollapsed}
          <div class="flex shrink-0 items-center border-b border-border bg-surface-subtle/60 px-3 py-1.5 max-md:hidden">
            <button
              type="button"
              class="inline-flex cursor-pointer items-center gap-1.5 rounded border border-border bg-surface px-2 py-1 text-2xs font-medium text-secondary transition hover:border-accent hover:text-text"
              title={t("composerTools.expandList")}
              aria-label={t("composerTools.expandList")}
              onclick={() => (listCollapsed = false)}
            >
              <PanelLeftOpen size={13} />{t("composerTools.expandList")}
            </button>
          </div>
        {/if}
        <div class="hidden shrink-0 border-b border-border bg-surface px-3 py-2 max-md:block">
          <Button type="button" onclick={() => (mobileDetail = false)}><ArrowLeft size={14} />{t("issues.listLabel")}</Button>
        </div>
        <div class="min-h-0 flex-1 overflow-hidden">
        {#if active}
		  {#key active.id}
			<IssuePanel
			  issue={active}
			  agents={agentItems}
			  services={services.data?.items ?? []}
			  projectId={project!.id}
			  repositories={repositories.data?.repositories ?? []}
			  onIssueChange={applyIssueUpdate}
			/>
		  {/key}
        {:else}
          <div class="grid h-full place-items-center text-sm text-muted">{t("issues.selectOrCreate")}</div>
        {/if}
        </div>
      </div>
    </section>
  {/if}
  </div>

  {#if createOpen}
    <Modal title={t("issues.createTitle")} description={t("issues.createDesc")} initialFocus="textarea" onClose={() => (createOpen = false)}>
      {#if createIssue.error}<ErrorNotice error={createIssue.error} />{/if}
      <form class="grid gap-4" onsubmit={submitCreateIssue}>
        <Field label={t("issues.descriptionField")}>
          <Textarea
            rows={4}
            bind:value={formDescription}
            onkeydown={(event: KeyboardEvent) => {
              if (event.isComposing) return;
              if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
                event.preventDefault();
                if (!createIssue.isPending && project) {
                  createIssue.mutate({ projectId: project.id, description: formDescription, worktreeHint: formWorktree });
                }
              }
            }}
          ></Textarea>
        </Field>
        <label
          class="flex cursor-pointer items-start gap-2.5 rounded-sm border border-border bg-surface-subtle p-3 text-xs {!hasGitRepo ? 'opacity-50' : ''}"
          title={hasGitRepo ? t("issues.worktreeHint") : t("issues.worktreeDisabledHint")}
        >
          <Checkbox class="mt-0.5"
            type="checkbox"
            bind:checked={formWorktree}
            disabled={!hasGitRepo}
          />
          <span class="grid gap-1">
            <strong class="font-semibold">{t("issues.createWorktree")}</strong>
            <span class="text-2xs text-muted">{t("issues.worktreeDesc")}</span>
          </span>
        </label>
        <div class="flex justify-end gap-2">
          <Button
            type="button"
            onclick={() => (createOpen = false)}
          >{t("common.cancel")}</Button>
          <Button type="submit" variant="primary"
            loading={createIssue.isPending}
            disabled={createIssue.isPending}
          >{t("common.create")}</Button>
        </div>
      </form>
    </Modal>
  {/if}

</RequireProject>
