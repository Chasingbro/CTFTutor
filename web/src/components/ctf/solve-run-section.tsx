"use client";

import { Activity, AlertTriangle, Bot, Cpu, Pause, Play, Square, Zap } from "lucide-react";
import Link from "next/link";
import * as React from "react";
import { toast } from "sonner";

import { SessionsTab } from "@/app/(main)/function/tasks/detail/_tabs/sessions-tab";
import { EngineRacePanel } from "@/components/ctf/engine-race-panel";
import { IntelSummaryCard } from "@/components/ctf/intel-graph-workbench";
import {
  type DispatchConnection,
  type DispatchProfile,
  type SolveBackend,
  SolveDispatchPanel,
} from "@/components/ctf/solve-dispatch-panel";
import { SolveRunPanel } from "@/components/ctf/solve-run-panel";
import { TaskExecutionPanel } from "@/components/ctf/task-execution-panel";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { api, http } from "@/lib/api";
import type { UnifiedRunStatusResponse } from "@/lib/types";

interface ConnectionRow {
  id: number;
  label: string;
  adapter_kind?: string;
  execution_location?: string;
}

interface ProfileRow {
  id: number;
  name: string;
  model: string;
  format: string;
}

interface SolveRunRow {
  session: { id: number; status: string };
  run: { strategy: string };
}

export interface SolveRunSectionProps {
  taskID: number | string;
  taskStatus: string;
  canManage: boolean;
  initialSessionId?: string;
  initialStreamView?: "builtin" | "cli" | "race";
  focusWorkerIntent?: { intentId: string; requestId: number } | null;
  onJumpToIntelNode?: (nodeId?: string) => void;
}

export function SolveRunSection({
  taskID,
  taskStatus,
  canManage,
  initialSessionId = "",
  initialStreamView,
  focusWorkerIntent,
  onJumpToIntelNode,
}: SolveRunSectionProps) {
  const [connections, setConnections] = React.useState<DispatchConnection[]>([]);
  const [profiles, setProfiles] = React.useState<DispatchProfile[]>([]);
  const [runs, setRuns] = React.useState<SolveRunRow[]>([]);
  const [activeCollabSession, setActiveCollabSession] = React.useState<number | null>(null);
  const [runStatus, setRunStatus] = React.useState<UnifiedRunStatusResponse | null>(null);
  const [busyAction, setBusyAction] = React.useState<string>("");

  // 单活动流子视图：默认若 URL 指定 session 则看 CLI 会话流，否则按当前占用自动选一次；
  // 一旦用户手动切换，后续轮询绝不抢焦点。
  const [streamView, setStreamView] = React.useState<"builtin" | "cli" | "race">(
    initialStreamView ?? (initialSessionId ? "cli" : "builtin"),
  );
  const userPinnedStreamRef = React.useRef<boolean>(Boolean(initialSessionId || initialStreamView));

  React.useEffect(() => {
    if (focusWorkerIntent?.intentId) {
      userPinnedStreamRef.current = true;
      setStreamView("builtin");
    }
  }, [focusWorkerIntent]);

  const load = React.useCallback(async () => {
    try {
      const [cres, pres, rres, ustatus] = await Promise.all([
        http<{ items: ConnectionRow[] }>("/agenthub/connections").catch(() => ({ items: [] as ConnectionRow[] })),
        http<{ profiles: ProfileRow[] }>("/llm/profiles").catch(() => ({ profiles: [] as ProfileRow[] })),
        http<{ items: SolveRunRow[] }>(`/tasks/${taskID}/solve-runs`).catch(() => ({ items: [] as SolveRunRow[] })),
        api.taskRunStatus(taskID).catch(() => null),
      ]);
      setConnections(
        cres.items.map((c) => ({
          id: c.id,
          label: c.label,
          adapter_kind: c.adapter_kind,
          execution_location: c.execution_location,
        })),
      );
      setProfiles(pres.profiles.map((p) => ({ id: p.id, name: p.name, model: p.model, format: p.format })));
      setRuns(rres.items);
      setRunStatus(ustatus);
      setActiveCollabSession((prev) => prev ?? rres.items[0]?.session?.id ?? null);

      if (!userPinnedStreamRef.current && ustatus?.current_occupant) {
        setStreamView(ustatus.current_occupant.kind === "builtin_llm" ? "builtin" : "cli");
      }
    } catch {
      // 静默：面板显示空态
    }
  }, [taskID]);

  React.useEffect(() => {
    void load();
    const timer = window.setInterval(() => void load(), 4000);
    return () => window.clearInterval(timer);
  }, [load]);

  const cancelSession = async (sid: number) => {
    setBusyAction(`cancel-${sid}`);
    try {
      await http(`/agenthub/sessions/${sid}/cancel`, { method: "POST" });
      toast.success(`已请求终止会话 #${sid}`);
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "终止会话失败");
    } finally {
      setBusyAction("");
    }
  };

  const controlBuiltin = async (action: "pause" | "resume") => {
    setBusyAction(action);
    try {
      await http(`/tasks/${encodeURIComponent(String(taskID))}/control`, {
        method: "POST",
        body: JSON.stringify({ action }),
      });
      toast.success(action === "pause" ? "已暂停内置引擎" : "已恢复内置引擎");
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "操作失败");
    } finally {
      setBusyAction("");
    }
  };

  const occupant = runStatus?.current_occupant ?? null;
  const allowed = runStatus?.allowed_actions;

  return (
    <div className="flex flex-col gap-4">
      {/* 顶部统一运行态与精确控制条（按对象分别操作，不混淆暂停与终止） */}
      <Card>
        <CardContent className="flex flex-wrap items-center justify-between gap-3 p-4 text-xs">
          <div className="flex flex-wrap items-center gap-2">
            <Activity className="size-4 text-primary" />
            <span className="font-medium text-sm">当前运行状态：</span>
            {occupant ? (
              occupant.kind === "builtin_llm" ? (
                <Badge className="gap-1 bg-sky-500/15 text-sky-700 hover:bg-sky-500/15 dark:text-sky-300">
                  <Cpu className="size-3" /> 内置 LLM 引擎 · {occupant.status}
                  {typeof occupant.in_flight_intents === "number" && occupant.in_flight_intents > 0
                    ? `（${occupant.in_flight_intents} 个在跑意图）`
                    : ""}
                </Badge>
              ) : (
                <Badge className="gap-1 bg-amber-500/15 text-amber-700 hover:bg-amber-500/15 dark:text-amber-300">
                  <Bot className="size-3" /> {occupant.connection_label || occupant.kind} · 会话 #{occupant.session_id} ·{" "}
                  {occupant.status === "awaiting_reply" ? "等待回复" : "运行/占用中"}
                  {typeof occupant.turn_count === "number" ? `（${occupant.turn_count} 轮）` : ""}
                </Badge>
              )
            ) : (
              <Badge variant="secondary">空闲（未占用）</Badge>
            )}
            {runStatus?.latest_terminal && !occupant ? (
              <span className="text-muted-foreground">
                最近终态：会话 #{runStatus.latest_terminal.session_id}（{runStatus.latest_terminal.status}
                {runStatus.latest_terminal.terminal_reason ? ` · ${runStatus.latest_terminal.terminal_reason}` : ""}）
              </span>
            ) : null}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {allowed?.can_pause_builtin ? (
              <Button
                size="sm"
                variant="outline"
                className="h-7 gap-1 text-xs"
                disabled={busyAction === "pause"}
                onClick={() => void controlBuiltin("pause")}
              >
                <Pause className="size-3" /> 暂停内置引擎
              </Button>
            ) : null}
            {allowed?.can_resume_builtin ? (
              <Button
                size="sm"
                variant="outline"
                className="h-7 gap-1 text-xs"
                disabled={busyAction === "resume"}
                onClick={() => void controlBuiltin("resume")}
              >
                <Play className="size-3" /> 恢复内置引擎
              </Button>
            ) : null}
            {allowed?.can_cancel_session && occupant?.session_id ? (
              <Button
                size="sm"
                variant="destructive"
                className="h-7 gap-1 text-xs"
                disabled={busyAction === `cancel-${occupant.session_id}`}
                onClick={() => void cancelSession(occupant.session_id as number)}
              >
                <Square className="size-3" /> 终止会话 #{occupant.session_id}
              </Button>
            ) : null}
            <Button asChild size="sm" variant="ghost" className="h-7 text-xs">
              <Link href="/system/self-check">服务自检</Link>
            </Button>
          </div>
        </CardContent>
      </Card>

      {runStatus && !runStatus.builtin.llm_ready ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-amber-800 text-xs dark:text-amber-200">
          <span className="flex items-center gap-1.5">
            <AlertTriangle className="size-3.5 shrink-0" />
            {runStatus.builtin.llm_reason}
          </span>
          <Button asChild size="sm" variant="outline" className="h-6 text-xs">
            <Link href="/system/llm">配置模型 (LLM)</Link>
          </Button>
        </div>
      ) : null}

      {onJumpToIntelNode ? <IntelSummaryCard taskId={taskID} onJumpToIntelNode={onJumpToIntelNode} /> : null}

      {canManage ? (
        <Card>
          <CardHeader className="pb-3">
            <CardTitle className="text-base">统一派发通道</CardTitle>
            <CardDescription>
              内置 LLM 单路引擎与多路赛马统一在此派发（共用 Docker 工具容器、共享情报图谱与持久化 Trace）
            </CardDescription>
          </CardHeader>
          <CardContent>
            <SolveDispatchPanel
              taskID={taskID}
              connections={connections}
              profiles={profiles}
              runStatus={runStatus}
              onDispatched={({ backend, sessionID }: { backend: SolveBackend; sessionID?: number }) => {
                userPinnedStreamRef.current = true;
                setStreamView(backend === "builtin_llm" ? "builtin" : "cli");
                if (sessionID) setActiveCollabSession(sessionID);
                void load();
              }}
            />
          </CardContent>
        </Card>
      ) : null}

      {activeCollabSession !== null && runs.length > 0 ? (
        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="text-sm">协作运行态（会话 #{activeCollabSession}）</CardTitle>
          </CardHeader>
          <CardContent>
            <SolveRunPanel sessionID={activeCollabSession} taskStatus={taskStatus} onChanged={() => void load()} />
          </CardContent>
        </Card>
      ) : null}

      {/* 单活动流观察区：按需挂载，避免双 SSE 订阅泄露且不抢用户焦点 */}
      <Card>
        <CardHeader className="pb-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <CardTitle className="text-base">实时执行日志与会话流</CardTitle>
              <CardDescription>按执行通道切换观察内置 LLM 引擎轨迹或外接 CLI 会话回合</CardDescription>
            </div>
            <div className="inline-flex rounded-md border p-0.5">
              <Button
                size="sm"
                variant={streamView === "builtin" ? "default" : "ghost"}
                className="h-7 gap-1 text-xs"
                onClick={() => {
                  userPinnedStreamRef.current = true;
                  setStreamView("builtin");
                }}
              >
                <Cpu className="size-3.5" /> 内置 LLM 实时流
              </Button>
              <Button
                size="sm"
                variant={streamView === "cli" ? "default" : "ghost"}
                className="h-7 gap-1 text-xs"
                onClick={() => {
                  userPinnedStreamRef.current = true;
                  setStreamView("cli");
                }}
              >
                <Bot className="size-3.5" /> 外接 CLI 会话流
              </Button>
              <Button
                size="sm"
                variant={streamView === "race" ? "default" : "ghost"}
                className="h-7 gap-1 text-xs"
                onClick={() => {
                  userPinnedStreamRef.current = true;
                  setStreamView("race");
                }}
              >
                <Zap className="size-3.5" /> 多策略赛马
              </Button>
            </div>
          </div>
        </CardHeader>
        <CardContent className="pt-0">
          {streamView === "builtin" ? (
            <div className="min-h-[480px] overflow-hidden rounded-md border">
              <SessionsTab
                taskId={String(taskID)}
                focusTarget={
                  focusWorkerIntent
                    ? {
                        target: { session: `worker:${focusWorkerIntent.intentId}`, seq: 0 },
                        requestId: focusWorkerIntent.requestId,
                      }
                    : null
                }
              />
            </div>
          ) : streamView === "race" ? (
            <EngineRacePanel taskId={String(taskID)} canManage={canManage} />
          ) : (
            <TaskExecutionPanel taskId={String(taskID)} initialSessionId={initialSessionId} />
          )}
        </CardContent>
      </Card>
    </div>
  );
}
