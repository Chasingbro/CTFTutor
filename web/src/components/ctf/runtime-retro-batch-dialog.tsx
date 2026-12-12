"use client";

import * as React from "react";

import Link from "next/link";

import { ClipboardCheck, Loader2, RefreshCw } from "lucide-react";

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
import {
  batchLimitError,
  bulkStatusLabel,
  bulkSummaryText,
  eligibilityReasonLabel,
  RUNTIME_RETRO_BATCH_LIMIT,
  summarizeBulkResults,
} from "@/lib/runtime-retro";
import { createRuntimeRetros, runtimeRetroEligibility } from "@/lib/runtime-retro-api";
import {
  type BatchSnapshot,
  createBatchController,
  eligiblePreviewIds,
  failedTaskIds,
  initialBatchSnapshot,
  type PreviewState,
} from "@/lib/runtime-retro-controllers";

export interface RuntimeRetroBatchDialogProps {
  open: boolean;
  taskIds: string[];
  onOpenChange: (open: boolean) => void;
}

// 题库页的行内复盘入口与勾选批量入口。
// 打开只做资格预览；关闭/重开或任务集合变化会作废在途预览与提交。
// 部分失败只保留逐题结果，重试仅针对 failed 项并重新查资格后再次确认。
export function RuntimeRetroBatchDialog({ open, taskIds, onOpenChange }: RuntimeRetroBatchDialogProps) {
  const [snapshot, setSnapshot] = React.useState<BatchSnapshot>(initialBatchSnapshot);
  const [controller] = React.useState(() =>
    createBatchController({ eligibility: runtimeRetroEligibility, create: createRuntimeRetros }, setSnapshot),
  );

  React.useEffect(() => {
    if (!open) {
      controller.close();
      return;
    }
    controller.start(taskIds);
    return () => controller.close();
  }, [controller, open, taskIds]);

  const { taskIds: currentIds, previews, previewing, creating, retrying, retryArmed, results, error } = snapshot;
  const limitError = batchLimitError(currentIds);
  const eligibleIds = eligiblePreviewIds(previews, currentIds);
  const failed = failedTaskIds(results);
  const failedEligible = eligiblePreviewIds(previews, failed);
  const failedChecks = Object.values(previews).filter((item) => item.status === "error").length;
  const hasResults = results.length > 0;

  let retryPanel: React.ReactNode = null;
  if (hasResults && failed.length > 0) {
    if (retryArmed) {
      retryPanel = (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded border border-amber-500/40 bg-amber-500/10 px-3 py-2">
          <span className="text-muted-foreground">
            已重查 {failed.length} 个失败项资格，可重试 {failedEligible.length} 个。
          </span>
          <span className="flex flex-wrap items-center gap-1.5">
            <Button
              size="sm"
              className="h-6 px-2 text-[11px]"
              disabled={creating || failedEligible.length === 0}
              onClick={() => void controller.retry()}
            >
              {creating ? <Loader2 className="size-3 animate-spin" /> : null} 确认重试 ({failedEligible.length})
            </Button>
            <Button
              size="sm"
              variant="ghost"
              className="h-6 px-2 text-[11px]"
              disabled={creating}
              onClick={() => controller.cancelRetry()}
            >
              取消
            </Button>
          </span>
        </div>
      );
    } else if (retrying) {
      retryPanel = (
        <div className="rounded border border-amber-500/40 bg-amber-500/10 px-3 py-2">
          <span className="inline-flex items-center gap-1 text-muted-foreground">
            <Loader2 className="size-3 animate-spin" /> 正在重查失败项资格…
          </span>
        </div>
      );
    } else {
      retryPanel = (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded border border-amber-500/40 bg-amber-500/10 px-3 py-2">
          <span className="text-muted-foreground">
            上次有 {failed.length} 个失败项；重试前会重新检查资格并再次确认。
          </span>
          <Button
            size="sm"
            variant="outline"
            className="h-6 px-2 text-[11px]"
            disabled={creating}
            onClick={() => void controller.prepareRetry()}
          >
            重试失败项 ({failed.length})
          </Button>
        </div>
      );
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <ClipboardCheck className="size-4" /> 发起任务复盘
          </DialogTitle>
          <DialogDescription>
            先预览逐题资格，再明确确认批量发起。预览不占资格，提交时服务端会重查；不会启动、恢复或重跑任务。
          </DialogDescription>
        </DialogHeader>

        <div className="flex flex-col gap-2 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-muted-foreground">
              {hasResults
                ? bulkSummaryText(results)
                : `已选 ${currentIds.length} 道题目 · 可复盘 ${eligibleIds.length}${
                    failedChecks > 0 ? ` · 检查失败 ${failedChecks}` : ""
                  }`}
            </span>
            {!hasResults ? (
              <Button
                size="sm"
                variant="outline"
                className="h-6 gap-1 px-2 text-[11px]"
                onClick={() => void controller.preview()}
                disabled={previewing || creating}
              >
                {previewing ? <Loader2 className="size-3 animate-spin" /> : <RefreshCw className="size-3" />} 重新预览
              </Button>
            ) : null}
          </div>

          {limitError ? (
            <div className="rounded border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive">
              {limitError}
            </div>
          ) : null}
          {error ? (
            <div className="rounded border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive">
              {error}
            </div>
          ) : null}

          <div className="max-h-64 overflow-y-auto rounded border">
            {!hasResults ? (
              <div className="divide-y">
                {currentIds.length === 0 ? (
                  <div className="px-3 py-4 text-center text-muted-foreground">未选择题目。</div>
                ) : (
                  currentIds.map((id) => (
                    <div key={id} className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5">
                      <span className="font-mono">任务 #{id}</span>
                      <PreviewBadge state={previews[id]} />
                    </div>
                  ))
                )}
              </div>
            ) : (
              <div className="divide-y">
                {results.map((item) => (
                  <div key={item.task_id} className="flex flex-col gap-1 px-2.5 py-1.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-mono">任务 #{item.task_id}</span>
                      <span className="flex items-center gap-2">
                        <Badge
                          variant={item.status === "created" || item.status === "existing" ? "secondary" : "outline"}
                          className="text-[10px]"
                        >
                          {bulkStatusLabel(item.status)}
                        </Badge>
                        {item.report_id ? (
                          <Link
                            className="text-primary hover:underline"
                            href={`/system/runtime-retros?id=${encodeURIComponent(String(item.report_id))}`}
                            onClick={() => onOpenChange(false)}
                          >
                            查看报告 #{item.report_id}
                          </Link>
                        ) : null}
                      </span>
                    </div>
                    {item.status === "failed" && (retrying || retryArmed) ? (
                      <div className="flex flex-wrap items-center justify-between gap-2 text-muted-foreground">
                        <span>重试前资格</span>
                        <PreviewBadge state={previews[item.task_id]} />
                      </div>
                    ) : null}
                  </div>
                ))}
              </div>
            )}
          </div>

          <p className="text-muted-foreground text-[11px]">
            仅提交预览为可复盘的题目，单次最多 {RUNTIME_RETRO_BATCH_LIMIT} 道；被拦截或不存在的题目不会生成报告。
            {hasResults ? " 成功项不会因新增证据被再次提交，只有失败项可重试。" : ""}
          </p>

          {retryPanel}

          {hasResults ? (
            <p className="text-muted-foreground text-[11px]">
              创建 {summarizeBulkResults(results).created} · 已存在 {summarizeBulkResults(results).existing} · 失败{" "}
              {summarizeBulkResults(results).failed}
            </p>
          ) : null}
        </div>

        <DialogFooter>
          <Button variant="outline" size="sm" onClick={() => onOpenChange(false)} disabled={creating}>
            {hasResults ? "关闭" : "取消"}
          </Button>
          {!hasResults ? (
            <Button
              size="sm"
              onClick={() => void controller.create()}
              disabled={creating || previewing || eligibleIds.length === 0 || limitError !== ""}
            >
              {creating ? <Loader2 className="size-3 animate-spin" /> : null}
              确认发起 {eligibleIds.length > 0 ? `(${eligibleIds.length})` : ""}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function PreviewBadge({ state }: { state: PreviewState | undefined }) {
  if (!state || state.status === "loading") {
    return (
      <span className="inline-flex items-center gap-1 text-muted-foreground">
        <Loader2 className="size-3 animate-spin" /> 检查中
      </span>
    );
  }
  if (state.status === "error") {
    return <span className="text-destructive">检查失败：{state.message}</span>;
  }
  if (state.eligibility.eligible) {
    return (
      <Badge variant="secondary" className="text-[10px]">
        可复盘
      </Badge>
    );
  }
  return (
    <Badge variant="outline" className="text-[10px]">
      {eligibilityReasonLabel(state.eligibility.reason)}
    </Badge>
  );
}
