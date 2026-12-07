"use client";

import * as React from "react";

import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";

import { ArrowLeftIcon, ClipboardCheckIcon, ListChecksIcon } from "lucide-react";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Spinner } from "@/components/ui/spinner";
import type {
  RetroCatalogView,
  RetroQuery,
  RetroReport,
  RetroRun,
  RetroRunsResponse,
  RetroSkillUsage,
} from "@/lib/task-retro";
import {
  formatRetroStamp,
  parseRetroQuery,
  planRetroRunRows,
  projectRetroSkillCatalog,
  retroHref,
  retroRunStatusLabel,
  retroSelectionPayload,
} from "@/lib/task-retro";
import { createRetroReport, retroReport, retroRuns, retroSkillCatalog, retroSkillUsage } from "@/lib/task-retro-api";

import { RetroReportView } from "./_components/retro-report-view";

// 任务复盘 T4：列表勾选与详情单项共用同一页；页面只做运行选择与报告回查，
// 第一阶段没有任何执行、重试或应用改动的入口。

function taskIdsFromKey(taskKey: string): number[] {
  return taskKey
    .split(",")
    .map((item) => Number(item))
    .filter((id) => Number.isSafeInteger(id) && id > 0);
}

function runOptionLabel(run: RetroRun): string {
  return `运行 #${run.id} · ${formatRetroStamp(run.ended_at)} · ${retroRunStatusLabel(run.status)}`;
}

function RetroRunRowCard({
  taskId,
  runs,
  defaultRunId,
  chosenRunId,
  explicit,
  missing,
  loading,
  error,
  onChoose,
}: {
  taskId: number;
  runs: RetroRun[];
  defaultRunId: number | null;
  chosenRunId: number | null;
  explicit: boolean;
  missing: boolean;
  loading: boolean;
  error: string;
  onChoose: (taskId: number, runId: number) => void;
}) {
  let badge: React.ReactNode = null;
  if (error) badge = <Badge variant="destructive">读取失败</Badge>;
  else if (missing) badge = <Badge variant="outline">缺证据</Badge>;
  else if (explicit) badge = <Badge variant="secondary">显式历史运行</Badge>;
  else if (chosenRunId !== null) badge = <Badge variant="outline">默认最新已结束运行</Badge>;

  return (
    <div className="flex flex-col gap-2 rounded-lg border p-3">
      <div className="flex flex-wrap items-center gap-2">
        <Link
          className="font-mono text-sm underline underline-offset-2"
          href={`/function/tasks/detail?id=${encodeURIComponent(String(taskId))}`}
        >
          任务 #{taskId}
        </Link>
        {badge}
      </div>
      {loading ? <p className="text-muted-foreground text-xs">读取可复盘运行…</p> : null}
      {error ? <p className="text-destructive text-xs">读取运行失败：{error}（该任务不提交，不阻塞其他条目）</p> : null}
      {missing ? (
        <p className="text-muted-foreground text-xs">
          没有已结束的普通文档 / 防御质检运行。该任务仍会以缺证据写入报告，但不参加共同踩坑点归纳。
        </p>
      ) : null}
      {runs.length > 0 && chosenRunId !== null ? (
        <div className="flex flex-wrap items-center gap-2">
          <Select value={String(chosenRunId)} onValueChange={(value) => onChoose(taskId, Number(value))}>
            <SelectTrigger className="w-full sm:w-96">
              <SelectValue placeholder="选择运行" />
            </SelectTrigger>
            <SelectContent>
              {runs.map((run) => (
                <SelectItem key={run.id} value={String(run.id)}>
                  {runOptionLabel(run)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <span className="text-muted-foreground text-xs tabular-nums">
            共 {runs.length} 条已结束运行，默认 #{defaultRunId ?? "—"}
          </span>
        </div>
      ) : null}
    </div>
  );
}

function TaskRetroContent({ initial }: { initial: RetroQuery }) {
  const router = useRouter();
  const taskIds = initial.taskIds;
  const taskKey = taskIds.join(",");

  const [responses, setResponses] = React.useState<Record<number, RetroRunsResponse | undefined>>({});
  const [runErrors, setRunErrors] = React.useState<Record<number, string | undefined>>({});
  const [runChoices, setRunChoices] = React.useState<Record<number, number>>(initial.runChoices);
  const [reportId, setReportId] = React.useState<number | null>(initial.reportId);
  const [report, setReport] = React.useState<RetroReport | null>(null);
  const [reportError, setReportError] = React.useState("");
  const [catalog, setCatalog] = React.useState<RetroCatalogView | null>(null);
  const [usageByTask, setUsageByTask] = React.useState<Record<number, RetroSkillUsage | null | undefined>>({});
  const [generating, setGenerating] = React.useState(false);
  const [generateError, setGenerateError] = React.useState("");

  // 运行可选范围只来自服务端：前端不按标题或标签自行判断资格。
  React.useEffect(() => {
    if (reportId !== null) return;
    let cancelled = false;
    for (const taskId of taskIdsFromKey(taskKey)) {
      retroRuns(taskId)
        .then((response) => {
          if (!cancelled) setResponses((prev) => ({ ...prev, [taskId]: response }));
        })
        .catch((error: unknown) => {
          if (!cancelled) {
            const message = error instanceof Error ? error.message : String(error);
            setRunErrors((prev) => ({ ...prev, [taskId]: message }));
          }
        });
    }
    return () => {
      cancelled = true;
    };
    // taskKey 让同一路由换任务时重取；数组本身不参与比较。
  }, [reportId, taskKey]);

  React.useEffect(() => {
    let cancelled = false;
    retroSkillCatalog()
      .then((response) => {
        if (!cancelled) setCatalog(projectRetroSkillCatalog(response));
      })
      .catch(() => {
        if (!cancelled) setCatalog(projectRetroSkillCatalog(undefined));
      });
    return () => {
      cancelled = true;
    };
  }, []);

  React.useEffect(() => {
    if (reportId === null) return;
    let cancelled = false;
    setReportError("");
    retroReport(reportId)
      .then((payload) => {
        if (cancelled) return;
        setReport(payload);
        const selections = payload.selections ?? [];
        const pending: Record<number, RetroSkillUsage | undefined> = {};
        for (const selection of selections) pending[selection.task_id] = undefined;
        setUsageByTask(pending);
        for (const selection of selections) {
          if (selection.run_id === null) continue;
          const targetTask = selection.task_id;
          retroSkillUsage(targetTask, [selection.run_id])
            .then((response) => {
              if (!cancelled) setUsageByTask((prev) => ({ ...prev, [targetTask]: response.usage }));
            })
            .catch(() => {
              if (!cancelled) setUsageByTask((prev) => ({ ...prev, [targetTask]: null }));
            });
        }
      })
      .catch((error: unknown) => {
        if (!cancelled) {
          const message = error instanceof Error ? error.message : String(error);
          setReportError(message);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [reportId]);

  const rows = React.useMemo(
    () => planRetroRunRows(taskIds, responses, runErrors, runChoices),
    [taskIds, responses, runErrors, runChoices],
  );
  const payload = React.useMemo(() => retroSelectionPayload(rows), [rows]);

  const chooseRun = React.useCallback(
    (taskId: number, runId: number) => {
      const next = { ...runChoices, [taskId]: runId };
      setRunChoices(next);
      // 显式选择写回 URL：刷新后仍是同一个历史运行。
      router.replace(retroHref({ taskIds, runChoices: next, reportId: null }));
    },
    [router, runChoices, taskIds],
  );

  async function generate() {
    if (payload.selections.length === 0) {
      setGenerateError("没有可提交的任务：先选择至少一个任务，或等待运行读取完成");
      return;
    }
    setGenerating(true);
    setGenerateError("");
    try {
      const created = await createRetroReport(payload.selections);
      const choices: Record<number, number> = {};
      for (const selection of payload.selections) {
        if (selection.run_id !== null) choices[selection.task_id] = selection.run_id;
      }
      setReportId(created.id);
      setReport(created);
      router.replace(retroHref({ taskIds, runChoices: choices, reportId: created.id }));
    } catch (error) {
      setGenerateError(error instanceof Error ? error.message : String(error));
    } finally {
      setGenerating(false);
    }
  }

  const backToList = (
    <Button asChild variant="outline" size="sm">
      <Link href="/function/tasks">
        <ArrowLeftIcon data-icon="inline-start" /> 返回任务列表
      </Link>
    </Button>
  );

  if (taskIds.length === 0 && reportId === null) {
    return (
      <div className="flex flex-1 flex-col gap-4 p-4 lg:p-6">
        <Empty>
          <EmptyHeader>
            <EmptyTitle>还没有选择任务</EmptyTitle>
            <EmptyDescription>
              在任务列表勾选条目后点「复盘」，或在任务详情页单条进入。复盘只读取已结束的普通文档 / 防御质检运行。
            </EmptyDescription>
          </EmptyHeader>
          {backToList}
        </Empty>
      </div>
    );
  }

  const reportHref = retroHref({ taskIds, runChoices, reportId });

  let reportBody: React.ReactNode = null;
  if (reportId !== null) {
    if (reportError) {
      reportBody = (
        <Alert className="border-destructive/40 bg-destructive/10">
          <AlertDescription>
            读取报告 #{reportId} 失败：{reportError}
          </AlertDescription>
        </Alert>
      );
    } else if (report && report.id === reportId) {
      reportBody = (
        <RetroReportView
          report={report}
          catalog={catalog ?? { kind: "empty", entries: [], reason: "读取技能目录…" }}
          usageByTask={usageByTask}
          reportHref={reportHref}
        />
      );
    } else {
      reportBody = <p className="text-muted-foreground text-sm">读取报告 #{reportId}…</p>;
    }
  }

  return (
    <div className="flex flex-1 flex-col gap-4 p-4 lg:p-6">
      <div className="flex flex-wrap items-center gap-2">
        {backToList}
        {reportId !== null ? (
          <Button asChild variant="ghost" size="sm">
            <Link href={retroHref({ taskIds })}>
              <ListChecksIcon data-icon="inline-start" /> 重新选择运行
            </Link>
          </Button>
        ) : null}
        <Separator orientation="vertical" className="mx-1 h-4" />
        <h1 className="text-sm font-semibold">任务复盘</h1>
        <span className="text-muted-foreground text-xs">
          仅普通文档与防御质检 · 生成只写复盘报告与审计，不发起运行、不改提示词或技能
        </span>
      </div>

      {reportId !== null ? (
        reportBody
      ) : (
        <>
          <Card>
            <CardHeader>
              <CardTitle className="flex flex-wrap items-center gap-2 text-base">
                运行选择
                <span className="text-muted-foreground text-xs font-normal">
                  共 {taskIds.length} 个任务 · 默认取每个任务最新的已结束运行
                </span>
              </CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-2">
              {rows.map((row) => (
                <RetroRunRowCard
                  key={row.taskId}
                  taskId={row.taskId}
                  runs={row.runs}
                  defaultRunId={row.defaultRunId}
                  chosenRunId={row.chosenRunId}
                  explicit={row.explicit}
                  missing={row.missing}
                  loading={row.loading}
                  error={row.error}
                  onChoose={chooseRun}
                />
              ))}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className="flex flex-wrap items-center gap-2 text-base">
                生成前确认
                <span className="text-muted-foreground text-xs font-normal">报告记录的选择固定为下面这些运行</span>
              </CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-3">
              {payload.selections.length === 0 ? (
                <p className="text-muted-foreground text-xs">还没有可提交的选择。</p>
              ) : (
                <ul className="flex flex-col gap-1 text-xs">
                  {payload.selections.map((selection) => {
                    const row = rows.find((item) => item.taskId === selection.task_id);
                    const run = row?.runs.find((item) => item.id === selection.run_id);
                    return (
                      <li key={selection.task_id} className="flex flex-wrap items-center gap-2">
                        <span className="font-mono">任务 #{selection.task_id}</span>
                        <span className="font-mono">
                          {selection.run_id === null ? "缺证据（无可选运行）" : `运行 #${selection.run_id}`}
                        </span>
                        {run ? (
                          <span className="text-muted-foreground">
                            {formatRetroStamp(run.ended_at)} · {retroRunStatusLabel(run.status)}
                          </span>
                        ) : null}
                      </li>
                    );
                  })}
                </ul>
              )}
              {payload.missing.length > 0 ? (
                <p className="text-muted-foreground text-xs">
                  缺证据条目不参加归纳：{payload.missing.map((id) => `#${id}`).join("、")}。
                </p>
              ) : null}
              {payload.failed.length > 0 ? (
                <p className="text-destructive text-xs">
                  运行读取失败、本次不提交：{payload.failed.map((id) => `#${id}`).join("、")}。
                </p>
              ) : null}
              {rows.some((row) => row.loading) ? (
                <p className="text-muted-foreground text-xs">仍有任务在读取运行，读取完成前不会提交该任务。</p>
              ) : null}
              {generateError ? <p className="text-destructive text-xs">{generateError}</p> : null}
              <div className="flex flex-wrap items-center gap-2">
                <Button size="sm" onClick={() => void generate()} disabled={generating}>
                  {generating ? <Spinner data-icon="inline-start" /> : <ClipboardCheckIcon data-icon="inline-start" />}
                  生成复盘报告
                </Button>
                <span className="text-muted-foreground text-xs">
                  只写报告与审计：不发起任务、不改提示词或技能；「无需重跑」不代表合格
                </span>
              </div>
            </CardContent>
          </Card>
        </>
      )}
    </div>
  );
}

// useSearchParams 必须位于 Suspense 边界内才能静态导出。
export default function TaskRetroPage() {
  return (
    <React.Suspense fallback={null}>
      <TaskRetroRoute />
    </React.Suspense>
  );
}

function TaskRetroRoute() {
  const searchParams = useSearchParams();
  const query = parseRetroQuery({
    tasks: searchParams.get("tasks"),
    runs: searchParams.get("runs"),
    report: searchParams.get("report"),
  });
  // 任务集合或报告 id 变化时整体重挂载：旧任务的运行响应不会写进新集合。
  const routeKey = `${query.taskIds.join(",")}|${query.reportId ?? ""}`;
  return <TaskRetroContent key={routeKey} initial={query} />;
}
