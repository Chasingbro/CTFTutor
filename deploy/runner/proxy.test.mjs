// egress 代理的本地回环测试：不放行任何真实第三方，只验证允许/拒绝逻辑与拨号路径。
import assert from "node:assert/strict";
import http from "node:http";
import net from "node:net";
import { once } from "node:events";
import test from "node:test";
import {
  createProxyServer,
  isForbiddenAddress,
  parseAllowList,
  resolveAllowedHost,
} from "./proxy.mjs";

const CRED_MARKER = "STANDIN-CRED-MARKER-7f3c";

async function listen(server) {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return server.address().port;
}

async function startProxy(options) {
  const server = createProxyServer({ logger: { warn() {}, debug() {} }, ...options });
  const port = await listen(server);
  return {
    port,
    close: () =>
      new Promise((resolve) => {
        server.closeAllConnections?.();
        server.close(() => resolve());
      }),
  };
}

function httpGet(proxyPort, target, extraHeaders = {}) {
  const host = target.startsWith("http://") ? new URL(target).host : "api.example.com";
  return new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: proxyPort,
        method: "GET",
        path: target,
        headers: { connection: "close", host, ...extraHeaders },
        agent: false,
      },
      (res) => {
        let body = "";
        res.setEncoding("utf8");
        res.on("data", (chunk) => (body += chunk));
        res.on("end", () => resolve({ status: res.statusCode, body }));
      },
    );
    req.on("error", reject);
    req.end();
  });
}

function connectTunnel(proxyPort, authority) {
  return new Promise((resolve, reject) => {
    const socket = net.connect(proxyPort, "127.0.0.1");
    let buffer = "";
    socket.on("error", reject);
    socket.on("connect", () => {
      socket.write(`CONNECT ${authority} HTTP/1.1\r\nHost: ${authority}\r\n\r\n`);
    });
    socket.on("data", function onData(chunk) {
      buffer += chunk.toString("latin1");
      if (buffer.includes("\r\n\r\n")) {
        socket.off("data", onData);
        const status = Number(buffer.split(" ")[1]);
        resolve({ status, socket, head: buffer });
      }
    });
  });
}

test("parseAllowList 只接受 host:port，拒绝 IP、localhost 与缺端口条目", () => {
  assert.deepEqual(parseAllowList("api.example.com:443, *.models.example.com:8443"), [
    { host: "api.example.com", port: 443, wildcard: false },
    { host: "models.example.com", port: 8443, wildcard: true },
  ]);
  for (const bad of ["api.example.com", "https://api.example.com:443", "10.0.0.1:443", "localhost:80", "api.example.com:0"]) {
    assert.throws(() => parseAllowList(bad), /允许列表/, bad);
  }
});

test("isForbiddenAddress 拒绝回环/私网/链路本地/ULA/组播，无法解析的值按禁止处理", () => {
  for (const address of [
    "127.0.0.1", "10.0.0.1", "172.16.0.1", "172.31.255.254", "192.168.1.1",
    "169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1", "255.255.255.255",
    "::1", "::", "fd00::1", "fc00::1", "fe80::1", "ff02::1", "::ffff:10.0.0.1",
    "not-an-ip", "",
  ]) {
    assert.equal(isForbiddenAddress(address), true, address);
  }
  for (const address of ["8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"]) {
    assert.equal(isForbiddenAddress(address), false, address);
  }
});

const publicLookup = async () => [{ address: "93.184.216.34", family: 4 }];

test("resolveAllowedHost 精确匹配 host:port 并返回已校验地址", async () => {
  const rules = parseAllowList("api.example.com:443");
  const target = await resolveAllowedHost("API.Example.com.", 443, rules, publicLookup);
  assert.equal(target.address, "93.184.216.34");
  for (const [host, port] of [
    ["api.example.com", 8443],
    ["sub.api.example.com", 443],
    ["other.example.com", 443],
    ["93.184.216.34", 443],
    ["localhost", 443],
  ]) {
    await assert.rejects(() => resolveAllowedHost(host, port, rules, publicLookup), /拒绝|未列入|回环/, `${host}:${port}`);
  }
});

test("通配规则只匹配子域，不匹配 apex", async () => {
  const rules = parseAllowList("*.example.com:443");
  assert.equal((await resolveAllowedHost("a.example.com", 443, rules, publicLookup)).address, "93.184.216.34");
  await assert.rejects(() => resolveAllowedHost("example.com", 443, rules, publicLookup), /未列入/);
  await assert.rejects(() => resolveAllowedHost("a.example.net", 443, rules, publicLookup), /未列入/);
});

test("DNS 解析到私网、解析失败、空允许列表一律拒绝", async () => {
  const rules = parseAllowList("api.example.com:443");
  const privateLookup = async () => [{ address: "10.1.2.3", family: 4 }];
  await assert.rejects(() => resolveAllowedHost("api.example.com", 443, rules, privateLookup), /禁止地址/);
  const mixedLookup = async () => [
    { address: "93.184.216.34", family: 4 },
    { address: "127.0.0.1", family: 4 },
  ];
  await assert.rejects(() => resolveAllowedHost("api.example.com", 443, rules, mixedLookup), /禁止地址/);
  await assert.rejects(
    () => resolveAllowedHost("api.example.com", 443, rules, async () => { throw new Error("ENOTFOUND"); }),
    /解析失败/,
  );
  await assert.rejects(() => resolveAllowedHost("api.example.com", 443, [], publicLookup), /未列入/);
});

test("HTTP 绝对 URI：放行条目可达，其他端口/未列域/IP/私网解析全拒绝", async (t) => {
  const upstream = http.createServer((_req, res) => res.writeHead(200).end("upstream-ok"));
  const upstreamPort = await listen(upstream);
  t.after(() => upstream.close());

  // 注入"本机监听器"地址并放宽地址类别检查：允许列表匹配与拨号路径仍是生产代码，
  // 私有地址策略由上面的 resolveAllowedHost 单测覆盖。
  const loopbackLookup = async () => [{ address: "127.0.0.1", family: 4 }];
  const proxy = await startProxy({
    allowList: `api.example.com:${upstreamPort}`,
    lookup: loopbackLookup,
    policy: () => false,
  });
  t.after(() => proxy.close());

  const ok = await httpGet(proxy.port, `http://api.example.com:${upstreamPort}/hello`);
  assert.equal(ok.status, 200);
  assert.equal(ok.body, "upstream-ok");

  for (const target of [
    `http://api.example.com:${upstreamPort + 1}/`,
    `http://sub.api.example.com:${upstreamPort}/`,
    "http://127.0.0.1/",
    "http://localhost/",
  ]) {
    const res = await httpGet(proxy.port, target);
    assert.equal(res.status, 403, target);
  }

  const privateProxy = await startProxy({
    allowList: "blocked.example:80",
    lookup: async () => [{ address: "10.1.2.3", family: 4 }],
  });
  t.after(() => privateProxy.close());
  const blocked = await httpGet(privateProxy.port, "http://blocked.example:80/");
  assert.equal(blocked.status, 403);
  assert.match(blocked.body, /禁止地址/);
});

test("CONNECT 与 HTTP 走同一检查：放行可打隧道，其余 403/400", async (t) => {
  const echo = net.createServer((socket) => socket.pipe(socket));
  const echoPort = await listen(echo);
  t.after(() => echo.close());

  const proxy = await startProxy({
    allowList: `api.example.com:${echoPort}`,
    lookup: async () => [{ address: "127.0.0.1", family: 4 }],
    policy: () => false,
  });
  t.after(() => proxy.close());

  const tunnel = await connectTunnel(proxy.port, `api.example.com:${echoPort}`);
  assert.equal(tunnel.status, 200);
  tunnel.socket.write("ping-through-tunnel");
  const [echoed] = await once(tunnel.socket, "data");
  assert.equal(echoed.toString(), "ping-through-tunnel");
  tunnel.socket.destroy();

  const otherPort = await connectTunnel(proxy.port, `api.example.com:${echoPort + 1}`);
  assert.equal(otherPort.status, 403);
  otherPort.socket.destroy();

  const ipLiteral = await connectTunnel(proxy.port, "127.0.0.1:443");
  assert.equal(ipLiteral.status, 403);
  ipLiteral.socket.destroy();

  const malformed = await connectTunnel(proxy.port, "[::1]:443");
  assert.equal(malformed.status, 400);
  malformed.socket.destroy();

  const noList = await startProxy({ allowList: "" });
  t.after(() => noList.close());
  const empty = await connectTunnel(noList.port, "api.example.com:443");
  assert.equal(empty.status, 403);
  empty.socket.destroy();
});

test("拒绝信息不回显 URL 中的凭据", async (t) => {
  const proxy = await startProxy({ allowList: "api.example.com:443", lookup: publicLookup });
  t.after(() => proxy.close());

  const target = `http://user:${CRED_MARKER}@api.example.com:443/`;
  const res = await httpGet(proxy.port, target);
  assert.equal(res.status, 400);
  assert.doesNotMatch(res.body, new RegExp(CRED_MARKER));

  const authority = `user:${CRED_MARKER}@api.example.com:443`;
  const tunnel = await connectTunnel(proxy.port, authority);
  assert.equal(tunnel.status, 400);
  assert.doesNotMatch(tunnel.head, new RegExp(CRED_MARKER));
  tunnel.socket.destroy();
});

test("非绝对 URI 的目标返回 400 而不是崩溃", async (t) => {
  const proxy = await startProxy({ allowList: "api.example.com:443", lookup: publicLookup });
  t.after(() => proxy.close());
  const res = await httpGet(proxy.port, "/relative-only");
  assert.equal(res.status, 400);
});
