// 受信客户端配置复制的测试：假配置源 + 假 CLI。
// 不读取真实客户端配置，不发起模型请求，不访问外部网络。
import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { PassThrough } from "node:stream";
import { fileURLToPath } from "node:url";

import { LIMITS, applyClientConfig, claudeChildEnv, readFrames, runSession } from "./client-wrapper.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const fakeClaude = path.join(here, "fake-clients", "fake-claude.mjs");
const ENDPOINT = "http://ctftutor-u11-forward:3425";

// 假配置源：结构与真实客户端一致，值全是标记字符串，便于断言“内容不外泄”。
function sampleSource() {
  return {
    "claude/settings.json": {
      env: { ANTHROPIC_BASE_URL: "http://127.0.0.1:3425", ANTHROPIC_AUTH_TOKEN: "FAKE_CLAUDE_TOKEN_4a1", ANTHROPIC_MODEL: "fake-model" },
      permissions: { deny: ["Bash(curl:*)"] },
    },
    "claude/.claude.json": { projects: { "/workspace": { allowedTools: [] } } },
    "pi/auth.json": { deepseek: { type: "api_key", key: "FAKE_PI_KEY_9c2" } },
    "pi/settings.json": { defaultProvider: "magpie", defaultModel: "fake-model" },
    "pi/models.json": {
      providers: {
        magpie: { baseUrl: "http://127.0.0.1:3425/v1", api: "openai-completions", apiKey: "FAKE_PI_KEY_9c2" },
        bare: { baseUrl: "http://127.0.0.1:3425", api: "openai-completions" },
        direct: { baseUrl: "https://api.example.com/v1", api: "openai-completions" },
        elsewhere: { baseUrl: "http://10.0.0.5:3425/v1", api: "openai-completions" },
      },
    },
  };
}

test("Claude 只透传 AUTH_TOKEN，不改写成 API_KEY", () => {
  const src = makeSource(sampleSource());
  const home = makeHome();
  try {
    applyClientConfig({ kind: "claude", home, configSrc: src, modelEndpoint: ENDPOINT });
    const env = claudeChildEnv(home);
    assert.equal(env.ANTHROPIC_AUTH_TOKEN, "FAKE_CLAUDE_TOKEN_4a1");
    assert.equal(env.ANTHROPIC_BASE_URL, ENDPOINT);
    assert.equal(Object.hasOwn(env, "ANTHROPIC_API_KEY"), false);
    assert.equal(Object.hasOwn(env, "PATH"), false);
  } finally {
    rmSync(src, { recursive: true, force: true });
    rmSync(home, { recursive: true, force: true });
  }
});

function snapshot(dir) {
  const files = {};
  for (const rel of ["claude/settings.json", "claude/.claude.json", "pi/auth.json", "pi/settings.json", "pi/models.json"]) {
    const file = path.join(dir, rel);
    if (existsSync(file)) files[rel] = readFileSync(file, "utf8");
  }
  return files;
}

function makeSource(contents) {
  const dir = mkdtempSync(path.join(tmpdir(), "ctftutor-config-src-"));
  for (const [rel, doc] of Object.entries(contents)) {
    const file = path.join(dir, rel);
    mkdirSync(path.dirname(file), { recursive: true });
    writeFileSync(file, typeof doc === "string" ? doc : `${JSON.stringify(doc, null, 2)}\n`);
  }
  return dir;
}

function makeHome() {
  return mkdtempSync(path.join(tmpdir(), "ctftutor-config-home-"));
}

// Windows 上 Node 只映射只读位，0700/0600 无法验证；POSIX 上必须成立。
function assertMode(target, want) {
  if (process.platform === "win32") return;
  assert.equal(statSync(target).mode & 0o777, want, `${target} mode`);
}

test("claude 只复制声明清单并改写 ANTHROPIC_BASE_URL", () => {
  const src = makeSource(sampleSource());
  const home = makeHome();
  const before = snapshot(src);
  try {
    applyClientConfig({ kind: "claude", home, configSrc: src, modelEndpoint: ENDPOINT });
    const settings = JSON.parse(readFileSync(path.join(home, ".claude", "settings.json"), "utf8"));
    assert.equal(settings.env.ANTHROPIC_BASE_URL, ENDPOINT);
    assert.equal(settings.env.ANTHROPIC_AUTH_TOKEN, "FAKE_CLAUDE_TOKEN_4a1");
    assert.equal(settings.env.ANTHROPIC_MODEL, "fake-model");
    assert.deepEqual(settings.permissions, { deny: ["Bash(curl:*)"] });
    assert.deepEqual(JSON.parse(readFileSync(path.join(home, ".claude.json"), "utf8")), { projects: { "/workspace": { allowedTools: [] } } });
    assert.ok(!existsSync(path.join(home, ".pi")), "claude 运行不复制 pi 配置");
    assert.deepEqual(snapshot(src), before, "只读源被修改");
    assertMode(path.join(home, ".claude", "settings.json"), 0o600);
    assertMode(path.join(home, ".claude"), 0o700);
    assertMode(path.join(home, ".claude.json"), 0o600);
  } finally {
    rmSync(src, { recursive: true, force: true });
    rmSync(home, { recursive: true, force: true });
  }
});

test("pi 复制三个文件并改写所有指向转发端口的 baseUrl", () => {
  const src = makeSource(sampleSource());
  const home = makeHome();
  const before = snapshot(src);
  try {
    applyClientConfig({ kind: "pi", home, configSrc: src, modelEndpoint: ENDPOINT });
    const models = JSON.parse(readFileSync(path.join(home, ".pi", "agent", "models.json"), "utf8"));
    assert.equal(models.providers.magpie.baseUrl, `${ENDPOINT}/v1`);
    assert.equal(models.providers.magpie.api, "openai-completions");
    assert.equal(models.providers.magpie.apiKey, "FAKE_PI_KEY_9c2");
    assert.equal(models.providers.bare.baseUrl, `${ENDPOINT}/v1`);
    assert.equal(models.providers.direct.baseUrl, "https://api.example.com/v1");
    assert.equal(models.providers.elsewhere.baseUrl, "http://10.0.0.5:3425/v1");
    assert.deepEqual(JSON.parse(readFileSync(path.join(home, ".pi", "agent", "auth.json"), "utf8")), {
      deepseek: { type: "api_key", key: "FAKE_PI_KEY_9c2" },
    });
    assert.deepEqual(JSON.parse(readFileSync(path.join(home, ".pi", "agent", "settings.json"), "utf8")), {
      defaultProvider: "magpie",
      defaultModel: "fake-model",
    });
    assert.ok(!existsSync(path.join(home, ".claude")), "pi 运行不复制 claude 配置");
    assert.deepEqual(snapshot(src), before, "只读源被修改");
    assertMode(path.join(home, ".pi", "agent", "models.json"), 0o600);
    assertMode(path.join(home, ".pi", "agent"), 0o700);
  } finally {
    rmSync(src, { recursive: true, force: true });
    rmSync(home, { recursive: true, force: true });
  }
});

test("缺文件跳过，不因未声明的配置失败", () => {
  const src = makeSource({ "claude/settings.json": { env: {} } });
  const home = makeHome();
  try {
    applyClientConfig({ kind: "pi", home, configSrc: src, modelEndpoint: ENDPOINT });
    assert.ok(!existsSync(path.join(home, ".pi")));
    applyClientConfig({ kind: "claude", home, configSrc: src, modelEndpoint: ENDPOINT });
    assert.ok(existsSync(path.join(home, ".claude", "settings.json")));
    assert.ok(!existsSync(path.join(home, ".claude.json")));
  } finally {
    rmSync(src, { recursive: true, force: true });
    rmSync(home, { recursive: true, force: true });
  }
});

test("非 JSON 与不可读文件按固定错误类拒绝，不带配置内容", () => {
  const home = makeHome();
  const badJson = makeSource({ "claude/settings.json": "FAKE_SECRET_MARKER_5d3 not json" });
  const dirInsteadOfFile = makeSource({});
  mkdirSync(path.join(dirInsteadOfFile, "claude", "settings.json"), { recursive: true });
  try {
    assert.throws(
      () => applyClientConfig({ kind: "claude", home, configSrc: badJson, modelEndpoint: ENDPOINT }),
      (err) => {
        assert.equal(err.code, "client_config_invalid");
        assert.equal(err.message, "client_config_invalid");
        assert.ok(!`${err.stack}`.includes("FAKE_SECRET_MARKER_5d3"));
        return true;
      },
    );
    assert.throws(
      () => applyClientConfig({ kind: "claude", home, configSrc: dirInsteadOfFile, modelEndpoint: ENDPOINT }),
      (err) => {
        assert.equal(err.code, "client_config_unreadable");
        return true;
      },
    );
    assert.ok(!existsSync(path.join(home, ".claude", "settings.json")), "失败时写出了半截配置");
  } finally {
    rmSync(badJson, { recursive: true, force: true });
    rmSync(dirInsteadOfFile, { recursive: true, force: true });
    rmSync(home, { recursive: true, force: true });
  }
});

test("缺失或不可用的配置源按固定错误类拒绝", () => {
  const home = makeHome();
  const file = path.join(makeSource({}), "not-a-dir.json");
  writeFileSync(file, "{}\n");
  try {
    for (const configSrc of [undefined, "", path.join(home, "absent"), file]) {
      assert.throws(
        () => applyClientConfig({ kind: "claude", home, configSrc, modelEndpoint: ENDPOINT }),
        (err) => {
          assert.equal(err.code, "client_config_unavailable");
          return true;
        },
      );
    }
  } finally {
    rmSync(home, { recursive: true, force: true });
    rmSync(path.dirname(file), { recursive: true, force: true });
  }
});

test("模型端点只接受容器内固定 http 主机端口", () => {
  const src = makeSource(sampleSource());
  const home = makeHome();
  try {
    for (const endpoint of [
      undefined,
      "",
      "https://ctftutor-u11-forward:3425",
      "http://ctftutor-u11-forward",
      "http://user:pass@ctftutor-u11-forward:3425",
      "http://ctftutor-u11-forward:3425/v1",
      "http://ctftutor-u11-forward:3425?x=1",
      "http://ctftutor-u11-forward:3425#v1",
      "http://ctftutor-u11-forward:99999",
    ]) {
      assert.throws(
        () => applyClientConfig({ kind: "claude", home, configSrc: src, modelEndpoint: endpoint }),
        (err) => {
          assert.equal(err.code, "model_endpoint_rejected", `accepted endpoint ${endpoint}`);
          return true;
        },
      );
    }
    assert.ok(!existsSync(path.join(home, ".claude", "settings.json")), "端点被拒后仍写出了配置");
  } finally {
    rmSync(src, { recursive: true, force: true });
    rmSync(home, { recursive: true, force: true });
  }
});

function createHarness() {
  const home = makeHome();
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
          input.write(`${JSON.stringify({ type: "mcp_result", id: frame.id, result: { content: [{ type: "text", text: "{}" }] } })}\n`);
        }
      }
    },
  };
  return { home, frames, events, logs, input, output };
}

function run(h, configSrc) {
  return runSession({
    kind: "claude",
    prompt: "solve this task scenario:correct",
    home: h.home,
    input: readFrames(h.input, LIMITS.inputLineBytes),
    output: h.output,
    commandFor: () => ({ exe: process.execPath, args: [fakeClaude] }),
    log: (line) => h.logs.push(line),
    limits: { ...LIMITS, shutdownGraceMS: 300 },
    configSrc,
    modelEndpoint: ENDPOINT,
  });
}

test("会话启动前复制受信配置，事件与日志不含配置内容", async () => {
  const src = makeSource(sampleSource());
  const h = createHarness();
  try {
    const code = await run(h, src);
    assert.equal(code, 0);
    const settings = JSON.parse(readFileSync(path.join(h.home, ".claude", "settings.json"), "utf8"));
    assert.equal(settings.env.ANTHROPIC_BASE_URL, ENDPOINT);
    const text = JSON.stringify(h.events) + h.logs.join("\n") + JSON.stringify(h.frames);
    assert.ok(!text.includes("FAKE_CLAUDE_TOKEN_4a1"), "配置内容泄入事件");
    assert.ok(!text.includes(ENDPOINT), "端点泄入事件");
    assert.ok(h.events.some((event) => event.value.type === "ready" && event.value.runtime === "claude"));
  } finally {
    rmSync(src, { recursive: true, force: true });
    rmSync(h.home, { recursive: true, force: true });
  }
});

test("坏配置在启动 CLI 前以固定错误类终止会话", async () => {
  const src = makeSource({ "claude/settings.json": "FAKE_SECRET_MARKER_5d3 not json" });
  const h = createHarness();
  try {
    assert.equal(await run(h, src), 1);
    assert.deepEqual(
      h.events.filter((event) => event.value.type === "error").map((event) => event.value),
      [{ type: "error", class: "client_config_invalid" }],
    );
    const text = JSON.stringify(h.events) + h.logs.join("\n");
    assert.ok(!text.includes("FAKE_SECRET_MARKER_5d3"));
    assert.ok(!h.events.some((event) => event.value.type === "ready"), "坏配置仍启动了 CLI");
  } finally {
    rmSync(src, { recursive: true, force: true });
    rmSync(h.home, { recursive: true, force: true });
  }
});

test("CLI 启动时已能看到改写后的端点配置", async () => {
  const src = makeSource(sampleSource());
  const h = createHarness();
  const cli = path.join(h.home, "probe-claude.mjs");
  writeFileSync(
    cli,
    [
      'import { readFileSync } from "node:fs";',
      'import path from "node:path";',
      'const settings = JSON.parse(readFileSync(path.join(process.env.HOME, ".claude", "settings.json"), "utf8"));',
      "const text = `base=${settings.env.ANTHROPIC_BASE_URL}`;",
      'process.stdout.write(`${JSON.stringify({ type: "assistant", message: { role: "assistant", content: [{ type: "text", text }] } })}\\n`);',
      "",
    ].join("\n"),
  );
  try {
    const code = await runSession({
      kind: "claude",
      prompt: "x",
      home: h.home,
      input: readFrames(h.input, LIMITS.inputLineBytes),
      output: h.output,
      commandFor: () => ({ exe: process.execPath, args: [cli] }),
      limits: { ...LIMITS, shutdownGraceMS: 300 },
      configSrc: src,
      modelEndpoint: ENDPOINT,
    });
    assert.equal(code, 0);
    const text = h.events.find((event) => event.value.type === "assistant").value.message.content[0].text;
    assert.equal(text, `base=${ENDPOINT}`);
    // 探针运行不写事件；面向平台的事件与日志都不含凭据内容。
    assert.ok(!(JSON.stringify(h.events) + h.logs.join("\n")).includes("FAKE_CLAUDE_TOKEN_4a1"));
  } finally {
    rmSync(src, { recursive: true, force: true });
    rmSync(h.home, { recursive: true, force: true });
  }
});

test("入口缺少受信配置源时拒绝启动，不落回本地配置", () => {
  const home = makeHome();
  const env = { ...process.env, HOME: home };
  delete env.CTF_CLIENT_CONFIG_SRC;
  delete env.CTF_MODEL_ENDPOINT;
  const start = `${JSON.stringify({ type: "start", input: { runtime_kind: "claude", prompt: "x" } })}\n`;
  const result = spawnSync(process.execPath, [path.join(here, "client-wrapper.mjs")], {
    input: start,
    env,
    encoding: "utf8",
    timeout: 20000,
  });
  try {
    assert.equal(result.status, 1);
    assert.match(result.stderr, /client config source missing/);
    assert.equal(result.stdout, "", "缺配置仍写出了启动帧");
    assert.ok(!existsSync(path.join(home, ".claude")), "缺配置仍写出了客户端配置");
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
});
