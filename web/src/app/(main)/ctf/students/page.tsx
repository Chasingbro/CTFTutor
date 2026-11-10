"use client";

import * as React from "react";

import { Download, Loader2, Users } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { CtfProgressRow, CtfUserSummary } from "@/lib/types";

/**
 * 选手页（计划书 E2 / D8）：三角色概览、单选手进度、批量导出复盘。
 * 非 owner 打开时只看到自己（后端已按 role 过滤）。
 */
export default function CtfStudentsPage() {
  const [users, setUsers] = React.useState<CtfUserSummary[]>([]);
  const [selected, setSelected] = React.useState<number | null>(null);
  const [progress, setProgress] = React.useState<CtfProgressRow[]>([]);
  const [avg, setAvg] = React.useState(0);
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");
  const [exporting, setExporting] = React.useState(false);

  const loadOverview = React.useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const list = await api.usersOverview();
      setUsers(list);
      if (list.length > 0 && selected === null) {
        setSelected(list[0].id);
      }
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }, [selected]);

  React.useEffect(() => {
    void loadOverview();
  }, [loadOverview]);

  React.useEffect(() => {
    if (selected === null) return;
    let cancelled = false;
    void (async () => {
      try {
        const res = await api.userProgress(selected);
        if (cancelled) return;
        setProgress(res.tasks ?? []);
        setAvg(res.average_cci ?? 0);
      } catch (e) {
        if (!cancelled) setError(errorText(e));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [selected]);

  const exportBatch = async () => {
    setExporting(true);
    try {
      // 后端直接回 Markdown 附件，这里用原生下载，避免把大文档塞进 JSON。
      const res = await fetch("/api/review/export/batch", {
        method: "POST",
        headers: { Authorization: `Bearer ${tokenFromCookie() ?? ""}` },
      });
      if (!res.ok) {
        throw new Error(`导出失败：${res.status}`);
      }
      const blob = await res.blob();
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = "ctf-reviews.md";
      a.click();
      URL.revokeObjectURL(url);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setExporting(false);
    }
  };

  return (
    <div className="flex flex-col gap-6 p-6">
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 font-semibold text-2xl">
            <Users className="size-6" /> 选手
          </h1>
          <p className="mt-1 text-muted-foreground text-sm">
            三角色：owner（部署者）/ coach（同学互评）/ trainee（学生）。
          </p>
        </div>
        <Button variant="outline" onClick={() => void exportBatch()} disabled={exporting}>
          {exporting ? <Loader2 className="size-4 animate-spin" /> : <Download className="size-4" />}
          批量导出复盘
        </Button>
      </header>

      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
      ) : null}

      <section className="grid gap-4 lg:grid-cols-[320px_1fr]">
        <Card>
          <CardHeader>
            <CardTitle className="text-base">用户</CardTitle>
            <CardDescription>{loading ? "加载中…" : `共 ${users.length} 人`}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-1">
            {users.map((u) => (
              <button
                key={u.id}
                type="button"
                onClick={() => setSelected(u.id)}
                className={`flex items-center justify-between rounded-md border px-3 py-2 text-left text-sm ${
                  selected === u.id ? "border-primary bg-primary/5" : ""
                }`}
              >
                <span>
                  {u.username}
                  <span className="text-muted-foreground">
                    {" "}
                    · {u.role} / {u.level}
                  </span>
                </span>
                <span className="text-muted-foreground text-xs">
                  {u.task_count} 题{u.due_reviews > 0 ? ` · 待复习 ${u.due_reviews}` : ""}
                </span>
              </button>
            ))}
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle className="text-base">进度{progress.length > 0 ? ` · 平均 CCI ${avg}` : ""}</CardTitle>
            <CardDescription>CCI 只在同一题库、同一权重下可比（计划书 R6），不要跨题库比较。</CardDescription>
          </CardHeader>
          <CardContent>
            {progress.length === 0 ? (
              <p className="text-muted-foreground text-sm">该选手还没有任务。</p>
            ) : (
              <table className="w-full text-sm">
                <thead className="text-left text-muted-foreground">
                  <tr>
                    <th className="py-2 pr-4">题目</th>
                    <th className="py-2 pr-4">CCI</th>
                    <th className="py-2 pr-4">checkpoint</th>
                    <th className="py-2 pr-4">提示</th>
                    <th className="py-2">状态</th>
                  </tr>
                </thead>
                <tbody>
                  {progress.map((row) => (
                    <tr key={row.task_id} className="border-t">
                      <td className="py-2 pr-4">
                        {row.task_name}
                        <span className="text-muted-foreground"> · {row.mode}</span>
                      </td>
                      <td className="py-2 pr-4 font-medium">{row.cci.toFixed(1)}</td>
                      <td className="py-2 pr-4">
                        {row.checkpoints_hit}/{row.checkpoints_total}
                      </td>
                      <td className="py-2 pr-4">
                        {row.hints_used}/{row.hint_budget}
                      </td>
                      <td className="py-2">{row.completed ? "已完成" : "进行中"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </CardContent>
        </Card>
      </section>
    </div>
  );
}

/** tokenFromCookie 读取 artex_token，供原生 fetch 下载使用。 */
function tokenFromCookie(): string | null {
  if (typeof document === "undefined") return null;
  const match = document.cookie.match(/(?:^|;\s*)artex_token=([^;]+)/);
  return match ? decodeURIComponent(match[1]) : null;
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
