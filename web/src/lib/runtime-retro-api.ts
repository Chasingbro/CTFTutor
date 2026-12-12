import { http } from "./api";
import type {
  RuntimeRetroBulkResponse,
  RuntimeRetroEligibility,
  RuntimeRetroListResponse,
  RuntimeRetroRecommendationPatch,
  RuntimeRetroReport,
} from "./runtime-retro";

// 运行时复盘（计划 6B）的只读与人工状态接口。
// 没有创建任务、启动/重跑、写技能或执行建议的调用。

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
