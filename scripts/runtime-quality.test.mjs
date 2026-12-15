import assert from "node:assert/strict";
import test from "node:test";
import { buildRuntimeQuality } from "../web/src/lib/runtime-quality.mjs";
import { qualityCheck, qualityRows, roundIntervals, lengthDistribution, qualityDifference } from "../web/src/lib/quality-report.mjs";
import { inspectReport, reviewExport } from "../web/src/lib/evaluation-review.mjs";
import { buildReport, renderMarkdown } from "./eval-bench.mjs";

function sample() {
  const events = [];
  const add=(kind,time,is_error=false)=>events.push({task_id:1,session_id:1,seq:events.length+1,kind,ts:new Date(time).toISOString(),is_error,detail:"OMIT-MARKER"});
  for (const [i,result] of Array.from("0000101111111011").entries()) {
    add("round",i*300000);
    add("thinking",i*300000+300);
    add("result",i*300000+180010,result==="1");
  }
  return events;
}
test("T04 相邻轮次标记到错误结果，非请求时长，也不自动判超时",()=>{
  const events=sample();
  const intervals=roundIntervals(events);
  assert.equal(intervals.length,10);
  assert.ok(intervals.every(ms=>Math.round(ms/1000)===180));
  assert.equal(buildRuntimeQuality(events).classified_errors,null);
  const [round,,result]=events.slice(-3);
  assert.deepEqual(roundIntervals([result,round,{...result,gap_before:true}]),[]);
  assert.deepEqual(roundIntervals([round,{...result,session_id:2}]),[]);
  assert.deepEqual(roundIntervals([round,{...result,ts:"bad"}]),[]);
  assert.deepEqual(roundIntervals([round,result,result]),[180010]);
});
test("T05 离散分位和缺失数量，P10 不按最小值计算",()=>{
  const values=[...Array.from({length:20},(_,i)=>i+1),null,undefined];
  assert.deepEqual(lengthDistribution(values),{n:20,missing:2,p10:2,p50:10,p90:18,max:20});
  assert.equal(lengthDistribution([]).p50,null);
});
test("T13/T16 缺字段与新版本只提醒，错误计数不得导出",()=>{
  assert.equal(qualityCheck(undefined).level,"提醒");
  assert.equal(qualityCheck({version:9}).level,"提醒");
  const a=buildRuntimeQuality(sample(),{coverage:"complete"});
  for (const patch of [{results:{...a.results,total:1}},{classified_errors:11},{message_integrity:{measured:2,total:1}},{scope:"fail"},{conflicts:1}]) {
    const summary=inspectReport({batch:{id:1},items:[{item_id:1}],runtime_quality:{...a,...patch}});
    assert.equal(summary.blocked,true);
    assert.throws(()=>reviewExport(summary,null,null));
  }
  const q=qualityCheck(a).quality;
  assert.equal(qualityDifference(q,q),0);
  assert.equal(qualityDifference(q,{...q,coverage:"partial"}),null);
  assert.equal(qualityDifference(q,{...q,scope:"task"}),null);
  assert.equal(qualityDifference(q,{...q,results:{...q.results,non_error:8}}),null);
});
test("T14/T17 四种输出沿用相同质量口径，成绩和原始对象不变",()=>{
  const raw=buildRuntimeQuality(sample(),{coverage:"complete",scope:"task"});
  raw.extra="OMIT-MARKER";
  raw.limitations.push("OMIT-MARKER");
  const report=buildReport({batch:{id:2},items:[{id:1}],runtime_quality:raw},{arena:{score:0},items:[{item_id:1}]});
  const copy=structuredClone(report);
  const htmlView=inspectReport(report);
  const shared=reviewExport(htmlView,null,null);
  const markdown=renderMarkdown(report);
  assert.deepEqual(report,copy);
  assert.deepEqual(report.runtime_quality,shared.runtime_quality);
  assert.equal(report.metrics.arena.score,0);
  assert.equal(shared.runtime_quality.results.error,10);
  assert.equal(shared.runtime_quality.longest_error_streak,7);
  for(const [name,value] of qualityRows(htmlView.runtime_quality)) assert.ok(markdown.includes(name+" · "+value));
  assert.doesNotMatch(JSON.stringify({report,shared,markdown}),/OMIT-MARKER|NaN|Infinity/);
  const empty=qualityCheck(buildRuntimeQuality([])).quality;
  assert.equal(empty.longest_error_streak,null);
  assert.doesNotMatch(JSON.stringify(qualityRows(empty)),/NaN|Infinity|0%/);
});
test("T18 大样本重复回放统计稳定",()=>{
  const rows=Array.from({length:12000},(_,seq)=>({seq:seq+1,task_id:1,session_id:1,kind:"result",is_error:seq%4===0}));
  const a=buildRuntimeQuality(rows);
  const b=buildRuntimeQuality([...rows,...rows].reverse());
  assert.deepEqual(a.results,b.results);
  assert.equal(b.duplicates,rows.length);
  assert.equal(b.longest_error_streak,1);
});

test("malformed quality must survive report sanitization as a blocking finding",()=>{
  const report=buildReport({batch:{id:2},items:[],runtime_quality:{version:1,scope:"SECRET-CANARY"}},{items:[]});
  assert.equal(qualityCheck(report.runtime_quality).level,"阻塞");
  assert.equal(JSON.stringify(report).includes("SECRET-CANARY"),false);
});

test("scope requires trusted source and ordered timestamps",()=>{
 const q=qualityCheck(buildRuntimeQuality(sample(),{coverage:"complete"})).quality;
 assert.equal(qualityDifference(q,{...q,source:"ledger"}),null);
 assert.equal(qualityCheck({...q,window_start:q.window_end,window_end:q.window_start}).level,"阻塞");
 assert.equal(qualityDifference(q,{...q,window_end:null}),null);
});
