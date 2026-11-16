"use client";

import * as React from "react";

import { Bot, Loader2, Send } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { http } from "@/lib/api";
import { useAgentHubStore } from "@/stores/agent-hub/agent-hub-store";

interface AgentHubSessionRow {
  id: number;
  connection_id: number;
  kind: string;
  title: string;
  status: string;
  flag_matched: boolean;
}

interface AgentConnectionItem {
  id: number;
  label: string;
  adapter_kind: string;
  status: string;
}

interface AgentHubDispatchCardProps {
  taskId: string;
  visible: boolean;
}

function sessionStatusText(status: string): string {
  if (status === "done") return "已解出";
  if (status === "canceled") return "已取消";
  return "进行中";
}

// AgentHubDispatchCard 是题目概览里的「派给 Agent 平台」卡：列出该题的
// 派题会话与裁决状态，并可发起新的派发。平台功能未启用时整卡隐藏。
export function AgentHubDispatchCard({ taskId, visible }: AgentHubDispatchCardProps) {
  const [sessions, setSessions] = React.useState<AgentHubSessionRow[] | null>(null);
  const [connections, setConnections] = React.useState<AgentConnectionItem[]>([]);
  const [dialogOpen, setDialogOpen] = React.useState(false);
  const [connId, setConnId] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [available, setAvailable] = React.useState(true);
  const openDrawer = useAgentHubStore((st) => st.openDrawer);

  const load = React.useCallback(async () => {
    if (!visible) return;
    try {
      const res = await http<{ items: AgentHubSessionRow[] }>(`/tasks/${taskId}/agenthub`);
      setSessions(res.items ?? []);
      setAvailable(true);
    } catch (err) {
      // 503 = agent hub 未启用：整卡隐藏。
      if (String(err instanceof Error ? err.message : "").includes("未启用")) {
        setAvailable(false);
        return;
      }
      setSessions([]);
      return;
    }
    try {
      const cres = await http<{ items: AgentConnectionItem[] }>("/agenthub/connections");
      setConnections((cres.items ?? []).filter((c) => c.status !== "disabled"));
    } catch {
      setConnections([]);
    }
  }, [taskId, visible]);

  React.useEffect(() => {
    void load();
  }, [load]);

  const dispatch = async () => {
    if (!connId) {
      toast.error("先选择一个连接");
      return;
    }
    setBusy(true);
    try {
      const res = await http<{ session_id: number; flag?: { matched: boolean }; error_code?: string }>(
        "/agenthub/dispatch",
        { method: "POST", body: JSON.stringify({ connection_id: Number(connId), task_id: Number(taskId) }) },
      );
      if (res.error_code) {
        toast.error(`派发失败：${res.error_code}`);
        return;
      }
      toast.success(res.flag?.matched ? "外部 agent 解出，探针裁决通过" : "已派发；未解出可继续在会话中追问");
      setDialogOpen(false);
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "派发失败");
    } finally {
      setBusy(false);
    }
  };

  if (!visible || !available) return null;

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <Bot className="size-4" /> Agent 平台
        </CardTitle>
        <CardDescription>把这道题派给线上 agent 平台；flag 由本地探针裁决。</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        <Button size="sm" variant="secondary" className="w-fit" onClick={() => setDialogOpen(true)}>
          <Send /> 派给 Agent 平台
        </Button>
        {sessions && sessions.length > 0 ? (
          <div className="flex flex-col gap-1">
            {sessions.map((s) => (
              <div key={s.id} className="flex items-center justify-between gap-2 rounded border px-2 py-1.5">
                <div className="min-w-0">
                  <div className="truncate font-medium text-xs">{s.title || `会话 #${s.id}`}</div>
                  <div className="text-muted-foreground text-xs">连接 #{s.connection_id}</div>
                </div>
                <div className="flex items-center gap-2">
                  <Badge variant="outline" className="text-xs">
                    {s.kind === "cli" ? "CLI · " : ""}
                    {sessionStatusText(s.status)}
                  </Badge>
                  {s.flag_matched ? <Badge className="bg-green-600 text-xs">✓ flag</Badge> : null}
                  <Button
                    size="sm"
                    variant="ghost"
                    className="h-6 px-2 text-xs"
                    onClick={() => openDrawer({ view: "session", connectionId: s.connection_id, sessionId: s.id })}
                  >
                    查看
                  </Button>
                </div>
              </div>
            ))}
          </div>
        ) : (
          <span className="text-muted-foreground text-xs">还没有派题会话</span>
        )}
      </CardContent>

      <Dialog open={dialogOpen} onOpenChange={setDialogOpen}>
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>选择 Agent 平台连接</DialogTitle>
            <DialogDescription>派发会把题面发给外部平台，首轮回复自动做 flag 提取与裁决。</DialogDescription>
          </DialogHeader>
          <div className="grid gap-1.5">
            <Label>连接</Label>
            <Select value={connId} onValueChange={setConnId}>
              <SelectTrigger>
                <SelectValue placeholder="选择连接" />
              </SelectTrigger>
              <SelectContent>
                {connections.map((c) => (
                  <SelectItem key={c.id} value={String(c.id)}>
                    {c.label}（{c.adapter_kind}）
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {connections.length === 0 ? (
              <span className="text-destructive text-xs">没有可用连接；请先到「Agent 平台」添加并探活。</span>
            ) : null}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDialogOpen(false)}>
              取消
            </Button>
            <Button disabled={busy || connections.length === 0} onClick={dispatch}>
              {busy ? <Loader2 className="animate-spin" /> : null} 派发
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </Card>
  );
}
