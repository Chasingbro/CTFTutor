#!/usr/bin/env node
// U4 门禁：静态校验 Linux VM 策略与 cloud-init 模板。纯静态、不接触 Hyper-V，
// 因此在 Linux/CI 上也能跑；真实 VM 启动证据由预检脚本与 U5 负责。
//
//   node scripts/check-linux-vm-image.mjs
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const REPO = fileURLToPath(new URL('../', import.meta.url));
const POLICY = path.join(REPO, 'deploy', 'executor', 'vm', 'policy.yml');
const USER_DATA = path.join(REPO, 'deploy', 'executor', 'vm', 'cloud-init', 'user-data');
const META_DATA = path.join(REPO, 'deploy', 'executor', 'vm', 'cloud-init', 'meta-data');

// 单次运行的硬上限：R12 只允许 2 vCPU / 4 GiB；磁盘与制品另有上限。
export const LIMIT_CAP = {
  vcpus: 2,
  memory_bytes: 4294967296,
  disk_bytes: 68719476736,
  artifact_bytes: 1073741824,
};

const SHA256 = /^sha256:[0-9a-f]{64}$/;
const PLACEHOLDER = /^__[A-Z0-9_]+__$/;
const PERSONAL_PATH = /(^|[/\\])(users|appdata|desktop|documents|_project)([/\\]|$)/i;
const WINDOWS_ABSOLUTE = /(^|[\s"'(=])[A-Za-z]:[\\/]/m;
const PRIVATE_KEY = /-----BEGIN [A-Z ]*PRIVATE KEY-----/;
const PLAINTEXT_SECRET = /^\s*(password|passwd|plain_text_passwd|chpasswd)\s*:/im;

// 保留/业务网络：host、Default Switch 和既有栈都不得进 VM 策略。
const RESERVED_NETWORKS = [
  /^host$/,
  /^default switch$/,
  /^defaultswitch$/,
  /^bridge$/,
  /^none$/,
  /^nat$/,
  /^(ctftutor-net|ctftutor_default)$/,
  /^artex_/,
  /^gzctf-/,
  /^p3y-box-/,
  /^agentrange_/,
];

function need(checks, name, ok, detail = '') {
  checks.push({ name, ok: Boolean(ok), detail });
}

// 顶层键片段：只取该键下方的缩进块，遇到下一个顶格键即结束。
function section(text, key) {
  const lines = text.split(/\r?\n/);
  const out = [];
  let inside = false;
  for (const line of lines) {
    if (new RegExp(`^${key}:`).test(line)) {
      inside = true;
      continue;
    }
    if (inside) {
      if (/^\S/.test(line)) break;
      out.push(line);
    }
  }
  return out.join('\n');
}

function field(text, key) {
  const match = text.match(new RegExp(`^\\s*${key}:\\s*"?(.*?)"?\\s*$`, 'm'));
  return match ? match[1].trim() : '';
}

// 列表项字段：`- id: x` 与同一项下的缩进续行（path/digest）。
function itemField(block, key) {
  const match = block.match(new RegExp(`^\\s*(?:-\\s*)?${key}:\\s*"?(.*?)"?\\s*$`, 'm'));
  return match ? match[1].trim() : '';
}

function isAbsolutePlaceholder(value) {
  return /^(\/|[A-Za-z]:[\\/])/.test(value) && !PERSONAL_PATH.test(value) && !value.startsWith('~');
}

function isReservedNetwork(name) {
  const normalized = name.trim().toLowerCase();
  return RESERVED_NETWORKS.some((pattern) => pattern.test(normalized));
}

function listValues(block, key) {
  return [...block.matchAll(new RegExp(`^\\s*-\\s*${key}:\\s*"?([^"\\r\\n]+?)"?\\s*$`, 'gm'))].map((m) => m[1].trim());
}

function userName(text) {
  return listValues(section(text, 'users'), 'name');
}

export function checkVmPolicy(text) {
  const checks = [];

  const backends = section(text, 'backends')
    .split(/\r?\n/)
    .map((line) => line.match(/^\s*-\s*(\S+)\s*$/))
    .filter(Boolean)
    .map((match) => match[1]);
  need(checks, '登记 linux_vm 后端', backends.length === 1 && backends[0] === 'linux_vm', backends.join(','));

  const root = field(text, 'workspace_root');
  need(checks, '工作区根为绝对占位路径', isAbsolutePlaceholder(root), root);
  need(checks, '工作区根不含个人目录', Boolean(root) && !PERSONAL_PATH.test(root), root);

  const limits = section(text, 'limits');
  for (const key of Object.keys(LIMIT_CAP)) {
    const raw = field(limits, key);
    const positive = /^\d+$/.test(raw) && Number(raw) > 0;
    need(checks, `资源上限 ${key} 为正`, positive, raw || 'missing');
    need(checks, `资源上限 ${key} 不超上限`, positive && Number(raw) <= LIMIT_CAP[key], `${raw} > ${LIMIT_CAP[key]}`);
  }

  const concurrency = field(text, 'concurrency');
  need(checks, '并发为 1', concurrency === '1', concurrency || 'missing');

  // 基础 VHDX 是 disks 列表里登记的第一项，每次运行在其上创建差分盘。
  const base = section(text, 'disks');
  const disks = base.split(/^\s*-\s*id:/m).slice(1);
  need(checks, 'VHDX 显式登记 secure_boot 布尔值', disks.length > 0 && disks.every((disk) => /^\s*secure_boot:\s*(true|false)\s*$/m.test(disk)));
  const baseID = itemField(base, 'id');
  const basePath = itemField(base, 'path');
  const baseDigest = itemField(base, 'digest');
  need(checks, 'VHDX 已登记 ID', /^[A-Za-z0-9._-]+$/.test(baseID), baseID || 'missing');
  need(checks, 'VHDX 路径为绝对占位路径', isAbsolutePlaceholder(basePath), basePath || 'missing');
  need(checks, 'VHDX 路径不含个人目录', Boolean(basePath) && !PERSONAL_PATH.test(basePath), basePath || 'missing');
  need(checks, 'VHDX 按 sha256 摘要登记', SHA256.test(baseDigest), baseDigest || 'missing');

  const networks = section(text, 'networks');
  const names = listValues(networks, 'name');
  const modes = [...networks.matchAll(/^\s*mode:\s*"?([^"\r\n]+?)"?\s*$/gm)].map((m) => m[1].trim());
  need(
    checks,
    '登记内部网络',
    names.length > 0 && modes.length === names.length && modes.every((mode) => mode === 'internal'),
    `${names.join(',')} / ${modes.join(',')}`,
  );
  need(
    checks,
    '网络名不是保留网络',
    names.length > 0 && names.every((name) => !isReservedNetwork(name)),
    names.join(','),
  );
  return checks;
}

function checkNoSecret(checks, text) {
  need(checks, '无明文口令', !PLAINTEXT_SECRET.test(text), PLAINTEXT_SECRET.test(text) ? text.match(PLAINTEXT_SECRET)[0] : '');
  need(checks, '无私钥正文', !PRIVATE_KEY.test(text));
  need(checks, '无本机绝对路径', !WINDOWS_ABSOLUTE.test(text) && !PERSONAL_PATH.test(text));
}

export function checkCloudInitUserData(text) {
  const checks = [];

  const rootLogin =
    /^disable_root:\s*true\s*$/m.test(text) &&
    !/^\s*PermitRootLogin\s+(yes|prohibit-password|without-password)\s*$/im.test(text) &&
    !/^\s*AllowUsers\s+[^\n]*\broot\b/im.test(text);
  const users = userName(text);
  need(
    checks,
    '禁止 root 登录',
    rootLogin && users.length > 0 && !users.includes('root'),
    users.length ? users.join(',') : '未声明用户',
  );

  need(
    checks,
    '禁止 SSH 密码登录',
    /^ssh_pwauth:\s*false\s*$/m.test(text) &&
      !/^\s*PasswordAuthentication\s+yes\s*$/im.test(text) &&
      !/^\s*PermitEmptyPasswords\s+yes\s*$/im.test(text),
  );

  // runcmd 支持 YAML 流式列表（`[systemctl, mask, x]`）与块式列表两种写法。
  need(checks, '关闭无关服务', /systemctl\b[^\n]*\b(mask|disable)\b/.test(section(text, 'runcmd')));
  need(checks, '主机名使用运行时占位符', /^hostname:\s*(\S+)\s*$/m.test(text) && PLACEHOLDER.test(field(text, 'hostname')));

  checkNoSecret(checks, text);
  return checks;
}

export function checkCloudInitMetaData(text) {
  const checks = [];
  need(checks, 'instance-id 使用运行时占位符', PLACEHOLDER.test(field(text, 'instance-id')));
  checkNoSecret(checks, text);
  return checks;
}

function main() {
  // 环境变量只用于把校验器指向坏样本做反例验收，默认始终是仓库内正式文件。
  const file = (key, fallback) => (process.env[key] ? path.resolve(process.env[key]) : fallback);
  const groups = [
    ['policy', checkVmPolicy(fs.readFileSync(file('CTF_LINUX_VM_POLICY', POLICY), 'utf8'))],
    ['user-data', checkCloudInitUserData(fs.readFileSync(file('CTF_LINUX_VM_USER_DATA', USER_DATA), 'utf8'))],
    ['meta-data', checkCloudInitMetaData(fs.readFileSync(file('CTF_LINUX_VM_META_DATA', META_DATA), 'utf8'))],
  ];
  let failures = 0;
  for (const [group, checks] of groups) {
    for (const check of checks) {
      console.log(`${check.ok ? 'PASS' : 'FAIL'} ${group}: ${check.name}${check.ok || !check.detail ? '' : ` (${check.detail})`}`);
      if (!check.ok) failures++;
    }
  }
  console.log(failures ? `\nFAIL 共 ${failures} 项` : '\nPASS 静态检查通过');
  process.exitCode = failures ? 1 : 0;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
