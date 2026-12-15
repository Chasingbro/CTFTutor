import assert from 'node:assert/strict';
import test from 'node:test';
import { inspectReport, compareReports, sampleEvidence, agreement, reviewExport, factors, experiment } from '../web/src/lib/evaluation-review.mjs';
import { buildReport, renderMarkdown } from './eval-bench.mjs';
import { observation } from './eval-observation.mjs';

const hash = n => n.toString(16).padStart(64, '0');

function fixture(id = 2) {
  const batch = { id, status: 'completed', strategy: 'planner_worker', title: 'omit-this',
    started_at: '2026-12-14T00:00:00Z', ended_at: '2026-12-14T00:00:10Z' };
  const items = Array.from({length: 6}, (_,i) => ({ id: i+1, source_task_id: 100+i, name:'omit-this',
    snapshot_sha256:hash(30+i), status:i === 5 ? 'failed' : 'passed' }));
  const detail = { batch, items, attempts: items.map(i => ({id:i.id,status:i.status,terminal_reason:'omit-this'})) };
  const metrics = { batch_id:id, token_status:'ledger', totals:{wall_ms:20000,passed:5,items:6},
    calls:{ total:8,measured:7,samples:6 }, items:items.map(i => ({...i,item_id:i.id,attempts:1})) };
  const report = buildReport(detail, metrics);
  report.corpus = { task_ids:items.map(i => i.source_task_id) };
  report.observation = observation(detail, metrics, report.corpus.task_ids);
  report.manifest = { schema:1, batch_id:id, split_sha256:hash(1000), settings_sha256:hash(40),
    client_checkout:{commit:'omit-this',dirty:false}, missing:[], groups:{regression:[],unknown:[],independent:[]},
    declared_sha256:Object.fromEntries(factors.map(k => [k,hash(k === 'model' ? id : 50)])),
    experiment: {variable:'model',primary:'elapsed_ms',controls:['dataset','rules'],baseline:1, extra:'omit-this'} };
  return report;
}

function sheet() {
  return {batch_id:2, records:Array.from({length:5}, (_,i) => ({
    item_id:i+1, report_sha256:hash(500+i), evidence_id:i+10, evidence:'omit-this',
    judge:{fact:'yes', citation:'no', cause:'unknown', explanation:'omit-this'}
  }))};
}

test('合成事件 → 旧报告渲染器 → JSON 回读 → 核对与脱敏导出', () => {
  const report = fixture();
  const md = renderMarkdown(report);
  assert.match(md,/自变量 模型/);
  assert.match(md,/10.0s · 累计题时 20.0s/);
  const summary = inspectReport(JSON.parse(JSON.stringify(report)));
  assert.equal(summary.covered,6);
  assert.equal(summary.elapsed,10000);
  assert.equal(summary.blocked,false);
  assert.equal(summary.checks.find(c=>c.name==='调用用量').level,'提醒');
  assert.ok(!JSON.stringify(reviewExport(summary,null,null)).includes('omit-this'));
});

test('数据关联阻塞，缺版本仅提示，平台零分仍然保留', () => {
  const report = fixture();
  report.batch.runtime_kind = 'arena';
  report.metrics.arena = {score:0};
  delete report.manifest;
  assert.equal(inspectReport(report).score,0);
  assert.equal(inspectReport(report).blocked,false);
  delete report.metrics.arena;
  assert.equal(inspectReport(report).score,null);
  for (const alter of [
    r=>r.metrics.batch_id++,
    r=>r.items[1].item_id=1,
    r=>r.metrics.calls.measured=90,
  ]) {
    const bad = fixture();
    alter(bad);
    assert.throws(()=>reviewExport(inspectReport(bad),null,null));
  }
  assert.throws(()=>experiment({variable:'model',primary:'score',controls:['model']}));
});

test('唯一配对、单变量和同口径同时满足后才给差值', () => {
  const base = inspectReport(fixture(1));
  const report = fixture();
  report.items.reverse();
  report.batch.ended_at = '2026-12-14T00:00:12Z';
  const good = compareReports(base,inspectReport(report));
  assert.equal(good.paired,6);
  assert.equal(good.elapsedDelta,2000);
  for (const alter of [
    r=>r.items[0].source_task_id=101,
    r=>r.items[0].snapshot_sha256=hash(800),
    r=>r.items[0].source_task_id=null,
    r=>r.manifest.declared_sha256.rules=hash(999),
    r=>r.batch.status='interrupted',
    r=>r.manifest.experiment.baseline=7,
    r=>r.metrics.items.pop(),
  ]) {
    const bad = fixture();
    alter(bad);
    assert.equal(compareReports(base,inspectReport(bad)).elapsedDelta,null);
  }
});

test('抽检顺序稳定、分层限额、缺证计数、盲评和零分母', () => {
  const view = inspectReport(fixture());
  const evidence = sheet();
  const selected = sampleEvidence(view,evidence);
  assert.equal(selected.samples.length,3);
  assert.equal(selected.groups.find(g=>g.status==='failed').missing,1);
  evidence.records.reverse();
  assert.deepEqual(sampleEvidence(view,evidence),selected);
  const sample = selected.samples[0];
  const answers = Object.fromEntries(['fact','citation','cause'].map(k=>[sample.key+'/'+k,'yes']));
  const stats = agreement([sample],answers);
  assert.equal(stats.rate,0.5);
  assert.equal(stats.unknown,1);
  assert.equal(agreement([sample],{}).rate,null);
  assert.equal(agreement([sample],{}).pending,3);
  assert.ok(!JSON.stringify(reviewExport(view,null,stats)).includes('omit-this'));
  evidence.records.push(evidence.records[0]);
  assert.throws(()=>sampleEvidence(view,evidence));
  assert.throws(()=>sampleEvidence(view,{batch_id:1,records:[]}));
});
