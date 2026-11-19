// 单端口模型转发：只把 model upstream（默认宿主 Magpie 3425）接到隔离网络。
// 不接受其他目标，避免退化成“放开 host.docker.internal”。
import net from "node:net";

const LISTEN = Number(process.env.LISTEN_PORT || 3425);
const UPSTREAM_HOST = process.env.UPSTREAM_HOST || "host.docker.internal";
const UPSTREAM_PORT = Number(process.env.UPSTREAM_PORT || 3425);

const server = net.createServer((client) => {
  const upstream = net.connect(UPSTREAM_PORT, UPSTREAM_HOST);
  client.pipe(upstream);
  upstream.pipe(client);
  const close = () => {
    client.destroy();
    upstream.destroy();
  };
  client.on("error", close);
  upstream.on("error", close);
  client.on("close", () => upstream.destroy());
  upstream.on("close", () => client.destroy());
});

process.on("uncaughtException", (err) => console.error("model-forward uncaught:", err.message));
server.listen(LISTEN, "0.0.0.0", () => console.log(`model forward :${LISTEN} -> ${UPSTREAM_HOST}:${UPSTREAM_PORT}`));
