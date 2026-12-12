"use client";

import * as React from "react";

import { AlertTriangle, History, Loader2, Play, RefreshCw } from "lucide-react";

import { RuntimeRetroReportView } from "@/components/ctf/runtime-retro-report-view";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  bulkStatusLabel,
  eligibilityReasonLabel,
  eligibilityReasonMessage,
  evidenceStateLabel,
} from "@/lib/runtime-retro";
import { createRuntimeRetros, listRuntimeRetros, runtimeRetroEligibility } from "@/lib/runtime-retro-api";
import {
  createTaskRetroController,
  initialTaskSnapshot,
  type TaskRetroSnapshot,
} from "@/lib/runtime-retro-controllers";

// 任务详情「复盘」页签：先看资格，再由人明确确认发起。
// 每次发起是一次独立尝试；无创建响应只标为「结果未确认」，刷新只读列表，不自动重发。
export function RuntimeRetroTaskPanel({ taskId }: { taskId: string }) {
  const [snapshot, setSnapshot] = React.useState<TaskRetroSnapshot>(initialTaskSnapshot);
  const [controller] = React.useState(() =>
    createTaskRetroController(
      {
        eligibility: runtimeRetroEligibility,
        listReports: listRuntimeRetros,
        create: createRuntimeRetros,
      },
      setSnapshot,
    ),
  );

  React.useEffect(() => {
    controller.selectTask(taskId);
  }, [controller, taskId]);

  const { eligibility, reports, selectedId, loading, refreshing, confirming, attempt, error } = snapshot;
  const submitting = attempt.kind === "submitting";

  let eligibleActions: React.ReactNode = null;
  if (eligibility?.eligible) {
    if (attempt.kind === "unconfirmed") {
      eligibleActions = null;
    } else if (confirming) {
      eligibleActions = (
        <span className="flex flex-wrap items-center gap-1.5">
          <span className="text-muted-foreground">确认基于当前已提交证据冻结快照？</span>
          <Button
            size="sm"
            className="h-6 px-2 text-[11px]"
            disabled={submitting}
            onClick={() => void controller.confirmCreate()}
          >
            {submitting ? <Loader2 className="size-3 animate-spin" /> : null} 确认发起
          </Button>
          <Button
            size="sm"
            variant="ghost"
            className="h-6 px-2 text-[11px]"
            disabled={submitting}
            onClick={() => controller.cancelConfirm()}
          >
            取消
          </Button>
        </span>
      );
    } else {
      eligibleActions = (
        <Button
          size="sm"
          className="h-6 gap-1 px-2 text-[11px]"
          disabled={submitting}
          onClick={() => controller.beginConfirm()}
        >
          <Play className="size-3" /> 发起复盘
        </Button>
      );
    }
  }

  return (
    <div className="flex flex-col gap-3 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="inline-flex items-center gap-1 font-medium">
            <History className="size-3.5" /> 任务复盘
          </span>
          {eligibility ? (
            <Badge variant={eligibility.eligible ? "secondary" : "outline"} className="text-[10px]">
              {eligibilityReasonLabel(eligibility.reason)}
            </Badge>
          ) : null}
          <span className="text-muted-foreground">任务 #{taskId}</span>
        </div>
        <Button
          size="sm"
          variant="outline"
          className="h-6 gap-1 px-2 text-[11px]"
          onClick={() => controller.reload()}
          disabled={loading || submitting}
        >
          {loading ? <Loader2 className="size-3 animate-spin" /> : <RefreshCw className="size-3" />} 刷新资格
        </Button>
      </div>

      {error ? (
        <div className="rounded border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive">{error}</div>
      ) : null}

      {eligibility ? (
        <div
          className={
            eligibility.eligible
              ? "flex flex-wrap items-center justify-between gap-2 rounded border border-emerald-500/40 bg-emerald-500/10 px-3 py-2"
              : "flex flex-wrap items-center justify-between gap-2 rounded border bg-muted/20 px-3 py-2"
          }
        >
          <span className={eligibility.eligible ? "text-emerald-700 dark:text-emerald-400" : "text-muted-foreground"}>
            {eligibilityReasonMessage(eligibility.reason)}
          </span>
          {eligibleActions}
        </div>
      ) : null}
      {!eligibility && !loading ? (
        <div className="rounded border px-3 py-2 text-muted-foreground">暂未取得复盘资格。</div>
      ) : null}

      {attempt.kind === "submitting" ? (
        <div className="flex items-center gap-2 rounded border px-3 py-2 text-muted-foreground">
          <Loader2 className="size-3 animate-spin" /> 正在发起复盘…
        </div>
      ) : null}

      {attempt.kind === "result" ? (
        <div className="flex flex-wrap items-center gap-2 rounded border px-3 py-2">
          <span>本次发起：</span>
          <Badge
            variant={
              attempt.result.status === "created" || attempt.result.status === "existing" ? "secondary" : "outline"
            }
            className="text-[10px]"
          >
            {bulkStatusLabel(attempt.result.status)}
          </Badge>
          {attempt.result.report_id ? (
            <span className="font-mono text-muted-foreground">报告 #{attempt.result.report_id}</span>
          ) : null}
          {attempt.result.status === "failed" ? (
            <span className="text-muted-foreground">可人工确认后重新发起。</span>
          ) : null}
        </div>
      ) : null}

      {attempt.kind === "unconfirmed" ? (
        <div className="flex flex-col gap-2 rounded border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-amber-800 dark:text-amber-300">
          <span className="flex items-start gap-1.5">
            <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
            <span>未取得创建响应，本次结果未确认（不是失败，也不代表没有生成报告）：{attempt.message}</span>
          </span>
          <span className="flex flex-wrap items-center gap-1.5">
            <Button
              size="sm"
              variant="outline"
              className="h-6 gap-1 px-2 text-[11px]"
              disabled={refreshing}
              onClick={() => void controller.refreshReports()}
            >
              {refreshing ? <Loader2 className="size-3 animate-spin" /> : <RefreshCw className="size-3" />} 刷新报告列表
            </Button>
            <Button
              size="sm"
              variant="outline"
              className="h-6 px-2 text-[11px]"
              disabled={refreshing}
              onClick={() => controller.beginConfirm()}
            >
              重新发起（需确认）
            </Button>
          </span>
        </div>
      ) : null}

      {reports.length > 0 ? (
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-muted-foreground">历史报告：</span>
          {reports.map((report) => (
            <Button
              key={report.id}
              size="sm"
              variant={String(report.id) === selectedId ? "secondary" : "outline"}
              className="h-6 gap-1 px-2 text-[11px]"
              onClick={() => controller.selectReport(String(report.id))}
            >
              #{report.id}
              <span className="text-muted-foreground">{evidenceStateLabel(report.evidence_state)}</span>
            </Button>
          ))}
        </div>
      ) : null}

      <RuntimeRetroReportView key={selectedId || "no-report"} reportId={selectedId || null} />
    </div>
  );
}
