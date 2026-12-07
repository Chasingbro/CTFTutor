import test from 'node:test';
import assert from 'node:assert/strict';
import { splitHoldout, buildCorpus, chunkIds, parseArgs } from './eval-corpus.mjs';

test('holdout 至少 1 题且不超过一半', () => {
  assert.equal(splitHoldout([1, 2, 3, 4], 0.25).length, 1);
  assert.equal(splitHoldout([1, 2], 0.25).length, 1);
  assert.equal(splitHoldout([1], 0.25).length, 0); // 单题不能既训练又留出
});

test('holdout 按 id 升序确定性选取，与输入顺序无关', () => {
  assert.deepEqual(splitHoldout([4, 2, 1, 3], 0.5), [3, 4]);
  assert.deepEqual(splitHoldout([1, 2, 3, 4], 0.5), [3, 4]);
  assert.equal(splitHoldout([1, 2, 3], 0.5).length, 1); // 不超过一半，训练集至少留 1 题
  assert.deepEqual(splitHoldout([], 0.25), []);
});

test('预检失败题不得进入语料', () => {
  const c = buildCorpus({ taskIds: [1, 2], preflight: [{ task_id: 1, ok: true, reason: '' }, { task_id: 2, ok: false, reason: '无 checkpoint' }], ratio: 0.25 });
  assert.deepEqual(c.tasks.map(t => t.task_id), [1]);
  assert.equal(c.preflight.length, 2);
});

test('预检未覆盖的题同样不进入语料', () => {
  const c = buildCorpus({ taskIds: [1, 2, 3], preflight: [{ task_id: 1, ok: true, reason: '' }], ratio: 0.25 });
  assert.deepEqual(c.tasks.map(t => t.task_id), [1]);
  assert.equal(c.tasks[0].holdout, false);
});

test('buildCorpus 透传 holdout_ratio 与原始 preflight 结论', () => {
  const preflight = [{ task_id: 1, ok: true, reason: '' }, { task_id: 2, ok: false, reason: '无 checkpoint' }];
  const c = buildCorpus({ taskIds: [1, 2], preflight, ratio: 0.5 });
  assert.equal(c.holdout_ratio, 0.5);
  assert.deepEqual(c.preflight, preflight);
  assert.match(c.created_at, /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/);
  assert.deepEqual(c.tasks, [{ task_id: 1, holdout: false }]);
});

test('preflight 分片不超过 50 且保持顺序', () => {
  const ids = Array.from({ length: 120 }, (_, i) => i + 1);
  assert.deepEqual(chunkIds(ids).map(g => g.length), [50, 50, 20]);
  assert.deepEqual(chunkIds([1, 2]).flat(), [1, 2]);
  assert.deepEqual(chunkIds([]), []);
});

test('parseArgs 解析完整 CLI 并应用默认值', () => {
  const opts = parseArgs(['--base-url', 'http://127.0.0.1:8080', '--username', 'alice', '--task-ids', '3,1,2', '--out', 'data/eval/corpus.json']);
  assert.deepEqual(opts, {
    baseUrl: 'http://127.0.0.1:8080',
    username: 'alice',
    passwordEnv: 'CTF_EVAL_PASSWORD',
    taskIds: [3, 1, 2],
    ratio: 0.25,
    out: 'data/eval/corpus.json',
  });
  assert.equal(parseArgs(['--base-url', 'http://127.0.0.1:8080', '--username', 'a', '--task-ids', '1', '--password-env', 'OTHER_PW', '--holdout', '0.5']).passwordEnv, 'OTHER_PW');
  assert.deepEqual(parseArgs(['--base-url', 'http://x', '--username', 'a', '--task-ids', '1,1,2']).taskIds, [1, 2]);
});

test('parseArgs 拒绝缺失或非法参数', () => {
  assert.throws(() => parseArgs(['--username', 'a', '--task-ids', '1']), /--base-url/);
  assert.throws(() => parseArgs(['--base-url', 'http://x', '--task-ids', '1']), /--username/);
  assert.throws(() => parseArgs(['--base-url', 'http://x', '--username', 'a']), /--task-ids/);
  assert.throws(() => parseArgs(['--base-url', 'http://x', '--username', 'a', '--task-ids', '1,a']), /--task-ids/);
  assert.throws(() => parseArgs(['--base-url', 'http://x', '--username', 'a', '--task-ids', '0']), /--task-ids/);
  assert.throws(() => parseArgs(['--base-url', 'http://x', '--username', 'a', '--task-ids', '1', '--holdout', '1.5']), /--holdout/);
  assert.throws(() => parseArgs(['--base-url', 'http://x', '--username', 'a', '--task-ids', '1', '--bogus', 'v']), /--bogus/);
  assert.throws(() => parseArgs(['--base-url', 'http://x', '--username', 'a', '--task-ids', '1', '--out']), /--out/);
});
