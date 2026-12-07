"use client";

import * as React from "react";

import { Check, CheckCircle2, Copy, Flag, Loader2, XCircle } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { api } from "@/lib/api";

export interface FlagReviewRecord {
  id: number;
  state: "pending" | "accepted" | "rejected";
  candidate: string;
  source: string;
  feedback: string;
  created_at: string;
  reviewed_at?: string;
}

export function FlagReviewCard({
  taskId,
  latest,
  history,
  canManage,
  onDecided,
}: {
  taskId: string;
  latest: FlagReviewRecord | null;
  history: FlagReviewRecord[];
  canManage: boolean;
  onDecided: () => void;
}) {
  const [copied, setCopied] = React.useState(false);
  const [rejecting, setRejecting] = React.useState(false);
  const [feedback, setFeedback] = React.useState("平台提交验证未通过，请重新排查真实 flag");
  const [busy, setBusy] = React.useState<"" | "accept" | "reject">("");
  const [error, setError] = React.useState("");

  if (!latest && history.length === 0) return null;

  const copyCandidate = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    } catch {
      // 忽略剪贴板受限
    }
  };

  const decide = async (decision: "accepted" | "rejected") => {
    if (!latest) return;
    setBusy(decision === "accepted" ? "accept" : "reject");
    setError("");
    try {
      await api.decideTaskFlagReview(taskId, latest.id, {
        decision,
        feedback: decision === "rejected" ? feedback.trim() || "平台验证未通过" : "",
      });
      setRejecting(false);
      onDecided();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy("");
    }
  };

  const isPending = latest?.state === "pending";

  return (
    <Card className={isPending ? "border-amber-500/70 bg-amber-500/5" : undefined}>
      <CardHeader className="pb-2">
        <div className="flex items-center justify-between gap-2">
          <CardTitle className="flex items-center gap-1.5 text-sm">
            <Flag className={isPending ? "size-4 text-amber-500" : "size-4 text-emerald-500"} />
            候选 Flag 人工验证
          </CardTitle>
          {latest ? (
            <Badge
              variant={
                latest.state === "accepted" ? "default" : latest.state === "pending" ? "secondary" : "destructive"
              }
              className="text-[11px]"
            >
              {latest.state === "pending" ? "待平台验证" : latest.state === "accepted" ? "已验证通过" : "验证未通过"}
            </Badge>
          ) : null}
        </div>
        <CardDescription className="text-xs">
          {isPending
            ? "请复制下方候选 Flag 手动提交到 CTF 平台，再点击下方按钮确认结果。"
            : "最近一次候选 Flag 的平台人工验证记录。"}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-2.5 text-xs">
        {latest ? (
          <>
            <div className="flex items-center gap-1.5 rounded-md border bg-background px-2.5 py-2">
              <code className="min-w-0 flex-1 break-all font-mono text-xs select-all">
                {latest.candidate || "（候选明文不可用）"}
              </code>
              {latest.candidate ? (
                <Button
                  type="button"
                  size="icon"
                  variant="ghost"
                  className="size-7 shrink-0"
                  onClick={() => void copyCandidate(latest.candidate)}
                  title="复制 Flag"
                >
                  {copied ? <Check className="size-3.5 text-emerald-500" /> : <Copy className="size-3.5" />}
                </Button>
              ) : null}
            </div>

            {error ? <p className="text-destructive text-xs">{error}</p> : null}

            {isPending && canManage ? (
              <div className="flex flex-col gap-2">
                <div className="flex flex-wrap gap-2">
                  <Button
                    type="button"
                    size="sm"
                    className="h-7 gap-1 bg-emerald-600 text-xs text-white hover:bg-emerald-700"
                    disabled={busy !== ""}
                    onClick={() => void decide("accepted")}
                  >
                    {busy === "accept" ? (
                      <Loader2 className="size-3.5 animate-spin" />
                    ) : (
                      <CheckCircle2 className="size-3.5" />
                    )}
                    验证通过
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="h-7 gap-1 border-destructive/40 text-destructive text-xs hover:bg-destructive/10"
                    disabled={busy !== ""}
                    onClick={() => setRejecting((v) => !v)}
                  >
                    <XCircle className="size-3.5" />
                    验证不通过（继续解题）
                  </Button>
                </div>

                {rejecting ? (
                  <div className="flex flex-col gap-1.5 rounded-md border bg-muted/30 p-2">
                    <Input
                      value={feedback}
                      onChange={(e) => setFeedback(e.target.value)}
                      placeholder="填写未通过说明（将喂给 AI 继续解题）"
                      className="h-7 bg-background text-xs"
                    />
                    <div className="flex justify-end gap-1.5">
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        className="h-6 px-2 text-xs"
                        onClick={() => setRejecting(false)}
                      >
                        取消
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        variant="destructive"
                        className="h-6 px-2 text-xs"
                        disabled={busy !== "" || !feedback.trim()}
                        onClick={() => void decide("rejected")}
                      >
                        {busy === "reject" ? <Loader2 className="size-3 animate-spin" /> : null}
                        确认不通过并继续
                      </Button>
                    </div>
                  </div>
                ) : null}
              </div>
            ) : null}
          </>
        ) : null}

        {history.length > 0 ? (
          <details className="text-[11px] text-muted-foreground">
            <summary className="cursor-pointer hover:text-foreground">历史验证记录（{history.length}）</summary>
            <div className="mt-1.5 space-y-1">
              {history.map((item) => (
                <div key={item.id} className="flex items-center justify-between gap-2 rounded border px-2 py-1">
                  <span className="truncate font-mono">{item.candidate || `#${item.id}`}</span>
                  <Badge variant="outline" className="shrink-0 text-[10px]">
                    {item.state === "accepted" ? "通过" : item.state === "rejected" ? "未通过" : "待验证"}
                  </Badge>
                </div>
              ))}
            </div>
          </details>
        ) : null}
      </CardContent>
    </Card>
  );
}
