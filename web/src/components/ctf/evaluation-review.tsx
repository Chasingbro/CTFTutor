"use client";

import * as React from "react";

import { Download, FileCheck2 } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  agreement,
  compareReports,
  dimensions,
  inspectReport,
  labels,
  reviewExport,
  sampleEvidence,
  variableNames,
} from "@/lib/evaluation-review.mjs";
import { qualityRows } from "@/lib/quality-report.mjs";

import { evaluationStatusText, formatWallMS } from "./evaluation-metrics";

type Summary = ReturnType<typeof inspectReport>;
type Sample = { key: string; item: number; evidence: string; judge: Record<string, string> };
type Sheet = { groups: { status: string; population: number; missing: number; selected: number }[]; samples: Sample[] };
const names: Record<string, string> = {
  ...variableNames,
  fact: "事实成立",
  citation: "引用支持判断",
  cause: "因果有据",
  yes: "是",
  no: "否",
  unknown: "无法判断",
};
const duration = (ms: number | null) => (ms == null ? "—" : formatWallMS(ms));

function LocalFile({ title, accept }: { title: string; accept: (input: unknown) => void }) {
  const [error, setError] = React.useState("");
  const seq = React.useRef(0);
  return (
    <Label className="flex min-w-0 flex-col items-start gap-2">
      {title}
      <Input
        type="file"
        accept=".json"
        aria-label={title}
        className="min-w-0"
        onChange={async (e) => {
          const file = e.target.files?.[0];
          const current = ++seq.current;
          if (!file) return;
          setError("");
          try {
            if (file.size > 12 * 1024 * 1024) throw Error();
            const input = JSON.parse(await file.text());
            if (current === seq.current) accept(input);
          } catch {
            if (current === seq.current) setError("未导入，请检查格式、批次关联与 12 MB 大小限制。原结果保留。");
          }
        }}
      />
      {error && (
        <span role="alert" className="text-destructive text-xs">
          {error}
        </span>
      )}
    </Label>
  );
}

function ReviewBody({ summary }: { summary: Summary }) {
  const [base, setBase] = React.useState<Summary | null>(null);
  const [sheet, setSheet] = React.useState<Sheet | null>(null);
  const [answers, setAnswers] = React.useState<Record<string, string>>({});
  const [revealed, setRevealed] = React.useState(false);
  const comparison = base && compareReports(base, summary);
  const result = sheet && agreement(sheet.samples, answers);
  const issues = summary.checks.filter((c) => c.level !== "通过");
  const counts = ["通过", "提醒", "阻塞"].map((level) => [
    level,
    summary.checks.filter((c) => c.level === level).length,
  ]);
  const design = summary.design;
  function save() {
    const review = sheet && revealed ? { groups: sheet.groups, ...result } : null;
    const payload = reviewExport(summary, comparison && { ...comparison, baseline: base?.batch }, review);
    const url = URL.createObjectURL(new Blob([JSON.stringify(payload, null, 2)], { type: "application/json" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `review-${summary.batch}.json`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2">
        <strong>批次 #{summary.batch}</strong>
        {counts.map(([level, n]) => (
          <Badge key={level} variant={level === "阻塞" && n ? "destructive" : "outline"}>
            {level} {n}
          </Badge>
        ))}
        <Button
          className="ml-auto"
          size="sm"
          variant="outline"
          disabled={summary.blocked || !!(sheet?.samples.length && !revealed)}
          onClick={save}
        >
          <Download className="size-4" />
          导出脱敏摘要
        </Button>
      </div>
      <div className="grid grid-cols-2 gap-3 rounded-lg bg-muted/50 p-4 sm:grid-cols-3 lg:grid-cols-6">
        {[
          ["平台得分", summary.score ?? "—"],
          ["本地通过", `${summary.passed} / ${summary.rows.length}`],
          ["实际用时", duration(summary.elapsed)],
          ["累计题时", duration(summary.cumulative)],
          ["题项有指标", `${summary.covered} / ${summary.rows.length}`],
          ["有用量记录", summary.total ? `${summary.measured} / ${summary.total}` : "—"],
        ].map(([label, value]) => (
          <div key={label}>
            <div className="text-muted-foreground text-xs">{label}</div>
            <div className="mt-1 font-semibold text-lg tabular-nums">{value}</div>
          </div>
        ))}
      </div>
      {summary.runtime_quality && (
        <details>
          <summary className="cursor-pointer font-medium">运行质量 · 结果事件口径</summary>
          <dl className="mt-2 grid gap-2 sm:grid-cols-3">
            {qualityRows(summary.runtime_quality).map(([label, value]) => (
              <div key={label}>
                <dt className="text-xs text-muted-foreground">{label}</dt>
                <dd>{value}</dd>
              </div>
            ))}
          </dl>
          <p className="mt-2 text-muted-foreground text-xs">取消和未知不进结果比例分母。非错误结果不代表任务成功。</p>
        </details>
      )}
      {design && (
        <p>
          自变量 {names[design.variable]} · 主指标 {names[design.primary]} · 控制变量{" "}
          {design.controls.map((k) => names[k]).join("、") || "未声明"}
        </p>
      )}
      <details open={summary.blocked}>
        <summary className="cursor-pointer font-medium">查看检查明细 · {issues.length} 项需关注</summary>
        <ul className="mt-2 grid gap-2 sm:grid-cols-2">
          {summary.checks.map((c) => (
            <li key={c.name} className="text-xs">
              <strong>
                {c.level} · {c.name}
              </strong>
              　{c.detail}
            </li>
          ))}
        </ul>
      </details>
      {!summary.blocked && (
        <>
          <div className="grid gap-4 border-t pt-4 sm:grid-cols-2">
            <LocalFile
              title="对照报告（可选）"
              accept={(input) => {
                const previous = inspectReport(input);
                if (previous.blocked || previous.batch === summary.batch) throw Error();
                setBase(previous);
              }}
            />
            <LocalFile
              title="脱敏抽检表（可选）"
              accept={(input) => {
                setSheet(sampleEvidence(summary, input));
                setAnswers({});
                setRevealed(false);
              }}
            />
          </div>
          {comparison && (
            <div className="space-y-1 rounded-md border p-3">
              <strong>
                对照 #{base.batch} · {comparison.comparable ? "口径一致" : "条件不一致或证据不足，隐藏差值"}
              </strong>
              <p>
                可配对 {comparison.paired} · 内容变化 {comparison.changed} · 仅单侧 {comparison.oneSide} · 歧义{" "}
                {comparison.ambiguous} · 缺标识 {comparison.unidentified}
              </p>
              <p>
                已知变化 {comparison.changedFactors.map((k) => names[k]).join("、") || "无"} · 控制项未对齐{" "}
                {comparison.controls.map((k) => names[k]).join("、") || "无"}
              </p>
              {comparison.elapsedDelta != null && <p>实际用时差（当前减对照） {comparison.elapsedDelta} ms</p>}
              {comparison.errorRateDelta != null ? (
                <p>错误结果占比变化 {comparison.errorRateDelta.toFixed(1)} 个百分点</p>
              ) : (
                <p>运行质量缺失、窗口或分母不一致，无法比较错误占比。</p>
              )}
              {comparison.tokenDelta != null && <p>Token 差（当前减对照） {comparison.tokenDelta}</p>}
              {comparison.scoreDelta != null && <p>平台得分差（当前减对照） {comparison.scoreDelta}</p>}
            </div>
          )}
          {sheet && result && (
            <div className="space-y-3">
              <strong>独立抽检 · {sheet.samples.length} 条</strong>
              <p className="text-muted-foreground text-xs">
                每层最多 3 条。先独立判断，再对照 Judge。重新载入文件会清空当前标注。
              </p>
              {sheet.groups.map((g) => (
                <p key={g.status}>
                  {evaluationStatusText(g.status)}　总体 {g.population} · 抽中 {g.selected} · 缺证 {g.missing}
                </p>
              ))}
              {sheet.samples.map((sample) => (
                <fieldset key={sample.key} className="min-w-0 space-y-3 rounded-lg border p-3">
                  <legend>题项 #{sample.item}</legend>
                  <p className="whitespace-pre-wrap break-words">{sample.evidence}</p>
                  <div className="grid gap-3 sm:grid-cols-3">
                    {dimensions.map((d) => {
                      const key = `${sample.key}/${d}`;
                      return (
                        <label key={d} className="flex flex-col gap-1">
                          {names[d]}
                          <select
                            className="rounded-md border bg-background p-2"
                            disabled={revealed}
                            value={answers[key] ?? ""}
                            onChange={(e) => setAnswers({ ...answers, [key]: e.target.value })}
                          >
                            <option value="">请选择</option>
                            {labels.map((v) => (
                              <option key={v} value={v}>
                                {names[v]}
                              </option>
                            ))}
                          </select>
                          {revealed && <span>Judge · {names[sample.judge[d]]}</span>}
                        </label>
                      );
                    })}
                  </div>
                </fieldset>
              ))}
              {!revealed && sheet.samples.length > 0 && (
                <Button disabled={result.pending > 0} onClick={() => setRevealed(true)}>
                  锁定标注并查看 Judge（待填 {result.pending}）
                </Button>
              )}
              {revealed && (
                <p role="status">
                  一致 {result.matched} / {result.paired}（
                  {result.paired > 0 ? `${((100 * result.matched) / result.paired).toFixed(1)}%` : "不可用"}） ·
                  无法判断 {result.unknown}
                </p>
              )}
            </div>
          )}
        </>
      )}
    </div>
  );
}

export function EvaluationReview() {
  const [current, setCurrent] = React.useState<{ summary: Summary; version: number } | null>(null);
  return (
    <details className="min-w-0 rounded-xl border bg-card p-4 text-sm">
      <summary className="cursor-pointer font-medium">
        <FileCheck2 className="mr-2 inline size-4" />
        离线报告核对与抽检
      </summary>
      <div className="mt-4 flex flex-col gap-4">
        <p className="text-muted-foreground">仅在当前浏览器读取本地 JSON。请使用脱敏文件，标注结果需手动导出。</p>
        <LocalFile
          title="当前报告 report.json"
          accept={(input) => {
            const summary = inspectReport(input);
            setCurrent((last) => ({ summary, version: (last?.version ?? 0) + 1 }));
          }}
        />
        {current && <ReviewBody key={current.version} summary={current.summary} />}
      </div>
    </details>
  );
}
