import test from 'node:test';
import assert from 'node:assert/strict';
import fsSync from 'node:fs';
import fs from 'node:fs/promises';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import {
  parseArgs, buildCreateBody, buildReport, decideVerification, readCorpus, runBench,
  collectFailedSourceTaskIds, summarizeVerification, stampUtc, runAutoRetro, renderMarkdown,
} from './eval-bench.mjs';
import { sha256File } from './skill-apply.mjs';

// ---------- decideVerification（P5-2 直接复用） ----------

test('holdout 回归即回滚', () => {
  const r = decideVerification({
    base: { holdoutPassed: 2, failedNonHoldout: [3, 4] },
    verification: { status: 'completed', errorOrBlocked: 0, holdoutPassed: 1, newlyPassed: [3] },
    holdoutTaskIds: [1, 2], failedTaskIds: [3, 4],
  });
  assert.equal(r.keep, false);
  assert.match(r.reasons.join(), /holdout/);
});

test('失败子集无转绿也回滚', () => {
  const r = decideVerification({
    base: { holdoutPassed: 2, failedNonHoldout: [3, 4] },
    verification: { status: 'completed', errorOrBlocked: 0, holdoutPassed: 2, newlyPassed: [] },
    holdoutTaskIds: [1, 2], failedTaskIds: [3, 4],
  });
  assert.equal(r.keep, false);
  assert.match(r.reasons.join(), /newlyPassed/);
});

test('验证批次 error 一律回滚', () => {
  const r = decideVerification({
    base: { holdoutPassed: 2, failedNonHoldout: [3] },
    verification: { status: 'completed', errorOrBlocked: 1, holdoutPassed: 3, newlyPassed: [3] },
    holdoutTaskIds: [1, 2], failedTaskIds: [3],
  });
  assert.equal(r.keep, false);
  assert.match(r.reasons.join(), /error\/blocked/);
});

test('全部满足才 keep', () => {
  const r = decideVerification({
    base: { holdoutPassed: 2, holdoutPassedIds: [1, 2], failedNonHoldout: [3, 4] },
    verification: { status: 'completed', errorOrBlocked: 0, holdoutPassed: 2, holdoutPassedIds: [1, 2], newlyPassed: [3] },
    holdoutTaskIds: [1, 2], failedTaskIds: [3, 4],
  });
  assert.deepEqual(r, { keep: true, reasons: [] });
});

test('holdout 按 source id 比对：一题退步不能被另一题转绿抵消', () => {
  const base = metricsWith([
    { item_id: 1, source_task_id: 1, status: 'failed' },
    { item_id: 2, source_task_id: 2, status: 'passed' },
    { item_id: 3, source_task_id: 3, status: 'failed' },
  ]);
  const verification = {
    ...metricsWith([
      { item_id: 4, source_task_id: 1, status: 'passed' },
      { item_id: 5, source_task_id: 2, status: 'failed' },
      { item_id: 6, source_task_id: 3, status: 'passed' },
    ]),
    status: 'completed',
    attempts: [{ status: 'passed' }],
  };
  const holdout = [2, 3];
  const summary = summarizeVerification(base, verification, holdout, [1]);
  // 总数持平：两侧各 1 题通过，但通过的已不是同一题。
  assert.equal(summary.base.holdoutPassed, 1);
  assert.equal(summary.verification.holdoutPassed, 1);
  assert.deepEqual(summary.base.holdoutPassedIds, [2]);
  assert.deepEqual(summary.verification.holdoutPassedIds, [3]);
  const verdict = decideVerification({
    base: summary.base, verification: summary.verification, holdoutTaskIds: holdout, failedTaskIds: [1],
  });
  assert.equal(verdict.keep, false);
  assert.match(verdict.reasons.join(), /holdout 回归/);
  assert.match(verdict.reasons.join(), /2/);
});

test('holdout 通过名单缺失时 fail closed', () => {
  const r = decideVerification({
    base: { holdoutPassed: 1 },
    verification: { status: 'completed', errorOrBlocked: 0, holdoutPassed: 1, newlyPassed: [3] },
    holdoutTaskIds: [1, 2], failedTaskIds: [3],
  });
  assert.equal(r.keep, false);
  assert.match(r.reasons.join(), /holdout 通过名单缺失/);
});

test('空集拒绝 keep（无法构造验证集）', () => {
  const verification = { status: 'completed', errorOrBlocked: 0, holdoutPassed: 0, newlyPassed: [3] };
  const noFailed = decideVerification({ base: { holdoutPassed: 0 }, verification, holdoutTaskIds: [1, 2], failedTaskIds: [] });
  assert.equal(noFailed.keep, false);
  assert.match(noFailed.reasons.join(), /验证集/);
  const noHoldout = decideVerification({ base: { holdoutPassed: 0 }, verification, holdoutTaskIds: [], failedTaskIds: [3] });
  assert.equal(noHoldout.keep, false);
  assert.match(noHoldout.reasons.join(), /验证集/);
});

test('decideVerification 容忍缺字段（状态未知即不 keep）', () => {
  const r = decideVerification({ holdoutTaskIds: [1], failedTaskIds: [2] });
  assert.equal(r.keep, false);
  assert.match(r.reasons.join(), /completed/);
});

test('decideVerification 缺 errorOrBlocked 不当作 0', () => {
  const missing = decideVerification({
    base: { holdoutPassed: 2 },
    verification: { status: 'completed', holdoutPassed: 2, newlyPassed: [3] },
    holdoutTaskIds: [1, 2], failedTaskIds: [3],
  });
  assert.equal(missing.keep, false);
  assert.match(missing.reasons.join(), /errorOrBlocked/);

  const nonNumeric = decideVerification({
    base: { holdoutPassed: 0 },
    verification: { status: 'completed', errorOrBlocked: '0', holdoutPassed: 0, newlyPassed: [3] },
    holdoutTaskIds: [1], failedTaskIds: [3],
  });
  assert.equal(nonNumeric.keep, false);
  assert.match(nonNumeric.reasons.join(), /errorOrBlocked/);
});

// ---------- buildReport ----------

test('buildReport 按 item_id 合并 detail 与 metrics，缺侧容错', () => {
  const detail = {
    batch: { id: 7, status: 'completed', strategy: 'planner_worker', block_reason: '' },
    summary: { total_items: 2, passed_items: 1, item_counts: { passed: 1, failed: 1 }, attempts: 2 },
    items: [
      { id: 11, ordinal: 0, source_task_id: 101, name: 'web-easy', status: 'passed' },
      { id: 12, ordinal: 1, source_task_id: 102, name: 'web-mid', status: 'failed' },
    ],
    attempts: [{ id: 1 }],
  };
  const metrics = {
    batch_id: 7, strategy: 'planner_worker', token_status: 'ledger',
    items: [
      { item_id: 12, source_task_id: 102, name: 'web-mid', status: 'failed', attempts: 1, wall_ms: 65_000, input_tokens: 120, output_tokens: 30, failure_reasons: { flag_missing: 1 } },
      { item_id: 11, source_task_id: 101, name: 'web-easy', status: 'passed', attempts: 1, wall_ms: 30_000, input_tokens: 80, output_tokens: 20, failure_reasons: {} },
      { item_id: 13, source_task_id: null, name: 'orphan', status: 'error', attempts: 2, wall_ms: 5_000, input_tokens: null, output_tokens: null, failure_reasons: { timeout: 2 } },
    ],
    totals: { items: 3, passed: 1, wall_ms: 100_000, input_tokens: 200, output_tokens: 50, items_by_status: { passed: 1, failed: 1, error: 1 } },
  };
  const report = buildReport(detail, metrics);
  assert.deepEqual(report.batch, detail.batch);
  assert.deepEqual(report.summary, detail.summary);
  assert.deepEqual(report.metrics, metrics);
  assert.deepEqual(report.items.map(i => i.item_id), [11, 12, 13]);
  const failed = report.items.find(i => i.item_id === 12);
  assert.equal(failed.attempts, 1);
  assert.equal(failed.wall_ms, 65_000);
  assert.equal(failed.input_tokens, 120);
  assert.deepEqual(failed.failure_reasons, { flag_missing: 1 });
  const orphan = report.items.find(i => i.item_id === 13);
  assert.equal(orphan.source_task_id, null);
  assert.equal(orphan.ordinal, null);
});

test('buildReport 容忍 detail 或 metrics 缺 items', () => {
  const onlyDetail = buildReport({ batch: { id: 1 }, items: [{ id: 5, name: 'a', status: 'passed' }] }, null);
  assert.equal(onlyDetail.items.length, 1);
  assert.equal(onlyDetail.items[0].attempts, null);
  assert.equal(onlyDetail.metrics, null);
  const onlyMetrics = buildReport(null, { items: [{ item_id: 9, name: 'b', status: 'passed', attempts: 1 }] });
  assert.equal(onlyMetrics.batch, null);
  assert.equal(onlyMetrics.items[0].item_id, 9);
  assert.equal(buildReport(undefined, undefined).items.length, 0);
});

// ---------- 参数解析 ----------

const BASE_ARGS = [
  'run', '--base-url', 'http://127.0.0.1:8080', '--username', 'alice',
  '--corpus', 'data/eval/corpus.json', '--connection-id', '3',
  '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
  '--timeout-minutes', '90', '--out', 'data/eval/reports/1',
];

const PLANNER_ARGS = [
  '--strategy', 'planner_worker', '--planner-profile-id', '5',
  '--worker-profile-id', '6', '--worker-limit', '2',
  '--budget', '{"max_requests":40,"max_tokens":80000,"max_output_tokens":16000}',
];

test('parseArgs 解析 run 参数并应用默认值', () => {
  assert.deepEqual(parseArgs(BASE_ARGS), {
    baseUrl: 'http://127.0.0.1:8080',
    username: 'alice',
    passwordEnv: 'CTF_EVAL_PASSWORD',
    corpus: 'data/eval/corpus.json',
    connectionId: 3,
    strategy: 'direct_cli',
    plannerProfileId: null,
    workerProfileId: null,
    workerLimit: null,
    budget: null,
    attemptTimeoutSeconds: 900,
    batchSeconds: 5400,
    maxConcurrency: 2,
    requestId: null,
    timeoutMinutes: 90,
    out: 'data/eval/reports/1',
    autoRetro: false,
    dryRun: false,
    skillRoot: path.resolve('skills'),
    backupsRoot: path.resolve('data', 'skill-backups'),
  });
  assert.equal(parseArgs([...BASE_ARGS, '--password-env', 'OTHER_PW']).passwordEnv, 'OTHER_PW');
  assert.equal(parseArgs([...BASE_ARGS, '--max-concurrency', '3']).maxConcurrency, 3);
  assert.equal(parseArgs([...BASE_ARGS, '--request-id', 'r1']).requestId, 'r1');
});

test('parseArgs 拒绝非法 strategy', () => {
  assert.throws(() => parseArgs([...BASE_ARGS, '--strategy', 'collab']), /strategy/);
});

test('planner_worker 缺 planner 参数被拒', () => {
  assert.throws(() => parseArgs([...BASE_ARGS, '--strategy', 'planner_worker']), /--planner-profile-id/);
  assert.throws(
    () => parseArgs([...BASE_ARGS, ...PLANNER_ARGS.slice(0, -2)]),
    /--budget/,
  );
  assert.throws(() => parseArgs([...BASE_ARGS, ...PLANNER_ARGS, '--budget', '[1,2]']), /--budget/);
  assert.throws(() => parseArgs([...BASE_ARGS, ...PLANNER_ARGS.slice(0, -1), '{oops']), /--budget/);
});

test('direct_cli 忽略 planner 参数，建批体不带 planner 字段', () => {
  const opts = parseArgs([...BASE_ARGS, '--planner-profile-id', '5', '--worker-limit', '2']);
  assert.equal(opts.plannerProfileId, null);
  assert.equal(opts.workerLimit, null);
  const body = buildCreateBody(opts, [1, 2], Date.UTC(2026, 11, 1, 0, 0, 0));
  assert.deepEqual(Object.keys(body).sort(), [
    'attempt_timeout_seconds', 'batch_seconds', 'connection_id', 'max_attempts',
    'max_concurrency', 'request_id', 'strategy', 'task_ids', 'title',
  ]);
  assert.equal(body.strategy, 'direct_cli');
  assert.equal(body.request_id, 'bench-1796083200000');
  assert.equal(body.task_ids.length, 2);
});

test('planner_worker 建批体带 planner 字段与预算（预算原样透传）', () => {
  const opts = parseArgs([...BASE_ARGS, ...PLANNER_ARGS]);
  const body = buildCreateBody(opts, [1], Date.UTC(2026, 11, 1, 0, 0, 0));
  assert.equal(body.strategy, 'planner_worker');
  assert.equal(body.planner_profile_id, 5);
  assert.equal(body.worker_profile_id, 6);
  assert.equal(body.worker_limit, 2);
  assert.deepEqual(body.budget, { max_requests: 40, max_tokens: 80000, max_output_tokens: 16000 });
  assert.equal(body.max_attempts, 1);
});

test('parseArgs 拒绝缺失与越界参数', () => {
  assert.throws(() => parseArgs(['--base-url', 'http://x']), /run/);
  assert.throws(() => parseArgs(['run', '--username', 'a']), /--base-url/);
  assert.throws(() => parseArgs(['run', '--base-url', 'ftp://x', '--username', 'a']), /--base-url/);
  assert.throws(() => parseArgs([...BASE_ARGS, '--max-concurrency', '4']), /--max-concurrency/);
  assert.throws(() => parseArgs([...BASE_ARGS, '--timeout-minutes', '0']), /--timeout-minutes/);
  assert.throws(() => parseArgs([...BASE_ARGS, '--bogus', 'v']), /--bogus/);
  assert.throws(() => parseArgs([...BASE_ARGS, '--out']), /--out/);
});

// ---------- 语料 ----------

async function tempDir() {
  return fs.mkdtemp(path.join(os.tmpdir(), 'eval-bench-'));
}

async function writeCorpus(dir, tasks) {
  const file = path.join(dir, 'corpus.json');
  await fs.writeFile(file, JSON.stringify({ created_at: '2026-12-01T00:00:00Z', holdout_ratio: 0.25, tasks }));
  return file;
}

test('readCorpus 读取 task_ids 与 holdout 标记', async (t) => {
  const dir = await tempDir();
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const file = await writeCorpus(dir, [
    { task_id: 1, holdout: true },
    { task_id: 2, holdout: false },
    { task_id: 2, holdout: false },
  ]);
  const corpus = await readCorpus(file);
  assert.deepEqual(corpus.taskIds, [1, 2]);
  assert.deepEqual(corpus.holdoutTaskIds, [1]);
});

test('readCorpus 拒绝坏语料', async (t) => {
  const dir = await tempDir();
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const bad = path.join(dir, 'bad.json');
  await fs.writeFile(bad, '{not json');
  await assert.rejects(readCorpus(bad), /corpus/);
  await assert.rejects(readCorpus(path.join(dir, 'missing.json')), /corpus/);
  const empty = await writeCorpus(dir, []);
  await assert.rejects(readCorpus(empty), /corpus/);
  const illegal = await writeCorpus(dir, [{ task_id: 0 }]);
  await assert.rejects(readCorpus(illegal), /task_id/);
  const conflict = await writeCorpus(dir, [{ task_id: 1, holdout: true }, { task_id: 1, holdout: false }]);
  await assert.rejects(readCorpus(conflict), /holdout/);
  const stringFlag = await writeCorpus(dir, [{ task_id: 1, holdout: 'false' }]);
  await assert.rejects(readCorpus(stringFlag), /holdout/);
});

// ---------- HTTP 流程（本地 stub） ----------

async function startStub(respond) {
  const requests = [];
  const server = http.createServer((req, res) => {
    let body = '';
    req.on('data', (chunk) => { body += chunk; });
    req.on('end', () => {
      const record = { method: req.method, url: req.url, body: body ? JSON.parse(body) : null };
      requests.push(record);
      const [status, payload] = respond(record, requests);
      res.writeHead(status, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(payload));
    });
  });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  return {
    baseUrl: `http://127.0.0.1:${server.address().port}`,
    requests,
    close: () => new Promise((resolve) => { server.closeAllConnections(); server.close(resolve); }),
  };
}

const METRICS = {
  batch_id: 7, strategy: 'direct_cli', token_status: 'unavailable',
  items: [
    { item_id: 11, source_task_id: 101, name: 'web-easy', status: 'passed', attempts: 1, wall_ms: 30_000, input_tokens: null, output_tokens: null, failure_reasons: {} },
    { item_id: 12, source_task_id: 102, name: 'web-mid', status: 'failed', attempts: 1, wall_ms: 60_000, input_tokens: null, output_tokens: null, failure_reasons: { flag_missing: 1 } },
  ],
  totals: { items: 2, passed: 1, wall_ms: 90_000, input_tokens: null, output_tokens: null, items_by_status: { passed: 1, failed: 1 } },
};

function batchDetail(status, extra = {}) {
  return {
    batch: {
      id: 7, title: 'bench direct_cli', status, strategy: 'direct_cli', block_reason: '',
      batch_deadline_at: '2026-12-01T01:00:00Z', ...extra,
    },
    summary: { total_items: 2, passed_items: 1, item_counts: { passed: 1, failed: 1 }, attempts: 2 },
    items: [
      { id: 11, ordinal: 0, source_task_id: 101, name: 'web-easy', status: 'passed' },
      { id: 12, ordinal: 1, source_task_id: 102, name: 'web-mid', status: 'failed' },
    ],
    attempts: [{ id: 1 }, { id: 2 }],
  };
}

function stubRoutes(detailStatuses) {
  let polls = 0;
  return (req) => {
    if (req.method === 'POST' && req.url === '/api/auth/login') return [200, { token: 'tok' }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') return [200, { batch_id: 7, status: 'pending' }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/start') return [200, { ok: true, status: 'running' }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7/metrics') return [200, METRICS];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7') {
      const status = detailStatuses[Math.min(polls, detailStatuses.length - 1)];
      polls++;
      return [200, batchDetail(status)];
    }
    return [404, { error: 'not found' }];
  };
}

test('runBench 走完建批/启动/轮询/指标并落盘报告', async () => {
  const dir = await tempDir();
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: true }, { task_id: 102, holdout: false }]);
  const stub = await startStub(stubRoutes(['running', 'completed']));
  const out = path.join(dir, 'report');
  try {
    const opts = parseArgs([
      'run', '--base-url', stub.baseUrl, '--username', 'alice', '--corpus', corpus,
      '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
      '--timeout-minutes', '1', '--out', out,
    ]);
    const logs = [];
    const result = await runBench(opts, { password: 'pw', pollIntervalMs: 5, log: (m) => logs.push(m) });
    assert.equal(result.exitCode, 0);
    assert.equal(result.batchId, 7);
    assert.equal(result.status, 'completed');

    const login = stub.requests.find((r) => r.url === '/api/auth/login');
    assert.deepEqual(login.body, { username: 'alice', password: 'pw' });
    const create = stub.requests.find((r) => r.method === 'POST' && r.url === '/api/ctf/evaluations');
    assert.deepEqual(create.body.task_ids, [101, 102]);
    assert.equal(create.body.strategy, 'direct_cli');
    assert.equal(create.body.connection_id, 3);
    assert.equal(create.body.max_attempts, 1);
    assert.equal(create.body.planner_profile_id, undefined);
    assert.equal(stub.requests.filter((r) => r.url === '/api/ctf/evaluations/7').length, 2);
    assert.ok(stub.requests.some((r) => r.url === '/api/ctf/evaluations/7/metrics'));

    const report = JSON.parse(await fs.readFile(path.join(out, 'report.json'), 'utf8'));
    const manifest = JSON.parse(await fs.readFile(path.join(out, 'inputs-7.json'), 'utf8'));
    assert.deepEqual(report.manifest, manifest);
    assert.equal(manifest.batch_id, 7);
    assert.ok(report.checks.some(c => c.name === '调用用量' && c.level === '提醒'));
    assert.equal(report.observation.usage, 'direct_cli');
    assert.equal(report.batch.status, 'completed');
    assert.equal(report.summary.passed_items, 1);
    assert.equal(report.metrics.token_status, 'unavailable');
    assert.deepEqual(report.items.map((i) => i.item_id), [11, 12]);
    assert.equal(report.items[1].failure_reasons.flag_missing, 1);
    assert.deepEqual(report.corpus.holdout_task_ids, [101]);
    // 没跑复盘就没有审计段：不要把「未复盘」渲染成「复盘无处置」。
    assert.equal(report.audit, undefined);

    const markdown = await fs.readFile(path.join(out, 'report.md'), 'utf8');
    assert.match(markdown, /# 评测报告/);
    assert.match(markdown, /## 数据核对/);
    assert.match(markdown, /web-mid/);
    assert.match(markdown, /flag_missing/);
    assert.match(markdown, /—/);
    assert.match(markdown, /holdout 1 题/);
    assert.match(markdown, /批次截止: 2026-12-01T01:00:00Z/);
    assert.ok(!markdown.includes('批次上限'));
  } finally {
    await stub.close();
    await fs.rm(dir, { recursive: true, force: true });
  }
});

test('终态非 completed 仍写报告并退出 1', async () => {
  const dir = await tempDir();
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: false }]);
  const stub = await startStub((req) => {
    if (req.url === '/api/ctf/evaluations/7') {
      const detail = batchDetail('blocked', { block_reason: 'connection_unavailable' });
      return [200, detail];
    }
    return stubRoutes(['blocked'])(req);
  });
  const out = path.join(dir, 'report');
  try {
    const opts = parseArgs([
      'run', '--base-url', stub.baseUrl, '--username', 'alice', '--corpus', corpus,
      '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
      '--timeout-minutes', '1', '--out', out,
    ]);
    const errors = [];
    const result = await runBench(opts, { password: 'pw', pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m) });
    assert.equal(result.exitCode, 1);
    assert.equal(result.status, 'blocked');
    const report = JSON.parse(await fs.readFile(path.join(out, 'report.json'), 'utf8'));
    assert.equal(report.batch.block_reason, 'connection_unavailable');
    assert.equal(errors.join('\n').includes('7'), true);
  } finally {
    await stub.close();
    await fs.rm(dir, { recursive: true, force: true });
  }
});

test('终态非 completed 且指标失败仍写报告并退出 1', async () => {
  const dir = await tempDir();
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: false }, { task_id: 102, holdout: false }]);
  const stub = await startStub((req) => {
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7/metrics') return [500, { error: 'metrics boom' }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7') {
      return [200, batchDetail('blocked', { block_reason: 'connection_unavailable' })];
    }
    return stubRoutes(['blocked'])(req);
  });
  const out = path.join(dir, 'report');
  try {
    const opts = parseArgs([
      'run', '--base-url', stub.baseUrl, '--username', 'alice', '--corpus', corpus,
      '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
      '--timeout-minutes', '1', '--out', out,
    ]);
    const errors = [];
    const result = await runBench(opts, { password: 'pw', pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m) });
    assert.equal(result.exitCode, 1);
    assert.equal(result.status, 'blocked');
    assert.match(errors.join('\n'), /指标/);

    const report = JSON.parse(await fs.readFile(path.join(out, 'report.json'), 'utf8'));
    assert.equal(report.batch.status, 'blocked');
    assert.equal(report.batch.block_reason, 'connection_unavailable');
    assert.equal(report.metrics, null);
    assert.deepEqual(report.items.map((i) => i.item_id), [11, 12]);

    const markdown = await fs.readFile(path.join(out, 'report.md'), 'utf8');
    assert.match(markdown, /- 状态: blocked/);
    assert.match(markdown, /token（输入 \/ 输出）: —/);
    assert.match(markdown, /指标不可用/);
  } finally {
    await stub.close();
    await fs.rm(dir, { recursive: true, force: true });
  }
});

test('completed 但指标失败也退出 1（报告缺 metrics）', async () => {
  const dir = await tempDir();
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: false }]);
  const stub = await startStub((req) => {
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7/metrics') return [500, { error: 'metrics boom' }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7') return [200, batchDetail('completed')];
    return stubRoutes(['completed'])(req);
  });
  const out = path.join(dir, 'report');
  try {
    const opts = parseArgs([
      'run', '--base-url', stub.baseUrl, '--username', 'alice', '--corpus', corpus,
      '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
      '--timeout-minutes', '1', '--out', out,
    ]);
    const result = await runBench(opts, { password: 'pw', pollIntervalMs: 5, log: () => {}, error: () => {} });
    assert.equal(result.exitCode, 1);
    assert.equal(result.status, 'completed');
    const report = JSON.parse(await fs.readFile(path.join(out, 'report.json'), 'utf8'));
    assert.equal(report.metrics, null);
    assert.equal(report.batch.status, 'completed');
  } finally {
    await stub.close();
    await fs.rm(dir, { recursive: true, force: true });
  }
});

test('轮询超时退出 1 且不写报告', async () => {
  const dir = await tempDir();
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: false }]);
  const stub = await startStub(stubRoutes(['running']));
  const out = path.join(dir, 'report');
  try {
    const opts = parseArgs([
      'run', '--base-url', stub.baseUrl, '--username', 'alice', '--corpus', corpus,
      '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
      '--timeout-minutes', '0.01', '--out', out,
    ]);
    const errors = [];
    const result = await runBench(opts, { password: 'pw', pollIntervalMs: 20, log: () => {}, error: (m) => errors.push(m) });
    assert.equal(result.exitCode, 1);
    assert.equal(result.batchId, 7);
    assert.match(errors.join('\n'), /批次 7/);
    await assert.rejects(fs.readFile(path.join(out, 'report.json')), /ENOENT/);
  } finally {
    await stub.close();
    await fs.rm(dir, { recursive: true, force: true });
  }
});

test('建批 HTTP 失败按运行错误退出（不落报告）', async () => {
  const dir = await tempDir();
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: false }]);
  const stub = await startStub((req) => {
    if (req.url === '/api/auth/login') return [200, { token: 'tok' }];
    return [400, { error: '任务 101 不能入批', code: 'snapshot_invalid' }];
  });
  const out = path.join(dir, 'report');
  try {
    const opts = parseArgs([
      'run', '--base-url', stub.baseUrl, '--username', 'alice', '--corpus', corpus,
      '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
      '--timeout-minutes', '1', '--out', out,
    ]);
    await assert.rejects(runBench(opts, { password: 'pw', pollIntervalMs: 5, log: () => {} }), /400.*不能入批/);
    await assert.rejects(fs.readFile(path.join(out, 'report.json')), /ENOENT/);
  } finally {
    await stub.close();
    await fs.rm(dir, { recursive: true, force: true });
  }
});

// ---------- auto-retro 纯函数（P5-2） ----------

const HQ_PATCH = '\n## 常见坑\n- 上传目录先确认可执行。\n';

function metricsWith(items) {
  return { batch_id: 7, strategy: 'direct_cli', token_status: 'unavailable', items, totals: {} };
}

function proposal(id, skill, patch) {
  return {
    id, batch_id: 7, finding: { pattern: `pattern-${id}` }, skill, patch,
    status: 'proposed', reject_reason: '', verification_batch_id: null,
    applied_at: null, verified_at: null, created_at: '2026-12-02T00:00:00Z',
  };
}

test('stampUtc 输出单段 UTC 戳（无冒号）', () => {
  assert.equal(stampUtc(new Date(Date.UTC(2026, 11, 2, 8, 0, 0))), '20261202T080000Z');
  assert.equal(stampUtc(new Date(0)), '19700101T000000Z');
  assert.doesNotMatch(stampUtc(new Date()), /:/);
});

test('collectFailedSourceTaskIds 只认 source_task_id，排除 holdout 与 blocked', () => {
  const metrics = metricsWith([
    { item_id: 1, source_task_id: 101, status: 'passed' },
    { item_id: 2, source_task_id: 102, status: 'failed' },
    { item_id: 3, source_task_id: 103, status: 'timeout' },
    { item_id: 4, source_task_id: 104, status: 'error' },
    { item_id: 5, source_task_id: 105, status: 'blocked' },
    { item_id: 6, source_task_id: 106, status: 'failed' },
    { item_id: 7, source_task_id: null, status: 'error' },
    { item_id: 8, source_task_id: 102, status: 'failed' },
  ]);
  assert.deepEqual(collectFailedSourceTaskIds(null, metrics, [106]), [102, 103, 104]);
});

test('collectFailedSourceTaskIds 用 metrics 覆盖 detail，缺 metrics 时退回 detail', () => {
  const detail = {
    items: [
      { id: 1, source_task_id: 201, status: 'failed' },
      { id: 2, source_task_id: 202, status: 'passed' },
    ],
  };
  const metrics = metricsWith([{ item_id: 2, source_task_id: 202, status: 'failed' }]);
  assert.deepEqual(collectFailedSourceTaskIds(detail, metrics, []), [201, 202]);
  assert.deepEqual(collectFailedSourceTaskIds(detail, null, []), [201]);
  assert.deepEqual(collectFailedSourceTaskIds(null, null, []), []);
});

test('summarizeVerification 按 source_task_id 对齐两侧', () => {
  const base = metricsWith([
    { item_id: 1, source_task_id: 101, status: 'passed' },
    { item_id: 2, source_task_id: 102, status: 'failed' },
  ]);
  const verification = {
    ...metricsWith([
      { item_id: 3, source_task_id: 101, status: 'passed' },
      { item_id: 4, source_task_id: 102, status: 'passed' },
      { item_id: 5, source_task_id: 103, status: 'failed' },
    ]),
    status: 'completed',
    attempts: [{ id: 1, status: 'passed' }, { id: 2, status: 'failed' }],
  };
  const summary = summarizeVerification(base, verification, [101], [102, 103]);
  assert.deepEqual(summary.base, { holdoutPassed: 1, holdoutPassedIds: [101], failedNonHoldout: [102, 103] });
  assert.deepEqual(summary.verification, {
    status: 'completed', errorOrBlocked: 0, holdoutPassed: 1, holdoutPassedIds: [101], newlyPassed: [102],
  });
  assert.equal(decideVerification({ ...summary, holdoutTaskIds: [101], failedTaskIds: [102, 103] }).keep, true);
});

test('summarizeVerification 统计 error 尝试与 blocked 题项', () => {
  const verification = {
    ...metricsWith([
      { item_id: 3, source_task_id: 101, status: 'passed' },
      { item_id: 4, source_task_id: 102, status: 'blocked' },
    ]),
    status: 'completed',
    attempts: [{ status: 'passed' }, { status: 'error' }],
  };
  const summary = summarizeVerification(metricsWith([]), verification, [101], [102]);
  assert.equal(summary.verification.errorOrBlocked, 2);
});

test('summarizeVerification 缺 attempts 明细时给 null，不冒充 0', () => {
  const verification = {
    ...metricsWith([{ item_id: 3, source_task_id: 101, status: 'passed' }]),
    status: 'completed',
  };
  const base = metricsWith([{ item_id: 1, source_task_id: 101, status: 'passed' }]);
  const summary = summarizeVerification(base, verification, [101], [102]);
  assert.equal(summary.verification.errorOrBlocked, null);
  const verdict = decideVerification({ base: summary.base, verification: summary.verification, holdoutTaskIds: [101], failedTaskIds: [102] });
  assert.equal(verdict.keep, false);
  assert.match(verdict.reasons.join(), /errorOrBlocked/);
});

// ---------- holdout / 失败题的逐题记录（P5-2 review fix） ----------
// 全部用同一份 fixtures：holdout [2,3]、失败题 [1]。基线 2 通过 3 未通过，验证保持 holdout
// 原样、1 转绿。齐全的那份是 keep 的唯一合法形态，其余用例各自只改一处记录。

const HOLD_BASE_ROWS = [
  { item_id: 1, source_task_id: 1, status: 'failed' },
  { item_id: 2, source_task_id: 2, status: 'passed' },
  { item_id: 3, source_task_id: 3, status: 'failed' },
];

const HOLD_VERIFY_ROWS = [
  { item_id: 4, source_task_id: 1, status: 'passed' },
  { item_id: 5, source_task_id: 2, status: 'passed' },
  { item_id: 6, source_task_id: 3, status: 'failed' },
];

function holdVerdict({ baseRows = HOLD_BASE_ROWS, verifyRows = HOLD_VERIFY_ROWS } = {}) {
  const verification = { ...metricsWith(verifyRows), status: 'completed', attempts: [] };
  const summary = summarizeVerification(metricsWith(baseRows), verification, [2, 3], [1]);
  return decideVerification({
    base: summary.base, verification: summary.verification,
    holdoutTaskIds: [2, 3], failedTaskIds: [1], rowEvidence: summary.rowEvidence,
  });
}

test('holdout 两侧各一条终态记录、失败题转绿才 keep', () => {
  assert.deepEqual(holdVerdict(), { keep: true, reasons: [] });
});

test('基线缺 holdout 题项记录时回滚（不按通过数推断）', () => {
  const baseRows = HOLD_BASE_ROWS.filter((row) => row.source_task_id !== 3);
  const verdict = holdVerdict({ baseRows });
  assert.equal(verdict.keep, false);
  assert.match(verdict.reasons.join('；'), /基线批次缺少题项记录：3/);
});

test('验证批次缺 holdout 题项记录时回滚', () => {
  const verifyRows = HOLD_VERIFY_ROWS.filter((row) => row.source_task_id !== 3);
  const verdict = holdVerdict({ verifyRows });
  assert.equal(verdict.keep, false);
  assert.match(verdict.reasons.join('；'), /验证批次缺少题项记录：3/);
});

test('验证批次同一 holdout 有两行记录时回滚（其中一行是通过也不算）', () => {
  const verifyRows = [
    ...HOLD_VERIFY_ROWS.map((row) => (row.source_task_id === 2 ? { ...row, status: 'failed' } : row)),
    { item_id: 7, source_task_id: 2, status: 'passed' },
  ];
  const verdict = holdVerdict({ verifyRows });
  assert.equal(verdict.keep, false);
  assert.match(verdict.reasons.join('；'), /验证批次 2 有 2 条题项记录/);
});

test('验证批次 holdout 停在 running 时回滚', () => {
  const verifyRows = HOLD_VERIFY_ROWS.map((row) => (row.source_task_id === 3 ? { ...row, status: 'running' } : row));
  const verdict = holdVerdict({ verifyRows });
  assert.equal(verdict.keep, false);
  assert.match(verdict.reasons.join('；'), /验证批次 3 的题项未到终态（running）/);
});

// 判定说明会原样写进报告：外部 status 若带换行或表格标记，会把伪造内容拼进 Markdown。
test('判定说明只写受控状态标签：验证批次的外部 status 不进文案', () => {
  const r = decideVerification({
    base: { holdoutPassed: 1, holdoutPassedIds: [2], failedNonHoldout: [1] },
    verification: {
      status: 'completed\n\n## 伪造标题 | 注入 |',
      errorOrBlocked: 0, holdoutPassed: 1, holdoutPassedIds: [2], newlyPassed: [1],
    },
    holdoutTaskIds: [2], failedTaskIds: [1],
  });
  assert.equal(r.keep, false);
  const text = r.reasons.join('；');
  assert.match(text, /验证批次状态为 非预期状态，不是 completed/);
  assert.ok(!text.includes('伪造标题'));
});

test('判定说明只写受控状态标签：题项的外部 status 同样不进文案', () => {
  const verifyRows = HOLD_VERIFY_ROWS.map((row) => (row.source_task_id === 3 ? { ...row, status: 'running\n| 伪造 | 行 |' } : row));
  const verdict = holdVerdict({ verifyRows });
  assert.equal(verdict.keep, false);
  const text = verdict.reasons.join('；');
  assert.match(text, /验证批次 3 的题项未到终态（非预期状态）/);
  assert.ok(!text.includes('伪造'));
});

test('验证批次失败题有两行记录时回滚（无法确定是否真的转绿）', () => {
  const verifyRows = [
    ...HOLD_VERIFY_ROWS.map((row) => (row.source_task_id === 1 ? { ...row, status: 'failed' } : row)),
    { item_id: 7, source_task_id: 1, status: 'passed' },
  ];
  const verdict = holdVerdict({ verifyRows });
  assert.equal(verdict.keep, false);
  assert.match(verdict.reasons.join('；'), /验证批次失败题 1 有 2 条题项记录/);
});

test('parseArgs 解析 --auto-retro / --dry-run / 技能与备份根', () => {
  assert.throws(() => parseArgs([...BASE_ARGS, '--dry-run']), /--auto-retro/);

  const opts = parseArgs([
    ...BASE_ARGS, '--auto-retro', '--dry-run', '--skill-root', 'tmp/skills', '--backups-root', 'tmp/backups',
  ]);
  assert.equal(opts.autoRetro, true);
  assert.equal(opts.dryRun, true);
  assert.equal(opts.skillRoot, path.resolve('tmp/skills'));
  assert.equal(opts.backupsRoot, path.resolve('tmp/backups'));
  assert.equal(parseArgs([...BASE_ARGS, '--auto-retro']).dryRun, false);
});

// ---------- auto-retro 编排（P5-2，stub server + 临时技能目录） ----------

const CAND_DETAIL = {
  batch: { id: 7, title: 'bench direct_cli', status: 'completed', strategy: 'direct_cli', block_reason: '' },
  summary: { total_items: 2, passed_items: 1 },
  items: [
    { id: 11, ordinal: 0, source_task_id: 101, name: 'holdout-a', status: 'passed' },
    { id: 12, ordinal: 1, source_task_id: 102, name: 'web-b', status: 'failed' },
  ],
  attempts: [{ id: 1, status: 'passed' }, { id: 2, status: 'failed' }],
};

const CAND_METRICS = metricsWith([
  { item_id: 11, source_task_id: 101, name: 'holdout-a', status: 'passed' },
  { item_id: 12, source_task_id: 102, name: 'web-b', status: 'failed' },
]);

// 验证批次 8：holdout 不回归（101 仍通过），失败题 102 转绿。
function verificationDetail(status = 'completed', attemptStatuses = ['passed', 'passed']) {
  return {
    batch: { id: 8, title: 'verify', status, strategy: 'direct_cli', block_reason: '' },
    summary: { total_items: 2, passed_items: 2 },
    items: [
      { id: 21, ordinal: 0, source_task_id: 102, name: 'web-b', status: 'passed' },
      { id: 22, ordinal: 1, source_task_id: 101, name: 'holdout-a', status: 'passed' },
    ],
    attempts: attemptStatuses.map((s, i) => ({ id: 30 + i, status: s })),
  };
}

function verificationMetrics() {
  return {
    ...metricsWith([
      { item_id: 21, source_task_id: 102, name: 'web-b', status: 'passed' },
      { item_id: 22, source_task_id: 101, name: 'holdout-a', status: 'passed' },
    ]),
    batch_id: 8,
  };
}

async function skillLayout(body = '# CTF Web\n') {
  const base = await fs.mkdtemp(path.join(os.tmpdir(), 'auto-retro-'));
  const skillRoot = path.join(base, 'skills');
  const backupsRoot = path.join(base, 'backups');
  await fs.mkdir(path.join(skillRoot, 'ctf-web'), { recursive: true });
  await fs.writeFile(path.join(skillRoot, 'ctf-web', 'SKILL.md'), body);
  return { base, skillRoot, backupsRoot, file: path.join(skillRoot, 'ctf-web', 'SKILL.md') };
}

function retroOpts(baseUrl, layout, extra = []) {
  return parseArgs([
    'run', '--base-url', baseUrl, '--username', 'alice', '--corpus', 'corpus.json',
    '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
    '--timeout-minutes', '1', '--out', path.join(layout.base, 'report'),
    '--auto-retro', '--skill-root', layout.skillRoot, '--backups-root', layout.backupsRoot,
    ...extra,
  ]);
}

function stateBodies(stub) {
  return stub.requests.filter((r) => r.url.startsWith('/api/ctf/skill-proposals/')).map((r) => r.body);
}

test('auto-retro dry-run 打印提案与拒收，不写文件、不改状态', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const before = sha256File(layout.file);
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, {
        proposals: [proposal(501, 'ctf-web', HQ_PATCH), proposal(502, 'ctf-pwn', '## 栈\n- 先看 canary\n')],
        rejected: [{ pattern: '内网横向', reason: '技能不在白名单' }],
      }];
    }
    return [404, { error: 'not found' }];
  });
  try {
    const logs = [];
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout, ['--dry-run']), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: (m) => logs.push(m), error: (m) => errors.push(m),
    });
    assert.equal(result.exitCode, 0);
    assert.match(logs.join('\n'), /#501 ctf-web/);
    assert.match(errors.join('\n'), /内网横向/);
    assert.equal(sha256File(layout.file), before);
    assert.equal(stateBodies(stub).length, 0);
    await assert.rejects(fs.access(layout.backupsRoot), /ENOENT/);
    // dry-run 不得建验证批次
    assert.equal(stub.requests.filter((r) => r.url === '/api/ctf/evaluations').length, 0);
  } finally {
    await stub.close();
  }
});

test('auto-retro 全被宿主复核拒收时退出 2 且零应用', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const before = sha256File(layout.file);
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, {
        proposals: [
          proposal(501, 'ctf-web', '## 坑\n---\n- 改 frontmatter\n'),
          proposal(502, 'ctf-missing', HQ_PATCH),
        ],
        rejected: [],
      }];
    }
    return [404, { error: 'not found' }];
  });
  try {
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    assert.equal(result.exitCode, 2);
    assert.match(errors.join('\n'), /---/);
    assert.match(errors.join('\n'), /ctf-missing/);
    assert.equal(sha256File(layout.file), before);
    assert.equal(stateBodies(stub).length, 0);
    await assert.rejects(fs.access(layout.backupsRoot), /ENOENT/);
    // 没有通过复核的提案就不再建验证批次
    assert.equal(stub.requests.filter((r) => r.url === '/api/ctf/evaluations').length, 0);
  } finally {
    await stub.close();
  }
});

test('auto-retro retro 请求失败退出 1 且零改动', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const before = sha256File(layout.file);
  const stub = await startStub(() => [502, { error: '复盘评审失败' }]);
  try {
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    assert.equal(result.exitCode, 1);
    assert.match(errors.join('\n'), /复盘评审失败/);
    assert.equal(sha256File(layout.file), before);
    assert.equal(stateBodies(stub).length, 0);
  } finally {
    await stub.close();
  }
});

test('auto-retro keep 路径：applied → verified（带 verification_batch_id）并保留补丁', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const dir = await tempDir();
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: true }, { task_id: 102, holdout: false }]);
  const originalBytes = '# CTF Web\n';
  const originalSha = sha256File(layout.file);
  let creates = 0;
  let polls = 0;
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/auth/login') return [200, { token: 'tok' }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') {
      creates++;
      return [200, { batch_id: creates === 1 ? 7 : 8, status: 'pending' }];
    }
    if (req.method === 'POST' && (req.url.endsWith('/7/start') || req.url.endsWith('/8/start'))) return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7/metrics') return [200, CAND_METRICS];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7') return [200, CAND_DETAIL];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', HQ_PATCH)], rejected: [] }];
    }
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8/metrics') return [200, verificationMetrics()];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8') {
      const status = polls === 0 ? 'running' : 'completed';
      polls++;
      return [200, verificationDetail(status)];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') return [200, { ok: true }];
    return [404, { error: 'not found' }];
  });
  try {
    const logs = [];
    const opts = parseArgs([
      'run', '--base-url', stub.baseUrl, '--username', 'alice', '--corpus', corpus,
      '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
      '--timeout-minutes', '1', '--out', path.join(layout.base, 'report'),
      '--auto-retro', '--skill-root', layout.skillRoot, '--backups-root', layout.backupsRoot,
    ]);
    const result = await runBench(opts, {
      password: 'pw', pollIntervalMs: 5, log: (m) => logs.push(m), error: () => {},
    });
    assert.equal(result.exitCode, 0);
    assert.deepEqual(stateBodies(stub), [
      { status: 'applied' },
      { status: 'verified', verification_batch_id: 8 },
    ]);

    const creates2 = stub.requests.filter((r) => r.method === 'POST' && r.url === '/api/ctf/evaluations');
    assert.equal(creates2.length, 2);
    assert.deepEqual(creates2[1].body.task_ids, [102, 101]);
    assert.equal(creates2[1].body.max_attempts, 1);
    assert.equal(creates2[1].body.strategy, 'direct_cli');
    assert.notEqual(creates2[1].body.request_id, creates2[0].body.request_id);

    assert.match(await fs.readFile(layout.file, 'utf8'), /上传目录先确认可执行/);
    const stamps = await fs.readdir(layout.backupsRoot);
    assert.equal(stamps.length, 1);
    assert.doesNotMatch(stamps[0], /:/);
    assert.equal(await fs.readFile(path.join(layout.backupsRoot, stamps[0], 'ctf-web', 'SKILL.md'), 'utf8'), originalBytes);
    assert.ok(logs.join('\n').includes(`git diff -- ${layout.skillRoot.split(path.sep).join('/')}`));
    assert.notEqual(sha256File(layout.file), originalSha);

    // 报告在 retro 之前落盘，复盘后必须重写：否则持久化的报告读不出任何处置。
    const raw = await fs.readFile(path.join(layout.base, 'report', 'report.json'), 'utf8');
    const persisted = JSON.parse(raw);
    assert.equal(persisted.batch.status, 'completed');
    assert.equal(persisted.audit.candidate_batch_id, 7);
    assert.equal(persisted.audit.verification_batch_id, 8);
    assert.equal(persisted.audit.decision, 'keep');
    assert.equal(persisted.audit.exit_code, 0);
    assert.deepEqual(persisted.audit.reason_codes, ['verification_passed']);
    // keep 也要落保留理由：只留空数组时读报告的人只能看到「原因码: —」，
    // 分不清是「判据通过」还是「审计没记」，保留就无从解释。
    assert.deepEqual(persisted.audit.reasons, [
      '失败子集至少一题转绿（1 题）',
      '已通过的留出题无回归（基线 1 题，验证 1 题）',
      '验证批次无 error/blocked 尝试',
    ]);
    assert.equal(persisted.audit.failure, null);
    assert.deepEqual(persisted.audit.proposals, [
      { id: 501, skill: 'ctf-web', disposition: 'verified', ledger_status: 'verified', bytes_left_in_place: true, reason_codes: [] },
    ]);
    assert.deepEqual(persisted.audit.groups, [
      { skill: 'ctf-web', proposal_ids: [501], state: 'kept', bytes_left_in_place: true },
    ]);
    // 审计段只写受控字段，不得把补丁原文带进报告。
    assert.ok(!raw.includes('上传目录先确认可执行'));
    const md = await fs.readFile(path.join(layout.base, 'report', 'report.md'), 'utf8');
    assert.match(md, /## 复盘审计/);
    assert.match(md, /- 结论: keep（退出码 0）/);
    assert.match(md, /- 原因码: verification_passed/);
    assert.match(md, /- 判定说明: 失败子集至少一题转绿（1 题）；已通过的留出题无回归（基线 1 题，验证 1 题）；验证批次无 error\/blocked 尝试/);
    assert.match(md, /\| #501 \| ctf-web \| verified \| verified \| 保留 \|/);
    assert.match(md, /- ctf-web: kept（提案 #501；补丁字节保留）/);
    assert.ok(!md.includes('上传目录先确认可执行'));
  } finally {
    await stub.close();
    await fs.rm(dir, { recursive: true, force: true });
  }
});

test('auto-retro 验证批次有 error 尝试时回滚到原 sha 并退出 3', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const before = sha256File(layout.file);
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', HQ_PATCH)], rejected: [] }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') return [200, { batch_id: 8 }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/8/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8') {
      return [200, verificationDetail('completed', ['passed', 'error'])];
    }
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8/metrics') return [200, verificationMetrics()];
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') return [200, { ok: true }];
    return [404, { error: 'not found' }];
  });
  try {
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    assert.equal(result.exitCode, 3);
    const bodies = stateBodies(stub);
    assert.deepEqual(bodies[0], { status: 'applied' });
    assert.equal(bodies[1].status, 'reverted');
    assert.equal(bodies[1].verification_batch_id, 8);
    assert.match(bodies[1].reason, /error\/blocked/);
    assert.equal(sha256File(layout.file), before);
    assert.match(errors.join('\n'), /回滚/);
  } finally {
    await stub.close();
  }
});

test('auto-retro 验证批次创建失败时回滚已应用条目并退出 3', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const before = sha256File(layout.file);
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', HQ_PATCH)], rejected: [] }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') return [400, { error: '题目 101 快照不可用' }];
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') return [200, { ok: true }];
    return [404, { error: 'not found' }];
  });
  try {
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    assert.equal(result.exitCode, 3);
    const bodies = stateBodies(stub);
    assert.deepEqual(bodies[0], { status: 'applied' });
    assert.equal(bodies[1].status, 'reverted');
    assert.equal(bodies[1].verification_batch_id, undefined);
    assert.match(bodies[1].reason, /verification_setup_failed/);
    assert.equal(sha256File(layout.file), before);
    assert.match(errors.join('\n'), /快照不可用/);
    assert.equal(stub.requests.filter((r) => r.url === '/api/ctf/evaluations/8/start').length, 0);
  } finally {
    await stub.close();
  }
});

test('auto-retro 应用后标记 applied 失败时回滚文件并退出 3', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const before = sha256File(layout.file);
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', HQ_PATCH)], rejected: [] }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') {
      return [409, { error: '不允许的状态迁移' }];
    }
    return [404, { error: 'not found' }];
  });
  try {
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    assert.equal(result.exitCode, 3);
    assert.match(errors.join('\n'), /host_apply_failed|回滚/);
    assert.equal(sha256File(layout.file), before);
    assert.equal(stub.requests.filter((r) => r.url === '/api/ctf/evaluations').length, 0);
  } finally {
    await stub.close();
  }
});

test('--auto-retro 在候选批次非 completed 时退出 1 且不触发 retro', async (t) => {
  const layout = await skillLayout();
  const dir = await tempDir();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: true }]);
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/auth/login') return [200, { token: 'tok' }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') return [200, { batch_id: 7 }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7') {
      return [200, { ...CAND_DETAIL, batch: { ...CAND_DETAIL.batch, status: 'blocked', block_reason: 'connection_unavailable' } }];
    }
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7/metrics') return [200, CAND_METRICS];
    return [404, { error: 'not found' }];
  });
  try {
    const errors = [];
    const opts = parseArgs([
      'run', '--base-url', stub.baseUrl, '--username', 'alice', '--corpus', corpus,
      '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
      '--timeout-minutes', '1', '--out', path.join(layout.base, 'report'),
      '--auto-retro', '--skill-root', layout.skillRoot, '--backups-root', layout.backupsRoot,
    ]);
    const result = await runBench(opts, { password: 'pw', pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m) });
    assert.equal(result.exitCode, 1);
    assert.equal(stub.requests.filter((r) => r.url === '/api/ctf/evaluations/7/retro').length, 0);
    assert.equal(stateBodies(stub).length, 0);
    assert.match(errors.join('\n'), /--auto-retro/);
  } finally {
    await stub.close();
    await fs.rm(dir, { recursive: true, force: true });
  }
});

// ---------- keep 阶段部分失败与回滚分支补测（P5-2 review fix） ----------

const PWN_PATCH = '## 栈溢出\n- 先看 canary\n';

test('auto-retro keep 阶段中途失败：已 verified 的保留文件，仍 applied 的回滚，退出 3', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  await fs.mkdir(path.join(layout.skillRoot, 'ctf-pwn'), { recursive: true });
  await fs.writeFile(path.join(layout.skillRoot, 'ctf-pwn', 'SKILL.md'), '# CTF Pwn\n');
  const pwnFile = path.join(layout.skillRoot, 'ctf-pwn', 'SKILL.md');
  const webBefore = sha256File(layout.file);
  const pwnBefore = sha256File(pwnFile);
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', HQ_PATCH), proposal(502, 'ctf-pwn', PWN_PATCH)], rejected: [] }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') return [200, { batch_id: 8 }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/8/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8') return [200, verificationDetail()];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8/metrics') return [200, verificationMetrics()];
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') return [200, { ok: true }];
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/502/state') {
      // 第二条的 verified 提交失败；服务端此时已把第一条记为 verified。
      if (req.body?.status === 'verified') return [503, { error: '写库超时' }];
      return [200, { ok: true }];
    }
    if (req.method === 'GET' && req.url === '/api/ctf/skill-proposals?batch_id=7') {
      return [200, { items: [{ id: 501, status: 'verified' }, { id: 502, status: 'applied' }] }];
    }
    return [404, { error: 'not found' }];
  });
  try {
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    assert.equal(result.exitCode, 3);
    // 502 那条 verified 被 stub 拒绝，但它仍是脚本真实发出过的请求。
    const stateOf = (id) => stub.requests
      .filter((r) => r.url === `/api/ctf/skill-proposals/${id}/state`).map((r) => r.body);
    assert.deepEqual(stateOf(501), [
      { status: 'applied' },
      { status: 'verified', verification_batch_id: 8 },
    ]);
    assert.deepEqual(stateOf(502), [
      { status: 'applied' },
      { status: 'verified', verification_batch_id: 8 },
      { status: 'reverted', reason: 'verified_partial_failure', verification_batch_id: 8 },
    ]);
    // 已 verified 的 ctf-web 保持补丁：文件与 DB 一致，才可能人工挽救。
    assert.notEqual(sha256File(layout.file), webBefore);
    assert.match(await fs.readFile(layout.file, 'utf8'), /上传目录先确认可执行/);
    // 仍是 applied 的 ctf-pwn 还原到本轮开始前的字节。
    assert.equal(sha256File(pwnFile), pwnBefore);
    assert.deepEqual(result.manual, [{ id: 501, skill: 'ctf-web', status: 'verified' }]);
    assert.match(errors.join('\n'), /需人工处置：提案 #501（ctf-web）/);
  } finally {
    await stub.close();
  }
});

test('auto-retro 只处理 proposed：重跑拿到 verified 提案时零追加、退出 2', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const before = sha256File(layout.file);
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [{ ...proposal(501, 'ctf-web', HQ_PATCH), status: 'verified' }], rejected: [] }];
    }
    return [404, { error: 'not found' }];
  });
  try {
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    assert.equal(result.exitCode, 2);
    assert.equal(sha256File(layout.file), before);
    assert.equal(stateBodies(stub).length, 0);
    assert.equal(stub.requests.filter((r) => r.url === '/api/ctf/evaluations').length, 0);
    await assert.rejects(fs.access(layout.backupsRoot), /ENOENT/);
    assert.match(errors.join('\n'), /提案状态为 verified/);
  } finally {
    await stub.close();
  }
});

// 回滚分支补测的公共 stub：retro 通过、应用成功、验证批次 8 的响应可逐项替换（替换值为 [status, payload]）。
function retroRoutes({
  verifyDetail: verifyDetailReply = () => [200, verificationDetail()],
  verifyMetrics: verifyMetricsReply = () => [200, verificationMetrics()],
  proposalState = () => [200, { ok: true }],
} = {}) {
  return (req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', HQ_PATCH)], rejected: [] }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') return [200, { batch_id: 8 }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/8/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8') return verifyDetailReply();
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8/metrics') return verifyMetricsReply();
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') return proposalState(req);
    return [404, { error: 'not found' }];
  };
}

async function runRollbackCase(t, routes, { extra = [], detail = CAND_DETAIL, metrics = CAND_METRICS, holdout = [101] } = {}) {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  const before = sha256File(layout.file);
  const stub = await startStub(routes);
  const errors = [];
  try {
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout, extra), {
      token: 'tok', batchId: 7, detail, metrics, holdoutTaskIds: holdout,
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    return { result, errors, stub, layout, before };
  } finally {
    await stub.close();
  }
}

test('auto-retro 验证集为空时回滚已应用条目并退出 3', async (t) => {
  const { result, stub, layout, before } = await runRollbackCase(t, retroRoutes(), {
    detail: null,
    metrics: metricsWith([{ item_id: 1, source_task_id: 101, status: 'passed' }]),
    holdout: [],
  });
  assert.equal(result.exitCode, 3);
  assert.equal(sha256File(layout.file), before);
  const bodies = stateBodies(stub);
  assert.deepEqual(bodies[0], { status: 'applied' });
  assert.equal(bodies[1].status, 'reverted');
  assert.match(bodies[1].reason, /verification_setup_failed/);
  assert.equal(bodies[1].verification_batch_id, undefined);
  assert.equal(stub.requests.filter((r) => r.url === '/api/ctf/evaluations').length, 0);
});

test('auto-retro 验证批次轮询超时回滚并退出 3', async (t) => {
  const { result, stub, layout, before } = await runRollbackCase(t, retroRoutes({
    verifyDetail: () => [200, verificationDetail('running')],
  }), { extra: ['--timeout-minutes', '0.01'] });
  assert.equal(result.exitCode, 3);
  assert.equal(sha256File(layout.file), before);
  const bodies = stateBodies(stub);
  assert.equal(bodies[1].status, 'reverted');
  assert.equal(bodies[1].verification_batch_id, 8);
  assert.match(bodies[1].reason, /verification_setup_failed/);
});

test('auto-retro 验证批次指标获取失败回滚并退出 3', async (t) => {
  const { result, stub, layout, before } = await runRollbackCase(t, retroRoutes({
    verifyMetrics: () => [500, { error: 'metrics boom' }],
  }));
  assert.equal(result.exitCode, 3);
  assert.equal(sha256File(layout.file), before);
  const bodies = stateBodies(stub);
  assert.equal(bodies[1].status, 'reverted');
  assert.equal(bodies[1].verification_batch_id, 8);
  assert.match(bodies[1].reason, /verification_setup_failed/);
});

test('auto-retro 验证批次非 completed 回滚并退出 3', async (t) => {
  const { result, stub, layout, before } = await runRollbackCase(t, retroRoutes({
    verifyDetail: () => [200, verificationDetail('canceled')],
  }));
  assert.equal(result.exitCode, 3);
  assert.equal(sha256File(layout.file), before);
  const bodies = stateBodies(stub);
  assert.equal(bodies[1].status, 'reverted');
  assert.equal(bodies[1].verification_batch_id, 8);
  assert.match(bodies[1].reason, /canceled/);
});

// 同一 holdout 在验证批次出现两行（一行未通过、一行通过）时，按行数比和按 id 折叠都能得出
// 「没回归、失败题转绿」；必须拒绝，否则任选一行就能绕过回滚条件。
test('auto-retro 验证批次 holdout 有重复题项记录时回滚并退出 3', async (t) => {
  const { result, errors, stub, layout, before } = await runRollbackCase(t, retroRoutes({
    verifyMetrics: () => [200, {
      ...metricsWith([
        { item_id: 21, source_task_id: 102, name: 'web-b', status: 'passed' },
        { item_id: 22, source_task_id: 101, name: 'holdout-a', status: 'failed' },
        { item_id: 23, source_task_id: 101, name: 'holdout-a', status: 'passed' },
      ]),
      batch_id: 8,
    }],
  }));
  assert.equal(result.exitCode, 3);
  assert.equal(result.keep, false);
  assert.equal(sha256File(layout.file), before);
  const bodies = stateBodies(stub);
  assert.deepEqual(bodies[0], { status: 'applied' });
  assert.equal(bodies[1].status, 'reverted');
  assert.equal(bodies[1].verification_batch_id, 8);
  assert.match(bodies[1].reason, /101 有 2 条题项记录/);
  assert.match(errors.join('\n'), /回滚 1\/1 条技能补丁/);
});

// 还原失败必须 fail closed：文件没回到原样就不能把提案标成 reverted，否则 DB 说
// 「已还原」而磁盘仍是补丁。这里让 502 的备份在标记 applied 后消失，还原必然失败。
test('auto-retro 文件还原失败的条目保持 applied 并计入 restore_failed', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  await fs.mkdir(path.join(layout.skillRoot, 'ctf-pwn'), { recursive: true });
  await fs.writeFile(path.join(layout.skillRoot, 'ctf-pwn', 'SKILL.md'), '# CTF Pwn\n');
  const pwnFile = path.join(layout.skillRoot, 'ctf-pwn', 'SKILL.md');
  const webBefore = sha256File(layout.file);
  const pwnBefore = sha256File(pwnFile);

  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', HQ_PATCH), proposal(502, 'ctf-pwn', PWN_PATCH)], rejected: [] }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') return [200, { batch_id: 8 }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/8/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8') {
      return [200, verificationDetail('completed', ['passed', 'error'])];
    }
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8/metrics') return [200, verificationMetrics()];
    if (req.url === '/api/ctf/skill-proposals/502/state') {
      if (req.body?.status === 'applied') {
        for (const stamp of fsSync.readdirSync(layout.backupsRoot)) {
          fsSync.rmSync(path.join(layout.backupsRoot, stamp, 'ctf-pwn'), { recursive: true, force: true });
        }
      }
      return [200, { ok: true }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') return [200, { ok: true }];
    return [404, { error: 'not found' }];
  });
  try {
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    assert.equal(result.exitCode, 3);
    const stateOf = (id) => stub.requests
      .filter((r) => r.url === `/api/ctf/skill-proposals/${id}/state`).map((r) => r.body);
    assert.deepEqual(stateOf(501).map((b) => b.status), ['applied', 'reverted']);
    assert.deepEqual(stateOf(502).map((b) => b.status), ['applied']);
    assert.deepEqual(result.reverted, [501]);
    assert.deepEqual(result.restoreFailed, [502]);
    // 501 的补丁已还原；502 的补丁还在磁盘上，因此 DB 停在 applied 才是真相。
    assert.equal(sha256File(layout.file), webBefore);
    assert.notEqual(sha256File(pwnFile), pwnBefore);
    assert.match(await fs.readFile(pwnFile, 'utf8'), /先看 canary/);
    assert.match(errors.join('\n'), /回滚 ctf-pwn 失败/);
    assert.match(errors.join('\n'), /需人工处置：提案 #502（ctf-pwn）文件还原失败/);
  } finally {
    await stub.close();
  }
});

// waitTerminal 的请求也会失败（503 等），不能让它把异常抛出编排之外：
// 抛出时文件里已应用补丁、DB 是 applied，却没有任何回滚。
test('auto-retro 验证批次详情请求失败时回滚并退出 3', async (t) => {
  const { result, errors, stub, layout, before } = await runRollbackCase(t, retroRoutes({
    verifyDetail: () => [503, { error: '详情服务不可用' }],
  }));
  assert.equal(result.exitCode, 3);
  assert.equal(sha256File(layout.file), before);
  const bodies = stateBodies(stub);
  assert.deepEqual(bodies[0], { status: 'applied' });
  assert.equal(bodies[1].status, 'reverted');
  assert.equal(bodies[1].verification_batch_id, 8);
  assert.match(bodies[1].reason, /verification_setup_failed/);
  assert.match(errors.join('\n'), /详情服务不可用/);
  // 503 与普通失败必须在审计里可区分，且不得夹带服务端正文。
  assert.equal(result.audit.decision, 'revert');
  assert.deepEqual(result.audit.failure, { code: 'http_503', http_status: 503 });
  assert.deepEqual(result.audit.reason_codes, ['verification_wait_failed']);
  assert.deepEqual(result.audit.proposals, [
    { id: 501, skill: 'ctf-web', disposition: 'reverted', ledger_status: 'reverted', bytes_left_in_place: false, reason_codes: [] },
  ]);
  assert.ok(!JSON.stringify(result.audit).includes('详情服务不可用'));
  assert.equal(result.audit.verification_batch_id, 8);
});

// 同文件的两条提案共用一个备份：第一条已 verified、第二条 verified 提交失败时，
// 按文件还原会把已 verified 的补丁一起抹掉。整组留给人工，独立的文件组照常回滚。
test('auto-retro 同文件部分 verified 时整组保留，独立文件组仍走回滚', async (t) => {
  const layout = await skillLayout();
  t.after(() => fs.rm(layout.base, { recursive: true, force: true }));
  await fs.mkdir(path.join(layout.skillRoot, 'ctf-pwn'), { recursive: true });
  await fs.writeFile(path.join(layout.skillRoot, 'ctf-pwn', 'SKILL.md'), '# CTF Pwn\n');
  const pwnFile = path.join(layout.skillRoot, 'ctf-pwn', 'SKILL.md');
  const webPatchA = '## 记录一\n- 先列目录。\n';
  const webPatchB = '## 记录二\n- 再看备份文件。\n';

  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, {
        proposals: [
          proposal(501, 'ctf-web', webPatchA),
          proposal(502, 'ctf-web', webPatchB),
          proposal(503, 'ctf-pwn', PWN_PATCH),
        ],
        rejected: [],
      }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') return [200, { batch_id: 8 }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/8/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8') return [200, verificationDetail()];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8/metrics') return [200, verificationMetrics()];
    if (req.url === '/api/ctf/skill-proposals/503/state') {
      // 502 之后没人再提交 verified，503 停在 applied；这里让它的备份消失，还原必然失败。
      if (req.body?.status === 'applied') {
        for (const stamp of fsSync.readdirSync(layout.backupsRoot)) {
          fsSync.rmSync(path.join(layout.backupsRoot, stamp, 'ctf-pwn'), { recursive: true, force: true });
        }
      }
      return [200, { ok: true }];
    }
    if (req.url === '/api/ctf/skill-proposals/502/state' && req.body?.status === 'verified') {
      return [503, { error: '写库超时' }];
    }
    if (req.method === 'POST' && req.url.startsWith('/api/ctf/skill-proposals/')) return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/skill-proposals?batch_id=7') {
      return [200, {
        items: [
          { id: 501, status: 'verified' },
          { id: 502, status: 'applied' },
          { id: 503, status: 'applied' },
        ],
      }];
    }
    return [404, { error: 'not found' }];
  });
  try {
    const errors = [];
    const result = await runAutoRetro(retroOpts(stub.baseUrl, layout), {
      token: 'tok', batchId: 7, detail: CAND_DETAIL, metrics: CAND_METRICS, holdoutTaskIds: [101],
      pollIntervalMs: 5, log: () => {}, error: (m) => errors.push(m),
    });
    const stateOf = (id) => stub.requests
      .filter((r) => r.url === `/api/ctf/skill-proposals/${id}/state`).map((r) => r.body);
    assert.equal(result.exitCode, 3);
    assert.deepEqual(stateOf(501).map((b) => b.status), ['applied', 'verified']);
    // 502 的 verified 提交失败，但文件组里有已 verified 的 501：不还原、也不改成 reverted。
    assert.deepEqual(stateOf(502).map((b) => b.status), ['applied', 'verified']);
    // 独立的 ctf-pwn 走到还原，备份已丢失：保持 applied，状态没被伪造成 reverted。
    assert.deepEqual(stateOf(503).map((b) => b.status), ['applied']);
    assert.deepEqual(result.reverted, []);
    assert.deepEqual(result.restoreFailed, [503]);
    assert.deepEqual(result.manual, [
      { id: 501, skill: 'ctf-web', status: 'verified' },
      { id: 502, skill: 'ctf-web', status: 'applied' },
    ]);
    const webText = await fs.readFile(layout.file, 'utf8');
    assert.match(webText, /先列目录/);
    assert.match(webText, /再看备份文件/);
    // 还原失败的 ctf-pwn 文件保留本轮补丁，与 DB 的 applied 一致。
    assert.match(await fs.readFile(pwnFile, 'utf8'), /先看 canary/);
    assert.match(errors.join('\n'), /需人工处置：提案 #501（ctf-web）/);
    assert.match(errors.join('\n'), /需人工处置：提案 #502（ctf-web）/);
  } finally {
    await stub.close();
  }
});

// ---------- 报告审计段（复盘后重写 report.json / report.md） ----------

function benchOpts(baseUrl, corpus, out, extra = []) {
  return parseArgs([
    'run', '--base-url', baseUrl, '--username', 'alice', '--corpus', corpus,
    '--connection-id', '3', '--attempt-timeout-seconds', '900', '--batch-seconds', '5400',
    '--timeout-minutes', '1', '--out', out,
    ...extra,
  ]);
}

// 报告先于 retro 落盘、之后从不更新：读报告的人看不到验证批次、提案处置与回滚原因。
// 这里让验证批次的详情请求 503，报告必须写出「503 而不是笼统失败」，且回滚到原字节。
test('runBench 复盘回滚后重写报告：503 失败分类与 reverted 处置落盘', async (t) => {
  const layout = await skillLayout();
  const dir = await tempDir();
  t.after(() => {
    fs.rm(layout.base, { recursive: true, force: true });
    fs.rm(dir, { recursive: true, force: true });
  });
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: true }, { task_id: 102, holdout: false }]);
  const before = sha256File(layout.file);
  const out = path.join(layout.base, 'report');
  let creates = 0;
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/auth/login') return [200, { token: 'tok' }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') {
      creates++;
      return [200, { batch_id: creates === 1 ? 7 : 8, status: 'pending' }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7') return [200, CAND_DETAIL];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7/metrics') return [200, CAND_METRICS];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', HQ_PATCH)], rejected: [] }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/8/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8') return [503, { error: '详情服务不可用' }];
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') return [200, { ok: true }];
    return [404, { error: 'not found' }];
  });
  try {
    const opts = benchOpts(stub.baseUrl, corpus, out, ['--auto-retro', '--skill-root', layout.skillRoot, '--backups-root', layout.backupsRoot]);
    const result = await runBench(opts, { password: 'pw', pollIntervalMs: 5, log: () => {}, error: () => {} });
    assert.equal(result.exitCode, 3);
    assert.equal(sha256File(layout.file), before);

    const raw = await fs.readFile(path.join(out, 'report.json'), 'utf8');
    const report = JSON.parse(raw);
    assert.equal(report.batch.status, 'completed');
    assert.equal(report.audit.candidate_batch_id, 7);
    assert.equal(report.audit.verification_batch_id, 8);
    assert.equal(report.audit.decision, 'revert');
    assert.equal(report.audit.exit_code, 3);
    assert.deepEqual(report.audit.reason_codes, ['verification_wait_failed']);
    assert.deepEqual(report.audit.failure, { code: 'http_503', http_status: 503 });
    assert.deepEqual(report.audit.proposals, [
      { id: 501, skill: 'ctf-web', disposition: 'reverted', ledger_status: 'reverted', bytes_left_in_place: false, reason_codes: [] },
    ]);
    // 服务端正文不进报告。
    assert.ok(!raw.includes('详情服务不可用'));

    const md = await fs.readFile(path.join(out, 'report.md'), 'utf8');
    assert.match(md, /## 复盘审计/);
    assert.match(md, /- 候选批次: 7；验证批次: 8/);
    assert.match(md, /- 结论: revert（退出码 3）/);
    assert.match(md, /- 原因码: verification_wait_failed/);
    assert.match(md, /- 失败分类: http_503（HTTP 503）/);
    assert.match(md, /\| #501 \| ctf-web \| reverted \| reverted \| 已还原 \| — \|/);
    assert.match(md, /- ctf-web: rolled_back（提案 #501）/);
    assert.ok(!md.includes('详情服务不可用'));
    assert.ok(!md.includes('上传目录先确认可执行'));
  } finally {
    await stub.close();
  }
});

// 同文件组里一条已 verified、另一条 verified 提交失败：整组字节必须留在原处，
// 报告要能读出「manual_review + 账本状态 + 字节仍在」以及组未回滚，而不是笼统的「失败」。
test('runBench 复盘同文件组部分状态：报告标注 manual_review 与整组保留', async (t) => {
  const layout = await skillLayout();
  const dir = await tempDir();
  t.after(() => {
    fs.rm(layout.base, { recursive: true, force: true });
    fs.rm(dir, { recursive: true, force: true });
  });
  const corpus = await writeCorpus(dir, [{ task_id: 101, holdout: true }, { task_id: 102, holdout: false }]);
  const out = path.join(layout.base, 'report');
  const webPatchA = '## 记录一\n- 先列目录。\n';
  const webPatchB = '## 记录二\n- 再看备份文件。\n';
  let creates = 0;
  const stub = await startStub((req) => {
    if (req.method === 'POST' && req.url === '/api/auth/login') return [200, { token: 'tok' }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') {
      creates++;
      return [200, { batch_id: creates === 1 ? 7 : 8, status: 'pending' }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7') return [200, CAND_DETAIL];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/7/metrics') return [200, CAND_METRICS];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', webPatchA), proposal(502, 'ctf-web', webPatchB)], rejected: [] }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/8/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8') return [200, verificationDetail()];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8/metrics') return [200, verificationMetrics()];
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') return [200, { ok: true }];
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/502/state') {
      if (req.body?.status === 'verified') return [503, { error: '写库超时' }];
      return [200, { ok: true }];
    }
    if (req.method === 'GET' && req.url === '/api/ctf/skill-proposals?batch_id=7') {
      return [200, { items: [{ id: 501, status: 'verified' }, { id: 502, status: 'applied' }] }];
    }
    return [404, { error: 'not found' }];
  });
  try {
    const opts = benchOpts(stub.baseUrl, corpus, out, ['--auto-retro', '--skill-root', layout.skillRoot, '--backups-root', layout.backupsRoot]);
    const result = await runBench(opts, { password: 'pw', pollIntervalMs: 5, log: () => {}, error: () => {} });
    assert.equal(result.exitCode, 3);

    const raw = await fs.readFile(path.join(out, 'report.json'), 'utf8');
    const report = JSON.parse(raw);
    assert.equal(report.audit.verification_batch_id, 8);
    assert.equal(report.audit.decision, 'manual_review');
    assert.deepEqual(report.audit.reason_codes, ['verified_partial_failure']);
    assert.deepEqual(report.audit.failure, { code: 'http_503', http_status: 503 });
    assert.deepEqual(report.audit.proposals.map((p) => [p.id, p.disposition, p.ledger_status, p.bytes_left_in_place]), [
      [501, 'manual_review', 'verified', true],
      [502, 'manual_review', 'applied', true],
    ]);
    for (const record of report.audit.proposals) {
      assert.ok(record.reason_codes.includes('same_file_group_preserved'));
    }
    assert.deepEqual(report.audit.groups, [
      { skill: 'ctf-web', proposal_ids: [501, 502], state: 'preserved_partial', bytes_left_in_place: true },
    ]);
    assert.ok(!raw.includes('写库超时'));

    const md = await fs.readFile(path.join(out, 'report.md'), 'utf8');
    assert.match(md, /- 结论: manual_review（退出码 3）/);
    assert.match(md, /同文件分组/);
    assert.match(md, /- ctf-web: preserved_partial（提案 #501、#502；补丁字节保留）/);
    // 只给 reason code 不够：报告要给出可执行的人工处置与保留原因。
    assert.match(md, /人工处置（同文件组保留）:/);
    assert.match(md, /- 保留原因: 同文件组内已有 verified 成员/);
    assert.match(md, /重新读取候选批次 7 的提案账本/);
    assert.match(md, /skills\/ctf-web\/SKILL\.md 与本轮备份逐行对比/);
    assert.match(md, /applied 与状态 unknown 的条目单独判定/);
    assert.match(md, /verified→reverted 不合法/);
    // 补丁原文不进报告。
    assert.ok(!md.includes('先列目录'));
    assert.ok(!raw.includes('再看备份文件'));
  } finally {
    await stub.close();
  }
});

// 文件还原成功、POST reverted 失败时文件与账本分叉：这种条目不能算 reverted，
// 必须在报告里单独成一种处置；POST 失败不代表没写进去，账本状态只能记 unknown 并提示复查。
test('auto-retro 文件已还原但状态回写失败时报告区分文件与账本', async (t) => {
  const { result, errors, layout, before } = await runRollbackCase(t, retroRoutes({
    verifyDetail: () => [200, verificationDetail('completed', ['passed', 'error'])],
    proposalState: (req) => (req.body?.status === 'reverted' ? [500, { error: '写库失败' }] : [200, { ok: true }]),
  }));
  assert.equal(result.exitCode, 3);
  assert.equal(sha256File(layout.file), before);
  assert.deepEqual(result.audit.proposals, [
    { id: 501, skill: 'ctf-web', disposition: 'restored_ledger_unsynced', ledger_status: 'unknown', bytes_left_in_place: false, reason_codes: ['ledger_update_failed'] },
  ]);
  assert.deepEqual(result.audit.reason_codes, ['verification_rejected', 'ledger_update_failed']);
  const logs = errors.join('\n');
  assert.match(logs, /文件已还原，但标记 reverted 的请求失败/);
  assert.match(logs, /账本状态未知（请求可能已生效），请先查询提案状态/);
  assert.ok(!logs.includes('账本仍是 applied'));
  const md = renderMarkdown({ ...buildReport(CAND_DETAIL, CAND_METRICS), audit: result.audit }, null);
  assert.match(md, /\| #501 \| ctf-web \| restored_ledger_unsynced \| unknown \| 已还原 \| ledger_update_failed \|/);
  assert.match(md, /- ctf-web: ledger_unsynced（提案 #501）/);
  assert.match(md, /restored_ledger_unsynced 表示文件已按备份还原，但标记 reverted 的请求失败，账本状态未知（请求可能已生效）/);
});

// 报告里的技能名要进 Markdown 表格：单段目录名不够，换行与竖线同样会改写报告结构。
test('auto-retro 审计段拒收非受限技能名（换行与表格标记不落报告）', async (t) => {
  const { result } = await runRollbackCase(t, (req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web\n| 伪造行 | 注入 |', HQ_PATCH)], rejected: [] }];
    }
    return [404, { error: 'not found' }];
  });
  assert.equal(result.exitCode, 2);
  assert.deepEqual(result.audit.proposals, [
    { id: 501, skill: null, disposition: 'not_applied', ledger_status: null, bytes_left_in_place: false, reason_codes: ['host_review_rejected'] },
  ]);
  assert.deepEqual(result.audit.groups, []);
  const md = renderMarkdown({ ...buildReport(CAND_DETAIL, CAND_METRICS), audit: result.audit }, null);
  assert.ok(!md.includes('伪造行'));
  assert.ok(!md.includes('注入'));
  // 从未应用过的提案不能标成「已还原」。
  assert.match(md, /\| #501 \| — \| not_applied \| — \| 未写入 \| host_review_rejected \|/);
});

// 同文件组处置说明只对应这条 reason code：还原失败的 manual_review 不应套用。
test('renderMarkdown：restore_failed 的 manual_review 不套用同文件组处置说明', () => {
  const md = renderMarkdown({
    ...buildReport(CAND_DETAIL, CAND_METRICS),
    audit: {
      candidate_batch_id: 7, verification_batch_id: 8, decision: 'manual_review', exit_code: 3,
      reason_codes: ['verification_rejected', 'restore_failed'], reasons: [], failure: null, truncated: false,
      proposals: [{
        id: 501, skill: 'ctf-web', disposition: 'manual_review', ledger_status: 'applied',
        bytes_left_in_place: true, reason_codes: ['restore_failed'],
      }],
      groups: [{ skill: 'ctf-web', proposal_ids: [501], state: 'preserved_partial', bytes_left_in_place: true }],
    },
  }, null);
  assert.match(md, /\| #501 \| ctf-web \| manual_review \| applied \| 保留 \| restore_failed \|/);
  assert.ok(!md.includes('人工处置（同文件组保留）'));
});
