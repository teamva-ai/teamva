<script lang="ts">
  import { subscribeRunEvents } from "../lib/runEventStream";
  import { t } from "../lib/i18n.svelte";
  import type { RunEvent } from "../lib/types";

  let { runId }: { runId: string } = $props();
  let hint = $state("");

  function extractStepHint(event: RunEvent): string {
    const p = event.payload ?? {};
    if (event.event_type === "approval.requested") {
      return t("issues.waitingApproval");
    }
    if (event.event_type === "provider.tool") {
      const tool = typeof p.tool === "string" ? p.tool : "";
      const inp = p.input && typeof p.input === "object" ? (p.input as Record<string, unknown>) : {};
      const detail =
        (typeof inp.summary === "string" && inp.summary) ||
        (typeof inp.command === "string" && inp.command) ||
        (typeof inp.path === "string" && inp.path) ||
        "";
      return detail ? `${tool || t("issues.sessionTool")}: ${detail}` : tool || t("issues.sessionTool");
    }
    if (event.event_type === "reasoning.snapshot") {
      return t("issues.sessionThinking");
    }
    return "";
  }

  $effect(() => {
    const currentRunId = runId;
    hint = "";
    if (!currentRunId) {
      return;
    }
    const stop = subscribeRunEvents({
      runId: currentRunId,
      onEvent: (ev) => {
        if (runId !== currentRunId) return;
        const next = extractStepHint(ev);
        if (next) hint = next;
      },
      onTerminal: () => {
        if (runId === currentRunId) hint = "";
      }
    });
    return () => stop();
  });
</script>

{#if hint}
  <span class="max-w-[280px] truncate text-2xs text-muted/85" title={hint}>· {hint}</span>
{/if}
