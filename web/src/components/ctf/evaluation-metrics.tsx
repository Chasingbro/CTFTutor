"use client";

import * as React from "react";

import { Loader2, RefreshCw } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api, type EvaluationMetrics } from "@/lib/api";

// 评测指标卡（benchmark harness §1.2）：合计 + 逐题表。token 只认账本，
// direct_cli 批次没有账本，null 必须显示为「无账本」而不是 0。

const STATUS_TEXT: Record<string, string> = {
  pending: "待启动",
  running: "运行中",
  completed: "已完成",
  canceled: "已取消",
  interrupted: "已中断",
  blocked: "已阻塞",
  passed: "已解出",
  failed: "未解出",
  error: "执行错误",
  timeout: "超时",
};

export function evaluationStatusText(status: string): string {
  return STATUS_TEXT[status] ?? status;
}

// 状态着色：解出为绿、失败类为红，其余保持中性 outline。
export function evaluationStatusClass(status: string): string {
  if (status === "passed") return "border-emerald-500/40 text-emerald-600 dark:text-emerald-400";
  if (status === "failed" || status === "timeout" || status === "error") {
    return "border-destructive/40 text-destructive";
  }
  return "";
}

export function formatWallMS(ms: number): string {
  if (ms < 1000) return `${ms}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  return `${(ms / 60_000).toFixed(1)}min`;
}

// token 千分位分组；不用 toLocaleString，避免构建机与浏览器 locale 不同造成水合不一致。
export function formatTokens(n: number): string {
  return String(n).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
}

export function formatFailureReasons(reasons: Record<string, number> | null | undefined): string {
  const entries = Object.entries(reasons ?? {});
  if (entries.length === 0) return "—";
  return entries.map(([reason, count]) => `${reason}×${count}`).join(" · ");
}

function tokenText(value: number | null): string {
  return value === null ? "—" : formatTokens(value);
}

function TotalsBox({ label, value, muted }: { label: string; value: string; muted?: boolean }) {
  return (
    <div className="rounded-md border px-3 py-2">
      <div className="text-muted-foreground text-xs">{label}</div>
      <div className={muted ? "mt-0.5 text-muted-foreground text-xs" : "mt-0.5 font-semibold text-lg tabular-nums"}>
        {value}
      </div>
    </div>
  );
}

export function EvaluationMetricsCard({ batchId }: { batchId: number }) {
  const [metrics, setMetrics] = React.useState<EvaluationMetrics | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [error, setError] = React.useState("");
  const requestSeq = React.useRef(0);

  const load = React.useCallback(async () => {
    const seq = ++requestSeq.current;
    setLoading(true);
    try {
      const res = await api.evaluationMetrics(batchId);
      if (seq !== requestSeq.current) return;
      setMetrics(res);
      setError("");
    } catch (e) {
      if (seq !== requestSeq.current) return;
      const message = e instanceof Error ? e.message : "读取指标失败";
      setMetrics(null);
      setError(message);
      toast.error(message);
    } finally {
      if (seq === requestSeq.current) setLoading(false);
    }
  }, [batchId]);

  React.useEffect(() => {
    void load();
    // 卸载或切换到别的批次时作废在途请求，慢响应不再写入指标卡。
    return () => {
      requestSeq.current += 1;
    };
  }, [load]);

  // 数据跟着批次走：批次已切换时旧指标一律不算数，等新批次结果。
  const view = metrics !== null && metrics.batch_id === batchId ? metrics : null;
  const ledger = view?.token_status === "ledger";
  const calls = view?.calls;
  const usageLabel = view?.runtime_kind === "arena" ? "平台侧用量未回传"
    : !ledger ? "无本地账本"
    : !calls ? "账本覆盖未知"
    : calls.total === 0 ? "暂无调用记录"
    : `有用量记录 ${calls.measured} / ${calls.total}`;
  const missingUsage = !ledger || calls?.measured === 0;

  return (
    <Card>
      <CardHeader>
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div>
            <CardTitle className="text-base">指标</CardTitle>
            <CardDescription>
              累计题时包含并发重叠时间。Token 仅统计已结算用量，缺失显示「—」。
            </CardDescription>
          </div>
          <Button size="sm" variant="outline" disabled={loading} onClick={() => void load()}>
            {loading ? <Loader2 className="size-4 animate-spin" /> : <RefreshCw className="size-4" />} 刷新指标
          </Button>
        </div>
      </CardHeader>
      <CardContent className="flex flex-col gap-3 text-sm">
        {error ? <p className="text-destructive text-xs">{error}</p> : null}
        {loading && !view ? (
          <p className="flex items-center text-muted-foreground text-xs">
            <Loader2 className="mr-2 size-3.5 animate-spin" />
            加载指标…
          </p>
        ) : null}
        {!loading && !view && !error ? <p className="text-muted-foreground text-xs">还没有指标数据。</p> : null}

        {view ? (
          <>
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <Badge variant="outline">策略 {view.strategy || "未声明"}</Badge>
              <Badge variant={ledger ? "secondary" : "outline"}>{usageLabel}</Badge>
              <span className="text-muted-foreground">
                题项 {view.totals.items} · 解出 {view.totals.passed}
              </span>
            </div>

            <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-6">
              <TotalsBox label="题项" value={String(view.totals.items)} />
              <TotalsBox label="解出" value={String(view.totals.passed)} />
              <TotalsBox label="实际用时" value={view.elapsed_ms == null ? "—" : formatWallMS(view.elapsed_ms)} />
              <TotalsBox label="累计题时" value={formatWallMS(view.totals.wall_ms)} />
              <TotalsBox
                label="输入 token"
                value={
                  missingUsage || view.totals.input_tokens === null ? "—" : formatTokens(view.totals.input_tokens)
                }
                muted={missingUsage || view.totals.input_tokens === null}
              />
              <TotalsBox
                label="输出 token"
                value={
                  missingUsage || view.totals.output_tokens === null
                    ? "—"
                    : formatTokens(view.totals.output_tokens)
                }
                muted={missingUsage || view.totals.output_tokens === null}
              />
            </div>

            {view.items.length === 0 ? (
              <p className="text-muted-foreground text-xs">本批次还没有题项。</p>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>题目</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead className="text-right">尝试</TableHead>
                    <TableHead className="text-right">耗时</TableHead>
                    <TableHead className="text-right">输入 token</TableHead>
                    <TableHead className="text-right">输出 token</TableHead>
                    <TableHead>失败原因</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {view.items.map((item) => (
                    <TableRow key={item.item_id}>
                      <TableCell className="max-w-64 truncate text-xs">
                        {item.name || "未命名题项"}
                        {item.source_task_id !== null ? (
                          <span className="text-muted-foreground ml-1">#{item.source_task_id}</span>
                        ) : null}
                      </TableCell>
                      <TableCell>
                        <Badge variant="outline" className={evaluationStatusClass(item.status)}>
                          {evaluationStatusText(item.status)}
                        </Badge>
                      </TableCell>
                      <TableCell className="text-right tabular-nums text-xs">{item.attempts}</TableCell>
                      <TableCell className="text-right tabular-nums text-xs">{formatWallMS(item.wall_ms)}</TableCell>
                      <TableCell className="text-right tabular-nums text-xs">{item.measured_calls === 0 ? "—" : tokenText(item.input_tokens)}</TableCell>
                      <TableCell className="text-right tabular-nums text-xs">{item.measured_calls === 0 ? "—" : tokenText(item.output_tokens)}</TableCell>
                      <TableCell className="text-muted-foreground max-w-64 truncate text-xs">
                        {formatFailureReasons(item.failure_reasons)}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </>
        ) : null}
      </CardContent>
    </Card>
  );
}
