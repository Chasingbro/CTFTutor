"use client";

import * as React from "react";

import { BadgeCheck, Loader2, MessageSquare, Pencil, PowerOff, Send } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { http } from "@/lib/api";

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
}

const STATUS_LABELS: Record<string, { text: string; className: string }> = {
  unverified: { text: "未验证", className: "border-muted-foreground/40 text-muted-foreground" },
  ok: { text: "可用", className: "border-green-600 text-green-600" },
  error: { text: "异常", className: "border-destructive/60 text-destructive" },
  disabled: { text: "已禁用", className: "border-muted-foreground/40 text-muted-foreground" },
};

const KIND_LABELS: Record<string, string> = {
  "openai-chat": "OpenAI 兼容",
  anthropic: "Anthropic",
  "http-template": "规则模板",
  "claude-cli": "本机 claude（CLI）",
  "custom-cli": "自定义命令（CLI）",
};

function isCLIKind(kind: string): boolean {
  return kind === "claude-cli" || kind === "custom-cli";
}

interface ConnectionCardGridProps {
  onChanged: () => void;
  onEdit: (conn: AgentConnection) => void;
  onOpenSessions: (id: number) => void;
  onDispatch: (id: number) => void;
}

export function ConnectionCardGrid({ onChanged, onEdit, onOpenSessions, onDispatch }: ConnectionCardGridProps) {
  const [items, setItems] = React.useState<AgentConnection[] | null>(null);
  const [busyId, setBusyId] = React.useState<number | null>(null);

  React.useEffect(() => {
    let live = true;
    setItems(null);
    http<{ items: AgentConnection[] }>("/agenthub/connections")
      .then((res) => {
        if (live) setItems(res.items ?? []);
      })
      .catch((err) => {
        if (live) {
          setItems([]);
          toast.error(err instanceof Error ? err.message : "读取连接失败");
        }
      });
    return () => {
      live = false;
    };
  }, []);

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
  if (items.length === 0) {
    return (
      <Empty className="border border-dashed">
        <EmptyHeader>
          <EmptyTitle>还没有连接</EmptyTitle>
          <EmptyDescription>点右上角「添加连接」接入第一个线上 agent 平台</EmptyDescription>
        </EmptyHeader>
      </Empty>
    );
  }
  return (
    <div className="grid grid-cols-1 gap-2">
      {items.map((conn) => {
        const st = STATUS_LABELS[conn.status] ?? STATUS_LABELS.unverified;
        return (
          <Card key={conn.id} className="min-w-0 rounded-lg py-0">
            <CardContent className="flex min-w-0 flex-col gap-2 p-2.5 sm:flex-row sm:items-center sm:justify-between">
              <div className="flex items-start justify-between gap-2">
                <div className="min-w-0">
                  <div className="flex items-center gap-1.5">
                    <span className="truncate font-semibold text-sm">{conn.label}</span>
                    <Badge variant="outline" className="shrink-0 px-1.5 py-0 font-normal text-[10px]">
                      {isCLIKind(conn.adapter_kind) ? "CLI" : "API"}
                    </Badge>
                  </div>
                  <div className="truncate text-muted-foreground text-xs">
                    {KIND_LABELS[conn.adapter_kind] ?? conn.adapter_kind}
                    {conn.model ? ` · ${conn.model}` : ""}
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
                  aria-label={`查看 ${conn.label} 的会话`}
                  title="查看会话"
                  disabled={conn.status === "disabled"}
                  onClick={() => onOpenSessions(conn.id)}
                >
                  <MessageSquare />
                </Button>
                <Button
                  size="icon-sm"
                  variant="ghost"
                  aria-label={`为 ${conn.label} 选择题目`}
                  title="选择题目（旧入口，统一建题流程将替代）"
                  disabled={conn.status === "disabled"}
                  onClick={() => onDispatch(conn.id)}
                >
                  <Send />
                </Button>
                <Button
                  size="icon-sm"
                  variant="ghost"
                  aria-label={`测试 ${conn.label}`}
                  title="测试连接"
                  disabled={busyId === conn.id || conn.status === "disabled"}
                  onClick={() => act(conn.id, "test")}
                >
                  {busyId === conn.id ? <Loader2 className="animate-spin" /> : <BadgeCheck />}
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
                  onClick={() => act(conn.id, "disable")}
                >
                  <PowerOff />
                </Button>
              </div>
            </CardContent>
          </Card>
        );
      })}
    </div>
  );
}
