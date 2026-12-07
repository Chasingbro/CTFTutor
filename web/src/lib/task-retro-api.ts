import { http } from "./api";
import type { RetroReport, RetroRunsResponse, RetroSkillCatalogResponse, RetroSkillUsage } from "./task-retro";

// 任务复盘 T4 的只读/追加接口封装。只有选择运行、生成报告与两个只读观测入口；
// 没有执行、重试、应用改动或改技能版本的调用。

export interface RetroSkillUsageResponse {
  task_id: number;
  usage: RetroSkillUsage;
  observation_mode?: string;
  production_observed?: boolean;
  limitation?: string;
}

export function retroRuns(taskId: string | number): Promise<RetroRunsResponse> {
  return http<RetroRunsResponse>(`/tasks/${encodeURIComponent(String(taskId))}/retro-runs`);
}

export function retroReport(reportId: number): Promise<RetroReport> {
  return http<RetroReport>(`/task-retros/${encodeURIComponent(String(reportId))}`);
}

export function createRetroReport(selections: { task_id: number; run_id: number | null }[]): Promise<RetroReport> {
  return http<RetroReport>("/task-retros", {
    method: "POST",
    body: JSON.stringify({ selections }),
  });
}

export function retroSkillUsage(taskId: number, runIds: number[]): Promise<RetroSkillUsageResponse> {
  const query = runIds.map((runId) => `run_id=${encodeURIComponent(String(runId))}`).join("&");
  const path = `/tasks/${encodeURIComponent(String(taskId))}/retro-skill-usage`;
  return http<RetroSkillUsageResponse>(query ? `${path}?${query}` : path);
}

export function retroSkillCatalog(): Promise<RetroSkillCatalogResponse> {
  return http<RetroSkillCatalogResponse>("/task-retro-skill-catalog");
}
