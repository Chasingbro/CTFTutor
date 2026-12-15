"use client";

import * as React from "react";
import {
  CheckIcon,
  ChevronDown,
  ChevronRight,
  CrosshairIcon,
  Flag,
  MessageSquare,
  PaperclipIcon,
  ShieldAlertIcon,
  Terminal,
  UserIcon,
  Wrench,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";
import { api } from "@/lib/api";
import { buildDiagnosticDigest } from "@/lib/diagnostic-digest";
import { Markdown } from "@/components/markdown";
import { DiagnosticCopyButton } from "@/components/diagnostic-copy-button";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { ApprovalDetail } from "@/components/approval-records";
import {
  detailErrorState,
  detailResultState,
  groupSteps,
  messageBody,
  messageDetailItems,
  messageDetailTargets,
  type DetailState,
  type Group,
} from "@/lib/transcript-display";
import type { Activity, InterceptPending } from "@/lib/types";

// ---- per-agent lane color (planner + work#1/#2/#3 …) ---------------------------
const workerColors = [
  "bg-sky-600",
  "bg-violet-600",
  "bg-teal-600",
  "bg-pink-600",
  "bg-orange-600",
];
function workerColor(name: string): string {
  if (name === "planner") return "bg-amber-600"; // the intent generator, distinct
  if (name === "mainagent") return "bg-primary";
  const m = /#(\d+)/.exec(name);
  const i = m ? (parseInt(m[1], 10) - 1) % workerColors.length : 0;
  return workerColors[Math.max(0, i)];
}

const chip = (worker: string) =>
  "mt-0.5 shrink-0 rounded px-1 text-[9px] font-medium text-white " + workerColor(worker);

// useInView latches true when the ref'd element first comes within `rootMargin` of
// the enclosing scroll viewport. Blocks that always show their full body (user
// bubbles, answers) use it to defer fetching that body until they're about to be
// seen — so opening a long thread doesn't fire a detail request for every off-
// screen step. Observes the ScrollArea viewport (falls back to eager load when
// IntersectionObserver is unavailable, e.g. SSR).
function useInView(rootMargin = "400px"): [React.RefObject<HTMLDivElement | null>, boolean] {
  const ref = React.useRef<HTMLDivElement | null>(null);
  const [inView, setInView] = React.useState(false);
  React.useEffect(() => {
    if (inView) return; // latch: once seen, stop observing
    const el = ref.current;
    if (!el) return;
    if (typeof IntersectionObserver === "undefined") {
      setInView(true);
      return;
    }
    const root = el.closest('[data-slot="scroll-area-viewport"]') as HTMLElement | null;
    const ob = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) setInView(true);
      },
      { root, rootMargin },
    );
    ob.observe(el);
    return () => ob.disconnect();
  }, [inView, rootMargin]);
  return [ref, inView];
}

// A tool group pairs a tool_use with its matching tool_result (by tool_use_id);
// a run of consecutive conversational steps (text/thinking/result) from the same
// agent is one "message". Grouping lives in lib/transcript-display so the same
// rules are unit-tested with synthetic activities.

function ActivityTime({ ts }: { ts: string }) {
  const date = new Date(ts);
  if (!ts || Number.isNaN(date.getTime())) return null;
  return (
    <time
      dateTime={date.toISOString()}
      title={date.toLocaleString("zh-CN")}
      className="text-[10px] text-muted-foreground tabular-nums"
      suppressHydrationWarning
    >
      {date.toLocaleString("zh-CN", {
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
      })}
    </time>
  );
}

// toolInputText renders a tool_use input for display. For Bash it pulls the shell
// command out of the raw input JSON ({"command":…,"description":…}) so the UI shows
// the command itself instead of JSON; other tools fall back to the raw text.
function toolInputText(tool: string, raw: string): string {
  if (tool !== "Bash") return raw;
  // full input (expanded detail): parse and pull the command out.
  try {
    const o = JSON.parse(raw);
    if (o && typeof o.command === "string") return o.command;
  } catch {
    // collapsed-row summaries are truncated to ~200 chars by the backend, so the
    // JSON tail is cut off and JSON.parse fails — fall through and extract the
    // "command" field by hand, tolerating the missing closing quote.
  }
  const m = raw.match(/"command"\s*:\s*"((?:\\.|[^"\\])*)/);
  if (m) {
    try {
      // re-wrap the captured body and parse to unescape \n, \", \\, etc.
      return JSON.parse('"' + m[1] + '"');
    } catch {
      // truncated mid-escape — unescape the common sequences best-effort.
      return m[1].replace(/\\(["\\/nrt])/g, (_s, c) =>
        c === "n" ? "\n" : c === "r" ? "\r" : c === "t" ? "\t" : c,
      );
    }
  }
  return raw;
}

// InterceptCard renders an inline intercept_request approval card. The pending_id
// is extracted from the summary (format: "工具 X 请求审批 (#N)") so buttons are
// available immediately without waiting for the detail load.
function InterceptCard({
  step,
  getDetail,
}: {
  step: Activity;
  getDetail: (seq: number) => Promise<string>;
}) {
  // extract pending_id from summary: "工具 Bash 请求审批 (#42)"
  const pendingId = React.useMemo(() => {
    const m = /\(#(\d+)\)/.exec(step.summary);
    return m ? parseInt(m[1], 10) : null;
  }, [step.summary]);

  const toolName = React.useMemo(() => {
    const m = /工具\s+(\S+)\s+请求/.exec(step.summary);
    return m ? m[1] : step.summary;
  }, [step.summary]);

  const [detail, setDetail] = React.useState<Record<string, unknown> | null>(null);
  const [decided, setDecided] = React.useState<"allowed" | "denied" | "timeout" | null>(null);
  const [deciding, setDeciding] = React.useState(false);
  const [expanded, setExpanded] = React.useState(false);
  const [pending, setPending] = React.useState<InterceptPending | null>(null);
  const [statusError, setStatusError] = React.useState("");
  const [retry, setRetry] = React.useState(0);

  // Load persisted detail JSON + check the real current status from the backend
  // so that a page refresh shows the already-decided state instead of re-offering buttons.
  React.useEffect(() => {
    let live = true;
    getDetail(step.seq)
      .then((raw) => {
        if (!live || !raw) return;
        try { setDetail(JSON.parse(raw)); } catch { /* ignore */ }
      })
      .catch(() => {/* ignore */});
    return () => { live = false; };
  }, [step.seq, getDetail]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: Retry explicitly reloads the same approval after a failed request.
  React.useEffect(() => {
    if (!pendingId) return;
    let live = true;
    api.interceptGetOne(pendingId)
      .then((p) => {
        if (!live) return;
        setPending(p);
        setStatusError("");
        if (p.status !== "pending") setDecided(p.status as "allowed" | "denied" | "timeout");
      })
      .catch((error) => { if (live) setStatusError((error as Error).message || "审批详情加载失败"); });
    return () => { live = false; };
  }, [pendingId, retry]);

  async function decide(decision: "allowed" | "denied") {
    if (step.inherited || !pendingId || deciding) return;
    setDeciding(true);
    try {
      await api.interceptDecide(pendingId, decision);
      setDecided(decision);
      toast.success(decision === "allowed" ? "已允许执行" : "已拒绝执行");
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setDeciding(false);
    }
  }

  const inputStr = detail?.input
    ? JSON.stringify(detail.input).slice(0, 200)
    : null;

  const row = pending ? { ...pending, status: decided ?? pending.status, conv_title: "", conv_agent_key: "", rule_name: "" } : null;

  return (
    <div className="my-2 rounded-lg border border-amber-400/50 bg-amber-50/40 dark:bg-amber-950/15 p-3 text-xs">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex items-start gap-2 min-w-0">
          <ShieldAlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0 text-amber-500" />
          <div className="min-w-0 space-y-0.5">
            <div className="flex items-center gap-1.5 font-medium">
              <span className="text-amber-700 dark:text-amber-400">审批请求</span>
              <code className="rounded bg-amber-100 dark:bg-amber-900/50 px-1 font-mono text-amber-800 dark:text-amber-300">
                {toolName}
              </code>
              {pendingId && (
                <span className="text-muted-foreground">#{pendingId}</span>
              )}
            </div>
            {inputStr && (
              <p className="font-mono text-muted-foreground truncate">{inputStr}</p>
            )}
          </div>
        </div>

        {step.inherited ? (
          <Badge variant="outline">历史记录 · 只读</Badge>
        ) : decided ? (
          <span className={
            "shrink-0 rounded px-2 py-0.5 text-[11px] font-medium " +
            (decided === "allowed"
              ? "bg-emerald-100 text-emerald-700 dark:bg-emerald-900/40 dark:text-emerald-400"
              : decided === "timeout"
                ? "bg-zinc-100 text-zinc-600 dark:bg-zinc-800 dark:text-zinc-400"
                : "bg-red-100 text-red-700 dark:bg-red-900/40 dark:text-red-400")
          }>
            {decided === "allowed" ? "已允许" : decided === "timeout" ? "已超时" : "已拒绝"}
          </span>
        ) : (
          <div className="flex shrink-0 gap-1.5">
            <Button
              size="sm"
              className="h-6 px-2 text-xs"
              disabled={deciding || !pendingId}
              onClick={() => decide("allowed")}
            >
              <CheckIcon className="h-3 w-3" />
              允许
            </Button>
            <Button
              size="sm"
              variant="destructive"
              className="h-6 px-2 text-xs"
              disabled={deciding || !pendingId}
              onClick={() => decide("denied")}
            >
              <XIcon className="h-3 w-3" />
              拒绝
            </Button>
          </div>
        )}
      </div>
      {pendingId ? (
        <Collapsible open={expanded} onOpenChange={setExpanded} className="mt-2 min-w-0">
          <CollapsibleTrigger asChild>
            <Button variant="ghost" size="sm" aria-label={expanded ? "收起审批详情" : "展开审批详情"}>
              {expanded ? <ChevronDown data-icon="inline-start" /> : <ChevronRight data-icon="inline-start" />}
              {expanded ? "收起审批详情" : "展开审批详情"}
            </Button>
          </CollapsibleTrigger>
          <CollapsibleContent>
            {expanded && row ? (
              <ApprovalDetail
                row={row}
                busy={deciding}
                decide={(_id, decision) => decide(decision)}
                revision={retry}
                readOnly={Boolean(step.inherited)}
                defaultExpanded
                onResolved={setDecided}
              />
            ) : statusError ? (
              <div className="flex flex-wrap items-center gap-2 p-3" role="alert">
                <span>{statusError}</span>
                <Button variant="outline" size="sm" onClick={() => setRetry((value) => value + 1)}>重试详情</Button>
              </div>
            ) : <p className="p-3 text-muted-foreground">正在加载审批详情…</p>}
          </CollapsibleContent>
        </Collapsible>
      ) : null}
    </div>
  );
}

// ToolBlock renders ONE tool call: the command and its result bound into a single
// row (collapsed shows the command + a status/result preview; expand shows the
// full input AND output together). Lazy-loads both details on expand.
function ToolBlock({
  group,
  getDetail,
  showWorker,
  focused = false,
  diagnostic,
}: {
  group: Extract<Group, { type: "tool" }>;
  getDetail: (seq: number) => Promise<string>;
  showWorker?: boolean;
  focused?: boolean;
  diagnostic?: () => string;
}) {
  const [open, setOpen] = React.useState(focused);
  const [detail, setDetail] = React.useState<string | null>(null);
  // what we last loaded, keyed by the underlying step seqs. When the tool result
  // arrives after we expanded mid-run (command only), this key changes and the
  // effect below re-fetches — so the output shows up instead of being cached out.
  const loadedKey = React.useRef<string | null>(null);
  const { use, result } = group;
  const toolName = use?.tool || result?.tool || "工具";
  const ToolIcon = toolName === "Bash" ? Terminal : Wrench;
  const running = !result;
  const ok = !!result && !result.is_error;
  const statusTone = running
    ? "text-muted-foreground"
    : ok
      ? "text-emerald-600 dark:text-emerald-400"
      : "text-red-600 dark:text-red-400";
  const rawCmd =
    use && use.summary.startsWith(toolName) ? use.summary.slice(toolName.length).trimStart() : (use?.summary ?? "");
  const cmd = toolInputText(toolName, rawCmd);
  // status only — the full result lives behind the expand (【输出】), not previewed inline
  const statusText = running ? "执行中…" : ok ? "✓" : "✕ 失败";

  // key over the seqs we'd load; changes when the result (or command) arrives.
  const detailKey = `${use?.seq ?? ""}:${result?.seq ?? ""}`;
  React.useEffect(() => {
    if (!open || loadedKey.current === detailKey) return;
    let live = true;
    const segs: { label: string; seq: number }[] = [];
    if (use) segs.push({ label: "命令", seq: use.seq });
    if (result) segs.push({ label: "输出" + (result.is_error ? " ✕" : " ✓"), seq: result.seq });
    void Promise.all(
      segs.map((x) =>
        getDetail(x.seq)
          .then((d) => d || "（空）")
          .catch(error => detailErrorState(error).status === "denied" ? "（无权限）" : "（加载失败，收起后可重新读取）"),
      ),
    ).then((parts) => {
      if (!live) return;
      setDetail(
        segs
          .map((x, i) => `【${x.label}】\n${x.label === "命令" ? toolInputText(toolName, parts[i]) : parts[i]}`)
          .join("\n\n"),
      );
      loadedKey.current = detailKey;
    });
    return () => {
      live = false;
    };
  }, [open, detailKey, use, result, getDetail, toolName]);

  React.useEffect(() => {
    if (focused) setOpen(true);
  }, [focused]);

  function toggle() {
    if (open) {
      loadedKey.current = null;
      setDetail(null);
    }
    setOpen((o) => !o);
  }

  return (
    <section className="text-xs">
      <div className="flex items-start gap-1">
        <button type="button" onClick={toggle} className="flex min-w-0 flex-1 items-start gap-2 py-1 text-left hover:bg-muted/40">
          <span className="mt-0.5 text-muted-foreground">
            {open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
          </span>
          <ToolIcon className={"mt-0.5 size-3.5 shrink-0 " + (running ? "text-sky-600 dark:text-sky-400" : statusTone)} />
          {showWorker && <span className={chip(group.worker)}>{group.worker}</span>}
          <span className="shrink-0 font-medium text-sky-600 dark:text-sky-400">{toolName}</span>
          {cmd && <span className="min-w-0 flex-1 truncate font-mono text-muted-foreground">{cmd}</span>}
          <span className={"ml-auto shrink-0 font-medium " + statusTone}>{statusText}</span>
        </button>
        {!running && !ok && diagnostic ? <DiagnosticCopyButton build={diagnostic} className="shrink-0" /> : null}
      </div>
      {open && (
        <pre className="ml-7 mb-1 max-h-72 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-[11px] leading-relaxed">
          {detail ?? "加载中…"}
        </pre>
      )}
    </section>
  );
}

// RoundBlock renders one planner round boundary. Consecutive same-name markers are
// folded into a record run: the count is descriptive only, and expanding shows each
// marker's own seq/time (distinct seqs are never deduped).
function RoundBlock({ group }: { group: Extract<Group, { type: "round" }> }) {
  const [open, setOpen] = React.useState(false);
  const line = <span className="h-px flex-1 bg-border" />;
  if (group.steps.length < 2) {
    const step = group.steps[0];
    return (
      <div className="my-2 flex items-center gap-2 text-[10px] font-medium text-muted-foreground">
        {line}
        <span>{group.label}</span>
        <span className="tabular-nums">#{step.seq}</span>
        <ActivityTime ts={step.ts} />
        {line}
      </div>
    );
  }
  return (
    <div className="my-2 text-[10px] font-medium text-muted-foreground">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
        className="flex w-full items-center gap-2 text-left hover:text-foreground"
      >
        {line}
        <span>
          {group.label} · 共 {group.steps.length} 条记录
        </span>
        {open ? <ChevronDown className="size-3 shrink-0" /> : <ChevronRight className="size-3 shrink-0" />}
        {line}
      </button>
      {open && (
        <ul className="mt-1 space-y-0.5 pl-4">
          {group.steps.map((step) => (
            <li key={step.seq} className="flex items-center gap-2">
              <span className="tabular-nums">#{step.seq}</span>
              <ActivityTime ts={step.ts} />
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

// MessageBlock renders a coalesced agent message (merged streaming text/thinking/
// result fragments into one block) so the conversation reads as messages, not rows.
const THINKING_FOLD_CHARS = 600;

function ThinkingDetailBlock({
  seq,
  length,
  state,
  onRetry,
}: {
  seq: number;
  length: number | null;
  state: DetailState;
  onRetry: () => void;
}) {
  const [expandedLong, setExpandedLong] = React.useState(false);
  const text =
    state.status === "loaded"
      ? state.text
      : state.status === "summary"
        ? `（仅摘要）\n${state.text}`
        : "";
  const charCount = text ? Array.from(text).length : length;
  const isLong = text.length > 0 && (charCount ?? 0) > THINKING_FOLD_CHARS;
  const displayText =
    state.status === "loading"
      ? "加载中…"
      : state.status === "failed" || state.status === "denied"
        ? state.message
        : isLong && !expandedLong
          ? `${Array.from(text).slice(0, THINKING_FOLD_CHARS).join("")}\n…`
          : text;

  return (
    <div>
      <div className="flex items-center justify-between gap-2 text-[10px] text-muted-foreground">
        <span>
          【推理】#{seq}
          {charCount != null ? ` · ${charCount} 字符` : ""}
        </span>
        {isLong && (
          <button
            type="button"
            onClick={() => setExpandedLong((v) => !v)}
            className="text-[10px] text-primary hover:underline"
          >
            {expandedLong ? "收起长推理" : `展开完整推理（共 ${charCount} 字符）`}
          </button>
        )}
      </div>
      <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-[11px] leading-relaxed text-muted-foreground">
        {displayText}
      </pre>
      {state.status === "failed" && (
        <button
          type="button"
          onClick={onRetry}
          className="mt-1 text-[10px] text-primary hover:underline"
        >
          重新读取推理
        </button>
      )}
    </div>
  );
}

function MessageBlock({
  group,
  getDetail,
  showWorker,
}: {
  group: Extract<Group, { type: "msg" }>;
  getDetail: (seq: number) => Promise<string>;
  showWorker?: boolean;
}) {
  const [open, setOpen] = React.useState(false);
  const [details, setDetails] = React.useState<Record<number, DetailState>>({});
  // keyed by the group's step seqs so streamed steps arriving after an early expand
  // re-fetch instead of being cached out.
  const loadedKey = React.useRef<string | null>(null);
  // per-step request generation: a late response for an older attempt (or a task
  // switch) is dropped instead of overwriting the current state.
  const requestIds = React.useRef<Record<number, number>>({});
  const body = messageBody(group.steps);
  const hasThinking = group.steps.some((s) => s.kind === "thinking");
  const hasVisible = group.steps.some((s) => s.kind !== "thinking");
  const isError = group.steps.some((s) => s.is_error);
  const Icon = isError ? Flag : MessageSquare;
  const tone = isError ? "text-red-600 dark:text-red-400" : "text-foreground";

  const detailKey = group.steps.map((s) => s.seq).join(",");

  const loadStep = React.useCallback(
    (step: Activity) => {
      if (step.kind === "thinking" && typeof step.detail === "string" && step.detail.length > 0) {
        setDetails((prev) => ({ ...prev, [step.seq]: { status: "loaded", text: step.detail! } }));
        return;
      }
      const requestId = (requestIds.current[step.seq] ?? 0) + 1;
      requestIds.current[step.seq] = requestId;
      setDetails((prev) => ({ ...prev, [step.seq]: { status: "loading" } }));
      getDetail(step.seq)
        .then((text) => {
          if (requestIds.current[step.seq] !== requestId) return;
          setDetails((prev) => ({ ...prev, [step.seq]: detailResultState(text ?? "", step.summary) }));
        })
        .catch((error) => {
          if (requestIds.current[step.seq] !== requestId) return;
          // denied reads replace any previously shown body; only an explicit retry
          // of an authorized failure is offered.
          setDetails((prev) => ({ ...prev, [step.seq]: detailErrorState(error) }));
        });
    },
    [getDetail],
  );

  // biome-ignore lint/correctness/useExhaustiveDependencies: group.steps is derived fresh each render; detailKey is the stable identity of what must be fetched.
  React.useEffect(() => {
    if (!open || loadedKey.current === detailKey) return;
    loadedKey.current = detailKey;
    setDetails({}); // drop the previous detail cache before loading this run
    const targets = messageDetailTargets(group.steps);
    for (const step of targets) loadStep(step);
    const ids = requestIds.current;
    return () => {
      for (const step of targets) ids[step.seq]++;
      loadedKey.current = null;
    };
  }, [open, detailKey, loadStep]);

  function toggle() {
    if (open) {
      setDetails({});
    }
    setOpen((o) => !o);
  }

  return (
    <div className="text-xs">
      <button type="button" aria-expanded={open} onClick={toggle} className="flex w-full items-start gap-2 py-1 text-left hover:bg-muted/40">
        <span className="mt-0.5 text-muted-foreground">
          {open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
        </span>
        <Icon className={"mt-0.5 size-3.5 shrink-0 " + tone} />
        {showWorker && <span className={chip(group.worker)}>{group.worker}</span>}
        <span className={"min-w-0 flex-1 truncate " + tone}>
          {body}
          {hasThinking && hasVisible && (
            <span className="ml-1 text-[10px] text-muted-foreground">· 含推理</span>
          )}
        </span>
      </button>
      {open && (
        <div className="ml-7 mb-1 space-y-1">
          {messageDetailItems(group.steps, details).map((item) => {
            if (item.kind === "thinking") {
              const step = group.steps.find((s) => s.seq === item.seq);
              return (
                <ThinkingDetailBlock
                  key={"thinking-" + item.seq}
                  seq={item.seq}
                  length={item.length}
                  state={item.state}
                  onRetry={() => step && loadStep(step)}
                />
              );
            }
            const failed = item.state.status === "failed";
            const denied = item.state.status === "denied";
            return (
              <div key={item.seq}>
                <div className="text-[10px] text-muted-foreground">
                  【{item.label}】#{item.seq}
                </div>
                <pre className="max-h-72 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-[11px] leading-relaxed">
                  {item.state.status === "loading"
                    ? "加载中…"
                    : item.state.status === "loaded"
                      ? item.state.text
                      : item.state.status === "summary"
                        ? `（仅摘要）\n${item.state.text}`
                        : item.state.message}
                </pre>
                {(failed || denied) && (
                  <div className="flex flex-wrap items-center gap-2 py-1" role="alert">
                    <span className="text-[11px] text-muted-foreground">
                      {denied ? "未获授权，未显示或保留缓存内容。" : "详情读取失败，可重新读取。"}
                    </span>
                    {failed && (
                      <Button
                        variant="outline"
                        size="sm"
                        className="h-6 px-2 text-[11px]"
                        onClick={() => {
                          const step = group.steps.find((s) => s.seq === item.seq);
                          if (step) loadStep(step);
                        }}
                      >
                        重新读取
                      </Button>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}

// UserRow renders a right-aligned chat bubble: either a human turn (the message you
// sent the main agent) or, in a worker session, the LLM-generated intent that leads
// it (intent=true) — same bubble, but a target icon instead of the human avatar.
// summary is a truncated first line, so the full message is pulled from the detail
// and shown in full (bubble is whitespace-pre-wrap, so long/multi-line text wraps).
// fmtBytes renders a human file size for attachment chips.
function fmtBytes(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KB`;
  return `${n} B`;
}

type MsgAttachment = { name: string; path: string; size: number };

// parseUserBody splits a user turn's body into text + attachments. The backend stores
// Detail as JSON {text, attachments} when files were uploaded, else plain text — so we
// parse defensively and fall back to treating the whole body as text.
function parseUserBody(body: string): { text: string; attachments: MsgAttachment[] } {
  if (body.startsWith("{")) {
    try {
      const p = JSON.parse(body);
      if (p && Array.isArray(p.attachments)) {
        return { text: typeof p.text === "string" ? p.text : "", attachments: p.attachments };
      }
    } catch {
      /* plain text that merely starts with "{" */
    }
  }
  return { text: body, attachments: [] };
}

// An in-view read is tied to this row's lifetime. A failed request must
// not make a truncated preview look like the full stored message.
function useStoredText(step: Activity, getDetail: (seq: number) => Promise<string>, inline?: string | null) {
  const [ref, inView] = useInView();
  const [state, setState] = React.useState<DetailState>({status:"loading"});
  const [request, setRequest] = React.useState({seq: step.seq});
  const reader = React.useRef(getDetail);
  React.useEffect(()=>{ reader.current=getDetail; },[getDetail]);
  React.useEffect(()=>{
    if (inline || !inView || request.seq !== step.seq) return;
    let alive=true;
    setState({status:"loading"});
    reader.current(step.seq).then(text=>{
      if(alive) setState(detailResultState(text,step.summary));
    }).catch(error=>{ if(alive) setState(detailErrorState(error)); });
    return ()=>{alive=false;};
  },[inline,inView,step.seq,step.summary,request]);
  const text = inline ? inline : (state.status==="loaded" || state.status==="summary" ? state.text : "");
  const notice = !inline && state.status!=="loaded" ? (
    <span role="status" className="flex flex-wrap items-center gap-2 text-muted-foreground text-xs">
      {state.status==="summary" ? "仅摘要" : state.status==="loading" ? "正在读取…" : state.message}
      {state.status==="failed" && <button type="button" className="underline" onClick={()=>setRequest({seq:step.seq})}>重新读取</button>}
    </span>
  ) : null;
  return {ref, text, notice};
}

function UserRow({ step, intent, getDetail }: { step: Activity; intent?: boolean; getDetail: (seq: number) => Promise<string> }) {
  const Icon = intent ? CrosshairIcon : UserIcon;
  const { ref, text: full, notice } = useStoredText(step,getDetail,step.detail);
  const { text, attachments } = parseUserBody(full);
  return (
    <div ref={ref} className="mt-3 mb-2 flex min-w-0 justify-end gap-2">
      <div className="flex min-w-0 max-w-[85%] flex-col items-end gap-1.5">
        {notice}
        {attachments.length > 0 && (
          <div className="flex min-w-0 max-w-full flex-wrap justify-end gap-1.5">
            {attachments.map((a) => (
              <div
                key={a.path}
                className="flex min-w-0 max-w-full items-center gap-1.5 rounded-md border bg-card px-2 py-1 text-xs shadow-sm"
                title={a.path}
              >
                <PaperclipIcon className="size-3 shrink-0 text-primary" />
                <span className="max-w-[180px] truncate font-medium">{a.name}</span>
                <span className="shrink-0 text-muted-foreground">{fmtBytes(a.size)}</span>
              </div>
            ))}
          </div>
        )}
        {text && (
          <div className="min-w-0 max-w-full whitespace-pre-wrap rounded-lg rounded-tr-sm bg-primary px-3 py-1.5 text-sm text-primary-foreground [overflow-wrap:anywhere]">
            {text}
          </div>
        )}
        <ActivityTime ts={step.ts} />
      </div>
      <div className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full bg-primary/10">
        <Icon className="size-3.5 text-primary" />
      </div>
    </div>
  );
}

// AnswerBlock renders the agent's FINAL answer (kind="result") in full — never
// collapsed. The summary is a truncated first line, so the full text is pulled
// from the detail and shown inline.
function AnswerBlock({
  step,
  getDetail,
  diagnostic,
}: {
  step: Activity;
  getDetail: (seq: number) => Promise<string>;
  diagnostic?: () => string;
}) {
  const { ref, text: full, notice } = useStoredText(step, getDetail);
  return (
    <div ref={ref} className="mb-2 mt-1 flex min-w-0 flex-col gap-1">
      <div
        className={
          "min-w-0 flex-1 break-words rounded-lg bg-muted px-3 py-2 " +
          (step.is_error ? "text-sm text-red-600 dark:text-red-400" : "")
        }
      >
        {notice}
        {step.is_error ? (
          <span className="whitespace-pre-wrap">{full}</span>
        ) : (
          <Markdown text={full} />
        )}
      </div>
      <div className="flex items-center gap-2">
        <ActivityTime ts={step.ts} />
        {step.is_error && diagnostic ? <DiagnosticCopyButton build={diagnostic} /> : null}
      </div>
    </div>
  );
}

// 只在显式定位时高亮并滚动一次；流式更新不得抢用户滚动。
function FocusAnchor({ focused, seq, children }: { focused: boolean; seq?: number; children: React.ReactNode }) {
  const ref = React.useRef<HTMLDivElement>(null);
  const doneRef = React.useRef(false);
  // biome-ignore lint/correctness/useExhaustiveDependencies: 焦点变化要允许重新锚定一次。
  React.useEffect(() => {
    doneRef.current = false;
  }, [focused, seq]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: seq 只作触发条件——同组内换定位目标时也要重新滚动。
  React.useEffect(() => {
    if (!focused || doneRef.current) return;
    const element = ref.current;
    const viewport = element?.closest('[data-slot="scroll-area-viewport"]');
    if (!element || !viewport) return;
    doneRef.current = true;
    const center = () => {
      const rect = element.getBoundingClientRect();
      const bounds = viewport.getBoundingClientRect();
      viewport.scrollTop += rect.top + rect.height / 2 - bounds.top - bounds.height / 2;
    };
    const observer = new ResizeObserver(center);
    observer.observe(element);
    observer.observe(viewport);
    const stop = () => observer.disconnect();
    viewport.addEventListener("wheel", stop, { passive: true, once: true });
    viewport.addEventListener("touchstart", stop, { passive: true, once: true });
    viewport.addEventListener("pointerdown", stop, { once: true });
    const frame = requestAnimationFrame(center);
    const timer = setTimeout(stop, 2000);
    return () => {
      cancelAnimationFrame(frame);
      clearTimeout(timer);
      stop();
      viewport.removeEventListener("wheel", stop);
      viewport.removeEventListener("touchstart", stop);
      viewport.removeEventListener("pointerdown", stop);
    };
  }, [focused, seq]);

  return (
    <div
      ref={ref}
      data-log-focus-seq={focused ? seq : undefined}
      title={focused ? `定位到日志记录 #${seq ?? "-"}` : undefined}
      className={focused ? "rounded-lg border-2 border-primary bg-primary/5 p-1" : undefined}
    >
      {focused && <span className="sr-only">定位到日志记录 #{seq ?? "-"}</span>}
      {children}
    </div>
  );
}

function groupSeq(group: Group): number | undefined {
  switch (group.type) {
    case "tool":
      return group.use?.seq ?? group.result?.seq;
    case "msg":
      return group.steps[0]?.seq;
    case "round":
      return group.key;
    default:
      return group.step.seq;
  }
}

function isGroupFocused(group: Group, seq: number | undefined): boolean {
  if (seq == null) return false;
  if (group.type === "tool") return group.use?.seq === seq || group.result?.seq === seq;
  if (group.type === "msg") return group.steps.some((step) => step.seq === seq);
  if (group.type === "round") return group.steps.some((step) => step.seq === seq);
  return group.step.seq === seq;
}

// ExecView renders an agent execution replay (planner / worker / main agent) in
// the compact, grouped, expand-to-detail format — thinking, tool calls/results,
// and (for the main agent) the human turns. Worker lane chips show only when the
// view actually mixes agents.
function ExecView({
  activity,
  taskId,
  chat,
  fetchDetail,
  focusedSeq,
}: {
  activity: Activity[];
  taskId?: string;
  chat?: boolean;
  fetchDetail?: (seq: number) => Promise<string>;
  focusedSeq?: number;
}) {
  const showWorker = new Set(activity.map((a) => a.worker)).size > 1;
  // default detail fetcher: the task-scoped activity endpoint. The chat page passes
  // its own (conversation-scoped) fetcher instead.
  const getDetail = React.useCallback(
    (seq: number) => (fetchDetail ? fetchDetail(seq) : api.activityDetail(seq, taskId).then((r) => r.detail ?? "")),
    [fetchDetail, taskId],
  );
  const diagnosticFor = React.useCallback(
    (stage: string, worker: string | undefined, records: Activity[]) => {
      const head = records[records.length - 1];
      return () =>
        buildDiagnosticDigest({
          context: { taskId: taskId ?? "", worker, seq: head?.seq, ts: head?.ts, stage },
          records,
        });
    },
    [taskId],
  );
  return (
    <div className="flex flex-col">
      {groupSteps(activity, !!chat).map((group) => {
        const focused = isGroupFocused(group, focusedSeq);
        const seq = groupSeq(group);
        let element: React.ReactNode;
        if (group.type === "round") {
          element = <RoundBlock group={group} />;
        } else if (group.type === "user") {
          element = <UserRow step={group.step} intent={group.intent} getDetail={getDetail} />;
        } else if (group.type === "answer") {
          element = (
            <AnswerBlock
              step={group.step}
              getDetail={getDetail}
              diagnostic={diagnosticFor("总结", group.step.worker, [group.step])}
            />
          );
        } else if (group.type === "tool") {
          element = (
            <ToolBlock
              group={group}
              getDetail={getDetail}
              showWorker={showWorker}
              focused={focused}
              diagnostic={diagnosticFor(
                "工具结果",
                group.result?.worker ?? group.worker,
                group.result ? [group.use, group.result].filter((step): step is Activity => !!step) : [],
              )}
            />
          );
        } else if (group.type === "intercept") {
          element = <InterceptCard step={group.step} getDetail={getDetail} />;
        } else {
          element = <MessageBlock group={group} getDetail={getDetail} showWorker={showWorker} />;
        }
        return (
          <FocusAnchor key={`${taskId}:${group.key}`} focused={focused} seq={seq}>
            {element}
          </FocusAnchor>
        );
      })}
    </div>
  );
}

// Transcript renders a session's activity as a compact grouped execution replay:
// human turns, thinking, tool calls (command+result paired), and messages — for
// the main agent (interactive) and worker/planner (read-only) alike.
export function Transcript({
  activity,
  live,
  taskId,
  chat,
  fetchDetail,
  focusedSeq,
}: {
  activity: Activity[];
  live?: boolean;
  taskId?: string;
  chat?: boolean;
  fetchDetail?: (seq: number) => Promise<string>;
  focusedSeq?: number;
}) {
  const transcriptRef = React.useRef<HTMLDivElement>(null);
  const [focusPadding, setFocusPadding] = React.useState(0);
  React.useLayoutEffect(() => {
    if (focusedSeq == null) { setFocusPadding(0); return; }
    const viewport = transcriptRef.current?.closest('[data-slot="scroll-area-viewport"]');
    if (!viewport) return;
    const measure = () => setFocusPadding(viewport.clientHeight / 2);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(viewport);
    return () => observer.disconnect();
  }, [focusedSeq]);
  return (
    <div ref={transcriptRef} className="flex flex-col gap-1" style={focusPadding ? { paddingBlock: focusPadding } : undefined}>
      <ExecView activity={activity} taskId={taskId} chat={chat} fetchDetail={fetchDetail} focusedSeq={focusedSeq} />
      {live && (
        <div className="flex items-center gap-2 pl-2 pt-1 text-xs text-muted-foreground">
          <span className="flex gap-1">
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500 [animation-delay:-0.3s]" />
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500 [animation-delay:-0.15s]" />
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500" />
          </span>
          实时流式中…
        </div>
      )}
    </div>
  );
}
