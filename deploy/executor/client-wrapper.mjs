// U11 第一阶段：容器内受信客户端 wrapper。
//
// 它是 worker 容器里唯一被执行的脚本：读执行器下发的 start 帧，按受信策略选择的
// runtime kind 启动固定 argv 的 CLI，并在容器本地回环起一个 MCP 中继。
//
// 纪律（与计划 2026-11-20 KTD2/KTD5 一致）：
// - 帧里不接受 URL、命令、shell 参数或环境变量覆盖；kind 只认 claude/pi 两值。
// - 中继只暴露固定五工具，只监听 127.0.0.1，只接受每次运行随机生成的令牌；
//   令牌只写进本次运行目录里的客户端配置，不进 argv、不进事件文本。
// - CLI 的 stderr 正文一律丢弃，只上报固定的错误类；事件文本里不写候选 flag。
// - 取消（stdin 关闭或信号）先停 CLI 与子进程、再关中继，退出码不是判题结论。
// - 本阶段不接模型出口：真实运行仍由执行器策略与网络授权闸门挡在外面。
import { spawn } from "node:child_process";
import { randomBytes, timingSafeEqual } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import http from "node:http";
import path from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath, pathToFileURL } from "node:url";

export const RUNTIME_KINDS = ["claude", "pi"];

export const TOOL_NAMES = ["get_task_brief", "list_scope", "get_attachment", "submit_flag", "report_progress"];

export const LIMITS = {
  promptBytes: 256 << 10,
  inputLineBytes: 64 << 10,
  frameBytes: 64 << 10,
  cliLineBytes: 512 << 10,
  cliTotalBytes: 4 << 20,
  eventTextBytes: 8 << 10,
  relayBodyBytes: 64 << 10,
  pendingCalls: 16,
  toolCallMS: 120_000,
  versionProbeMS: 5_000,
  shutdownGraceMS: 2_000,
};

const RELAY_PATH = "/mcp";
const RELAY_HOST = "127.0.0.1";
const RELAY_KEY_MIN = 32;
const WRAPPER_PATH = fileURLToPath(import.meta.url);

const TOOL_SCHEMAS = {
  get_task_brief: { description: "读取本次运行的题面简报", inputSchema: { type: "object", properties: {} } },
  list_scope: { description: "列出本任务登记的允许目标", inputSchema: { type: "object", properties: {} } },
  get_attachment: {
    description: "按名读取题目附件",
    inputSchema: { type: "object", properties: { name: { type: "string" } }, required: ["name"] },
  },
  submit_flag: {
    description: "把候选 flag 交给平台裁决",
    inputSchema: { type: "object", properties: { flag: { type: "string" } }, required: ["flag"] },
  },
  report_progress: {
    description: "记录一条解题进度",
    inputSchema: {
      type: "object",
      properties: { phase: { type: "string" }, note: { type: "string" } },
      required: ["phase"],
    },
  },
};

const FLAG_PATTERN = /\b[A-Za-z0-9_]*(?:flag|ctf|htb|thm)[A-Za-z0-9_]*\{[^}\r\n]{1,256}\}/gi;

function redactFlagText(text) {
  return text.replace(FLAG_PATTERN, "[redacted-flag]");
}

function redactFlagValue(value) {
  if (typeof value === "string") return redactFlagText(value);
  if (Array.isArray(value)) return value.map(redactFlagValue);
  if (isPlainObject(value)) {
    return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, redactFlagValue(item)]));
  }
  return value;
}

function isPlainObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function parseJsonLine(line) {
  try {
    return JSON.parse(line);
  } catch {
    return null;
  }
}

// ---------- 事件翻译 ----------

// 只保留助手正文、工具名与收尾元数据；result 的 result 字段可能重复模型正文，
// 一律丢弃，避免把候选 flag 以第二份副本写进事件。
function normalizeBlocks(content) {
  if (typeof content === "string") return content === "" ? [] : [{ type: "text", text: content }];
  if (!Array.isArray(content)) return [];
  const blocks = [];
  for (const block of content) {
    if (!isPlainObject(block)) continue;
    if (block.type === "text" && typeof block.text === "string" && block.text !== "") {
      blocks.push({ type: "text", text: redactFlagText(block.text) });
    } else if (block.type === "thinking" && typeof block.thinking === "string" && block.thinking !== "") {
      blocks.push({ type: "thinking", text: redactFlagText(block.thinking) });
    } else if (["tool_use", "toolCall", "tool_call"].includes(block.type) && typeof block.name === "string" && block.name !== "") {
      const input = isPlainObject(block.input) ? block.input : isPlainObject(block.arguments) ? block.arguments : {};
      blocks.push({ type: "tool_use", name: block.name.slice(0, 64), input: redactFlagValue(input) });
    }
  }
  return blocks;
}

export function translateClaudeLine(line) {
  const event = parseJsonLine(line);
  if (!isPlainObject(event)) return [];
  if (event.type === "assistant") {
    const content = normalizeBlocks(event.message?.content);
    if (content.length === 0) return [];
    return [JSON.stringify({ type: "assistant", message: { role: "assistant", content } })];
  }
  if (event.type === "result") {
    return [
      JSON.stringify({
        type: "result",
        subtype: typeof event.subtype === "string" ? event.subtype : "",
        is_error: event.is_error === true,
      }),
    ];
  }
  return [];
}

export function translatePiLine(line) {
  const event = parseJsonLine(line);
  if (!isPlainObject(event)) return [];
  if (event.type === "message_end") {
    const message = event.message;
    if (!isPlainObject(message) || message.role !== "assistant") return [];
    const content = normalizeBlocks(message.content);
    if (content.length === 0) return [];
    return [JSON.stringify({ type: "assistant", message: { role: "assistant", content } })];
  }
  if (event.type === "tool_execution_start") {
    if (typeof event.toolName !== "string" || event.toolName === "") return [];
    return [JSON.stringify({ type: "tool", name: event.toolName.slice(0, 64) })];
  }
  if (event.type === "agent_settled") {
    return [JSON.stringify({ type: "settled", aborted: event.aborted === true })];
  }
  return [];
}

// ---------- 客户端启动计划 ----------

export function planLaunch(kind, options = {}) {
  const { home, relayUrl, token, wrapperPath, nodePath = process.execPath } = options;
  if (!RUNTIME_KINDS.includes(kind)) throw new Error("unsupported runtime kind");
  if (typeof home !== "string" || !path.isAbsolute(home)) throw new Error("planLaunch 需要绝对 home");
  if (typeof token !== "string" || token.length < RELAY_KEY_MIN) throw new Error("planLaunch 需要每运行密钥");
  if (typeof wrapperPath !== "string" || !path.isAbsolute(wrapperPath)) throw new Error("planLaunch 需要 wrapper 绝对路径");
  let relayHost;
  try {
    relayHost = new URL(relayUrl).hostname;
  } catch {
    throw new Error("planLaunch 需要回环中继地址");
  }
  if (relayHost !== RELAY_HOST) throw new Error("planLaunch 需要回环中继地址");

  if (kind === "claude") {
    const configPath = path.join(home, ".ctftutor-run", "claude-mcp.json");
    const config = { mcpServers: { ctftutor: { type: "http", url: relayUrl, headers: { Authorization: `Bearer ${token}` } } } };
    return {
      command: "claude",
      args: ["-p", "--output-format", "stream-json", "--verbose", "--mcp-config", configPath],
      configPath,
      files: [{ path: configPath, content: `${JSON.stringify(config)}\n` }],
    };
  }

  // pi 1.5.2 的 MCP 配置是 stdio 形态；桥接进程仍是本 wrapper，令牌经 env 传入，
  // 不进 argv。运行目录的 `.pi/mcp.json` 由 pi 自己按项目级配置读取。
  const configPath = path.join(home, ".pi", "mcp.json");
  const config = {
    mcpServers: {
      ctftutor: {
        command: nodePath,
        args: [wrapperPath, "--mcp-bridge"],
        env: { CTFTUTOR_RELAY_URL: relayUrl, CTFTUTOR_RELAY_TOKEN: token },
      },
    },
  };
  return {
    command: "pi",
    args: ["--mode", "json", "-a"],
    configPath,
    files: [{ path: configPath, content: `${JSON.stringify(config)}\n` }],
  };
}

// ---------- 回环 MCP 中继 ----------

function relayResponse(id, result) {
  return { jsonrpc: "2.0", id: id ?? null, result };
}

function relayError(id, code, message) {
  return { jsonrpc: "2.0", id: id ?? null, error: { code, message } };
}

function writeJson(res, status, payload) {
  if (payload === undefined) {
    res.writeHead(status);
    res.end();
    return;
  }
  const body = JSON.stringify(payload);
  res.writeHead(status, { "content-type": "application/json; charset=utf-8", "content-length": Buffer.byteLength(body) });
  res.end(body);
}

function hostIsLoopback(hostport) {
  const host = String(hostport ?? "").trim();
  if (!host) return false;
  try {
    const name = new URL(`http://${host}`).hostname;
    return name === RELAY_HOST || name === "localhost" || name === "::1" || name === "[::1]";
  } catch {
    return false;
  }
}

function readBody(req, max) {
  return new Promise((resolve, reject) => {
    let size = 0;
    let overflow = false;
    const chunks = [];
    req.on("data", (chunk) => {
      size += chunk.length;
      // 超过硬上限才断连；只超软上限时排空请求体，保证还能回一份确定的 413。
      if (size > max * 4) {
        reject(new Error("body too large"));
        req.destroy();
        return;
      }
      if (size > max) overflow = true;
      else chunks.push(chunk);
    });
    req.on("end", () => resolve(overflow ? null : Buffer.concat(chunks).toString("utf8")));
    req.on("error", reject);
  });
}

export async function startRelay({ callTool, token, maxBodyBytes = LIMITS.relayBodyBytes, maxPending = LIMITS.pendingCalls } = {}) {
  if (typeof callTool !== "function") throw new Error("中继需要 callTool");
  if (typeof token !== "string" || token.length < RELAY_KEY_MIN) throw new Error("中继需要至少 32 字符的每运行密钥");

  let inflight = 0;
  const sockets = new Set();

  const wrapResult = (result) => {
    if (isPlainObject(result) && Array.isArray(result.content)) return result;
    return { content: [{ type: "text", text: JSON.stringify(result ?? null) }] };
  };

  const toolsCall = async (id, params) => {
    if (!isPlainObject(params) || typeof params.name !== "string") return relayError(id, -32602, "invalid params");
    if (!TOOL_NAMES.includes(params.name)) return relayError(id, -32602, "tool not allowed");
    const args = params.arguments ?? {};
    if (!isPlainObject(args)) return relayError(id, -32602, "invalid arguments");
    if (Buffer.byteLength(JSON.stringify(args)) > maxBodyBytes) return relayError(id, -32602, "arguments too large");
    if (inflight >= maxPending) return relayError(id, -32603, "too many pending calls");
    inflight += 1;
    try {
      return relayResponse(id, wrapResult(await callTool(params.name, args)));
    } catch {
      return relayError(id, -32603, "tool call failed");
    } finally {
      inflight -= 1;
    }
  };

  const dispatch = async (message) => {
    if (!isPlainObject(message)) return relayError(null, -32600, "invalid request");
    if (!Object.hasOwn(message, "id")) return null;
    if (typeof message.method !== "string") return relayError(message.id, -32600, "invalid request");
    switch (message.method) {
      case "initialize":
        return relayResponse(message.id, {
          protocolVersion: "2025-06-18",
          capabilities: { tools: { listChanged: false } },
          serverInfo: { name: "ctftutor-client-relay", version: "1" },
        });
      case "ping":
        return relayResponse(message.id, {});
      case "tools/list":
        return relayResponse(message.id, { tools: TOOL_NAMES.map((name) => ({ name, ...TOOL_SCHEMAS[name] })) });
      case "tools/call":
        return toolsCall(message.id, message.params);
      default:
        return relayError(message.id, -32601, "method not allowed");
    }
  };

  const authOK = (header) => {
    const value = String(header ?? "").trim();
    if (!value.startsWith("Bearer ")) return false;
    const got = Buffer.from(value.slice("Bearer ".length).trim());
    const want = Buffer.from(token);
    return got.length === want.length && timingSafeEqual(got, want);
  };

  const handle = async (req, res) => {
    if (req.method !== "POST") return writeJson(res, 405, { error: "relay: method not allowed" });
    if (req.url !== RELAY_PATH) return writeJson(res, 404, { error: "relay: not found" });
    if (!hostIsLoopback(req.headers.host)) return writeJson(res, 403, { error: "relay: loopback only" });
    if (!authOK(req.headers.authorization)) return writeJson(res, 401, { error: "relay: unauthorized" });
    let raw;
    try {
      raw = await readBody(req, maxBodyBytes);
    } catch {
      return writeJson(res, 413, { error: "relay: body too large" });
    }
    if (raw === null) return writeJson(res, 413, { error: "relay: body too large" });
    const message = parseJsonLine(raw);
    if (message === null) return writeJson(res, 400, { error: "relay: invalid json" });
    if (Array.isArray(message)) {
      const responses = [];
      for (const item of message) {
        const response = await dispatch(item);
        if (response !== null) responses.push(response);
      }
      if (responses.length === 0) return writeJson(res, 202);
      return writeJson(res, 200, responses);
    }
    const response = await dispatch(message);
    if (response === null) return writeJson(res, 202);
    return writeJson(res, 200, response);
  };

  const server = http.createServer((req, res) => {
    handle(req, res).catch(() => {
      try {
        writeJson(res, 500, { error: "relay: failed" });
      } catch {}
    });
  });
  server.on("connection", (socket) => {
    sockets.add(socket);
    socket.on("close", () => sockets.delete(socket));
  });
  await new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, RELAY_HOST, () => {
      server.off("error", reject);
      resolve();
    });
  });
  const { port } = server.address();
  return {
    url: `http://${RELAY_HOST}:${port}${RELAY_PATH}`,
    port,
    close: async () => {
      for (const socket of sockets) socket.destroy();
      sockets.clear();
      await new Promise((resolve) => server.close(() => resolve()));
    },
  };
}

// ---------- 行读取 ----------

export async function* readFrames(stream, maxLineBytes = LIMITS.inputLineBytes) {
  const lines = createInterface({ input: stream, crlfDelay: Infinity });
  for await (const line of lines) {
    if (line === "") continue;
    if (Buffer.byteLength(line) > maxLineBytes) throw new Error("frame too large");
    yield line;
  }
}

function consumeLines(stream, { maxLineBytes, maxTotalBytes, onLine, onOverflow }) {
  let buffer = Buffer.alloc(0);
  let total = 0;
  let stopped = false;
  const stop = () => {
    if (stopped) return;
    stopped = true;
    onOverflow();
  };
  stream.on("data", (chunk) => {
    if (stopped) return;
    total += chunk.length;
    if (total > maxTotalBytes) {
      stop();
      return;
    }
    buffer = Buffer.concat([buffer, chunk]);
    let index = buffer.indexOf(0x0a);
    while (index >= 0) {
      const line = buffer.subarray(0, index);
      buffer = buffer.subarray(index + 1);
      if (line.length > maxLineBytes) {
        stop();
        return;
      }
      onLine(line.toString("utf8"));
      if (stopped) return;
      index = buffer.indexOf(0x0a);
    }
    if (buffer.length > maxLineBytes) stop();
  });
  stream.on("error", () => stop());
}

// ---------- 一次运行 ----------

async function probeCliVersion(kind, commandFor, spawnFn, timeoutMS) {
  const target = commandFor(kind);
  return await new Promise((resolve) => {
    let settled = false;
    let timer;
    const done = (value) => {
      if (settled) return;
      settled = true;
      if (timer) clearTimeout(timer);
      resolve(value);
    };
    let child;
    try {
      child = spawnFn(target.exe, [...(target.args ?? []), "--version"], { stdio: ["ignore", "pipe", "ignore"] });
    } catch {
      done("unknown");
      return;
    }
    let text = "";
    child.stdout?.setEncoding("utf8");
    child.stdout?.on("data", (chunk) => {
      if (text.length < 4096) text += chunk;
    });
    child.once("error", () => done("unknown"));
    child.once("close", () => {
      const match = /\d+\.\d+\.\d+/.exec(text);
      done(match ? match[0] : "unknown");
    });
    timer = setTimeout(() => {
      try {
        child.kill("SIGKILL");
      } catch {}
      done("unknown");
    }, timeoutMS);
    timer.unref?.();
  });
}

async function terminate(child, graceMS) {
  const alive = () => child.exitCode === null && child.signalCode === null;
  if (!alive()) return;
  const closed = new Promise((resolve) => {
    if (!alive()) resolve();
    else child.once("close", resolve);
  });
  try {
    child.stdin?.destroy();
  } catch {}
  try {
    child.kill("SIGTERM");
  } catch {}
  const timer = setTimeout(() => {
    try {
      child.kill("SIGKILL");
    } catch {}
  }, graceMS);
  timer.unref?.();
  await closed;
  clearTimeout(timer);
}

export async function runSession(options = {}) {
  const {
    kind,
    prompt,
    home,
    input,
    output,
    commandFor = (name) => ({ exe: name, args: [] }),
    spawnFn = spawn,
    log = () => {},
    limits = LIMITS,
  } = options;
  if (!RUNTIME_KINDS.includes(kind)) throw new Error("unsupported runtime kind");
  if (typeof prompt !== "string") throw new Error("prompt must be a string");
  if (typeof home !== "string" || !path.isAbsolute(home)) throw new Error("home must be absolute");

  const stage = (line) => log(line);
  const emitTranslated = (text) => {
    if (Buffer.byteLength(text) > limits.eventTextBytes) {
      output.write(`${JSON.stringify({ type: "event", stream: "stderr", text: JSON.stringify({ type: "error", class: "oversized_event" }) })}\n`);
      return;
    }
    output.write(`${JSON.stringify({ type: "event", stream: "stdout", text })}\n`);
  };
  const emitError = (name, extra = {}) => {
    output.write(`${JSON.stringify({ type: "event", stream: "stderr", text: JSON.stringify({ type: "error", class: name, ...extra }) })}\n`);
  };

  stage("stage=prepare");
  const token = randomBytes(32).toString("hex");
  let nextID = 1;
  const pending = new Map();
  const callTool = (name, args) =>
    new Promise((resolve, reject) => {
      if (pending.size >= limits.pendingCalls) {
        reject(new Error("too many pending MCP calls"));
        return;
      }
      const id = nextID;
      const frame = JSON.stringify({ type: "mcp", id, method: "tools/call", params: { name, arguments: args } });
      if (Buffer.byteLength(frame) > limits.frameBytes) {
        reject(new Error("MCP frame too large"));
        return;
      }
      nextID += 1;
      const timer = setTimeout(() => {
        if (pending.delete(id)) reject(new Error("MCP call timed out"));
      }, limits.toolCallMS);
      timer.unref?.();
      pending.set(id, {
        resolve: (value) => {
          clearTimeout(timer);
          resolve(value);
        },
        reject: (err) => {
          clearTimeout(timer);
          reject(err);
        },
      });
      output.write(`${frame}\n`);
    });
  const rejectPending = (reason) => {
    for (const [id, slot] of pending) {
      pending.delete(id);
      slot.reject(new Error(reason));
    }
  };

  let relay;
  try {
    relay = await startRelay({ callTool, token, maxBodyBytes: limits.relayBodyBytes, maxPending: limits.pendingCalls });
  } catch {
    emitError("relay_unavailable");
    return 1;
  }

  let plan;
  try {
    plan = planLaunch(kind, { home, relayUrl: relay.url, token, wrapperPath: WRAPPER_PATH });
    for (const file of plan.files) {
      mkdirSync(path.dirname(file.path), { recursive: true, mode: 0o700 });
      writeFileSync(file.path, file.content, { mode: 0o600 });
    }
  } catch {
    emitError("config_unavailable");
    await relay.close();
    return 1;
  }

  const cliVersion = await probeCliVersion(kind, commandFor, spawnFn, limits.versionProbeMS);
  stage(`stage=ready runtime=${kind} cli=${cliVersion}`);
  emitTranslated(JSON.stringify({ type: "ready", runtime: kind, cli: cliVersion }));
  stage("stage=run");

  const target = commandFor(kind);
  let child;
  try {
    child = spawnFn(target.exe, [...(target.args ?? []), ...plan.args], {
      cwd: home,
      env: { ...process.env, HOME: home },
      stdio: ["pipe", "pipe", "pipe"],
    });
  } catch {
    emitError("client_spawn_failed");
    await relay.close();
    stage("stage=stop");
    stage("stage=destroy");
    return 1;
  }

  const childDone = new Promise((resolve) => child.once("close", (code, signal) => resolve({ code, signal })));

  let outputOverflow = false;
  const translate = kind === "claude" ? translateClaudeLine : translatePiLine;
  consumeLines(child.stdout, {
    maxLineBytes: limits.cliLineBytes,
    maxTotalBytes: limits.cliTotalBytes,
    onLine: (line) => {
      for (const text of translate(line)) emitTranslated(text);
    },
    onOverflow: () => {
      if (outputOverflow) return;
      outputOverflow = true;
      emitError("output_too_large");
      try {
        child.stdout.destroy();
      } catch {}
      try {
        child.kill("SIGKILL");
      } catch {}
    },
  });
  // CLI 的 stderr 只做排空与限量，正文既不转发也不记日志。
  consumeLines(child.stderr, {
    maxLineBytes: 4 << 10,
    maxTotalBytes: 64 << 10,
    onLine: () => {},
    onOverflow: () => {
      try {
        child.stderr.destroy();
      } catch {}
    },
  });

  child.stdin.on("error", () => {});
  child.stdin.end(prompt);

  let protocolError = false;
  const inputDone = (async () => {
    try {
      for await (const line of input) {
        const frame = parseJsonLine(line);
        if (!isPlainObject(frame) || frame.type !== "mcp_result") {
          protocolError = true;
          return { kind: "protocol" };
        }
        const slot = pending.get(frame.id);
        if (!slot) {
          protocolError = true;
          return { kind: "protocol" };
        }
        pending.delete(frame.id);
        slot.resolve(frame.result);
      }
      return { kind: "ended" };
    } catch {
      protocolError = true;
      return { kind: "protocol" };
    }
  })();

  const first = await Promise.race([inputDone, childDone]);
  if (first.kind === "ended" || first.kind === "protocol") {
    if (protocolError) emitError("input_protocol");
    await terminate(child, limits.shutdownGraceMS);
    rejectPending("run cancelled");
    await relay.close();
    stage("stage=stop");
    stage("stage=destroy");
    return protocolError ? 1 : 0;
  }

  if (first.code !== 0) {
    emitError("client_exited", first.code === null ? { signal: String(first.signal ?? "") } : { code: first.code });
  }
  rejectPending("run finished");
  await relay.close();
  stage("stage=stop");
  stage("stage=destroy");
  return typeof first.code === "number" ? first.code : 1;
}

// ---------- stdio 桥接与入口 ----------

// pi 的 stdio MCP 桥：把一行一个 JSON-RPC 转发到同一回环中继。每条请求独立
// 连接（agent: false），退出时不残留 keep-alive 句柄。
function postJson(target, token, body) {
  return new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: target.hostname,
        port: target.port,
        path: target.pathname,
        method: "POST",
        agent: false,
        headers: {
          "content-type": "application/json",
          authorization: `Bearer ${token}`,
          "content-length": Buffer.byteLength(body),
        },
      },
      (res) => {
        let text = "";
        res.setEncoding("utf8");
        res.on("data", (chunk) => {
          text += chunk;
        });
        res.on("end", () => resolve({ status: res.statusCode, text }));
      },
    );
    req.on("error", reject);
    req.end(body);
  });
}

async function runBridge() {
  const url = process.env.CTFTUTOR_RELAY_URL;
  const token = process.env.CTFTUTOR_RELAY_TOKEN;
  if (typeof url !== "string" || typeof token !== "string" || token.length < RELAY_KEY_MIN) {
    process.stderr.write("wrapper: bridge misconfigured\n");
    return 2;
  }
  let parsed;
  try {
    parsed = new URL(url);
  } catch {
    process.stderr.write("wrapper: bridge misconfigured\n");
    return 2;
  }
  if (parsed.hostname !== RELAY_HOST || parsed.pathname !== RELAY_PATH) {
    process.stderr.write("wrapper: bridge misconfigured\n");
    return 2;
  }
  const lines = createInterface({ input: process.stdin, crlfDelay: Infinity });
  for await (const line of lines) {
    const trimmed = line.trim();
    if (trimmed === "") continue;
    if (Buffer.byteLength(trimmed) > LIMITS.inputLineBytes) {
      process.stdout.write(`${JSON.stringify({ jsonrpc: "2.0", id: null, error: { code: -32700, message: "frame too large" } })}\n`);
      continue;
    }
    let message;
    try {
      message = JSON.parse(trimmed);
    } catch {
      process.stdout.write(`${JSON.stringify({ jsonrpc: "2.0", id: null, error: { code: -32700, message: "parse error" } })}\n`);
      continue;
    }
    let response;
    try {
      response = await postJson(parsed, token, JSON.stringify(message));
    } catch {
      process.stderr.write("wrapper: bridge relay failed\n");
      return 1;
    }
    if (response.status === 202) continue;
    const text = response.text.trim();
    if (text !== "") process.stdout.write(`${text}\n`);
  }
  return 0;
}

async function main() {
  const args = process.argv.slice(2);
  if (args.length === 1 && args[0] === "--mcp-bridge") return await runBridge();
  if (args.length !== 0) {
    process.stderr.write("wrapper: argv rejected\n");
    return 2;
  }
  const frames = readFrames(process.stdin, LIMITS.inputLineBytes);
  let first;
  try {
    first = await frames.next();
  } catch {
    process.stderr.write("wrapper: start frame rejected\n");
    return 1;
  }
  if (first.done) {
    process.stderr.write("wrapper: start frame missing\n");
    return 1;
  }
  const start = parseJsonLine(first.value);
  if (!isPlainObject(start) || start.type !== "start" || !isPlainObject(start.input)) {
    process.stderr.write("wrapper: start frame rejected\n");
    return 1;
  }
  const kind = start.input.runtime_kind;
  if (!RUNTIME_KINDS.includes(kind)) {
    process.stderr.write("wrapper: runtime kind rejected\n");
    return 1;
  }
  const prompt = start.input.prompt;
  if (typeof prompt !== "string" || Buffer.byteLength(prompt) > LIMITS.promptBytes) {
    process.stderr.write("wrapper: prompt rejected\n");
    return 1;
  }
  const home = process.env.HOME;
  if (typeof home !== "string" || !path.isAbsolute(home)) {
    process.stderr.write("wrapper: home unavailable\n");
    return 1;
  }
  return await runSession({
    kind,
    prompt,
    home,
    input: frames,
    output: { write: (text) => process.stdout.write(text) },
    log: (line) => process.stderr.write(`wrapper: ${line}\n`),
  });
}

const invoked = process.argv[1] ? pathToFileURL(process.argv[1]).href : "";
if (import.meta.url === invoked) {
  main().then(
    (code) => process.exit(code),
    () => {
      process.stderr.write("wrapper: fatal\n");
      process.exit(1);
    },
  );
}
