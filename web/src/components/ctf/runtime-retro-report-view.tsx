"use client";

import * as React from "react";

import Link from "next/link";

import { AlertTriangle, CheckCircle2, ClipboardList, Loader2, RefreshCw, Sparkles, XCircle } from "lucide-react";

import { MultistageEfficiencyAuditCard } from "@/components/ctf/challenge-vault-panel";
import { SavedStudyMaterials, StudyReview } from "@/components/ctf/study-panel";
import { IssueList } from "./study-issues";
import { RetroQuality } from "@/components/ctf/retro-quality";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  adoptionStateLabel,
  coverageNotice,
  evidenceCategoryLabel,
  evidenceKey,
  evidencePointLabel,
  evidenceStateLabel,
  judgeProposalDecision,
  judgeRejectedFieldsNotice,
  judgeShouldPoll,
  judgeStatusLabel,
  kbProposalKindLabel,
  normalizeRuntimeRetroCoverage,
  proposalDecisionLabel,
  RUNTIME_RETRO_EVIDENCE_WINDOW_NOTE,
  RUNTIME_RETRO_JUDGE_POLL_INTERVAL_MS,
  strategyKeyLabel,
  strategyValueLabel,
  type RuntimeRetroJudgeDecision,
  verificationStateLabel,
} from "@/lib/runtime-retro";
import {
  adoptRuntimeRetroProposal,
  ignoreRuntimeRetroProposal,
  patchRuntimeRetroRecommendation,
  runtimeRetroReport,
  startRuntimeRetroJudge,
} from "@/lib/runtime-retro-api";
import {
  createReportController,
  initialReportView,
  JUDGE_BUSY_KEY,
  proposalBusyKey,
  type ReportViewSnapshot,
} from "@/lib/runtime-retro-controllers";

function verificationBadgeVariant(state: string): "default" | "secondary" | "destructive" {
  if (state === "verified") return "default";
  if (state === "failed") return "destructive";
  return "secondary";
}

function judgeBadgeVariant(status: string): "default" | "secondary" | "destructive" | "outline" {
  if (status === "done") return "default";
  if (status === "failed") return "destructive";
  if (status === "queued" || status === "running") return "secondary";
  return "outline";
}

// 一类提案一个分组；没有内容的分组整块不渲染，避免空标题占位。
function ProposalSection({
  title,
  count,
  children,
}: {
  title: string;
  count: number;
  children: React.ReactNode;
}) {
  if (count === 0) return null;
  return (
    <div className="border-t first:border-t-0">
      <div className="bg-muted/20 px-2.5 py-1 font-medium text-[11px] text-muted-foreground">
        {title} <span>({count})</span>
      </div>
      <div className="divide-y">{children}</div>
    </div>
  );
}

// 单条提案：已决策只读展示状态与落盘结果，未决策才给「采纳落盘 / 忽略」。
function JudgeProposalRow({
  title,
  meta,
  body,
  decision,
  busy,
  disabled,
  onAdopt,
  onIgnore,
  study,
}: {
  study?: React.ReactNode;
  title: string;
  meta?: string;
  body: string;
  decision: RuntimeRetroJudgeDecision | null;
  busy: boolean;
  disabled: boolean;
  onAdopt: () => void;
  onIgnore: () => void;
}) {
  const decided = decision !== null;
  return (
    <div className="flex flex-col gap-1.5 px-2.5 py-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium">{title}</span>
        <div className="flex items-center gap-1.5">
          {meta ? (
            <Badge variant="outline" className="text-[10px]">
              {meta}
            </Badge>
          ) : null}
          {decision ? (
            <Badge variant={decision.state === "adopted" ? "default" : "secondary"} className="text-[10px]">
              提案 {proposalDecisionLabel(decision.state)}
            </Badge>
          ) : null}
        </div>
      </div>
      <p className="whitespace-pre-wrap break-words text-muted-foreground">{body}</p>
      <div className="flex flex-wrap items-center gap-1.5">
        <Button size="sm" className="h-6 gap-1 px-2 text-[11px]" disabled={disabled || decided} onClick={onAdopt}>
          {busy ? <Loader2 className="size-3 animate-spin" /> : <CheckCircle2 className="size-3" />} {study ? "提交原审核流程" : "采纳落盘"}
        </Button>
        <Button
          size="sm"
          variant="outline"
          className="h-6 gap-1 px-2 text-[11px]"
          disabled={disabled || decided}
          onClick={onIgnore}
        >
          <XCircle className="size-3" /> 忽略
        </Button>
        {!decided && study}
        {decision?.result?.node_id ? (
          <span className="text-[11px] text-muted-foreground">
            {decision.result.kind === "study" ? "个人资料" : "落盘节点"} {decision.result.node_id}
            {decision.result.status ? ` · ${decision.result.status}` : ""}
          </span>
        ) : null}
      </div>
    </div>
  );
}

export interface RuntimeRetroReportViewProps {
  reportId: string | null;
}

// 系统复盘中心与任务详情复盘页签共用的报告视图。
// 报告 ID 是唯一身份；切换报告后，旧报告的 PATCH 响应由控制器代次校验丢弃，
// 不触发重载、不写旧错误或 busy。采纳与验证是两条独立的人工状态。
export function RuntimeRetroReportView({ reportId }: RuntimeRetroReportViewProps) {
  const [snapshot, setSnapshot] = React.useState<ReportViewSnapshot>(initialReportView);
  const [controller] = React.useState(() =>
    createReportController(
      {
        getReport: runtimeRetroReport,
        patchRecommendation: patchRuntimeRetroRecommendation,
        startJudge: startRuntimeRetroJudge,
        adoptProposal: adoptRuntimeRetroProposal,
        ignoreProposal: ignoreRuntimeRetroProposal,
      },
      setSnapshot,
    ),
  );

  React.useEffect(() => {
    controller.select(reportId ?? "");
  }, [controller, reportId]);

  const { report, loading, error, actionError, busyKey, judging, judgeError } = snapshot;
  const anyBusy = busyKey !== "";

  // Judge 处于排队/生成中时每 3 秒重读一次报告（同 solve-run-panel 的轮询写法）；
  // done/failed/none 立即停轮询，刷新建议等动作忙时由控制器自行忽略。
  const judgePolling = judgeShouldPoll(report?.judge?.status ?? "none");
  const pollJudge = React.useCallback(() => {
    controller.refresh();
  }, [controller]);

  React.useEffect(() => {
    if (!judgePolling) return;
    const timer = setInterval(pollJudge, RUNTIME_RETRO_JUDGE_POLL_INTERVAL_MS);
    return () => clearInterval(timer);
  }, [judgePolling, pollJudge]);

  if (!reportId) {
    return (
      <div className="rounded border p-6 text-center text-muted-foreground text-xs">
        选择一条复盘报告查看快照、证据与建议。
      </div>
    );
  }

  if (loading && !report) {
    return (
      <div className="flex items-center gap-2 py-8 text-muted-foreground text-xs">
        <Loader2 className="size-4 animate-spin" /> 正在读取复盘报告…
      </div>
    );
  }

  if (error && !report) {
    return (
      <div className="flex flex-wrap items-center justify-between gap-2 rounded border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive text-xs">
        <span>{error}</span>
        <Button size="sm" variant="outline" className="h-6 gap-1 px-2 text-[11px]" onClick={() => controller.refresh()}>
          <RefreshCw className="size-3" /> 重试
        </Button>
      </div>
    );
  }

  if (!report || String(report.id) !== snapshot.reportId) return null;

  const hasEvidence = report.evidence.length > 0;
  const insufficient = report.evidence_state === "insufficient" || !hasEvidence;
  const coverageInfo = coverageNotice(normalizeRuntimeRetroCoverage(report.coverage));

  // Judge 数据全部来自服务端快照：payload 只在 done 时有值，decisions 决定提案是否还能操作。
  const judge = report.judge;
  const judgeStatus = judge?.status ?? "none";
  const judgePayload = judge?.payload ?? null;
  const rootCauses = judgePayload?.root_causes ?? [];
  const kbProposals = judgePayload?.kb_proposals ?? [];
  const skillProposals = judgePayload?.skill_proposals ?? [];
  const strategyProposals = judgePayload?.strategy_proposals ?? [];
  const proposalCount = kbProposals.length + skillProposals.length + strategyProposals.length;
  const rejectedNotice = judgeRejectedFieldsNotice(judgePayload?.rejected_fields);

  return (
    <div className="flex flex-col gap-3 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="inline-flex items-center gap-1 font-medium">
            <ClipboardList className="size-3.5" /> 复盘报告 #{report.id}
          </span>
          <Link
            className="text-muted-foreground hover:underline"
            href={`/ctf/challenges/detail?id=${encodeURIComponent(String(report.task_id))}&sub=retro`}
          >
            任务 #{report.task_id}
          </Link>
          <Badge variant={insufficient ? "destructive" : "secondary"} className="text-[10px]">
            {evidenceStateLabel(report.evidence_state)}
          </Badge>
          <StatusBadge domain="task" value={report.task_status} />
          <span className="text-muted-foreground">
            {report.created_at ? new Date(report.created_at).toLocaleString() : "时间未知"}
          </span>
        </div>
        <Button
          size="sm"
          variant="outline"
          className="h-6 gap-1 px-2 text-[11px]"
          onClick={() => controller.refresh()}
          disabled={loading || anyBusy}
        >
          {loading ? <Loader2 className="size-3 animate-spin" /> : <RefreshCw className="size-3" />} 刷新
        </Button>
      </div>

      {error ? (
        <div className="rounded border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive">{error}</div>
      ) : null}

      {judgeStatus === "done" ? (
        <SavedStudyMaterials key={report.id + ":" + Object.keys(judge?.decisions ?? {}).length} reportId={report.id} task={report.task_id} />
      ) : <IssueList key={"issues-"+report.id} task={report.task_id} report={report.id} />}
      <RetroQuality key={report.id} reportId={report.id} taskId={report.task_id} />

      {insufficient ? (
        <div className="flex items-start gap-2 rounded border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-amber-700 dark:text-amber-400">
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
          <span>证据不足：冻结快照里没有可验证条目，不产生确定诊断，也不从原始轨迹补齐。</span>
        </div>
      ) : null}

      {hasEvidence && coverageInfo.tone === "warning" ? (
        <div className="flex items-start gap-2 rounded border border-amber-500/40 bg-amber-500/10 px-3 py-2 font-medium text-amber-800 dark:text-amber-300">
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
          <span>{coverageInfo.text}</span>
        </div>
      ) : null}

      <div className="rounded border">
        <div className="border-b bg-muted/30 px-2.5 py-1.5 font-medium">
          证据来源 <span className="text-muted-foreground">({report.evidence.length})</span>
        </div>
        <div className="border-b px-2.5 py-1.5 text-[11px] text-muted-foreground">
          {RUNTIME_RETRO_EVIDENCE_WINDOW_NOTE}
        </div>
        {hasEvidence && coverageInfo.tone === "info" ? (
          <div className="border-b px-2.5 py-1.5 text-[11px] text-muted-foreground">{coverageInfo.text}</div>
        ) : null}
        {!hasEvidence ? (
          <div className="px-2.5 py-2 text-muted-foreground">证据不足：快照未包含任务事件编号。</div>
        ) : (
          <div className="divide-y">
            {report.evidence.map((item, index) => (
              <div
                key={evidenceKey(item, index)}
                className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5"
              >
                <span className={item.event_id ? "font-mono" : "text-muted-foreground"}>
                  {evidencePointLabel(item)}
                </span>
                <span className="text-muted-foreground">{evidenceCategoryLabel(item)}</span>
                <Badge variant="outline" className="h-4 px-1 text-[10px]">
                  ×{item.count}
                </Badge>
              </div>
            ))}
          </div>
        )}
      </div>

      <MultistageEfficiencyAuditCard taskId={report.task_id} />

      <div className="rounded border">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-2.5 py-1.5">
          <span className="flex flex-wrap items-center gap-1.5 font-medium">
            AI 深度复盘
            <Badge variant={judgeBadgeVariant(judgeStatus)} className="text-[10px]">
              {judgeStatusLabel(judgeStatus)}
            </Badge>
            {judge?.updated_at ? (
              <span className="font-normal text-[11px] text-muted-foreground">
                {new Date(judge.updated_at).toLocaleString()}
              </span>
            ) : null}
          </span>
          <Button
            size="sm"
            className="h-6 gap-1 px-2 text-[11px]"
            onClick={() => void controller.startJudge()}
            disabled={anyBusy || judgePolling}
          >
            {busyKey === JUDGE_BUSY_KEY ? (
              <Loader2 className="size-3 animate-spin" />
            ) : (
              <Sparkles className="size-3" />
            )}
            {judging ? "启动中…" : judgePolling ? "AI 分析中…" : "启动 AI 深度复盘（LLM Judge）"}
          </Button>
        </div>
        {judgeError ? (
          <div className="border-b border-destructive/40 bg-destructive/10 px-2.5 py-1.5 text-destructive">
            {judgeError}
          </div>
        ) : null}
        {judgeStatus === "failed" ? (
          <div className="flex items-start gap-2 border-b border-destructive/40 bg-destructive/10 px-2.5 py-1.5 text-destructive">
            <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
            <span>AI 复盘失败：{judge?.error ? judge.error : "原因未知，可重试启动"}</span>
          </div>
        ) : null}
        <div className="px-2.5 py-1.5 text-[11px] text-muted-foreground">
          原审核流程保留草稿与待审队列。另存为个人资料时，仅保存概念正文或 Skill 学习摘要，不改写已发布内容。
        </div>
      </div>

      <div className="rounded border">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-2.5 py-1.5">
          <span className="font-medium">
            根因诊断 <span className="text-muted-foreground">({rootCauses.length})</span>
          </span>
          {judgePayload ? (
            <span className="text-muted-foreground">
              {judgePayload.model ? `模型 ${judgePayload.model}` : "模型未知"}
              {typeof judgePayload.evidence_bytes === "number"
                ? ` · 证据 ${judgePayload.evidence_bytes} 字节`
                : ""}
              {judgePayload.generated_at ? ` · ${new Date(judgePayload.generated_at).toLocaleString()}` : ""}
            </span>
          ) : null}
        </div>
        {rootCauses.length === 0 ? (
          <div className="px-2.5 py-2 text-muted-foreground">
            暂无根因诊断{judgePolling ? "（AI 正在生成，完成后自动刷新）" : ""}
          </div>
        ) : (
          <div className="divide-y">
            {rootCauses.map((rootCause, index) => (
              <div key={rootCause.id || `root-cause-${index}`} className="flex flex-col gap-1 px-2.5 py-2">
                <span className="font-medium">{rootCause.summary}</span>
                {rootCause.detail ? (
                  <p className="whitespace-pre-wrap break-words text-muted-foreground">{rootCause.detail}</p>
                ) : null}
                {(rootCause.evidence ?? []).length > 0 ? (
                  <div className="flex flex-wrap items-center gap-1">
                    <span className="text-[11px] text-muted-foreground">证据引用：</span>
                    {(rootCause.evidence ?? []).map((ref, refIndex) => (
                      <Badge
                        key={`${rootCause.id}-${ref}-${refIndex}`}
                        variant="outline"
                        className="h-4 px-1 font-mono text-[10px]"
                      >
                        {ref}
                      </Badge>
                    ))}
                  </div>
                ) : null}
              </div>
            ))}
          </div>
        )}
      </div>

      <div className="rounded border">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-2.5 py-1.5">
          <span className="font-medium">
            落地提案 <span className="text-muted-foreground">({proposalCount})</span>
          </span>
          <span className="text-muted-foreground">个人资料与原采纳流程二选一，确认后不可重复处理</span>
        </div>
        {rejectedNotice ? (
          <div className="border-b px-2.5 py-1.5 text-[11px] text-amber-700 dark:text-amber-400">
            {rejectedNotice}
          </div>
        ) : null}
        {proposalCount === 0 ? (
          <div className="px-2.5 py-2 text-muted-foreground">
            暂无落地提案{judgePolling ? "（AI 正在生成，完成后自动刷新）" : ""}
          </div>
        ) : (
          <div>
            <ProposalSection title="知识库节点" count={kbProposals.length}>
              {kbProposals.map((proposal) => (
                <JudgeProposalRow
                  key={`kb-${proposal.id}`}
                  title={proposal.name}
                  meta={`${proposal.category} · ${kbProposalKindLabel(proposal.kind)}`}
                  body={proposal.content}
                  study={proposal.kind === "concept" && <StudyReview key={report.id + proposal.id} reportId={report.id} pid={proposal.id} disabled={anyBusy} onSaved={()=>controller.refresh()} />}
                  decision={judgeProposalDecision(judge, proposal.id)}
                  busy={busyKey === proposalBusyKey(proposal.id)}
                  disabled={anyBusy}
                  onAdopt={() => void controller.adoptProposal(proposal.id)}
                  onIgnore={() => void controller.ignoreProposal(proposal.id)}
                />
              ))}
            </ProposalSection>
            <ProposalSection title="Skill 修订" count={skillProposals.length}>
              {skillProposals.map((proposal) => (
                <JudgeProposalRow
                  key={`skill-${proposal.id}`}
                  title={proposal.skill_name}
                  meta={proposal.section}
                  study={proposal.patch_summary && <StudyReview key={report.id + proposal.id} reportId={report.id} pid={proposal.id} disabled={anyBusy} onSaved={()=>controller.refresh()} />}
                  body={`摘要：${proposal.patch_summary}\n补丁：${proposal.patch}`}
                  decision={judgeProposalDecision(judge, proposal.id)}
                  busy={busyKey === proposalBusyKey(proposal.id)}
                  disabled={anyBusy}
                  onAdopt={() => void controller.adoptProposal(proposal.id)}
                  onIgnore={() => void controller.ignoreProposal(proposal.id)}
                />
              ))}
            </ProposalSection>
            <ProposalSection title="策略调优" count={strategyProposals.length}>
              {strategyProposals.map((proposal) => (
                <JudgeProposalRow
                  key={`strategy-${proposal.id}`}
                  title={strategyKeyLabel(proposal.key)}
                  meta={strategyValueLabel(proposal.value)}
                  body={`理由：${proposal.reason}`}
                  decision={judgeProposalDecision(judge, proposal.id)}
                  busy={busyKey === proposalBusyKey(proposal.id)}
                  disabled={anyBusy}
                  onAdopt={() => void controller.adoptProposal(proposal.id)}
                  onIgnore={() => void controller.ignoreProposal(proposal.id)}
                />
              ))}
            </ProposalSection>
          </div>
        )}
      </div>

      <div className="rounded border">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-2.5 py-1.5">
          <span className="font-medium">
            建议 <span className="text-muted-foreground">({report.recommendations.length})</span>
          </span>
          <span className="text-muted-foreground">仅人工记录采纳与验证，不写回技能或执行建议</span>
        </div>
        {actionError ? (
          <div className="border-b border-destructive/40 bg-destructive/10 px-2.5 py-1.5 text-destructive">
            {actionError}
          </div>
        ) : null}
        {report.recommendations.length === 0 ? (
          <div className="px-2.5 py-2 text-muted-foreground">本次快照没有建议。</div>
        ) : (
          <div className="divide-y">
            {report.recommendations.map((recommendation) => {
              const busy = busyKey === recommendation.key;
              const adopted = recommendation.adoption_state === "adopted";
              return (
                <div key={recommendation.key} className="flex flex-col gap-2 px-2.5 py-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="font-medium">{recommendation.title}</span>
                    <div className="flex items-center gap-1.5">
                      <Badge variant="outline" className="text-[10px]">
                        采纳 {adoptionStateLabel(recommendation.adoption_state)}
                      </Badge>
                      <Badge
                        variant={verificationBadgeVariant(recommendation.verification_state)}
                        className="text-[10px]"
                      >
                        验证 {verificationStateLabel(recommendation.verification_state)}
                      </Badge>
                    </div>
                  </div>
                  <div>
                    <span className="text-muted-foreground">建议：</span>
                    <p className="whitespace-pre-wrap break-words">{recommendation.action}</p>
                  </div>
                  <div>
                    <span className="text-muted-foreground">验证方式：</span>
                    <p className="whitespace-pre-wrap break-words">{recommendation.verification}</p>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    {recommendation.adoption_state === "pending" ? (
                      <>
                        <Button
                          size="sm"
                          className="h-6 gap-1 px-2 text-[11px]"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { adoption_state: "adopted" })
                          }
                        >
                          {busy ? <Loader2 className="size-3 animate-spin" /> : <CheckCircle2 className="size-3" />}{" "}
                          采纳
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          className="h-6 gap-1 px-2 text-[11px]"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { adoption_state: "rejected" })
                          }
                        >
                          <XCircle className="size-3" /> 驳回
                        </Button>
                      </>
                    ) : null}
                    {recommendation.adoption_state === "rejected" ? (
                      <Button
                        size="sm"
                        variant="outline"
                        className="h-6 px-2 text-[11px]"
                        disabled={anyBusy}
                        onClick={() =>
                          void controller.updateRecommendation(recommendation, { adoption_state: "pending" })
                        }
                      >
                        重新考虑
                      </Button>
                    ) : null}
                    {adopted ? (
                      <>
                        <Button
                          size="sm"
                          variant={recommendation.verification_state === "verified" ? "secondary" : "outline"}
                          className="h-6 gap-1 px-2 text-[11px]"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { verification_state: "verified" })
                          }
                        >
                          标记验证通过
                        </Button>
                        <Button
                          size="sm"
                          variant={recommendation.verification_state === "failed" ? "destructive" : "outline"}
                          className="h-6 px-2 text-[11px]"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { verification_state: "failed" })
                          }
                        >
                          标记验证失败
                        </Button>
                        {recommendation.verification_state !== "unverified" ? (
                          <Button
                            size="sm"
                            variant="ghost"
                            className="h-6 px-2 text-[11px]"
                            disabled={anyBusy}
                            onClick={() =>
                              void controller.updateRecommendation(recommendation, { verification_state: "unverified" })
                            }
                          >
                            重置验证
                          </Button>
                        ) : null}
                        <Button
                          size="sm"
                          variant="ghost"
                          className="h-6 px-2 text-[11px] text-muted-foreground"
                          disabled={anyBusy}
                          onClick={() =>
                            void controller.updateRecommendation(recommendation, { adoption_state: "pending" })
                          }
                        >
                          取消采纳
                        </Button>
                      </>
                    ) : null}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      <p className="text-muted-foreground text-[11px]">
        快照基于任务内已提交证据冻结；此处不会恢复任务、重新运行或写入知识库。
      </p>
    </div>
  );
}
