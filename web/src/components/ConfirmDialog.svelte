
<script lang="ts">
  import { Button } from "../ui";
  import Modal from "../ui/Modal.svelte";
  import ErrorNotice from "./ErrorNotice.svelte";
  import { t } from "../lib/i18n.svelte";

  let { title, description, confirmLabel, danger = true, busy = false, error, onConfirm, onCancel }: {
    title: string;
    description: string;
    confirmLabel: string;
    danger?: boolean;
    busy?: boolean;
    error?: unknown;
    onConfirm: () => void;
    onCancel: () => void;
  } = $props();

      </script>

<Modal
  {title}
  {description}
  maxWidth={440}
  closeDisabled={busy}
  initialFocus="[data-confirm-cancel]"
  onClose={() => { if (!busy) onCancel(); }}
>
  {#if error}<ErrorNotice {error} />{/if}
  {#snippet footer()}
    <div class="flex justify-end gap-2">
      <Button type="button" data-confirm-cancel disabled={busy} onclick={onCancel}>{t("common.cancel")}</Button>
      <Button variant={danger ? "danger" : "primary"} type="button" loading={busy} onclick={onConfirm}>
        {confirmLabel}
      </Button>
    </div>
  {/snippet}
</Modal>
