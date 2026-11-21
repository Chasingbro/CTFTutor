"use client";

import * as React from "react";

import { Plus, Trash2 } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import type { CtfKBPackDecision, CtfKBPackPitfall, CtfKBPackReport } from "@/lib/types";

// 行内编辑需要稳定的 key：条目没有服务端 id，且增删会让下标错位。
let rowSeq = 0;
function nextRowKey(prefix: string): string {
  rowSeq += 1;
  return `${prefix}-${rowSeq}`;
}

interface DecisionRow {
  key: string;
  stepNo: string;
  signal: string;
  judgement: string;
  choice: string;
}

interface PitfallRow {
  key: string;
  symptom: string;
  cause: string;
  fix: string;
}

interface Draft {
  goal: string;
  conclusion: string;
  environment: string;
  prerequisites: string;
  plan: string;
  reuse: string;
  decisions: DecisionRow[];
  pitfalls: PitfallRow[];
}

function linesToText(items?: string[] | null): string {
  return (items ?? []).join("\n");
}

function textToLines(raw: string): string[] {
  return raw
    .split("\n")
    .map((s) => s.trim())
    .filter((s) => s !== "");
}

function toDraft(value: CtfKBPackReport): Draft {
  return {
    goal: value.goal ?? "",
    conclusion: value.conclusion ?? "",
    environment: linesToText(value.environment),
    prerequisites: linesToText(value.prerequisites),
    plan: linesToText(value.plan),
    reuse: linesToText(value.reuse),
    decisions: (value.decisions ?? []).map((d) => ({
      key: nextRowKey("decision"),
      stepNo: d.step_no ? String(d.step_no) : "",
      signal: d.signal ?? "",
      judgement: d.judgement ?? "",
      choice: d.choice ?? "",
    })),
    pitfalls: (value.pitfalls ?? []).map((p) => ({
      key: nextRowKey("pitfall"),
      symptom: p.symptom ?? "",
      cause: p.cause ?? "",
      fix: p.fix ?? "",
    })),
  };
}

function fromDraft(d: Draft): CtfKBPackReport {
  const decisions: CtfKBPackDecision[] = [];
  for (const row of d.decisions) {
    const signal = row.signal.trim();
    const judgement = row.judgement.trim();
    const choice = row.choice.trim();
    if (!signal && !judgement && !choice) continue;
    const stepNo = Number.parseInt(row.stepNo.trim(), 10);
    decisions.push({ step_no: Number.isFinite(stepNo) ? stepNo : 0, signal, judgement, choice });
  }
  const pitfalls: CtfKBPackPitfall[] = [];
  for (const row of d.pitfalls) {
    const symptom = row.symptom.trim();
    const cause = row.cause.trim();
    const fix = row.fix.trim();
    if (!symptom && !cause && !fix) continue;
    pitfalls.push({ symptom, cause, fix });
  }
  return {
    goal: d.goal.trim(),
    conclusion: d.conclusion.trim(),
    environment: textToLines(d.environment),
    prerequisites: textToLines(d.prerequisites),
    plan: textToLines(d.plan),
    reuse: textToLines(d.reuse),
    decisions,
    pitfalls,
  };
}

// LineField 保存原始文本而不是拆分后的数组：否则回车会被立即 normalize 掉，无法新增条目。
function LineField({
  label,
  hint,
  rows,
  value,
  onChange,
}: {
  label: string;
  hint?: string;
  rows: number;
  value: string;
  onChange: (raw: string) => void;
}) {
  return (
    <div className="grid gap-1.5">
      <Label>{label}</Label>
      <Textarea value={value} rows={rows} onChange={(e) => onChange(e.target.value)} />
      {hint ? <p className="text-muted-foreground text-xs">{hint}</p> : null}
    </div>
  );
}

function DecisionRowEditor({
  row,
  onChange,
  onRemove,
}: {
  row: DecisionRow;
  onChange: (next: DecisionRow) => void;
  onRemove: () => void;
}) {
  return (
    <div className="grid items-end gap-2 rounded-md border px-3 py-2 md:grid-cols-[90px_1fr_1fr_1fr_auto]">
      <div className="grid gap-1">
        <Label className="text-xs">步骤</Label>
        <Input
          inputMode="numeric"
          value={row.stepNo}
          onChange={(e) => onChange({ ...row, stepNo: e.target.value })}
        />
      </div>
      <div className="grid gap-1">
        <Label className="text-xs">看到什么</Label>
        <Input value={row.signal} onChange={(e) => onChange({ ...row, signal: e.target.value })} />
      </div>
      <div className="grid gap-1">
        <Label className="text-xs">怎么判断</Label>
        <Input value={row.judgement} onChange={(e) => onChange({ ...row, judgement: e.target.value })} />
      </div>
      <div className="grid gap-1">
        <Label className="text-xs">选择</Label>
        <Input value={row.choice} onChange={(e) => onChange({ ...row, choice: e.target.value })} />
      </div>
      <Button type="button" size="icon" variant="ghost" aria-label="删除该决策" onClick={onRemove}>
        <Trash2 className="size-4" />
      </Button>
    </div>
  );
}

function PitfallRowEditor({
  row,
  onChange,
  onRemove,
}: {
  row: PitfallRow;
  onChange: (next: PitfallRow) => void;
  onRemove: () => void;
}) {
  return (
    <div className="grid items-end gap-2 rounded-md border px-3 py-2 md:grid-cols-[1fr_1fr_1fr_auto]">
      <div className="grid gap-1">
        <Label className="text-xs">现象</Label>
        <Input value={row.symptom} onChange={(e) => onChange({ ...row, symptom: e.target.value })} />
      </div>
      <div className="grid gap-1">
        <Label className="text-xs">原因</Label>
        <Input value={row.cause} onChange={(e) => onChange({ ...row, cause: e.target.value })} />
      </div>
      <div className="grid gap-1">
        <Label className="text-xs">修法</Label>
        <Input value={row.fix} onChange={(e) => onChange({ ...row, fix: e.target.value })} />
      </div>
      <Button type="button" size="icon" variant="ghost" aria-label="删除该踩坑" onClick={onRemove}>
        <Trash2 className="size-4" />
      </Button>
    </div>
  );
}

/**
 * KBReportEditor 编辑整篇实验报告。父组件在数据重载后改变 key 让它重新初始化，
 * 因此这里只需把 value 当作初始值，编辑结果统一通过 onChange 回传。
 */
export function KBReportEditor({
  value,
  onChange,
}: {
  value: CtfKBPackReport;
  onChange: (next: CtfKBPackReport) => void;
}) {
  const [draft, setDraft] = React.useState<Draft>(() => toDraft(value));

  const commit = (patch: Partial<Draft>) => {
    const next = { ...draft, ...patch };
    setDraft(next);
    onChange(fromDraft(next));
  };

  const updateDecision = (key: string, row: DecisionRow) =>
    commit({ decisions: draft.decisions.map((d) => (d.key === key ? row : d)) });
  const removeDecision = (key: string) => commit({ decisions: draft.decisions.filter((d) => d.key !== key) });
  const addDecision = () =>
    commit({ decisions: [...draft.decisions, { key: nextRowKey("decision"), stepNo: "", signal: "", judgement: "", choice: "" }] });

  const updatePitfall = (key: string, row: PitfallRow) =>
    commit({ pitfalls: draft.pitfalls.map((p) => (p.key === key ? row : p)) });
  const removePitfall = (key: string) => commit({ pitfalls: draft.pitfalls.filter((p) => p.key !== key) });
  const addPitfall = () =>
    commit({ pitfalls: [...draft.pitfalls, { key: nextRowKey("pitfall"), symptom: "", cause: "", fix: "" }] });

  return (
    <Card>
      <CardHeader className="pb-2">
        <CardTitle className="text-base">实验报告（可编辑）</CardTitle>
        <CardDescription>
          目标、总体思路与结论是发布闸门的硬性字段；环境、前置、思路与复用一行一条，空行会忽略。
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <div className="grid gap-1.5">
          <Label>实验目标</Label>
          <Textarea rows={2} value={draft.goal} onChange={(e) => commit({ goal: e.target.value })} />
        </div>
        <div className="grid gap-3 md:grid-cols-2">
          <LineField
            label="环境"
            hint="例如：docker 靶机、nginx 1.24"
            rows={3}
            value={draft.environment}
            onChange={(raw) => commit({ environment: raw })}
          />
          <LineField
            label="前置概念"
            hint="读这篇报告前需要先会的知识点"
            rows={3}
            value={draft.prerequisites}
            onChange={(raw) => commit({ prerequisites: raw })}
          />
          <LineField
            label="总体思路"
            hint="至少 1 条，建议 3–6 条"
            rows={4}
            value={draft.plan}
            onChange={(raw) => commit({ plan: raw })}
          />
          <LineField
            label="可复用要点"
            hint="下次遇到同类题先想起什么"
            rows={4}
            value={draft.reuse}
            onChange={(raw) => commit({ reuse: raw })}
          />
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
          <Label>关键决策链</Label>
          <Button type="button" size="sm" variant="outline" onClick={addDecision}>
            <Plus className="size-4" /> 添加决策
          </Button>
        </div>
        {draft.decisions.length === 0 ? <p className="text-muted-foreground text-xs">暂无决策条目。</p> : null}
        {draft.decisions.map((row) => (
          <DecisionRowEditor
            key={row.key}
            row={row}
            onChange={(next) => updateDecision(row.key, next)}
            onRemove={() => removeDecision(row.key)}
          />
        ))}

        <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
          <Label>踩坑与回退</Label>
          <Button type="button" size="sm" variant="outline" onClick={addPitfall}>
            <Plus className="size-4" /> 添加踩坑
          </Button>
        </div>
        {draft.pitfalls.length === 0 ? <p className="text-muted-foreground text-xs">暂无踩坑条目。</p> : null}
        {draft.pitfalls.map((row) => (
          <PitfallRowEditor
            key={row.key}
            row={row}
            onChange={(next) => updatePitfall(row.key, next)}
            onRemove={() => removePitfall(row.key)}
          />
        ))}

        <div className="grid gap-1.5">
          <Label>结论</Label>
          <Textarea rows={3} value={draft.conclusion} onChange={(e) => commit({ conclusion: e.target.value })} />
        </div>
      </CardContent>
    </Card>
  );
}
