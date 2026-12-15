import { createHash } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import { readFile, readdir } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { experiment } from '../web/src/lib/evaluation-review.mjs';

const root = fileURLToPath(new URL('../', import.meta.url));
const hash = data => createHash('sha256').update(data).digest('hex');
const digest = value => typeof value === 'string' && /^[a-f0-9]{64}$/.test(value) ? value : null;
const id = n => Number.isSafeInteger(n) && n > 0;

function checkout() {
  const git = (...args) => execFileSync('git', args, { cwd: root, stdio: ['ignore', 'pipe', 'ignore'], maxBuffer: 32 << 20 });
  try {
    const commit = git('rev-parse', 'HEAD').toString().trim();
    const diff = git('diff', '--no-ext-diff', '--no-textconv', '--binary', 'HEAD', '--');
    const untracked = git('ls-files', '--others', '--exclude-standard', '-z').toString().split('\0').filter(Boolean);
    return { commit, tracked_diff_sha256: hash(diff), dirty: diff.length > 0 || untracked.length > 0,
      untracked_count: untracked.length };
  } catch { return null; }
}

// Hash only public skill documents. Never serialize paths or source text.
async function skillDigest(dir) {
  if (!dir) return null;
  const files = [];
  async function walk(folder) {
    for (const entry of await readdir(folder, { withFileTypes: true })) {
      if (entry.name.startsWith('.')) continue;
      const file = path.join(folder, entry.name);
      if (entry.isDirectory()) await walk(file);
      else if (entry.isFile() && entry.name === 'SKILL.md') {
        files.push([path.relative(dir, file).split(path.sep).join('/'), hash(await readFile(file))]);
      }
    }
  }
  try { await walk(dir); } catch { return null; }
  return files.length ? hash(JSON.stringify(files.sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0))) : null;
}

export async function freezeInputs(opts, corpus, body) {
  let supplied = {};
  if (opts.evidence) {
    try { supplied = JSON.parse(await readFile(opts.evidence, 'utf8')); }
    catch { throw new Error('无法读取版本与来源声明，请检查 --evidence JSON'); }
    if (!supplied || typeof supplied !== 'object' || Array.isArray(supplied)) throw new Error('来源声明须为 JSON 对象');
  }
  const artifacts = {};
  for (const key of ['image', 'model', 'template', 'knowledge', 'rules', 'dataset', 'skills']) {
    artifacts[key] = digest(supplied?.artifacts?.[key]);
  }
  const localSkills = await skillDigest(opts.skillRoot);
  const holdout = new Set(corpus.holdoutTaskIds);
  const split = corpus.taskIds.map(task => [task, holdout.has(task)]);
  const groups = { regression: [], independent: [], unknown: [] };
  const evidence = supplied?.sources;
  const reviewed = Array.isArray(evidence) && evidence.length === 2 &&
    localSkills !== null && localSkills === artifacts.skills &&
    supplied.split_sha256 === hash(JSON.stringify(split)) &&
    ['skills', 'knowledge'].every(kind => artifacts[kind] && evidence.some(s => s?.kind === kind)) &&
    evidence.every(s => ['skills', 'knowledge'].includes(s?.kind) && s.reviewed === true &&
      digest(s.sha256) && s.sha256 === artifacts[s.kind] && Array.isArray(s.task_ids) && s.task_ids.every(id));
  const seen = new Set(Array.isArray(evidence) ? evidence.flatMap(s => Array.isArray(s?.task_ids) ? s.task_ids : []) : []);
  for (const [task, withheld] of split) {
    if (!withheld || seen.has(task)) groups.regression.push(task);
    else if (reviewed && artifacts.dataset) groups.independent.push(task);
    else groups.unknown.push(task);
  }
  return {
    schema: 1, frozen_at: new Date().toISOString(), client_checkout: checkout(),
    experiment: experiment(supplied.experiment),
    local_skills_sha256: localSkills, declared_sha256: artifacts,
    missing: Object.keys(artifacts).filter(k => !artifacts[k]),
    split_sha256: hash(JSON.stringify(split)), groups,
    source_review_sha256: reviewed ? hash(JSON.stringify(evidence)) : null,
    limits: { max_attempts: body.max_attempts, concurrency: body.max_concurrency,
      attempt_seconds: body.attempt_timeout_seconds, batch_seconds: body.batch_seconds, workers: body.worker_limit },
    settings_sha256: hash(JSON.stringify(body, (k, v) => ['title','request_id'].includes(k) ? undefined : v)),
  };
}

const codes = new Map(Object.entries({
  environment_error: 'F01', model_error: 'F02', attempt_not_started: 'F03', scheduler_lost: 'F03',
  invalid_output: 'F04', context_overflow: 'F05', state_error: 'F06', attempt_timeout: 'F07',
  budget_exhausted: 'F07', result_mismatch: 'F08', task_not_settled: 'F09',
}));

function outcomes(attempts) {
  const counts = {};
  let pending = 0;
  for (const a of attempts) {
    if (!['passed','failed','error','timeout','blocked','canceled','interrupted'].includes(a.status)) { pending++; continue; }
    let code = codes.get(a.terminal_reason) ?? 'F10';
    if (['passed', 'canceled'].includes(a.status)) code = a.status;
    else if (a.status === 'timeout' && code !== 'F07') code = 'F10';
    else if (code === 'F09' && a.status !== 'failed') code = 'F10';
    counts[code] = (counts[code] ?? 0) + 1;
  }
  return { counts, pending, terminal: attempts.length - pending };
}

export function observation(detail, metrics, expected) {
  const batch = detail.batch ?? {};
  const arena = (metrics?.runtime_kind ?? batch.runtime_kind) === 'arena';
  const calls = metrics?.calls;
  const expectedItems = expected ?? (Array.isArray(detail.corpus?.task_ids) ? detail.corpus.task_ids : null);
  const attemptRows = Array.isArray(detail.attempts) ? detail.attempts : null;
  const uniqueAttempts = new Map();
  for (const row of attemptRows ?? []) {
    const key = id(row.id) ? row.id : Symbol();
    const prior = uniqueAttempts.get(key);
    uniqueAttempts.set(key, prior && (prior.status !== row.status || prior.terminal_reason !== row.terminal_reason)
      ? { status: 'error' } : row);
  }
  const usage = !metrics ? 'missing_metrics' : arena ? 'platform' :
    metrics.strategy === 'direct_cli' || batch.strategy === 'direct_cli' ? 'direct_cli' :
    !calls ? 'unknown' : !calls.measured ? 'missing_usage' :
    calls.measured < calls.total ? 'partial' : 'measured';
  const elapsed = Date.parse(batch.ended_at) - Date.parse(batch.started_at);
  const items = detail.items ?? [];
  const ids = new Set(items.map(it => it.source_task_id));
  const actual = new Set((metrics?.items ?? []).map(it => it.item_id).filter(id));
  const attempts = Array.isArray(attemptRows) ? [...uniqueAttempts.values()] : null;
  const matched = expectedItems?.filter(i => ids.has(i)).length ?? null;
  const callFields = ['total','measured','failed','retries','peak_input','cache_read','cache_write','samples',
    'p50_ms','p95_ms','system_bytes','history_bytes','skill_bytes','tool_bytes','other_bytes',
    'compaction_samples','compactions','before_estimate','after_estimate'];
  return {
    usage, platform_report: !arena ? 'not_applicable' : metrics?.arena == null ? 'missing' : 'available',
    elapsed_ms: Number.isFinite(elapsed) && elapsed >= 0 ? elapsed : null,
    cumulative_ms: Number.isSafeInteger(metrics?.totals?.wall_ms) ? metrics.totals.wall_ms : null,
    items: { expected: expectedItems?.length ?? null, received: items.length, matched,
      unmatched: matched == null ? null : expectedItems.length - matched,
      with_metrics: metrics ? items.filter(it => actual.has(it.id ?? it.item_id)).length : null },
    attempts: Array.isArray(attempts) ? outcomes(attempts) : null,
    expected_attempts: items.length > 0 && items.every(it => Number.isSafeInteger(it.attempt_count ?? it.attempts))
      ? items.reduce((n,it) => n + (it.attempt_count ?? it.attempts), 0) : null,
    linked_sessions: Array.isArray(attempts) ? new Set(attempts.map(a => a.session_id).filter(id)).size : null,
    duplicate_attempts: attempts ? attemptRows.length - attempts.length : null,
    retro_evidence: { expected: null, received: null, reason: 'no_batch_link' },
    unavailable: [
      ...(!attempts ? ['attempt_details'] : []),
      ...(!calls ? ['call_ledger'] : []),
      ...(!calls?.samples ? ['context_bytes', 'latency'] : []),
      ...(!calls?.compaction_samples ? ['summary_compaction'] : []),
      ...(arena && metrics?.arena == null ? ['platform_report'] : []),
      'task_bytes', 'retrieval_bytes', 'truncations', 'background_archive', 'retro_evidence',
    ],
    source: arena ? 'platform_report' : 'batch_detail',
    calls: calls ? Object.fromEntries(callFields.map(k => [k, Number.isSafeInteger(calls[k]) ? calls[k] : null])) : null,
  };
}
