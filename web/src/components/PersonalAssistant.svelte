<script lang="ts">
  import { Button, Select, Textarea } from "../ui";
  import { createMutation, createQuery } from "@tanstack/svelte-query";
  import {
    AlertCircle,
    ArrowDown,
    ArrowUp,
    Bot,
    Plus,
    RotateCcw,
    Settings2,
    Sparkles,
    Square
  } from "lucide-svelte";
  import { tick, untrack } from "svelte";
  import { api, idempotencyKey } from "../lib/api";
  import { statusLabel } from "../lib/helpers";
  import { localeInfo, t } from "../lib/i18n.svelte";
  import { requestOnboarding } from "../lib/onboardingOverlay.svelte";
  import { queryClient } from "../lib/query";
  import { location } from "../lib/router.svelte";
  import type { Agent, Page, Run } from "../lib/types";
  import type { AssistantMessage, AssistantSession } from "../lib/workRecords";
  import { useConsole } from "../pages/shared.svelte";
  import ConversationRunActivity from "./ConversationRunActivity.svelte";
  import ErrorNotice from "./ErrorNotice.svelte";
  import Link from "./Link.svelte";
  import RichText from "./RichText.svelte";

  const SCOPE = "personal" as const;
  const ACTIVE_STATUSES = new Set([
    "queued",
    "starting",
    "running",
    "waiting_approval",
    "cancelling"
  ]);
  const TERMINAL_STATUSES = new Set(["succeeded", "failed", "cancelled"]);
  const WORKBENCH_INVALIDATION_KEYS = [
    ["workbench-overview"],
    ["projects"],
    ["issues"],
    ["agents"],
    ["schedules"],
    ["resources"],
    ["memories"],
    ["inspirations"],
    ["work-assistant"],
    ["preferences"],
    ["approvals"]
  ] as const;

  const context = useConsole();
  let selectedSession = $state("");
  let restoredUser = $state("");
  let drafts = $state<Record<string, string>>({});
  const attempts = new Map<string, { fingerprint: string; key: string }>();
  const activeRunsSeen = new Set<string>();
  let messageViewport = $state<HTMLDivElement>();
  let stickToBottom = $state(true);
  let preparing = $state(false);
  let prepareError = $state<{ key: string; error: unknown } | null>(null);

  const agent = createQuery<Agent>(() => ({
    queryKey: ["work-assistant"],
    queryFn: () => api("/work-assistant")
  }));

  const sessions = createQuery<Page<AssistantSession>>(() => ({
    queryKey: ["assistant-sessions", SCOPE],
    queryFn: () => api(`/work-assistant/sessions?scope=${SCOPE}`)
  }));

  const lumiName = $derived(agent.data?.name?.trim() || "Lumi");
  const configured = $derived(Boolean(agent.data?.current_revision_id));
  const sessionList = $derived(sessions.data?.items ?? []);
  const activeID = $derived(selectedSession || sessionList[0]?.id || "");
  const draftKey = $derived(`${SCOPE}:${activeID}`);
  const draft = $derived(drafts[draftKey] ?? "");

  function storageKey(userId: string) {
    return `teamva-personal-chat-${userId}`;
  }

  function invalidateWorkbenchState(sessionId?: string) {
    for (const key of WORKBENCH_INVALIDATION_KEYS) {
      void queryClient.invalidateQueries({ queryKey: [...key] });
    }
    void queryClient.invalidateQueries({ queryKey: ["assistant-sessions", SCOPE] });
    if (sessionId) {
      void queryClient.invalidateQueries({ queryKey: ["assistant-messages", sessionId] });
    }
  }

  // Restore last active personal session from query string or localStorage.
  $effect(() => {
    const userId = context.user?.id ?? "";
    if (!userId || restoredUser === userId) return;
    selectedSession = "";
    try {
      selectedSession =
        new URLSearchParams(location.search).get("session") ||
        localStorage.getItem(storageKey(userId)) ||
        "";
    } catch {
      // Ignore private storage errors.
    }
    restoredUser = userId;
  });

  // Persist active session ID to localStorage.
  $effect(() => {
    const userId = context.user?.id ?? "";
    if (!userId || !activeID) return;
    try {
      localStorage.setItem(storageKey(userId), activeID);
    } catch {
      // Ignore private storage errors.
    }
  });

  // React to ?session=<id> deep-link changes.
  $effect(() => {
    const id = new URLSearchParams(location.search).get("session");
    if (id) selectedSession = id;
  });

  // Clear stale persisted session IDs that are no longer in the session list.
  $effect(() => {
    if (!sessions.isSuccess || !selectedSession) return;
    if (!sessionList.some((item) => item.id === selectedSession)) {
      const stale = selectedSession;
      selectedSession = "";
      if (context.user?.id) {
        try {
          const key = storageKey(context.user.id);
          if (localStorage.getItem(key) === stale) localStorage.removeItem(key);
        } catch {
          // Ignore private storage errors.
        }
      }
    }
  });

  const isActive = (status: string) => ACTIVE_STATUSES.has(status);

  const messages = createQuery<Page<AssistantMessage>>(() => ({
    queryKey: ["assistant-messages", activeID],
    queryFn: ({ signal, queryKey }) =>
      api(`/work-assistant/sessions/${encodeURIComponent(String(queryKey[1]))}/messages`, { signal }),
    enabled: Boolean(activeID),
    refetchInterval: (query) =>
      query.state.data?.items.some((m) => m.author_kind === "agent" && isActive(m.status))
        ? 1500
        : false
  }));

  const loading = $derived(
    agent.isLoading || sessions.isLoading || Boolean(activeID && messages.isLoading)
  );
  const messageItems = $derived(messages.data?.items ?? []);
  const running = $derived(
    messageItems.find((m) => m.author_kind === "agent" && isActive(m.status))
  );

  // Detect active -> terminal transitions so cross-project state refreshes immediately.
  $effect(() => {
    let settledSession = "";
    for (const item of messageItems) {
      if (item.author_kind !== "agent" || !item.run_id) continue;
      if (isActive(item.status)) {
        activeRunsSeen.add(item.run_id);
      } else if (TERMINAL_STATUSES.has(item.status) && activeRunsSeen.has(item.run_id)) {
        activeRunsSeen.delete(item.run_id);
        settledSession = item.session_id;
      }
    }
    if (settledSession) {
      invalidateWorkbenchState(settledSession);
    }
  });

  function followOutput() {
    if (!stickToBottom) return;
    const session = activeID;
    const viewport = messageViewport;
    void tick().then(() => {
      if (viewport && viewport === messageViewport && session === activeID && stickToBottom) {
        viewport.scrollTop = viewport.scrollHeight;
      }
    });
  }

  function jumpToLatest() {
    stickToBottom = true;
    followOutput();
  }

  $effect(() => {
    void draftKey;
    untrack(jumpToLatest);
  });

  $effect(() => {
    void messages.data;
    untrack(followOutput);
  });

  const newChat = createMutation<AssistantSession, Error, { title: string; originKey: string }>(() => ({
    mutationFn: (input) =>
      api("/work-assistant/sessions", {
        body: { title: input.title, scope: SCOPE }
      }),
    onSuccess: (created, input) => {
      if (draftKey === input.originKey) selectedSession = created.id;
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions", SCOPE] });
    }
  }));

  const send = createMutation<
    Run,
    Error,
    {
      session: string;
      draftKey: string;
      body: string;
      key: string;
    }
  >(() => ({
    mutationFn: (v) =>
      api(`/work-assistant/sessions/${encodeURIComponent(v.session)}/messages`, {
        body: {
          body: v.body,
          query: {},
          selected_ids: []
        },
        headers: { "Idempotency-Key": v.key }
      }),
    onSuccess: (run, input) => {
      if (run?.id) activeRunsSeen.add(run.id);
      if (drafts[input.draftKey] === input.body) delete drafts[input.draftKey];
      attempts.delete(input.draftKey);
      void queryClient.invalidateQueries({ queryKey: ["assistant-messages", input.session] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions", SCOPE] });
      void queryClient.invalidateQueries({ queryKey: ["workbench-overview"] });
    }
  }));

  const stop = createMutation<unknown, Error, { runId: string; session: string; mode: "graceful" | "force" }>(() => ({
    mutationFn: (input) =>
      api(`/runs/${encodeURIComponent(input.runId)}/stop`, {
        method: "POST",
        body: { mode: input.mode }
      }),
    onSuccess: (_value, input) => {
      void queryClient.invalidateQueries({ queryKey: ["assistant-messages", input.session] });
      void queryClient.invalidateQueries({ queryKey: ["workbench-overview"] });
    }
  }));

  const currentError = $derived(
    agent.error ??
      sessions.error ??
      messages.error ??
      (prepareError?.key === draftKey ? prepareError.error : null) ??
      (send.variables?.draftKey === draftKey ? send.error : null) ??
      (newChat.variables?.originKey === draftKey ? newChat.error : null) ??
      (stop.variables?.session === activeID ? stop.error : null)
  );

  const quickPrompts = $derived([
    t("workbench.personal.prompt1"),
    t("workbench.personal.prompt2"),
    t("workbench.personal.prompt3"),
    t("workbench.personal.prompt4"),
    t("workbench.personal.prompt5")
  ]);

  async function sendBody(rawBody: string) {
    const trimmed = rawBody.trim();
    if (
      !trimmed ||
      loading ||
      agent.error ||
      sessions.error ||
      messages.error ||
      send.isPending ||
      newChat.isPending ||
      running ||
      preparing
    ) {
      return;
    }
    if (!configured) {
      requestOnboarding();
      return;
    }
    const startingSession = activeID;
    const originKey = draftKey;
    const title = t("workbench.personal.title");
    preparing = true;
    prepareError = null;
    try {
      let id = startingSession;
      if (!id) {
        const created = await newChat.mutateAsync({ title, originKey });
        id = created.id;
        drafts[`${SCOPE}:${id}`] = rawBody;
        if (drafts[originKey] === rawBody) delete drafts[originKey];
      }
      const targetKey = `${SCOPE}:${id}`;
      const fingerprint = JSON.stringify({ body: rawBody, session: id });
      let attempt = attempts.get(targetKey);
      if (attempt?.fingerprint !== fingerprint) {
        attempt = { fingerprint, key: idempotencyKey("personal-assistant") };
        attempts.set(targetKey, attempt);
      }
      send.mutate({
        session: id,
        draftKey: targetKey,
        body: rawBody,
        key: attempt.key
      });
    } catch (error) {
      prepareError = { key: originKey, error };
    } finally {
      preparing = false;
    }
  }

  function handleQuickPrompt(promptText: string) {
    if (!configured) {
      requestOnboarding();
      return;
    }
    drafts[draftKey] = promptText;
    void sendBody(promptText);
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    await sendBody(draft);
  }
</script>

<section
  class="flex h-full min-h-0 min-w-0 flex-col bg-surface"
  aria-label={t("workbench.personal.title")}
  data-personal-assistant
>
  <!-- Header bar -->
  <header class="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border/80 px-5 py-3 max-md:px-4">
    <div class="flex min-w-0 items-center gap-2.5">
      <div class="grid size-8 shrink-0 place-items-center rounded-lg bg-accent-subtle text-accent">
        <Bot size={17} />
      </div>
      <div class="min-w-0">
        <div class="flex flex-wrap items-center gap-2">
          <h1 class="m-0 truncate text-sm font-semibold text-text">{lumiName}</h1>
          <span class="rounded-full border border-border bg-surface-subtle px-2 py-0.5 text-2xs font-medium text-muted">
            {t("workbench.personal.badge")}
          </span>
        </div>
        <p class="m-0 truncate text-2xs text-muted max-sm:hidden">{t("workbench.personal.subtitle")}</p>
      </div>
    </div>

    <div class="flex min-w-0 flex-wrap items-center gap-2">
      {#if sessionList.length > 1}
        <Select
          controlSize="sm"
          class="max-w-[220px] text-xs"
          aria-label={t("workbench.personal.sessions")}
          value={activeID}
          onchange={(e) => {
            selectedSession = e.currentTarget.value;
          }}
        >
          {#each sessionList as chat (chat.id)}
            <option value={chat.id}>
              {chat.title} · {new Date(chat.created_at).toLocaleString(localeInfo.value)}
            </option>
          {/each}
        </Select>
      {/if}

      <Button
        type="button"
        controlSize="sm"
        disabled={newChat.isPending || sessions.isLoading}
        onclick={() => newChat.mutate({ title: t("workbench.personal.title"), originKey: draftKey })}
      >
        <Plus size={14} />{t("workbench.personal.newChat")}
      </Button>

      {#if agent.data?.id}
        <Link
          to={`/agents?agent=${encodeURIComponent(agent.data.id)}`}
          class="inline-flex h-8 items-center gap-1.5 rounded-md px-2.5 text-xs text-muted transition hover:bg-surface-hover hover:text-text"
        >
          <Settings2 size={13} />
          <span>{t("workbench.personal.configureLumi")}</span>
        </Link>
      {/if}
    </div>
  </header>

  {#if currentError}
    <div class="shrink-0 px-5 pt-3 max-md:px-4">
      <div class="mx-auto max-w-[820px]">
        <ErrorNotice
          error={currentError}
          onRetry={agent.error || sessions.error || messages.error
            ? () => {
                if (agent.error) void agent.refetch();
                if (sessions.error) void sessions.refetch();
                if (messages.error) void messages.refetch();
              }
            : undefined}
        />
      </div>
    </div>
  {/if}

  {#if agent.data && !configured}
    <div class="shrink-0 border-b border-warning/30 bg-warning-subtle px-5 py-3 max-md:px-4" role="status">
      <div class="mx-auto flex max-w-[820px] flex-wrap items-center justify-between gap-3">
        <div class="flex min-w-0 items-start gap-2.5 text-xs">
          <AlertCircle size={16} class="mt-0.5 shrink-0 text-warning" />
          <div class="min-w-0">
            <p class="m-0 font-medium text-text">{t("workbench.personal.unconfiguredTitle")}</p>
            <p class="m-0 mt-0.5 text-text-secondary">{t("workbench.personal.unconfiguredDesc")}</p>
          </div>
        </div>
        <div class="flex shrink-0 flex-wrap items-center gap-2">
          <Button type="button" variant="primary" controlSize="sm" onclick={requestOnboarding}>
            {t("workbench.personal.openOnboarding")}
          </Button>
          <Link
            to={`/agents?agent=${encodeURIComponent(agent.data.id)}`}
            class="inline-flex h-8 items-center rounded-md border border-border bg-surface px-2.5 text-xs text-text-secondary hover:bg-surface-hover hover:text-text"
          >
            {t("workbench.personal.configureLumi")}
          </Link>
        </div>
      </div>
    </div>
  {/if}

  <!-- Message list -->
  <div
    bind:this={messageViewport}
    class="min-h-0 flex-1 overflow-y-auto px-5 py-5 max-md:px-4"
    aria-live="polite"
    aria-busy={loading}
    data-personal-messages
    onscroll={() => {
      if (messageViewport) {
        stickToBottom =
          messageViewport.scrollHeight - messageViewport.scrollTop - messageViewport.clientHeight < 72;
      }
    }}
  >
    <div class="mx-auto flex min-h-full max-w-[820px] flex-col">
      {#if loading}
        <p role="status" class="py-12 text-center text-sm text-muted">{t("common.loading")}</p>
      {:else if !messages.error && messageItems.length === 0}
        <div class="my-auto flex flex-col items-center py-8 text-center">
          <div class="mb-4 grid size-12 place-items-center rounded-2xl bg-accent-subtle text-accent">
            <Bot size={24} />
          </div>
          <h2 class="m-0 text-xl font-semibold tracking-tight text-text max-md:text-lg">
            {t("workbench.personal.heroTitle", { agent: lumiName })}
          </h2>
          <p class="mt-2 max-w-[560px] text-xs leading-relaxed text-text-secondary">
            {t("workbench.personal.heroSubtitle")}
          </p>

          <div class="mt-6 grid w-full max-w-[680px] grid-cols-2 gap-2.5 max-sm:grid-cols-1">
            {#each quickPrompts as prompt (prompt)}
              <button
                type="button"
                class="flex cursor-pointer items-start gap-2 rounded-xl border border-border/80 bg-surface px-3.5 py-3 text-left text-xs leading-relaxed text-text-secondary transition hover:border-accent/50 hover:bg-surface-subtle hover:text-text disabled:cursor-not-allowed disabled:opacity-60"
                disabled={send.isPending || newChat.isPending || preparing}
                onclick={() => handleQuickPrompt(prompt)}
              >
                <Sparkles size={13} class="mt-0.5 shrink-0 text-accent" />
                <span class="min-w-0 break-words">{prompt}</span>
              </button>
            {/each}
          </div>
        </div>
      {:else}
        <div class="space-y-4">
          {#each messageItems as message, index (message.id)}
            {@const retryPrompt =
              message.author_kind === "agent" && !isActive(message.status) && message.status !== "succeeded"
                ? messageItems
                    .slice(0, index)
                    .reverse()
                    .find((m) => m.author_kind === "user" && m.body.trim())?.body ?? ""
                : ""}
            {#if message.author_kind === "user"}
              <article class="flex justify-end" data-personal-message={message.id}>
                <div class="min-w-0 max-w-[85%] rounded-2xl border border-border bg-surface-subtle px-4 py-3 text-sm">
                  <div class="mb-1 flex items-center justify-end gap-2 text-2xs text-muted">
                    <span>{t("issues.you")}</span>
                    <time>{new Date(message.created_at).toLocaleTimeString(localeInfo.value)}</time>
                  </div>
                  {#if message.body}
                    <RichText text={message.body} enableLinks />
                  {/if}
                </div>
              </article>
            {:else}
              <article
                class="min-w-0 rounded-2xl border border-border bg-surface p-4"
                data-personal-message={message.id}
              >
                <div class="mb-2 flex items-center justify-between gap-2 text-2xs text-muted">
                  <span class="inline-flex items-center gap-1.5 font-medium text-text-secondary">
                    <Bot size={12} class="text-accent" />{lumiName}
                  </span>
                  <time>{new Date(message.created_at).toLocaleTimeString(localeInfo.value)}</time>
                </div>
                {#if message.body}
                  <RichText text={message.body} enableLinks />
                {/if}
                <ConversationRunActivity
                  runId={message.run_id}
                  active={isActive(message.status)}
                  publishedBody={message.body}
                  onUpdate={followOutput}
                  onSettled={() => {
                    invalidateWorkbenchState(message.session_id);
                  }}
                />
                {#if !isActive(message.status) && message.status !== "succeeded"}
                  <div class="mt-2 flex items-center justify-between gap-2 text-xs text-warning">
                    <span>{statusLabel(message.status)}</span>
                    {#if retryPrompt}
                      <Button
                        type="button"
                        variant="ghost"
                        controlSize="sm"
                        disabled={!configured || Boolean(running) || send.isPending || newChat.isPending || preparing}
                        onclick={() => void sendBody(retryPrompt)}
                      >
                        <RotateCcw size={12} />{t("common.retry")}
                      </Button>
                    {/if}
                  </div>
                {/if}
              </article>
            {/if}
          {/each}
        </div>
      {/if}
    </div>
  </div>

  {#if !stickToBottom}
    <div class="flex shrink-0 justify-center pb-2">
      <Button
        type="button"
        variant="ghost"
        controlSize="sm"
        class="border border-border bg-surface text-xs"
        onclick={jumpToLatest}
      >
        <ArrowDown size={13} />{t("workbench.personal.jumpToLatest")}
      </Button>
    </div>
  {/if}

  <!-- Composer -->
  <form class="shrink-0 border-t border-border/80 px-5 py-3 max-md:px-4" onsubmit={submit}>
    <div class="mx-auto max-w-[820px] rounded-2xl border border-border bg-surface-subtle/60 p-2.5 transition-colors focus-within:border-accent/60">
      <Textarea
        aria-label={t("workbench.personal.placeholder", { agent: lumiName })}
        placeholder={t("workbench.personal.placeholder", { agent: lumiName })}
        disabled={!configured}
        rows={2}
        class="!min-h-[56px] w-full resize-none !border-0 !bg-transparent px-2 py-1 text-sm leading-relaxed text-text !shadow-none"
        value={draft}
        oninput={(event) => {
          drafts[draftKey] = event.currentTarget.value;
        }}
        onkeydown={(event: KeyboardEvent) => {
          if (event.isComposing) return;
          if (event.key === "Enter" && (!event.shiftKey || event.metaKey || event.ctrlKey)) {
            event.preventDefault();
            void sendBody(draft);
          }
        }}
        maxlength={40000}
      />
      <div class="mt-1.5 flex items-center justify-between gap-2 border-t border-border/50 pt-2">
        <span class="text-[11px] text-muted max-sm:hidden">{t("workbench.personal.enterHint")}</span>
        <div class="ml-auto flex items-center gap-2">
          {#if running}
            <Button
              type="button"
              variant="ghost"
              controlSize="sm"
              class="border border-border text-xs"
              disabled={stop.isPending}
              onclick={() => {
                if (running?.run_id) {
                  stop.mutate({
                    runId: running.run_id,
                    session: activeID,
                    mode: running.status === "cancelling" ? "force" : "graceful"
                  });
                }
              }}
            >
              <Square size={12} />{t(
                running.status === "cancelling"
                  ? "workbench.personal.forceStop"
                  : "workbench.personal.stop"
              )}
            </Button>
          {/if}
          <Button
            type="submit"
            variant="primary"
            controlSize="sm"
            loading={send.isPending || preparing}
            disabled={!draft.trim() ||
              !configured ||
              loading ||
              Boolean(agent.error || sessions.error || messages.error) ||
              send.isPending ||
              newChat.isPending ||
              Boolean(running) ||
              preparing}
          >
            {t("workbench.personal.send")}<ArrowUp size={13} />
          </Button>
        </div>
      </div>
    </div>
  </form>
</section>
