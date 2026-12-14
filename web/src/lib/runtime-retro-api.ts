import { http } from "./api";
import type {
  RuntimeRetroBulkResponse,
  RuntimeRetroEligibility,
  RuntimeRetroJudgeStartResponse,
  RuntimeRetroListResponse,
  RuntimeRetroProposalDecisionResponse,
  RuntimeRetroRecommendationPatch,
  RuntimeRetroReport,
} from "./runtime-retro";

// 运行时复盘（计划 6B）的只读与人工状态接口。
// 没有创建任务、启动/重跑、写技能或执行建议的调用。
// Judge（P3-3）三个动作只触发异步分析与人工采纳；落盘状态由后端决定，前端只重读。

export function runtimeRetroEligibility(taskId: string): Promise<RuntimeRetroEligibility> {
  return http<RuntimeRetroEligibility>(`/tasks/${encodeURIComponent(taskId)}/runtime-retro/eligibility`);
}

export function createRuntimeRetros(taskIds: readonly string[]): Promise<RuntimeRetroBulkResponse> {
  return http<RuntimeRetroBulkResponse>("/runtime-retros", {
    method: "POST",
    body: JSON.stringify({ task_ids: taskIds }),
  });
}

export function listRuntimeRetros(): Promise<RuntimeRetroListResponse> {
  return http<RuntimeRetroListResponse>("/runtime-retros");
}

export function runtimeRetroReport(reportId: string): Promise<RuntimeRetroReport> {
  return http<RuntimeRetroReport>(`/runtime-retros/${encodeURIComponent(reportId)}`);
}

// 启动异步 AI 深度复盘：202 表示已排队，409 表示已在运行，503 表示未配置可用 LLM。
export function startRuntimeRetroJudge(reportId: string): Promise<RuntimeRetroJudgeStartResponse> {
  return http<RuntimeRetroJudgeStartResponse>(`/runtime-retros/${encodeURIComponent(reportId)}/judge`, {
    method: "POST",
  });
}

// 采纳提案（KB 落 draft / Skill 入待审队列 / 策略回填）；409 表示 Judge 未完成或提案已处理。
export function adoptRuntimeRetroProposal(
  reportId: string,
  proposalId: string,
): Promise<RuntimeRetroProposalDecisionResponse> {
  return http<RuntimeRetroProposalDecisionResponse>(
    `/runtime-retros/${encodeURIComponent(reportId)}/proposals/${encodeURIComponent(proposalId)}/adopt`,
    { method: "POST" },
  );
}

export function ignoreRuntimeRetroProposal(
  reportId: string,
  proposalId: string,
): Promise<RuntimeRetroProposalDecisionResponse> {
  return http<RuntimeRetroProposalDecisionResponse>(
    `/runtime-retros/${encodeURIComponent(reportId)}/proposals/${encodeURIComponent(proposalId)}/ignore`,
    { method: "POST" },
  );
}

export function patchRuntimeRetroRecommendation(
  reportId: string,
  key: string,
  patch: RuntimeRetroRecommendationPatch,
): Promise<{ ok: boolean }> {
  return http<{ ok: boolean }>(
    `/runtime-retros/${encodeURIComponent(reportId)}/recommendations/${encodeURIComponent(key)}`,
    { method: "PATCH", body: JSON.stringify(patch) },
  );
}
