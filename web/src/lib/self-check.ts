import type { SelfCheckKind, SelfCheckService, SelfCheckStatus } from "./types";

const STATUS_LABELS: Record<SelfCheckStatus, string> = {
  starting: "启动中",
  ok: "正常",
  stale: "心跳超时",
  error: "错误",
  degraded: "降级",
  completed: "已完成",
  disabled: "已停用",
  not_started: "未启动",
  not_configured: "未配置",
};

export function selfCheckStatusLabel(status: SelfCheckStatus): string {
  return STATUS_LABELS[status] ?? status;
}

export function selfCheckTone(status: SelfCheckStatus): "ok" | "warn" | "danger" | "muted" {
  if (status === "ok" || status === "completed") return "ok";
  if (status === "starting") return "warn";
  if (status === "stale" || status === "degraded") return "warn";
  if (status === "error") return "danger";
  return "muted";
}

export function overallSelfCheckLabel(overall?: string): string {
  if (!overall) return "未知";
  if (overall === "healthy") return "正常";
  if (overall === "degraded") return "降级";
  if (overall === "blocked") return "阻塞";
  return overall;
}

export function formatUptime(seconds?: number): string {
  if (typeof seconds !== "number" || !Number.isFinite(seconds)) return "未知";
  const s = Math.max(0, Math.floor(seconds));
  const days = Math.floor(s / 86400);
  const hours = Math.floor((s % 86400) / 3600);
  const minutes = Math.floor((s % 3600) / 60);
  const secs = s % 60;
  if (days > 0) return `${days} 天 ${hours} 小时`;
  if (hours > 0) return `${hours} 小时 ${minutes} 分`;
  if (minutes > 0) return `${minutes} 分 ${secs} 秒`;
  return `${secs} 秒`;
}

const BACKGROUND_KINDS = new Set<SelfCheckKind>(["interval", "resident", "oneshot", "ondemand"]);

export function groupSelfCheckServices(services: SelfCheckService[]): {
  background: SelfCheckService[];
  dependencies: SelfCheckService[];
} {
  return {
    background: services.filter((s) => BACKGROUND_KINDS.has(s.kind)),
    dependencies: services.filter((s) => s.kind === "dependency"),
  };
}
