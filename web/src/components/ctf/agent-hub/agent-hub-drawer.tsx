"use client";

import { AgentHubPanel } from "@/components/ctf/agent-hub/agent-hub-panel";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { useAgentHubStore } from "@/stores/agent-hub/agent-hub-store";

// 全局抽屉：挂在 (main)/layout，任意页面可通过 useAgentHubStore 唤出。
export function AgentHubDrawer() {
  const { open, closeDrawer } = useAgentHubStore();
  return (
    <Sheet open={open} onOpenChange={(o) => (o ? null : closeDrawer())}>
      <SheetContent side="right" className="flex flex-col gap-0 p-0 sm:max-w-2xl">
        <SheetHeader className="border-b p-4">
          <SheetTitle>智能体</SheetTitle>
          <SheetDescription>管理本机 CLI 与线上 API 智能体连接；解题请在题目详情执行区进入。</SheetDescription>
        </SheetHeader>
        <div className="min-h-0 flex-1 overflow-hidden">
          <AgentHubPanel />
        </div>
      </SheetContent>
    </Sheet>
  );
}
