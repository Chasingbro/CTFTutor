#!/usr/bin/env node
// U2 验收：先断言合并后的 compose 配置里没有 socket / 开发挂载 / 宿主直达出口，
// 再可选 --live 用本机监听器跑一遍代理与固定转发器的真实进程（不请求任何第三方）。
//
//   node scripts/verify-runner-network.mjs            # 静态（默认）
//   node scripts/verify-runner-network.mjs --live     # 静态 + 本机监听器 smoke
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { fileURLToPath } from 'node:url';
import { renderCompose } from './check-runner-release.mjs';

const REPO = fileURLToPath(new URL('../', import.meta.url));
const failures = [];

function check(name, ok, detail = '') {
  const suffix = !ok && detail ? ` (${detail})` : '';
  console.log(`${ok ? 'PASS' : 'FAIL'} ${name}${suffix}`);
  if (!ok) failures.push(name);
}

function staticChecks(root) {
  const config = renderCompose(root);
  const services = config.services || {};
  const runner = services.runner || {};
  check('project 名独立', config.name === 'ctftutor-runner-acceptance', `实际 ${config.name}`);
  check('internal 网络标记为 internal', (config.networks?.internal?.internal) === true);
  check('出口网络与 internal 分开', Boolean(config.networks?.egress));

  const runnerNetworks = Object.keys(runner.networks || {});
  check('runner 只接 internal', runnerNetworks.length === 1 && runnerNetworks[0] === 'internal', runnerNetworks.join(','));
  for (const name of ['egress-proxy', 'model-forward']) {
    const networks = Object.keys((services[name] || {}).networks || {});
    check(`${name} 只加出口网`, networks.length === 2 && networks.includes('internal') && networks.includes('egress'), networks.join(','));
  }

  // Docker 不会为只挂 internal 网络的容器建立宿主端口绑定（实测被丢弃），
  // 因此 runner 不发布端口；管理入口只用文档化的本机回环隧道。
  const publishers = Object.entries(services).filter(([, service]) => (service.ports || []).length).map(([name]) => name);
  check('全栈不发布宿主端口', publishers.length === 0, publishers.join(','));
  for (const name of ['runner-pg', 'egress-proxy', 'model-forward', 'runner']) {
    check(`${name} 不发布宿主端口`, !((services[name] || {}).ports || []).length);
  }

  const binds = Object.values(services).flatMap((service) => (service.volumes || []).filter((volume) => volume.type === 'bind'));
  check('全栈不挂 docker.sock', binds.every((volume) => !/docker\.sock/.test(String(volume.source))), binds.map((v) => v.source).join(','));
  check('全栈不挂开发 data/skills', binds.every((volume) => !/[\\/](data|skills)([\\/]|$)/i.test(String(volume.source))), binds.map((v) => v.source).join(','));
  const runnerBinds = (runner.volumes || []).filter((volume) => volume.type === 'bind');
  check('runner 只挂只读配置源', runnerBinds.length === 1 && runnerBinds[0].target === '/mnt/client-config' && runnerBinds[0].read_only === true, JSON.stringify(runnerBinds));
  check('runner 配置源存在', runnerBinds.length === 1 && fs.existsSync(runnerBinds[0].source), runnerBinds.map((v) => v.source).join(','));

  const env = runner.environment || {};
  check('HTTP(S)_PROXY 指向 egress-proxy:3128', env.HTTP_PROXY === 'http://egress-proxy:3128' && env.HTTPS_PROXY === 'http://egress-proxy:3128', `${env.HTTP_PROXY} / ${env.HTTPS_PROXY}`);
  check('模型出口指向 model-forward', String(env.CTF_CLAUDE_BASE_URL || '').startsWith('http://model-forward:3425'), String(env.CTF_CLAUDE_BASE_URL));
  check('NO_PROXY 只含 DB 与回环', String(env.NO_PROXY || '').split(',').filter(Boolean).every((entry) => ['runner-pg', 'model-forward', '127.0.0.1', 'localhost'].includes(entry)), String(env.NO_PROXY));
  check('runner 无 host-gateway', !(runner.extra_hosts || []).length, JSON.stringify(runner.extra_hosts));
  check('model-forward 保留宿主网关', ((services['model-forward'] || {}).extra_hosts || []).length === 1);
  check('无 privileged / host 网络 / cap_add', Object.values(services).every((service) => service.privileged !== true && service.network_mode !== 'host' && !(service.cap_add || []).length));
  console.log(`INFO 编排 ${path.relative(root, path.join(root, 'deploy/runner/docker-compose.runner.yml'))} 服务=${Object.keys(services).join(',')}`);
}

async function freePort() {
  const server = net.createServer();
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const { port } = server.address();
  server.close();
  await once(server, 'close');
  return port;
}

function waitForLine(child, pattern, timeoutMs = 8000) {
  return new Promise((resolve, reject) => {
    let buffer = '';
    const timer = setTimeout(() => reject(new Error(`等待 ${pattern} 超时，输出: ${buffer.slice(-400)}`)), timeoutMs);
    const onData = (chunk) => {
      buffer += chunk.toString();
      if (pattern.test(buffer)) {
        clearTimeout(timer);
        resolve(buffer);
      }
    };
    child.stdout.on('data', onData);
    child.stderr.on('data', onData);
    child.on('exit', (code) => {
      clearTimeout(timer);
      reject(new Error(`进程提前退出 code=${code}，输出: ${buffer.slice(-400)}`));
    });
  });
}

function httpViaProxy(port, target) {
  return new Promise((resolve, reject) => {
    const req = http.request(
      { host: '127.0.0.1', port, path: target, method: 'GET', headers: { host: new URL(target, 'http://placeholder').host, connection: 'close' }, agent: false },
      (res) => {
        let body = '';
        res.setEncoding('utf8');
        res.on('data', (chunk) => (body += chunk));
        res.on('end', () => resolve({ status: res.statusCode, body }));
      },
    );
    req.on('error', reject);
    req.end();
  });
}

function connectViaProxy(port, authority) {
  return new Promise((resolve, reject) => {
    const socket = net.connect(port, '127.0.0.1');
    let buffer = '';
    socket.on('error', reject);
    socket.on('connect', () => socket.write(`CONNECT ${authority} HTTP/1.1\r\nHost: ${authority}\r\n\r\n`));
    socket.on('data', function onData(chunk) {
      buffer += chunk.toString('latin1');
      if (buffer.includes('\r\n\r\n')) {
        socket.off('data', onData);
        resolve({ status: Number(buffer.split(' ')[1]), socket });
      }
    });
  });
}

async function liveChecks(root) {
  const proxyPort = await freePort();
  const proxy = spawn(process.execPath, [path.join(root, 'deploy/runner/proxy.mjs')], {
    env: { ...process.env, PORT: String(proxyPort), ALLOW_HOSTS: 'api.invalid:443' },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  try {
    await waitForLine(proxy, /egress proxy on/);
    const listed = await httpViaProxy(proxyPort, 'http://api.invalid:443/');
    check('允许条目解析失败即拒绝（无外部请求）', listed.status === 403, `status=${listed.status}`);
    const localhost = await httpViaProxy(proxyPort, 'http://localhost/');
    check('localhost 被拒绝', localhost.status === 403, `status=${localhost.status}`);
    const ipLiteral = await httpViaProxy(proxyPort, 'http://127.0.0.1:9787/');
    check('IP 直连被拒绝', ipLiteral.status === 403, `status=${ipLiteral.status}`);
    const unlisted = await httpViaProxy(proxyPort, 'http://api.unlisted.invalid:443/');
    check('未列入主机被拒绝', unlisted.status === 403, `status=${unlisted.status}`);
    const tunnel = await connectViaProxy(proxyPort, 'api.unlisted.invalid:443');
    check('CONNECT 同样被拒绝', tunnel.status === 403, `status=${tunnel.status}`);
    tunnel.socket.destroy();
  } finally {
    proxy.kill();
  }

  const sockets = new Set();
  const echo = net.createServer((socket) => {
    sockets.add(socket);
    socket.on('error', () => {});
    socket.on('close', () => sockets.delete(socket));
    socket.pipe(socket);
  });
  echo.listen(0, '127.0.0.1');
  await once(echo, 'listening');
  const echoPort = echo.address().port;
  const forwardPort = await freePort();
  const forward = spawn(process.execPath, [path.join(root, 'deploy/runner/model-forward.mjs')], {
    env: { ...process.env, LISTEN_PORT: String(forwardPort), UPSTREAM_HOST: '127.0.0.1', UPSTREAM_PORT: String(echoPort) },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  try {
    await waitForLine(forward, /model forward/);
    const client = net.connect(forwardPort, '127.0.0.1');
    client.on('error', () => {});
    await once(client, 'connect');
    client.write('ping-forward');
    const [data] = await once(client, 'data');
    check('forwarder 只转发到声明的上游', data.toString() === 'ping-forward', JSON.stringify(data.toString()));
    client.destroy();
  } finally {
    forward.kill();
    for (const socket of sockets) socket.destroy();
    echo.close();
  }

  const misconfigured = spawn(process.execPath, [path.join(root, 'deploy/runner/model-forward.mjs')], {
    env: { ...process.env, LISTEN_PORT: String(await freePort()), UPSTREAM_HOST: '', UPSTREAM_PORT: '' },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stderr = '';
  misconfigured.stderr.on('data', (chunk) => (stderr += chunk.toString()));
  const [code] = await once(misconfigured, 'exit');
  check('forwarder 缺少上游即拒绝启动', code !== 0 && /需要唯一上游/.test(stderr), `code=${code}`);
}

const root = REPO;
const live = process.argv.includes('--live');
const unknown = process.argv.slice(2).filter((arg) => arg !== '--live' && arg !== '--static');
if (unknown.length) {
  console.error(`未知参数: ${unknown.join(' ')}`);
  process.exit(2);
}
try {
  staticChecks(root);
} catch (error) {
  check('编排可渲染', false, error.message);
}
if (live) await liveChecks(root);
console.log(`checks failed=${failures.length}${live ? ' (live)' : ' (static)'}`);
process.exitCode = failures.length ? 1 : 0;
