import { afterEach, describe, expect, it, vi } from "vitest";
import {
  E2ERelayClient,
  E2ESessionCipher,
  RelayEventSource,
  createEventSource,
  derivePSK,
  setActiveRelay,
  startBrowserHandshake
} from "./relay";

describe("E2E browser WebCrypto relay", () => {
  afterEach(() => {
    setActiveRelay(null);
    sessionStorage.clear();
    vi.unstubAllGlobals();
  });

  it("encrypts, decrypts, and rejects replayed frames", async () => {
    const keyBytes = await derivePSK("tun-test", "passphrase-123");
    const key = await crypto.subtle.importKey("raw", keyBytes.buffer as ArrayBuffer, "AES-GCM", false, [
      "encrypt",
      "decrypt"
    ]);
    const enc = new TextEncoder();
    const tx = new E2ESessionCipher("tun-test", "cli_1", key, key, enc.encode("C2H\0"), enc.encode("H2C\0"));
    const rx = new E2ESessionCipher("tun-test", "cli_1", key, key, enc.encode("H2C\0"), enc.encode("C2H\0"));

    const ct = await tx.encrypt(enc.encode("secret payload"));
    const pt = await rx.decrypt(ct);
    expect(new TextDecoder().decode(pt)).toBe("secret payload");
    await expect(rx.decrypt(ct)).rejects.toThrow(/Replayed/);
  });

  it("rejects tampered host proof in X25519 + PSK handshake", async () => {
    const hs = await startBrowserHandshake("tun-test", "my-passphrase");
    await expect(
      hs.finish("cli_1", {
        h_pub: hs.c2h.c_pub,
        h_nonce: hs.c2h.c_nonce,
        h_proof: btoa(String.fromCharCode(...new Uint8Array(32)))
      })
    ).rejects.toThrow(/MITM|wrong passphrase/i);
  });

  it("rejects connect() immediately when the WebSocket closes before handshake completes", async () => {
    class ClosingMockSocket extends EventTarget {
      readyState = 1;
      constructor(_url: string) {
        super();
        queueMicrotask(() => this.dispatchEvent(new Event("close")));
      }
      send() {}
      close() {
        this.readyState = 3;
      }
    }
    vi.stubGlobal("WebSocket", ClosingMockSocket);
    await expect(
      E2ERelayClient.connect("https://relay.teamva.test", "tun-close", "pass-123")
    ).rejects.toThrow(/closed before handshake/i);
  });

  it("never falls back to plaintext EventSource when wasRelayMode() is active", async () => {
    const nativeSpy = vi.fn();
    vi.stubGlobal("EventSource", nativeSpy);
    sessionStorage.setItem("teamva:e2e_relay_mode", "1");

    const es = createEventSource("/v1/issues/iss_1/events");
    expect(es).toBeInstanceOf(RelayEventSource);
    expect(nativeSpy).not.toHaveBeenCalled();

    await new Promise<void>((resolve) => {
      es!.addEventListener("error", () => resolve());
    });
    es?.close();
  });

  it("aborts in-flight E2ERelayClient.request() cleanly when AbortSignal fires", async () => {
    const keyBytes = await derivePSK("tun-abort", "passphrase-123");
    const key = await crypto.subtle.importKey("raw", keyBytes.buffer as ArrayBuffer, "AES-GCM", false, [
      "encrypt",
      "decrypt"
    ]);
    const enc = new TextEncoder();
    const cipher = new E2ESessionCipher("tun-abort", "cli_1", key, key, enc.encode("C2H\0"), enc.encode("H2C\0"));
    class SilentMockSocket extends EventTarget {
      static OPEN = 1;
      readyState = 1;
      send() {}
      close() {}
    }
    vi.stubGlobal("WebSocket", SilentMockSocket);
    const ws = new SilentMockSocket() as unknown as WebSocket;
    const client = new (E2ERelayClient as unknown as {
      new (id: string, ws: WebSocket, cipher: E2ESessionCipher): E2ERelayClient;
    })("cli_1", ws, cipher);

    const ac = new AbortController();
    const pending = client.request("GET", "/v1/projects", { signal: ac.signal });
    ac.abort(new Error("Request cancelled"));
    await expect(pending).rejects.toThrow(/Request cancelled/);
    client.close();
  });

  it("derives 32-byte PSK via PBKDF2-HMAC-SHA256 deterministically", async () => {
    const psk1 = await derivePSK("tun-pbkdf2", "secret-pass");
    const psk2 = await derivePSK("tun-pbkdf2", "secret-pass");
    const pskOther = await derivePSK("tun-other", "secret-pass");
    expect(psk1.byteLength).toBe(32);
    expect(psk1).toEqual(psk2);
    expect(psk1).not.toEqual(pskOther);
  });

  it("rejects handshake_h2c received before hello", async () => {
    class PrematureH2CSocket extends EventTarget {
      readyState = 1;
      closed = false;
      constructor(_url: string) {
        super();
        queueMicrotask(() => {
          this.dispatchEvent(
            new MessageEvent("message", {
              data: JSON.stringify({ type: "handshake_h2c", payload: "{}" })
            })
          );
        });
      }
      send() {}
      close() {
        this.closed = true;
        this.readyState = 3;
      }
    }
    vi.stubGlobal("WebSocket", PrematureH2CSocket);
    await expect(
      E2ERelayClient.connect("https://relay.teamva.test", "tun-early", "pass-123")
    ).rejects.toThrow(/before hello/i);
  });

  it("rejects pending requests and closes socket on error envelope or decrypt failure", async () => {
    const keyBytes = await derivePSK("tun-err", "passphrase-123");
    const key = await crypto.subtle.importKey("raw", keyBytes.buffer as ArrayBuffer, "AES-GCM", false, [
      "encrypt",
      "decrypt"
    ]);
    const enc = new TextEncoder();
    const cipher = new E2ESessionCipher("tun-err", "cli_1", key, key, enc.encode("C2H\0"), enc.encode("H2C\0"));
    class MockSocket extends EventTarget {
      static OPEN = 1;
      readyState = 1;
      closed = false;
      send() {}
      close() {
        this.closed = true;
        this.readyState = 3;
      }
    }
    vi.stubGlobal("WebSocket", MockSocket);
    const ws = new MockSocket();
    const client = new (E2ERelayClient as unknown as {
      new (id: string, ws: WebSocket, cipher: E2ESessionCipher): E2ERelayClient;
    })("cli_1", ws as unknown as WebSocket, cipher);

    const pending = client.request("GET", "/v1/projects");
    ws.dispatchEvent(
      new MessageEvent("message", {
        data: JSON.stringify({ type: "error", payload: "host disconnected" })
      })
    );
    await expect(pending).rejects.toThrow(/host disconnected/i);
    expect(ws.closed).toBe(true);
  });

  it("resets event type on blank lines without data and preserves lastEventId in RelayEventSource", async () => {
    let onChunkHandler: ((chunk: string) => void) | null = null;
    const fakeClient = {
      openSSE: vi.fn(async (_path: string, handlers: { onChunk: (data: string) => void; onClose: () => void }) => {
        onChunkHandler = handlers.onChunk;
        return () => {};
      })
    } as unknown as E2ERelayClient;

    const es = new RelayEventSource(fakeClient, "/v1/events");
    const received: Array<{ type: string; data: string; lastEventId: string }> = [];
    es.addEventListener("message", (ev) => {
      const m = ev as MessageEvent;
      received.push({ type: m.type, data: m.data, lastEventId: m.lastEventId });
    });
    es.addEventListener("custom", (ev) => {
      const m = ev as MessageEvent;
      received.push({ type: m.type, data: m.data, lastEventId: m.lastEventId });
    });

    await vi.waitFor(() => expect(onChunkHandler).not.toBeNull());
    // Event header with no data followed by blank line must reset currentEvent to "message".
    onChunkHandler!("event: custom\n\nid: 42\ndata: hello\n\n");
    expect(received).toEqual([{ type: "message", data: "hello", lastEventId: "42" }]);
    es.close();
  });
});
