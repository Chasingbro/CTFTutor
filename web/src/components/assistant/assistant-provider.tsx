"use client";

// 全局填表副驾容器（P2）：P1 的注册表/目标选择/提案审核升级为真实对接
// /api/sidebar-assistant——会话列表/新建/删除、消息（clientMessageId 幂等）、
// 图片上传/删除、run 取消、SSE 事件流消费与断点重连。
// 提案/撤销/草稿恢复仍仅存内存：硬刷新丢失，旧 instanceId 不自动恢复。

import * as React from "react";

import {
  eventErrorText,
  extractProposalPayload,
  extractProposalSources,
  type ProposalSource,
  proposalAdmissible,
  proposalApplyGate,
  proposalApplyState,
  type RunTerminalOutcome,
  reduceToolActivities,
  runFinishedOutcome,
  runTextOf,
  type SendMessageInput,
  SidebarAPIError,
  type SidebarConversation,
  type SidebarEventEnvelope,
  type SidebarImage,
  type SidebarMessage,
  selectableByDefault,
  sidebarAssistant,
  streamRunEvents,
  type ToolActivityCard,
} from "@/lib/sidebar-assistant";

import type { ApprovedPatch, FieldValue, FormAdapter, FormField, FormTarget } from "./form-contract";
import { buildUndo, checkPatch, selectTarget, type TargetRegistration, type UndoSnapshot } from "./form-state";

export type PendingProposalField = {
  fieldId: string;
  label: string;
  type: "string" | "number" | "boolean" | "enum" | "array" | "object";
  originalValue: FieldValue;
  suggestedValue: FieldValue;
  sourceIds: string[];
  basis: "extracted" | "transformed" | "inferred" | "user_edited";
  /** 用户逐字段勾选，默认「依据明确且不覆盖非空值」（selectableByDefault）。 */
  selected: boolean;
};

export type PendingProposal = {
  id: string;
  runId: string;
  target: FormTarget;
  baseRevision: string;
  fields: PendingProposalField[];
  /** 后端为本提案登记的来源（脱敏位置/类型/摘录）；提案卡据此渲染来源链。 */
  sources: ProposalSource[];
  /** 应用/丢弃回执是否已成功送达服务端；失败可重试。 */
  receiptState: "idle" | "sending" | "sent" | "failed";
  /**
   * 所属 run 已到 cancelled/failed 终态：提案作废，不可应用（SFA-P3-05）。
   * run 仍在运行或已 completed 时为 false；completed 才允许应用。
   */
  stale: boolean;
  /**
   * 所属 run 尚未到 completed（运行中/终态记账缺失）：提案暂不可应用（SFA-P3-05）。
   * 与 stale 互斥；completed 时两者皆 false。
   */
  runPending: boolean;
};

export type ApplyOutcome = { ok: true; revision: string } | { ok: false; reason: string };

export type TextActivityItem = { seq: number; text: string };

export type ChatMessage =
  | { role: "user"; id: string; text: string; imageIds: string[]; pending?: boolean }
  | { role: "assistant"; id: string; text: string };

export type AssistantStatus = "idle" | "queued" | "running" | "failed" | "cancelled";

export type ReceiptOutcome = "sent" | "failed";

type AssistantContextValue = {
  /** 当前生效目标（显式聚焦，被更高层模态压住时让位给模态）；无注册时为 null。 */
  activeTarget: FormTarget | null;
  /** 用户显式聚焦的实例；null 表示跟随目标选择优先级。 */
  focusedInstanceId: string | null;
  /** 侧栏是否展开。 */
  open: boolean;
  /** 当前会话与服务端状态。 */
  conversation: SidebarConversation | null;
  conversations: SidebarConversation[];
  messages: ChatMessage[];
  /** 最近一次发送对应的 run 状态（idle=没有进行中的 run）。 */
  runStatus: AssistantStatus;
  runError: string | null;
  /** 用户已请求取消（点击停止后保持，直到 run 到终态或取消失败回退）。 */
  cancelRequested: boolean;
  /** cancel 请求在途。 */
  cancelling: boolean;
  /** SSE 重连次数耗尽仍未到终态：run 可能还在服务端执行，可重新连接续传。 */
  reattachable: boolean;
  /** 文本活动（text 事件，按 seq 顺序）。 */
  textActivity: TextActivityItem[];
  /** 错误活动（error 事件，按 seq 顺序）。 */
  errorActivity: TextActivityItem[];
  /** 工具活动卡（tool_started/tool_finished 配对归约，见 reduceToolActivities）。 */
  toolActivities: ToolActivityCard[];
  /** 当前会话的待审核提案。 */
  pendingProposals: PendingProposal[];
  /** 当前会话的图片素材。 */
  images: SidebarImage[];
  /** 图片/发送操作进行中标记。 */
  uploading: boolean;
  /** 最近一次应用的可撤销快照（全局最多一条，新应用覆盖）。 */
  lastUndo: (UndoSnapshot & { proposalId: string }) | null;
  /** 当前目标 revision 与提案基线是否漂移（提案卡显示「表单已变化」用）。 */
  register(adapter: FormAdapter, layer: number): void;
  unregister(instanceId: string): void;
  focusTarget(instanceId: string | null): void;
  openAssistant(instanceId?: string): void;
  closeAssistant(): void;
  /** 实时读取目标实例的当前字段值（渲染期 adapter.getFields()，提案卡三方对比用）；实例未注册返回 null。 */
  getCurrentFieldValues(instanceId: string): FormField[] | null;
  /** 实例终结（表单关闭/提交/离开页面）：清聚焦、清该实例提案。 */
  endInstance(instanceId: string): void;
  /** 用户主动清理：停止当前 run 的 UI 关注、清空本地草稿/提案/撤销。 */
  clearUserState(): void;
  /** 新建会话并切换。 */
  createConversation(title?: string): Promise<void>;
  /** 切换会话（含历史）。 */
  switchConversation(id: string): Promise<void>;
  /** 删除会话；删除的是当前会话时回到无会话态。 */
  deleteConversation(id: string): Promise<void>;
  /** 发送消息：text 与图片至少其一；返回是否已入队（目标/会话缺失时返回 false）。 */
  sendMessage(text: string, llmProfileId?: number): Promise<boolean>;
  /** SSE 断流后重新连接：先查服务端 run 终态，未终态则带 after=lastSeq 续传（不重跑工具）。 */
  reattachRun(): Promise<void>;
  /** 上传图片到当前会话。 */
  uploadImages(files: File[]): Promise<void>;
  /** 删除当前会话的一张图片。 */
  removeImage(imageId: string): Promise<void>;
  cancelRun(): Promise<void>;
  discardProposal(proposalId: string): void;
  /** 应用/丢弃后的服务端回执（PATCH /proposals/{id}）；失败不回滚本地状态。 */
  sendProposalReceipt(proposalId: string, status: "applied" | "discarded"): Promise<ReceiptOutcome>;
  setProposalFieldSelection(proposalId: string, fieldId: string, selected: boolean): void;
  /** 逐字段建议值人工编辑（保留 user_edited 标记由 proposal-card 层处理）。 */
  setProposalFieldValue(proposalId: string, fieldId: string, value: FieldValue): void;
  /**
   * 审核后原子应用：先 checkPatch 全量裁决，通过才调 adapter.applyPatch；
   * 拒绝时零字段写入。应用成功后异步发回执，失败不破坏已回填的本地输入。
   */
  applyProposal(proposalId: string): ApplyOutcome;
  undoLastApply(): void;
};

const AssistantContext = React.createContext<AssistantContextValue | null>(null);

export function useAssistant(): AssistantContextValue {
  const ctx = React.useContext(AssistantContext);
  if (!ctx) throw new Error("useAssistant must be used within <AssistantProvider>");
  return ctx;
}

/** 页面/模态注册表单：layer 即模态栈层（页面主表单 0，模态按开栈高度递增）。 */
export function useRegisterFormAdapter(adapter: FormAdapter | null, layer = 0) {
  const { register, unregister, endInstance } = useAssistant();
  React.useEffect(() => {
    if (!adapter) return;
    register(adapter, layer);
    return () => {
      unregister(adapter.target.instanceId);
      endInstance(adapter.target.instanceId);
    };
  }, [adapter, layer, register, unregister, endInstance]);
}

let nextLocalSeq = 1;

function nextId(prefix: string): string {
  nextLocalSeq += 1;
  return `${prefix}-${Date.now().toString(36)}-${nextLocalSeq}`;
}

export function AssistantProvider({ children }: { children: React.ReactNode }) {
  const [registrations, setRegistrations] = React.useState<TargetRegistration[]>([]);
  const [focusedInstanceId, setFocusedInstanceId] = React.useState<string | null>(null);
  const [open, setOpen] = React.useState(false);

  const [conversation, setConversation] = React.useState<SidebarConversation | null>(null);
  const [conversations, setConversations] = React.useState<SidebarConversation[]>([]);
  const [messages, setMessages] = React.useState<ChatMessage[]>([]);
  const [images, setImages] = React.useState<SidebarImage[]>([]);
  const [runStatus, setRunStatus] = React.useState<AssistantStatus>("idle");
  const [runError, setRunError] = React.useState<string | null>(null);
  const [cancelRequested, setCancelRequested] = React.useState(false);
  const [cancelling, setCancelling] = React.useState(false);
  const [reattachable, setReattachable] = React.useState(false);
  // run 全部已接受事件（SSE 去重后）；文本/错误/工具卡都由它派生，
  // 重连重放不会重复渲染。
  const [runEvents, setRunEvents] = React.useState<SidebarEventEnvelope[]>([]);
  const [proposals, setProposals] = React.useState<PendingProposal[]>([]);
  // 每个 run 的终态（completed/cancelled/failed）：提案按 runId 裁决可应用性。
  // 不随 resetRunUi 清空（切换会话/清空本地状态时才清），否则旧 run 的已完成提案会失去应用资格。
  const [runOutcomes, setRunOutcomes] = React.useState<Record<string, RunTerminalOutcome>>({});
  const [lastUndo, setLastUndo] = React.useState<(UndoSnapshot & { proposalId: string }) | null>(null);
  const [uploading, setUploading] = React.useState(false);

  // SSE/取消的运行时句柄（不参与渲染）：每次发送重建，取消/切换会话时中止。
  const streamAbortRef = React.useRef<AbortController | null>(null);
  const activeRunRef = React.useRef<string | null>(null);
  const conversationRef = React.useRef<string | null>(null);
  // 已知提案按 id 去重：SSE 重连/重放不应重复渲染同一提案卡。
  const knownProposalIdsRef = React.useRef<Set<string>>(new Set());
  // 取消/终态/续传游标：SSE 回调里读写，不参与渲染（镜像 state 供 UI 显示）。
  // 显式 boolean 标注：避免字面量 false 被类型收窄。
  const cancelRequestedRef = React.useRef<boolean>(false);
  const runFinishedRef = React.useRef<boolean>(false);
  const lastSeqRef = React.useRef(0);
  // runOutcomes 的镜像 ref：SSE 回调（ingestEvent）里写而不重建回调。
  const runOutcomesRef = React.useRef<Record<string, RunTerminalOutcome>>({});
  // 已终结实例（endInstance）：晚到提案按 instanceId 拒收（SFA-P4-03）。
  const closedInstanceIdsRef = React.useRef<Set<string>>(new Set());

  const recordRunOutcome = React.useCallback((runId: string, outcome: RunTerminalOutcome) => {
    runOutcomesRef.current = { ...runOutcomesRef.current, [runId]: outcome };
    setRunOutcomes(runOutcomesRef.current);
  }, []);

  // 工具活动卡：从全部事件配对归约（重连重放已由 accumulator 去重）。
  const toolActivities = React.useMemo(() => reduceToolActivities(runEvents), [runEvents]);
  const textActivity = React.useMemo<TextActivityItem[]>(
    () => runEvents.filter((e) => e.type === "text").map((e) => ({ seq: e.seq, text: runTextOf([e]) })),
    [runEvents],
  );
  const errorActivity = React.useMemo<TextActivityItem[]>(
    () =>
      runEvents.filter((e) => e.type === "error").map((e) => ({ seq: e.seq, text: eventErrorText(e) || "运行出错" })),
    [runEvents],
  );
  // 展示用提案列表：stale/runPending 按 runId 终态派生——cancelled/failed 作废，
  // 运行中未到 completed 同样不可应用（等待本轮运行完成，SFA-P3-05）。
  const pendingProposals = React.useMemo(
    () =>
      proposals.map((p) => {
        const state = proposalApplyState(runOutcomes[p.runId]);
        return { ...p, stale: state.stale, runPending: state.runPending };
      }),
    [proposals, runOutcomes],
  );

  const activeRegistration = React.useMemo(
    () => selectTarget(registrations, focusedInstanceId ?? undefined),
    [registrations, focusedInstanceId],
  );
  const activeTarget = activeRegistration?.adapter.target ?? null;

  const register = React.useCallback((adapter: FormAdapter, layer: number) => {
    // 同名实例重新注册即复活（组件重挂载 / 工作台复用稳定 ID）：
    // 终结记录只应拦截「已结束实例上晚到的提案」，不应封死重新打开的实例。
    closedInstanceIdsRef.current.delete(adapter.target.instanceId);
    setRegistrations((prev) => {
      const existing = prev.find((r) => r.adapter.target.instanceId === adapter.target.instanceId);
      if (existing && existing.adapter === adapter && existing.layer === layer) return prev;
      const rest = prev.filter((r) => r.adapter.target.instanceId !== adapter.target.instanceId);
      return [...rest, { adapter, layer }];
    });
  }, []);

  const unregister = React.useCallback((instanceId: string) => {
    setRegistrations((prev) => {
      const next = prev.filter((r) => r.adapter.target.instanceId !== instanceId);
      return next.length === prev.length ? prev : next;
    });
  }, []);

  const endInstance = React.useCallback((instanceId: string) => {
    // 记入已终结集合：晚到提案（SSE 慢回）按 instanceId 拒收（SFA-P4-03）。
    closedInstanceIdsRef.current.add(instanceId);
    setFocusedInstanceId((cur) => (cur === instanceId ? null : cur));
    setProposals((prev) => prev.filter((p) => p.target.instanceId !== instanceId));
  }, []);

  const focusTarget = React.useCallback((instanceId: string | null) => {
    setFocusedInstanceId(instanceId);
  }, []);

  // 提案卡在渲染期实时读取目标字段：依赖 registrations 状态而非 ref，
  // 这样注册表更新（新 adapter）必然触发持卡组件重渲染并拿到最新值。
  const getCurrentFieldValues = React.useCallback(
    (instanceId: string): FormField[] | null => {
      const registration = registrations.find((r) => r.adapter.target.instanceId === instanceId);
      return registration ? registration.adapter.getFields() : null;
    },
    [registrations],
  );

  const openAssistant = React.useCallback((instanceId?: string) => {
    if (instanceId) setFocusedInstanceId(instanceId);
    setOpen(true);
  }, []);

  const closeAssistant = React.useCallback(() => setOpen(false), []);

  // ---------- 会话与消息 ----------

  const applyServerMessages = React.useCallback((items: SidebarMessage[]) => {
    setMessages(
      items.map((m) => ({
        role: m.role,
        id: m.id,
        text: m.text,
        imageIds: m.imageIds ?? [],
      })),
    );
  }, []);

  const resetRunUi = React.useCallback(() => {
    setRunStatus("idle");
    setRunError(null);
    setRunEvents([]);
    setCancelRequested(false);
    setCancelling(false);
    setReattachable(false);
    cancelRequestedRef.current = false;
    runFinishedRef.current = false;
    lastSeqRef.current = 0;
    activeRunRef.current = null;
    streamAbortRef.current?.abort();
    streamAbortRef.current = null;
  }, []);

  const loadConversations = React.useCallback(async () => {
    try {
      setConversations(await sidebarAssistant.listConversations());
    } catch {
      // 历史列表加载失败不阻塞新会话流程；下次打开侧栏再试。
    }
  }, []);

  const switchConversation = React.useCallback(
    async (id: string) => {
      if (conversationRef.current === id) return;
      resetRunUi();
      knownProposalIdsRef.current = new Set();
      setProposals([]);
      runOutcomesRef.current = {};
      setRunOutcomes({});
      setConversation({ id, title: "" });
      conversationRef.current = id;
      setMessages([]);
      setImages([]);
      try {
        const items = await sidebarAssistant.listMessages(id);
        applyServerMessages(items);
      } catch (err) {
        setRunError(err instanceof Error && err.message ? err.message : "读取会话失败");
      }
    },
    [applyServerMessages, resetRunUi],
  );

  const createConversation = React.useCallback(
    async (title?: string) => {
      resetRunUi();
      knownProposalIdsRef.current = new Set();
      setProposals([]);
      runOutcomesRef.current = {};
      setRunOutcomes({});
      try {
        const created = await sidebarAssistant.createConversation(title);
        setConversation(created);
        conversationRef.current = created.id;
        setMessages([]);
        setImages([]);
        setConversations((prev) => [created, ...prev.filter((c) => c.id !== created.id)]);
      } catch (err) {
        setRunError(err instanceof Error && err.message ? err.message : "新建会话失败");
      }
    },
    [resetRunUi],
  );

  const deleteConversation = React.useCallback(
    async (id: string) => {
      try {
        await sidebarAssistant.deleteConversation(id);
      } catch (err) {
        setRunError(err instanceof Error && err.message ? err.message : "删除会话失败");
        return;
      }
      setConversations((prev) => prev.filter((c) => c.id !== id));
      if (conversationRef.current === id) {
        resetRunUi();
        knownProposalIdsRef.current = new Set();
        setProposals([]);
        runOutcomesRef.current = {};
        setRunOutcomes({});
        setConversation(null);
        conversationRef.current = null;
        setMessages([]);
        setImages([]);
      }
    },
    [resetRunUi],
  );

  // 首次挂载拉一次会话列表；后端不可用（P2 后端未部署）时静默降级。
  React.useEffect(() => {
    void loadConversations();
  }, [loadConversations]);

  // ---------- 发送与 SSE ----------

  const ingestEvent = React.useCallback(
    (envelope: SidebarEventEnvelope) => {
      // 已接受事件统一进 runEvents：文本/错误/工具卡全部由此派生，天然去重。
      lastSeqRef.current = Math.max(lastSeqRef.current, envelope.seq);
      if (envelope.type === "run_finished") {
        runFinishedRef.current = true;
        // 终态按 runId 落账：completed 之前该 run 的提案不可应用，cancelled/failed 直接作废。
        const outcome = runFinishedOutcome(envelope);
        if (outcome) recordRunOutcome(envelope.runId, outcome);
      }
      setRunEvents((prev) => [...prev, envelope]);
      if (envelope.type === "proposal") {
        const proposal = extractProposalPayload(envelope);
        if (!proposal) return; // fail-closed：形状不符的提案不渲染
        // 目标实例已终结（表单关闭/提交/换代）：晚到提案直接拒收入列（SFA-P4-03）。
        if (closedInstanceIdsRef.current.has(proposal.target.instanceId)) return;
        // 取消/终态后晚到的提案一律拒收（残缺结果不可应用）；
        // run_finished 之后的传输层封口由 ingestEnvelope 负责，这里是第二道门。
        if (!proposalAdmissible({ cancelRequested: cancelRequestedRef.current, runFinished: runFinishedRef.current })) {
          return;
        }
        if (knownProposalIdsRef.current.has(proposal.id)) return;
        knownProposalIdsRef.current.add(proposal.id);
        // 目标表单未注册（用户切到其他页面）时提案仍要保留在 proposals 列表
        // （按 target.instanceId 绑定）：切回目标页面、实例重新注册后即可展示与审核。
        // 丢弃或提前去重都会让晚到提案永久丢失（SFA-P2-05）。
        const registration = registrationsRef.current.find(
          (r) => r.adapter.target.instanceId === proposal.target.instanceId,
        );
        const registered = registration ? registration.adapter.getFields() : [];
        const sources = extractProposalSources(envelope);
        setProposals((prev) => [
          ...prev.filter((p) => p.id !== proposal.id),
          {
            id: proposal.id,
            runId: proposal.runId,
            target: proposal.target,
            baseRevision: proposal.baseRevision,
            receiptState: "idle",
            sources,
            stale: false,
            runPending: false,
            fields: proposal.fields.map((f) => {
              const live = registered.find((rf) => rf.fieldId === f.fieldId);
              return {
                fieldId: f.fieldId,
                label: live?.label ?? f.fieldId,
                type: live?.type ?? "string",
                originalValue: f.originalValue,
                suggestedValue: f.suggestedValue,
                sourceIds: f.sourceIds,
                basis: f.basis,
                selected: selectableByDefault(f),
              };
            }),
          },
        ]);
      }
    },
    [recordRunOutcome],
  );

  // registrations 的镜像 ref：SSE 回调里读最新注册表而不重建 ingestEvent。
  const registrationsRef = React.useRef<TargetRegistration[]>([]);
  React.useEffect(() => {
    registrationsRef.current = registrations;
  }, [registrations]);

  /**
   * 消费 run 的 SSE 流直到终态，并按终态收敛 runStatus：
   * - 取消过 → 保持「已停止」（不被后续 idle/failed 覆盖）；
   * - 流耗尽重连次数仍未终态 → run 可能还在服务端执行，置 reattachable 允许重连；
   * - 中止（切换会话/清状态）→ run 继续在服务端跑，不标失败。
   */
  const consumeRunStream = React.useCallback(
    async (runId: string) => {
      const controller = new AbortController();
      streamAbortRef.current = controller;
      const finish = await streamRunEvents({
        runId,
        signal: controller.signal,
        // 断线重连带 after=lastSeq 续传；服务端只回放事件，不重跑工具。
        after: lastSeqRef.current > 0 ? lastSeqRef.current : undefined,
        onEvent: ingestEvent,
      });
      if (finish.aborted) {
        setRunStatus((cur) => (cur === "running" ? "idle" : cur));
        return;
      }
      if (cancelRequestedRef.current) {
        setRunStatus("cancelled");
        setReattachable(false);
        return;
      }
      if (!finish.runFinished) {
        setReattachable(true);
        setRunStatus("failed");
        setRunError(finish.errorMessage ?? "事件流中断，可尝试重新连接");
        return;
      }
      setReattachable(false);
      if (finish.errorMessage) {
        setRunError(finish.errorMessage);
        setRunStatus("failed");
      } else {
        setRunStatus("idle");
      }
    },
    [ingestEvent],
  );

  /** SSE 断流后的重连：先查服务端终态；未终态则从 lastSeq 续传，不重发消息、不重跑工具。 */
  const reattachRun = React.useCallback(async () => {
    const runId = activeRunRef.current;
    if (!runId) return;
    streamAbortRef.current?.abort();
    streamAbortRef.current = null;
    setReattachable(false);
    setRunError(null);
    try {
      const run = await sidebarAssistant.getRun(runId);
      if (run.status === "completed") {
        recordRunOutcome(runId, "completed");
        setRunStatus("idle");
        return;
      }
      if (run.status === "failed") {
        recordRunOutcome(runId, "failed");
        setRunStatus("failed");
        setRunError(run.error ? run.error : "运行失败");
        return;
      }
      if (run.status === "cancelled") {
        recordRunOutcome(runId, "cancelled");
        cancelRequestedRef.current = true;
        setCancelRequested(true);
        setRunStatus("cancelled");
        return;
      }
      setRunStatus(run.status);
      await consumeRunStream(runId);
    } catch (err) {
      setReattachable(true);
      setRunError(err instanceof Error && err.message ? err.message : "重新连接失败");
    }
  }, [consumeRunStream, recordRunOutcome]);

  const sendMessage = React.useCallback(
    async (text: string, llmProfileId?: number): Promise<boolean> => {
      const target = activeTarget;
      if (!target) return false;
      const trimmed = text.trim();
      const hasImages = images.length > 0;
      if (!trimmed && !hasImages) return false;
      let convId = conversationRef.current;
      if (!convId) {
        // 目标已聚焦但没有会话：自动建一个，失败则报错返回。
        try {
          const created = await sidebarAssistant.createConversation(target.label);
          setConversation(created);
          conversationRef.current = created.id;
          convId = created.id;
          setConversations((prev) => [created, ...prev.filter((c) => c.id !== created.id)]);
        } catch (err) {
          setRunError(err instanceof Error && err.message ? err.message : "新建会话失败");
          return false;
        }
      }
      const registration = registrationsRef.current.find((r) => r.adapter.target.instanceId === target.instanceId);
      if (!registration) return false;

      const clientMessageId = nextId("cm");
      const input: SendMessageInput = {
        clientMessageId,
        target,
        baseRevision: registration.adapter.getRevision(),
        fields: registration.adapter.getFields(),
        context: registration.adapter.getContext(),
        text: trimmed,
        imageIds: images.map((img) => img.id),
        llmProfileId: llmProfileId ?? 0,
      };

      resetRunUi();
      setRunStatus("queued");
      setMessages((prev) => [
        ...prev,
        { role: "user", id: clientMessageId, text: trimmed || "[图片]", imageIds: input.imageIds, pending: true },
      ]);
      try {
        const result = await sidebarAssistant.sendMessage(convId, input);
        // 已入队：随消息上送的图片句柄已被服务端消费，本地输入区清空。
        setImages([]);
        setMessages((prev) =>
          prev.map((m) => (m.id === clientMessageId ? { ...m, id: result.messageId, pending: false } : m)),
        );
        activeRunRef.current = result.runId;
        setRunStatus("running");
        await consumeRunStream(result.runId);
        return true;
      } catch (err) {
        // 消息未入队：同会话已有一个 running run（409）或其它错误；保留用户发言。
        const message = err instanceof Error && err.message ? err.message : "发送失败";
        if (err instanceof SidebarAPIError && err.status === 409) {
          setRunError("当前会话已有进行中的任务，请等待完成或取消后再发送");
        } else {
          setRunError(message);
        }
        setRunStatus("failed");
        setMessages((prev) => prev.map((m) => (m.id === clientMessageId ? { ...m, pending: false } : m)));
        return true;
      }
    },
    [activeTarget, consumeRunStream, images, resetRunUi],
  );

  const cancelRun = React.useCallback(async () => {
    const runId = activeRunRef.current;
    if (!runId || cancelRequestedRef.current) return;
    setCancelling(true);
    // 取消意图立即生效：晚到的提案从这一刻起拒收（残缺结果不可应用），
    // 且该 run 已收到的待处理提案立即按 runId 标 stale（SFA-P3-05）；
    // 取消请求失败时回退，让提案恢复正常接收。
    cancelRequestedRef.current = true;
    setCancelRequested(true);
    recordRunOutcome(runId, "cancelled");
    try {
      const result = await sidebarAssistant.cancelRun(runId);
      if (result.cancelled === true) {
        // 运行已即时终态（如仍在排队），不再等待 SSE。
        setRunStatus("cancelled");
        setReattachable(false);
      }
      // cancelled=false：run 仍在收尾，等 SSE 的 run_finished（consumeRunStream 收敛）。
    } catch (err) {
      cancelRequestedRef.current = false;
      setCancelRequested(false);
      const next = { ...runOutcomesRef.current };
      delete next[runId];
      runOutcomesRef.current = next;
      setRunOutcomes(next);
      setRunError(err instanceof Error && err.message ? err.message : "取消失败");
    } finally {
      setCancelling(false);
    }
  }, [recordRunOutcome]);

  // ---------- 图片 ----------

  const uploadImages = React.useCallback(async (files: File[]) => {
    const convId = conversationRef.current;
    if (!convId || files.length === 0) return;
    setUploading(true);
    try {
      for (const file of files) {
        const image = await sidebarAssistant.uploadImage(convId, file);
        setImages((prev) => [...prev, image]);
      }
    } catch (err) {
      setRunError(err instanceof Error && err.message ? err.message : "上传图片失败");
    } finally {
      setUploading(false);
    }
  }, []);

  const removeImage = React.useCallback(async (imageId: string) => {
    const convId = conversationRef.current;
    if (!convId) return;
    try {
      await sidebarAssistant.deleteImage(convId, imageId);
      setImages((prev) => prev.filter((img) => img.id !== imageId));
    } catch (err) {
      setRunError(err instanceof Error && err.message ? err.message : "删除图片失败");
    }
  }, []);

  // ---------- 提案审核（P1 语义 + 服务端回执） ----------

  const discardProposal = React.useCallback((proposalId: string) => {
    setProposals((prev) => prev.filter((p) => p.id !== proposalId));
  }, []);

  const sendProposalReceipt = React.useCallback(
    async (proposalId: string, status: "applied" | "discarded"): Promise<ReceiptOutcome> => {
      setProposals((prev) => prev.map((p) => (p.id === proposalId ? { ...p, receiptState: "sending" } : p)));
      try {
        await sidebarAssistant.patchProposal(proposalId, status);
        setProposals((prev) => prev.map((p) => (p.id === proposalId ? { ...p, receiptState: "sent" } : p)));
        return "sent";
      } catch {
        // 回执失败：本地状态保持不变（已应用的输入不回滚、提案不复活），只标记可重试。
        setProposals((prev) => prev.map((p) => (p.id === proposalId ? { ...p, receiptState: "failed" } : p)));
        return "failed";
      }
    },
    [],
  );

  const setProposalFieldSelection = React.useCallback((proposalId: string, fieldId: string, selected: boolean) => {
    setProposals((prev) =>
      prev.map((p) =>
        p.id === proposalId
          ? { ...p, fields: p.fields.map((f) => (f.fieldId === fieldId ? { ...f, selected } : f)) }
          : p,
      ),
    );
  }, []);

  const setProposalFieldValue = React.useCallback((proposalId: string, fieldId: string, value: FieldValue) => {
    setProposals((prev) =>
      prev.map((p) =>
        p.id === proposalId
          ? {
              ...p,
              fields: p.fields.map((f) =>
                f.fieldId === fieldId ? { ...f, suggestedValue: value, basis: "user_edited" as const } : f,
              ),
            }
          : p,
      ),
    );
  }, []);

  // sendProposalReceipt 的镜像 ref：applyProposal 内部异步发回执时读最新实现。
  const sendProposalReceiptRef = React.useRef<
    ((id: string, status: "applied" | "discarded") => Promise<ReceiptOutcome>) | null
  >(null);
  React.useEffect(() => {
    sendProposalReceiptRef.current = sendProposalReceipt;
  }, [sendProposalReceipt]);

  const applyProposal = React.useCallback(
    (proposalId: string): ApplyOutcome => {
      const proposal = proposals.find((p) => p.id === proposalId);
      if (!proposal) return { ok: false, reason: "proposal_not_found" };
      // 入口门控（SFA-P3-05，proposalApplyGate）：提案仅在所属 run 成功完成（completed）后
      // 允许应用；运行中/cancelled/failed 一律在任何表单写入之前拒绝（零写入）。
      const gate = proposalApplyGate(runOutcomes[proposal.runId]);
      if (!gate.ok) return { ok: false, reason: gate.reason };
      const registration = registrations.find((r) => r.adapter.target.instanceId === proposal.target.instanceId);
      if (!registration) return { ok: false, reason: "closed" };
      const adapter = registration.adapter;
      const selected = proposal.fields.filter((f) => f.selected);
      const patch: ApprovedPatch = {
        proposalId: proposal.id,
        target: proposal.target,
        expectedRevision: proposal.baseRevision,
        // 冲突基线必须取提案冻结时的 originalValue：用户改过受影响字段时 checkPatch
        // 要判 conflict，而不是静默按当前值放行覆盖。
        fields: selected.map((f) => ({ fieldId: f.fieldId, expectedValue: f.originalValue, value: f.suggestedValue })),
      };
      // setState 前对全部受影响字段再裁决一次；拒绝则零写入。
      const verdict = checkPatch(adapter, patch);
      if (!verdict.ok) return verdict;
      const previousFields = adapter.getFields();
      const result = adapter.applyPatch(patch);
      if (result.ok) {
        setLastUndo({ ...buildUndo(previousFields, patch), proposalId: proposal.id });
        // 提案已应用：从待审核列表移除（回执由 UI 层在 outcome.ok 后异步发送）。
        setProposals((prev) => prev.filter((p) => p.id !== proposal.id));
        void sendProposalReceiptRef.current?.(proposal.id, "applied");
      }
      return result;
    },
    [proposals, registrations, runOutcomes],
  );

  const undoLastApply = React.useCallback(() => {
    const undo = lastUndo;
    if (!undo) return;
    const registration = registrations.find((r) => r.adapter.target.instanceId === undo.instanceId);
    setLastUndo(null);
    if (!registration) return;
    const adapter = registration.adapter;
    const undoPatch: ApprovedPatch = {
      proposalId: `undo:${undo.proposalId}`,
      target: adapter.target,
      expectedRevision: adapter.getRevision(),
      fields: undo.fields.map((f) => ({ fieldId: f.fieldId, expectedValue: f.appliedValue, value: f.previousValue })),
    };
    const verdict = checkPatch(adapter, undoPatch);
    if (verdict.ok) adapter.applyPatch(undoPatch);
  }, [lastUndo, registrations]);

  const clearUserState = React.useCallback(() => {
    resetRunUi();
    knownProposalIdsRef.current = new Set();
    setProposals([]);
    runOutcomesRef.current = {};
    setRunOutcomes({});
    setLastUndo(null);
    setFocusedInstanceId(null);
  }, [resetRunUi]);

  const value: AssistantContextValue = {
    activeTarget,
    focusedInstanceId,
    open,
    conversation,
    conversations,
    messages,
    runStatus,
    runError,
    cancelRequested,
    cancelling,
    reattachable,
    textActivity,
    errorActivity,
    toolActivities,
    pendingProposals,
    images,
    uploading,
    lastUndo,
    register,
    unregister,
    focusTarget,
    openAssistant,
    closeAssistant,
    getCurrentFieldValues,
    endInstance,
    clearUserState,
    createConversation,
    switchConversation,
    deleteConversation,
    sendMessage,
    reattachRun,
    uploadImages,
    removeImage,
    cancelRun,
    discardProposal,
    sendProposalReceipt,
    setProposalFieldSelection,
    setProposalFieldValue,
    applyProposal,
    undoLastApply,
  };

  return <AssistantContext.Provider value={value}>{children}</AssistantContext.Provider>;
}
