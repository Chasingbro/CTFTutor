#!/usr/bin/env node
// U3 验收：用替身配置（独特标记串，非真实凭据）在独立容器里跑 deploy/runner/entry.sh，
// 断言最小复制、0700/0600、源只读且摘要不变、坏输入非零退出、输出不含标记。
// 不构建 runner 镜像，只用已在本地的 node:22-bookworm。
//
//   node scripts/verify-runner-credentials.mjs [--image node:22-bookworm] [--skip-heavy]
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import crypto from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const REPO = fileURLToPath(new URL('../', import.meta.url));
const ENTRY = path.join(REPO, 'deploy/runner/entry.sh');
const failures = [];
const cleanup = [];
let image = process.env.CTF_VERIFY_IMAGE || 'node:22-bookworm';

// --skip-heavy 只表示"不构建 runner 镜像"（本脚本始终复用本地 node 基础镜像）。
for (const arg of process.argv.slice(2)) {
  if (arg === '--skip-heavy') continue;
  if (arg.startsWith('--image=')) {
    image = arg.slice('--image='.length);
    continue;
  }
  console.error(`未知参数: ${arg}`);
  process.exit(2);
}

function check(name, ok, detail = '') {
  console.log(`${ok ? 'PASS' : 'FAIL'} ${name}${ok || !detail ? '' : ` (${detail})`}`);
  if (!ok) failures.push(name);
}

function docker(args, options = {}) {
  const result = spawnSync('docker', args, { encoding: 'utf8', ...options });
  if (result.error) throw new Error(`docker 不可用: ${result.error.message}`);
  return result;
}

function hostPath(target) {
  return path.resolve(target).replace(/\\/g, '/');
}

const PREPARE = `
import fs from "node:fs";
import path from "node:path";

const root = "/src";
const marker = process.env.MARKER;
const kind = process.env.CASE;

function place(relative, text, mode = 0o600) {
  const target = path.join(root, relative);
  fs.mkdirSync(path.dirname(target), { recursive: true });
  fs.writeFileSync(target, text);
  fs.chmodSync(target, mode);
}

if (kind !== "empty") {
  place("claude/settings.json", JSON.stringify({ marker, env: { ANTHROPIC_BASE_URL: "http://127.0.0.1:3425" } }, null, 2) + "\\n");
  place("claude/.claude.json", JSON.stringify({ marker, project: "/app" }) + "\\n");
  place("pi/agent/auth.json", JSON.stringify({ marker, provider: "standin" }) + "\\n");
  place("pi/agent/settings.json", JSON.stringify({ marker }) + "\\n");
  // 未声明的文件必须不被复制
  place("claude/history.json", JSON.stringify({ marker: marker + "-history" }) + "\\n");
  place("other/notes.txt", marker + "-other\\n");
}
if (kind === "badjson") place("claude/settings.json", "{ not json\\n");
if (kind === "unreadable") {
  fs.chmodSync(path.join(root, "claude/settings.json"), 0o000);
}
for (const entry of fs.readdirSync(root, { recursive: true })) fs.chownSync(path.join(root, entry), 10001, 10001);
fs.chownSync("/home", 10001, 10001);
fs.chmodSync("/home", 0o755);
`;

const INSPECT = `
import fs from "node:fs";
import path from "node:path";

const home = process.env.HOME;
const expectBaseUrl = process.env.EXPECT_BASE_URL;
const out = { files: [], dirs: [], rewritten: null };
function walk(dir) {
  if (!fs.existsSync(dir)) return;
  for (const item of fs.readdirSync(dir, { withFileTypes: true })) {
    const target = path.join(dir, item.name);
    const stat = fs.lstatSync(target);
    if (item.isDirectory()) {
      out.dirs.push({ path: path.relative(home, target), mode: (stat.mode & 0o777).toString(8) });
      walk(target);
    } else {
      out.files.push({ path: path.relative(home, target), mode: (stat.mode & 0o777).toString(8) });
    }
  }
}
walk(home);
try {
  const settings = JSON.parse(fs.readFileSync(path.join(home, ".claude/settings.json"), "utf8"));
  out.rewritten = settings?.env?.ANTHROPIC_BASE_URL === expectBaseUrl;
} catch {
  out.rewritten = false;
}
console.log(JSON.stringify(out));
`;

const workdir = fs.mkdtempSync(path.join(os.tmpdir(), 'ctf runner creds '));
const marker = `STANDIN-${crypto.randomBytes(4).toString('hex')}`;
const stubDir = path.join(workdir, 'stub');
fs.mkdirSync(stubDir, { recursive: true });
fs.writeFileSync(path.join(workdir, 'prepare.mjs'), PREPARE);
fs.writeFileSync(path.join(workdir, 'inspect.mjs'), INSPECT);
fs.writeFileSync(path.join(stubDir, 'start.sh'), '#!/bin/sh\necho stub-start-executed\n');

for (let index = 0; index < 12; index++) {
  const name = `ctftutor-verify-creds-${process.pid}-${index}`;
  cleanup.push(`docker volume rm -f ${name}`);
}

let volumeIndex = 0;
function newVolume() {
  const name = `ctftutor-verify-creds-${process.pid}-${volumeIndex++}`;
  const created = docker(['volume', 'create', name]);
  if (created.status !== 0) throw new Error(`docker volume create 失败: ${created.stderr.trim()}`);
  return name;
}

function seed(kind) {
  const source = newVolume();
  const home = newVolume();
  const prepared = docker([
    'run', '--rm',
    '-v', `${source}:/src`,
    '-v', `${home}:/home`,
    '-v', `${hostPath(workdir)}:/seed:ro`,
    '-e', `CASE=${kind}`,
    '-e', `MARKER=${marker}`,
    '--user', '0:0',
    image, 'node', '/seed/prepare.mjs',
  ]);
  if (prepared.status !== 0) throw new Error(`准备替身配置失败: ${prepared.stderr.trim()}`);
  return { source, home };
}

function sourceHash(volume) {
  const result = docker(['run', '--rm', '-v', `${volume}:/mnt/client-config:ro`, image, 'sh', '-c', 'cd /mnt/client-config && find . -type f -exec sha256sum {} + | sort']);
  if (result.status !== 0) throw new Error(`计算源摘要失败: ${result.stderr.trim()}`);
  return crypto.createHash('sha256').update(result.stdout).digest('hex');
}

function runEntry({ source, home }, extraEnv = {}) {
  const envArgs = Object.entries({ HOME: '/home/runner', CTF_CONFIG_SRC: '/mnt/client-config', ...extraEnv }).flatMap(([key, value]) => ['-e', `${key}=${value}`]);
  return docker([
    'run', '--rm',
    '--user', '10001:10001',
    '-v', `${source}:/mnt/client-config:ro`,
    '-v', `${home}:/home`,
    '-v', `${hostPath(ENTRY)}:/usr/local/bin/runner-entry.sh:ro`,
    '-v', `${hostPath(path.join(stubDir, 'start.sh'))}:/app/start.sh:ro`,
    ...envArgs,
    image, 'sh', '/usr/local/bin/runner-entry.sh',
  ]);
}

function inspectHome({ home }, expectBaseUrl) {
  const result = docker(['run', '--rm', '--user', '10001:10001', '-v', `${home}:/home:ro`, '-v', `${hostPath(workdir)}:/seed:ro`, '-e', 'HOME=/home/runner', '-e', `EXPECT_BASE_URL=${expectBaseUrl}`, image, 'node', '/seed/inspect.mjs']);
  if (result.status !== 0) throw new Error(`读取运行副本失败: ${result.stderr.trim()}`);
  return JSON.parse(result.stdout.trim().split('\n').pop());
}

try {
  // A. 空配置源：跳过并明确打印，不阻断启动
  {
    const volumes = seed('empty');
    const run = runEntry(volumes);
    check('空配置源仍启动', run.status === 0, run.stderr.trim().split('\n').pop());
    check('空配置源打印 client config: none', /client config: none/.test(run.stdout));
    check('空配置源不创建客户端目录', inspectHome(volumes, '').files.length === 0);
  }

  // B. 正常配置：只复制声明文件，权限收紧，副本改写，源不变
  {
    const volumes = seed('good');
    const before = sourceHash(volumes.source);
    const run = runEntry(volumes, { CTF_CLAUDE_BASE_URL: 'http://model-forward:3425' });
    check('正常配置退出码为 0', run.status === 0, run.stderr.trim().split('\n').pop());
    check('正常配置执行到启动脚本', /stub-start-executed/.test(run.stdout));
    const listing = inspectHome(volumes, 'http://model-forward:3425');
    const copied = listing.files.map((file) => file.path).sort();
    check('只复制四个声明文件', JSON.stringify(copied) === JSON.stringify(['.claude.json', '.claude/settings.json', '.pi/agent/auth.json', '.pi/agent/settings.json']), copied.join(','));
    check('文件权限为 0600', listing.files.every((file) => file.mode === '600'), listing.files.map((file) => `${file.path}:${file.mode}`).join(','));
    check('目录权限为 0700', listing.dirs.length >= 2 && listing.dirs.every((dir) => dir.mode === '700'), listing.dirs.map((dir) => `${dir.path}:${dir.mode}`).join(','));
    check('副本 ANTHROPIC_BASE_URL 已改写', listing.rewritten === true);
    check('宿主源摘要不变', sourceHash(volumes.source) === before);
    check('入口输出不含替身标记', !`${run.stdout}\n${run.stderr}\n${JSON.stringify(listing)}`.includes(marker));
  }

  // C. 坏 JSON：非零退出并指出文件
  {
    const volumes = seed('badjson');
    const run = runEntry(volumes);
    check('坏 JSON 非零退出', run.status !== 0, `status=${run.status}`);
    check('坏 JSON 报出文件与原因', /client config: .*claude\/settings\.json.*JSON/.test(run.stderr));
    check('坏 JSON 不启动服务', !/stub-start-executed/.test(run.stdout));
    check('坏 JSON 输出不含替身标记', !`${run.stdout}${run.stderr}`.includes(marker));
  }

  // D. 存在但不可读：非零退出并指出文件
  {
    const volumes = seed('unreadable');
    const run = runEntry(volumes);
    check('不可读配置非零退出', run.status !== 0, `status=${run.status}`);
    check('不可读配置报出文件', /client config: claude\/settings\.json.*不可读/.test(run.stderr), run.stderr.trim().split('\n').pop());
  }

  // E. 源目录只读挂载：运行侧无法写回
  {
    const volumes = seed('good');
    const write = docker(['run', '--rm', '--user', '10001:10001', '-v', `${volumes.source}:/mnt/client-config:ro`, image, 'sh', '-c', 'touch /mnt/client-config/probe']);
    check('源目录只读', write.status !== 0, `status=${write.status}`);
  }
} finally {
  for (const command of cleanup) spawnSync(command.split(' ')[0], command.split(' ').slice(1));
  fs.rmSync(workdir, { recursive: true, force: true });
}

console.log(`checks failed=${failures.length} image=${image}`);
process.exitCode = failures.length ? 1 : 0;
