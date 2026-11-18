// 统一建题向导的纯状态机：不碰 React、不发请求，便于用 `node file.ts` 直接断言。
// 不变量：previewRevision 只在「预览成功且版本等于当前 revision」时有值，任何表单
// 改动都会清空它；taskId 一旦固定就不再被后续动作清掉（建题不可逆）。
import type { ChallengeDraft, ChallengeDraftInput } from "@/lib/types";

export type CreateStep = 0 | 1 | 2 | 3;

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

export const CREATE_STEPS = ["题目信息", "选择智能体", "对齐预览", "保存与指派"] as const;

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

/** 能否进入某一步：预览步要求存在有效预览，指派步要求题目已保存。 */
export function canEnterStep(state: CreateState, step: CreateStep): boolean {
  if (step === 2) return state.previewRevision !== null;
  if (step === 3) return state.taskId !== null;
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
        step: draft.task_id === null ? 0 : 3,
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
      return { ...state, taskId: action.taskId, step: 3, dispatchError: "" };
    case "dispatchFailed":
      return { ...state, step: 3, dispatchError: action.error };
    case "dispatchOk":
      return { ...state, step: 3, dispatchError: "" };
    case "reset":
      return challengeCreateInitial();
  }
}
