"use client";

import * as React from "react";

import {
  Cpu,
  Gauge,
  GitBranch,
  History,
  Loader2,
  Play,
  Plug,
  Sparkles,
  Square,
  Trophy,
  Zap,
} from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Progress } from "@/components/ui/progress";
import { api, http } from "@/lib/api";
import { cn } from "@/lib/utils";

interface StrategyItem {
  id: string;
  name: string;
  description: string;
  allowed_tools: string[];
}

interface BudgetStateView {
  tokens_available: boolean;
  tokens_used: number;
  max_tokens: number;
  tool_calls: number;
  max_tool_calls: number;
  elapsed_ms: number;
  max_wall_time_ms: number;
  consecutive_stalls: number;
  max_consecutive_stalls: number;
  progress_count: number;
  warned: boolean;
  stopped: boolean;
  stop_reason?: string;
}

interface BranchView {
  branch_id: string;
  solver_id: string;
  solver_kind: string;
  strategy?: string;
  status: string;
  stop_reason?: string;
  summary?: string;
  solved: boolean;
  reflection_count?: number;
  snapshot_count?: number;
  backtrack_count?: number;
  budget: BudgetStateView;
}

interface TreeNodeView {
  id: string;
  parent_id?: string;
  branch_id: string;
  round: number;
  score: number;
  summary: string;
  status: "active" | "dead_end" | "backtracked" | "solved" | string;
  tried_paths?: string[];
  visits: number;
  created_at: string;
}

interface EngineEventView {
  type: string;
  branch_id?: string;
  solver_id?: string;
  timestamp: string;
  summary?: string;
  stop_reason?: string;
}

interface RaceSnapshotView {
  has_run: boolean;
  run_id?: string;
  running: boolean;
  started_at?: string;
  enable_reflection?: boolean;
  enable_tree_search?: boolean;
  branches: BranchView[];
  tree_nodes?: TreeNodeView[];
  events: EngineEventView[];
  result?: {
    solved: boolean;
    flag?: string;
    winner_solver_id?: string;
    stop_reason: string;
    total_tokens: number;
    total_tool_calls: number;
    duration_ms: number;
  };
  error?: string;
}

interface AgentConnLite {
  id: number;
  label: string;
  adapter_kind: string;
  enabled: boolean;
}

function pct(used: number, max: number): number {
  if (max <= 0) return 0;
  return Math.min(100, Math.round((used / max) * 100));
}

function fmtSec(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return `${s}s`;
  return `${Math.floor(s / 60)}m${s % 60}s`;
}

export function EngineRacePanel({ taskId, canManage }: { taskId: string; canManage: boolean }) {
  const [strategies, setStrategies] = React.useState<StrategyItem[]>([]);
  const [maxBranches, setMaxBranches] = React.useState(3);
  const [connections, setConnections] = React.useState<AgentConnLite[]>([]);
  const [selectedStrategies, setSelectedStrategies] = React.useState<string[]>(["web"]);
  const [selectedConnIds, setSelectedConnIds] = React.useState<number[]>([]);

  const [maxTokens, setMaxTokens] = React.useState("150000");
  const [maxToolCalls, setMaxToolCalls] = React.useState("40");
  const [maxWallMin, setMaxWallMin] = React.useState("15");
  const [maxStalls, setMaxStalls] = React.useState("5");
  const [enableReflection, setEnableReflection] = React.useState(true);
  const [enableTreeSearch, setEnableTreeSearch] = React.useState(true);

  const [snap, setSnap] = React.useState<RaceSnapshotView | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState("");

  const totalSelected = selectedStrategies.length + selectedConnIds.length;

  const loadSnapshot = React.useCallback(async () => {
    try {
      const s = await api.getEngineRace(taskId);
      setSnap(s);
    } catch {
      // 忽略瞬时拉取失败
    }
  }, [taskId]);

  React.useEffect(() => {
    void api
      .engineStrategies()
      .then((res) => {
        setStrategies(res.strategies ?? []);
        if (res.max_branches) setMaxBranches(res.max_branches);
      })
      .catch(() => {});
    void http<{ connections?: AgentConnLite[] }>("/agenthub/connections")
      .then((res) => setConnections((res.connections ?? []).filter((c) => c.enabled)))
      .catch(() => {});
    void loadSnapshot();
  }, [loadSnapshot]);

  React.useEffect(() => {
    if (!snap?.running) return;
    const timer = window.setInterval(() => {
      void loadSnapshot();
    }, 1500);
    return () => window.clearInterval(timer);
  }, [snap?.running, loadSnapshot]);

  const toggleStrategy = (id: string) => {
    setSelectedStrategies((prev) => {
      if (prev.includes(id)) return prev.filter((x) => x !== id);
      if (prev.length + selectedConnIds.length >= maxBranches) return prev;
      return [...prev, id];
    });
  };

  const toggleConn = (id: number) => {
    setSelectedConnIds((prev) => {
      if (prev.includes(id)) return prev.filter((x) => x !== id);
      if (selectedStrategies.length + prev.length >= maxBranches) return prev;
      return [...prev, id];
    });
  };

  const startRace = async () => {
    setBusy(true);
    setError("");
    try {
      const next = await api.startEngineRace(taskId, {
        strategies: selectedStrategies,
        connection_ids: selectedConnIds,
        max_tokens: Number(maxTokens) || 150000,
        max_tool_calls: Number(maxToolCalls) || 40,
        max_wall_seconds: (Number(maxWallMin) || 15) * 60,
        max_consecutive_stalls: Number(maxStalls) || 5,
        enable_reflection: enableReflection,
        enable_tree_search: enableTreeSearch,
      });
      setSnap(next);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  const cancelRace = async () => {
    setBusy(true);
    setError("");
    try {
      const next = await api.cancelEngineRace(taskId);
      setSnap(next);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader className="pb-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <CardTitle className="flex items-center gap-2 text-base">
                <Zap className="size-4 text-primary" /> 统一引擎：多策略赛马与显式预算
              </CardTitle>
              <CardDescription>
                最多同时勾选 {maxBranches} 路 Solver（内置赛道专精 + 外接 CLI 混跑），任一命中确定性探针即广播取消其余分支。
              </CardDescription>
            </div>
            <div className="flex items-center gap-2">
              {snap?.running ? (
                <Button size="sm" variant="destructive" disabled={busy || !canManage} onClick={() => void cancelRace()}>
                  {busy ? <Loader2 className="size-3.5 animate-spin" /> : <Square className="size-3.5" />}
                  停止赛马
                </Button>
              ) : (
                <Button
                  size="sm"
                  disabled={busy || !canManage || totalSelected === 0}
                  onClick={() => void startRace()}
                >
                  {busy ? <Loader2 className="size-3.5 animate-spin" /> : <Play className="size-3.5" />}
                  启动运行 ({totalSelected}/{maxBranches})
                </Button>
              )}
            </div>
          </div>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {error ? <p className="text-destructive text-xs">{error}</p> : null}

          {/* 多策略选择 */}
          <div className="flex flex-col gap-1.5">
            <span className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
              <Cpu className="size-3.5" /> 内置异构策略子 Agent（D-CIPHER）
            </span>
            <div className="flex flex-wrap gap-1.5">
              {strategies.map((s) => {
                const active = selectedStrategies.includes(s.id);
                const disabled = !active && totalSelected >= maxBranches;
                return (
                  <Button
                    key={s.id}
                    type="button"
                    size="sm"
                    variant={active ? "default" : "outline"}
                    disabled={disabled || snap?.running}
                    onClick={() => toggleStrategy(s.id)}
                    className="h-7 px-2.5 text-xs"
                    title={s.description}
                  >
                    {s.name}
                  </Button>
                );
              })}
            </div>
          </div>

          {/* 外接 CLI 选择 */}
          {connections.length > 0 ? (
            <div className="flex flex-col gap-1.5">
              <span className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
                <Plug className="size-3.5" /> 外接 CLI / 智能体（按墙钟 + 工具数 + 无进展早停，Token 记 n/a）
              </span>
              <div className="flex flex-wrap gap-1.5">
                {connections.map((c) => {
                  const active = selectedConnIds.includes(c.id);
                  const disabled = !active && totalSelected >= maxBranches;
                  return (
                    <Button
                      key={c.id}
                      type="button"
                      size="sm"
                      variant={active ? "default" : "outline"}
                      disabled={disabled || snap?.running}
                      onClick={() => toggleConn(c.id)}
                      className="h-7 px-2.5 text-xs"
                    >
                      {c.label} ({c.adapter_kind})
                    </Button>
                  );
                })}
              </div>
            </div>
          ) : null}

          {/* 显式成本与进度预算（MAPTA） */}
          <div className="grid grid-cols-2 gap-2.5 rounded-lg border bg-muted/20 p-3 sm:grid-cols-4">
            <div className="grid gap-1">
              <Label className="text-[11px] text-muted-foreground">Token 上限（内置）</Label>
              <Input
                className="h-7 font-mono text-xs"
                value={maxTokens}
                disabled={snap?.running}
                onChange={(e) => setMaxTokens(e.target.value)}
              />
            </div>
            <div className="grid gap-1">
              <Label className="text-[11px] text-muted-foreground">工具调用上限</Label>
              <Input
                className="h-7 font-mono text-xs"
                value={maxToolCalls}
                disabled={snap?.running}
                onChange={(e) => setMaxToolCalls(e.target.value)}
              />
            </div>
            <div className="grid gap-1">
              <Label className="text-[11px] text-muted-foreground">最大时长（分钟）</Label>
              <Input
                className="h-7 font-mono text-xs"
                value={maxWallMin}
                disabled={snap?.running}
                onChange={(e) => setMaxWallMin(e.target.value)}
              />
            </div>
            <div className="grid gap-1">
              <Label className="text-[11px] text-muted-foreground">无进展早停（轮）</Label>
              <Input
                className="h-7 font-mono text-xs"
                value={maxStalls}
                disabled={snap?.running}
                onChange={(e) => setMaxStalls(e.target.value)}
              />
            </div>
          </div>

          {/* 二期增强开关：CRAKEN 自反思检索 + Tree-Search 快照回溯 */}
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              variant={enableReflection ? "default" : "outline"}
              disabled={snap?.running}
              onClick={() => setEnableReflection((v) => !v)}
              className="h-7 gap-1.5 px-2.5 text-xs"
            >
              <Sparkles className="size-3.5" />
              CRAKEN 自反思检索：{enableReflection ? "开启" : "关闭"}
            </Button>
            <Button
              type="button"
              size="sm"
              variant={enableTreeSearch ? "default" : "outline"}
              disabled={snap?.running}
              onClick={() => setEnableTreeSearch((v) => !v)}
              className="h-7 gap-1.5 px-2.5 text-xs"
            >
              <GitBranch className="size-3.5" />
              Tree-Search 快照回溯：{enableTreeSearch ? "开启" : "关闭"}
            </Button>
          </div>
        </CardContent>
      </Card>

      {/* 实时分支与预算进度 */}
      {snap?.has_run ? (
        <Card>
          <CardHeader className="pb-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <CardTitle className="flex items-center gap-2 text-sm">
                <Gauge className="size-4" /> 运行状态 · <span className="font-mono text-xs">{snap.run_id}</span>
              </CardTitle>
              <div className="flex items-center gap-2">
                {snap.running ? (
                  <Badge variant="secondary" className="gap-1 text-xs">
                    <Loader2 className="size-3 animate-spin" /> 运行中
                  </Badge>
                ) : snap.result?.solved ? (
                  <Badge className="gap-1 bg-emerald-600 text-xs text-white">
                    <Trophy className="size-3" /> 已解出（胜者：{snap.result.winner_solver_id}）
                  </Badge>
                ) : (
                  <Badge variant="outline" className="text-xs">
                    已结束 · {snap.result?.stop_reason || "stopped"}
                  </Badge>
                )}
              </div>
            </div>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <div className="grid gap-3 md:grid-cols-2 lg:grid-cols-3">
              {snap.branches.map((b) => (
                <div
                  key={b.branch_id}
                  className={cn(
                    "flex flex-col gap-2 rounded-lg border p-3 text-xs",
                    b.solved && "border-emerald-500/60 bg-emerald-500/5",
                    b.status === "race_lost" && "opacity-70",
                  )}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="truncate font-medium">{b.solver_id}</span>
                    <Badge variant={b.solved ? "default" : "outline"} className="text-[10px]">
                      {b.status === "solved"
                        ? "胜出"
                        : b.status === "race_lost"
                          ? "赛马收敛"
                          : b.status === "running"
                            ? "运行中"
                            : b.stop_reason || b.status}
                    </Badge>
                  </div>

                  {/* Token 预算条 */}
                  <div className="space-y-1">
                    <div className="flex justify-between text-[11px] text-muted-foreground">
                      <span>Tokens</span>
                      <span className="font-mono">
                        {b.budget.tokens_available
                          ? `${b.budget.tokens_used.toLocaleString()} / ${b.budget.max_tokens.toLocaleString()}`
                          : "n/a（外接 CLI）"}
                      </span>
                    </div>
                    {b.budget.tokens_available ? (
                      <Progress value={pct(b.budget.tokens_used, b.budget.max_tokens)} className="h-1.5" />
                    ) : null}
                  </div>

                  {/* 工具与时间 */}
                  <div className="space-y-1">
                    <div className="flex justify-between text-[11px] text-muted-foreground">
                      <span>工具 / 耗时 / 无进展</span>
                      <span className="font-mono">
                        {b.budget.tool_calls}/{b.budget.max_tool_calls} · {fmtSec(b.budget.elapsed_ms)} · 停滞{" "}
                        {b.budget.consecutive_stalls}/{b.budget.max_consecutive_stalls}
                      </span>
                    </div>
                    <Progress value={pct(b.budget.tool_calls, b.budget.max_tool_calls)} className="h-1.5" />
                  </div>

                  {/* 二期反思/快照/回溯计数 */}
                  {(b.reflection_count ?? 0) > 0 || (b.snapshot_count ?? 0) > 0 || (b.backtrack_count ?? 0) > 0 ? (
                    <div className="flex flex-wrap items-center gap-1.5 text-[10px]">
                      {(b.reflection_count ?? 0) > 0 ? (
                        <Badge variant="secondary" className="gap-1 px-1.5 py-0 text-[10px]">
                          <Sparkles className="size-2.5" /> 反思 {b.reflection_count}
                        </Badge>
                      ) : null}
                      {(b.snapshot_count ?? 0) > 0 ? (
                        <Badge variant="outline" className="gap-1 px-1.5 py-0 text-[10px]">
                          <GitBranch className="size-2.5" /> 快照 {b.snapshot_count}
                        </Badge>
                      ) : null}
                      {(b.backtrack_count ?? 0) > 0 ? (
                        <Badge variant="outline" className="gap-1 border-amber-500/40 px-1.5 py-0 text-[10px] text-amber-600 dark:text-amber-400">
                          <History className="size-2.5" /> 回溯 {b.backtrack_count}
                        </Badge>
                      ) : null}
                    </div>
                  ) : null}

                  {b.summary ? (
                    <p className="line-clamp-3 text-[11px] text-muted-foreground">{b.summary}</p>
                  ) : null}
                </div>
              ))}
            </div>

            {/* Tree-Search 探索快照树 */}
            {snap.tree_nodes && snap.tree_nodes.length > 0 ? (
              <div className="rounded-md border bg-muted/10 p-2.5">
                <div className="mb-2 flex items-center justify-between text-xs font-medium">
                  <span className="flex items-center gap-1.5">
                    <GitBranch className="size-3.5 text-primary" /> Tree-Search 状态快照树（{snap.tree_nodes.length} 节点）
                  </span>
                </div>
                <div className="grid max-h-44 gap-1.5 overflow-y-auto sm:grid-cols-2">
                  {snap.tree_nodes.map((node) => (
                    <div
                      key={node.id}
                      className={cn(
                        "flex flex-col gap-1 rounded border px-2 py-1.5 text-[11px]",
                        node.status === "solved" && "border-emerald-500/50 bg-emerald-500/5",
                        node.status === "dead_end" && "border-destructive/40 bg-destructive/5 opacity-80",
                        node.status === "backtracked" && "border-amber-500/50 bg-amber-500/5",
                      )}
                    >
                      <div className="flex items-center justify-between gap-1.5">
                        <span className="font-mono text-[10px] text-muted-foreground">
                          {node.id}
                          {node.parent_id ? ` ← ${node.parent_id}` : ""} · R{node.round}
                        </span>
                        <Badge variant="outline" className="px-1.5 py-0 text-[10px]">
                          {node.status === "solved"
                            ? "命中"
                            : node.status === "dead_end"
                              ? "死胡同"
                              : node.status === "backtracked"
                                ? "已回溯"
                                : "活跃"}
                        </Badge>
                      </div>
                      <p className="line-clamp-2 text-foreground/90">{node.summary}</p>
                      {node.tried_paths && node.tried_paths.length > 0 ? (
                        <span className="text-[10px] text-amber-600 dark:text-amber-400">
                          已排除 {node.tried_paths.length} 条失败路径
                        </span>
                      ) : null}
                    </div>
                  ))}
                </div>
              </div>
            ) : null}

            {snap.events.length > 0 ? (
              <div className="max-h-48 overflow-y-auto rounded-md border bg-muted/20 p-2 font-mono text-[11px]">
                {snap.events.slice(-20).map((ev, i) => (
                  <div key={`${ev.timestamp}-${i}`} className="flex items-start gap-2 py-0.5">
                    <span
                      className={cn(
                        "shrink-0",
                        ev.type === "reflection_hint"
                          ? "text-violet-500"
                          : ev.type === "backtrack"
                            ? "text-amber-500"
                            : ev.type === "snapshot"
                              ? "text-sky-500"
                              : "text-muted-foreground",
                      )}
                    >
                      [{ev.type}]
                    </span>
                    {ev.solver_id ? <span className="shrink-0 text-primary">{ev.solver_id}</span> : null}
                    <span className="min-w-0 flex-1 break-words">{ev.summary || ev.stop_reason || "—"}</span>
                  </div>
                ))}
              </div>
            ) : null}
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}
