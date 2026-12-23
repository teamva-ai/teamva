/**
 * Browser-side End-to-End Encrypted (E2E) Relay client using native WebCrypto:
 * X25519 ephemeral ECDH + PSK mutual authentication + HKDF-SHA256 + AES-256-GCM.
 *
 * Byte-for-byte compatible with:
 * - Rust blind relay & native proxy (`relay/src/crypto.rs`)
 * - Go host relay manager (`server/internal/relay/crypto.go`)
 */

import { bumpRelayState, trackRelayState } from "./relayState.svelte";

const textEncoder = new TextEncoder();
const textDecoder = new TextDecoder();

export interface RelayEnvelope {
  type: "hello" | "handshake_c2h" | "handshake_h2c" | "cipher" | "close" | "error" | "ping" | "pong";
  client_id?: string;
  payload?: string;
}

export interface TunnelMessage {
  op: "http_req" | "http_res" | "sse_open" | "sse_chunk" | "sse_close";
  id: string;
  method?: string;
  path?: string;
  status?: number;
  headers?: Record<string, string>;
  body_b64?: string;
  data?: string;
  error?: string;
}

function bytesToBase64(bytes: Uint8Array): string {
  let binary = "";
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i]);
  }
  return btoa(binary);
}

function base64ToBytes(b64: string): Uint8Array {
  const binary = atob(b64);
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    out[i] = binary.charCodeAt(i);
  }
  return out;
}

function concatBytes(...parts: Uint8Array[]): Uint8Array {
  const total = parts.reduce((sum, p) => sum + p.length, 0);
  const out = new Uint8Array(total);
  let offset = 0;
  for (const part of parts) {
    out.set(part, offset);
    offset += part.length;
  }
  return out;
}

function encodeU64BE(n: number): Uint8Array {
  const buf = new Uint8Array(8);
  new DataView(buf.buffer).setBigUint64(0, BigInt(n), false);
  return buf;
}

function toArrayBuffer(bytes: Uint8Array): ArrayBuffer {
  const copy = new Uint8Array(bytes.byteLength);
  copy.set(bytes);
  return copy.buffer;
}

function constantTimeEqual(a: Uint8Array, b: Uint8Array): boolean {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= a[i] ^ b[i];
  return diff === 0;
}

async function sha256(data: Uint8Array): Promise<Uint8Array> {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", toArrayBuffer(data)));
}

async function hmacSha256(keyBytes: Uint8Array, data: Uint8Array): Promise<Uint8Array> {
  const key = await crypto.subtle.importKey(
    "raw",
    toArrayBuffer(keyBytes),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["sign"]
  );
  return new Uint8Array(await crypto.subtle.sign("HMAC", key, toArrayBuffer(data)));
}

async function hkdfExpand64(
  ikm: Uint8Array,
  salt: Uint8Array,
  info: Uint8Array
): Promise<[Uint8Array, Uint8Array]> {
  const baseKey = await crypto.subtle.importKey("raw", toArrayBuffer(ikm), "HKDF", false, ["deriveBits"]);
  const bits = await crypto.subtle.deriveBits(
    { name: "HKDF", hash: "SHA-256", salt: toArrayBuffer(salt), info: toArrayBuffer(info) },
    baseKey,
    512
  );
  const bytes = new Uint8Array(bits);
  return [bytes.slice(0, 32), bytes.slice(32, 64)];
}

export async function derivePSK(tunnelId: string, passphrase: string): Promise<Uint8Array> {
  const baseKey = await crypto.subtle.importKey(
    "raw",
    toArrayBuffer(textEncoder.encode(passphrase)),
    "PBKDF2",
    false,
    ["deriveBits"]
  );
  const salt = textEncoder.encode(`teamva-e2e-v1-psk:${tunnelId}`);
  const bits = await crypto.subtle.deriveBits(
    { name: "PBKDF2", hash: "SHA-256", salt: toArrayBuffer(salt), iterations: 100_000 },
    baseKey,
    256
  );
  return new Uint8Array(bits);
}

export class E2ESessionCipher {
  private txSeq = 0;
  private rxSeq = 0;

  constructor(
    private readonly tunnelId: string,
    private readonly clientId: string,
    private readonly txKey: CryptoKey,
    private readonly rxKey: CryptoKey,
    private readonly txPrefix: Uint8Array,
    private readonly rxPrefix: Uint8Array
  ) {}

  async encrypt(plaintext: Uint8Array): Promise<string> {
    const seq = ++this.txSeq;
    const nonce = concatBytes(this.txPrefix, encodeU64BE(seq));
    const aad = textEncoder.encode(`${this.tunnelId}:${this.clientId}:${seq}`);
    const ct = new Uint8Array(
      await crypto.subtle.encrypt(
        { name: "AES-GCM", iv: toArrayBuffer(nonce), additionalData: toArrayBuffer(aad) },
        this.txKey,
        toArrayBuffer(plaintext)
      )
    );
    return bytesToBase64(concatBytes(encodeU64BE(seq), ct));
  }

  async decrypt(payloadB64: string): Promise<Uint8Array> {
    const raw = base64ToBytes(payloadB64);
    if (raw.length < 8 + 16) throw new Error("Encrypted frame too short");
    const seq = Number(new DataView(raw.buffer, raw.byteOffset, 8).getBigUint64(0, false));
    if (seq <= this.rxSeq) throw new Error("Replayed or out-of-order frame detected");
    const nonce = concatBytes(this.rxPrefix, encodeU64BE(seq));
    const aad = textEncoder.encode(`${this.tunnelId}:${this.clientId}:${seq}`);
    const pt = new Uint8Array(
      await crypto.subtle.decrypt(
        { name: "AES-GCM", iv: toArrayBuffer(nonce), additionalData: toArrayBuffer(aad) },
        this.rxKey,
        toArrayBuffer(raw.slice(8))
      )
    );
    this.rxSeq = seq;
    return pt;
  }
}

export async function startBrowserHandshake(tunnelId: string, passphrase: string) {
  const psk = await derivePSK(tunnelId, passphrase);
  const kp = (await crypto.subtle.generateKey({ name: "X25519" }, true, ["deriveBits"])) as CryptoKeyPair;
  const cPub = new Uint8Array(await crypto.subtle.exportKey("raw", kp.publicKey));
  const cNonce = crypto.getRandomValues(new Uint8Array(16));
  const cProof = await hmacSha256(
    psk,
    concatBytes(textEncoder.encode("c2h"), textEncoder.encode(tunnelId), cPub, cNonce)
  );

  return {
    c2h: {
      c_pub: bytesToBase64(cPub),
      c_nonce: bytesToBase64(cNonce),
      c_proof: bytesToBase64(cProof)
    },
    async finish(
      clientId: string,
      h2c: { h_pub: string; h_nonce: string; h_proof: string }
    ): Promise<E2ESessionCipher> {
      const hPub = base64ToBytes(h2c.h_pub);
      const hNonce = base64ToBytes(h2c.h_nonce);
      const hProof = base64ToBytes(h2c.h_proof);
      const transcript = await sha256(
        concatBytes(textEncoder.encode("teamva-e2e-v1"), textEncoder.encode(tunnelId), cPub, cNonce, hPub, hNonce)
      );
      const expected = await hmacSha256(psk, concatBytes(textEncoder.encode("h2c"), transcript));
      if (!constantTimeEqual(expected, hProof)) {
        throw new Error("Host authentication failed: wrong passphrase or MITM detected");
      }
      const peerKey = await crypto.subtle.importKey("raw", toArrayBuffer(hPub), { name: "X25519" }, false, []);
      const shared = new Uint8Array(
        await crypto.subtle.deriveBits({ name: "X25519", public: peerKey }, kp.privateKey, 256)
      );
      const [keyC2H, keyH2C] = await hkdfExpand64(
        concatBytes(shared, psk),
        transcript,
        textEncoder.encode("teamva-e2e-v1-keys")
      );
      const txKey = await crypto.subtle.importKey("raw", toArrayBuffer(keyC2H), "AES-GCM", false, ["encrypt"]);
      const rxKey = await crypto.subtle.importKey("raw", toArrayBuffer(keyH2C), "AES-GCM", false, ["decrypt"]);
      return new E2ESessionCipher(
        tunnelId,
        clientId,
        txKey,
        rxKey,
        textEncoder.encode("C2H\0"),
        textEncoder.encode("H2C\0")
      );
    }
  };
}

export class E2ERelayClient {
  private nextReq = 0;
  private txChain: Promise<void> = Promise.resolve();
  private rxChain: Promise<void> = Promise.resolve();
  private pendingHttp = new Map<string, { resolve: (m: TunnelMessage) => void; reject: (e: Error) => void }>();
  private pendingSse = new Map<string, { onChunk: (data: string) => void; onClose: (err?: string) => void }>();
  private pingTimer: ReturnType<typeof setInterval> | undefined;
  private lastActivityAt = Date.now();
  private closed = false;

  private constructor(
    public readonly clientId: string,
    private readonly ws: WebSocket,
    private readonly cipher: E2ESessionCipher
  ) {
    this.pingTimer = setInterval(() => {
      if (Date.now() - this.lastActivityAt > 75_000) {
        this.failConnection(new Error("E2E relay connection timed out"));
        return;
      }
      if (this.ws.readyState === WebSocket.OPEN) {
        try {
          this.ws.send(JSON.stringify({ type: "ping", client_id: this.clientId }));
        } catch {
          // Ignore send errors; close event will clean up.
        }
      }
    }, 25_000);
    ws.addEventListener("message", (event) => {
      this.lastActivityAt = Date.now();
      const data = String(event.data);
      this.rxChain = this.rxChain
        .then(() => this.onMessage(data))
        .catch((err) => {
          this.failConnection(err instanceof Error ? err : new Error(String(err)));
        });
    });
    ws.addEventListener("close", () => {
      this.failConnection(new Error("E2E relay connection closed"), false);
    });
  }

  private failConnection(err: Error, closeSocket = true) {
    if (this.pingTimer !== undefined) {
      clearInterval(this.pingTimer);
      this.pingTimer = undefined;
    }
    for (const slot of this.pendingHttp.values()) slot.reject(err);
    this.pendingHttp.clear();
    for (const slot of this.pendingSse.values()) slot.onClose(err.message);
    this.pendingSse.clear();
    if (activeRelayClient === this) {
      activeRelayClient = null;
      notifyRelayListeners();
    }
    if (closeSocket && !this.closed) {
      this.closed = true;
      try {
        this.ws.close();
      } catch {
        // Ignore close errors on already-closed sockets.
      }
    } else {
      this.closed = true;
    }
  }

  private enqueueSend(plain: Uint8Array): Promise<void> {
    const task = this.txChain.then(async () => {
      const payload = await this.cipher.encrypt(plain);
      this.ws.send(JSON.stringify({ type: "cipher", client_id: this.clientId, payload }));
    });
    this.txChain = task.catch(() => {});
    return task;
  }

  static async connect(relayUrl: string, tunnelId: string, passphrase: string): Promise<E2ERelayClient> {
    const trimmed = relayUrl.replace(/\/+$/, "");
    const wsUrl =
      trimmed.replace(/^https:/, "wss:").replace(/^http:/, "ws:") +
      `/ws/client?tunnel=${encodeURIComponent(tunnelId)}`;
    const handshake = await startBrowserHandshake(tunnelId, passphrase);
    const ws = new WebSocket(wsUrl);

    return new Promise((resolve, reject) => {
      let clientId = "";
      let settled = false;
      const connectTimer = setTimeout(() => {
        fail(new Error("E2E relay handshake timed out"));
        ws.close();
      }, 15_000);
      const cleanup = () => {
        clearTimeout(connectTimer);
        ws.removeEventListener("message", onMessage);
        ws.removeEventListener("error", onError);
        ws.removeEventListener("close", onClose);
      };
      const fail = (err: Error) => {
        if (settled) return;
        settled = true;
        cleanup();
        reject(err);
      };
      const onError = () => fail(new Error("Failed to connect to E2E relay"));
      const onClose = () => fail(new Error("Relay WebSocket closed before handshake"));
      const onMessage = async (ev: MessageEvent) => {
        try {
          const env = JSON.parse(String(ev.data)) as RelayEnvelope;
          if (env.type === "hello" && env.client_id) {
            clientId = env.client_id;
            ws.send(
              JSON.stringify({
                type: "handshake_c2h",
                client_id: clientId,
                payload: JSON.stringify(handshake.c2h)
              })
            );
          } else if (env.type === "error") {
            fail(new Error(env.payload || "Host rejected handshake"));
            ws.close();
          } else if (env.type === "handshake_h2c" && env.payload) {
            if (!clientId) {
              fail(new Error("Received handshake_h2c before hello"));
              ws.close();
              return;
            }
            const h2c = JSON.parse(env.payload) as { h_pub: string; h_nonce: string; h_proof: string };
            const cipher = await handshake.finish(clientId, h2c);
            if (settled) return;
            settled = true;
            cleanup();
            resolve(new E2ERelayClient(clientId, ws, cipher));
          }
        } catch (err) {
          fail(err instanceof Error ? err : new Error(String(err)));
          ws.close();
        }
      };
      ws.addEventListener("error", onError);
      ws.addEventListener("close", onClose);
      ws.addEventListener("message", onMessage);
    });
  }

  private async onMessage(raw: string) {
    const env = JSON.parse(raw) as RelayEnvelope;
    if (env.type === "error") {
      this.failConnection(new Error(env.payload || "E2E relay error"));
      return;
    }
    if (env.type === "close") {
      this.failConnection(new Error(env.payload || "E2E relay closed by peer"));
      return;
    }
    if (env.type !== "cipher" || !env.payload) return;
    let pt: Uint8Array;
    try {
      pt = await this.cipher.decrypt(env.payload);
    } catch (err) {
      this.failConnection(err instanceof Error ? err : new Error(String(err)));
      return;
    }
    const msg = JSON.parse(textDecoder.decode(pt)) as TunnelMessage;
    if (msg.op === "http_res") {
      const slot = this.pendingHttp.get(msg.id);
      if (slot) {
        this.pendingHttp.delete(msg.id);
        slot.resolve(msg);
      }
    } else if (msg.op === "sse_chunk") {
      this.pendingSse.get(msg.id)?.onChunk(msg.data ?? "");
    } else if (msg.op === "sse_close") {
      const slot = this.pendingSse.get(msg.id);
      if (slot) {
        this.pendingSse.delete(msg.id);
        slot.onClose(msg.error || undefined);
      }
    }
  }

  async request(
    method: string,
    path: string,
    options?: {
      headers?: Record<string, string>;
      body?: string | Uint8Array;
      signal?: AbortSignal;
      timeoutMs?: number;
    }
  ): Promise<{ status: number; headers: Record<string, string>; body: Uint8Array }> {
    const signal = options?.signal;
    if (signal?.aborted) {
      throw signal.reason instanceof Error
        ? signal.reason
        : new DOMException("The operation was aborted.", "AbortError");
    }
    const timeoutMs = options?.timeoutMs ?? 60_000;
    const id = `r_${++this.nextReq}`;
    const bodyBytes =
      options?.body === undefined
        ? new Uint8Array(0)
        : typeof options.body === "string"
          ? textEncoder.encode(options.body)
          : options.body;
    const plain = textEncoder.encode(
      JSON.stringify({
        op: "http_req",
        id,
        method,
        path,
        headers: options?.headers ?? {},
        body_b64: bytesToBase64(bodyBytes)
      })
    );
    return new Promise((resolve, reject) => {
      let settled = false;
      let timer: ReturnType<typeof setTimeout> | undefined;
      const cleanup = () => {
        if (timer !== undefined) {
          clearTimeout(timer);
          timer = undefined;
        }
        signal?.removeEventListener("abort", onAbort);
      };
      const fail = (err: Error) => {
        if (settled) return;
        settled = true;
        cleanup();
        this.pendingHttp.delete(id);
        reject(err);
      };
      const onAbort = () => {
        fail(
          signal?.reason instanceof Error
            ? signal.reason
            : new DOMException("The operation was aborted.", "AbortError")
        );
      };
      if (signal) {
        if (signal.aborted) {
          onAbort();
          return;
        }
        signal.addEventListener("abort", onAbort, { once: true });
      }
      if (timeoutMs > 0) {
        timer = setTimeout(() => {
          fail(new Error("E2E relay request timed out"));
        }, timeoutMs);
      }
      this.pendingHttp.set(id, {
        resolve: (msg) => {
          if (settled) return;
          settled = true;
          cleanup();
          resolve({
            status: msg.status ?? 200,
            headers: msg.headers ?? {},
            body: msg.body_b64 ? base64ToBytes(msg.body_b64) : new Uint8Array(0)
          });
        },
        reject: (err) => fail(err)
      });
      this.enqueueSend(plain).catch((err) => {
        fail(err instanceof Error ? err : new Error(String(err)));
      });
    });
  }

  /**
   * Fetches a binary resource over the E2E tunnel, automatically falling back
   * to 8 MiB HTTP Range requests when the single-frame 16 MiB cap returns 413.
   */
  async requestBinary(
    path: string,
    options?: { signal?: AbortSignal }
  ): Promise<{ status: number; headers: Record<string, string>; body: Uint8Array }> {
    const first = await this.request("GET", path, { signal: options?.signal });
    if (first.status !== 413) {
      return first;
    }
    const chunkSize = 8 * 1024 * 1024;
    const maxTotalBytes = 128 * 1024 * 1024;
    const chunks: Uint8Array[] = [];
    let offset = 0;
    let totalSize = -1;
    let lastHeaders: Record<string, string> = {};

    while (totalSize < 0 || offset < totalSize) {
      if (offset >= maxTotalBytes) {
        throw new Error("File exceeds 128 MiB browser E2E preview/download limit");
      }
      const end = offset + chunkSize - 1;
      const part = await this.request("GET", path, {
        headers: { Range: `bytes=${offset}-${end}` },
        signal: options?.signal
      });
      if (part.status !== 206 && part.status !== 200) {
        return part;
      }
      lastHeaders = part.headers;
      chunks.push(part.body);
      offset += part.body.byteLength;
      if (part.status === 200 || part.body.byteLength === 0) {
        break;
      }
      const contentRange =
        part.headers["Content-Range"] ?? part.headers["content-range"] ?? "";
      const match = /bytes\s+\d+-\d+\/(\d+)/i.exec(contentRange);
      if (match) {
        totalSize = Number(match[1]);
      } else if (part.body.byteLength < chunkSize) {
        break;
      }
    }

    const merged = new Uint8Array(offset);
    let cursor = 0;
    for (const c of chunks) {
      merged.set(c, cursor);
      cursor += c.byteLength;
    }
    return { status: 200, headers: lastHeaders, body: merged };
  }

  async openSSE(
    path: string,
    handlers: { onChunk: (data: string) => void; onClose: (err?: string) => void },
    headers?: Record<string, string>
  ): Promise<() => void> {
    const id = `s_${++this.nextReq}`;
    this.pendingSse.set(id, handlers);
    const openPlain = textEncoder.encode(JSON.stringify({ op: "sse_open", id, path, headers: headers ?? {} }));
    await this.enqueueSend(openPlain);
    return () => {
      this.pendingSse.delete(id);
      void this.enqueueSend(textEncoder.encode(JSON.stringify({ op: "sse_close", id }))).catch(() => {});
    };
  }

  close() {
    if (this.pingTimer !== undefined) {
      clearInterval(this.pingTimer);
      this.pingTimer = undefined;
    }
    this.closed = true;
    this.ws.close();
  }
}

let activeRelayClient: E2ERelayClient | null = null;
let relayRestoreFlight: Promise<boolean> | null = null;
const relayListeners = new Set<() => void>();

function notifyRelayListeners() {
  bumpRelayState();
  for (const fn of relayListeners) {
    try {
      fn();
    } catch {
      // Ignore listener errors.
    }
  }
}

export function subscribeRelayState(listener: () => void): () => void {
  relayListeners.add(listener);
  return () => {
    relayListeners.delete(listener);
  };
}

const RELAY_MODE_KEY = "teamva:e2e_relay_mode";
const RELAY_SESSION_KEY = "teamva:e2e_relay_session";

export function getActiveRelay(): E2ERelayClient | null {
  trackRelayState();
  return activeRelayClient;
}

export function isRelayActive(): boolean {
  trackRelayState();
  return activeRelayClient !== null;
}

export function wasRelayMode(): boolean {
  trackRelayState();
  try {
    return typeof sessionStorage !== "undefined" && sessionStorage.getItem(RELAY_MODE_KEY) === "1";
  } catch {
    return false;
  }
}

export function saveRelaySessionParams(relayUrl: string, tunnelId: string, passphrase: string) {
  try {
    if (typeof sessionStorage !== "undefined") {
      sessionStorage.setItem(RELAY_MODE_KEY, "1");
      sessionStorage.setItem(
        RELAY_SESSION_KEY,
        JSON.stringify({ relayUrl, tunnelId, passphrase })
      );
    }
  } catch {
    // Ignore storage restrictions.
  }
  notifyRelayListeners();
}

export function clearRelaySessionParams() {
  try {
    if (typeof sessionStorage !== "undefined") {
      sessionStorage.removeItem(RELAY_MODE_KEY);
      sessionStorage.removeItem(RELAY_SESSION_KEY);
    }
  } catch {
    // Ignore storage restrictions.
  }
  notifyRelayListeners();
}

function isRelayAuthFailure(err: unknown): boolean {
  const message = err instanceof Error ? err.message : String(err ?? "");
  return /wrong passphrase|mitm|authentication failed|invalid passphrase|rejected handshake|unauthorized|forbidden|bad proof/i.test(message);
}

export function restoreRelaySessionIfPossible(): Promise<boolean> {
  if (activeRelayClient) return Promise.resolve(true);
  if (relayRestoreFlight) return relayRestoreFlight;
  let saved: { relayUrl?: string; tunnelId?: string; passphrase?: string } | null = null;
  try {
    if (typeof sessionStorage !== "undefined") {
      const raw = sessionStorage.getItem(RELAY_SESSION_KEY);
      if (raw) saved = JSON.parse(raw) as { relayUrl?: string; tunnelId?: string; passphrase?: string };
    }
  } catch {
    saved = null;
  }
  if (!saved?.relayUrl || !saved?.tunnelId || !saved?.passphrase) {
    return Promise.resolve(false);
  }
  const { relayUrl, tunnelId, passphrase } = saved;
  relayRestoreFlight = E2ERelayClient.connect(relayUrl, tunnelId, passphrase)
    .then((client) => {
      setActiveRelay(client);
      return true;
    })
    .catch((err) => {
      // Keep RELAY_MODE_KEY so App.svelte routes back to /relay, and only drop
      // saved credentials on explicit auth/passphrase failure (not transient network errors).
      if (isRelayAuthFailure(err)) {
        try {
          if (typeof sessionStorage !== "undefined") sessionStorage.removeItem(RELAY_SESSION_KEY);
        } catch {
          // Ignore storage restrictions.
        }
      }
      return false;
    })
    .finally(() => {
      relayRestoreFlight = null;
    });
  return relayRestoreFlight;
}

export function setActiveRelay(client: E2ERelayClient | null) {
  if (activeRelayClient && activeRelayClient !== client) {
    activeRelayClient.close();
  }
  activeRelayClient = client;
  try {
    if (typeof sessionStorage !== "undefined") {
      if (client) {
        sessionStorage.setItem(RELAY_MODE_KEY, "1");
      } else {
        sessionStorage.removeItem(RELAY_MODE_KEY);
        sessionStorage.removeItem(RELAY_SESSION_KEY);
      }
    }
  } catch {
    // Ignore storage restrictions.
  }
  notifyRelayListeners();
}

export interface EventSourceLike {
  addEventListener(type: string, listener: EventListenerOrEventListenerObject): void;
  close(): void;
}

/**
 * Minimal EventSource-compatible adapter over an E2ERelayClient SSE stream.
 * Parses standard `event:` and `data:` SSE frames and dispatches MessageEvents.
 */
export class RelayEventSource implements EventSourceLike {
  private target = new EventTarget();
  private stopStream: (() => void) | null = null;
  private closed = false;
  private opened = false;
  private buffer = "";
  private currentEvent = "message";
  private currentData: string[] = [];
  private lastEventId = "";

  constructor(clientOrPromise: E2ERelayClient | Promise<E2ERelayClient | null>, path: string) {
    void Promise.resolve(clientOrPromise)
      .then((client) => {
        if (this.closed) return;
        if (!client) {
          this.target.dispatchEvent(new Event("error"));
          return;
        }
        return client
          .openSSE(path, {
            onChunk: (chunk) => {
              if (this.closed) return;
              if (!this.opened) {
                this.opened = true;
                this.target.dispatchEvent(new Event("open"));
              }
              this.feed(chunk);
            },
            onClose: () => {
              if (this.closed) return;
              this.target.dispatchEvent(new Event("error"));
            }
          })
          .then((stop) => {
            if (this.closed) {
              stop();
              return;
            }
            this.stopStream = stop;
          });
      })
      .catch(() => {
        if (!this.closed) this.target.dispatchEvent(new Event("error"));
      });
  }

  private feed(chunk: string) {
    this.buffer += chunk;
    let newlineIndex = this.buffer.indexOf("\n");
    while (newlineIndex >= 0) {
      const rawLine = this.buffer.slice(0, newlineIndex).replace(/\r$/, "");
      this.buffer = this.buffer.slice(newlineIndex + 1);
      if (rawLine === "") {
        const eventType = this.currentEvent || "message";
        this.currentEvent = "message";
        if (this.currentData.length > 0) {
          const data = this.currentData.join("\n");
          this.currentData = [];
          this.target.dispatchEvent(new MessageEvent(eventType, { data, lastEventId: this.lastEventId }));
        }
      } else if (rawLine.startsWith("event:")) {
        this.currentEvent = rawLine.slice(6).trim();
      } else if (rawLine.startsWith("data:")) {
        const val = rawLine.slice(5);
        this.currentData.push(val.startsWith(" ") ? val.slice(1) : val);
      } else if (rawLine.startsWith("id:")) {
        const val = rawLine.slice(3);
        const trimmed = val.startsWith(" ") ? val.slice(1) : val;
        if (!trimmed.includes("\0")) this.lastEventId = trimmed;
      }
      newlineIndex = this.buffer.indexOf("\n");
    }
  }

  addEventListener(type: string, listener: EventListenerOrEventListenerObject) {
    this.target.addEventListener(type, listener);
  }

  close() {
    if (this.closed) return;
    this.closed = true;
    this.stopStream?.();
    this.stopStream = null;
  }
}

export function createEventSource(url: string): EventSourceLike | null {
  const relay = getActiveRelay();
  if (relay) {
    return new RelayEventSource(relay, url);
  }
  if (wasRelayMode()) {
    return new RelayEventSource(
      restoreRelaySessionIfPossible().then((ok) => (ok ? getActiveRelay() : null)),
      url
    );
  }
  if (typeof EventSource === "undefined") {
    return null;
  }
  return new EventSource(url, { withCredentials: true });
}
