#!/usr/bin/env node
// 发布清单验收（V1/V7 的身份面）：把清单里的源码修订、四镜像身份、编排摘要与
// runner 容器内的实际客户端版本逐项对齐。只读本机 git 与 Docker，不联网、不调用
// 模型、不启动验收栈、不改镜像/容器/卷。
//
//   node scripts/verify-runner-release.mjs                       # 取 dist/runner-release/ 最新清单
//   node scripts/verify-runner-release.mjs --manifest dist/runner-release/manifest-<sha>.json
//   node scripts/verify-runner-release.mjs --no-images           # 只核对清单、源码与编排摘要
import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { composeDigest, renderCompose } from './check-runner-release.mjs';

const REPO = fileURLToPath(new URL('../', import.meta.url));
const SCHEMA = 'ctftutor-runner-release/v1';
const COMPOSE_FILE = 'deploy/runner/docker-compose.runner.yml';
const MANIFEST_DIR = 'dist/runner-release';
const IMAGES = [
  ['app', '应用'],
  ['runner', 'runner'],
  ['egressProxy', 'egress 代理'],
  ['modelForward', '模型转发'],
];
const LEGACY_TAGS = {
  app: 'ctftutor:local',
  runner: 'ctftutor-runner:local',
  egressProxy: 'ctftutor-egress-proxy:local',
  modelForward: 'ctftutor-model-forward:local',
};
// 不进入任何镜像的改动：文档、任务/状态账本，以及只驱动构建而不被 COPY 的脚本。
const NON_BUILD = [/^docs\//, /^tasks\//, /^\.context\//, /^feedback\//, /^changelog\//, /^plans\//, /^dist\//, /^upstream\//, /^evidence\//, /^scripts\//];

const stats = { pass: 0, fail: 0, skip: 0 };
const notes = [];

function record(name, ok, detail = '') {
  const status = ok === 'skip' ? 'SKIP' : ok ? 'PASS' : 'FAIL';
  console.log(`${status} ${name}${detail ? ` (${detail})` : ''}`);
  if (status === 'PASS') stats.pass++;
  else if (status === 'SKIP') stats.skip++;
  else stats.fail++;
}

function summary() {
  for (const note of notes) console.log(`NOTE ${note}`);
  console.log(`checks=${stats.pass + stats.fail + stats.skip} pass=${stats.pass} fail=${stats.fail} skip=${stats.skip}`);
  process.exitCode = stats.fail ? 1 : 0;
}

function git(args) {
  const result = spawnSync('git', args, { cwd: REPO, encoding: 'utf8' });
  if (result.error) throw new Error(`git 不可用: ${result.error.message}`);
  return result;
}

function gitOk(args) {
  const result = git(args);
  if (result.status !== 0) throw new Error((result.stderr || '').trim().split('\n')[0] || `git ${args[0]} 退出 ${result.status}`);
  return result.stdout.trim();
}

function gitTry(args) {
  return git(args).status === 0;
}

// 清单只约束"镜像内容与源码一致"：清单提交之后的提交若未触碰构建输入，
// 仍可作为同一组产物的身份；改成构建输入就必须重新构建并出清单。
function isBuildInput(file) {
  if (NON_BUILD.some(pattern => pattern.test(file))) return false;
  return !(file.endsWith('.md') && !file.startsWith('skills/'));
}

function pickManifest() {
  const dir = path.join(REPO, MANIFEST_DIR);
  if (!fs.existsSync(dir)) throw new Error(`${MANIFEST_DIR}/ 不存在，先跑 scripts/build-runner-release.sh`);
  const names = fs.readdirSync(dir).filter(name => /^manifest-.+\.json$/.test(name));
  if (!names.length) throw new Error(`${MANIFEST_DIR}/ 下没有 manifest-*.json`);
  const newest = names
    .map(name => ({ name, mtime: fs.statSync(path.join(dir, name)).mtimeMs }))
    .sort((left, right) => right.mtime - left.mtime || right.name.localeCompare(left.name))[0];
  return path.join(dir, newest.name);
}

function imageInfo(tag) {
  const result = spawnSync('docker', ['image', 'inspect', '--format', '{{json .}}', tag], { encoding: 'utf8' });
  if (result.status !== 0) return null;
  try {
    return JSON.parse(result.stdout);
  } catch {
    return null;
  }
}

// 每个客户端单独以 --entrypoint 启动：pi 是 /usr/local/bin/pi 指向包内 cli.js 的
// 符号链接，能跑通即说明跨阶段 COPY 后的解析根仍与安装时一致。
function containerProbe(tag, entrypoint, args) {
  const result = spawnSync(
    'docker',
    ['run', '--rm', '--network', 'none', '--entrypoint', entrypoint, tag, ...args],
    { encoding: 'utf8', timeout: 120000 },
  );
  if (result.error || result.status !== 0) return null;
  return result.stdout.trim().split('\n')[0].trim();
}

let manifestPath;
let noImages = false;
for (let index = 2; index < process.argv.length; index++) {
  const arg = process.argv[index];
  if (arg === '--manifest') manifestPath = path.resolve(process.argv[++index]);
  else if (arg === '--no-images') noImages = true;
  else {
    console.error(`未知参数: ${arg}`);
    process.exit(2);
  }
}
if (!manifestPath) {
  try {
    manifestPath = pickManifest();
  } catch (error) {
    console.error(error.message);
    process.exit(2);
  }
}
console.log(`manifest=${path.relative(REPO, manifestPath).split(path.sep).join('/')}${noImages ? ' (--no-images)' : ''}`);

let manifest;
try {
  manifest = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
  record('清单可解析', true);
} catch (error) {
  record('清单可解析', false, error.message);
  summary();
  process.exit(1);
}

record('清单 schema', manifest.schema === SCHEMA, `schema 为 ${manifest.schema}`);
const source = manifest.source || {};
const images = manifest.images || {};
const clients = manifest.clients || {};
const commit = String(source.commit || '');
const sha = String(source.sha || '');

const head = gitOk(['rev-parse', 'HEAD']);
if (!/^[0-9a-f]{40}$/.test(commit)) {
  record('清单源码提交可用', false, `source.commit 为 ${commit || '(空)'}`);
} else if (!gitTry(['cat-file', '-e', `${commit}^{commit}`])) {
  record('清单源码提交可用', false, `提交 ${commit.slice(0, 12)} 不在本仓库`);
} else {
  record('清单源码提交可用', true);
  if (commit === head) {
    record('清单源码与 HEAD 一致', true);
  } else if (!gitTry(['merge-base', '--is-ancestor', commit, head])) {
    record('清单源码与 HEAD 一致', false, `清单提交 ${commit.slice(0, 12)} 不是 HEAD ${head.slice(0, 12)} 的祖先`);
  } else {
    const changed = gitOk(['diff', '--name-only', commit, head]).split('\n').map(line => line.trim()).filter(Boolean);
    const buildInputs = changed.filter(isBuildInput);
    record(
      '清单源码与 HEAD 一致',
      buildInputs.length === 0,
      buildInputs.length
        ? `清单提交后改动了构建输入: ${buildInputs.slice(0, 4).join(', ')}${buildInputs.length > 4 ? ` 等 ${buildInputs.length} 个` : ''}`
        : `HEAD ${head.slice(0, 12)} 领先清单 ${commit.slice(0, 12)}，${changed.length} 个改动均非构建输入`,
    );
  }
}

// 已跟踪文件被改动才说明源码偏离清单；未跟踪文件不属于清单那次提交的源码树，
// 只作为提示列出，避免把别人的临时产物当成发布阻断。
const dirty = git(['status', '--porcelain=v1'])
  .stdout.split(/\r?\n/)
  .filter(Boolean)
  .map(line => ({ code: line.slice(0, 2).trim(), file: line.slice(2).trimStart().split(' -> ').pop() }));
const modifiedInputs = dirty.filter(entry => entry.code !== '??' && isBuildInput(entry.file));
record('工作区无已跟踪的构建输入改动', modifiedInputs.length === 0, modifiedInputs.slice(0, 4).map(entry => entry.file).join(', '));
if (dirty.length) {
  notes.push(`工作区有 ${dirty.length} 个未提交改动，不进入本次清单：${dirty.slice(0, 4).map(entry => entry.file).join(', ')}${dirty.length > 4 ? ' 等' : ''}`);
}

record('清单 source.sha 对应提交', sha.replace(/-dirty$/, '').length >= 12 && commit.startsWith(sha.replace(/-dirty$/, '')), `sha ${sha} / commit ${commit.slice(0, 12)}`);
const tagsOk = IMAGES.every(([key]) => typeof (images[key] || {}).tag === 'string' && images[key].tag.endsWith(`:${sha}`));
record('四镜像标签带源码版本', tagsOk, IMAGES.map(([key]) => (images[key] || {}).tag || '(缺)').join(', '));
record(
  '清单客户端版本固定',
  /^\d+\.\d+\.\d+$/.test(String(clients.claude || '')) && /^\d+\.\d+\.\d+$/.test(String(clients.pi || '')) && /^v?\d+\.\d+\.\d+$/.test(String(clients.node || '')),
  `clients: ${JSON.stringify(clients)}`,
);

const composeInfo = manifest.compose || {};
record('清单记录编排文件', composeInfo.file === COMPOSE_FILE, `compose.file 为 ${composeInfo.file}`);

let config = null;
try {
  config = renderCompose(REPO, {
    CTF_RUNNER_IMAGE: (images.runner || {}).tag,
    CTF_EGRESS_IMAGE: (images.egressProxy || {}).tag,
    CTF_MODEL_FORWARD_IMAGE: (images.modelForward || {}).tag,
  });
} catch (error) {
  record('清单编排摘要与当前编排一致', noImages ? 'skip' : false, error.message);
}
if (config) {
  const digest = composeDigest(config);
  record('清单编排摘要与当前编排一致', composeInfo.sha256 === digest, `清单 ${composeInfo.sha256} / 实测 ${digest}`);
}

if (noImages) {
  record('镜像身份与容器内客户端版本', 'skip', '--no-images 只做静态核对');
} else {
  for (const [key, label] of IMAGES) {
    const image = images[key] || {};
    const info = imageInfo(image.tag);
    if (!info) {
      record(`镜像 ${label} 本地存在`, false, `docker image inspect ${image.tag || '(缺 tag)'} 失败`);
      continue;
    }
    record(`镜像 ${label} 本地存在`, true);
    record(`镜像 ${label} ID 与清单一致`, info.Id === image.id, `清单 ${image.id} / 本地 ${info.Id}`);
    record(`镜像 ${label} 标签指向该镜像`, (info.RepoTags || []).includes(image.tag), `RepoTags: ${(info.RepoTags || []).join(',')}`);
  }

  for (const [key, label] of IMAGES) {
    const legacy = LEGACY_TAGS[key];
    const info = imageInfo(legacy);
    if (!info) {
      record(`旧恢复点 ${legacy} 未被覆盖`, 'skip', '本机无该标签');
      continue;
    }
    const intact = info.Id !== (images[key] || {}).id;
    record(`旧恢复点 ${legacy} 未被覆盖`, intact, intact ? `保留为独立旧版本 ${info.Id.slice(7, 19)}` : `与清单中${label}镜像同 ID，旧版本已被覆盖`);
  }

  const runnerTag = (images.runner || {}).tag;
  const link = containerProbe(runnerTag, 'sh', ['-c', 'readlink /usr/local/bin/pi']);
  record('runner 内 pi 为符号链接', Boolean(link) && link.startsWith('../lib/node_modules/'), link || '读取 /usr/local/bin/pi 失败');
  for (const [name, args, want] of [
    ['node', ['-v'], String(clients.node || '').replace(/^v/, '')],
    ['claude', ['--version'], String(clients.claude || '')],
    ['pi', ['--version'], String(clients.pi || '')],
  ]) {
    const output = containerProbe(runnerTag, name, args);
    const found = output ? (output.match(/^v?(\d+\.\d+\.\d+)/) || [])[1] : null;
    record(`runner 内 ${name} 版本与清单一致`, found === want, `清单 ${want} / 容器 ${found || (output === null ? '启动失败' : output)}`);
  }
}

summary();
