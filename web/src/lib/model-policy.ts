import type { TaskLLMResolution, TaskLLMResolutions } from "./types";

// 「Agent 模型策略」页的纯视图模型：把 /api/tasks/{id}/llm/resolution 返回的
// 三个执行角色解析结果翻译成矩阵行，并补上 API 里没有、但页面必须说明的两行
// （Scout 由 Worker 推导、审计未接入）。这里只做展示映射，不参与任何解析决策。

export type ModelPolicyStatus = "resolvable" | "unavailable" | "unknown" | "inherited" | "not_wired" | "external";

export type ModelPolicyRoleKey = "mainagent" | "planner" | "worker" | "scout" | "audit" | "reviewer";

export interface ModelPolicyRow {
  key: ModelPolicyRoleKey;
  label: string;
  status: ModelPolicyStatus;
  statusLabel: string;
  /** 解析到的模型名；空串表示没有可用模型或未加载。 */
  model: string;
  /** 解析到的 LLM 配置名；环境变量回退时可能是「全局配置」这类占位名。 */
  profileName: string;
  sourceLabel: string;
  sourceDetail: string;
  /** 不可用原因，来自服务端 reason。 */
  reason: string;
  /** 本行为推导/未接入时的说明；可证明边界写在这里。 */
  note: string;
  /** 指向既有设置页的入口（不新增写接口）。 */
  href?: string;
}

export interface ModelPolicySourceInfo {
  label: string;
  detail: string;
}

// 解析优先级与 server/task_resolution.go 的 resolveTaskRoleLLM 一致：
// Agent 绑定 → 任务配置链当前档位 → 全局激活配置 → 环境变量。
export const MODEL_POLICY_SOURCES: Record<string, ModelPolicySourceInfo> = {
  agent_binding: {
    label: "Agent 绑定",
    detail: "该角色在 Agent 编排里绑定了 LLM 配置，优先级最高，会绕过任务配置链。",
  },
  task_chain: {
    label: "任务配置链",
    detail: "任务自带的 LLM 配置链当前档位；整链额度耗尽时该角色解析不到模型。",
  },
  global_profile: {
    label: "全局激活配置",
    detail: "角色没绑定、任务也没有配置链时，回退到全局激活的 LLM 配置。",
  },
  environment: {
    label: "环境变量",
    detail: "库里没有可用配置时，回退到进程环境变量注入的 LLM。",
  },
  global: {
    label: "无可用配置",
    detail: "四个来源都没解析出可用配置。",
  },
};

export function modelPolicySource(source: string | undefined): ModelPolicySourceInfo {
  const key = (source ?? "").trim();
  if (key && MODEL_POLICY_SOURCES[key]) {
    return MODEL_POLICY_SOURCES[key];
  }
  return {
    label: key || "未知来源",
    detail: "服务端返回了本页未识别的来源标记，按原样显示，不做推断。",
  };
}

function baseRow(key: ModelPolicyRoleKey, label: string): ModelPolicyRow {
  return {
    key,
    label,
    status: "unknown",
    statusLabel: "未加载",
    model: "",
    profileName: "",
    sourceLabel: "—",
    sourceDetail: "",
    reason: "",
    note: "",
  };
}

function roleRow(key: ModelPolicyRoleKey, label: string, res?: TaskLLMResolution | null): ModelPolicyRow {
  if (!res) {
    return { ...baseRow(key, label), note: "尚未选择任务，或解析接口还没有返回该角色。" };
  }
  const source = modelPolicySource(res.source);
  const available = res.available === true;
  return {
    ...baseRow(key, label),
    status: available ? "resolvable" : "unavailable",
    statusLabel: available ? "配置可解析" : "不可用",
    model: res.model,
    profileName: res.name,
    sourceLabel: source.label,
    sourceDetail: source.detail,
    reason: res.reason ?? "",
    note: available
      ? "只说明解析命中该配置；它能否真正调用未验证，本页不发起任何调用。"
      : "不可用原因来自服务端解析，本页没有发起调用复核。",
  };
}

// Scout 没有独立的模型解析：派发出去的侦察意图带 strategy=scout_recon，
// 仍由同一条 agentKey=worker 的 Worker 运行时执行。因此这里按 Worker 结果推导，
// 并在 note 里标明「推导」而不是「API 返回」。
function scoutRow(worker: ModelPolicyRow): ModelPolicyRow {
  // 三种状态各自对应一趟标签：可解析 → 继承可解析；未加载 → 未加载；其余（含不可用）→ 继承不可用。
  const status: ModelPolicyStatus = worker.status === "resolvable" ? "inherited" : worker.status;
  const scoutStatusLabels: Partial<Record<ModelPolicyStatus, string>> = {
    inherited: "继承 Worker · 配置可解析",
    unknown: "未加载",
    unavailable: "继承 Worker · 不可用",
  };
  return {
    ...baseRow("scout", "Scout（L1 侦察）"),
    status,
    statusLabel: scoutStatusLabels[status] ?? "未核实",
    model: worker.model,
    profileName: worker.profileName,
    sourceLabel: worker.sourceLabel === "—" ? "继承 Worker" : `继承 Worker · ${worker.sourceLabel}`,
    sourceDetail: "Scout 是 Worker 的 scout_recon 策略意图，解析逻辑里没有独立分支。",
    reason: worker.reason,
    note: "本行按 Worker 结果推导：Scout 不是独立角色，侦察意图由同一条 Worker 运行时跑，没有独立 LLM 配置可绑定；继承的只是解析结果，调用同样未验证。",
  };
}

function auditRow(): ModelPolicyRow {
  return {
    ...baseRow("audit", "审计 Agent"),
    status: "not_wired",
    statusLabel: "未接入",
    note: "审计角色尚未上线，没有模型配置可解析；未接入不等于不可用，也不会隐式复用别的角色。",
  };
}

function reviewerRow(): ModelPolicyRow {
  return {
    ...baseRow("reviewer", "复盘评审（评测）"),
    status: "external",
    statusLabel: "见设置页",
    sourceLabel: "系统设置 · 评测复盘",
    sourceDetail: "评审模型是全局设置 reviewer_profile_id，不属于任务角色链。",
    note: "门禁要求评审模型与该批次解题用过的模型不同，未配置直接拒绝，不会回退到执行模型。读写都在设置页。",
    href: "/system/settings",
  };
}

export function buildModelPolicyRows(resolutions: TaskLLMResolutions | null | undefined): ModelPolicyRow[] {
  const mainagent = roleRow("mainagent", "主 Agent（人机接口）", resolutions?.mainagent);
  const planner = roleRow("planner", "Planner（规划）", resolutions?.planner);
  const worker = roleRow("worker", "Worker（执行）", resolutions?.worker);
  return [mainagent, planner, worker, scoutRow(worker), auditRow(), reviewerRow()];
}

export interface ModelPolicyResolutionState {
  /** 当前状态归属的任务 id；空串表示未选择任务。 */
  taskId: string;
  resolutions: TaskLLMResolutions | null;
  error: string;
  loading: boolean;
}

export interface ModelPolicyResolutionController {
  getState(): ModelPolicyResolutionState;
  subscribe(listener: (state: ModelPolicyResolutionState) => void): () => void;
  /** 切换任务、刷新或取消选择都走这里；会让此前所有在途请求作废。 */
  load(taskId: string): void;
  /** 卸载时调用：作废在途请求并解绑订阅者。 */
  dispose(): void;
}

function errorMessage(cause: unknown): string {
  return cause instanceof Error ? cause.message : String(cause);
}

// 同一时刻只认最后一次 load：切换任务、连点刷新、取消选择或卸载都会使 generation 前进，
// 迟到的 success/error 直接丢弃，页面不会残留上一个任务的结果或错误。
export function createResolutionController(
  fetchResolution: (taskId: string) => Promise<TaskLLMResolutions>,
): ModelPolicyResolutionController {
  let generation = 0;
  let state: ModelPolicyResolutionState = { taskId: "", resolutions: null, error: "", loading: false };
  const listeners = new Set<(state: ModelPolicyResolutionState) => void>();

  const emit = (next: ModelPolicyResolutionState) => {
    state = next;
    for (const listener of [...listeners]) {
      listener(state);
    }
  };

  return {
    getState: () => state,
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    load(taskId) {
      generation += 1;
      const token = generation;
      if (!taskId) {
        emit({ taskId: "", resolutions: null, error: "", loading: false });
        return;
      }
      // 先清空上一任务的结果与错误，加载期间不展示旧数据。
      emit({ taskId, resolutions: null, error: "", loading: true });
      const settle = (next: ModelPolicyResolutionState) => {
        if (token !== generation) {
          return;
        }
        emit(next);
      };
      fetchResolution(taskId).then(
        (next) => settle({ taskId, resolutions: next, error: "", loading: false }),
        (cause: unknown) => settle({ taskId, resolutions: null, error: errorMessage(cause), loading: false }),
      );
    },
    dispose() {
      generation += 1;
      listeners.clear();
    },
  };
}
