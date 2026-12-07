import { http } from "./api";
import type { FlagDecisionBody, TaskWriteup } from "./task-flag-review";

// CTF Writeup 与候选 flag 人工回填的接口封装。走 api.ts 的 http() 以带上
// 认证头，避免裸 fetch 丢掉 owner 过滤；回填只写本系统记录，不代用户向
// 比赛平台提交。

export function fetchTaskWriteup(taskId: string | number, signal?: AbortSignal): Promise<TaskWriteup> {
  return http<TaskWriteup>(`/tasks/${encodeURIComponent(String(taskId))}/writeup`, { signal });
}

export function submitFlagDecision(
  taskId: string | number,
  reviewId: number,
  body: FlagDecisionBody,
): Promise<{ state: string }> {
  const path = `/tasks/${encodeURIComponent(String(taskId))}/flag-review/${encodeURIComponent(String(reviewId))}`;
  return http<{ state: string }>(path, { method: "POST", body: JSON.stringify(body) });
}
