"use client";

import * as React from "react";

import Link from "next/link";

import { ChevronDown, ChevronUp, Coins, Flame, Gauge, Layers, Sparkles } from "lucide-react";

import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type { api } from "@/lib/api";

export type CtfTokenOverviewData = Awaited<ReturnType<typeof api.ctfTokenOverview>>;

function fmtTok(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2)}B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
  if (n >= 10_000) return `${(n / 1_000).toFixed(1)}k`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(2)}k`;
  return String(Math.round(n));
}

interface TokenOverviewCardProps {
  data: CtfTokenOverviewData | null;
  loading?: boolean;
}

export function TokenOverviewCard({ data, loading }: TokenOverviewCardProps) {
  const [expanded, setExpanded] = React.useState(true);

  const totalTokens = data?.total_tokens ?? 0;
  const inputTokens = data?.total_input_tokens ?? 0;
  const outputTokens = data?.total_output_tokens ?? 0;
  const cacheReadTokens = data?.total_cache_read_tokens ?? 0;
  const uncachedInput = data?.uncached_input_tokens ?? 0;
  const cacheHitPct = data?.cache_hit_pct ?? 0;
  const todayTotal = data?.today_total_tokens ?? 0;
  const runningTokens = data?.running_tasks_tokens ?? 0;
  const avgPerTask = data?.avg_tokens_per_task ?? 0;
  const taskCount = data?.task_count_with_usage ?? 0;
  const runCount = data?.run_count ?? 0;
  const topTasks = data?.top_tasks ?? [];
  const daily = data?.daily ?? [];
  const maxDaily = Math.max(1, ...daily.map((d) => d.total_tokens));

  return (
    <div className="rounded-xl border bg-card">
      {/* 顶栏标题与展开开关 */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2.5">
        <div className="flex items-center gap-2">
          <Coins className="size-4 text-amber-500" />
          <span className="font-semibold text-sm">Token 消耗总仪表盘</span>
          <Badge variant="secondary" className="h-5 px-1.5 font-normal text-[11px]">
            {loading && !data ? "统计中…" : `${taskCount} 题 · ${runCount} 轮执行`}
          </Badge>
          {runningTokens > 0 ? (
            <Badge
              variant="outline"
              className="h-5 gap-1 border-sky-500/30 bg-sky-500/10 px-1.5 font-normal text-[11px] text-sky-700 dark:text-sky-300"
            >
              <span className="size-1.5 animate-pulse rounded-full bg-sky-500" />
              运行中占用 {fmtTok(runningTokens)}
            </Badge>
          ) : null}
        </div>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          className="h-7 gap-1 px-2 text-muted-foreground text-xs"
          onClick={() => setExpanded((v) => !v)}
        >
          {expanded ? (
            <>
              收起明细 <ChevronUp className="size-3.5" />
            </>
          ) : (
            <>
              展开 Top 耗能与 7 日趋势 <ChevronDown className="size-3.5" />
            </>
          )}
        </Button>
      </div>

      {/* 5 项核心指标 */}
      <div className="grid grid-cols-2 gap-3 p-4 lg:grid-cols-5">
        <div className="rounded-lg border bg-muted/20 px-3 py-2.5">
          <div className="flex items-center justify-between text-muted-foreground text-xs">
            <span>累计总消耗</span>
            <Flame className="size-3.5 text-amber-500/80" />
          </div>
          <div className="mt-1 font-semibold text-xl tabular-nums">{fmtTok(totalTokens)}</div>
          <div className="mt-1 flex items-center gap-2 text-[11px] text-muted-foreground tabular-nums">
            <span>入 {fmtTok(inputTokens)}</span>
            <span>·</span>
            <span>出 {fmtTok(outputTokens)}</span>
          </div>
        </div>

        <div className="rounded-lg border bg-muted/20 px-3 py-2.5">
          <div className="flex items-center justify-between text-muted-foreground text-xs">
            <span>Prompt 缓存命中</span>
            <Sparkles className="size-3.5 text-emerald-500" />
          </div>
          <div className="mt-1 flex items-baseline gap-1.5">
            <span className="font-semibold text-emerald-600 text-xl tabular-nums dark:text-emerald-400">
              {cacheHitPct.toFixed(1)}%
            </span>
            <span className="text-[11px] text-muted-foreground tabular-nums">({fmtTok(cacheReadTokens)})</span>
          </div>
          <div className="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-muted">
            <div
              className="h-full rounded-full bg-emerald-500 transition-all"
              style={{ width: `${Math.min(100, Math.max(0, cacheHitPct))}%` }}
            />
          </div>
        </div>

        <div className="rounded-lg border bg-muted/20 px-3 py-2.5">
          <div className="flex items-center justify-between text-muted-foreground text-xs">
            <span>有效新输入（未缓存）</span>
            <Layers className="size-3.5 text-indigo-500/80" />
          </div>
          <div className="mt-1 font-semibold text-xl tabular-nums">{fmtTok(uncachedInput)}</div>
          <div className="mt-1 text-[11px] text-muted-foreground tabular-nums">
            输出占比 {totalTokens > 0 ? ((outputTokens * 100) / totalTokens).toFixed(1) : "0.0"}%
          </div>
        </div>

        <div className="rounded-lg border bg-muted/20 px-3 py-2.5">
          <div className="flex items-center justify-between text-muted-foreground text-xs">
            <span>近 24 小时消耗</span>
            <Gauge className="size-3.5 text-sky-500" />
          </div>
          <div className="mt-1 font-semibold text-sky-600 text-xl tabular-nums dark:text-sky-400">
            {fmtTok(todayTotal)}
          </div>
          <div className="mt-1 flex items-center gap-2 text-[11px] text-muted-foreground tabular-nums">
            <span>入 {fmtTok(data?.today_input_tokens ?? 0)}</span>
            <span>·</span>
            <span>出 {fmtTok(data?.today_output_tokens ?? 0)}</span>
          </div>
        </div>

        <div className="col-span-2 rounded-lg border bg-muted/20 px-3 py-2.5 lg:col-span-1">
          <div className="text-muted-foreground text-xs">单题平均消耗</div>
          <div className="mt-1 font-semibold text-xl tabular-nums">{fmtTok(avgPerTask)}</div>
          <div className="mt-1 text-[11px] text-muted-foreground tabular-nums">
            有消耗题目 {taskCount} 道
          </div>
        </div>
      </div>

      {/* 展开区：Top-5 消耗排行 + 近 7 日趋势 */}
      {expanded && (topTasks.length > 0 || daily.length > 0) ? (
        <div className="grid grid-cols-1 gap-4 border-t px-4 py-3 lg:grid-cols-12">
          {/* Top-5 耗能任务 */}
          <div className="lg:col-span-7">
            <div className="mb-2 flex items-center justify-between">
              <span className="font-medium text-muted-foreground text-xs">消耗最高题目 Top {topTasks.length}</span>
              <span className="text-[11px] text-muted-foreground">点击题目直达详情</span>
            </div>
            {topTasks.length === 0 ? (
              <div className="py-4 text-center text-muted-foreground text-xs">暂无任务消耗记录</div>
            ) : (
              <div className="space-y-2">
                {topTasks.map((t, idx) => (
                  <Link
                    key={t.task_id}
                    href={`/ctf/challenges/detail?id=${t.task_id}`}
                    className="group block rounded-md border border-transparent bg-muted/25 px-2.5 py-1.5 transition-colors hover:border-border hover:bg-muted/50"
                  >
                    <div className="flex items-center justify-between gap-2 text-xs">
                      <div className="flex min-w-0 items-center gap-1.5">
                        <span className="inline-flex size-4 shrink-0 items-center justify-center rounded bg-muted font-mono text-[10px] text-muted-foreground">
                          {idx + 1}
                        </span>
                        <span className="truncate font-medium group-hover:text-primary">{t.name}</span>
                        {t.category_name ? (
                          <Badge variant="outline" className="h-4 px-1 text-[10px] font-normal">
                            {t.category_name}
                          </Badge>
                        ) : null}
                        <StatusBadge domain="task" value={t.status} />
                      </div>
                      <div className="flex shrink-0 items-center gap-2 font-mono text-[11px] tabular-nums">
                        <span className="font-semibold text-foreground">{fmtTok(t.total_tokens)}</span>
                        <span className="text-emerald-600 dark:text-emerald-400">缓{t.cache_hit_pct.toFixed(0)}%</span>
                        <span className="w-10 text-right text-muted-foreground">{t.share_pct.toFixed(1)}%</span>
                      </div>
                    </div>
                    <div className="mt-1 h-1 w-full overflow-hidden rounded-full bg-muted">
                      <div
                        className="h-full rounded-full bg-primary/70 transition-all"
                        style={{ width: `${Math.min(100, Math.max(2, t.share_pct))}%` }}
                      />
                    </div>
                  </Link>
                ))}
              </div>
            )}
          </div>

          {/* 近 7 日每日趋势 */}
          <div className="flex flex-col justify-between lg:col-span-5">
            <div className="mb-2 flex items-center justify-between">
              <span className="font-medium text-muted-foreground text-xs">近 7 日消耗趋势（UTC）</span>
              <span className="text-[11px] text-muted-foreground">
                峰值 {daily.length > 0 ? fmtTok(maxDaily) : "0"}
              </span>
            </div>
            {daily.length === 0 ? (
              <div className="flex flex-1 items-center justify-center rounded-lg border border-dashed py-6 text-muted-foreground text-xs">
                近 7 天暂无 Token 消耗
              </div>
            ) : (
              <div className="flex flex-1 items-end gap-2 rounded-lg border bg-muted/15 px-3 pt-4 pb-2.5">
                {daily.map((d) => {
                  const pct = Math.max(6, Math.round((d.total_tokens / maxDaily) * 100));
                  return (
                    <div
                      key={d.day}
                      className="flex flex-1 flex-col items-center gap-1"
                      title={`${d.day}：总计 ${fmtTok(d.total_tokens)}（入 ${fmtTok(d.input_tokens)} · 缓 ${fmtTok(d.cache_read_tokens)} · 出 ${fmtTok(d.output_tokens)}）`}
                    >
                      <span className="font-mono text-[10px] text-muted-foreground tabular-nums">
                        {fmtTok(d.total_tokens)}
                      </span>
                      <div className="flex h-20 w-full items-end justify-center">
                        <div
                          className="w-full max-w-8 rounded-t bg-primary/75 transition-all hover:bg-primary"
                          style={{ height: `${pct}%` }}
                        />
                      </div>
                      <span className="font-mono text-[10px] text-muted-foreground">{d.day}</span>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        </div>
      ) : null}
    </div>
  );
}
