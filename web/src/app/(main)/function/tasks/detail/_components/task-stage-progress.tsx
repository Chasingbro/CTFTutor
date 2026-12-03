"use client";

import * as React from "react";

import { ActivityIcon, ScrollTextIcon } from "lucide-react";

import { DiagnosticCopyButton } from "@/components/diagnostic-copy-button";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { buildDiagnosticDigest } from "@/lib/diagnostic-digest";
import { type Tone, toneClasses, toneDot } from "@/lib/status";
import type { ProgressLogTarget, StageState, TaskProgressHealth, TaskProgressView } from "@/lib/task-progress";
import { cn } from "@/lib/utils";

const STAGE_TONE: Record<StageState, Tone> = {
  unknown: "slate",
  idle: "neutral",
  active: "blue",
  paused: "amber",
  done: "green",
  attention: "amber",
  failed: "red",
};

const STAGE_STATE_LABEL: Record<StageState, string> = {
  unknown: "未知",
  idle: "空闲",
  active: "进行中",
  paused: "已暂停",
  done: "已完成",
  attention: "需关注",
  failed: "已失败",
};

function clock(at: number): string {
  return new Date(at).toLocaleTimeString("zh-CN", { hour12: false });
}

// 新鲜度只说当前同步状态：过期不代表旧快照可用之外还有新结论。
function freshness(health: TaskProgressHealth): { tone: Tone; text: string } {
  if (health.unknown) return { tone: "red", text: "同步失败，进度未知" };
  if (health.stale) {
    return { tone: "amber", text: health.lastOkAt ? `数据过期 · 最后更新 ${clock(health.lastOkAt)}` : "数据过期" };
  }
  if (health.lastOkAt) return { tone: "green", text: `已同步 · ${clock(health.lastOkAt)}` };
  return { tone: "neutral", text: "等待首次同步" };
}

function renderPending(health: TaskProgressHealth): React.ReactNode {
  return (
    <p className="text-muted-foreground text-xs">
      {health.unknown ? "首次同步失败，尚无任何任务进度事实。" : "正在读取任务进度…"}
    </p>
  );
}

function renderStages(progress: TaskProgressView, onOpenLog?: (target: ProgressLogTarget) => void): React.ReactNode {
  const blocked = progress.agents.filter((agent) => agent.state === "blocked");
  return (
    <div className="flex flex-col gap-1.5">
      <div className="flex items-start gap-1.5 overflow-x-auto pb-0.5">
        {progress.stages.map((stage, index) => (
          <React.Fragment key={stage.key}>
            {index > 0 && <span aria-hidden className="bg-border mt-6 h-px w-3 shrink-0 sm:w-5" />}
            <div className="bg-card flex w-32 shrink-0 flex-col gap-0.5 rounded-md border px-2 py-1.5 sm:w-36">
              <div className="flex items-center gap-1.5">
                <span className={cn("size-1.5 shrink-0 rounded-full", toneDot[STAGE_TONE[stage.state]])} />
                <span className="truncate text-[11px] font-medium">{stage.label}</span>
                <span className="text-muted-foreground ml-auto shrink-0 text-[10px]">
                  {STAGE_STATE_LABEL[stage.state]}
                </span>
              </div>
              <p className="text-muted-foreground line-clamp-2 text-[11px] leading-snug">{stage.detail}</p>
            </div>
          </React.Fragment>
        ))}
      </div>
      {blocked.length > 0 ? (
        <ul className="flex flex-col gap-1">
          {blocked.map((agent) => {
            const log = agent.log;
            return (
              <li
                key={agent.intentId}
                className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px] text-red-600 dark:text-red-400"
              >
                <span className="min-w-0 break-words">
                  卡点 #{agent.intentId}：{agent.reason}
                </span>
                {log && onOpenLog ? (
                  <Button size="xs" variant="ghost" onClick={() => onOpenLog(log)}>
                    <ScrollTextIcon /> 原始日志
                  </Button>
                ) : null}
                <DiagnosticCopyButton
                  build={() =>
                    buildDiagnosticDigest({
                      context: {
                        taskId: progress.taskId,
                        stage: "执行",
                        intentId: agent.intentId,
                        status: agent.state,
                        error: agent.reason,
                      },
                    })
                  }
                />
              </li>
            );
          })}
        </ul>
      ) : null}
    </div>
  );
}

function renderAgents(progress: TaskProgressView, onOpenLog?: (target: ProgressLogTarget) => void): React.ReactNode {
  if (progress.agents.length === 0) {
    return <p className="text-muted-foreground text-xs">当前没有执行中、被拦或已停的意图。</p>;
  }
  return (
    <div className="flex max-h-52 flex-col gap-1 overflow-y-auto">
      {progress.agents.map((agent) => {
        const log = agent.log;
        return (
          <div key={agent.intentId} className="flex items-center gap-2 rounded-md border px-2 py-1 text-xs">
            <StatusBadge domain="intent" value={agent.state} />
            <span className="min-w-0 flex-1 truncate" title={agent.label}>
              {agent.label}
            </span>
            {agent.state === "running" ? null : <span className="text-muted-foreground shrink-0">{agent.reason}</span>}
            {log && onOpenLog ? (
              <Button size="xs" variant="ghost" onClick={() => onOpenLog(log)}>
                <ScrollTextIcon /> 日志
              </Button>
            ) : null}
          </div>
        );
      })}
    </div>
  );
}

function renderBody(
  progress: TaskProgressView,
  view: "stages" | "agents",
  onOpenLog?: (target: ProgressLogTarget) => void,
): React.ReactNode {
  if (view === "agents") return renderAgents(progress, onOpenLog);
  return renderStages(progress, onOpenLog);
}

export interface TaskStageProgressProps {
  progress: TaskProgressView | null;
  health: TaskProgressHealth;
  onOpenLog?: (target: ProgressLogTarget) => void;
}

export function TaskStageProgress({ progress, health, onOpenLog }: TaskStageProgressProps) {
  const [view, setView] = React.useState<"stages" | "agents">("stages");
  const sync = freshness(health);
  const body = progress ? renderBody(progress, view, onOpenLog) : renderPending(health);

  return (
    <Card size="sm" className="gap-2">
      <CardHeader className="gap-2">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5">
          <CardTitle className="flex items-center gap-1.5">
            <ActivityIcon className="size-4 text-primary" />
            实时进度
          </CardTitle>
          <Badge variant="outline" className={toneClasses[sync.tone]}>
            {sync.text}
          </Badge>
          {progress?.stuck ? (
            <Badge variant="outline" className={toneClasses.red}>
              卡住 {progress.stuck}
            </Badge>
          ) : null}
          {progress?.needsHuman ? (
            <Badge variant="outline" className={toneClasses.amber}>
              待审批 {progress.pendingApprovals}
            </Badge>
          ) : null}
          {progress?.paused ? (
            <Badge variant="outline" className={toneClasses.amber}>
              已暂停
            </Badge>
          ) : null}
          {progress?.stalled ? (
            <Badge variant="outline" className={toneClasses.slate}>
              状态待核实
            </Badge>
          ) : null}
          <div className="ml-auto flex items-center gap-1">
            <Button
              size="xs"
              variant={view === "stages" ? "secondary" : "ghost"}
              aria-pressed={view === "stages"}
              onClick={() => setView("stages")}
            >
              阶段
            </Button>
            <Button
              size="xs"
              variant={view === "agents" ? "secondary" : "ghost"}
              aria-pressed={view === "agents"}
              onClick={() => setView("agents")}
            >
              Work Agent{progress && progress.agents.length > 0 ? ` ${progress.agents.length}` : ""}
            </Button>
          </div>
        </div>
      </CardHeader>
      <CardContent>{body}</CardContent>
    </Card>
  );
}
