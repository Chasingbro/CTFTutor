"use client";

import * as React from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { http } from "@/lib/api";
import { percent } from "@/lib/study-history.mjs";

import { clock, type Detail, duration, type Timing, useStudyData } from "./study-common";
import { FreezeSlot, TaskHistory } from "./study-history";
import { IssueList, MaterialContext } from "./study-issues";

type Counts = {
  running: number;
  no_run: number;
  awaiting: number;
  total: number;
  final: number;
  solved: number;
  partial: number;
  timed: number;
  average_ms: number | null;
  median_ms: number | null;
};
type Stats = {
  details: Detail[];
  total_timing: Timing;
  unassigned: Timing;
  invalid_items: number;
  start: string | null;
  snapshot: string | null;
  unmapped: number;
  current: Counts;
  categories: { category: string; current: Counts; history: Counts }[];
};
function rate(c: Counts) {
  return c.final ? ((c.solved * 100) / c.final).toFixed(1) + "%" : "—";
}
function counts({ running, no_run, awaiting, total, final, solved, partial, timed, average_ms, median_ms }: Counts) {
  return { running, no_run, awaiting, total, final, solved, partial, timed, average_ms, median_ms };
}
function timing({ records, measured, known_ms }: Timing) {
  return { records, measured, known_ms };
}
function download(data: Stats) {
  const summary = {
    start: data.start,
    snapshot: data.snapshot,
    unmapped: data.unmapped,
    total_timing: timing(data.total_timing),
    unassigned: timing(data.unassigned),
    invalid_items: data.invalid_items,
    details: data.details.map(({ position, code, category, solved, final, partial, running, included, ...record }) => ({
      position,
      code,
      category,
      solved,
      final,
      partial,
      running,
      included,
      ...timing(record),
    })),
    current: counts(data.current),
    categories: data.categories.map(({ category, current, history }) => ({
      category,
      current: counts(current),
      history: counts(history),
    })),
  };
  const url = URL.createObjectURL(
    new Blob([JSON.stringify({ version: 1, history_days: 90, unit: "worker_ms", ...summary }, null, 2)], {
      type: "application/json",
    }),
  );
  const a = document.createElement("a");
  a.href = url;
  a.download = "study-stats.json";
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
export function StudyStatsPanel({ taskId }: { taskId: string }) {
  const [freezeSlot, setFreezeSlot] = React.useState<HTMLDivElement | null>(null);
  const { value: data, reload, notice } = useStudyData<Stats>(`/tasks/${encodeURIComponent(taskId)}/study-stats`);
  if (!data) return notice;
  if (!data.details || !data.total_timing || !data.unassigned) {
    return (
      <p role="status">
        当前服务尚未提供逐题明细。
        <Button variant="ghost" onClick={reload}>
          重新读取
        </Button>
      </p>
    );
  }
  const c = data.current;
  const sampleMS = c.timed ? data.details.reduce((sum, r) => sum + (r.included ? (r.known_ms ?? 0) : 0), 0) : null;
  const all = data.total_timing;
  const unassigned = data.unassigned;
  const unknown = data.categories.find((g) => g.category === "未分类")?.current.total ?? 0;
  const coverage = c.solved ? `${c.timed}/${c.solved}（${((100 * c.timed) / c.solved).toFixed(1)}%）` : "暂无已解决题";
  const quality = !c.timed ? "暂无有效计时" : c.timed < c.solved || data.unmapped > 0 ? "部分计时" : "计时完整";
  return (
    <section className="min-w-0 space-y-4 rounded-lg border bg-card p-4 text-sm">
      <header className="flex flex-wrap items-center gap-2">
        <h2 className="font-medium">题目统计 · 实时题单</h2>
        <span className="mr-auto rounded-full bg-muted px-2 py-1 text-xs">{quality}</span>
        <Button variant="outline" size="sm" onClick={reload}>
          刷新
        </Button>
        <Button variant="outline" size="sm" disabled={!c.total} onClick={() => download(data)}>
          导出统计
        </Button>
      </header>
      <div ref={setFreezeSlot} />
      <dl className="grid grid-cols-2 gap-3 sm:grid-cols-3">
        {[
          ["全题单解决比例", percent(c.solved, c.total), `已解决 ${c.solved} / 全部 ${c.total}`],
          ["判定覆盖率", percent(c.final, c.total), `已判定 ${c.final} / 全部 ${c.total}`],
          ["已判定解决率", rate(c), `已解决 ${c.solved} / 已判定 ${c.final}`],
          ["平均累计耗时", duration(c.average_ms), `计时覆盖 ${coverage}`],
          ["中位累计耗时", duration(c.median_ms), "与平均值使用同一组题目"],
          ["待判定", String(c.total - c.final), `共 ${c.total} 题 · 部分解决 ${c.partial} 题`],
        ].map(([label, value, note]) => (
          <div key={label} className="rounded-md bg-muted/50 p-3">
            <dt className="text-muted-foreground text-xs">{label}</dt>
            <dd className="my-1 font-semibold text-lg tabular-nums">{value}</dd>
            <dd className="text-muted-foreground text-xs">{note}</dd>
          </div>
        ))}
      </dl>
      <div className="space-y-1 text-xs leading-relaxed">
        <p>
          均值样本累计 <strong>{duration(sampleMS)}</strong> · 共 {c.timed} 道已解决题
        </p>
        <p>
          Worker 已知累计 <strong>{duration(all.known_ms)}</strong> · 有效计时 {all.measured} / {all.records} 条
        </p>
        {unassigned.records > 0 && (
          <p className="rounded-md bg-amber-500/10 px-3 py-2 text-amber-800 dark:text-amber-300">
            未归属 {unassigned.records} 条 · 已知耗时 {duration(unassigned.known_ms)}（已计时 {unassigned.measured}{" "}
            条）。这部分没有唯一题号，已从逐题统计中分开。
          </p>
        )}
        {data.invalid_items > 0 && <p>另有 {data.invalid_items} 处题号缺失或重复，已排除。</p>}
        <p className="text-muted-foreground">
          待判定中，未见运行 {c.no_run} 题，运行中 {c.running} 题，缺少最终判定 {c.awaiting}{" "}
          题。部分解决为独立进度标记。
        </p>
      </div>
      <FreezeSlot.Provider value={freezeSlot}>
        <TaskHistory key={taskId} taskId={taskId} fallback={data.details} />
      </FreezeSlot.Provider>
      <section className="space-y-2">
        <h3 className="font-medium">
          分类对照 <span className="text-muted-foreground text-xs">本人历史 · 90 天</span>
        </h3>
        <div className="text-muted-foreground text-xs leading-relaxed">
          {unknown > 0 && <p>{unknown} 道题缺少分类，归入未分类，不做同类对照。</p>}
          <p>
            {data.start
              ? "以首次运行为界，历史按题保留最近判定，排除本次同题。"
              : "缺少首次运行时间，无法确定 90 天历史窗口。"}
          </p>
        </div>
        {!c.total ? (
          <p>暂无可识别的题单或单题记录。</p>
        ) : (
          <div className="divide-y rounded-md border">
            {data.categories.map(({ category, current, history }) => (
              <section key={category} className="p-3">
                <h3 className="mb-2 break-all font-semibold">{category}</h3>
                <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
                  {(category === "未分类" || !data.start ? [current] : [current, history]).map((row, i) => (
                    <div
                      key={i ? "history" : "current"}
                      className="col-span-2 grid grid-cols-2 gap-2 text-xs tabular-nums"
                    >
                      <p className="col-span-2 text-muted-foreground">
                        {i ? "本人历史 · 90 天" : "本次 · " + row.total + " 题"}
                      </p>
                      <div>
                        <p className="font-medium text-sm">
                          {rate(row)} · {row.solved}/{row.final}
                        </p>
                        解决 / 已判定
                      </div>
                      <div>
                        <p className="font-medium text-sm">{duration(row.average_ms)}</p>平均 · 计时 {row.timed}/
                        {row.solved}
                      </div>
                    </div>
                  ))}
                </div>
              </section>
            ))}
          </div>
        )}
      </section>
      <p className="text-muted-foreground text-xs">
        上海时间 · 任务开始 {clock(data.start)} · 题单快照 {clock(data.snapshot)}。
      </p>
    </section>
  );
}

type Material = {
  kind: string;
  title: string;
  body: string;
  existing?: string;
  revision: string;
  reviewed_at?: string;
};
export function SavedStudyMaterials({ reportId, task }: { reportId: string; task: string }) {
  const { value, notice } = useStudyData<Material[]>(`/runtime-retros/${reportId}/study-materials`);
  return (
    <MaterialContext.Provider value={value ?? []}>
      {!value
        ? notice
        : !!value.length && (
            <details className="min-w-0 rounded-md border p-3">
              <summary className="cursor-pointer font-medium">本次已保存的个人学习资料 · {value.length}</summary>
              {value.map((m) => (
                <article key={m.revision} className="mt-2 space-y-1 border-t pt-2 [overflow-wrap:anywhere]">
                  <h4>
                    {m.kind === "concept" ? "知识节点" : "Skill 摘要"} · {m.title}
                  </h4>
                  <p className="whitespace-pre-wrap">{m.body}</p>
                  <p className="text-muted-foreground text-xs">
                    本人审核 · {clock(m.reviewed_at ?? null)} · 版本 {m.revision.slice(0, 10)}
                  </p>
                </article>
              ))}
            </details>
          )}
      <IssueList task={task} report={reportId} />
    </MaterialContext.Provider>
  );
}

export function StudyReview({
  reportId,
  pid,
  disabled,
  onSaved,
}: {
  reportId: string;
  pid: string;
  disabled: boolean;
  onSaved: () => void;
}) {
  const [item, setItem] = React.useState<Material | null>(null);
  const [title, setTitle] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState(false);
  const [open, setOpen] = React.useState(false);
  const pending = React.useRef<AbortController | null>(null);
  React.useEffect(() => () => pending.current?.abort(), []);
  async function read(confirm = false) {
    if (busy || disabled) return;
    setBusy(true);
    setOpen(true);
    setError(false);
    const ctrl = new AbortController();
    pending.current = ctrl;
    try {
      const value = await http<Material>(`/runtime-retros/${reportId}/proposals/${pid}/study`, {
        method: "POST",
        signal: ctrl.signal,
        body: JSON.stringify({ title, confirm, revision: item?.revision ?? "" }),
      });
      if (ctrl.signal.aborted) return;
      if (confirm) {
        setOpen(false);
        onSaved();
        return;
      }
      setTitle(value.title);
      setItem(value);
    } catch {
      if (!ctrl.signal.aborted) {
        setItem(null);
        setError(true);
      }
    } finally {
      if (!ctrl.signal.aborted) setBusy(false);
    }
  }
  if (!open)
    return (
      <Button size="sm" variant="outline" disabled={disabled} onClick={() => void read()}>
        审核并存为个人资料
      </Button>
    );
  return (
    <div className="w-full space-y-2 rounded-md border p-3 text-xs [overflow-wrap:anywhere]">
      <p>仅保存为个人学习文本。不会发布、执行或修改原文件。</p>
      <Input
        aria-label="个人资料标题"
        value={title}
        disabled={busy}
        maxLength={160}
        onChange={(e) => {
          setTitle(e.target.value);
          setItem(null);
        }}
      />
      {error && <p role="alert">标题冲突、提案已变更或当前无法保存。请重新预览。</p>}
      {item && (
        <div className="grid gap-2 sm:grid-cols-2">
          <div className="rounded bg-muted p-2">
            <strong>{item.existing != null ? "重名 · 请修改标题" : "当前 · 无同名资料"}</strong>
            <p className="whitespace-pre-wrap">{item.existing}</p>
          </div>
          <div className="rounded bg-emerald-500/10 p-2">
            <strong>新增 · {item.kind === "skill" ? "Skill 学习摘要" : "概念节点"}</strong>
            <p className="whitespace-pre-wrap">{item.body}</p>
          </div>
        </div>
      )}
      <div className="flex flex-wrap gap-2">
        {item ? (
          <Button size="sm" disabled={busy || disabled || item.existing != null} onClick={() => void read(true)}>
            确认新增
          </Button>
        ) : (
          <Button size="sm" disabled={busy || disabled} onClick={() => void read()}>
            {busy ? "读取中…" : "重新预览"}
          </Button>
        )}
        <Button
          size="sm"
          variant="ghost"
          disabled={busy}
          onClick={() => {
            setOpen(false);
            setTitle("");
            setItem(null);
          }}
        >
          取消
        </Button>
      </div>
    </div>
  );
}
