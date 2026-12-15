#!/usr/bin/env node
// 固定题集跑批与报告（benchmark harness P2-2）：登录 → 读语料 → 建批 → 启动 →
// 轮询至终态 → 取指标 → 落盘 report.json/report.md。
// `--auto-retro`（P5-2）在候选批次 completed 后接上复盘闭环：retro → 宿主复核 →
// 备份/追加 → 验证批次 → 判定 → verified/reverted；版本清单只读 Git 元数据，不改动工作树。
// decideVerification 是 P5-2 复用的纯函数。
import { freezeInputs, observation } from './eval-observation.mjs';
import { inspectReport, variableNames } from '../web/src/lib/evaluation-review.mjs';
import { qualityCheck, qualityRows } from '../web/src/lib/quality-report.mjs';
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
// 题项终态：只有这几种状态代表「这道题已被裁判过」。pending/running 还没跑完，
// canceled/interrupted 是被中途放弃，都没有对技能的结论，按证据不足处理。
const RESOLVED_ITEM_STATUS = new Set(['passed', 'failed', 'error', 'timeout', 'blocked']);
// 判定说明会原样落进报告：服务端 status 是自由文本，原样拼接能把换行、表格分隔和
// 标记带进 Markdown。这里只映射已知值，其余一律按非预期处理。
const KNOWN_STATUS = new Set([...TERMINAL_STATUS, ...RESOLVED_ITEM_STATUS, 'pending', 'running']);

function statusText(status) {
  const text = String(status ?? '');
  return KNOWN_STATUS.has(text) ? text : '非预期状态';
}

const FLAGS = new Map([
  ['--base-url', 'baseUrl'],
  ['--username', 'username'],
  ['--password-env', 'passwordEnv'],
  ['--corpus', 'corpus'],
  ['--connection-id', 'connectionId'],
  ['--evidence', 'evidence'],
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
    ...(raw.evidence ? { evidence: raw.evidence } : {}),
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
    if (task?.holdout !== undefined && typeof task.holdout !== 'boolean') throw new Error('holdout 必须为布尔值');
    const id = Number(task?.task_id);
    if (!Number.isSafeInteger(id) || id <= 0) throw new Error('corpus 含非法 task_id');
    if (taskIds.includes(id)) {
      if (holdoutTaskIds.includes(id) !== Boolean(task.holdout)) throw new Error('同一题目的 holdout 标记冲突');
      continue;
    }
    taskIds.push(id);
    if (task.holdout) holdoutTaskIds.push(id);
  }
  if (!taskIds.length) throw new Error(`corpus 没有可用题目: ${file}`);
  return { taskIds, holdoutTaskIds };
}

function checkedQuality(raw) {
  const {quality,level}=qualityCheck(raw);
  return quality ?? (level === "阻塞" ? {version:1,invalid:true} : null);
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
    ...(detail?.runtime_quality != null ? {runtime_quality: checkedQuality(detail.runtime_quality)} : {}),
    summary: detail?.summary ?? null,
    metrics: metrics ?? null,
    items: [...merged.values()],
  };
}

function mergeItem(detailItem, metricItem) {
  return {
    item_id: metricItem?.item_id ?? detailItem?.id ?? null,
    ordinal: detailItem?.ordinal ?? null,
    snapshot_sha256: /^[a-f0-9]{64}$/.test(detailItem?.snapshot_sha256) ? detailItem.snapshot_sha256 : undefined,
    source_task_id: metricItem?.source_task_id ?? detailItem?.source_task_id ?? null,
    name: metricItem?.name ?? detailItem?.name ?? '',
    status: metricItem?.status ?? detailItem?.status ?? 'unknown',
    attempts: metricItem?.attempts ?? null,
    wall_ms: metricItem?.wall_ms ?? null,
    input_tokens: metricItem?.input_tokens ?? null,
    output_tokens: metricItem?.output_tokens ?? null,
    measured_calls: metricItem?.measured_calls,
    failure_reasons: metricItem?.failure_reasons ?? {},
  };
}

// 保留与回滚的判据（P5-2 复用）：五条全部满足才 keep，reasons 逐条说明否决原因。
export function decideVerification({ base, verification, holdoutTaskIds, failedTaskIds, rowEvidence } = {}) {
  const b = base ?? {};
  const v = verification ?? {};
  const holdout = Array.isArray(holdoutTaskIds) ? holdoutTaskIds : [];
  const failed = Array.isArray(failedTaskIds) ? failedTaskIds : [];
  const reasons = [];

  if (v.status !== 'completed') reasons.push(`验证批次状态为 ${statusText(v.status)}，不是 completed`);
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
  // 总数持平不等于没有退步：基线通过的那题丢掉、另一题转绿，总数一样是回归。
  // 只能逐 source id 比对；名单缺失就无法排除这种互换，按证据不足否决，宁可回滚。
  const basePassedIds = Array.isArray(b.holdoutPassedIds) ? new Set(b.holdoutPassedIds.map(Number)) : null;
  const verifyPassedIds = Array.isArray(v.holdoutPassedIds) ? new Set(v.holdoutPassedIds.map(Number)) : null;
  if (!basePassedIds || !verifyPassedIds) {
    reasons.push('holdout 通过名单缺失，无法排除「一题退步、另一题转绿」的抵消');
  } else {
    const regressed = [...basePassedIds].filter((id) => !verifyPassedIds.has(id)).sort((x, y) => x - y);
    if (regressed.length) reasons.push(`holdout 回归：验证批次未通过 ${regressed.join('、')}（基线已通过）`);
  }
  const newlyPassed = Array.isArray(v.newlyPassed) ? v.newlyPassed : [];
  if (newlyPassed.length < 1) reasons.push('失败子集没有题目转绿（newlyPassed 为空）');
  if (!failed.length) reasons.push('无法构造验证集：failedTaskIds 为空');
  if (!holdout.length) reasons.push('无法构造验证集：holdoutTaskIds 为空');
  // 逐题记录：期望的每道题在两侧都必须恰好一条已到终态的记录，缺行、重复行、停在
  // pending/running 的行都不能折算成「通过/未通过」。缺记录时 holdoutPassed 只能按
  // 「没在通过名单里」推断，重复记录时同一题的两行还能互相覆盖，全靠总数比看不出来。
  // 未提供记录（手工拼出来的 summary）时跳过；编排路径必经 summarizeVerification，恒提供。
  if (rowEvidence) {
    reasons.push(...rowEvidenceReasons('基线批次', holdout, rowEvidence.baseHoldout));
    reasons.push(...rowEvidenceReasons('验证批次', holdout, rowEvidence.verifyHoldout));
    reasons.push(...rowEvidenceReasons('验证批次失败题', failed, rowEvidence.verifyFailed));
  }

  return { keep: reasons.length === 0, reasons };
}

function rowEvidenceReasons(label, ids, evidence) {
  const reasons = [];
  const missing = [];
  for (const id of ids) {
    const statuses = Array.isArray(evidence?.[id]) ? evidence[id] : [];
    if (statuses.length === 0) { missing.push(id); continue; }
    if (statuses.length > 1) {
      reasons.push(`${label} ${id} 有 ${statuses.length} 条题项记录，无法确定以哪条为准`);
    } else if (!RESOLVED_ITEM_STATUS.has(statuses[0])) {
      reasons.push(`${label} ${id} 的题项未到终态（${statusText(statuses[0])}），不能作为结论`);
    }
  }
  if (missing.length) reasons.push(`${label}缺少题项记录：${missing.join('、')}`);
  return reasons;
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

// 逐题记录：同一 source id 的每条状态按出现顺序保留。statusBySourceTaskId 只留最后一条，
// 算通过数够了，但判定要能区分「没有这一行」「两行互相打架」和「还在跑」，不能按 id 折叠。
function rowStatusesBySourceTaskId(metrics) {
  const rows = new Map();
  for (const item of metrics?.items ?? []) {
    const id = Number(item?.source_task_id);
    if (!Number.isInteger(id) || id <= 0) continue;
    const statuses = rows.get(id) ?? [];
    statuses.push(String(item?.status ?? ''));
    rows.set(id, statuses);
  }
  return rows;
}

function rowEvidenceFor(ids, rows) {
  const evidence = {};
  for (const id of ids) {
    if (rows.has(id)) evidence[id] = rows.get(id).slice();
  }
  return evidence;
}

// 保留/回滚判据的输入。验证批次的 status 与 attempts 明细不在 metrics DTO 里，
// 由调用方从批次详情合并进来；attempts 缺失时 errorOrBlocked 给 null 而不是 0。
// rowEvidence 是同一批题项的逐题记录：判定须逐 id 核对行数，光有通过数不足以排除混淆。
export function summarizeVerification(baseMetrics, verificationMetrics, holdoutTaskIds, failedTaskIds) {
  const holdout = (holdoutTaskIds ?? []).map(Number);
  const failed = [...new Set((failedTaskIds ?? []).map(Number))];
  const baseStatus = statusBySourceTaskId(baseMetrics);
  const verifyStatus = statusBySourceTaskId(verificationMetrics);
  const baseRows = rowStatusesBySourceTaskId(baseMetrics);
  const verifyRows = rowStatusesBySourceTaskId(verificationMetrics);

  const attempts = Array.isArray(verificationMetrics?.attempts) ? verificationMetrics.attempts : null;
  const errorAttempts = attempts === null ? 0 : attempts.filter((a) => String(a?.status ?? '') === 'error').length;
  const blockedItems = (verificationMetrics?.items ?? []).filter((i) => String(i?.status ?? '') === 'blocked').length;

  return {
    base: {
      holdoutPassed: holdout.filter((id) => baseStatus.get(id) === 'passed').length,
      // 通过名单随计数一起给出：判定要按 id 比对，不能只比总数。
      holdoutPassedIds: holdout.filter((id) => baseStatus.get(id) === 'passed'),
      failedNonHoldout: failed.filter((id) => !holdout.includes(id)),
    },
    verification: {
      status: verificationMetrics?.status ?? null,
      errorOrBlocked: attempts === null ? null : errorAttempts + blockedItems,
      holdoutPassed: holdout.filter((id) => verifyStatus.get(id) === 'passed').length,
      holdoutPassedIds: holdout.filter((id) => verifyStatus.get(id) === 'passed'),
      newlyPassed: failed.filter((id) => verifyStatus.get(id) === 'passed'),
    },
    rowEvidence: {
      baseHoldout: rowEvidenceFor(holdout, baseRows),
      verifyHoldout: rowEvidenceFor(holdout, verifyRows),
      verifyFailed: rowEvidenceFor(failed, verifyRows),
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

// 回滚已应用条目：先还原文件，再改状态。
// 同一技能的补丁共用一个备份、写同一个文件，还原是文件级的：一组只做一次，整组一起成功或一起失败。
// 回滚过程本身不再抛出：一条失败不能挡住其余条目的还原。
// 还原失败组的所有条目都不改状态：DB 说「已还原」而磁盘仍是补丁，比留在 applied 更难发现。
async function rollbackApplied(opts, token, entries, { reason, verificationBatchId = null, log, error }) {
  const groups = new Map();
  for (const entry of entries) {
    if (!groups.has(entry.skill)) groups.set(entry.skill, []);
    groups.get(entry.skill).push(entry);
  }
  const restoreFailed = new Set();
  for (const [skill, group] of groups) {
    try {
      const restored = restoreSkill(opts.skillRoot, skill, group[0].backup, opts.backupsRoot);
      log(`已回滚 ${skill}（sha ${restored.sha.slice(0, 12)}）`);
    } catch (err) {
      for (const entry of group) restoreFailed.add(entry.proposal.id);
      error(`回滚 ${skill} 失败：${err.message}`);
    }
  }
  const reverted = [];
  // 文件已还原、状态回写失败：这不是 reverted，报告里必须与「账本已同步」分开写。
  const unsynced = [];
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
      unsynced.push(entry.proposal.id);
      error(`提案 #${entry.proposal.id} 文件已还原，但标记 reverted 的请求失败：${err.message}；账本状态未知（请求可能已生效），请先查询提案状态再决定是否补标记`);
    }
  }
  return { reverted, restoreFailed: [...restoreFailed], unsynced };
}

// 逐条 verified 中途失败时，服务端可能已经提交了前面几条。verified 是终态：
// 此时还原文件再 POST reverted 只会拿到 409，留下「文件已还原、DB 仍 verified」的死状态。
// 因此先重取实时状态再分流。分流按文件分组：同组还有 verified 或状态未知的成员时，
// 还原会连带抹掉那些补丁，整组留给人工，只回滚组内全是 applied 的文件。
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

  const groups = new Map();
  for (const entry of entries) {
    if (!groups.has(entry.skill)) groups.set(entry.skill, []);
    groups.get(entry.skill).push(entry);
  }
  const pending = [];
  const manual = [];
  for (const [skill, group] of groups) {
    const statuses = group.map((entry) => (live ? (live.get(entry.proposal.id) ?? null) : null));
    const unsafe = statuses.some((status) => status !== 'applied');
    for (let i = 0; i < group.length; i++) {
      if (unsafe) manual.push({ id: group[i].proposal.id, skill, status: statuses[i] });
      else pending.push(group[i]);
    }
  }

  const rolled = await rollbackApplied(opts, token, pending, { reason: VERIFIED_PARTIAL_REASON, verificationBatchId, log, error });
  for (const item of manual) {
    const blocked = item.status === 'applied' ? '；同文件组内有已 verified 或状态未知的提案，整组不自动还原' : '';
    error(`需人工处置：提案 #${item.id}（${item.skill}）实时状态 ${item.status ?? '未知'}${blocked}；技能文件保留本轮补丁未还原；请核对后人工决定 revert 或保留`);
  }
  return { reverted: rolled.reverted, restoreFailed: rolled.restoreFailed, unsynced: rolled.unsynced, manual };
}

// ---------- 复盘审计（写进报告，供人事后核对） ----------
// 审计段只放受控词表与本地生成的说明：模型补丁、finding、服务端 error 正文与任意 status
// 文本都可能被刻意构造，一律不进报告。
const AUDIT_MAX_PROPOSALS = 50;
const AUDIT_MAX_REASONS = 10;
const AUDIT_LEDGER_STATUS = new Set(['proposed', 'applied', 'verified', 'reverted']);

function auditLedgerStatus(status) {
  const text = String(status ?? '');
  return AUDIT_LEDGER_STATUS.has(text) ? text : 'unknown';
}

// 请求失败只保留类别与状态码：503 与普通 HTTP 失败要能区分，正文不要。
function classifyFailure(error) {
  const status = Number(error?.status);
  if (Number.isInteger(status) && status >= 400) {
    return { code: status === 503 ? 'http_503' : 'http_error', http_status: status };
  }
  return { code: 'request_failed', http_status: null };
}

// 报告里的技能名只能是受限标识符：它要进 Markdown 表格，换行、竖线与标记都会
// 改写报告结构；这里比文件路径校验更严，不合格就记 null 而不是保留原文。
const AUDIT_SKILL_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;

function auditSkill(skill) {
  return typeof skill === 'string' && AUDIT_SKILL_PATTERN.test(skill) ? skill : null;
}

function auditRecord(id, skill, patch = {}) {
  return {
    id: Number.isInteger(id) && id > 0 ? id : null,
    skill: auditSkill(skill),
    disposition: patch.disposition ?? 'not_applied',
    ledger_status: patch.ledger_status ?? null,
    bytes_left_in_place: patch.bytes_left_in_place ?? false,
    reason_codes: patch.reason_codes ?? [],
  };
}

function rejectedAuditRecords(rejected) {
  return (rejected ?? []).map((item) => auditRecord(item?.id, item?.skill, {
    disposition: 'not_applied',
    bytes_left_in_place: false,
    reason_codes: ['host_review_rejected'],
  }));
}

// 回滚结果逐条落成处置：还原失败与「文件已还原、账本没同步」必须各占一种处置。
function rollbackAuditRecords(entries, rolled, ledgerOf) {
  const reverted = new Set(rolled.reverted ?? []);
  const unsynced = new Set(rolled.unsynced ?? []);
  const restoreFailed = new Set(rolled.restoreFailed ?? []);
  return entries.map((entry) => {
    const id = entry.proposal.id;
    const ledger = ledgerOf(entry);
    if (restoreFailed.has(id)) {
      return auditRecord(id, entry.skill, {
        disposition: 'manual_review', ledger_status: ledger, bytes_left_in_place: true, reason_codes: ['restore_failed'],
      });
    }
    if (unsynced.has(id)) {
      // 状态 POST 失败不等于没写进去（超时、网关 5xx 都可能已提交），账本状态只能记未知。
      return auditRecord(id, entry.skill, {
        disposition: 'restored_ledger_unsynced', ledger_status: 'unknown', bytes_left_in_place: false, reason_codes: ['ledger_update_failed'],
      });
    }
    if (reverted.has(id)) {
      return auditRecord(id, entry.skill, { disposition: 'reverted', ledger_status: 'reverted', bytes_left_in_place: false });
    }
    // 三种结局都没命中：不知道文件与账本各处于什么状态，不猜。
    return auditRecord(id, entry.skill, {
      disposition: 'manual_review', ledger_status: 'unknown', bytes_left_in_place: null, reason_codes: ['disposition_unknown'],
    });
  });
}

function reconcileAuditRecords(entries, reconciled) {
  const manualById = new Map((reconciled.manual ?? []).map((item) => [item.id, item]));
  return rollbackAuditRecords(entries, reconciled, () => 'applied').map((record) => {
    const item = manualById.get(record.id);
    if (!item) return record;
    const codes = ['same_file_group_preserved'];
    if (auditLedgerStatus(item.status) === 'unknown') codes.unshift('ledger_status_unknown');
    return {
      ...record,
      disposition: 'manual_review',
      ledger_status: auditLedgerStatus(item.status),
      bytes_left_in_place: true,
      reason_codes: codes,
    };
  });
}

// 同文件组共用一份备份、还原是文件级的：组内处置必须能看出「整组留在原处」。
function auditGroups(proposals) {
  const bySkill = new Map();
  for (const record of proposals) {
    if (!record.skill) continue;
    if (!bySkill.has(record.skill)) bySkill.set(record.skill, []);
    bySkill.get(record.skill).push(record);
  }
  return [...bySkill.entries()].map(([skill, list]) => {
    const kinds = new Set(list.map((record) => record.disposition));
    let state = 'unknown';
    if (kinds.size === 1 && kinds.has('verified')) state = 'kept';
    else if (kinds.size === 1 && kinds.has('reverted')) state = 'rolled_back';
    else if (kinds.size === 1 && kinds.has('not_applied')) state = 'not_applied';
    else if (kinds.has('manual_review')) state = 'preserved_partial';
    else if (kinds.has('restored_ledger_unsynced')) state = 'ledger_unsynced';
    return {
      skill,
      proposal_ids: list.map((record) => record.id).filter((id) => id != null),
      state,
      bytes_left_in_place: list.some((record) => record.bytes_left_in_place === true),
    };
  });
}

function auditCounts(proposals, { hostRejected = 0, serverRejected = 0 } = {}) {
  const counts = {
    proposals: proposals.length, verified: 0, reverted: 0, restored_ledger_unsynced: 0,
    manual_review: 0, not_applied: 0, host_rejected: hostRejected, server_rejected: serverRejected,
  };
  for (const record of proposals) {
    if (Object.hasOwn(counts, record.disposition)) counts[record.disposition] += 1;
  }
  return counts;
}

function rollbackReasonCodes(rolled) {
  const codes = [];
  if ((rolled.restoreFailed ?? []).length) codes.push('restore_failed');
  if ((rolled.unsynced ?? []).length) codes.push('ledger_update_failed');
  return codes;
}

// keep 的保留理由：判定通过时 verdict.reasons 为空，报告里只剩「原因码: —」和空数组，
// 读者分不清是「判据全过」还是「审计漏记」。这里把本轮已核对的门禁写成受控事实，
// 计数取自 summary（本地计算，不含模型补丁、finding 或服务端正文）。
function keepReasons(summary) {
  const newlyPassed = (summary?.verification?.newlyPassed ?? []).length;
  const holdoutBefore = (summary?.base?.holdoutPassedIds ?? []).length;
  const holdoutAfter = (summary?.verification?.holdoutPassedIds ?? []).length;
  return [
    `失败子集至少一题转绿（${newlyPassed} 题）`,
    `已通过的留出题无回归（基线 ${holdoutBefore} 题，验证 ${holdoutAfter} 题）`,
    '验证批次无 error/blocked 尝试',
  ];
}

export async function runAutoRetro(opts, {
  token, batchId, detail, metrics, holdoutTaskIds,
  pollIntervalMs = POLL_INTERVAL_MS, log = console.log, error = console.error, now = () => new Date(),
} = {}) {
  // 报告审计段随每个出口一起定格：读者要能从落盘报告独立读出候选/验证批次、
  // 每条提案的处置与失败原因，而不必回看控制台。
  const audit = {
    candidate_batch_id: Number.isInteger(batchId) && batchId > 0 ? batchId : null,
    verification_batch_id: null,
    decision: 'aborted',
    exit_code: null,
    reason_codes: [],
    reasons: [],
    failure: null,
    counts: auditCounts([]),
    proposals: [],
    groups: [],
    truncated: false,
  };
  const finish = (result, patch = {}) => {
    const records = patch.proposals ?? [];
    audit.verification_batch_id = Number.isInteger(result.verificationBatchId) && result.verificationBatchId > 0
      ? result.verificationBatchId : null;
    audit.decision = patch.decision ?? 'aborted';
    audit.exit_code = Number.isInteger(result.exitCode) ? result.exitCode : null;
    audit.reason_codes = [...new Set(patch.reasonCodes ?? [])];
    audit.reasons = (patch.reasons ?? []).slice(0, AUDIT_MAX_REASONS);
    audit.failure = patch.failure ?? null;
    audit.truncated = records.length > AUDIT_MAX_PROPOSALS;
    audit.proposals = records.slice(0, AUDIT_MAX_PROPOSALS);
    audit.groups = auditGroups(audit.proposals);
    audit.counts = auditCounts(records, {
      hostRejected: patch.hostRejected ?? 0, serverRejected: patch.serverRejected ?? 0,
    });
    return { ...result, audit };
  };

  let retro;
  try {
    retro = await requestJson(`${opts.baseUrl}/api/ctf/evaluations/${batchId}/retro`, {
      method: 'POST', token, body: { holdout_task_ids: (holdoutTaskIds ?? []).slice() },
      timeoutMs: RETRO_REQUEST_TIMEOUT_MS,
    });
  } catch (err) {
    error(`retro 请求失败：${err.message}；未改动技能文件，退出 1`);
    return finish(
      { exitCode: 1, proposals: [], applied: [], verificationBatchId: null },
      { decision: 'aborted', reasonCodes: ['retro_request_failed'], failure: classifyFailure(err) },
    );
  }
  const proposals = Array.isArray(retro?.proposals) ? retro.proposals : [];
  const serverRejected = Array.isArray(retro?.rejected) ? retro.rejected : [];
  for (const r of serverRejected) error(`[服务端拒收] ${r?.pattern ?? '—'}：${r?.reason ?? '未给原因'}`);
  log(`retro 返回 ${proposals.length} 条提案，服务端拒收 ${serverRejected.length} 条`);
  for (const p of proposals) log(`[提案] #${p?.id ?? '—'} ${p?.skill ?? '—'}：${firstLine(p?.patch)}`);

  if (opts.dryRun) {
    log('dry-run：不写技能文件、不改提案状态');
    return finish(
      { exitCode: 0, proposals, applied: [], rejected: serverRejected, verificationBatchId: null },
      {
        decision: 'dry_run',
        reasonCodes: ['dry_run'],
        proposals: proposals.map((p) => auditRecord(p?.id, p?.skill, { reason_codes: ['dry_run'] })),
        serverRejected: serverRejected.length,
      },
    );
  }

  const review = reviewProposals(proposals, opts.skillRoot);
  for (const r of review.rejected) error(`[宿主复核拒收] #${r.id ?? '—'} ${r.skill || '—'}：${r.reason}`);
  if (review.accepted.length === 0) {
    error(`${proposals.length} 条提案全部未通过宿主复核，未改动技能文件，退出 2`);
    return finish(
      { exitCode: 2, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId: null },
      {
        decision: 'aborted',
        reasonCodes: ['host_review_rejected'],
        proposals: rejectedAuditRecords(review.rejected),
        hostRejected: review.rejected.length,
        serverRejected: serverRejected.length,
      },
    );
  }

  const stamp = stampUtc(now());
  const applied = [];
  const backups = new Map();
  for (const p of review.accepted) {
    try {
      // 同一技能的多条补丁共用本轮第一份备份：回滚目标始终是「本轮开始前」的字节。
      if (!backups.has(p.skill)) backups.set(p.skill, backupSkill(opts.skillRoot, p.skill, stamp, opts.backupsRoot));
      // 先登记再落盘：追加或改状态失败都要能按备份还原这一条。
      const entry = { proposal: p, skill: p.skill, backup: backups.get(p.skill), ledgerApplied: false };
      applied.push(entry);
      applyAppend(opts.skillRoot, p.skill, p.patch);
      await setProposalState(opts.baseUrl, token, p.id, { status: 'applied' });
      entry.ledgerApplied = true;
      log(`已应用提案 #${p.id} → ${p.skill}`);
    } catch (err) {
      error(`应用提案 #${p?.id ?? '—'} 失败：${err.message}；回滚已应用条目，退出 3`);
      const rolled = await rollbackApplied(opts, token, applied, { reason: APPLY_FAILED_REASON, log, error });
      return finish({
        exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId: null,
        reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
      }, {
        decision: 'revert',
        reasonCodes: ['host_apply_failed', ...rollbackReasonCodes(rolled)],
        failure: classifyFailure(err),
        proposals: [
          ...rollbackAuditRecords(applied, rolled, (entry) => (entry.ledgerApplied ? 'applied' : 'unknown')),
          ...rejectedAuditRecords(review.rejected),
        ],
        hostRejected: review.rejected.length,
        serverRejected: serverRejected.length,
      });
    }
  }

  const failedTaskIds = collectFailedSourceTaskIds(detail, metrics, holdoutTaskIds);
  const taskIds = [...new Set([...failedTaskIds, ...(holdoutTaskIds ?? []).map(Number)])];
  if (taskIds.length === 0) {
    error('验证集为空（候选批次没有失败题，语料也没有 holdout）；回滚已应用条目，退出 3');
    const rolled = await rollbackApplied(opts, token, applied, { reason: VERIFY_SETUP_FAILED_REASON, log, error });
    return finish({
      exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId: null,
      reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
    }, {
      decision: 'revert',
      reasonCodes: ['verification_setup_failed', 'verification_set_empty', ...rollbackReasonCodes(rolled)],
      proposals: [
        ...rollbackAuditRecords(applied, rolled, () => 'applied'),
        ...rejectedAuditRecords(review.rejected),
      ],
      hostRejected: review.rejected.length,
      serverRejected: serverRejected.length,
    });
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
    return finish({
      exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId,
      reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
    }, {
      decision: 'revert',
      reasonCodes: ['verification_setup_failed', ...rollbackReasonCodes(rolled)],
      failure: classifyFailure(err),
      proposals: [
        ...rollbackAuditRecords(applied, rolled, () => 'applied'),
        ...rejectedAuditRecords(review.rejected),
      ],
      hostRejected: review.rejected.length,
      serverRejected: serverRejected.length,
    });
  }

  // 轮询请求也会失败（503 等）：这里必须接住，否则异常抛出编排之外，文件里留着补丁、
  // DB 停在 applied，却没有任何回滚。
  let verificationDetail;
  try {
    verificationDetail = await waitTerminal(opts.baseUrl, token, verificationBatchId, {
      timeoutMinutes: opts.timeoutMinutes, pollIntervalMs, log,
    });
  } catch (err) {
    error(`等待验证批次 ${verificationBatchId} 失败：${err.message}；回滚已应用条目，退出 3`);
    const rolled = await rollbackApplied(opts, token, applied, { reason: VERIFY_SETUP_FAILED_REASON, verificationBatchId, log, error });
    return finish({
      exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId,
      reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
    }, {
      decision: 'revert',
      reasonCodes: ['verification_wait_failed', ...rollbackReasonCodes(rolled)],
      failure: classifyFailure(err),
      proposals: [
        ...rollbackAuditRecords(applied, rolled, () => 'applied'),
        ...rejectedAuditRecords(review.rejected),
      ],
      hostRejected: review.rejected.length,
      serverRejected: serverRejected.length,
    });
  }
  if (!verificationDetail) {
    error(`等待验证批次 ${verificationBatchId} 超时；回滚已应用条目，退出 3`);
    const rolled = await rollbackApplied(opts, token, applied, { reason: VERIFY_SETUP_FAILED_REASON, verificationBatchId, log, error });
    return finish({
      exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId,
      reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
    }, {
      decision: 'revert',
      reasonCodes: ['verification_timeout', ...rollbackReasonCodes(rolled)],
      proposals: [
        ...rollbackAuditRecords(applied, rolled, () => 'applied'),
        ...rejectedAuditRecords(review.rejected),
      ],
      hostRejected: review.rejected.length,
      serverRejected: serverRejected.length,
    });
  }

  let verificationMetrics = null;
  try {
    verificationMetrics = await requestJson(`${opts.baseUrl}/api/ctf/evaluations/${verificationBatchId}/metrics`, { token });
  } catch (err) {
    error(`验证批次 ${verificationBatchId} 指标获取失败：${err.message}；回滚已应用条目，退出 3`);
    const rolled = await rollbackApplied(opts, token, applied, { reason: VERIFY_SETUP_FAILED_REASON, verificationBatchId, log, error });
    return finish({
      exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected], verificationBatchId,
      reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
    }, {
      decision: 'revert',
      reasonCodes: ['verification_metrics_failed', ...rollbackReasonCodes(rolled)],
      failure: classifyFailure(err),
      proposals: [
        ...rollbackAuditRecords(applied, rolled, () => 'applied'),
        ...rejectedAuditRecords(review.rejected),
      ],
      hostRejected: review.rejected.length,
      serverRejected: serverRejected.length,
    });
  }

  const summary = summarizeVerification(metrics, {
    ...verificationMetrics,
    status: verificationDetail?.batch?.status ?? null,
    attempts: Array.isArray(verificationDetail?.attempts) ? verificationDetail.attempts : null,
  }, holdoutTaskIds, failedTaskIds);
  const verdict = decideVerification({
    base: summary.base, verification: summary.verification, holdoutTaskIds, failedTaskIds,
    rowEvidence: summary.rowEvidence,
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
      return finish({
        exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected],
        verificationBatchId, keep: false, reasons: verdict.reasons,
        reverted: reconciled.reverted, restoreFailed: reconciled.restoreFailed, manual: reconciled.manual,
      }, {
        decision: (reconciled.manual ?? []).length ? 'manual_review' : 'revert',
        reasonCodes: ['verified_partial_failure', ...rollbackReasonCodes(reconciled)],
        failure: classifyFailure(err),
        reasons: verdict.reasons,
        proposals: [
          ...reconcileAuditRecords(applied, reconciled),
          ...rejectedAuditRecords(review.rejected),
        ],
        hostRejected: review.rejected.length,
        serverRejected: serverRejected.length,
      });
    }
    for (const entry of applied) log(`提案 #${entry.proposal.id} → verified（验证批次 ${verificationBatchId}）`);
    const skillRootHint = opts.skillRoot.split(path.sep).join('/');
    log(`技能补丁已保留；复核请运行 git diff -- ${skillRootHint}（脚本不执行 git，也不提交）`);
    return finish({
      exitCode: 0, proposals, applied: applied.map((entry) => entry.skill),
      rejected: [...serverRejected, ...review.rejected], verificationBatchId, keep: true, reasons: [],
    }, {
      decision: 'keep',
      reasonCodes: ['verification_passed'],
      reasons: keepReasons(summary),
      proposals: [
        ...applied.map((entry) => auditRecord(entry.proposal.id, entry.skill, {
          disposition: 'verified', ledger_status: 'verified', bytes_left_in_place: true,
        })),
        ...rejectedAuditRecords(review.rejected),
      ],
      hostRejected: review.rejected.length,
      serverRejected: serverRejected.length,
    });
  }

  const reason = verdict.reasons.join('；') || 'verification_failed';
  const rolled = await rollbackApplied(opts, token, applied, { reason, verificationBatchId, log, error });
  const manual = rolled.restoreFailed.length ? `，${rolled.restoreFailed.length} 条文件还原失败需人工处置` : '';
  error(`验证未通过，已回滚 ${rolled.reverted.length}/${applied.length} 条技能补丁${manual}，退出 3`);
  return finish({
    exitCode: 3, proposals, applied: [], rejected: [...serverRejected, ...review.rejected],
    verificationBatchId, keep: false, reasons: verdict.reasons,
    reverted: rolled.reverted, restoreFailed: rolled.restoreFailed,
  }, {
    decision: rolled.restoreFailed.length ? 'manual_review' : 'revert',
    reasonCodes: ['verification_rejected', ...rollbackReasonCodes(rolled)],
    reasons: verdict.reasons,
    proposals: [
      ...rollbackAuditRecords(applied, rolled, () => 'applied'),
      ...rejectedAuditRecords(review.rejected),
    ],
    hostRejected: review.rejected.length,
    serverRejected: serverRejected.length,
  });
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
  if (!res.ok) {
    const failure = new Error(`${method} ${endpoint} 返回 ${res.status}: ${data?.error ?? text.slice(0, 200)}`);
    failure.status = res.status;
    throw failure;
  }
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

function bytesLabel(value, disposition) {
  // 未应用的提案从没写过文件，不能和「回滚后已还原」共用同一个标签。
  if (disposition === 'not_applied') return '未写入';
  if (value === true) return '保留';
  if (value === false) return '已还原';
  return '—';
}

// 审计段：只用受控词表与本地生成的说明，逐条给出提案的真实处置。
function renderAudit(audit) {
  const lines = ['## 复盘审计', ''];
  const verification = audit.verification_batch_id == null ? '未创建' : String(audit.verification_batch_id);
  lines.push(`- 候选批次: ${audit.candidate_batch_id ?? '—'}；验证批次: ${verification}`);
  lines.push(`- 结论: ${audit.decision}（退出码 ${audit.exit_code ?? '—'}）`);
  lines.push(`- 原因码: ${audit.reason_codes.join('、') || '—'}`);
  if ((audit.reasons ?? []).length) lines.push(`- 判定说明: ${audit.reasons.join('；')}`);
  const failure = audit.failure;
  lines.push(`- 失败分类: ${failure ? `${failure.code}${failure.http_status ? `（HTTP ${failure.http_status}）` : ''}` : '无'}`);
  const counts = audit.counts ?? {};
  lines.push(`- 提案: 共 ${counts.proposals ?? 0} 条，verified ${counts.verified ?? 0}，reverted ${counts.reverted ?? 0}，restored_ledger_unsynced ${counts.restored_ledger_unsynced ?? 0}，manual_review ${counts.manual_review ?? 0}，未应用 ${counts.not_applied ?? 0}；宿主复核拒收 ${counts.host_rejected ?? 0} 条，服务端拒收 ${counts.server_rejected ?? 0} 条`);
  if (audit.truncated) lines.push(`- 提案清单已截断，只列前 ${audit.proposals.length} 条`);
  lines.push('');
  lines.push('| 提案 | 技能 | 处置 | 账本状态 | 补丁字节 | 原因码 |');
  lines.push('|---|---|---|---|---|---|');
  for (const record of audit.proposals ?? []) {
    lines.push(`| ${record.id == null ? '—' : `#${record.id}`} | ${cell(record.skill)} | ${cell(record.disposition)} | ${cell(record.ledger_status)} | ${bytesLabel(record.bytes_left_in_place, record.disposition)} | ${cell(record.reason_codes.join('，'))} |`);
  }
  lines.push('', '同文件分组:', '');
  const groups = audit.groups ?? [];
  if (!groups.length) lines.push('- 无');
  for (const group of groups) {
    const ids = group.proposal_ids.map((id) => `#${id}`).join('、') || '—';
    lines.push(`- ${group.skill}: ${group.state}（提案 ${ids}${group.bytes_left_in_place ? '；补丁字节保留' : ''}）`);
  }
  lines.push('');
  // 同文件组只留住补丁的处置必须给出可执行动作与保留原因：只列 reason code 读不出下一步。
  const preserved = (audit.proposals ?? []).filter((record) => record.disposition === 'manual_review'
    && (record.reason_codes ?? []).includes('same_file_group_preserved'));
  if (preserved.length) {
    const skills = [...new Set(preserved.map((record) => record.skill).filter(Boolean))];
    const targets = skills.length ? skills.map((skill) => `skills/${skill}/SKILL.md`).join('、') : '相关技能的 SKILL.md';
    lines.push('人工处置（同文件组保留）:', '');
    lines.push('- 保留原因: 同文件组内已有 verified 成员，组内补丁共用同一份备份与 SKILL.md；整文件还原会连带抹掉已验证补丁，因此这些字节保留原处。');
    lines.push(`- 第一步: 重新读取候选批次 ${audit.candidate_batch_id ?? '—'} 的提案账本，以服务端实时状态为准；报告里的账本状态只是本轮观测值。`);
    lines.push(`- 第二步: 把当前 ${targets} 与本轮备份逐行对比，确认哪些字节属于本次运行的补丁。`);
    lines.push('- 逐条核对: applied 与状态 unknown 的条目单独判定保留或人工撤销；共享文件只能手工编辑，不要整组还原。');
    lines.push('- 状态机: verified 是终态，账本只允许 applied→verified 或 applied→reverted，verified→reverted 不合法（db/skill_proposals.go）；撤销已验证补丁要改回文件内容并另立提案，不能只改状态。');
    lines.push('');
  }
  // 文件还原与账本同步是两件事：写清楚，避免把「已还原」读成「账本已回滚」。
  if ((audit.proposals ?? []).some((record) => record.disposition === 'restored_ledger_unsynced')) {
    lines.push('- 注意: restored_ledger_unsynced 表示文件已按备份还原，但标记 reverted 的请求失败，账本状态未知（请求可能已生效）；请先查询提案状态再补标记', '');
  }
  return lines;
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
  const obs = report.observation ?? observation(report, report.metrics);
  const tokenLabel = ({
    platform: '不可用（平台侧用量）', direct_cli: '不可用（direct_cli 无账本）',
    missing_metrics: '不可用（metrics 缺失）', missing_usage: '无有效用量记录',
    partial: '已记录部分用量', measured: '结算账本', unknown: '历史记录，覆盖未知',
  })[obs.usage];
  if (report.manifest) {
    const groups = report.manifest.groups;
    const design = report.manifest.experiment;
    if (design) lines.push(`- 自变量 ${variableNames[design.variable]} · 主指标 ${variableNames[design.primary]} · 对照批次 ${design.baseline ?? '未指定'} · 控制变量 ${design.controls.map(k => variableNames[k]).join('、') || '未声明'}`);
    lines.push(`- 客户端版本 ${report.manifest.client_checkout?.commit ?? '未知'} · 输入清单 inputs-${report.manifest.batch_id}.json`);
    lines.push(`- 回归 ${groups.regression.length} · 独立留出（声明） ${groups.independent.length} · 来源未核实 ${groups.unknown.length}`);
    lines.push(`- 缺少版本摘要 ${report.manifest.missing.join('、') || '无'}`);
  }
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
  lines.push(`- 实际用时 ${fmtSeconds(obs.elapsed_ms)} · 累计题时 ${fmtSeconds(obs.cumulative_ms)}`);
  lines.push(`- 题项匹配 ${obs.items.matched ?? '—'} / ${obs.items.expected ?? '—'} · 有指标 ${obs.items.with_metrics ?? '—'} · 关联会话 ${obs.linked_sessions ?? '—'}`);
  if (obs.platform_report !== 'not_applicable') lines.push(obs.platform_report === 'missing' ? '- 平台报告缺失' : '- 平台报告已取得');
  if (obs.calls?.total === 0) lines.push('- 暂无调用记录');
  else if (obs.calls) lines.push(`- 有效用量记录 ${obs.calls.measured} / ${obs.calls.total} · 输入峰值 ${obs.calls.peak_input ?? '—'} · 调用耗时 P95 ${fmtSeconds(obs.calls.p95_ms)}（n=${obs.calls.samples ?? "—"}）`);
  if (obs.calls?.samples) {
    const c = obs.calls;
    lines.push(`- 已采集输入（字节） 系统 ${c.system_bytes} · 助手历史 ${c.history_bytes} · 技能 ${c.skill_bytes} · 工具 ${c.tool_bytes} · 其他 ${c.other_bytes}`);
    lines.push(c.compaction_samples
      ? `- 摘要压缩 ${c.compactions} 次 · 前后累计估算 ${c.before_estimate} → ${c.after_estimate} tokens（覆盖 ${c.compaction_samples} 次调用）`
      : '- 摘要压缩未采集');
  }
  if (!obs.attempts) lines.push('- 无逐次尝试明细，无法分类');
  if (obs.attempts && obs.expected_attempts != null) lines.push(`- 尝试明细 ${obs.attempts.terminal + obs.attempts.pending} / ${obs.expected_attempts} · 重复 ${obs.duplicate_attempts}`);
  if (obs.retro_evidence?.reason === 'no_batch_link') lines.push('- 批次无可靠复盘关联，证据覆盖率未知');
  if (obs.attempts) lines.push(`- 终态尝试 ${obs.attempts.terminal} · ${Object.entries(obs.attempts.counts).map(([k,v]) => k + ' × ' + v).join('，') || '—'}`);
  lines.push(`- token（输入 / 输出）: ${fmtTokens(totals.input_tokens, totals.output_tokens, obs.usage === 'missing_usage' ? 'unavailable' : tokenStatus)}`);
  lines.push('');

  lines.push('## 逐题', '');
  lines.push('| 题 | 状态 | 尝试 | 耗时 | token | 失败原因 |');
  lines.push('|---|---|---|---|---|---|');
  for (const item of report.items ?? []) {
    const label = item.source_task_id == null ? `${item.name}（#${item.item_id}）` : `${item.name}（task ${item.source_task_id}）`;
    const reasons = Object.entries(item.failure_reasons ?? {}).map(([k, v]) => `${k}×${v}`).join('，');
    lines.push(`| ${cell(label)} | ${cell(item.status)} | ${item.attempts ?? '—'} | ${fmtSeconds(item.wall_ms)} | ${fmtTokens(item.input_tokens, item.output_tokens, item.measured_calls === 0 ? 'unavailable' : tokenStatus)} | ${cell(reasons)} |`);
  }
  lines.push('');
  if (report.audit) lines.push(...renderAudit(report.audit));
  const quality = qualityCheck(report.runtime_quality);
  if (quality.quality) {
    lines.push('## 运行质量（结果事件）', '');
    for (const [label,value] of qualityRows(quality.quality)) lines.push(`- ${label} · ${value}`);
    lines.push('取消与未知不计入比例。非错误结果不代表任务成功。', '');
  }
  if (report.checks) {
    lines.push('## 数据核对', '');
    const issues = report.checks.filter(c => c.level !== '通过');
    lines.push(`已核对 ${report.checks.length} 项，其中 ${issues.length} 项需关注。`, '');
    for (const c of issues) lines.push(`- ${c.level} · ${c.name} — ${c.detail}`);
  }
  return lines.join('\n');
}

export async function runBench(opts, { password, pollIntervalMs = POLL_INTERVAL_MS, log = console.log, error = console.error } = {}) {
  const corpus = await readCorpus(opts.corpus);

  const body = buildCreateBody(opts, corpus.taskIds);
  const frozen = await freezeInputs(opts, corpus, body);
  const token = await login(opts.baseUrl, opts.username, password);
  const created = await requestJson(`${opts.baseUrl}/api/ctf/evaluations`, {
    method: 'POST', token, body,
  });
  const batchId = Number(created?.batch_id);
  if (!Number.isInteger(batchId) || batchId <= 0) throw new Error('建批响应缺少 batch_id');
  const outDir = path.resolve(opts.out);
  await fs.mkdir(outDir, { recursive: true });
  const manifest = { ...frozen, batch_id: batchId };
  await fs.writeFile(path.join(outDir, `inputs-${batchId}.json`), JSON.stringify(manifest, null, 2) + '\n', { flag: 'wx' });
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
  const report = { ...buildReport(detail, metrics), manifest,
    observation: observation(detail, metrics, corpus.taskIds) };
  const corpusInfo = { ...corpus, path: opts.corpus };
  // 复盘会改提案状态与技能文件：这里留出重写入口，否则磁盘上的报告永远停在复盘之前。
  const persist = async (current) => {
    const withCorpus = {
      ...current,
      corpus: { path: opts.corpus, task_ids: corpus.taskIds, holdout_task_ids: corpus.holdoutTaskIds },
    };
    withCorpus.checks = inspectReport(withCorpus).checks;
    await fs.writeFile(path.join(outDir, 'report.json'), `${JSON.stringify(withCorpus, null, 2)}\n`);
    await fs.writeFile(path.join(outDir, 'report.md'), renderMarkdown(withCorpus, corpusInfo));
  };
  await persist(report);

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
  // 复盘已落定处置：把审计段并入报告并重写两份文件，报告与磁盘/账本状态保持一致。
  await persist({ ...report, audit: retro.audit });
  return { exitCode: retro.exitCode, batchId, status, out: outDir, retro };
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    if (process.argv[2] === 'preview') {
      if (![4,5].includes(process.argv.length)) throw new Error('用法：node scripts/eval-bench.mjs preview <corpus.json> [声明.json]');
      const corpus = await readCorpus(process.argv[3]);
      const { split_sha256, local_skills_sha256, experiment, groups, missing, client_checkout } =
        await freezeInputs({ skillRoot: 'skills', evidence: process.argv[4] }, corpus, {});
      const alerts = [];
      if (missing.length) alerts.push('缺少版本摘要');
      if (!experiment) alerts.push('未声明实验变量');
      if (groups.unknown.length) alerts.push('存在来源未核实的样本');
      if (client_checkout?.dirty !== false) alerts.push('客户端版本未固定');
      console.log(JSON.stringify({ split_sha256, local_skills_sha256, experiment, missing,
        sample_count: corpus.taskIds.length, unknown: groups.unknown.length, alerts }, null, 2));
    } else if (process.argv[2] === 'inspect') {
      if (process.argv.length !== 4) throw new Error('用法：node scripts/eval-bench.mjs inspect <report.json>');
      let report;
      try { report = JSON.parse(await fs.readFile(process.argv[3], 'utf8')); }
      catch { throw new Error('无法读取本地评测报告'); }
      if (!report?.batch || !Array.isArray(report.items)) throw new Error('缺少批次或题项');
      const stats = observation(report, report.metrics);
      // Old reports have no raw attempts. Only recover numeric aggregate counts.
      const stored = report.observation?.attempts;
      if (Number.isSafeInteger(stored?.terminal)) stats.recorded_terminal = stored.terminal;
      const checked = inspectReport(report);
      console.log(JSON.stringify({ frozen: report.manifest?.schema === 1, ...stats, checks: checked.checks }, null, 2));
    } else {
      const opts = parseArgs(process.argv.slice(2));
      const password = process.env[opts.passwordEnv];
      if (!password) throw new Error(`环境变量 ${opts.passwordEnv} 未设置（密码只从环境变量读取，不走命令行）`);
      const result = await runBench(opts, { password });
      process.exitCode = result.exitCode;
    }
  } catch (error) {
    console.error(`eval-bench: ${error.message}`);
    process.exitCode = 1;
  }
}
