import {
  blockedEvidenceFromActivities,
  buildDiagnosticDigest,
  latestErrorResult,
  redactDiagnostic,
  toDiagnosticRecord,
} from "./diagnostic-digest.ts";
import assert from "node:assert/strict";
import test from "node:test";

function hidden(text, secret) {
  assert.ok(!text.includes(secret), `仍包含敏感值: ${secret}`);
}

test("Bearer 与 Basic 认证信息被脱敏", () => {
  const bearer = "FAKEBEARERTOKEN123";
  const basicValue = "FAKEBASICVALUE456";
  const out = redactDiagnostic("Authorization: Bearer " + bearer + "\nAuthorization: Basic " + basicValue);
  hidden(out, bearer);
  hidden(out, basicValue);
  assert.match(out, /Bearer \[已脱敏\]/);
  assert.match(out, /Basic \[已脱敏\]/);
});

test("Cookie 与 Set-Cookie 的值整行脱敏", () => {
  const cookieValue = "FAKECOOKIEVALUE";
  const out = redactDiagnostic(
    "Cookie: session=" + cookieValue + "; csrf=xyz\nSet-Cookie: auth=" + cookieValue + "; secure",
  );
  hidden(out, cookieValue);
  hidden(out, "csrf=xyz");
  assert.match(out, /Cookie: \[已脱敏\]/);
  assert.match(out, /Set-Cookie: \[已脱敏\]/);
});

test("敏感键的 JSON 与赋值形式都被脱敏", () => {
  const out = redactDiagnostic(
    '{"password":"hunter2","nested":{"access_token":"tok-123"}} token=abc123 secret: s3cr3t',
  );
  hidden(out, "hunter2");
  hidden(out, "tok-123");
  hidden(out, "abc123");
  hidden(out, "s3cr3t");
  assert.match(out, /"password":"\[已脱敏\]"/);
  assert.match(out, /token=\[已脱敏\]/);
});

test("JWT 被整体脱敏", () => {
  const jwt = ["eyJhbGciOiJIUzI1NiJ9", "eyJzdWIiOiJ0ZXN0In0", "FAKESIGNATURE000"].join(".");
  const out = redactDiagnostic(`本次调用携带 ${jwt} 结束`);
  hidden(out, "eyJzdWIiOiJ0ZXN0In0");
  assert.match(out, /\[已脱敏 JWT\]/);
});

test("sk / GitHub / AWS 密钥被脱敏", () => {
  const sk = ["sk", "FAKEFAKEFAKE1234567890"].join("-");
  const github = ["ghp", "FAKEFAKEFAKE1234567890123456"].join("_");
  const aws = ["AKIA", "FAKEFAKE12345678"].join("");
  const out = redactDiagnostic(`a ${sk} b ${github} c ${aws}`);
  hidden(out, sk);
  hidden(out, github);
  hidden(out, aws);
  assert.match(out, /\[已脱敏密钥\]/);
});

test("URL userinfo 与签名查询参数被脱敏，普通查询保留", () => {
  const urlPassword = "hunter2";
  const credential = "FAKECREDENTIALVALUE";
  const out = redactDiagnostic(
    "https://alice:" + urlPassword + "@example.com/a?X-Amz-Signature=deadbeef&X-Amz-Credential=" + credential + "&q=1",
  );
  hidden(out, urlPassword);
  hidden(out, "alice");
  hidden(out, "deadbeef");
  hidden(out, credential);
  assert.match(out, /example\.com\/a\?/);
  assert.match(out, /q=1/);
});

test("多行 PEM 被整块脱敏，未闭合 PEM 整块省略", () => {
  const pem = "-----BEGIN FAKE PRIVATE KEY-----\nFAKEKEYMATERIAL0000\n-----END FAKE PRIVATE KEY-----";
  const out = redactDiagnostic(`前 ${pem} 后`);
  hidden(out, "FAKEKEYMATERIAL0000");
  assert.match(out, /\[已脱敏私钥\]/);
  assert.equal(redactDiagnostic("-----BEGIN OPENSSH PRIVATE KEY-----\nAAAA"), "[内容已省略]");
});

test("flag 支持嵌套与未闭合截断", () => {
  const out = redactDiagnostic("提交 flag{outer{inner}tail} 与 flag{unclosed");
  hidden(out, "outer");
  hidden(out, "inner");
  hidden(out, "unclosed");
  assert.match(out, /\[已脱敏 flag\]/);
});

test("常见 CTF flag 前缀整体脱敏", () => {
  const out = redactDiagnostic(
    "picoCTF{pico_nested_value} NYU{nyu_value} HTB{htb_value} NYUctf{custom_value} my_team_flag{under_score}",
  );
  for (const secret of ["pico_nested_value", "nyu_value", "htb_value", "custom_value", "under_score"]) hidden(out, secret);
  assert.equal(out.match(/\[已脱敏 flag\]/g)?.length, 5);
});

test("自定义前缀 flag 同样支持嵌套与未闭合截断", () => {
  const out = redactDiagnostic("HTB{outer{inner}tail} 与 picoCTF{unclosed_tail");
  hidden(out, "outer");
  hidden(out, "inner");
  hidden(out, "unclosed_tail");
  assert.match(out, /\[已脱敏 flag\]/);
});

test("普通 JSON 对象不按 flag 整体删除", () => {
  const raw = '{"status":"ok","nested":{"code":200,"items":[1,2]}}';
  assert.equal(redactDiagnostic(raw), raw);
});

test("闭合私钥后跟未闭合私钥时整段省略", () => {
  const closed = "-----BEGIN RSA PRIVATE KEY-----\nMIIfake\n-----END RSA PRIVATE KEY-----";
  assert.equal(redactDiagnostic(`前 ${closed} 后 -----BEGIN OPENSSH PRIVATE KEY-----\nAAAA`), "[内容已省略]");
});

test("先脱敏后限长，截断边界不重新暴露敏感值", () => {
  const raw = `${"a".repeat(100)} token=boundarysecret ${"b".repeat(200)}`;
  const out = redactDiagnostic(raw, 120);
  assert.ok(out.length <= 120, `长度 ${out.length}`);
  assert.ok(out.endsWith("…"));
  hidden(out, "boundarysecret");
});

test("只保留允许的 Activity 字段，不含原始 detail", () => {
  const record = toDiagnosticRecord({
    seq: 11,
    worker: "work#2",
    ts: "2026-12-10T00:00:00Z",
    kind: "result",
    is_error: true,
    summary: "执行出错: 连接被拒绝",
    detail: "原始输入 secret=hidden-detail",
    metadata: { llm_transition: { mode: "automatic" } },
    observed: "probe 原始观测",
    flag_hash: "abc123",
  });
  assert.deepEqual(record, {
    seq: 11,
    worker: "work#2",
    ts: "2026-12-10T00:00:00Z",
    kind: "result",
    isError: true,
    text: "执行出错: 连接被拒绝",
  });
  assert.equal(
    toDiagnosticRecord({ seq: 12, worker: "work#2", ts: "", kind: "tool_use", summary: "Bash ls", detail: "x" }),
    null,
  );
  assert.equal(toDiagnosticRecord({ seq: 13, worker: "work#2", ts: "", kind: "thinking", summary: "思考" }), null);
  assert.equal(toDiagnosticRecord({ seq: 14, worker: "work#2", ts: "", kind: "user", summary: "用户内容" }), null);
});

test("诊断正文只包含白名单记录，自由字段同样过滤", () => {
  const digest = buildDiagnosticDigest({
    context: {
      taskId: "9",
      stage: "token=stageSecret",
      worker: "Authorization: Bearer abc.def",
      status: "secret=statusSecret",
      error: "flag{c0ffee}",
      intentId: "2",
    },
    records: [
      { seq: 11, worker: "work#2", ts: "", kind: "tool_use", tool: "Bash", summary: "Bash ls", detail: "hidden-input" },
      { seq: 12, worker: "work#2", ts: "", kind: "thinking", summary: "思考 token=thinkSecret" },
      { seq: 13, worker: "work#2", ts: "", kind: "user", summary: "用户 password=userSecret" },
      { seq: 14, worker: "work#2", ts: "", kind: "result", is_error: true, summary: "执行出错: connection refused" },
    ],
  });
  hidden(digest, "stageSecret");
  hidden(digest, "abc.def");
  hidden(digest, "statusSecret");
  hidden(digest, "c0ffee");
  hidden(digest, "hidden-input");
  hidden(digest, "thinkSecret");
  hidden(digest, "userSecret");
  assert.match(digest, /任务: 9/);
  assert.match(digest, /#14/);
  assert.match(digest, /connection refused/);
  assert.match(digest, /意图: 2/);
});

test("优先选取与当前 seq 相关的片段并限制条数", () => {
  const records = Array.from({ length: 10 }, (_, index) => ({
    seq: index + 1,
    worker: "work#2",
    ts: "2026-12-10T00:00:00Z",
    kind: "result",
    is_error: true,
    summary: `错误 ${index + 1}`,
  }));
  const digest = buildDiagnosticDigest({ context: { taskId: "9", seq: 7 }, records, maxRecords: 3 });
  assert.match(digest, /#7/);
  assert.equal(digest.split("\n").filter((line) => line.startsWith("- #")).length, 3);
});

test("整份正文限长时仍标注截断", () => {
  const digest = buildDiagnosticDigest({
    context: { taskId: "9" },
    records: [{ seq: 1, worker: "work#2", ts: "", kind: "result", is_error: true, summary: "x".repeat(2000) }],
    maxChars: 300,
  });
  assert.ok(digest.length <= 300, `长度 ${digest.length}`);
  assert.ok(digest.endsWith("…"));
});

function outcome(seq, kind, extra = {}) {
  return {
    seq,
    kind,
    worker: "work#2",
    ts: "2026-12-10T00:00:10Z",
    summary: `记录 ${seq}`,
    ...extra,
  };
}

test("卡点原因只取最新执行的错误终态 result", () => {
  const rows = [
    outcome(1, "tool_result", { is_error: true, summary: "工具失败 password=hunter2" }),
    outcome(2, "result", { is_error: true, summary: "执行出错: 连接被拒绝 token=abcdef" }),
    outcome(3, "text", { summary: "继续" }),
  ];
  assert.equal(latestErrorResult(rows)?.seq, 2);
  const evidence = blockedEvidenceFromActivities(rows);
  assert.equal(evidence.status, "error-result");
  assert.equal(evidence.seq, 2);
  assert.match(evidence.text, /连接被拒绝/);
  assert.doesNotMatch(evidence.text, /abcdef/);
});

test("最新 result 不是错误时不拿旧错误解释当前卡点", () => {
  const rows = [
    outcome(1, "result", { is_error: true, summary: "旧错误" }),
    outcome(2, "result", { is_error: false, summary: "正常结束" }),
  ];
  assert.equal(latestErrorResult(rows), null);
  assert.equal(blockedEvidenceFromActivities(rows).status, "no-error-result");
});

test("tool_result 错误不是意图终态证据", () => {
  assert.equal(latestErrorResult([outcome(1, "tool_result", { is_error: true })]), null);
});
