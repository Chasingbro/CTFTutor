"use client";

import Link from "next/link";

import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import type {
  RetroCandidate,
  RetroCatalogView,
  RetroDecision,
  RetroEvidenceRef,
  RetroFrozenUsageView,
  RetroPattern,
  RetroReport,
  RetroSkillUsage,
  RetroUsageSkillView,
  RetroUsageView,
} from "@/lib/task-retro";
import {
  countRetroDecisionStates,
  formatRetroStamp,
  projectRetroFrozenSkillUsage,
  projectRetroSkillUsage,
  retroCandidateTypeLabel,
  retroDecisionLabel,
  retroEvidenceHref,
  retroEvidenceRefLabel,
  retroRunStatusLabel,
  retroSelectionWithoutDecision,
  retroSourceLabel,
} from "@/lib/task-retro";

// 报告只按 id / revision 读回，本组件不改任何服务端状态：
// 第一阶段没有执行、重试或应用改动的入口。

const DECISION_TONE: Record<string, string> = {
  reverify: "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-400",
  need_evidence: "border-border bg-muted text-muted-foreground",
  no_rerun: "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400",
};

function decisionTone(state: string): string {
  return DECISION_TONE[state] ?? "border-destructive/40 bg-destructive/10 text-destructive";
}

function EvidenceRefList({ refs, reportId }: { refs: RetroEvidenceRef[]; reportId: number }) {
  if (refs.length === 0) return <span className="text-muted-foreground text-xs">无引用</span>;
  return (
    <ul className="flex flex-col gap-1">
      {refs.map((ref) => (
        <li key={`${ref.task_id}-${ref.run_id}-${ref.check_id}`} className="text-xs">
          <Link className="underline underline-offset-2 hover:text-foreground" href={retroEvidenceHref(ref, reportId)}>
            {retroEvidenceRefLabel(ref)}
          </Link>
        </li>
      ))}
    </ul>
  );
}

function DecisionRow({ decision, reportId }: { decision: RetroDecision; reportId: number }) {
  return (
    <div className="flex flex-col gap-2 rounded-lg border p-3">
      <div className="flex flex-wrap items-center gap-2">
        <Badge variant="outline" className={decisionTone(decision.state)}>
          {retroDecisionLabel(decision.state)}
        </Badge>
        <Link
          className="font-mono text-xs underline underline-offset-2"
          href={`/function/tasks/detail?id=${encodeURIComponent(String(decision.task_id))}&report=${reportId}`}
        >
          任务 #{decision.task_id}
        </Link>
        <span className="text-muted-foreground font-mono text-xs">
          {decision.run_id === null ? "无运行引用（缺证据）" : `运行 #${decision.run_id}`}
        </span>
      </div>
      <div className="grid gap-2 text-xs md:grid-cols-2">
        <div>
          <p className="text-muted-foreground mb-1">依据</p>
          {decision.basis.length === 0 ? (
            <p className="text-muted-foreground">无依据条目</p>
          ) : (
            <ul className="flex flex-col gap-0.5">
              {decision.basis.map((item) => (
                <li key={item} className="font-mono break-all">
                  {item}
                </li>
              ))}
            </ul>
          )}
        </div>
        <div>
          <p className="text-muted-foreground mb-1">缺项</p>
          {decision.missing.length === 0 ? (
            <p className="text-muted-foreground">无</p>
          ) : (
            <ul className="flex flex-col gap-0.5">
              {decision.missing.map((item) => (
                <li key={item} className="font-mono break-all">
                  {item}
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>
      <p className="text-xs">
        <span className="text-muted-foreground">下一步：</span>
        {decision.next_step}
      </p>
      <p className="text-muted-foreground text-xs">
        证据回查：
        <Link
          className="ml-1 underline underline-offset-2 hover:text-foreground"
          href={`/function/tasks/detail?id=${encodeURIComponent(String(decision.task_id))}&report=${reportId}`}
        >
          原任务 #{decision.task_id}
        </Link>
      </p>
    </div>
  );
}

function PatternCard({ pattern, reportId }: { pattern: RetroPattern; reportId: number }) {
  return (
    <div className="flex flex-col gap-2 rounded-lg border p-3">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-mono text-xs">{pattern.cause}</span>
        <span className="text-muted-foreground text-xs">
          受影响任务：
          {pattern.affected_tasks.length === 0 ? "—" : pattern.affected_tasks.map((id) => `#${id}`).join("、")}
        </span>
      </div>
      <div className="grid gap-2 text-xs md:grid-cols-2">
        <div>
          <p className="text-muted-foreground mb-1">证据</p>
          <EvidenceRefList refs={pattern.evidence_refs} reportId={reportId} />
        </div>
        <div>
          <p className="text-muted-foreground mb-1">反例</p>
          <EvidenceRefList refs={pattern.counter_examples} reportId={reportId} />
        </div>
      </div>
    </div>
  );
}

function CandidateCard({ candidate, reportId }: { candidate: RetroCandidate; reportId: number }) {
  return (
    <div className="flex flex-col gap-2 rounded-lg border p-3">
      <div className="flex flex-wrap items-center gap-2">
        <Badge variant="secondary">{retroCandidateTypeLabel(candidate.type)}</Badge>
        {candidate.type === "skill" ? (
          <span className="text-muted-foreground text-xs">候选，不进入正式调用目录</span>
        ) : null}
        <span className="font-mono text-xs">{candidate.target_ref}</span>
        <span className="text-muted-foreground font-mono text-xs">目标版本 {candidate.target_version}</span>
      </div>
      <p className="text-xs">{candidate.change}</p>
      <div className="grid gap-2 text-xs md:grid-cols-2">
        <div>
          <p className="text-muted-foreground mb-1">证据</p>
          <EvidenceRefList refs={candidate.evidence_refs} reportId={reportId} />
        </div>
        <div className="flex flex-col gap-2">
          <div>
            <p className="text-muted-foreground mb-1">留出样本</p>
            {candidate.holdout_ref ? (
              <EvidenceRefList refs={[candidate.holdout_ref]} reportId={reportId} />
            ) : (
              <span className="text-muted-foreground">无（非技能候选）</span>
            )}
          </div>
          <p>
            <span className="text-muted-foreground">推翻条件：</span>
            {candidate.overturn}
          </p>
        </div>
      </div>
    </div>
  );
}

// 每个技能按装载版本单独一行：批量汇总是「技能 + 版本」的计数，
// 不能把同一技能的不同版本并在一起。
function SkillUsageRows({ skills }: { skills: RetroUsageSkillView[] }) {
  return (
    <ul className="flex flex-col gap-0.5 text-xs">
      {skills.map((skill) => (
        <li key={`${skill.skillId}-${skill.skillRevision}`} className="font-mono break-all">
          {skill.skillId}@{skill.skillRevision.slice(0, 12)} · 成功 {skill.successes} · 失败 {skill.failures} · 命中任务{" "}
          {skill.hitTasks}
        </li>
      ))}
    </ul>
  );
}

function UsageMetrics({ metrics }: { metrics: RetroUsageView["metrics"] }) {
  if (metrics.length === 0) return null;
  return (
    <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs">
      {metrics.map((metric) => (
        <span key={metric.label}>
          <span className="text-muted-foreground">{metric.label}：</span>
          <span className="tabular-nums">{metric.value}</span>
        </span>
      ))}
    </div>
  );
}

// 批量汇总只读报告里冻结的 skill_usage：旧版报告、无运行、未观测各有明确标注，
// 都不把缺失改写成 0 次调用。
function FrozenUsageBlock({ usage }: { usage: RetroFrozenUsageView }) {
  return (
    <div className="flex flex-col gap-1 rounded-lg border border-dashed p-3">
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-xs font-medium">批量汇总（报告冻结）</span>
        <Badge variant={usage.kind === "frozen" && usage.state === "complete" ? "secondary" : "outline"}>
          {usage.label}
        </Badge>
        {usage.kind === "legacy" ? <Badge variant="outline">旧版快照</Badge> : null}
      </div>
      <UsageMetrics metrics={usage.metrics} />
      <SkillUsageRows skills={usage.skills} />
      {usage.effectiveness ? <p className="text-xs">{usage.effectiveness}</p> : null}
      <p className="text-muted-foreground text-xs">{usage.note}</p>
    </div>
  );
}

function UsageBlock({
  taskId,
  runId,
  usage,
}: {
  taskId: number;
  runId: number | null;
  usage: RetroSkillUsage | null | undefined;
}) {
  // 没有运行就没有可汇总的观测：不查询、不借用零值。
  const view: RetroUsageView =
    runId === null
      ? {
          state: "unobserved",
          label: "未观测",
          metrics: [],
          skills: [],
          effectiveness: "",
          zeroIsFact: false,
          note: "该任务没有可选运行，没有可汇总的调用观测。",
        }
      : projectRetroSkillUsage(usage ?? null);
  return (
    <div className="flex flex-col gap-1 rounded-lg border p-3">
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-xs font-medium">任务 #{taskId} 技能调用</span>
        <span className="text-muted-foreground font-mono text-xs">{runId === null ? "无运行" : `运行 #${runId}`}</span>
        <Badge variant={view.state === "complete" ? "secondary" : "outline"}>{view.label}</Badge>
      </div>
      {runId !== null && usage === undefined ? <p className="text-muted-foreground text-xs">读取中…</p> : null}
      <UsageMetrics metrics={view.metrics} />
      {view.effectiveness ? <p className="text-xs">{view.effectiveness}</p> : null}
      <SkillUsageRows skills={view.skills} />
      <p className="text-muted-foreground text-xs">{view.note}</p>
    </div>
  );
}

export function RetroReportView({
  report,
  catalog,
  usageByTask,
  reportHref,
}: {
  report: RetroReport;
  catalog: RetroCatalogView;
  usageByTask: Record<number, RetroSkillUsage | null | undefined>;
  reportHref: string;
}) {
  const decisions = report.decisions;
  const patterns = report.patterns;
  const candidates = report.candidates;
  const selections = report.selections;
  const counts = countRetroDecisionStates(decisions);
  const undecided = retroSelectionWithoutDecision({ selections, decisions });

  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader>
          <CardTitle className="flex flex-wrap items-center gap-2 text-base">
            复盘报告 #{report.id}
            <Badge variant="outline">revision {report.revision}</Badge>
            <span className="text-muted-foreground text-xs font-normal">
              生成于 {formatRetroStamp(report.created_at)}
            </span>
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-3 text-xs">
          <p className="text-muted-foreground">
            回读地址 <code className="break-all">{reportHref}</code>：重新加载仍按同一 id 与 revision
            读取，冻结内容不变。
          </p>
          <div className="flex flex-wrap gap-3">
            <span>建议复验 {counts.reverify}</span>
            <span>先补证据 {counts.needEvidence}</span>
            <span>无需重跑 {counts.noRerun}</span>
            <span className="text-muted-foreground">「无需重跑」不代表合格</span>
            {undecided.length > 0 ? (
              <span className="text-muted-foreground">
                未生成决策（缺证据或证据不可解析）：{undecided.map((id) => `#${id}`).join("、")}
              </span>
            ) : null}
          </div>
          <div className="flex flex-col gap-1">
            <p className="text-muted-foreground">运行选择快照</p>
            <ul className="flex flex-col gap-1">
              {selections.map((selection) => (
                <li key={selection.task_id} className="flex flex-wrap items-center gap-2">
                  <Link
                    className="font-mono underline underline-offset-2"
                    href={`/function/tasks/detail?id=${encodeURIComponent(String(selection.task_id))}&report=${report.id}`}
                  >
                    任务 #{selection.task_id}
                  </Link>
                  <span className="font-mono">
                    {selection.run_id === null ? "无可选运行" : `运行 #${selection.run_id}`}
                  </span>
                  <Badge variant="outline">{retroSourceLabel(selection.source_state)}</Badge>
                  {selection.evidence ? (
                    <span className="text-muted-foreground">
                      {retroRunStatusLabel(selection.evidence.status)} · 结束于{" "}
                      {formatRetroStamp(selection.evidence.ended_at)}
                    </span>
                  ) : null}
                </li>
              ))}
            </ul>
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">共同踩坑点</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {patterns.length === 0 ? (
            <p className="text-muted-foreground text-xs">
              本报告没有可归纳的共同踩坑点（缺证据条目与留出运行不参加归纳）。
            </p>
          ) : (
            patterns.map((pattern) => <PatternCard key={pattern.cause} pattern={pattern} reportId={report.id} />)
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">候选改动</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {candidates.length === 0 ? (
            <p className="text-muted-foreground text-xs">没有达到候选门槛的改动；技能候选只在有独立留出样本时出现。</p>
          ) : (
            candidates.map((candidate) => (
              <CandidateCard
                key={`${candidate.type}-${candidate.target_ref}`}
                candidate={candidate}
                reportId={report.id}
              />
            ))
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">逐任务决策</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {decisions.length === 0 ? (
            <p className="text-muted-foreground text-xs">本报告没有可判定的决策；缺证据条目不据此改判。</p>
          ) : (
            decisions.map((decision) => (
              <DecisionRow
                key={`${decision.task_id}-${decision.run_id ?? "none"}`}
                decision={decision}
                reportId={report.id}
              />
            ))
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">正式技能目录</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2 text-xs">
          {catalog.kind === "available" ? (
            <ul className="flex flex-col gap-1">
              {catalog.entries.map((entry) => (
                <li key={entry.skillId} className="flex flex-wrap items-center gap-2">
                  <span className="font-mono">{entry.skillId}</span>
                  <span className="text-muted-foreground font-mono">@{entry.revision.slice(0, 12)}</span>
                  {entry.name ? <span>{entry.name}</span> : null}
                  {entry.description ? <span className="text-muted-foreground">{entry.description}</span> : null}
                </li>
              ))}
            </ul>
          ) : (
            <p className="text-muted-foreground">{catalog.reason}</p>
          )}
          <p className="text-muted-foreground">候选改动不属于正式调用目录；本页不提供安装或调用。</p>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">技能调用观测</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          <p className="text-muted-foreground text-xs">
            批量汇总取自报告生成时冻结的 skill_usage，按技能与装载版本分行；分任务统计按当前观测读取，不随报告冻结。
          </p>
          <FrozenUsageBlock usage={projectRetroFrozenSkillUsage(report.skill_usage)} />
          {selections.map((selection) => (
            <UsageBlock
              key={selection.task_id}
              taskId={selection.task_id}
              runId={selection.run_id}
              usage={usageByTask[selection.task_id]}
            />
          ))}
        </CardContent>
      </Card>
    </div>
  );
}
