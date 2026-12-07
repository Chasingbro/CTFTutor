"use client";

import * as React from "react";

import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";

import { ArchiveIcon, ArrowLeftIcon, ArrowRightIcon, BrainIcon, CheckIcon, CircleAlertIcon, PauseIcon, PlayIcon } from "lucide-react";
import { toast } from "sonner";

import { DiagnosticCopyButton } from "@/components/diagnostic-copy-button";
import { StatusBadge } from "@/components/status-badge";
import { TaskLLMProfileChain } from "@/components/task-llm-profile-chain";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import {
  Popover,
  PopoverContent,
  PopoverDescription,
  PopoverHeader,
  PopoverTitle,
  PopoverTrigger,
} from "@/components/ui/popover";
import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { Spinner } from "@/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { api } from "@/lib/api";
import { blockedEvidenceFromActivities, buildDiagnosticDigest } from "@/lib/diagnostic-digest";
import type { BlockedEvidenceCache, ProgressLogTarget, ProgressPollState } from "@/lib/task-progress";
import {
  applyBlockedEvidence,
  applyTaskPoll,
  EMPTY_BLOCKED_EVIDENCE,
  EMPTY_PROGRESS_POLL,
  planBlockedEvidence,
  projectProgress,
} from "@/lib/task-progress";
import type { LLMProfile, Task, TaskNode } from "@/lib/types";

import { TaskRetroEntry } from "./_components/task-retro-entry";
import { TaskStageProgress } from "./_components/task-stage-progress";
import { AssetsTab } from "./_tabs/assets-tab";
import { BroadcastTab } from "./_tabs/broadcast-tab";
import { CoverageGraphTab } from "./_tabs/coverage-graph-tab";
import { FindingsTab } from "./_tabs/findings-tab";
import { GraphTab } from "./_tabs/graph-tab";
import { InterceptTab } from "./_tabs/intercept-tab";
import { OverviewTab } from "./_tabs/overview-tab";
import { ReportTab } from "./_tabs/report-tab";
import { SessionsTab } from "./_tabs/sessions-tab";

const TABS = [
  { value: "sessions", label: "会话" },
  { value: "overview", label: "总览" },
  { value: "graph", label: "探索链路" },
  { value: "broadcast", label: "播报板" },
  { value: "findings", label: "发现" },
  { value: "assets", label: "测试资产" },
  { value: "coverage", label: "资产覆盖图" },
  { value: "intercept", label: "拦截审批" },
  { value: "report", label: "报告" },
];

// 稳定的空意图列表：避免每次渲染都构造新数组，让首屏进度与总览少做无意义的重渲染。
const NO_INTENTS: TaskNode[] = [];

function taskProfileIDs(task: Task): string[] {
  if (task.llm_profile_ids && task.llm_profile_ids.length > 0) {
    return task.llm_profile_ids.map(String);
  }
  return task.llm_profile_id ? [String(task.llm_profile_id)] : [];
}

function TaskLLMControl({ task, profiles, onUpdated }: { task: Task; profiles: LLMProfile[]; onUpdated: () => void }) {
  const [open, setOpen] = React.useState(false);
  const [profileIDs, setProfileIDs] = React.useState<string[]>(() => taskProfileIDs(task));
  const [activeProfileID, setActiveProfileID] = React.useState(
    task.active_llm_profile_id ? String(task.active_llm_profile_id) : (taskProfileIDs(task)[0] ?? ""),
  );
  const [saving, setSaving] = React.useState(false);
  const popoverContentRef = React.useRef<HTMLDivElement>(null);

  const chain = taskProfileIDs(task);
  const exhausted = task.llm_failover_state === "chain_exhausted";
  // 任何状态都可以改链,终态也不例外:任务结束后主 Agent 对话仍走这条链,
  // 链上模型出问题时必须能换掉,否则已完成任务就没法继续交互。
  const terminal = ["done", "failed", "timeout"].includes(task.status);
  // A null active profile on an exhausted, non-empty chain is a persisted end
  // cursor. Keep the status display honest; choosing the first profile is only
  // the editor's reset draft and does not mean it is currently active.
  let activeID = chain[0] ?? "";
  if (exhausted) activeID = "";
  if (task.active_llm_profile_id) activeID = String(task.active_llm_profile_id);
  const activeProfile = profiles.find((profile) => profile.id === activeID);
  const currentLabel = exhausted
    ? "配置链已耗尽"
    : (activeProfile?.name ?? (activeID ? `配置 #${activeID}` : "跟随默认配置"));
  const activeIndex = chain.indexOf(activeID);
  const backupCount = activeIndex >= 0 ? Math.max(0, chain.length - activeIndex - 1) : 0;
  const currentTitle = [currentLabel, activeProfile?.model, backupCount > 0 ? `${backupCount} 个备用` : ""]
    .filter(Boolean)
    .join(" · ");
  let editorDescription = "调整顺序或当前配置后，将从下一次 LLM 调用开始生效。";
  if (terminal) editorDescription = "任务已结束，改动只影响后续的主 Agent 对话。";
  let saveLabel = "保存";
  if (exhausted) saveLabel = "保存并重置";
  if (saving) saveLabel = "保存中";

  const syncDraft = React.useCallback(() => {
    const next = taskProfileIDs(task);
    setProfileIDs(next);
    setActiveProfileID(task.active_llm_profile_id ? String(task.active_llm_profile_id) : (next[0] ?? ""));
  }, [task]);

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) syncDraft();
  };

  const handleProfileIDsChange = (next: string[]) => {
    setProfileIDs(next);
    setActiveProfileID((current) => (next.includes(current) ? current : (next[0] ?? "")));
  };

  const save = async () => {
    setSaving(true);
    try {
      const result = await api.updateTaskLLMProfiles(
        task.id,
        profileIDs.map(Number),
        activeProfileID ? Number(activeProfileID) : undefined,
      );
      if (result.switch_event) {
        toast.info(result.switch_event.summary, { id: `task-${task.id}-llm-${result.switch_event.seq}` });
      } else {
        toast.success(
          result.reopened_intents > 0
            ? `LLM 配置已更新，并恢复 ${result.reopened_intents} 条额度阻塞意图`
            : "LLM 配置已更新",
        );
      }
      setOpen(false);
      onUpdated();
    } catch (error) {
      toast.error("更新失败：" + (error as Error).message);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger asChild>
        <Button
          size="sm"
          variant={exhausted ? "destructive" : "outline"}
          aria-label="查看或切换任务 LLM 配置"
          title={currentTitle}
        >
          <BrainIcon data-icon="inline-start" />
          <span className="hidden max-w-36 truncate lg:inline">{currentLabel}</span>
          {backupCount > 0 && <span className="hidden text-muted-foreground xl:inline">+{backupCount}</span>}
        </Button>
      </PopoverTrigger>
      <PopoverContent ref={popoverContentRef} align="start" className="w-[min(28rem,calc(100vw-2rem))] gap-4 p-4">
        <PopoverHeader>
          <PopoverTitle>任务 LLM 配置链</PopoverTitle>
          <PopoverDescription>{editorDescription}</PopoverDescription>
        </PopoverHeader>

        {exhausted && (
          <Alert variant="destructive">
            <CircleAlertIcon />
            <AlertTitle>配置链额度已耗尽</AlertTitle>
            <AlertDescription>
              {task.llm_failover_reason ?? "所有已选配置均被判定为额度不足。保存配置链可重置故障状态。"}
            </AlertDescription>
          </Alert>
        )}

        <TaskLLMProfileChain
          profiles={profiles}
          value={profileIDs}
          onValueChange={handleProfileIDsChange}
          activeProfileId={activeProfileID}
          onActiveProfileChange={setActiveProfileID}
          inputId="task-llm-profiles"
          disabled={saving}
          portalContainer={popoverContentRef}
        />

        <div className="flex justify-end gap-2">
          <Button type="button" variant="outline" size="sm" onClick={() => setOpen(false)}>
            关闭
          </Button>
          <Button type="button" size="sm" onClick={save} disabled={saving}>
            {saving && <Spinner data-icon="inline-start" />}
            {saveLabel}
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}

function TaskDetailInner() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const id = searchParams.get("id") ?? "";
  const [poll, setPoll] = React.useState<ProgressPollState>(EMPTY_PROGRESS_POLL);
  // 暂停按钮的乐观值；下一次成功同步到达后让位给服务端事实。
  const [pauseOverride, setPauseOverride] = React.useState<{ at: number; value: boolean } | null>(null);
  const [tab, setTab] = React.useState("sessions");
  const [logTarget, setLogTarget] = React.useState<{ target: ProgressLogTarget; requestId: number } | null>(null);
  const logRequestRef = React.useRef(0);
  const openLog = React.useCallback((target: ProgressLogTarget) => {
    logRequestRef.current += 1;
    setLogTarget({ target, requestId: logRequestRef.current });
    setTab("sessions");
  }, []);
  const [blockedEvidence, setBlockedEvidence] = React.useState<BlockedEvidenceCache>(EMPTY_BLOCKED_EVIDENCE);
  const evidenceRef = React.useRef<BlockedEvidenceCache>(EMPTY_BLOCKED_EVIDENCE);
  const evidenceRequests = React.useRef(new Set<string>());
  const [interceptPendingCount, setInterceptPendingCount] = React.useState(0);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [archiving, setArchiving] = React.useState(false);

  // 任务切换后，旧任务的迟到响应不得写进新任务的快照。
  const activeIdRef = React.useRef(id);
  React.useEffect(() => {
    activeIdRef.current = id;
    setLogTarget(null);
  }, [id]);

  React.useEffect(() => {
    api
      .llmProfiles()
      .then(setProfiles)
      .catch(() => setProfiles([]));
  }, []);

  React.useEffect(() => {
    let alive = true;
    const load = () =>
      api
        .interceptTask(id)
        .then((rows) => {
          if (alive) setInterceptPendingCount(rows.filter((r) => r.status === "pending").length);
        })
        .catch(() => {
          // Polling is best-effort; the next interval retries automatically.
        });
    void load();
    const t = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(t);
    };
  }, [id]);

  // task / stats / intents 同源合并成一份快照：任一失败即整次同步失败，
  // 用最后一份成功快照 + stale 标注，不用半份数据伪造新鲜。
  const pollInFlight = React.useRef<string | null>(null);
  const load = React.useCallback(() => {
    const requested = id;
    if (!requested || pollInFlight.current === requested) return;
    pollInFlight.current = requested;
    Promise.all([api.task(requested), api.stats(requested), api.intents(requested)])
      .then(([taskResp, statsResp, intentsResp]) => {
        setPoll((prev) =>
          applyTaskPoll(prev, activeIdRef.current, {
            taskId: taskResp.id || requested,
            at: Date.now(),
            task: taskResp,
            stats: statsResp,
            intents: intentsResp,
          }),
        );
      })
      .catch((error: unknown) => {
        const message = error instanceof Error ? error.message : String(error);
        setPoll((prev) =>
          applyTaskPoll(prev, activeIdRef.current, { taskId: requested, at: Date.now(), error: message }),
        );
      })
      .finally(() => {
        if (pollInFlight.current === requested) pollInFlight.current = null;
      });
  }, [id]);
  React.useEffect(() => {
    load();
    const timer = setInterval(load, 5000);
    return () => clearInterval(timer);
  }, [load]);

  const snapshot = poll.snapshot && poll.snapshot.taskId === id ? poll.snapshot : null;
  const task = snapshot?.task ?? null;
  const stats = snapshot?.stats ?? null;
  const intents = snapshot?.intents ?? NO_INTENTS;
  const loaded = poll.attemptedTaskId === id;
  // 同步状态只属于它所属的任务：切换任务后、本任务首次同步完成前一律按「等待」显示。
  const health = poll.attemptedTaskId === id ? poll.health : { lastOkAt: null, stale: false, unknown: false };
  const pausedByPoll = task?.paused ?? false;
  const paused =
    pauseOverride && (health.lastOkAt === null || pauseOverride.at >= health.lastOkAt)
      ? pauseOverride.value
      : pausedByPoll;
  const progress = React.useMemo(
    () => (snapshot ? projectProgress(snapshot, { pendingApprovals: interceptPendingCount, blockedEvidence }) : null),
    [snapshot, interceptPendingCount, blockedEvidence],
  );

  React.useEffect(() => {
    if (!snapshot) {
      evidenceRef.current = EMPTY_BLOCKED_EVIDENCE;
      setBlockedEvidence(EMPTY_BLOCKED_EVIDENCE);
      return;
    }
    // 证据按快照取回时间判定新鲜度：新一次同步到达后重取 blocked 意图自己的最新 result。
    const plan = planBlockedEvidence(
      evidenceRef.current,
      snapshot.taskId,
      snapshot.intents,
      Date.now(),
      snapshot.fetchedAt,
    );
    evidenceRef.current = plan.cache;
    setBlockedEvidence(plan.cache);
    const requestedTask = snapshot.taskId;
    for (const request of plan.requests) {
      const key = `${requestedTask}:${request.intentId}:${request.episode}`;
      if (evidenceRequests.current.has(key)) continue;
      evidenceRequests.current.add(key);
      api
        .activityHistory(requestedTask, `intent:${request.intentId}`, 0, 200)
        .then((page) => {
          evidenceRef.current = applyBlockedEvidence(
            evidenceRef.current,
            requestedTask,
            request.intentId,
            request.episode,
            Date.now(),
            { status: "ready", evidence: blockedEvidenceFromActivities(page.items) },
          );
        })
        .catch(() => {
          evidenceRef.current = applyBlockedEvidence(
            evidenceRef.current,
            requestedTask,
            request.intentId,
            request.episode,
            Date.now(),
            { status: "failed", error: "读取失败" },
          );
        })
        .finally(() => {
          evidenceRequests.current.delete(key);
          setBlockedEvidence(evidenceRef.current);
        });
    }
  }, [snapshot]);

  const patchIntents = React.useCallback(
    (match: (intent: TaskNode) => boolean) => {
      setPoll((prev) => {
        if (!prev.snapshot || prev.snapshot.taskId !== id) return prev;
        return {
          ...prev,
          snapshot: {
            ...prev.snapshot,
            intents: prev.snapshot.intents.map((intent) => (match(intent) ? { ...intent, state: "open" } : intent)),
          },
        };
      });
    },
    [id],
  );
  const rerunIntent = React.useCallback(
    async (intentId: string) => {
      await api.rerunIntent(id, intentId);
      patchIntents((intent) => intent.id === intentId);
    },
    [id, patchIntents],
  );
  const rerunBlocked = React.useCallback(async () => {
    await api.rerunBlocked(id);
    patchIntents((intent) => intent.state === "blocked");
  }, [id, patchIntents]);

  async function togglePause() {
    if (task && ["done", "failed", "timeout"].includes(task.status)) return;
    const next = !paused;
    try {
      await api.controlTask(id, next ? "pause" : "resume");
      setPauseOverride({ at: Date.now(), value: next });
      toast.success(next ? "已暂停探索" : "已恢复探索");
    } catch (e) {
      toast.error("操作失败：" + (e as Error).message);
    }
  }

  async function archiveTask() {
    if (!task || archiving) return;
    setArchiving(true);
    try {
      await api.archiveTask(task.id);
      toast.success("任务已加入归档队列");
      router.push("/ctf/challenges");
    } catch (error) {
      toast.error(`归档失败：${(error as Error).message}`);
      setArchiving(false);
    }
  }

  if (!task) {
    let emptyMessage = "加载中…";
    if (!id) emptyMessage = "缺少任务 ID";
    else if (loaded) emptyMessage = `任务 ${id} 读取失败（可能已删除、归档，或本次同步失败）`;
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 p-10 text-center">
        <p className="text-muted-foreground">{emptyMessage}</p>
        {loaded && id ? (
          <DiagnosticCopyButton
            build={() =>
              buildDiagnosticDigest({
                context: { taskId: id, status: "任务读取失败", error: health.error ?? emptyMessage },
              })
            }
            label="复制诊断"
          />
        ) : null}
        {(!id || loaded) && (
          <Button asChild variant="outline">
            <Link href="/ctf/challenges">
              <ArrowLeftIcon /> 返回任务列表
            </Link>
          </Button>
        )}
      </div>
    );
  }

  const completed = task.status === "done";
  const terminal = ["done", "failed", "timeout"].includes(task.status);
  const archiveLifecycleEligible = terminal || paused || task.status === "paused";
  const canArchive = archiveLifecycleEligible && !task.archive_blocked_by_task_id;
  let archiveDisabledReason = task.queued ? "排队中的任务必须先暂停" : "运行中的任务必须先暂停";
  if (archiveLifecycleEligible && task.archive_blocked_by_task_id) {
    archiveDisabledReason = `任务被未归档任务 #${task.archive_blocked_by_task_id} 直接继承，请先归档依赖任务`;
  }
  const engineMode = paused ? "paused" : (task.engine_mode ?? "idle");
  let controlVariant: "default" | "secondary" | "outline" = "outline";
  let controlIcon = <PauseIcon data-icon="inline-start" />;
  let controlLabel = "暂停";
  if (terminal) {
    controlVariant = "secondary";
    controlIcon = <CheckIcon data-icon="inline-start" />;
    controlLabel = completed ? "已完成" : "已结束";
  } else if (paused) {
    controlVariant = "default";
    controlIcon = <PlayIcon data-icon="inline-start" />;
    controlLabel = "恢复";
  }
  const archiveTrigger = (
    <Button
      size="icon-sm"
      variant="ghost"
      disabled={!canArchive || archiving}
      aria-label={canArchive ? "归档任务" : archiveDisabledReason}
    >
      {archiving ? <Spinner /> : <ArchiveIcon />}
    </Button>
  );

  return (
    <Tabs value={tab} onValueChange={setTab} className="flex flex-1 flex-col gap-0">
      {/* Top fixed area */}
      <header className="sticky top-0 z-10 flex flex-col gap-2 border-b bg-background/95 px-4 py-2.5 backdrop-blur lg:px-6">
        <div className="flex items-center gap-2">
          <SidebarTrigger className="-ml-1" />
          <div className="flex items-center gap-0.5">
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="size-7"
              title="返回上一个页面"
              aria-label="返回上一个页面"
              onClick={() => router.back()}
            >
              <ArrowLeftIcon />
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="size-7"
              title="前进到下一个页面"
              aria-label="前进到下一个页面"
              onClick={() => router.forward()}
            >
              <ArrowRightIcon />
            </Button>
          </div>
          <h1 className="min-w-0 flex-1 truncate text-sm font-semibold" title={task.name || task.description}>
            {task.name || task.description}
          </h1>
          <code className="hidden rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground sm:inline">
            {task.id}
          </code>
          <Separator orientation="vertical" className="mx-1 hidden h-4 sm:block" />
          {task.mode === "solve" || task.mode === "coach" ? (
            <Button asChild size="sm" variant="outline" className="h-7 text-xs">
              <Link href={`/ctf/challenges/detail?id=${encodeURIComponent(task.id)}&tab=execution`}>
                前往统一 CTF 工作台
              </Link>
            </Button>
          ) : null}
          <TaskLLMControl task={task} profiles={profiles} onUpdated={load} />
          <StatusBadge domain={terminal ? "task" : "engine"} value={terminal ? task.status : engineMode} dot />
          {canArchive ? (
            <AlertDialog>
              <AlertDialogTrigger asChild>{archiveTrigger}</AlertDialogTrigger>
              <AlertDialogContent>
                <AlertDialogHeader>
                  <AlertDialogTitle>归档任务 #{task.id}？</AlertDialogTitle>
                  <AlertDialogDescription>
                    任务图谱、关联记录、独占资产与流量、工作文件和 LLM
                    历史将压缩到冷存储。归档完成后可在任务列表的“已归档”页还原。
                  </AlertDialogDescription>
                </AlertDialogHeader>
                <AlertDialogFooter>
                  <AlertDialogCancel>取消</AlertDialogCancel>
                  <AlertDialogAction onClick={() => void archiveTask()}>确认归档</AlertDialogAction>
                </AlertDialogFooter>
              </AlertDialogContent>
            </AlertDialog>
          ) : (
            <Tooltip>
              <TooltipTrigger asChild>
                <span className="inline-flex">{archiveTrigger}</span>
              </TooltipTrigger>
              <TooltipContent>{archiveDisabledReason}</TooltipContent>
            </Tooltip>
          )}
          <Button size="sm" variant={controlVariant} onClick={togglePause} disabled={terminal}>
            {controlIcon}
            {controlLabel}
          </Button>
        </div>
        <p className="truncate text-xs text-muted-foreground">{task.goal}</p>
        {/* Tabs */}
        <div className="no-scrollbar min-w-0 overflow-x-auto">
          <TabsList variant="default" className="min-w-max">
            {TABS.map((t) => (
              <TabsTrigger key={t.value} value={t.value}>
                {t.label}
                {t.value === "intercept" && interceptPendingCount > 0 && (
                  <span className="ml-1.5 inline-flex h-4 min-w-[16px] items-center justify-center rounded-full bg-amber-500 px-1 text-[10px] font-semibold leading-none text-white">
                    {interceptPendingCount > 99 ? "99+" : interceptPendingCount}
                  </span>
                )}
              </TabsTrigger>
            ))}
          </TabsList>
        </div>
      </header>

      {/* 首屏实时进度：非 sticky，切 tab 常驻；移动端横向滚动而不是撑满屏幕。 */}
      <div className="px-4 pt-3 lg:px-6">
        <TaskStageProgress progress={progress} health={health} onOpenLog={openLog} />
      </div>

      {/* 任务复盘入口：只读运行选择与调用观测，不发起任务；详情单项与列表勾选共用同一页。 */}
      <div className="px-4 pt-3 lg:px-6">
        <TaskRetroEntry taskId={id} fromReportId={searchParams.get("report") ?? ""} />
      </div>

      {/* Tab content */}
      <div className="flex-1 p-4 lg:p-6">
        <TabsContent value="sessions" className="mt-0">
          <SessionsTab
            taskId={id}
            focusTarget={logTarget}
            onFocusHandled={(requestId) =>
              setLogTarget((current) => (current?.requestId === requestId ? null : current))
            }
          />
        </TabsContent>
        <TabsContent value="overview" className="mt-0">
          <OverviewTab
            taskId={id}
            task={task}
            stats={stats}
            intents={intents}
            onRerunIntent={rerunIntent}
            onRerunBlocked={rerunBlocked}
          />
        </TabsContent>
        <TabsContent value="graph" className="mt-0">
          <GraphTab taskId={id} />
        </TabsContent>
        <TabsContent value="broadcast" className="mt-0">
          <BroadcastTab taskId={id} />
        </TabsContent>
        <TabsContent value="findings" className="mt-0">
          <FindingsTab taskId={id} />
        </TabsContent>
        <TabsContent value="assets" className="mt-0">
          <AssetsTab taskId={id} />
        </TabsContent>
        <TabsContent value="coverage" className="mt-0">
          <CoverageGraphTab taskId={id} coverageEnabled={task?.coverage_enabled !== false} />
        </TabsContent>
        <TabsContent value="intercept" className="mt-0">
          <InterceptTab taskId={id} />
        </TabsContent>
        <TabsContent value="report" className="mt-0">
          <ReportTab taskId={id} />
        </TabsContent>
      </div>
    </Tabs>
  );
}

// useSearchParams must sit under a Suspense boundary for static export.
export default function TaskDetailPage() {
  return (
    <React.Suspense fallback={null}>
      <TaskDetailInner />
    </React.Suspense>
  );
}
