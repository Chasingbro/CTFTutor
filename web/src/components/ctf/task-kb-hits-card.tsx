"use client";

import * as React from "react";

import { BookOpen } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { TaskKBHitsResponse } from "@/lib/types";
import { cn } from "@/lib/utils";

const KIND_LABEL: Record<string, string> = {
  concept: "概念",
  technique: "技能",
  tool: "工具",
  heuristic: "原子",
  playbook: "实战打法",
  antipattern: "避坑反模式",
};

// playbook / antipattern 用更醒目的语义配色，其余 kind 保持中性描边。
const KIND_BADGE_CLS: Record<string, string> = {
  playbook: "border-emerald-500/50 text-emerald-600 dark:text-emerald-400",
  antipattern: "border-amber-500/50 text-amber-600 dark:text-amber-400",
};

// TaskKBHitsCard 展示当前任务命中知识库的统计：命中总次数、命中技能、命中知识节点。
// 数据来自 /api/tasks/{id}/kb-hits（技能=skill_usage 按 task，节点=task_kb_node_hits）。
export function TaskKBHitsCard({ taskID }: { taskID: number | string }) {
  const [data, setData] = React.useState<TaskKBHitsResponse | null>(null);
  const [loading, setLoading] = React.useState(true);

  React.useEffect(() => {
    let alive = true;
    const load = async () => {
      try {
        const res = await api.taskKBHits(taskID);
        if (alive) setData(res);
      } catch {
        if (alive) setData(null);
      } finally {
        if (alive) setLoading(false);
      }
    };
    void load();
    return () => {
      alive = false;
    };
  }, [taskID]);

  const skills = data?.skill_hits ?? [];
  const nodes = data?.node_hits ?? [];
  const total = data?.total ?? 0;
  const invokeTotal = skills.reduce((acc, s) => acc + (s.invoke_calls ?? 0), 0);
  const searchTotal = skills.reduce((acc, s) => acc + (s.search_calls ?? 0), 0);
  const nodeTotal = nodes.reduce((acc, n) => acc + n.calls, 0);
  const playbookTotal = nodes.reduce((acc, n) => acc + (n.kind === "playbook" ? n.calls : 0), 0);
  const antipatternTotal = nodes.reduce((acc, n) => acc + (n.kind === "antipattern" ? n.calls : 0), 0);

  function renderBody() {
    if (loading) {
      return <p className="text-muted-foreground">统计加载中…</p>;
    }
    if (total === 0) {
      return (
        <p className="text-muted-foreground" data-testid="task-kb-hits-empty">
          本任务尚未命中知识库。
        </p>
      );
    }
    return (
      <>
        <div className="flex flex-wrap gap-1.5 text-[11px]" data-testid="task-kb-hits-breakdown">
          <Badge variant="outline" className="text-[10px]">
            技能调用 {invokeTotal}
          </Badge>
          <Badge variant="outline" className="text-[10px]">
            技能检索命中 {searchTotal}
          </Badge>
          <Badge variant="outline" className="text-[10px]">
            知识节点命中 {nodeTotal}
          </Badge>
          {playbookTotal > 0 ? (
            <Badge
              variant="outline"
              className="border-emerald-500/50 text-[10px] text-emerald-600 dark:text-emerald-400"
            >
              实战打法 {playbookTotal}
            </Badge>
          ) : null}
          {antipatternTotal > 0 ? (
            <Badge
              variant="outline"
              className="border-amber-500/50 text-[10px] text-amber-600 dark:text-amber-400"
            >
              避坑反模式 {antipatternTotal}
            </Badge>
          ) : null}
        </div>
        <section>
          <h4 className="mb-1 font-medium text-foreground">命中技能（{skills.length}）</h4>
          {skills.length === 0 ? (
            <p className="text-muted-foreground">无技能命中。</p>
          ) : (
            <div className="flex flex-wrap gap-1.5">
              {skills.map((s) => (
                <span
                  key={s.skill}
                  className="inline-flex items-center gap-1 rounded border bg-muted/20 px-2 py-0.5"
                  data-testid="task-kb-skill-hit"
                >
                  <span>{s.skill}</span>
                  <Badge variant="outline" className="text-[9px]" data-testid="task-kb-skill-calls">
                    {s.calls}
                  </Badge>
                  {(s.invoke_calls ?? 0) > 0 ? (
                    <span className="text-[10px] text-muted-foreground">调用 {s.invoke_calls}</span>
                  ) : null}
                  {(s.search_calls ?? 0) > 0 ? (
                    <span className="text-[10px] text-muted-foreground">检索 {s.search_calls}</span>
                  ) : null}
                </span>
              ))}
            </div>
          )}
        </section>
        <section>
          <h4 className="mb-1 font-medium text-foreground">命中知识节点（{nodes.length}）</h4>
          {nodes.length === 0 ? (
            <p className="text-muted-foreground">无知识节点命中。</p>
          ) : (
            <div className="space-y-1">
              {nodes.map((n) => (
                <div
                  key={n.node_id}
                  className="flex items-center justify-between gap-2 rounded border bg-muted/20 px-2 py-1"
                  data-testid="task-kb-node-hit"
                >
                  <span className="flex min-w-0 items-center gap-1.5">
                    <span className="truncate">{n.name}</span>
                    {n.kind ? (
                      <Badge
                        variant="outline"
                        className={cn("shrink-0 text-[9px]", KIND_BADGE_CLS[n.kind])}
                      >
                        {KIND_LABEL[n.kind] ?? n.kind}
                      </Badge>
                    ) : null}
                  </span>
                  <Badge variant="secondary" className="shrink-0 text-[9px]" data-testid="task-kb-node-calls">
                    {n.calls}
                  </Badge>
                </div>
              ))}
            </div>
          )}
        </section>
      </>
    );
  }

  return (
    <Card data-testid="task-kb-hits-card">
      <CardHeader className="pb-2">
        <CardTitle className="flex items-center gap-2 text-sm">
          <BookOpen className="size-4 text-primary" /> 知识库命中
          <Badge variant="secondary" className="text-[10px]">
            共 {total} 次
          </Badge>
        </CardTitle>
        <CardDescription className="text-xs">
          本任务中 Agent 通过 search_local_kb 检索命中的技能与知识节点。
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-3 text-xs">{renderBody()}</CardContent>
    </Card>
  );
}
