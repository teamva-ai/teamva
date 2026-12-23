<script lang="ts">
  import { FileCode, Folder, LoaderCircle, Sparkles } from "lucide-svelte";
  import { onDestroy, tick } from "svelte";
  import { api } from "../lib/api";
  import { t } from "../lib/i18n.svelte";
  import type { ComposerTriggerMatch } from "../lib/composerTriggers";
  import type { Page, SkillPackage } from "../lib/types";

  type RevisionDetailResponse = {
    skill_packages?: Record<string, SkillPackage>;
  };

  type FileHit = {
    resource_id: string;
    resource_name: string;
    rel_path: string;
    full_path: string;
    is_dir: boolean;
  };

  type PickerOption =
    | { kind: "file"; id: string; label: string; sub: string; insert: string; isDir: boolean; disabled?: false }
    | { kind: "skill"; id: string; label: string; sub: string; insert: string; bound?: boolean; disabled?: boolean };

  let {
    projectId,
    issueId = "",
    agentRevisionId = "",
    skillsUnsupported = false,
    trigger,
    onSelect,
    onClose
  }: {
    projectId: string;
    issueId?: string;
    agentRevisionId?: string;
    skillsUnsupported?: boolean;
    trigger: ComposerTriggerMatch | null;
    onSelect: (replacement: string) => void;
    onClose?: () => void;
  } = $props();

  let activeIndex = $state(0);
  let listEl = $state<HTMLDivElement | null>(null);
  let pointerHandled = false;
  let pointerResetTimer: ReturnType<typeof setTimeout> | undefined;
  let fileHits = $state<FileHit[]>([]);
  let skills = $state<SkillPackage[]>([]);
  let skillsLoaded = $state(false);
  let skillsFlight: Promise<void> | null = null;
  let boundPackageIds = $state<Set<string> | null>(null);
  let loadedRevisionId = $state("");
  let loadingRevisionId = "";
  let loadGeneration = 0;
  let loading = $state(false);

  onDestroy(() => {
    clearTimeout(pointerResetTimer);
  });

  $effect(() => {
    if (!trigger || trigger.kind !== "skill") return;
    if (!agentRevisionId) {
      boundPackageIds = null;
      loadedRevisionId = "";
      loadingRevisionId = "";
      return;
    }
    if (loadedRevisionId === agentRevisionId || loadingRevisionId === agentRevisionId) return;
    const rev = agentRevisionId;
    loadingRevisionId = rev;
    api<RevisionDetailResponse>(`/agent-revisions/${encodeURIComponent(rev)}`)
      .then((res) => {
        if (agentRevisionId !== rev) return;
        const pkgs = Object.values(res.skill_packages ?? {});
        boundPackageIds = new Set(pkgs.map((p) => p.id));
        loadedRevisionId = rev;
      })
      .catch(() => {
        if (agentRevisionId === rev) {
          boundPackageIds = null;
          loadedRevisionId = rev;
        }
      })
      .finally(() => {
        if (loadingRevisionId === rev) loadingRevisionId = "";
      });
  });

  $effect(() => {
    const gen = ++loadGeneration;
    if (!trigger) {
      activeIndex = 0;
      loading = false;
      return;
    }
    activeIndex = 0;
    if (trigger.kind === "skill") {
      if (skillsLoaded) {
        loading = false;
        return;
      }
      loading = true;
      if (!skillsFlight) {
        skillsFlight = api<Page<SkillPackage>>("/skill-packages")
          .then((page) => {
            skills = page.items ?? [];
            skillsLoaded = true;
          })
          .catch(() => {
            skills = [];
          })
          .finally(() => {
            skillsFlight = null;
          });
      }
      void skillsFlight.finally(() => {
        if (gen === loadGeneration) loading = false;
      });
      return;
    }

    if (!projectId) {
      fileHits = [];
      loading = false;
      return;
    }
    const q = trigger.query;
    const controller = new AbortController();
    loading = true;
    const timer = setTimeout(() => {
      const issueParam = issueId ? `&issue_id=${encodeURIComponent(issueId)}` : "";
      api<{ items: FileHit[] }>(
        `/projects/${encodeURIComponent(projectId)}/files/search?q=${encodeURIComponent(q)}${issueParam}`,
        { signal: controller.signal }
      )
        .then((res) => {
          if (!controller.signal.aborted && gen === loadGeneration) fileHits = res.items ?? [];
        })
        .catch(() => {
          if (!controller.signal.aborted && gen === loadGeneration) fileHits = [];
        })
        .finally(() => {
          if (!controller.signal.aborted && gen === loadGeneration) loading = false;
        });
    }, 90);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  });

  const options = $derived.by<PickerOption[]>(() => {
    if (!trigger) return [];
    if (trigger.kind === "file") {
      const filesOnly = fileHits.filter((h) => !h.is_dir);
      const uniqueResources = new Set(filesOnly.map((h) => h.resource_id)).size;
      return filesOnly.map((hit) => {
        const cleanRef =
          uniqueResources > 1 && hit.resource_name
            ? `${hit.resource_name}/${hit.rel_path}`
            : hit.rel_path;
        return {
          kind: "file" as const,
          id: `${hit.resource_id}:${hit.rel_path}`,
          label: hit.rel_path,
          sub: hit.resource_name,
          insert: `\`${cleanRef}\``,
          isDir: false
        };
      });
    }
    if (skillsUnsupported) return [];
    const q = trigger.query.toLowerCase();
    const filtered = skills.filter(
      (s) =>
        !q ||
        s.slug.toLowerCase().includes(q) ||
        s.name.toLowerCase().includes(q) ||
        (s.description ?? "").toLowerCase().includes(q)
    );
    const hasAgentBinding = boundPackageIds !== null;
    const sorted = hasAgentBinding
      ? [...filtered].sort((a, b) => Number(boundPackageIds!.has(b.id)) - Number(boundPackageIds!.has(a.id)))
      : filtered;
    return sorted.slice(0, 20).map((s) => {
      const isBound = hasAgentBinding ? boundPackageIds!.has(s.id) : undefined;
      return {
        kind: "skill" as const,
        id: s.id,
        label: `/${s.slug}`,
        sub: s.name + (s.description ? ` · ${s.description}` : ""),
        insert: `/${s.slug}`,
        bound: isBound,
        disabled: hasAgentBinding && !isBound
      };
    });
  });

  const selectableIndices = $derived(
    options.map((opt, idx) => (opt.disabled ? -1 : idx)).filter((idx) => idx >= 0)
  );

  $effect(() => {
    if (selectableIndices.length === 0) {
      activeIndex = -1;
    } else if (!selectableIndices.includes(activeIndex)) {
      activeIndex = selectableIndices[0];
    }
  });

  function scrollActiveIntoView(index: number) {
    void tick().then(() => {
      const el = listEl?.querySelector<HTMLElement>(`[data-picker-index="${index}"]`);
      el?.scrollIntoView?.({ block: "nearest" });
    });
  }

  $effect(() => {
    if (!trigger || typeof window === "undefined") return;
    const handlePointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null;
      if (target && listEl?.contains(target)) return;
      onClose?.();
    };
    window.addEventListener("pointerdown", handlePointerDown, true);
    return () => window.removeEventListener("pointerdown", handlePointerDown, true);
  });

  export function handleKeyDown(event: KeyboardEvent): boolean {
    if (!trigger || selectableIndices.length === 0) {
      if (trigger && event.key === "Escape") {
        event.preventDefault();
        event.stopPropagation();
        onClose?.();
        return true;
      }
      return false;
    }
    const pos = Math.max(0, selectableIndices.indexOf(activeIndex));
    if (event.key === "ArrowDown") {
      event.preventDefault();
      activeIndex = selectableIndices[(pos + 1) % selectableIndices.length];
      scrollActiveIntoView(activeIndex);
      return true;
    }
    if (event.key === "ArrowUp") {
      event.preventDefault();
      activeIndex = selectableIndices[(pos - 1 + selectableIndices.length) % selectableIndices.length];
      scrollActiveIntoView(activeIndex);
      return true;
    }
    if (event.key === "Enter" || event.key === "Tab") {
      event.preventDefault();
      const targetIdx = selectableIndices.includes(activeIndex) ? activeIndex : selectableIndices[0];
      const chosen = options[targetIdx];
      if (chosen && !chosen.disabled) onSelect(chosen.insert);
      return true;
    }
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      onClose?.();
      return true;
    }
    return false;
  }
</script>

{#if trigger}
  <div
    bind:this={listEl}
    role="listbox"
    aria-label={trigger.kind === "file" ? t("composerTools.filePickerTitle") : t("composerTools.skillPickerTitle")}
    class="absolute bottom-full left-0 z-40 mb-1.5 max-h-60 w-full max-w-[440px] overflow-auto rounded-lg border border-border bg-surface p-1 shadow-xl"
  >
    <div class="flex items-center justify-between gap-2 px-2 py-1 text-2xs font-medium text-text-muted">
      <span>{trigger.kind === "file" ? t("composerTools.filePickerTitle") : t("composerTools.skillPickerTitle")}</span>
      {#if loading}
        <LoaderCircle size={12} class="shrink-0 animate-spin text-accent" aria-hidden="true" />
      {/if}
    </div>
    {#if trigger.kind === "skill" && skillsUnsupported}
      <div class="px-2.5 py-2 text-xs text-warning">{t("composerTools.agentSkillsUnsupported")}</div>
    {:else if loading && options.length === 0}
      <div class="px-2.5 py-2 text-xs text-text-muted">{t("common.loading")}</div>
    {:else if options.length === 0}
      <div class="px-2.5 py-2 text-xs text-text-muted">
        {trigger.kind === "file" ? t("composerTools.noMatchingFiles") : t("composerTools.noMatchingSkills")}
      </div>
    {:else}
      {#each options as option, idx (option.id)}
        {@const isActive = !option.disabled && idx === activeIndex}
        <button
          type="button"
          role="option"
          data-picker-index={idx}
          disabled={option.disabled}
          aria-disabled={option.disabled}
          aria-selected={isActive}
          title={option.kind === "skill" && option.disabled
            ? `${t("composerTools.skillNotBoundBadge")} · ${t("controls.openAgentPage")}`
            : undefined}
          class="flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-xs transition {option.disabled ? 'cursor-not-allowed opacity-50' : isActive ? 'bg-accent-subtle text-text' : 'text-text-secondary hover:bg-subtle'}"
          onmouseenter={() => {
            if (!option.disabled) activeIndex = idx;
          }}
          onmousedown={(e) => {
            e.preventDefault();
            if (!option.disabled) {
              pointerHandled = true;
              clearTimeout(pointerResetTimer);
              pointerResetTimer = setTimeout(() => {
                pointerHandled = false;
              }, 400);
              onSelect(option.insert);
            }
          }}
          onclick={() => {
            if (pointerHandled) {
              pointerHandled = false;
              clearTimeout(pointerResetTimer);
              return;
            }
            if (!option.disabled) onSelect(option.insert);
          }}
        >
          {#if option.kind === "file"}
            {#if option.isDir}
              <Folder size={13} class="shrink-0 text-accent" />
            {:else}
              <FileCode size={13} class="shrink-0 text-text-muted" />
            {/if}
          {:else}
            <Sparkles size={13} class="shrink-0 {option.disabled ? 'text-text-muted' : 'text-accent'}" />
          {/if}
          <span class="min-w-0 flex-1 truncate font-mono text-2xs text-text">{option.label}</span>
          {#if option.kind === "skill" && option.bound !== undefined}
            <span class="shrink-0 rounded px-1.5 py-0.5 text-[10px] {option.bound ? 'bg-accent-subtle text-accent' : 'bg-subtle text-text-muted'}">
              {option.bound ? t("composerTools.skillBoundBadge") : t("composerTools.skillNotBoundBadge")}
            </span>
          {:else}
            <span class="max-w-[160px] shrink-0 truncate text-2xs text-text-muted">{option.sub}</span>
          {/if}
        </button>
      {/each}
    {/if}
    <div class="mt-1 flex items-center justify-end border-t border-border px-2 py-1 text-[10px] text-text-muted">
      <span>↑↓ · Enter · Esc</span>
    </div>
  </div>
{/if}
