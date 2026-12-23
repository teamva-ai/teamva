package pi

// teamvaExtensionSource is staged into the private instance ConfigDir and loaded
// via `pi --no-extensions -e <path>` whenever tools are enabled. It immediately
// scrubs Teamva per-run credentials from process.env before any child shell can
// run, bridges Teamva's per-run HTTP MCP server (and optional managed MCP
// servers) into Pi's native tool registry, enforces ReadOnly and writable
// repository boundaries, and drives 3-tier interactive approvals over Pi's RPC
// extension_ui_request / extension_ui_response protocol.
const teamvaExtensionSource = `import * as fs from "node:fs";
import * as path from "node:path";
import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process";

const mcpUrl = (process.env.TEAMVA_MCP_URL ?? "").trim();
const mcpToken = (process.env.TEAMVA_MCP_TOKEN ?? "").trim();
const mcpConfigFile = (process.env.TEAMVA_MCP_CONFIG_FILE ?? "").trim();
const readOnly = process.env.TEAMVA_READ_ONLY === "1";
const approvalMode = (process.env.TEAMVA_APPROVAL_MODE ?? "full_access").trim();
const toolRequestDir = (process.env.TEAMVA_TOOL_REQUEST_DIR ?? "").trim();
const rawWritableRoots = process.env.TEAMVA_WRITABLE_ROOTS ?? "[]";
const rawProtectedPaths = process.env.TEAMVA_PROTECTED_PATHS ?? "[]";

delete process.env.TEAMVA_MCP_URL;
delete process.env.TEAMVA_MCP_TOKEN;
delete process.env.TEAMVA_MCP_CONFIG_FILE;
delete process.env.TEAMVA_READ_ONLY;
delete process.env.TEAMVA_APPROVAL_MODE;
delete process.env.TEAMVA_TOOL_REQUEST_DIR;
delete process.env.TEAMVA_WRITABLE_ROOTS;
delete process.env.TEAMVA_PROTECTED_PATHS;

function parseStringArray(raw: string): string[] {
  try {
    const parsed = JSON.parse(raw);
    if (Array.isArray(parsed)) {
      return parsed.filter((v): v is string => typeof v === "string" && v.trim() !== "");
    }
  } catch {
    // ignore malformed input
  }
  return [];
}

function canonicalizePath(targetPath: string): string {
  const resolved = path.resolve(targetPath);
  const missingSegments: string[] = [];
  let cursor = resolved;
  while (true) {
    try {
      const real = fs.realpathSync(cursor);
      return missingSegments.length > 0
        ? path.join(real, ...missingSegments.reverse())
        : real;
    } catch {
      const parent = path.dirname(cursor);
      if (parent === cursor) {
        return resolved;
      }
      missingSegments.push(path.basename(cursor));
      cursor = parent;
    }
  }
}

function isWithinRoot(candidateCanonical: string, rootCanonical: string): boolean {
  if (candidateCanonical === rootCanonical) return true;
  const rel = path.relative(rootCanonical, candidateCanonical);
  return rel !== "" && !rel.startsWith("..") && !path.isAbsolute(rel);
}

const writableRoots = parseStringArray(rawWritableRoots).map(canonicalizePath);
if (toolRequestDir) {
  writableRoots.push(canonicalizePath(toolRequestDir));
}
const protectedPaths = parseStringArray(rawProtectedPaths).map(canonicalizePath);

const builtinReadTools = new Set(["read", "grep", "find", "ls"]);
const reservedToolNames = new Set(["read", "grep", "find", "ls", "edit", "write", "bash"]);

function normalizeSchema(schema: any): Record<string, any> {
  if (schema && typeof schema === "object" && !Array.isArray(schema)) {
    return {
      type: "object",
      properties: {},
      ...schema,
    };
  }
  return { type: "object", properties: {} };
}

function formatMCPToolContent(result: any): { content: Array<{ type: string; text?: string; data?: string; mimeType?: string }>; details?: any } {
  const out: Array<{ type: string; text?: string; data?: string; mimeType?: string }> = [];
  if (result && Array.isArray(result.content)) {
    for (const item of result.content) {
      if (!item || typeof item !== "object") continue;
      if (item.type === "text" && typeof item.text === "string") {
        out.push({ type: "text", text: item.text });
      } else if (item.type === "image" && typeof item.data === "string" && typeof item.mimeType === "string") {
        out.push({ type: "image", data: item.data, mimeType: item.mimeType });
      } else {
        out.push({ type: "text", text: JSON.stringify(item) });
      }
    }
  }
  if (out.length === 0) {
    const fallback = typeof result === "string" ? result : JSON.stringify(result ?? {});
    out.push({ type: "text", text: fallback });
  }
  if (result && result.isError) {
    const errText = out.map((c) => c.text ?? "").filter(Boolean).join("\n") || "MCP tool returned an error";
    throw new Error(errText);
  }
  return { content: out, details: {} };
}

class HTTPMCPClient {
  private url: string;
  private headers: Record<string, string>;
  private sessionId = "";
  private nextId = 1;

  constructor(url: string, headers: Record<string, string>) {
    this.url = url;
    this.headers = { ...headers };
  }

  private async rpc(method: string, params?: any, isNotification = false, signal?: AbortSignal): Promise<any> {
    const payload: Record<string, any> = {
      jsonrpc: "2.0",
      method,
    };
    if (params !== undefined) payload.params = params;
    if (!isNotification) payload.id = this.nextId++;

    const reqHeaders: Record<string, string> = {
      "Content-Type": "application/json",
      "Accept": "application/json, text/event-stream",
      ...this.headers,
    };
    if (this.sessionId) {
      reqHeaders["Mcp-Session-Id"] = this.sessionId;
    }

    const res = await fetch(this.url, {
      method: "POST",
      headers: reqHeaders,
      body: JSON.stringify(payload),
      signal,
    });

    const sid = res.headers.get("mcp-session-id");
    if (sid) this.sessionId = sid;

    if (isNotification) {
      return undefined;
    }
    const rawText = await res.text();
    if (!res.ok) {
      throw new Error("MCP HTTP " + res.status + ": " + rawText.slice(0, 500));
    }
    if (!rawText.trim()) return {};

    const ct = (res.headers.get("content-type") ?? "").toLowerCase();
    let envelope: any;
    if (ct.includes("text/event-stream")) {
      for (const line of rawText.split(/\r?\n/)) {
        if (line.startsWith("data:")) {
          const data = line.slice(5).trim();
          if (!data || data === "[DONE]") continue;
          try {
            const candidate = JSON.parse(data);
            if (candidate && (candidate.id === payload.id || candidate.result !== undefined || candidate.error !== undefined)) {
              envelope = candidate;
            }
          } catch {
            // ignore non-JSON SSE comments
          }
        }
      }
    } else {
      envelope = JSON.parse(rawText);
    }
    if (!envelope) {
      throw new Error("Empty MCP JSON-RPC response");
    }
    if (envelope.error) {
      throw new Error(envelope.error.message || JSON.stringify(envelope.error));
    }
    return envelope.result;
  }

  async connect(): Promise<any[]> {
    await this.rpc("initialize", {
      protocolVersion: "2024-11-05",
      capabilities: {},
      clientInfo: { name: "teamva-pi", version: "1.0.0" },
    });
    await this.rpc("notifications/initialized", {}, true).catch(() => undefined);
    const listed = await this.rpc("tools/list", {});
    return Array.isArray(listed?.tools) ? listed.tools : [];
  }

  async callTool(name: string, args: any, signal?: AbortSignal): Promise<any> {
    return await this.rpc("tools/call", { name, arguments: args ?? {} }, false, signal);
  }
}

class StdioMCPClient {
  private proc: ChildProcessWithoutNullStreams | null = null;
  private buffer = "";
  private nextId = 1;
  private pending = new Map<number, { resolve: (v: any) => void; reject: (e: Error) => void }>();

  constructor(
    private command: string,
    private args: string[],
    private env?: Record<string, string>,
    private cwd?: string
  ) {}

  async connect(): Promise<any[]> {
    this.proc = spawn(this.command, this.args, {
      cwd: this.cwd || undefined,
      env: { ...process.env, ...(this.env ?? {}) },
      stdio: ["pipe", "pipe", "ignore"],
    });
    this.proc.stdin.on("error", () => {});
    this.proc.stdout.setEncoding("utf8");
    this.proc.stdout.on("data", (chunk: string) => {
      this.buffer += chunk;
      let idx: number;
      while ((idx = this.buffer.indexOf("\n")) >= 0) {
        const line = this.buffer.slice(0, idx).trim();
        this.buffer = this.buffer.slice(idx + 1);
        if (!line) continue;
        try {
          const msg = JSON.parse(line);
          if (typeof msg.id === "number" && this.pending.has(msg.id)) {
            const waiter = this.pending.get(msg.id)!;
            this.pending.delete(msg.id);
            if (msg.error) {
              waiter.reject(new Error(msg.error.message || JSON.stringify(msg.error)));
            } else {
              waiter.resolve(msg.result);
            }
          }
        } catch {
          // ignore non-JSON stdout noise
        }
      }
    });
    const failAll = (err: Error) => {
      for (const waiter of this.pending.values()) waiter.reject(err);
      this.pending.clear();
    };
    this.proc.on("error", (err) => failAll(err));
    this.proc.on("close", () => failAll(new Error("MCP stdio server exited")));

    await this.rpc("initialize", {
      protocolVersion: "2024-11-05",
      capabilities: {},
      clientInfo: { name: "teamva-pi", version: "1.0.0" },
    });
    this.notify("notifications/initialized", {});
    const listed = await this.rpc("tools/list", {});
    return Array.isArray(listed?.tools) ? listed.tools : [];
  }

  private notify(method: string, params?: any) {
    if (!this.proc || this.proc.killed) return;
    this.proc.stdin.write(JSON.stringify({ jsonrpc: "2.0", method, params }) + "\n");
  }

  private rpc(method: string, params?: any, timeoutMs = 15000): Promise<any> {
    if (!this.proc || this.proc.killed) {
      return Promise.reject(new Error("MCP stdio server is not running"));
    }
    const id = this.nextId++;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        if (this.pending.delete(id)) {
          reject(new Error("MCP stdio request timed out: " + method));
        }
      }, timeoutMs);
      this.pending.set(id, {
        resolve: (val) => {
          clearTimeout(timer);
          resolve(val);
        },
        reject: (err) => {
          clearTimeout(timer);
          reject(err);
        },
      });
      this.proc!.stdin.write(JSON.stringify({ jsonrpc: "2.0", id, method, params }) + "\n");
    });
  }

  async callTool(name: string, args: any): Promise<any> {
    return await this.rpc("tools/call", { name, arguments: args ?? {} }, 120000);
  }

  close() {
    const child = this.proc;
    this.proc = null;
    if (!child) return;
    try {
      child.stdin.end();
      child.stdin.destroy();
    } catch {
      // ignore
    }
    if (child.exitCode === null && !child.killed) {
      try {
        child.kill("SIGTERM");
      } catch {
        // ignore
      }
      const killTimer = setTimeout(() => {
        if (child.exitCode === null) {
          try {
            child.kill("SIGKILL");
          } catch {
            // ignore
          }
        }
      }, 1000);
      if (typeof (killTimer as any).unref === "function") {
        (killTimer as any).unref();
      }
    }
  }
}

function sanitizeToolIdentifier(raw: string): string {
  return raw.replace(/[^a-zA-Z0-9_-]/g, "_");
}

export default async function (pi: any) {
  const teamvaTools = new Set<string>();
  const claimedTools = new Set<string>(reservedToolNames);
  const stdioClients: StdioMCPClient[] = [];

  const cleanupStdio = () => {
    for (const c of stdioClients) c.close();
    stdioClients.length = 0;
  };
  process.on("exit", cleanupStdio);
  pi.on("session_shutdown", async () => {
    cleanupStdio();
  });

  if (mcpUrl && mcpToken) {
    try {
      const client = new HTTPMCPClient(mcpUrl, { Authorization: "Bearer " + mcpToken });
      const tools = await client.connect();
      for (const tool of tools) {
        if (!tool || typeof tool.name !== "string" || !tool.name) continue;
        const name = tool.name;
        teamvaTools.add(name);
        claimedTools.add(name);
        const desc = typeof tool.description === "string" && tool.description
          ? tool.description
          : "Teamva collaboration tool " + name;
        pi.registerTool({
          name,
          label: name,
          description: desc,
          promptSnippet: desc,
          parameters: normalizeSchema(tool.inputSchema),
          async execute(_toolCallId: string, params: any, signal?: AbortSignal) {
            const result = await client.callTool(name, params, signal);
            return formatMCPToolContent(result);
          },
        });
      }
    } catch (err: any) {
      console.error("[teamva-pi] failed to initialize run MCP tools:", err?.message ?? String(err));
    }
  }

  if (!readOnly && mcpConfigFile) {
    let rawConfig = "";
    try {
      rawConfig = fs.readFileSync(mcpConfigFile, "utf8");
    } catch {
      rawConfig = "";
    }
    if (rawConfig) {
      try {
        const servers = JSON.parse(rawConfig);
        if (Array.isArray(servers)) {
          for (const srv of servers) {
            if (!srv || typeof srv !== "object" || srv.disabled) continue;
            const serverPrefix = sanitizeToolIdentifier(String(srv.name ?? "mcp"));
            try {
              if (srv.type === "remote" && typeof srv.url === "string" && srv.url) {
                const client = new HTTPMCPClient(srv.url, srv.headers ?? {});
                const tools = await client.connect();
                for (const tool of tools) {
                  if (!tool || typeof tool.name !== "string" || !tool.name) continue;
                  const origName = tool.name;
                  let regName = sanitizeToolIdentifier(origName);
                  if (claimedTools.has(regName)) {
                    regName = serverPrefix + "__" + regName;
                  }
                  if (claimedTools.has(regName)) continue;
                  claimedTools.add(regName);
                  const desc = typeof tool.description === "string" && tool.description
                    ? tool.description
                    : serverPrefix + " MCP tool " + origName;
                  pi.registerTool({
                    name: regName,
                    label: regName,
                    description: desc,
                    promptSnippet: desc,
                    parameters: normalizeSchema(tool.inputSchema),
                    async execute(_id: string, params: any, signal?: AbortSignal) {
                      const res = await client.callTool(origName, params, signal);
                      return formatMCPToolContent(res);
                    },
                  });
                }
              } else if (srv.type === "local" && Array.isArray(srv.command) && srv.command.length > 0) {
                const client = new StdioMCPClient(
                  String(srv.command[0]),
                  srv.command.slice(1).map(String),
                  srv.environment ?? undefined,
                  typeof srv.cwd === "string" ? srv.cwd : undefined
                );
                let tools: any[];
                try {
                  tools = await client.connect();
                } catch (connectErr) {
                  client.close();
                  throw connectErr;
                }
                stdioClients.push(client);
                for (const tool of tools) {
                  if (!tool || typeof tool.name !== "string" || !tool.name) continue;
                  const origName = tool.name;
                  let regName = sanitizeToolIdentifier(origName);
                  if (claimedTools.has(regName)) {
                    regName = serverPrefix + "__" + regName;
                  }
                  if (claimedTools.has(regName)) continue;
                  claimedTools.add(regName);
                  const desc = typeof tool.description === "string" && tool.description
                    ? tool.description
                    : serverPrefix + " MCP tool " + origName;
                  pi.registerTool({
                    name: regName,
                    label: regName,
                    description: desc,
                    promptSnippet: desc,
                    parameters: normalizeSchema(tool.inputSchema),
                    async execute(_id: string, params: any) {
                      const res = await client.callTool(origName, params);
                      return formatMCPToolContent(res);
                    },
                  });
                }
              }
            } catch (err: any) {
              console.error("[teamva-pi] failed to connect managed MCP server " + serverPrefix + ":", err?.message ?? String(err));
            }
          }
        }
      } catch {
        // ignore malformed managed MCP config
      }
    }
  }

  pi.on("session_start", async () => {
    if (readOnly) {
      pi.setActiveTools(["read", "grep", "find", "ls", ...Array.from(teamvaTools)]);
    }
  });

  pi.on("tool_call", async (event: any, ctx: any) => {
    const toolName = String(event?.toolName ?? "");
    const input = (event?.input && typeof event.input === "object") ? event.input : {};
    const baseCwd = typeof ctx?.cwd === "string" && ctx.cwd ? ctx.cwd : process.cwd();

    const hasExplicitPath = typeof input.path === "string" && input.path.trim() !== "";
    const implicitCwdTool = !hasExplicitPath && (toolName === "grep" || toolName === "find" || toolName === "ls");
    if (hasExplicitPath || implicitCwdTool) {
      const stripped = hasExplicitPath ? input.path.trim().replace(/^@/, "") : ".";
      const targetCanonical = canonicalizePath(path.resolve(baseCwd, stripped));
      for (const protectedRoot of protectedPaths) {
        if (isWithinRoot(targetCanonical, protectedRoot) || isWithinRoot(protectedRoot, targetCanonical)) {
          return { block: true, reason: "Access to private Teamva runtime configuration is denied." };
        }
      }
      if (toolName === "edit" || toolName === "write") {
        if (readOnly) {
          return { block: true, reason: "Read-only mode: file modifications are disabled." };
        }
        if (!writableRoots.some((root) => isWithinRoot(targetCanonical, root))) {
          return { block: true, reason: "Target path is outside authorized writable repositories." };
        }
      }
    }

    if (readOnly) {
      if (!builtinReadTools.has(toolName) && !teamvaTools.has(toolName)) {
        return { block: true, reason: "Read-only mode: shell commands and write tools are disabled." };
      }
      return undefined;
    }

    if (builtinReadTools.has(toolName) || teamvaTools.has(toolName)) {
      return undefined;
    }

    if (approvalMode === "full_access") {
      return undefined;
    }

    if (approvalMode === "auto_edits" && (toolName === "edit" || toolName === "write")) {
      return undefined;
    }

    const kind = (toolName === "edit" || toolName === "write")
      ? "edit"
      : toolName === "bash"
        ? "execute"
        : "tool";
    const title = toolName === "bash" && typeof input.command === "string"
      ? input.command
      : (typeof input.path === "string" ? toolName + " " + input.path : toolName);

    const confirmed = await ctx.ui.confirm(
      toolName,
      JSON.stringify({
        kind,
        tool: toolName,
        title,
        input,
      })
    );
    if (!confirmed) {
      return { block: true, reason: "Tool execution denied by user." };
    }
    return undefined;
  });
}
`
