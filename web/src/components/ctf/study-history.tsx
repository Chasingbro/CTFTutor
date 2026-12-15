"use client";

import * as React from "react";

import Link from "next/link";

import { Snowflake } from "lucide-react";
import { createPortal } from "react-dom";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { http } from "@/lib/api";
import {
  boardKey,
  boardName,
  boardSummaries,
  comparison,
  metrics,
  percent,
  resolveBoard,
  scopeRows,
  timeline,
} from "@/lib/study-history.mjs";

import { StudyBoardField } from "./study-board-field";
import { clock, type Detail, duration, resultText, StudyDetails, type Timing, useStudyData } from "./study-common";
import { IssueList } from "./study-issues";

type Settings = { scope: string; codes: string[] | null; note: string; version: string; board: string };
type Frame = {
  rows: Detail[];
  at: string | null;
  digest: string;
  source: string;
  competition: string;
  unassigned: Timing;
  invalid: number;
};
type Entry = {
  board_required: boolean;
  platform: string;
  name: string;
  task: string;
  status: string;
  created: string;
  paused: boolean;
  queued: boolean;
  archived: boolean;
  task_archived: boolean;
  revision: number;
  settings: Settings;
  baseline: Frame | null;
  frame: Frame;
  stamp: string;
  frozen_at: string | null;
};
type Event = { record: Entry; row: Detail; attribution: string };
const selectStyle = "h-8 max-w-full rounded-md border bg-background px-2 text-xs";
const taskURL = (task: string, sub = "study") => "/ctf/challenges/detail?id=" + task + "&sub=" + sub;
function status(r: Entry) {
  return r.archived || r.task_archived
    ? "已归档"
    : r.frozen_at
      ? "已冻结"
      : r.paused
        ? "已暂停"
        : r.queued
          ? "排队中"
          : ((
              { done: "已结束", failed: "已结束", timeout: "已结束", running: "进行中", created: "已创建" } as Record<
                string,
                string
              >
            )[r.status] ?? "待确认");
}

// The statistics header shares the editor's draft and confirmation state.
export const FreezeSlot = React.createContext<HTMLDivElement | null>(null);

export function OverviewFreeze({ taskId }: { taskId: string }) {
  const { value, notice, reload } = useStudyData<Entry[]>("/study-records?task=" + encodeURIComponent(taskId));
  if (!value) return notice;
  const record = value.find((r) => r.task === taskId);
  if (!record) return null;
  return <RecordEditor key={record.task + ":" + record.revision} r={record} records={value} reload={reload} overview />;
}

function RecordEditor({
  r,
  records,
  reload,
  overview = false,
}: {
  r: Entry;
  records: Entry[];
  reload: () => void;
  overview?: boolean;
}) {
  const slot = React.useContext(FreezeSlot);
  const uid = React.useId();
  const [draft, setDraft] = React.useState(r.settings);
  const [confirm, setConfirm] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [message, setMessage] = React.useState("");
  const names = React.useMemo(() => boardSummaries(records).map((b) => b.name), [records]);
  const board = resolveBoard(draft.board, names).name;
  const codes = draft.codes ?? [];
  const invalid = (r.board_required && !board) || (draft.scope === "subset" && !codes.length);
  const reason = r.queued
    ? "任务正在排队"
    : !r.paused && !["done", "failed", "timeout"].includes(r.status)
      ? "请先暂停任务或等待结束"
      : !r.frame.rows.length
        ? "暂无可冻结的题目数据"
        : invalid
          ? "请在题目统计中补全题单或范围"
          : "";
  const freezing = confirm === "freeze";
  const scope =
    draft.scope === "full" ? "完整题单" : draft.scope === "subset" ? "指定 " + codes.length + " 题" : "统计范围未知";
  async function save(action: string) {
    if (busy || (action === "freeze" && (reason || r.frozen_at))) return;
    if (["freeze", "baseline"].includes(action) && confirm !== action) {
      setConfirm(action);
      return;
    }
    setBusy(true);
    setMessage("");
    try {
      await http("/tasks/" + r.task + "/study-record", {
        method: "POST",
        body: JSON.stringify({
          action,
          revision: r.revision,
          stamp: r.stamp,
          digest: r.frame.digest,
          settings: { ...draft, board },
        }),
      });
      reload();
    } catch {
      setMessage("保存失败。请检查范围、敏感内容或刷新后重试。");
    } finally {
      setBusy(false);
    }
  }
  const banner = (
    <div className="flex flex-wrap items-center gap-2 rounded-lg border border-sky-500/30 bg-sky-500/5 p-3 text-xs">
      <div className="min-w-0 flex-1 basis-44 space-y-1 break-words">
        <strong className="flex items-center gap-1.5 text-sm">
          <Snowflake aria-hidden className="size-4 text-sky-600" />
          {r.frozen_at ? "统计记录已冻结" : freezing ? "确认冻结统计记录？" : "统计记录"}
        </strong>
        <p className="text-muted-foreground">
          {board || "任务 #" + r.task} · {scope} {r.frozen_at && " · " + clock(r.frozen_at)}
        </p>
        {r.frozen_at ? (
          <p>{r.settings.note}</p>
        ) : freezing ? (
          <p role="alert">
            将锁定{overview ? "已保存的" : "当前填写的"}题单、成绩、范围和备注，无法撤销。不会停止任务。
          </p>
        ) : (
          <p>{reason || "冻结后可保留本次成绩，不影响任务运行。"}</p>
        )}
        {message && (freezing || overview) && <p role="alert">{message}</p>}
      </div>
      {!r.frozen_at && !r.task_archived && (
        <div className="flex flex-wrap gap-2">
          {freezing && (
            <Button
              size="sm"
              variant="outline"
              disabled={busy}
              onClick={() => {
                setConfirm("");
                setMessage("");
              }}
            >
              取消
            </Button>
          )}
          <Button size="sm" disabled={busy || !!reason} onClick={() => void save("freeze")}>
            <Snowflake aria-hidden className="size-4" />
            {freezing ? "确认冻结" : "冻结统计记录"}
          </Button>
          {(reason || message) && (
            <Button variant="outline" size="sm" disabled={busy} onClick={reload}>
              刷新状态
            </Button>
          )}
        </div>
      )}
    </div>
  );
  if (overview) return banner;
  const header = slot ? createPortal(banner, slot) : banner;
  if (r.task_archived)
    return (
      <>
        {header}
        <p>原任务已归档，仅查看冻结记录。</p>
      </>
    );
  if (r.frozen_at)
    return (
      <div className="space-y-2">
        {header}
        <Button
          variant="outline"
          size="sm"
          disabled={busy}
          onClick={() => void save(r.archived ? "restore" : "archive")}
        >
          {r.archived ? "移回记录列表" : "归档本条记录"}
        </Button>
        <p>记录归档只影响档案列表，任务归档仍使用任务菜单。</p>
        {message && <p role="alert">{message}</p>}
      </div>
    );
  return (
    <>
      {header}
      <details
        className="rounded-md border p-3"
        onToggle={(e) => {
          if (!e.currentTarget.open && !freezing) setConfirm("");
        }}
      >
        <summary className="cursor-pointer font-medium">评测题单与统计范围</summary>
        <fieldset className="mt-3 space-y-3" disabled={busy} onChange={() => setConfirm("")}>
          <div className="grid gap-2 sm:grid-cols-2">
            <StudyBoardField
              value={draft.board}
              names={names}
              required={r.board_required}
              onChange={(board) => {
                setConfirm("");
                setDraft({ ...draft, board });
              }}
            />
            <label htmlFor={uid + "version"}>
              项目版本（选填）
              <Input
                id={uid + "version"}
                placeholder="版本号或 Git SHA"
                maxLength={64}
                value={draft.version}
                onChange={(e) => setDraft({ ...draft, version: e.target.value })}
              />
            </label>
          </div>
          <Input
            aria-label="一句话备注"
            maxLength={300}
            value={draft.note}
            placeholder="一句话备注（选填）"
            onChange={(e) => setDraft({ ...draft, note: e.target.value })}
          />
          <label>
            统计范围{" "}
            <select
              className={selectStyle}
              value={draft.scope}
              onChange={(e) => setDraft({ ...draft, scope: e.target.value })}
            >
              <option value="unknown">范围未知</option>
              <option value="full">完整题单</option>
              <option value="subset">手动选择部分题目</option>
            </select>
          </label>
          {draft.scope === "subset" && (
            <div>
              <p>已选 {codes.length} 题 · 仅影响统计，不改变任务</p>
              <div className="grid max-h-44 grid-cols-2 gap-1 overflow-auto rounded border p-2 sm:grid-cols-4">
                {r.frame.rows
                  .filter((q) => q.code)
                  .map((q) => (
                    <label key={q.position} className="break-all">
                      <input
                        type="checkbox"
                        checked={codes.includes(q.code)}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            codes: e.target.checked ? [...codes, q.code] : codes.filter((c) => c !== q.code),
                          })
                        }
                      />{" "}
                      {q.code}
                    </label>
                  ))}
              </div>
            </div>
          )}
          <p className="text-muted-foreground">起始快照只记录当前题单成绩，无法追溯此前贡献。暂停不自动冻结。</p>
          {confirm === "baseline" && (
            <p role="alert" className="rounded bg-amber-500/10 p-2">
              起始快照仅可保存一次，已解决题将视为既有成绩。请再次确认。
            </p>
          )}
          <div className="flex flex-wrap gap-2">
            <Button size="sm" disabled={invalid} onClick={() => void save("save")}>
              保存设置
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={invalid || !!r.baseline || !r.frame.at || !r.frame.digest}
              onClick={() => void save("baseline")}
            >
              {r.baseline ? "已有起始快照" : confirm === "baseline" ? "确认保存起始快照" : "记录起始快照"}
            </Button>
            {confirm === "baseline" && (
              <Button size="sm" variant="ghost" onClick={() => setConfirm("")}>
                取消
              </Button>
            )}
          </div>

          {message && <p role="alert">{message}</p>}
        </fieldset>
      </details>
    </>
  );
}

function Summary({ rows, labels }: { rows: Detail[]; labels: Map<number, string> }) {
  const m = metrics(rows);
  const attrs = ["首次解决", "再次解决", "历史已解决", "归因未知"];
  return (
    <div className="space-y-2">
      <div className="grid grid-cols-2 gap-2 rounded-lg bg-muted/40 p-3 sm:grid-cols-4">
        {[
          ["范围解决比例", percent(m.solved, m.total)],
          ["已判定解决率", percent(m.solved, m.final)],
          ["判定覆盖率", percent(m.final, m.total)],
          ["参与记录", m.participated + " / " + m.total],
        ].map(([k, v]) => (
          <div key={k}>
            <p className="text-muted-foreground">{k}</p>
            <strong className="text-base tabular-nums">{v}</strong>
          </div>
        ))}
      </div>
      <p>
        已解决 {m.solved} / {m.total} · 已判定 {m.final} · 计时 {m.timed}/{m.solved} · 平均 {duration(m.mean)} · 最长{" "}
        {duration(m.max)}
      </p>
      <p className="flex flex-wrap gap-3">
        {attrs.map((name) => (
          <span key={name}>
            {name} {rows.filter((q) => labels.get(q.position) === name).length}
          </span>
        ))}
      </p>
      {m.timed > 0 && (
        <details>
          <summary className="cursor-pointer">耗时分布 · {m.timed} 题</summary>
          {["不足 5 分", "5–15 分", "15–30 分", "30–60 分", "60 分及以上"].map((label, i) => (
            <div key={label} className="mt-2 grid grid-cols-[6rem_1fr_2rem] items-center gap-2">
              <span>{label}</span>
              <progress className="h-2 w-full" aria-label={label} value={m.distribution[i]} max={m.timed} />
              {m.distribution[i]}
            </div>
          ))}
        </details>
      )}
    </div>
  );
}

function RecordView({ r, records, reload }: { r: Entry; records: Entry[]; reload: () => void }) {
  const [subset, setSubset] = React.useState(r.settings.scope === "subset");
  const [compare, setCompare] = React.useState("");
  const groups = React.useMemo(() => timeline(records) as Event[][], [records]);
  const labels = new Map<number, string>();
  for (const group of groups)
    for (const e of group) if (e.record.task === r.task) labels.set(e.row.position, e.attribution);
  const chosen = scopeRows(r);
  const rows = subset && chosen ? chosen : r.frame.rows;
  const other = records.find((v) => v.task === compare && boardKey(v) === boardKey(r));
  const otherCodes = new Set(other?.frame.rows.map((o) => o.code.toLowerCase()));
  const focusGroups = groups.filter((g) => g.length > 1 && g.some((e) => e.record.task === r.task));
  return (
    <div className="space-y-3 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        <strong>
          #{r.task} {r.name} · {status(r)}
        </strong>
        <span>
          {boardName(r)} · {r.platform || "来源未标注"} · {r.settings.version || "未标注版本"}
        </span>
        <span className="text-muted-foreground">快照 {clock(r.frame.at)}</span>
      </div>
      <RecordEditor r={r} records={records} reload={reload} />
      <div className="flex flex-wrap items-center gap-2">
        <Button
          size="sm"
          variant={subset && chosen ? "secondary" : "outline"}
          disabled={!chosen}
          onClick={() => setSubset(true)}
        >
          本次范围
        </Button>
        <Button size="sm" variant={!subset || !chosen ? "secondary" : "outline"} onClick={() => setSubset(false)}>
          完整题单
        </Button>
        {!chosen && <span>未确定本次范围，仅展示完整题单。</span>}
      </div>
      <Summary rows={rows} labels={labels} />
      <p className="text-muted-foreground">
        首次与再次仅指本人已保存的同题单记录。未绑定、缺基线或题单变化时不推断本次贡献。
      </p>
      <select
        aria-label="对比历史任务"
        className={selectStyle}
        value={compare}
        onChange={(e) => setCompare(e.target.value)}
      >
        <option value="">选择任务对比</option>
        {records
          .filter((v) => v.task !== r.task && boardKey(v) === boardKey(r))
          .map((v) => (
            <option key={v.task} value={v.task}>
              #{v.task} {v.name} · {boardName(v)} · {v.settings.version || "版本未知"}
            </option>
          ))}
      </select>
      {other && (
        <div className="space-y-2 rounded-md border p-3">
          {[r, other].map((v) => {
            const m = metrics(v.frame.rows);
            return (
              <p key={v.task}>
                #{v.task} · {v.settings.version || "版本未知"} · 全题单解决 {m.solved}/{m.total}（
                {percent(m.solved, m.total)}） · 计时 {m.timed}/{m.solved} · 平均 {duration(m.mean)} · {v.settings.note}
              </p>
            );
          })}
          <p>
            共同题号 {r.frame.rows.filter((q) => q.code && otherCodes.has(q.code.toLowerCase())).length} ·{" "}
            {comparison(r, other).join("、") || "同题单且范围一致"}。仅供对照，不能据此判断改进原因。
          </p>
        </div>
      )}
      {focusGroups.length > 0 && (
        <details>
          <summary className="cursor-pointer">同题历史 · {focusGroups.length} 道</summary>
          <div className="max-h-64 divide-y overflow-auto">
            {focusGroups.map((g) => (
              <div key={g[0].row.code} className="flex flex-wrap gap-3 py-2">
                <strong>{g[0].row.code}</strong>
                {g.map((e) => (
                  <span key={e.record.task}>
                    #{e.record.task} · {resultText(e.row)} · {duration(e.row.known_ms)}
                  </span>
                ))}
              </div>
            ))}
          </div>
        </details>
      )}
      <StudyDetails rows={rows} labels={labels} />
    </div>
  );
}

export function TaskHistory({ taskId, fallback }: { taskId: string; fallback: Detail[] }) {
  const { value, notice, reload } = useStudyData<Entry[]>("/study-records");
  const r = value?.find((x) => x.task === taskId);
  return (
    <div className="space-y-2">
      <div className="flex justify-between">
        <strong>本次记录与对比</strong>
        <Link className="text-primary underline" href={"/ctf/history?task=" + taskId}>
          查看题目档案
        </Link>
      </div>
      {r && value ? (
        <RecordView key={r.task + ":" + r.revision} r={r} records={value} reload={reload} />
      ) : (
        <>
          {!value && notice}
          <StudyDetails rows={fallback} />
        </>
      )}
    </div>
  );
}

function Catalog({ records, task }: { records: Entry[]; task: string }) {
  const [query, setQuery] = React.useState("");
  const [board, setBoard] = React.useState("");
  const [category, setCategory] = React.useState("");
  const [state, setState] = React.useState("");
  const [order, setOrder] = React.useState("latest");
  const groups = React.useMemo(() => timeline(records) as Event[][], [records]);
  const summaries = React.useMemo(() => boardSummaries(records), [records]);
  const boards = new Map(records.map((r) => [boardKey(r), boardName(r)]));
  const categories = [...new Set(groups.map((g) => g[0].row.category))];
  const items = groups
    .filter((g) => !task || g.some((e) => e.record.task === task))
    .map((events) => {
      const { row, record } = events[0];
      const solved = events.filter((e) => e.row.solved);
      const runs = events.filter((e) => e.row.records).length;
      const time = events.reduce((n, e) => n + (e.row.known_ms ?? 0), 0);
      return { row, record, events, solved, runs, time };
    })
    .filter(
      ({ row, record, events, solved }) =>
        (!board || board === boardKey(record)) &&
        (!category || category === row.category) &&
        (!state || (state === "solved" ? solved.length : !solved.length)) &&
        [
          row.code,
          row.category,
          boardName(record),
          ...events.map((e) => "#" + e.record.task + " " + (e.record.name || "")),
        ]
          .join(" ")
          .toLowerCase()
          .includes(query.trim().toLowerCase()),
    );
  items.sort((a, b) =>
    order === "time"
      ? b.time - a.time
      : order === "runs"
        ? b.runs - a.runs
        : Date.parse(b.record.created) - Date.parse(a.record.created),
  );
  return (
    <div className="space-y-3 text-xs">
      {!task && summaries.length > 0 && (
        <section aria-label="评测题单汇总" className="space-y-2">
          <div className="grid gap-2 sm:grid-cols-3">
            {summaries.map((b) => (
              <button
                type="button"
                key={b.key}
                className="min-w-0 rounded-lg border p-3 text-left hover:bg-muted aria-pressed:border-primary aria-pressed:bg-muted"
                aria-pressed={board === b.key}
                onClick={() => setBoard(board === b.key ? "" : b.key)}
              >
                <strong className="block break-words text-sm">{b.name}</strong>
                <span className="text-muted-foreground">
                  {b.tasks} 次任务 · {b.total ? "曾解决 " + b.solved + " / " + b.total + " 题" : "暂无题号"}
                </span>
              </button>
            ))}
          </div>
          <p className="text-muted-foreground">按全部历史快照的题号去重，跨平台合并同名题单。点击题单筛选下方明细。</p>
        </section>
      )}
      <div className="flex flex-wrap gap-2">
        <Input
          type="search"
          className="h-8 w-full sm:w-56"
          aria-label="检索题目档案"
          placeholder="题号、分类、题单、任务名或编号"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
        />
        <select className={selectStyle} aria-label="评测题单" value={board} onChange={(e) => setBoard(e.target.value)}>
          <option value="">所有评测题单</option>
          {[...boards].map(([key, name]) => (
            <option key={key} value={key}>
              {name}
            </option>
          ))}
        </select>
        <select
          className={selectStyle}
          aria-label="分类"
          value={category}
          onChange={(e) => setCategory(e.target.value)}
        >
          <option value="">所有分类</option>
          {categories.map((k) => (
            <option key={k}>{k}</option>
          ))}
        </select>
        <select className={selectStyle} aria-label="历史状态" value={state} onChange={(e) => setState(e.target.value)}>
          <option value="">全部状态</option>
          <option value="solved">曾显示解决</option>
          <option value="other">无解决记录</option>
        </select>
        <select className={selectStyle} aria-label="排序" value={order} onChange={(e) => setOrder(e.target.value)}>
          <option value="latest">最近记录</option>
          <option value="runs">参与次数</option>
          <option value="time">累计耗时</option>
        </select>
      </div>
      <p className="text-muted-foreground">
        {items.length} 项 · 未绑定任务独立展示。解决快照数可能包含历史成绩，不等于独立解决次数。
      </p>
      {items.map(({ row, record, events, solved, runs, time }) => (
        <details className="rounded-md border bg-card p-3" key={record.task + ":" + row.position}>
          <summary className="cursor-pointer">
            <span className="font-medium text-sm">{row.code || "#" + row.position}</span> · {row.category} ·{" "}
            {boardName(record)}
            <span className="mt-1 block text-muted-foreground">
              参与 {runs} 次 · 解决快照 {solved.length}/{events.length} · 首次见解决{" "}
              {solved.length ? "#" + solved.at(-1)?.record.task : "—"} · 最近 #{record.task} · 已知累计{" "}
              {events.some((e) => e.row.measured) ? duration(time) : "—"}
            </span>
          </summary>
          {events.map((e) => (
            <div key={e.record.task} className="mt-2 flex flex-wrap gap-3 border-t pt-2">
              <span>
                #{e.record.task} {e.record.name}
              </span>
              <span>
                {clock(e.record.created)} {e.record.platform}
              </span>
              <span>
                {resultText(e.row)} · {e.attribution}
              </span>
              <span>{duration(e.row.known_ms)}</span>
              {!e.record.task_archived && (
                <>
                  <Link className="text-primary underline" href={taskURL(e.record.task)}>
                    题目统计
                  </Link>
                  <Link className="text-primary underline" href={taskURL(e.record.task, "retro")}>
                    复盘与个人资料
                  </Link>
                </>
              )}
            </div>
          ))}
        </details>
      ))}
      {!items.length && <p className="p-6 text-center">暂无匹配记录</p>}
    </div>
  );
}

function RecordRow({ r, records, reload }: { r: Entry; records: Entry[]; reload: () => void }) {
  const [open, setOpen] = React.useState(false);
  return (
    <details className="space-y-3 rounded-lg border p-3" onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary className="cursor-pointer">
        #{r.task} {r.name} · {boardName(r)} · {r.platform || "来源未标注"} · {status(r)} · {clock(r.created)} ·{" "}
        {r.frame.rows.length} 题
      </summary>
      {open && <RecordView r={r} records={records} reload={reload} />}
    </details>
  );
}

export function HistoryPage() {
  const { value, notice, reload } = useStudyData<Entry[]>("/study-records");
  const [tab, setTab] = React.useState("题目");
  const [task, setTask] = React.useState("");
  const [archived, setArchived] = React.useState(false);
  React.useEffect(() => {
    const id = new URLSearchParams(window.location.search).get("task");
    if (id && /^\d+$/.test(id)) setTask(id);
  }, []);
  return (
    <main className="mx-auto max-w-5xl space-y-4 p-4 sm:p-6">
      <header className="flex flex-wrap items-center gap-3">
        <h1 className="mr-auto font-semibold text-2xl">题目档案</h1>
        <Button variant="outline" size="sm" onClick={reload}>
          刷新档案
        </Button>
      </header>
      <div className="flex flex-wrap gap-2">
        {["题目", "任务记录", "问题清单"].map((t) => (
          <Button
            key={t}
            size="sm"
            variant={t === tab ? "secondary" : "ghost"}
            aria-pressed={t === tab}
            onClick={() => setTab(t)}
          >
            {t}
          </Button>
        ))}
        {task && (
          <Button variant="outline" size="sm" onClick={() => setTask("")}>
            仅 #{task} ×
          </Button>
        )}
      </div>
      {!value ? (
        notice
      ) : tab === "题目" ? (
        <Catalog records={value} task={task} />
      ) : tab === "问题清单" ? (
        <IssueList task={task} />
      ) : (
        <div className="space-y-2 text-sm">
          <label>
            <input type="checkbox" checked={archived} onChange={(e) => setArchived(e.target.checked)} /> 包含已归档记录
          </label>
          {value
            .filter((r) => (!task || r.task === task) && (archived || (!r.archived && !r.task_archived)))
            .map((r) => (
              <RecordRow key={r.task + ":" + r.revision} r={r} records={value} reload={reload} />
            ))}
        </div>
      )}
    </main>
  );
}
