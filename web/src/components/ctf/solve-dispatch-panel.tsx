"use client";

import { Bot, Cpu, Layers, Loader2, Send } from "lucide-react";
import Link from "next/link";
import * as React from "react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { http } from "@/lib/api";
import type { UnifiedRunStatusResponse } from "@/lib/types";

export type SolveBackend = "builtin_llm" | "direct_cli" | "planner_worker";

export interface DispatchConnection {
  id: number;
  label: string;
  adapter_kind?: string;
  execution_location?: string;
}

export interface DispatchProfile {
  id: number;
  name: string;
  model: string;
  format: string;
}

export interface SolveDispatchPanelProps {
  taskID: number | string;
  connections: DispatchConnection[];
  profiles: DispatchProfile[];
  runStatus?: UnifiedRunStatusResponse | null;
  initialStrategy?: SolveBackend;
  onDispatched?: (info: { backend: SolveBackend; sessionID?: number }) => void;
}

interface SolveRunDispatchResponse {
  session_id: number;
  strategy: string;
}

export function SolveDispatchPanel({
  taskID,
  connections,
  profiles,
  runStatus,
  initialStrategy = "builtin_llm",
  onDispatched,
}: SolveDispatchPanelProps) {
  const [strategy, setStrategy] = React.useState<SolveBackend>(initialStrategy);
  const [connectionID, setConnectionID] = React.useState<number>(connections.at(0)?.id ?? 0);
  const [plannerProfileID, setPlannerProfileID] = React.useState<number>(profiles.at(0)?.id ?? 0);
  const [workerProfileID, setWorkerProfileID] = React.useState<number>(profiles.at(1)?.id ?? profiles.at(0)?.id ?? 0);
  const [workerLimit, setWorkerLimit] = React.useState<number>(1);
  const [maxRequests, setMaxRequests] = React.useState<number>(40);
  const [maxTokens, setMaxTokens] = React.useState<number>(200000);
  const [maxOutputTokens, setMaxOutputTokens] = React.useState<number>(4096);
  const [targetAuthorized, setTargetAuthorized] = React.useState<boolean>(false);
  const [submitting, setSubmitting] = React.useState(false);

  // 连接与模型列表是异步拉取的；列表到达时自动回填默认选中值，避免初始 0 导致无法派发。
  React.useEffect(() => {
    if (connectionID <= 0 && connections.length > 0) {
      const cliFirst = connections.find((c) => c.adapter_kind?.endsWith("-cli"));
      setConnectionID((cliFirst ?? connections[0]).id);
    }
  }, [connectionID, connections]);

  React.useEffect(() => {
    if (plannerProfileID <= 0 && profiles.length > 0) {
      setPlannerProfileID(profiles[0].id);
    }
    if (workerProfileID <= 0 && profiles.length > 0) {
      setWorkerProfileID((profiles[1] ?? profiles[0]).id);
    }
  }, [plannerProfileID, workerProfileID, profiles]);

  const selectedConn = connections.find((c) => c.id === connectionID);
  const isChatOnlyConn = Boolean(
    selectedConn?.adapter_kind &&
      !selectedConn.adapter_kind.endsWith("-cli") &&
      selectedConn.adapter_kind !== "custom-cli",
  );
  const llmReady = runStatus?.builtin.llm_ready ?? true;
  const executorsOnline = runStatus?.executors_online ?? 0;
  const allowed = runStatus?.allowed_actions;

  const submit = async () => {
    setSubmitting(true);
    try {
      if (strategy === "builtin_llm") {
        await http(`/tasks/${taskID}/start`, {
          method: "POST",
          body: JSON.stringify({
            start_engine: true,
            target_authorized: targetAuthorized,
          }),
        });
        toast.success("内置 LLM 解题引擎已启动");
        onDispatched?.({ backend: "builtin_llm" });
      } else if (strategy === "planner_worker") {
        if (connectionID <= 0) {
          toast.error("请选择执行连接");
          return;
        }
        if (plannerProfileID <= 0 || workerProfileID <= 0) {
          toast.error("请选择 planner 与 worker 模型 profile");
          return;
        }
        const res = await http<SolveRunDispatchResponse>(`/tasks/${taskID}/solve-runs`, {
          method: "POST",
          body: JSON.stringify({
            connection_id: connectionID,
            planner_profile_id: plannerProfileID,
            worker_profile_id: workerProfileID,
            worker_limit: workerLimit,
            budget: { max_requests: maxRequests, max_tokens: maxTokens, max_output_tokens: maxOutputTokens },
          }),
        });
        toast.success("协作运行已派发");
        onDispatched?.({ backend: "planner_worker", sessionID: res.session_id });
      } else {
        if (connectionID <= 0) {
          toast.error("请选择外接 CLI 连接");
          return;
        }
        const res = await http<{ session_id: number }>("/agenthub/dispatch", {
          method: "POST",
          body: JSON.stringify({ connection_id: connectionID, task_id: Number(taskID) }),
        });
        toast.success("已派发给外接 CLI 智能体");
        onDispatched?.({ backend: "direct_cli", sessionID: res.session_id });
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "派发失败");
    } finally {
      setSubmitting(false);
    }
  };

  const disabledByRole =
    (strategy === "builtin_llm" && allowed && !allowed.can_dispatch_builtin) ||
    (strategy === "direct_cli" && allowed && !allowed.can_dispatch_cli) ||
    (strategy === "planner_worker" && allowed && !allowed.can_dispatch_collab);

  return (
    <div className="space-y-4">
      <div className="space-y-1.5">
        <Label>执行通道</Label>
        <Select value={strategy} onValueChange={(v) => setStrategy(v as SolveBackend)}>
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="builtin_llm">
              <span className="inline-flex items-center gap-1.5">
                <Cpu className="size-3.5" /> 内置 LLM 引擎（自主规划 + 自动写情报图谱）
              </span>
            </SelectItem>
            <SelectItem value="direct_cli">
              <span className="inline-flex items-center gap-1.5">
                <Bot className="size-3.5" /> 外接 CLI（direct_cli：Claude / Pi / Custom）
              </span>
            </SelectItem>
            <SelectItem value="planner_worker">
              <span className="inline-flex items-center gap-1.5">
                <Layers className="size-3.5" /> 协作隔离（planner_worker · 需执行器在线）
              </span>
            </SelectItem>
          </SelectContent>
        </Select>
      </div>

      {strategy === "builtin_llm" ? (
        <div className="space-y-3 rounded-md border bg-muted/20 p-3 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>
              模型状态：{" "}
              <strong className={llmReady ? "text-emerald-600 dark:text-emerald-400" : "text-rose-600 dark:text-rose-400"}>
                {runStatus?.builtin.llm_reason || (llmReady ? "就绪" : "未配置 LLM")}
              </strong>
            </span>
            {!llmReady ? (
              <Button asChild size="sm" variant="outline" className="h-6 text-xs">
                <Link href="/system/llm">去配置模型</Link>
              </Button>
            ) : null}
          </div>
          <div className="flex items-center gap-2">
            <Checkbox
              id="unified-auth-scope"
              checked={targetAuthorized}
              onCheckedChange={(v) => setTargetAuthorized(v === true)}
            />
            <Label htmlFor="unified-auth-scope" className="font-normal text-xs">
              远程靶机时确认已获授权（本地 127.0.0.1 回环地址免勾选）
            </Label>
          </div>
        </div>
      ) : (
        <>
          <div className="space-y-1.5">
            <Label>执行连接</Label>
            <Select value={String(connectionID)} onValueChange={(v) => setConnectionID(Number(v))}>
              <SelectTrigger>
                <SelectValue placeholder="选择连接" />
              </SelectTrigger>
              <SelectContent>
                {connections.map((c) => (
                  <SelectItem key={c.id} value={String(c.id)}>
                    {c.label}
                    {c.adapter_kind ? ` [${c.adapter_kind}]` : ""}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {isChatOnlyConn ? (
              <p className="rounded border border-amber-500/40 bg-amber-500/10 px-2.5 py-1.5 text-amber-700 text-xs dark:text-amber-300">
                提示：当前所选连接（{selectedConn?.adapter_kind}）为对话式 API，派发后会创建会话等待输入，不会自动在本地循环执行命令；自动解题请选「内置 LLM 引擎」或 CLI 连接（claude-cli / pi-cli）。
              </p>
            ) : null}
          </div>

          {strategy === "planner_worker" ? (
            <div className="space-y-3">
              {executorsOnline === 0 ? (
                <p className="rounded border border-amber-500/40 bg-amber-500/10 px-2.5 py-1.5 text-amber-700 text-xs dark:text-amber-300">
                  当前检测到 0 台在线隔离执行器，直接派发协作模式会被拒绝；如在本地开发测试，请切回「内置 LLM 引擎」或「外接 CLI」。
                </p>
              ) : null}
              <div className="grid gap-3 md:grid-cols-2">
                <div className="space-y-1.5">
                  <Label>Planner 模型</Label>
                  <Select value={String(plannerProfileID)} onValueChange={(v) => setPlannerProfileID(Number(v))}>
                    <SelectTrigger>
                      <SelectValue placeholder="选择 planner 模型" />
                    </SelectTrigger>
                    <SelectContent>
                      {profiles.map((p) => (
                        <SelectItem key={p.id} value={String(p.id)}>
                          {p.name} ({p.model})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
                <div className="space-y-1.5">
                  <Label>Worker 模型</Label>
                  <Select value={String(workerProfileID)} onValueChange={(v) => setWorkerProfileID(Number(v))}>
                    <SelectTrigger>
                      <SelectValue placeholder="选择 worker 模型" />
                    </SelectTrigger>
                    <SelectContent>
                      {profiles.map((p) => (
                        <SelectItem key={p.id} value={String(p.id)}>
                          {p.name} ({p.model})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              </div>
              <div className="grid gap-3 md:grid-cols-4">
                <div className="space-y-1">
                  <Label className="text-xs">Worker 上限</Label>
                  <input
                    type="number"
                    min={1}
                    max={8}
                    value={workerLimit}
                    onChange={(e) => setWorkerLimit(Number(e.target.value) || 1)}
                    className="h-8 w-full rounded-md border bg-background px-2 text-xs"
                  />
                </div>
                <div className="space-y-1">
                  <Label className="text-xs">最大请求数</Label>
                  <input
                    type="number"
                    min={1}
                    value={maxRequests}
                    onChange={(e) => setMaxRequests(Number(e.target.value) || 40)}
                    className="h-8 w-full rounded-md border bg-background px-2 text-xs"
                  />
                </div>
                <div className="space-y-1">
                  <Label className="text-xs">Token 预算</Label>
                  <input
                    type="number"
                    min={1000}
                    value={maxTokens}
                    onChange={(e) => setMaxTokens(Number(e.target.value) || 200000)}
                    className="h-8 w-full rounded-md border bg-background px-2 text-xs"
                  />
                </div>
                <div className="space-y-1">
                  <Label className="text-xs">单次输出上限</Label>
                  <input
                    type="number"
                    min={256}
                    value={maxOutputTokens}
                    onChange={(e) => setMaxOutputTokens(Number(e.target.value) || 4096)}
                    className="h-8 w-full rounded-md border bg-background px-2 text-xs"
                  />
                </div>
              </div>
            </div>
          ) : null}
        </>
      )}

      <div className="flex items-center justify-between gap-2">
        <Button
          size="sm"
          disabled={
            submitting ||
            Boolean(disabledByRole) ||
            (strategy === "builtin_llm" && !llmReady) ||
            (strategy === "planner_worker" && executorsOnline === 0)
          }
          onClick={() => void submit()}
        >
          {submitting ? <Loader2 className="mr-1.5 size-3.5 animate-spin" /> : <Send className="mr-1.5 size-3.5" />}
          {strategy === "builtin_llm"
            ? "启动内置 LLM 引擎"
            : strategy === "planner_worker"
              ? "派发协作运行"
              : "派发给外接 CLI"}
        </Button>
        {runStatus?.current_occupant ? (
          <span className="text-muted-foreground text-xs">当前任务已被占用，需先暂停/终止再重新派发。</span>
        ) : null}
      </div>
    </div>
  );
}
