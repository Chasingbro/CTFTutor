"use client";

import { create } from "zustand";

import type { WindowsConnectionPayload } from "@/components/ctf/agent-hub/connector-quick-add-state";
import { http } from "@/lib/api";
import type { LLMProfile } from "@/lib/types";

export type AgentHubView = "connections" | "session" | "dispatch";

interface AgentHubOpenOptions {
  view?: AgentHubView;
  connectionId?: number | null;
  sessionId?: number | null;
}

// 已配对的 Windows 电脑（平台侧 DTO，与 db.AgentConnector 对齐；不含 token）。
export interface AgentConnector {
  id: number;
  label: string;
  hostname: string;
  os: string;
  version: string;
  deployment_fingerprint: string;
  token_hint?: string;
  status: string;
  last_seen_at?: string | null;
  created_at?: string;
}

// 短时配对信息：只在生成时显示一次，不写日志、不进 URL。
export interface ConnectorPairing {
  code: string;
  expires_at: string;
  deployment_fingerprint?: string;
}

// 发现项（与 db.AgentDiscoveredClient 对齐）：argv 来自本机发现结果，前端只读不展示。
export interface AgentDiscoveredClient {
  id: number;
  connector_id: number;
  client_key: string;
  runtime_kind: string;
  label: string;
  version: string;
  identity_sha256?: string;
  argv?: unknown;
  status: string;
  // state 是可运行性（discovered/unsupported/version_unavailable），与 status 生命周期分开。
  state?: string;
  reason?: string;
  discovered_at?: string;
  updated_at?: string;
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

  // —— Windows 连接器：发现 → 配置 → 添加 ——
  // 所有请求集中在 store：错误按「哪一步 + 哪个路径 + 状态码」可定位，
  // 后端未实现时置 backendAvailable=false 并由界面显示「后端未启用」，不抛给渲染层。
  connectors: AgentConnector[];
  connectorsLoading: boolean;
  connectorsError: string;
  backendAvailable: boolean;
  pairing: ConnectorPairing | null;
  pairingBusy: boolean;
  pairingError: string;
  discoveries: Record<number, AgentDiscoveredClient[]>;
  discoveryLoading: boolean;
  discoveryError: string;
  profiles: LLMProfile[];
  profilesLoading: boolean;
  profilesError: string;
  addBusy: boolean;
  addError: string;
  loadConnectors: () => Promise<void>;
  createPairing: () => Promise<void>;
  loadDiscoveries: (connectorId: number) => Promise<void>;
  requestDiscover: (connectorId: number) => Promise<void>;
  loadProfiles: () => Promise<void>;
  addWindowsConnection: (payload: WindowsConnectionPayload) => Promise<number | null>;
}

interface HttpErrorLike {
  status?: number;
}

function httpStatus(err: unknown): number | undefined {
  return (err as HttpErrorLike | null)?.status;
}

// 后端接口尚未落地时（404/501）是「未启用」而不是页面故障。
function backendMissing(err: unknown): boolean {
  const status = httpStatus(err);
  return status === 404 || status === 501;
}

function describeError(scope: string, path: string, err: unknown): string {
  const status = httpStatus(err);
  const detail = err instanceof Error ? err.message : "未知错误";
  return status ? `${scope}（${path} → ${status}）：${detail}` : `${scope}（${path}）：${detail}`;
}

async function fetchConnectors(): Promise<AgentConnector[]> {
  const res = await http<{ items?: AgentConnector[] }>("/agenthub/connectors");
  return res.items ?? [];
}

async function fetchDiscoveries(connectorId: number): Promise<AgentDiscoveredClient[]> {
  const res = await http<{ items?: AgentDiscoveredClient[] }>(`/agenthub/connectors/${connectorId}/discoveries`);
  return res.items ?? [];
}

// 全局抽屉状态：任意页面（题库/题目详情）都可唤出 Agent 平台面板派题。
export const useAgentHubStore = create<AgentHubState>((set, get) => ({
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

  connectors: [],
  connectorsLoading: false,
  connectorsError: "",
  backendAvailable: true,
  pairing: null,
  pairingBusy: false,
  pairingError: "",
  discoveries: {},
  discoveryLoading: false,
  discoveryError: "",
  profiles: [],
  profilesLoading: false,
  profilesError: "",
  addBusy: false,
  addError: "",

  loadConnectors: async () => {
    set({ connectorsLoading: true, connectorsError: "" });
    try {
      const items = await fetchConnectors();
      set({ connectors: items, connectorsLoading: false, backendAvailable: true });
    } catch (err) {
      set({
        connectorsLoading: false,
        connectorsError: backendMissing(err) ? "" : describeError("读取已配对电脑失败", "/agenthub/connectors", err),
        backendAvailable: !backendMissing(err),
      });
    }
  },

  createPairing: async () => {
    set({ pairingBusy: true, pairingError: "" });
    try {
      const res = await http<ConnectorPairing>("/agenthub/connectors/pairing", { method: "POST" });
      set({ pairing: res, pairingBusy: false, backendAvailable: true });
    } catch (err) {
      set({
        pairingBusy: false,
        pairingError: backendMissing(err)
          ? "后端未启用配对接口"
          : describeError("生成配对码失败", "/agenthub/connectors/pairing", err),
        backendAvailable: !backendMissing(err),
      });
    }
  },

  loadDiscoveries: async (connectorId) => {
    set({ discoveryLoading: true, discoveryError: "" });
    try {
      const items = await fetchDiscoveries(connectorId);
      set((prev) => ({
        discoveries: { ...prev.discoveries, [connectorId]: items },
        discoveryLoading: false,
      }));
    } catch (err) {
      set({
        discoveryLoading: false,
        discoveryError: backendMissing(err)
          ? "后端未启用发现接口"
          : describeError("读取发现结果失败", `/agenthub/connectors/${connectorId}/discoveries`, err),
      });
    }
  },

  requestDiscover: async (connectorId) => {
    set({ discoveryLoading: true, discoveryError: "" });
    let requestError = "";
    try {
      await http(`/agenthub/connectors/${connectorId}/discover`, { method: "POST" });
    } catch (err) {
      // 本机离线/未响应是可定位失败；仍尝试读取上一次结果。
      requestError = backendMissing(err)
        ? "后端未启用发现接口"
        : describeError("请求本机发现失败", `/agenthub/connectors/${connectorId}/discover`, err);
    }
    // 发现是异步下发的：先取一次已有结果，用户可再点刷新。
    const items = await fetchDiscoveries(connectorId).catch(() => null);
    set((prev) => ({
      discoveryLoading: false,
      discoveryError: requestError,
      discoveries: items ? { ...prev.discoveries, [connectorId]: items } : prev.discoveries,
    }));
  },

  loadProfiles: async () => {
    if (get().profilesLoading) return;
    set({ profilesLoading: true, profilesError: "" });
    try {
      const res = await http<{ profiles?: LLMProfile[] }>("/llm/profiles");
      set({ profiles: res.profiles ?? [], profilesLoading: false });
    } catch (err) {
      set({ profilesLoading: false, profilesError: describeError("读取 LLM 配置失败", "/llm/profiles", err) });
    }
  },

  addWindowsConnection: async (payload) => {
    if (get().addBusy) return null;
    set({ addBusy: true, addError: "" });
    try {
      const res = await http<{ connection_id?: number; id?: number }>("/agenthub/connections/windows", {
        method: "POST",
        body: JSON.stringify(payload),
      });
      const id = res.connection_id ?? res.id ?? null;
      set({ addBusy: false });
      return id;
    } catch (err) {
      set({
        addBusy: false,
        addError: backendMissing(err)
          ? "后端未启用 Windows 连接接口"
          : describeError("添加连接失败", "/agenthub/connections/windows", err),
      });
      return null;
    }
  },
}));
