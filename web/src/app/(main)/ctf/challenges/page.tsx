"use client";

import * as React from "react";

import Link from "next/link";

import {
  Activity,
  Bot,
  Check,
  Columns3,
  Flag,
  Folder,
  FolderPlus,
  GitBranch,
  History,
  Loader2,
  Pause,
  Play,
  RefreshCw,
  Rocket,
  Search,
  Tag,
  X,
} from "lucide-react";
import { toast } from "sonner";

import { DeleteTaskDialog } from "@/components/delete-task-dialog";
import { RuntimeRetroBatchDialog } from "@/components/ctf/runtime-retro-batch-dialog";
import { TokenOverviewCard, type CtfTokenOverviewData } from "@/components/ctf/token-overview-card";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { SortableHead } from "@/components/ui/sortable-head";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { api } from "@/lib/api";
import { useStoredSortPreference } from "@/lib/sort-preference";
import { statusMeta } from "@/lib/status";
import type { DeleteTaskOptions, Task, TaskCategory, TaskStatus } from "@/lib/types";
import { useAgentHubStore } from "@/stores/agent-hub/agent-hub-store";

import { BenchmarkLaunchDialog } from "./benchmark-launch-dialog";
import { ImportChallengesDialog } from "./import-challenges-dialog";

/**
 * 题库页（计划书 A7 / E1）。
 *
 * 只展示 CTF 题目（mode = solve / coach）；筛选与排序全部在前端完成，
 * 题目量级不构成性能问题。批量导入走独立弹窗，避免常驻区块挤压列表。
 */
const SORT_FIELDS = ["name", "category", "difficulty", "mode", "status", "dispatched", "created"] as const;
type SortField = (typeof SORT_FIELDS)[number];
const SORT_STORAGE_KEY = "ctf_challenge_list_sort";

type OptionalColumnKey = "category" | "difficulty" | "mode" | "status" | "dispatched" | "created";
const OPTIONAL_COLUMNS: { key: OptionalColumnKey; label: string; defaultVisible: boolean }[] = [
  { key: "category", label: "赛道", defaultVisible: true },
  { key: "difficulty", label: "难度", defaultVisible: true },
  { key: "mode", label: "模式", defaultVisible: true },
  { key: "status", label: "状态", defaultVisible: true },
  { key: "dispatched", label: "派发时间", defaultVisible: false },
  { key: "created", label: "创建时间", defaultVisible: false },
];
const COLUMNS_STORAGE_KEY = "ctf_challenge_list_columns";

function defaultColumnVisibility(): Record<OptionalColumnKey, boolean> {
  return {
    category: true,
    difficulty: true,
    mode: true,
    status: true,
    dispatched: false,
    created: false,
  };
}

const ALL = "all";
const NONE = "__none__";

const DIFFICULTIES = ["easy", "medium", "hard"] as const;
const DIFFICULTY_RANK: Record<string, number> = { easy: 0, medium: 1, hard: 2 };

const MODE_LABELS: Record<string, string> = { solve: "AI 解题", coach: "指导" };

const STATUS_OPTIONS: { value: TaskStatus; label: string }[] = [
  { value: "created", label: "已创建" },
  { value: "running", label: "运行中" },
  { value: "paused", label: "已暂停" },
  { value: "done", label: "已完成" },
  { value: "failed", label: "失败" },
  { value: "timeout", label: "已超时" },
];
const STATUS_RANK = new Map(STATUS_OPTIONS.map((option, index) => [option.value, index]));

export default function CtfChallengesPage() {
  const openDrawer = useAgentHubStore((s) => s.openDrawer);
  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [taskGroups, setTaskGroups] = React.useState<TaskCategory[]>([]);
  const [groupFilter, setGroupFilter] = React.useState<string>(ALL);
  const [selectedIds, setSelectedIds] = React.useState<Set<string>>(() => new Set());
  const [retroDialog, setRetroDialog] = React.useState<{ open: boolean; taskIds: string[] }>({ open: false, taskIds: [] });
  const [batchGroupTarget, setBatchGroupTarget] = React.useState<string>("");
  const [batchBusy, setBatchBusy] = React.useState(false);
  const [creatingGroup, setCreatingGroup] = React.useState(false);
  const [newGroupName, setNewGroupName] = React.useState("");
  const [tokenOverview, setTokenOverview] = React.useState<CtfTokenOverviewData | null>(null);
  const [rowBusy, setRowBusy] = React.useState<Record<string, "toggle" | "group">>({});
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");

  const [query, setQuery] = React.useState("");
  const [categoryFilter, setCategoryFilter] = React.useState(ALL);
  const [difficultyFilter, setDifficultyFilter] = React.useState(ALL);
  const [modeFilter, setModeFilter] = React.useState(ALL);
  const [statusFilter, setStatusFilter] = React.useState(ALL);
  const [quickFilter, setQuickFilter] = React.useState<"all" | "active" | "undispatched" | "done" | "issue">("all");
  const [visibleCols, setVisibleCols] = React.useState<Record<OptionalColumnKey, boolean>>(defaultColumnVisibility);

  React.useEffect(() => {
    try {
      const raw = window.localStorage.getItem(COLUMNS_STORAGE_KEY);
      if (!raw) return;
      const parsed = JSON.parse(raw) as Partial<Record<OptionalColumnKey, boolean>>;
      setVisibleCols((prev) => {
        const next = { ...prev };
        for (const col of OPTIONAL_COLUMNS) {
          if (typeof parsed[col.key] === "boolean") next[col.key] = parsed[col.key] as boolean;
        }
        return next;
      });
    } catch {
      // 忽略损坏的本地存储
    }
  }, []);

  const toggleColumn = (key: OptionalColumnKey, checked: boolean) => {
    setVisibleCols((prev) => {
      const next = { ...prev, [key]: checked };
      try {
        window.localStorage.setItem(COLUMNS_STORAGE_KEY, JSON.stringify(next));
      } catch {
        // 忽略
      }
      return next;
    });
  };

  const [sort, setSort] = useStoredSortPreference<SortField>(SORT_STORAGE_KEY, SORT_FIELDS, "created", "desc");

  const load = React.useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [res, cats, tokOverview] = await Promise.all([
        api.tasks(),
        api.taskCategories().catch(() => [] as TaskCategory[]),
        api.ctfTokenOverview().catch(() => null),
      ]);
      const nextTasks = res.tasks.filter((t) => t.mode === "solve" || t.mode === "coach");
      setTasks(nextTasks);
      setTaskGroups(cats);
      setTokenOverview(tokOverview);
      const validIds = new Set(nextTasks.map((t) => t.id));
      setSelectedIds((prev) => {
        const next = new Set<string>();
        for (const id of prev) if (validIds.has(id)) next.add(id);
        return next;
      });
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
    const onChanged = () => void load();
    window.addEventListener("ctftutor:tasks-changed", onChanged);
    return () => window.removeEventListener("ctftutor:tasks-changed", onChanged);
  }, [load]);

  const handleCreateGroup = async () => {
    const name = newGroupName.trim();
    if (!name) return;
    setBatchBusy(true);
    try {
      const created = await api.createTaskCategory(name);
      setNewGroupName("");
      setCreatingGroup(false);
      setBatchGroupTarget(String(created.id));
      toast.success(`已创建题单「${created.name}」`);
      await load();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
    } catch (e) {
      toast.error(errorText(e));
    } finally {
      setBatchBusy(false);
    }
  };

  const handleApplyBatchGroup = async () => {
    if (selectedIds.size === 0 || !batchGroupTarget) return;
    setBatchBusy(true);
    try {
      const ids = Array.from(selectedIds);
      const catId = batchGroupTarget === NONE ? undefined : Number(batchGroupTarget);
      await api.updateTasksCategory(ids, catId);
      toast.success(
        catId === undefined
          ? `已将 ${ids.length} 道题目移出题单分组`
          : `已将 ${ids.length} 道题目归入题单「${taskGroups.find((g) => g.id === catId)?.name ?? `#${catId}`}」`,
      );
      setSelectedIds(new Set());
      await load();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
    } catch (e) {
      toast.error(errorText(e));
    } finally {
      setBatchBusy(false);
    }
  };

  const handleToggleRun = React.useCallback(
    async (task: Task) => {
      const label = task.name || `#${task.id}`;
      setRowBusy((prev) => ({ ...prev, [task.id]: "toggle" }));
      try {
        if (task.status === "running") {
          await api.controlTask(task.id, "pause");
          toast.success(`已暂停任务「${label}」`);
        } else if (task.status === "paused") {
          await api.controlTask(task.id, "resume");
          toast.success(`已恢复运行「${label}」`);
        } else if (task.status === "created") {
          await api.startTask(task.id, { start_engine: true, seed_first_intent: true });
          toast.success(`已启动执行「${label}」`);
        }
        await load();
        window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      } catch (e) {
        toast.error(`操作失败：${errorText(e)}`);
      } finally {
        setRowBusy((prev) => {
          const next = { ...prev };
          delete next[task.id];
          return next;
        });
      }
    },
    [load],
  );

  const handleInlineGroupChange = React.useCallback(
    async (task: Task, categoryId?: number) => {
      const label = task.name || `#${task.id}`;
      setRowBusy((prev) => ({ ...prev, [task.id]: "group" }));
      try {
        await api.updateTasksCategory([task.id], categoryId);
        if (categoryId === undefined) {
          toast.success(`已将「${label}」移出题单分组`);
        } else {
          const gName = taskGroups.find((g) => g.id === categoryId)?.name ?? `#${categoryId}`;
          toast.success(`已将「${label}」归入题单「${gName}」`);
        }
        await load();
        window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      } catch (e) {
        toast.error(`调整分组失败：${errorText(e)}`);
      } finally {
        setRowBusy((prev) => {
          const next = { ...prev };
          delete next[task.id];
          return next;
        });
      }
    },
    [load, taskGroups],
  );

  const deleteTask = React.useCallback(
    async (id: string, options: DeleteTaskOptions) => {
      try {
        const result = await api.deleteTask(id, options);
        if (result.cleanup_warning) {
          toast.warning(`已删除题目 #${id}，但部分关联数据未清理：${result.cleanup_warning}`);
        } else {
          toast.success(`已删除题目 #${id}`);
        }
        await load();
      } catch (e) {
        toast.error(`删除失败：${errorText(e)}`);
        throw e;
      }
    },
    [load],
  );

  const categories = React.useMemo(() => {
    const seen = new Set<string>();
    for (const task of tasks) {
      if (task.challenge_category) seen.add(task.challenge_category);
    }
    return [...seen].sort((left, right) => left.localeCompare(right));
  }, [tasks]);

  const isTaskActive = React.useCallback((task: Task) => {
    if (task.status === "running") return true;
    const s = task.active_session?.status;
    return s === "open" || s === "awaiting_reply";
  }, []);

  const quickCounts = React.useMemo(() => {
    let active = 0;
    let undispatched = 0;
    let done = 0;
    let issue = 0;
    for (const t of tasks) {
      if (isTaskActive(t)) active++;
      if (!t.challenge_dispatched_at && !t.active_session) undispatched++;
      if (t.status === "done" || t.active_session?.status === "done") done++;
      if (t.status === "failed" || t.status === "timeout" || t.active_session?.status === "failed") issue++;
    }
    return { all: tasks.length, active, undispatched, done, issue };
  }, [tasks, isTaskActive]);

  const filtered = React.useMemo(() => {
    const needle = query.trim().toLowerCase();
    return tasks.filter((task) => {
      if (quickFilter === "active" && !isTaskActive(task)) return false;
      if (quickFilter === "undispatched" && (task.challenge_dispatched_at || task.active_session)) return false;
      if (quickFilter === "done" && task.status !== "done" && task.active_session?.status !== "done") return false;
      if (
        quickFilter === "issue" &&
        task.status !== "failed" &&
        task.status !== "timeout" &&
        task.active_session?.status !== "failed"
      ) {
        return false;
      }
      if (needle) {
        const haystack = [task.name, task.description, task.goal, task.challenge_connection]
          .filter(Boolean)
          .join(" ")
          .toLowerCase();
        if (!haystack.includes(needle)) return false;
      }
      if (groupFilter !== ALL) {
        if (groupFilter === NONE) {
          if (task.category_id) return false;
        } else if (String(task.category_id ?? "") !== groupFilter) {
          return false;
        }
      }
      if (categoryFilter !== ALL && (task.challenge_category || NONE) !== categoryFilter) return false;
      if (difficultyFilter !== ALL && (task.challenge_difficulty || NONE) !== difficultyFilter) return false;
      if (modeFilter !== ALL && (task.mode ?? "solve") !== modeFilter) return false;
      if (statusFilter !== ALL && task.status !== statusFilter) return false;
      return true;
    });
  }, [tasks, query, groupFilter, categoryFilter, difficultyFilter, modeFilter, statusFilter]);

  const sorted = React.useMemo(() => {
    const list = [...filtered];
    list.sort((left, right) => {
      const result = compareTasks(left, right, sort.field);
      return sort.direction === "asc" ? result : -result;
    });
    return list;
  }, [filtered, sort]);

  const toggleSort = (field: SortField) =>
    setSort((prev) =>
      prev.field === field
        ? { field, direction: prev.direction === "asc" ? "desc" : "asc" }
        : { field, direction: field === "created" || field === "dispatched" ? "desc" : "asc" },
    );

  const hasFilters =
    query.trim() !== "" ||
    groupFilter !== ALL ||
    categoryFilter !== ALL ||
    difficultyFilter !== ALL ||
    modeFilter !== ALL ||
    statusFilter !== ALL;

  const allVisibleSelected = sorted.length > 0 && sorted.every((t) => selectedIds.has(t.id));
  const toggleSelectAllVisible = (checked: boolean) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      for (const t of sorted) {
        if (checked) next.add(t.id);
        else next.delete(t.id);
      }
      return next;
    });
  };
  const toggleSelectOne = (id: string, checked: boolean) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  };

  const stats = React.useMemo(() => {
    let running = 0;
    let done = 0;
    let coach = 0;
    for (const t of tasks) {
      if (t.status === "running") running++;
      else if (t.status === "done") done++;
      if (t.mode === "coach") coach++;
    }
    return { total: tasks.length, running, done, coach };
  }, [tasks]);

  return (
    <div className="flex flex-col gap-6 p-6">
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 font-semibold text-2xl tracking-tight">
            <Flag className="size-6 text-primary" /> 题库
          </h1>
          <p className="mt-1 text-muted-foreground text-sm">
            集中管理 AI 解题与教学引导题目，支持多维筛选、批量导入与智能体派发。
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" onClick={() => openDrawer()}>
            <Bot className="size-4" /> 管理智能体
          </Button>
          <Button asChild variant="outline">
            <Link href="/ctf/evaluations">评测中心</Link>
          </Button>
          <BenchmarkLaunchDialog onLaunched={() => void load()} />
          <ImportChallengesDialog onImported={() => void load()} />
          <Button asChild>
            <Link href="/ctf/challenges/new">
              <Rocket className="size-4" /> 新建题目
            </Link>
          </Button>
          <Button
            variant="outline"
            size="icon"
            aria-label="刷新题库"
            title="刷新题库"
            onClick={() => void load()}
            disabled={loading}
          >
            {loading ? <Loader2 className="size-4 animate-spin" /> : <RefreshCw className="size-4" />}
          </Button>
        </div>
      </header>

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <div className="rounded-xl border bg-card px-4 py-3">
          <div className="text-muted-foreground text-xs">全部题目</div>
          <div className="mt-1 font-semibold text-2xl tabular-nums">{stats.total}</div>
        </div>
        <div className="rounded-xl border bg-card px-4 py-3">
          <div className="text-muted-foreground text-xs">运行中</div>
          <div className="mt-1 font-semibold text-2xl text-primary tabular-nums">{stats.running}</div>
        </div>
        <div className="rounded-xl border bg-card px-4 py-3">
          <div className="text-muted-foreground text-xs">已完成</div>
          <div className="mt-1 font-semibold text-2xl text-emerald-600 tabular-nums dark:text-emerald-400">
            {stats.done}
          </div>
        </div>
        <div className="rounded-xl border bg-card px-4 py-3">
          <div className="text-muted-foreground text-xs">教学引导模式</div>
          <div className="mt-1 font-semibold text-2xl tabular-nums">{stats.coach}</div>
        </div>
      </div>

      {/* Token 消耗与题目解题总仪表盘 */}
      <TokenOverviewCard data={tokenOverview} tasks={tasks} loading={loading} />

      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
      ) : null}

      {/* 题库与任务融合状态快筛条 */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5">
          {(
            [
              { key: "all", label: `全部 (${quickCounts.all})` },
              { key: "active", label: `运行中 (${quickCounts.active})` },
              { key: "undispatched", label: `待派发 (${quickCounts.undispatched})` },
              { key: "done", label: `已完成 (${quickCounts.done})` },
              { key: "issue", label: `异常 (${quickCounts.issue})` },
            ] as const
          ).map((pill) => (
            <Button
              key={pill.key}
              size="sm"
              variant={quickFilter === pill.key ? "default" : "outline"}
              className="h-7 text-xs"
              onClick={() => setQuickFilter(pill.key)}
            >
              {pill.label}
            </Button>
          ))}
        </div>
        <div className="flex items-center gap-1.5">
          <Button asChild size="sm" variant="outline" className="h-7 gap-1 text-xs">
            <Link href="/system/self-check">
              <Activity className="size-3.5" /> 服务自检
            </Link>
          </Button>
        </div>
      </div>

      {/* 题单分组标签栏：按题单筛选 + 快速新建题单 */}
      <div className="flex flex-wrap items-center gap-1.5">
        <span className="inline-flex items-center gap-1 text-muted-foreground text-xs">
          <Folder className="size-3.5" /> 题单分组：
        </span>
        <Button
          size="sm"
          variant={groupFilter === ALL ? "default" : "outline"}
          className="h-7 px-2.5 text-xs"
          onClick={() => setGroupFilter(ALL)}
        >
          全部题单
        </Button>
        {taskGroups.map((g) => (
          <Button
            key={g.id}
            size="sm"
            variant={groupFilter === String(g.id) ? "default" : "outline"}
            className="h-7 gap-1 px-2.5 text-xs"
            onClick={() => setGroupFilter(String(g.id))}
          >
            <Tag className="size-3" />
            {g.name}
          </Button>
        ))}
        <Button
          size="sm"
          variant={groupFilter === NONE ? "default" : "outline"}
          className="h-7 px-2.5 text-xs"
          onClick={() => setGroupFilter(NONE)}
        >
          未分组
        </Button>
        {creatingGroup ? (
          <div className="inline-flex items-center gap-1">
            <Input
              autoFocus
              value={newGroupName}
              onChange={(e) => setNewGroupName(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void handleCreateGroup();
                if (e.key === "Escape") {
                  setCreatingGroup(false);
                  setNewGroupName("");
                }
              }}
              placeholder="新题单名…"
              className="h-7 w-36 text-xs"
              disabled={batchBusy}
            />
            <Button size="sm" className="h-7 px-2 text-xs" disabled={!newGroupName.trim() || batchBusy} onClick={() => void handleCreateGroup()}>
              创建
            </Button>
            <Button
              size="icon"
              variant="ghost"
              className="size-7"
              onClick={() => {
                setCreatingGroup(false);
                setNewGroupName("");
              }}
            >
              <X className="size-3.5" />
            </Button>
          </div>
        ) : (
          <Button
            size="sm"
            variant="ghost"
            className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
            onClick={() => setCreatingGroup(true)}
          >
            <FolderPlus className="size-3.5" /> 新建题单
          </Button>
        )}
      </div>

      {/* 批量分组操作条（勾选题目后显示） */}
      {selectedIds.size > 0 ? (
        <div className="flex flex-wrap items-center gap-2 rounded-lg border border-primary/30 bg-primary/5 px-3 py-2 text-xs">
          <span className="font-medium">已选 {selectedIds.size} 道题目</span>
          <Select value={batchGroupTarget} onValueChange={setBatchGroupTarget}>
            <SelectTrigger className="h-7 w-44 bg-background text-xs">
              <SelectValue placeholder="选择目标题单分组…" />
            </SelectTrigger>
            <SelectContent>
              {taskGroups.map((g) => (
                <SelectItem key={g.id} value={String(g.id)}>
                  {g.name}
                </SelectItem>
              ))}
              <SelectItem value={NONE}>移出题单（设为未分组）</SelectItem>
            </SelectContent>
          </Select>
          <Button
            size="sm"
            className="h-7 px-2.5 text-xs"
            disabled={!batchGroupTarget || batchBusy}
            onClick={() => void handleApplyBatchGroup()}
          >
            {batchBusy ? <Loader2 className="size-3 animate-spin" /> : null}
            批量应用分组
          </Button>
          <Button
            size="sm"
            variant="outline"
            className="h-7 gap-1 px-2 text-xs"
            onClick={() => setRetroDialog({ open: true, taskIds: Array.from(selectedIds) })}
          >
            <History className="size-3.5" /> 预览复盘资格
          </Button>
          <Button
            size="sm"
            variant="ghost"
            className="h-7 px-2 text-xs"
            onClick={() => setSelectedIds(new Set())}
          >
            取消选择
          </Button>
        </div>
      ) : null}

      <div className="flex flex-wrap items-center gap-2">
        <div className="relative w-full sm:max-w-xs">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            placeholder="搜索名称 / 描述 / 靶机地址"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            className="pl-8"
          />
          {query ? (
            <button
              type="button"
              onClick={() => setQuery("")}
              aria-label="清除搜索"
              className="absolute top-1/2 right-2 -translate-y-1/2 text-muted-foreground hover:text-foreground"
            >
              <X className="size-4" />
            </button>
          ) : null}
        </div>
        <Select value={categoryFilter} onValueChange={setCategoryFilter}>
          <SelectTrigger className="w-36">
            <SelectValue placeholder="赛道" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部赛道</SelectItem>
            {categories.map((category) => (
              <SelectItem key={category} value={category}>
                {category}
              </SelectItem>
            ))}
            <SelectItem value={NONE}>未分类</SelectItem>
          </SelectContent>
        </Select>
        <Select value={difficultyFilter} onValueChange={setDifficultyFilter}>
          <SelectTrigger className="w-32">
            <SelectValue placeholder="难度" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部难度</SelectItem>
            {DIFFICULTIES.map((difficulty) => (
              <SelectItem key={difficulty} value={difficulty}>
                {statusMeta("difficulty", difficulty).label}
              </SelectItem>
            ))}
            <SelectItem value={NONE}>未设置</SelectItem>
          </SelectContent>
        </Select>
        <Select value={modeFilter} onValueChange={setModeFilter}>
          <SelectTrigger className="w-32">
            <SelectValue placeholder="模式" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部模式</SelectItem>
            <SelectItem value="solve">{MODE_LABELS.solve}</SelectItem>
            <SelectItem value="coach">{MODE_LABELS.coach}</SelectItem>
          </SelectContent>
        </Select>
        <Select value={statusFilter} onValueChange={setStatusFilter}>
          <SelectTrigger className="w-32">
            <SelectValue placeholder="状态" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部状态</SelectItem>
            {STATUS_OPTIONS.map((option) => (
              <SelectItem key={option.value} value={option.value}>
                {option.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button size="sm" variant="outline" className="h-9 gap-1.5 text-xs">
              <Columns3 className="size-3.5" />
              显示列
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="w-40">
            <DropdownMenuLabel className="text-xs">表格属性列</DropdownMenuLabel>
            <DropdownMenuSeparator />
            {OPTIONAL_COLUMNS.map((col) => (
              <DropdownMenuCheckboxItem
                key={col.key}
                checked={visibleCols[col.key]}
                onCheckedChange={(v) => toggleColumn(col.key, v === true)}
                className="text-xs"
              >
                {col.label}
              </DropdownMenuCheckboxItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
        <span className="text-muted-foreground text-xs tabular-nums">
          {filtered.length}/{tasks.length} 条
        </span>
        {hasFilters ? (
          <Button
            size="sm"
            variant="ghost"
            onClick={() => {
              setQuery("");
              setGroupFilter(ALL);
              setCategoryFilter(ALL);
              setDifficultyFilter(ALL);
              setModeFilter(ALL);
              setStatusFilter(ALL);
            }}
          >
            清除筛选
          </Button>
        ) : null}
      </div>

      <Card className="overflow-hidden py-0">
        <div className="overflow-x-auto">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-10">
                  <Checkbox
                    checked={allVisibleSelected}
                    onCheckedChange={(v) => toggleSelectAllVisible(v === true)}
                    aria-label="全选当前筛选题目"
                  />
                </TableHead>
                <SortableHead
                  field="name"
                  label="题目"
                  activeField={sort.field}
                  direction={sort.direction}
                  onSort={toggleSort}
                  className="min-w-44"
                />
                {visibleCols.category ? (
                  <SortableHead
                    field="category"
                    label="赛道"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-20"
                  />
                ) : null}
                {visibleCols.difficulty ? (
                  <SortableHead
                    field="difficulty"
                    label="难度"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-16"
                  />
                ) : null}
                {visibleCols.mode ? (
                  <SortableHead
                    field="mode"
                    label="模式"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-24"
                  />
                ) : null}
                {visibleCols.status ? (
                  <SortableHead
                    field="status"
                    label="状态"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-24"
                  />
                ) : null}
                {visibleCols.dispatched ? (
                  <SortableHead
                    field="dispatched"
                    label="派发时间"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-32"
                  />
                ) : null}
                {visibleCols.created ? (
                  <SortableHead
                    field="created"
                    label="创建时间"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-32"
                  />
                ) : null}
                <TableHead className="w-28 text-right">操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {sorted.map((task) => {
                const sess = task.active_session;
                const sessActive = sess && (sess.status === "open" || sess.status === "awaiting_reply");
                const detailHref = sessActive
                  ? `/ctf/challenges/detail?id=${encodeURIComponent(task.id)}&tab=execution&session=${sess.session_id}`
                  : `/ctf/challenges/detail?id=${encodeURIComponent(task.id)}`;
                const execHref = sess
                  ? `/ctf/challenges/detail?id=${encodeURIComponent(task.id)}&tab=execution&session=${sess.session_id}`
                  : `/ctf/challenges/detail?id=${encodeURIComponent(task.id)}&tab=execution`;
                const intelHref = `/ctf/challenges/detail?id=${encodeURIComponent(task.id)}&tab=intel`;
                return (
                <TableRow key={task.id}>
                  <TableCell className="w-10">
                    <Checkbox
                      checked={selectedIds.has(task.id)}
                      onCheckedChange={(v) => toggleSelectOne(task.id, v === true)}
                      aria-label={`选择 ${taskLabel(task)}`}
                    />
                  </TableCell>
                  <TableCell className="min-w-44">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Link className="font-medium hover:underline" href={detailHref}>
                        {taskLabel(task)}
                      </Link>
                      {task.category_name ? (
                        <Badge variant="secondary" className="h-5 gap-1 px-1.5 text-[10px] font-normal">
                          <Tag className="size-2.5" />
                          {task.category_name}
                        </Badge>
                      ) : null}
                    </div>
                    {task.challenge_connection ? (
                      <div className="font-mono text-muted-foreground text-xs">{task.challenge_connection}</div>
                    ) : null}
                  </TableCell>
                  {visibleCols.category ? (
                    <TableCell>{task.challenge_category || <span className="text-muted-foreground">—</span>}</TableCell>
                  ) : null}
                  {visibleCols.difficulty ? (
                    <TableCell>
                      {task.challenge_difficulty ? (
                        <StatusBadge domain="difficulty" value={task.challenge_difficulty} />
                      ) : (
                        <span className="text-muted-foreground">—</span>
                      )}
                    </TableCell>
                  ) : null}
                  {visibleCols.mode ? (
                    <TableCell>
                      <span className="inline-flex items-center gap-1.5">
                        <StatusBadge domain="mode" value={task.mode ?? "solve"} />
                        {task.mode === "coach" && task.challenge_hint_mode ? (
                          <span className="text-muted-foreground text-xs">{task.challenge_hint_mode}</span>
                        ) : null}
                      </span>
                    </TableCell>
                  ) : null}
                  {visibleCols.status ? (
                    <TableCell>
                      <div className="flex flex-col gap-1">
                        {sessActive ? (
                          <span className="inline-flex items-center gap-1.5 font-medium text-sky-600 text-xs dark:text-sky-400">
                            <span className="size-2 animate-pulse rounded-full bg-sky-500" />
                            {sess.connection_label || "Agent"} · {sess.status === "awaiting_reply" ? "待回复" : "运行中"}
                            {sess.turn_count > 0 ? ` (${sess.turn_count} 轮)` : ""}
                          </span>
                        ) : (
                          <StatusBadge domain="task" value={task.status} dot />
                        )}
                        {sess && !sessActive ? (
                          <span className="text-[11px] text-muted-foreground">
                            最近会话 #{sess.session_id} ({sess.status} · {sess.turn_count} 轮)
                          </span>
                        ) : null}
                      </div>
                    </TableCell>
                  ) : null}
                  {visibleCols.dispatched ? (
                    <TableCell>
                      {task.challenge_dispatched_at ? (
                        formatTime(task.challenge_dispatched_at)
                      ) : sess ? (
                        <span className="text-emerald-600 text-xs dark:text-emerald-400">已派给 Agent</span>
                      ) : (
                        <span className="text-amber-600 text-xs dark:text-amber-400">未派发</span>
                      )}
                    </TableCell>
                  ) : null}
                  {visibleCols.created ? <TableCell>{formatTime(task.created_at)}</TableCell> : null}
                  <TableCell className="text-right">
                    <div className="inline-flex items-center justify-end gap-1">
                      {/* 点击即可调整分组 */}
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <Button
                            type="button"
                            size="sm"
                            variant={task.category_name ? "secondary" : "outline"}
                            disabled={rowBusy[task.id] === "group"}
                            className="h-7 max-w-28 gap-1 px-2 text-[11px] font-normal"
                            title="点击调整题单分组"
                          >
                            {rowBusy[task.id] === "group" ? (
                              <Loader2 className="size-3 shrink-0 animate-spin" />
                            ) : (
                              <Tag className="size-3 shrink-0" />
                            )}
                            <span className="truncate">{task.category_name || "未分组"}</span>
                          </Button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end" className="w-44">
                          <DropdownMenuLabel className="text-xs">调整题单分组</DropdownMenuLabel>
                          <DropdownMenuSeparator />
                          {taskGroups.length === 0 ? (
                            <div className="px-2 py-1.5 text-muted-foreground text-xs">暂无题单，可在上方新建</div>
                          ) : (
                            taskGroups.map((g) => {
                              const active = task.category_id === g.id;
                              return (
                                <DropdownMenuItem
                                  key={g.id}
                                  disabled={active}
                                  onClick={() => void handleInlineGroupChange(task, g.id)}
                                  className="flex items-center justify-between text-xs"
                                >
                                  <span className="truncate">{g.name}</span>
                                  {active ? <Check className="size-3.5 shrink-0 text-primary" /> : null}
                                </DropdownMenuItem>
                              );
                            })
                          )}
                          <DropdownMenuSeparator />
                          <DropdownMenuItem
                            disabled={!task.category_id}
                            onClick={() => void handleInlineGroupChange(task, undefined)}
                            className="text-muted-foreground text-xs"
                          >
                            移出分组（未分组）
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>

                      {/* 运行中 -> 暂停；已暂停/已创建 -> 启动/恢复；终态 -> 进入详情 */}
                      {task.status === "running" || task.status === "paused" || task.status === "created" ? (
                        <Tooltip>
                          <TooltipTrigger asChild>
                            <Button
                              type="button"
                              size="icon"
                              variant="ghost"
                              disabled={rowBusy[task.id] === "toggle"}
                              onClick={() => void handleToggleRun(task)}
                              className={
                                task.status === "running"
                                  ? "size-7 text-amber-600 hover:bg-amber-500/10 hover:text-amber-700 dark:text-amber-400"
                                  : "size-7 text-emerald-600 hover:bg-emerald-500/10 hover:text-emerald-700 dark:text-emerald-400"
                              }
                              aria-label={
                                task.status === "running"
                                  ? "暂停任务"
                                  : task.status === "paused"
                                    ? "继续运行"
                                    : "启动执行"
                              }
                            >
                              {rowBusy[task.id] === "toggle" ? (
                                <Loader2 className="size-3.5 animate-spin" />
                              ) : task.status === "running" ? (
                                <Pause className="size-3.5" />
                              ) : (
                                <Play className="size-3.5" />
                              )}
                            </Button>
                          </TooltipTrigger>
                          <TooltipContent>
                            {task.status === "running"
                              ? "暂停任务"
                              : task.status === "paused"
                                ? "继续运行"
                                : "启动执行"}
                          </TooltipContent>
                        </Tooltip>
                      ) : (
                        <Tooltip>
                          <TooltipTrigger asChild>
                            <Button asChild size="icon" variant="ghost" className="size-7" aria-label="进入执行详情">
                              <Link href={execHref}>
                                <Play className="size-3.5" />
                              </Link>
                            </Button>
                          </TooltipTrigger>
                          <TooltipContent>进入执行详情</TooltipContent>
                        </Tooltip>
                      )}
                      <Tooltip>
                        <TooltipTrigger asChild>
                          <Button
                            type="button"
                            size="icon"
                            variant="ghost"
                            className="size-7"
                            aria-label="复盘"
                            onClick={() => setRetroDialog({ open: true, taskIds: [task.id] })}
                          >
                            <History className="size-3.5" />
                          </Button>
                        </TooltipTrigger>
                        <TooltipContent>复盘</TooltipContent>
                      </Tooltip>
                      {task.mode === "solve" ? (
                        <Tooltip>
                          <TooltipTrigger asChild>
                            <Button asChild size="icon" variant="ghost" className="size-7" aria-label="情报">
                              <Link href={intelHref}>
                                <GitBranch className="size-3.5" />
                              </Link>
                            </Button>
                          </TooltipTrigger>
                          <TooltipContent>情报</TooltipContent>
                        </Tooltip>
                      ) : null}
                      <DeleteTaskDialog task={task} onDelete={deleteTask} />
                    </div>
                  </TableCell>
                </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </div>
        {loading && tasks.length === 0 ? (
          <div className="py-10 text-center text-muted-foreground text-sm">加载中…</div>
        ) : null}
        {!loading && tasks.length === 0 ? (
          <div className="py-8">
            <Empty className="border-none">
              <EmptyHeader>
                <EmptyTitle>还没有 CTF 题目</EmptyTitle>
                <EmptyDescription>点右上角「新建题目」或「批量导入」开始。</EmptyDescription>
              </EmptyHeader>
            </Empty>
          </div>
        ) : null}
        {!loading && tasks.length > 0 && sorted.length === 0 ? (
          <div className="py-8">
            <Empty className="border-none">
              <EmptyHeader>
                <EmptyTitle>没有符合筛选条件的题目</EmptyTitle>
                <EmptyDescription>调整搜索词或清除筛选后重试。</EmptyDescription>
              </EmptyHeader>
            </Empty>
          </div>
        ) : null}
      </Card>

      <RuntimeRetroBatchDialog
        open={retroDialog.open}
        taskIds={retroDialog.taskIds}
        onOpenChange={(open) => setRetroDialog((prev) => ({ ...prev, open }))}
      />
    </div>
  );
}

function taskLabel(task: Task): string {
  if (task.name) return task.name;
  if (task.description) return task.description;
  return `题目 #${task.id}`;
}

function compareTasks(left: Task, right: Task, field: SortField): number {
  let result = 0;
  switch (field) {
    case "name":
      result = taskLabel(left).localeCompare(taskLabel(right), "zh-CN");
      break;
    case "category":
      result = (left.challenge_category ?? NONE).localeCompare(right.challenge_category ?? NONE, "zh-CN");
      break;
    case "difficulty":
      result = difficultyRank(left.challenge_difficulty) - difficultyRank(right.challenge_difficulty);
      break;
    case "mode":
      result = (left.mode ?? "").localeCompare(right.mode ?? "");
      break;
    case "status":
      result = (STATUS_RANK.get(left.status) ?? 99) - (STATUS_RANK.get(right.status) ?? 99);
      break;
    case "dispatched":
      result = timestamp(left.challenge_dispatched_at) - timestamp(right.challenge_dispatched_at);
      break;
    case "created":
      result = (left.created_unix ?? timestamp(left.created_at)) - (right.created_unix ?? timestamp(right.created_at));
      break;
  }
  if (result !== 0) return result;
  return Number(left.id) - Number(right.id);
}

function difficultyRank(value?: string): number {
  if (!value) return 99;
  return DIFFICULTY_RANK[value] ?? 98;
}

function timestamp(raw?: string | null): number {
  if (!raw) return 0;
  const time = new Date(raw).getTime();
  return Number.isNaN(time) ? 0 : time;
}

function formatTime(raw: string): string {
  const time = new Date(raw);
  if (Number.isNaN(time.getTime())) return raw;
  return time.toLocaleString("zh-CN", { dateStyle: "short", timeStyle: "short" });
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
