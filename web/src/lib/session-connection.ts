import type { Activity } from "./types";

// Session connection display model (docs/plans/2026-12-14-runtime-quality-s1-s6.md §7).
// Connection, activity and task status are three separate facts: a healthy
// connection says nothing about whether the task is running, and the 5s "recent
// activity" window controls only the activity hint, never the connection state.

export type SessionConnectionPhase =
  | "history-loading"
  | "history-error"
  | "subscribing"
  | "connecting"
  | "connected"
  | "reconnecting";

export type SessionConnectionInput = {
  historyLoaded: boolean;
  historyError?: string;
  subscribed: boolean; // EventSource constructed
  open: boolean; // onopen fired and no error since
  everOpened: boolean; // opened at least once → a later drop is "reconnecting"
};

export function sessionConnectionPhase(input: SessionConnectionInput): SessionConnectionPhase {
  if (!input.historyLoaded) return input.historyError ? "history-error" : "history-loading";
  if (!input.subscribed) return "subscribing";
  if (input.open) return "connected";
  return input.everOpened ? "reconnecting" : "connecting";
}

export type ConnectionTone = "muted" | "success" | "warning" | "danger";

export type SessionConnectionView = {
  label: string;
  tone: ConnectionTone;
  live: boolean; // render a pulse dot
  hint: string;
};

export function sessionConnectionView(phase: SessionConnectionPhase): SessionConnectionView {
  switch (phase) {
    case "history-loading":
      return { label: "加载历史", tone: "muted", live: false, hint: "正在读取已存储的会话历史" };
    case "history-error":
      return {
        label: "历史加载失败",
        tone: "danger",
        live: false,
        hint: "历史读取失败，可重试；此时连接状态未知",
      };
    case "subscribing":
      return { label: "准备连接", tone: "muted", live: false, hint: "历史已载入，正在打开实时流" };
    case "connecting":
      return { label: "连接中", tone: "warning", live: false, hint: "正在建立实时连接" };
    case "connected":
      return {
        label: "已连接",
        tone: "success",
        live: true,
        hint: "实时连接正常。长时间无新记录不代表断线或任务停止",
      };
    case "reconnecting":
      return {
        label: "重连中",
        tone: "warning",
        live: false,
        hint: "实时连接中断，正在自动重连；历史仍可见",
      };
  }
}

export type FrameAccounting = {
  isNew: boolean;
  unread: number;
  lastSeq: number;
};

// A high watermark alone cannot distinguish late events from replays.
export function accountFrame(input: {
  key: string;
  activeKey: string;
  unread: number;
  lastSeq: number;
  incomingSeq: number;
  seen?: boolean;
}): FrameAccounting {
  if (input.seen ?? input.incomingSeq <= input.lastSeq) {
    return { isNew: false, unread: input.unread, lastSeq: input.lastSeq };
  }
  return {
    isNew: true,
    unread: input.key === input.activeKey ? 0 : input.unread + 1,
    lastSeq: Math.max(input.lastSeq, input.incomingSeq),
  };
}

// Highest persisted seq in an ascending list, or -1 when the window is empty.
// Used to arm replay detection after a history page is merged.
export function highestSeq(items: readonly Activity[]): number {
  return items.length ? items[items.length - 1].seq : -1;
}
