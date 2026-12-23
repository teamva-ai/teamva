<script lang="ts">
  import { Check, Copy, ExternalLink, ImageOff, WrapText } from "lucide-svelte";
  import { onDestroy } from "svelte";
  import { fromMarkdown } from "mdast-util-from-markdown";
  import { gfmFromMarkdown } from "mdast-util-gfm";
  import { gfm } from "micromark-extension-gfm";
  import { t } from "../lib/i18n.svelte";
  import {
    getActiveRelay,
    isRelayActive,
    restoreRelaySessionIfPossible,
    wasRelayMode
  } from "../lib/relay";
  import { navigate } from "../lib/router.svelte";
  import FilePreviewModal from "./FilePreviewModal.svelte";

  // 解析交给 micromark（CommonMark + GFM），渲染仍是逐节点生成 Svelte 元素，
  // 不使用 {@html}，因此任何正文都无法注入脚本或原始 HTML。
  interface MdNode {
    type: string;
    value?: string;
    children?: MdNode[];
    depth?: number;
    ordered?: boolean;
    start?: number | null;
    checked?: boolean | null;
    spread?: boolean;
    url?: string;
    alt?: string | null;
    align?: Array<"left" | "right" | "center" | null>;
    lang?: string | null;
    label?: string;
    identifier?: string;
  }

  let {
    text,
    compact = false,
    tone = "default",
    enableLinks = false
  }: {
    text: string;
    compact?: boolean;
    /** User bubbles stay dark in both modes; their content follows one foreground. */
    tone?: "default" | "inverse";
    enableLinks?: boolean;
  } = $props();

  const tree = $derived(
    fromMarkdown(text ?? "", {
      extensions: [gfm()],
      mdastExtensions: [gfmFromMarkdown()]
    }) as unknown as MdNode
  );

  let lightboxImage = $state<{ url: string; alt: string; mimeType: string } | null>(null);
  let copiedBlockKey = $state("");
  let wrappedBlocks = $state<Record<string, boolean>>({});
  let brokenImages = $state<Record<string, boolean>>({});
  let relayImageUrls = $state<Record<string, string>>({});
  const inFlightRelayImages = new Set<string>();
  const createdObjectUrls: string[] = [];
  let destroyed = false;

  onDestroy(() => {
    destroyed = true;
    for (const objUrl of createdObjectUrls) {
      URL.revokeObjectURL(objUrl);
    }
    createdObjectUrls.length = 0;
  });

  function isLocalApiImage(src: string): boolean {
    return src.startsWith("/v1/") && !src.startsWith("//");
  }

  function collectLocalApiImages(node: MdNode, urls: Set<string>) {
    if ((node.type === "image" || node.type === "imageReference") && node.url && safeImageSrc(node.url) && isLocalApiImage(node.url)) {
      urls.add(node.url);
    }
    for (const child of node.children ?? []) {
      collectLocalApiImages(child, urls);
    }
  }

  async function loadRelayImage(url: string) {
    if (inFlightRelayImages.has(url) || relayImageUrls[url]) return;
    inFlightRelayImages.add(url);
    try {
      let relay = getActiveRelay();
      if (!relay && wasRelayMode()) {
        await restoreRelaySessionIfPossible();
        relay = getActiveRelay();
      }
      if (!relay || destroyed) return;
      const res = await relay.requestBinary(url);
      if (res.status >= 400 || destroyed) return;
      const mime = res.headers["Content-Type"] ?? res.headers["content-type"] ?? "image/png";
      const copy = new Uint8Array(res.body.byteLength);
      copy.set(res.body);
      const objUrl = URL.createObjectURL(new Blob([copy.buffer], { type: mime }));
      if (destroyed) {
        URL.revokeObjectURL(objUrl);
        return;
      }
      createdObjectUrls.push(objUrl);
      relayImageUrls = { ...relayImageUrls, [url]: objUrl };
    } catch {
      // Leave image unresolved rather than leaking plaintext URLs to the relay origin.
    } finally {
      inFlightRelayImages.delete(url);
    }
  }

  $effect(() => {
    const relayMode = isRelayActive() || wasRelayMode();
    if (!relayMode) return;
    const urls = new Set<string>();
    collectLocalApiImages(tree, urls);
    for (const url of urls) {
      if (!relayImageUrls[url]) void loadRelayImage(url);
    }
  });

  function resolvedImageSrc(url: string): string {
    if (isLocalApiImage(url) && (isRelayActive() || wasRelayMode())) {
      return relayImageUrls[url] ?? "";
    }
    return url;
  }

  async function copyFencedCode(key: string, code: string) {
    try {
      await navigator.clipboard.writeText(code);
      copiedBlockKey = key;
      setTimeout(() => {
        if (copiedBlockKey === key) copiedBlockKey = "";
      }, 1500);
    } catch {
      // Clipboard unavailable.
    }
  }

  function deriveImageTitle(url: string, alt?: string | null): string {
    const cleanAlt = alt?.trim();
    if (cleanAlt) return cleanAlt;
    if (url.startsWith("data:")) return "image";
    try {
      const parsed = new URL(url, "http://localhost");
      const segment = parsed.pathname.split("/").filter(Boolean).pop();
      if (segment) return decodeURIComponent(segment);
    } catch {
      // Fall back to default filename when URL cannot be parsed.
    }
    return "image";
  }

  function deriveImageMime(url: string): string {
    const dataMatch = /^data:(image\/[a-z0-9.+-]+);/i.exec(url);
    if (dataMatch) return dataMatch[1].toLowerCase();
    const ext = url.split("?")[0].split("#")[0].split(".").pop()?.toLowerCase();
    switch (ext) {
      case "png": return "image/png";
      case "jpg":
      case "jpeg": return "image/jpeg";
      case "gif": return "image/gif";
      case "webp": return "image/webp";
      case "bmp": return "image/bmp";
      case "avif": return "image/avif";
      case "svg": return "image/svg+xml";
      default: return "image/*";
    }
  }

  function toggleWrap(key: string) {
    wrappedBlocks = { ...wrappedBlocks, [key]: !wrappedBlocks[key] };
  }

  function safeHref(href: string): boolean {
    return (
      !/[\u0000-\u0020\u007f\\]/.test(href) &&
      (/^https?:\/\//i.test(href) || (href.startsWith("/") && !href.startsWith("//")))
    );
  }

  function safeImageSrc(src: string): boolean {
    if (!src || /[\u0000-\u0020\u007f\\]/.test(src)) return false;
    if (/^https?:\/\//i.test(src)) return true;
    if (src.startsWith("/v1/") && !src.startsWith("//")) return true;
    return /^data:image\/(png|jpeg|gif|webp|bmp|avif);base64,[A-Za-z0-9+/=]+$/i.test(src);
  }

  function alignClass(align?: "left" | "right" | "center" | null): string {
    if (align === "center") return "text-center";
    if (align === "right") return "text-right";
    return "text-left";
  }

  function followLink(event: MouseEvent, href?: string) {
    if (
      href?.startsWith("/") &&
      !event.metaKey &&
      !event.ctrlKey &&
      !event.shiftKey &&
      !event.altKey
    ) {
      event.preventDefault();
      navigate(href);
    }
  }
</script>

{#snippet inlineNodes(nodes: MdNode[])}
  {#each nodes as node, index (index)}
    {#if node.type === "text"}{node.value ?? ""}
    {:else if node.type === "strong"}
      <strong class="font-semibold {tone === 'inverse' ? 'text-inherit' : 'text-text'}"
        >{@render inlineNodes(node.children ?? [])}</strong
      >
    {:else if node.type === "emphasis"}
      <em class="italic">{@render inlineNodes(node.children ?? [])}</em>
    {:else if node.type === "delete"}
      <s class="line-through opacity-80">{@render inlineNodes(node.children ?? [])}</s>
    {:else if node.type === "inlineCode"}
      <code
        class="rounded px-1 py-0.5 font-mono text-[0.92em] [overflow-wrap:anywhere] {tone ===
        'inverse'
          ? 'bg-current/15 text-inherit'
          : 'bg-surface-subtle text-code'}">{node.value ?? ""}</code
      >
    {:else if node.type === "link" || node.type === "linkReference"}
      {#if node.url && enableLinks && safeHref(node.url)}
        {@const isExternal = !node.url.startsWith("/")}
        <a
          href={node.url}
          class="{tone === 'inverse' ? 'text-inherit' : 'text-accent'} underline underline-offset-2"
          target={isExternal ? "_blank" : undefined}
          rel="noopener noreferrer"
          onclick={(event) => followLink(event, node.url)}
          >{@render inlineNodes(node.children ?? [])}{#if isExternal}<ExternalLink size={11} class="ml-0.5 inline-block align-[-1px] opacity-70" aria-hidden="true" />{/if}</a
        >
      {:else}{@render inlineNodes(node.children ?? [])}{/if}
    {:else if node.type === "break"}
      <br />
    {:else if node.type === "image" || node.type === "imageReference"}
      {#if node.url && safeImageSrc(node.url)}
        {@const imgSrc = resolvedImageSrc(node.url)}
        {@const isBroken = Boolean(brokenImages[node.url])}
        <span class="inline-block max-w-full {tone === 'inverse' ? 'text-inherit' : 'text-muted'}">
          {#if isBroken}
            <span class="my-1.5 inline-flex max-w-full items-center gap-1.5 rounded-md border border-border bg-surface-subtle px-2.5 py-1.5 text-2xs text-muted">
              <ImageOff size={13} class="shrink-0" aria-hidden="true" />
              <span class="truncate">{node.alt || deriveImageTitle(node.url, node.alt)}</span>
            </span>
          {:else}
            <button
              type="button"
              class="my-1.5 inline-block max-w-full cursor-zoom-in rounded-md border border-border bg-canvas p-0.5 text-left"
              onclick={() => (lightboxImage = {
                url: node.url!,
                alt: deriveImageTitle(node.url!, node.alt),
                mimeType: deriveImageMime(node.url!)
              })}
            >
              {#if imgSrc}
                <img
                  src={imgSrc}
                  alt={node.alt ?? ""}
                  loading="lazy"
                  onerror={() => { brokenImages = { ...brokenImages, [node.url!]: true }; }}
                  class="max-h-[320px] max-w-full rounded object-contain"
                />
              {:else}
                <span class="inline-block px-2 py-1 text-2xs text-muted">{node.alt || t("common.loading")}</span>
              {/if}
            </button>
          {/if}
        </span>
      {:else}
        <span class={tone === "inverse" ? "text-inherit" : "text-muted"}>{node.alt ?? node.url ?? ""}</span>
      {/if}
    {:else if node.type === "footnoteReference"}
      <sup class="text-2xs {tone === 'inverse' ? 'text-inherit' : 'text-accent'}">[{node.label ?? node.identifier ?? "?"}]</sup>
    {:else if node.type === "html"}
      {node.value ?? ""}
    {:else if node.children}
      {@render inlineNodes(node.children)}
    {:else if node.value}
      {node.value}
    {/if}
  {/each}
{/snippet}

{#snippet listItems(item: MdNode)}
  <li class="min-w-0">
    {#if item.checked === true || item.checked === false}
      <span
        class="mr-1.5 inline-grid size-3.5 translate-y-[1px] place-items-center rounded-sm border text-[9px] leading-none {tone ===
        'inverse'
          ? 'border-current/50 text-inherit'
          : 'border-border-strong text-text'}"
        aria-hidden="true">{item.checked ? "✓" : ""}</span
      >
    {/if}
    {#each item.children ?? [] as child, index (index)}
      {#if child.type === "paragraph" && index === 0 && !item.spread}
        <span>{@render inlineNodes(child.children ?? [])}</span>
      {:else if child.type === "paragraph"}
        <p class="m-0 whitespace-pre-wrap">{@render inlineNodes(child.children ?? [])}</p>
      {:else}
        {@render blockNodes([child])}
      {/if}
    {/each}
  </li>
{/snippet}

{#snippet blockNodes(nodes: MdNode[])}
  {#each nodes as node, index (index)}
    {#if node.type === "heading"}
      <div
        class="font-semibold tracking-[-0.01em] {(node.depth ?? 6) <= 2
          ? 'mt-1 text-sm'
          : 'text-[13px]'}"
      >
        {@render inlineNodes(node.children ?? [])}
      </div>
    {:else if node.type === "paragraph"}
      <p class="m-0 whitespace-pre-wrap">{@render inlineNodes(node.children ?? [])}</p>
    {:else if node.type === "code"}
      {@const blockKey = `${index}:${(node.value ?? "").slice(0, 24)}`}
      {@const isWrapped = Boolean(wrappedBlocks[blockKey])}
      <div class="group/code relative min-w-0 max-w-full">
        <div class="absolute right-2 top-2 z-10 flex items-center gap-1">
          {#if node.lang}
            <span class="rounded border border-white/10 bg-black/45 px-1.5 py-0.5 font-mono text-[10px] text-white/70">
              {node.lang}
            </span>
          {/if}
          <button
            type="button"
            class="inline-flex cursor-pointer items-center gap-1 rounded border border-white/15 bg-black/55 px-1.5 py-0.5 font-sans text-[10px] text-white/85 opacity-0 backdrop-blur transition group-hover/code:opacity-100 hover:bg-black/80 hover:text-white/95 focus:opacity-100 [@media(hover:none)]:opacity-90"
            aria-pressed={isWrapped}
            title={isWrapped ? "No-wrap" : "Wrap"}
            aria-label={isWrapped ? "No-wrap" : "Wrap"}
            onclick={() => toggleWrap(blockKey)}
          >
            <WrapText size={11} aria-hidden="true" />
          </button>
          <button
            type="button"
            class="inline-flex cursor-pointer items-center gap-1 rounded border border-white/15 bg-black/55 px-1.5 py-0.5 font-sans text-[10px] text-white/85 opacity-0 backdrop-blur transition group-hover/code:opacity-100 hover:bg-black/80 hover:text-white/95 focus:opacity-100 [@media(hover:none)]:opacity-90"
            title={copiedBlockKey === blockKey ? t("fileBrowser.copied") : t("fileBrowser.copy")}
            aria-label={copiedBlockKey === blockKey ? t("fileBrowser.copied") : t("fileBrowser.copy")}
            onclick={() => void copyFencedCode(blockKey, node.value ?? "")}
          >
            {#if copiedBlockKey === blockKey}<Check size={11} />{:else}<Copy size={11} />{/if}
            <span>{copiedBlockKey === blockKey ? t("fileBrowser.copied") : t("fileBrowser.copy")}</span>
          </button>
        </div>
        <pre
          class="m-0 min-w-0 max-w-full overflow-x-auto {isWrapped
            ? 'whitespace-pre-wrap [overflow-wrap:anywhere]'
            : 'whitespace-pre'} rounded-lg border border-border/70 bg-inverse-canvas px-3 py-2.5 font-mono text-[11px] leading-[1.6] text-white"><code
            >{node.value ?? ""}</code
          ></pre>
      </div>
    {:else if node.type === "list"}
      {#if node.ordered}
        <ol class="m-0 grid min-w-0 max-w-full grid-cols-[minmax(0,1fr)] list-decimal gap-1 pl-5" start={node.start ?? 1}>
          {#each node.children ?? [] as item, itemIndex (itemIndex)}
            {@render listItems(item)}
          {/each}
        </ol>
      {:else}
        <ul class="m-0 grid min-w-0 max-w-full grid-cols-[minmax(0,1fr)] list-disc gap-1 pl-5">
          {#each node.children ?? [] as item, itemIndex (itemIndex)}
            {@render listItems(item)}
          {/each}
        </ul>
      {/if}
    {:else if node.type === "blockquote"}
      <blockquote
        class="m-0 grid min-w-0 max-w-full grid-cols-[minmax(0,1fr)] gap-2 border-l-2 pl-3 {tone === 'inverse'
          ? 'border-current/40 text-inherit'
          : 'border-border-strong text-secondary'}"
      >
        {@render blockNodes(node.children ?? [])}
      </blockquote>
    {:else if node.type === "thematicBreak"}
      <hr
        class="m-0 border-0 border-t {tone === 'inverse' ? 'border-current/30' : 'border-border'}"
      />
    {:else if node.type === "table"}
      <div
        class="min-w-0 max-w-full overflow-x-auto rounded-md border {tone === 'inverse'
          ? 'border-current/25'
          : 'border-border'}"
      >
        <table class="w-full border-collapse text-left text-xs [&_tbody_tr:last-child_td]:border-b-0">
          <thead class={tone === "inverse" ? "bg-current/10" : "bg-surface-subtle"}>
            <tr>
              {#each node.children?.[0]?.children ?? [] as cell, column (column)}
                <th
                  scope="col"
                  class="whitespace-nowrap border-b bg-transparent px-2.5 py-1.5 font-semibold {tone === 'inverse'
                    ? 'border-current/25 text-inherit'
                    : 'border-border text-secondary'} {alignClass(node.align?.[column])}"
                  >{@render inlineNodes(cell.children ?? [])}</th
                >
              {/each}
            </tr>
          </thead>
          <tbody>
            {#each node.children?.slice(1) ?? [] as row, rowIndex (rowIndex)}
              <tr>
                {#each row.children ?? [] as cell, column (column)}
                  <td
                    class="border-b px-2.5 py-1.5 align-top {tone === 'inverse'
                      ? 'border-current/20'
                      : 'border-border'} {alignClass(node.align?.[column])}"
                    >{@render inlineNodes(cell.children ?? [])}</td
                  >
                {/each}
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else if node.type === "footnoteDefinition"}
      <div class="grid min-w-0 max-w-full grid-cols-[auto_minmax(0,1fr)] gap-1.5 text-2xs {tone === 'inverse' ? 'text-inherit' : 'text-muted'}">
        <span class={tone === "inverse" ? "text-inherit" : "text-accent"}>[{node.label ?? node.identifier ?? "?"}]</span>
        <span class="grid min-w-0 max-w-full grid-cols-[minmax(0,1fr)] gap-1">{@render blockNodes(node.children ?? [])}</span>
      </div>
    {:else if node.type === "html"}
      <p class="m-0 whitespace-pre-wrap">{node.value ?? ""}</p>
    {:else if node.children}
      {@render blockNodes(node.children)}
    {:else if node.value}
      <p class="m-0 whitespace-pre-wrap">{node.value}</p>
    {/if}
  {/each}
{/snippet}

<!-- Auto-minimum Grid tracks can exceed a narrow comment even with min-w-0 on
     the grid itself. Constrain each Markdown block's track instead of clipping
     it; only a wide table owns horizontal scrolling. -->
<div
  class:inverse={tone === "inverse"}
  class="grid min-w-0 max-w-full grid-cols-[minmax(0,1fr)] {compact
    ? 'gap-1.5 text-xs leading-[1.6]'
    : 'gap-2 text-[13px] leading-[1.7]'} [overflow-wrap:anywhere] {tone === 'inverse'
    ? 'text-canvas'
    : 'text-text'}"
>
  {@render blockNodes(tree.children ?? [])}
</div>

{#if lightboxImage}
  <FilePreviewModal
    open={true}
    title={lightboxImage.alt}
    contentUrl={lightboxImage.url}
    downloadUrl={lightboxImage.url}
    mimeType={lightboxImage.mimeType}
    previewKind="image"
    onClose={() => (lightboxImage = null)}
  />
{/if}

<style>
  :global([data-theme="dark"]) .inverse {
    color: var(--color-text);
  }
</style>
