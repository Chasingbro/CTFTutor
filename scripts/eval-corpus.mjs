#!/usr/bin/env node
// 评测语料构建（benchmark harness P2-1）：登录 → preflight 逐题校验 → 落盘 corpus.json。
// 题目是否合格只由 preflight 裁决（复用建批快照判据），本脚本不重写模板规则。
import fs from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

// preflight 单次最多 50 题，超过要分片。
const PREFLIGHT_MAX = 50;
const DEFAULT_PASSWORD_ENV = 'CTF_EVAL_PASSWORD';
const DEFAULT_OUT = 'data/eval/corpus.json';
const DEFAULT_HOLDOUT = 0.25;
const TIMEOUT_MS = 60_000;

const FLAGS = new Map([
  ['--base-url', 'baseUrl'],
  ['--username', 'username'],
  ['--password-env', 'passwordEnv'],
  ['--task-ids', 'taskIds'],
  ['--holdout', 'ratio'],
  ['--out', 'out'],
]);

// 留出集的判定：按 id 升序取尾部，题量至少 1、且不超过一半，
// 保证 >=2 题时训练集与留出集都非空；单题不拆分（不能既训练又留出）。
export function splitHoldout(ids, ratio) {
  const sorted = ids.slice().sort((a, b) => a - b);
  if (sorted.length < 2) return [];
  const n = Math.min(Math.max(1, Math.round(sorted.length * ratio)), Math.floor(sorted.length / 2));
  return sorted.slice(-n);
}

export function buildCorpus({ taskIds, preflight, ratio }) {
  const ok = new Set(preflight.filter(p => p.ok).map(p => p.task_id));
  const ids = taskIds.filter(id => ok.has(id));
  const holdout = new Set(splitHoldout(ids, ratio));
  return {
    created_at: new Date().toISOString(),
    holdout_ratio: ratio,
    tasks: ids.map(id => ({ task_id: id, holdout: holdout.has(id) })),
    preflight,
  };
}

export function chunkIds(ids, size = PREFLIGHT_MAX) {
  const groups = [];
  for (let i = 0; i < ids.length; i += size) groups.push(ids.slice(i, i + size));
  return groups;
}

function parseTaskIds(raw) {
  const ids = [];
  for (const part of String(raw).split(',')) {
    const text = part.trim();
    if (!text) continue;
    const id = Number(text);
    if (!Number.isInteger(id) || id <= 0) throw new Error(`--task-ids 含非法 id: ${text}`);
    if (!ids.includes(id)) ids.push(id);
  }
  if (!ids.length) throw new Error('--task-ids 不能为空（形如 1,2,3）');
  return ids;
}

export function parseArgs(argv) {
  const raw = { passwordEnv: DEFAULT_PASSWORD_ENV, out: DEFAULT_OUT, ratio: String(DEFAULT_HOLDOUT) };
  for (let i = 0; i < argv.length; i++) {
    const flag = argv[i];
    const key = FLAGS.get(flag);
    if (!key) throw new Error(`未知参数: ${flag}`);
    const value = argv[++i];
    if (value === undefined) throw new Error(`参数缺少取值: ${flag}`);
    raw[key] = value;
  }
  if (!raw.baseUrl) throw new Error('缺少 --base-url');
  let parsed;
  try { parsed = new URL(raw.baseUrl); } catch { throw new Error(`--base-url 不是合法 URL: ${raw.baseUrl}`); }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') throw new Error('--base-url 只支持 http/https');
  if (!raw.username) throw new Error('缺少 --username');
  if (!raw.taskIds) throw new Error('缺少 --task-ids');
  const ratio = Number(raw.ratio);
  if (!Number.isFinite(ratio) || ratio < 0 || ratio > 1) throw new Error(`--holdout 须为 0–1 的小数: ${raw.ratio}`);
  if (!raw.passwordEnv) throw new Error('缺少 --password-env');
  if (!raw.out) throw new Error('缺少 --out');
  return {
    baseUrl: parsed.origin + parsed.pathname.replace(/\/+$/, ''),
    username: raw.username,
    passwordEnv: raw.passwordEnv,
    taskIds: parseTaskIds(raw.taskIds),
    ratio,
    out: raw.out,
  };
}

async function postJson(url, body, token) {
  const headers = { 'Content-Type': 'application/json' };
  if (token) headers.Authorization = `Bearer ${token}`;
  const endpoint = new URL(url).pathname;
  let res;
  try {
    res = await fetch(url, { method: 'POST', headers, body: JSON.stringify(body), signal: AbortSignal.timeout(TIMEOUT_MS) });
  } catch (error) {
    throw new Error(`请求 ${endpoint} 失败: ${error.cause?.code ?? error.cause?.message ?? error.message}`);
  }
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : {}; } catch { data = null; }
  if (!res.ok) throw new Error(`POST ${endpoint} 返回 ${res.status}: ${data?.error ?? text.slice(0, 200)}`);
  if (data === null) throw new Error(`POST ${endpoint} 返回非 JSON 响应`);
  return data;
}

async function login(baseUrl, username, password) {
  const body = await postJson(`${baseUrl}/api/auth/login`, { username, password });
  if (!body.token) throw new Error('登录响应缺少 token');
  return body.token;
}

async function preflightAll(baseUrl, token, taskIds) {
  const items = [];
  for (const group of chunkIds(taskIds)) {
    const body = await postJson(`${baseUrl}/api/ctf/evaluations/preflight`, { task_ids: group }, token);
    if (!Array.isArray(body.items)) throw new Error('preflight 响应缺少 items 数组');
    items.push(...body.items);
  }
  return items;
}

async function run(opts, password) {
  const token = await login(opts.baseUrl, opts.username, password);
  const preflight = await preflightAll(opts.baseUrl, token, opts.taskIds);
  const corpus = buildCorpus({ taskIds: opts.taskIds, preflight, ratio: opts.ratio });
  const out = path.resolve(opts.out);
  await fs.mkdir(path.dirname(out), { recursive: true });
  await fs.writeFile(out, `${JSON.stringify(corpus, null, 2)}\n`);

  const holdout = corpus.tasks.filter(t => t.holdout).length;
  const failed = preflight.filter(p => !p.ok);
  console.log(`语料: 请求 ${opts.taskIds.length} 题，通过预检 ${corpus.tasks.length} 题，留出 ${holdout} 题，训练 ${corpus.tasks.length - holdout} 题`);
  for (const item of failed) console.log(`  跳过 task ${item.task_id}: ${item.reason || '未通过预检'}`);
  console.log(`写入: ${out}`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    const opts = parseArgs(process.argv.slice(2));
    const password = process.env[opts.passwordEnv];
    if (!password) throw new Error(`环境变量 ${opts.passwordEnv} 未设置（密码只从环境变量读取，不走命令行）`);
    await run(opts, password);
  } catch (error) {
    console.error(`eval-corpus: ${error.message}`);
    process.exitCode = 1;
  }
}
