<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import {
    ArrowUp,
    ArrowUpDown,
    Check,
    Copy,
    File,
    FileAudio,
    FileCode,
    FileImage,
    FileText,
    FileVideo,
    Folder,
    RefreshCw
  } from "lucide-svelte";
  import { onDestroy } from "svelte";
  import Modal from "../ui/Modal.svelte";
  import { Button, Input } from "../ui";
  import { api, apiBaseURL } from "../lib/api";
  import { t } from "../lib/i18n.svelte";
  import { toastSuccess } from "../lib/toast.svelte";
  import FilePreviewModal from "./FilePreviewModal.svelte";
  import type { ResourceFileEntry, ResourceFileTree } from "../lib/types";

  let {
    open = false,
    projectId = "",
    resourceId = "",
    resourceName = "",
    onClose
  }: {
    open: boolean;
    projectId: string;
    resourceId: string;
    resourceName: string;
    onClose: () => void;
  } = $props();

  let currentPath = $state("");
  let filterText = $state("");
  let sortBy = $state<"name" | "size">("name");
  let previewEntry = $state<ResourceFileEntry | null>(null);
  let copiedPath = $state("");
  let copiedTimer: ReturnType<typeof setTimeout> | undefined;

  onDestroy(() => {
    if (copiedTimer) clearTimeout(copiedTimer);
  });

  $effect(() => {
    if (open) {
      currentPath = "";
      filterText = "";
      sortBy = "name";
      previewEntry = null;
      copiedPath = "";
    }
  });

  const treeQuery = createQuery<ResourceFileTree>(() => ({
    queryKey: ["resource-file-tree", projectId, resourceId, currentPath],
    enabled: open && Boolean(projectId && resourceId),
    queryFn: () => {
      const qs = currentPath ? `?path=${encodeURIComponent(currentPath)}` : "";
      return api<ResourceFileTree>(
        `/projects/${encodeURIComponent(projectId)}/resources/${encodeURIComponent(resourceId)}/files/tree${qs}`
      );
    }
  }));

  const allEntries = $derived(treeQuery.data?.entries ?? []);

  const filteredEntries = $derived.by(() => {
    const q = filterText.trim().toLowerCase();
    const matched = q ? allEntries.filter((item) => item.name.toLowerCase().includes(q)) : allEntries;
    return [...matched].sort((a, b) => {
      if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1;
      if (sortBy === "size" && !a.is_dir && !b.is_dir) {
        if (b.size !== a.size) return b.size - a.size;
      }
      return a.name.localeCompare(b.name);
    });
  });

  const previewableFiles = $derived(filteredEntries.filter((item) => !item.is_dir));
  const previewIndex = $derived(
    previewEntry ? previewableFiles.findIndex((item) => item.path === previewEntry!.path) : -1
  );
  const previewPositionLabel = $derived(
    previewIndex >= 0 && previewableFiles.length > 1 ? `${previewIndex + 1} / ${previewableFiles.length}` : ""
  );

  const breadcrumbs = $derived(currentPath ? currentPath.split("/") : []);

  function navigateToPath(nextPath: string) {
    currentPath = nextPath;
    filterText = "";
  }

  function goUp() {
    if (!currentPath) return;
    const parts = currentPath.split("/");
    parts.pop();
    navigateToPath(parts.join("/"));
  }

  async function copyRelativePath(entry: ResourceFileEntry) {
    try {
      await navigator.clipboard.writeText(entry.path);
      copiedPath = entry.path;
      if (copiedTimer) clearTimeout(copiedTimer);
      copiedTimer = setTimeout(() => { copiedPath = ""; }, 1800);
      toastSuccess(t("common.copied"));
    } catch {
      // Ignore clipboard failures in restricted contexts.
    }
  }

  function formatSize(bytes: number): string {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
    return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
  }

  function fileContentUrl(entry: ResourceFileEntry, download = false): string {
    const base = `${apiBaseURL}/projects/${encodeURIComponent(projectId)}/resources/${encodeURIComponent(resourceId)}/files/content`;
    const params = new URLSearchParams({ path: entry.path });
    if (download) params.set("download", "1");
    return `${base}?${params.toString()}`;
  }
</script>

{#if open}
  <Modal title={resourceName || t("fileBrowser.browseTitle")} {onClose} maxWidth={860} centered>
    <div class="grid gap-3">
      <div class="flex flex-wrap items-center gap-2">
        <Button type="button" controlSize="sm" disabled={!currentPath} onclick={goUp}>
          <ArrowUp size={13} /> {t("fileBrowser.up")}
        </Button>
        <div class="flex min-w-0 flex-1 flex-wrap items-center gap-1 text-xs text-muted">
          <button
            type="button"
            class="cursor-pointer rounded px-1.5 py-0.5 hover:bg-subtle hover:text-text"
            onclick={() => navigateToPath("")}
          >/</button>
          {#each breadcrumbs as segment, idx}
            <span>/</span>
            <button
              type="button"
              class="cursor-pointer rounded px-1.5 py-0.5 hover:bg-subtle hover:text-text"
              onclick={() => navigateToPath(breadcrumbs.slice(0, idx + 1).join("/"))}
            >{segment}</button>
          {/each}
        </div>
        <Button
          type="button"
          controlSize="sm"
          onclick={() => (sortBy = sortBy === "name" ? "size" : "name")}
          aria-pressed={sortBy === "size"}
        >
          <ArrowUpDown size={13} /> {sortBy === "name" ? t("resources.name") : "Size"}
        </Button>
        <Button
          type="button"
          controlSize="sm"
          icon
          aria-label={t("changes.refresh")}
          title={t("changes.refresh")}
          disabled={treeQuery.isFetching}
          onclick={() => { void treeQuery.refetch(); }}
        >
          <RefreshCw size={13} class={treeQuery.isFetching ? "animate-spin" : ""} />
        </Button>
        <Input
          bind:value={filterText}
          placeholder={t("fileBrowser.filterPlaceholder")}
          aria-label={t("fileBrowser.filterAria")}
          class="w-[180px]"
        />
      </div>

      <div class="max-h-[62vh] overflow-auto rounded-lg border border-border">
        {#if treeQuery.isLoading}
          <p class="py-8 text-center text-sm text-muted">{t("fileBrowser.loadingDir")}</p>
        {:else if treeQuery.isError}
          <p role="alert" class="py-8 text-center text-sm text-warning">
            {treeQuery.error instanceof Error ? treeQuery.error.message : t("fileBrowser.listFailed")}
          </p>
        {:else if allEntries.length === 0}
          <p class="py-8 text-center text-sm text-muted">{t("fileBrowser.emptyDir")}</p>
        {:else if filteredEntries.length === 0}
          <div class="grid place-items-center gap-2 py-8 text-center">
            <p class="m-0 text-sm text-muted">{t("search.noResults")}</p>
            <Button type="button" controlSize="sm" onclick={() => (filterText = "")}>
              {t("work.reset")}
            </Button>
          </div>
        {:else}
          <ul class="divide-y divide-border">
            {#each filteredEntries as entry (entry.path)}
              <li class="flex items-center gap-1 pr-2 transition hover:bg-subtle">
                <button
                  type="button"
                  class="flex min-w-0 flex-1 cursor-pointer items-center justify-between gap-3 border-0 bg-transparent px-3.5 py-2 text-left text-sm"
                  onclick={() => {
                    if (entry.is_dir) {
                      navigateToPath(entry.path);
                    } else {
                      previewEntry = entry;
                    }
                  }}
                >
                  <span class="flex min-w-0 items-center gap-2.5">
                    {#if entry.is_dir}
                      <Folder size={15} class="shrink-0 text-accent" />
                    {:else if entry.preview_kind === "image"}
                      <FileImage size={15} class="shrink-0 text-success" />
                    {:else if entry.preview_kind === "video"}
                      <FileVideo size={15} class="shrink-0 text-accent" />
                    {:else if entry.preview_kind === "audio"}
                      <FileAudio size={15} class="shrink-0 text-accent" />
                    {:else if entry.preview_kind === "code"}
                      <FileCode size={15} class="shrink-0 text-text-secondary" />
                    {:else if entry.preview_kind === "text" || entry.preview_kind === "pdf"}
                      <FileText size={15} class="shrink-0 text-text-secondary" />
                    {:else}
                      <File size={15} class="shrink-0 text-muted" />
                    {/if}
                    <span class="truncate text-text">{entry.name}</span>
                  </span>
                  <span class="shrink-0 font-mono text-2xs text-muted">
                    {entry.is_dir ? t("fileBrowser.dirBadge") : formatSize(entry.size)}
                  </span>
                </button>
                <Button
                  type="button"
                  controlSize="sm"
                  variant="ghost"
                  icon
                  class="shrink-0"
                  title={copiedPath === entry.path ? t("fileBrowser.copied") : `${t("fileBrowser.copy")} · ${t("resources.path")}`}
                  aria-label={copiedPath === entry.path ? t("fileBrowser.copied") : `${t("fileBrowser.copy")} · ${entry.path}`}
                  onclick={() => { void copyRelativePath(entry); }}
                >
                  {#if copiedPath === entry.path}<Check size={12} class="text-success" />{:else}<Copy size={12} />{/if}
                </Button>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    </div>
  </Modal>
{/if}

{#if previewEntry}
  <FilePreviewModal
    open={true}
    title={previewEntry.name}
    contentUrl={fileContentUrl(previewEntry, false)}
    downloadUrl={fileContentUrl(previewEntry, true)}
    mimeType={previewEntry.mime_type ?? ""}
    previewKind={previewEntry.preview_kind ?? "binary"}
    size={previewEntry.size}
    positionLabel={previewPositionLabel}
    onPrev={previewIndex > 0 ? () => (previewEntry = previewableFiles[previewIndex - 1]) : undefined}
    onNext={previewIndex >= 0 && previewIndex < previewableFiles.length - 1 ? () => (previewEntry = previewableFiles[previewIndex + 1]) : undefined}
    onClose={() => (previewEntry = null)}
  />
{/if}
