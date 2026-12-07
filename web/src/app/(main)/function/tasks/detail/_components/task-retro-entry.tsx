"use client";

import * as React from "react";

import Link from "next/link";

import { ClipboardCheckIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import type { RetroRun, RetroRunsResponse, RetroSkillUsage } from "@/lib/task-retro";
import {
  formatRetroStamp,
  planRetroRunRows,
  projectRetroSkillUsage,
  retroHref,
  retroRunStatusLabel,
} from "@/lib/task-retro";
import { retroRuns, retroSkillUsage } from "@/lib/task-retro-api";

// 任务详情的复盘入口：单个任务的运行选择 + 该运行下的调用统计。
// 只读取运行与观测，不发起任务、不改技能；入口与列表勾选落到同一个复盘页。
// 没有已结束的文档质检运行时不占位，避免在无关任务详情上制造「缺证据」噪声。

function runOptionLabel(run: RetroRun): string {
  return `运行 #${run.id} · ${formatRetroStamp(run.ended_at)} · ${retroRunStatusLabel(run.status)}`;
}

type RunsState = { taskId: number; response: RetroRunsResponse | null; error: string };
type UsageState = { taskId: number; runId: number; usage: RetroSkillUsage | null };

export function TaskRetroEntry({ taskId, fromReportId }: { taskId: string; fromReportId?: string }) {
  const numericId = Number(taskId);
  const valid = /^\d+$/.test(taskId) && Number.isSafeInteger(numericId) && numericId > 0;
  // 状态带上所属任务/运行：详情页换任务时不把上一个任务的结果当成当前任务。
  const [loaded, setLoaded] = React.useState<RunsState | null>(null);
  const [loadedUsage, setLoadedUsage] = React.useState<UsageState | null>(null);
  // 显式选中的历史运行；null 表示跟随服务端默认最新。
  const [choice, setChoice] = React.useState<number | null>(null);

  React.useEffect(() => {
    if (!valid) return;
    let cancelled = false;
    retroRuns(numericId)
      .then((payload) => {
        if (!cancelled) setLoaded({ taskId: numericId, response: payload, error: "" });
      })
      .catch((cause: unknown) => {
        if (!cancelled) {
          setLoaded({
            taskId: numericId,
            response: null,
            error: cause instanceof Error ? cause.message : String(cause),
          });
        }
      });
    return () => {
      cancelled = true;
    };
  }, [valid, numericId]);

  const runsState = loaded && loaded.taskId === numericId ? loaded : null;
  const response = runsState?.response ?? undefined;
  const error = runsState?.error ?? "";
  const row = planRetroRunRows(
    [numericId],
    response ? { [numericId]: response } : {},
    error ? { [numericId]: error } : {},
    choice === null ? {} : { [numericId]: choice },
  )[0];
  const chosenRunId = row?.chosenRunId ?? null;

  React.useEffect(() => {
    if (!valid || chosenRunId === null) return;
    let cancelled = false;
    retroSkillUsage(numericId, [chosenRunId])
      .then((payload) => {
        if (!cancelled) setLoadedUsage({ taskId: numericId, runId: chosenRunId, usage: payload.usage });
      })
      .catch(() => {
        if (!cancelled) setLoadedUsage({ taskId: numericId, runId: chosenRunId, usage: null });
      });
    return () => {
      cancelled = true;
    };
  }, [valid, numericId, chosenRunId]);

  if (!valid) return null;

  const reportId = fromReportId && /^\d+$/.test(fromReportId) ? Number(fromReportId) : null;
  const hasRuns = (row?.runs ?? []).length > 0;
  // 没有可复盘运行、也不是从报告回查进来：不占位。
  if (!hasRuns && !error && reportId === null) return null;

  // 只有加载完成的同任务、同运行统计才算数，换运行期间不显示上一个运行的数字。
  const usage =
    chosenRunId !== null && loadedUsage && loadedUsage.taskId === numericId && loadedUsage.runId === chosenRunId
      ? loadedUsage.usage
      : undefined;
  const usageView = projectRetroSkillUsage(chosenRunId === null ? undefined : (usage ?? null));
  const retroLink =
    chosenRunId === null
      ? retroHref({ taskIds: [numericId] })
      : retroHref({ taskIds: [numericId], runChoices: { [numericId]: chosenRunId } });

  return (
    <div className="flex flex-col gap-2 rounded-lg border p-3">
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-xs font-medium">任务复盘</span>
        <span className="text-muted-foreground text-xs">
          只读：普通文档 / 防御质检的已结束运行、三态决策与技能调用观测
        </span>
        {reportId !== null ? (
          <Link className="text-xs underline underline-offset-2" href={retroHref({ taskIds: [numericId], reportId })}>
            返回复盘报告 #{reportId}
          </Link>
        ) : null}
      </div>

      {error ? (
        <p className="text-destructive text-xs">读取可复盘运行失败：{error}</p>
      ) : (
        <div className="flex flex-wrap items-center gap-2">
          {hasRuns && chosenRunId !== null ? (
            <Select
              value={String(chosenRunId)}
              onValueChange={(value) => {
                const runId = Number(value);
                if (Number.isSafeInteger(runId) && runId > 0) setChoice(runId);
              }}
            >
              <SelectTrigger className="w-full sm:w-80" aria-label="选择复盘运行">
                <SelectValue placeholder="默认最新已结束运行" />
              </SelectTrigger>
              <SelectContent>
                {(row?.runs ?? []).map((run) => (
                  <SelectItem key={run.id} value={String(run.id)}>
                    {runOptionLabel(run)}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : null}
          <Button asChild size="sm" variant="outline">
            <Link href={retroLink}>
              <ClipboardCheckIcon data-icon="inline-start" />
              进入复盘
            </Link>
          </Button>
          {hasRuns && chosenRunId !== null ? (
            <span className="text-muted-foreground text-xs tabular-nums">
              共 {row?.runs.length ?? 0} 条已结束运行，默认 #{row?.defaultRunId ?? "—"}
            </span>
          ) : null}
        </div>
      )}

      {chosenRunId !== null ? (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
          <span className="text-muted-foreground font-mono">运行 #{chosenRunId}</span>
          <Badge variant={usageView.state === "complete" ? "secondary" : "outline"}>{usageView.label}</Badge>
          {usageView.metrics.map((metric) => (
            <span key={metric.label}>
              <span className="text-muted-foreground">{metric.label}：</span>
              <span className="tabular-nums">{metric.value}</span>
            </span>
          ))}
          {usageView.effectiveness ? <span>{usageView.effectiveness}</span> : null}
          <span className="text-muted-foreground">{usageView.note}</span>
        </div>
      ) : null}
    </div>
  );
}
