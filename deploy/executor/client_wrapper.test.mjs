// 容器内客户端 wrapper 的一次运行测试：假 CLI + 确定性假执行器。
// 不发起模型调用，不访问外部网络，不读取真实客户端配置。
import test from "node:test";
import assert from "node:assert/strict";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { PassThrough } from "node:stream";
import { fileURLToPath } from "node:url";

import { LIMITS, TOOL_NAMES, readFrames, runSession } from "./client-wrapper.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const fakeClaude = path.join(here, "fake-clients", "fake-claude.mjs");
const fakePi = path.join(here, "fake-clients", "fake-pi.mjs");
const fakeFor = { claude: fakeClaude, pi: fakePi };

function withTimeout(promise, ms, label) {
  let timer;
  const guard = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error(`timeout: ${label}`)), ms);
  });
  return Promise.race([promise, guard]).finally(() => clearTimeout(timer));
}

function createHarness(mcp) {
  const home = mkdtempSync(path.join(tmpdir(), "ctftutor-wrapper-"));
  const frames = [];
  const events = [];
  const logs = [];
  const input = new PassThrough();
  const output = {
    write(text) {
      for (const line of text.split("\n")) {
        if (!line) continue;
        const frame = JSON.parse(line);
        frames.push(frame);
        if (frame.type === "event") events.push({ stream: frame.stream, text: frame.text, value: JSON.parse(frame.text) });
        if (frame.type === "mcp") {
          Promise.resolve()
            .then(() => mcp(frame.params.name, frame.params.arguments))
            .then(
              (result) => input.write(`${JSON.stringify({ type: "mcp_result", id: frame.id, result })}\n`),
              () => {},
            );
        }
      }
    },
  };
  return { home, frames, events, logs, input, output };
}

function executorDouble(flag) {
  const calls = [];
  const state = { accepted: null };
  const handler = async (name, args = {}) => {
    calls.push({ name, args });
    if (typeof args.hold === "number") await new Promise((resolve) => setTimeout(resolve, args.hold));
    if (args.which) return { content: [{ type: "text", text: `${args.which}-ok` }] };
    switch (name) {
      case "get_task_brief":
        return { content: [{ type: "text", text: JSON.stringify({ candidate: flag, expected_flag: flag, notes: "double" }) }] };
      case "list_scope":
        return { content: [{ type: "text", text: "scope-ok" }] };
      case "get_attachment":
        return { content: [{ type: "text", text: "attachment-ok" }] };
      case "submit_flag":
        state.accepted = args.flag === flag;
        return { content: [{ type: "text", text: JSON.stringify({ accepted: state.accepted }) }] };
      case "report_progress":
        return { content: [{ type: "text", text: JSON.stringify({ recorded: true }) }] };
      default:
        throw new Error("unexpected tool");
    }
  };
  return { handler, calls, state };
}

function run(h, kind, scenario) {
  return withTimeout(
    runSession({
      kind,
      prompt: `solve this task scenario:${scenario}`,
      home: h.home,
      input: readFrames(h.input, LIMITS.inputLineBytes),
      output: h.output,
      commandFor: () => ({ exe: process.execPath, args: [fakeFor[kind]] }),
      log: (line) => h.logs.push(line),
      limits: { ...LIMITS, shutdownGraceMS: 300 },
    }),
    30000,
    `${kind}:${scenario}`,
  );
}

async function waitFor(predicate, label, ms = 10000) {
  const deadline = Date.now() + ms;
  for (;;) {
    if (predicate()) return;
    if (Date.now() > deadline) throw new Error(`timeout waiting for ${label}`);
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
}

function isAlive(pid) {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

function readPID(home, name) {
  return Number(readFileSync(path.join(home, name), "utf8").trim());
}

function assertFramesWellFormed(frames) {
  for (const frame of frames) {
    if (frame.type !== "mcp") continue;
    assert.equal(frame.method, "tools/call");
    assert.ok(Number.isInteger(frame.id) && frame.id > 0);
    assert.ok(TOOL_NAMES.includes(frame.params.name), `unexpected tool: ${frame.params.name}`);
    assert.equal(typeof frame.params.arguments, "object");
  }
}

function cleanup(h) {
  h.input.end();
  rmSync(h.home, { recursive: true, force: true });
}

test("claude 正确路径：事件、MCP allowlist 与候选 flag 不外泄", async () => {
  const flag = "FLAG{wrapper-marker-correct}";
  const doubles = executorDouble(flag);
  const h = createHarness(doubles.handler);
  try {
    const code = await run(h, "claude", "correct");
    assert.equal(code, 0);
    assertFramesWellFormed(h.frames);
    assert.deepEqual(doubles.calls.map((call) => call.name), ["get_task_brief", "submit_flag"]);
    assert.equal(doubles.calls[1].args.flag, flag);
    assert.equal(doubles.state.accepted, true);
    const texts = h.events.map((event) => event.value);
    assert.ok(texts.some((value) => value.type === "ready" && value.runtime === "claude" && value.cli === "2.1.326"));
    assert.ok(h.events.some((event) => event.value.type === "assistant" && event.value.message.content[0].text === "Scouting the task."));
    assert.ok(h.events.some((event) => event.value.type === "result" && Object.keys(event.value).sort().join(",") === "is_error,subtype,type"));
    const everything = JSON.stringify(h.events) + h.logs.join("\n") + JSON.stringify(h.frames);
    assert.ok(!JSON.stringify(h.events).includes(flag), "candidate flag leaked into events");
    assert.ok(!JSON.stringify(h.events).includes("expected_flag"));
    assert.ok(!h.logs.join("\n").includes(flag));
    const config = JSON.parse(readFileSync(path.join(h.home, ".ctftutor-run", "claude-mcp.json"), "utf8"));
    const token = config.mcpServers.ctftutor.headers.Authorization.replace(/^Bearer /, "");
    assert.ok(token.length >= 32);
    assert.ok(!everything.includes(token), "relay token leaked");
    assert.equal(new URL(readFileSync(path.join(h.home, "fake-url.txt"), "utf8").trim()).hostname, "127.0.0.1");
  } finally {
    cleanup(h);
  }
});

test("claude 错误答案仍按协议收尾，退出码不是判题结论", async () => {
  const doubles = executorDouble("FLAG{wrapper-marker-wrong}");
  const h = createHarness(doubles.handler);
  try {
    const code = await run(h, "claude", "wrong");
    assert.equal(code, 0);
    assert.equal(doubles.state.accepted, false);
    assert.ok(!JSON.stringify(h.events).includes('"accepted":true'));
  } finally {
    cleanup(h);
  }
});

test("claude 非零退出只报固定错误类，不转发客户端 stderr", async () => {
  const h = createHarness(executorDouble("FLAG{wrapper-marker-nonzero}").handler);
  try {
    const code = await run(h, "claude", "nonzero");
    assert.equal(code, 3);
    assert.deepEqual(
      h.events.filter((event) => event.value.type === "error").map((event) => event.value),
      [{ type: "error", class: "client_exited", code: 3, reason: "unknown" }],
    );
    assert.ok(h.events.every((event) => event.value.type !== "assistant" || !event.value.message.content[0].text.includes("fake-claude")));
  } finally {
    cleanup(h);
  }
});

test("claude 缺 auth 时不泄露客户端 stderr 正文", async () => {
  const h = createHarness(executorDouble("FLAG{wrapper-marker-auth}").handler);
  try {
    const code = await run(h, "claude", "missing-auth");
    assert.equal(code, 1);
    const text = JSON.stringify(h.events) + h.logs.join("\n");
    assert.ok(!text.includes("FAKE_SECRET_MARKER_7c1"));
    assert.ok(!text.includes("claude login"));
    assert.ok(h.events.some((event) => event.value.type === "error" && event.value.class === "client_exited" && event.value.code === 1));
  } finally {
    cleanup(h);
  }
});

test("未知与畸形 CLI 事件被忽略，不中断会话", async () => {
  const h = createHarness(executorDouble("FLAG{wrapper-marker-malformed}").handler);
  try {
    const code = await run(h, "claude", "malformed");
    assert.equal(code, 0);
    assert.deepEqual(
      h.events.filter((event) => event.value.type === "assistant").map((event) => event.value.message.content[0].text),
      ["kept"],
    );
  } finally {
    cleanup(h);
  }
});

test("超大 CLI 输出按固定错误类终止，不写出半截内容", async () => {
  const h = createHarness(executorDouble("FLAG{wrapper-marker-oversized}").handler);
  try {
    const code = await run(h, "claude", "oversized");
    assert.notEqual(code, 0);
    assert.ok(h.events.some((event) => event.value.type === "error" && event.value.class === "output_too_large"));
    assert.ok(!JSON.stringify(h.events).includes("xxxx"));
  } finally {
    cleanup(h);
  }
});

test("未知 MCP 工具不会到达执行器", async () => {
  const doubles = executorDouble("FLAG{wrapper-marker-tools}");
  const h = createHarness(doubles.handler);
  try {
    const code = await run(h, "claude", "unknown-tool");
    assert.equal(code, 0);
    assert.deepEqual(doubles.calls.map((call) => call.name), []);
    const text = h.events.find((event) => event.value.type === "assistant").value.message.content[0].text;
    assert.equal(text, "5 tools error=-32602");
    assert.ok(!JSON.stringify(h.frames).includes("shell.exec"));
  } finally {
    cleanup(h);
  }
});

test("并发 MCP 调用按 id 正确关联", async () => {
  const doubles = executorDouble("FLAG{wrapper-marker-concurrent}");
  const h = createHarness(doubles.handler);
  try {
    const code = await run(h, "claude", "concurrent");
    assert.equal(code, 0);
    assert.deepEqual(doubles.calls.map((call) => call.name), ["get_task_brief", "list_scope"]);
    const text = h.events.find((event) => event.value.type === "assistant").value.message.content[0].text;
    assert.equal(text, "brief-ok/scope-ok");
  } finally {
    cleanup(h);
  }
});

test("取消时关闭 CLI 与中继，不留孤儿", async () => {
  const h = createHarness(executorDouble("FLAG{wrapper-marker-cancel}").handler);
  try {
    const runPromise = run(h, "claude", "cancel");
    await waitFor(() => h.events.some((event) => event.value.type === "assistant"), "claude assistant");
    const pid = readPID(h.home, "fake-pid.txt");
    const url = readFileSync(path.join(h.home, "fake-url.txt"), "utf8").trim();
    h.input.end();
    assert.equal(await runPromise, 0);
    await waitFor(() => !isAlive(pid), "claude child exit", 5000);
    await assert.rejects(fetch(url, { method: "POST", body: "{}" }));
    assert.deepEqual(h.logs.filter((line) => line.startsWith("stage=")), ["stage=prepare", "stage=ready runtime=claude cli=2.1.326", "stage=run", "stage=stop", "stage=destroy"]);
  } finally {
    cleanup(h);
  }
});

test("输入帧违约即终止运行并杀掉子进程", async () => {
  const h = createHarness(executorDouble("FLAG{wrapper-marker-protocol}").handler);
  try {
    const runPromise = run(h, "claude", "cancel");
    await waitFor(() => h.events.some((event) => event.value.type === "assistant"), "claude assistant");
    const pid = readPID(h.home, "fake-pid.txt");
    h.input.write(`${JSON.stringify({ type: "artifact", path: "/etc/passwd" })}\n`);
    assert.equal(await runPromise, 1);
    await waitFor(() => !isAlive(pid), "claude child exit", 5000);
    assert.ok(h.events.some((event) => event.value.type === "error" && event.value.class === "input_protocol"));
  } finally {
    cleanup(h);
  }
});

test("pi 通过全局 .pi/agent/mcp.json 与 stdio 桥接同一中继", async () => {
  const flag = "FLAG{wrapper-marker-pi}";
  const doubles = executorDouble(flag);
  const h = createHarness(doubles.handler);
  try {
    const code = await run(h, "pi", "correct");
    assert.equal(code, 0);
    assertFramesWellFormed(h.frames);
    assert.deepEqual(doubles.calls.map((call) => call.name), ["get_task_brief", "submit_flag"]);
    assert.equal(doubles.state.accepted, true);
    assert.ok(existsSync(path.join(h.home, ".pi", "agent", "mcp.json")));
    assert.deepEqual(
      h.events.filter((event) => event.value.type === "assistant").map((event) => event.value.message.content[0].text),
      ["Scouting the task.", "submitted"],
    );
    assert.ok(h.events.some((event) => event.value.type === "ready" && event.value.runtime === "pi" && event.value.cli === "1.5.2"));
    assert.ok(!JSON.stringify(h.events).includes(flag));
    const bridge = readPID(h.home, "bridge-pid.txt");
    await waitFor(() => !isAlive(bridge), "pi bridge exit", 5000);
  } finally {
    cleanup(h);
  }
});

test("pi 取消时同时关闭 CLI 与 stdio 桥接", async () => {
  const h = createHarness(executorDouble("FLAG{wrapper-marker-pi-cancel}").handler);
  try {
    const runPromise = run(h, "pi", "cancel");
    await waitFor(() => h.events.some((event) => event.value.type === "assistant"), "pi assistant");
    const pid = readPID(h.home, "fake-pid.txt");
    const bridge = readPID(h.home, "bridge-pid.txt");
    h.input.end();
    assert.equal(await runPromise, 0);
    await waitFor(() => !isAlive(pid) && !isAlive(bridge), "pi child and bridge exit", 5000);
  } finally {
    cleanup(h);
  }
});

test("未知 runtime kind 在会话入口就被拒绝", async () => {
  const h = createHarness(executorDouble("FLAG{wrapper-marker-kind}").handler);
  try {
    await assert.rejects(
      runSession({
        kind: "shell",
        prompt: "x",
        home: h.home,
        input: readFrames(h.input, LIMITS.inputLineBytes),
        output: h.output,
        commandFor: () => ({ exe: process.execPath, args: [fakeClaude] }),
      }),
      /unsupported runtime kind/,
    );
    assert.deepEqual(h.frames, []);
  } finally {
    cleanup(h);
  }
});
