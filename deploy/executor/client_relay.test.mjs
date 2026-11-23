// 容器内客户端 wrapper 的中继/翻译/argv 计划测试。
// 只起本机回环服务，不发起任何模型调用，也不读取客户端凭据。
import test from "node:test";
import assert from "node:assert/strict";
import http from "node:http";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";

import {
  LIMITS,
  RUNTIME_KINDS,
  TOOL_NAMES,
  planLaunch,
  startRelay,
  translateClaudeLine,
  translatePiLine,
} from "./client-wrapper.mjs";

const TOKEN = "0123456789abcdef0123456789abcdef";

function request({ url, method = "POST", headers = {}, body = "" }) {
  const target = new URL(url);
  return new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: target.hostname,
        port: target.port,
        path: target.pathname,
        method,
        headers: { "content-type": "application/json", ...headers },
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
    if (body) req.write(body);
    req.end();
  });
}

function rpc(relay, method, params, { token = TOKEN, id = 1 } = {}) {
  return request({
    url: relay.url,
    headers: { authorization: `Bearer ${token}` },
    body: JSON.stringify({ jsonrpc: "2.0", id, method, params }),
  });
}

test("中继只暴露固定五工具且只监听回环", async () => {
  const calls = [];
  const relay = await startRelay({
    callTool: async (name, args) => {
      calls.push({ name, args });
      return { name, args };
    },
    token: TOKEN,
  });
  try {
    assert.equal(new URL(relay.url).hostname, "127.0.0.1");
    const init = await rpc(relay, "initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "t", version: "1" } });
    assert.equal(init.status, 200);
    assert.equal(JSON.parse(init.text).result.serverInfo.name, "ctftutor-client-relay");
    const list = await rpc(relay, "tools/list", {});
    const tools = JSON.parse(list.text).result.tools;
    assert.deepEqual(tools.map((tool) => tool.name), TOOL_NAMES);
    assert.deepEqual(tools.find((tool) => tool.name === "report_progress").inputSchema.required, ["phase"]);
    const ok = await rpc(relay, "tools/call", { name: "get_task_brief", arguments: {} });
    assert.deepEqual(JSON.parse(ok.text).result.content[0].text, JSON.stringify({ name: "get_task_brief", args: {} }));
    const denied = await rpc(relay, "tools/call", { name: "shell_exec", arguments: { command: "id" } });
    const deniedBody = JSON.parse(denied.text);
    assert.equal(deniedBody.error.code, -32602);
    assert.ok(!denied.text.includes("shell_exec"));
    assert.deepEqual(calls, [{ name: "get_task_brief", args: {} }]);
    const unknown = await rpc(relay, "resources/list", {});
    assert.equal(JSON.parse(unknown.text).error.code, -32601);
  } finally {
    await relay.close();
  }
});

test("中继要求每运行随机令牌并拒绝非回环 Host", async () => {
  const relay = await startRelay({ callTool: async () => ({}), token: TOKEN });
  try {
    const body = JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" });
    const missing = await request({ url: relay.url, body });
    assert.equal(missing.status, 401);
    const wrong = await request({ url: relay.url, headers: { authorization: "Bearer nope" }, body });
    assert.equal(wrong.status, 401);
    assert.ok(!wrong.text.includes(TOKEN));
    const rebound = await request({ url: relay.url, headers: { authorization: `Bearer ${TOKEN}`, host: "evil.example" }, body });
    assert.equal(rebound.status, 403);
    const wrongPath = await request({ url: relay.url.replace("/mcp", "/other"), headers: { authorization: `Bearer ${TOKEN}` }, body });
    assert.equal(wrongPath.status, 404);
    const get = await request({ url: relay.url, method: "GET", headers: { authorization: `Bearer ${TOKEN}` } });
    assert.equal(get.status, 405);
  } finally {
    await relay.close();
  }
});

test("中继拒绝超大请求体，关闭后端口不再可达", async () => {
  const relay = await startRelay({ callTool: async () => ({}), token: TOKEN });
  const url = relay.url;
  try {
    const oversized = await request({
      url,
      headers: { authorization: `Bearer ${TOKEN}` },
      body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "get_task_brief", arguments: { pad: "x".repeat(LIMITS.relayBodyBytes) } } }),
    });
    assert.equal(oversized.status, 413);
    assert.ok(!oversized.text.includes("xxxx"));
  } finally {
    await relay.close();
  }
  await assert.rejects(request({ url, headers: { authorization: `Bearer ${TOKEN}` }, body: "{}" }));
});

test("中继密钥形态与工具参数形态受严格校验", async () => {
  await assert.rejects(startRelay({ callTool: async () => ({}), token: "short" }));
  const relay = await startRelay({ callTool: async () => ({}), token: TOKEN });
  try {
    const badArgs = await rpc(relay, "tools/call", { name: "submit_flag", arguments: "FLAG{x}" });
    assert.equal(JSON.parse(badArgs.text).error.code, -32602);
    const failed = await startRelay({ callTool: async () => { throw new Error("boom"); }, token: TOKEN });
    try {
      const res = await rpc(failed, "tools/call", { name: "submit_flag", arguments: { flag: "FLAG{x}" } });
      const body = JSON.parse(res.text);
      assert.equal(body.error.code, -32603);
      assert.ok(!res.text.includes("boom") && !res.text.includes("FLAG{x}"));
    } finally {
      await failed.close();
    }
  } finally {
    await relay.close();
  }
});

test("已知 runtime kind 只有 claude 与 pi", () => {
  assert.deepEqual(RUNTIME_KINDS, ["claude", "pi"]);
  assert.equal(TOOL_NAMES.length, 5);
});

test("planLaunch 为 claude 固定 argv，令牌只写进运行目录配置", () => {
  const home = mkdtempSync(path.join(tmpdir(), "ctftutor-plan-"));
  try {
    const plan = planLaunch("claude", { home, relayUrl: "http://127.0.0.1:4040/mcp", token: TOKEN, wrapperPath: "/app/client-wrapper.mjs" });
    assert.equal(plan.command, "claude");
    assert.deepEqual(plan.args, [
      "-p",
      "--output-format",
      "stream-json",
      "--verbose",
      "--tools",
      "",
      "--dangerously-skip-permissions",
      "--allowedTools",
      "mcp__ctftutor__get_task_brief,mcp__ctftutor__list_scope,mcp__ctftutor__get_attachment,mcp__ctftutor__submit_flag,mcp__ctftutor__report_progress",
      "--strict-mcp-config",
      "--mcp-config",
      plan.configPath,
    ]);
    assert.ok(!plan.args.join(" ").includes(TOKEN));
    assert.equal(plan.files.length, 1);
    assert.equal(plan.files[0].path, plan.configPath);
    const config = JSON.parse(plan.files[0].content);
    assert.equal(config.mcpServers.ctftutor.type, "http");
    assert.equal(config.mcpServers.ctftutor.url, "http://127.0.0.1:4040/mcp");
    assert.equal(config.mcpServers.ctftutor.headers.Authorization, `Bearer ${TOKEN}`);
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
});

test("planLaunch 为 pi 写运行目录 .pi/mcp.json 并用 stdio 桥接同一中继", () => {
  const home = mkdtempSync(path.join(tmpdir(), "ctftutor-plan-"));
  try {
    const plan = planLaunch("pi", { home, relayUrl: "http://127.0.0.1:4041/mcp", token: TOKEN, wrapperPath: "/app/client-wrapper.mjs" });
    assert.equal(plan.command, "pi");
    assert.deepEqual(plan.args, ["--mode", "json", "-a", "--no-builtin-tools", "--no-extensions", "--no-skills", "--no-context-files"]);
    assert.ok(!plan.args.join(" ").includes(TOKEN));
    assert.equal(plan.configPath, path.join(home, ".pi", "agent", "mcp.json"));
    const config = JSON.parse(plan.files[0].content);
    assert.deepEqual(config.mcpServers.ctftutor.args, ["/app/client-wrapper.mjs", "--mcp-bridge"]);
    assert.equal(config.mcpServers.ctftutor.env.CTFTUTOR_RELAY_URL, "http://127.0.0.1:4041/mcp");
    assert.equal(config.mcpServers.ctftutor.env.CTFTUTOR_RELAY_TOKEN, TOKEN);
    assert.ok(!JSON.stringify(config.mcpServers.ctftutor.args).includes(TOKEN));
    assert.throws(() => planLaunch("shell", { home, relayUrl: "http://127.0.0.1:4041/mcp", token: TOKEN, wrapperPath: "/app/client-wrapper.mjs" }));
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
});

test("translateClaudeLine 只翻译 assistant 与 result，丢弃正文候选", () => {
  const assistant = translateClaudeLine(JSON.stringify({ type: "assistant", message: { role: "assistant", content: [{ type: "text", text: "hi" }] } }));
  assert.deepEqual(assistant.map((line) => JSON.parse(line)), [{ type: "assistant", message: { role: "assistant", content: [{ type: "text", text: "hi" }] } }]);
  const toolUse = translateClaudeLine(JSON.stringify({ type: "assistant", message: { role: "assistant", content: [{ type: "tool_use", name: "get_task_brief", input: {} }] } }));
  assert.deepEqual(JSON.parse(toolUse[0]).message.content, [{ type: "tool_use", name: "get_task_brief", input: {} }]);
  const flagged = translateClaudeLine(
    JSON.stringify({
      type: "assistant",
      message: {
        role: "assistant",
        content: [
          { type: "text", text: "candidate FLAG{relay-secret-marker}" },
          { type: "tool_use", name: "submit_flag", input: { flag: "picoCTF{relay-input-marker}" } },
        ],
      },
    }),
  );
  const flaggedBody = JSON.parse(flagged[0]);
  assert.ok(!flagged[0].includes("relay-secret-marker"));
  assert.ok(!flagged[0].includes("relay-input-marker"));
  assert.equal(flaggedBody.message.content[0].text, "candidate [redacted-flag]");
  assert.equal(flaggedBody.message.content[1].input.flag, "[redacted-flag]");
  const result = translateClaudeLine(JSON.stringify({ type: "result", subtype: "success", is_error: false, result: "FLAG{leak-me}" }));
  assert.deepEqual(result.map((line) => JSON.parse(line)), [{ type: "result", subtype: "success", is_error: false }]);
  assert.ok(!result.join("").includes("FLAG{leak-me}"));
  assert.deepEqual(translateClaudeLine("not json"), []);
  assert.deepEqual(translateClaudeLine(JSON.stringify({ type: "system", subtype: "init" })), []);
  assert.deepEqual(translateClaudeLine(JSON.stringify({ type: "assistant", message: { role: "assistant", content: [] } })), []);
});

test("translatePiLine 只翻译 assistant 消息、工具起点与 settled", () => {
  const message = translatePiLine(JSON.stringify({ type: "message_end", message: { role: "assistant", content: [{ type: "text", text: "hi" }] } }));
  assert.deepEqual(message.map((line) => JSON.parse(line)), [{ type: "assistant", message: { role: "assistant", content: [{ type: "text", text: "hi" }] } }]);
  const tool = translatePiLine(JSON.stringify({ type: "tool_execution_start", toolName: "get_task_brief" }));
  assert.deepEqual(tool.map((line) => JSON.parse(line)), [{ type: "tool", name: "get_task_brief" }]);
  const settled = translatePiLine(JSON.stringify({ type: "agent_settled", aborted: false }));
  assert.deepEqual(settled.map((line) => JSON.parse(line)), [{ type: "settled", aborted: false }]);
  assert.deepEqual(translatePiLine(JSON.stringify({ type: "session", id: "s1" })), []);
  assert.deepEqual(translatePiLine(JSON.stringify({ type: "message_end", message: { role: "user", content: "x" } })), []);
  assert.deepEqual(translatePiLine(JSON.stringify({ type: "unknown" })), []);
  assert.deepEqual(translatePiLine("not json"), []);
});
