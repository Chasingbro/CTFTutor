// CTF Writeup 与候选 flag 人工复核的前端契约：
//   GET  /tasks/{id}/writeup                    -> TaskWriteup
//   POST /tasks/{id}/flag-review/{reviewId}     -> { state }
// 这里的纯函数只负责展示文案与提交前校验，复核结论一律以服务端返回值与
// 人工回填记录为准；前端不推断「通过」，也不代用户向比赛平台提交 flag。

export type FlagReviewState = "pending" | "accepted" | "rejected";

export type FlagReviewDecision = "accepted" | "rejected";

export interface FlagReview {
  id: number;
  state: FlagReviewState;
  candidate: string;
  source: string;
  feedback: string;
  created_at: string;
  reviewed_at?: string;
}

// 历史条目允许省略 candidate：历史回填只关心决定与反馈。
export interface FlagReviewHistoryEntry extends Omit<FlagReview, "candidate"> {
  candidate?: string;
}

export interface TaskWriteup {
  markdown: string;
  mode: string;
  flag_review?: FlagReview;
  flag_review_history?: FlagReviewHistoryEntry[];
}

export interface FlagDecisionBody {
  decision: FlagReviewDecision;
  feedback: string;
}

const FLAG_STATE_LABELS: Record<FlagReviewState, string> = {
  pending: "待人工验证",
  accepted: "平台已通过",
  rejected: "已打回",
};

export function flagReviewStateLabel(state: string): string {
  return FLAG_STATE_LABELS[state as FlagReviewState] ?? state;
}

// accepted / rejected 是终态，界面不得再提交第二次。
export function isPendingFlagReview(review: FlagReview | undefined): boolean {
  return review?.state === "pending";
}

// 打回必须带反馈（解题侧要据此继续），通过不需要反馈。
export function canSubmitFlagDecision(decision: FlagReviewDecision, feedback: string): boolean {
  if (decision === "accepted") return true;
  return feedback.trim().length > 0;
}

// 非法输入返回 null：调用方不得拿空反馈冒充一次提交。
export function buildFlagDecisionBody(decision: FlagReviewDecision, feedback: string): FlagDecisionBody | null {
  const trimmed = feedback.trim();
  if (decision === "rejected" && !trimmed) return null;
  return { decision, feedback: trimmed };
}

export interface FlagReviewErrorInfo {
  status?: number;
  conflict: boolean;
  message: string;
}

// http() 抛出的 Error 带 status。409 表示复核已被别处处理或任务状态已变：
// 只提示刷新，界面不自行改 state。
export function describeFlagReviewError(err: unknown): FlagReviewErrorInfo {
  const e = err as { status?: number; message?: string } | null;
  const status = typeof e?.status === "number" ? e.status : undefined;
  const detail = typeof e?.message === "string" && e.message.trim() ? e.message.trim() : "请求失败";
  if (status === 409) {
    return {
      status,
      conflict: true,
      message: `复核状态已被改变（409：${detail}），请刷新页面查看最新结果；本页不会自行修改状态。`,
    };
  }
  return { status, conflict: false, message: detail };
}

export interface WriteupLoadErrorInfo {
  status?: number;
  pentest: boolean;
  message: string;
}

// writeup 的 409 只来自渗透测试模式（后端不生成 writeup）。这里按实说明并
// 停止轮询，不把任务改成 solve 模式。
export function describeWriteupLoadError(err: unknown): WriteupLoadErrorInfo {
  const e = err as { status?: number; message?: string } | null;
  const status = typeof e?.status === "number" ? e.status : undefined;
  const detail = typeof e?.message === "string" && e.message.trim() ? e.message.trim() : "请求失败";
  if (status === 409) {
    return {
      status,
      pentest: true,
      message: `该任务不生成 CTF Writeup（409：${detail}）。渗透测试任务保持原有边界，不会被强制转成解题模式。`,
    };
  }
  return { status, pentest: false, message: detail };
}

export interface WriteupCopyHint {
  label: string;
  warning: string | null;
}

// 只有正文确实包含候选 flag 时才敢把按钮标成「含flag」；否则照实提示。
export function writeupCopyHint(markdown: string, candidate: string): WriteupCopyHint {
  const flag = candidate.trim();
  if (!flag) return { label: "复制 Writeup", warning: null };
  if (markdown.includes(flag)) return { label: "复制 Writeup（含flag）", warning: null };
  return { label: "复制 Writeup", warning: "当前 Writeup 正文未包含候选 flag，复制后请自行核对" };
}
