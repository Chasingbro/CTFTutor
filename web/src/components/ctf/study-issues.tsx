"use client";
import * as React from "react";

import Link from "next/link";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { http } from "@/lib/api";

import { clock, useStudyData } from "./study-common";

const states = { pending: "待确认", confirmed: "已确认", handled: "已处理", checking: "待验证", verified: "已验证" };
type State = keyof typeof states;
type Draft = {
  id?: string;
  revision: number;
  report?: string;
  material?: string;
  title: string;
  state: State;
  code: string;
  evidence: string;
  note: string;
  commit: string;
  verification: string;
};
type Issue = Draft & { task: string; updated: string };
const fields = [
  ["title", "问题标题", 120],
  ["code", "关联题号（选填）", 64],
  ["evidence", "脱敏证据编号或摘要", 400],
  ["note", "备注与个人资料引用", 600],
  ["commit", "Git 提交（7–64 位十六进制）", 64],
  ["verification", "验证记录", 400],
] as const;

type MaterialRef = { revision: string; title: string };
export const MaterialContext = React.createContext<MaterialRef[]>([]);
function Editor({ task, initial, onSaved }: { task: string; initial: Draft; onSaved: () => void }) {
  const materials = React.useContext(MaterialContext);
  const uid = React.useId();
  const [d, set] = React.useState(initial);
  const [busy, setBusy] = React.useState(false);
  const [failed, setFailed] = React.useState(false);
  async function save() {
    setBusy(true);
    setFailed(false);
    try {
      await http("/tasks/" + task + "/study-issues", { method: "POST", body: JSON.stringify(d) });
      onSaved();
    } catch {
      setFailed(true);
    } finally {
      setBusy(false);
    }
  }
  return (
    <fieldset disabled={busy} className="mt-2 grid gap-2 text-xs sm:grid-cols-2">
      {fields.map(([key, label, max]) => (
        <label key={key} htmlFor={uid + key}>
          {label}
          <Input id={uid + key} maxLength={max} value={d[key]} onChange={(e) => set({ ...d, [key]: e.target.value })} />
        </label>
      ))}
      {materials.length > 0 ? (
        <label>
          关联本次复盘的个人资料
          <select
            aria-label="关联个人资料"
            className="block h-8 max-w-full border bg-background"
            value={d.material ?? ""}
            onChange={(e) => set({ ...d, material: e.target.value })}
          >
            <option value="">未关联</option>
            {materials.map((m) => (
              <option key={m.revision} value={m.revision}>
                {m.title}
              </option>
            ))}
          </select>
        </label>
      ) : (
        d.material && <p>个人资料版本 {d.material.slice(0, 10)} · 可在原报告查看</p>
      )}
      <select
        aria-label="问题状态"
        className="h-8 rounded-md border bg-background px-2"
        value={d.state}
        onChange={(e) => set({ ...d, state: e.target.value as State })}
      >
        {Object.entries(states).map(([key, label]) => (
          <option key={key} value={key}>
            {label}
          </option>
        ))}
      </select>
      <Button
        size="sm"
        onClick={() => void save()}
        disabled={
          !d.title.trim() ||
          (d.state === "verified" && !d.verification.trim()) ||
          (!!d.commit && !/^[a-f0-9]{7,64}$/i.test(d.commit))
        }
      >
        保存问题
      </Button>
      {failed && <p role="alert">请检查敏感信息、来源或刷新后重试。</p>}
    </fieldset>
  );
}

export function IssueList({ task = "", report }: { task?: string; report?: string }) {
  const { value, notice, reload } = useStudyData<Issue[]>("/study-issues");
  const [filter, setFilter] = React.useState("");
  if (!value) return notice;
  const issues = value.filter(
    (i) => (!task || i.task === task) && (!report || report === i.report) && (!filter || filter === i.state),
  );
  return (
    <section className="space-y-2 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        <h3 className="mr-auto font-medium">问题清单 · {issues.length}</h3>
        <select
          aria-label="按问题状态筛选"
          className="rounded border bg-background px-2 py-1"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        >
          <option value="">全部状态</option>
          {Object.entries(states).map(([key, label]) => (
            <option key={key} value={key}>
              {label}
            </option>
          ))}
        </select>
        <Button variant="ghost" size="sm" onClick={reload}>
          刷新
        </Button>
      </div>
      {task && report && (
        <details className="rounded-md border p-3">
          <summary className="cursor-pointer">
            新增问题 · 来源 #{task} / 复盘 #{report}
          </summary>
          <Editor
            task={task}
            initial={{
              report,
              revision: 0,
              state: "pending",
              title: "",
              code: "",
              note: "",
              evidence: "",
              commit: "",
              verification: "",
            }}
            onSaved={reload}
          />
        </details>
      )}
      {issues.map(({ task: id, updated, ...issue }) => (
        <details key={issue.id + ":" + issue.revision} className="rounded-md border p-3">
          <summary className="cursor-pointer break-words">
            {states[issue.state]} · {issue.title} · #{id} {issue.code}
          </summary>
          <p className="my-2 text-muted-foreground">
            更新于 {clock(updated)} ·{" "}
            <Link className="underline" href={"/ctf/challenges/detail?id=" + id + "&sub=retro"}>
              查看来源任务及复盘 #{issue.report}
            </Link>
          </p>
          <Editor task={id} initial={issue} onSaved={reload} />
        </details>
      ))}
      {!issues.length && !report && <p>暂无问题。可在任务复盘报告中新增并关联来源。</p>}
    </section>
  );
}
