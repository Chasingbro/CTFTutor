"use client";

import * as React from "react";

import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Flag,
  GitFork,
  Loader2,
  MessageSquarePlus,
  Pause,
  Play,
  Radar,
  RefreshCw,
  Send,
  Sparkles,
  Trophy,
  XCircle,
  Zap,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { api } from "@/lib/api";

type RaceGroupsResp = Awaited<ReturnType<typeof api.listTaskRaceGroups>>;
type RaceGroupItem = RaceGroupsResp["groups"][number];

interface ProfileOption {
  id: number;
  name: string;
  model: string;
}

export interface FusedRaceControlBarProps {
  taskId: number | string;
  canManage: boolean;
  profiles?: ProfileOption[];
  onFocusWorkerIntent?: (intentId: string) => void;
  onChanged?: () => void;
}

function groupStatusBadge(status: RaceGroupItem["status"]) {
  switch (status) {
    case "scouting":
      return <Badge className="bg-sky-500/15 text-sky-700 hover:bg-sky-500/15 dark:text-sky-300">L1 侦察中</Badge>;
    case "running":
      return <Badge className="bg-indigo-500/15 text-indigo-700 hover:bg-indigo-500/15 dark:text-indigo-300">赛马推进中</Badge>;
    case "awaiting_decision":
      return <Badge className="bg-amber-500/15 text-amber-700 hover:bg-amber-500/15 dark:text-amber-300">候选 Flag 待裁决</Badge>;
    case "solved":
      return <Badge className="bg-emerald-500/15 text-emerald-700 hover:bg-emerald-500/15 dark:text-emerald-300">已破题</Badge>;
    case "exhausted":
      return <Badge variant="secondary">预算耗尽</Badge>;
    default:
      return <Badge variant="outline">{status}</Badge>;
  }
}

export function FusedRaceControlBar({
  taskId,
  canManage,
  profiles = [],
  onFocusWorkerIntent,
  onChanged,
}: FusedRaceControlBarProps) {
  const [data, setData] = React.useState<RaceGroupsResp | null>(null);
  const [launching, setLaunching] = React.useState<string>("");
  const [scoutFirst, setScoutFirst] = React.useState(true);
  const [collapsed, setCollapsed] = React.useState<Record<string, boolean>>({});

  // Level 2: Steer (live mid-run human injection)
  const [steerIntentId, setSteerIntentId] = React.useState<number | null>(null);
  const [steerMsg, setSteerMsg] = React.useState("");
  const [steerBroadcast, setSteerBroadcast] = React.useState(false);
  const [steerBusy, setSteerBusy] = React.useState(false);

  // Level 3: Fork human branch
  const [forkGroupId, setForkGroupId] = React.useState<string | null>(null);
  const [forkStrategy, setForkStrategy] = React.useState("hypothesis_first");
  const [forkProfileId, setForkProfileId] = React.useState<string>("default");
  const [forkHint, setForkHint] = React.useState("");
  const [forkBusy, setForkBusy] = React.useState(false);

  // Level 4: Flag decision feedback
  const [rejectFeedback, setRejectFeedback] = React.useState<Record<string, string>>({});
  const [decidingKey, setDecidingKey] = React.useState<string>("");

  const load = React.useCallback(async () => {
    try {
      const res = await api.listTaskRaceGroups(taskId);
      setData(res);
    } catch {
      // ignore polling hiccups
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
    const onSync = () => void load();
    window.addEventListener("ctftutor:tasks-changed", onSync);
    window.addEventListener("ctftutor:challenge-refresh", onSync);
    const timer = window.setInterval(() => void load(), 3500);
    return () => {
      window.removeEventListener("ctftutor:tasks-changed", onSync);
      window.removeEventListener("ctftutor:challenge-refresh", onSync);
      window.clearInterval(timer);
    };
  }, [load]);

  const handleQuickLaunch = async (branches: 1 | 2 | 3) => {
    setLaunching(`b${branches}`);
    try {
      if (branches === 1) {
        await api.dispatchFusedRace(taskId, {
          mode: "single",
          seed_first_intent: true,
        });
        toast.success("已启动单路内置引擎");
      } else {
        await api.dispatchFusedRace(taskId, {
          mode: "race",
          branches,
          scout_first: scoutFirst,
        });
        toast.success(
          scoutFirst
            ? `已启动 ${branches} 路融合赛马（先跑 L1 侦察底座，完成后自动分叉）`
            : `已直接启动 ${branches} 路异构赛马`,
        );
      }
      await load();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      onChanged?.();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "启动失败");
    } finally {
      setLaunching("");
    }
  };

  const handleSendSteer = async (intentId: number) => {
    const msg = steerMsg.trim();
    if (!msg) return;
    setSteerBusy(true);
    try {
      const res = await api.steerTaskIntent(taskId, intentId, {
        message: msg,
        broadcast_group: steerBroadcast,
      });
      toast.success(`已向 ${res.steered_intent_ids.length} 个运行中分支注入实时指令`);
      setSteerMsg("");
      setSteerIntentId(null);
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "实时插话失败");
    } finally {
      setSteerBusy(false);
    }
  };

  const handleForkBranch = async (groupId: string) => {
    setForkBusy(true);
    try {
      await api.forkRaceGroupBranch(taskId, groupId, {
        strategy: forkStrategy,
        llm_profile_id: forkProfileId !== "default" ? Number(forkProfileId) : undefined,
        prompt_hint: forkHint.trim(),
      });
      toast.success("已基于本目标已证实线索追加人工分支");
      setForkHint("");
      setForkGroupId(null);
      await load();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      onChanged?.();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "追加分支失败");
    } finally {
      setForkBusy(false);
    }
  };

  const handleFlagDecision = async (
    groupId: string,
    candidate: string,
    decision: "accept_stop" | "accept_continue" | "reject_continue",
  ) => {
    const key = `${groupId}:${candidate}:${decision}`;
    setDecidingKey(key);
    try {
      await api.decideRaceGroupFlag(taskId, groupId, {
        candidate,
        decision,
        feedback: rejectFeedback[candidate] ?? "",
      });
      toast.success(
        decision === "accept_stop"
          ? "已采纳 Flag 并早停同组兄弟分支"
          : decision === "accept_continue"
            ? "已采纳该 Flag，分支继续探索剩余 Flag"
            : "已驳回候选 Flag 并向分支注入纠偏反馈",
      );
      await load();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      onChanged?.();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "裁决失败");
    } finally {
      setDecidingKey("");
    }
  };

  const handleIntentControl = async (intentId: number, action: "pause" | "resume" | "cancel") => {
    try {
      await api.controlIntent(String(taskId), String(intentId), action, action === "cancel" ? "人工终止分支" : "");
      toast.success(action === "pause" ? `已暂停分支 #${intentId}` : action === "resume" ? `已恢复分支 #${intentId}` : `已终止分支 #${intentId}`);
      await load();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      onChanged?.();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "分支控制失败");
    }
  };

  const groups = data?.groups ?? [];
  const strategies = data?.strategies ?? [
    { key: "hypothesis_first", label: "假设快攻", description: "", default_turns: 20 },
    { key: "deep_analysis", label: "源码/二进制深挖", description: "", default_turns: 30 },
    { key: "waf_protocol", label: "WAF绕过/协议Fuzz", description: "", default_turns: 24 },
  ];

  return (
    <Card className="border-primary/20">
      <CardHeader className="pb-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Zap className="size-4 text-primary" />
            <CardTitle className="text-sm">融合引擎 · 多路异构赛马与进度监控</CardTitle>
            {groups.length > 0 ? (
              <Badge variant="secondary" className="h-5 px-1.5 text-[11px] font-normal">
                {groups.length} 个赛马组
              </Badge>
            ) : null}
          </div>

          {canManage ? (
            <div className="flex flex-wrap items-center gap-2">
              <label className="inline-flex cursor-pointer items-center gap-1.5 text-muted-foreground text-xs">
                <Checkbox checked={scoutFirst} onCheckedChange={(v) => setScoutFirst(Boolean(v))} />
                <Radar className="size-3.5 text-sky-500" />
                L1 侦察底座先行
              </label>
              <div className="inline-flex items-center gap-1">
                <Button
                  size="sm"
                  variant="outline"
                  className="h-7 gap-1 px-2.5 text-xs"
                  disabled={Boolean(launching)}
                  onClick={() => void handleQuickLaunch(1)}
                >
                  {launching === "b1" ? <Loader2 className="size-3 animate-spin" /> : <Play className="size-3" />}
                  单路
                </Button>
                <Button
                  size="sm"
                  variant="default"
                  className="h-7 gap-1 px-2.5 text-xs"
                  disabled={Boolean(launching)}
                  onClick={() => void handleQuickLaunch(2)}
                >
                  {launching === "b2" ? <Loader2 className="size-3 animate-spin" /> : <Zap className="size-3" />}
                  2 路赛马
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  className="h-7 gap-1 px-2.5 text-xs"
                  disabled={Boolean(launching)}
                  onClick={() => void handleQuickLaunch(3)}
                >
                  {launching === "b3" ? <Loader2 className="size-3 animate-spin" /> : <Zap className="size-3" />}
                  3 路赛马
                </Button>
              </div>
              <Button size="icon" variant="ghost" className="size-7" title="刷新赛马组" onClick={() => void load()}>
                <RefreshCw className="size-3.5" />
              </Button>
            </div>
          ) : null}
        </div>
      </CardHeader>

      {groups.length > 0 ? (
        <CardContent className="space-y-3 pt-0">
          {groups.map((g) => {
            const isCollapsed = Boolean(collapsed[g.id]);
            const pendingFlags = g.flag_candidates.filter((c) => c.status === "pending");
            return (
              <div key={g.id} className="rounded-lg border bg-muted/15">
                {/* 目标大框组头 */}
                <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
                  <button
                    type="button"
                    className="flex min-w-0 items-center gap-2 text-left"
                    onClick={() => setCollapsed((prev) => ({ ...prev, [g.id]: !prev[g.id] }))}
                  >
                    {isCollapsed ? <ChevronRight className="size-3.5 shrink-0" /> : <ChevronDown className="size-3.5 shrink-0" />}
                    <span className="truncate font-medium text-xs">{g.title || g.challenge_key}</span>
                    {groupStatusBadge(g.status)}
                    <Badge variant="outline" className="h-5 px-1.5 text-[10px] font-normal">
                      {g.live_branches.length} 路分支
                    </Badge>
                    {g.winner_flag ? (
                      <Badge className="h-5 gap-1 bg-emerald-600/15 px-1.5 font-mono text-[10px] text-emerald-700 hover:bg-emerald-600/15 dark:text-emerald-300">
                        <Trophy className="size-3" /> {g.winner_flag}
                      </Badge>
                    ) : null}
                  </button>

                  {canManage ? (
                    <Button
                      size="sm"
                      variant="outline"
                      className="h-6 gap-1 px-2 text-[11px]"
                      onClick={() => setForkGroupId((cur) => (cur === g.id ? null : g.id))}
                    >
                      <GitFork className="size-3" /> 追加人工分支
                    </Button>
                  ) : null}
                </div>

                {/* Level 3: 追加人工分支表单 */}
                {forkGroupId === g.id ? (
                  <div className="flex flex-wrap items-center gap-2 border-t bg-background/80 px-3 py-2 text-xs">
                    <Select value={forkStrategy} onValueChange={setForkStrategy}>
                      <SelectTrigger className="h-7 w-36 text-xs">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {strategies
                          .filter((s) => s.key !== "scout_recon")
                          .map((s) => (
                            <SelectItem key={s.key} value={s.key} className="text-xs">
                              {s.label}
                            </SelectItem>
                          ))}
                      </SelectContent>
                    </Select>
                    {profiles.length > 0 ? (
                      <Select value={forkProfileId} onValueChange={setForkProfileId}>
                        <SelectTrigger className="h-7 w-40 text-xs">
                          <SelectValue placeholder="默认模型" />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="default" className="text-xs">
                            跟随任务默认模型
                          </SelectItem>
                          {profiles.map((p) => (
                            <SelectItem key={p.id} value={String(p.id)} className="text-xs">
                              {p.name || p.model}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    ) : null}
                    <Input
                      value={forkHint}
                      onChange={(e) => setForkHint(e.target.value)}
                      placeholder="输入人工方向提示（如：试 .htaccess + UTF-16LE 绕过）"
                      className="h-7 min-w-56 flex-1 text-xs"
                    />
                    <Button size="sm" className="h-7 px-2.5 text-xs" disabled={forkBusy} onClick={() => void handleForkBranch(g.id)}>
                      {forkBusy ? <Loader2 className="size-3 animate-spin" /> : "派生分支"}
                    </Button>
                  </div>
                ) : null}

                {/* Level 4: 候选 Flag 观察窗 */}
                {pendingFlags.length > 0 ? (
                  <div className="space-y-2 border-t border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs">
                    <div className="flex items-center gap-1.5 font-medium text-amber-800 dark:text-amber-200">
                      <Flag className="size-3.5" /> 候选 Flag 观察窗（待人工裁决）
                    </div>
                    {pendingFlags.map((c) => (
                      <div key={c.candidate} className="flex flex-wrap items-center justify-between gap-2 rounded border border-amber-500/30 bg-background/90 px-2.5 py-1.5">
                        <div className="min-w-0">
                          <code className="font-mono font-semibold text-emerald-700 text-xs dark:text-emerald-300">
                            {c.candidate}
                          </code>
                          <span className="ml-2 text-[11px] text-muted-foreground">
                            来自 {c.branch_id || `#${c.intent_id}`}
                          </span>
                        </div>
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Input
                            value={rejectFeedback[c.candidate] ?? ""}
                            onChange={(e) => setRejectFeedback((p) => ({ ...p, [c.candidate]: e.target.value }))}
                            placeholder="驳回原因（可选）"
                            className="h-6 w-36 text-[11px]"
                          />
                          <Button
                            size="sm"
                            className="h-6 gap-1 bg-emerald-600 px-2 text-[11px] hover:bg-emerald-700"
                            disabled={Boolean(decidingKey)}
                            onClick={() => void handleFlagDecision(g.id, c.candidate, "accept_stop")}
                          >
                            <CheckCircle2 className="size-3" /> 采纳并早停兄弟
                          </Button>
                          <Button
                            size="sm"
                            variant="outline"
                            className="h-6 px-2 text-[11px]"
                            disabled={Boolean(decidingKey)}
                            onClick={() => void handleFlagDecision(g.id, c.candidate, "accept_continue")}
                          >
                            采纳续找
                          </Button>
                          <Button
                            size="sm"
                            variant="destructive"
                            className="h-6 gap-1 px-2 text-[11px]"
                            disabled={Boolean(decidingKey)}
                            onClick={() => void handleFlagDecision(g.id, c.candidate, "reject_continue")}
                          >
                            <XCircle className="size-3" /> 驳回回灌
                          </Button>
                        </div>
                      </div>
                    ))}
                  </div>
                ) : null}

                {/* 分支 Worker 进度树 */}
                {!isCollapsed ? (
                  <div className="divide-y border-t">
                    {g.live_branches.map((br) => {
                      const pct =
                        br.turn_budget > 0 ? Math.min(100, Math.round((br.turn_used / br.turn_budget) * 100)) : 0;
                      const isRunning = br.state === "running";
                      return (
                        <div key={br.intent_id} className="px-3 py-2 text-xs">
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <button
                              type="button"
                              className="flex min-w-0 items-center gap-2 text-left hover:text-primary"
                              onClick={() => onFocusWorkerIntent?.(String(br.intent_id))}
                              title="点击跳转到该 Worker 会话"
                            >
                              <span
                                className={`size-2 shrink-0 rounded-full ${
                                  isRunning
                                    ? "animate-pulse bg-sky-500"
                                    : br.race_outcome === "winner"
                                      ? "bg-emerald-500"
                                      : br.state === "done"
                                        ? "bg-emerald-400"
                                        : br.state === "paused"
                                          ? "bg-amber-400"
                                          : "bg-muted-foreground/40"
                                }`}
                              />
                              <span className="font-mono text-[11px] text-muted-foreground">#{br.intent_id}</span>
                              <Badge variant="secondary" className="h-5 px-1.5 text-[10px] font-normal">
                                {br.strategy_label || br.strategy || "默认"}
                              </Badge>
                              {br.reflection_count > 0 ? (
                                <Badge variant="outline" className="h-5 gap-0.5 border-amber-500/40 px-1 text-[10px] text-amber-600 dark:text-amber-300">
                                  <Sparkles className="size-2.5" /> 已反思×{br.reflection_count}
                                </Badge>
                              ) : null}
                              {br.race_outcome === "winner" ? (
                                <Badge className="h-5 gap-0.5 bg-emerald-500/15 px-1.5 text-[10px] text-emerald-700 hover:bg-emerald-500/15">
                                  <Trophy className="size-2.5" /> 胜出
                                </Badge>
                              ) : br.race_outcome === "race_lost" ? (
                                <Badge variant="outline" className="h-5 px-1.5 text-[10px] text-muted-foreground">
                                  已早停
                                </Badge>
                              ) : null}
                              <span className="truncate text-[11px] text-muted-foreground">
                                {br.latest_action || br.state}
                              </span>
                            </button>

                            <div className="flex shrink-0 items-center gap-2">
                              <div className="flex items-center gap-1.5">
                                <div className="h-1.5 w-16 overflow-hidden rounded-full bg-muted">
                                  <div
                                    className="h-full rounded-full bg-primary transition-all"
                                    style={{ width: `${pct}%` }}
                                  />
                                </div>
                                <span className="font-mono text-[10px] text-muted-foreground tabular-nums">
                                  {br.turn_used}/{br.turn_budget || "∞"}轮
                                </span>
                              </div>
                              {canManage && isRunning ? (
                                <>
                                  <Button
                                    size="sm"
                                    variant="outline"
                                    className="h-6 gap-1 px-1.5 text-[11px]"
                                    onClick={() => setSteerIntentId((cur) => (cur === br.intent_id ? null : br.intent_id))}
                                  >
                                    <MessageSquarePlus className="size-3" /> 插话
                                  </Button>
                                  <Button
                                    size="icon"
                                    variant="ghost"
                                    className="size-6"
                                    title="暂停此分支"
                                    onClick={() => void handleIntentControl(br.intent_id, "pause")}
                                  >
                                    <Pause className="size-3" />
                                  </Button>
                                </>
                              ) : canManage && br.state === "paused" ? (
                                <Button
                                  size="icon"
                                  variant="ghost"
                                  className="size-6 text-emerald-600"
                                  title="恢复此分支"
                                  onClick={() => void handleIntentControl(br.intent_id, "resume")}
                                >
                                  <Play className="size-3" />
                                </Button>
                              ) : null}
                            </div>
                          </div>

                          {/* Level 2: 实时插话输入框 */}
                          {steerIntentId === br.intent_id ? (
                            <div className="mt-2 flex flex-wrap items-center gap-2 rounded border bg-background p-2">
                              <Input
                                autoFocus
                                value={steerMsg}
                                onChange={(e) => setSteerMsg(e.target.value)}
                                onKeyDown={(e) => {
                                  if (e.key === "Enter") void handleSendSteer(br.intent_id);
                                }}
                                placeholder="向该运行中分支注入实时纠偏指令（下一轮推理立即生效）…"
                                className="h-7 min-w-52 flex-1 text-xs"
                              />
                              <label className="inline-flex cursor-pointer items-center gap-1 text-[11px] text-muted-foreground">
                                <Checkbox
                                  checked={steerBroadcast}
                                  onCheckedChange={(v) => setSteerBroadcast(Boolean(v))}
                                />
                                广播同组
                              </label>
                              <Button
                                size="sm"
                                className="h-7 gap-1 px-2.5 text-xs"
                                disabled={!steerMsg.trim() || steerBusy}
                                onClick={() => void handleSendSteer(br.intent_id)}
                              >
                                {steerBusy ? <Loader2 className="size-3 animate-spin" /> : <Send className="size-3" />}
                                发送
                              </Button>
                            </div>
                          ) : null}
                        </div>
                      );
                    })}
                  </div>
                ) : null}
              </div>
            );
          })}
        </CardContent>
      ) : null}
    </Card>
  );
}
