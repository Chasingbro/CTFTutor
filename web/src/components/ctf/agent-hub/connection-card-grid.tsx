"use client";

import * as React from "react";

import { Activity, BadgeCheck, Laptop, Loader2, Pencil, PowerOff, SlidersHorizontal, Star } from "lucide-react";
import { toast } from "sonner";

import {
  ConnectionRuntimeConfigDialog,
  ConnectionSelfCheckDialog,
} from "@/components/ctf/agent-hub/connection-diagnostics-dialog";
import { ConnectorQuickAdd } from "@/components/ctf/agent-hub/connector-quick-add";
import { executionBadge, isIsolatedConnection } from "@/components/ctf/agent-hub/connector-quick-add-state";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { http } from "@/lib/api";
import { cn } from "@/lib/utils";

export interface AgentConnection {
  id: number;
  label: string;
  adapter_kind: string;
  base_url: string;
  model: string;
  credential_hint: string;
  is_local_endpoint: boolean;
  command: string;
  workdir: string;
  timeout_ms: number;
  bypass_perms: boolean;
  status: string;
  last_error_code: string;
  // 执行位置与配置来源（计划 KTD3）；旧连接为 server_local + client。
  execution_location?: string;
  connector_id?: number | null;
  discovered_client_id?: number | null;
  config_source?: string;
  llm_profile_id?: number | null;
}

const STATUS_LABELS: Record<string, { text: string; className: string }> = {
  unverified: { text: "未验证", className: "border-muted-foreground/40 text-muted-foreground" },
  ok: { text: "可用", className: "border-emerald-500/60 text-emerald-700 dark:text-emerald-400" },
  error: { text: "异常", className: "border-destructive/60 text-destructive" },
  disabled: { text: "已禁用", className: "border-muted-foreground/40 text-muted-foreground" },
};

const KIND_LABELS: Record<string, string> = {
  "openai-chat": "OpenAI 兼容",
  anthropic: "Anthropic",
  "http-template": "规则模板",
  "claude-cli": "本机 claude（CLI）",
  "pi-cli": "本机 pi（CLI）",
  "custom-cli": "自定义命令（CLI）",
};

function isCLIKind(kind: string): boolean {
  return kind === "claude-cli" || kind === "pi-cli" || kind === "custom-cli";
}

interface ConnectionCardGridProps {
  onChanged: () => void;
  onEdit: (conn: AgentConnection) => void;
}

export function ConnectionCardGrid({ onChanged, onEdit }: ConnectionCardGridProps) {
  const [items, setItems] = React.useState<AgentConnection[] | null>(null);
  const [defaultId, setDefaultId] = React.useState<number | null>(null);
  const [busyId, setBusyId] = React.useState<number | null>(null);
  const [checkTarget, setCheckTarget] = React.useState<{ id: number; label: string } | null>(null);
  const [configTarget, setConfigTarget] = React.useState<{ id: number; label: string } | null>(null);
  const [quickAddOpen, setQuickAddOpen] = React.useState(false);

  const load = React.useCallback(async () => {
    try {
      const [res, defaultRes] = await Promise.all([
        http<{ items: AgentConnection[] }>("/agenthub/connections"),
        http<{ connection_id: number | null }>("/agenthub/default-connection"),
      ]);
      setItems(res.items ?? []);
      setDefaultId(defaultRes.connection_id);
    } catch (err) {
      setItems([]);
      toast.error(err instanceof Error ? err.message : "读取连接失败");
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  const setDefault = async (id: number | null) => {
    try {
      const res = await http<{ connection_id: number | null }>("/agenthub/default-connection", {
        method: "PUT",
        body: JSON.stringify({ connection_id: id }),
      });
      setDefaultId(res.connection_id);
      toast.success(res.connection_id === null ? "已清除默认智能体" : "已设为默认智能体");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "设置默认智能体失败");
    }
  };

  const act = async (id: number, action: "test" | "disable") => {
    setBusyId(id);
    try {
      const res = await http<{ status?: string; error_code?: string }>(`/agenthub/connections/${id}/${action}`, {
        method: "POST",
      });
      if (action === "test") {
        if (res.status === "ok") toast.success("探活成功");
        else toast.error(`探活失败：${res.error_code ?? "未知错误"}`);
      } else {
        toast.success("已停用");
      }
      onChanged();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "操作失败");
    } finally {
      setBusyId(null);
    }
  };

  if (items === null) {
    return (
      <div className="grid grid-cols-1 gap-2">
        {[0, 1].map((i) => (
          <Skeleton key={i} className="h-36 rounded-xl" />
        ))}
      </div>
    );
  }

  const quickAdd = (
    <ConnectorQuickAdd
      open={quickAddOpen}
      onOpenChange={setQuickAddOpen}
      connections={items}
      onAdded={() => {
        onChanged();
        void load();
      }}
    />
  );

  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="text-muted-foreground text-xs">Windows 本机与容器内 CLI 都能接入；执行位置见连接徽标。</div>
        <Button size="sm" variant="secondary" onClick={() => setQuickAddOpen(true)}>
          <Laptop /> 发现本机智能体
        </Button>
      </div>
      {items.length === 0 ? (
        <Empty className="border border-dashed">
          <EmptyHeader>
            <EmptyTitle>还没有连接</EmptyTitle>
            <EmptyDescription>
              点「发现本机智能体」添加已安装的 Claude/pi，或用右上角「添加连接」手动接入
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <div className="grid grid-cols-1 gap-2">
          {items.map((conn) => {
            const st = STATUS_LABELS[conn.status] ?? STATUS_LABELS.unverified;
            const loc = executionBadge(conn);
            const showLoc =
              isCLIKind(conn.adapter_kind) ||
              conn.execution_location === "windows_connector" ||
              isIsolatedConnection(conn);
            return (
              <Card key={conn.id} className="min-w-0 rounded-lg py-0">
                <CardContent className="flex min-w-0 flex-col gap-2 p-2.5 sm:flex-row sm:items-center sm:justify-between">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="truncate font-semibold text-sm">{conn.label}</span>
                        <Badge variant="outline" className="shrink-0 px-1.5 py-0 font-normal text-xs">
                          {isCLIKind(conn.adapter_kind) ? "CLI" : "API"}
                        </Badge>
                        {showLoc ? (
                          <Badge
                            variant="outline"
                            className={cn("shrink-0 px-1.5 py-0 font-normal text-xs", loc.className)}
                          >
                            {loc.text}
                          </Badge>
                        ) : null}
                        {defaultId === conn.id ? <Badge variant="secondary">默认</Badge> : null}
                        {defaultId !== conn.id && conn.status !== "disabled" ? (
                          <Badge variant="outline">候选</Badge>
                        ) : null}
                      </div>
                      <div className="truncate text-muted-foreground text-xs">
                        {KIND_LABELS[conn.adapter_kind] ?? conn.adapter_kind}
                        {conn.model ? ` · ${conn.model}` : ""}
                        {conn.config_source === "llm_profile" ? " · 平台 LLM 配置" : ""}
                      </div>
                    </div>
                    <Badge variant="outline" className={st.className}>
                      {st.text}
                    </Badge>
                  </div>
                  {conn.status === "error" && conn.last_error_code ? (
                    <div className="truncate text-destructive text-xs">最近错误：{conn.last_error_code}</div>
                  ) : null}
                  <div className="flex shrink-0 flex-wrap items-center gap-1">
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      aria-label={
                        defaultId === conn.id ? `清除 ${conn.label} 的默认智能体` : `设 ${conn.label} 为默认智能体`
                      }
                      title={defaultId === conn.id ? "清除默认智能体" : "设为默认智能体"}
                      disabled={conn.status === "disabled"}
                      onClick={() => void setDefault(defaultId === conn.id ? null : conn.id)}
                    >
                      <Star className={defaultId === conn.id ? "fill-current text-amber-500" : ""} />
                    </Button>
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      aria-label={`测试 ${conn.label}`}
                      title="测试连接"
                      disabled={busyId === conn.id || conn.status === "disabled"}
                      onClick={() => void act(conn.id, "test")}
                    >
                      {busyId === conn.id ? <Loader2 className="animate-spin" /> : <BadgeCheck />}
                    </Button>
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      aria-label={`深度自检 ${conn.label}`}
                      title="深度自检（工具链 / 配置种子 / Skills）"
                      disabled={conn.status === "disabled"}
                      onClick={() => setCheckTarget({ id: conn.id, label: conn.label })}
                    >
                      <Activity />
                    </Button>
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      aria-label={`配置与 Skills ${conn.label}`}
                      title="运行配置与 Skills 绑定"
                      disabled={conn.status === "disabled"}
                      onClick={() => setConfigTarget({ id: conn.id, label: conn.label })}
                    >
                      <SlidersHorizontal />
                    </Button>
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      aria-label={`编辑 ${conn.label}`}
                      title="编辑连接"
                      onClick={() => onEdit(conn)}
                    >
                      <Pencil />
                    </Button>
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      aria-label={`停用 ${conn.label}`}
                      title="停用连接"
                      disabled={busyId === conn.id || conn.status === "disabled"}
                      onClick={() => void act(conn.id, "disable")}
                    >
                      <PowerOff />
                    </Button>
                  </div>
                </CardContent>
              </Card>
            );
          })}
        </div>
      )}
      {quickAdd}
      <ConnectionSelfCheckDialog
        connId={checkTarget?.id ?? null}
        connLabel={checkTarget?.label ?? ""}
        open={checkTarget !== null}
        onOpenChange={(v) => {
          if (!v) setCheckTarget(null);
        }}
      />
      <ConnectionRuntimeConfigDialog
        connId={configTarget?.id ?? null}
        connLabel={configTarget?.label ?? ""}
        open={configTarget !== null}
        onOpenChange={(v) => {
          if (!v) setConfigTarget(null);
        }}
      />
    </div>
  );
}
