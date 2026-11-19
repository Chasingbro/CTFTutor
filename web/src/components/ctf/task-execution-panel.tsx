"use client";

import * as React from "react";

import { History as HistoryIcon, Loader2, RefreshCw, Square } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { http } from "@/lib/api";
import { cn } from "@/lib/utils";

interface TaskSessionRow {
  id: number;
  connection_id: number;
  kind: string;
  title: string;
  status: string;
  flag_matched: boolean;
  last_activity_at: string;
  created_at: string;
}

interface ToolEvent {
  name?: string;
  input?: string;
  output?: string;
}

interface AgentTurn {
  id: number;
  role: string;
  content: string;
  tool_events?: ToolEvent[] | null;
  elapsed_ms: number;
}

interface PlatformChallenge {
  id: number;
  challenge_id: string;
  title: string;
  status: string;
  environment?: { status?: string };
}

interface PlatformSubmission {
  id: number;
  state: string;
  last_error_code: string;
}

const STATUS_TEXT: Record<string, string> = {
  open: "运行中",
  awaiting_reply: "等待回复",
  done: "已完成",
  failed: "失败",
  canceled: "已取消",
  interrupted: "已中断",
};

const ACTIVE_STATUS = new Set(["open", "awaiting_reply"]);
const TERMINAL_STATUS = new Set(["done", "failed", "canceled", "interrupted"]);

const SUBMISSION_TEXT: Record<string, string> = {
  intent: "待审批",
  approved: "已批准",
  submitting: "提交中",
  submitted: "已提交",
  rejected: "未通过",
  unknown: "未知（需对账）",
  canceled: "已取消",
};

function isProgressTurn(t: AgentTurn): boolean {
  return t.role === "system" && (t.tool_events ?? []).some((e) => e.name === "progress");
}

function progressPhase(t: AgentTurn): string {
  const ev = (t.tool_events ?? []).find((e) => e.name === "progress");
  return ev?.input || "进展";
}

function toolChips(t: AgentTurn): string[] {
  return (t.tool_events ?? [])
    .filter((e) => e.name && e.name !== "progress")
    .map((e) => (e.input ? `${e.name} · ${e.input.slice(0, 40)}` : (e.name as string)));
}

function isHubDisabled(e: unknown): boolean {
  if ((e as { status?: number } | null)?.status === 503) return true;
  return errorText(e).includes("未启用");
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

function formatElapsed(ms: number): string {
  const sec = Math.floor(ms / 1000);
  if (sec < 60) return `${sec}s`;
  const min = Math.floor(sec / 60);
  if (min < 60) return `${min}m ${sec % 60}s`;
  return `${Math.floor(min / 60)}h ${min % 60}m`;
}

// 运行中按当前时刻算，结束后按最后一次活动时间算，避免历史运行耗时继续增长。
function elapsedSince(session: TaskSessionRow, terminal: boolean, now: number): number {
  const start = Date.parse(session.created_at);
  const end = terminal ? Date.parse(session.last_activity_at) : now;
  if (!Number.isFinite(start) || !Number.isFinite(end)) return 0;
  return Math.max(0, end - start);
}

/**
 * 题目详情「执行」区：当前运行的会话状态、裁决结果与平台提交证据，以及历史运行的只读回合。
 * 解出与否只认本地探针（flag_matched），agent 的文本自述不作为通过依据。
 */
// mergeTurns 按 id 去重升序合并：最新页、更早页、增量轮询都走这里，
// 迟到的旧请求因此不能覆盖或打乱已显示的回合。
function mergeTurns(current: AgentTurn[], incoming: AgentTurn[]): AgentTurn[] {
  if (incoming.length === 0) return current;
  const byID = new Map<number, AgentTurn>();
  for (const turn of current) byID.set(turn.id, turn);
  for (const turn of incoming) byID.set(turn.id, turn);
  return [...byID.values()].sort((a, b) => a.id - b.id);
}

export function TaskExecutionPanel({ taskId, initialSessionId }: { taskId: string; initialSessionId?: string }) {
  const [sessions, setSessions] = React.useState<TaskSessionRow[]>([]);
  const [selectedId, setSelectedId] = React.useState<number | null>(null);
  const [turns, setTurns] = React.useState<AgentTurn[]>([]);
  const [hasMore, setHasMore] = React.useState(false);
  const [loadingOlder, setLoadingOlder] = React.useState(false);
  const [disabled, setDisabled] = React.useState(false);
  const [error, setError] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [now, setNow] = React.useState(() => Date.now());
  const [platform, setPlatform] = React.useState<PlatformChallenge | null>(null);
  const [submissions, setSubmissions] = React.useState<PlatformSubmission[]>([]);
  // 请求代次：切换运行后，上一个会话迟到的响应必须被丢弃。
  const genRef = React.useRef(0);
  const lastIDRef = React.useRef(0);

  React.useEffect(() => {
    lastIDRef.current = turns.length > 0 ? turns[turns.length - 1].id : 0;
  }, [turns]);

  const loadSessions = React.useCallback(async () => {
    try {
      const res = await http<{ items?: TaskSessionRow[] }>(`/tasks/${taskId}/agenthub`);
      const items = res.items ?? [];
      setSessions(items);
      setDisabled(false);
      setError("");
      // 服务端按 updated_at 倒序返回，首项即最新一次运行；深链接优先选中指定运行。
      setSelectedId((cur) => {
        if (cur !== null && items.some((s) => s.id === cur)) return cur;
        const wanted = initialSessionId ? Number(initialSessionId) : Number.NaN;
        if (Number.isFinite(wanted) && items.some((s) => s.id === wanted)) return wanted;
        return items[0]?.id ?? null;
      });
    } catch (e) {
      if (isHubDisabled(e)) {
        setDisabled(true);
        setSessions([]);
        setSelectedId(null);
        return;
      }
      setError(errorText(e));
    }
  }, [taskId, initialSessionId]);

  const syncStatus = React.useCallback((id: number, status?: string) => {
    if (!status) return;
    // 回合接口的 session.status 是最新状态，回写列表行让选中态与轮询判断同步。
    setSessions((prev) => prev.map((s) => (s.id === id ? { ...s, status } : s)));
  }, []);

  // loadLatest 取最新一页（游标分页），用于首次进入与手动刷新。
  const loadLatest = React.useCallback(
    async (id: number) => {
      const gen = ++genRef.current;
      try {
        const res = await http<{ items?: AgentTurn[]; has_more?: boolean; session?: { status?: string } }>(
          `/agenthub/sessions/${id}/turns?latest=1&limit=200`,
        );
        if (gen !== genRef.current) return;
        setTurns(res.items ?? []);
        setHasMore(Boolean(res.has_more));
        syncStatus(id, res.session?.status);
      } catch (e) {
        if (gen === genRef.current) setError(errorText(e));
      }
    },
    [syncStatus],
  );

  // pollSince 只追加游标之后的新回合；与分页共用 mergeTurns 去重。
  const pollSince = React.useCallback(
    async (id: number) => {
      const gen = genRef.current;
      try {
        const res = await http<{ items?: AgentTurn[]; session?: { status?: string } }>(
          `/agenthub/sessions/${id}/turns?since=${lastIDRef.current}&limit=200`,
        );
        if (gen !== genRef.current) return;
        setTurns((prev) => mergeTurns(prev, res.items ?? []));
        syncStatus(id, res.session?.status);
      } catch (e) {
        if (gen === genRef.current) setError(errorText(e));
      }
    },
    [syncStatus],
  );

  const loadOlder = async () => {
    if (selectedId === null || loadingOlder || !hasMore) return;
    const oldest = turns[0]?.id ?? 0;
    if (!oldest) return;
    const gen = genRef.current;
    setLoadingOlder(true);
    try {
      const res = await http<{ items?: AgentTurn[]; has_more?: boolean }>(
        `/agenthub/sessions/${selectedId}/turns?before=${oldest}&limit=200`,
      );
      if (gen !== genRef.current) return;
      setTurns((prev) => mergeTurns(res.items ?? [], prev));
      setHasMore(Boolean(res.has_more));
    } catch (e) {
      if (gen === genRef.current) setError(errorText(e));
    } finally {
      setLoadingOlder(false);
    }
  };

  React.useEffect(() => {
    void loadSessions();
  }, [loadSessions]);

  React.useEffect(() => {
    if (selectedId === null) {
      genRef.current++;
      setTurns([]);
      setHasMore(false);
      return;
    }
    // 换选会话先清空，避免把上一次运行的回合挂到新会话名下。
    setTurns([]);
    setHasMore(false);
    void loadLatest(selectedId);
  }, [selectedId, loadLatest]);

  // 只轮询选中的运行；非终态才刷新，结束或卸载即停。
  const selectedStatus = sessions.find((s) => s.id === selectedId)?.status ?? "";
  const active = ACTIVE_STATUS.has(selectedStatus);
  React.useEffect(() => {
    if (selectedId === null || !active) return;
    const timer = window.setInterval(() => {
      void pollSince(selectedId);
      setNow(Date.now());
    }, 3000);
    return () => window.clearInterval(timer);
  }, [selectedId, active, pollSince]);

  // 平台证据：非平台题 404，静默降级为「没有平台提交」。
  React.useEffect(() => {
    let alive = true;
    void (async () => {
      try {
        const summary = await http<PlatformChallenge | null>(`/tasks/${taskId}/platform`);
        const subs = await http<{ items?: PlatformSubmission[] }>(`/tasks/${taskId}/platform/submissions`).catch(
          () => ({ items: [] as PlatformSubmission[] }),
        );
        if (!alive) return;
        setPlatform(summary);
        setSubmissions(subs.items ?? []);
      } catch {
        if (!alive) return;
        setPlatform(null);
        setSubmissions([]);
      }
    })();
    return () => {
      alive = false;
    };
  }, [taskId]);

  const cancel = async () => {
    if (selectedId === null) return;
    setBusy(true);
    setError("");
    try {
      await http(`/agenthub/sessions/${selectedId}/cancel`, { method: "POST" });
      await loadSessions();
      await loadLatest(selectedId);
    } catch (e) {
      setError(errorText(e));
      await loadSessions();
    } finally {
      setBusy(false);
    }
  };

  if (disabled) {
    return (
      <Card>
        <CardContent className="p-4 text-muted-foreground text-sm">
          agent 平台接入未启用；启用后这里会显示本题的 agent 运行状态与回合。
        </CardContent>
      </Card>
    );
  }

  const selected = sessions.find((s) => s.id === selectedId) ?? null;
  const history = sessions.filter((s) => s.id !== selectedId);
  const terminal = TERMINAL_STATUS.has(selectedStatus);
  const elapsedMs = selected ? elapsedSince(selected, terminal, now) : 0;
  const progressTurns = turns.filter(isProgressTurn);
  const bubbleTurns = turns.filter((t) => !isProgressTurn(t));
  const latestSubmission = submissions.reduce<PlatformSubmission | null>(
    (acc, s) => (acc === null || s.id > acc.id ? s : acc),
    null,
  );

  return (
    <div className="flex flex-col gap-4">
      {error ? (
        <div className="flex items-center justify-between gap-3 rounded-md border border-destructive/40 bg-destructive/10 px-4 py-2 text-destructive text-sm">
          <span>{error}</span>
          <Button size="sm" variant="ghost" onClick={() => setError("")}>
            忽略
          </Button>
        </div>
      ) : null}

      <Card>
        <CardHeader>
          <CardTitle className="flex flex-wrap items-center gap-2 text-base">
            {selected && selected.id !== sessions[0]?.id ? "选中的历史运行" : "当前运行"}
            {selected ? (
              <span className="font-normal text-muted-foreground text-sm">
                {selected.title || `会话 #${selected.id}`}
              </span>
            ) : null}
          </CardTitle>
          <CardDescription>状态与耗时来自会话；是否解出只由本地探针裁决，不看 agent 的文本自述。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3 text-sm">
          {selected ? (
            <>
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant={terminal ? "outline" : "default"}>
                  {STATUS_TEXT[selectedStatus] ?? (selectedStatus || "未知")}
                </Badge>
                <span className="text-muted-foreground text-xs">
                  连接 #{selected.connection_id}
                  {selected.kind ? ` · ${selected.kind}` : ""}
                </span>
                <span className="font-mono text-xs">耗时 {formatElapsed(elapsedMs)}</span>
                {active ? (
                  <Button size="sm" variant="outline" disabled={busy} onClick={() => void cancel()}>
                    {busy ? <Loader2 className="size-3.5 animate-spin" /> : <Square className="size-3.5" />} 取消运行
                  </Button>
                ) : null}
                <Button size="sm" variant="ghost" onClick={() => void loadSessions()}>
                  <RefreshCw className="size-3.5" /> 刷新
                </Button>
              </div>

              <div className="flex flex-wrap items-center gap-2 rounded-md border px-3 py-2">
                <span className="text-muted-foreground text-xs">验证</span>
                {selected.flag_matched ? (
                  <Badge className="bg-emerald-600">flag 探针已通过</Badge>
                ) : (
                  <Badge variant="outline">flag 探针未通过</Badge>
                )}
                <span className="text-muted-foreground text-xs">只认 submit_flag 的探针裁决。</span>
              </div>

              <div className="flex flex-wrap items-center gap-2 rounded-md border px-3 py-2">
                <span className="text-muted-foreground text-xs">平台提交</span>
                {platform ? (
                  <>
                    <span className="text-xs">
                      {platform.title || `#${platform.id}`}
                      {platform.challenge_id ? ` · ${platform.challenge_id}` : ""} · {platform.status}
                    </span>
                    {platform.environment?.status ? (
                      <span className="text-muted-foreground text-xs">环境 {platform.environment.status}</span>
                    ) : null}
                    {latestSubmission ? (
                      <Badge variant="outline" className="text-xs">
                        #{latestSubmission.id} {SUBMISSION_TEXT[latestSubmission.state] ?? latestSubmission.state}
                        {latestSubmission.last_error_code ? ` (${latestSubmission.last_error_code})` : ""}
                      </Badge>
                    ) : (
                      <span className="text-muted-foreground text-xs">还没有提交记录</span>
                    )}
                  </>
                ) : (
                  <span className="text-muted-foreground text-xs">本题没有关联 CTF 平台题目。</span>
                )}
              </div>
            </>
          ) : (
            <p className="text-muted-foreground">
              还没有 agent 运行。到「概览」把这道题派给 Agent 平台后，运行状态会出现在这里。
            </p>
          )}
        </CardContent>
      </Card>

      {history.length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">历史运行 {history.length}</CardTitle>
            <CardDescription>只读查看；取消只作用于当前选中的运行。</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-2 text-sm">
            {history.map((s) => (
              <button
                key={s.id}
                type="button"
                className="flex items-center justify-between gap-2 rounded-md border px-3 py-2 text-left hover:bg-muted"
                onClick={() => setSelectedId(s.id)}
              >
                <span className="min-w-0">
                  <span className="block truncate">{s.title || `会话 #${s.id}`}</span>
                  <span className="text-muted-foreground text-xs">
                    连接 #{s.connection_id}
                    {s.kind ? ` · ${s.kind}` : ""} · {s.created_at}
                  </span>
                </span>
                <span className="flex shrink-0 items-center gap-2">
                  <Badge variant="outline" className="text-xs">
                    {STATUS_TEXT[s.status] ?? s.status}
                  </Badge>
                  {s.flag_matched ? <Badge className="bg-emerald-600 text-xs">flag</Badge> : null}
                </span>
              </button>
            ))}
          </CardContent>
        </Card>
      ) : null}

      {selected ? (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">
              回合 {turns.length}
              {hasMore ? "+" : ""}
              {selected.title ? ` · ${selected.title}` : ""}
            </CardTitle>
            <CardDescription>{active ? "运行中，每 3 秒追加新回合。" : "运行已结束，不再刷新。"}</CardDescription>
          </CardHeader>
          <CardContent className="flex max-h-[480px] flex-col gap-3 overflow-y-auto">
            {hasMore ? (
              <div className="flex justify-center border-b pb-2">
                <Button size="sm" variant="ghost" disabled={loadingOlder} onClick={() => void loadOlder()}>
                  {loadingOlder ? <Loader2 className="size-3.5 animate-spin" /> : <HistoryIcon className="size-3.5" />}
                  加载更早的回合
                </Button>
              </div>
            ) : null}
            {progressTurns.length > 0 ? (
              <div className="flex flex-wrap items-center gap-1 border-b pb-2">
                {progressTurns.map((t) => (
                  <span key={t.id} className="rounded-full bg-secondary px-2 py-0.5 text-[10px]">
                    {progressPhase(t)}
                    {t.content ? `：${t.content.slice(0, 24)}` : ""}
                  </span>
                ))}
              </div>
            ) : null}
            {bubbleTurns.map((t) => (
              <div key={t.id} className={cn("flex", t.role === "user" ? "justify-end" : "justify-start")}>
                <div
                  className={cn(
                    "max-w-[85%] whitespace-pre-wrap break-words rounded-lg px-3 py-2 text-sm",
                    t.role === "user" && "bg-primary text-primary-foreground",
                    t.role === "assistant" && "bg-muted",
                    t.role === "error" && "border border-destructive/40 bg-destructive/10 text-destructive",
                  )}
                >
                  {t.content}
                  {toolChips(t).length > 0 ? (
                    <div className="mt-1 flex flex-wrap gap-1">
                      {toolChips(t).map((chip) => (
                        <span
                          key={`${t.id}-${chip}`}
                          className="rounded border bg-background/60 px-1 py-0.5 font-mono text-[10px] text-muted-foreground"
                        >
                          {chip}
                        </span>
                      ))}
                    </div>
                  ) : null}
                  {t.elapsed_ms > 0 ? (
                    <span className="ml-2 text-[10px] opacity-60">{(t.elapsed_ms / 1000).toFixed(1)}s</span>
                  ) : null}
                </div>
              </div>
            ))}
            {turns.length === 0 ? (
              <div className="py-8 text-center text-muted-foreground">这次运行还没有回合。</div>
            ) : null}
            {selectedStatus === "awaiting_reply" ? (
              <div className="flex items-center gap-2 text-muted-foreground">
                <Loader2 className="size-4 animate-spin" /> 平台生成中…
              </div>
            ) : null}
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}
