#!/usr/bin/env node
// 验收用假 CLI：模拟 claude stream-json 客户端，只做两件事——按 prompt 里的
// flag 调本会话 MCP submit_flag，再按模式收尾。不调用任何模型、不访问第三方目标。
//
//   node /app/e2e/fake-cli.mjs correct   # 提交正确 flag 后退出 0
//   node /app/e2e/fake-cli.mjs wrong     # 提交错误 flag 后退出 0
//   node /app/e2e/fake-cli.mjs timeout   # 长睡到尝试时限，不提交
//   node /app/e2e/fake-cli.mjs thinking  # 只发 thinking + tool_use（真实模型形态），验证正文回退
//
// prompt 由 startCLIProcess 经 stdin 灌入，任务描述里含 `flag: flag{...}`。
// 固定批次只登记一个连接，argv 里带不了多种模式，因此 argv 缺省时从任务描述
// 的 `模式: <mode>` 标记取；argv 优先，两者都没有则报错退出。
// 日志只走 stdout/stderr：不打印令牌、不打印候选明文。

import fs from "node:fs";

const MODES = new Set(["correct", "wrong", "timeout", "thinking"]);
const argvMode = process.argv.slice(2).find((a) => MODES.has(a)) ?? "";
const TIMEOUT_SLEEP_MS = 90_000;
const WRONG_FLAG = "flag{ae4_wrong_candidate}";
const THINKING_MARKER = "thinking-fallback-e2e: 先读题面再调工具";

function emit(event) {
  fs.writeSync(1, JSON.stringify(event) + "\n");
}

function say(text) {
  emit({ type: "assistant", message: { role: "assistant", content: [{ type: "text", text }] } });
}

function finish(result, isError) {
  emit({ type: "result", subtype: isError ? "error" : "success", is_error: !!isError, result });
}

async function readPrompt() {
  const chunks = [];
  for await (const chunk of process.stdin) chunks.push(chunk);
  return Buffer.concat(chunks).toString("utf8");
}

// 只取任务描述里的 flag 字面量；找不到就什么都不提交。
function findFlag(prompt) {
  const m = /flag\{[^{}\s]{1,200}\}/.exec(prompt);
  return m ? m[0] : "";
}

function findMode(prompt) {
  const m = /模式\s*[:：]\s*(correct|wrong|timeout)/.exec(prompt);
  return m ? m[1] : "";
}

async function callMCP(name, args) {
  const url = process.env.CTFTUTOR_MCP_URL ?? "";
  const token = process.env.CTFTUTOR_MCP_TOKEN ?? "";
  if (!url || !token) throw new Error("缺少 CTFTUTOR_MCP_URL / CTFTUTOR_MCP_TOKEN");
  const call = async (method, params) => {
    const res = await fetch(url, {
      method: "POST",
      headers: { "content-type": "application/json", authorization: `Bearer ${token}` },
      body: JSON.stringify({ jsonrpc: "2.0", id: 1, method, params }),
      signal: AbortSignal.timeout(10_000),
    });
    if (!res.ok) throw new Error(`MCP HTTP ${res.status}`);
    const body = await res.json();
    if (body.error) throw new Error(`MCP error ${body.error.code}`);
    return body.result;
  };
  await call("initialize", { protocolVersion: "2024-11-05", capabilities: {}, clientInfo: { name: "ae4-fake-cli", version: "1" } });
  const result = await call("tools/call", { name, arguments: args });
  return result?.content?.[0]?.text ?? "";
}

async function main() {
  const prompt = await readPrompt();
  const mode = argvMode || findMode(prompt);
  if (!mode) {
    fs.writeSync(2, "fake-cli: 需要 correct|wrong|timeout 模式（argv 或任务描述「模式: x」）\n");
    finish("mode 缺失", true);
    process.exitCode = 2;
    return;
  }
  if (mode === "thinking") {
    emit({ type: "assistant", message: { role: "assistant", content: [{ type: "thinking", thinking: THINKING_MARKER }] } });
    emit({ type: "assistant", message: { role: "assistant", content: [{ type: "tool_use", id: "t-thinking", name: "Bash", input: { command: "true" } }] } });
    finish("thinking 模式结束", false);
    return;
  }

  say(`ae4-fake-cli 模式=${mode}`);

  if (mode === "timeout") {
    say("按 timeout 模式保持运行，不提交候选。");
    await new Promise((r) => setTimeout(r, TIMEOUT_SLEEP_MS));
    finish("timeout 模式结束", false);
    return;
  }

  const candidate = mode === "correct" ? findFlag(prompt) : WRONG_FLAG;
  if (!candidate) {
    fs.writeSync(2, "fake-cli: prompt 中没有 flag 字面量\n");
    finish("prompt 缺少 flag", true);
    process.exitCode = 3;
    return;
  }

  const verdict = await callMCP("submit_flag", { flag: candidate });
  say(`submit_flag 返回：${verdict}`);
  finish(`mode=${mode} verdict=${verdict}`, false);
}

main().catch((err) => {
  fs.writeSync(2, `fake-cli: ${err instanceof Error ? err.message : String(err)}\n`);
  finish("fake-cli 异常", true);
  process.exitCode = 1;
});
