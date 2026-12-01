#!/usr/bin/env node
/**
 * 平台账号与凭据精简 UI 冒烟验收脚本（零外部依赖：Node 24 + 本地 Edge CDP + web/out 静态导出）。
 * 覆盖：R1–R4、R6、R8、R9、AE1、AE2、AE3、AE4、行级并发草稿隔离、MCP 折叠清密、适配器跨模板清密、1440px/375px 无溢出。
 * 全程使用合成假数据与本地回环，不访问任何真实第三方平台。
 */
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";

const ROOT = process.cwd();
const WEB_OUT = path.join(ROOT, "web", "out");

function findBrowser() {
  const candidates = [
    process.env.CTF_BROWSER_BIN,
    "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
    "C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe",
    "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
    "/usr/bin/chromium",
    "/usr/bin/google-chrome",
  ].filter(Boolean);
  for (const p of candidates) {
    if (fs.existsSync(p)) return p;
  }
  throw new Error("未找到可用 Chromium/Edge 浏览器可执行文件（可设置 CTF_BROWSER_BIN）");
}

function createFakeBackendState() {
  let nextId = 1;
  const accounts = [];
  const calls = [];
  const adapters = [
    {
      id: 10,
      key: "ctfd",
      label: "CTFd",
      kind: "preset",
      provenance: "official",
      capabilities: ["list_challenges", "challenge_detail", "submit_flag"],
      unsupported: [],
      status: "ok",
    },
    {
      id: 11,
      key: "custom-ctf",
      label: "自建平台",
      kind: "custom",
      provenance: "custom",
      capabilities: ["list_challenges"],
      unsupported: [],
      status: "unverified",
    },
  ];
  const adapterSpecs = {
    10: {
      base_url: "https://preset.ctfd.local",
      auth: {
        mode: "bearer",
        credential_fields: [{ name: "api_token", label: "API Token", secret: true }],
      },
    },
    11: {
      base_url: "https://custom.ctf.local",
      auth: {
        mode: "bearer",
        credential_fields: [{ name: "api_token", label: "API Token", secret: true }],
      },
    },
  };
  return {
    accounts,
    calls,
    adapters,
    adapterSpecs,
    nextAccountId: () => nextId++,
  };
}

function mimeType(filePath) {
  const ext = path.extname(filePath).toLowerCase();
  const map = {
    ".html": "text/html; charset=utf-8",
    ".js": "application/javascript; charset=utf-8",
    ".css": "text/css; charset=utf-8",
    ".json": "application/json; charset=utf-8",
    ".svg": "image/svg+xml",
    ".png": "image/png",
    ".ico": "image/x-icon",
    ".woff2": "font/woff2",
  };
  return map[ext] || "application/octet-stream";
}

function startServer(state) {
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url || "/", "http://127.0.0.1");
    const pathname = url.pathname;

    if (pathname.startsWith("/api/")) {
      const chunks = [];
      for await (const c of req) chunks.push(c);
      const rawBody = Buffer.concat(chunks).toString("utf8");
      const body = rawBody ? JSON.parse(rawBody) : {};
      state.calls.push({ method: req.method, path: pathname, body });

      const send = (status, data) => {
        res.writeHead(status, { "Content-Type": "application/json; charset=utf-8" });
        res.end(JSON.stringify(data));
      };

      if (pathname === "/api/auth/status") {
        return send(200, { initialized: true });
      }
      if (pathname === "/api/auth/me" || pathname === "/api/me") {
        return send(200, { id: 1, username: "smoke-owner", role: "owner" });
      }
      if (pathname === "/api/settings" || pathname === "/api/system/settings") {
        return send(200, {});
      }
      if (pathname === "/api/platform/accounts" && req.method === "GET") {
        return send(200, { items: state.accounts });
      }
      if (pathname === "/api/platform/accounts" && req.method === "POST") {
        const id = state.nextAccountId();
        const key = body.adapter_key || "ctf2";
        const ad = state.adapters.find((a) => a.key === key);
        const eff = key === "ctf2" ? "" : body.base_url || (ad ? state.adapterSpecs[ad.id]?.base_url : "") || "";
        const acct = {
          id,
          platform: key,
          adapter_id: ad?.id ?? 0,
          label: body.label,
          identity_kind: body.identity_kind || "agent",
          status: "unverified",
          last_error_code: "",
          configured: true,
          base_url: body.base_url || "",
          effective_base_url: eff,
          credential_source: body.credential_ref ? "ref" : "secret",
        };
        state.accounts.push(acct);
        return send(200, { id, adapter_key: key, configured: true });
      }
      const acctMatch = pathname.match(/^\/api\/platform\/accounts\/(\d+)(\/test|\/disable)?$/);
      if (acctMatch) {
        const id = Number(acctMatch[1]);
        const action = acctMatch[2] || "";
        const acct = state.accounts.find((a) => a.id === id);
        if (!acct) return send(404, { error: "账号不存在" });
        if (!action && req.method === "PUT") {
          if (body.label) acct.label = body.label;
          if (body.identity_kind) acct.identity_kind = body.identity_kind;
          if (typeof body.base_url === "string") {
            acct.base_url = body.base_url;
            acct.effective_base_url = body.base_url || "https://preset.ctfd.local";
          }
          return send(200, { id, ok: true });
        }
        if (action === "/test" && req.method === "POST") {
          if (acct.status === "disabled") {
            return send(409, { error: "账号已禁用" });
          }
          if (acct.label.includes("slow")) {
            await new Promise((r) => setTimeout(r, 400));
          }
          if (acct.label.includes("fail401")) {
            acct.status = "error";
            acct.last_error_code = "http_401";
            return send(200, { status: "error", error_code: "http_401", summary: "认证失败（401）" });
          }
          acct.status = "ok";
          acct.last_error_code = "";
          return send(200, { status: "ok", summary: "连接可用" });
        }
        if (action === "/disable" && req.method === "POST") {
          acct.status = "disabled";
          return send(200, { ok: true });
        }
      }
      if (pathname === "/api/platform/adapters" && req.method === "GET") {
        return send(200, { items: state.adapters });
      }
      const adMatch = pathname.match(/^\/api\/platform\/adapters\/(\d+)(\/probe)?$/);
      if (adMatch) {
        const id = Number(adMatch[1]);
        const ad = state.adapters.find((a) => a.id === id);
        if (adMatch[2] === "/probe" && req.method === "POST") {
          return send(200, { report: { adapter_key: ad?.key || "", ok: true, steps: [] } });
        }
        if (req.method === "PUT") {
          return send(200, { ok: true });
        }
        return send(200, { adapter: ad, spec: state.adapterSpecs[id] || {} });
      }
      if (pathname === "/api/platform/vpn/connections" && req.method === "GET") {
        return send(200, { items: [] });
      }
      if (pathname === "/api/mcp/grants" && req.method === "GET") {
        return send(200, { items: [] });
      }
      if (pathname === "/api/mcp/grants" && req.method === "POST") {
        await new Promise((r) => setTimeout(r, 350));
        return send(200, { token: "synthetic-mcp-grant-once-token" });
      }
      return send(200, {});
    }

    let filePath = path.join(WEB_OUT, pathname === "/" ? "index.html" : pathname);
    if (!fs.existsSync(filePath) || fs.statSync(filePath).isDirectory()) {
      const htmlPath = path.join(WEB_OUT, pathname, "index.html");
      const altHtml = `${filePath}.html`;
      if (fs.existsSync(htmlPath)) filePath = htmlPath;
      else if (fs.existsSync(altHtml)) filePath = altHtml;
      else filePath = path.join(WEB_OUT, "index.html");
    }
    res.writeHead(200, { "Content-Type": mimeType(filePath) });
    fs.createReadStream(filePath).pipe(res);
  });

  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      const addr = server.address();
      resolve({ server, port: addr.port });
    });
  });
}

async function connectCDP(browserBin, url) {
  const userDataDir = fs.mkdtempSync(path.join(os.tmpdir(), "ctftutor-smoke-"));
  const proc = spawn(
    browserBin,
    [
      "--headless=new",
      "--disable-gpu",
      "--no-sandbox",
      "--remote-debugging-port=0",
      `--user-data-dir=${userDataDir}`,
      "about:blank",
    ],
    { stdio: ["ignore", "pipe", "pipe"] },
  );

  let wsUrl = "";
  const deadline = Date.now() + 15000;
  while (Date.now() < deadline) {
    const portFile = path.join(userDataDir, "DevToolsActivePort");
    if (fs.existsSync(portFile)) {
      const lines = fs.readFileSync(portFile, "utf8").trim().split(/\r?\n/);
      const port = lines[0];
      if (port) {
        const targets = await fetch(`http://127.0.0.1:${port}/json/list`).then((r) => r.json());
        const page = targets.find((t) => t.type === "page");
        if (page?.webSocketDebuggerUrl) {
          wsUrl = page.webSocketDebuggerUrl;
          break;
        }
      }
    }
    await new Promise((r) => setTimeout(r, 150));
  }
  if (!wsUrl) {
    proc.kill();
    throw new Error("无法连接到无头浏览器 CDP");
  }

  const ws = new WebSocket(wsUrl);
  await new Promise((resolve, reject) => {
    ws.addEventListener("open", resolve, { once: true });
    ws.addEventListener("error", reject, { once: true });
  });

  let seq = 1;
  const pending = new Map();
  const consoleErrors = [];
  ws.addEventListener("message", (ev) => {
    const msg = JSON.parse(String(ev.data));
    if (msg.id && pending.has(msg.id)) {
      const { resolve, reject } = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) reject(new Error(msg.error.message));
      else resolve(msg.result);
    } else if (msg.method === "Runtime.exceptionThrown") {
      consoleErrors.push(msg.params?.exceptionDetails?.text || "Runtime exception");
    } else if (msg.method === "Runtime.consoleAPICalled" && msg.params?.type === "error") {
      consoleErrors.push(JSON.stringify(msg.params.args));
    }
  });

  const send = (method, params = {}) =>
    new Promise((resolve, reject) => {
      const id = seq++;
      pending.set(id, { resolve, reject });
      ws.send(JSON.stringify({ id, method, params }));
    });

  await send("Runtime.enable");
  await send("Page.enable");
  await send("Page.addScriptToEvaluateOnNewDocument", {
    source: `localStorage.setItem("artex_token", "eyJhbGciOiJub25lIn0.eyJzdWIiOiJzbW9rZS1vd25lciJ9.sig");`,
  });
  await send("Emulation.setDeviceMetricsOverride", { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
  await send("Page.navigate", { url });

  const evalJS = async (expression) => {
    const res = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
    if (res.exceptionDetails) {
      throw new Error(`JS error: ${res.exceptionDetails.text}`);
    }
    return res.result?.value;
  };

  const waitFor = async (selector, timeoutMs = 8000) => {
    const start = Date.now();
    while (Date.now() - start < timeoutMs) {
      const found = await evalJS(`Boolean(document.querySelector(${JSON.stringify(selector)}))`);
      if (found) return;
      await new Promise((r) => setTimeout(r, 100));
    }
    throw new Error(`等待元素超时: ${selector}`);
  };

  const click = async (selector) => {
    await waitFor(selector);
    await evalJS(`document.querySelector(${JSON.stringify(selector)}).click()`);
  };

  const fill = async (selector, value) => {
    await waitFor(selector);
    await evalJS(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      const proto = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value');
      proto.set.call(el, ${JSON.stringify(value)});
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
    })()`);
  };

  const close = () => {
    try {
      ws.close();
    } catch {}
    try {
      proc.kill();
    } catch {}
    try {
      fs.rmSync(userDataDir, { recursive: true, force: true });
    } catch {}
  };

  return { send, evalJS, waitFor, click, fill, consoleErrors, close };
}

async function main() {
  if (!fs.existsSync(WEB_OUT)) {
    throw new Error("未找到 web/out 静态导出目录，请先运行 build:static");
  }
  const browserBin = findBrowser();
  const state = createFakeBackendState();
  const { server, port } = await startServer(state);
  const baseUrl = `http://127.0.0.1:${port}/ctf/platform/`;
  const cdp = await connectCDP(browserBin, baseUrl);

  try {
    // 1. 默认页：空列表引导 + 高级设置默认折叠 + 展开/折叠不触发探活
    await cdp.waitFor('[data-testid="empty-accounts"]');
    const advHidden = await cdp.evalJS(
      `document.querySelector('[data-testid="advanced-settings-content"]')?.classList.contains('hidden')`,
    );
    assert.equal(advHidden, true, "高级设置默认应折叠");
    const callsBeforeAdv = state.calls.length;
    await cdp.click('[data-testid="advanced-settings-trigger"]');
    await cdp.click('[data-testid="advanced-settings-trigger"]');
    const callsAfterAdv = state.calls.slice(callsBeforeAdv);
    assert.equal(
      callsAfterAdv.some((c) => c.path.includes("probe") || c.path.includes("test") || c.method === "POST"),
      false,
      "展开/折叠高级设置不应触发任何探活或写操作",
    );

    // 2. AE1：CTF2 默认路径添加（无需展开账号高级选项），验证可编辑默认名称
    await cdp.click('[data-testid="empty-add-account-btn"]');
    await cdp.waitFor('[data-testid="acct-label-input"]');
    const defaultLabel = await cdp.evalJS(`document.querySelector('[data-testid="acct-label-input"]').value`);
    assert.ok(defaultLabel.startsWith("ctf2"), `预期默认名称以 ctf2 开头，实际: ${defaultLabel}`);
    await cdp.fill('[data-testid="acct-ctf2-token"]', "synthetic-ctf2-token-1");
    await cdp.click('[data-testid="acct-save-btn"]');
    await cdp.waitFor('[data-testid="platform-group-ctf2"]');

    // 3. AE4：保存并测试遇到 401 —— 只 POST 创建一次，再点测试连接也不重复 POST
    await cdp.click('[data-testid="add-account-btn"]');
    await cdp.fill('[data-testid="acct-label-input"]', "ctf2-fail401");
    await cdp.fill('[data-testid="acct-ctf2-token"]', "synthetic-bad-token");
    await cdp.click('[data-testid="acct-save-test-btn"]');
    await cdp.waitFor('[data-testid="account-row-2"]');
    const postsAfterAE4 = state.calls.filter((c) => c.method === "POST" && c.path === "/api/platform/accounts");
    const testsAfterAE4 = state.calls.filter((c) => c.method === "POST" && c.path === "/api/platform/accounts/2/test");
    assert.equal(postsAfterAE4.length, 2);
    assert.equal(testsAfterAE4.length, 1);
    const row2Text = await cdp.evalJS(`document.querySelector('[data-testid="account-row-2"]').innerText`);
    assert.ok(row2Text.includes("http_401") && row2Text.includes("更新凭据"), `AE4 应提示 http_401 与更新凭据: ${row2Text}`);

    await cdp.click('[data-testid="test-account-2"]');
    await new Promise((r) => setTimeout(r, 200));
    assert.equal(
      state.calls.filter((c) => c.method === "POST" && c.path === "/api/platform/accounts").length,
      2,
      "再次测试不得重复 POST 创建账号",
    );
    assert.equal(
      state.calls.filter((c) => c.method === "POST" && c.path === "/api/platform/accounts/2/test").length,
      2,
      "再次测试应发送第 2 次测试请求",
    );

    // 4. AE3：仅改名不发凭据；开启替换凭据→缺必填被拦截→取消替换→重开不残留秘密→补齐保存
    await cdp.click('[data-testid="manage-creds-1"]');
    await cdp.fill('[data-testid="acct-label-input"]', "ctf2-slow-renamed");
    await cdp.click('[data-testid="acct-save-btn"]');
    await new Promise((r) => setTimeout(r, 250));
    const putCalls1 = state.calls.filter((c) => c.method === "PUT" && c.path === "/api/platform/accounts/1");
    assert.equal(putCalls1.length, 1);
    assert.equal(putCalls1[0].body.token, undefined, "仅改名不得发送 token");
    assert.equal(putCalls1[0].body.credentials, undefined, "仅改名不得发送 credentials");

    await cdp.click('[data-testid="manage-creds-1"]');
    await cdp.click('[data-testid="toggle-replace-creds"]');
    await cdp.click('[data-testid="acct-save-btn"]');
    await new Promise((r) => setTimeout(r, 100));
    assert.equal(
      state.calls.filter((c) => c.method === "PUT" && c.path === "/api/platform/accounts/1").length,
      1,
      "替换模式漏填 token 应阻止提交",
    );
    await cdp.fill('[data-testid="acct-ctf2-token"]', "synthetic-unsaved-secret");
    await cdp.click('[data-testid="toggle-replace-creds"]');
    await cdp.click('[data-testid="toggle-replace-creds"]');
    const reopenedVal = await cdp.evalJS(`document.querySelector('[data-testid="acct-ctf2-token"]').value`);
    assert.equal(reopenedVal, "", "取消替换后重新开启不得残留秘密");
    await cdp.fill('[data-testid="acct-ctf2-token"]', "synthetic-new-token");
    await cdp.click('[data-testid="acct-save-btn"]');
    await new Promise((r) => setTimeout(r, 250));
    assert.equal(
      state.calls.filter((c) => c.method === "PUT" && c.path === "/api/platform/accounts/1").length,
      2,
      "补齐新 token 后应成功 PUT",
    );

    // 5. 行级并发与草稿保护：延迟测试账号 1，同时打开编辑账号 2 改名，账号 1 完成后账号 2 草稿不被重置
    await cdp.click('[data-testid="test-account-1"]');
    await cdp.click('[data-testid="manage-creds-2"]');
    await cdp.fill('[data-testid="acct-label-input"]', "draft-preserved-during-refresh");
    await new Promise((r) => setTimeout(r, 550));
    const draftAfterRefresh = await cdp.evalJS(`document.querySelector('[data-testid="acct-label-input"]').value`);
    assert.equal(draftAfterRefresh, "draft-preserved-during-refresh", "其他账号测试刷新不得重置正在编辑的草稿");
    await cdp.evalJS(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`);
    await new Promise((r) => setTimeout(r, 150));

    // 6. MCP 创建请求在途时折叠高级设置：再展开不得显示一次性 token
    await cdp.click('[data-testid="advanced-settings-trigger"]');
    await cdp.fill("#mcp-grant-name", "smoke-grant");
    await cdp.click('[data-testid="mcp-create-btn"]');
    await cdp.click('[data-testid="advanced-settings-trigger"]');
    await new Promise((r) => setTimeout(r, 450));
    await cdp.click('[data-testid="advanced-settings-trigger"]');
    const mcpTokenShown = await cdp.evalJS(`Boolean(document.querySelector('[data-testid="mcp-new-token"]'))`);
    assert.equal(mcpTokenShown, false, "在途 MCP 创建期间折叠高级设置，再展开不得回写一次性 token");

    // 7. 适配器体检凭据在保存关闭后跨模板清空
    await cdp.click('[data-testid="adapter-card-custom-ctf"]');
    await cdp.waitFor('[data-testid="cred-api_token"]');
    await cdp.fill('[data-testid="cred-api_token"]', "synthetic-probe-secret-1");
    await cdp.click('[data-testid="adapter-save"]');
    await new Promise((r) => setTimeout(r, 250));
    await cdp.click('[data-testid="adapter-card-ctfd"]');
    await cdp.waitFor('[data-testid="cred-api_token"]');
    const probeVal = await cdp.evalJS(`document.querySelector('[data-testid="cred-api_token"]').value`);
    assert.equal(probeVal, "", "适配器保存关闭后打开其他模板不得残留体检凭据");
    await cdp.evalJS(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`);
    await new Promise((r) => setTimeout(r, 150));

    // 8. 禁用账号：键盘打开更多菜单触发禁用后，测试按钮不可用、编辑对话框提示已禁用且不自动启用
    await cdp.waitFor('[data-testid="more-actions-2"]');
    await cdp.evalJS(`(() => {
      const trigger = document.querySelector('[data-testid="more-actions-2"]');
      trigger.focus();
      trigger.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
    })()`);
    await cdp.waitFor('[role="menuitem"]');
    await cdp.evalJS(`(() => {
      const items = Array.from(document.querySelectorAll('[role="menuitem"]'));
      const btn = items.find((el) => el.textContent?.includes("禁用账号"));
      if (!btn) throw new Error("未找到禁用账号菜单项");
      btn.click();
    })()`);
    await new Promise((r) => setTimeout(r, 250));
    assert.equal(
      state.calls.filter((c) => c.method === "POST" && c.path === "/api/platform/accounts/2/disable").length,
      1,
      "应发送 1 次禁用请求",
    );
    const testBtnDisabled = await cdp.evalJS(`document.querySelector('[data-testid="test-account-2"]').disabled`);
    assert.equal(testBtnDisabled, true, "禁用后测试连接按钮应不可用");
    await cdp.click('[data-testid="manage-creds-2"]');
    await cdp.waitFor('[data-testid="acct-save-test-btn"]');
    const saveTestDisabled = await cdp.evalJS(`document.querySelector('[data-testid="acct-save-test-btn"]').disabled`);
    assert.equal(saveTestDisabled, true, "禁用账号编辑时保存并测试按钮应不可用");
    await cdp.evalJS(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`);
    await new Promise((r) => setTimeout(r, 150));

    // 9. 窄屏 375px 与桌面 1440px 横向溢出检查
    for (const width of [1440, 375]) {
      await cdp.send("Emulation.setDeviceMetricsOverride", { width, height: 900, deviceScaleFactor: 1, mobile: width < 500 });
      await new Promise((r) => setTimeout(r, 150));
      const overflow = await cdp.evalJS(`document.documentElement.scrollWidth - document.documentElement.clientWidth`);
      assert.ok(overflow <= 2, `视口 ${width}px 存在横向溢出: ${overflow}px`);
    }

    assert.equal(cdp.consoleErrors.length, 0, `控制台出现错误: ${cdp.consoleErrors.join("; ")}`);
    console.log(
      "PASS: platform-account-ui-smoke (R1-R4, R6, R8, R9, AE1, AE3, AE4, disabled-ui, concurrent-draft, mcp-collapse-token, adapter-probe-clear, 1440px/375px)",
    );
  } finally {
    cdp.close();
    server.close();
  }
}

main().catch((err) => {
  console.error("FAIL:", err);
  process.exit(1);
});
