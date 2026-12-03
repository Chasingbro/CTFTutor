import type { BlockedEvidence } from "./task-progress";
import type { Activity } from "./types";

// 诊断正文只允许出现在这里的字段；detail / metadata / probe 观测等一律不进入。
const ALLOWED_KINDS = new Set(["result", "tool_result"]);

const SENSITIVE_KEY =
  "token|access[_-]?token|refresh[_-]?token|id[_-]?token|password|passwd|pwd|secret|client[_-]?secret|api[_-]?key|apikey|private[_-]?key|credential|session[_-]?id";

// authorization / cookie 由整行规则处理；赋值规则再匹配会把认证方案本身也替换掉。
const SENSITIVE_ASSIGN_KEY = SENSITIVE_KEY;

const SIGNED_QUERY_KEY = "signature|sig|token|secret|credential|access[_-]?key|api[_-]?key|x-amz-[^=&\\s#]*";

const OMITTED = "[内容已省略]";
const REDACTED = "[已脱敏]";

export interface DiagnosticContext {
  taskId: string;
  session?: string;
  stage?: string;
  intentId?: string;
  worker?: string;
  seq?: number;
  ts?: string;
  status?: string;
  error?: string;
}

export interface DiagnosticRecord {
  seq?: number;
  worker?: string;
  ts?: string;
  kind?: string;
  tool?: string;
  isError?: boolean;
  text?: string;
}

export type DiagnosticRecordInput = Activity | DiagnosticRecord;

function clip(text: string, maxChars: number): string {
  const chars = Array.from(text);
  if (chars.length <= maxChars) return text;
  return `${chars.slice(0, Math.max(0, maxChars - 1)).join("")}…`;
}

// 未闭合的私钥块无法证明边界，整块省略；闭合块整块替换。
function replacePemBlocks(text: string): string | null {
  if (!/-----BEGIN [^-]*PRIVATE KEY-----/.test(text)) return text;
  const complete = /-----BEGIN [^-]*PRIVATE KEY-----[\s\S]*?-----END [^-]*PRIVATE KEY-----/g;
  const rest = text.replace(complete, "[已脱敏私钥]");
  // 闭合块移除后仍残留 BEGIN 说明该私钥没有 END 收尾，边界不可证明。
  if (/-----BEGIN [^-]*PRIVATE KEY-----/.test(rest)) return null;
  return rest;
}

// CTF flag 前缀是任意 ASCII 字母数字下划线组合（flag / picoCTF / HTB / 自定义队名），
// JSON 键值与本形态不匹配：{ 前必须是标识符字符，而 JSON 对象前是 " : , [ 等。
function replaceFlags(text: string): string {
  const opener = /[A-Za-z][A-Za-z0-9_]*\{/g;
  let result = "";
  let last = 0;
  let match = opener.exec(text);
  while (match) {
    const start = match.index;
    let depth = 1;
    let index = start + match[0].length;
    for (; index < text.length; index++) {
      if (text[index] === "{") depth += 1;
      else if (text[index] === "}") {
        depth -= 1;
        if (depth === 0) {
          index += 1;
          break;
        }
      }
    }
    result += `${text.slice(last, start)}[已脱敏 flag]`;
    last = index;
    opener.lastIndex = index;
    match = opener.exec(text);
  }
  return result + text.slice(last);
}

export function redactDiagnostic(raw: string, maxChars = 400): string {
  if (!raw) return "";
  let text = replacePemBlocks(raw);
  if (text === null) return OMITTED;

  text = text.replace(
    /^(\s*(?:proxy-)?authorization\s*:\s*)(\S+)(?:\s+.*)?$/gim,
    (_match, head: string, scheme: string) => {
      if (/^bearer$/i.test(scheme)) return `${head}Bearer ${REDACTED}`;
      if (/^basic$/i.test(scheme)) return `${head}Basic ${REDACTED}`;
      return `${head}${REDACTED}`;
    },
  );
  text = text.replace(/^(\s*(?:set-)?cookie\s*:\s*).*$/gim, `$1${REDACTED}`);
  text = text.replace(/(\bBearer\s+)[A-Za-z0-9._~+/=-]+/gi, `$1${REDACTED}`);
  text = text.replace(/(\bBasic\s+)[A-Za-z0-9+/=._-]+/gi, `$1${REDACTED}`);

  text = text.replace(
    new RegExp(`("(?:${SENSITIVE_KEY}|authorization|cookie|set[_-]?cookie)"\\s*:\\s*)"(?:\\\\.|[^"\\\\])*"`, "gi"),
    `$1"${REDACTED}"`,
  );
  text = text.replace(
    new RegExp(`('(?:${SENSITIVE_KEY}|authorization|cookie|set[_-]?cookie)'\\s*:\\s*)'(?:\\\\.|[^'\\\\])*'`, "gi"),
    `$1'${REDACTED}'`,
  );
  text = text.replace(
    new RegExp(`\\b(${SENSITIVE_ASSIGN_KEY})\\b(\\s*[:=]\\s*)(["']?)([^\\s"'&,;}]+)`, "gi"),
    (_match, key: string, separator: string, quote: string) => `${key}${separator}${quote}${REDACTED}`,
  );

  text = text.replace(/\beyJ[A-Za-z0-9_-]*\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b/g, "[已脱敏 JWT]");
  text = text.replace(/\bsk-[A-Za-z0-9_-]{16,}/g, "[已脱敏密钥]");
  text = text.replace(/\bgithub_pat_[A-Za-z0-9_]{20,}/g, "[已脱敏密钥]");
  text = text.replace(/\bgh[pousr]_[A-Za-z0-9]{20,}/g, "[已脱敏密钥]");
  text = text.replace(/\b(?:AKIA|ASIA)[0-9A-Z]{16}\b/g, "[已脱敏密钥]");

  text = text.replace(/(\b[a-z][a-z0-9+.-]*:\/\/)([^/\s@]+)@/gi, `$1${REDACTED}@`);
  text = text.replace(
    new RegExp(`([?&])([^=&\\s#]*(?:${SIGNED_QUERY_KEY})[^=&\\s#]*)=([^&\\s#]*)`, "gi"),
    `$1$2=${REDACTED}`,
  );
  text = replaceFlags(text);

  return clip(text, maxChars);
}

export function toDiagnosticRecord(input: DiagnosticRecordInput): DiagnosticRecord | null {
  if (!input || typeof input !== "object") return null;
  const kind = typeof input.kind === "string" ? input.kind : "";
  if (!ALLOWED_KINDS.has(kind)) return null;
  const raw = "text" in input && typeof input.text === "string" ? input.text : undefined;
  const source = raw ?? ("summary" in input && typeof input.summary === "string" ? input.summary : "");
  if (!source) return null;
  const text = redactDiagnostic(source, 400);
  if (!text) return null;
  const isError = ("isError" in input && input.isError === true) || ("is_error" in input && input.is_error === true);
  const record: DiagnosticRecord = { seq: input.seq, worker: input.worker, ts: input.ts, kind, isError };
  if (typeof input.tool === "string" && input.tool) record.tool = input.tool;
  return { ...record, text };
}

function field(value: string | number | undefined, maxChars = 160): string {
  if (value === undefined || value === "") return "";
  return redactDiagnostic(String(value), maxChars);
}

function selectRecords(
  records: DiagnosticRecord[],
  focusSeq: number | undefined,
  maxRecords: number,
): DiagnosticRecord[] {
  const ranked = [...records].sort((left, right) => {
    const leftFocus = left.seq !== undefined && left.seq === focusSeq ? 0 : 1;
    const rightFocus = right.seq !== undefined && right.seq === focusSeq ? 0 : 1;
    if (leftFocus !== rightFocus) return leftFocus - rightFocus;
    const leftError = left.isError ? 0 : 1;
    const rightError = right.isError ? 0 : 1;
    if (leftError !== rightError) return leftError - rightError;
    return (left.seq ?? 0) - (right.seq ?? 0);
  });
  return ranked.slice(0, Math.max(0, maxRecords)).sort((left, right) => (left.seq ?? 0) - (right.seq ?? 0));
}

export function buildDiagnosticDigest(input: {
  context: DiagnosticContext;
  records?: readonly DiagnosticRecordInput[];
  maxRecords?: number;
  maxChars?: number;
}): string {
  const { context } = input;
  const maxChars = input.maxChars ?? 4000;
  const lines: string[] = ["CFTutor 诊断"];

  const add = (label: string, value: string | number | undefined) => {
    const safe = field(value);
    if (safe) lines.push(`${label}: ${safe}`);
  };
  add("任务", context.taskId);
  add("会话", context.session);
  add("阶段", context.stage);
  add("意图", context.intentId);
  add("Worker", context.worker);
  add("序号", context.seq);
  add("时间", context.ts);
  add("状态", context.status);
  add("错误", context.error);

  const records = selectRecords(
    (input.records ?? []).map(toDiagnosticRecord).filter((item): item is DiagnosticRecord => item !== null),
    context.seq,
    input.maxRecords ?? 6,
  );
  if (records.length > 0) {
    lines.push("相关记录:");
    for (const record of records) {
      const head = [`#${record.seq ?? "-"}`, record.kind, record.isError ? "error" : "", record.ts ?? ""]
        .filter(Boolean)
        .join(" ");
      lines.push(`- ${field(head, 120)}`);
      lines.push(`  ${record.text ?? ""}`);
    }
  } else {
    lines.push("相关记录: 无");
  }

  return clip(lines.join("\n"), maxChars);
}

export function latestErrorResult(activities: Activity[]): Activity | null {
  for (let index = activities.length - 1; index >= 0; index--) {
    const activity = activities[index];
    if (activity.kind !== "result") continue;
    return activity.is_error === true ? activity : null;
  }
  return null;
}

export function blockedEvidenceFromActivities(activities: Activity[]): BlockedEvidence {
  const result = latestErrorResult(activities);
  if (!result) return { status: "no-error-result" };
  return {
    status: "error-result",
    seq: result.seq,
    ts: result.ts,
    text: redactDiagnostic(result.summary, 200),
  };
}
