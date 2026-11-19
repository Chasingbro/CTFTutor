// 固定单端口模型转发（KTD4）：只把 env 指定的一对上游 host:port 接进隔离网络。
// 客户端无法指定目标，因此不会退化成"放开 host.docker.internal"。
import net from "node:net";
import { pathToFileURL } from "node:url";

export function createForwardServer({ upstreamHost, upstreamPort, logger = console } = {}) {
  const host = String(upstreamHost || "").trim();
  const port = Number(upstreamPort);
  if (!host || host.includes("/") || !(port > 0 && port < 65536)) {
    throw new Error("model-forward 需要唯一上游 host:port（UPSTREAM_HOST / UPSTREAM_PORT）");
  }

  return net.createServer({ allowHalfOpen: true }, (client) => {
    const upstream = net.connect({ host, port });
    client.pipe(upstream);
    upstream.pipe(client);
    const abort = () => {
      client.destroy();
      upstream.destroy();
    };
    client.on("error", abort);
    upstream.on("error", abort);
    client.on("close", () => upstream.end());
    upstream.on("close", () => client.end());
    logger.debug?.(`model-forward: session -> ${host}:${port}`);
  });
}

export function startForwardFromEnv() {
  const listen = Number(process.env.LISTEN_PORT || 3425);
  const server = createForwardServer({
    upstreamHost: process.env.UPSTREAM_HOST,
    upstreamPort: process.env.UPSTREAM_PORT,
  });
  process.on("uncaughtException", (err) => console.error("model-forward uncaught:", err.message));
  server.listen(listen, "0.0.0.0", () => {
    console.log(`model forward :${listen} -> ${process.env.UPSTREAM_HOST}:${process.env.UPSTREAM_PORT}`);
  });
  return server;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) startForwardFromEnv();
