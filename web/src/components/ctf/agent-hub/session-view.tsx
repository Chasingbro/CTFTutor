"use client";

import * as React from "react";

import { Loader2, Plus, Send, User } from "lucide-react";
import { toast } from "sonner";

import { DrawerBackButton } from "@/components/ctf/agent-hub/drawer-back-button";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ScrollArea } from "@/components/ui/scroll-area";
import { http } from "@/lib/api";
import { cn } from "@/lib/utils";

interface AgentSessionRow {
  id: number;
  connection_id: number;
  task_id: number | null;
  kind: string;
  title: string;
  status: string;
  flag_matched: boolean;
  last_activity_at: string;
}

interface AgentTurn {
  id: number;
  role: string;
  content: string;
  elapsed_ms: number;
}

interface SessionViewProps {
  connectionId: number;
  initialSessionId: number | null;
  onBack: () => void;
}

function TurnAvatar({ role }: { role: string }) {
  if (role === "assistant") {
    return (
      <div className="mt-1 flex size-6 shrink-0 items-center justify-center rounded-full bg-primary/10">
        <span className="font-bold text-primary text-xs">AI</span>
      </div>
    );
  }
  if (role === "user") {
    return (
      <div className="mt-1 flex size-6 shrink-0 items-center justify-center rounded-full bg-muted">
        <User className="size-3.5" />
      </div>
    );
  }
  return null;
}

export function SessionView({ connectionId, initialSessionId, onBack }: SessionViewProps) {
  const [sessions, setSessions] = React.useState<AgentSessionRow[]>([]);
  const [activeId, setActiveId] = React.useState<number | null>(initialSessionId);
  const [turns, setTurns] = React.useState<AgentTurn[]>([]);
  const [input, setInput] = React.useState("");
  const [sending, setSending] = React.useState(false);
  const [status, setStatus] = React.useState<string>("");

  const loadSessions = React.useCallback(async () => {
    try {
      const res = await http<{ items: AgentSessionRow[] }>(`/agenthub/connections/${connectionId}/sessions`);
      setSessions(res.items ?? []);
      setActiveId((cur) => cur ?? res.items?.[0]?.id ?? null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "读取会话失败");
    }
  }, [connectionId]);

  const loadTurns = React.useCallback(async (id: number) => {
    try {
      const res = await http<{ items: AgentTurn[]; session: { status: string } }>(`/agenthub/sessions/${id}/turns`);
      setTurns(res.items ?? []);
      setStatus(res.session?.status ?? "");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "读取回合失败");
    }
  }, []);

  React.useEffect(() => {
    void loadSessions();
  }, [loadSessions]);

  React.useEffect(() => {
    if (activeId) void loadTurns(activeId);
  }, [activeId, loadTurns]);

  // awaiting_reply 时轮询回合，直到状态回到 open/done。
  React.useEffect(() => {
    if (!activeId || status !== "awaiting_reply") return;
    const t = setInterval(() => loadTurns(activeId), 3000);
    return () => clearInterval(t);
  }, [activeId, status, loadTurns]);

  const newSession = async () => {
    try {
      const res = await http<{ id: number }>("/agenthub/sessions", {
        method: "POST",
        body: JSON.stringify({ connection_id: connectionId, title: "自由会话" }),
      });
      setActiveId(res.id);
      await loadSessions();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "创建会话失败");
    }
  };

  const send = async () => {
    const text = input.trim();
    if (!text || !activeId) return;
    setSending(true);
    setInput("");
    try {
      const res = await http<{ reply?: string; session_status?: string; error?: string; error_code?: string }>(
        `/agenthub/sessions/${activeId}/messages`,
        { method: "POST", body: JSON.stringify({ text }) },
      );
      if (res.error_code) {
        toast.error(`发送失败：${res.error_code}`);
      }
      await loadTurns(activeId);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "发送失败");
      await loadTurns(activeId);
    } finally {
      setSending(false);
    }
  };

  return (
    <div className="flex h-full min-h-0 flex-col gap-2 p-4">
      <DrawerBackButton onBack={onBack} label="返回连接列表" />
      <div className="flex items-center gap-2 overflow-x-auto pb-1">
        <Button size="sm" variant="outline" onClick={newSession}>
          <Plus /> 新会话
        </Button>
        {sessions.map((s) => (
          <Button
            key={s.id}
            size="sm"
            variant={s.id === activeId ? "secondary" : "ghost"}
            className="max-w-44 shrink-0"
            onClick={() => setActiveId(s.id)}
          >
            <span className="truncate">{s.title || `会话 #${s.id}`}</span>
            {s.flag_matched ? <Badge className="ml-1 bg-green-600">✓</Badge> : null}
          </Button>
        ))}
      </div>

      {activeId ? (
        <>
          <ScrollArea className="min-h-0 flex-1 rounded-lg border p-3">
            <div className="flex flex-col gap-3">
              {turns.map((t) => (
                <div key={t.id} className={cn("flex gap-2", t.role === "user" ? "justify-end" : "justify-start")}>
                  <TurnAvatar role={t.role} />
                  <div
                    className={cn(
                      "max-w-[85%] whitespace-pre-wrap break-words rounded-lg px-3 py-2 text-sm",
                      t.role === "user" && "bg-primary text-primary-foreground",
                      t.role === "assistant" && "bg-muted",
                      t.role === "error" && "border border-destructive/40 bg-destructive/10 text-destructive",
                    )}
                  >
                    {t.content}
                    {t.elapsed_ms > 0 ? (
                      <span className="ml-2 text-[10px] opacity-60">{(t.elapsed_ms / 1000).toFixed(1)}s</span>
                    ) : null}
                  </div>
                </div>
              ))}
              {turns.length === 0 ? (
                <div className="py-8 text-center text-muted-foreground text-sm">还没有消息，输入开始对话</div>
              ) : null}
              {status === "awaiting_reply" ? (
                <div className="flex items-center gap-2 text-muted-foreground text-sm">
                  <Loader2 className="size-4 animate-spin" /> 平台生成中…
                </div>
              ) : null}
            </div>
          </ScrollArea>
          <div className="flex gap-2">
            <Input
              value={input}
              onChange={(e) => setInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !e.nativeEvent.isComposing && !sending) void send();
              }}
              placeholder={status === "awaiting_reply" ? "等待回复中…" : "输入消息，Enter 发送"}
              disabled={sending || status === "awaiting_reply" || status === "canceled"}
            />
            <Button size="icon" disabled={sending || !input.trim() || status === "canceled"} onClick={send}>
              {sending ? <Loader2 className="animate-spin" /> : <Send />}
            </Button>
          </div>
        </>
      ) : (
        <div className="flex flex-1 items-center justify-center text-muted-foreground text-sm">
          没有会话，点「新会话」开始
        </div>
      )}
    </div>
  );
}
