// 全局填表副驾的前端 API client 与 SSE 事件解析（P2/P3，合同见
// docs/plans/2026-11-26-sidebar-form-assistant-impl.md §2 与 server/sidebar_assistant_api.go DTO）。
// 本文件会被 Node --experimental-strip-types 单测直接加载：顶层不得导入 @/ 别名
// 或任何带副作用的浏览器模块；纯解析/归约函数必须保持可独立执行。

import type { FieldValue, FormField, FormProposal, FormTarget } from "../components/assistant/form-contract";

// ---------- 冻结合同类型（与后端 Go DTO 逐字对齐） ----------

export type SidebarEventType =
  | "run_started"
  | "text"
  | "tool_started"
  | "tool_finished"
  | "proposal"
  | "error"
  | "run_finished";

export type SidebarEventEnvelope = {
  eventId: string;
  seq: number;
  runId: string;
  type: SidebarEventType;
  payload: unknown;
};

export type SidebarEventTypeString = string;

export const SIDEBAR_EVENT_TYPES: readonly SidebarEventType[] = [
  "run_started",
  "text",
  "tool_started",
  "tool_finished",
  "proposal",
  "error",
  "run_finished",
];

// ---------- 会话/消息/run/图片（P2 后端 DTO 的前端形状；多余字段容忍、缺省容忍） ----------

export type SidebarConversation = {
  id: string;
  title: string;
  createdAt?: string;
  updatedAt?: string;
};

export type SidebarMessage = {
  id: string;
  role: "user" | "assistant";
  text: string;
  imageIds?: string[];
  createdAt?: string;
};

export type SidebarRunStatus = "queued" | "running" | "completed" | "failed" | "cancelled";

export type SidebarRun = {
  id: string;
  conversationId?: string;
  status: SidebarRunStatus;
  error?: string;
};

export type SidebarImage = {
  id: string;
  mime?: string;
  sizeBytes?: number;
  // 后端 uploadSidebarImage 返回的是 snake_case 的 size_bytes。
  size_bytes?: number;
  width?: number;
  height?: number;
};

export type SendMessageInput = {
  clientMessageId: string;
  target: FormTarget;
  baseRevision: string;
  fields: FormField[];
  context: Record<string, FieldValue>;
  text: string;
  imageIds: string[];
  /** 0 = 跟随全局模型（合同 §2 的 llm_profile_id）。 */
  llmProfileId?: number;
};

export type SendMessageResult = { messageId: string; runId: string };

export type ProposalReceiptStatus = "applied" | "discarded";

// ---------- 错误 ----------

export class SidebarAPIError extends Error {
  status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = "SidebarAPIError";
    this.status = status;
  }
}

// ---------- 鉴权与请求基座 ----------
// api.ts 的 http() 不在 P2 白名单内，这里保持等价行为的最小副本：
// 同一 localStorage key（artex_token）、同样的 401 清理与 /login 跳转。

function authToken(): string | null {
  if (typeof window === "undefined") return null;
  return window.localStorage.getItem("artex_token");
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const token = authToken();
  const hasJSONBody = init?.body !== undefined && !(init.body instanceof FormData) && typeof init.body === "string";
  const r = await fetch(`/api/sidebar-assistant${path}`, {
    ...init,
    headers: {
      ...(hasJSONBody ? { "Content-Type": "application/json" } : {}),
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...(init?.headers as Record<string, string> | undefined),
    },
  });
  if (r.status === 401) {
    if (typeof window !== "undefined") {
      window.localStorage.removeItem("artex_token");
      // 与 lib/api.ts 的 401 清理一致：cookie 清理必须走 document.cookie（无封装可用）。
      // biome-ignore lint/suspicious/noDocumentCookie: 与 api.ts 保持同一 401 语义
      document.cookie = "artex_token=; path=/; max-age=0";
      window.location.href = "/login";
    }
    throw new SidebarAPIError(401, "未授权");
  }
  if (!r.ok) {
    const fallback = `${init?.method ?? "GET"} ${path}: ${r.status}`;
    let message = fallback;
    try {
      const body = (await r.json()) as { error?: unknown };
      if (typeof body.error === "string" && body.error.trim()) message = body.error.trim();
    } catch {
      // 非 JSON 错误响应时保留状态码兜底文案。
    }
    throw new SidebarAPIError(r.status, message);
  }
  if (r.status === 204) return undefined as T;
  return (await r.json()) as T;
}

function listOf<T>(value: { items?: T[] | null } | null | undefined): T[] {
  return Array.isArray(value?.items) ? (value?.items as T[]) : [];
}

// ---------- 会话与消息 ----------

export const sidebarAssistant = {
  listConversations: async (): Promise<SidebarConversation[]> =>
    listOf<SidebarConversation>(await request<{ items?: SidebarConversation[] }>("/conversations")),
  // POST /conversations 返回 {conversation: conv}（201）；不解包会把 undefined
  // 当会话 ID，后续发送消息全部 404（SFA-P6-01）。缺 conversation 直接报错，不返回半截对象。
  createConversation: async (title?: string): Promise<SidebarConversation> => {
    const result = await request<{ conversation?: SidebarConversation }>("/conversations", {
      method: "POST",
      body: JSON.stringify({ title: title ?? "" }),
    });
    const conversation = result.conversation;
    if (!conversation || typeof conversation.id !== "string" || !conversation.id) {
      throw new SidebarAPIError(0, "新建会话响应缺少 conversation 字段");
    }
    return conversation;
  },
  // GET /conversations/{id} 返回 {conversation, messages, images} 包装，同样解包。
  getConversation: async (id: string): Promise<SidebarConversation> => {
    const result = await request<{ conversation?: SidebarConversation }>(`/conversations/${encodeURIComponent(id)}`);
    const conversation = result.conversation;
    if (!conversation || typeof conversation.id !== "string" || !conversation.id) {
      throw new SidebarAPIError(0, "会话响应缺少 conversation 字段");
    }
    return conversation;
  },
  deleteConversation: (id: string): Promise<unknown> =>
    request<unknown>(`/conversations/${encodeURIComponent(id)}`, { method: "DELETE" }),
  listMessages: async (id: string): Promise<SidebarMessage[]> =>
    listOf<SidebarMessage>(
      await request<{ items?: SidebarMessage[] }>(`/conversations/${encodeURIComponent(id)}/messages`),
    ),
  sendMessage: (id: string, input: SendMessageInput): Promise<SendMessageResult> => {
    // 合同 §2 的请求键名（clientMessageId/target/baseRevision/fields/context/text/imageIds/llm_profile_id）逐字使用。
    const body = {
      clientMessageId: input.clientMessageId,
      target: input.target,
      baseRevision: input.baseRevision,
      fields: input.fields,
      context: input.context,
      text: input.text,
      imageIds: input.imageIds,
      llm_profile_id: input.llmProfileId ?? 0,
    };
    return request<SendMessageResult>(`/conversations/${encodeURIComponent(id)}/messages`, {
      method: "POST",
      body: JSON.stringify(body),
    });
  },
  // GET /runs/{id} 返回 {run, proposals} 包装；这里只解出 run（重连续传前查终态用）。
  getRun: async (runId: string): Promise<SidebarRun> => {
    const result = await request<{ run?: SidebarRun } | SidebarRun>(`/runs/${encodeURIComponent(runId)}`);
    const run = (result as { run?: SidebarRun }).run ?? result;
    if (!run || typeof (run as SidebarRun).id !== "string") {
      throw new SidebarAPIError(0, "运行响应缺少 run 字段");
    }
    return run as SidebarRun;
  },
  // 后端返回 {run, cancelled}；cancelled=true 表示运行已即时终态，false 表示
  // 仍在收尾，等 SSE run_finished。
  cancelRun: (runId: string): Promise<{ run?: SidebarRun; cancelled?: boolean }> =>
    request<{ run?: SidebarRun; cancelled?: boolean }>(`/runs/${encodeURIComponent(runId)}/cancel`, {
      method: "POST",
      body: "{}",
    }),
  uploadImage: async (conversationId: string, file: File): Promise<SidebarImage> => {
    const fd = new FormData();
    fd.append("file", file);
    const result = await request<{ image?: SidebarImage } | SidebarImage>(
      `/conversations/${encodeURIComponent(conversationId)}/images`,
      { method: "POST", body: fd },
    );
    const image = (result as { image?: SidebarImage }).image ?? (result as SidebarImage);
    if (!image || typeof image.id !== "string" || !image.id) {
      throw new SidebarAPIError(0, "上传响应缺少图片句柄");
    }
    return image;
  },
  getImageBlob: async (conversationId: string, imageId: string): Promise<Blob> => {
    const token = authToken();
    const r = await fetch(
      `/api/sidebar-assistant/conversations/${encodeURIComponent(conversationId)}/images/${encodeURIComponent(imageId)}`,
      { headers: token ? { Authorization: `Bearer ${token}` } : {} },
    );
    if (!r.ok) throw new SidebarAPIError(r.status, `读取图片失败(${r.status})`);
    return r.blob();
  },
  deleteImage: (conversationId: string, imageId: string): Promise<unknown> =>
    request<unknown>(`/conversations/${encodeURIComponent(conversationId)}/images/${encodeURIComponent(imageId)}`, {
      method: "DELETE",
    }),
  // 仅用户应用/丢弃状态回执；绝不携带业务保存指令（合同 §2）。
  patchProposal: (proposalId: string, status: ProposalReceiptStatus): Promise<unknown> =>
    request<unknown>(`/proposals/${encodeURIComponent(proposalId)}`, {
      method: "PATCH",
      body: JSON.stringify({ status }),
    }),
};

// ---------- SSE 路径 ----------

/** SSE 事件流路径；after 为断点续传游标（上次收到的最大 seq）。 */
export function runEventsPath(runId: string, after?: number): string {
  const base = `/sidebar-assistant/runs/${encodeURIComponent(runId)}/events`;
  return after === undefined ? base : `${base}?after=${String(after)}`;
}

// ---------- 帧解析：信封 ----------

export type EnvelopeParseResult = { ok: true; event: SidebarEventEnvelope } | { ok: false; error: string };

function isEventType(value: unknown): value is SidebarEventType {
  return typeof value === "string" && (SIDEBAR_EVENT_TYPES as readonly string[]).includes(value);
}

/** 校验并解析一个 SSE data 帧里的事件信封；合同字段缺失/类型不符一律拒绝。 */
export function parseEventEnvelope(raw: string): EnvelopeParseResult {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return { ok: false, error: "事件帧不是合法 JSON" };
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    return { ok: false, error: "事件信封必须是对象" };
  }
  const env = parsed as Record<string, unknown>;
  if (typeof env.eventId !== "string" || !env.eventId) return { ok: false, error: "缺少 eventId" };
  if (typeof env.seq !== "number" || !Number.isInteger(env.seq) || env.seq < 0) {
    return { ok: false, error: "seq 非法" };
  }
  if (typeof env.runId !== "string" || !env.runId) return { ok: false, error: "缺少 runId" };
  if (!isEventType(env.type)) return { ok: false, error: `未知事件类型：${String(env.type)}` };
  return {
    ok: true,
    event: {
      eventId: env.eventId,
      seq: env.seq,
      runId: env.runId,
      type: env.type,
      // payload 形状随事件类型而异，这里只透传，由各自的提取函数校验。
      payload: env.payload ?? null,
    },
  };
}

// ---------- SSE 帧解析：字节 → 行 → 事件 ----------
// 覆盖：分块 UTF-8（TextDecoder stream 模式）、CRLF、多行 data、注释心跳、坏帧容错。

export function createSSEDecoder() {
  const decoder = new TextDecoder("utf-8");
  return {
    /** 流式解码：多字节字符跨块时保留内部状态，不产生替换符。 */
    decode(bytes: Uint8Array): string {
      return decoder.decode(bytes, { stream: true });
    },
    /** 流结束时的收尾解码（清空内部 pending 字节）。 */
    end(): string {
      return decoder.decode();
    },
  };
}

export type SSEFrameResult = { ok: true; event: SidebarEventEnvelope } | { ok: false; error: string };

export function createSSEFrameParser() {
  let buffer = "";
  let dataLines: string[] = [];

  function dispatch(): SSEFrameResult | null {
    const dataLinesSnapshot = dataLines;
    dataLines = [];
    if (dataLinesSnapshot.length === 0) return null;
    return parseEventEnvelope(dataLinesSnapshot.join("\n"));
  }

  function consumeLine(line: string): SSEFrameResult | null {
    // 统一容忍 CRLF：行内尾随 \r 在这里剥掉。
    const clean = line.endsWith("\r") ? line.slice(0, -1) : line;
    if (clean === "") return dispatch();
    if (clean.startsWith(":")) return null; // 注释/心跳
    const colon = clean.indexOf(":");
    const field = colon < 0 ? clean : clean.slice(0, colon);
    const value = colon < 0 ? "" : clean.slice(colon + 1).replace(/^ /, "");
    if (field === "data") dataLines.push(value);
    // event:/id:/retry: 与信封重复，忽略；信封自带的 seq/runId 是唯一事实源。
    return null;
  }

  return {
    /** 推入一段已解码文本，返回其中完整帧的解析结果（含坏帧错误，不中断后续解析）。 */
    push(chunk: string): SSEFrameResult[] {
      buffer += chunk;
      const results: SSEFrameResult[] = [];
      const lines = buffer.split("\n");
      buffer = lines.pop() ?? "";
      for (const line of lines) {
        const result = consumeLine(line);
        if (result) results.push(result);
      }
      return results;
    },
    /** 流正常结束时调用；服务端总会补空行，这里只兜底未终止的最后一帧。 */
    flush(): SSEFrameResult[] {
      const pending = buffer;
      buffer = "";
      const result = consumeLine(pending);
      const final = dispatch();
      const results: SSEFrameResult[] = [];
      if (result) results.push(result);
      if (final) results.push(final);
      return results;
    },
  };
}

// ---------- run 事件状态归约 ----------
// 去重 seq、忽略旧 run 的晚到事件、error 记录、run_finished 终态封口。

export type RunEventAccumulator = {
  runId: string;
  events: SidebarEventEnvelope[];
  /** 已收到的最大 seq；重连时作为 ?after= 游标。旧 run 的 seq 不计入。 */
  lastSeq: number;
  seenSeqs: ReadonlySet<number>;
  runFinished: boolean;
  /** error 事件的首次内容；传输层错误不写这里（由 streamRunEvents 返回值承载）。 */
  errorMessage: string | null;
};

export function createRunEventAccumulator(runId: string): RunEventAccumulator {
  return { runId, events: [], lastSeq: 0, seenSeqs: new Set(), runFinished: false, errorMessage: null };
}

export type IngestReason = "accepted" | "duplicate_seq" | "stale_run" | "after_finished";

export function ingestEnvelope(
  acc: RunEventAccumulator,
  envelope: SidebarEventEnvelope,
): { acc: RunEventAccumulator; accepted: boolean; reason: IngestReason } {
  // 旧 run 的晚到事件：既不展示，也不推进续传游标（污染 after 会导致新 run 丢事件）。
  if (envelope.runId !== acc.runId) return { acc, accepted: false, reason: "stale_run" };
  // 终态封口：run_finished 之后到达的事件一律忽略（终态不能复活）。
  if (acc.runFinished) return { acc, accepted: false, reason: "after_finished" };
  if (acc.seenSeqs.has(envelope.seq)) return { acc, accepted: false, reason: "duplicate_seq" };

  const events = [...acc.events, envelope];
  const seenSeqs = new Set(acc.seenSeqs);
  seenSeqs.add(envelope.seq);
  const next: RunEventAccumulator = {
    runId: acc.runId,
    events,
    lastSeq: Math.max(acc.lastSeq, envelope.seq),
    seenSeqs,
    runFinished: acc.runFinished || envelope.type === "run_finished",
    errorMessage: acc.errorMessage,
  };
  if (envelope.type === "error" && next.errorMessage === null) {
    next.errorMessage = eventErrorText(envelope) || "运行出错";
  }
  return { acc: next, accepted: true, reason: "accepted" };
}

// ---------- 事件载荷提取 ----------
// text → { text: string }；tool_started/tool_finished → { tool?: string, summary?: string }；
// error → { error: string }；proposal → FormProposal。形状来自合同 §2；提取失败一律返回空/null（fail-closed）。

export function eventText(envelope: SidebarEventEnvelope): string {
  const payload = envelope.payload;
  if (typeof payload === "object" && payload !== null && !Array.isArray(payload)) {
    const text = (payload as { text?: unknown }).text;
    if (typeof text === "string") return text;
  }
  return "";
}

// 后端 error 事件载荷是 {message}（server/sidebar_assistant_api.go finalize），
// 其他路径沿用 {error}；两个键都兼容，不丢失具体错误信息。
export function eventErrorText(envelope: SidebarEventEnvelope): string {
  const payload = envelope.payload;
  if (typeof payload === "object" && payload !== null && !Array.isArray(payload)) {
    const raw = payload as Record<string, unknown>;
    for (const key of ["error", "message"]) {
      const value = raw[key];
      if (typeof value === "string" && value.trim()) return value.trim();
    }
  }
  return "";
}

// ---------- run 终态与提案可应用性（SFA-P3-05） ----------
// 提案仅在所属 runId 成功完成（completed）后才允许应用；
// cancelled/failed 的运行其提案一律不可应用（残缺结果会污染表单）。

export type RunTerminalOutcome = "completed" | "cancelled" | "failed";

/** 从 run_finished 事件提取终态；payload.status 缺失或不在终态枚举时返回 null。 */
export function runFinishedOutcome(envelope: SidebarEventEnvelope): RunTerminalOutcome | null {
  if (envelope.type !== "run_finished") return null;
  const payload = envelope.payload;
  if (typeof payload !== "object" || payload === null || Array.isArray(payload)) return null;
  const status = (payload as { status?: unknown }).status;
  if (status === "completed" || status === "cancelled" || status === "failed") return status;
  return null;
}

/** run 终态裁决：只有 completed 允许应用其提案；未完成/cancelled/failed 一律拒绝。 */
export function runOutcomeAllowsApply(outcome: RunTerminalOutcome | null | undefined): boolean {
  return outcome === "completed";
}

export type ProposalApplyGateResult =
  | { ok: true }
  | { ok: false; reason: "run_not_completed" | "run_cancelled" | "run_failed" };

/**
 * 提案应用入口的门控裁决（SFA-P3-05）：applyProposal 在任何表单写入之前调用，
 * 拒绝即零写入；reason 与后端/卡片文案键逐字对齐。
 */
export function proposalApplyGate(outcome: RunTerminalOutcome | undefined): ProposalApplyGateResult {
  if (outcome === "completed") return { ok: true };
  if (outcome === "cancelled") return { ok: false, reason: "run_cancelled" };
  if (outcome === "failed") return { ok: false, reason: "run_failed" };
  return { ok: false, reason: "run_not_completed" };
}

/**
 * 提案卡的展示态归约（SFA-P3-05）：cancelled/failed → stale（作废）；
 * run 尚未到终态（运行中/记账缺失）→ runPending（等待 completed，期间同样禁用应用）。
 */
export function proposalApplyState(outcome: RunTerminalOutcome | undefined): { stale: boolean; runPending: boolean } {
  if (outcome === undefined) return { stale: false, runPending: true };
  return { stale: !runOutcomeAllowsApply(outcome), runPending: false };
}

const PROPOSAL_BASES: readonly string[] = ["extracted", "transformed", "inferred", "user_edited"];

function isFormTargetShape(value: unknown): value is FormTarget {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const t = value as Record<string, unknown>;
  return (
    typeof t.pageKey === "string" &&
    typeof t.formKey === "string" &&
    typeof t.instanceId === "string" &&
    !!t.instanceId &&
    typeof t.label === "string" &&
    typeof t.route === "string"
  );
}

/** 从 proposal 事件提取 FormProposal；任何字段形状不符都返回 null（fail-closed，不产出半截提案）。 */
export function extractProposalPayload(envelope: SidebarEventEnvelope): FormProposal | null {
  if (envelope.type !== "proposal") return null;
  const payload = envelope.payload;
  if (typeof payload !== "object" || payload === null || Array.isArray(payload)) return null;
  const raw = payload as Record<string, unknown>;
  if (typeof raw.id !== "string" || !raw.id) return null;
  if (!isFormTargetShape(raw.target)) return null;
  if (typeof raw.baseRevision !== "string") return null;
  if (!Array.isArray(raw.fields)) return null;
  const fields: FormProposal["fields"] = [];
  for (const item of raw.fields) {
    if (typeof item !== "object" || item === null || Array.isArray(item)) return null;
    const f = item as Record<string, unknown>;
    if (typeof f.fieldId !== "string" || !f.fieldId) return null;
    if (!("originalValue" in f) || !("suggestedValue" in f)) return null;
    if (!Array.isArray(f.sourceIds) || f.sourceIds.some((s) => typeof s !== "string")) return null;
    if (typeof f.basis !== "string" || !PROPOSAL_BASES.includes(f.basis)) return null;
    fields.push({
      fieldId: f.fieldId,
      originalValue: f.originalValue as FieldValue,
      suggestedValue: f.suggestedValue as FieldValue,
      sourceIds: f.sourceIds as string[],
      basis: f.basis as FormProposal["fields"][number]["basis"],
    });
  }
  return {
    id: raw.id,
    runId: envelope.runId,
    target: raw.target,
    baseRevision: raw.baseRevision,
    fields,
    status: "pending",
  };
}

// ---------- 展示辅助（纯函数） ----------

/** run 的已产出文本：按 seq 顺序拼接全部 text 事件。 */
export function runTextOf(events: readonly SidebarEventEnvelope[]): string {
  return events
    .filter((e) => e.type === "text")
    .map(eventText)
    .join("");
}

// ---------- 工具活动卡（P3） ----------
// tool_started/tool_finished 的展示归约：只提取白名单字段（tool/summary/status|state/
// durationMs|duration_ms/error），payload 其余键一律丢弃——chain-of-thought/隐藏思维
// 与未脱敏原始日志在结构上就无法进入卡片。

export type ToolCallStatus = "running" | "ok" | "failed" | "blocked";

export type ToolEventInfo = {
  tool: string;
  summary: string;
  status: ToolCallStatus;
  durationMs: number | null;
  error: string;
  /** 后端 tool_finished 载荷 loginWall === true：命中登录墙，展示引导而非普通错误。 */
  loginWall: boolean;
};

export type ToolActivityCard = {
  /** 唯一渲染键：配对卡用 `s{startedSeq}`，无起点的独立完成卡用 `f{finishedSeq}`。 */
  key: string;
  tool: string;
  summary: string;
  status: ToolCallStatus;
  durationMs: number | null;
  error: string;
  loginWall: boolean;
  startedSeq: number | null;
  finishedSeq: number | null;
};

const TOOL_FINISH_STATUSES: readonly ToolCallStatus[] = ["ok", "failed", "blocked"];

function isToolFinishStatus(value: unknown): value is ToolCallStatus {
  return typeof value === "string" && (TOOL_FINISH_STATUSES as readonly string[]).includes(value);
}

// 后端 tool_started 的 input 是脱敏摘要对象（SidebarToolEventInput：{url}/{query}/{codeChars}），
// 没有 summary 字符串时由它拼展示摘要；只取标量键，长度兜底截断。
function toolInputSummary(input: unknown): string {
  if (typeof input !== "object" || input === null || Array.isArray(input)) return "";
  const parts: string[] = [];
  for (const [key, value] of Object.entries(input as Record<string, unknown>)) {
    if (typeof value === "string" && value) parts.push(`${key}: ${value}`);
    else if (typeof value === "number" && Number.isFinite(value)) parts.push(`${key}: ${value}`);
    else if (typeof value === "boolean") parts.push(`${key}: ${value}`);
    if (parts.length >= 4) break;
  }
  const joined = parts.join("; ");
  return joined.length > 200 ? `${joined.slice(0, 200)}…` : joined;
}

/**
 * 提取单个工具事件的展示信息（对齐后端真实载荷，agent/sidebar_assistant.go）：
 * - tool_started：summary 字符串优先，否则由脱敏 input 对象拼摘要；status 恒为 running。
 * - tool_finished：status/state ∈ ok|failed|blocked 优先；否则 ok === false 判 failed
 *   （即使没有 error 字符串也不误判 ok）；再否则按 error 文案回退；无信号默认 ok。
 * - loginWall === true 单独标记，供 UI 展示登录墙引导。
 */
export function eventToolInfo(envelope: SidebarEventEnvelope): ToolEventInfo {
  const info: ToolEventInfo = {
    tool: "工具",
    summary: "",
    status: "ok",
    durationMs: null,
    error: "",
    loginWall: false,
  };
  const payload = envelope.payload;
  if (typeof payload !== "object" || payload === null || Array.isArray(payload)) return info;
  const raw = payload as Record<string, unknown>;
  if (typeof raw.tool === "string" && raw.tool) info.tool = raw.tool;
  if (typeof raw.summary === "string") info.summary = raw.summary;
  if (!info.summary && envelope.type === "tool_started") info.summary = toolInputSummary(raw.input);
  if (typeof raw.error === "string") info.error = raw.error.trim();
  if (raw.loginWall === true) info.loginWall = true;
  for (const key of ["durationMs", "duration_ms"]) {
    const value = raw[key];
    if (typeof value === "number" && Number.isFinite(value) && value >= 0) {
      info.durationMs = value;
      break;
    }
  }
  if (envelope.type === "tool_started") {
    info.status = "running";
    return info;
  }
  for (const key of ["status", "state"]) {
    if (isToolFinishStatus(raw[key])) {
      info.status = raw[key] as ToolCallStatus;
      return info;
    }
  }
  if (raw.ok === false) return { ...info, status: "failed" };
  return { ...info, status: info.error ? "failed" : "ok" };
}

/**
 * 把 run 的全部事件归约为工具活动卡：tool_finished 与同名工具最近一次未配对的
 * tool_started 配对（摘要/耗时/状态写回该卡）；没有起点的完成事件成独立卡；
 * 没等到完成的 started 保持 running（运行结束后由 UI 标「未完成」）。
 */
export function reduceToolActivities(events: readonly SidebarEventEnvelope[]): ToolActivityCard[] {
  const ordered = [...events].sort((a, b) => a.seq - b.seq);
  const cards: ToolActivityCard[] = [];
  const open = new Map<string, ToolActivityCard>();
  for (const e of ordered) {
    if (e.type === "tool_started") {
      const info = eventToolInfo(e);
      const card: ToolActivityCard = {
        key: `s${e.seq}`,
        tool: info.tool,
        summary: info.summary,
        status: "running",
        durationMs: null,
        error: "",
        loginWall: info.loginWall,
        startedSeq: e.seq,
        finishedSeq: null,
      };
      cards.push(card);
      open.set(info.tool, card);
      continue;
    }
    if (e.type === "tool_finished") {
      const info = eventToolInfo(e);
      const pending = open.get(info.tool);
      if (pending) {
        open.delete(info.tool);
        pending.status = info.status;
        pending.durationMs = info.durationMs;
        pending.error = info.error;
        pending.loginWall = info.loginWall;
        if (info.summary) pending.summary = info.summary;
        pending.finishedSeq = e.seq;
        continue;
      }
      cards.push({
        key: `f${e.seq}`,
        tool: info.tool,
        summary: info.summary,
        status: info.status,
        durationMs: info.durationMs,
        error: info.error,
        loginWall: info.loginWall,
        startedSeq: null,
        finishedSeq: e.seq,
      });
    }
  }
  return cards;
}

/** ms 展示：不足 1 秒显示毫秒，否则一位小数秒。 */
export function formatToolDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return "";
  return ms < 1000 ? `${Math.round(ms)}ms` : `${(ms / 1000).toFixed(1)}s`;
}

// ---------- 登录墙（P3） ----------
// 工具抓取遇到 401/403/登录页时，明确引导用户改走「粘贴正文 / 上传截图」，
// 绝不暗示助手会重试登录或使用平台凭据。

const LOGIN_WALL_PATTERN =
  /(?:^|\D)(401|403)(?:\D|$)|unauthorized|forbidden|sign[- ]?in|log[- _]?in|login (?:required|page|wall)|authentication required|需要登录|请登录|请先登录|登录页|登入|访问被拒|权限不足/i;

export function isLoginWallText(text: string): boolean {
  return LOGIN_WALL_PATTERN.test(text);
}

export const LOGIN_WALL_GUIDANCE =
  "目标页面需要登录或拒绝了匿名访问。助手不会重试登录，也不会使用平台凭据；可直接粘贴页面正文，或上传页面截图让助手基于内容继续。";

/** 错误文本命中登录墙时返回引导文案；其余错误返回 null（由普通错误样式展示）。 */
export function loginWallHint(text: string): string | null {
  return isLoginWallText(text) ? LOGIN_WALL_GUIDANCE : null;
}

// ---------- 展示限长（P3） ----------
// 脱敏由服务端负责；前端只负责限长展示，避免超长日志撑爆活动卡。

export const TOOL_LOG_MAX_CHARS = 300;

export function clampLogText(text: string, max: number = TOOL_LOG_MAX_CHARS): string {
  if (text.length <= max) return text;
  return `${text.slice(0, max)}…（日志已截断）`;
}

// ---------- 来源链（P3） ----------
// 来源由后端工具登记（db.sidebar_sources：kind web/image/python/text + title/url/
// excerpt/location）；这里从 proposal 事件载荷提取随提案下发的来源列表，
// 单条形状不符即整条跳过（fail-closed），绝不虚构详情。

export type ProposalSourceKind = "web" | "image" | "python" | "text";

export type ProposalSource = {
  id: string;
  kind: ProposalSourceKind;
  title: string;
  url: string;
  excerpt: string;
  location: string;
};

const SOURCE_KINDS: readonly ProposalSourceKind[] = ["web", "image", "python", "text"];

export function extractProposalSources(envelope: SidebarEventEnvelope): ProposalSource[] {
  if (envelope.type !== "proposal") return [];
  const payload = envelope.payload;
  if (typeof payload !== "object" || payload === null || Array.isArray(payload)) return [];
  const raw = (payload as Record<string, unknown>).sources;
  if (!Array.isArray(raw)) return [];
  const sources: ProposalSource[] = [];
  for (const item of raw) {
    if (typeof item !== "object" || item === null || Array.isArray(item)) continue;
    const s = item as Record<string, unknown>;
    if (typeof s.id !== "string" || !s.id) continue;
    if (typeof s.kind !== "string" || !(SOURCE_KINDS as readonly string[]).includes(s.kind)) continue;
    sources.push({
      id: s.id,
      kind: s.kind as ProposalSourceKind,
      title: typeof s.title === "string" ? s.title : "",
      url: typeof s.url === "string" ? s.url : "",
      excerpt: typeof s.excerpt === "string" ? s.excerpt : "",
      location: typeof s.location === "string" ? s.location : "",
    });
  }
  return sources;
}

// ---------- 取消后的提案准入（P3） ----------
// 用户请求取消（或 run 已终态）后晚到的提案一律拒收：残缺结果不可应用。
// run_finished 之后的传输层封口在 ingestEnvelope，这里是业务层的第二道门。

export type ProposalAdmissionState = { cancelRequested: boolean; runFinished: boolean };

export function proposalAdmissible(state: ProposalAdmissionState): boolean {
  return !state.cancelRequested && !state.runFinished;
}

// ---------- 提案字段的默认勾选 ----------
// 计划 §4：默认仅勾选「依据明确且不覆盖非空值」的字段。
// 依据明确 = extracted / transformed（原文提取与确定性转换）；inferred / user_edited 不默认勾选。
// 不覆盖非空值 = 原值为 null / 空串 / 空数组 / 空对象；0 与 false 是有意义的内容，视作非空。

export function fieldValueIsEmpty(value: FieldValue): boolean {
  if (value === null) return true;
  if (typeof value === "string") return value.trim() === "";
  if (Array.isArray(value)) return value.length === 0;
  if (typeof value === "object") return Object.keys(value).length === 0;
  return false; // number / boolean 一律视作非空
}

export function selectableByDefault(field: { basis: string; originalValue: FieldValue }): boolean {
  if (field.basis !== "extracted" && field.basis !== "transformed") return false;
  return fieldValueIsEmpty(field.originalValue);
}

// ---------- 运行时流消费（浏览器；纯逻辑已拆到上面的可测单元） ----------

export type StreamRunEventsResult = {
  runFinished: boolean;
  errorMessage: string | null;
  lastSeq: number;
  reconnects: number;
  /** abort 由调用方触发时为 true（例如组件卸载）。 */
  aborted: boolean;
};

function delay(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener(
      "abort",
      () => {
        clearTimeout(timer);
        reject(new DOMException("aborted", "AbortError"));
      },
      { once: true },
    );
  });
}

/**
 * 消费一个 run 的 SSE 事件流直到终态或中止：
 * - 断线自动用 ?after=lastSeq 续传（有上限），重复 seq 由 accumulator 去重；
 * - 服务端 4xx 不重试（run 不存在/已过期时重试无意义）；
 * - 取消是独立的服务端动作：这里只读流，不因断开而取消 run。
 */
export async function streamRunEvents(opts: {
  runId: string;
  signal?: AbortSignal;
  after?: number;
  maxReconnects?: number;
  onEvent: (envelope: SidebarEventEnvelope) => void;
}): Promise<StreamRunEventsResult> {
  const maxReconnects = opts.maxReconnects ?? 3;
  let acc = createRunEventAccumulator(opts.runId);
  if (opts.after !== undefined && opts.after > acc.lastSeq) {
    acc = { ...acc, lastSeq: opts.after };
  }
  let reconnects = 0;
  let aborted = false;
  let transportError: string | null = null;

  while (!acc.runFinished) {
    try {
      // 鉴权走 Authorization 头（extractToken 最先读 Bearer），不在 URL 拼 ?token=：
      // server/auth.go 的 isSSEPath 未覆盖 sidebar run events 路径，query token 会 401。
      const token = authToken();
      const r = await fetch(sseUrl(runEventsPath(opts.runId, acc.lastSeq)), {
        signal: opts.signal,
        credentials: "include",
        headers: {
          Accept: "text/event-stream",
          ...(token ? { Authorization: `Bearer ${token}` } : {}),
        },
      });
      if (!r.ok) {
        // 4xx：run 不可见/已过期，重连无意义；5xx 视作可重试的传输错误。
        if (r.status >= 400 && r.status < 500) {
          transportError = `事件流不可用(${r.status})`;
          break;
        }
        throw new Error(`事件流错误(${r.status})`);
      }
      if (!r.body) throw new Error("事件流没有响应体");
      const reader = r.body.getReader();
      const decoder = createSSEDecoder();
      const parser = createSSEFrameParser();
      const pump = async (): Promise<void> => {
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          for (const result of parser.push(decoder.decode(value))) {
            if (result.ok) {
              const ingested = ingestEnvelope(acc, result.event);
              acc = ingested.acc;
              if (ingested.accepted) opts.onEvent(result.event);
            }
            // 坏帧只记结果，不中断流。
          }
        }
        for (const result of parser.push(decoder.end())) {
          if (result.ok) {
            const ingested = ingestEnvelope(acc, result.event);
            acc = ingested.acc;
            if (ingested.accepted) opts.onEvent(result.event);
          }
        }
      };
      await pump();
      // 服务端正常关闭但没发 run_finished：视作断流，走重连。
      if (!acc.runFinished) throw new Error("事件流在终态前关闭");
    } catch (err) {
      if (opts.signal?.aborted) {
        aborted = true;
        break;
      }
      if (acc.runFinished) break;
      if (reconnects >= maxReconnects) {
        transportError = transportError ?? (err instanceof Error && err.message ? err.message : "事件流中断");
        break;
      }
      reconnects += 1;
      try {
        await delay(800 * reconnects, opts.signal);
      } catch {
        aborted = true;
        break;
      }
    }
  }

  return {
    runFinished: acc.runFinished,
    errorMessage: acc.errorMessage ?? transportError,
    lastSeq: acc.lastSeq,
    reconnects,
    aborted,
  };
}

// sseUrl 的本地最小副本：api.ts 不在白名单且不能被 Node 测试加载；
// 与 web/src/lib/api.ts 的 sseUrl 保持同一 dev/prod 分支
// （dev 直连 ：9787 绕过 Next /api 代理的流缓冲，prod 同源相对路径）。
// 不再拼接 ?token=：sidebar run events 的 SSE 由 fetch 携带 Authorization 头鉴权。
function sseUrl(path: string): string {
  const base =
    process.env.NEXT_PUBLIC_SSE_BASE ??
    (process.env.NODE_ENV !== "production" && typeof window !== "undefined"
      ? `${window.location.protocol}//${window.location.hostname}:9787`
      : "");
  return `${base}/api${path}`;
}
