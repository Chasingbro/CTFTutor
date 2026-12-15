"use client";

import * as React from "react";

import { Button } from "@/components/ui/button";
import { http } from "@/lib/api";
import { lengthDistribution, qualityCheck, qualityRows, roundIntervals } from "@/lib/quality-report.mjs";
import { assessLifecycle, buildRuntimeQuality, outcomeOf } from "@/lib/runtime-quality.mjs";

type Row = { seq: string; kind: "result" | "round" | "thinking"; ts: string; is_error: boolean | null; chars?: number };
type WindowData = {
  report_id: string;
  task_id: string;
  as_of: string;
  status: string;
  paused: boolean;
  queued: boolean;
  first_run_at: string | null;
  completed_at: string | null;
  truncated: boolean;
  events: Row[];
};
const filters = { all: "全部", error: "错误", canceled: "取消", unknown: "未知", non_error: "非错误" };
const formatter = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai",
  dateStyle: "short",
  timeStyle: "medium",
});
function clock(ts: string | null | undefined) {
  return ts && Number.isFinite(Date.parse(ts)) ? formatter.format(new Date(ts)) : "—";
}

function summarize(data: WindowData) {
  // The original role stream has no trustworthy attempt/session IDs. Use one
  // task-role scope and never label this sequence as a model call.
  const events = data.events.map((e) => ({ ...e, seq: Number(e.seq), task_id: data.task_id, session_id: "plan" }));
  const lifecycle = assessLifecycle({
    ...data,
    requires_start: data.first_run_at ? true : null,
    requires_end: data.completed_at ? true : null,
    has_run: !!data.first_run_at,
    history_complete:
      !!data.first_run_at && !!data.completed_at && ["done", "failed", "completed", "canceled"].includes(data.status),
  });
  const quality = buildRuntimeQuality(events, {
    scope: "task",
    coverage: data.truncated ? "partial" : "unknown",
    lifecycle: lifecycle.state,
  });
  const distribution = lengthDistribution(events.filter((e) => e.kind === "thinking").map((e) => e.chars));
  return {
    quality,
    distribution,
    intervals: roundIntervals(events),
    timeline: events.filter((e) => e.kind === "result"),
  };
}

function Timeline({ data }: { data: WindowData }) {
  const [filter, setFilter] = React.useState<keyof typeof filters>("all");
  const [limit, setLimit] = React.useState(50);
  const { quality, distribution: d, timeline, intervals } = React.useMemo(() => summarize(data), [data]);
  const visible = timeline.filter((e) => filter === "all" || outcomeOf(e) === filter);
  const projection = qualityCheck(quality).quality;
  if (!projection) return <p role="alert">记录冲突，无法可靠汇总。</p>;
  const streaks = new Map<number, number>();
  for (const s of quality.error_streaks) if (s.count > 1) streaks.set(s.start_seq, s.count);

  const blocks: (typeof timeline)[] = [];
  for (let i = 0; i < Math.min(limit, visible.length); ) {
    const count = filter === "all" ? (streaks.get(visible[i].seq) ?? 1) : 1;
    blocks.push(visible.slice(i, i + count));
    i += count;
  }
  const showRow = (e: (typeof timeline)[number]) => (
    <div key={e.seq} className="flex flex-wrap gap-2 border-b py-1 tabular-nums">
      <span>#{e.seq}</span>
      <time dateTime={e.ts}>{clock(e.ts)}</time>
      <strong>{filters[outcomeOf(e) as keyof typeof filters]}</strong>
    </div>
  );
  const shown = blocks.reduce((n, b) => n + b.length, 0);
  const stats = lengthDistribution(intervals);
  function download() {
    const blob = new Blob([JSON.stringify({ runtime_quality: projection }, null, 2)], { type: "application/json" });
    const link = document.createElement("a");
    link.href = URL.createObjectURL(blob);
    link.download = "task-quality.json";
    link.click();
    setTimeout(() => URL.revokeObjectURL(link.href), 1000);
  }
  return (
    <div className="mt-3 space-y-3">
      <p>
        截至 {clock(data.as_of)}（上海） · Planner 角色记录 ·{" "}
        {data.truncated ? "仅最近 4096 条相关记录" : "现存记录，历史完整性未知"}
      </p>
      <p>
        当前任务状态 {data.status} · {data.paused ? "已暂停" : "未暂停"} · {data.queued ? "排队中" : "未排队"} ·
        首次运行 {clock(data.first_run_at)} · 完成 {clock(data.completed_at)}
      </p>
      <p>
        窗口首末相关活动 {clock(data.events[0]?.ts)} 至 {clock(data.events.at(-1)?.ts)}
      </p>
      <dl className="grid gap-2 rounded-md bg-muted/50 p-3 sm:grid-cols-3">
        {qualityRows(projection).map(([label, value]) => (
          <div key={label}>
            <dt className="text-muted-foreground">{label}</dt>
            <dd className="font-medium tabular-nums">{value}</dd>
          </div>
        ))}
      </dl>
      <p>
        记录长度（字符，离散分位）· 有效 {d.n} · 缺失 {d.missing} · P10 {d.p10 ?? "—"} · P50 {d.p50 ?? "—"} · P90{" "}
        {d.p90 ?? "—"} · 最大 {d.max ?? "—"}
      </p>
      <p className="text-muted-foreground">
        轮次标记至错误结果的相邻间隔共 {intervals.length} 条，约 180 秒的有{" "}
        {intervals.filter((ms) => Math.round(ms / 1000) === 180).length} 条。P50 {stats.p50 ?? "—"} ms，P90{" "}
        {stats.p90 ?? "—"} ms。间隔无法证明请求超时。没有取消或原因标记时仅按原始错误标记统计。非错误不代表任务成功。
      </p>
      <div className="flex flex-wrap gap-1">
        {(Object.keys(filters) as (keyof typeof filters)[]).map((key) => (
          <Button
            type="button"
            key={key}
            size="sm"
            aria-pressed={filter === key}
            variant={filter === key ? "secondary" : "ghost"}
            onClick={() => {
              setFilter(key);
              setLimit(50);
            }}
          >
            {filters[key]}
          </Button>
        ))}
      </div>
      <Button type="button" size="sm" variant="outline" onClick={download}>
        导出任务统计
      </Button>
      <p>结果事件 {visible.length} 条</p>
      <ol className="max-h-72 space-y-1 overflow-auto">
        {blocks.map((block) => (
          <li key={block[0].seq}>
            {block.length === 1 ? (
              showRow(block[0])
            ) : (
              <details>
                <summary className="cursor-pointer">
                  连续 {block.length} 条错误 · #{block[0].seq} 至 #{block.at(-1)?.seq}
                </summary>
                {block.map(showRow)}
              </details>
            )}
          </li>
        ))}
      </ol>
      {visible.length > shown && (
        <Button type="button" size="sm" variant="outline" onClick={() => setLimit(shown + 50)}>
          显示更多
        </Button>
      )}
    </div>
  );
}

export function RetroQuality({ reportId, taskId }: { reportId: string; taskId: string }) {
  const [open, setOpen] = React.useState(false);
  const [data, setData] = React.useState<WindowData | null>(null);
  const [failed, setFailed] = React.useState(false);
  const [request, setRequest] = React.useState({ reportId });
  React.useEffect(() => {
    if (!open || request.reportId !== reportId) return;
    const controller = new AbortController();
    setData(null);
    setFailed(false);
    void http<WindowData>(`/runtime-retros/${encodeURIComponent(reportId)}/quality`, {
      signal: controller.signal,
      cache: "no-store",
    })
      .then((value) => {
        if (controller.signal.aborted) return;
        if (
          value.report_id !== reportId ||
          value.task_id !== taskId ||
          value.events.some((e) => !Number.isSafeInteger(Number(e.seq)))
        )
          throw Error();
        setData(value);
      })
      .catch(() => {
        if (!controller.signal.aborted) setFailed(true);
      });
    return () => controller.abort();
  }, [open, reportId, taskId, request]);
  return (
    <details
      className="min-w-0 rounded-md border p-3"
      onToggle={(e) => {
        setOpen(e.currentTarget.open);
        if (e.currentTarget.open) setRequest({ reportId });
        if (!e.currentTarget.open) setData(null);
      }}
    >
      <summary className="cursor-pointer font-medium">运行质量 · 只读活动统计</summary>
      {open &&
        (failed ? (
          <div role="alert">
            无法读取统计或没有权限。
            <Button variant="ghost" size="sm" onClick={() => setRequest({ reportId })}>
              重新读取
            </Button>
          </div>
        ) : data && data.report_id === reportId && data.task_id === taskId ? (
          <Timeline data={data} />
        ) : (
          <p role="status">正在读取统计…</p>
        ))}
    </details>
  );
}
