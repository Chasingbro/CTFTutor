"use client";

import * as React from "react";

import Link from "next/link";

import { AlertTriangle, CheckCircle2, ClipboardList, Loader2, RefreshCw, XCircle } from "lucide-react";

import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  adoptionStateLabel,
  coverageNotice,
  evidenceCategoryLabel,
  evidenceKey,
  evidencePointLabel,
  evidenceStateLabel,
  normalizeRuntimeRetroCoverage,
  RUNTIME_RETRO_EVIDENCE_WINDOW_NOTE,
  verificationStateLabel,
} from "@/lib/runtime-retro";
import { patchRuntimeRetroRecommendation, runtimeRetroReport } from "@/lib/runtime-retro-api";
import { createReportController, initialReportView, type ReportViewSnapshot } from "@/lib/runtime-retro-controllers";

function verificationBadgeVariant(state: string): "default" | "secondary" | "destructive" {
  if (state === "verified") return "default";
  if (state === "failed") return "destructive";
  return "secondary";
}

export interface RuntimeRetroReportViewProps {
  reportId: string | null;
}

// 系统复盘中心与任务详情复盘页签共用的报告视图。
// 报告 ID 是唯一身份；切换报告后，旧报告的 PATCH 响应由控制器代次校验丢弃，
// 不触发重载、不写旧错误或 busy。采纳与验证是两条独立的人工状态。
export function RuntimeRetroReportView({ reportId }: RuntimeRetroReportViewProps) {
  const [snapshot, setSnapshot] = React.useState<ReportViewSnapshot>(initialReportView);
  const [controller] = React.useState(() =>
    createReportController(
      { getReport: runtimeRetroReport, patchRecommendation: patchRuntimeRetroRecommendation },
      setSnapshot,
    ),
  );

  React.useEffect(() => {
    controller.select(reportId ?? "");
  }, [controller, reportId]);

  const { report, loading, error, actionError, busyKey } = snapshot;
  const anyBusy = busyKey !== "";

  if (!reportId) {
    return (
      <div className="rounded border p-6 text-center text-muted-foreground text-xs">
        选择一条复盘报告查看快照、证据与建议。
      </div>
    );
  }

  if (loading && !report) {
    return (
      <div className="flex items-center gap-2 py-8 text-muted-foreground text-xs">
        <Loader2 className="size-4 animate-spin" /> 正在读取复盘报告…
      </div>
    );
  }

  if (error && !report) {
    return (
      <div className="flex flex-wrap items-center justify-between gap-2 rounded border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive text-xs">
        <span>{error}</span>
        <Button size="sm" variant="outline" className="h-6 gap-1 px-2 text-[11px]" onClick={() => controller.refresh()}>
          <RefreshCw className="size-3" /> 重试
        </Button>
      </div>
    );
  }

  if (!report || String(report.id) !== snapshot.reportId) return null;

  const hasEvidence = report.evidence.length > 0;
  const insufficient = report.evidence_state === "insufficient" || !hasEvidence;
  const coverageInfo = coverageNotice(normalizeRuntimeRetroCoverage(report.coverage));

  return (
    <div className="flex flex-col gap-3 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="inline-flex items-center gap-1 font-medium">
            <ClipboardList className="size-3.5" /> 复盘报告 #{report.id}
          </span>
          <Link
            className="text-muted-foreground hover:underline"
            href={`/ctf/challenges/detail?id=${encodeURIComponent(String(report.task_id))}&sub=retro`}
          >
            任务 #{report.task_id}
          </Link>
          <Badge variant={insufficient ? "destructive" : "secondary"} className="text-[10px]">
            {evidenceStateLabel(report.evidence_state)}
          </Badge>
          <StatusBadge domain="task" value={report.task_status} />
          <span className="text-muted-foreground">
            {report.created_at ? new Date(report.created_at).toLocaleString() : "时间未知"}
          </span>
        </div>
        <Button
          size="sm"
          variant="outline"
          className="h-6 gap-1 px-2 text-[11px]"
          onClick={() => controller.refresh()}
          disabled={loading || anyBusy}
        >
          {loading ? <Loader2 className="size-3 animate-spin" /> : <RefreshCw className="size-3" />} 刷新
        </Button>
      </div>

      {error ? (
        <div className="rounded border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive">{error}</div>
      ) : null}

      {insufficient ? (
        <div className="flex items-start gap-2 rounded border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-amber-700 dark:text-amber-400">
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
          <span>证据不足：冻结快照里没有可验证条目，不产生确定诊断，也不从原始轨迹补齐。</span>
        </div>
      ) : null}

      {hasEvidence && coverageInfo.tone === "warning" ? (
        <div className="flex items-start gap-2 rounded border border-amber-500/40 bg-amber-500/10 px-3 py-2 font-medium text-amber-800 dark:text-amber-300">
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
          <span>{coverageInfo.text}</span>
        </div>
      ) : null}

      <div className="rounded border">
        <div className="border-b bg-muted/30 px-2.5 py-1.5 font-medium">
          证据来源 <span className="text-muted-foreground">({report.evidence.length})</span>
        </div>
        <div className="border-b px-2.5 py-1.5 text-[11px] text-muted-foreground">
          {RUNTIME_RETRO_EVIDENCE_WINDOW_NOTE}
        </div>
        {hasEvidence && coverageInfo.tone === "info" ? (
          <div className="border-b px-2.5 py-1.5 text-[11px] text-muted-foreground">{coverageInfo.text}</div>
        ) : null}
        {!hasEvidence ? (
          <div className="px-2.5 py-2 text-muted-foreground">证据不足：快照未包含任务事件编号。</div>
        ) : (
          <div className="divide-y">
            {report.evidence.map((item, index) => (
              <div
                key={evidenceKey(item, index)}
                className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5"
              >
                <span className={item.event_id ? "font-mono" : "text-muted-foreground"}>
                  {evidencePointLabel(item)}
                </span>
                <span className="text-muted-foreground">{evidenceCategoryLabel(item)}</span>
                <Badge variant="outline" className="h-4 px-1 text-[10px]">
                  ×{item.count}
                </Badge>
              </div>
            ))}
          </div>
        )}
      </div>

      <div className="rounded border">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-2.5 py-1.5">
          <span className="font-medium">
            建议 <span className="text-muted-foreground">({report.recommendations.length})</span>
          </span>
          <span className="text-muted-foreground">仅人工记录采纳与验证，不写回技能或执行建议</span>
        </div>
        {actionError ? (
          <div className="border-b border-destructive/40 bg-destructive/10 px-2.5 py-1.5 text-destructive">
            {actionError}
          </div>
        ) : null}
        {report.recommendations.length === 0 ? (
          <div className="px-2.5 py-2 text-muted-foreground">本次快照没有建议。</div>
        ) : (
          <div className="divide-y">
            {report.recommendations.map((recommendation) => {
              const busy = busyKey === recommendation.key;
              const adopted = recommendation.adoption_state === "adopted";
              return (
                <div key={recommendation.key} className="flex flex-col gap-2 px-2.5 py-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="font-medium">{recommendation.title}</span>
                    <div className="flex items-center gap-1.5">
                      <Badge variant="outline" className="text-[10px]">
                        采纳 {adoptionStateLabel(recommendation.adoption_state)}
                      </Badge>
                      <Badge
                        variant={verificationBadgeVariant(recommendation.verification_state)}
                        className="text-[10px]"
                      >
                        验证 {verificationStateLabel(recommendation.verification_state)}
                      </Badge>
                    </div>
                  </div>
                  <div>
                    <span className="text-muted-foreground">建议：</span>
                    <p className="whitespace-pre-wrap break-words">{recommendation.action}</p>
                  </div>
                  <div>
                    <span className="text-muted-foreground">验证方式：</span>
                    <p className="whitespace-pre-wrap break-words">{recommendation.verification}</p>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    {recommendation.adoption_state === "pending" ? (
                      <>
                        <Button
                          size="sm"
                          className="h-6 gap-1 px-2 text-[11px]"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { adoption_state: "adopted" })
                          }
                        >
                          {busy ? <Loader2 className="size-3 animate-spin" /> : <CheckCircle2 className="size-3" />}{" "}
                          采纳
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          className="h-6 gap-1 px-2 text-[11px]"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { adoption_state: "rejected" })
                          }
                        >
                          <XCircle className="size-3" /> 驳回
                        </Button>
                      </>
                    ) : null}
                    {recommendation.adoption_state === "rejected" ? (
                      <Button
                        size="sm"
                        variant="outline"
                        className="h-6 px-2 text-[11px]"
                        disabled={anyBusy}
                        onClick={() =>
                          void controller.updateRecommendation(recommendation, { adoption_state: "pending" })
                        }
                      >
                        重新考虑
                      </Button>
                    ) : null}
                    {adopted ? (
                      <>
                        <Button
                          size="sm"
                          variant={recommendation.verification_state === "verified" ? "secondary" : "outline"}
                          className="h-6 gap-1 px-2 text-[11px]"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { verification_state: "verified" })
                          }
                        >
                          标记验证通过
                        </Button>
                        <Button
                          size="sm"
                          variant={recommendation.verification_state === "failed" ? "destructive" : "outline"}
                          className="h-6 px-2 text-[11px]"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { verification_state: "failed" })
                          }
                        >
                          标记验证失败
                        </Button>
                        {recommendation.verification_state !== "unverified" ? (
                          <Button
                            size="sm"
                            variant="ghost"
                            className="h-6 px-2 text-[11px]"
                            disabled={anyBusy}
                            onClick={() =>
                              void controller.updateRecommendation(recommendation, { verification_state: "unverified" })
                            }
                          >
                            重置验证
                          </Button>
                        ) : null}
                        <Button
                          size="sm"
                          variant="ghost"
                          className="h-6 px-2 text-[11px] text-muted-foreground"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { adoption_state: "pending" })
                          }
                        >
                          取消采纳
                        </Button>
                      </>
                    ) : null}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      <p className="text-muted-foreground text-[11px]">
        快照基于任务内已提交证据冻结；此处不会恢复任务、重新运行或写入知识库。
      </p>
    </div>
  );
}
