"use client";

import * as React from "react";

import { BellRing, BookOpenCheck, Loader2 } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { CtfDueReview, CtfWeakNode } from "@/lib/types";

/**
 * 复习页（计划书 D4–D9）：到期节点、薄弱知识节点 top3、SM-2 结果提交。
 * 「薄弱点」全部可追溯到具体 checkpoint，这是诊断可信的前提。
 */
export default function CtfReviewPage() {
  const [due, setDue] = React.useState<CtfDueReview[]>([]);
  const [weak, setWeak] = React.useState<CtfWeakNode[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");
  const [notice, setNotice] = React.useState("");
  const [busy, setBusy] = React.useState("");

  const load = React.useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [d, w] = await Promise.all([api.dueReviews(), api.weaknessTop()]);
      setDue(d);
      setWeak(w);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  const submit = async (nodeId: string, correct: boolean) => {
    setBusy(nodeId);
    setNotice("");
    try {
      const res = await api.submitReviewResult(nodeId, correct);
      setNotice(`${nodeId} 已记录，下次复习：${formatDate(res.next_due)}`);
      await load();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const remind = async () => {
    setBusy("remind");
    setNotice("");
    try {
      const res = await api.remindReviews();
      setNotice(
        res.channels_sent > 0
          ? `已通过 ${res.channels_sent} 个渠道推送复习提醒`
          : "没有启用中的通知渠道，未推送（可在「通知推送」里配置）",
      );
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy("");
    }
  };

  return (
    <div className="flex flex-col gap-6 p-6">
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 font-semibold text-2xl">
            <BookOpenCheck className="size-6" /> 复习
          </h1>
          <p className="mt-1 text-muted-foreground text-sm">
            到期节点按 SM-2 推进；薄弱点按未命中率排序，可追溯到具体 checkpoint。
          </p>
        </div>
        <div className="flex gap-2">
          <Button variant="outline" onClick={() => void load()} disabled={loading}>
            {loading ? <Loader2 className="size-4 animate-spin" /> : null} 刷新
          </Button>
          <Button onClick={() => void remind()} disabled={busy === "remind"}>
            <BellRing className="size-4" /> 立即提醒
          </Button>
        </div>
      </header>

      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
      ) : null}
      {notice ? (
        <div className="rounded-md border border-sky-400/40 bg-sky-400/10 px-4 py-3 text-sm">{notice}</div>
      ) : null}

      <Card>
        <CardHeader>
          <CardTitle className="text-base">到期待复习（{due.length}）</CardTitle>
          <CardDescription>答对间隔按倍率推进，答错回到 1 天。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {due.length === 0 ? (
            <p className="text-muted-foreground text-sm">没有到期节点。</p>
          ) : (
            due.map((d) => (
              <div
                key={d.node_id}
                className="flex flex-wrap items-center justify-between gap-3 rounded-md border px-3 py-2"
              >
                <div className="text-sm">
                  <span className="font-medium">{d.name || d.node_id}</span>
                  <span className="text-muted-foreground">
                    {" "}
                    · {d.node_id} · 间隔 {d.interval_days} 天
                  </span>
                </div>
                <div className="flex gap-2">
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={busy === d.node_id}
                    onClick={() => void submit(d.node_id, true)}
                  >
                    会了
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={busy === d.node_id}
                    onClick={() => void submit(d.node_id, false)}
                  >
                    不会
                  </Button>
                </div>
              </div>
            ))
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">薄弱知识节点 top3</CardTitle>
          <CardDescription>「未命中/总数」越高越薄弱；每项都列出对应的 task:checkpoint，可回查轨迹。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {weak.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              暂无数据。需要先在做题时给 checkpoint 填 concept 并跑过探针。
            </p>
          ) : (
            weak.map((w) => (
              <div key={w.concept} className="rounded-md border px-3 py-2 text-sm">
                <div className="flex items-center justify-between gap-3">
                  <span className="font-medium">{w.concept}</span>
                  <span className="text-amber-600">
                    {w.missed}/{w.total} 未命中
                  </span>
                </div>
                <div className="mt-1 font-mono text-muted-foreground text-xs">{w.checkpoints.join(" · ")}</div>
              </div>
            ))
          )}
        </CardContent>
      </Card>
    </div>
  );
}

function formatDate(raw: string): string {
  const d = new Date(raw);
  return Number.isNaN(d.getTime()) ? raw : d.toLocaleString();
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
