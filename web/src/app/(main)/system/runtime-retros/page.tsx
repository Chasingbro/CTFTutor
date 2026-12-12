"use client";

import * as React from "react";

import { useRouter, useSearchParams } from "next/navigation";

import { History, Loader2, RefreshCw } from "lucide-react";

import { RuntimeRetroReportView } from "@/components/ctf/runtime-retro-report-view";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { evidenceStateLabel, isStaleRetroRequest, type RuntimeRetroSummary } from "@/lib/runtime-retro";
import { listRuntimeRetros } from "@/lib/runtime-retro-api";

export default function RuntimeRetrosPage() {
  // 静态导出下用 ?id= 选择报告；useSearchParams 需要 Suspense 边界。
  return (
    <React.Suspense fallback={null}>
      <RuntimeRetrosContent />
    </React.Suspense>
  );
}

function RuntimeRetrosContent() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const selectedId = searchParams.get("id") ?? "";
  const [reports, setReports] = React.useState<RuntimeRetroSummary[]>([]);
  const [loading, setLoading] = React.useState(false);
  const [error, setError] = React.useState("");
  const seqRef = React.useRef(0);

  const load = React.useCallback(async () => {
    const seq = ++seqRef.current;
    setLoading(true);
    setError("");
    try {
      const response = await listRuntimeRetros();
      if (isStaleRetroRequest(seq, seqRef.current)) return;
      setReports(response.reports);
    } catch (cause) {
      if (isStaleRetroRequest(seq, seqRef.current)) return;
      setError(cause instanceof Error ? cause.message : "读取复盘报告列表失败");
    } finally {
      if (!isStaleRetroRequest(seq, seqRef.current)) setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  const selectReport = React.useCallback(
    (reportId: string) => {
      const params = new URLSearchParams(searchParams.toString());
      if (reportId) params.set("id", reportId);
      else params.delete("id");
      const query = params.toString();
      router.replace(query ? `/system/runtime-retros?${query}` : "/system/runtime-retros", { scroll: false });
    },
    [router, searchParams],
  );

  // 自动选中最新的报告；切换任务/刷新时如果原报告已不在列表也回落到最新。
  React.useEffect(() => {
    if (reports.length === 0) return;
    if (selectedId && reports.some((report) => String(report.id) === selectedId)) return;
    selectReport(String(reports[0].id));
  }, [reports, selectedId, selectReport]);

  return (
    <div className="flex flex-1 flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 font-semibold text-xl tracking-tight">
            <History className="size-5" /> 复盘中心
          </h1>
          <p className="text-muted-foreground text-sm">
            查看已冻结的任务复盘快照，人工记录建议的采纳与验证状态。这里不会创建或恢复任务，也不会执行建议。
          </p>
        </div>
        <Button variant="outline" onClick={() => void load()} disabled={loading}>
          {loading ? <Loader2 className="size-4 animate-spin" /> : <RefreshCw className="size-4" />} 刷新
        </Button>
      </div>

      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 p-3 text-destructive text-sm">
          {error}
          <Button size="sm" variant="outline" className="ml-2 h-6 px-2 text-xs" onClick={() => void load()}>
            重试
          </Button>
        </div>
      ) : null}

      <div className="flex min-h-0 flex-1 flex-col gap-4 lg:flex-row">
        <div className="flex w-full shrink-0 flex-col gap-2 lg:w-72">
          <div className="text-muted-foreground text-xs">
            报告 {reports.length} 条{loading ? " · 刷新中" : ""}
          </div>
          {reports.length === 0 && !loading ? (
            <Empty>
              <EmptyHeader>
                <EmptyTitle>还没有复盘报告</EmptyTitle>
                <EmptyDescription>在题库勾选已暂停或已结束的题目，或从任务详情总览发起复盘。</EmptyDescription>
              </EmptyHeader>
            </Empty>
          ) : (
            <div className="flex flex-col gap-1.5 overflow-y-auto">
              {reports.map((report) => {
                const active = String(report.id) === selectedId;
                return (
                  <button
                    key={report.id}
                    type="button"
                    onClick={() => selectReport(String(report.id))}
                    className={
                      active
                        ? "flex flex-col gap-1 rounded-md border border-primary/40 bg-primary/5 px-3 py-2 text-left text-xs"
                        : "flex flex-col gap-1 rounded-md border px-3 py-2 text-left text-xs transition-colors hover:bg-muted/40"
                    }
                  >
                    <span className="flex items-center justify-between gap-2">
                      <span className="font-medium">报告 #{report.id}</span>
                      <Badge
                        variant={report.evidence_state === "insufficient" ? "destructive" : "secondary"}
                        className="text-[10px]"
                      >
                        {evidenceStateLabel(report.evidence_state)}
                      </Badge>
                    </span>
                    <span className="text-muted-foreground">
                      任务 #{report.task_id} ·{" "}
                      {report.created_at ? new Date(report.created_at).toLocaleString() : "时间未知"}
                    </span>
                  </button>
                );
              })}
            </div>
          )}
        </div>

        <div className="min-h-0 min-w-0 flex-1">
          <RuntimeRetroReportView key={selectedId || "no-report"} reportId={selectedId || null} />
        </div>
      </div>
    </div>
  );
}
