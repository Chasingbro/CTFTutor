"use client";

import * as React from "react";

import { ChevronDown, Loader2, Plus, Radar, RefreshCw, Trash2 } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { http } from "@/lib/api";

// Arena 账号卡片里的参赛区块：比赛/题单浏览 + attempt 面板 + 单条 attempt 操作。
// 凭据纪律：这里只展示脱敏面（比赛、状态、时间、平台声明的端点），attempt 行的
// access_raw 与 solver_token_ref 永不渲染。

export interface ArenaAccountRef {
  id: number;
  label: string;
}

interface ArenaAttempt {
  id: number;
  account_id: number;
  competition_id: string;
  attempt_ref: string;
  mode?: string;
  status: string;
  expires_at?: string;
  created_at: string;
  closed_at?: string;
}

interface Competition {
  id: string;
  name: string;
}

interface ArenaChallenge {
  id: string;
  name: string;
  category?: string;
  difficulty?: string;
  points?: number;
}

interface TaskLite {
  id: string;
  name?: string;
  mode?: string;
}

const ATTEMPT_STATUS: Record<string, { label: string; className: string }> = {
  active: { label: "进行中", className: "bg-emerald-500/15 text-emerald-700 dark:text-emerald-400" },
  closed: { label: "已关闭", className: "bg-muted text-muted-foreground" },
};

const MODE_LABELS: Record<string, string> = {
  hosted_model: "托管模型",
  hosted_agent: "托管 Agent",
  interactive: "本地交互",
};

function attemptStatusMeta(status: string) {
  return ATTEMPT_STATUS[status] ?? { label: status, className: "bg-muted text-muted-foreground" };
}

function formatTime(raw?: string): string {
  if (!raw) return "";
  const d = new Date(raw);
  if (Number.isNaN(d.getTime())) return raw;
  return d.toLocaleString("zh-CN", { hour12: false });
}

function errText(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

interface BindingDraft {
  rowId: string;
  taskId: string;
  challengeId: string;
  uniqueCode: string;
}

let bindingSeq = 0;

function newBinding(): BindingDraft {
  bindingSeq += 1;
  return { rowId: `binding-${bindingSeq}`, taskId: "", challengeId: "", uniqueCode: "" };
}

export function ArenaSection({ account }: { account: ArenaAccountRef }) {
  const [open, setOpen] = React.useState(false);
  const loadedRef = React.useRef(false);

  const [attempts, setAttempts] = React.useState<ArenaAttempt[]>([]);
  const [attemptsBusy, setAttemptsBusy] = React.useState(false);
  const [attemptsError, setAttemptsError] = React.useState("");

  const [competitions, setCompetitions] = React.useState<Competition[]>([]);
  const [competitionsBusy, setCompetitionsBusy] = React.useState(false);
  const [competitionsError, setCompetitionsError] = React.useState("");
  const [ground, setGround] = React.useState("");
  const [challengeCache, setChallengeCache] = React.useState<Record<string, ArenaChallenge[]>>({});
  const [challengesBusy, setChallengesBusy] = React.useState(false);
  const [challengesError, setChallengesError] = React.useState("");

  const [tasks, setTasks] = React.useState<TaskLite[]>([]);
  const [tasksError, setTasksError] = React.useState("");
  const [busyKey, setBusyKey] = React.useState("");

  const loadAttempts = React.useCallback(async () => {
    setAttemptsBusy(true);
    setAttemptsError("");
    try {
      const res = await http<{ attempts?: ArenaAttempt[] }>(`/arena/attempts?account_id=${account.id}`);
      setAttempts(res.attempts ?? []);
    } catch (err) {
      setAttemptsError(errText(err, "读取 attempt 失败"));
    } finally {
      setAttemptsBusy(false);
    }
  }, [account.id]);

  const loadCompetitions = React.useCallback(async () => {
    setCompetitionsBusy(true);
    setCompetitionsError("");
    try {
      const res = await http<{ items?: Competition[] }>(`/platform/accounts/${account.id}/practice?limit=100`);
      setCompetitions(res.items ?? []);
    } catch (err) {
      setCompetitionsError(errText(err, "读取比赛列表失败"));
    } finally {
      setCompetitionsBusy(false);
    }
  }, [account.id]);

  const loadTasks = React.useCallback(async () => {
    try {
      const res = await http<{ tasks?: TaskLite[]; items?: TaskLite[] }>("/tasks");
      setTasks((res.tasks ?? res.items ?? []).filter((t) => (t.mode ?? "") !== "coach"));
      setTasksError("");
    } catch (err) {
      // 任务列表只服务于选择器；失败时要让用户看到原因并能重试，否则绑定行会退化成空下拉。
      setTasks([]);
      setTasksError(errText(err, "读取任务列表失败"));
    }
  }, []);

  const loadChallenges = React.useCallback(
    async (groundID: string) => {
      if (!groundID) return;
      setChallengesBusy(true);
      setChallengesError("");
      try {
        const res = await http<{ items?: ArenaChallenge[] }>(
          `/platform/accounts/${account.id}/practice/${encodeURIComponent(groundID)}/challenges?page=1&limit=100`,
        );
        setChallengeCache((prev) => ({ ...prev, [groundID]: res.items ?? [] }));
      } catch (err) {
        setChallengesError(errText(err, "读取题单失败"));
      } finally {
        setChallengesBusy(false);
      }
    },
    [account.id],
  );

  React.useEffect(() => {
    if (!open || loadedRef.current) return;
    loadedRef.current = true;
    void loadAttempts();
    void loadCompetitions();
    void loadTasks();
  }, [open, loadAttempts, loadCompetitions, loadTasks]);

  function pickGround(next: string) {
    setGround(next);
    if (next && !challengeCache[next]) void loadChallenges(next);
  }

  // ---------- 新建 attempt ----------
  const [createOpen, setCreateOpen] = React.useState(false);
  const [createForm, setCreateForm] = React.useState({ ground: "", mode: "hosted_agent", name: "", email: "" });
  const [bindings, setBindings] = React.useState<BindingDraft[]>([]);
  const [createError, setCreateError] = React.useState("");
  const [creating, setCreating] = React.useState(false);

  function openCreateDialog() {
    const defaultGround = ground || competitions[0]?.id || "";
    setCreateForm({ ground: defaultGround, mode: "hosted_agent", name: "", email: "" });
    setBindings([newBinding()]);
    setCreateError("");
    setCreateOpen(true);
    // 任务列表是绑定下拉的选项来源：每次打开都重取一遍，避免首次加载失败后整个面板
    // 停留在空下拉且无从恢复。
    void loadTasks();
    if (defaultGround && !challengeCache[defaultGround]) void loadChallenges(defaultGround);
  }

  const createChallenges = createForm.ground ? (challengeCache[createForm.ground] ?? []) : [];

  function updateBinding(index: number, patch: Partial<BindingDraft>) {
    setBindings((prev) => prev.map((b, i) => (i === index ? { ...b, ...patch } : b)));
  }

  async function submitCreate() {
    const competitionID = createForm.ground.trim();
    if (!competitionID) {
      setCreateError("请选择比赛");
      return;
    }
    const rows = bindings.filter((b) => b.taskId.trim() || b.challengeId.trim() || b.uniqueCode.trim());
    const parsed: Array<{ task_id: number; challenge_id: string; unique_code: string }> = [];
    for (const row of rows) {
      const taskID = Number(row.taskId.trim());
      if (!Number.isInteger(taskID) || taskID <= 0) {
        setCreateError("绑定行需要填写有效的任务 id");
        return;
      }
      if (!row.challengeId.trim()) {
        setCreateError("绑定行需要填写题目 id");
        return;
      }
      parsed.push({ task_id: taskID, challenge_id: row.challengeId.trim(), unique_code: row.uniqueCode.trim() });
    }
    setCreating(true);
    setCreateError("");
    try {
      const res = await http<{ attempt?: ArenaAttempt; scope_added?: number }>("/arena/attempts", {
        method: "POST",
        body: JSON.stringify({
          account_id: account.id,
          competition_id: competitionID,
          mode: createForm.mode,
          name: createForm.name.trim(),
          email: createForm.email.trim(),
          bindings: parsed,
        }),
      });
      const added = res.scope_added ?? 0;
      toast.success(added > 0 ? `attempt 已创建，登记 ${added} 条任务范围` : "attempt 已创建");
      setCreateOpen(false);
      await loadAttempts();
    } catch (err) {
      setCreateError(errText(err, "创建 attempt 失败"));
    } finally {
      setCreating(false);
    }
  }

  // ---------- 单条 attempt 操作 ----------
  const [envTarget, setEnvTarget] = React.useState<ArenaAttempt | null>(null);
  const [envChallenge, setEnvChallenge] = React.useState("");
  const [envHosts, setEnvHosts] = React.useState<string[]>([]);

  function openEnvDialog(att: ArenaAttempt) {
    setEnvTarget(att);
    setEnvChallenge("");
    setEnvHosts([]);
    if (att.competition_id && !challengeCache[att.competition_id]) void loadChallenges(att.competition_id);
  }

  const envChallenges = envTarget ? (challengeCache[envTarget.competition_id] ?? []) : [];

  async function runEnvironment(action: "start" | "close") {
    if (!envTarget) return;
    if (!envChallenge.trim()) {
      toast.error("请选择题目");
      return;
    }
    setBusyKey(`env:${envTarget.id}:${action}`);
    try {
      const res = await http<{ scope_hosts?: string[]; scope_added?: number }>(
        `/arena/attempts/${envTarget.id}/environment/${action}`,
        { method: "POST", body: JSON.stringify({ challenge_id: envChallenge.trim() }) },
      );
      const hosts = res.scope_hosts ?? [];
      setEnvHosts(hosts);
      const added = res.scope_added ?? 0;
      if (action === "start") {
        toast.success(added > 0 ? `环境已启动，登记 ${added} 条任务范围` : "环境已启动");
      } else {
        toast.success("环境已关闭");
      }
      await loadAttempts();
    } catch (err) {
      toast.error(errText(err, action === "start" ? "启动环境失败" : "关闭环境失败"));
    } finally {
      setBusyKey("");
    }
  }

  const [interTarget, setInterTarget] = React.useState<ArenaAttempt | null>(null);
  const [interTask, setInterTask] = React.useState("");

  const interCurrent = interTarget ? (attempts.find((a) => a.id === interTarget.id) ?? null) : null;
  const interClosed = interCurrent === null || interCurrent.status !== "active";

  function openInteractiveDialog(att: ArenaAttempt) {
    setInterTarget(att);
    setInterTask("");
  }

  async function runInteractive(action: "start" | "stop") {
    if (!interTarget) return;
    const taskID = Number(interTask.trim());
    if (!Number.isInteger(taskID) || taskID <= 0) {
      toast.error("请选择已绑定本次 attempt 的任务");
      return;
    }
    setBusyKey(`inter:${interTarget.id}:${action}`);
    try {
      // 弹窗持有的是打开时的快照；提交前按服务端最新状态复核，防止别处关闭后继续操作终态 attempt
      const fresh = await http<{ attempts?: ArenaAttempt[] }>(`/arena/attempts?account_id=${account.id}`);
      const freshAtt = (fresh.attempts ?? []).find((a) => a.id === interTarget.id);
      if (freshAtt?.status !== "active") {
        toast.error(`attempt #${interTarget.id} 已关闭，无法执行 interactive ${action === "start" ? "启动" : "停止"}`);
        await loadAttempts();
        return;
      }
      const res = await http<{ container?: string; network?: string }>(
        `/arena/attempts/${interTarget.id}/interactive/${action}`,
        { method: "POST", body: JSON.stringify({ task_id: taskID }) },
      );
      if (action === "start") {
        const net = res.network ? `出口：${res.network}` : "出口：直连";
        toast.success(`interactive 容器已启动：${res.container ?? "worker"}（${net}）`);
      } else {
        toast.success("interactive 容器已停止");
      }
      await loadAttempts();
    } catch (err) {
      toast.error(errText(err, action === "start" ? "启动 interactive 失败" : "停止 interactive 失败"));
    } finally {
      setBusyKey("");
    }
  }

  const [batchTarget, setBatchTarget] = React.useState<ArenaAttempt | null>(null);
  const [batchForm, setBatchForm] = React.useState({
    title: "",
    taskIds: "",
    maxConcurrency: "1",
    maxAttempts: "1",
    attemptTimeout: "600",
    batchSeconds: "3600",
  });
  const [batchError, setBatchError] = React.useState("");
  const [batchCreating, setBatchCreating] = React.useState(false);

  function openBatchDialog(att: ArenaAttempt) {
    setBatchTarget(att);
    setBatchForm({
      title: "",
      taskIds: "",
      maxConcurrency: "1",
      maxAttempts: "1",
      attemptTimeout: "600",
      batchSeconds: "3600",
    });
    setBatchError("");
  }

  async function submitBatch() {
    if (!batchTarget) return;
    const ids = batchForm.taskIds
      .split(/[,，\s]+/)
      .map((v) => Number(v.trim()))
      .filter((v) => Number.isInteger(v) && v > 0);
    if (ids.length === 0) {
      setBatchError("至少填写一个已绑定本次 attempt 的模板题 id");
      return;
    }
    setBatchCreating(true);
    setBatchError("");
    try {
      const res = await http<{ batch_id?: number; status?: string; block_reason?: string }>(
        `/arena/attempts/${batchTarget.id}/evaluations`,
        {
          method: "POST",
          body: JSON.stringify({
            title: batchForm.title.trim(),
            task_ids: ids,
            max_concurrency: Number(batchForm.maxConcurrency),
            max_attempts: Number(batchForm.maxAttempts),
            attempt_timeout_seconds: Number(batchForm.attemptTimeout),
            batch_seconds: Number(batchForm.batchSeconds),
          }),
        },
      );
      const batchID = res.batch_id ?? 0;
      if (res.block_reason) {
        toast.warning(`批次 #${batchID} 已创建但被阻断：${res.block_reason}`);
      } else {
        toast.success(`已创建批次 #${batchID}（待手动启动）`);
      }
      setBatchTarget(null);
      await loadAttempts();
    } catch (err) {
      setBatchError(errText(err, "创建评测批次失败"));
    } finally {
      setBatchCreating(false);
    }
  }

  const [closeTarget, setCloseTarget] = React.useState<ArenaAttempt | null>(null);
  const [revokeTarget, setRevokeTarget] = React.useState<ArenaAttempt | null>(null);

  async function confirmClose() {
    if (!closeTarget) return;
    const att = closeTarget;
    setBusyKey(`close:${att.id}`);
    try {
      const res = await http<{ closed?: boolean; revoked_rows?: number; warning?: string }>(
        `/arena/attempts/${att.id}/close`,
        { method: "POST" },
      );
      const revoked = res.revoked_rows ?? 0;
      toast.success(
        revoked > 0 ? `attempt #${att.id} 已关闭，收回 ${revoked} 条任务范围` : `attempt #${att.id} 已关闭`,
      );
      if (res.warning) toast.warning(res.warning);
      setCloseTarget(null);
      await loadAttempts();
    } catch (err) {
      toast.error(errText(err, "关闭 attempt 失败"));
    } finally {
      setBusyKey("");
    }
  }

  async function confirmRevoke() {
    if (!revokeTarget) return;
    const att = revokeTarget;
    setBusyKey(`revoke:${att.id}`);
    try {
      const res = await http<{ revoked_rows?: number }>(`/arena/attempts/${att.id}/scope/revoke`, { method: "POST" });
      toast.success(`已收回 ${res.revoked_rows ?? 0} 条平台声明的任务范围`);
      setRevokeTarget(null);
      await loadAttempts();
    } catch (err) {
      toast.error(errText(err, "收回任务范围失败"));
    } finally {
      setBusyKey("");
    }
  }

  const taskOptions = tasks.map((t) => ({ id: t.id, label: t.name || `任务 #${t.id}` }));

  return (
    <Card className="mt-2 border-dashed p-3" data-testid={`arena-section-${account.id}`}>
      <Collapsible open={open} onOpenChange={setOpen}>
        <CollapsibleTrigger asChild>
          <button
            type="button"
            data-testid={`arena-toggle-${account.id}`}
            className="flex w-full items-center justify-between text-left"
          >
            <span className="flex items-center gap-2 text-sm font-medium">
              <Radar className="size-4 text-primary" />
              Arena 参赛
              {attempts.length > 0 ? (
                <Badge variant="secondary" className="text-xs">
                  {attempts.length} 个 attempt
                </Badge>
              ) : null}
            </span>
            <ChevronDown
              className={`size-4 text-muted-foreground transition-transform motion-reduce:transition-none ${open ? "rotate-180" : ""}`}
            />
          </button>
        </CollapsibleTrigger>
        <CollapsibleContent className="flex flex-col gap-4 pt-3">
          {/* attempt 面板 */}
          <section className="flex flex-col gap-2" aria-label="Arena attempt 面板">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-muted-foreground text-xs font-semibold tracking-wide">ATTEMPT 面板</span>
              <div className="flex items-center gap-2">
                <Button size="sm" variant="ghost" disabled={attemptsBusy} onClick={() => void loadAttempts()}>
                  <RefreshCw className={`size-3.5 ${attemptsBusy ? "animate-spin" : ""}`} /> 刷新
                </Button>
                <Button size="sm" data-testid="arena-create-open" onClick={openCreateDialog}>
                  <Plus className="size-3.5" /> 新建 attempt
                </Button>
              </div>
            </div>

            {attemptsError ? (
              <p className="text-destructive text-xs" role="alert">
                {attemptsError}
              </p>
            ) : null}

            {attemptsBusy && attempts.length === 0 ? (
              <p className="text-muted-foreground flex items-center gap-2 text-xs">
                <Loader2 className="size-3.5 animate-spin" /> 正在读取 attempt…
              </p>
            ) : null}

            {!attemptsBusy && attempts.length === 0 ? (
              <p className="text-muted-foreground text-xs">该账号还没有 attempt。</p>
            ) : null}

            {attempts.length > 0 ? (
              <div className="flex flex-col gap-2" data-testid="arena-attempt-list">
                {attempts.map((att) => {
                  const badge = attemptStatusMeta(att.status);
                  const closed = att.status !== "active";
                  return (
                    <div
                      key={att.id}
                      data-testid={`arena-attempt-${att.id}`}
                      className="flex flex-col gap-2 rounded-md border px-3 py-2 sm:flex-row sm:items-center sm:justify-between"
                    >
                      <div className="flex min-w-0 flex-col gap-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="font-medium text-xs">attempt #{att.id}</span>
                          <span className="truncate font-mono text-xs" title={att.competition_id}>
                            {att.competition_id}
                          </span>
                          <Badge
                            className={`border-0 text-xs ${badge.className}`}
                            data-testid={`arena-attempt-status-${att.id}`}
                          >
                            {badge.label}
                          </Badge>
                          {att.mode ? (
                            <Badge variant="outline" className="text-xs font-normal">
                              {MODE_LABELS[att.mode] ?? att.mode}
                            </Badge>
                          ) : null}
                        </div>
                        <div className="text-muted-foreground flex flex-wrap gap-x-3 gap-y-0.5 text-xs">
                          <span className="truncate font-mono" title={att.attempt_ref}>
                            平台编号 {att.attempt_ref}
                          </span>
                          <span>创建 {formatTime(att.created_at)}</span>
                          <span>{att.expires_at ? `过期 ${formatTime(att.expires_at)}` : "无过期时间"}</span>
                          {att.closed_at ? <span>关闭 {formatTime(att.closed_at)}</span> : null}
                        </div>
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5 shrink-0">
                        <Button
                          size="sm"
                          variant="outline"
                          data-testid={`arena-env-open-${att.id}`}
                          disabled={closed || busyKey !== ""}
                          onClick={() => openEnvDialog(att)}
                        >
                          环境
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          data-testid={`arena-interactive-open-${att.id}`}
                          disabled={closed || busyKey !== ""}
                          onClick={() => openInteractiveDialog(att)}
                        >
                          交互
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          data-testid={`arena-batch-open-${att.id}`}
                          disabled={closed || busyKey !== ""}
                          onClick={() => openBatchDialog(att)}
                        >
                          评测
                        </Button>
                        <DropdownMenu>
                          <DropdownMenuTrigger asChild>
                            <Button size="sm" variant="ghost" aria-label={`attempt ${att.id} 更多操作`}>
                              更多
                            </Button>
                          </DropdownMenuTrigger>
                          <DropdownMenuContent align="end">
                            <DropdownMenuItem disabled={closed || busyKey !== ""} onClick={() => setCloseTarget(att)}>
                              <Trash2 className="mr-2 size-4" /> 关闭 attempt
                            </DropdownMenuItem>
                            <DropdownMenuItem disabled={busyKey !== ""} onClick={() => setRevokeTarget(att)}>
                              收回任务范围
                            </DropdownMenuItem>
                          </DropdownMenuContent>
                        </DropdownMenu>
                      </div>
                    </div>
                  );
                })}
              </div>
            ) : null}
          </section>

          {/* 比赛与题单 */}
          <section className="flex flex-col gap-2" aria-label="Arena 比赛与题单">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-muted-foreground text-xs font-semibold tracking-wide">比赛与题单</span>
              <Button size="sm" variant="ghost" disabled={competitionsBusy} onClick={() => void loadCompetitions()}>
                <RefreshCw className={`size-3.5 ${competitionsBusy ? "animate-spin" : ""}`} /> 刷新比赛
              </Button>
            </div>
            {competitionsError ? (
              <p className="text-destructive text-xs" role="alert">
                {competitionsError}
              </p>
            ) : null}
            <Select value={ground} onValueChange={pickGround} disabled={competitionsBusy || competitions.length === 0}>
              <SelectTrigger className="w-full sm:max-w-sm" data-testid="arena-competition-select">
                <SelectValue placeholder={competitions.length === 0 ? "暂无可用比赛" : "选择比赛查看题单"} />
              </SelectTrigger>
              <SelectContent>
                {competitions.map((c) => (
                  <SelectItem key={c.id} value={c.id}>
                    {c.name || c.id}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>

            {ground ? (
              <div className="flex flex-col gap-1" data-testid="arena-challenge-list">
                {challengesBusy ? (
                  <p className="text-muted-foreground flex items-center gap-2 text-xs">
                    <Loader2 className="size-3.5 animate-spin" /> 正在读取题单…
                  </p>
                ) : null}
                {!challengesBusy && challengesError ? (
                  <div className="flex items-center gap-2 text-xs text-destructive">
                    <span>{challengesError}</span>
                    <Button
                      size="sm"
                      variant="ghost"
                      className="h-6 px-1.5"
                      onClick={() => void loadChallenges(ground)}
                    >
                      重试
                    </Button>
                  </div>
                ) : null}
                {!challengesBusy && !challengesError && (challengeCache[ground] ?? []).length === 0 ? (
                  <p className="text-muted-foreground text-xs">该比赛暂无可见题目。</p>
                ) : null}
                {!challengesBusy && !challengesError && (challengeCache[ground] ?? []).length > 0 ? (
                  <div className="flex max-h-52 flex-col overflow-y-auto rounded-md border">
                    {(challengeCache[ground] ?? []).map((ch) => (
                      <div
                        key={ch.id}
                        className="flex items-center justify-between gap-2 border-b px-3 py-1.5 last:border-b-0"
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <span className="shrink-0 font-mono text-xs text-muted-foreground">{ch.id}</span>
                          <span className="truncate text-xs">{ch.name}</span>
                        </div>
                        <div className="flex shrink-0 items-center gap-1">
                          {ch.category ? (
                            <Badge variant="outline" className="text-[10px]">
                              {ch.category}
                            </Badge>
                          ) : null}
                          {ch.difficulty ? (
                            <Badge variant="outline" className="text-[10px]">
                              {ch.difficulty}
                            </Badge>
                          ) : null}
                          {typeof ch.points === "number" && ch.points > 0 ? (
                            <span className="text-muted-foreground text-[10px]">{ch.points} 分</span>
                          ) : null}
                        </div>
                      </div>
                    ))}
                  </div>
                ) : null}
              </div>
            ) : (
              <p className="text-muted-foreground text-xs">选择比赛后展示题单；题号用于环境启停与 attempt 绑定。</p>
            )}
          </section>
        </CollapsibleContent>
      </Collapsible>

      {/* 新建 attempt */}
      <Dialog
        open={createOpen}
        onOpenChange={(next) => {
          if (!next && creating) return;
          setCreateOpen(next);
        }}
      >
        <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-2xl" data-testid="arena-create-dialog">
          <DialogHeader>
            <DialogTitle>新建 attempt</DialogTitle>
            <DialogDescription>
              一次 attempt 服务一场比赛下的多个任务；可同时绑定已建任务的题卡。平台配额有限，请勿重复创建。
            </DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-4">
            {createError ? (
              <p className="text-destructive text-xs" role="alert">
                {createError}
              </p>
            ) : null}
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs font-medium">比赛</Label>
                <Select
                  value={createForm.ground}
                  onValueChange={(v) => {
                    setCreateForm({ ...createForm, ground: v });
                    if (!challengeCache[v]) void loadChallenges(v);
                  }}
                  disabled={creating}
                >
                  <SelectTrigger data-testid="arena-create-ground">
                    <SelectValue placeholder="选择比赛" />
                  </SelectTrigger>
                  <SelectContent>
                    {competitions.map((c) => (
                      <SelectItem key={c.id} value={c.id}>
                        {c.name || c.id}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs font-medium">执行模式</Label>
                <Select
                  value={createForm.mode}
                  onValueChange={(v) => setCreateForm({ ...createForm, mode: v })}
                  disabled={creating}
                >
                  <SelectTrigger data-testid="arena-create-mode">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="hosted_agent">托管 Agent（hosted_agent）</SelectItem>
                    <SelectItem value="hosted_model">托管模型（hosted_model）</SelectItem>
                    <SelectItem value="interactive">本地交互（interactive）</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs font-medium">报名姓名</Label>
                <Input
                  value={createForm.name}
                  onChange={(e) => setCreateForm({ ...createForm, name: e.target.value })}
                  placeholder="可选，用于平台报名"
                  disabled={creating}
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs font-medium">报名邮箱</Label>
                <Input
                  type="email"
                  value={createForm.email}
                  onChange={(e) => setCreateForm({ ...createForm, email: e.target.value })}
                  placeholder="可选，用于平台报名"
                  disabled={creating}
                />
              </div>
            </div>

            <div className="flex flex-col gap-2">
              <div className="flex items-center justify-between">
                <span className="text-xs font-medium">题目绑定（可选）</span>
                <Button
                  size="sm"
                  variant="outline"
                  disabled={creating}
                  onClick={() => setBindings((prev) => [...prev, newBinding()])}
                >
                  <Plus className="size-3.5" /> 添加绑定
                </Button>
              </div>
              <p className="text-muted-foreground text-xs">
                绑定把已建任务的题卡 arena 段指向本次 attempt；题目 id 与 unique_code 需与建题来源一致。
              </p>
              {tasksError ? (
                <div className="flex items-center gap-2 text-xs text-destructive" role="alert">
                  <span>{tasksError}</span>
                  <Button size="sm" variant="ghost" className="h-6 px-1.5" onClick={() => void loadTasks()}>
                    重试
                  </Button>
                </div>
              ) : null}
              {bindings.length === 0 ? (
                <p className="text-muted-foreground text-xs">未添加绑定：attempt 创建后只登记平台声明的地址。</p>
              ) : null}
              {bindings.map((row, index) => (
                <div key={row.rowId} className="grid gap-2 rounded-md border p-2 sm:grid-cols-[1.2fr_1fr_1fr_auto]">
                  <Select
                    value={row.taskId}
                    onValueChange={(v) => updateBinding(index, { taskId: v })}
                    disabled={creating}
                  >
                    <SelectTrigger data-testid={`arena-binding-task-${index}`}>
                      <SelectValue placeholder="选择任务" />
                    </SelectTrigger>
                    <SelectContent>
                      {taskOptions.map((t) => (
                        <SelectItem key={t.id} value={t.id}>
                          #{t.id} {t.label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <Select
                    value={row.challengeId}
                    onValueChange={(v) => updateBinding(index, { challengeId: v })}
                    disabled={creating || createChallenges.length === 0}
                  >
                    <SelectTrigger data-testid={`arena-binding-challenge-${index}`}>
                      <SelectValue placeholder={createChallenges.length === 0 ? "先选择比赛" : "选择题目"} />
                    </SelectTrigger>
                    <SelectContent>
                      {createChallenges.map((ch) => (
                        <SelectItem key={ch.id} value={ch.id}>
                          {ch.id} {ch.name}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <Input
                    value={row.uniqueCode}
                    onChange={(e) => updateBinding(index, { uniqueCode: e.target.value })}
                    placeholder="unique_code（按来源填写）"
                    disabled={creating}
                  />
                  <Button
                    size="sm"
                    variant="ghost"
                    disabled={creating}
                    onClick={() => setBindings((prev) => prev.filter((_, i) => i !== index))}
                  >
                    <Trash2 className="size-3.5" />
                  </Button>
                </div>
              ))}
            </div>
          </div>
          <DialogFooter>
            <Button variant="outline" disabled={creating} onClick={() => setCreateOpen(false)}>
              取消
            </Button>
            <Button data-testid="arena-create-submit" disabled={creating} onClick={() => void submitCreate()}>
              {creating ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : null} 创建 attempt
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 环境启停 */}
      <Dialog
        open={envTarget !== null}
        onOpenChange={(next) => {
          if (!next && busyKey.startsWith("env:")) return;
          if (!next) setEnvTarget(null);
        }}
      >
        <DialogContent className="sm:max-w-md" data-testid="arena-env-dialog">
          <DialogHeader>
            <DialogTitle>attempt #{envTarget?.id} · 环境操作</DialogTitle>
            <DialogDescription>按题号起停平台环境；启动会把平台声明的端点登记进绑定任务的范围。</DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-3">
            <div className="flex flex-col gap-1.5">
              <Label className="text-xs font-medium">题目</Label>
              {envChallenges.length > 0 ? (
                <Select value={envChallenge} onValueChange={setEnvChallenge}>
                  <SelectTrigger data-testid="arena-env-challenge">
                    <SelectValue placeholder="选择题目" />
                  </SelectTrigger>
                  <SelectContent>
                    {envChallenges.map((ch) => (
                      <SelectItem key={ch.id} value={ch.id}>
                        {ch.id} {ch.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              ) : (
                <Input
                  data-testid="arena-env-challenge"
                  value={envChallenge}
                  onChange={(e) => setEnvChallenge(e.target.value)}
                  placeholder="题目 id（比赛题单不可用时手填）"
                />
              )}
            </div>
            {envHosts.length > 0 ? (
              <div className="rounded-md border bg-muted/30 p-2 text-xs">
                <div className="mb-1 font-medium">平台声明地址</div>
                <div className="flex flex-col gap-0.5 font-mono text-muted-foreground">
                  {envHosts.map((h) => (
                    <span key={h}>{h}</span>
                  ))}
                </div>
              </div>
            ) : null}
          </div>
          <DialogFooter className="gap-2">
            <Button
              variant="outline"
              data-testid="arena-env-close"
              disabled={busyKey !== ""}
              onClick={() => void runEnvironment("close")}
            >
              关闭环境
            </Button>
            <Button
              data-testid="arena-env-start"
              disabled={busyKey !== ""}
              onClick={() => void runEnvironment("start")}
            >
              {busyKey.startsWith("env:") ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : null} 启动环境
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* interactive 启停 */}
      <Dialog
        open={interTarget !== null}
        onOpenChange={(next) => {
          if (!next && busyKey.startsWith("inter:")) return;
          if (!next) setInterTarget(null);
        }}
      >
        <DialogContent className="sm:max-w-md" data-testid="arena-interactive-dialog">
          <DialogHeader>
            <DialogTitle>attempt #{interTarget?.id} · 本地 interactive</DialogTitle>
            <DialogDescription>
              在本机 docker 起 worker 容器向平台领题；任务必须已绑定本次 attempt，solver token 走凭据引用。
            </DialogDescription>
          </DialogHeader>
          {interClosed ? (
            <p className="text-destructive text-xs" role="alert">
              该 attempt 已关闭，interactive 操作已禁用。
            </p>
          ) : null}
          <div className="flex flex-col gap-1.5">
            <Label className="text-xs font-medium">任务</Label>
            <Select value={interTask} onValueChange={setInterTask}>
              <SelectTrigger data-testid="arena-interactive-task">
                <SelectValue placeholder="选择已绑定的任务" />
              </SelectTrigger>
              <SelectContent>
                {taskOptions.map((t) => (
                  <SelectItem key={t.id} value={t.id}>
                    #{t.id} {t.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <DialogFooter className="gap-2">
            <Button
              variant="outline"
              data-testid="arena-interactive-stop"
              disabled={busyKey !== "" || interClosed}
              onClick={() => void runInteractive("stop")}
            >
              停止
            </Button>
            <Button
              data-testid="arena-interactive-start"
              disabled={busyKey !== "" || interClosed}
              onClick={() => void runInteractive("start")}
            >
              {busyKey.startsWith("inter:") ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : null} 启动
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 评测批次 */}
      <Dialog
        open={batchTarget !== null}
        onOpenChange={(next) => {
          if (!next && batchCreating) return;
          if (!next) setBatchTarget(null);
        }}
      >
        <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg" data-testid="arena-batch-dialog">
          <DialogHeader>
            <DialogTitle>attempt #{batchTarget?.id} · 新建评测批次</DialogTitle>
            <DialogDescription>
              题项冻结为本次 attempt 下的题卡快照；窗口不足时批次会落为「已阻塞」并给出原因。判题仍由确定性探针裁决。
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-3">
            {batchError ? (
              <p className="text-destructive text-xs" role="alert">
                {batchError}
              </p>
            ) : null}
            <div className="flex flex-col gap-1.5">
              <Label className="text-xs font-medium">标题</Label>
              <Input
                value={batchForm.title}
                onChange={(e) => setBatchForm({ ...batchForm, title: e.target.value })}
                disabled={batchCreating}
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label className="text-xs font-medium">模板题 id（逗号分隔）</Label>
              <Input
                data-testid="arena-batch-task-ids"
                value={batchForm.taskIds}
                onChange={(e) => setBatchForm({ ...batchForm, taskIds: e.target.value })}
                placeholder="例如 12, 15"
                disabled={batchCreating}
              />
            </div>
            <div className="grid grid-cols-2 gap-3">
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs font-medium">并发（1–3）</Label>
                <Input
                  value={batchForm.maxConcurrency}
                  onChange={(e) => setBatchForm({ ...batchForm, maxConcurrency: e.target.value })}
                  disabled={batchCreating}
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs font-medium">每题尝试上限（1–2）</Label>
                <Input
                  value={batchForm.maxAttempts}
                  onChange={(e) => setBatchForm({ ...batchForm, maxAttempts: e.target.value })}
                  disabled={batchCreating}
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs font-medium">单次尝试时限（秒）</Label>
                <Input
                  value={batchForm.attemptTimeout}
                  onChange={(e) => setBatchForm({ ...batchForm, attemptTimeout: e.target.value })}
                  disabled={batchCreating}
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs font-medium">批次时限（秒）</Label>
                <Input
                  value={batchForm.batchSeconds}
                  onChange={(e) => setBatchForm({ ...batchForm, batchSeconds: e.target.value })}
                  disabled={batchCreating}
                />
              </div>
            </div>
          </div>
          <DialogFooter>
            <Button variant="outline" disabled={batchCreating} onClick={() => setBatchTarget(null)}>
              取消
            </Button>
            <Button data-testid="arena-batch-submit" disabled={batchCreating} onClick={() => void submitBatch()}>
              {batchCreating ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : null} 创建批次
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 关闭 attempt */}
      <Dialog
        open={closeTarget !== null}
        onOpenChange={(next) => {
          if (!next && !busyKey.startsWith("close:")) setCloseTarget(null);
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>确认关闭 attempt #{closeTarget?.id}</DialogTitle>
            <DialogDescription>
              平台侧关闭不可逆，关闭后自动收回本 attempt 登记的全部任务范围并拆除通道容器。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" disabled={busyKey !== ""} onClick={() => setCloseTarget(null)}>
              取消
            </Button>
            <Button
              variant="destructive"
              data-testid="arena-close-confirm"
              disabled={busyKey !== ""}
              onClick={() => void confirmClose()}
            >
              {busyKey.startsWith("close:") ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : null} 关闭
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 收回范围 */}
      <Dialog
        open={revokeTarget !== null}
        onOpenChange={(next) => {
          if (!next && !busyKey.startsWith("revoke:")) setRevokeTarget(null);
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>收回 attempt #{revokeTarget?.id} 的任务范围</DialogTitle>
            <DialogDescription>
              仅删除带 arena-attempt 来源的范围行，不关闭 attempt；再次启动环境会重新登记平台声明的地址。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" disabled={busyKey !== ""} onClick={() => setRevokeTarget(null)}>
              取消
            </Button>
            <Button data-testid="arena-revoke-confirm" disabled={busyKey !== ""} onClick={() => void confirmRevoke()}>
              {busyKey.startsWith("revoke:") ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : null} 收回
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </Card>
  );
}
