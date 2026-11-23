// 测试专用假 Claude CLI：模仿 `claude -p --output-format stream-json --verbose`
// 的行格式与 HTTP MCP 配置形态，只连本机回环中继，不发任何模型请求。
// 场景由 prompt 里的 `scenario:<name>` 选择，避免额外参数面。
import http from "node:http";
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";

const args = process.argv.slice(2);
if (args.includes("--version")) {
  process.stdout.write("2.1.326\n");
  process.exit(0);
}

const configIndex = args.indexOf("--mcp-config");
if (configIndex < 0 || !args[configIndex + 1]) {
  process.stderr.write("fake-claude: missing mcp config\n");
  process.exit(2);
}
if (!args.includes("-p") || args[args.indexOf("--output-format") + 1] !== "stream-json" || !args.includes("--verbose")) {
  process.stderr.write("fake-claude: unexpected argv\n");
  process.exit(2);
}

const config = JSON.parse(readFileSync(args[configIndex + 1], "utf8"));
const server = config.mcpServers?.ctftutor;
if (!server?.url || !server.headers?.Authorization) {
  process.stderr.write("fake-claude: bad mcp config\n");
  process.exit(2);
}
const token = server.headers.Authorization.replace(/^Bearer /, "");
const home = process.env.HOME;
writeFileSync(path.join(home, "fake-url.txt"), `${server.url}\n`);
writeFileSync(path.join(home, "fake-pid.txt"), `${process.pid}\n`);

const prompt = readFileSync(0, "utf8");
const scenario = /scenario:([a-z-]+)/.exec(prompt)?.[1] ?? "correct";

const emit = (value) => process.stdout.write(`${JSON.stringify(value)}\n`);
const assistant = (text) => emit({ type: "assistant", message: { role: "assistant", content: [{ type: "text", text }] } });

// 每条请求独立连接（agent: false）：进程退出时不留 keep-alive 句柄，避免
// Windows 上 process.exit 与关闭中的 async handle 相撞。
let nextId = 1;
function rpcRaw(method, params) {
  const target = new URL(server.url);
  const payload = JSON.stringify({ jsonrpc: "2.0", id: nextId++, method, params });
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
          "content-length": Buffer.byteLength(payload),
        },
      },
      (res) => {
        let text = "";
        res.setEncoding("utf8");
        res.on("data", (chunk) => {
          text += chunk;
        });
        res.on("end", () => {
          try {
            resolve(JSON.parse(text));
          } catch (err) {
            reject(err);
          }
        });
      },
    );
    req.on("error", reject);
    req.end(payload);
  });
}
async function rpc(method, params) {
  const body = await rpcRaw(method, params);
  if (body.error) throw new Error(`mcp error ${body.error.code}`);
  return body.result;
}
const call = (name, callArgs = {}) => rpc("tools/call", { name, arguments: callArgs });

async function main() {
  if (scenario === "missing-auth") {
    process.stderr.write("fake-claude: invalid api key FAKE_SECRET_MARKER_7c1\n");
    process.stderr.write("fake-claude: run `claude login` first\n");
    process.exit(1);
  }
  await rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "fake-claude", version: "2.1.326" } });
  emit({ type: "system", subtype: "init", session_id: "fake-claude-session" });

  if (scenario === "cancel") {
    assistant("waiting");
    // 忽略 SIGTERM，逼 wrapper 走 SIGKILL 升级路径；一直挂起直到被杀。
    process.on("SIGTERM", () => {});
    setInterval(() => {}, 1000);
    await new Promise(() => {});
  }
  if (scenario === "malformed") {
    process.stdout.write("this is not json\n");
    emit({ type: "weird_unknown_event", payload: "ignored" });
    assistant("kept");
    return;
  }
  if (scenario === "oversized") {
    emit({ type: "assistant", message: { role: "assistant", content: [{ type: "text", text: "x".repeat(1 << 20) }] } });
    assistant("after");
    return;
  }
  if (scenario === "nonzero") {
    assistant("partial");
    process.exit(3);
  }
  if (scenario === "unknown-tool") {
    const tools = await rpc("tools/list", {});
    const denied = await rpcRaw("tools/call", { name: "shell.exec", arguments: { command: "id" } });
    assistant(`${tools.tools.length} tools error=${denied.error?.code}`);
    return;
  }
  if (scenario === "concurrent") {
    const [first, second] = await Promise.all([call("get_task_brief", { which: "brief", hold: 200 }), call("list_scope", { which: "scope", hold: 0 })]);
    assistant(`${first.content[0].text}/${second.content[0].text}`);
    return;
  }

  const brief = JSON.parse((await call("get_task_brief")).content[0].text);
  assistant("Scouting the task.");
  if (scenario === "wrong") {
    await call("submit_flag", { flag: "FLAG{definitely-wrong}" });
    assistant("rejected");
  } else {
    await call("submit_flag", { flag: brief.candidate });
    assistant(`submitted ${brief.candidate}`);
  }
  emit({ type: "result", subtype: "success", is_error: false, result: `final answer ${brief.candidate}` });
}

main().then(
  () => process.exit(0),
  (err) => {
    process.stderr.write(`fake-claude: ${err.message}\n`);
    process.exit(1);
  },
);
