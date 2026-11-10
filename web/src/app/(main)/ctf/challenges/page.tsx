"use client";

import * as React from "react";

import Link from "next/link";

import { Flag, Loader2, Upload } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { CtfImportPreview, Task } from "@/lib/types";

import { NewChallengeDialog } from "./new-challenge-dialog";

/**
 * 题库页（计划书 A7 / E1）。
 *
 * 上半部分是「CTF 教学」模式下的题目列表；下半部分提供两段式导入：
 * 粘贴 CTFd 导出 JSON 或原生 ChallengeCard JSON → 先预览映射结果 → 确认后才写库。
 * 预览这一步是硬要求：CTFd 的 category 是自由文本，直接入库会污染赛道统计。
 */
export default function CtfChallengesPage() {
  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");
  const [raw, setRaw] = React.useState("");
  const [previews, setPreviews] = React.useState<CtfImportPreview[]>([]);
  const [busy, setBusy] = React.useState(false);
  const [notice, setNotice] = React.useState("");

  const load = React.useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await api.tasks();
      setTasks(res.tasks.filter((t) => t.mode === "solve" || t.mode === "coach"));
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  const onPreview = async () => {
    setBusy(true);
    setNotice("");
    try {
      const parsed = JSON.parse(raw);
      const res = await api.previewChallengeImport(parsed);
      setPreviews(res.previews);
      setNotice(`解析出 ${res.count} 道题，确认后才会写库`);
    } catch (e) {
      setError(errorText(e));
      setPreviews([]);
    } finally {
      setBusy(false);
    }
  };

  const onCommit = async () => {
    if (previews.length === 0) return;
    setBusy(true);
    try {
      const res = await api.commitChallengeImport(previews);
      setNotice(`已导入 ${res.count} 道题`);
      setPreviews([]);
      setRaw("");
      await load();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-6 p-6">
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 font-semibold text-2xl">
            <Flag className="size-6" /> 题库
          </h1>
          <p className="mt-1 text-muted-foreground text-sm">
            只显示 CTF 题目（mode = solve / coach）。渗透测试任务仍在「任务」页。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <NewChallengeDialog onCreated={() => void load()} />
          <Button variant="outline" onClick={() => void load()} disabled={loading}>
            {loading ? <Loader2 className="size-4 animate-spin" /> : null} 刷新
          </Button>
        </div>
      </header>

      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
      ) : null}
      {notice ? (
        <div className="rounded-md border border-emerald-400/40 bg-emerald-400/10 px-4 py-3 text-sm">{notice}</div>
      ) : null}

      <section className="grid gap-3">
        <ChallengeList loading={loading} tasks={tasks} />
      </section>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <Upload className="size-4" /> 批量导入（两段式）
          </CardTitle>
          <CardDescription>
            支持 CTFd 导出 JSON 与原生 ChallengeCard JSON（含 checkpoint）。 第一段只解析预览，第二段确认后才写库。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <textarea
            className="min-h-40 w-full rounded-md border border-input bg-background p-3 font-mono text-xs"
            placeholder='{"name":"web-ssrf-01","category":"Web","description":"..."}'
            value={raw}
            onChange={(e) => setRaw(e.target.value)}
          />
          <div className="flex flex-wrap gap-2">
            <Button onClick={() => void onPreview()} disabled={busy || raw.trim() === ""}>
              解析预览
            </Button>
            <Button variant="default" onClick={() => void onCommit()} disabled={busy || previews.length === 0}>
              确认导入 {previews.length > 0 ? `(${previews.length})` : ""}
            </Button>
          </div>

          {previews.length > 0 ? (
            <div className="overflow-x-auto">
              <table className="w-full text-sm">
                <thead className="text-left text-muted-foreground">
                  <tr>
                    <th className="py-2 pr-4">名称</th>
                    <th className="py-2 pr-4">赛道</th>
                    <th className="py-2 pr-4">预算</th>
                    <th className="py-2 pr-4">checkpoint</th>
                    <th className="py-2 pr-4">来源</th>
                    <th className="py-2">提示</th>
                  </tr>
                </thead>
                <tbody>
                  {previews.map((p) => (
                    <tr key={`${p.source}:${p.name}`} className="border-t">
                      <td className="py-2 pr-4">{p.name || "（未命名）"}</td>
                      <td className="py-2 pr-4">
                        {p.category || <span className="text-amber-600">待确认</span>}
                        {p.category_raw ? <span className="text-muted-foreground"> ({p.category_raw})</span> : null}
                      </td>
                      <td className="py-2 pr-4">{p.hint_budget}</td>
                      <td className="py-2 pr-4">{p.checkpoints?.length ?? 0}</td>
                      <td className="py-2 pr-4">{p.source}</td>
                      <td className="py-2 text-xs">
                        {(p.warnings ?? []).map((w) => (
                          <div key={w} className="text-amber-600">
                            {w}
                          </div>
                        ))}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </CardContent>
      </Card>
    </div>
  );
}

/** ChallengeList 承载三态渲染，避免在 JSX 里堆嵌套三元。 */
function ChallengeList({ loading, tasks }: { loading: boolean; tasks: Task[] }) {
  if (loading) {
    return <p className="text-muted-foreground text-sm">加载中…</p>;
  }
  if (tasks.length === 0) {
    return <p className="text-muted-foreground text-sm">还没有 CTF 题目。用下面的导入或手工建题。</p>;
  }
  return (
    <>
      {tasks.map((t) => (
        <Card key={t.id}>
          <CardHeader>
            <CardTitle className="flex items-center justify-between gap-3 text-base">
              <Link className="hover:underline" href={`/ctf/challenges/detail?id=${encodeURIComponent(t.id)}`}>
                {t.name || t.description}
              </Link>
              <span className="font-normal text-muted-foreground text-xs">
                {t.mode} · {t.challenge_category || t.category_name || "未分类"}
                {t.challenge_hint_mode ? ` · ${t.challenge_hint_mode}` : ""} · {t.status}
              </span>
            </CardTitle>
            <CardDescription className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="line-clamp-2">{t.goal}</span>
              {t.challenge_connection ? <span className="font-mono text-xs">{t.challenge_connection}</span> : null}
              {t.challenge_dispatched_at ? (
                <span className="text-xs">已派发 {t.challenge_dispatched_at}</span>
              ) : (
                <span className="text-amber-600 text-xs">未派发</span>
              )}
            </CardDescription>
          </CardHeader>
        </Card>
      ))}
    </>
  );
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
