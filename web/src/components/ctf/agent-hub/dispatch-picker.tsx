"use client";

import * as React from "react";

import { Flag, Loader2 } from "lucide-react";
import { toast } from "sonner";

import { DrawerBackButton } from "@/components/ctf/agent-hub/drawer-back-button";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ScrollArea } from "@/components/ui/scroll-area";
import { api, http } from "@/lib/api";

interface TaskItem {
  id: string | number;
  name?: string;
  mode?: string;
  challenge_category?: string;
  challenge_difficulty?: string;
  status?: string;
}

interface DispatchPickerProps {
  connectionId: number;
  onBack: () => void;
  onDispatched: (sessionId: number) => void;
}

function kindLabel(kind: string): string {
  if (kind === "openai-chat" || kind === "anthropic") return "API 型 · 会话式解题";
  if (kind === "claude-cli" || kind === "custom-cli") return "CLI 型 · 本机进程解题";
  return kind;
}

// DispatchPicker 从题库选一道 solve 模式的题派给当前连接。
export function DispatchPicker({ connectionId, onBack, onDispatched }: DispatchPickerProps) {
  const [tasks, setTasks] = React.useState<TaskItem[] | null>(null);
  const [connKind, setConnKind] = React.useState("");
  const [keyword, setKeyword] = React.useState("");
  const [busyId, setBusyId] = React.useState<string | number | null>(null);

  React.useEffect(() => {
    let live = true;
    http<{ items: { id: number; adapter_kind: string }[] }>("/agenthub/connections")
      .then((res) => {
        if (!live) return;
        const hit = (res.items ?? []).find((c) => c.id === connectionId);
        setConnKind(hit?.adapter_kind ?? "");
      })
      .catch(() => undefined);
    api
      .tasks()
      .then((res) => {
        if (!live) return;
        setTasks((res.tasks ?? []).filter((t) => t.mode === "solve"));
      })
      .catch((err) => {
        if (live) {
          setTasks([]);
          toast.error(err instanceof Error ? err.message : "读取题库失败");
        }
      });
    return () => {
      live = false;
    };
  }, [connectionId]);

  const dispatch = async (task: TaskItem) => {
    setBusyId(task.id);
    try {
      const res = await http<{ session_id: number; flag?: { matched: boolean }; error_code?: string }>(
        "/agenthub/dispatch",
        { method: "POST", body: JSON.stringify({ connection_id: connectionId, task_id: Number(task.id) }) },
      );
      if (res.error_code) {
        toast.error(`派发失败：${res.error_code}`);
        return;
      }
      if (res.flag?.matched) {
        toast.success("外部 agent 已给出正确 flag，探针裁决通过");
      } else {
        toast.info("已派发；本轮未解出，可在会话里继续追问");
      }
      onDispatched(res.session_id);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "派发失败");
    } finally {
      setBusyId(null);
    }
  };

  const filtered = (tasks ?? []).filter(
    (t) => !keyword.trim() || (t.name ?? "").toLowerCase().includes(keyword.toLowerCase()),
  );

  return (
    <div className="flex h-full min-h-0 flex-col gap-2 p-4">
      <DrawerBackButton onBack={onBack} label="返回连接列表" />
      <div className="flex items-center gap-2">
        <div className="font-semibold text-sm">指派解题</div>
        {connKind ? (
          <Badge variant="outline" className="text-[10px]">
            {kindLabel(connKind)}
          </Badge>
        ) : null}
      </div>
      <Input placeholder="搜索题名…" value={keyword} onChange={(e) => setKeyword(e.target.value)} />
      <ScrollArea className="min-h-0 flex-1 rounded-lg border p-2">
        {tasks === null ? <LoadingHint /> : <PickerList tasks={filtered} busyId={busyId} onDispatch={dispatch} />}
      </ScrollArea>
      <div className="text-muted-foreground text-xs">
        派发后外部 agent 的回复会做 flag 提取，并用本地探针裁决；未通过时会话保持可追问。
      </div>
    </div>
  );
}

function LoadingHint() {
  return (
    <div className="flex items-center justify-center py-8 text-muted-foreground text-sm">
      <Loader2 className="mr-2 size-4 animate-spin" /> 读取题库…
    </div>
  );
}

function PickerList({
  tasks,
  busyId,
  onDispatch,
}: {
  tasks: TaskItem[];
  busyId: string | number | null;
  onDispatch: (task: TaskItem) => void;
}) {
  if (tasks.length === 0) {
    return <div className="py-8 text-center text-muted-foreground text-sm">没有可选的 solve 模式题目</div>;
  }
  return (
    <div className="flex flex-col gap-1">
      {tasks.map((t) => (
        <div
          key={String(t.id)}
          className="flex items-center justify-between gap-2 rounded-md px-2 py-1.5 hover:bg-muted/60"
        >
          <div className="min-w-0">
            <div className="truncate text-sm">{t.name || `#${t.id}`}</div>
            <div className="flex gap-1 text-muted-foreground text-xs">
              {t.challenge_category ? <span>{t.challenge_category}</span> : null}
              {t.challenge_difficulty ? <span>· {t.challenge_difficulty}</span> : null}
              <span>· #{t.id}</span>
            </div>
          </div>
          <Button size="sm" variant="secondary" disabled={busyId === t.id} onClick={() => onDispatch(t)}>
            {busyId === t.id ? <Loader2 className="animate-spin" /> : <Flag />} 派发
          </Button>
        </div>
      ))}
    </div>
  );
}

// DispatchBadge 是列表里展示 flag 裁决状态的小徽标（复用）。
export function DispatchFlagBadge({ matched }: { matched: boolean }) {
  return matched ? (
    <Badge className="bg-green-600">已解出</Badge>
  ) : (
    <Badge variant="outline" className="text-muted-foreground">
      未解出
    </Badge>
  );
}
