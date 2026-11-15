"use client";

import * as React from "react";

import { Bot, Plus } from "lucide-react";

import { ConnectionCardGrid } from "@/components/ctf/agent-hub/connection-card-grid";
import { ConnectionFormDialog } from "@/components/ctf/agent-hub/connection-form-dialog";
import { DispatchPicker } from "@/components/ctf/agent-hub/dispatch-picker";
import { SessionView } from "@/components/ctf/agent-hub/session-view";
import { Button } from "@/components/ui/button";
import { useAgentHubStore } from "@/stores/agent-hub/agent-hub-store";

// AgentHubPanel 是线上 Agent 平台接入枢纽的全部内容：连接卡片网格 →
// 会话面板 / 派题选择。抽屉与 /ctf/agent-hub 页面共用本组件。
export function AgentHubPanel() {
  const { view, connectionId, setView, setConnectionId, setSessionId, openDrawer } = useAgentHubStore();
  const [formOpen, setFormOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<null | { id: number; label: string }>(null);
  const [refreshKey, setRefreshKey] = React.useState(0);

  const bumpRefresh = React.useCallback(() => setRefreshKey((k) => k + 1), []);

  if (view === "session" && connectionId) {
    return (
      <SessionView
        key={`sess-${connectionId}-${refreshKey}`}
        connectionId={connectionId}
        initialSessionId={useAgentHubStore.getState().sessionId}
        onBack={() => {
          setSessionId(null);
          setView("connections");
        }}
      />
    );
  }

  if (view === "dispatch" && connectionId) {
    return (
      <DispatchPicker
        key={`disp-${connectionId}-${refreshKey}`}
        connectionId={connectionId}
        onBack={() => setView("connections")}
        onDispatched={(sessionId) => {
          bumpRefresh();
          openDrawer({ view: "session", connectionId, sessionId });
        }}
      />
    );
  }

  return (
    <div className="flex h-full flex-col gap-3 p-4">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">
          <Bot className="size-5 text-primary" />
          <div>
            <div className="font-semibold text-sm">线上 Agent 平台</div>
            <div className="text-muted-foreground text-xs">
              配置外部 agent 服务，开自由会话或指派解题；flag 由本地探针裁决
            </div>
          </div>
        </div>
        <Button
          size="sm"
          onClick={() => {
            setEditing(null);
            setFormOpen(true);
          }}
        >
          <Plus /> 添加连接
        </Button>
      </div>

      <ConnectionCardGrid
        key={refreshKey}
        onChanged={bumpRefresh}
        onEdit={(conn) => {
          setEditing({ id: conn.id, label: conn.label });
          setFormOpen(true);
        }}
        onOpenSessions={(id) => {
          setConnectionId(id);
          setSessionId(null);
          setView("session");
        }}
        onDispatch={(id) => {
          setConnectionId(id);
          setView("dispatch");
        }}
      />

      <ConnectionFormDialog
        open={formOpen}
        editing={editing}
        onOpenChange={setFormOpen}
        onSaved={() => {
          setFormOpen(false);
          bumpRefresh();
        }}
      />
    </div>
  );
}
