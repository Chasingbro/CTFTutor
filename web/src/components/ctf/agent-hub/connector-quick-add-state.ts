// 「发现本机智能体」快速添加的纯状态机与判定函数（计划 2026-11-20 U6）。
// 与 UI 分离：connector-quick-add.tsx 只负责渲染与本文件交互，
// connector-quick-add.test.ts 用 node 直接跑这里的状态迁移与兼容性矩阵。
//
// 纪律：Windows 连接的执行位置是「受信任 Windows 执行，非容器沙箱」（计划 R13），
// 确认文案与判定都以这条为前提；不把宿主执行说成 runner 隔离。

export type QuickAddStep = "connector" | "discovery" | "config" | "confirm";

export type WindowsConfigSource = "client" | "llm_profile";

// 发现项的三段状态（计划 R2）：发现、本地配置检查、真实调用已验证。
// 后端 status 只落 discovered/stale/removed；后两段由后续单元的检查结果派生，
// 未识别的取值一律按「已发现」显示，不谎称已就绪。
export type DiscoveryStage = "discovered" | "config_checked" | "verified" | "stale";

export interface QuickAddState {
  step: QuickAddStep;
  connectorId: number | null;
  discoveryId: number | null;
  configSource: WindowsConfigSource;
  profileId: string | null;
  label: string;
  riskAcknowledged: boolean;
  // 高级开关：Windows 连接默认 false（计划 R5/U5），开启需单独的二次确认。
  bypassPerms: boolean;
  bypassAcknowledged: boolean;
}

export type QuickAddAction =
  | { type: "select-connector"; connectorId: number }
  | { type: "select-discovery"; discoveryId: number; label: string }
  | { type: "config-source"; source: WindowsConfigSource }
  | { type: "profile"; profileId: string | null }
  | { type: "label"; label: string }
  | { type: "ack-risk"; value: boolean }
  | { type: "bypass"; value: boolean }
  | { type: "ack-bypass"; value: boolean }
  | { type: "step"; step: QuickAddStep }
  | { type: "reset" };

export const quickAddInitial: QuickAddState = {
  step: "connector",
  connectorId: null,
  discoveryId: null,
  configSource: "client",
  profileId: null,
  label: "",
  riskAcknowledged: false,
  bypassPerms: false,
  bypassAcknowledged: false,
};

// 换电脑或换发现项都会让「这条连接要执行什么」的确认失效，必须重新确认。
export function quickAddReducer(state: QuickAddState, action: QuickAddAction): QuickAddState {
  switch (action.type) {
    case "select-connector":
      if (state.connectorId === action.connectorId) return state;
      return { ...quickAddInitial, step: "discovery", connectorId: action.connectorId };
    case "select-discovery":
      return {
        ...state,
        step: "config",
        discoveryId: action.discoveryId,
        label: action.label,
        riskAcknowledged: false,
        bypassPerms: false,
        bypassAcknowledged: false,
      };
    case "config-source":
      if (state.configSource === action.source) return state;
      // 更换配置来源不残留旧字段：切回客户端配置即清掉 profile 引用。
      return {
        ...state,
        configSource: action.source,
        profileId: action.source === "client" ? null : state.profileId,
        riskAcknowledged: false,
      };
    case "profile":
      return { ...state, profileId: action.profileId, riskAcknowledged: false };
    case "label":
      return { ...state, label: action.label };
    case "ack-risk":
      return { ...state, riskAcknowledged: action.value };
    case "bypass":
      // 关闭开关同时撤销它的二次确认，避免「确认」在未开启时被记住。
      return action.value
        ? { ...state, bypassPerms: true }
        : { ...state, bypassPerms: false, bypassAcknowledged: false };
    case "ack-bypass":
      return { ...state, bypassAcknowledged: action.value };
    case "step":
      return { ...state, step: action.step };
    case "reset":
      return { ...quickAddInitial };
    default:
      return state;
  }
}

export function discoveryStage(status: string): DiscoveryStage {
  switch (status) {
    case "stale":
    case "removed":
      return "stale";
    case "verified":
    case "model_verified":
      return "verified";
    case "config_checked":
    case "ready":
      return "config_checked";
    default:
      return "discovered";
  }
}

export const DISCOVERY_STAGE_TEXT: Record<DiscoveryStage, string> = {
  discovered: "已发现",
  config_checked: "本地配置可用 / 待确认",
  verified: "真实调用已验证",
  stale: "需重新检查",
};

export function runtimeLabel(runtimeKind: string): string {
  if (runtimeKind === "claude") return "Claude Code";
  if (runtimeKind === "pi") return "pi";
  return runtimeKind || "未知客户端";
}

// 连接默认名由发现项生成，用户可改；不含路径与命令行。
export function defaultConnectionLabel(input: { runtimeKind: string; version?: string; hostname?: string }): string {
  const base = runtimeLabel(input.runtimeKind);
  const withVersion = input.version ? `${base} ${input.version}` : base;
  const host = (input.hostname ?? "").trim();
  return host ? `${withVersion} @ ${host}` : withVersion;
}

export interface ProfileCompatibility {
  ok: boolean;
  reason: string;
}

// 协议能力矩阵（计划 R6/KTD7）：Claude 只接受 Anthropic 兼容端点，
// pi 首版只验证了 OpenAI chat-completions 与 Anthropic messages。
export function profileCompatibility(runtimeKind: string, format: string): ProfileCompatibility {
  if (format === "anthropic") return { ok: true, reason: "" };
  if (runtimeKind === "claude") {
    return {
      ok: false,
      reason: "Claude 只接受 Anthropic 兼容端点；OpenAI 端点不能改名使用",
    };
  }
  if (runtimeKind === "pi") {
    if (format === "openai") return { ok: true, reason: "" };
    return { ok: false, reason: "pi 首版未验证该协议，仅支持 OpenAI chat-completions 与 Anthropic messages" };
  }
  return { ok: false, reason: `未知客户端 ${runtimeKind || "（空）"}，无法判断协议兼容性` };
}

export interface QuickAddContext {
  runtimeKind: string;
  // 仅在 configSource='llm_profile' 时需要。
  profileFormat?: string;
}

// 当前步骤能否前进 / 能否提交；返回空串表示放行，否则返回面向用户的原因。
export function quickAddBlockReason(state: QuickAddState, ctx: QuickAddContext): string {
  if (state.step === "connector") {
    return state.connectorId === null ? "先选择一台已配对的电脑" : "";
  }
  if (state.step === "discovery") {
    return state.discoveryId === null ? "先选择一个发现项" : "";
  }
  if (state.configSource === "llm_profile") {
    if (!state.profileId) return "先选择一个平台 LLM 配置";
    const compat = profileCompatibility(ctx.runtimeKind, ctx.profileFormat ?? "");
    if (!compat.ok) return compat.reason;
  }
  if (state.step === "config") {
    return state.discoveryId === null ? "先选择一个发现项" : "";
  }
  if (!state.label.trim()) return "连接名不能为空";
  if (!state.riskAcknowledged) return "需要先确认该连接在 Windows 宿主上执行";
  if (state.bypassPerms && !state.bypassAcknowledged) return "跳过权限确认需要显式二次确认";
  return "";
}

// 添加请求的载荷：不包含 command/workdir/env —— 这些来自本机发现结果。
export interface WindowsConnectionPayload {
  connector_id: number;
  discovered_client_id: number;
  label: string;
  config_source: WindowsConfigSource;
  llm_profile_id: number | null;
  bypass_perms: boolean;
  authorization_confirmed: boolean;
}

export function windowsConnectionPayload(state: QuickAddState): WindowsConnectionPayload | null {
  if (state.connectorId === null || state.discoveryId === null) return null;
  const profileId = state.configSource === "llm_profile" && state.profileId ? Number(state.profileId) : null;
  return {
    connector_id: state.connectorId,
    discovered_client_id: state.discoveryId,
    label: state.label.trim(),
    config_source: state.configSource,
    llm_profile_id: profileId,
    bypass_perms: state.bypassPerms,
    authorization_confirmed: state.riskAcknowledged,
  };
}

export interface ConnectionLike {
  id: number;
  label: string;
  execution_location?: string;
  connector_id?: number | null;
  discovered_client_id?: number | null;
}

// 重复添加幂等：同一发现项已经生成过连接时，直接定位到那条连接，不再新建。
export function findExistingConnection(
  connections: ConnectionLike[],
  connectorId: number | null,
  discoveryId: number | null,
): ConnectionLike | null {
  if (connectorId === null || discoveryId === null) return null;
  for (const conn of connections) {
    if (conn.connector_id === connectorId && conn.discovered_client_id === discoveryId) return conn;
  }
  return null;
}

export function isWindowsConnection(conn: { execution_location?: string }): boolean {
  return conn.execution_location === "windows_connector";
}

// 隔离执行器连接（计划 2026-11-20）：实例由受信管理器在容器或临时 Linux VM 中创建，
// 与 Windows 宿主模式一样只对 owner 可见，但隔离结论不可互换。
export function isIsolatedConnection(conn: { execution_location?: string }): boolean {
  return conn.execution_location === "container" || conn.execution_location === "linux_vm";
}

// 连接级授权（计划 R5）：后端在连接上记录一次性授权且可撤销。
// 字段名尚未冻结（U4 落地时对齐），因此两种写法都接受；读不到一律视为未授权。
export function isWindowsConnectionAuthorized(conn: {
  execution_location?: string;
  authorization_status?: string;
  authorized?: boolean;
}): boolean {
  if (conn.authorization_status === "confirmed" || conn.authorization_status === "active") return true;
  return conn.authorized === true;
}

export interface ExecutionBadge {
  text: string;
  className: string;
}

export function executionBadge(conn: { execution_location?: string }): ExecutionBadge {
  if (isWindowsConnection(conn)) {
    return { text: "Windows 宿主执行", className: "border-amber-500/60 text-amber-700 dark:text-amber-400" };
  }
  if (conn.execution_location === "container") {
    return { text: "Docker 容器（隔离）", className: "border-emerald-500/60 text-emerald-700 dark:text-emerald-400" };
  }
  if (conn.execution_location === "linux_vm") {
    return { text: "临时 Linux VM（隔离）", className: "border-sky-600 text-sky-700 dark:text-sky-500" };
  }
  return { text: "服务器 / 容器", className: "border-muted-foreground/40 text-muted-foreground" };
}

// 派题闸门（计划 R14/AE5）：Windows 与隔离执行连接都需连接级授权；未确认则不派发。
// 容器与前端接入的旧连接保持原行为，返回空串。
export function dispatchBlockReason(conn: {
  execution_location?: string;
  connector_id?: number | null;
  authorization_status?: string;
  authorized?: boolean;
}): string {
  if (isWindowsConnection(conn)) {
    if (conn.connector_id == null) return "Windows 连接未绑定电脑，请重新添加";
    if (!isWindowsConnectionAuthorized(conn)) return "该 Windows 连接尚未确认授权，不能派发";
    return "";
  }
  if (isIsolatedConnection(conn)) {
    if (conn.connector_id == null) return "隔离执行连接未绑定执行器，请重新添加";
    if (!isWindowsConnectionAuthorized(conn)) return "该隔离执行连接尚未确认授权，不能派发";
    return "";
  }
  return "";
}
