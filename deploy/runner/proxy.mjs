// 隔离网络的 egress 允许列表代理（KTD4）。
//
// - 允许列表条目精确到 host:port；`*.example.com:443` 只匹配子域，不匹配 apex。
// - 拒绝 IP 直连、localhost、以及解析到回环/私网/链路本地/ULA/组播的域名。
// - 校验通过后按已解析地址拨号，不再二次解析（避免校验与连接之间的 TOCTOU）。
// - HTTP 绝对 URI 与 CONNECT 走同一套检查；拒绝信息不回显 URL（其中可能含凭据）。
// - 允许列表为空即全部拒绝，不会退化成开放代理。
import http from "node:http";
import net from "node:net";
import dns from "node:dns";
import { pathToFileURL } from "node:url";

const DEFAULT_PORT = 3128;

export class ProxyBlocked extends Error {}

function normalizeHost(hostname) {
  return String(hostname || "").trim().toLowerCase().replace(/\.$/, "");
}

function isLoopbackName(host) {
  return host === "localhost" || host.endsWith(".localhost");
}

// IPv4 私网/回环/链路本地/保留段。表意直白优于位运算，便于逐项新增。
function isForbiddenIPv4(address) {
  const parts = address.split(".").map(Number);
  if (parts.length !== 4 || parts.some((n) => !Number.isInteger(n) || n < 0 || n > 255)) return true;
  const [a, b] = parts;
  if (a === 0 || a === 10 || a === 127) return true;
  if (a === 100 && b >= 64 && b <= 127) return true; // CGNAT 100.64.0.0/10
  if (a === 169 && b === 254) return true; // link-local
  if (a === 172 && b >= 16 && b <= 31) return true; // 172.16.0.0/12
  if (a === 192 && b === 168) return true; // 192.168.0.0/16
  if (a >= 224) return true; // 组播 + 保留 + 广播
  return false;
}

function isForbiddenIPv6(address) {
  const value = address.toLowerCase();
  if (value === "::" || value === "::1") return true;
  const mapped = value.match(/^::ffff:(\d+\.\d+\.\d+\.\d+)$/);
  if (mapped) return isForbiddenIPv4(mapped[1]);
  if (/^f[cd][0-9a-f]{2}:/.test(value)) return true; // ULA fc00::/7
  if (/^fe[89ab][0-9a-f]:/.test(value)) return true; // link-local fe80::/10
  if (value.startsWith("ff")) return true; // 组播
  return false;
}

export function isForbiddenAddress(address) {
  const family = net.isIP(address);
  if (family === 4) return isForbiddenIPv4(address);
  if (family === 6) return isForbiddenIPv6(address);
  return true;
}

export function parseAllowList(spec) {
  const rules = [];
  for (const raw of String(spec || "").split(",")) {
    const entry = raw.trim();
    if (!entry) continue;
    const match = entry.match(/^(\*\.)?([^:\s/]+):(\d{1,5})$/);
    if (!match) throw new Error(`允许列表条目必须形如 host:port（可带 *. 前缀）: ${entry}`);
    const host = normalizeHost(match[2]);
    const port = Number(match[3]);
    if (!host || net.isIP(host) || isLoopbackName(host)) throw new Error(`允许列表不接受 IP 或 localhost: ${entry}`);
    if (!(port > 0 && port < 65536)) throw new Error(`允许列表端口非法: ${entry}`);
    rules.push({ host, port, wildcard: Boolean(match[1]) });
  }
  return rules;
}

export function matchAllowRule(rules, hostname, port) {
  const host = normalizeHost(hostname);
  if (!host || net.isIP(host)) return null;
  for (const rule of rules) {
    if (rule.port !== port) continue;
    if (rule.wildcard ? host.endsWith(`.${rule.host}`) : host === rule.host) return rule;
  }
  return null;
}

// 返回已校验的拨号地址；任何失败都以 ProxyBlocked 抛出，调用方据此拒绝。
// policy 仅供本地回环测试注入，生产路径不传（默认 isForbiddenAddress）。
export async function resolveAllowedHost(hostname, port, rules, lookup = dns.promises.lookup, policy = isForbiddenAddress) {
  const host = normalizeHost(hostname);
  if (!host) throw new ProxyBlocked("目标为空");
  if (net.isIP(host)) throw new ProxyBlocked(`拒绝 IP 直连: ${host}`);
  if (isLoopbackName(host)) throw new ProxyBlocked(`拒绝回环主机: ${host}`);
  if (!matchAllowRule(rules, host, port)) throw new ProxyBlocked(`未列入允许列表: ${host}:${port}`);
  let answers;
  try {
    answers = await lookup(host, { all: true, verbatim: true });
  } catch {
    throw new ProxyBlocked(`解析失败: ${host}`);
  }
  const list = Array.isArray(answers) ? answers : [answers];
  if (!list.length) throw new ProxyBlocked(`解析无结果: ${host}`);
  for (const item of list) {
    if (policy(item.address)) throw new ProxyBlocked(`解析到禁止地址: ${host}`);
  }
  return { address: list[0].address, family: list[0].family, host, port };
}

function reply(res, status, text) {
  if (res.headersSent) {
    res.destroy();
    return;
  }
  res.writeHead(status, { "content-type": "text/plain; charset=utf-8", connection: "close" });
  res.end(`${text}\n`);
}

function rejectConnect(socket, status, reason) {
  if (socket.writable) socket.write(`HTTP/1.1 ${status} ${reason}\r\n\r\n`);
  socket.destroy();
}

// resolve 与 policy 仅供测试注入已校验地址；生产路径一律走 resolveAllowedHost。
export function createProxyServer(options = {}) {
  const rules = options.rules || parseAllowList(options.allowList ?? options.allow ?? "");
  const lookup = options.lookup || dns.promises.lookup;
  const policy = options.policy || isForbiddenAddress;
  const resolve = options.resolve || ((hostname, port) => resolveAllowedHost(hostname, port, rules, lookup, policy));
  const log = options.logger || console;

  const server = http.createServer((req, res) => {
    let target;
    try {
      target = new URL(req.url);
    } catch {
      reply(res, 400, "bad target");
      return;
    }
    if (target.protocol !== "http:") {
      reply(res, 400, "只支持绝对 http:// 目标，https 请用 CONNECT");
      return;
    }
    if (target.username || target.password) {
      reply(res, 400, "目标 URL 不得携带凭据");
      return;
    }
    const port = Number(target.port || 80);
    resolve(target.hostname, port)
      .then(({ address, family }) => {
        const upstream = http.request(
          {
            host: address,
            family,
            port,
            method: req.method,
            path: target.pathname + target.search,
            headers: req.headers,
            agent: false,
          },
          (up) => {
            res.writeHead(up.statusCode || 502, up.headers);
            up.pipe(res);
          },
        );
        upstream.on("error", () => reply(res, 502, "upstream error"));
        req.pipe(upstream);
      })
      .catch((err) => {
        log.warn?.(`proxy denied: ${err.message}`);
        reply(res, 403, err.message || "egress blocked");
      });
  });

  server.on("connect", (req, socket, head) => {
    const authority = String(req.url || "");
    const match = authority.match(/^([^:[\]]+):(\d{1,5})$/);
    if (!match) {
      rejectConnect(socket, 400, "Bad Request");
      return;
    }
    const port = Number(match[2]);
    resolve(match[1], port)
      .then(({ address, family }) => {
        const upstream = net.connect({ host: address, family, port });
        upstream.on("connect", () => {
          socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
          if (head && head.length) upstream.write(head);
          upstream.pipe(socket);
          socket.pipe(upstream);
        });
        upstream.on("error", () => rejectConnect(socket, 502, "Bad Gateway"));
        socket.on("error", () => upstream.destroy());
        socket.on("close", () => upstream.destroy());
      })
      .catch((err) => {
        log.warn?.(`proxy denied: ${err.message}`);
        rejectConnect(socket, 403, "Forbidden");
      });
  });

  server.on("clientError", (_err, socket) => socket.destroy());
  return server;
}

export function startProxyFromEnv() {
  const port = Number(process.env.PORT || DEFAULT_PORT);
  const rules = parseAllowList(process.env.ALLOW_HOSTS || "");
  const server = createProxyServer({ rules });
  process.on("uncaughtException", (err) => console.error("proxy uncaught:", err.message));
  server.listen(port, "0.0.0.0", () => {
    console.log(`egress proxy on :${port} allow=${rules.map((r) => `${r.wildcard ? "*." : ""}${r.host}:${r.port}`).join(",") || "none"}`);
  });
  return server;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) startProxyFromEnv();
