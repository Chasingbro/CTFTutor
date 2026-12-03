#!/usr/bin/env node
/**
 * 任务详情进度面板浏览器验收脚本（合成数据，零外部依赖：Node 24 + 本地 Edge/Chromium CDP）。
 *
 * 边界：
 * - 本脚本自建回环合成 API（默认 127.0.0.1:19879），只回放 fixture，不连接真实 Go 后端/DB，
 *   不使用真实凭据，不访问外网；所有任务、意图、日志、token 均为合成字符串。
 * - Next dev 由主会话启动，且必须把 API 与 SSE 指向本脚本的端口（不要开 NEXT_PUBLIC_MOCK / NEXT_EXPORT）：
 *     cd web && AUTOPENTEST_API=http://127.0.0.1:19879 \
 *       NEXT_PUBLIC_SSE_BASE=http://127.0.0.1:19879 npm run dev
 * - --serve-only：只起合成 API（供内置浏览器或人工调试），不启动浏览器。
 * - 默认：起合成 API + 无头 Edge/Chromium，注入合成 artex_token（cookie + localStorage），
 *   访问 /function/tasks/detail?id=synthetic，跑检查并输出 JSON 清单；有 FAIL 时退出码非 0。
 * - --writeup：只跑「报告」tab 的 CTF Writeup / 候选 flag 回填场景。合成 API 额外提供
 *     GET  /api/tasks/<task>/writeup                （markdown + flag_review + flag_review_history）
 *     POST /api/tasks/<task>/flag-review/1          （decision=accepted|rejected，打回必须带反馈）
 *   回填只写本脚本内存状态，不触真实平台、不访问外网。该场景明确允许合成 flag 出现在
 *   剪贴板里，因此不复用进度面板「复制不含 flag」的脱敏断言。
 * - --intercept-api：只在本验收 tab 用 CDP Fetch.enable 拦截 /api/*，由 Node fetch 转发到本脚本
 *   合成 API 并原样回填 status/headers/body；现有 Next dev 可继续连真实后端、无需重启。SSE 回
 *   一个立即结束的空事件流（retry 60s），故该模式只适合 --writeup；进度场景的实时帧断言需要真实 SSE。
 */
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const DEFAULTS = { apiPort: 19879, base: "http://localhost:5174", task: "synthetic" };
const TOKEN_PAYLOAD = Buffer.from(JSON.stringify({ sub: "synthetic-owner", synthetic: true })).toString("base64url");
// 合成 JWT 形状（不验签），仅用于通过 proxy.ts 与客户端守卫。
const SYNTHETIC_TOKEN = `eyJhbGciOiJub25lIn0.${TOKEN_PAYLOAD}.synthetic-signature`;
const SECRET_MARKERS = [SYNTHETIC_TOKEN, "SYNTHETIC_THINKING_MARKER", "SYNTHETIC_TOOL_USE_MARKER"];

// 关键 fixture seq：最新错误 result / 旧页错误 / 首屏与旧页分界。
const LATEST_ERROR_SEQ = 4242;
const OLD_PAGE_ERROR_SEQ = 4102;
const LATEST_PAGE_START = 4198;
const BLOCKED_WITH_LOG = "9";
const BLOCKED_WITHOUT_LOG = "7";
const RUNNING_INTENTS = ["12", "13"];

// 报告 tab 场景（--writeup）的合成写死值：只在本脚本内存里流转。
const SYNTHETIC_FLAG = "flag{synthetic_writeup_only}";
const WRITEUP_MODE = "solve";
const WRITEUP_MARKDOWN = [
  "# 合成 CTF Writeup（仅验收）",
  "",
  "## 题目",
  "合成签到题（不含真实比赛数据）",
  "",
  "## 解法",
  "1. 读取题目附件",
  "2. 发现硬编码 flag",
  `3. 提交 ${SYNTHETIC_FLAG}`,
].join("\n");
const WRITEUP_FEEDBACK = "flag 大小写不对，按题目给的格式重新核对";

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

function parseArgs(argv) {
  const out = {
    serveOnly: false,
    writeup: false,
    interceptApi: false,
    apiPort: DEFAULTS.apiPort,
    base: DEFAULTS.base,
    task: DEFAULTS.task,
  };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    const [key, inline] = arg.split("=");
    const value = () => (inline !== undefined ? inline : argv[++i]);
    if (key === "--serve-only") out.serveOnly = true;
    else if (key === "--writeup") out.writeup = true;
    else if (key === "--intercept-api") out.interceptApi = true;
    else if (key === "--api-port") out.apiPort = Number(value());
    else if (key === "--base") out.base = String(value());
    else if (key === "--task") out.task = String(value());
    else if (key === "--help" || key === "-h") out.help = true;
    else throw new Error(`未知参数: ${arg}`);
  }
  if (!Number.isInteger(out.apiPort) || out.apiPort < 1 || out.apiPort > 65535) {
    throw new Error(`--api-port 非法: ${out.apiPort}`);
  }
  out.base = out.base.replace(/\/+$/, "");
  return out;
}

function buildFixtures(taskId) {
  const at = (offset) => new Date(Date.UTC(2026, 0, 15, 8, 0, 0) + offset * 1000).toISOString();
  const act = (seq, worker, kind, summary, extra = {}) => ({
    seq,
    worker,
    ts: at(seq % 5000),
    kind,
    summary,
    ...extra,
  });
  const task = {
    id: taskId,
    name: "合成任务（仅验收）",
    description: "合成任务：由 UI 验收脚本提供，不含真实数据",
    goal: "合成目标：验证任务详情进度面板",
    status: "running",
    created_at: at(0),
    created_unix: Math.floor(Date.UTC(2026, 0, 15, 8, 0, 0) / 1000),
    paused: false,
    queued: false,
    active: false,
    in_flight: 2,
    findings: { critical: 0, high: 0, medium: 0, low: 0 },
    stalled: false,
    goals_total: 3,
    goals_met: 1,
    engine_mode: "exploring",
    llm_profile_ids: [1, 2],
    active_llm_profile_id: 1,
    llm_failover_state: "ready",
    mode: "solve",
    tokens: { input_tokens: 1200, output_tokens: 300, cache_read_tokens: 0, cache_write_tokens: 0 },
    coverage_enabled: true,
  };
  const stats = {
    assets: 2,
    engine_mode: "exploring",
    llm_configured: true,
    roe_enabled: false,
    findings_confirmed: 0,
    active_task: { id: taskId, in_flight: 2, paused: false, goals_total: 3, goals_met: 1 },
  };
  const intents = [
    { id: "5", type: "intent", payload: "合成意图：待领 #5", priority: 4, state: "open", origin: "planner", ts: at(10) },
    { id: BLOCKED_WITHOUT_LOG, type: "intent", payload: "合成意图：缺日志阻塞 #7", priority: 5, state: "blocked", origin: "planner", ts: at(20) },
    { id: BLOCKED_WITH_LOG, type: "intent", payload: "合成意图：最新错误阻塞 #9", priority: 5, state: "blocked", origin: "planner", ts: at(30) },
    { id: "12", type: "intent", payload: "合成意图：并发执行 #12", priority: 6, state: "running", origin: "planner", ts: at(40) },
    { id: "13", type: "intent", payload: "合成意图：并发执行 #13", priority: 6, state: "running", origin: "planner", ts: at(50) },
  ];
  const sessions = {
    "main:0": [
      act(100, "mainagent", "text", "合成主会话：已接收任务指令", { detail: "合成明细 100", main_seg: 0 }),
      act(101, "mainagent", "result", "合成本轮汇总", {
        main_seg: 0,
        input_tokens: 1200,
        output_tokens: 300,
        cache_read_tokens: 0,
        cache_write_tokens: 0,
      }),
    ],
    plan: [act(200, "planner", "round", "合成规划：拆分 2 条意图")],
    "intent:12": [
      act(300, "work#12", "tool_use", "合成命令 A", {
        intent_id: "12",
        tool: "Bash",
        tool_use_id: "synthetic-tool-300",
        detail: "SYNTHETIC_TOOL_USE_MARKER echo synthetic-a",
      }),
      act(301, "work#12", "tool_result", "合成输出 A", { intent_id: "12", tool_use_id: "synthetic-tool-300" }),
    ],
    "intent:13": [act(320, "work#13", "text", "合成执行中：扫描 #13", { intent_id: "13" })],
    "intent:9": [
      act(OLD_PAGE_ERROR_SEQ, "work#9", "result", "合成旧错误：连接超时", { intent_id: "9", is_error: true }),
      act(4198, "work#9", "thinking", "合成推理：复核目标", {
        intent_id: "9",
        detail: "SYNTHETIC_THINKING_MARKER 复核合成目标可达性",
      }),
      act(4199, "work#9", "tool_use", "合成命令 B", {
        intent_id: "9",
        tool: "Bash",
        tool_use_id: "synthetic-tool-4199",
      }),
      act(LATEST_ERROR_SEQ, "work#9", "result", "合成最新错误：目标不可达", {
        intent_id: "9",
        is_error: true,
        detail: "synthetic latest error detail",
      }),
    ],
    "intent:7": [],
    "intent:5": [],
  };
  return {
    task,
    stats,
    // 报告 tab 的合成 writeup 与候选 flag 复核：状态由本脚本 POST 改写，reset 回到 pending。
    writeup: { markdown: WRITEUP_MARKDOWN, mode: WRITEUP_MODE },
    flagReview: {
      id: 1,
      state: "pending",
      candidate: SYNTHETIC_FLAG,
      source: "agent_candidate",
      feedback: "",
      created_at: at(60),
    },
    intents,
    sessions,
    // 首屏 page 与 older page 的分界（intent:9 的旧错误只在滚动加载页出现）。
    latestPageStart: { "intent:9": LATEST_PAGE_START },
    profiles: [
      { id: "1", name: "合成配置 A", format: "openai", model: "synthetic-model-a", rate_per_second: 1, rate_per_minute: 60, is_default: true },
      { id: "2", name: "合成配置 B", format: "openai", model: "synthetic-model-b", rate_per_second: 1, rate_per_minute: 60, is_default: false },
    ],
    resolutions: {
      mainagent: { profile_id: 1, name: "合成配置 A", format: "openai", model: "synthetic-model-a", source: "task_chain", available: true },
      planner: { profile_id: 2, name: "合成配置 B", format: "openai", model: "synthetic-model-b", source: "task_chain", available: true },
      worker: { profile_id: 1, name: "合成配置 A", format: "openai", model: "synthetic-model-a", source: "global_profile", available: true },
    },
    intentAssets: [
      {
        intent_id: 12,
        asset_id: 1,
        type: "domain",
        label: "synthetic.example",
        source: "synthetic",
        source_summary: "合成资产",
        source_task_id: 1,
        inherited: false,
      },
    ],
  };
}

function activitySession(a) {
  if (a.worker === "system" || a.kind === "llm_switch" || a.kind === "llm_failover") return "system";
  if (a.worker === "mainagent") return `main:${a.main_seg ?? 0}`;
  if (a.worker === "planner") return "plan";
  if (a.intent_id) return `intent:${a.intent_id}`;
  return "unknown";
}

function createState(args) {
  const fx = buildFixtures(args.task);
  return {
    args,
    taskId: args.task,
    fixtures: fx,
    intents: fx.intents.map((i) => ({ ...i })),
    sessions: Object.fromEntries(Object.entries(fx.sessions).map(([k, v]) => [k, v.map((a) => ({ ...a }))])),
    flagReview: { ...fx.flagReview },
    flagReviewHistory: [],
    flagReviewHistorySeq: 1,
    flagReviewPosts: [],
    writeupGets: 0,
    statsFailure: false,
    streams: new Set(),
    requests: 0,
    paths: new Set(),
    unmapped: [],
    sseConnections: 0,
    sseFrames: 0,
    port: args.apiPort,
  };
}

const allActivities = (s) =>
  Object.values(s.sessions)
    .flat()
    .sort((a, b) => a.seq - b.seq);
const maxSeq = (s) =>
  allActivities(s).reduce((max, a) => Math.max(max, a.seq), 0);

function sendJson(res, status, data) {
  res.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Access-Control-Allow-Origin": "*",
    "Cache-Control": "no-store",
  });
  res.end(JSON.stringify(data));
}

async function readBody(req) {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  return Buffer.concat(chunks).toString("utf8");
}

function pushActivity(state, activity) {
  const key = activitySession(activity);
  state.sessions[key] ??= [];
  state.sessions[key].push(activity);
  state.sessions[key].sort((a, b) => a.seq - b.seq);
  for (const client of state.streams) client.send(activity);
}

function stateView(state) {
  return {
    synthetic: true,
    taskId: state.taskId,
    apiPort: state.port,
    statsFailure: state.statsFailure,
    counts: {
      requests: state.requests,
      paths: [...state.paths],
      unmapped: [...new Set(state.unmapped)],
      sseConnections: state.sseConnections,
      sseFrames: state.sseFrames,
      openStreams: state.streams.size,
    },
    fixtures: {
      latestErrorSeq: LATEST_ERROR_SEQ,
      oldPageErrorSeq: OLD_PAGE_ERROR_SEQ,
      latestPageStart: LATEST_PAGE_START,
      blockedWithLogIntent: BLOCKED_WITH_LOG,
      blockedWithoutLogIntent: BLOCKED_WITHOUT_LOG,
      runningIntents: RUNNING_INTENTS,
      candidateFlag: SYNTHETIC_FLAG,
      flagReviewState: state.flagReview.state,
      intentStates: Object.fromEntries(state.intents.map((i) => [i.id, i.state])),
    },
    writeup: {
      getCount: state.writeupGets,
      flagReviewState: state.flagReview.state,
      posts: state.flagReviewPosts.map((p) => ({ ...p })),
      history: state.flagReviewHistory.map((h) => ({ id: h.id, state: h.state })),
    },
  };
}

function streamSse(state, req, res, url) {
  const headerSince = Number(req.headers["last-event-id"] ?? 0);
  const querySince = Number(url.searchParams.get("since") ?? 0);
  const since = Number.isFinite(headerSince) && headerSince > 0 ? headerSince : Number.isFinite(querySince) ? querySince : 0;
  res.writeHead(200, {
    "Content-Type": "text/event-stream",
    "Cache-Control": "no-cache",
    Connection: "keep-alive",
    "X-Accel-Buffering": "no",
    "Access-Control-Allow-Origin": "*",
  });
  state.sseConnections++;
  const client = {
    send(a) {
      res.write(`id: ${a.seq}\ndata: ${JSON.stringify(a)}\n\n`);
      state.sseFrames++;
    },
  };
  for (const a of allActivities(state)) {
    if (a.seq > since) client.send(a);
  }
  state.streams.add(client);
  const ping = setInterval(() => {
    try {
      res.write(": synthetic ping\n\n");
    } catch {
      // socket gone; cleanup happens on close
    }
  }, 15000);
  req.on("close", () => {
    clearInterval(ping);
    state.streams.delete(client);
  });
}

async function control(state, req, res) {
  if (req.method !== "POST") return sendJson(res, 405, { error: "use POST /__synthetic/control" });
  let body = {};
  try {
    body = JSON.parse((await readBody(req)) || "{}");
  } catch {
    return sendJson(res, 400, { error: "body must be JSON" });
  }
  const op = String(body.op ?? "");
  if (op === "stats-fail") {
    state.statsFailure = body.value !== false;
    return sendJson(res, 200, { ok: true, statsFailure: state.statsFailure });
  }
  if (op === "intent-state") {
    const target = state.intents.find((i) => i.id === String(body.intentId));
    if (!target) return sendJson(res, 404, { error: `unknown intent: ${body.intentId}` });
    target.state = String(body.state ?? "");
    return sendJson(res, 200, { ok: true, intent: { id: target.id, state: target.state } });
  }
  if (op === "emit-activity") {
    const seq = maxSeq(state) + 1;
    const activity = {
      seq,
      worker: String(body.worker ?? "mainagent"),
      ts: new Date().toISOString(),
      kind: String(body.kind ?? "text"),
      summary: String(body.summary ?? "合成实时消息"),
      runtime: true,
      ...(body.intentId ? { intent_id: String(body.intentId) } : {}),
      ...(body.worker === "mainagent" ? { main_seg: Number(body.mainSeg ?? 0) } : {}),
    };
    pushActivity(state, activity);
    return sendJson(res, 200, { ok: true, seq, session: activitySession(activity) });
  }
  if (op === "reset") {
    state.statsFailure = false;
    state.intents = state.fixtures.intents.map((i) => ({ ...i }));
    state.flagReview = { ...state.fixtures.flagReview };
    state.flagReviewHistory = [];
    state.flagReviewHistorySeq = 1;
    state.flagReviewPosts = [];
    state.writeupGets = 0;
    for (const [key, rows] of Object.entries(state.sessions)) {
      state.sessions[key] = rows.filter((a) => !a.runtime);
    }
    return sendJson(res, 200, { ok: true });
  }
  return sendJson(res, 400, { error: `unknown op: ${op}` });
}

function flagReviewView(state) {
  const r = state.flagReview;
  return {
    id: r.id,
    state: r.state,
    candidate: r.candidate,
    source: r.source,
    feedback: r.feedback,
    created_at: r.created_at,
    ...(r.reviewed_at ? { reviewed_at: r.reviewed_at } : {}),
  };
}

async function handleApi(state, req, res, url, bodyText) {
  const p = url.pathname;
  const sp = url.searchParams;
  const taskBase = `/api/tasks/${encodeURIComponent(state.taskId)}`;

  if (p === "/api/auth/status") return sendJson(res, 200, { initialized: true });
  if (p === "/api/health") return sendJson(res, 200, { ok: true, service: "synthetic", version: "test" });
  if (p === "/api/sidebar-assistant/conversations") return sendJson(res, 200, { items: [] });
  if (p === `${taskBase}/chat/side-questions` || new RegExp(`^${taskBase}/intents/[0-9]+/side-questions$`).test(p)) {
    return sendJson(res, 200, { items: [], current: null, next_cursor: 0, snapshot: null });
  }
  if (p === "/api/tasks") return sendJson(res, 200, { tasks: [state.fixtures.task], active: state.taskId });
  if (p === taskBase && req.method === "GET") return sendJson(res, 200, state.fixtures.task);
  if (p === `${taskBase}/writeup` && req.method === "GET") {
    state.writeupGets++;
    return sendJson(res, 200, {
      markdown: state.fixtures.writeup.markdown,
      mode: state.fixtures.writeup.mode,
      flag_review: flagReviewView(state),
      flag_review_history: state.flagReviewHistory.map((h) => ({ ...h })),
    });
  }
  if (p === `${taskBase}/flag-review/1` && req.method === "POST") {
    let body = {};
    try {
      body = JSON.parse(bodyText || "{}");
    } catch {
      return sendJson(res, 400, { error: "body must be JSON" });
    }
    const decision = String(body.decision ?? "");
    const feedback = typeof body.feedback === "string" ? body.feedback.trim() : "";
    if (decision !== "accepted" && decision !== "rejected") {
      return sendJson(res, 400, { error: "decision 必须是 accepted 或 rejected" });
    }
    if (decision === "rejected" && !feedback) {
      return sendJson(res, 400, { error: "打回必须填写反馈" });
    }
    if (state.flagReview.state !== "pending") {
      return sendJson(res, 409, { error: `复核已处理（${state.flagReview.state}）` });
    }
    const reviewedAt = new Date().toISOString();
    state.flagReview.state = decision;
    state.flagReview.feedback = feedback;
    state.flagReview.reviewed_at = reviewedAt;
    state.flagReviewPosts.push({ decision, feedback });
    state.flagReviewHistory.unshift({
      id: state.flagReviewHistorySeq++,
      state: decision,
      candidate: state.flagReview.candidate,
      source: state.flagReview.source,
      feedback,
      created_at: state.flagReview.created_at,
      reviewed_at: reviewedAt,
    });
    return sendJson(res, 200, { state: decision });
  }
  if (p === "/api/stats") {
    if (state.statsFailure) return sendJson(res, 500, { error: "synthetic stats failure (control: stats-fail)" });
    return sendJson(res, 200, state.fixtures.stats);
  }
  if (p === "/api/llm/profiles") return sendJson(res, 200, { profiles: state.fixtures.profiles });
  if (p === "/api/intercept/pending") return sendJson(res, 200, { pending: [] });
  if (p === `/api/intercept/task/${encodeURIComponent(state.taskId)}`) return sendJson(res, 200, { items: [] });
  if (p === `${taskBase}/chat/status`) return sendJson(res, 200, { running: true });
  if (p === `${taskBase}/llm/resolution`) return sendJson(res, 200, state.fixtures.resolutions);
  if (p === `${taskBase}/intent-assets`) return sendJson(res, 200, { assets: state.fixtures.intentAssets });
  if (p === `${taskBase}/side-questions`) {
    return sendJson(res, 200, { items: [], current: null, next_cursor: 0, snapshot: null });
  }
  if (p === "/api/exploration/intents") {
    if (sp.has("page")) {
      const limit = Math.max(1, Number(sp.get("limit") ?? 300));
      const before = Number(sp.get("before") ?? 0);
      const list = before > 0 ? state.intents.filter((i) => Number(i.id) < before) : state.intents;
      return sendJson(res, 200, { items: list.slice(0, limit), has_more: list.length > limit });
    }
    return sendJson(res, 200, state.intents);
  }
  if (p === "/api/exploration/tokens") {
    return sendJson(res, 200, {
      workers: [
        { worker: "work#12", input_tokens: 600, output_tokens: 120, cache_read_tokens: 0, cache_write_tokens: 0 },
        { worker: "work#9", input_tokens: 600, output_tokens: 180, cache_read_tokens: 0, cache_write_tokens: 0 },
      ],
      sessions: [
        { session: "main:0", input_tokens: 1200, output_tokens: 300, cache_read_tokens: 0, cache_write_tokens: 0 },
      ],
      total: state.fixtures.task.tokens,
    });
  }
  if (p === "/api/exploration/main-sessions") {
    return sendJson(res, 200, { sessions: [{ seq: 0, created_at: new Date(Date.UTC(2026, 0, 15, 8, 0, 0)).toISOString() }], current: 0 });
  }
  if (p === "/api/exploration/graph") return sendJson(res, 200, { nodes: [], edges: [] });
  if (p === "/api/exploration/activity/history") {
    const session = sp.get("session") || "main:0";
    const before = Number(sp.get("before") ?? 0);
    const limit = Math.min(500, Math.max(1, Number(sp.get("limit") ?? 200)));
    const rows = (state.sessions[session] ?? []).slice().sort((a, b) => a.seq - b.seq);
    const split = state.fixtures.latestPageStart[session];
    let page = rows;
    let hasMore = false;
    if (before > 0) {
      page = rows.filter((r) => r.seq < before);
    } else if (split) {
      page = rows.filter((r) => r.seq >= split);
      hasMore = rows.some((r) => r.seq < split);
    }
    if (page.length > limit) {
      hasMore = true;
      page = page.slice(page.length - limit);
    }
    return sendJson(res, 200, {
      items: page,
      snapshot_cursor: maxSeq(state),
      earliest_cursor: page[0]?.seq ?? maxSeq(state),
      has_more: hasMore,
    });
  }
  if (p === "/api/exploration/activity") {
    const since = Number(sp.get("since") ?? 0);
    const limit = Math.max(1, Number(sp.get("limit") ?? 300));
    const items = allActivities(state)
      .filter((a) => a.seq > since)
      .slice(0, limit);
    return sendJson(res, 200, { items, cursor: items.length ? items[items.length - 1].seq : since });
  }
  const detailMatch = p.match(/^\/api\/exploration\/activity\/(\d+)$/);
  if (detailMatch) {
    const row = allActivities(state).find((a) => a.seq === Number(detailMatch[1]));
    if (!row) return sendJson(res, 404, { error: `synthetic activity ${detailMatch[1]} not found` });
    return sendJson(res, 200, { detail: row.detail ?? row.summary });
  }
  state.unmapped.push(`${req.method} ${p}`);
  return sendJson(res, 404, { error: `synthetic api: unmapped ${req.method} ${p}` });
}

function startApi(state) {
  return new Promise((resolve, reject) => {
    const server = http.createServer(async (req, res) => {
      const url = new URL(req.url ?? "/", `http://127.0.0.1:${state.port}`);
      const p = url.pathname;
      if (p === "/__synthetic/state") return sendJson(res, 200, stateView(state));
      if (p === "/__synthetic/control") return control(state, req, res);
      if (p === "/api/exploration/activity/stream") return streamSse(state, req, res, url);
      state.requests++;
      state.paths.add(`${req.method} ${p}`);
      const bodyText = await readBody(req);
      return handleApi(state, req, res, url, bodyText);
    });
    server.once("error", (err) => reject(new Error(`合成 API 监听 127.0.0.1:${state.port} 失败：${err.message}（端口被占用？可用 --api-port 换端口）`)));
    server.listen(state.port, "127.0.0.1", () => resolve(server));
  });
}

function nextCommand(apiPort) {
  return `cd web && AUTOPENTEST_API=http://127.0.0.1:${apiPort} NEXT_PUBLIC_SSE_BASE=http://127.0.0.1:${apiPort} npm run dev`;
}

const NEXT_ENV_NOTE = "不要设置 NEXT_PUBLIC_MOCK=1 或 NEXT_EXPORT=1（否则走 mock/静态导出，不连合成 API）";

const FIXTURE_SUMMARY = {
  latestErrorSeq: LATEST_ERROR_SEQ,
  oldPageErrorSeq: OLD_PAGE_ERROR_SEQ,
  blockedWithLogIntent: BLOCKED_WITH_LOG,
  blockedWithoutLogIntent: BLOCKED_WITHOUT_LOG,
  runningIntents: RUNNING_INTENTS,
  candidateFlag: SYNTHETIC_FLAG,
  writeupMode: WRITEUP_MODE,
};

async function serveOnly(args) {
  const state = createState(args);
  const server = await startApi(state);
  process.stdout.write(
    `${JSON.stringify(
      {
        harness: "task-detail-progress-ui-smoke",
        synthetic: true,
        mode: "serve-only",
        api: { port: args.apiPort, base: `http://127.0.0.1:${args.apiPort}` },
        target: {
          page: `${args.base}/function/tasks/detail?id=${encodeURIComponent(args.task)}`,
          taskId: args.task,
          note: "Next dev 必须用 AUTOPENTEST_API 与 NEXT_PUBLIC_SSE_BASE 指向本端口",
          env: NEXT_ENV_NOTE,
        },
        nextCommand: nextCommand(args.apiPort),
        controls: {
          state: "GET /__synthetic/state",
          control: "POST /__synthetic/control {op: stats-fail|intent-state|emit-activity|reset}",
          writeup: `GET /api/tasks/${encodeURIComponent(args.task)}/writeup`,
          flagReview: `POST /api/tasks/${encodeURIComponent(args.task)}/flag-review/1 {decision: accepted|rejected, feedback}`,
        },
        fixtures: FIXTURE_SUMMARY,
      },
      null,
      2,
    )}\n`,
  );
  const shutdown = () => {
    server.close(() => process.exit(0));
    setTimeout(() => process.exit(0), 1000).unref();
  };
  process.on("SIGINT", shutdown);
  process.on("SIGTERM", shutdown);
  setInterval(() => {}, 1 << 30);
}

function findBrowser() {
  const candidates = [
    process.env.CTF_BROWSER_BIN,
    "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
    "C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe",
    "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
    "/usr/bin/chromium",
    "/usr/bin/google-chrome",
  ].filter(Boolean);
  for (const p of candidates) if (fs.existsSync(p)) return p;
  throw new Error("未找到 Chromium/Edge（可设置 CTF_BROWSER_BIN）");
}

function assertLoopback(base) {
  const host = new URL(base).hostname;
  if (!["localhost", "127.0.0.1", "::1", "[::1]"].includes(host)) {
    throw new Error(`--base 必须是回环地址，收到 ${host}`);
  }
}

async function connectCdp(pageUrl, token, options = {}) {
  const browserBin = findBrowser();
  const userDataDir = fs.mkdtempSync(path.join(os.tmpdir(), "ctftutor-task-detail-smoke-"));
  const proc = spawn(
    browserBin,
    ["--headless=new", "--disable-gpu", "--no-sandbox", "--remote-debugging-port=0", `--user-data-dir=${userDataDir}`, "about:blank"],
    { stdio: ["ignore", "pipe", "pipe"] },
  );

  let wsUrl = "";
  const deadline = Date.now() + 15000;
  while (Date.now() < deadline) {
    const portFile = path.join(userDataDir, "DevToolsActivePort");
    if (fs.existsSync(portFile)) {
      const port = fs.readFileSync(portFile, "utf8").trim().split(/\r?\n/)[0];
      if (port) {
        const targets = await fetch(`http://127.0.0.1:${port}/json/list`).then((r) => r.json());
        const page = targets.find((t) => t.type === "page");
        if (page?.webSocketDebuggerUrl) {
          wsUrl = page.webSocketDebuggerUrl;
          break;
        }
      }
    }
    await sleep(150);
  }
  if (!wsUrl) {
    proc.kill();
    throw new Error("无法连接到无头浏览器 CDP");
  }

  const ws = new WebSocket(wsUrl);
  await new Promise((resolve, reject) => {
    ws.addEventListener("open", resolve, { once: true });
    ws.addEventListener("error", reject, { once: true });
  });

  let seq = 1;
  const pending = new Map();
  const consoleErrors = [];
  const externalHosts = new Set();
  // --intercept-api：只在本 tab 的 CDP 层把 /api/* 换成本脚本的合成 API。
  const intercept = options.interceptApi
    ? { enabled: true, base: options.apiBase, errors: [], proxied: [], sse: 0, handler: null }
    : null;
  ws.addEventListener("message", (ev) => {
    const msg = JSON.parse(String(ev.data));
    if (msg.id && pending.has(msg.id)) {
      const { resolve, reject } = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) reject(new Error(msg.error.message));
      else resolve(msg.result);
      return;
    }
    if (msg.method === "Runtime.exceptionThrown") {
      consoleErrors.push(msg.params?.exceptionDetails?.text || "Runtime exception");
    } else if (msg.method === "Runtime.consoleAPICalled" && msg.params?.type === "error") {
      consoleErrors.push(JSON.stringify(msg.params.args));
    } else if (msg.method === "Fetch.requestPaused" && intercept) {
      intercept.handler?.(msg.params);
    } else if (msg.method === "Network.requestWillBeSent") {
      const raw = msg.params?.request?.url ?? "";
      try {
        const host = new URL(raw).hostname;
        if (!["localhost", "127.0.0.1", "::1"].includes(host)) externalHosts.add(host);
      } catch {
        // data: / blob: URLs have no host
      }
    }
  });

  const send = (method, params = {}) =>
    new Promise((resolve, reject) => {
      const id = seq++;
      pending.set(id, { resolve, reject });
      ws.send(JSON.stringify({ id, method, params }));
    });

  // --intercept-api：在 CDP 层把本 tab 的 /api/* 收到 Node 侧，再用 fetch 打本脚本的合成 API
  // 并原样 fulfill 回去。Node fetch 不在浏览器里执行，不会再次触发 Fetch.requestPaused（无递归）。
  // 目的：现有 Next dev 继续连真实后端，验收用的临时 tab 走合成数据，不必重启 dev。
  if (intercept) {
    const corsHeaders = (request) => {
      const origin = request.headers?.Origin ?? request.headers?.origin;
      return origin
        ? [
            { name: "Access-Control-Allow-Origin", value: origin },
            { name: "Access-Control-Allow-Credentials", value: "true" },
          ]
        : [{ name: "Access-Control-Allow-Origin", value: "*" }];
    };
    const fulfill = (requestId, responseCode, responseHeaders, body) =>
      send("Fetch.fulfillRequest", { requestId, responseCode, responseHeaders, ...(body === undefined ? {} : { body }) });
    const proxyPaused = async (params) => {
      const { requestId, request } = params;
      const url = new URL(request.url);
      // 跨端口（dev 的 SSE 默认指 9787）或 dev 代理链一律按请求头判断，不依赖 URL 主机。
      if (request.method === "OPTIONS") {
        return fulfill(requestId, 204, [
          ...corsHeaders(request),
          { name: "Access-Control-Allow-Methods", value: "GET,POST,PUT,PATCH,DELETE,OPTIONS" },
          {
            name: "Access-Control-Allow-Headers",
            value: request.headers?.["Access-Control-Request-Headers"] ?? "content-type,authorization",
          },
          { name: "Access-Control-Max-Age", value: "600" },
        ]);
      }
      const accept = request.headers?.Accept ?? "";
      if (accept.includes("text/event-stream") || url.pathname === "/api/exploration/activity/stream") {
        // 合成 API 的 SSE 是长连接，塞不进一次 fulfillRequest；这里回一个立即结束的空事件流，
        // 并把重连间隔拉到 60s（writeup 场景不依赖实时帧）。
        intercept.sse++;
        return fulfill(requestId, 200, [
          ...corsHeaders(request),
          { name: "Content-Type", value: "text/event-stream" },
          { name: "Cache-Control", value: "no-cache" },
        ], Buffer.from("retry: 60000\n\n").toString("base64"));
      }
      const headers = {};
      for (const [name, value] of Object.entries(request.headers ?? {})) {
        const lower = name.toLowerCase();
        if (["host", "content-length", "connection", "accept-encoding"].includes(lower)) continue;
        headers[lower] = value;
      }
      const upstream = await fetch(`${intercept.base}${url.pathname}${url.search}`, {
        method: request.method,
        headers,
        redirect: "manual",
        ...(request.postData ? { body: request.postData } : {}),
      });
      const body = Buffer.from(await upstream.arrayBuffer());
      const responseHeaders = [...corsHeaders(request)];
      upstream.headers.forEach((value, name) => {
        if (
          ["content-length", "content-encoding", "transfer-encoding", "connection", "keep-alive", "access-control-allow-origin"].includes(name)
        ) {
          return;
        }
        responseHeaders.push({ name, value });
      });
      intercept.proxied.push(`${request.method} ${url.pathname}`);
      return fulfill(requestId, upstream.status, responseHeaders, body.toString("base64"));
    };
    intercept.handler = (params) => {
      proxyPaused(params).catch((err) => {
        const where = `${params?.request?.method ?? "?"} ${params?.request?.url ?? "?"}`;
        intercept.errors.push(`${where}: ${err instanceof Error ? err.message : String(err)}`);
        send("Fetch.failRequest", { requestId: params?.requestId, errorReason: "Failed" }).catch(() => {});
      });
    };
  }

  await send("Runtime.enable");
  await send("Page.enable");
  await send("Network.enable");
  if (intercept) await send("Fetch.enable", { patterns: [{ urlPattern: "*://*/api/*", requestStage: "Request" }] });
  await send("Network.setCookie", { name: "artex_token", value: token, url: `${new URL(pageUrl).origin}/`, path: "/" });
  await send("Page.addScriptToEvaluateOnNewDocument", {
    source: `(() => {
      try { localStorage.setItem("artex_token", ${JSON.stringify(token)}); } catch {}
      try {
        Object.defineProperty(navigator, "clipboard", {
          configurable: true,
          value: {
            writeText: (text) => { (window.__syntheticClipboard ||= []).push(String(text)); return Promise.resolve(); },
            readText: () => Promise.resolve(""),
          },
        });
      } catch {}
    })();`,
  });
  await send("Emulation.setDeviceMetricsOverride", { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
  await send("Page.navigate", { url: pageUrl });

  const evalJS = async (expression) => {
    const res = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
    if (res.exceptionDetails) throw new Error(`JS error: ${res.exceptionDetails.text}`);
    return res.result?.value;
  };

  const bodyText = () => evalJS(`document.body ? document.body.innerText : ""`);

  const waitForText = async (needle, timeoutMs = 15000) => {
    const start = Date.now();
    while (Date.now() - start < timeoutMs) {
      if (await evalJS(`document.body ? document.body.innerText.includes(${JSON.stringify(needle)}) : false`)) return;
      await sleep(150);
    }
    throw new Error(`等待文本超时：${needle}`);
  };

  const clickButtonByText = async (label) => {
    const clicked = await evalJS(`(() => {
      const btn = [...document.querySelectorAll("button")].find((b) => (b.textContent || "").trim().startsWith(${JSON.stringify(label)}));
      if (!btn) return false;
      btn.click();
      return true;
    })()`);
    if (!clicked) throw new Error(`未找到按钮：${label}`);
  };

  const close = () => {
    try {
      ws.close();
    } catch {}
    try {
      proc.kill();
    } catch {}
    try {
      fs.rmSync(userDataDir, { recursive: true, force: true });
    } catch {}
  };

  return { send, evalJS, bodyText, waitForText, clickButtonByText, consoleErrors, externalHosts, intercept, close };
}

async function runProgressFlow(ctx, cdp) {
  const { args, state, apiBase, pageUrl, check, need, control, fetchJson } = ctx;
  await check("next-hits-synthetic-api", "Next dev 的请求到达合成 API", async () => {
    const taskPath = `GET /api/tasks/${args.task}`;
    const deadline = Date.now() + 15000;
    while (Date.now() < deadline && !state.paths.has(taskPath)) await sleep(200);
    need(state.requests > 0, "合成 API 未收到请求：Next dev 可能未以 AUTOPENTEST_API 指向本端口（NEXT_PUBLIC_MOCK=1 / NEXT_EXPORT=1 也会导致此现象）");
    need(state.paths.has(taskPath), `未收到 ${taskPath}；实际：${[...state.paths].slice(0, 8).join(" | ")}`);
    return `${state.requests} 个请求`;
  });

  await check("fixture-history-old-page", "fixture：旧页错误只出现在 older page", async () => {
    const first = await fetchJson(
      `${apiBase}/api/exploration/activity/history?task=${args.task}&session=intent%3A9&limit=200&before=0`,
    );
    need(first.has_more === true, `首屏应 has_more=true，实际 ${first.has_more}`);
    need(!first.items.some((i) => i.seq === OLD_PAGE_ERROR_SEQ), "首屏不应包含旧页错误 4102");
    const older = await fetchJson(
      `${apiBase}/api/exploration/activity/history?task=${args.task}&session=intent%3A9&limit=200&before=${LATEST_PAGE_START}`,
    );
    need(older.items.some((i) => i.seq === OLD_PAGE_ERROR_SEQ), "older page 应包含旧页错误 4102");
    return `latest=${first.items.map((i) => i.seq).join(",")} older=${older.items.map((i) => i.seq).join(",")}`;
  });

  await check("fixture-endpoint-shapes", "fixture：关键端点形状可用", async () => {
    const base = `${apiBase}/api`;
    const q = `task=${args.task}`;
    const [graph, tokens, sessions, detail] = await Promise.all([
      fetchJson(`${base}/exploration/graph?${q}`),
      fetchJson(`${base}/exploration/tokens?${q}`),
      fetchJson(`${base}/exploration/main-sessions?${q}`),
      fetchJson(`${base}/exploration/activity/${LATEST_ERROR_SEQ}?${q}`),
    ]);
    need(Array.isArray(graph.nodes) && Array.isArray(graph.edges), "graph 需返回 nodes/edges 数组");
    need(Array.isArray(tokens.workers) && Array.isArray(tokens.sessions) && tokens.total, "tokens 形状不完整");
    need(Array.isArray(sessions.sessions) && typeof sessions.current === "number", "main-sessions 形状不完整");
    need(typeof detail.detail === "string" && detail.detail.length > 0, "activity/:seq 需返回 detail 文本");
    return "graph/tokens/main-sessions/activity";
  });

  try {
    await cdp.waitForText("实时进度", 90000);
    await cdp.waitForText("合成任务（仅验收）", 30000);
  } catch (err) {
    throw new Error(
      `${err.message}；页面 ${pageUrl}（确认 Next dev 以 AUTOPENTEST_API=${apiBase} 与 NEXT_PUBLIC_SSE_BASE=${apiBase} 启动）`,
    );
  }
  await sleep(600);

  await check("task-detail-rendered", "任务详情首屏渲染合成任务且未被重定向", async () => {
    const where = await cdp.evalJS("location.pathname + location.search");
    need(where.includes("/function/tasks/detail"), `页面被重定向到 ${where}`);
    need(where.includes(`id=${args.task}`), `URL 缺少任务 id：${where}`);
    return where;
  });

  await check("progress-stages-visible", "阶段条展示五个阶段，并发与卡住并存", async () => {
    const text = await cdp.bodyText();
    for (const label of ["主指令", "规划", "待领意图", "执行", "产出"]) {
      need(text.includes(label), `缺少阶段：${label}`);
    }
    need(text.includes("2 个循环并发执行"), "执行阶段未显示 2 个并发循环");
    need(text.includes("卡住 2"), "未显示「卡住 2」徽标");
    return "5 阶段 + 2 并发 + 2 卡住";
  });

  await check("view-toggle-and-missing-log-reminder", "阶段/Work Agent 切换与缺日志通用提醒", async () => {
    await cdp.clickButtonByText("阶段");
    await cdp.clickButtonByText("Work Agent");
    await cdp.waitForText("缺日志阻塞 #7", 8000);
    const text = await cdp.bodyText();
    need(text.includes("原因未确认（未找到对应日志）"), "缺日志 blocked 未显示通用提醒");
    need(text.includes("执行中"), "Work Agent 列表缺少执行中状态");
    return "Work Agent 列表可见";
  });

  await check("blocked-log-precise-highlight", "卡点日志定位到最新错误 seq 4242", async () => {
    const clicked = await cdp.evalJS(`(() => {
      const btn = [...document.querySelectorAll("button")].find((b) => {
        if (!(b.textContent || "").includes("日志")) return false;
        const row = b.closest("div");
        return Boolean(row && (row.textContent || "").includes("最新错误阻塞 #9"));
      });
      if (!btn) return false;
      btn.click();
      return true;
    })()`);
    need(clicked, "未找到 #9 行的「日志」按钮（进度模型 agent.log 目前恒为 null，功能待实现）");
    await sleep(800);
    const hit = await cdp.evalJS(`Boolean(
      document.querySelector('[data-log-focus-seq="${LATEST_ERROR_SEQ}"], [data-activity-seq="${LATEST_ERROR_SEQ}"], [data-seq="${LATEST_ERROR_SEQ}"], [data-highlight-seq="${LATEST_ERROR_SEQ}"]') ||
      [...document.querySelectorAll("[aria-current]")].some((el) => (el.textContent || "").includes("合成最新错误"))
    )`);
    need(hit, `点击日志后未发现 seq ${LATEST_ERROR_SEQ} 的高亮标记（需产品提供可测属性）`);
    return `seq ${LATEST_ERROR_SEQ}`;
  });

  await check("stale-snapshot-on-stats-500", "单关键 API 500 时保留旧快照并标记过期", async () => {
    await cdp.clickButtonByText("阶段");
    await sleep(300);
    await control({ op: "stats-fail", value: true });
    await cdp.waitForText("数据过期", 20000);
    const text = await cdp.bodyText();
    need(text.includes("2 个循环并发执行"), "过期后阶段数据丢失");
    await control({ op: "stats-fail", value: false });
    await cdp.waitForText("已同步", 20000);
    return "过期 → 恢复";
  });

  await check("sse-live-activity", "SSE 连通并实时追加活动", async () => {
    need(
      state.sseConnections > 0,
      `没有 EventSource 连到合成 API；检查 Next dev 是否带 NEXT_PUBLIC_SSE_BASE=${apiBase}`,
    );
    await cdp.evalJS(`(() => {
      const button = [...document.querySelectorAll('button')].find((el) => (el.textContent || '').includes('主 Agent'));
      if (button) button.click();
    })()`);
    await cdp.waitForText("合成主会话：已接收任务指令", 8000);
    const mainRendered = await cdp.evalJS(`document.body.innerText.includes("合成主会话：已接收任务指令")`);
    need(mainRendered, "主会话历史未渲染（会话/transcript 可能仍在实现中）");
    const summary = "合成实时消息：SSE 送达";
    const r = await control({ op: "emit-activity", worker: "mainagent", kind: "text", summary });
    need(r.ok, `emit-activity 失败：${JSON.stringify(r)}`);
    await cdp.waitForText(summary, 12000);
    return `seq=${r.seq}`;
  });

  await check("copy-has-no-synthetic-secrets", "复制入口不复制合成 token/thinking/tool_use", async () => {
    const count = await cdp.evalJS(
      `[...document.querySelectorAll('button[aria-label*="复制"], button[title*="复制"]')].length`,
    );
    need(count > 0, "页面未发现复制入口（可能尚未实现或 aria-label 变更）");
    await cdp.evalJS(`(() => {
      const list = [...document.querySelectorAll('button[aria-label*="复制"], button[title*="复制"]')].slice(0, 10);
      for (const b of list) b.click();
      return list.length;
    })()`);
    await sleep(600);
    const captured = (await cdp.evalJS("window.__syntheticClipboard || []")) ?? [];
    need(captured.length > 0, "点击复制后未捕获到剪贴板写入（注入可能失效）");
    const leaked = captured.filter((t) => SECRET_MARKERS.some((m) => String(t).includes(m)));
    need(leaked.length === 0, `复制内容包含合成敏感标记：${String(leaked[0]).slice(0, 80)}`);
    return `${captured.length} 次写入`;
  });

  for (const width of [1440, 375]) {
    await check(`viewport-${width}-no-overflow`, `${width}px 无横向溢出且进度卡片在视口`, async () => {
      await cdp.send("Emulation.setDeviceMetricsOverride", {
        width,
        height: width > 500 ? 900 : 812,
        deviceScaleFactor: 1,
        mobile: width < 500,
      });
      await sleep(500);
      const overflow = await cdp.evalJS(
        "document.documentElement.scrollWidth - document.documentElement.clientWidth",
      );
      need(overflow <= 2, `横向溢出 ${overflow}px`);
      const text = await cdp.bodyText();
      need(text.includes("实时进度"), "该视口下进度卡片不可见");
      return `overflow=${overflow}`;
    });
  }
}

async function runCommonChecks(ctx, cdp) {
  const { state, check, need } = ctx;
  if (cdp.intercept?.enabled) {
    // 代理是异步的：任何 fulfill 失败都必须落到报告里，不能被 catch 静默吞掉。
    await check("intercept-api-proxy-healthy", "本 tab 的 /api/* 拦截转发无失败", () => {
      need(cdp.intercept.errors.length === 0, cdp.intercept.errors.slice(0, 3).join(" ; "));
      return `${cdp.intercept.proxied.length} 次转发 / SSE ${cdp.intercept.sse}`;
    });
  }
  await check("console-errors", "无未预期的控制台错误", () => {
    const errors = cdp.consoleErrors.filter(
      (e) =>
        !/favicon|500 \(Internal Server Error\)|net::ERR_ABORTED|Warning:|Download the React DevTools|Fast Refresh/.test(
          String(e),
        ),
    );
    need(errors.length === 0, errors.slice(0, 3).join(" ; "));
    return "0";
  });

  await check("no-external-requests", "未访问外部网络", () => {
    const hosts = [...cdp.externalHosts];
    need(hosts.length === 0, `访问了外部主机：${hosts.join(", ")}`);
    return "仅回环";
  });

  await check("unmapped-api-none", "所有被请求的 API 均已映射", () => {
    const missing = [...new Set(state.unmapped)];
    need(missing.length === 0, `未映射：${missing.join(" | ")}`);
    return "无未映射";
  });
}

// --writeup：只验收报告 tab 的 Writeup 展示与候选 flag 人工回填。
// 合成 flag 出现在剪贴板是本场景的预期行为，因此这里不复用进度面板
// 「复制内容不得含合成 flag」的脱敏断言。
async function runWriteupFlow(ctx, cdp) {
  const { args, state, apiBase, check, need, control } = ctx;
  const dialogSelector = `document.querySelector('[data-slot="alert-dialog-content"]')`;
  const clickExact = (label, scope = "document") =>
    cdp.evalJS(`(() => {
      const root = ${scope === "dialog" ? dialogSelector : "document"};
      if (!root) return false;
      const btn = [...root.querySelectorAll("button")].find((b) => (b.textContent || "").trim() === ${JSON.stringify(label)});
      if (!btn) return false;
      btn.click();
      return true;
    })()`);
  const buttonState = (label, scope = "document") =>
    cdp.evalJS(`(() => {
      const root = ${scope === "dialog" ? dialogSelector : "document"};
      if (!root) return { found: false, disabled: null };
      const btn = [...root.querySelectorAll("button")].find((b) => (b.textContent || "").trim() === ${JSON.stringify(label)});
      return btn ? { found: true, disabled: Boolean(btn.disabled) } : { found: false, disabled: null };
    })()`);
  const fillFeedback = (value) =>
    cdp.evalJS(`(() => {
      const el = document.querySelector("#flag-review-feedback");
      if (!el) return false;
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(el, ${JSON.stringify(value)});
      el.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`);

  const postFlagReview = (body) =>
    fetch(`${apiBase}/api/tasks/${encodeURIComponent(args.task)}/flag-review/1`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });

  // Radix TabsTrigger 只在 mousedown 上切换 tab（click 不触发）。先派发冒泡
  // mousedown；若构建只在真实输入上生效，再用 CDP 输入事件在其坐标补点一次。
  const clickTab = async (label) => {
    const rect = await cdp.evalJS(`(() => {
      const btn = [...document.querySelectorAll('[role="tab"]')].find((b) => (b.textContent || "").trim() === ${JSON.stringify(label)});
      if (!btn) return null;
      btn.scrollIntoView({ block: "nearest", inline: "nearest" });
      btn.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true, button: 0 }));
      btn.dispatchEvent(new MouseEvent("mouseup", { bubbles: true, cancelable: true, button: 0 }));
      const r = btn.getBoundingClientRect();
      return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) };
    })()`);
    if (!rect) return false;
    const selectedLabel = () =>
      cdp.evalJS(
        `(() => { const t = document.querySelector('[role="tab"][aria-selected="true"]'); return t ? (t.textContent || "").trim() : ""; })()`,
      );
    await sleep(300);
    if ((await selectedLabel()) === label) return true;
    await cdp.send("Input.dispatchMouseEvent", { type: "mousePressed", x: rect.x, y: rect.y, button: "left", clickCount: 1 });
    await cdp.send("Input.dispatchMouseEvent", { type: "mouseReleased", x: rect.x, y: rect.y, button: "left", clickCount: 1 });
    await sleep(300);
    return (await selectedLabel()) === label;
  };

  await check("synthetic-flag-review-rejects-empty-feedback", "合成端点：打回空反馈与非法 decision 返回 400", async () => {
    const empty = await postFlagReview({ decision: "rejected", feedback: "   " });
    need(empty.status === 400, `空反馈应返回 400，实际 ${empty.status}`);
    const bogus = await postFlagReview({ decision: "maybe", feedback: "x" });
    need(bogus.status === 400, `未知 decision 应返回 400，实际 ${bogus.status}`);
    need(state.flagReview.state === "pending", `拒绝请求不应改状态，实际 ${state.flagReview.state}`);
    need(state.flagReviewPosts.length === 0, "拒绝请求不应记录回填");
    return "400 且状态不变";
  });

  await check("writeup-report-tab", "点「报告」显示 Writeup、模式与候选 flag 复核", async () => {
    const clicked = await clickTab("报告");
    need(clicked, "未找到「报告」tab 按钮");
    const deadline = Date.now() + 20000;
    while (Date.now() < deadline && state.writeupGets === 0) await sleep(200);
    need(
      state.writeupGets > 0,
      `报告页未请求 /api/tasks/${args.task}/writeup（Next dev 可能未以 AUTOPENTEST_API 指向本端口）`,
    );
    // 卡片标题在加载前就渲染，所以等 markdown 正文出现才算数据真正到位。
    await cdp.waitForText("合成 CTF Writeup（仅验收）", 30000);
    const selected = await cdp.evalJS(
      `(() => { const t = document.querySelector('[role="tab"][aria-selected="true"]'); return t ? (t.textContent || "").trim() : ""; })()`,
    );
    need(selected === "报告", `tab 未切到报告，当前选中：${selected}`);
    const text = await cdp.bodyText();
    for (const needle of [
      "合成 CTF Writeup（仅验收）",
      `模式：${WRITEUP_MODE}`,
      SYNTHETIC_FLAG,
      "候选 flag 复核",
      "待人工验证",
      "复制 Writeup（含flag）",
      "复制 flag",
    ]) {
      need(text.includes(needle), `报告页缺少：${needle}`);
    }
    const hasFeedback = await cdp.evalJS(`Boolean(document.querySelector("#flag-review-feedback"))`);
    need(hasFeedback, "pending 复核缺少打回反馈输入框");
    return `gets=${state.writeupGets}`;
  });

  await check("writeup-copy-candidate-flag", "「复制 flag」只复制候选 flag", async () => {
    await cdp.evalJS("window.__syntheticClipboard = []");
    const clicked = await clickExact("复制 flag");
    need(clicked, "未找到「复制 flag」按钮");
    await sleep(400);
    const captured = (await cdp.evalJS("window.__syntheticClipboard || []")) ?? [];
    need(captured.length > 0, "点击复制 flag 后未捕获到剪贴板写入（注入可能失效）");
    const last = String(captured[captured.length - 1]);
    need(last === SYNTHETIC_FLAG, `复制 flag 应精确等于候选 flag，实际 ${last.slice(0, 80)}`);
    return `captured=${captured.length} flag=${last}`;
  });

  await check("writeup-poll-keeps-body", "约 4 秒轮询刷新后正文与候选不丢失", async () => {
    const before = state.writeupGets;
    const started = Date.now();
    need((await cdp.bodyText()).includes("合成 CTF Writeup（仅验收）"), "刷新前正文已丢失");
    const deadline = Date.now() + 12000;
    while (Date.now() < deadline && state.writeupGets <= before) await sleep(200);
    need(state.writeupGets > before, `12s 内没有再次请求 writeup（轮询未生效），gets=${state.writeupGets}`);
    const elapsed = Date.now() - started;
    need(elapsed <= 7000, `轮询间隔应约 4s，实际 ${elapsed}ms`);
    const text = await cdp.bodyText();
    need(text.includes("合成 CTF Writeup（仅验收）"), "刷新后正文丢失");
    need(text.includes(SYNTHETIC_FLAG) && text.includes("候选 flag 复核"), "刷新后候选 flag 复核消失");
    need(!text.includes("加载中…"), "刷新后退回加载态");
    return `elapsed=${elapsed}ms gets=${state.writeupGets - before}`;
  });

  await check("writeup-reject-empty-feedback-blocked", "空反馈时打回按钮禁用且不打开确认框", async () => {
    const trigger = await buttonState("打回并继续解题");
    need(trigger.found, "未找到「打回并继续解题」按钮");
    need(trigger.disabled, "空反馈时打回按钮应为禁用");
    const clicked = await clickExact("打回并继续解题");
    need(clicked, "未找到「打回并继续解题」按钮");
    await sleep(300);
    const opened = await cdp.evalJS(`Boolean(${dialogSelector})`);
    need(!opened, "空反馈不应打开二次确认对话框");
    need(state.flagReviewPosts.length === 0, "空反馈不应产生回填请求");
    return "disabled";
  });

  await check("writeup-reject-with-feedback", "填写反馈后二次确认打回，合成状态变 rejected", async () => {
    const filled = await fillFeedback(WRITEUP_FEEDBACK);
    need(filled, "未找到反馈输入框");
    await sleep(300);
    const trigger = await buttonState("打回并继续解题");
    need(trigger.found && !trigger.disabled, "填写反馈后打回按钮仍不可用");
    const opened = await clickExact("打回并继续解题");
    need(opened, "未找到打回按钮");
    await cdp.waitForText("打回这次候选 flag？", 8000);
    const action = await buttonState("打回并继续解题", "dialog");
    need(action.found && !action.disabled, "确认框内打回按钮缺失或不可用");
    const confirmed = await clickExact("打回并继续解题", "dialog");
    need(confirmed, "点击确认框内打回按钮失败");
    await cdp.waitForText("复核结论：已打回", 20000);
    need(state.flagReview.state === "rejected", `合成状态应为 rejected，实际 ${state.flagReview.state}`);
    const last = state.flagReviewPosts[state.flagReviewPosts.length - 1];
    need(last?.decision === "rejected", `回填决定应为 rejected，实际 ${JSON.stringify(last)}`);
    need(last.feedback === WRITEUP_FEEDBACK, `回填反馈应为填写内容，实际 ${last.feedback}`);
    const text = await cdp.bodyText();
    need(text.includes(WRITEUP_FEEDBACK), "复核结论缺少反馈文本");
    need(text.includes("回填历史"), "缺少回填历史");
    need(!(await cdp.evalJS(`Boolean(document.querySelector("#flag-review-feedback"))`)), "终态仍显示打回输入框");
    return `posts=${state.flagReviewPosts.length}`;
  });

  await check("writeup-reset-then-accept", "reset 回 pending 后二次确认通过", async () => {
    const reset = await control({ op: "reset" });
    need(reset.ok, `reset 失败：${JSON.stringify(reset)}`);
    await cdp.waitForText("待人工验证", 15000);
    const text = await cdp.bodyText();
    need(text.includes("合成 CTF Writeup（仅验收）"), "reset 后正文丢失");
    need(
      !text.includes("复核结论：已打回") && !text.includes("复核结论：平台已通过"),
      "reset 后仍显示旧复核结论",
    );
    const opened = await clickExact("平台已通过");
    need(opened, "未找到「平台已通过」按钮");
    await cdp.waitForText("确认平台已通过？", 8000);
    const dialogText = await cdp.evalJS(`(() => {
      const root = ${dialogSelector};
      return root ? root.innerText : "";
    })()`);
    need(dialogText.includes("系统不会向平台提交或验证 flag"), "确认框缺少「不会向平台提交」说明");
    need(dialogText.includes("取消"), "确认框缺少取消按钮");
    const confirmed = await clickExact("确认平台已通过", "dialog");
    need(confirmed, "点击确认框内「确认平台已通过」失败");
    await cdp.waitForText("复核结论：平台已通过", 20000);
    need(state.flagReview.state === "accepted", `合成状态应为 accepted，实际 ${state.flagReview.state}`);
    const last = state.flagReviewPosts[state.flagReviewPosts.length - 1];
    need(last?.decision === "accepted", `回填决定应为 accepted，实际 ${JSON.stringify(last)}`);
    return `posts=${state.flagReviewPosts.length}`;
  });

  await check("viewport-375-writeup-no-overflow", "375px 报告页无横向溢出且关键信息可见", async () => {
    await cdp.send("Emulation.setDeviceMetricsOverride", {
      width: 375,
      height: 812,
      deviceScaleFactor: 1,
      mobile: true,
    });
    await sleep(500);
    const overflow = await cdp.evalJS("document.documentElement.scrollWidth - document.documentElement.clientWidth");
    need(overflow <= 2, `横向溢出 ${overflow}px`);
    const text = await cdp.bodyText();
    need(text.includes("CTF Writeup"), "375px 下报告卡片不可见");
    need(text.includes(SYNTHETIC_FLAG), "375px 下候选 flag 不可见");
    return `overflow=${overflow}`;
  });
}

async function main() {
  const args = parseArgs(process.argv.slice(2));
  if (args.help) {
    process.stdout.write(
      "用法: node scripts/task-detail-progress-ui-smoke.mjs [--serve-only] [--writeup] [--intercept-api] [--api-port 19879] [--base http://localhost:5174] [--task synthetic]\n" +
        "  --intercept-api  只在本验收 tab 用 CDP Fetch 拦截 /api/* 并改由合成 API 应答（Next dev 可保持真实后端）\n",
    );
    return;
  }
  assertLoopback(args.base);
  if (args.serveOnly) return serveOnly(args);

  const state = createState(args);
  const server = await startApi(state);
  const apiBase = `http://127.0.0.1:${args.apiPort}`;
  const pageUrl = `${args.base}/function/tasks/detail?id=${encodeURIComponent(args.task)}`;
  process.stderr.write(`[synthetic] API ${apiBase}\n[synthetic] page ${pageUrl}\n[synthetic] Next: ${nextCommand(args.apiPort)}\n`);
  if (args.interceptApi) {
    process.stderr.write(`[synthetic] --intercept-api：仅本 tab 的 /api/* 改走 ${apiBase}，Next dev 可继续连真实后端\n`);
  }

  const results = [];
  const record = (id, name, status, detail) => {
    results.push({ id, name, status, detail });
    process.stderr.write(`[${status}] ${id} ${detail ? `- ${String(detail).slice(0, 160)}` : ""}\n`);
  };
  const need = (cond, message) => assert.ok(cond, message);
  const check = async (id, name, fn) => {
    try {
      record(id, name, "PASS", (await fn()) ?? "");
    } catch (err) {
      record(id, name, "FAIL", err instanceof Error ? err.message : String(err));
    }
  };
  const control = async (body) => {
    const r = await fetch(`${apiBase}/__synthetic/control`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    return r.json();
  };
  const fetchJson = async (url) => {
    const r = await fetch(url);
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(`${url} -> ${r.status} ${JSON.stringify(data)}`);
    return data;
  };

  let cdp = null;
  try {
    try {
      const probe = await fetch(args.base, { redirect: "manual" });
      need(probe.status < 500, `Next dev 返回 ${probe.status}`);
    } catch (err) {
      throw new Error(
        `无法访问 Next dev ${args.base}：${err.message}\n先由主会话启动：${nextCommand(args.apiPort)}`,
      );
    }

    cdp = await connectCdp(pageUrl, SYNTHETIC_TOKEN, {
      interceptApi: args.interceptApi,
      apiBase,
    });

    const ctx = { args, state, apiBase, pageUrl, check, need, control, fetchJson };
    if (args.writeup) {
      try {
        await cdp.waitForText("合成任务（仅验收）", 60000);
      } catch (err) {
        throw new Error(
          `${err.message}；页面 ${pageUrl}（确认 Next dev 以 AUTOPENTEST_API=${apiBase} 与 NEXT_PUBLIC_SSE_BASE=${apiBase} 启动）`,
        );
      }
      await sleep(300);
      await runWriteupFlow(ctx, cdp);
    } else {
      await runProgressFlow(ctx, cdp);
    }
    await runCommonChecks(ctx, cdp);
  } catch (err) {
    record("harness-error", "验收脚本自身执行", "FAIL", err instanceof Error ? err.message : String(err));
  } finally {
    try {
      cdp?.close();
    } catch {}
    server.close();
  }

  const summary = {
    pass: results.filter((r) => r.status === "PASS").length,
    fail: results.filter((r) => r.status === "FAIL").length,
  };
  const report = {
    harness: "task-detail-progress-ui-smoke",
    synthetic: true,
    mode: "cdp",
    scenario: args.writeup ? "writeup" : "progress",
    target: { page: pageUrl, taskId: args.task, base: args.base, env: NEXT_ENV_NOTE },
    api: {
      port: args.apiPort,
      base: apiBase,
      requests: state.requests,
      sseConnections: state.sseConnections,
      sseFrames: state.sseFrames,
      unmapped: [...new Set(state.unmapped)],
    },
    writeup: args.writeup
      ? {
          getCount: state.writeupGets,
          flagReviewState: state.flagReview.state,
          posts: state.flagReviewPosts.map((p) => ({ ...p })),
        }
      : undefined,
    fixtures: FIXTURE_SUMMARY,
    intercept: args.interceptApi
      ? {
          enabled: true,
          note: "CDP Fetch 只拦截本验收 tab 的 /api/*，SSE 回空事件流，Next dev 无需重启",
          proxied: cdp?.intercept?.proxied.length ?? 0,
          sse: cdp?.intercept?.sse ?? 0,
          errors: cdp?.intercept?.errors ?? [],
        }
      : undefined,
    nextCommand: nextCommand(args.apiPort),
    checks: results,
    summary,
    ok: summary.fail === 0,
  };
  process.stdout.write(`${JSON.stringify(report, null, 2)}\n`);
  process.exitCode = report.ok ? 0 : 1;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((err) => {
    process.stdout.write(
      `${JSON.stringify(
        {
          harness: "task-detail-progress-ui-smoke",
          synthetic: true,
          ok: false,
          checks: [{ id: "harness-error", name: "验收脚本自身执行", status: "FAIL", detail: err.message }],
          summary: { pass: 0, fail: 1 },
        },
        null,
        2,
      )}\n`,
    );
    process.exitCode = 1;
  });
}
