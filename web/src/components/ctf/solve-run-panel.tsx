"use client";

import * as React from "react";

import { Loader2, OctagonX, Pause, Play } from "lucide-react";
import { toast } from "sonner";

import {
  canDispatch,
  environmentStatusLabel,
  filterByIntent,
  filterByWorker,
  mergeTimeline,
  normalizeSolveRunState,
  type SolveRunState,
} from "@/components/ctf/solve-run-state";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { http } from "@/lib/api";

// 协作运行态展示（计划 2026-11-23 U7/R11/R12）：单时间线按 seq 交错 + role/slot/intent/
// model 徽标 + 按 worker/意图过滤；环境状态文案；取消后「取消中/清理中」直到 closed；
// cleanup_failed 阻断新派题；暂停/恢复二次确认（环境将被清理，恢复重建运行）。

export interface SolveRunPanelProps {
  sessionID: number;
  taskStatus: string;
  onChanged?: () => void;
}

export function SolveRunPanel({ sessionID, taskStatus, onChanged }: SolveRunPanelProps) {
  const [state, setState] = React.useState<SolveRunState | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [workerFilter, setWorkerFilter] = React.useState<number | null>(null);
  const [intentFilter, setIntentFilter] = React.useState<number | null>(null);
  const [confirmPause, setConfirmPause] = React.useState(false);

  const load = React.useCallback(async () => {
    try {
      const raw = await http<unknown>(`/agenthub/sessions/${sessionID}/run-state`);
      setState(normalizeSolveRunState(raw));
    } catch {
      // 静默：轮询下次重试
    }
  }, [sessionID]);

  React.useEffect(() => {
    void load();
    const t = setInterval(() => void load(), 3000);
    return () => clearInterval(t);
  }, [load]);

  const cancel = async () => {
    setBusy(true);
    try {
      await http(`/agenthub/sessions/${sessionID}/cancel`, { method: "POST" });
      toast.success("已请求取消，等待清理");
      await load();
      onChanged?.();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "取消失败");
    } finally {
      setBusy(false);
    }
  };

  if (!state) {
    return (
      <div className="flex items-center text-sm text-muted-foreground">
        <Loader2 className="mr-2 h-4 w-4 animate-spin" />
        加载运行态…
      </div>
    );
  }

  const env = state.environment;
  const envState = env?.state ?? null;
  const events = mergeTimeline(state.events);
  let filtered = events;
  if (workerFilter !== null) filtered = filterByWorker(filtered, workerFilter);
  if (intentFilter !== null) filtered = filterByIntent(filtered, intentFilter);
  const terminal = envState === "closed" || envState === "cleanup_failed";
  const dispatchable = canDispatch(envState, taskStatus);

  return (
    <div className="space-y-3">
      <div className="flex items-center gap-2">
        <Badge variant={envState === "cleanup_failed" ? "destructive" : "secondary"}>
          环境：{environmentStatusLabel(envState)}
        </Badge>
        {state.run && <Badge variant="outline">{state.run.strategy}</Badge>}
        {envState === "cleanup_failed" && (
          <span className="text-xs text-destructive">清理失败，需管理员处理；新派题已阻断</span>
        )}
      </div>

      {state.assignments.length > 0 && (
        <div className="flex flex-wrap gap-1.5">
          {state.assignments.map((a) => (
            <Badge
              key={`${a.slot}-${a.generation}`}
              variant={a.state === "running" ? "default" : "secondary"}
              className="cursor-pointer"
              onClick={() => setWorkerFilter(workerFilter === a.slot ? null : a.slot)}
            >
              worker {a.slot} · gen {a.generation} · {a.state}
            </Badge>
          ))}
        </div>
      )}

      <div className="max-h-80 space-y-1 overflow-y-auto rounded-md border p-2">
        {filtered.length === 0 && <div className="text-xs text-muted-foreground">暂无回合</div>}
        {filtered.map((ev) => (
          <div key={ev.seq} className="flex items-center gap-2 text-xs">
            <span className="text-muted-foreground">#{ev.seq}</span>
            <Badge variant={ev.role === "planner" ? "default" : "outline"}>{ev.role}</Badge>
            {ev.role === "worker" && <span className="text-muted-foreground">slot {ev.slot}</span>}
            {ev.intent_id > 0 && (
              <button
                type="button"
                className="cursor-pointer text-muted-foreground underline-offset-2 hover:underline"
                onClick={() => setIntentFilter(intentFilter === ev.intent_id ? null : ev.intent_id)}
              >
                intent {ev.intent_id}
              </button>
            )}
            <span>{ev.model}</span>
            <span className="text-muted-foreground">{ev.status}</span>
          </div>
        ))}
      </div>

      <div className="flex items-center gap-2">
        {!terminal && (
          <>
            <Button size="sm" variant="outline" disabled={busy} onClick={() => void cancel()}>
              <OctagonX className="mr-1.5 h-4 w-4" />
              取消运行
            </Button>
            <Button size="sm" variant="outline" disabled={busy} onClick={() => setConfirmPause(true)}>
              <Pause className="mr-1.5 h-4 w-4" />
              暂停
            </Button>
          </>
        )}
        {dispatchable && <span className="text-xs text-muted-foreground">运行已结束，可重新派题（新环境）</span>}
      </div>

      <Dialog open={confirmPause} onOpenChange={setConfirmPause}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>暂停协作运行？</DialogTitle>
            <DialogDescription>
              暂停会清理当前环境；恢复时重建运行，只保留白名单制品，不复制旧工作区。确认暂停？
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirmPause(false)}>
              取消
            </Button>
            <Button
              onClick={() => {
                setConfirmPause(false);
                void cancel();
              }}
            >
              <Play className="mr-1.5 h-4 w-4" />
              确认暂停
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
