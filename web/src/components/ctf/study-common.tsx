"use client";

import * as React from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { http } from "@/lib/api";

export type Timing = { records: number; measured: number; known_ms: number | null };
export type Detail = Timing & {
  position: number;
  code: string;
  category: string;
  solved: boolean;
  final: boolean;
  partial: boolean;
  running: boolean;
  included: boolean;
};
export function duration(ms: number | null) {
  if (ms == null) return "—";
  if (ms < 1000) return ms + " 毫秒";
  const s = Math.floor(ms / 1000);
  return [
    s >= 3600 ? Math.floor(s / 3600) + "时" : "",
    s >= 60 ? Math.floor((s % 3600) / 60) + "分" : "",
    "" + (s % 60) + "秒",
  ].join("");
}
export function clock(ts: string | null) {
  return ts ? new Date(ts).toLocaleString("zh-CN", { timeZone: "Asia/Shanghai" }) : "—";
}
export function useStudyData<T>(path: string) {
  const [data, setData] = React.useState<{ path: string; value: T | null } | null>(null);
  const [attempt, setAttempt] = React.useState({ path });
  React.useEffect(() => {
    const ctrl = new AbortController();
    if (attempt.path !== path) {
      setAttempt({ path });
      return;
    }
    setData(null);
    void http<T>(path, { signal: ctrl.signal, cache: "no-store" })
      .then((value) => {
        if (!ctrl.signal.aborted) setData({ path, value });
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setData({ path, value: null });
      });
    return () => ctrl.abort();
  }, [path, attempt]);
  const reload = () => setAttempt({ path });
  const value = data?.path === path ? data.value : undefined;
  const notice =
    value === null ? (
      <div role="alert">
        没有访问权限或读取失败。
        <Button variant="ghost" size="sm" onClick={reload}>
          重试
        </Button>
      </div>
    ) : (
      <p role="status">正在读取…</p>
    );
  return { value, reload, notice };
}
export function resultText(row: Detail) {
  if (row.solved) return "已解决";
  if (row.final) return row.partial ? "部分解决 · 已结束" : "未解决";
  if (row.partial) return "部分解决";
  if (row.running) return "运行中";
  return row.records ? "待判定" : "未见运行";
}

function sampleText(row: Detail) {
  if (row.included) return "已计入";
  if (!row.solved) return "未解决";
  if (row.running) return "运行未结束";
  if (!row.records) return "无关联记录";
  return row.measured ? "计时不全" : "无有效计时";
}

export function StudyDetails({ rows, labels }: { rows: Detail[]; labels?: Map<number, string> }) {
  const [query, setQuery] = React.useState("");
  const [filter, setFilter] = React.useState("all");
  const [longest, setLongest] = React.useState(false);
  const needle = query.trim().toLowerCase();
  const visible = rows.filter((r) => {
    if (filter === "included" && !r.included) return false;
    if (filter === "missing" && (!r.solved || r.included)) return false;
    if (filter === "pending" && r.final) return false;
    return !needle || [r.code, r.category, "#" + r.position].some((v) => v.toLowerCase().includes(needle));
  });
  if (longest) visible.sort((a, b) => (b.known_ms ?? -1) - (a.known_ms ?? -1));
  return (
    <section className="min-w-0 space-y-2">
      <div className="flex flex-wrap items-center gap-2">
        <h3 className="mr-auto font-medium">
          逐题明细{" "}
          <span className="text-muted-foreground text-xs tabular-nums">
            {visible.length} / {rows.length}
          </span>
        </h3>
        <Input
          aria-label="搜索题号或分类"
          className="h-8 w-full sm:w-44"
          placeholder="搜索题号或分类"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
        />
        <select
          aria-label="筛选统计样本"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          className="h-8 rounded-md border bg-background px-2 text-xs"
        >
          <option value="all">全部题目</option>
          <option value="included">已计入均值</option>
          <option value="missing">已解决 · 未计时</option>
          <option value="pending">待判定</option>
        </select>
        <Button size="sm" variant="outline" aria-pressed={longest} onClick={() => setLongest(!longest)}>
          {longest ? "耗时从长到短" : "题单顺序"}
        </Button>
      </div>
      <div className="max-h-[28rem] overflow-auto rounded-md border">
        <Table className="text-xs tabular-nums">
          <TableHeader className="bg-muted">
            <TableRow>
              <TableHead>题号 / 分类</TableHead>
              <TableHead>进度</TableHead>
              <TableHead className="text-right">已计时 / 记录</TableHead>
              <TableHead className="text-right">已知累计耗时</TableHead>
              <TableHead>均值样本</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {visible.map((r) => (
              <TableRow key={r.position}>
                <TableCell>
                  <span className="font-medium">{r.code || "#" + r.position}</span>
                  <div className="text-muted-foreground">{r.category}</div>
                </TableCell>
                <TableCell>
                  {resultText(r)}
                  {labels?.get(r.position) && <div className="text-muted-foreground">{labels.get(r.position)}</div>}
                </TableCell>
                <TableCell className="text-right">
                  {r.measured} / {r.records}
                </TableCell>
                <TableCell className="text-right font-medium">
                  {r.known_ms != null && r.measured < r.records ? "至少 " : ""}
                  {duration(r.known_ms)}
                </TableCell>
                <TableCell
                  className={
                    r.included
                      ? "text-emerald-700 dark:text-emerald-400"
                      : r.solved
                        ? "text-amber-700 dark:text-amber-400"
                        : "text-muted-foreground"
                  }
                >
                  {sampleText(r)}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
        {!visible.length && <p className="p-4 text-center text-muted-foreground">没有符合条件的题目</p>}
      </div>
      <p className="text-muted-foreground text-xs">
        每题累加所有关联 Worker
        的运行区间，并行分别计时。仅已解决且关联记录全部有计时的题目计入均值和中位数。筛选只影响明细，导出保留全部题目。
      </p>
    </section>
  );
}
