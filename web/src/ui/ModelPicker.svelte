<script lang="ts">
  import Input from "./Input.svelte";
  import Button from "./Button.svelte";
  import { Check, ChevronDown, X } from "lucide-svelte";
  import { tick } from "svelte";
  import { t } from "../lib/i18n.svelte";

  // ModelPicker renders a custom ARIA combobox + floating listbox popover so
  // every available option is one click away (never relying on browser-native
  // <datalist> popups or hover arrows) while keeping free-text entry.
  let {
    models = [],
    value = $bindable(""),
    label = "",
    placeholder = "",
    chips = false,
    required = false,
    disabled = false,
    ariaInvalid,
    oninput,
    oncommit
  }: {
    models?: string[];
    value?: string;
    label?: string;
    placeholder?: string;
    chips?: boolean;
    required?: boolean;
    disabled?: boolean;
    ariaInvalid?: boolean;
    oninput?: (value: string) => void;
    oncommit?: (value: string) => void;
  } = $props();

  const listID = `model-options-${Math.random().toString(36).slice(2, 10)}`;
  let expanded = $state(false);
  let open = $state(false);
  let focused = $state(false);
  let hovered = $state(false);
  let isFiltering = $state(false);
  const showClear = $derived(Boolean(value && !disabled && (open || focused || hovered)));
  let activeIndex = $state(-1);
  let container = $state<HTMLDivElement>();
  let input = $state<HTMLInputElement>();
  let listbox = $state<HTMLDivElement>();
  let popoverStyle = $state("");

  const filteredModels = $derived.by(() => {
    if (!isFiltering) return models;
    const query = value.trim().toLowerCase();
    if (!query) return models;
    return models.filter((option) => option.toLowerCase().includes(query));
  });

  const visibleModels = $derived(
    expanded
      ? models
      : models.indexOf(value) >= 8
        ? [value, ...models.filter((option) => option !== value)].slice(0, 8)
        : models.slice(0, 8)
  );

  function isContainerClipped(rect: DOMRect): boolean {
    if (rect.width === 0 && rect.height === 0) return false;
    if (rect.bottom <= 0 || rect.top >= window.innerHeight || rect.right <= 0 || rect.left >= window.innerWidth) {
      return true;
    }
    let parent = container?.parentElement ?? null;
    while (parent && parent !== document.body && parent !== document.documentElement) {
      const style = getComputedStyle(parent);
      const overflow = `${style.overflowY} ${style.overflowX}`;
      if (/(auto|scroll|clip|hidden)/.test(overflow)) {
        const pRect = parent.getBoundingClientRect();
        if (pRect.width > 0 || pRect.height > 0) {
          if (rect.top < pRect.top || rect.bottom > pRect.bottom || rect.left < pRect.left || rect.right > pRect.right) {
            return true;
          }
        }
      }
      parent = parent.parentElement;
    }
    return false;
  }

  function updatePosition(closeIfClipped = false) {
    if (!container) return;
    const rect = container.getBoundingClientRect();
    if (closeIfClipped && isContainerClipped(rect)) {
      closeDropdown();
      return;
    }
    const spaceBelow = Math.max(0, window.innerHeight - rect.bottom - 12);
    const spaceAbove = Math.max(0, rect.top - 12);
    const openAbove = spaceBelow < 180 && spaceAbove > spaceBelow;
    const maxHeight = Math.max(120, Math.min(280, openAbove ? spaceAbove : spaceBelow));
    if (openAbove) {
      popoverStyle = `left:${rect.left}px;width:${rect.width}px;bottom:${window.innerHeight - rect.top + 4}px;max-height:${maxHeight}px;`;
    } else {
      popoverStyle = `left:${rect.left}px;width:${rect.width}px;top:${rect.bottom + 4}px;max-height:${maxHeight}px;`;
    }
  }

  function openDropdown(filterMode: boolean) {
    if (disabled || models.length === 0) return;
    isFiltering = filterMode;
    open = true;
    const selectedIdx = filteredModels.indexOf(value);
    activeIndex = selectedIdx >= 0 ? selectedIdx : filteredModels.length > 0 ? 0 : -1;
    updatePosition();
    void tick().then(() => {
      updatePosition();
      scrollActiveIntoView();
    });
  }

  function closeDropdown() {
    open = false;
    isFiltering = false;
    activeIndex = -1;
  }

  function selectOption(option: string) {
    value = option;
    oninput?.(option);
    oncommit?.(option);
    closeDropdown();
  }

  function clearValue() {
    value = "";
    oninput?.("");
    oncommit?.("");
    input?.focus({ preventScroll: true });
    if (models.length > 0) openDropdown(false);
  }

  function scrollActiveIntoView() {
    if (!listbox || activeIndex < 0) return;
    const el = listbox.querySelector<HTMLElement>(`[data-option-index="${activeIndex}"]`);
    el?.scrollIntoView?.({ block: "nearest" });
  }

  $effect(() => {
    if (!open) return;
    const handlePointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null;
      if (target && container?.contains(target)) return;
      closeDropdown();
    };
    const handleReposition = (event?: Event) => {
      // Allow scrolling inside the listbox itself without closing.
      if (event?.type === "scroll" && event.target instanceof Node && listbox?.contains(event.target)) {
        return;
      }
      updatePosition(event?.type === "scroll");
    };
    window.addEventListener("pointerdown", handlePointerDown, true);
    window.addEventListener("resize", handleReposition);
    window.addEventListener("scroll", handleReposition, true);
    return () => {
      window.removeEventListener("pointerdown", handlePointerDown, true);
      window.removeEventListener("resize", handleReposition);
      window.removeEventListener("scroll", handleReposition, true);
    };
  });

  function handleKeydown(event: KeyboardEvent) {
    if (event.key === "ArrowDown") {
      if (!models.length) return;
      event.preventDefault();
      if (!open) {
        openDropdown(false);
        return;
      }
      if (filteredModels.length > 0) {
        activeIndex = (activeIndex + 1) % filteredModels.length;
        void tick().then(scrollActiveIntoView);
      }
      return;
    }
    if (event.key === "ArrowUp") {
      if (!models.length) return;
      event.preventDefault();
      if (!open) {
        openDropdown(false);
        return;
      }
      if (filteredModels.length > 0) {
        activeIndex = (activeIndex - 1 + filteredModels.length) % filteredModels.length;
        void tick().then(scrollActiveIntoView);
      }
      return;
    }
    if (event.key === "Tab" && open) {
      closeDropdown();
      return;
    }
    if (event.key === "Escape" && open) {
      event.preventDefault();
      event.stopPropagation();
      closeDropdown();
      return;
    }
    if (event.key === "Enter") {
      if (open && activeIndex >= 0 && activeIndex < filteredModels.length) {
        event.preventDefault();
        selectOption(filteredModels[activeIndex]);
        return;
      }
      if (oncommit) {
        event.preventDefault();
        closeDropdown();
        oncommit((event.currentTarget as HTMLInputElement).value);
      }
    }
  }
  function handleFocusout(event: FocusEvent) {
    const next = event.relatedTarget as Node | null;
    if (next && container?.contains(next)) return;
    focused = false;
    if (open) closeDropdown();
  }
</script>

<div
  bind:this={container}
  class="am-model-picker relative min-w-0 w-full"
  data-has-models={models.length > 0 || undefined}
  role="presentation"
  onfocusin={() => { focused = true; }}
  onfocusout={handleFocusout}
  onmouseenter={() => { hovered = true; }}
  onmouseleave={() => { hovered = false; }}
>
  <Input
    type="text"
    role="combobox"
    class={showClear ? (models.length ? "!pr-[72px]" : "!pr-9") : undefined}
    aria-expanded={open}
    aria-controls={models.length ? listID : undefined}
    aria-autocomplete="list"
    aria-activedescendant={open && activeIndex >= 0 ? `${listID}-opt-${activeIndex}` : undefined}
    aria-invalid={ariaInvalid || undefined}
    {placeholder}
    {required}
    {disabled}
    bind:value
    bind:ref={input}
    maxlength={500}
    autocomplete="off"
    spellcheck={false}
    aria-label={label || undefined}
    onclick={() => {
      if (!open) openDropdown(false);
    }}
    oninput={(event) => {
      const next = event.currentTarget.value;
      value = next;
      oninput?.(next);
      if (models.length > 0) {
        openDropdown(true);
      }
    }}
    onchange={(event) => oncommit?.(event.currentTarget.value)}
    onkeydown={handleKeydown}
  />
  {#if showClear}
    <Button
      type="button"
      icon
      controlSize="sm"
      variant="ghost"
      tabindex={-1}
      class="am-model-picker__button absolute top-1/2 -translate-y-1/2 text-muted hover:text-text {models.length ? 'right-9' : 'right-1'}"
      aria-label={t("common.discardChanges")}
      title={t("common.discardChanges")}
      onmousedown={(event) => event.preventDefault()}
      onclick={clearValue}
    >
      <X size={13} aria-hidden="true" />
    </Button>
  {/if}
  {#if models.length}
    <Button
      type="button"
      icon
      controlSize="sm"
      variant="ghost"
      tabindex={-1}
      {disabled}
      class="am-model-picker__button am-model-picker__trigger text-muted"
      aria-label={t("controls.chooseModel")}
      aria-expanded={open}
      aria-controls={listID}
      onmousedown={(event) => event.preventDefault()}
      onclick={() => {
        input?.focus({ preventScroll: true });
        if (open) closeDropdown();
        else openDropdown(false);
      }}
    >
      <ChevronDown
        size={14}
        class="transition-transform duration-150 {open ? 'rotate-180' : ''}"
        aria-hidden="true"
      />
    </Button>
  {/if}

  {#if open && models.length}
    <div
      bind:this={listbox}
      id={listID}
      role="listbox"
      aria-label={label ? `${label} (${filteredModels.length})` : t("controls.chooseModel")}
      class="am-model-picker__popover fixed z-[9999] overflow-y-auto rounded-md border border-border bg-surface p-1 shadow-[0_10px_30px_var(--color-shadow-strong)]"
      style={popoverStyle}
    >
      {#if filteredModels.length > 0}
        {#each filteredModels as option, index (option)}
          {@const selected = option === value}
          {@const highlighted = index === activeIndex}
          <button
            id={`${listID}-opt-${index}`}
            type="button"
            role="option"
            data-option-index={index}
            aria-selected={selected}
            class="am-model-picker__option flex w-full cursor-pointer items-center justify-between gap-2 rounded-sm px-2.5 py-1.5 text-left text-sm transition-colors {highlighted
              ? 'bg-surface-hover text-text'
              : 'text-text-secondary hover:bg-surface-hover hover:text-text'} {selected ? 'font-medium text-text' : ''}"
            onmousedown={(event) => event.preventDefault()}
            onmouseenter={() => { activeIndex = index; }}
            onclick={() => selectOption(option)}
          >
            <span class="min-w-0 flex-1 truncate">{option}</span>
            {#if selected}
              <Check size={14} class="shrink-0 text-accent" aria-hidden="true" />
            {/if}
          </button>
        {/each}
      {:else}
        <div class="px-2.5 py-2 text-xs text-muted">
          {#if value.trim()}
            <span>{t("search.noResults")}</span>
            <span class="ml-1 font-mono text-text">“{value.trim()}”</span>
          {:else}
            {t("common.empty")}
          {/if}
        </div>
      {/if}
    </div>
  {/if}
</div>

{#if models.length && chips}
  <div class="mt-1.5 flex max-h-60 flex-wrap gap-1.5 overflow-y-auto" aria-label={label || undefined}>
    {#each visibleModels as option (option)}
      <Button
        controlSize="sm"
        variant="ghost"
        class="am-model-picker__button cursor-pointer rounded-full border px-2 py-0.5 text-2xs font-normal transition-colors {value ===
        option
          ? 'border-accent bg-accent-subtle text-accent'
          : 'border-border text-muted hover:border-border-strong hover:text-text'}"
        type="button"
        onclick={() => selectOption(option)}
      >
        {option}
      </Button>
    {/each}
  </div>
  {#if models.length > 8}
    <Button
      variant="ghost"
      controlSize="sm"
      class="am-model-picker__button mt-1 w-fit text-xs text-muted"
      aria-expanded={expanded}
      onclick={() => {
        expanded = !expanded;
      }}
    >
      {t(expanded ? "controls.modelShowLess" : "controls.modelShowMore", { count: models.length })}
    </Button>
  {/if}
{/if}
