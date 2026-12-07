"use client";

import * as React from "react";

import { ArrowRight, Loader2 } from "lucide-react";
import { toast } from "sonner";

import {
  evaluationStatusClass,
  evaluationStatusText,
  formatFailureReasons,
  formatTokens,
  formatWallMS,
} from "@/components/ctf/evaluation-metrics";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api, type EvaluationCompareResult, type EvaluationCompareRow, type EvaluationCompareSide } from "@/lib/api";

// 批次对比（benchmark harness §1.2）：选两个批次 → 逐题并排 + delta 着色。
// delta = cand − base；耗时与 token 减少为改善（绿），增加为退化（红）。

const IMPROVED = "text-emerald-600 dark:text-emerald-400";
const REGRESSED = "text-destructive";
const NEUTRAL = "text-muted-foreground";

function deltaColor(value: number | null, lowerIsBetter: boolean): string {
  if (value === null || value === 0) return NEUTRAL;
  const improved = lowerIsBetter ? value < 0 : value > 0;
  return improved ? IMPROVED : REGRESSED;
}

function signedWall(ms: number | null): string {
  if (ms === null) return "—（不可比）";
  if (ms === 0) return "0ms";
  return `${ms > 0 ? "+" : "-"}${formatWallMS(Math.abs(ms))}`;
}

function signedTokens(n: number | null): string {
  if (n === null) return "—（不可比）";
  if (n === 0) return "0";
  return `${n > 0 ? "+" : "-"}${formatTokens(Math.abs(n))}`;
}

function tokenText(value: number | null): string {
  return value === null ? "—" : formatTokens(value);
}

function SideCell({ side }: { side: EvaluationCompareSide }) {
  if (side.missing) return <span className="text-muted-foreground text-xs">—（该批次无此题）</span>;
  return (
    <div className="flex flex-col gap-0.5">
      <div className="flex items-center gap-1.5">
        <Badge variant="outline" className={evaluationStatusClass(side.status)}>
          {evaluationStatusText(side.status)}
        </Badge>
        <span className="text-muted-foreground text-xs">尝试 {side.attempts}</span>
      </div>
      <span className="text-muted-foreground text-xs tabular-nums">
        {formatWallMS(side.wall_ms)} · in {tokenText(side.input_tokens)} / out {tokenText(side.output_tokens)}
      </span>
      {Object.keys(side.failure_reasons ?? {}).length > 0 ? (
        <span className="text-muted-foreground text-xs">失败：{formatFailureReasons(side.failure_reasons)}</span>
      ) : null}
    </div>
  );
}

// 逐题变化：先标通过状态的变化（转绿/转红），再列耗时与 token 的数值 delta。
// 任一侧缺题时两侧状态不可比：不给通过/失败标签，只写「不可比」。
function DeltaCell({ row }: { row: EvaluationCompareRow }) {
  let flip: React.ReactNode = null;
  if (row.base.missing || row.cand.missing) {
    flip = <span className={NEUTRAL}>—（不可比：一侧无此题）</span>;
  } else if (row.delta.passed) {
    flip = <span className={IMPROVED}>转绿 · 本次解出</span>;
  } else if (row.base.status === "passed" && row.cand.status !== "passed") {
    flip = <span className={REGRESSED}>转红 · 本次未解出</span>;
  }
  return (
    <div className="flex flex-col gap-0.5 text-xs tabular-nums">
      {flip}
      <span className={deltaColor(row.delta.wall_ms, true)}>Δ耗时 {signedWall(row.delta.wall_ms)}</span>
      <span className={deltaColor(row.delta.input_tokens, true)}>Δin {signedTokens(row.delta.input_tokens)}</span>
      <span className={deltaColor(row.delta.output_tokens, true)}>Δout {signedTokens(row.delta.output_tokens)}</span>
    </div>
  );
}

export function EvaluationCompare({ batches }: { batches: { id: number; title: string }[] }) {
  const [baseId, setBaseId] = React.useState("");
  const [candId, setCandId] = React.useState("");
  const [result, setResult] = React.useState<EvaluationCompareResult | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [error, setError] = React.useState("");

  const sameBatch = baseId !== "" && baseId === candId;

  React.useEffect(() => {
    if (baseId === "" || candId === "" || sameBatch) {
      setResult(null);
      setError("");
      return;
    }
    let alive = true;
    setLoading(true);
    // 选择一变化就先撤掉旧对比：在途结果作废，避免旧表挂在新选择下面。
    setResult(null);
    setError("");
    api
      .evaluationCompare(Number(baseId), Number(candId))
      .then((res) => {
        if (!alive) return;
        setResult(res);
        setError("");
      })
      .catch((e) => {
        if (!alive) return;
        const message = e instanceof Error ? e.message : "读取对比失败";
        setResult(null);
        setError(message);
        toast.error(message);
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [baseId, candId, sameBatch]);

  const totals = result?.totals ?? null;

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">批次对比</CardTitle>
        <CardDescription>
          选两个批次并排对账；以基准批次为参照，delta = 对比 − 基准，耗时与 token 减少记为改善（绿色）。
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3 text-sm">
        {batches.length < 2 ? (
          <p className="text-muted-foreground text-xs">至少需要两个批次才能对比，先创建并跑完另一组批次。</p>
        ) : null}

        <div className="flex flex-wrap items-end gap-2">
          <div className="grid gap-1.5">
            <span className="text-muted-foreground text-xs">基准批次</span>
            <Select value={baseId} onValueChange={setBaseId}>
              <SelectTrigger className="w-64">
                <SelectValue placeholder="选择基准批次" />
              </SelectTrigger>
              <SelectContent>
                {batches.map((b) => (
                  <SelectItem key={b.id} value={String(b.id)}>
                    #{b.id} {b.title || "未命名批次"}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <ArrowRight className="mb-2 size-4 text-muted-foreground" />
          <div className="grid gap-1.5">
            <span className="text-muted-foreground text-xs">对比批次</span>
            <Select value={candId} onValueChange={setCandId}>
              <SelectTrigger className="w-64">
                <SelectValue placeholder="选择对比批次" />
              </SelectTrigger>
              <SelectContent>
                {batches.map((b) => (
                  <SelectItem key={b.id} value={String(b.id)}>
                    #{b.id} {b.title || "未命名批次"}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
        </div>

        {sameBatch ? <p className="text-destructive text-xs">请选择两个不同批次。</p> : null}
        {error ? <p className="text-destructive text-xs">{error}</p> : null}
        {loading ? (
          <p className="flex items-center text-muted-foreground text-xs">
            <Loader2 className="mr-2 size-3.5 animate-spin" />
            读取对比…
          </p>
        ) : null}
        {!loading && !result && !error && !sameBatch ? (
          <p className="text-muted-foreground text-xs">选择两个批次后显示逐题对比。</p>
        ) : null}

        {result && totals ? (
          <>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>指标</TableHead>
                  <TableHead>基准 #{result.base.batch_id}</TableHead>
                  <TableHead>对比 #{result.cand.batch_id}</TableHead>
                  <TableHead>delta</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                <TableRow>
                  <TableCell className="text-xs">题数</TableCell>
                  <TableCell className="tabular-nums text-xs">{result.base.items}</TableCell>
                  <TableCell className="tabular-nums text-xs">{result.cand.items}</TableCell>
                  <TableCell className="text-muted-foreground tabular-nums text-xs">{totals.items}</TableCell>
                </TableRow>
                <TableRow>
                  <TableCell className="text-xs">解出</TableCell>
                  <TableCell className="tabular-nums text-xs">{result.base.passed}</TableCell>
                  <TableCell className="tabular-nums text-xs">{result.cand.passed}</TableCell>
                  <TableCell className={`tabular-nums text-xs ${deltaColor(totals.passed, false)}`}>
                    {totals.passed > 0 ? `+${totals.passed}` : totals.passed}
                  </TableCell>
                </TableRow>
                <TableRow>
                  <TableCell className="text-xs">总耗时</TableCell>
                  <TableCell className="tabular-nums text-xs">{formatWallMS(result.base.wall_ms)}</TableCell>
                  <TableCell className="tabular-nums text-xs">{formatWallMS(result.cand.wall_ms)}</TableCell>
                  <TableCell className={`tabular-nums text-xs ${deltaColor(totals.wall_ms, true)}`}>
                    {signedWall(totals.wall_ms)}
                  </TableCell>
                </TableRow>
                <TableRow>
                  <TableCell className="text-xs">输入 token</TableCell>
                  <TableCell className="tabular-nums text-xs">
                    {result.base.input_tokens === null
                      ? "—（direct_cli 无账本）"
                      : formatTokens(result.base.input_tokens)}
                  </TableCell>
                  <TableCell className="tabular-nums text-xs">
                    {result.cand.input_tokens === null
                      ? "—（direct_cli 无账本）"
                      : formatTokens(result.cand.input_tokens)}
                  </TableCell>
                  <TableCell className={`tabular-nums text-xs ${deltaColor(totals.input_tokens, true)}`}>
                    {signedTokens(totals.input_tokens)}
                  </TableCell>
                </TableRow>
                <TableRow>
                  <TableCell className="text-xs">输出 token</TableCell>
                  <TableCell className="tabular-nums text-xs">
                    {result.base.output_tokens === null
                      ? "—（direct_cli 无账本）"
                      : formatTokens(result.base.output_tokens)}
                  </TableCell>
                  <TableCell className="tabular-nums text-xs">
                    {result.cand.output_tokens === null
                      ? "—（direct_cli 无账本）"
                      : formatTokens(result.cand.output_tokens)}
                  </TableCell>
                  <TableCell className={`tabular-nums text-xs ${deltaColor(totals.output_tokens, true)}`}>
                    {signedTokens(totals.output_tokens)}
                  </TableCell>
                </TableRow>
              </TableBody>
            </Table>

            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>题目</TableHead>
                  <TableHead>基准</TableHead>
                  <TableHead>对比</TableHead>
                  <TableHead>变化</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {result.rows.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={4} className="text-muted-foreground text-xs">
                      两个批次都没有题项。
                    </TableCell>
                  </TableRow>
                ) : null}
                {result.rows.map((row) => (
                  <TableRow key={row.key}>
                    <TableCell className="max-w-56 truncate text-xs">
                      {row.name || "未命名题项"}
                      {row.source_task_id !== null ? (
                        <span className="text-muted-foreground ml-1">#{row.source_task_id}</span>
                      ) : null}
                    </TableCell>
                    <TableCell className="whitespace-normal">
                      <SideCell side={row.base} />
                    </TableCell>
                    <TableCell className="whitespace-normal">
                      <SideCell side={row.cand} />
                    </TableCell>
                    <TableCell className="whitespace-normal">
                      <DeltaCell row={row} />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </>
        ) : null}
      </CardContent>
    </Card>
  );
}
