"use client";

import { create } from "zustand";

export type AgentHubView = "connections" | "session" | "dispatch";

interface AgentHubOpenOptions {
  view?: AgentHubView;
  connectionId?: number | null;
  sessionId?: number | null;
}

interface AgentHubState {
  open: boolean;
  view: AgentHubView;
  connectionId: number | null;
  sessionId: number | null;
  openDrawer: (opts?: AgentHubOpenOptions) => void;
  closeDrawer: () => void;
  setView: (view: AgentHubView) => void;
  setConnectionId: (id: number | null) => void;
  setSessionId: (id: number | null) => void;
}

// 全局抽屉状态：任意页面（题库/题目详情）都可唤出 Agent 平台面板派题。
export const useAgentHubStore = create<AgentHubState>((set) => ({
  open: false,
  view: "connections",
  connectionId: null,
  sessionId: null,
  openDrawer: (opts) =>
    set({
      open: true,
      view: opts?.view ?? "connections",
      connectionId: opts?.connectionId ?? null,
      sessionId: opts?.sessionId ?? null,
    }),
  closeDrawer: () => set({ open: false }),
  setView: (view) => set({ view }),
  setConnectionId: (connectionId) => set({ connectionId }),
  setSessionId: (sessionId) => set({ sessionId }),
}));
