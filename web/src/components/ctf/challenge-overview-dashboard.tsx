"use client";

import * as React from "react";

import {
  Activity,
  ArrowUpRight,
  CheckCircle2,
  FileText,
  Flag,
  GitBranch,
  History,
  Loader2,
  RefreshCw,
  Search,
} from "lucide-react";

import type { FlagReviewRecord } from "@/components/ctf/flag-review-card";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { CtfChallengeAggregate, Finding, IntelGraphResponse, Stats, TaskNode } from "@/lib/types";
import { OverviewFreeze } from "./study-history";

function fmtTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`;
  return String(n);
}

function nodePreview(n: TaskNode): string {
  if (n.payload) {
    try {
      const obj = JSON.parse(n.payload) as Record<string, unknown>;
      for (const k of ["summary", "text", "title", "goal", "name", "description"]) {
        if (typeof obj[k] === "string" && (obj[k] as string).trim()) {
          return (obj[k] as string).trim();
        }
      }
    } catch {
      return n.payload.slice(0, 80);
    }
  }
  return n.type;
}

export interface ChallengeOverviewDashboardProps {
  taskId: string;
  agg: CtfChallengeAggregate;
  flagReview: FlagReviewRecord | null;
  onOpenSessions: () => void;
  onOpenFindings: () => void;
  onOpenReport: () => void;
  onOpenRetro: () => void;
  onOpenBrief: () => void;
  onOpenIntel: () => void;
}

export function ChallengeOverviewDashboard({
  taskId,
  agg,
  flagReview,
  onOpenSessions,
  onOpenFindings,
  onOpenReport,
  onOpenRetro,
  onOpenBrief,
  onOpenIntel,
}: ChallengeOverviewDashboardProps) {
  const [stats, setStats] = React.useState<Stats | null>(null);
  const [intents, setIntents] = React.useState<TaskNode[]>([]);
  const [findings, setFindings] = React.useState<Finding[]>([]);
  const [intel, setIntel] = React.useState<IntelGraphResponse | null>(null);
  const [tokenTotal, setTokenTotal] = React.useState<number>(0);
  const [loading, setLoading] = React.useState(true);
  const [rerunning, setRerunning] = React.useState(false);

  const load = React.useCallback(async () => {
    try {
      const [s, ints, fds, ig, tk] = await Promise.all([
        api.stats(taskId).catch(() => null),
        api.intents(taskId).catch(() => [] as TaskNode[]),
        api.findings(taskId).catch(() => [] as Finding[]),
        api.intelGraph(taskId).catch(() => null),
        api.tokensByModel(taskId).catch(() => ({ models: [] })),
      ]);
      setStats(s);
      setIntents(ints);
      setFindings(fds);
      setIntel(ig);
      const sum = (tk.models ?? []).reduce((acc, m) => acc + (m.input_tokens || 0) + (m.output_tokens || 0), 0);
      setTokenTotal(sum);
    } finally {
      setLoading(false);
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
    const timer = window.setInterval(() => void load(), 10_000);
    return () => window.clearInterval(timer);
  }, [load]);

  const blockedCount = intents.filter((n) => n.state === "blocked" || n.state === "exhausted").length;
  const runningCount = intents.filter((n) => n.state === "running").length;
  const doneCount = intents.filter((n) => n.state === "done" || n.state === "completed").length;

  const intelNodes = intel?.nodes ?? [];
  const intelConfirmed = intelNodes.filter((n) => n.state === "confirmed" || n.state === "done").length;
  const intelDismissed = intelNodes.filter((n) => n.state === "dismissed" || n.state === "falsified").length;
  const latestIntel = intelNodes.slice(-2).reverse();

  const handleRerunBlocked = async (e: React.MouseEvent) => {
    e.stopPropagation();
    setRerunning(true);
    try {
      await api.rerunBlocked(taskId);
      await load();
    } finally {
      setRerunning(false);
    }
  };

  if (loading && !stats && intelNodes.length === 0) {
    return (
      <div className="flex items-center gap-2 py-8 text-muted-foreground text-xs">
        <Loader2 className="size-4 animate-spin" /> 加载任务总览…
      </div>
    );
  }

  return (
    <div className="grid gap-3 md:grid-cols-2">
      <div className="min-w-0 md:col-span-2">
        <OverviewFreeze key={taskId + ":" + agg.task.status} taskId={taskId} />
      </div>
      {/* 1. 流程进度卡 → 点击跳转「会话」 */}
      <Card
        role="button"
        tabIndex={0}
        onClick={onOpenSessions}
        onKeyDown={(e) => e.key === "Enter" && onOpenSessions()}
        className="cursor-pointer transition-colors hover:border-primary/40 hover:bg-muted/15"
      >
        <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-2">
          <CardTitle className="flex items-center gap-1.5 text-sm font-medium">
            <Activity className="size-4 text-sky-500" /> 流程进度
          </CardTitle>
          <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
            会话 <ArrowUpRight className="size-3.5" />
          </span>
        </CardHeader>
        <CardContent className="flex flex-col gap-2 text-xs">
          <div className="flex flex-wrap items-center gap-2">
            <StatusBadge domain="task" value={agg.task.status} dot />
            <span className="text-muted-foreground">
              意图 {intents.length}（在跑 {runningCount} · 完成 {doneCount}）
            </span>
          </div>
          <div className="flex flex-wrap items-center justify-between gap-2 text-muted-foreground">
            <span>累计 Token：{fmtTokens(tokenTotal)}</span>
            {blockedCount > 0 ? (
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-6 gap-1 px-2 text-[11px]"
                disabled={rerunning}
                onClick={(e) => void handleRerunBlocked(e)}
              >
                {rerunning ? <Loader2 className="size-3 animate-spin" /> : <RefreshCw className="size-3" />}
                重跑阻塞 ({blockedCount})
              </Button>
            ) : null}
          </div>
        </CardContent>
      </Card>

      {/* 2. Flag 概况卡 → 点击跳转右侧「题面」 */}
      <Card
        role="button"
        tabIndex={0}
        onClick={onOpenBrief}
        onKeyDown={(e) => e.key === "Enter" && onOpenBrief()}
        className={
          flagReview?.state === "pending"
            ? "cursor-pointer border-amber-500/60 bg-amber-500/5 transition-colors hover:border-amber-500"
            : "cursor-pointer transition-colors hover:border-primary/40 hover:bg-muted/15"
        }
      >
        <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-2">
          <CardTitle className="flex items-center gap-1.5 text-sm font-medium">
            <Flag className={flagReview?.state === "pending" ? "size-4 text-amber-500" : "size-4 text-emerald-500"} />
            Flag 状态
          </CardTitle>
          <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
            题面 <ArrowUpRight className="size-3.5" />
          </span>
        </CardHeader>
        <CardContent className="flex flex-col gap-2 text-xs">
          {flagReview ? (
            <>
              <div className="flex items-center gap-2">
                <Badge
                  variant={
                    flagReview.state === "accepted"
                      ? "default"
                      : flagReview.state === "pending"
                        ? "secondary"
                        : "destructive"
                  }
                  className="text-[11px]"
                >
                  {flagReview.state === "pending"
                    ? "待人工验证"
                    : flagReview.state === "accepted"
                      ? "已验证通过"
                      : "未通过"}
                </Badge>
                <span className="text-muted-foreground">来源：{flagReview.source || "自动捕获"}</span>
              </div>
              <code className="truncate rounded border bg-background px-2 py-1 font-mono text-[11px]">
                {flagReview.candidate || "（已记录候选，点此查看）"}
              </code>
            </>
          ) : (
            <div className="flex items-center gap-1.5 text-muted-foreground">
              <CheckCircle2 className="size-3.5 opacity-60" />
              <span>尚未捕获候选 Flag；点击进入题面查看靶机或手动提交。</span>
            </div>
          )}
        </CardContent>
      </Card>

      {/* 3. 情报概况卡 → 点击跳转右侧「情报」 */}
      <Card
        role="button"
        tabIndex={0}
        onClick={onOpenIntel}
        onKeyDown={(e) => e.key === "Enter" && onOpenIntel()}
        className="cursor-pointer transition-colors hover:border-primary/40 hover:bg-muted/15"
      >
        <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-2">
          <CardTitle className="flex items-center gap-1.5 text-sm font-medium">
            <GitBranch className="size-4 text-violet-500" /> 情报概况
          </CardTitle>
          <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
            情报 <ArrowUpRight className="size-3.5" />
          </span>
        </CardHeader>
        <CardContent className="flex flex-col gap-1.5 text-xs">
          <div className="text-muted-foreground">
            节点 {intelNodes.length} · 已确认 {intelConfirmed} · 已证伪 {intelDismissed}
          </div>
          {latestIntel.length > 0 ? (
            <div className="space-y-1">
              {latestIntel.map((n) => (
                <div key={n.id} className="truncate rounded bg-muted/40 px-2 py-1 text-[11px]">
                  #{n.id} {nodePreview(n)}
                </div>
              ))}
            </div>
          ) : (
            <span className="text-muted-foreground">暂无情报节点，启动解题后实时生成。</span>
          )}
        </CardContent>
      </Card>

      {/* 4. 发现概况卡 → 点击跳转「发现」 */}
      <Card
        role="button"
        tabIndex={0}
        onClick={onOpenFindings}
        onKeyDown={(e) => e.key === "Enter" && onOpenFindings()}
        className="cursor-pointer transition-colors hover:border-primary/40 hover:bg-muted/15"
      >
        <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-2">
          <CardTitle className="flex items-center gap-1.5 text-sm font-medium">
            <Search className="size-4 text-amber-500" /> 关键发现
          </CardTitle>
          <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
            发现 <ArrowUpRight className="size-3.5" />
          </span>
        </CardHeader>
        <CardContent className="flex flex-col gap-1.5 text-xs">
          <div className="text-muted-foreground">已记录 {findings.length} 条漏洞或关键线索</div>
          {findings.length > 0 ? (
            <div className="space-y-1">
              {findings.slice(0, 2).map((f) => (
                <div key={f.id} className="flex items-center justify-between gap-2 rounded bg-muted/40 px-2 py-1 text-[11px]">
                  <span className="truncate">{f.name || f.vulnclass || `发现 #${f.id}`}</span>
                  {f.severity ? <Badge variant="outline" className="h-4 px-1 text-[10px]">{f.severity}</Badge> : null}
                </div>
              ))}
            </div>
          ) : (
            <span className="text-muted-foreground">暂无发现记录。</span>
          )}
        </CardContent>
      </Card>

      {/* 5. 报告概况卡 → 点击跳转「报告」 */}
      <Card
        role="button"
        tabIndex={0}
        onClick={onOpenReport}
        onKeyDown={(e) => e.key === "Enter" && onOpenReport()}
        className="cursor-pointer transition-colors hover:border-primary/40 hover:bg-muted/15 md:col-span-2"
      >
        <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-2">
          <CardTitle className="flex items-center gap-1.5 text-sm font-medium">
            <FileText className="size-4 text-emerald-600" /> Writeup 报告
          </CardTitle>
          <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
            报告 <ArrowUpRight className="size-3.5" />
          </span>
        </CardHeader>
        <CardContent className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
          <span>
            {agg.task.status === "done"
              ? "任务已完成，可查看完整解题 Writeup 与复盘摘要。"
              : "任务进行中，报告页将随解题轨迹自动汇总过程与结论。"}
          </span>
          <span className="font-mono text-[11px]">
            靶机：{agg.challenge.connection_info || "未填写"}
          </span>
        </CardContent>
      </Card>

      {/* 6. 任务复盘卡 → 进入「复盘」页签（与「审计」并列） */}
      <Card
        role="button"
        tabIndex={0}
        onClick={onOpenRetro}
        onKeyDown={(e) => e.key === "Enter" && onOpenRetro()}
        className="cursor-pointer transition-colors hover:border-primary/40 hover:bg-muted/15"
      >
        <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-2">
          <CardTitle className="flex items-center gap-1.5 text-sm font-medium">
            <History className="size-4 text-slate-500" /> 任务复盘
          </CardTitle>
          <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
            复盘 <ArrowUpRight className="size-3.5" />
          </span>
        </CardHeader>
        <CardContent className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
          <span>
            {agg.task.status === "paused" ||
            agg.task.status === "done" ||
            agg.task.status === "failed" ||
            agg.task.status === "timeout"
              ? "任务已暂停或结束，可由人发起复盘快照。"
              : "任务暂停或结束后才能由人发起复盘。"}
          </span>
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="h-6 px-2 text-[11px]"
            onClick={(e) => {
              e.stopPropagation();
              onOpenRetro();
            }}
          >
            复盘
          </Button>
        </CardContent>
      </Card>
    </div>
  );
}
