// sidebar-assistant.ts 的独立 Node 测试：帧解析、信封校验、事件归约、工具活动卡、
// 登录墙、来源链、提案提取与默认勾选。
// 沿用仓库模式：createRequire 加载 .ts 实现，类型走无扩展名 type-only import。

import type { RunEventAccumulator, RunTerminalOutcome, SidebarEventEnvelope } from "./sidebar-assistant";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import test from "node:test";

const req = createRequire(import.meta.url);
const mod = req("./sidebar-assistant.ts") as typeof import("./sidebar-assistant");

function envelopeOf(overrides: Partial<SidebarEventEnvelope> = {}): SidebarEventEnvelope {
  return {
    eventId: `e${overrides.seq ?? 1}`,
    seq: overrides.seq ?? 1,
    runId: overrides.runId ?? "run-1",
    type: overrides.type ?? "text",
    payload: overrides.payload ?? { text: "hello" },
  };
}

function frameOf(env: SidebarEventEnvelope): string {
  return `data: ${JSON.stringify(env)}\n\n`;
}

function ingest(acc: RunEventAccumulator, env: SidebarEventEnvelope) {
  return mod.ingestEnvelope(acc, env);
}

// —— 信封校验 ——

test("parseEventEnvelope rejects malformed JSON", () => {
  const result = mod.parseEventEnvelope("{not json");
  assert.equal(result.ok, false);
  if (!result.ok) assert.ok(result.error.length > 0);
});

test("parseEventEnvelope rejects non-object payloads", () => {
  for (const raw of ["[]", "42", '"s"', "null"]) {
    const result = mod.parseEventEnvelope(raw);
    assert.equal(result.ok, false, raw);
  }
});

test("parseEventEnvelope rejects missing or invalid contract fields", () => {
  const missingEventId = mod.parseEventEnvelope('{"seq":1,"runId":"r","type":"text"}');
  assert.equal(missingEventId.ok, false);
  const badSeq = mod.parseEventEnvelope('{"eventId":"e","seq":-1,"runId":"r","type":"text"}');
  assert.equal(badSeq.ok, false);
  const floatSeq = mod.parseEventEnvelope('{"eventId":"e","seq":1.5,"runId":"r","type":"text"}');
  assert.equal(floatSeq.ok, false);
  const missingRunId = mod.parseEventEnvelope('{"eventId":"e","seq":1,"type":"text"}');
  assert.equal(missingRunId.ok, false);
  const unknownType = mod.parseEventEnvelope('{"eventId":"e","seq":1,"runId":"r","type":"surprise"}');
  assert.equal(unknownType.ok, false);
});

test("parseEventEnvelope accepts a valid envelope with arbitrary payload", () => {
  const result = mod.parseEventEnvelope(
    '{"eventId":"e1","seq":0,"runId":"r1","type":"proposal","payload":{"id":"p1"}}',
  );
  assert.equal(result.ok, true);
  if (result.ok) {
    assert.equal(result.event.seq, 0);
    assert.equal(result.event.type, "proposal");
  }
});

// —— SSE 帧解析：分块 UTF-8、CRLF、多行 data、注释、坏帧 ——

test("frame parser handles chunked UTF-8 across push boundaries", () => {
  const parser = mod.createSSEFrameParser();
  const decoder = mod.createSSEDecoder();
  const env = envelopeOf({ payload: { text: "题面描述：flag 在哪" } });
  const frame = frameOf(env);
  const bytes = new TextEncoder().encode(frame);
  // 在多字节字符中间切开（UTF-8 中文 3 字节，第 2 字节后切）。
  const cut = frame.indexOf("flag") + 7;
  assert.ok(cut < bytes.length);
  const part1 = decoder.decode(bytes.slice(0, cut));
  const part2 = decoder.decode(bytes.slice(cut)) + decoder.end();
  const all = [...parser.push(part1), ...parser.push(part2)];
  assert.equal(all.length, 1);
  assert.ok(all[0].ok);
  if (all[0].ok) assert.deepEqual(all[0].event.payload, env.payload);
});

test("frame parser tolerates CRLF line endings", () => {
  const parser = mod.createSSEFrameParser();
  const results = parser.push(`data: ${JSON.stringify(envelopeOf())}\r\n\r\n`);
  assert.equal(results.length, 1);
  assert.ok(results[0].ok);
  if (results[0].ok) assert.equal(results[0].event.seq, 1);
});

test("frame parser joins multi-line data and skips comment heartbeats", () => {
  const parser = mod.createSSEFrameParser();
  const env = envelopeOf();
  const raw = JSON.stringify(env);
  const half = Math.floor(raw.length / 2);
  const frame = `: keep-alive\n\n: ping\ndata: ${raw.slice(0, half)}\ndata: ${raw.slice(half)}\n\n`;
  const results = parser.push(frame);
  assert.equal(results.length, 1);
  assert.ok(results[0].ok);
  if (results[0].ok) assert.deepEqual(results[0].event, env);
});

test("frame parser reports a broken data frame without losing the next good frame", () => {
  const parser = mod.createSSEFrameParser();
  const results = parser.push(`data: {broken\n\ndata: ${JSON.stringify(envelopeOf({ seq: 2 }))}\n\n`);
  assert.equal(results.length, 2);
  assert.equal(results[0].ok, false);
  assert.ok(results[1].ok);
});

test("frame parser flush emits trailing frame without final blank line", () => {
  const parser = mod.createSSEFrameParser();
  assert.deepEqual(parser.push(`data: ${JSON.stringify(envelopeOf())}\n`), []);
  const flushed = parser.flush();
  assert.equal(flushed.length, 1);
  assert.ok(flushed[0].ok);
});

test("frame parser ignores event/id/retry fields and empty dispatches", () => {
  const parser = mod.createSSEFrameParser();
  const frame = `event: text\nid: 42\nretry: 1000\ndata: ${JSON.stringify(envelopeOf())}\n\n\n\n`;
  const results = parser.push(frame);
  assert.equal(results.length, 1);
  assert.ok(results[0].ok);
});

// —— 事件归约：去重、晚到旧 run、终态封口、error 记录 ——

test("accumulator dedupes repeated seq", () => {
  let acc = mod.createRunEventAccumulator("run-1");
  const first = ingest(acc, envelopeOf({ seq: 5 }));
  acc = first.acc;
  assert.equal(first.accepted, true);
  const dup = ingest(acc, envelopeOf({ seq: 5 }));
  assert.equal(dup.accepted, false);
  assert.equal(dup.reason, "duplicate_seq");
  assert.equal(acc.events.length, 1);
});

test("accumulator ignores late events from a previous run and keeps cursor clean", () => {
  let acc = mod.createRunEventAccumulator("run-2");
  const a = ingest(acc, envelopeOf({ seq: 1, runId: "run-2" }));
  acc = a.acc;
  const late = ingest(acc, envelopeOf({ seq: 99, runId: "run-1" }));
  assert.equal(late.accepted, false);
  assert.equal(late.reason, "stale_run");
  // 晚到旧 run 的 seq 不得推进续传游标，否则重连 ?after= 会跳过新 run 的事件。
  assert.equal(acc.lastSeq, 1);
  const b = ingest(acc, envelopeOf({ seq: 2, runId: "run-2" }));
  acc = b.acc;
  assert.equal(b.accepted, true);
});

test("accumulator seals state after run_finished", () => {
  let acc = mod.createRunEventAccumulator("run-1");
  for (const seq of [1, 2]) {
    acc = ingest(acc, envelopeOf({ seq })).acc;
  }
  acc = ingest(acc, envelopeOf({ seq: 3, type: "run_finished", payload: {} })).acc;
  assert.equal(acc.runFinished, true);
  const late = ingest(acc, envelopeOf({ seq: 4 }));
  assert.equal(late.accepted, false);
  assert.equal(late.reason, "after_finished");
});

test("accumulator records first error message and still ingests later events", () => {
  let acc = mod.createRunEventAccumulator("run-1");
  acc = ingest(acc, envelopeOf({ seq: 1, type: "error", payload: { error: "模型调用失败" } })).acc;
  assert.equal(acc.errorMessage, "模型调用失败");
  acc = ingest(acc, envelopeOf({ seq: 2, type: "error", payload: { error: "第二次错误" } })).acc;
  assert.equal(acc.errorMessage, "模型调用失败", "只记第一条 error");
  acc = ingest(acc, envelopeOf({ seq: 3, type: "text", payload: { text: "tail" } })).acc;
  assert.equal(acc.events.length, 3);
});

test("error payload with malformed shape falls back to default message", () => {
  let acc = mod.createRunEventAccumulator("run-1");
  acc = ingest(acc, envelopeOf({ seq: 1, type: "error", payload: { error: 42 } })).acc;
  assert.equal(acc.errorMessage, "运行出错");
});

// —— 载荷提取 ——

test("eventText joins via runTextOf in seq order", () => {
  const events = [
    envelopeOf({ seq: 1, payload: { text: "题目" } }),
    envelopeOf({ seq: 2, payload: { text: "是 web" } }),
    envelopeOf({ seq: 3, payload: { other: 1 } }),
  ];
  assert.equal(mod.runTextOf(events), "题目是 web");
});

test("eventToolInfo reads only whitelisted payload fields", () => {
  // CoT/隐藏思维与未脱敏原始日志字段必须被结构性丢弃。
  const started = mod.eventToolInfo(
    envelopeOf({
      type: "tool_started",
      payload: { tool: "web_fetch", summary: "抓取示例页", reasoning: "secret-chain-of-thought", raw: { a: 1 } },
    }),
  );
  assert.equal(started.tool, "web_fetch");
  assert.equal(started.summary, "抓取示例页");
  assert.equal(started.status, "running");
  assert.equal(started.durationMs, null);
  assert.equal(started.error, "");
  assert.equal(JSON.stringify(started).includes("secret"), false, "非白名单键不得进入卡片数据");

  const malformed = mod.eventToolInfo(envelopeOf({ type: "tool_finished", payload: "nope" }));
  assert.equal(malformed.tool, "工具");
  assert.equal(malformed.summary, "");
  assert.equal(malformed.status, "ok");
  assert.equal(malformed.durationMs, null);
  assert.equal(malformed.error, "");
});

test("reduceToolActivities pairs started/finished and reads status/duration/error", () => {
  const cards = mod.reduceToolActivities([
    envelopeOf({ seq: 1, type: "tool_started", payload: { tool: "web_fetch", summary: "抓取 https://example.com" } }),
    envelopeOf({
      seq: 2,
      type: "tool_finished",
      payload: { tool: "web_fetch", summary: "完成", durationMs: 1250, status: "ok" },
    }),
  ]);
  assert.equal(cards.length, 1);
  assert.equal(cards[0].key, "s1");
  assert.equal(cards[0].tool, "web_fetch");
  assert.equal(cards[0].status, "ok");
  assert.equal(cards[0].summary, "完成", "完成事件的非空摘要覆盖起点摘要");
  assert.equal(cards[0].durationMs, 1250);
  assert.equal(cards[0].startedSeq, 1);
  assert.equal(cards[0].finishedSeq, 2);
  assert.equal(cards[0].error, "");
});

test("reduceToolActivities marks failed and blocked finishes", () => {
  const failed = mod.reduceToolActivities([
    envelopeOf({ seq: 1, type: "tool_started", payload: { tool: "web_fetch" } }),
    envelopeOf({
      seq: 2,
      type: "tool_finished",
      payload: { tool: "web_fetch", error: "HTTP 502 upstream", status: "failed" },
    }),
  ]);
  assert.equal(failed[0].status, "failed");
  assert.equal(failed[0].error, "HTTP 502 upstream");

  // error 文案 + 未声明状态 → 按失败处理。
  const implicitFailed = mod.reduceToolActivities([
    envelopeOf({ seq: 1, type: "tool_started", payload: { tool: "search" } }),
    envelopeOf({ seq: 2, type: "tool_finished", payload: { tool: "search", error: "配额不足" } }),
  ]);
  assert.equal(implicitFailed[0].status, "failed");

  // blocked：沙箱/出站策略拦截。
  const blocked = mod.reduceToolActivities([
    envelopeOf({ seq: 1, type: "tool_started", payload: { tool: "python_run" } }),
    envelopeOf({ seq: 2, type: "tool_finished", payload: { tool: "python_run", status: "blocked" } }),
  ]);
  assert.equal(blocked[0].status, "blocked");

  // 未知状态字符串 fail-closed 回退 ok；state 拼写同样接受。
  const stateAlias = mod.reduceToolActivities([
    envelopeOf({ seq: 1, type: "tool_started", payload: { tool: "t" } }),
    envelopeOf({ seq: 2, type: "tool_finished", payload: { tool: "t", state: "ok" } }),
  ]);
  assert.equal(stateAlias[0].status, "ok");
  const unknownStatus = mod.reduceToolActivities([
    envelopeOf({ seq: 1, type: "tool_started", payload: { tool: "t" } }),
    envelopeOf({ seq: 2, type: "tool_finished", payload: { tool: "t", status: "surprise" } }),
  ]);
  assert.equal(unknownStatus[0].status, "ok");
});

test("reduceToolActivities keeps unfinished starts and standalone finishes", () => {
  // started 没等到 finished（运行被取消/失败）：保持 running，由 UI 标「未完成」。
  const unfinished = mod.reduceToolActivities([
    envelopeOf({ seq: 1, type: "tool_started", payload: { tool: "web_fetch" } }),
  ]);
  assert.equal(unfinished.length, 1);
  assert.equal(unfinished[0].status, "running");
  assert.equal(unfinished[0].finishedSeq, null);

  // 断点续传从 started 之后开始：没有起点的 finished 成独立卡。
  const standalone = mod.reduceToolActivities([
    envelopeOf({ seq: 7, type: "tool_finished", payload: { tool: "web_fetch", durationMs: 300 } }),
  ]);
  assert.equal(standalone.length, 1);
  assert.equal(standalone[0].key, "f7");
  assert.equal(standalone[0].startedSeq, null);
  assert.equal(standalone[0].status, "ok");
  assert.equal(standalone[0].durationMs, 300);

  // 输入乱序也按 seq 归一；同名工具二次 started 顶替配对对象（LIFO），
  // 被顶替、未等到 finished 的原卡保持 running（UI 在运行结束后标「未完成」）。
  const reordered = mod.reduceToolActivities([
    envelopeOf({ seq: 3, type: "tool_started", payload: { tool: "search" } }),
    envelopeOf({ seq: 1, type: "tool_started", payload: { tool: "web_fetch" } }),
    envelopeOf({ seq: 4, type: "tool_finished", payload: { tool: "search" } }),
    envelopeOf({ seq: 2, type: "tool_started", payload: { tool: "web_fetch" } }),
    envelopeOf({ seq: 5, type: "tool_finished", payload: { tool: "web_fetch", durationMs: 10 } }),
  ]);
  assert.deepEqual(
    reordered.map((c) => [c.tool, c.status, c.startedSeq, c.finishedSeq]),
    [
      ["web_fetch", "running", 1, null],
      ["web_fetch", "ok", 2, 5],
      ["search", "ok", 3, 4],
    ],
  );
});

// —— 登录墙（P3） ——

test("isLoginWallText detects 401/403/login pages without false positives", () => {
  for (const text of [
    "HTTP 401 Unauthorized",
    "403 Forbidden",
    "抓取失败：目标返回 403",
    "页面需要登录后才能查看",
    "please sign in to continue",
    "login required",
    "访问被拒：权限不足",
  ]) {
    assert.equal(mod.isLoginWallText(text), true, text);
  }
  for (const text of ["网络超时", "模型调用失败", "响应超过 2MiB 上限", "编号 14012 无效", ""]) {
    assert.equal(mod.isLoginWallText(text), false, text);
  }
});

test("loginWallHint returns guidance only for login walls", () => {
  const hint = mod.loginWallHint("抓取失败：HTTP 403");
  assert.ok(hint);
  assert.equal(hint, mod.LOGIN_WALL_GUIDANCE);
  assert.equal(mod.loginWallHint("网络超时"), null);
});

// —— 取消后的提案准入（P3） ——

test("proposalAdmissible rejects late proposals after cancel or terminal", () => {
  assert.equal(mod.proposalAdmissible({ cancelRequested: false, runFinished: false }), true);
  assert.equal(mod.proposalAdmissible({ cancelRequested: true, runFinished: false }), false);
  assert.equal(mod.proposalAdmissible({ cancelRequested: false, runFinished: true }), false);
  assert.equal(mod.proposalAdmissible({ cancelRequested: true, runFinished: true }), false);
});

// —— run 终态与提案可应用性（SFA-P3-05） ——

test("runFinishedOutcome reads backend run_finished payload status", () => {
  // 后端真实载荷：{"status": effective}（失败时另有 error 键）。
  assert.equal(
    mod.runFinishedOutcome(envelopeOf({ seq: 9, type: "run_finished", payload: { status: "completed" } })),
    "completed",
  );
  assert.equal(
    mod.runFinishedOutcome(
      envelopeOf({ seq: 9, type: "run_finished", payload: { status: "failed", error: "模型调用失败" } }),
    ),
    "failed",
  );
  assert.equal(
    mod.runFinishedOutcome(envelopeOf({ seq: 9, type: "run_finished", payload: { status: "cancelled" } })),
    "cancelled",
  );
  // 非终态值/缺 status/坏载荷 → null（不产生半截终态）。
  assert.equal(
    mod.runFinishedOutcome(envelopeOf({ seq: 9, type: "run_finished", payload: { status: "running" } })),
    null,
  );
  assert.equal(mod.runFinishedOutcome(envelopeOf({ seq: 9, type: "run_finished", payload: {} })), null);
  assert.equal(mod.runFinishedOutcome(envelopeOf({ seq: 9, type: "run_finished", payload: "nope" })), null);
  assert.equal(mod.runFinishedOutcome(envelopeOf({ seq: 9, type: "error", payload: { status: "completed" } })), null);
});

test("proposal -> cancelled/failed/unfinished run is not applicable (SFA-P3-05)", () => {
  // 只有 completed 允许应用；cancelled/failed 一律拒绝，未完成的 run 同样拒绝。
  assert.equal(mod.runOutcomeAllowsApply("completed"), true);
  assert.equal(mod.runOutcomeAllowsApply("cancelled"), false);
  assert.equal(mod.runOutcomeAllowsApply("failed"), false);
  assert.equal(mod.runOutcomeAllowsApply(null), false, "run 未到终态时提案不可应用");
  assert.equal(mod.runOutcomeAllowsApply(undefined), false);
});

test("proposal state flow: arrival -> cancelled/failed run invalidates it with zero adapter writes (SFA-P3-05)", () => {
  // 完整状态流：proposal 到达（run 尚无终态记账）→ run 取消/失败落账 → 提案立即失效，
  // 门控在任何表单写入之前拒绝（mock adapter.applyPatch 零调用）；只有 completed 放行。
  const runOutcomes: Record<string, RunTerminalOutcome> = {};
  const applyPatchCalls: unknown[] = [];
  const mockAdapter = {
    applyPatch: (patch: unknown) => {
      applyPatchCalls.push(patch);
      return { ok: true, revision: "2" };
    },
  };
  // 与 assistant-provider.applyProposal 相同的入口顺序：先 proposalApplyGate，通过才写 adapter。
  const applyViaGate = (runId: string) => {
    const gate = mod.proposalApplyGate(runOutcomes[runId]);
    if (!gate.ok) return gate.reason;
    mockAdapter.applyPatch({ proposalId: "p1" });
    return "applied";
  };

  const proposal = mod.extractProposalPayload(
    envelopeOf({
      seq: 3,
      type: "proposal",
      payload: {
        id: "p1",
        target: {
          pageKey: "ctf",
          formKey: "challenge_draft",
          instanceId: "inst-1",
          label: "题目表单",
          route: "/ctf/challenges/new",
        },
        baseRevision: "3",
        fields: [{ fieldId: "name", originalValue: "", suggestedValue: "web-ssrf", sourceIds: [], basis: "extracted" }],
      },
    }),
  );
  assert.ok(proposal);
  assert.equal(proposal.runId, "run-1");

  // 1) 运行中（无终态记账）：runPending=true、stale=false，应用被拒且零写入。
  assert.deepEqual(mod.proposalApplyState(runOutcomes[proposal.runId]), { stale: false, runPending: true });
  assert.equal(applyViaGate(proposal.runId), "run_not_completed");
  assert.equal(applyPatchCalls.length, 0);

  // 2) run 取消：run_finished 载荷落账 → 提案立即作废（stale），仍零写入。
  const cancelled = mod.runFinishedOutcome(
    envelopeOf({ seq: 4, type: "run_finished", payload: { status: "cancelled" } }),
  );
  assert.equal(cancelled, "cancelled");
  assert.ok(cancelled);
  runOutcomes[proposal.runId] = cancelled;
  assert.deepEqual(mod.proposalApplyState(runOutcomes[proposal.runId]), { stale: true, runPending: false });
  assert.equal(applyViaGate(proposal.runId), "run_cancelled");
  assert.equal(applyPatchCalls.length, 0);

  // 3) run 失败：同样作废，零写入。
  const failed = mod.runFinishedOutcome(envelopeOf({ seq: 5, type: "run_finished", payload: { status: "failed" } }));
  assert.equal(failed, "failed");
  assert.ok(failed);
  runOutcomes[proposal.runId] = failed;
  assert.deepEqual(mod.proposalApplyState(runOutcomes[proposal.runId]), { stale: true, runPending: false });
  assert.equal(applyViaGate(proposal.runId), "run_failed");
  assert.equal(applyPatchCalls.length, 0);

  // 4) 对照：completed 才放行，写入路径恰好可达一次。
  runOutcomes[proposal.runId] = "completed";
  assert.deepEqual(mod.proposalApplyState(runOutcomes[proposal.runId]), { stale: false, runPending: false });
  assert.equal(applyViaGate(proposal.runId), "applied");
  assert.equal(applyPatchCalls.length, 1);
});

// —— 工具事件：后端真实载荷对齐（SFA-P3-06） ——

test("eventToolInfo derives summary from redacted input object (SFA-P3-06)", () => {
  // 后端 tool_started 真实载荷：{tool, callId, input:{url}}，无 summary 字符串。
  const fetchStarted = mod.eventToolInfo(
    envelopeOf({
      type: "tool_started",
      payload: { tool: "fetch_url", callId: "c1", input: { url: "https://example.com/p?token=REDACTED" } },
    }),
  );
  assert.equal(fetchStarted.tool, "fetch_url");
  assert.equal(fetchStarted.summary, "url: https://example.com/p?token=REDACTED");
  assert.equal(fetchStarted.status, "running");

  // search_web：input.query（服务端已脱敏截断到 120 字）。
  const searchStarted = mod.eventToolInfo(
    envelopeOf({
      type: "tool_started",
      payload: { tool: "search_web", callId: "c2", input: { query: "ssrf writeup" } },
    }),
  );
  assert.equal(searchStarted.summary, "query: ssrf writeup");

  // run_python：input.codeChars（数字）。
  const pyStarted = mod.eventToolInfo(
    envelopeOf({ type: "tool_started", payload: { tool: "run_python", callId: "c3", input: { codeChars: 42 } } }),
  );
  assert.equal(pyStarted.summary, "codeChars: 42");

  // 有 summary 字符串时优先 summary，不用 input 拼接。
  const withSummary = mod.eventToolInfo(
    envelopeOf({
      type: "tool_started",
      payload: { tool: "fetch_url", summary: "抓取示例页", input: { url: "https://example.com" } },
    }),
  );
  assert.equal(withSummary.summary, "抓取示例页");

  // input 非对象/空对象 → 空摘要，不产出半截内容。
  const badInput = mod.eventToolInfo(
    envelopeOf({ type: "tool_started", payload: { tool: "fetch_url", input: "raw-string" } }),
  );
  assert.equal(badInput.summary, "");
});

test("eventToolInfo treats ok === false as failed even without error (SFA-P3-06)", () => {
  // 后端 tool_finished 真实载荷：{tool, callId, ok, durationMs, error?}——没有 status 字段。
  const failedNoError = mod.eventToolInfo(
    envelopeOf({
      seq: 2,
      type: "tool_finished",
      payload: { tool: "web_fetch", callId: "c1", ok: false, durationMs: 120 },
    }),
  );
  assert.equal(failedNoError.status, "failed", "ok:false 且无 error 字符串也必须判 failed，不误判 ok");

  const okNoStatus = mod.eventToolInfo(
    envelopeOf({
      seq: 2,
      type: "tool_finished",
      payload: { tool: "web_fetch", callId: "c1", ok: true, durationMs: 300 },
    }),
  );
  assert.equal(okNoStatus.status, "ok");

  // 非法 status 字符串 + ok:false → 仍按 failed（宁可误报失败，不把失败伪装成成功）。
  const badStatusOkFalse = mod.eventToolInfo(
    envelopeOf({ seq: 2, type: "tool_finished", payload: { tool: "t", status: "surprise", ok: false } }),
  );
  assert.equal(badStatusOkFalse.status, "failed");

  // 显式 status 优先于 ok 键。
  const explicitBlocked = mod.eventToolInfo(
    envelopeOf({ seq: 2, type: "tool_finished", payload: { tool: "python_run", ok: true, status: "blocked" } }),
  );
  assert.equal(explicitBlocked.status, "blocked");
});

test("eventToolInfo marks loginWall and cards carry it to guidance (SFA-P3-06)", () => {
  const info = mod.eventToolInfo(
    envelopeOf({
      seq: 2,
      type: "tool_finished",
      payload: { tool: "fetch_url", callId: "c1", ok: true, loginWall: true },
    }),
  );
  assert.equal(info.loginWall, true);
  assert.equal(info.status, "ok", "loginWall 本身不改写终态，只触发引导提示");

  const cards = mod.reduceToolActivities([
    envelopeOf({ seq: 1, type: "tool_started", payload: { tool: "fetch_url", callId: "c1" } }),
    envelopeOf({
      seq: 2,
      type: "tool_finished",
      payload: { tool: "fetch_url", callId: "c1", ok: true, loginWall: true },
    }),
  ]);
  assert.equal(cards.length, 1);
  assert.equal(cards[0].loginWall, true);
  assert.equal(cards[0].error, "");

  // 无 loginWall 标记时为 false。
  const plain = mod.eventToolInfo(envelopeOf({ seq: 2, type: "tool_finished", payload: { tool: "t", ok: true } }));
  assert.equal(plain.loginWall, false);
});

test("error event payload message key is preserved (SFA-P3-06)", () => {
  // 后端 error 事件真实载荷是 {message}（server finalize）。
  let acc = mod.createRunEventAccumulator("run-1");
  acc = ingest(acc, envelopeOf({ seq: 1, type: "error", payload: { message: "模型调用失败：配额不足" } })).acc;
  assert.equal(acc.errorMessage, "模型调用失败：配额不足");
  assert.equal(
    mod.eventErrorText(envelopeOf({ type: "error", payload: { message: "带 message 的错误" } })),
    "带 message 的错误",
  );
  // 两个键都在时 error 优先；非字符串值跳过。
  assert.equal(
    mod.eventErrorText(envelopeOf({ type: "error", payload: { error: "err 源", message: "msg 源" } })),
    "err 源",
  );
  assert.equal(mod.eventErrorText(envelopeOf({ type: "error", payload: { message: 42 } })), "");
});

// —— 展示限长与耗时格式（P3） ——

test("clampLogText caps long logs and keeps short ones intact", () => {
  assert.equal(mod.clampLogText("短日志"), "短日志");
  const long = "a".repeat(301);
  const clamped = mod.clampLogText(long);
  assert.equal(clamped.startsWith("a".repeat(300)), true);
  assert.ok(clamped.includes("已截断"));
  assert.equal(mod.clampLogText("x".repeat(300)).length, 300);
  assert.equal(mod.clampLogText("y".repeat(50), 10), `${"y".repeat(10)}…（日志已截断）`);
});

test("formatToolDuration renders ms below 1s and seconds above", () => {
  assert.equal(mod.formatToolDuration(850), "850ms");
  assert.equal(mod.formatToolDuration(0), "0ms");
  assert.equal(mod.formatToolDuration(1200), "1.2s");
  assert.equal(mod.formatToolDuration(-5), "");
});

// —— 来源链（P3） ——

test("extractProposalSources parses registered sources and fails closed per item", () => {
  const base = {
    id: "p1",
    target: {
      pageKey: "ctf",
      formKey: "challenge_draft",
      instanceId: "inst-1",
      label: "题目表单",
      route: "/ctf/challenges/new",
    },
    baseRevision: "3",
    fields: [],
  };
  const sources = [
    {
      id: "src-1",
      kind: "web",
      title: "WriteUp 详解",
      url: "https://example.com/wp",
      excerpt: "第一步…",
      location: "第 2 节",
    },
    { id: "src-2", kind: "image", title: "", url: "", excerpt: "", location: "截图 1" },
    // 形状不符的条目整条跳过，不产出半截来源。
    { id: "", kind: "web" },
    { id: "src-3", kind: "filesystem" },
    "not-an-object",
    null,
  ];
  const parsed = mod.extractProposalSources(envelopeOf({ type: "proposal", payload: { ...base, sources } }));
  assert.equal(parsed.length, 2);
  assert.equal(parsed[0].id, "src-1");
  assert.equal(parsed[0].kind, "web");
  assert.equal(parsed[0].excerpt, "第一步…");
  assert.equal(parsed[1].kind, "image");
  assert.equal(parsed[1].location, "截图 1");

  // 无 sources 数组 / 非 proposal 事件 → 空列表。
  assert.deepEqual(mod.extractProposalSources(envelopeOf({ type: "proposal", payload: base })), []);
  assert.deepEqual(mod.extractProposalSources(envelopeOf({ type: "text", payload: { ...base, sources } })), []);
});

test("extractProposalPayload fails closed on any malformed field", () => {
  const base = {
    id: "p1",
    target: {
      pageKey: "ctf",
      formKey: "challenge_draft",
      instanceId: "inst-1",
      label: "题目表单",
      route: "/ctf/challenges/new",
    },
    baseRevision: "3",
    fields: [
      { fieldId: "name", originalValue: "", suggestedValue: "web-ssrf", sourceIds: ["src-1"], basis: "extracted" },
    ],
  };
  const good = mod.extractProposalPayload(envelopeOf({ type: "proposal", payload: base }));
  assert.ok(good);
  assert.equal(good?.status, "pending");
  assert.equal(good?.runId, "run-1");
  assert.equal(good?.fields[0].suggestedValue, "web-ssrf");

  const bad: unknown[] = [
    undefined,
    { ...base, id: "" },
    { ...base, target: { ...base.target, instanceId: "" } },
    { ...base, target: { ...base.target, route: 1 } },
    { ...base, baseRevision: 3 },
    { ...base, fields: "nope" },
    { ...base, fields: [{ fieldId: "", originalValue: "", suggestedValue: "x", sourceIds: [], basis: "extracted" }] },
    { ...base, fields: [{ fieldId: "name", suggestedValue: "x", sourceIds: [], basis: "extracted" }] },
    { ...base, fields: [{ fieldId: "name", originalValue: "", suggestedValue: "x", basis: "extracted" }] },
    {
      ...base,
      fields: [{ fieldId: "name", originalValue: "", suggestedValue: "x", sourceIds: ["s", 1], basis: "extracted" }],
    },
    { ...base, fields: [{ fieldId: "name", originalValue: "", suggestedValue: "x", sourceIds: [], basis: "guessed" }] },
  ];
  for (const payload of bad) {
    assert.equal(mod.extractProposalPayload(envelopeOf({ type: "proposal", payload })), null, JSON.stringify(payload));
  }
  // 非 proposal 类型事件不产出提案。
  assert.equal(mod.extractProposalPayload(envelopeOf({ type: "text", payload: base })), null);
});

// —— 提案默认勾选 ——

test("selectableByDefault only checks empty originals with firm basis", () => {
  assert.equal(mod.selectableByDefault({ basis: "extracted", originalValue: "" }), true);
  assert.equal(mod.selectableByDefault({ basis: "extracted", originalValue: null }), true);
  assert.equal(mod.selectableByDefault({ basis: "extracted", originalValue: "   " }), true);
  assert.equal(mod.selectableByDefault({ basis: "transformed", originalValue: [] }), true);
  assert.equal(mod.selectableByDefault({ basis: "extracted", originalValue: "已有内容" }), false);
  // 0 与 false 是有意义的内容，不能被静默覆盖。
  assert.equal(mod.selectableByDefault({ basis: "extracted", originalValue: 0 }), false);
  assert.equal(mod.selectableByDefault({ basis: "extracted", originalValue: false }), false);
  // 依据不明确：inferred / user_edited 永不默认勾选。
  assert.equal(mod.selectableByDefault({ basis: "inferred", originalValue: null }), false);
  assert.equal(mod.selectableByDefault({ basis: "user_edited", originalValue: "" }), false);
});

// —— 事件流路径 ——

test("runEventsPath embeds the after cursor only when provided", () => {
  assert.equal(mod.runEventsPath("run-1"), "/sidebar-assistant/runs/run-1/events");
  assert.equal(mod.runEventsPath("run 1", 7), "/sidebar-assistant/runs/run%201/events?after=7");
  assert.equal(mod.runEventsPath("run-1", 0), "/sidebar-assistant/runs/run-1/events?after=0");
});

// —— 事件流鉴权（SFA-P2-02）：token 走 Authorization 头，不进 URL ——

test("streamRunEvents sends Authorization header and no token query param", async () => {
  const token = "test-token";
  const calls: { url: string; headers: Record<string, string>; credentials?: RequestCredentials }[] = [];
  const originalFetch = globalThis.fetch;
  const originalWindow = (globalThis as { window?: unknown }).window;
  const noop = (): undefined => undefined;
  (globalThis as { window?: unknown }).window = {
    location: { protocol: "http:", hostname: "localhost" },
    localStorage: { getItem: () => token, removeItem: noop },
  };
  const finished = envelopeOf({ seq: 1, type: "run_finished", payload: {} });
  const frame = `data: ${JSON.stringify(finished)}\n\n`;
  const enc = new TextEncoder();
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : String(input);
    calls.push({
      url,
      headers: { ...(init?.headers as Record<string, string>) },
      credentials: init?.credentials,
    });
    const stream = new ReadableStream({
      start(controller) {
        controller.enqueue(enc.encode(frame));
        controller.close();
      },
    });
    return new Response(stream, { status: 200, headers: { "content-type": "text/event-stream" } });
  }) as typeof fetch;
  try {
    const result = await mod.streamRunEvents({ runId: "run-1", onEvent: noop });
    assert.equal(result.runFinished, true);
    assert.equal(calls.length, 1);
    const call = calls[0];
    assert.ok(call.url.includes("/api/sidebar-assistant/runs/run-1/events"), call.url);
    assert.ok(!call.url.includes("token="), `URL 不得携带 token：${call.url}`);
    assert.equal(call.headers.Authorization, `Bearer ${token}`);
    assert.equal(call.credentials, "include");
    assert.equal(call.headers.Accept, "text/event-stream");
  } finally {
    globalThis.fetch = originalFetch;
    if (originalWindow === undefined) delete (globalThis as { window?: unknown }).window;
    else (globalThis as { window?: unknown }).window = originalWindow;
  }
});

test("streamRunEvents omits Authorization header when not logged in", async () => {
  const noop = (): undefined => undefined;
  const calls: { url: string; headers: Record<string, string> }[] = [];
  const originalFetch = globalThis.fetch;
  const originalWindow = (globalThis as { window?: unknown }).window;
  (globalThis as { window?: unknown }).window = {
    location: { protocol: "http:", hostname: "localhost" },
    localStorage: { getItem: () => null, removeItem: noop },
  };
  const finished = envelopeOf({ seq: 1, type: "run_finished", payload: {} });
  const frame = `data: ${JSON.stringify(finished)}\n\n`;
  const enc = new TextEncoder();
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : String(input);
    calls.push({ url, headers: { ...(init?.headers as Record<string, string>) } });
    const stream = new ReadableStream({
      start(controller) {
        controller.enqueue(enc.encode(frame));
        controller.close();
      },
    });
    return new Response(stream, { status: 200, headers: { "content-type": "text/event-stream" } });
  }) as typeof fetch;
  try {
    await mod.streamRunEvents({ runId: "run-1", onEvent: noop });
    assert.equal(calls.length, 1);
    assert.ok(!("Authorization" in calls[0].headers));
    assert.ok(!calls[0].url.includes("token="));
  } finally {
    globalThis.fetch = originalFetch;
    if (originalWindow === undefined) delete (globalThis as { window?: unknown }).window;
    else (globalThis as { window?: unknown }).window = originalWindow;
  }
});

// —— HTTP 响应包装合同（SFA-P6-01） ——
// 后端真实 JSON 包装逐字对齐 server/sidebar_assistant_api.go：
// create/get conversation → {conversation}；list → {items}；sendMessage → 顶层
// messageId/runId；getRun → {run, proposals}；uploadImage → {image}；cancelRun →
// {run, cancelled}；patchProposal → {proposal}。

type ContractCall = { method: string; url: string; body?: string };

type ContractResponse = { status: number; json?: unknown };

async function withContractFetch(
  respond: (call: ContractCall) => ContractResponse,
  run: () => Promise<void>,
): Promise<ContractCall[]> {
  const calls: ContractCall[] = [];
  const originalFetch = globalThis.fetch;
  const originalWindow = (globalThis as { window?: unknown }).window;
  (globalThis as { window?: unknown }).window = {
    location: { protocol: "http:", hostname: "localhost" },
    localStorage: { getItem: () => "token", removeItem: () => undefined },
  };
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: ContractCall = {
      method: init?.method ?? "GET",
      url: typeof input === "string" ? input : String(input),
      body: typeof init?.body === "string" ? init.body : undefined,
    };
    calls.push(call);
    const res = respond(call);
    return new Response(res.json === undefined ? undefined : JSON.stringify(res.json), { status: res.status });
  }) as typeof fetch;
  try {
    await run();
    return calls;
  } finally {
    globalThis.fetch = originalFetch;
    if (originalWindow === undefined) delete (globalThis as { window?: unknown }).window;
    else (globalThis as { window?: unknown }).window = originalWindow;
  }
}

test("createConversation unwraps backend {conversation} wrapper (SFA-P6-01)", async () => {
  const calls = await withContractFetch(
    () => ({
      // 后端 createSidebarConversation：writeJSON(201, {"conversation": conv})。
      status: 201,
      json: { conversation: { id: "conv-1", title: "P6", createdAt: "t", updatedAt: "t" } },
    }),
    async () => {
      const created = await mod.sidebarAssistant.createConversation("P6");
      assert.equal(created.id, "conv-1");
      assert.equal(created.title, "P6");
    },
  );
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, "POST");
  assert.ok(calls[0].url.endsWith("/api/sidebar-assistant/conversations"), calls[0].url);
  assert.deepEqual(JSON.parse(calls[0].body ?? "{}"), { title: "P6" });
});

test("createConversation fails closed when backend response lacks conversation wrapper", async () => {
  // 裸对象是合同违约（正是 SFA-P6-01 的旧 bug 形态）：宁可报错，不把 undefined 当会话 ID。
  await withContractFetch(
    () => ({ status: 200, json: { id: "conv-1", title: "bare" } }),
    async () => {
      await assert.rejects(() => mod.sidebarAssistant.createConversation(), /conversation/);
    },
  );
});

test("getConversation unwraps backend {conversation, messages, images} wrapper", async () => {
  await withContractFetch(
    () => ({
      status: 200,
      json: {
        conversation: { id: "conv-1", title: "t" },
        messages: [{ id: "m1", role: "user", text: "hi" }],
        images: [],
      },
    }),
    async () => {
      const conv = await mod.sidebarAssistant.getConversation("conv-1");
      assert.equal(conv.id, "conv-1");
    },
  );
});

test("listConversations and listMessages read the backend {items} wrapper", async () => {
  await withContractFetch(
    (call) => {
      if (call.url.endsWith("/conversations")) {
        return {
          status: 200,
          json: {
            items: [
              { id: "conv-1", title: "a" },
              { id: "conv-2", title: "" },
            ],
          },
        };
      }
      return { status: 200, json: { items: [{ id: "m1", role: "assistant", text: "ok" }] } };
    },
    async () => {
      assert.deepEqual(await mod.sidebarAssistant.listConversations(), [
        { id: "conv-1", title: "a" },
        { id: "conv-2", title: "" },
      ]);
      assert.deepEqual(await mod.sidebarAssistant.listMessages("conv-1"), [
        { id: "m1", role: "assistant", text: "ok" },
      ]);
    },
  );
});

test("sendMessage posts contract keys and consumes top-level messageId/runId", async () => {
  const calls = await withContractFetch(
    // 后端 createSidebarMessage：202 + {messageId, runId, status, replayed}，无包装键。
    () => ({ status: 202, json: { messageId: "m9", runId: "run-1", status: "running", replayed: false } }),
    async () => {
      const result = await mod.sidebarAssistant.sendMessage("conv-1", {
        clientMessageId: "cm-1",
        target: {
          pageKey: "ctf",
          formKey: "challenge_draft",
          instanceId: "inst-1",
          label: "题目表单",
          route: "/ctf/challenges/new",
        },
        baseRevision: "3",
        fields: [{ fieldId: "name", label: "名称", type: "string", value: "", required: true }],
        context: {},
        text: "帮我填",
        imageIds: [],
        llmProfileId: 0,
      });
      assert.equal(result.messageId, "m9");
      assert.equal(result.runId, "run-1");
    },
  );
  assert.equal(calls.length, 1);
  assert.ok(calls[0].url.endsWith("/api/sidebar-assistant/conversations/conv-1/messages"), calls[0].url);
  const body = JSON.parse(calls[0].body ?? "{}") as Record<string, unknown>;
  assert.deepEqual(Object.keys(body).sort(), [
    "baseRevision",
    "clientMessageId",
    "context",
    "fields",
    "imageIds",
    "llm_profile_id",
    "target",
    "text",
  ]);
});

test("getRun unwraps backend {run, proposals} wrapper", async () => {
  await withContractFetch(
    () => ({ status: 200, json: { run: { id: "run-1", status: "running" }, proposals: [] } }),
    async () => {
      const run = await mod.sidebarAssistant.getRun("run-1");
      assert.equal(run.id, "run-1");
      assert.equal(run.status, "running");
    },
  );
});

test("cancelRun reads cancelled from backend {run, cancelled} wrapper", async () => {
  const calls = await withContractFetch(
    () => ({ status: 200, json: { run: { id: "run-1", status: "cancelled" }, cancelled: true } }),
    async () => {
      const result = await mod.sidebarAssistant.cancelRun("run-1");
      assert.equal(result.cancelled, true);
    },
  );
  assert.equal(calls[0].method, "POST");
  assert.ok(calls[0].url.endsWith("/api/sidebar-assistant/runs/run-1/cancel"), calls[0].url);
});

test("uploadImage unwraps backend {image} wrapper with snake_case size_bytes", async () => {
  await withContractFetch(
    () => ({
      status: 200,
      json: { image: { id: "img-1", mime: "image/png", size_bytes: 68, width: 1, height: 1 } },
    }),
    async () => {
      const image = await mod.sidebarAssistant.uploadImage("conv-1", new File([], "a.png", { type: "image/png" }));
      assert.equal(image.id, "img-1");
    },
  );
});

test("patchProposal posts {status} receipt and tolerates backend {proposal} wrapper", async () => {
  const calls = await withContractFetch(
    () => ({ status: 200, json: { proposal: { id: "p1", status: "applied" } } }),
    async () => {
      await mod.sidebarAssistant.patchProposal("p1", "applied");
    },
  );
  assert.equal(calls[0].method, "PATCH");
  assert.ok(calls[0].url.endsWith("/api/sidebar-assistant/proposals/p1"), calls[0].url);
  assert.deepEqual(JSON.parse(calls[0].body ?? "{}"), { status: "applied" });
});
