"use client";

import * as React from "react";

import { Bot, Plus } from "lucide-react";

import { type AgentConnection, ConnectionCardGrid } from "@/components/ctf/agent-hub/connection-card-grid";
import { ConnectionFormDialog } from "@/components/ctf/agent-hub/connection-form-dialog";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

// AgentHubPanel 只做连接管理（添加 / 编辑 / 探活 / 停用）。会话与派题入口已迁到
// 题目详情的执行区承载解题过程，这里只管理连接。抽屉与
// /ctf/agent-hub 页面共用本组件；standalone 时标题升为页级排版。
export function AgentHubPanel({ standalone = false }: { standalone?: boolean }) {
  const [formOpen, setFormOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<AgentConnection | null>(null);
  const [refreshKey, setRefreshKey] = React.useState(0);

  const bumpRefresh = React.useCallback(() => setRefreshKey((k) => k + 1), []);

  return (
    <div className={cn("flex h-full flex-col gap-3", standalone ? "p-6" : "p-4")}>
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">
          <Bot className={cn("text-primary", standalone ? "size-6" : "size-5")} />
          <div>
            <div className={cn("font-semibold", standalone ? "text-2xl" : "text-sm")}>智能体</div>
            <div className={cn("text-muted-foreground", standalone ? "mt-0.5 text-sm" : "text-xs")}>
              管理本机 CLI 与线上 API 智能体；解题与查看记录请从题目详情的执行区进入。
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
          setEditing(conn);
          setFormOpen(true);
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
