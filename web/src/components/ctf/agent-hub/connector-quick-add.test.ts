// 「发现本机智能体」快速添加的纯状态测试（计划 U6）：
//   node src/components/ctf/agent-hub/connector-quick-add.test.ts
// 只跑状态机与兼容性判定；真实渲染与后端联调见任务卡 V5，不在本测试覆盖范围。

import assert from "node:assert/strict";
import { createRequire } from "node:module";

const req = createRequire(import.meta.url);
const {
  quickAddInitial,
  quickAddReducer,
  discoveryStage,
  defaultConnectionLabel,
  profileCompatibility,
  quickAddBlockReason,
  windowsConnectionPayload,
  findExistingConnection,
  dispatchBlockReason,
  executionBadge,
  isWindowsConnectionAuthorized,
  isIsolatedConnection,
} = req("./connector-quick-add-state.ts") as typeof import("./connector-quick-add-state");

const claude = { runtimeKind: "claude" };
const pi = { runtimeKind: "pi" };

// —— 状态机：换电脑/换发现项都要让宿主执行确认失效 ——
let state = quickAddReducer(quickAddInitial, { type: "select-connector", connectorId: 7 });
assert.equal(state.step, "discovery");
assert.equal(state.connectorId, 7);

state = quickAddReducer(state, { type: "select-discovery", discoveryId: 21, label: "Claude Code 2.1.326 @ WIN-PC" });
assert.equal(state.step, "config");
assert.equal(state.label, "Claude Code 2.1.326 @ WIN-PC");

state = quickAddReducer(state, { type: "ack-risk", value: true });
state = quickAddReducer(state, { type: "bypass", value: true });
state = quickAddReducer(state, { type: "ack-bypass", value: true });
assert.equal(state.bypassPerms, true);
assert.equal(state.bypassAcknowledged, true);

// 关掉高级开关同时清掉它的二次确认。
state = quickAddReducer(state, { type: "bypass", value: false });
assert.equal(state.bypassAcknowledged, false);
assert.equal(state.riskAcknowledged, true);

// 换连接器：全部回到初始，只剩新连接器。
state = quickAddReducer(state, { type: "select-connector", connectorId: 9 });
assert.deepEqual(state, { ...quickAddInitial, step: "discovery", connectorId: 9 });

// 换配置来源不残留 profile 引用，且需要重新确认。
state = quickAddReducer(
  {
    ...quickAddInitial,
    step: "confirm",
    discoveryId: 3,
    profileId: "5",
    configSource: "llm_profile",
    riskAcknowledged: true,
  },
  { type: "config-source", source: "client" },
);
assert.equal(state.profileId, null);
assert.equal(state.riskAcknowledged, false);

// —— 发现项三段状态 ——
assert.equal(discoveryStage("discovered"), "discovered");
assert.equal(discoveryStage("config_checked"), "config_checked");
assert.equal(discoveryStage("verified"), "verified");
assert.equal(discoveryStage("stale"), "stale");
assert.equal(discoveryStage("weird"), "discovered");

assert.equal(
  defaultConnectionLabel({ runtimeKind: "claude", version: "2.1.326", hostname: "WIN-PC" }),
  "Claude Code 2.1.326 @ WIN-PC",
);
assert.equal(defaultConnectionLabel({ runtimeKind: "pi" }), "pi");

// —— 协议兼容性（R6/KTD7）——
assert.equal(profileCompatibility("claude", "anthropic").ok, true);
assert.equal(profileCompatibility("claude", "openai").ok, false);
assert.match(profileCompatibility("claude", "openai").reason, /Anthropic/);
assert.equal(profileCompatibility("pi", "openai").ok, true);
assert.equal(profileCompatibility("pi", "anthropic").ok, true);
assert.equal(profileCompatibility("pi", "openai-responses").ok, false);
assert.equal(profileCompatibility("unknown", "openai").ok, false);

// —— 提交闸门 ——
const atConfirm = {
  ...quickAddInitial,
  step: "confirm" as const,
  connectorId: 1,
  discoveryId: 2,
  label: "pi 1.5.2",
};
assert.match(quickAddBlockReason(atConfirm, pi), /确认/);
assert.equal(quickAddBlockReason({ ...atConfirm, riskAcknowledged: true }, pi), "");
assert.match(quickAddBlockReason({ ...atConfirm, riskAcknowledged: true, bypassPerms: true }, pi), /二次确认/);
assert.equal(
  quickAddBlockReason({ ...atConfirm, riskAcknowledged: true, bypassPerms: true, bypassAcknowledged: true }, pi),
  "",
);
assert.match(quickAddBlockReason({ ...atConfirm, label: " ", riskAcknowledged: true }, pi), /连接名/);

// 选平台 profile 但协议不兼容：在确认前就挡住。
const withProfile = {
  ...atConfirm,
  configSource: "llm_profile" as const,
  profileId: "4",
  riskAcknowledged: true,
};
assert.match(quickAddBlockReason(withProfile, { runtimeKind: "claude", profileFormat: "openai" }), /Anthropic/);
assert.equal(quickAddBlockReason(withProfile, { runtimeKind: "claude", profileFormat: "anthropic" }), "");
assert.match(quickAddBlockReason({ ...withProfile, profileId: null }, claude), /LLM 配置/);

// —— 载荷：不手填 command/workdir/env；默认不绕过权限 ——
const payload = windowsConnectionPayload({ ...atConfirm, riskAcknowledged: true });
assert.ok(payload);
assert.deepEqual(payload, {
  connector_id: 1,
  discovered_client_id: 2,
  label: "pi 1.5.2",
  config_source: "client",
  llm_profile_id: null,
  bypass_perms: false,
  authorization_confirmed: true,
});
assert.equal("command" in (payload as object), false);
assert.equal(windowsConnectionPayload({ ...atConfirm, connectorId: null }), null);

// —— 重复添加幂等 ——
const connections = [
  { id: 11, label: "a", execution_location: "windows_connector", connector_id: 1, discovered_client_id: 2 },
  { id: 12, label: "b", execution_location: "server_local" },
];
assert.equal(findExistingConnection(connections, 1, 2)?.id, 11);
assert.equal(findExistingConnection(connections, 1, 3), null);
assert.equal(findExistingConnection(connections, null, 2), null);

// —— 派题闸门（R14/AE5）——
assert.equal(dispatchBlockReason({}), "");
assert.equal(dispatchBlockReason({ execution_location: "server_local" }), "");
assert.match(dispatchBlockReason({ execution_location: "windows_connector", connector_id: 3 }), /授权/);
assert.equal(
  dispatchBlockReason({ execution_location: "windows_connector", connector_id: 3, authorization_status: "confirmed" }),
  "",
);
assert.equal(dispatchBlockReason({ execution_location: "windows_connector", connector_id: 3, authorized: true }), "");
assert.match(dispatchBlockReason({ execution_location: "windows_connector", connector_id: null }), /未绑定电脑/);
assert.equal(isWindowsConnectionAuthorized({ authorization_status: "revoked" }), false);

// —— 执行位置徽标：Windows 不冒充容器 ——
assert.match(executionBadge({ execution_location: "windows_connector" }).text, /Windows 宿主/);
assert.match(executionBadge({}).text, /容器/);

// —— 隔离执行器（container / linux_vm）：徽标与闸门不得与宿主模式混淆 ——
assert.equal(isIsolatedConnection({ execution_location: "container" }), true);
assert.equal(isIsolatedConnection({ execution_location: "linux_vm" }), true);
assert.equal(isIsolatedConnection({ execution_location: "windows_connector" }), false);
assert.equal(isIsolatedConnection({ execution_location: "server_local" }), false);
assert.match(executionBadge({ execution_location: "container" }).text, /Docker 容器/);
assert.match(executionBadge({ execution_location: "linux_vm" }).text, /Linux VM/);
assert.doesNotMatch(executionBadge({ execution_location: "linux_vm" }).text, /Windows/);
assert.match(dispatchBlockReason({ execution_location: "container", connector_id: null }), /未绑定执行器/);
assert.match(dispatchBlockReason({ execution_location: "linux_vm", connector_id: 3 }), /授权/);
assert.equal(
  dispatchBlockReason({ execution_location: "linux_vm", connector_id: 3, authorization_status: "confirmed" }),
  "",
);

console.log("connector-quick-add.test.ts: PASS");
