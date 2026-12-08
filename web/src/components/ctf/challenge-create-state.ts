// 统一建题向导的纯状态机：不碰 React、不发请求，便于用 `node file.ts` 直接断言。
// 不变量：previewRevision 只在「预览成功且版本等于当前 revision」时有值，任何表单
// 改动都会清空它；taskId 一旦固定就不再被后续动作清掉（建题不可逆）。
import type { ChallengeDraft, ChallengeDraftInput } from "@/lib/types";

export type CreateStep = 0 | 1 | 2;

export interface CreateState {
  step: CreateStep;
  revision: number;
  previewRevision: number | null;
  input: ChallengeDraftInput;
  connectionId: number | null;
  connectionExplicitlySelected: boolean;
  taskId: string | null;
  dispatchError: string;
}

export type ChallengeCreateAction =
  | { type: "load"; draft: ChallengeDraft }
  | { type: "edit"; patch: Partial<ChallengeDraftInput> }
  | { type: "selectConnection"; id: number | null }
  | { type: "previewOk"; revision: number }
  | { type: "step"; step: CreateStep }
  | { type: "saved"; taskId: string }
  | { type: "dispatchFailed"; error: string }
  | { type: "dispatchOk" }
  | { type: "reset" };

export const CREATE_STEPS = ["题目信息", "解题配置", "确认并启动"] as const;

export function emptyChallengeDraftInput(): ChallengeDraftInput {
  return {
    name: "",
    description: "",
    goal: "拿到 flag",
    mode: "solve",
    category: "web",
    difficulty: "easy",
    connection_info: "",
    verify_mode: "manual",
    attachment_ids: [],
    checkpoints: [],
    source: "manual",
    origins: {},
  };
}

export function applyDefaultConnection(
  state: CreateState,
  defaultId: number | null,
  availableIds: number[],
): CreateState {
  if (
    state.connectionExplicitlySelected ||
    state.connectionId !== null ||
    defaultId === null ||
    !availableIds.includes(defaultId)
  ) {
    return state;
  }
  return { ...state, connectionId: defaultId };
}

export function challengeCreateInitial(input?: ChallengeDraftInput): CreateState {
  return {
    step: 0,
    revision: 0,
    previewRevision: null,
    input: input ?? emptyChallengeDraftInput(),
    connectionId: null,
    connectionExplicitlySelected: false,
    taskId: null,
    dispatchError: "",
  };
}

export interface ChallengeInputIssue {
  field: string;
  message: string;
}

/**
 * validateChallengeInput 是进入下一步前的前置检查，规则与服务端 validateChallengeDraft
 * 对齐（必填、coach 不能自动验证、checkpoint id 非空且不重复）。
 * invalidProbeRows 来自表单里尚未解析成功的 probe 编辑；这类内容没进 input，
 * 只查 input 会把旧合法对象误判为通过。
 */
export function validateChallengeInput(input: ChallengeDraftInput, invalidProbeRows: number[] = []): ChallengeInputIssue[] {
  const issues: ChallengeInputIssue[] = [];
  if (!input.name.trim()) issues.push({ field: "name", message: "题目名称不能为空" });
  if (input.mode === "coach" && input.verify_mode === "auto") {
    issues.push({ field: "verify_mode", message: "自动验证仅 solve 模式可用" });
  }
  if (input.benchmark?.enabled && !(Number(input.benchmark.adapter_id) > 0)) {
    issues.push({ field: "benchmark", message: "Agent 无人评测模式必须选择一个平台适配器" });
  }
  const seen = new Set<string>();
  input.checkpoints.forEach((cp, index) => {
    const id = cp.id.trim();
    if (!id) {
      issues.push({ field: "checkpoints", message: `第 ${index + 1} 个 checkpoint 缺少 id` });
      return;
    }
    if (seen.has(id)) issues.push({ field: "checkpoints", message: `checkpoint id ${id} 重复` });
    seen.add(id);
  });
  for (const row of invalidProbeRows) {
    issues.push({ field: "checkpoints", message: `第 ${row + 1} 个 checkpoint 的 probe 还不是合法 JSON 对象` });
  }
  return issues;
}

/** 能否进入某一步：第 3 步（确认并启动）要求存在有效预览或题目已保存。 */
export function canEnterStep(state: CreateState, step: CreateStep): boolean {
  if (step === 2) return state.previewRevision !== null || state.taskId !== null;
  return true;
}

export function challengeCreateReducer(state: CreateState, action: ChallengeCreateAction): CreateState {
  switch (action.type) {
    case "load": {
      const { draft } = action;
      // 旧草稿的 input 可能缺后加字段，缺省合并后再渲染，避免表单页在 origins/checkpoints 上崩溃。
      const input = { ...emptyChallengeDraftInput(), ...draft.input };
      if (!input.origins) input.origins = {};
      if (!input.checkpoints) input.checkpoints = [];
      return {
        step: draft.task_id === null ? 0 : 2,
        revision: draft.revision,
        previewRevision: null,
        input,
        connectionId:
          draft.connection_id === null && state.connectionExplicitlySelected ? state.connectionId : draft.connection_id,
        connectionExplicitlySelected: state.connectionExplicitlySelected,
        taskId: draft.task_id === null ? null : String(draft.task_id),
        dispatchError: "",
      };
    }
    case "edit":
      // 字段、附件、平台来源都走这里：预览随之作废，但当前步骤不回退。
      return { ...state, input: { ...state.input, ...action.patch }, previewRevision: null };
    case "selectConnection":
      // 预览里带着连接的可用性结论，换绑定同样让它作废。
      return { ...state, connectionId: action.id, connectionExplicitlySelected: true, previewRevision: null };
    case "previewOk":
      // 过期预览（版本对不上）不认，避免把旧结论带进下一步。
      if (action.revision !== state.revision) return state;
      return { ...state, previewRevision: action.revision };
    case "step":
      return canEnterStep(state, action.step) ? { ...state, step: action.step } : state;
    case "saved":
      return { ...state, taskId: action.taskId, step: 2, dispatchError: "" };
    case "dispatchFailed":
      return { ...state, step: 2, dispatchError: action.error };
    case "dispatchOk":
      return { ...state, step: 2, dispatchError: "" };
    case "reset":
      return challengeCreateInitial();
  }
}
