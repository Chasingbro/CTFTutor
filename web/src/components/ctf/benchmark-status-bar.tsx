"use client";

import * as React from "react";

import { CheckCircle2, ChevronDown, ChevronRight, ChevronUp, Copy, Eye, EyeOff, Flag, Loader2, RefreshCw, Trophy } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { http } from "@/lib/api";

interface BenchmarkChallengeItem {
  unique_code: string;
  description?: string;
  difficulty?: string;
  total_score: number;
  flag_count: number;
  correct_flag_count: number;
  is_completed: boolean;
  container_status?: string;
  container_addr?: string[];
  active_worker?: string;
}

interface BenchmarkFlagItem {
  candidate: string;
  solver_id: string;
  status: string;
  found_at: string;
  detail?: string;
}

interface BenchmarkStatusResp {
  enabled: boolean;
  total_challenges?: number;
  solved_count?: number;
  total_flags?: number;
  total_correct_flags?: number;
  total_score?: number;
  active_containers?: number;
  max_active_containers?: number;
  challenges?: BenchmarkChallengeItem[];
  flags?: BenchmarkFlagItem[];
  fetch_error?: string;
  stale?: boolean;
  snapshot_at?: string | null;
}

export function BenchmarkStatusBar({ taskId, running }: { taskId: string; running: boolean }) {
  const [data, setData] = React.useState<BenchmarkStatusResp | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [expanded, setExpanded] = React.useState(false);
  const [tab, setTab] = React.useState<"challenges" | "flags">("challenges");
  const [filter, setFilter] = React.useState<"all" | "active" | "solved" | "todo">("all");
  const [revealedFlags, setRevealedFlags] = React.useState<Record<number, boolean>>({});
  const [expandedCode, setExpandedCode] = React.useState<string | null>(null);

  const load = React.useCallback(async () => {
    if (!taskId) return;
    setLoading(true);
    try {
      const res = await http<BenchmarkStatusResp>(`/tasks/${encodeURIComponent(taskId)}/benchmark/status`);
      setData(res);
    } catch {
      // 忽略瞬时轮询错误
    } finally {
      setLoading(false);
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
  }, [load]);

  React.useEffect(() => {
    if (!running || !data?.enabled) return;
    const timer = setInterval(() => void load(), 15000);
    return () => clearInterval(timer);
  }, [running, data?.enabled, load]);

  if (!data?.enabled) return null;

  const challenges = data.challenges ?? [];
  const flags = data.flags ?? [];
  const filteredChallenges = challenges.filter((c) => {
    if (filter === "active") return Boolean(c.active_worker || c.container_status === "running");
    if (filter === "solved") return c.is_completed;
    if (filter === "todo") return !c.is_completed;
    return true;
  });

  const maskFlag = (s: string) => {
    if (!s || s === "[已脱敏]") return s;
    if (s.length <= 12) return `${s.slice(0, 4)}****`;
    return `${s.slice(0, 8)}…${s.slice(-4)}`;
  };

  const emptyHint =
    challenges.length === 0 && data.fetch_error ? "平台题单暂不可达，且本地还没有可用快照" : "暂无符合条件的题目";

  return (
    <div className="shrink-0 border-b bg-muted/20 px-4 py-2 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="inline-flex items-center gap-1 font-medium">
            <Trophy className="size-3.5 text-amber-500" /> 无人评测实时战况
          </span>
          <Badge variant="secondary" className="font-mono text-[11px]">
            已解 {data.solved_count ?? 0} / {data.total_challenges ?? 0} 题
          </Badge>
          <Badge variant="outline" className="font-mono text-[11px] text-emerald-600 dark:text-emerald-400">
            总分 {data.total_score ?? 0}
          </Badge>
          <Badge variant="outline" className="font-mono text-[11px]">
            活跃容器 {data.active_containers ?? 0} / {data.max_active_containers ?? 3}
          </Badge>
          <Badge variant="outline" className="font-mono text-[11px]">
            <Flag className="mr-1 size-3" /> 平台通过 Flag {data.total_correct_flags ?? flags.length} / {data.total_flags ?? (data.total_challenges || 0)}
            {flags.length > 0 ? `（本地记录 ${flags.length}）` : ""}
          </Badge>
          {data.fetch_error ? <span className="text-amber-600">{data.fetch_error}</span> : null}
          {data.stale ? (
            <Badge variant="outline" className="h-4 px-1 text-[10px] text-amber-600 dark:text-amber-400">
              本地快照{data.snapshot_at ? ` · ${new Date(data.snapshot_at).toLocaleString()}` : ""}
            </Badge>
          ) : null}
        </div>
        <div className="flex items-center gap-1.5">
          <Button type="button" variant="ghost" size="sm" className="h-6 px-2 text-[11px]" onClick={() => void load()} disabled={loading}>
            {loading ? <Loader2 className="mr-1 size-3 animate-spin" /> : <RefreshCw className="mr-1 size-3" />}
            刷新
          </Button>
          <Button type="button" variant="outline" size="sm" className="h-6 px-2 text-[11px]" onClick={() => setExpanded((v) => !v)}>
            {expanded ? <ChevronUp className="mr-1 size-3" /> : <ChevronDown className="mr-1 size-3" />}
            {expanded ? "收起详情" : "展开题目与 Flag"}
          </Button>
        </div>
      </div>

      {expanded ? (
        <div className="mt-2 space-y-2 rounded-md border bg-background p-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="inline-flex rounded border p-0.5">
              <Button
                type="button"
                size="sm"
                variant={tab === "challenges" ? "secondary" : "ghost"}
                className="h-6 px-2 text-[11px]"
                onClick={() => setTab("challenges")}
              >
                逐题进度 ({challenges.length})
              </Button>
              <Button
                type="button"
                size="sm"
                variant={tab === "flags" ? "secondary" : "ghost"}
                className="h-6 px-2 text-[11px]"
                onClick={() => setTab("flags")}
              >
                已获取 Flag ({flags.length})
              </Button>
            </div>
            {tab === "challenges" ? (
              <div className="flex items-center gap-1">
                {(["all", "active", "solved", "todo"] as const).map((k) => (
                  <Button
                    key={k}
                    type="button"
                    size="sm"
                    variant={filter === k ? "secondary" : "ghost"}
                    className="h-6 px-2 text-[11px]"
                    onClick={() => setFilter(k)}
                  >
                    {k === "all" ? "全部" : k === "active" ? "进行中" : k === "solved" ? "已解出" : "未完成"}
                  </Button>
                ))}
              </div>
            ) : null}
          </div>

          {tab === "challenges" ? (
            <div className="max-h-56 overflow-y-auto rounded border">
              {filteredChallenges.length === 0 ? (
                <div className="p-3 text-center text-muted-foreground">{emptyHint}</div>
              ) : (
                <div className="divide-y">
                  {filteredChallenges.map((c) => {
                    const copyFull = () => {
                      const text = [
                        `[${c.unique_code}] (${c.difficulty || "unknown"} · ${c.total_score}分)`,
                        c.container_addr?.length ? `地址: ${c.container_addr.join(", ")}` : "",
                        c.description || "",
                      ]
                        .filter(Boolean)
                        .join("\n");
                      void navigator.clipboard.writeText(text);
                      toast.success(`已复制 ${c.unique_code} 完整题面`);
                    };
                    const isRowOpen = expandedCode === c.unique_code;
                    return (
                      <div key={c.unique_code} className="px-2.5 py-1.5 hover:bg-muted/30">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <button
                            type="button"
                            aria-expanded={isRowOpen}
                            onClick={() => setExpandedCode((prev) => (prev === c.unique_code ? null : c.unique_code))}
                            className="flex min-w-0 flex-1 items-center gap-2 text-left"
                          >
                            {isRowOpen ? (
                              <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" />
                            ) : (
                              <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" />
                            )}
                            {c.is_completed ? (
                              <CheckCircle2 className="size-3.5 shrink-0 text-emerald-500" />
                            ) : (
                              <span className="size-2 shrink-0 rounded-full bg-muted-foreground/40" />
                            )}
                            <span className="shrink-0 font-mono font-medium">{c.unique_code}</span>
                            {c.difficulty ? (
                              <Badge variant="outline" className="h-4 shrink-0 px-1 text-[10px]">
                                {c.difficulty}
                              </Badge>
                            ) : null}
                            <span className="shrink-0 font-mono text-muted-foreground">{c.total_score}分</span>
                            <span className="min-w-0 truncate text-muted-foreground hover:text-foreground">
                              {c.description || "（无题面描述）"}
                            </span>
                          </button>
                          <div className="flex shrink-0 items-center gap-1.5">
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon"
                              className="size-5 text-muted-foreground hover:text-foreground"
                              title="复制完整题目信息"
                              onClick={copyFull}
                            >
                              <Copy className="size-3" />
                            </Button>
                            {c.active_worker ? (
                              <Badge variant="secondary" className="h-4 px-1.5 text-[10px]">
                                {c.active_worker}
                              </Badge>
                            ) : null}
                            {c.container_status === "running" ? (
                              <Badge className="h-4 bg-sky-500/15 px-1.5 text-[10px] text-sky-600 dark:text-sky-300">
                                容器运行中
                              </Badge>
                            ) : null}
                            <span className="font-mono text-[11px] text-muted-foreground">
                              {c.correct_flag_count}/{c.flag_count || 1}
                            </span>
                          </div>
                        </div>
                        {isRowOpen ? (
                          <div className="mt-2 ml-5 space-y-2 rounded-md border bg-muted/40 p-2.5 text-xs">
                            <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-1.5">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="font-mono font-semibold">{c.unique_code}</span>
                                {c.difficulty ? (
                                  <Badge variant="outline" className="h-4 px-1 text-[10px]">
                                    {c.difficulty}
                                  </Badge>
                                ) : null}
                                <Badge variant="secondary" className="h-4 px-1 text-[10px]">
                                  {c.total_score} 分
                                </Badge>
                                <span className="font-mono text-[11px] text-muted-foreground">
                                  Flag {c.correct_flag_count}/{c.flag_count || 1}
                                </span>
                              </div>
                              <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                className="h-6 gap-1 px-2 text-[11px]"
                                onClick={copyFull}
                              >
                                <Copy className="size-3" /> 复制完整题面
                              </Button>
                            </div>
                            {c.container_addr?.length ? (
                              <div className="rounded bg-background/80 px-2 py-1 font-mono text-[11px]">
                                容器地址：{c.container_addr.join(" , ")}
                              </div>
                            ) : null}
                            <div className="max-h-60 overflow-y-auto whitespace-pre-wrap break-words leading-relaxed text-foreground">
                              {c.description || "暂无题面描述"}
                            </div>
                          </div>
                        ) : null}
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          ) : (
            <div className="max-h-56 overflow-y-auto rounded border">
              {flags.length === 0 ? (
                <div className="p-3 text-center text-muted-foreground">暂未记录到 Flag</div>
              ) : (
                <div className="divide-y">
                  {flags.map((f, idx) => {
                    const shown = Boolean(revealedFlags[idx]);
                    return (
                      <div key={`${f.found_at}-${idx}`} className="flex items-center justify-between gap-2 px-2.5 py-1.5">
                        <div className="flex min-w-0 items-center gap-2">
                          <Flag className="size-3.5 shrink-0 text-emerald-500" />
                          <code className="truncate font-mono text-[11px]">{shown ? f.candidate : maskFlag(f.candidate)}</code>
                          <Badge variant="outline" className="h-4 shrink-0 px-1 text-[10px]">
                            {f.solver_id}
                          </Badge>
                        </div>
                        <div className="flex shrink-0 items-center gap-1">
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon"
                            className="size-6"
                            onClick={() => setRevealedFlags((prev) => ({ ...prev, [idx]: !prev[idx] }))}
                            title={shown ? "隐藏明文" : "展开明文"}
                          >
                            {shown ? <EyeOff className="size-3" /> : <Eye className="size-3" />}
                          </Button>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon"
                            className="size-6"
                            onClick={() => {
                              void navigator.clipboard.writeText(f.candidate);
                              toast.success("已复制 Flag");
                            }}
                            title="复制 Flag"
                          >
                            <Copy className="size-3" />
                          </Button>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          )}
        </div>
      ) : null}
    </div>
  );
}
