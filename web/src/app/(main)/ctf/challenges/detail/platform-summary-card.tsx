"use client";

import * as React from "react";

import { Loader2, Play, Square, Timer } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { http } from "@/lib/api";

interface PlatformSummary {
  id: number;
  challenge_id: string;
  remote_key: string;
  title: string;
  suite_mode: string;
  status: string;
  environment: { id: string; status: string; urls: string[] };
}

/**
 * 题目详情「平台提交」卡（D2 spec §10.2）。非平台题（404）不渲染。
 * 提交候选、reveal、审批与对账在后续里程碑填充。
 */
export function PlatformSummaryCard({ taskId, canManage }: { taskId: string; canManage: boolean }) {
  const [data, setData] = React.useState<PlatformSummary | null>(null);
  const [hidden, setHidden] = React.useState(false);
  const [busy, setBusy] = React.useState("");
  const [error, setError] = React.useState("");

  const load = React.useCallback(async () => {
    try {
      const res = await http<PlatformSummary>(`/tasks/${taskId}/platform`);
      setData(res);
      setHidden(false);
    } catch {
      setHidden(true);
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function run(action: "start" | "extend" | "stop") {
    if (!data) return;
    setBusy(action);
    setError("");
    try {
      if (action === "stop") {
        await http(`/platform/challenges/${data.id}/environment`, { method: "DELETE" });
      } else {
        await http(`/platform/challenges/${data.id}/environment/${action}`, { method: "POST" });
      }
      toast.success(action === "stop" ? "环境已停止" : "环境已就绪");
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : "操作失败");
    } finally {
      setBusy("");
    }
  }

  if (hidden || !data) return null;

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">平台提交</CardTitle>
        <CardDescription>
          {data.title} · {data.challenge_id} · suite={data.suite_mode} · {data.status}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        <p>
          环境：{data.environment.status || "未启动"}
          {data.environment.urls.length > 0 ? (
            <span className="text-muted-foreground ml-2 font-mono text-xs">{data.environment.urls.join(" , ")}</span>
          ) : null}
        </p>
        {error ? <p className="text-destructive text-xs">{error}</p> : null}
        {canManage ? (
          <div className="flex flex-wrap gap-2">
            <Button size="sm" disabled={busy !== ""} onClick={() => void run("start")}>
              {busy === "start" ? <Loader2 className="size-4 animate-spin" /> : <Play className="size-4" />}
              启动环境
            </Button>
            <Button size="sm" variant="outline" disabled={busy !== ""} onClick={() => void run("extend")}>
              <Timer className="size-4" /> 续期
            </Button>
            <Button size="sm" variant="ghost" disabled={busy !== ""} onClick={() => void run("stop")}>
              <Square className="size-4" /> 停止
            </Button>
          </div>
        ) : null}
        <p className="text-muted-foreground text-xs">提交候选与审批：解出后请通过统一提交入口提出候选，人工确认后才会提交平台。</p>
      </CardContent>
    </Card>
  );
}
