<script lang="ts">
  import { onDestroy, tick } from "svelte";
  import { ExternalLink, GitBranch, GitCommitHorizontal, GitMerge, GitPullRequest, LoaderCircle } from "lucide-svelte";
  import { api, APIError } from "../lib/api";
  import { subscribeGitRepositoryEvents } from "../lib/gitEvents";
  import { t } from "../lib/i18n.svelte";
  import { queryClient } from "../lib/query";
  import { location } from "../lib/router.svelte";
  import { Button, Input } from "../ui";
  import ConfirmDialog from "./ConfirmDialog.svelte";

  type RepoStatus = {
    repository_id: string;
    repository_name: string;
    active_path: string;
    main_repo_path: string;
    worktree_isolated: boolean;
    worktree_pending?: boolean;
    branch: string;
    base_branch?: string;
    dirty_count: number;
    ahead_count: number;
    has_remote: boolean;
    gh_available: boolean;
  };

  let {
    projectId,
    issueIdProp = "",
    selectedRepositoryId = "",
    onMutated
  }: {
    projectId: string;
    issueIdProp?: string;
    selectedRepositoryId?: string;
    onMutated?: () => void;
  } = $props();

  const issueId = $derived(issueIdProp || new URLSearchParams(location.search).get("issue") || "");

  let repos = $state<RepoStatus[]>([]);
  let loading = $state(false);
  let commitOpen = $state(false);
  let commitMsg = $state("");
  let commitInput = $state<HTMLInputElement>();
  let mergeConfirmOpen = $state(false);
  let actionBusy = $state<"" | "commit" | "merge" | "pr">("");
  let feedback = $state<{ tone: "ok" | "err"; text: string; url?: string } | null>(null);
  let loadSeq = 0;
  let loadController: AbortController | null = null;

  async function loadStatus() {
    loadController?.abort();
    const seq = ++loadSeq;
    if (!projectId) {
      loadController = null;
      repos = [];
      loading = false;
      return;
    }
    const controller = new AbortController();
    loadController = controller;
    loading = true;
    try {
      const qs = issueId ? `?issue_id=${encodeURIComponent(issueId)}` : "";
      const res = await api<{ repositories: RepoStatus[] }>(
        `/projects/${encodeURIComponent(projectId)}/git/worktree-status${qs}`,
        { signal: controller.signal }
      );
      if (seq !== loadSeq || controller.signal.aborted) return;
      repos = res.repositories ?? [];
    } catch {
      if (seq !== loadSeq || controller.signal.aborted) return;
      repos = [];
    } finally {
      if (seq === loadSeq) {
        loading = false;
        if (loadController === controller) loadController = null;
      }
    }
  }

  $effect(() => {
    const currentProjectId = projectId;
    const currentIssueId = issueId;
    feedback = null;
    void loadStatus();
    if (!currentProjectId) return;
    // Ensure a ["git", ...] entry exists in QueryCache so invalidateQueries({ queryKey: ["git"] })
    // always notifies this toolbar even when the GitChanges page has not mounted yet.
    const queryCache = queryClient.getQueryCache();
    queryCache.build(queryClient, {
      queryKey: ["git", "worktree-status", currentProjectId, currentIssueId]
    });
    const stopEvents = subscribeGitRepositoryEvents({
      projectId: currentProjectId,
      issueId: currentIssueId || undefined,
      onEvent: () => {
        void loadStatus();
      },
      onState: () => {}
    });
    const stopCache = queryCache.subscribe((event) => {
      const actionType = (event as { action?: { type?: string } }).action?.type;
      const key = event.query.queryKey;
      if (
        event.type === "updated" &&
        actionType === "invalidate" &&
        key[0] === "git" &&
        key[1] === "worktree-status" &&
        key[2] === currentProjectId
      ) {
        void loadStatus();
      }
    });
    return () => {
      stopEvents();
      stopCache();
    };
  });

  onDestroy(() => {
    loadSeq++;
    loadController?.abort();
    loadController = null;
  });

  const activeRepo = $derived(
    repos.find((r) => r.repository_id === selectedRepositoryId) ?? repos[0]
  );

  $effect(() => {
    if (!commitOpen) return;
    void tick().then(() => commitInput?.focus());
  });

  async function submitCommit() {
    if (!activeRepo || !commitMsg.trim() || actionBusy) return;
    actionBusy = "commit";
    feedback = null;
    try {
      const res = await api<{ commit_sha: string; branch: string }>(
        `/projects/${encodeURIComponent(projectId)}/git/commit`,
        {
          method: "POST",
          body: {
            issue_id: issueId || undefined,
            repository_id: activeRepo.repository_id,
            message: commitMsg.trim()
          }
        }
      );
      commitMsg = "";
      commitOpen = false;
      feedback = {
        tone: "ok",
        text: t("gitOps.commitSuccess", { sha: res.commit_sha.slice(0, 7), branch: res.branch })
      };
      await loadStatus();
      onMutated?.();
    } catch (err) {
      feedback = { tone: "err", text: err instanceof APIError ? err.message : String(err) };
    } finally {
      actionBusy = "";
    }
  }

  async function mergeWorktree() {
    if (!activeRepo || !issueId || actionBusy) return;
    actionBusy = "merge";
    feedback = null;
    try {
      const res = await api<{ base_branch: string; merged_sha: string }>(
        `/projects/${encodeURIComponent(projectId)}/git/merge-worktree`,
        {
          method: "POST",
          body: {
            issue_id: issueId,
            repository_id: activeRepo.repository_id,
            cleanup: false
          }
        }
      );
      feedback = {
        tone: "ok",
        text: t("gitOps.mergeSuccess", { base: res.base_branch, sha: res.merged_sha.slice(0, 7) })
      };
      await loadStatus();
      onMutated?.();
    } catch (err) {
      feedback = { tone: "err", text: err instanceof APIError ? err.message : String(err) };
    } finally {
      actionBusy = "";
    }
  }

  async function createPR() {
    if (!activeRepo || actionBusy) return;
    actionBusy = "pr";
    feedback = null;
    try {
      const res = await api<{ url: string; created_via_gh: boolean }>(
        `/projects/${encodeURIComponent(projectId)}/git/create-pr`,
        {
          method: "POST",
          body: {
            issue_id: issueId || undefined,
            repository_id: activeRepo.repository_id
          }
        }
      );
      feedback = {
        tone: "ok",
        text: res.created_via_gh ? t("gitOps.prCreated") : t("gitOps.prCompareReady"),
        url: res.url
      };
      await loadStatus();
    } catch (err) {
      feedback = { tone: "err", text: err instanceof APIError ? err.message : String(err) };
    } finally {
      actionBusy = "";
    }
  }
</script>

{#if activeRepo}
  <div class="grid shrink-0 gap-2 border-b border-border bg-surface-subtle/70 px-4 py-2 text-xs">
    <div class="flex flex-wrap items-center gap-2">
      {#if repos.length > 1 && activeRepo.repository_name}
        <span class="rounded-sm border border-border bg-surface px-2 py-0.5 text-2xs font-semibold text-text">
          {activeRepo.repository_name}
        </span>
      {/if}
      <span
        class="inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-2xs font-medium {activeRepo.worktree_isolated || activeRepo.worktree_pending ? 'border-accent/40 bg-accent-subtle text-accent' : 'border-border bg-surface text-text-secondary'}"
      >
        <GitBranch size={12} />
        {#if activeRepo.worktree_isolated}
          {t("gitOps.worktreeBadge")}
          <code class="font-mono font-semibold">{activeRepo.branch || "HEAD"}</code>
          {#if activeRepo.base_branch}
            <span class="text-text-muted">← {activeRepo.base_branch}</span>
          {/if}
        {:else if activeRepo.worktree_pending}
          {t("gitOps.worktreePendingBadge")}
          <span class="text-text-muted">← {activeRepo.branch || "HEAD"}</span>
        {:else}
          {t("gitOps.mainWorkspaceBadge")}
          <code class="font-mono font-semibold">{activeRepo.branch || "HEAD"}</code>
        {/if}
      </span>

      {#if activeRepo.dirty_count > 0}
        <span class="text-2xs text-warning">{t("gitOps.dirtyFiles", { count: activeRepo.dirty_count })}</span>
      {/if}
      {#if activeRepo.ahead_count > 0}
        <span class="text-2xs text-accent">{t("gitOps.aheadCommits", { count: activeRepo.ahead_count })}</span>
      {/if}

      <div class="ml-auto flex flex-wrap items-center gap-1.5">
        <Button
          type="button"
          controlSize="sm"
          disabled={Boolean(actionBusy) || loading || (activeRepo.dirty_count === 0 && !commitOpen)}
          title={activeRepo.dirty_count === 0 && !commitOpen ? t("changes.repoClean") : ""}
          onclick={() => (commitOpen = !commitOpen)}
        >
          <GitCommitHorizontal size={13} />{t("gitOps.commit")}
        </Button>

        {#if activeRepo.worktree_isolated && issueId}
          <Button
            type="button"
            controlSize="sm"
            disabled={Boolean(actionBusy) || activeRepo.dirty_count > 0 || activeRepo.ahead_count === 0}
            title={activeRepo.dirty_count > 0
              ? t("gitOps.commitBeforeMerge")
              : activeRepo.ahead_count === 0
                ? t("gitOps.aheadCommits", { count: 0 })
                : ""}
            onclick={() => (mergeConfirmOpen = true)}
          >
            {#if actionBusy === "merge"}<LoaderCircle size={13} class="animate-spin" />{:else}<GitMerge size={13} />{/if}
            {t("gitOps.mergeToBase")}
          </Button>
        {/if}

        {#if activeRepo.has_remote}
          <Button
            type="button"
            controlSize="sm"
            disabled={Boolean(actionBusy) || !activeRepo.branch}
            onclick={createPR}
          >
            {#if actionBusy === "pr"}<LoaderCircle size={13} class="animate-spin" />{:else}<GitPullRequest size={13} />{/if}
            {t("gitOps.createPR")}
          </Button>
        {/if}
      </div>
    </div>

    {#if commitOpen}
      <form
        class="flex flex-wrap items-center gap-2"
        onsubmit={(e) => {
          e.preventDefault();
          void submitCommit();
        }}
      >
        <Input
          bind:ref={commitInput}
          controlSize="sm"
          class="min-w-[220px] flex-1"
          bind:value={commitMsg}
          placeholder={t("gitOps.commitPlaceholder")}
          aria-label={t("gitOps.commitPlaceholder")}
          onkeydown={(e) => {
            if (e.key === "Escape") {
              e.preventDefault();
              commitOpen = false;
            }
          }}
        />
        {#if activeRepo.dirty_count > 0}
          <span class="shrink-0 text-2xs text-muted">{t("gitOps.dirtyFiles", { count: activeRepo.dirty_count })}</span>
        {/if}
        <Button type="button" controlSize="sm" disabled={Boolean(actionBusy)} onclick={() => (commitOpen = false)}>
          {t("common.cancel")}
        </Button>
        <Button variant="primary" controlSize="sm" type="submit" disabled={!commitMsg.trim() || Boolean(actionBusy)}>
          {#if actionBusy === "commit"}<LoaderCircle size={13} class="animate-spin" />{/if}
          {t("gitOps.commitSubmit")}
        </Button>
      </form>
    {/if}

    {#if feedback}
      <div class="flex items-center gap-2 text-2xs {feedback.tone === 'err' ? 'text-danger' : 'text-success'}">
        <span>{feedback.text}</span>
        {#if feedback.url && /^https?:\/\//i.test(feedback.url)}
          <a
            href={feedback.url}
            target="_blank"
            rel="noopener noreferrer"
            class="inline-flex items-center gap-1 font-medium underline"
          >
            {t("gitOps.openPRLink")} <ExternalLink size={11} />
          </a>
        {/if}
      </div>
    {/if}
  </div>
  {#if mergeConfirmOpen}
    <ConfirmDialog
      title={t("gitOps.mergeToBase")}
      description={`${activeRepo.branch || "HEAD"} → ${activeRepo.base_branch || "main"} · ${t("gitOps.aheadCommits", { count: activeRepo.ahead_count })}`}
      confirmLabel={t("gitOps.mergeToBase")}
      danger={false}
      busy={actionBusy === "merge"}
      onConfirm={() => {
        mergeConfirmOpen = false;
        void mergeWorktree();
      }}
      onCancel={() => (mergeConfirmOpen = false)}
    />
  {/if}
{/if}
