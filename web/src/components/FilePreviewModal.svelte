<script lang="ts">
  import {
    ChevronLeft, ChevronRight, Copy, Download, RotateCcw, Search, WrapText, ZoomIn, ZoomOut
  } from "lucide-svelte";
  import { t } from "../lib/i18n.svelte";
  import Modal from "../ui/Modal.svelte";
  import { Button, Input } from "../ui";
  import { getActiveRelay, restoreRelaySessionIfPossible, wasRelayMode } from "../lib/relay";
  import type { ResourcePreviewKind } from "../lib/types";

  let {
    open = false,
    title = "",
    contentUrl = "",
    downloadUrl = "",
    mimeType = "",
    previewKind = "binary",
    size,
    positionLabel = "",
    onPrev,
    onNext,
    onClose
  }: {
    open: boolean;
    title: string;
    contentUrl: string;
    downloadUrl?: string;
    mimeType?: string;
    previewKind: ResourcePreviewKind;
    size?: number;
    positionLabel?: string;
    onPrev?: () => void;
    onNext?: () => void;
    onClose: () => void;
  } = $props();

  let zoom = $state(1);
  let imgEl = $state<HTMLImageElement | null>(null);
  let viewportEl = $state<HTMLDivElement | null>(null);
  let baseImgSize = $state<{ w: number; h: number } | null>(null);
  let dragging = $state(false);
  let dragOrigin = { x: 0, y: 0, scrollLeft: 0, scrollTop: 0 };
  let loading = $state(false);
  let downloading = $state(false);
  let mediaError = $state(false);
  let loadError = $state("");
  let textContent = $state("");
  let textTruncated = $state(false);
  let mediaSrc = $state("");
  let copied = $state(false);
  let wrapLines = $state(false);
  let findQuery = $state("");

  const MAX_TEXT_PREVIEW_BYTES = 1024 * 1024;
  const TEXT_PREVIEW_RANGE_HEADER = `bytes=0-${MAX_TEXT_PREVIEW_BYTES}`;

  async function resolveRelay() {
    const active = getActiveRelay();
    if (active) return active;
    if (wasRelayMode()) {
      const restored = await restoreRelaySessionIfPossible();
      return restored ? getActiveRelay() : null;
    }
    return null;
  }

  function hasTruncatedContentRange(contentRange: string | null | undefined): boolean {
    if (!contentRange) return false;
    const match = /bytes\s+\d+-\d+\/(\d+)/i.exec(contentRange);
    return Boolean(match && Number(match[1]) > MAX_TEXT_PREVIEW_BYTES);
  }

  function captureBaseImageSize() {
    if (!imgEl || zoom !== 1) return;
    const w = imgEl.offsetWidth || imgEl.naturalWidth;
    const h = imgEl.offsetHeight || imgEl.naturalHeight;
    if (w > 0 && h > 0) baseImgSize = { w, h };
  }

  function setZoom(next: number) {
    const clamped = Math.max(0.25, Math.min(4, +next.toFixed(2)));
    if (zoom === 1 && clamped !== 1 && !baseImgSize) {
      captureBaseImageSize();
    }
    zoom = clamped;
    if (clamped <= 1) dragging = false;
  }

  function toggleDoubleClickZoom() {
    setZoom(zoom === 1 ? 2 : 1);
  }

  function handleImageWheel(event: WheelEvent) {
    if (!event.ctrlKey && !event.metaKey) return;
    event.preventDefault();
    const step = event.deltaY < 0 ? 0.25 : -0.25;
    setZoom(zoom + step);
  }

  function handlePointerDown(event: PointerEvent) {
    if (zoom <= 1 || !viewportEl || event.button !== 0) return;
    dragging = true;
    dragOrigin = {
      x: event.clientX,
      y: event.clientY,
      scrollLeft: viewportEl.scrollLeft,
      scrollTop: viewportEl.scrollTop
    };
    viewportEl.setPointerCapture?.(event.pointerId);
  }

  function handlePointerMove(event: PointerEvent) {
    if (!dragging || !viewportEl) return;
    viewportEl.scrollLeft = dragOrigin.scrollLeft - (event.clientX - dragOrigin.x);
    viewportEl.scrollTop = dragOrigin.scrollTop - (event.clientY - dragOrigin.y);
  }

  function handlePointerUp(event: PointerEvent) {
    if (!dragging) return;
    dragging = false;
    viewportEl?.releasePointerCapture?.(event.pointerId);
  }

  $effect(() => {
    if (!open || typeof window === "undefined") return;
    const handleKeydown = (event: KeyboardEvent) => {
      const target = event.target as HTMLElement | null;
      const inEditable = Boolean(
        target && (target.tagName === "INPUT" || target.tagName === "TEXTAREA" || target.isContentEditable)
      );
      if (inEditable) return;
      if (event.key === "ArrowLeft" && onPrev) {
        event.preventDefault();
        onPrev();
        return;
      }
      if (event.key === "ArrowRight" && onNext) {
        event.preventDefault();
        onNext();
        return;
      }
      if (previewKind === "image" && !event.altKey) {
        if (event.key === "+" || event.key === "=") {
          event.preventDefault();
          setZoom(zoom + 0.25);
        } else if (event.key === "-") {
          event.preventDefault();
          setZoom(zoom - 0.25);
        } else if (event.key === "0") {
          event.preventDefault();
          setZoom(1);
        }
      }
    };
    window.addEventListener("keydown", handleKeydown);
    return () => window.removeEventListener("keydown", handleKeydown);
  });

  $effect(() => {
    if (!open || !contentUrl) return;
    zoom = 1;
    baseImgSize = null;
    dragging = false;
    mediaError = false;
    loadError = "";
    textContent = "";
    textTruncated = false;
    copied = false;
    findQuery = "";

    let revokedUrl = "";
    let cancelled = false;
    const controller = new AbortController();
    const needsText = previewKind === "code" || previewKind === "text";

    async function load() {
      loading = true;
      try {
        const relay = await resolveRelay();
        if (cancelled || controller.signal.aborted) return;
        const isInlineUrl = contentUrl.startsWith("data:") || contentUrl.startsWith("blob:");
        if (!relay && wasRelayMode() && !isInlineUrl) {
          throw new Error("E2E relay disconnected");
        }
        if (needsText) {
          let bytes: Uint8Array;
          let contentRange: string | null | undefined;
          const useRange = !isInlineUrl && size !== 0;
          if (relay && !isInlineUrl) {
            const res = await relay.request("GET", contentUrl, {
              headers: useRange ? { Range: TEXT_PREVIEW_RANGE_HEADER } : undefined,
              signal: controller.signal
            });
            if (res.status === 416) {
              contentRange = null;
              bytes = new Uint8Array(0);
            } else {
              if (res.status >= 400) throw new Error(`HTTP ${res.status}`);
              contentRange = res.headers["Content-Range"] ?? res.headers["content-range"];
              bytes = res.body;
            }
          } else {
            const res = await fetch(contentUrl, {
              credentials: "include",
              headers: useRange ? { Range: TEXT_PREVIEW_RANGE_HEADER } : undefined,
              signal: controller.signal
            });
            if (res.status === 416) {
              contentRange = null;
              bytes = new Uint8Array(0);
            } else {
              if (!res.ok) throw new Error(`HTTP ${res.status}`);
              contentRange = res.headers.get("Content-Range");
              bytes = new Uint8Array(await res.arrayBuffer());
            }
          }
          if (cancelled || controller.signal.aborted) return;
          if (hasTruncatedContentRange(contentRange)) {
            textTruncated = true;
          }
          if (bytes.byteLength > MAX_TEXT_PREVIEW_BYTES) {
            textTruncated = true;
            bytes = bytes.slice(0, MAX_TEXT_PREVIEW_BYTES);
          }
          textContent = new TextDecoder("utf-8", { fatal: false }).decode(bytes);
        } else if (previewKind !== "binary") {
          if (relay && !isInlineUrl) {
            const res = await relay.requestBinary(contentUrl, { signal: controller.signal });
            if (cancelled || controller.signal.aborted) return;
            if (res.status >= 400) throw new Error(`HTTP ${res.status}`);
            const copy = new Uint8Array(res.body.byteLength);
            copy.set(res.body);
            const blob = new Blob([copy.buffer], { type: mimeType || "application/octet-stream" });
            revokedUrl = URL.createObjectURL(blob);
            mediaSrc = revokedUrl;
          } else {
            mediaSrc = contentUrl;
          }
        }
      } catch (err) {
        if (!cancelled && !controller.signal.aborted) {
          loadError = err instanceof Error ? err.message : String(err);
        }
      } finally {
        if (!cancelled && !controller.signal.aborted) loading = false;
      }
    }

    void load();

    return () => {
      cancelled = true;
      controller.abort();
      if (revokedUrl) URL.revokeObjectURL(revokedUrl);
      mediaSrc = "";
    };
  });

  async function triggerDownload() {
    const target = downloadUrl || contentUrl;
    if (!target || downloading) return;
    downloading = true;
    try {
      const isInlineUrl = target.startsWith("data:") || target.startsWith("blob:");
      const relay = await resolveRelay();
      if (!relay && wasRelayMode() && !isInlineUrl) {
        loadError = "E2E relay disconnected";
        return;
      }
      if (relay && !isInlineUrl) {
        const res = await relay.requestBinary(target);
        if (res.status >= 400) {
          loadError = `HTTP ${res.status}`;
          return;
        }
        const copy = new Uint8Array(res.body.byteLength);
        copy.set(res.body);
        const blob = new Blob([copy.buffer], { type: mimeType || "application/octet-stream" });
        const objUrl = URL.createObjectURL(blob);
        const a = document.createElement("a");
        a.href = objUrl;
        a.download = title || "download";
        a.click();
        setTimeout(() => URL.revokeObjectURL(objUrl), 5_000);
        return;
      }
      const a = document.createElement("a");
      a.href = target;
      a.download = title || "download";
      a.click();
    } catch (err) {
      loadError = err instanceof Error ? err.message : String(err);
    } finally {
      downloading = false;
    }
  }

  async function copyCode() {
    try {
      await navigator.clipboard.writeText(textContent);
      copied = true;
      setTimeout(() => (copied = false), 1500);
    } catch {
      // Ignore clipboard failures in restricted contexts.
    }
  }

  const lines = $derived(textContent ? textContent.split("\n") : []);
  const normalizedFind = $derived(findQuery.trim().toLowerCase());
  const visibleLines = $derived.by(() => {
    if (!normalizedFind) {
      return lines.map((text, idx) => ({ num: idx + 1, text }));
    }
    const matched: Array<{ num: number; text: string }> = [];
    for (let idx = 0; idx < lines.length; idx++) {
      if (lines[idx].toLowerCase().includes(normalizedFind)) {
        matched.push({ num: idx + 1, text: lines[idx] });
      }
    }
    return matched;
  });
</script>

{#if open}
  <Modal {title} {onClose} maxWidth={960} centered>
    <div class="grid gap-3">
      <div class="flex flex-wrap items-center justify-between gap-2 border-b border-border pb-2.5 text-xs text-muted">
        <div class="flex min-w-0 items-center gap-2">
          {#if onPrev || onNext}
            <div class="flex shrink-0 items-center gap-1">
              <Button icon type="button" controlSize="sm" disabled={!onPrev} aria-label="Previous" title="←" onclick={() => onPrev?.()}>
                <ChevronLeft size={14} aria-hidden="true" />
              </Button>
              {#if positionLabel}
                <span class="px-1 font-mono text-2xs tabular-nums text-secondary">{positionLabel}</span>
              {/if}
              <Button icon type="button" controlSize="sm" disabled={!onNext} aria-label="Next" title="→" onclick={() => onNext?.()}>
                <ChevronRight size={14} aria-hidden="true" />
              </Button>
            </div>
          {/if}
          <span class="truncate font-mono">{mimeType || previewKind}</span>
          {#if (previewKind === "code" || previewKind === "text") && lines.length > 0}
            <span class="shrink-0 rounded bg-surface-subtle px-1.5 py-0.5 font-mono text-2xs tabular-nums text-secondary">
              {normalizedFind ? `${visibleLines.length} / ${lines.length}` : `${lines.length}`} L
            </span>
          {/if}
        </div>
        <div class="flex flex-wrap items-center gap-1.5">
          {#if previewKind === "image"}
            <Button icon type="button" controlSize="sm" aria-label={t("conversations.zoomOut")} title="-" onclick={() => setZoom(zoom - 0.25)}>
              <ZoomOut size={13} />
            </Button>
            <span class="min-w-[44px] text-center font-mono text-text">{Math.round(zoom * 100)}%</span>
            <Button icon type="button" controlSize="sm" aria-label={t("conversations.zoomIn")} title="+" onclick={() => setZoom(zoom + 0.25)}>
              <ZoomIn size={13} />
            </Button>
            <Button icon type="button" controlSize="sm" aria-label={t("conversations.resetView")} title="0" onclick={() => setZoom(1)}>
              <RotateCcw size={13} />
            </Button>
          {/if}
          {#if (previewKind === "code" || previewKind === "text") && textContent}
            <Button
              type="button"
              controlSize="sm"
              variant={wrapLines ? "primary" : "secondary"}
              aria-pressed={wrapLines}
              onclick={() => (wrapLines = !wrapLines)}
            >
              <WrapText size={13} aria-hidden="true" /> {wrapLines ? "Wrap" : "No-wrap"}
            </Button>
            <Button type="button" controlSize="sm" onclick={copyCode}>
              <Copy size={13} /> {copied ? t("fileBrowser.copied") : t("fileBrowser.copy")}
            </Button>
          {/if}
          <Button type="button" controlSize="sm" loading={downloading} onclick={triggerDownload}>
            <Download size={13} /> {t("fileBrowser.download")}
          </Button>
        </div>
      </div>

      {#if loading}
        <p class="py-10 text-center text-sm text-muted">{t("fileBrowser.loadingPreview")}</p>
      {:else if loadError}
        <p role="alert" class="py-8 text-center text-sm text-warning">{t("fileBrowser.previewFailed", { error: loadError })}</p>
      {:else if previewKind === "image" && mediaSrc}
        <!-- svelte-ignore a11y_no_static_element_interactions -->
        <div
          bind:this={viewportEl}
          class="flex max-h-[70vh] overflow-auto rounded-lg border border-border bg-canvas p-4 {zoom <= 1
            ? 'items-center justify-center'
            : dragging
              ? 'cursor-grabbing select-none'
              : 'cursor-grab'}"
          data-image-zoom-viewport
          onwheel={handleImageWheel}
          ondblclick={toggleDoubleClickZoom}
          onpointerdown={handlePointerDown}
          onpointermove={handlePointerMove}
          onpointerup={handlePointerUp}
          onpointercancel={handlePointerUp}
        >
          <div
            class="m-auto shrink-0"
            style={zoom !== 1 && baseImgSize
              ? `width:${Math.round(baseImgSize.w * zoom)}px;height:${Math.round(baseImgSize.h * zoom)}px;`
              : undefined}
          >
            <img
              bind:this={imgEl}
              src={mediaSrc}
              alt={title}
              draggable="false"
              onload={captureBaseImageSize}
              style={zoom !== 1 && baseImgSize
                ? `width:${baseImgSize.w}px;height:${baseImgSize.h}px;transform:scale(${zoom});transform-origin:top left;`
                : `transform:scale(${zoom});transform-origin:${zoom > 1 ? "top left" : "center center"};`}
              class="block {zoom !== 1 && baseImgSize ? 'max-w-none' : 'max-h-[64vh] max-w-full'} rounded object-contain transition-transform"
            />
          </div>
        </div>
      {:else if previewKind === "video" && mediaSrc}
        {#if mediaError}
          <div class="grid place-items-center gap-3 rounded-lg border border-border bg-surface-subtle py-10 text-center text-sm text-muted">
            <p>{t("fileBrowser.previewFailed", { error: mimeType || "video" })}</p>
            <Button type="button" controlSize="sm" loading={downloading} onclick={triggerDownload}>
              <Download size={13} /> {t("fileBrowser.downloadNamed", { name: title })}
            </Button>
          </div>
        {:else}
          <div class="flex items-center justify-center rounded-lg border border-border bg-black p-2">
            <!-- svelte-ignore a11y_media_has_caption -->
            <video src={mediaSrc} controls playsinline onerror={() => (mediaError = true)} class="max-h-[68vh] w-full rounded"></video>
          </div>
        {/if}
      {:else if previewKind === "audio" && mediaSrc}
        {#if mediaError}
          <div class="grid place-items-center gap-3 rounded-lg border border-border bg-surface-subtle py-10 text-center text-sm text-muted">
            <p>{t("fileBrowser.previewFailed", { error: mimeType || "audio" })}</p>
            <Button type="button" controlSize="sm" loading={downloading} onclick={triggerDownload}>
              <Download size={13} /> {t("fileBrowser.downloadNamed", { name: title })}
            </Button>
          </div>
        {:else}
          <div class="rounded-lg border border-border bg-subtle p-6">
            <audio src={mediaSrc} controls onerror={() => (mediaError = true)} class="w-full"></audio>
          </div>
        {/if}
      {:else if previewKind === "pdf" && mediaSrc}
        <div class="grid gap-2">
          <iframe
            src={mediaSrc}
            {title}
            class="h-[66vh] w-full rounded-lg border border-border bg-white"
          ></iframe>
          <div class="flex flex-wrap items-center justify-between gap-2 text-2xs text-muted">
            <span>{t("fileBrowser.binaryUnavailable")}</span>
            <Button type="button" controlSize="sm" loading={downloading} onclick={triggerDownload}>
              <Download size={12} /> {t("fileBrowser.downloadNamed", { name: title })}
            </Button>
          </div>
        </div>
      {:else if previewKind === "code" || previewKind === "text"}
        {#if textTruncated}
          <p class="text-2xs text-warning">{t("fileBrowser.truncatedNotice")}</p>
        {/if}
        {#if textContent}
          <div class="relative flex items-center">
            <Search size={13} class="pointer-events-none absolute left-2.5 text-muted" aria-hidden="true" />
            <Input
              bind:value={findQuery}
              controlSize="sm"
              type="search"
              class="pl-8 font-mono text-xs"
              placeholder={t("search.placeholder")}
              aria-label={t("search.inputLabel")}
            />
          </div>
        {/if}
        <div class="max-h-[66vh] overflow-auto rounded-lg border border-border bg-canvas font-mono text-xs leading-5">
          {#if visibleLines.length === 0 && normalizedFind}
            <p class="py-8 text-center font-sans text-xs text-muted">{t("search.noResults")}</p>
          {:else}
            <table class="w-full border-collapse">
              <tbody>
                {#each visibleLines as line (line.num)}
                  <tr class="hover:bg-subtle/60">
                    <td class="w-12 select-none border-b-0 border-r border-border px-2.5 py-0.5 text-right text-muted">{line.num}</td>
                    <td class="{wrapLines ? 'whitespace-pre-wrap break-all' : 'whitespace-pre'} border-b-0 px-3 py-0.5 text-text">{line.text}</td>
                  </tr>
                {/each}
              </tbody>
            </table>
          {/if}
        </div>
      {:else}
        <div class="grid place-items-center gap-3 py-12 text-center text-sm text-muted">
          <p>{t("fileBrowser.binaryUnavailable")}</p>
          <Button type="button" loading={downloading} onclick={triggerDownload}>
            <Download size={14} /> {t("fileBrowser.downloadNamed", { name: title })}
          </Button>
        </div>
      {/if}
    </div>
  </Modal>
{/if}
