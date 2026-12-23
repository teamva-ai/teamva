<script lang="ts">
  import brandIcon from "../../../assets/brand/icon.png";
  import { onMount } from "svelte";
  import { Eye, EyeOff } from "lucide-svelte";
  import { Button, Field, Input } from "../ui";
  import { E2ERelayClient, saveRelaySessionParams, setActiveRelay } from "../lib/relay";
  import { navigate } from "../lib/router.svelte";
  import { queryClient } from "../lib/query";
  import { t } from "../lib/i18n.svelte";

  const params = new URLSearchParams(typeof window !== "undefined" ? window.location.search : "");
  const initialRelay = params.get("relay") ?? (typeof window !== "undefined" ? window.location.origin : "");
  const initialTunnel = params.get("tunnel") ?? "";

  let relayUrl = $state(initialRelay);
  let tunnelId = $state(initialTunnel);
  let passphrase = $state("");
  let showPassphrase = $state(false);
  let passphraseEl = $state<HTMLInputElement>();
  let connecting = $state(false);
  let errorMessage = $state("");

  const canConnect = $derived(Boolean(relayUrl.trim() && tunnelId.trim() && passphrase && !connecting));

  onMount(() => {
    if (relayUrl.trim() && tunnelId.trim()) {
      passphraseEl?.focus();
    }
  });

  function tryParseRelayLink(raw: string): boolean {
    const trimmed = raw.trim();
    if (!trimmed.includes("?")) return false;
    try {
      const base = typeof window !== "undefined" ? window.location.origin : "https://localhost";
      const parsed = new URL(trimmed, base);
      const parsedTunnel = parsed.searchParams.get("tunnel")?.trim();
      const parsedRelay = parsed.searchParams.get("relay")?.trim();
      if (!parsedTunnel && !parsedRelay) return false;
      if (parsedRelay) {
        relayUrl = parsedRelay;
      } else if (/^https?:|^wss?:/i.test(trimmed)) {
        relayUrl = parsed.origin;
      }
      if (parsedTunnel) {
        tunnelId = parsedTunnel;
      }
      errorMessage = "";
      if (relayUrl.trim() && tunnelId.trim()) {
        queueMicrotask(() => passphraseEl?.focus());
      }
      return true;
    } catch {
      return false;
    }
  }

  function formatConnectError(err: unknown): string {
    const raw = err instanceof Error ? err.message : String(err);
    const lower = raw.toLowerCase();
    if (/(passphrase|decrypt|auth|mac|gcm|handshake|invalid key|mismatch)/.test(lower)) {
      return `${t("remoteLogin.invalid")} (${raw})`;
    }
    if (/(offline|not found|no host|host.*closed|404|tunnel)/.test(lower)) {
      return `${t("settings.relayStatusReconnecting")} — ${raw}`;
    }
    if (/(timeout|timed out)/.test(lower)) {
      return `${t("onboarding.apiTest_timeout")} (${raw})`;
    }
    if (/(websocket|failed to fetch|network|refused|unreachable|econnrefused|closed)/.test(lower)) {
      return `${t("onboarding.apiTest_unreachable")} (${raw})`;
    }
    return raw || t("remoteLogin.failed");
  }

  async function handleConnect(event: SubmitEvent) {
    event.preventDefault();
    errorMessage = "";
    const url = relayUrl.trim();
    const tid = tunnelId.trim();
    if (!url || !tid || !passphrase) {
      errorMessage = t("settings.relayMissingFields");
      return;
    }
    connecting = true;
    try {
      const client = await E2ERelayClient.connect(url, tid, passphrase);
      saveRelaySessionParams(url, tid, passphrase);
      setActiveRelay(client);
      queryClient.clear();
      navigate("/workbench", { replace: true });
    } catch (err) {
      errorMessage = formatConnectError(err);
    } finally {
      connecting = false;
    }
  }
</script>

<svelte:head><title>{t("settings.relayConnectTitle")} · Teamva</title></svelte:head>

<main class="flex min-h-screen items-center justify-center bg-canvas px-4 py-10">
  <div class="w-full max-w-[440px] rounded-xl border border-border bg-surface p-6 shadow-sm">
    <div class="mb-5 flex items-center gap-2.5 text-md font-semibold tracking-tight">
      <img src={brandIcon} alt="" class="size-7" />Teamva
    </div>

    <h1 class="mb-1 text-lg font-semibold tracking-[-0.01em] text-text">
      {t("settings.relayConnectTitle")}
    </h1>
    <p class="mb-5 text-pretty text-xs leading-relaxed text-text-secondary">
      {t("settings.relayConnectDesc")}
    </p>

    <form class="grid gap-3.5" onsubmit={handleConnect}>
      <Field label={t("settings.relayUrl")} hint={t("settings.relayUrlHint")}>
        <Input
          bind:value={relayUrl}
          placeholder="wss://relay.example.com:8443"
          autocomplete="url"
          disabled={connecting}
          onpaste={(event) => {
            const pasted = event.clipboardData?.getData("text");
            if (pasted && tryParseRelayLink(pasted)) {
              event.preventDefault();
            }
          }}
          oninput={(event) => {
            errorMessage = "";
            tryParseRelayLink(event.currentTarget.value);
          }}
        />
      </Field>

      <Field label={t("settings.relayTunnelId")}>
        <Input
          bind:value={tunnelId}
          placeholder="my-home-teamva"
          disabled={connecting}
          oninput={() => { errorMessage = ""; }}
        />
      </Field>

      <Field label={t("settings.relayPassphrase")} hint={t("settings.relayPassphraseHint")}>
        <div class="flex items-center gap-2">
          <Input
            type={showPassphrase ? "text" : "password"}
            bind:value={passphrase}
            bind:ref={passphraseEl}
            autocomplete="current-password"
            disabled={connecting}
            oninput={() => { errorMessage = ""; }}
            class="min-w-0 flex-1"
          />
          <Button
            icon
            controlSize="md"
            type="button"
            aria-label={showPassphrase ? t("settings.networkAccessHide") : t("settings.networkAccessShow")}
            title={showPassphrase ? t("settings.networkAccessHide") : t("settings.networkAccessShow")}
            aria-pressed={showPassphrase}
            onpointerdown={(event) => event.preventDefault()}
            onclick={() => (showPassphrase = !showPassphrase)}
          >
            {#if showPassphrase}<EyeOff size={14} />{:else}<Eye size={14} />{/if}
          </Button>
        </div>
      </Field>

      {#if errorMessage}
        <p role="alert" class="text-xs text-danger">{errorMessage}</p>
      {/if}

      <Button type="submit" variant="primary" loading={connecting} disabled={!canConnect} class="mt-1 w-full">
        {connecting ? t("settings.relayConnecting") : t("settings.relayConnectAction")}
      </Button>
    </form>
  </div>
</main>
