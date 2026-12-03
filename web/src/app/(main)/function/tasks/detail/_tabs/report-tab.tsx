"use client";

import * as React from "react";

import { CheckIcon, CopyIcon, FileTextIcon, ShieldCheckIcon } from "lucide-react";
import { toast } from "sonner";

import { Markdown } from "@/components/markdown";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Textarea } from "@/components/ui/textarea";
import {
  buildFlagDecisionBody,
  canSubmitFlagDecision,
  describeFlagReviewError,
  describeWriteupLoadError,
  type FlagReviewDecision,
  flagReviewStateLabel,
  isPendingFlagReview,
  type TaskWriteup,
  writeupCopyHint,
} from "@/lib/task-flag-review";
import { fetchTaskWriteup, submitFlagDecision } from "@/lib/task-flag-review-api";
import { copyText } from "@/lib/utils";

const POLL_INTERVAL_MS = 4000;

const noop = (): void => undefined;

function formatTime(value: string | undefined): string {
  if (!value) return "";
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? value : d.toLocaleString("zh-CN");
}

export function ReportTab({ taskId }: { taskId: string }) {
  const [writeup, setWriteup] = React.useState<TaskWriteup | null>(null);
  const [loading, setLoading] = React.useState(true);
  const [loadError, setLoadError] = React.useState<string | null>(null);
  const [pentestBlocked, setPentestBlocked] = React.useState(false);
  const [lastLoadedAt, setLastLoadedAt] = React.useState<string | null>(null);
  const [feedback, setFeedback] = React.useState("");
  const [submitting, setSubmitting] = React.useState<FlagReviewDecision | null>(null);
  const [pendingDecision, setPendingDecision] = React.useState<FlagReviewDecision | null>(null);
  const [copied, setCopied] = React.useState(false);
  const [flagCopied, setFlagCopied] = React.useState(false);

  // 轮询请求不重叠；换任务时 old effect 里的 active 变 false 并 abort，迟到的
  // 响应不会写进新任务的状态。
  const reloadRef = React.useRef<() => void>(noop);
  const taskIdRef = React.useRef(taskId);

  React.useEffect(() => {
    let active = true;
    let stopped = false;
    let busy = false;
    const controller = new AbortController();
    taskIdRef.current = taskId;
    setLoading(true);
    setLoadError(null);
    setPentestBlocked(false);
    setWriteup(null);
    setLastLoadedAt(null);
    setFeedback("");

    async function pull() {
      if (!active || stopped || busy) return;
      busy = true;
      try {
        const data = await fetchTaskWriteup(taskId, controller.signal);
        if (!active) return;
        setWriteup(data);
        setLoadError(null);
        setLastLoadedAt(new Date().toLocaleTimeString("zh-CN"));
      } catch (err) {
        if (!active || controller.signal.aborted) return;
        const info = describeWriteupLoadError(err);
        if (info.pentest) {
          // 渗透任务永远不生成 writeup，继续轮询只是重复 409。
          stopped = true;
          setPentestBlocked(true);
        }
        // 失败时保留上一份报告，只追加提示，不清空。
        setLoadError(info.message);
      } finally {
        busy = false;
        if (active) setLoading(false);
      }
    }

    reloadRef.current = () => {
      void pull();
    };
    void pull();
    const timer = setInterval(() => {
      void pull();
    }, POLL_INTERVAL_MS);
    return () => {
      active = false;
      clearInterval(timer);
      controller.abort();
      reloadRef.current = noop;
    };
  }, [taskId]);

  const review = writeup?.flag_review;
  const candidate = review?.candidate?.trim() ?? "";
  const history = writeup?.flag_review_history ?? [];
  const copyHint = writeupCopyHint(writeup?.markdown ?? "", candidate);

  async function copyMarkdown() {
    const markdown = writeup?.markdown;
    if (!markdown) return;
    const ok = await copyText(markdown);
    if (!ok) {
      toast.error("复制失败，请手动选择文本复制");
      return;
    }
    setCopied(true);
    setTimeout(() => setCopied(false), 1500);
    if (copyHint.warning) {
      toast.warning(copyHint.warning);
    } else if (candidate) {
      toast.success("已复制 Writeup（含 flag），可直接粘贴到平台");
    } else {
      toast.success("已复制 Writeup");
    }
  }

  async function copyCandidate() {
    if (!candidate) return;
    const ok = await copyText(candidate);
    if (!ok) {
      toast.error("复制失败，请手动选中候选 flag 复制");
      return;
    }
    setFlagCopied(true);
    setTimeout(() => setFlagCopied(false), 1500);
    toast.success("已复制候选 flag，请到比赛平台手动提交");
  }

  async function submitDecision(decision: FlagReviewDecision) {
    if (submitting) return;
    if (!review || !isPendingFlagReview(review)) {
      // 轮询已把复核推到终态：关掉对话框，不提交过期决定。
      setPendingDecision(null);
      return;
    }
    const body = buildFlagDecisionBody(decision, feedback);
    if (!body) {
      toast.error("打回前请填写反馈，说明问题与下一步");
      return;
    }
    const taskAtSubmit = taskId;
    setSubmitting(decision);
    try {
      const result = await submitFlagDecision(taskId, review.id, body);
      if (taskAtSubmit !== taskIdRef.current) return;
      toast.success(
        decision === "accepted" ? `已回填平台通过（${result.state}）` : `已打回，任务恢复解题（${result.state}）`,
      );
      setFeedback("");
      setPendingDecision(null);
      reloadRef.current();
    } catch (err) {
      if (taskAtSubmit !== taskIdRef.current) return;
      toast.error(describeFlagReviewError(err).message);
    } finally {
      setSubmitting(null);
    }
  }

  let content: React.ReactNode;
  if (!writeup && loading) {
    content = (
      <div className="flex flex-col items-center justify-center gap-2 rounded-md border border-dashed py-16 text-muted-foreground text-sm">
        <FileTextIcon className="size-8 opacity-40" />
        加载中…
      </div>
    );
  } else if (pentestBlocked) {
    content = (
      <div className="flex flex-col items-center justify-center gap-2 rounded-md border border-dashed py-16 text-muted-foreground text-sm">
        <FileTextIcon className="size-8 opacity-40" />
        渗透测试任务不生成 CTF Writeup
      </div>
    );
  } else if (writeup?.markdown) {
    content = (
      <div className="max-h-[60vh] overflow-auto rounded-md border bg-muted/20 p-4">
        <Markdown text={writeup.markdown} />
      </div>
    );
  } else {
    content = (
      <div className="flex flex-col items-center justify-center gap-2 rounded-md border border-dashed py-16 text-muted-foreground text-sm">
        <FileTextIcon className="size-8 opacity-40" />
        暂无 Writeup
      </div>
    );
  }

  const pendingLabel = pendingDecision === "rejected" ? "打回并继续解题" : "确认平台已通过";

  return (
    <Card>
      <CardHeader className="flex-row items-center justify-between">
        <CardTitle className="flex items-center gap-2 text-sm">
          <FileTextIcon className="size-4" /> CTF Writeup
          {writeup?.mode && <Badge variant="outline">模式：{writeup.mode}</Badge>}
        </CardTitle>
        <div className="flex items-center gap-2">
          {lastLoadedAt && !loadError && (
            <span className="text-muted-foreground text-xs tabular-nums">更新于 {lastLoadedAt}</span>
          )}
          {writeup?.markdown && (
            <Button size="sm" variant="outline" onClick={() => void copyMarkdown()}>
              {copied ? <CheckIcon /> : <CopyIcon />} {copyHint.label}
            </Button>
          )}
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        {loadError && (
          <div className="flex flex-wrap items-center gap-2 rounded-md border border-destructive/40 bg-destructive/5 px-3 py-2 text-destructive text-xs">
            <span className="min-w-0 flex-1 break-all">
              {pentestBlocked ? loadError : `刷新失败：${loadError}`}
              {!pentestBlocked && writeup && lastLoadedAt && `（仍在显示 ${lastLoadedAt} 的结果）`}
            </span>
            {!pentestBlocked && (
              <Button size="sm" variant="outline" onClick={() => reloadRef.current()}>
                重试
              </Button>
            )}
          </div>
        )}

        {content}

        {writeup && review && (
          <div className="space-y-3 rounded-lg border p-4">
            <div className="flex flex-wrap items-center gap-2">
              <ShieldCheckIcon className="size-4 text-muted-foreground" />
              <span className="font-medium text-sm">候选 flag 复核</span>
              <Badge variant={review.state === "pending" ? "secondary" : "outline"}>
                {flagReviewStateLabel(review.state)}
              </Badge>
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <span className="text-muted-foreground text-xs">候选 flag</span>
              {candidate ? (
                <code className="max-w-full break-all rounded bg-muted px-2 py-1 font-mono text-xs">{candidate}</code>
              ) : (
                <span className="text-muted-foreground text-xs">服务未给出候选 flag</span>
              )}
              {candidate && (
                <Button size="sm" variant="outline" onClick={() => void copyCandidate()}>
                  {flagCopied ? <CheckIcon /> : <CopyIcon />} 复制 flag
                </Button>
              )}
            </div>

            <p className="text-muted-foreground text-xs">
              请到比赛平台手动提交上面的 flag。
              <br />
              复制按钮只做复制；下面的回填按钮仅回填结果，不会向平台发送任何请求，本页也不涉及平台凭据。
            </p>

            {isPendingFlagReview(review) && (
              <div className="space-y-2">
                <label htmlFor="flag-review-feedback" className="font-medium text-xs">
                  打回反馈（打回必填，会交给解题侧继续）
                </label>
                <Textarea
                  id="flag-review-feedback"
                  value={feedback}
                  onChange={(e) => setFeedback(e.target.value)}
                  placeholder="例如：flag 大小写不对，重新核对题目给的格式"
                  rows={2}
                  disabled={submitting !== null}
                />
                <div className="flex flex-wrap gap-2">
                  <Button size="sm" disabled={submitting !== null} onClick={() => setPendingDecision("accepted")}>
                    平台已通过
                  </Button>
                  <Button
                    size="sm"
                    variant="destructive"
                    disabled={submitting !== null || !canSubmitFlagDecision("rejected", feedback)}
                    onClick={() => setPendingDecision("rejected")}
                  >
                    打回并继续解题
                  </Button>
                  {submitting && <span className="self-center text-muted-foreground text-xs">提交中…</span>}
                </div>
              </div>
            )}

            {review.state !== "pending" && (
              <div className="space-y-1 text-xs">
                <p>
                  复核结论：{flagReviewStateLabel(review.state)}
                  {review.reviewed_at ? `（${formatTime(review.reviewed_at)}）` : ""}
                </p>
                {review.feedback && <p className="break-all text-muted-foreground">反馈：{review.feedback}</p>}
                <p className="text-muted-foreground">这是人工回填的记录，不是系统对 flag 的验证。</p>
              </div>
            )}

            {history.length > 0 && (
              <div className="space-y-1 border-t pt-2">
                <p className="font-medium text-xs">回填历史</p>
                <ul className="space-y-1 text-muted-foreground text-xs">
                  {history.map((h) => (
                    <li key={h.id} className="flex flex-wrap items-center gap-2">
                      <Badge variant="outline">{flagReviewStateLabel(h.state)}</Badge>
                      <span className="tabular-nums">{formatTime(h.reviewed_at) || formatTime(h.created_at)}</span>
                      {h.candidate && <code className="break-all font-mono">{h.candidate}</code>}
                      {h.feedback && <span className="break-all">反馈：{h.feedback}</span>}
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </div>
        )}

        {writeup && !review && (
          <div className="rounded-lg border border-dashed p-4 text-muted-foreground text-xs">
            服务未返回候选 flag 复核记录，这里只展示 Writeup。没有复核记录时不显示回填按钮，也不会把任务当作已通过。
          </div>
        )}
      </CardContent>

      <AlertDialog
        open={pendingDecision !== null}
        onOpenChange={(open) => {
          if (!open) setPendingDecision(null);
        }}
      >
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>
              {pendingDecision === "rejected" ? "打回这次候选 flag？" : "确认平台已通过？"}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {pendingDecision === "rejected"
                ? "确认后任务恢复解题，反馈会交给解题侧；这不会改变比赛平台上的任何结果。"
                : "确认后任务按你回填的「平台已通过」收尾。系统不会向平台提交或验证 flag，这一步只是登记人工结果。"}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={submitting !== null}>取消</AlertDialogCancel>
            <AlertDialogAction
              variant={pendingDecision === "rejected" ? "destructive" : "default"}
              disabled={submitting !== null || !pendingDecision || !canSubmitFlagDecision(pendingDecision, feedback)}
              onClick={(event) => {
                event.preventDefault();
                if (pendingDecision) void submitDecision(pendingDecision);
              }}
            >
              {submitting ? "提交中…" : pendingLabel}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Card>
  );
}
