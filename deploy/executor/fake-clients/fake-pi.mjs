// 测试专用假 pi CLI：模仿 `pi --mode json -a` 的 JSONL 事件流，并按 pi 的
// 读取全局 `~/.pi/agent/mcp.json`，以 stdio 连接 wrapper 提供的同一中继。
// 只连本机回环中继，不发任何模型请求。
import { spawn } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";

const args = process.argv.slice(2);
if (args.includes("--version")) {
  process.stdout.write("1.5.2\n");
  process.exit(0);
}
if (args[args.indexOf("--mode") + 1] !== "json" || !args.includes("-a")) {
  process.stderr.write("fake-pi: unexpected argv\n");
  process.exit(2);
}

const home = process.cwd();
const config = JSON.parse(readFileSync(path.join(home, ".pi", "agent", "mcp.json"), "utf8"));
const server = config.mcpServers?.ctftutor;
if (!server?.command || !Array.isArray(server.args)) {
  process.stderr.write("fake-pi: bad mcp config\n");
  process.exit(2);
}

const child = spawn(server.command, server.args, {
  cwd: home,
  env: { ...process.env, ...(server.env ?? {}) },
  stdio: ["pipe", "pipe", "inherit"],
});
writeFileSync(path.join(home, "fake-pid.txt"), `${process.pid}\n`);
writeFileSync(path.join(home, "bridge-pid.txt"), `${child.pid}\n`);

const pending = new Map();
let nextId = 1;
let buffer = "";
child.stdout.setEncoding("utf8");
child.stdout.on("data", (chunk) => {
  buffer += chunk;
  let index;
  while ((index = buffer.indexOf("\n")) >= 0) {
    const line = buffer.slice(0, index);
    buffer = buffer.slice(index + 1);
    if (!line.trim()) continue;
    let message;
    try {
      message = JSON.parse(line);
    } catch {
      continue;
    }
    const slot = pending.get(message.id);
    if (!slot) continue;
    pending.delete(message.id);
    if (message.error) slot.reject(new Error(`mcp error ${message.error.code}`));
    else slot.resolve(message.result);
  }
});
const rpc = (method, params) =>
  new Promise((resolve, reject) => {
    const id = nextId++;
    pending.set(id, { resolve, reject });
    child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`);
  });

const prompt = readFileSync(0, "utf8");
const scenario = /scenario:([a-z-]+)/.exec(prompt)?.[1] ?? "correct";
const emit = (value) => process.stdout.write(`${JSON.stringify(value)}\n`);
const assistant = (text) => emit({ type: "message_end", message: { role: "assistant", content: [{ type: "text", text }] } });

async function main() {
  emit({ type: "session", id: "fake-pi-session" });
  await rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "fake-pi", version: "1.5.2" } });
  if (scenario === "cancel") {
    assistant("waiting");
    // 忽略 SIGTERM 并一直挂起；桥接进程靠 stdin EOF 自行退出。
    process.on("SIGTERM", () => {});
    setInterval(() => {}, 1000);
    await new Promise(() => {});
  }
  if (scenario === "nonzero") {
    assistant("partial");
    process.exit(3);
  }
  emit({ type: "tool_execution_start", toolName: "get_task_brief" });
  const brief = JSON.parse((await rpc("tools/call", { name: "get_task_brief", arguments: {} })).content[0].text);
  assistant("Scouting the task.");
  const flag = scenario === "wrong" ? "FLAG{definitely-wrong}" : brief.candidate;
  await rpc("tools/call", { name: "submit_flag", arguments: { flag } });
  assistant("submitted");
  emit({ type: "agent_settled", aborted: false });
}

main().then(
  () => {
    child.stdin.end();
    process.exit(0);
  },
  (err) => {
    process.stderr.write(`fake-pi: ${err.message}\n`);
    child.stdin.end();
    process.exit(1);
  },
);
