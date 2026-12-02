#!/usr/bin/env node
// 固定题集跑批与报告（benchmark harness P2-2）：登录 → 读语料 → 建批 → 启动 →
// 轮询至终态 → 取指标 → 落盘 report.json/report.md。
// decideVerification 是 P5-2 复用的纯函数；本脚本只跑批与出报告，不改技能文件。
import fs from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const STRATEGIES = ['direct_cli', 'planner_worker'];
const TERMINAL_STATUS = new Set(['completed', 'canceled', 'interrupted', 'blocked']);
const DEFAULT_PASSWORD_ENV = 'CTF_EVAL_PASSWORD';
const DEFAULT_STRATEGY = 'direct_cli';
const DEFAULT_MAX_CONCURRENCY = 2;
const POLL_INTERVAL_MS = 10_000;
const REQUEST_TIMEOUT_MS = 60_000;
// 固定评测每题只试一次：多次尝试会把「偶发通过」混进解题率。
const MAX_ATTEMPTS = 1;

const FLAGS = new Map([
  ['--base-url', 'baseUrl'],
  ['--username', 'username'],
  ['--password-env', 'passwordEnv'],
  ['--corpus', 'corpus'],
  ['--connection-id', 'connectionId'],
  ['--strategy', 'strategy'],
  ['--planner-profile-id', 'plannerProfileId'],
  ['--worker-profile-id', 'workerProfileId'],
  ['--worker-limit', 'workerLimit'],
  ['--budget', 'budget'],
  ['--attempt-timeout-seconds', 'attemptTimeoutSeconds'],
  ['--batch-seconds', 'batchSeconds'],
  ['--max-concurrency', 'maxConcurrency'],
  ['--request-id', 'requestId'],
  ['--timeout-minutes', 'timeoutMinutes'],
  ['--out', 'out'],
]);

function intFlag(raw, flag, { min = 1, max = Infinity } = {}) {
  const n = Number(raw);
  if (!Number.isInteger(n) || n < min || n > max) {
    const range = max === Infinity ? `>= ${min} 的整数` : `${min}–${max} 的整数`;
    throw new Error(`${flag} 须为 ${range}: ${raw}`);
  }
  return n;
}

export function parseArgs(argv) {
  if (argv[0] !== 'run') throw new Error(`缺少子命令 run（收到: ${argv[0] ?? '空'}）`);
  const raw = { passwordEnv: DEFAULT_PASSWORD_ENV, strategy: DEFAULT_STRATEGY, maxConcurrency: String(DEFAULT_MAX_CONCURRENCY) };
  for (let i = 1; i < argv.length; i++) {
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
  if (!raw.passwordEnv) throw new Error('缺少 --password-env');
  if (!raw.corpus) throw new Error('缺少 --corpus');
  if (raw.connectionId === undefined) throw new Error('缺少 --connection-id');
  if (raw.attemptTimeoutSeconds === undefined) throw new Error('缺少 --attempt-timeout-seconds');
  if (raw.batchSeconds === undefined) throw new Error('缺少 --batch-seconds');
  if (raw.timeoutMinutes === undefined) throw new Error('缺少 --timeout-minutes');
  if (!raw.out) throw new Error('缺少 --out');
  if (!STRATEGIES.includes(raw.strategy)) {
    throw new Error(`--strategy 只支持 ${STRATEGIES.join(' / ')}: ${raw.strategy}`);
  }

  let planner = { plannerProfileId: null, workerProfileId: null, workerLimit: null, budget: null };
  if (raw.strategy === 'planner_worker') {
    // 协作前置与建批接口同源：显式角色、worker 上限与预算缺一不可。
    if (raw.plannerProfileId === undefined) throw new Error('planner_worker 需要 --planner-profile-id');
    if (raw.workerProfileId === undefined) throw new Error('planner_worker 需要 --worker-profile-id');
    if (raw.workerLimit === undefined) throw new Error('planner_worker 需要 --worker-limit');
    if (raw.budget === undefined) throw new Error('planner_worker 需要 --budget（JSON 对象）');
    planner = {
      plannerProfileId: intFlag(raw.plannerProfileId, '--planner-profile-id'),
      workerProfileId: intFlag(raw.workerProfileId, '--worker-profile-id'),
      workerLimit: intFlag(raw.workerLimit, '--worker-limit', { max: 8 }),
      budget: parseBudget(raw.budget),
    };
  }
  // direct_cli 的策划者/执行者参数一律丢弃，避免把协作字段带进建批体。

  const timeoutMinutes = Number(raw.timeoutMinutes);
  if (!Number.isFinite(timeoutMinutes) || timeoutMinutes <= 0) {
    throw new Error(`--timeout-minutes 须为正数: ${raw.timeoutMinutes}`);
  }
  return {
    baseUrl: parsed.origin + parsed.pathname.replace(/\/+$/, ''),
    username: raw.username,
    passwordEnv: raw.passwordEnv,
    corpus: raw.corpus,
    connectionId: intFlag(raw.connectionId, '--connection-id'),
    strategy: raw.strategy,
    ...planner,
    attemptTimeoutSeconds: intFlag(raw.attemptTimeoutSeconds, '--attempt-timeout-seconds', { max: 86_400 }),
    batchSeconds: intFlag(raw.batchSeconds, '--batch-seconds', { max: 604_800 }),
    maxConcurrency: intFlag(raw.maxConcurrency, '--max-concurrency', { max: 3 }),
    requestId: raw.requestId ?? null,
    timeoutMinutes,
    out: raw.out,
  };
}

// 预算只在建批时透传，脚本不解释或裁剪口径。
function parseBudget(raw) {
  let budget;
  try { budget = JSON.parse(raw); } catch { throw new Error(`--budget 不是合法 JSON: ${raw}`); }
  if (!budget || typeof budget !== 'object' || Array.isArray(budget)) throw new Error('--budget 须为 JSON 对象');
  return budget;
}

export function buildCreateBody(opts, taskIds, timestamp = Date.now()) {
  if (!Array.isArray(taskIds) || taskIds.length === 0) throw new Error('建批需要至少 1 道题');
  const body = {
    title: `bench ${opts.strategy} ${new Date(timestamp).toISOString()}`,
    connection_id: opts.connectionId,
    task_ids: taskIds.slice(),
    max_concurrency: opts.maxConcurrency,
    max_attempts: MAX_ATTEMPTS,
    attempt_timeout_seconds: opts.attemptTimeoutSeconds,
    batch_seconds: opts.batchSeconds,
    request_id: opts.requestId || `bench-${timestamp}`,
    strategy: opts.strategy,
  };
  if (opts.strategy === 'planner_worker') {
    body.planner_profile_id = opts.plannerProfileId;
    body.worker_profile_id = opts.workerProfileId;
    body.worker_limit = opts.workerLimit;
    body.budget = opts.budget;
  }
  return body;
}

export async function readCorpus(file) {
  let text;
  try {
    text = await fs.readFile(file, 'utf8');
  } catch (error) {
    throw new Error(`读取 corpus 失败（${file}）: ${error.code ?? error.message}`);
  }
  let data;
  try { data = JSON.parse(text); } catch { throw new Error(`corpus 不是合法 JSON: ${file}`); }
  if (!Array.isArray(data?.tasks)) throw new Error(`corpus 缺少 tasks 数组: ${file}`);
  const taskIds = [];
  const holdoutTaskIds = [];
  for (const task of data.tasks) {
    const id = Number(task?.task_id);
    if (!Number.isInteger(id) || id <= 0) throw new Error(`corpus 含非法 task_id: ${JSON.stringify(task?.task_id)}`);
    if (taskIds.includes(id)) continue;
    taskIds.push(id);
    if (task.holdout) holdoutTaskIds.push(id);
  }
  if (!taskIds.length) throw new Error(`corpus 没有可用题目: ${file}`);
  return { taskIds, holdoutTaskIds };
}

export function buildReport(detail, metrics) {
  const detailItems = Array.isArray(detail?.items) ? detail.items : [];
  const metricItems = Array.isArray(metrics?.items) ? metrics.items : [];
  const metricById = new Map(metricItems.map((item) => [item.item_id, item]));
  const merged = new Map();
  for (const item of detailItems) {
    merged.set(item.id, mergeItem(item, metricById.get(item.id)));
  }
  for (const item of metricItems) {
    if (!merged.has(item.item_id)) merged.set(item.item_id, mergeItem(null, item));
  }
  return {
    batch: detail?.batch ?? null,
    summary: detail?.summary ?? null,
    metrics: metrics ?? null,
    items: [...merged.values()],
  };
}

function mergeItem(detailItem, metricItem) {
  return {
    item_id: metricItem?.item_id ?? detailItem?.id ?? null,
    ordinal: detailItem?.ordinal ?? null,
    source_task_id: metricItem?.source_task_id ?? detailItem?.source_task_id ?? null,
    name: metricItem?.name ?? detailItem?.name ?? '',
    status: metricItem?.status ?? detailItem?.status ?? 'unknown',
    attempts: metricItem?.attempts ?? null,
    wall_ms: metricItem?.wall_ms ?? null,
    input_tokens: metricItem?.input_tokens ?? null,
    output_tokens: metricItem?.output_tokens ?? null,
    failure_reasons: metricItem?.failure_reasons ?? {},
  };
}

// 保留与回滚的判据（P5-2 复用）：五条全部满足才 keep，reasons 逐条说明否决原因。
export function decideVerification({ base, verification, holdoutTaskIds, failedTaskIds } = {}) {
  const b = base ?? {};
  const v = verification ?? {};
  const holdout = Array.isArray(holdoutTaskIds) ? holdoutTaskIds : [];
  const failed = Array.isArray(failedTaskIds) ? failedTaskIds : [];
  const reasons = [];

  if (v.status !== 'completed') reasons.push(`验证批次状态为 ${v.status ?? '未知'}，不是 completed`);
  const errorOrBlocked = v.errorOrBlocked;
  if (!Number.isFinite(errorOrBlocked)) {
    // 缺失不能等同于 0：没有该计数就无法证明验证批次没出过 error/blocked。
    reasons.push('verification.errorOrBlocked 缺失或非数字，无法确认 error/blocked 尝试为 0');
  } else if (errorOrBlocked > 0) {
    reasons.push(`验证批次有 ${errorOrBlocked} 次 error/blocked 尝试，须为 0`);
  }
  const baseHoldout = Number(b.holdoutPassed ?? 0);
  const verifyHoldout = Number(v.holdoutPassed ?? 0);
  if (!(verifyHoldout >= baseHoldout)) {
    reasons.push(`holdout 回归：验证 ${verifyHoldout} 题通过 < 基线 ${baseHoldout} 题`);
  }
  const newlyPassed = Array.isArray(v.newlyPassed) ? v.newlyPassed : [];
  if (newlyPassed.length < 1) reasons.push('失败子集没有题目转绿（newlyPassed 为空）');
  if (!failed.length) reasons.push('无法构造验证集：failedTaskIds 为空');
  if (!holdout.length) reasons.push('无法构造验证集：holdoutTaskIds 为空');

  return { keep: reasons.length === 0, reasons };
}

async function requestJson(url, { method = 'GET', body, token } = {}) {
  const headers = {};
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (token) headers.Authorization = `Bearer ${token}`;
  const endpoint = new URL(url).pathname;
  let res;
  try {
    res = await fetch(url, {
      method, headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
    });
  } catch (error) {
    throw new Error(`请求 ${endpoint} 失败: ${error.cause?.code ?? error.cause?.message ?? error.message}`);
  }
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : {}; } catch { data = null; }
  if (!res.ok) throw new Error(`${method} ${endpoint} 返回 ${res.status}: ${data?.error ?? text.slice(0, 200)}`);
  if (data === null) throw new Error(`${method} ${endpoint} 返回非 JSON 响应`);
  return data;
}

async function login(baseUrl, username, password) {
  const body = await requestJson(`${baseUrl}/api/auth/login`, { method: 'POST', body: { username, password } });
  if (!body.token) throw new Error('登录响应缺少 token');
  return body.token;
}

// 超时只退出不取消：批次可能正在产生有效数据，交给人工决定是否 cancel。
async function waitTerminal(baseUrl, token, batchId, { timeoutMinutes, pollIntervalMs, log }) {
  const deadline = Date.now() + timeoutMinutes * 60_000;
  for (;;) {
    const detail = await requestJson(`${baseUrl}/api/ctf/evaluations/${batchId}`, { token });
    const status = detail?.batch?.status;
    if (TERMINAL_STATUS.has(status)) return detail;
    const remaining = deadline - Date.now();
    if (remaining <= 0) return null;
    const wait = Math.min(pollIntervalMs, remaining);
    log(`批次 ${batchId} 状态 ${status ?? '未知'}，${Math.round(wait / 1000)}s 后重试`);
    await new Promise((resolve) => setTimeout(resolve, wait));
  }
}

function fmtSeconds(ms) {
  return ms == null ? '—' : `${(ms / 1000).toFixed(1)}s`;
}

function fmtTokens(input, output, tokenStatus) {
  if (tokenStatus === 'unavailable' || (input == null && output == null)) return '—';
  return `${input ?? 0} / ${output ?? 0}`;
}

function cell(text) {
  return String(text ?? '').replace(/\|/g, '\\|') || '—';
}

export function renderMarkdown(report, corpus) {
  const batch = report.batch ?? {};
  const totals = report.metrics?.totals ?? {};
  const tokenStatus = report.metrics?.token_status ?? 'unavailable';
  const lines = [];
  lines.push(`# 评测报告 ${batch.title ?? `批次 ${batch.id ?? ''}`}`.trim(), '');
  lines.push('## 批次', '');
  lines.push(`- 批次: ${batch.id ?? '—'}`);
  lines.push(`- 状态: ${batch.status ?? '—'}`);
  if (batch.block_reason) lines.push(`- 阻塞原因: ${batch.block_reason}`);
  lines.push(`- 策略: ${batch.strategy || '—'}`);
  lines.push(`- 连接: ${batch.connection_id ?? '—'}`);
  lines.push(`- 并发: ${batch.max_concurrency ?? '—'}；每题尝试: ${batch.max_attempts ?? '—'}；单题超时: ${batch.attempt_timeout_seconds ?? '—'}s；批次截止: ${batch.batch_deadline_at ?? '—'}`);
  lines.push(`- 开始: ${batch.started_at ?? '—'}；结束: ${batch.ended_at ?? '—'}`);
  const tokenLabel = tokenStatus === 'unavailable'
    ? (report.metrics ? '不可用（direct_cli 无账本）' : '不可用（metrics 缺失）')
    : tokenStatus;
  lines.push(`- token 来源: ${tokenLabel}`);
  if (corpus) lines.push(`- 语料: ${corpus.path}（${corpus.taskIds.length} 题，holdout ${corpus.holdoutTaskIds.length} 题）`);
  lines.push('');

  const byStatus = totals.items_by_status ?? {};
  lines.push('## 总计', '');
  if (!report.metrics) lines.push('- 指标不可用：上游 metrics 请求失败，耗时与 token 无法汇总，题数取自批次详情');
  // metrics 缺失时退回 detail.summary，避免把「无指标」渲染成「0 题通过」。
  const totalItems = totals.items ?? report.summary?.total_items ?? (report.items ?? []).length;
  const totalPassed = totals.passed ?? report.summary?.passed_items ?? 0;
  lines.push(`- 题数: ${totalItems}，通过: ${totalPassed}`);
  lines.push(`- 状态分布: ${Object.entries(byStatus).map(([k, v]) => `${k} ${v}`).join('，') || '—'}`);
  lines.push(`- 总耗时: ${fmtSeconds(totals.wall_ms)}`);
  lines.push(`- token（输入 / 输出）: ${fmtTokens(totals.input_tokens, totals.output_tokens, tokenStatus)}`);
  lines.push('');

  lines.push('## 逐题', '');
  lines.push('| 题 | 状态 | 尝试 | 耗时 | token | 失败原因 |');
  lines.push('|---|---|---|---|---|---|');
  for (const item of report.items ?? []) {
    const label = item.source_task_id == null ? `${item.name}（#${item.item_id}）` : `${item.name}（task ${item.source_task_id}）`;
    const reasons = Object.entries(item.failure_reasons ?? {}).map(([k, v]) => `${k}×${v}`).join('，');
    lines.push(`| ${cell(label)} | ${cell(item.status)} | ${item.attempts ?? '—'} | ${fmtSeconds(item.wall_ms)} | ${fmtTokens(item.input_tokens, item.output_tokens, tokenStatus)} | ${cell(reasons)} |`);
  }
  lines.push('');
  return lines.join('\n');
}

export async function runBench(opts, { password, pollIntervalMs = POLL_INTERVAL_MS, log = console.log, error = console.error } = {}) {
  const token = await login(opts.baseUrl, opts.username, password);
  const corpus = await readCorpus(opts.corpus);

  const created = await requestJson(`${opts.baseUrl}/api/ctf/evaluations`, {
    method: 'POST', token, body: buildCreateBody(opts, corpus.taskIds),
  });
  const batchId = Number(created?.batch_id);
  if (!Number.isInteger(batchId) || batchId <= 0) throw new Error('建批响应缺少 batch_id');
  log(`批次 ${batchId} 已创建：${corpus.taskIds.length} 题，策略 ${opts.strategy}`);

  await requestJson(`${opts.baseUrl}/api/ctf/evaluations/${batchId}/start`, { method: 'POST', token, body: {} });

  const detail = await waitTerminal(opts.baseUrl, token, batchId, { timeoutMinutes: opts.timeoutMinutes, pollIntervalMs, log });
  if (!detail) {
    error(`等待超时（${opts.timeoutMinutes} 分钟）：批次 ${batchId} 仍在运行，未取消，请人工处理`);
    return { exitCode: 1, batchId, status: null, out: null };
  }

  // 指标取不到不能连累报告：终态与逐题明细在 detail 里已足够，降级写盘并标记失败。
  let metrics = null;
  let metricsFailed = false;
  try {
    metrics = await requestJson(`${opts.baseUrl}/api/ctf/evaluations/${batchId}/metrics`, { token });
  } catch (metricsError) {
    metricsFailed = true;
    error(`批次 ${batchId} 指标获取失败（${metricsError.message}），报告降级为无指标版本`);
  }
  const report = buildReport(detail, metrics);
  const outDir = path.resolve(opts.out);
  await fs.mkdir(outDir, { recursive: true });
  const withCorpus = {
    ...report,
    corpus: { path: opts.corpus, task_ids: corpus.taskIds, holdout_task_ids: corpus.holdoutTaskIds },
  };
  await fs.writeFile(path.join(outDir, 'report.json'), `${JSON.stringify(withCorpus, null, 2)}\n`);
  await fs.writeFile(path.join(outDir, 'report.md'), renderMarkdown(report, { ...corpus, path: opts.corpus }));

  const status = report.batch?.status ?? null;
  const passed = report.metrics?.totals?.passed ?? report.summary?.passed_items ?? 0;
  const total = report.metrics?.totals?.items ?? report.summary?.total_items ?? report.items.length;
  log(`批次 ${batchId} 终态 ${status}：通过 ${passed}/${total}，报告已写入 ${outDir}${metricsFailed ? '（无指标）' : ''}`);
  if (status !== 'completed') error(`批次 ${batchId} 未以 completed 结束（${status ?? '未知'}），退出码 1`);
  const exitCode = status === 'completed' && !metricsFailed ? 0 : 1;
  return { exitCode, batchId, status, out: outDir };
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    const opts = parseArgs(process.argv.slice(2));
    const password = process.env[opts.passwordEnv];
    if (!password) throw new Error(`环境变量 ${opts.passwordEnv} 未设置（密码只从环境变量读取，不走命令行）`);
    const result = await runBench(opts, { password });
    process.exitCode = result.exitCode;
  } catch (error) {
    console.error(`eval-bench: ${error.message}`);
    process.exitCode = 1;
  }
}
