import test from 'node:test';
import assert from 'node:assert/strict';
import fsSync from 'node:fs';
import fs from 'node:fs/promises';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import {
  parseArgs, buildCreateBody, buildReport, decideVerification, readCorpus, runBench,
  collectFailedSourceTaskIds, summarizeVerification, stampUtc, runAutoRetro,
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
    base: { holdoutPassed: 2, failedNonHoldout: [3, 4] },
    verification: { status: 'completed', errorOrBlocked: 0, holdoutPassed: 2, newlyPassed: [3] },
    holdoutTaskIds: [1, 2], failedTaskIds: [3, 4],
  });
  assert.deepEqual(r, { keep: true, reasons: [] });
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
    assert.equal(report.batch.status, 'completed');
    assert.equal(report.summary.passed_items, 1);
    assert.equal(report.metrics.token_status, 'unavailable');
    assert.deepEqual(report.items.map((i) => i.item_id), [11, 12]);
    assert.equal(report.items[1].failure_reasons.flag_missing, 1);
    assert.deepEqual(report.corpus.holdout_task_ids, [101]);

    const markdown = await fs.readFile(path.join(out, 'report.md'), 'utf8');
    assert.match(markdown, /# 评测报告/);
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
  assert.deepEqual(summary.base, { holdoutPassed: 1, failedNonHoldout: [102, 103] });
  assert.deepEqual(summary.verification, {
    status: 'completed', errorOrBlocked: 0, holdoutPassed: 1, newlyPassed: [102],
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
} = {}) {
  return (req) => {
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/7/retro') {
      return [200, { proposals: [proposal(501, 'ctf-web', HQ_PATCH)], rejected: [] }];
    }
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations') return [200, { batch_id: 8 }];
    if (req.method === 'POST' && req.url === '/api/ctf/evaluations/8/start') return [200, { ok: true }];
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8') return verifyDetailReply();
    if (req.method === 'GET' && req.url === '/api/ctf/evaluations/8/metrics') return verifyMetricsReply();
    if (req.method === 'POST' && req.url === '/api/ctf/skill-proposals/501/state') return [200, { ok: true }];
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
