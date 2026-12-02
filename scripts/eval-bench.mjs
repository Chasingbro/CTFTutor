#!/usr/bin/env node
// 固定题集跑批与报告（benchmark harness P2-2）：登录 → 读语料 → 建批 → 启动 →
// 轮询至终态 → 取指标 → 落盘 report.json/report.md。
// `--auto-retro`（P5-2）在候选批次 completed 后接上复盘闭环：retro → 宿主复核 →
// 备份/追加 → 验证批次 → 判定 → verified/reverted；脚本不执行 git。
// decideVerification 是 P5-2 复用的纯函数。
import fs from 'node:fs/promises';
import { existsSync, statSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { applyAppend, backupSkill, restoreSkill, verifyPatchShape } from './skill-apply.mjs';

const STRATEGIES = ['direct_cli', 'planner_worker'];
const TERMINAL_STATUS = new Set(['completed', 'canceled', 'interrupted', 'blocked']);
const DEFAULT_PASSWORD_ENV = 'CTF_EVAL_PASSWORD';
const DEFAULT_STRATEGY = 'direct_cli';
const DEFAULT_MAX_CONCURRENCY = 2;
const POLL_INTERVAL_MS = 10_000;
const REQUEST_TIMEOUT_MS = 60_000;
// 服务端 retro 内部最多等 reviewer 90s 再留 30s 余量；默认 60s 会在评审返回前
// 直接 abort，把「评审慢」误报成请求失败。
const RETRO_REQUEST_TIMEOUT_MS = 180_000;
// 固定评测每题只试一次：多次尝试会把「偶发通过」混进解题率。
const MAX_ATTEMPTS = 1;
// auto-retro 回滚时落库的原因：区分「宿主应用失败」与「验证环节失败」。
const APPLY_FAILED_REASON = 'host_apply_failed';
const VERIFY_SETUP_FAILED_REASON = 'verification_setup_failed';
// keep 阶段中途失败：只有仍是 applied 的条目能回滚，已 verified 的必须留给人工。
const VERIFIED_PARTIAL_REASON = 'verified_partial_failure';
// 失败题集口径与 retro 门禁一致（server: evaluation_retro.buildRetroGateWorld）：
// blocked 是环境阻塞，不算「这题解不出」，不进失败集。
const FAILED_ITEM_STATUS = new Set(['failed', 'timeout', 'error']);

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
  ['--skill-root', 'skillRoot'],
  ['--backups-root', 'backupsRoot'],
]);

// 布尔开关不取值：误写成 `--auto-retro true` 会留下 `true` 被当作未知参数。
const SWITCHES = new Map([
  ['--auto-retro', 'autoRetro'],
  ['--dry-run', 'dryRun'],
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
    const switchKey = SWITCHES.get(flag);
    if (switchKey) {
      raw[switchKey] = true;
      continue;
    }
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
  if (raw.dryRun && !raw.autoRetro) throw new Error('--dry-run 只与 --auto-retro 搭配使用');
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
    autoRetro: raw.autoRetro === true,
    dryRun: raw.dryRun === true,
    // 备份根与技能根分开：备份落在受版本控制的 skills/ 里就成了仓库噪音。
    skillRoot: path.resolve(raw.skillRoot ?? 'skills'),
    backupsRoot: path.resolve(raw.backupsRoot ?? path.join('data', 'skill-backups')),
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

// ---------- auto-retro（P5-2） ----------

// stampUtc 生成备份目录名：yyyyMMddTHHmmssZ。单段、无冒号，Windows 与 posix 都能直接建目录。
export function stampUtc(date = new Date()) {
  const iso = new Date(date).toISOString();
  return `${iso.slice(0, 4)}${iso.slice(5, 7)}${iso.slice(8, 10)}T${iso.slice(11, 13)}${iso.slice(14, 16)}${iso.slice(17, 19)}Z`;
}

// 题项身份只认 source_task_id：attempt 每次新建临时任务，task_id 不能当语料身份。
function statusBySourceTaskId(metrics) {
  const status = new Map();
  for (const item of metrics?.items ?? []) {
    const id = Number(item?.source_task_id);
    if (!Number.isInteger(id) || id <= 0) continue;
    status.set(id, String(item?.status ?? ''));
  }
  return status;
}

// 失败题集：候选批次的明细与指标都算来源，指标覆盖明细（指标是尝试结算后的状态）。
export function collectFailedSourceTaskIds(detail, metrics, holdoutTaskIds) {
  const holdout = new Set((holdoutTaskIds ?? []).map(Number));
  const status = new Map();
  for (const item of detail?.items ?? []) {
    const id = Number(item?.source_task_id);
    if (Number.isInteger(id) && id > 0) status.set(id, String(item?.status ?? ''));
  }
  for (const [id, value] of statusBySourceTaskId(metrics)) status.set(id, value);
  const failed = [];
  for (const [id, value] of status) {
    if (holdout.has(id) || !FAILED_ITEM_STATUS.has(value) || failed.includes(id)) continue;
    failed.push(id);
  }
  return failed;
}

// 保留/回滚判据的输入。验证批次的 status 与 attempts 明细不在 metrics DTO 里，
// 由调用方从批次详情合并进来；attempts 缺失时 errorOrBlocked 给 null 而不是 0。
export function summarizeVerification(baseMetrics, verificationMetrics, holdoutTaskIds, failedTaskIds) {
  const holdout = (holdoutTaskIds ?? []).map(Number);
  const failed = [...new Set((failedTaskIds ?? []).map(Number))];
  const baseStatus = statusBySourceTaskId(baseMetrics);
  const verifyStatus = statusBySourceTaskId(verificationMetrics);

  const attempts = Array.isArray(verificationMetrics?.attempts) ? verificationMetrics.attempts : null;
  const errorAttempts = attempts === null ? 0 : attempts.filter((a) => String(a?.status ?? '') === 'error').length;
  const blockedItems = (verificationMetrics?.items ?? []).filter((i) => String(i?.status ?? '') === 'blocked').length;

  return {
    base: {
      holdoutPassed: holdout.filter((id) => baseStatus.get(id) === 'passed').length,
      failedNonHoldout: failed.filter((id) => !holdout.includes(id)),
    },
    verification: {
      status: verificationMetrics?.status ?? null,
      errorOrBlocked: attempts === null ? null : errorAttempts + blockedItems,
      holdoutPassed: holdout.filter((id) => verifyStatus.get(id) === 'passed').length,
      newlyPassed: failed.filter((id) => verifyStatus.get(id) === 'passed'),
    },
  };
}

function firstLine(text) {
  const line = String(text ?? '').split('\n').map((l) => l.trim()).find((l) => l !== '');
  return line ?? '—';
}

// 技能名必须是单段目录名：拼接路径前就要拦住分隔符与相对片段。
function isSkillSegment(skill) {
  return typeof skill === 'string' && skill !== '' && skill !== '.' && skill !== '..'
    && !/[\\/:]/.test(skill) && !skill.includes('\0');
}

// 宿主复核：状态、技能目录、SKILL.md、补丁形状；任一条不过就整条不应用。
// 只接受 proposed：同一批次重跑 retro 会拿回已验证的旧提案，再追加一次就是重复写文件。
function reviewProposals(proposals, skillRoot) {
  const accepted = [];
  const rejected = [];
  for (const p of proposals ?? []) {
    const id = Number(p?.id);
    const skill = typeof p?.skill === 'string' ? p.skill.trim() : '';
    let reason = null;
    const dir = isSkillSegment(skill) ? path.join(skillRoot, skill) : null;
    if (!Number.isInteger(id) || id <= 0) reason = '提案缺少有效 id';
    else if (p?.status !== 'proposed') reason = `提案状态为 ${p?.status ?? '未知'}，只处理 proposed`;
    else if (!skill) reason = '提案缺少技能名';
    else if (!dir) reason = `技能名必须是单段目录名: ${skill}`;
    else if (!existsSync(dir) || !statSync(dir).isDirectory()) reason = `技能目录不存在: ${skill}`;
    else if (!existsSync(path.join(dir, 'SKILL.md'))) reason = `技能缺少 SKILL.md: ${skill}`;
    else {
      const verdict = verifyPatchShape(p?.patch);
      if (!verdict.ok) reason = verdict.reason;
    }
    if (reason) rejected.push({ id: Number.isInteger(id) ? id : null, skill, reason });
    else accepted.push({ id, skill, patch: p.patch });
  }
  return { accepted, rejected };
}

async function setProposalState(baseUrl, token, id, body) {
  return requestJson(`${baseUrl}/api/ctf/skill-proposals/${id}/state`, { method: 'POST', token, body });
}

// 回滚已应用条目：先还原文件（逆序，同一技能多补丁时以最后一次还原为准），再改状态。
// 回滚过程本身不再抛出：一条失败不能挡住其余条目的还原。
// 还原失败的条目不改状态：DB 说「已还原」而磁盘仍是补丁，比留在 applied 更难发现。
async function rollbackApplied(opts, token, entries, { reason, verificationBatchId = null, log, error }) {
  const restoreFailed = new Set();
  for (const entry of [...entries].reverse()) {
    try {
      const restored = restoreSkill(opts.skillRoot, entry.skill, entry.backup, opts.backupsRoot);
      log(`已回滚 ${entry.skill}（sha ${restored.sha.slice(0, 12)}）`);
    } catch (err) {
      restoreFailed.add(entry.proposal.id);
      error(`回滚 ${entry.skill} 失败：${err.message}`);
    }
  }
  const reverted = [];
  for (const entry of entries) {
    if (restoreFailed.has(entry.proposal.id)) {
      error(`需人工处置：提案 #${entry.proposal.id}（${entry.skill}）文件还原失败，保持 applied 未标记 reverted；请手动恢复 SKILL.md 后决定状态`);
      continue;
    }
    try {
      const body = { status: 'reverted', reason };
      if (verificationBatchId) body.verification_batch_id = verificationBatchId;
      await setProposalState(opts.baseUrl, token, entry.proposal.id, body);
      reverted.push(entry.proposal.id);
    } catch (err) {
      error(`提案 #${entry.proposal.id} 标记 reverted 失败：${err.message}`);
    }
  }
  return { reverted, restoreFailed: [...restoreFailed] };
}

// 逐条 verified 中途失败时，服务端可能已经提交了前面几条。verified 是终态：
// 此时还原文件再 POST reverted 只会拿到 409，留下「文件已还原、DB 仍 verified」的死状态。
// 因此先重取实时状态再分流：仍是 applied 的回滚，已 verified 的留给人工处置。
async function reconcileVerifyFailure(opts, token, batchId, entries, verificationBatchId, { log, error }) {
  let live = null;
  try {
    const list = await requestJson(`${opts.baseUrl}/api/ctf/skill-proposals?batch_id=${batchId}`, { token });
    live = new Map();
    for (const item of list?.items ?? []) {
      const id = Number(item?.id);
      if (Number.isInteger(id) && id > 0) live.set(id, String(item?.status ?? ''));
    }
  } catch (err) {
    // 状态不可知时不碰文件：文件与 DB 保持一致，比「看起来回滚了」更重要。
    error(`重取提案实时状态失败：${err.message}；无法区分 applied 与 verified，不还原任何技能文件`);
  }

  const pending = [];
  const manual = [];
  for (const entry of entries) {
    const status = live ? (live.get(entry.proposal.id) ?? null) : null;
    if (status === 'applied') pending.push(entry);
    else manual.push({ id: entry.proposal.id, skill: entry.skill, status });
  }

  const rolled = await rollbackApplied(opts, token, pending, { reason: VERIFIED_PARTIAL_REASON, verificationBatchId, log, error });
  for (const item of manual) {
    error(`需人工处置：提案 #${item.id}（${item.skill}）实时状态 ${item.status ?? '未知'}，技能文件保留本轮补丁未还原；请核对后人工决定 revert 或保留`);
  }
  return { reverted: rolled.reverted, restoreFailed: rolled.restoreFailed, manual };
}

export async function runAutoRetro(opts, {
  token, batchId, detail, metrics, holdoutTaskIds,
  pollIntervalMs = POLL_INTERVAL_MS, log = console.log, error = console.error, now = () => new Date(),
} = {}) {
  let retro;
  try {
    retro = await requestJson(`${opts.baseUrl}/api/ctf/evaluations/${batchId}/retro`, {
      method: 'POST', token, body: { holdout_task_ids: (holdoutTaskIds ?? []).slice() },
      timeoutMs: RETRO_REQUEST_TIMEOUT_MS,
    });
  } catch (err) {
    error(`retro 请求失败：${err.message}；未改动技能文件，退出 1`);
    return { exitCode: 1, proposals: [], applied: [], verificationBatchId: null };
  }
  const proposals = Array.isArray(retro?.proposals) ? retro.proposals : [];
  const serverRejected = Array.isArray(retro?.rejected) ? retro.rejected : [];
  for (const r of serverRejected) error(`[服务端拒收] ${r?.pattern ?? '—'}：${r?.reason ?? '未给原因'}`);
  log(`retro 返回 ${proposals.length} 条提案，服务端拒收 ${serverRejected.length} 条`);
  for (const p of proposals) log(`[提案] #${p?.id ?? '—'} ${p?.skill ?? '—'}：${firstLine(p?.patch)}`);

  if (opts.dryRun) {
    log('dry-run：不写技能文件、不改提案状态');
    return { exitCode: 0, proposals, applied: [], rejected: serverRejected, verificationBatchId: null };
  }

  const review = reviewProposals(proposals, opts.skillRoot);
  for (const r of review.rejected) error(`[宿主复核拒收] #${r.id ?? '—'} ${r.skill || '—'}：${r.reason}`);
  if (review.accepted.length === 0) {
    error(`${proposals.length} 条提案全部未通过宿主复核，未改动技能文件，退出 2`);
    return { exitCode: 2, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId: null };
  }

  const stamp = stampUtc(now());
  const applied = [];
  const backups = new Map();
  for (const p of review.accepted) {
    try {
      // 同一技能的多条补丁共用本轮第一份备份：回滚目标始终是「本轮开始前」的字节。
      if (!backups.has(p.skill)) backups.set(p.skill, backupSkill(opts.skillRoot, p.skill, stamp, opts.backupsRoot));
      // 先登记再落盘：追加或改状态失败都要能按备份还原这一条。
      const entry = { proposal: p, skill: p.skill, backup: backups.get(p.skill) };
      applied.push(entry);
      applyAppend(opts.skillRoot, p.skill, p.patch);
      await setProposalState(opts.baseUrl, token, p.id, { status: 'applied' });
      log(`已应用提案 #${p.id} → ${p.skill}`);
    } catch (err) {
      error(`应用提案 #${p?.id ?? '—'} 失败：${err.message}；回滚已应用条目，退出 3`);
      const rolled = await rollbackApplied(opts, token, applied, { reason: APPLY_FAILED_REASON, log, error });
      return {
        exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId: null,
        reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
      };
    }
  }

  const failedTaskIds = collectFailedSourceTaskIds(detail, metrics, holdoutTaskIds);
  const taskIds = [...new Set([...failedTaskIds, ...(holdoutTaskIds ?? []).map(Number)])];
  if (taskIds.length === 0) {
    error('验证集为空（候选批次没有失败题，语料也没有 holdout）；回滚已应用条目，退出 3');
    const rolled = await rollbackApplied(opts, token, applied, { reason: VERIFY_SETUP_FAILED_REASON, log, error });
    return {
      exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId: null,
      reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
    };
  }

  let verificationBatchId = null;
  try {
    const timestamp = Date.now();
    const body = buildCreateBody(opts, taskIds, timestamp);
    // request_id 是建批幂等键：沿用候选批次的键会直接命中候选批次，拿不到新批次。
    body.request_id = opts.requestId ? `${opts.requestId}-verify` : `bench-verify-${timestamp}`;
    const created = await requestJson(`${opts.baseUrl}/api/ctf/evaluations`, { method: 'POST', token, body });
    verificationBatchId = Number(created?.batch_id);
    if (!Number.isInteger(verificationBatchId) || verificationBatchId <= 0) throw new Error('建批响应缺少 batch_id');
    log(`验证批次 ${verificationBatchId} 已创建：${taskIds.length} 题（失败 ${failedTaskIds.length} + holdout ${(holdoutTaskIds ?? []).length}）`);
    await requestJson(`${opts.baseUrl}/api/ctf/evaluations/${verificationBatchId}/start`, { method: 'POST', token, body: {} });
  } catch (err) {
    error(`验证批次创建或启动失败：${err.message}；回滚已应用条目，退出 3`);
    const rolled = await rollbackApplied(opts, token, applied, { reason: VERIFY_SETUP_FAILED_REASON, log, error });
    return {
      exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId,
      reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
    };
  }

  const verificationDetail = await waitTerminal(opts.baseUrl, token, verificationBatchId, {
    timeoutMinutes: opts.timeoutMinutes, pollIntervalMs, log,
  });
  if (!verificationDetail) {
    error(`等待验证批次 ${verificationBatchId} 超时；回滚已应用条目，退出 3`);
    const rolled = await rollbackApplied(opts, token, applied, { reason: VERIFY_SETUP_FAILED_REASON, verificationBatchId, log, error });
    return {
      exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId,
      reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
    };
  }

  let verificationMetrics = null;
  try {
    verificationMetrics = await requestJson(`${opts.baseUrl}/api/ctf/evaluations/${verificationBatchId}/metrics`, { token });
  } catch (err) {
    error(`验证批次 ${verificationBatchId} 指标获取失败：${err.message}；回滚已应用条目，退出 3`);
    const rolled = await rollbackApplied(opts, token, applied, { reason: VERIFY_SETUP_FAILED_REASON, verificationBatchId, log, error });
    return {
      exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId,
      reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
    };
  }

  const summary = summarizeVerification(metrics, {
    ...verificationMetrics,
    status: verificationDetail?.batch?.status ?? null,
    attempts: Array.isArray(verificationDetail?.attempts) ? verificationDetail.attempts : null,
  }, holdoutTaskIds, failedTaskIds);
  const verdict = decideVerification({
    base: summary.base, verification: summary.verification, holdoutTaskIds, failedTaskIds,
  });
  log(`验证判定：${verdict.keep ? 'keep' : 'revert'}${verdict.reasons.length ? `（${verdict.reasons.join('；')}）` : ''}`);

  if (verdict.keep) {
    try {
      for (const entry of applied) {
        await setProposalState(opts.baseUrl, token, entry.proposal.id, {
          status: 'verified', verification_batch_id: verificationBatchId,
        });
      }
    } catch (err) {
      error(`标记 verified 失败：${err.message}；按服务端实时状态分流处置，退出 3`);
      const reconciled = await reconcileVerifyFailure(opts, token, batchId, applied, verificationBatchId, { log, error });
      return {
        exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected],
        verificationBatchId, keep: false, reasons: verdict.reasons,
        reverted: reconciled.reverted, manual: reconciled.manual,
      };
    }
    for (const entry of applied) log(`提案 #${entry.proposal.id} → verified（验证批次 ${verificationBatchId}）`);
    const skillRootHint = opts.skillRoot.split(path.sep).join('/');
    log(`技能补丁已保留；复核请运行 git diff -- ${skillRootHint}（脚本不执行 git，也不提交）`);
    return {
      exitCode: 0, proposals, applied: applied.map((entry) => entry.skill),
      rejected: [...serverRejected, ...review.rejected], verificationBatchId, keep: true, reasons: [],
    };
  }

  const reason = verdict.reasons.join('；') || 'verification_failed';
  const rolled = await rollbackApplied(opts, token, applied, { reason, verificationBatchId, log, error });
  const manual = rolled.restoreFailed.length ? `，${rolled.restoreFailed.length} 条文件还原失败需人工处置` : '';
  error(`验证未通过，已回滚 ${rolled.reverted.length}/${applied.length} 条技能补丁${manual}，退出 3`);
  return {
    exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected],
    verificationBatchId, keep: false, reasons: verdict.reasons,
    reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
  };
}

async function requestJson(url, { method = 'GET', body, token, timeoutMs = REQUEST_TIMEOUT_MS } = {}) {
  const headers = {};
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (token) headers.Authorization = `Bearer ${token}`;
  const endpoint = new URL(url).pathname;
  let res;
  try {
    res = await fetch(url, {
      method, headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(timeoutMs),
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
  if (!opts.autoRetro) return { exitCode, batchId, status, out: outDir };

  // 复盘只在候选批次 completed 且有指标时开启：没有指标就无法构造验证集，也无从判定。
  if (exitCode !== 0) {
    error(`--auto-retro 需要候选批次 completed 且指标可用（当前 ${status ?? '未知'}${metricsFailed ? '、指标缺失' : ''}），不触发 retro，退出码 1`);
    return { exitCode: 1, batchId, status, out: outDir };
  }
  const retro = await runAutoRetro(opts, {
    token, batchId, detail, metrics,
    holdoutTaskIds: corpus.holdoutTaskIds, pollIntervalMs, log, error,
  });
  return { exitCode: retro.exitCode, batchId, status, out: outDir, retro };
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
