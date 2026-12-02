import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { parseArgs, buildCreateBody, buildReport, decideVerification, readCorpus, runBench } from './eval-bench.mjs';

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
