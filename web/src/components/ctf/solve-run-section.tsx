"use client";

import * as React from "react";

import { IntelSummaryCard } from "@/components/ctf/intel-graph-workbench";
import {
  type DispatchConnection,
  type DispatchProfile,
  SolveDispatchPanel,
} from "@/components/ctf/solve-dispatch-panel";
import { SolveRunPanel } from "@/components/ctf/solve-run-panel";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { http } from "@/lib/api";

// 协作运行区（计划 2026-11-23 U7）：自包含拉取连接/profiles/运行列表，渲染统一派题
// 面板与最新运行态面板。接入题目详情执行 tab。

interface ConnectionRow {
  id: number;
  label: string;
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
  onJumpToIntelNode?: (nodeId?: string) => void;
}

export function SolveRunSection({ taskID, taskStatus, canManage, onJumpToIntelNode }: SolveRunSectionProps) {
  const [connections, setConnections] = React.useState<DispatchConnection[]>([]);
  const [profiles, setProfiles] = React.useState<DispatchProfile[]>([]);
  const [runs, setRuns] = React.useState<SolveRunRow[]>([]);
  const [activeSession, setActiveSession] = React.useState<number | null>(null);

  const load = React.useCallback(async () => {
    try {
      const [cres, pres, rres] = await Promise.all([
        http<{ items: ConnectionRow[] }>("/agenthub/connections"),
        http<{ profiles: ProfileRow[] }>("/llm/profiles"),
        http<{ items: SolveRunRow[] }>(`/tasks/${taskID}/solve-runs`),
      ]);
      setConnections(cres.items.map((c) => ({ id: c.id, label: c.label, execution_location: c.execution_location })));
      setProfiles(pres.profiles.map((p) => ({ id: p.id, name: p.name, model: p.model, format: p.format })));
      setRuns(rres.items);
      setActiveSession((prev) => prev ?? rres.items[0]?.session?.id ?? null);
    } catch {
      // 静默：面板显示空态
    }
  }, [taskID]);

  React.useEffect(() => {
    void load();
  }, [load]);

  if (!canManage) return null;

  return (
    <div className="flex flex-col gap-4">
      {onJumpToIntelNode ? <IntelSummaryCard taskId={taskID} onJumpToIntelNode={onJumpToIntelNode} /> : null}
      <Card>
        <CardHeader>
          <CardTitle>统一派题</CardTitle>
          <CardDescription>平台规划 + 隔离 worker（planner_worker）或直接 CLI（direct_cli）</CardDescription>
        </CardHeader>
        <CardContent>
          <SolveDispatchPanel
            taskID={taskID}
            connections={connections}
            profiles={profiles}
            onDispatched={(sid) => {
              setActiveSession(sid);
              void load();
            }}
          />
        </CardContent>
      </Card>

      {activeSession !== null && (
        <Card>
          <CardHeader>
            <CardTitle>协作运行态</CardTitle>
            <CardDescription>会话 {activeSession}</CardDescription>
          </CardHeader>
          <CardContent>
            <SolveRunPanel sessionID={activeSession} taskStatus={taskStatus} onChanged={() => void load()} />
          </CardContent>
        </Card>
      )}

      {runs.length > 1 && (
        <div className="flex flex-wrap gap-1.5">
          {runs.map((r) => (
            <button
              key={r.session.id}
              type="button"
              className={`rounded-md border px-2 py-1 text-xs ${activeSession === r.session.id ? "bg-accent" : ""}`}
              onClick={() => setActiveSession(r.session.id)}
            >
              会话 {r.session.id}（{r.run.strategy}）
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
