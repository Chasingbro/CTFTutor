"use client";

import { AgentHubPanel } from "@/components/ctf/agent-hub/agent-hub-panel";

// 管理视图（与全局抽屉共用面板组件）；侧栏「Agent 平台」直达。
export default function AgentHubPage() {
  return (
    <div className="h-[calc(100vh-6rem)] min-h-[540px]">
      <AgentHubPanel standalone />
    </div>
  );
}
