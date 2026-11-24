"use client";

import * as React from "react";

import { Loader2, Send } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { http } from "@/lib/api";

// 统一派题面板（计划 2026-11-23 U7/R1/AE6）：单一面板承载 strategy/backend/双角色
// profile/worker 数/预算。题目页与 Agent 平台卡入口只打开本面板并预选 strategy，
// 不保留独立提交逻辑。planner_worker 走 /tasks/{id}/solve-runs；direct_cli 沿用既有
// agenthub 派题端点。

export interface DispatchConnection {
  id: number;
  label: string;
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
  initialStrategy?: "direct_cli" | "planner_worker";
  onDispatched?: (sessionID: number) => void;
}

interface SolveRunDispatchResponse {
  session_id: number;
  strategy: string;
}

export function SolveDispatchPanel({
  taskID,
  connections,
  profiles,
  initialStrategy = "planner_worker",
  onDispatched,
}: SolveDispatchPanelProps) {
  const [strategy, setStrategy] = React.useState<"direct_cli" | "planner_worker">(initialStrategy);
  const [connectionID, setConnectionID] = React.useState<number>(connections.at(0)?.id ?? 0);
  const [plannerProfileID, setPlannerProfileID] = React.useState<number>(profiles.at(0)?.id ?? 0);
  const [workerProfileID, setWorkerProfileID] = React.useState<number>(profiles.at(1)?.id ?? profiles.at(0)?.id ?? 0);
  const [workerLimit, setWorkerLimit] = React.useState<number>(1);
  const [maxRequests, setMaxRequests] = React.useState<number>(40);
  const [maxTokens, setMaxTokens] = React.useState<number>(200000);
  const [maxOutputTokens, setMaxOutputTokens] = React.useState<number>(4096);
  const [submitting, setSubmitting] = React.useState(false);

  const submit = async () => {
    if (connectionID <= 0) {
      toast.error("请选择执行连接");
      return;
    }
    setSubmitting(true);
    try {
      if (strategy === "planner_worker") {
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
        onDispatched?.(res.session_id);
      } else {
        const res = await http<{ session_id: number }>("/agenthub/dispatch", {
          method: "POST",
          body: JSON.stringify({ connection_id: connectionID, task_id: taskID }),
        });
        toast.success("已派发给 Agent 平台");
        onDispatched?.(res.session_id);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "派发失败");
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="space-y-4">
      <div className="space-y-1.5">
        <Label>解题策略</Label>
        <Select value={strategy} onValueChange={(v) => setStrategy(v as "direct_cli" | "planner_worker")}>
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="planner_worker">平台规划 + 隔离 worker（planner_worker）</SelectItem>
            <SelectItem value="direct_cli">直接 CLI（direct_cli）</SelectItem>
          </SelectContent>
        </Select>
      </div>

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
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>

      {strategy === "planner_worker" && (
        <>
          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1.5">
              <Label>Planner 模型</Label>
              <Select value={String(plannerProfileID)} onValueChange={(v) => setPlannerProfileID(Number(v))}>
                <SelectTrigger>
                  <SelectValue placeholder="planner profile" />
                </SelectTrigger>
                <SelectContent>
                  {profiles.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name}（{p.model}）
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1.5">
              <Label>Worker 模型</Label>
              <Select value={String(workerProfileID)} onValueChange={(v) => setWorkerProfileID(Number(v))}>
                <SelectTrigger>
                  <SelectValue placeholder="worker profile" />
                </SelectTrigger>
                <SelectContent>
                  {profiles.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name}（{p.model}）
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1.5">
              <Label>Worker 数（1–8）</Label>
              <input
                type="number"
                min={1}
                max={8}
                value={workerLimit}
                onChange={(e) => setWorkerLimit(Math.max(1, Math.min(8, Number(e.target.value) || 1)))}
                className="flex h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm"
              />
            </div>
            <div className="space-y-1.5">
              <Label>最大请求数</Label>
              <input
                type="number"
                min={0}
                value={maxRequests}
                onChange={(e) => setMaxRequests(Math.max(0, Number(e.target.value) || 0))}
                className="flex h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm"
              />
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1.5">
              <Label>总 token 上限</Label>
              <input
                type="number"
                min={0}
                value={maxTokens}
                onChange={(e) => setMaxTokens(Math.max(0, Number(e.target.value) || 0))}
                className="flex h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm"
              />
            </div>
            <div className="space-y-1.5">
              <Label>每请求输出上限</Label>
              <input
                type="number"
                min={0}
                value={maxOutputTokens}
                onChange={(e) => setMaxOutputTokens(Math.max(0, Number(e.target.value) || 0))}
                className="flex h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm"
              />
            </div>
          </div>
        </>
      )}

      <Button onClick={submit} disabled={submitting || connectionID <= 0}>
        {submitting ? <Loader2 className="mr-2 h-4 w-4 animate-spin" /> : <Send className="mr-2 h-4 w-4" />}
        派发运行
      </Button>
    </div>
  );
}
