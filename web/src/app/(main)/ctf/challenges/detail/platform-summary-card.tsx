"use client";

import * as React from "react";

import { Check, Loader2, Play, RefreshCw, Square, Timer, X } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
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

interface SubmissionRow {
  id: number;
  state: string;
  source: string;
  sub_flag_id: string;
  requested_by: number;
  masked: string;
  retry_after_ms: number;
  last_error_code: string;
}

const STATE_LABELS: Record<string, string> = {
  intent: "待审批",
  approved: "已批准",
  submitting: "提交中",
  submitted: "已提交",
  rejected: "未通过",
  unknown: "未知（需对账）",
  canceled: "已取消",
};

/**
 * 题目详情「平台提交」卡（D2 spec §10.2）。非平台题（404）不渲染。
 * owner/coach 看到完整审批流；trainee 只看到「我的提交候选」。
 */
export function PlatformSummaryCard({ taskId, canManage }: { taskId: string; canManage: boolean }) {
  const [data, setData] = React.useState<PlatformSummary | null>(null);
  const [rows, setRows] = React.useState<SubmissionRow[]>([]);
  const [hidden, setHidden] = React.useState(false);
  const [busy, setBusy] = React.useState("");
  const [error, setError] = React.useState("");
  const [revealed, setRevealed] = React.useState<{ id: number; flag: string } | null>(null);
  const [flagValue, setFlagValue] = React.useState("");
  const [subFlagID, setSubFlagID] = React.useState("");

  const load = React.useCallback(async () => {
    try {
      const [summary, subs] = await Promise.all([
        http<PlatformSummary>(`/tasks/${taskId}/platform`),
        http<{ items: SubmissionRow[] }>(`/tasks/${taskId}/platform/submissions`).catch(() => ({ items: [] })),
      ]);
      setData(summary);
      setRows(subs.items ?? []);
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

  async function propose() {
    if (!flagValue.trim()) return;
    setBusy("propose");
    try {
      await http(`/tasks/${taskId}/platform/submit-intents`, {
        method: "POST",
        body: JSON.stringify({ value: flagValue.trim(), sub_flag_id: subFlagID.trim() }),
      });
      setFlagValue("");
      toast.success("已提交候选，等待人工确认");
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "提交候选失败");
    } finally {
      setBusy("");
    }
  }

  async function approve(id: number) {
    if (!window.confirm("确认将该候选提交到 CTF2 平台？该动作会真实提交 flag。")) return;
    setBusy(`approve-${id}`);
    try {
      await http(`/platform/submissions/${id}/approve`, { method: "POST", body: JSON.stringify({ confirm: true }) });
      toast.success("已提交平台");
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "提交失败");
    } finally {
      setBusy("");
    }
  }

  async function simple(id: number, path: string, method: string, body?: unknown) {
    setBusy(`${path}-${id}`);
    try {
      await http(`/platform/submissions/${id}/${path}`, { method, body: body ? JSON.stringify(body) : undefined });
      toast.success("操作完成");
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "操作失败");
    } finally {
      setBusy("");
    }
  }

  async function reveal(id: number) {
    setBusy(`reveal-${id}`);
    try {
      const res = await http<{ flag: string }>(`/platform/submissions/${id}/reveal`);
      setRevealed({ id, flag: res.flag });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "查看失败");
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
      <CardContent className="flex flex-col gap-3 text-sm">
        <p>
          环境：{data.environment?.status || "未启动"}
          {(data.environment?.urls ?? []).length > 0 ? (
            <span className="text-muted-foreground ml-2 font-mono text-xs">
              {(data.environment?.urls ?? []).join(" , ")}
            </span>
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

        <div className="flex flex-wrap items-end gap-2 rounded-md border border-dashed p-2">
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">提交 flag 候选（人工确认后才会提交平台）</span>
            <Input
              type="password"
              autoComplete="new-password"
              className="w-64 font-mono"
              placeholder="flag{...}"
              value={flagValue}
              onChange={(e) => setFlagValue(e.target.value)}
            />
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">sub_flag_id（套题必填）</span>
            <Input className="w-40 font-mono" value={subFlagID} onChange={(e) => setSubFlagID(e.target.value)} />
          </div>
          <Button size="sm" disabled={busy !== "" || !flagValue.trim()} onClick={() => void propose()}>
            提交候选
          </Button>
        </div>

        {rows.length > 0 ? (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>提交</TableHead>
                <TableHead>状态</TableHead>
                <TableHead>掩码</TableHead>
                <TableHead>来源</TableHead>
                {canManage ? <TableHead className="text-right">操作</TableHead> : null}
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((sub) => (
                <TableRow key={sub.id}>
                  <TableCell className="font-mono text-xs">#{sub.id}</TableCell>
                  <TableCell>
                    {STATE_LABELS[sub.state] ?? sub.state}
                    {sub.last_error_code ? (
                      <span className="text-muted-foreground ml-1 text-xs">({sub.last_error_code})</span>
                    ) : null}
                  </TableCell>
                  <TableCell className="font-mono text-xs">
                    {revealed?.id === sub.id ? (
                      <span className="text-amber-600 dark:text-amber-400">{revealed.flag}</span>
                    ) : (
                      sub.masked
                    )}
                  </TableCell>
                  <TableCell className="text-xs">{sub.source === "worker" ? "AI" : "人工"}</TableCell>
                  {canManage ? (
                    <TableCell className="text-right">
                      <div className="flex flex-wrap justify-end gap-1">
                        {["intent", "approved", "unknown"].includes(sub.state) ? (
                          <Button
                            size="sm"
                            variant="outline"
                            disabled={busy !== ""}
                            onClick={() => void reveal(sub.id)}
                          >
                            查看
                          </Button>
                        ) : null}
                        {sub.state === "intent" || sub.state === "approved" ? (
                          <>
                            <Button size="sm" disabled={busy !== ""} onClick={() => void approve(sub.id)}>
                              <Check className="size-3.5" /> 批准
                            </Button>
                            <Button
                              size="sm"
                              variant="ghost"
                              disabled={busy !== ""}
                              onClick={() => void simple(sub.id, "reject", "POST")}
                            >
                              <X className="size-3.5" /> 取消
                            </Button>
                          </>
                        ) : null}
                        {sub.state === "unknown" ? (
                          <>
                            <Button
                              size="sm"
                              variant="outline"
                              disabled={busy !== ""}
                              onClick={() => void simple(sub.id, "reconcile", "POST")}
                            >
                              <RefreshCw className="size-3.5" /> 对账
                            </Button>
                            <Button
                              size="sm"
                              variant="ghost"
                              disabled={busy !== ""}
                              onClick={() => void simple(sub.id, "manual-mark", "POST", { mark: "submitted" })}
                            >
                              标记已提交
                            </Button>
                            <Button
                              size="sm"
                              variant="ghost"
                              disabled={busy !== ""}
                              onClick={() => void simple(sub.id, "manual-mark", "POST", { mark: "failed" })}
                            >
                              标记失败
                            </Button>
                          </>
                        ) : null}
                      </div>
                    </TableCell>
                  ) : null}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        ) : (
          <p className="text-muted-foreground text-xs">还没有提交候选。</p>
        )}
      </CardContent>
    </Card>
  );
}
