// 最小 egress 代理：只放行 ALLOW_HOSTS 中列出的域名（精确或后缀匹配），
// 拒绝 IP 直连与回环目标。runner 在 internal 网络内，唯一出口是它。
import http from "node:http";
import net from "node:net";

const PORT = Number(process.env.PORT || 3128);
const ALLOW = (process.env.ALLOW_HOSTS || "")
  .split(",")
  .map((h) => h.trim().toLowerCase())
  .filter(Boolean);

function allowed(hostname) {
  const host = (hostname || "").toLowerCase().replace(/\.$/, "");
  if (!host || net.isIP(host) || host === "localhost" || host.endsWith(".localhost")) return false;
  return ALLOW.some((rule) => host === rule || host.endsWith("." + rule));
}

const server = http.createServer((req, res) => {
  let target;
  try {
    target = new URL(req.url);
  } catch {
    res.writeHead(400).end("bad target");
    return;
  }
  if (!allowed(target.hostname)) {
    res.writeHead(403).end("egress blocked");
    return;
  }
  const upstream = http.request(
    {
      host: target.hostname,
      port: target.port || 80,
      path: target.pathname + target.search,
      method: req.method,
      headers: req.headers,
    },
    (up) => {
      res.writeHead(up.statusCode || 502, up.headers);
      up.pipe(res);
    },
  );
  upstream.on("error", () => res.writeHead(502).end("upstream error"));
  req.pipe(upstream);
});

server.on("connect", (req, socket, head) => {
  const [hostname, port] = (req.url || "").split(":");
  if (!allowed(hostname)) {
    socket.write("HTTP/1.1 403 Forbidden\r\n\r\n");
    socket.destroy();
    return;
  }
  const upstream = net.connect(Number(port) || 443, hostname, () => {
    socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
    upstream.write(head);
    upstream.pipe(socket);
    socket.pipe(upstream);
  });
  upstream.on("error", () => socket.destroy());
  socket.on("error", () => upstream.destroy());
  socket.on("close", () => upstream.destroy());
});

server.on("clientError", (_err, socket) => socket.destroy());
process.on("uncaughtException", (err) => console.error("proxy uncaught:", err.message));

server.listen(PORT, "0.0.0.0", () => console.log(`egress proxy on :${PORT} allow=${ALLOW.join(",")}`));
