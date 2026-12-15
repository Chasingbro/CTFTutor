"use client";

import * as React from "react";

import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";

import {
  Check,
  ChevronLeft,
  ChevronRight,
  Download,
  Loader2,
  Lock,
  PanelRightClose,
  PanelRightOpen,
  Paperclip,
  Pause,
  Play,
  RefreshCw,
  Rocket,
  Settings,
  ShieldAlert,
  Sparkles,
  Trash2,
  Upload,
  X,
} from "lucide-react";

import { FindingsTab } from "@/app/(main)/function/tasks/detail/_tabs/findings-tab";
import { InterceptTab } from "@/app/(main)/function/tasks/detail/_tabs/intercept-tab";
import { ReportTab } from "@/app/(main)/function/tasks/detail/_tabs/report-tab";
import { AssistantPanelBody } from "@/components/assistant/assistant-sidebar";
import { BenchmarkStatusBar } from "@/components/ctf/benchmark-status-bar";
import { StudyStatsPanel } from "@/components/ctf/study-panel";
import { WorkspaceAuditPanel } from "@/components/ctf/workspace-audit-panel";
import { ChallengeOverviewDashboard } from "@/components/ctf/challenge-overview-dashboard";
import { FlagReviewCard, type FlagReviewRecord } from "@/components/ctf/flag-review-card";
import { IntelGraphWorkbench } from "@/components/ctf/intel-graph-workbench";
import { TaskKBHitsCard } from "@/components/ctf/task-kb-hits-card";
import { RetryTaskDialog } from "@/components/ctf/retry-task-dialog";
import { RuntimeRetroTaskPanel } from "@/components/ctf/runtime-retro-task-panel";
import { SolveRunSection } from "@/components/ctf/solve-run-section";
import { StrategySettingsDialog } from "@/components/ctf/strategy-settings-dialog";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { SidebarTrigger, useSidebar } from "@/components/ui/sidebar";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import { statusMeta } from "@/lib/status";
import type {
  CtfChallengeAggregate,
  CtfChallengeCard,
  CtfChallengeFile,
  CtfCheckpoint,
  CtfDiagnosis,
  CtfScoreResponse,
} from "@/lib/types";

import { AgentHubDispatchCard } from "./agent-hub-dispatch-card";
import { PlatformSummaryCard } from "./platform-summary-card";

const CATEGORIES = ["web", "pwn", "rev", "crypto", "forensics", "misc"];
const DIFFICULTIES = ["easy", "medium", "hard"];

export default function CtfChallengeDetailPage() {
  // useSearchParams 必须位于 Suspense 边界内才能静态导出。
  return (
    <React.Suspense fallback={null}>
      <CtfChallengeDetailRoute />
    </React.Suspense>
  );
}

// 静态导出（output: export）不支持动态路由，与 findings 详情页一致改用 ?id=。
// key 让同一路由换 id 时整体重挂载：授权勾选、checkpoint 选择等一次性状态不会串题。
const RIGHT_TAB_VALUES = new Set(["overview", "intel", "files", "settings", "copilot"]);
const EXEC_SUB_TABS = [
  { value: "overview", label: "总览" },
  { value: "runs", label: "会话" },
  { value: "intel", label: "大屏情报图" },
  { value: "kb", label: "知识库命中" },
  { value: "findings", label: "发现" },
  { value: "report", label: "报告" },
  { value: "study", label: "题目统计" },
  { value: "audit", label: "审计" },
  { value: "retro", label: "复盘" },
] as const;
const EXEC_SUB_VALUES = new Set<string>(EXEC_SUB_TABS.map((t) => t.value));

function CtfChallengeDetailRoute() {
  const searchParams = useSearchParams();
  const taskId = searchParams.get("id") ?? "";
  const tab = searchParams.get("tab") ?? "";
  const runParam = searchParams.get("session") ?? "";
  const nodeParam = searchParams.get("node") ?? "";
  const subParam = searchParams.get("sub") ?? "";
  return (
    <CtfChallengeDetailContent
      key={taskId}
      taskId={taskId}
      initialTab={RIGHT_TAB_VALUES.has(tab) ? tab : "overview"}
      initialRightOpen={RIGHT_TAB_VALUES.has(tab) ? true : undefined}
      initialSessionId={runParam}
      initialStreamView={undefined}
      initialIntelNodeId={nodeParam || null}
      initialExecSub={EXEC_SUB_VALUES.has(subParam) ? subParam : "runs"}
    />
  );
}

function CtfChallengeDetailContent({
  taskId,
  initialTab,
  initialRightOpen,
  initialSessionId,
  initialStreamView,
  initialIntelNodeId,
  initialExecSub,
}: {
  taskId: string;
  initialTab: string;
  initialRightOpen?: boolean;
  initialSessionId: string;
  initialStreamView?: "builtin" | "cli";
  initialIntelNodeId: string | null;
  initialExecSub: string;
}) {
  const router = useRouter();
  const { open: leftSidebarOpen, isMobile } = useSidebar();
  const [agg, setAgg] = React.useState<CtfChallengeAggregate | null>(null);
  const [files, setFiles] = React.useState<CtfChallengeFile[]>([]);
  const [score, setScore] = React.useState<CtfScoreResponse | null>(null);
  const [diag, setDiag] = React.useState<CtfDiagnosis | null>(null);
  const [review, setReview] = React.useState<CtfDiagnosis | null>(null);
  const [reviewError, setReviewError] = React.useState("");
  const [error, setError] = React.useState("");
  const [notice, setNotice] = React.useState("");
  const [busy, setBusy] = React.useState("");
  const [authorized, setAuthorized] = React.useState(false);
  const [startEngine, setStartEngine] = React.useState(false);
  const [selectedCp, setSelectedCp] = React.useState("");
  const [flagInput, setFlagInput] = React.useState("");
  const [confirmL4, setConfirmL4] = React.useState(false);
  const [rightTab, setRightTab] = React.useState(initialTab);
  const [rightOpen, setRightOpen] = React.useState(() => {
    if (initialRightOpen !== undefined) return initialRightOpen;
    if (typeof window !== "undefined") return window.innerWidth >= 1280;
    return true;
  });
  const [execSub, setExecSub] = React.useState(initialExecSub);
  const [intelNodeId, setIntelNodeId] = React.useState<string | null>(initialIntelNodeId);
  const [workerFocusIntent, setWorkerFocusIntent] = React.useState<{ intentId: string; requestId: number } | null>(null);
  const [rightWidth, setRightWidth] = React.useState<number>(() => {
    if (typeof window === "undefined") return 440;
    const saved = Number(window.localStorage.getItem("ctftutor_right_panel_width"));
    return Number.isFinite(saved) && saved >= 320 && saved <= 780 ? saved : 440;
  });
  const startResizeRight = React.useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      e.preventDefault();
      const startX = e.clientX;
      const startW = rightWidth;
      const onMove = (ev: PointerEvent) => {
        const next = Math.min(780, Math.max(320, Math.round(startW + (startX - ev.clientX))));
        setRightWidth(next);
      };
      const onUp = () => {
        window.removeEventListener("pointermove", onMove);
        window.removeEventListener("pointerup", onUp);
        setRightWidth((cur) => {
          try {
            window.localStorage.setItem("ctftutor_right_panel_width", String(cur));
          } catch {
            // ignore storage errors
          }
          return cur;
        });
      };
      window.addEventListener("pointermove", onMove);
      window.addEventListener("pointerup", onUp);
    },
    [rightWidth],
  );
  const jumpToWorkerSession = React.useCallback((intentId: string) => {
    setExecSub("runs");
    setWorkerFocusIntent({ intentId, requestId: Date.now() });
    if (typeof window !== "undefined") {
      const u = new URL(window.location.href);
      u.searchParams.set("sub", "runs");
      window.history.replaceState(null, "", u.toString());
    }
  }, []);
  const [flagReviewLatest, setFlagReviewLatest] = React.useState<FlagReviewRecord | null>(null);
  const [flagReviewHistory, setFlagReviewHistory] = React.useState<FlagReviewRecord[]>([]);
  const [intelUnread, setIntelUnread] = React.useState(false);
  const [interceptPendingCount, setInterceptPendingCount] = React.useState(0);
  const intelSigRef = React.useRef<string>("");

  React.useEffect(() => {
    let alive = true;
    const pollIntercept = async () => {
      try {
        const list = await api.interceptPending();
        if (!alive) return;
        setInterceptPendingCount(list.filter((r) => String(r.task_id) === String(taskId)).length);
      } catch {
        // 忽略
      }
    };
    void pollIntercept();
    const timer = window.setInterval(() => void pollIntercept(), 8000);
    return () => {
      alive = false;
      window.clearInterval(timer);
    };
  }, [taskId]);

  const loadFlagReview = React.useCallback(async () => {
    try {
      const res = await api.taskFlagReview(taskId);
      setFlagReviewLatest(res.latest ?? null);
      setFlagReviewHistory(res.history ?? []);
    } catch {
      // 忽略瞬时拉取失败
    }
  }, [taskId]);

  React.useEffect(() => {
    void loadFlagReview();
    const timer = window.setInterval(() => {
      void loadFlagReview();
    }, 5000);
    return () => window.clearInterval(timer);
  }, [loadFlagReview]);

  // 轻量轮询情报/探索图指纹：一旦有新节点且当前未停留在右侧「情报」Tab，点亮红点提示。
  React.useEffect(() => {
    let alive = true;
    const poll = async () => {
      try {
        const g = await api.intelGraph(taskId);
        if (!alive) return;
        const nodes = g.nodes ?? [];
        const maxId = nodes.reduce((acc, n) => Math.max(acc, Number(n.id) || 0), 0);
        const sig = `${nodes.length}:${maxId}`;
        if (intelSigRef.current && intelSigRef.current !== sig && (!rightOpen || rightTab !== "intel")) {
          setIntelUnread(true);
        }
        intelSigRef.current = sig;
      } catch {
        // 忽略
      }
    };
    void poll();
    const timer = window.setInterval(() => void poll(), 8000);
    return () => {
      alive = false;
      window.clearInterval(timer);
    };
  }, [taskId, rightOpen, rightTab]);

  React.useEffect(() => {
    if (rightOpen && rightTab === "intel") {
      setIntelUnread(false);
    }
  }, [rightOpen, rightTab]);

  const load = React.useCallback(async () => {
    setError("");
    try {
      const [a, fs, sc, dg] = await Promise.all([
        api.taskChallengeCard(taskId),
        api.challengeFiles(taskId),
        api.taskScore(taskId).catch(() => null),
        api.taskDiagnosis(taskId).catch(() => null),
      ]);
      setAgg(a);
      setFiles(fs);
      setScore(sc);
      setDiag(dg);
      // 用函数式更新，避免把 selectedCp 放进 load 的依赖导致每次切 checkpoint 都整页重拉。
      setSelectedCp((prev) => {
        if (prev) return prev;
        return a.checkpoints.find((c) => !c.pass)?.id ?? a.checkpoints[0]?.id ?? "";
      });
    } catch (e) {
      setError(errorText(e));
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
  }, [load]);

  React.useEffect(() => {
    const onRefresh = () => {
      void load();
      void loadFlagReview();
    };
    window.addEventListener("ctftutor:challenge-refresh", onRefresh);
    window.addEventListener("ctftutor:tasks-changed", onRefresh);
    return () => {
      window.removeEventListener("ctftutor:challenge-refresh", onRefresh);
      window.removeEventListener("ctftutor:tasks-changed", onRefresh);
    };
  }, [load, loadFlagReview]);

  const toggleTaskRun = async () => {
    if (!agg) return;
    const st = agg.task.status;
    setBusy("toggle-run");
    setError("");
    try {
      if (st === "running") {
        await api.controlTask(taskId, "pause");
      } else if (st === "paused") {
        await api.controlTask(taskId, "resume");
      } else if (st === "created") {
        await api.startTask(taskId, { start_engine: true, seed_first_intent: agg.mode !== "coach" });
      }
      await load();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      window.dispatchEvent(new Event("ctftutor:challenge-refresh"));
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const dispatch = async () => {
    if (!agg) return;
    setBusy("dispatch");
    setNotice("");
    // 已登记派发后再点，含义就是「启动引擎」，不再看勾选框。
    const wantEngine = agg.mode === "coach" ? (agg.challenge.dispatched_at ? true : startEngine) : true;
    try {
      const res = await api.startTask(taskId, {
        start_engine: wantEngine,
        target_authorized: authorized,
      });
      // 授权是「本次派发」的一次性确认，成功后立刻复位。
      setAuthorized(false);
      setNotice(res.engine_started ? "已派发并启动引擎" : "已登记派发（引擎未启动）");
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const generate = async (level: number) => {
    setBusy(`hint-${level}`);
    setNotice("");
    try {
      await api.generateHint(taskId, {
        level,
        checkpoint_id: selectedCp || undefined,
        confirm_l4: level === 4,
      });
      setNotice(`已生成并释放 L${level} 提示`);
      if (level === 4) setConfirmL4(false);
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const reviewDiagnosis = async () => {
    setBusy("diag-review");
    setReviewError("");
    try {
      setReview(await api.reviewDiagnosis(taskId));
    } catch (e) {
      setReviewError(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const upload = async (f: File | null) => {
    if (!f) return;
    setBusy("upload");
    setNotice("");
    try {
      await api.uploadChallengeFile(taskId, f);
      setNotice(`已上传 ${f.name}`);
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const runProbe = async (cp: CtfCheckpoint) => {
    setBusy(cp.id);
    setNotice("");
    try {
      const res = await api.runProbe(taskId, cp.id);
      setNotice(res.pass ? `✓ ${cp.id} 已通过` : `✗ ${cp.id} 未通过：${res.error || "条件不满足"}`);
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  // 人工验证：把候选 flag 交给 flag_match 探针裁决。所有可访问本题的人都能用，
  // 自动验证模式下也保留作为兜底。
  const submitFlag = async (checkpointId: string) => {
    const value = flagInput.trim();
    if (!value) {
      setNotice("请输入要验证的 flag");
      return;
    }
    setBusy("submit-flag");
    setNotice("");
    try {
      const res = await api.runProbe(taskId, checkpointId, value);
      setNotice(res.pass ? "✓ flag 已通过" : `✗ flag 未通过：${res.error || "哈希不匹配"}`);
      if (res.pass) setFlagInput("");
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  // 只有首次加载失败才整页报错；已有内容后的刷新失败走下方横幅，不丢已加载的聚合。
  if (!agg && error) {
    return (
      <div className="p-6">
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
        <Button className="mt-3" size="sm" variant="outline" onClick={() => void load()}>
          重试
        </Button>
      </div>
    );
  }
  if (!agg) {
    return (
      <div className="flex items-center gap-2 p-6 text-muted-foreground text-sm">
        <Loader2 className="size-4 animate-spin" /> 加载中…
      </div>
    );
  }

  const { task, challenge, checkpoints, hint_gate: gate, hints } = agg;
  const flagCheckpoint = checkpoints.find((c) => c.probe_type === "flag_match");
  const verifyMode = challenge.verify_mode === "auto" ? "auto" : "manual";
  const hit = checkpoints.filter((c) => c.pass).length;
  const dispatched = Boolean(challenge.dispatched_at);
  // 派发并启动后 status 离开 created；「仅登记派发」仍停在 created，此时还能编辑。
  const started = task.status !== "created";
  const terminal = task.status === "done" || task.status === "failed" || task.status === "timeout";
  const ctfMode = agg.mode === "solve" || agg.mode === "coach";

  const hasPendingFlag = flagReviewLatest?.state === "pending";
  const hasAnyRightDot = hasPendingFlag || intelUnread;

  const openRightTab = (next: string) => {
    setRightTab(next);
    setRightOpen(true);
    if (next === "intel") setIntelUnread(false);
  };

  return (
    <div className="flex h-dvh max-h-dvh min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      {/* 极简 Codex 顶部上下文条：box-border h-12 与左侧 CTFTutor 顶栏高度及底线严格对齐 */}
      <header className="box-border flex h-12 shrink-0 items-center justify-between gap-2 border-b bg-background/90 px-3 backdrop-blur-md">
        <div className="flex min-w-0 items-center gap-2">
          {!leftSidebarOpen || isMobile ? (
            <SidebarTrigger className="size-7 shrink-0 text-muted-foreground hover:text-foreground" />
          ) : null}
          <div className="flex shrink-0 items-center gap-0.5">
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="size-7 text-muted-foreground hover:text-foreground"
              onClick={() => router.back()}
              title="返回上一个面板"
              aria-label="返回上一个面板"
            >
              <ChevronLeft className="size-4" />
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="size-7 text-muted-foreground hover:text-foreground"
              onClick={() => router.forward()}
              title="前进到下一个面板"
              aria-label="前进到下一个面板"
            >
              <ChevronRight className="size-4" />
            </Button>
          </div>
          <h1 className="truncate font-semibold text-sm tracking-tight" title={task.name || task.description}>
            {task.name || task.description}
          </h1>
          <div className="inline-flex shrink-0 items-center gap-1">
            <StatusBadge domain="task" value={task.status} dot />
            {agg.can_manage && (task.status === "running" || task.status === "paused" || task.status === "created") ? (
              <Button
                type="button"
                size="icon"
                variant={task.status === "running" ? "outline" : "default"}
                className={
                  task.status === "running"
                    ? "size-6 rounded-full border-amber-500/40 text-amber-700 hover:bg-amber-500/10 dark:text-amber-300"
                    : "size-6 rounded-full"
                }
                disabled={busy === "toggle-run"}
                onClick={() => void toggleTaskRun()}
                title={
                  task.status === "running"
                    ? "暂停任务"
                    : task.status === "paused"
                      ? "继续运行"
                      : "启动任务"
                }
                aria-label={
                  task.status === "running"
                    ? "暂停任务"
                    : task.status === "paused"
                      ? "继续运行"
                      : "启动任务"
                }
              >
                {busy === "toggle-run" ? (
                  <Loader2 className="size-3 animate-spin" />
                ) : task.status === "running" ? (
                  <Pause className="size-3" />
                ) : (
                  <Play className="size-3 translate-x-[0.5px]" />
                )}
              </Button>
            ) : null}
          </div>
          {challenge.category ? (
            <Badge variant="outline" className="hidden h-5 shrink-0 px-1.5 text-[10px] font-normal sm:inline-flex">
              {challenge.category}
            </Badge>
          ) : null}
          <span
            className="hidden shrink-0 items-center gap-1 text-[11px] text-muted-foreground lg:inline-flex"
            title={`分类：${challenge.category || "未分类"} · 模式：${agg.mode === "coach" ? "指导" : "解题"} · ${dispatched ? "已派发" : "未派发"}`}
          >
            {dispatched ? <Rocket className="size-3 text-emerald-600/80 dark:text-emerald-400/80" /> : null}
            <span>{agg.mode === "coach" ? "指导" : "解题"}</span>
          </span>
        </div>

        <div className="flex shrink-0 items-center gap-1">
          {agg.can_manage ? (
            <Dialog>
              <DialogTrigger asChild>
                <Button
                  type="button"
                  variant={interceptPendingCount > 0 ? "secondary" : "ghost"}
                  size="icon"
                  className="relative size-7 text-muted-foreground hover:text-foreground"
                  title="命令拦截审批"
                  aria-label="命令拦截审批"
                >
                  <ShieldAlert className="size-3.5" />
                  {interceptPendingCount > 0 ? (
                    <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-red-500 px-1 text-[10px] font-semibold text-white">
                      {interceptPendingCount > 99 ? "99+" : interceptPendingCount}
                    </span>
                  ) : null}
                </Button>
              </DialogTrigger>
              <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-3xl">
                <DialogHeader>
                  <DialogTitle>拦截审批</DialogTitle>
                </DialogHeader>
                <InterceptTab taskId={taskId} />
              </DialogContent>
            </Dialog>
          ) : null}
          {agg.can_manage && ctfMode ? (
            <>
              <StrategySettingsDialog taskId={taskId} />
              <RetryTaskDialog
                taskId={taskId}
                currentConnection={challenge.connection_info || ""}
                onRetried={() => {
                  void load();
                  void loadFlagReview();
                }}
              />
            </>
          ) : null}
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-7 text-muted-foreground hover:text-foreground"
            onClick={() => {
              const url = `/api/tasks/${encodeURIComponent(taskId)}/trace/export?format=jsonl`;
              const a = document.createElement("a");
              a.href = url;
              a.download = `task-${taskId}-trace.jsonl`;
              document.body.appendChild(a);
              a.click();
              a.remove();
            }}
            title="导出完整运行 Trace（JSONL）"
            aria-label="导出完整运行 Trace（JSONL）"
          >
            <Download className="size-3.5" />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-7 text-muted-foreground hover:text-foreground"
            onClick={() => {
              void load();
              void loadFlagReview();
            }}
            title="刷新题目状态"
            aria-label="刷新题目状态"
          >
            <RefreshCw className="size-3.5" />
          </Button>
          <Button
            type="button"
            variant={rightOpen && rightTab === "copilot" ? "secondary" : "ghost"}
            size="icon"
            className="size-7 text-muted-foreground hover:text-foreground"
            onClick={() => {
              if (rightOpen && rightTab === "copilot") setRightOpen(false);
              else openRightTab("copilot");
            }}
            title="右侧助手"
            aria-label="右侧助手"
          >
            <Sparkles className="size-3.5" />
          </Button>
          <Button
            type="button"
            variant={rightOpen ? "secondary" : "ghost"}
            size="icon"
            className="relative size-7 text-muted-foreground hover:text-foreground"
            onClick={() => setRightOpen((v) => !v)}
            title={rightOpen ? "收起右侧信息面板" : "展开右侧信息面板"}
            aria-label={rightOpen ? "收起右侧信息面板" : "展开右侧信息面板"}
          >
            {rightOpen ? <PanelRightClose className="size-3.5" /> : <PanelRightOpen className="size-3.5" />}
            {!rightOpen && hasAnyRightDot ? (
              <span className="absolute top-1 right-1 size-2 rounded-full bg-red-500" />
            ) : null}
          </Button>
        </div>
      </header>

      <BenchmarkStatusBar taskId={taskId} running={task.status === "running"} />

      {/* 主体双栏：左主区聚焦执行流，右可折叠 Side Panel 承载题面/附件/情报/设置/副驾 */}
      <div className="flex min-h-0 min-w-0 flex-1 overflow-hidden">
        {/* 主区：当前题目执行流 */}
        <section className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
          {agg.can_manage ? (
            <div className="flex shrink-0 items-center gap-1 overflow-x-auto border-b bg-muted/20 px-3 py-1.5">
              {EXEC_SUB_TABS.map((sub) => (
                <Button
                  key={sub.value}
                  size="sm"
                  variant={execSub === sub.value ? "secondary" : "ghost"}
                  className="h-6 shrink-0 px-2 text-xs"
                  onClick={() => {
                    setExecSub(sub.value);
                    if (typeof window !== "undefined") {
                      const u = new URL(window.location.href);
                      u.searchParams.set("sub", sub.value);
                      window.history.replaceState(null, "", u.toString());
                    }
                  }}
                >
                  {sub.label}
                </Button>
              ))}
            </div>
          ) : null}

          <div className="min-h-0 min-w-0 flex-1 overflow-y-auto p-4">
            <div className={execSub === "intel" ? "flex h-full min-h-[640px] flex-col gap-3" : "mx-auto flex max-w-5xl flex-col gap-3"}>
              {error ? (
                <div className="flex items-center justify-between gap-3 rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive text-xs">
                  <span>{error}</span>
                  <div className="flex gap-1.5">
                    <Button size="sm" variant="outline" className="h-6 px-2 text-xs" onClick={() => void load()}>
                      重试
                    </Button>
                    <Button size="sm" variant="ghost" className="h-6 px-2 text-xs" onClick={() => setError("")}>
                      忽略
                    </Button>
                  </div>
                </div>
              ) : null}

              {notice ? (
                <div className="flex items-center justify-between gap-2 rounded-md border border-primary/30 bg-primary/10 px-3 py-2 text-xs">
                  <span>{notice}</span>
                  <button
                    type="button"
                    className="text-muted-foreground hover:text-foreground"
                    onClick={() => setNotice("")}
                    aria-label="关闭提示"
                  >
                    <X className="size-3.5" />
                  </button>
                </div>
              ) : null}

              {!agg.can_manage || execSub === "runs" ? (
                <SolveRunSection
                  taskID={taskId}
                  taskStatus={task.status}
                  canManage={agg.can_manage && ctfMode}
                  initialSessionId={initialSessionId}
                  initialStreamView={initialStreamView}
                  focusWorkerIntent={workerFocusIntent}
                  onJumpToIntelNode={
                    agg.mode === "solve"
                      ? (nodeId) => {
                          setIntelNodeId(nodeId ?? null);
                          openRightTab("intel");
                          if (typeof window !== "undefined") {
                            const u = new URL(window.location.href);
                            u.searchParams.set("tab", "intel");
                            if (nodeId) u.searchParams.set("node", nodeId);
                            else u.searchParams.delete("node");
                            window.history.replaceState(null, "", u.toString());
                          }
                        }
                      : undefined
                  }
                />
              ) : null}
              {agg.can_manage && execSub === "overview" ? (
                <ChallengeOverviewDashboard
                  taskId={taskId}
                  agg={agg}
                  flagReview={flagReviewLatest}
                  onOpenSessions={() => setExecSub("runs")}
                  onOpenFindings={() => setExecSub("findings")}
                  onOpenReport={() => setExecSub("report")}
                  onOpenRetro={() => setExecSub("retro")}
                  onOpenBrief={() => openRightTab("overview")}
                  onOpenIntel={() => openRightTab("intel")}
                />
              ) : null}
              {agg.can_manage && execSub === "intel" ? (
                <IntelGraphWorkbench
                  taskId={taskId}
                  focusNodeId={intelNodeId}
                  onSelectNodeChange={(nid) => setIntelNodeId(nid)}
                  onJumpToExecution={() => setExecSub("runs")}
                  onJumpToWorkerSession={jumpToWorkerSession}
                />
              ) : null}
              {agg.can_manage && execSub === "kb" ? <TaskKBHitsCard taskID={taskId} /> : null}
              {agg.can_manage && execSub === "findings" ? <FindingsTab taskId={taskId} /> : null}
              {agg.can_manage && execSub === "report" ? <ReportTab taskId={taskId} /> : null}
              {agg.can_manage && execSub === "study" ? <StudyStatsPanel key={taskId} taskId={taskId} /> : null}
              {agg.can_manage && execSub === "audit" ? <WorkspaceAuditPanel taskId={taskId} /> : null}
              {agg.can_manage && execSub === "retro" ? <RuntimeRetroTaskPanel taskId={taskId} /> : null}
            </div>
          </div>
        </section>

        {/* 右侧可折叠信息面板：题面 / 附件 / 情报 / 设置 / 填表副驾（左侧边缘支持拖拽调宽） */}
        {rightOpen ? (
          <aside
            className="relative flex h-full max-h-full min-h-0 shrink-0 flex-col overflow-hidden border-l bg-background"
            style={{ width: `${rightWidth}px` }}
          >
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label="拖拽调整右侧面板宽度"
              title="左右拖拽调整右侧面板宽度"
              onPointerDown={startResizeRight}
              className="absolute top-0 bottom-0 left-0 z-20 w-1.5 cursor-col-resize bg-transparent transition-colors hover:bg-primary/40"
            />
            <Tabs value={rightTab} onValueChange={setRightTab} className="flex h-full min-h-0 flex-1 flex-col gap-0 overflow-hidden">
              <div className="shrink-0 border-b bg-muted/20 px-2 py-1.5">
                <TabsList className="h-7 w-full justify-start bg-transparent p-0">
                  <TabsTrigger value="overview" className="relative h-7 px-2 text-xs">
                    题面
                    {hasPendingFlag ? (
                      <span className="ml-1 size-1.5 rounded-full bg-red-500" title="有候选 Flag 待人工验证" />
                    ) : null}
                  </TabsTrigger>
                  <TabsTrigger value="files" className="h-7 px-2 text-xs">
                    <Paperclip className="mr-1 size-3" />
                    附件
                  </TabsTrigger>
                  {agg.mode === "solve" ? (
                    <TabsTrigger value="intel" className="relative h-7 px-2 text-xs">
                      情报
                      {intelUnread ? (
                        <span className="ml-1 size-1.5 rounded-full bg-red-500" title="情报图/探索链路有更新" />
                      ) : null}
                    </TabsTrigger>
                  ) : null}
                  {agg.can_manage && ctfMode ? (
                    <TabsTrigger value="settings" className="h-7 px-2 text-xs">
                      <Settings className="mr-1 size-3" />
                      设置
                    </TabsTrigger>
                  ) : null}
                  <TabsTrigger value="copilot" className="h-7 px-2 text-xs">
                    <Sparkles className="mr-1 size-3" />
                    助手
                  </TabsTrigger>
                </TabsList>
              </div>

              <TabsContent value="overview" className="mt-0 min-h-0 flex-1 overflow-y-auto p-3.5">
                <div className="flex flex-col gap-3">
                  <FlagReviewCard
                    taskId={taskId}
                    latest={flagReviewLatest}
                    history={flagReviewHistory}
                    canManage={agg.can_manage && ctfMode}
                    onDecided={() => {
                      void loadFlagReview();
                      void load();
                    }}
                  />
                  {task.goal ? (
                    <p className="rounded-md border bg-muted/25 px-3 py-2 text-muted-foreground text-xs leading-relaxed">
                      {task.goal}
                    </p>
                  ) : null}
                  <PlatformSummaryCard taskId={taskId} canManage={agg.can_manage && ctfMode} />
                  <AgentHubDispatchCard taskId={taskId} visible={agg.can_manage && ctfMode} />
                  <section className="flex flex-col gap-3">
            <Card>
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <Rocket className="size-4" /> 目标与派发
                </CardTitle>
                <CardDescription>远程靶机必须在 task_scope 登记；已派发后地址与模式冻结。</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2 text-sm">
                <p>
                  靶机： <span className="text-xs font-mono">{challenge.connection_info || "未填写"}</span>
                </p>
                <p>flag：{agg.has_flag ? "已设置（只存哈希）" : "未设置"}</p>
                <div className="flex flex-wrap gap-2">
                  {agg.scope.length === 0 ? (
                    <span className="text-xs text-muted-foreground">范围：仅回环地址免登记</span>
                  ) : (
                    agg.scope.map((s) => (
                      <span key={s.id} className="rounded border px-2 py-1 font-mono text-xs">
                        {s.kind}:{s.domain || s.net || s.value}
                      </span>
                    ))
                  )}
                </div>
                <div className="flex items-center gap-2">
                  <Checkbox checked={authorized} onCheckedChange={(v) => setAuthorized(v === true)} id="dt-auth" />
                  <Label htmlFor="dt-auth" className="text-sm font-normal">
                    确认该远程靶机由 CTF 平台下发并授权测试
                  </Label>
                </div>
                {agg.mode === "coach" && !dispatched ? (
                  <div className="flex items-center gap-2">
                    <Checkbox
                      checked={startEngine}
                      onCheckedChange={(v) => setStartEngine(v === true)}
                      id="dt-engine"
                    />
                    <Label htmlFor="dt-engine" className="text-sm font-normal">
                      派发时启动引擎（关闭则只登记派发）
                    </Label>
                  </div>
                ) : null}
                <div className="flex flex-wrap gap-2">
                  <Button
                    disabled={busy === "dispatch" || started || !agg.can_manage || !ctfMode}
                    onClick={() => void dispatch()}
                  >
                    {busy === "dispatch" ? <Loader2 className="size-4 animate-spin" /> : <Rocket className="size-4" />}
                    {started ? "已启动" : dispatched ? "启动引擎" : "派发"}
                  </Button>
                  {/* 编辑入口放到「题目设置」tab：已派发的题仍可补 flag / checkpoint。 */}
                  {agg.can_manage && ctfMode ? (
                    <Button variant="outline" onClick={() => openRightTab("settings")}>
                      <Settings className="size-4" /> 题目设置
                    </Button>
                  ) : null}
                </div>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle className="text-base">
                  checkpoint 进度 {hit}/{checkpoints.length}
                </CardTitle>
                <CardDescription>绿色 = 最近一次探针通过。判定只由确定性探针裁决。</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2">
                {flagCheckpoint ? (
                  <div className="rounded-md border border-dashed bg-muted/30 px-3 py-2">
                    <Label htmlFor="dt-flag" className="text-sm">
                      提交 flag（人工验证）
                    </Label>
                    <div className="mt-2 flex gap-2">
                      <Input
                        id="dt-flag"
                        value={flagInput}
                        onChange={(e) => setFlagInput(e.target.value)}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") void submitFlag(flagCheckpoint.id);
                        }}
                        placeholder="flag{...}"
                        className="font-mono text-sm"
                      />
                      <Button
                        size="sm"
                        disabled={busy === "submit-flag" || !flagInput.trim()}
                        onClick={() => void submitFlag(flagCheckpoint.id)}
                      >
                        {busy === "submit-flag" ? <Loader2 className="size-4 animate-spin" /> : null}
                        验证
                      </Button>
                    </div>
                    <p className="mt-1 text-xs text-muted-foreground">
                      交给 flag_match 探针比对哈希；
                      {verifyMode === "auto" ? "worker 也会自动提交一次。" : "本模式的 checkpoint 由人工提交。"}
                    </p>
                  </div>
                ) : null}
                {checkpoints.length === 0 ? (
                  <p className="text-sm text-muted-foreground">本题还没有定义 checkpoint。</p>
                ) : (
                  checkpoints.map((cp) => (
                    <div key={cp.id} className="flex items-center justify-between gap-3 rounded-md border px-3 py-2">
                      <div className="flex items-center gap-2 text-sm">
                        {cp.pass ? (
                          <Check className="size-4 text-emerald-600" />
                        ) : (
                          <X className="size-4 text-muted-foreground" />
                        )}
                        <span className="font-mono text-xs">{cp.id}</span>
                        <span>{cp.title}</span>
                        {cp.probe_type ? <span className="text-xs text-muted-foreground">{cp.probe_type}</span> : null}
                      </div>
                      {/* flag_match 需要候选值，走上方的人工提交框，避免空跑必然失败。 */}
                      {cp.probe_type === "flag_match" ? null : (
                        <Button size="sm" variant="outline" disabled={busy === cp.id} onClick={() => void runProbe(cp)}>
                          {busy === cp.id ? <Loader2 className="size-3 animate-spin" /> : <Play className="size-3" />}
                          跑探针
                        </Button>
                      )}
                    </div>
                  ))
                )}
              </CardContent>
            </Card>
          </section>

          {agg.mode === "coach" ? (
            <Card>
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <Lock className="size-4" /> 教练提示
                </CardTitle>
                <CardDescription>
                  逐级解锁；L4 需显式确认且 CCI 封顶 40。提示由教练 agent 生成，不允许包含 flag。
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-3">
                <div className="flex flex-wrap items-center gap-2">
                  <Select value={selectedCp} onValueChange={setSelectedCp}>
                    <SelectTrigger className="w-56">
                      <SelectValue placeholder="选择 checkpoint" />
                    </SelectTrigger>
                    <SelectContent>
                      {checkpoints.map((cp) => (
                        <SelectItem key={cp.id} value={cp.id}>
                          {cp.id} · {cp.title}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <span className="text-sm">
                    当前最高 <span className="font-semibold">L{gate.max_level}</span> · 已用{" "}
                    <span className="font-semibold">
                      {gate.used}/{gate.budget}
                    </span>
                    {gate.exhausted ? (
                      <span className="ml-2 text-amber-600 dark:text-amber-400">预算已用尽</span>
                    ) : null}
                  </span>
                </div>
                <div className="flex items-center gap-2">
                  <Checkbox checked={confirmL4} onCheckedChange={(v) => setConfirmL4(v === true)} id="dt-l4" />
                  <Label htmlFor="dt-l4" className="text-sm font-normal">
                    我确认要看 L4（具体操作；CCI 封顶 40）
                  </Label>
                </div>
                <div className="flex flex-wrap gap-2">
                  {[1, 2, 3, 4].map((lv) => {
                    const next = lv === gate.max_level + 1;
                    const already = lv <= gate.max_level;
                    const disabled =
                      !next ||
                      busy === `hint-${lv}` ||
                      terminal ||
                      gate.exhausted ||
                      (lv === 4 && !confirmL4) ||
                      // 后端要求已派发且有 checkpoint 才生成提示。
                      !dispatched ||
                      checkpoints.length === 0;
                    return (
                      <Button
                        key={lv}
                        size="sm"
                        variant={next ? "default" : "outline"}
                        disabled={disabled}
                        onClick={() => void generate(lv)}
                      >
                        <HintLevelIcon busy={busy === `hint-${lv}`} unlocked={already} />L{lv}
                      </Button>
                    );
                  })}
                </div>
                {!dispatched ? <p className="text-xs text-muted-foreground">先完成派发，提示才会解锁。</p> : null}
                {diag ? (
                  <p className="text-xs text-muted-foreground">
                    卡点类型：{diag.type} · {diag.label}
                    {diag.evidence[0] ? `（依据轨迹第 ${diag.evidence[0].seq} 行）` : ""}
                  </p>
                ) : null}
                {diag?.type === "unknown" ? (
                  <div className="flex flex-col gap-1">
                    <div className="flex items-center gap-2">
                      <Button
                        size="sm"
                        variant="outline"
                        disabled={busy === "diag-review"}
                        onClick={() => void reviewDiagnosis()}
                      >
                        {busy === "diag-review" ? "复核中…" : "LLM 复核"}
                      </Button>
                      {reviewError ? <span className="text-xs text-destructive">{reviewError}</span> : null}
                    </div>
                    {review ? (
                      <p className="text-xs text-muted-foreground">
                        LLM 复核：{review.type} · {review.label}
                        {review.evidence[0] ? `（依据轨迹第 ${review.evidence[0].seq} 行）` : ""} —— {review.advice}
                      </p>
                    ) : null}
                  </div>
                ) : null}
                <div className="flex flex-col gap-2">
                  {hints.length === 0 ? (
                    <p className="text-sm text-muted-foreground">还没有生成过提示。</p>
                  ) : (
                    hints.map((h) => (
                      <div key={h.id} className="rounded-md border px-3 py-2 text-sm">
                        <div className="flex items-center justify-between text-xs text-muted-foreground">
                          <span>
                            L{h.level} · 绑定 {h.unlocks.join(", ")}
                          </span>
                          <span>{h.created_at}</span>
                        </div>
                        <p className="mt-1 whitespace-pre-wrap">{h.text}</p>
                      </div>
                    ))
                  )}
                </div>
                {score ? (
                  <p className="text-xs text-muted-foreground">
                    CCI {score.score.cci} / 100 · H {score.score.hints_used}/{score.score.hint_budget}
                    {score.score.capped ? "（已封顶 40）" : ""}
                  </p>
                ) : null}
              </CardContent>
            </Card>
          ) : null}
                </div>
              </TabsContent>

              {agg.mode === "solve" ? (
                <TabsContent value="intel" className="mt-0 min-h-0 flex-1 overflow-y-auto p-3.5">
                  {rightTab === "intel" ? (
                    <div className="flex flex-col gap-3">
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-muted-foreground text-xs">
                          统一情报图谱（与 Worker 共享查询/写入，支持批注与证伪）
                        </span>
                      </div>
                      <IntelGraphWorkbench
                        taskId={taskId}
                        compact
                        focusNodeId={intelNodeId}
                        onSelectNodeChange={(nid) => {
                          setIntelNodeId(nid);
                          if (typeof window !== "undefined") {
                            const u = new URL(window.location.href);
                            u.searchParams.set("tab", "intel");
                            if (nid) u.searchParams.set("node", nid);
                            else u.searchParams.delete("node");
                            window.history.replaceState(null, "", u.toString());
                          }
                        }}
                        onJumpToExecution={() => setExecSub("runs")}
                        onJumpToWorkerSession={jumpToWorkerSession}
                      />
                    </div>
                  ) : null}
                </TabsContent>
              ) : null}

              <TabsContent value="files" className="mt-0 min-h-0 flex-1 overflow-y-auto p-3.5">
          <Card>
            <CardHeader>
              <CardTitle className="text-base">附件</CardTitle>
              <CardDescription>
                参考答案（answer / solve_script）只对 owner 与教练可见，且永不进入 agent 上下文。
              </CardDescription>
            </CardHeader>
            <CardContent className="flex flex-col gap-2">
              {agg.can_manage ? (
                <div className="flex items-center gap-2">
                  <Input
                    type="file"
                    disabled={busy === "upload"}
                    onChange={(e) => {
                      void upload(e.target.files?.[0] ?? null);
                      e.target.value = "";
                    }}
                  />
                  {busy === "upload" ? (
                    <Loader2 className="size-4 animate-spin" />
                  ) : (
                    <Upload className="size-4 text-muted-foreground" />
                  )}
                </div>
              ) : null}
              {files.length === 0 ? (
                <p className="text-sm text-muted-foreground">暂无附件。</p>
              ) : (
                files.map((f) => (
                  <div
                    key={f.id}
                    className="flex items-center justify-between gap-3 rounded-md border px-3 py-2 text-sm"
                  >
                    <span className="font-mono text-xs">
                      <span className="text-muted-foreground">[{f.role}]</span> {f.filename}{" "}
                      <span className="text-muted-foreground">({formatBytes(f.size_bytes)})</span>
                    </span>
                    <a className="text-primary hover:underline" href={api.challengeFileUrl(taskId, f.id)}>
                      下载
                    </a>
                  </div>
                ))
              )}
            </CardContent>
          </Card>
        </TabsContent>
        {agg.can_manage && ctfMode ? (
          <TabsContent value="settings" className="mt-0 min-h-0 flex-1 overflow-y-auto p-3.5">
            <ChallengeSettingsPanel
              taskId={taskId}
              agg={agg}
              onSaved={() => void load()}
              onOpenOverview={() => openRightTab("overview")}
            />
          </TabsContent>
        ) : null}
              <TabsContent value="copilot" className="mt-0 flex h-full min-h-0 flex-1 flex-col overflow-hidden">
                <AssistantPanelBody title="助手" onClose={() => setRightOpen(false)} />
              </TabsContent>
            </Tabs>
          </aside>
        ) : null}
      </div>
    </div>
  );
}

function ChallengeSettingsPanel({
  taskId,
  agg,
  onSaved,
  onOpenOverview,
}: {
  taskId: string;
  agg: CtfChallengeAggregate;
  onSaved: () => void;
  onOpenOverview: () => void;
}) {
  const { challenge, checkpoints } = agg;
  // 旧任务的卡片可能没有 category / difficulty，空值回退到下拉框的默认项。
  const [category, setCategory] = React.useState(challenge.category?.trim() ? challenge.category : "web");
  const [difficulty, setDifficulty] = React.useState(challenge.difficulty?.trim() ? challenge.difficulty : "easy");
  const [hintBudget, setHintBudget] = React.useState(challenge.hint_budget ?? 5);
  const [notes, setNotes] = React.useState(challenge.notes ?? "");
  const [verifyMode, setVerifyMode] = React.useState<"manual" | "auto">(challenge.verify_mode ?? "manual");
  // 回退值只是下拉框的显示默认项：没动过的字段不提交，避免把空 category/difficulty 改写成 web/easy。
  const [dirty, setDirty] = React.useState({
    category: false,
    difficulty: false,
    hintBudget: false,
    notes: false,
  });
  const [flag, setFlag] = React.useState("");
  const [busy, setBusy] = React.useState("");
  const [notice, setNotice] = React.useState("");
  // 派发后验证方式冻结，后端会回 409；这里提前禁用避免无效提交。
  const verifyFrozen = Boolean(challenge.dispatched_at);
  const hit = checkpoints.filter((c) => c.pass).length;

  const save = async () => {
    setBusy("save");
    setNotice("");
    const nextFlag = flag.trim();
    // checkpoint 不从表单提交：GET 视图混有 pass/evaluated，整块回传会静默丢掉探针定义。
    try {
      // 只提交改动过的字段：后端把空串 / 零值当作「不修改」，回传回退默认值会覆盖原始空值。
      const card: Partial<CtfChallengeCard> = {};
      if (dirty.category) card.category = category;
      if (dirty.difficulty) card.difficulty = difficulty;
      if (dirty.hintBudget) card.hint_budget = hintBudget;
      if (dirty.notes) card.notes = notes;
      if (agg.mode === "solve") card.verify_mode = verifyMode;
      await api.updateChallengeCard(taskId, {
        challenge_card: card,
        flag: nextFlag || undefined,
      });
      setFlag("");
      setDirty({ category: false, difficulty: false, hintBudget: false, notes: false });
      setNotice(nextFlag ? "已保存；flag 已同步到 flag_match checkpoint，可在「概览」提交验证。" : "已保存。");
      onSaved();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const removeCheckpoint = async (cp: CtfCheckpoint) => {
    if (!window.confirm(`删除 checkpoint「${cp.id} · ${cp.title}」？该探针的历史结果会一并删除。`)) {
      return;
    }
    setBusy(`delete-${cp.id}`);
    setNotice("");
    try {
      await api.deleteTaskCheckpoint(taskId, cp.id);
      setNotice(`已删除 ${cp.id}`);
      onSaved();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <Settings className="size-4" /> 基本设置
          </CardTitle>
          <CardDescription>派发后靶机地址、模式与验证方式冻结；flag 与 checkpoint 仍可修正。</CardDescription>
        </CardHeader>
        <CardContent className="grid gap-3">
          <div className="grid grid-cols-2 gap-3">
            <div className="grid gap-1.5">
              <Label>赛道</Label>
              <Select
                value={category}
                onValueChange={(v) => {
                  setCategory(v);
                  setDirty((d) => ({ ...d, category: true }));
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {CATEGORIES.map((c) => (
                    <SelectItem key={c} value={c}>
                      {c}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="grid gap-1.5">
              <Label>难度</Label>
              <Select
                value={difficulty}
                onValueChange={(v) => {
                  setDifficulty(v);
                  setDirty((d) => ({ ...d, difficulty: true }));
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {DIFFICULTIES.map((d) => (
                    <SelectItem key={d} value={d}>
                      {statusMeta("difficulty", d).label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>
          <div className="grid gap-1.5">
            <Label>提示预算</Label>
            <Input
              type="number"
              min={1}
              value={hintBudget}
              onChange={(e) => {
                setHintBudget(Number(e.target.value) || 5);
                setDirty((d) => ({ ...d, hintBudget: true }));
              }}
            />
          </div>
          {agg.mode === "solve" ? (
            <div className="grid gap-1.5">
              <Label>验证方式{verifyFrozen ? "（已派发，冻结）" : ""}</Label>
              <Select
                value={verifyMode}
                onValueChange={(v) => setVerifyMode(v as "manual" | "auto")}
                disabled={verifyFrozen}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="manual">人工提交（平台手动验证）</SelectItem>
                  <SelectItem value="auto">自动提交（worker 用 submit_flag）</SelectItem>
                </SelectContent>
              </Select>
            </div>
          ) : null}
          <div className="grid gap-1.5">
            <Label>备注</Label>
            <Input
              value={notes}
              onChange={(e) => {
                setNotes(e.target.value);
                setDirty((d) => ({ ...d, notes: true }));
              }}
            />
          </div>
          <div className="grid gap-1.5">
            <Label>重设 flag（留空不改；只存 SHA-256）</Label>
            <Input value={flag} onChange={(e) => setFlag(e.target.value)} placeholder="flag{...}" />
          </div>
          <p className="text-xs text-muted-foreground">
            当前 flag：{agg.has_flag ? "已设置" : "未设置"}。保存 flag 会自动生成或同步 flag_match
            checkpoint；靶机地址建题后不可修改。
          </p>
          <div className="flex flex-wrap gap-2">
            <Button disabled={busy === "save"} onClick={() => void save()}>
              {busy === "save" ? <Loader2 className="size-4 animate-spin" /> : null} 保存
            </Button>
            {agg.has_flag ? (
              <Button variant="outline" onClick={onOpenOverview}>
                去概览提交 flag
              </Button>
            ) : null}
          </div>
          {notice ? <p className="text-sm">{notice}</p> : null}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">
            checkpoint 列表 {hit}/{checkpoints.length}
          </CardTitle>
          <CardDescription>
            file_exists / output_matches / port_open 等自定义探针通过导入或 API 添加；这里只做删除。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {checkpoints.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              本题还没有 checkpoint。填写并保存 flag 会自动生成一条 flag_match。
            </p>
          ) : (
            checkpoints.map((cp) => (
              <div key={cp.id} className="flex items-center justify-between gap-3 rounded-md border px-3 py-2">
                <div className="flex items-center gap-2 text-sm">
                  {cp.pass ? (
                    <Check className="size-4 text-emerald-600" />
                  ) : (
                    <X className="size-4 text-muted-foreground" />
                  )}
                  <span className="font-mono text-xs">{cp.id}</span>
                  <span>{cp.title}</span>
                  {cp.probe_type ? <span className="text-xs text-muted-foreground">{cp.probe_type}</span> : null}
                </div>
                <Button
                  size="sm"
                  variant="ghost"
                  className="text-destructive"
                  disabled={busy === `delete-${cp.id}`}
                  onClick={() => void removeCheckpoint(cp)}
                >
                  {busy === `delete-${cp.id}` ? (
                    <Loader2 className="size-3 animate-spin" />
                  ) : (
                    <Trash2 className="size-3" />
                  )}
                  删除
                </Button>
              </div>
            ))
          )}
        </CardContent>
      </Card>
    </>
  );
}

/** HintLevelIcon 把三态图标从嵌套三元里抽出来，便于阅读。 */
function HintLevelIcon({ busy, unlocked }: { busy: boolean; unlocked: boolean }) {
  if (busy) return <Loader2 className="size-3 animate-spin" />;
  if (unlocked) return <Check className="size-3" />;
  return <ChevronRight className="size-3" />;
}

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
