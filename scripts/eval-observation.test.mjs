import test from 'node:test';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import assert from 'node:assert/strict';
import { mkdtemp, writeFile, rm } from 'node:fs/promises';
import path from 'node:path';
import os from 'node:os';
import { freezeInputs, observation } from './eval-observation.mjs';
import { renderMarkdown } from './eval-bench.mjs';

test('平台零分和缺报告、无账本、空账本、实测零、部分记录分别显示', () => {
  const arena = { runtime_kind: 'arena', strategy: 'direct_cli' };
  assert.equal(observation({}, arena).platform_report, 'missing');
  const score = observation({}, { ...arena, arena: { score: 0, total: 2 } });
  assert.equal(score.platform_report, 'available');
  assert.equal(score.usage, 'platform');
  assert.equal(observation({}, null).usage, 'missing_metrics');
  assert.equal(observation({}, { strategy: 'direct_cli' }).usage, 'direct_cli');
  assert.equal(observation({}, { token_status: 'ledger' }).usage, 'unknown');
  const metrics = { token_status: 'ledger', calls: { measured: 0, total: 0 }, totals: { input_tokens: 0, output_tokens: 0 } };
  assert.equal(observation({}, metrics).usage, 'missing_usage');
  assert.doesNotMatch(renderMarkdown({ metrics }), /0 \/ 0/);
  metrics.calls = { measured: 1, total: 1, peak_input: 0, text: 'omit' };
  const obs = observation({}, metrics);
  assert.equal(obs.usage, 'measured');
  assert.equal(obs.calls.peak_input, 0);
  assert.equal(obs.calls.text, undefined);
  assert.match(renderMarkdown({ metrics }), /输出）: 0 \/ 0/);
  metrics.calls.total++;
  assert.equal(observation({}, metrics).usage, 'partial');
});

test('并发时长、题项、会话及冲突尝试按各自分母计算', () => {
  const detail = {
    batch: { started_at: '2026-12-14T00:00:00Z', ended_at: '2026-12-14T00:00:10Z' },
    items: [{ id: 11, source_task_id: 1 }, { id: 12, source_task_id: 2 }],
    attempts: [
      { id: 1, session_id: 8, status: 'passed' }, { id: 1, session_id: 8, status: 'passed' },
      { id: 2, session_id: 8, status: 'failed', terminal_reason: 'task_not_settled' },
      { id: 3, status: 'error', terminal_reason: 'model_error' },
      { id: 3, status: 'error', terminal_reason: 'state_error' },
      { id: 4, status: 'timeout', terminal_reason: 'attempt_timeout' },
      { id: 5, status: 'running' }, { id: 6, status: 'canceled' },
      { id: 7, status: 'failed', terminal_reason: 'not a known enum' },
    ],
  };
  const obs = observation(detail, { items: [{ item_id: 11 }], totals: { wall_ms: 20000 } }, [1,2,3]);
  assert.equal(obs.elapsed_ms, 10000);
  assert.equal(obs.cumulative_ms, 20000);
  assert.equal(obs.items.matched, 2);
  assert.equal(obs.items.with_metrics, 1);
  assert.equal(obs.linked_sessions, 1);
  assert.equal(obs.duplicate_attempts, 2);
  assert.deepEqual(obs.attempts, { counts: { passed: 1, F09: 1, F10: 2, F07: 1, canceled: 1 }, pending: 1, terminal: 6 });
  assert.equal(observation({}, null).attempts, null);
});

test('清单只记录摘要，变更技能后旧快照不漂移，留出来源不明不作独立样本', async t => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'eval-evidence-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const skill = path.join(dir, 'SKILL.md');
  await writeFile(skill, 'private fixture text');
  const opts = { skillRoot: dir };
  const corpus = { taskIds: [1,2,3], holdoutTaskIds: [2,3] };
  const first = await freezeInputs(opts, corpus, {});
  assert.deepEqual(first.groups.unknown, [2,3]);
  const artifacts = { skills: first.local_skills_sha256, knowledge: 'a'.repeat(64), dataset: 'b'.repeat(64) };
  const sources = ['skills','knowledge'].map(kind => ({ kind, reviewed: true, sha256: artifacts[kind], task_ids: [2] }));
  opts.evidence = path.join(dir, 'source.json');
  await writeFile(opts.evidence, JSON.stringify({ artifacts, sources, split_sha256: first.split_sha256, extra: 'private fixture text' }));
  const frozen = await freezeInputs(opts, corpus, {});
  assert.deepEqual(frozen.groups, { regression: [1,2], independent: [3], unknown: [] });
  assert.ok(!JSON.stringify(frozen).includes('private fixture text'));
  await writeFile(skill, 'updated');
  const next = await freezeInputs(opts, corpus, {});
  assert.deepEqual(next.groups.unknown, [3]);
  assert.equal(frozen.local_skills_sha256, first.local_skills_sha256);
  assert.notEqual(next.local_skills_sha256, frozen.local_skills_sha256);
});
test('本地 inspect 只输出计数，旧报告的题项以 item_id 对齐', async t => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'eval-inspect-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const file = path.join(dir, 'report.json');
  const cli = fileURLToPath(new URL('./eval-bench.mjs', import.meta.url));
  const inspect = command => JSON.parse(execFileSync(process.execPath, [cli, command, file], { encoding: 'utf8', cwd: dir }));
  await writeFile(file, JSON.stringify({ batch: { strategy: 'direct_cli', title: 'fixture-only' },
    corpus: { task_ids: [1] }, items: [{ item_id: 7, source_task_id: 1, attempts: 1 }],
    metrics: { items: [{ item_id: 7 }], totals: { wall_ms: 'fixture-only' } } }));
  const result = inspect('inspect');
  assert.equal(result.frozen, false);
  assert.equal(result.items.with_metrics, 1);
  assert.equal(result.expected_attempts, 1);
  assert.equal(result.attempts, null);
  assert.ok(!JSON.stringify(result).includes('fixture-only'));
  await writeFile(file, JSON.stringify({ tasks: [{ task_id: 1, holdout: true }] }));
  assert.match(inspect('preview').split_sha256, /^[a-f0-9]{64}$/);
});
