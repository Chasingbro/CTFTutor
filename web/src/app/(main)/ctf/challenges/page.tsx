"use client";

import * as React from "react";

import Link from "next/link";

import { Bot, Flag, Loader2, RefreshCw, Rocket, Search, X } from "lucide-react";
import { toast } from "sonner";

import { DeleteTaskDialog } from "@/components/delete-task-dialog";
import { StatusBadge } from "@/components/status-badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { SortableHead } from "@/components/ui/sortable-head";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import { useStoredSortPreference } from "@/lib/sort-preference";
import { statusMeta } from "@/lib/status";
import type { DeleteTaskOptions, Task, TaskStatus } from "@/lib/types";
import { useAgentHubStore } from "@/stores/agent-hub/agent-hub-store";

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
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");

  const [query, setQuery] = React.useState("");
  const [categoryFilter, setCategoryFilter] = React.useState(ALL);
  const [difficultyFilter, setDifficultyFilter] = React.useState(ALL);
  const [modeFilter, setModeFilter] = React.useState(ALL);
  const [statusFilter, setStatusFilter] = React.useState(ALL);

  const [sort, setSort] = useStoredSortPreference<SortField>(SORT_STORAGE_KEY, SORT_FIELDS, "created", "desc");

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

  const filtered = React.useMemo(() => {
    const needle = query.trim().toLowerCase();
    return tasks.filter((task) => {
      if (needle) {
        const haystack = [task.name, task.description, task.goal, task.challenge_connection]
          .filter(Boolean)
          .join(" ")
          .toLowerCase();
        if (!haystack.includes(needle)) return false;
      }
      if (categoryFilter !== ALL && (task.challenge_category || NONE) !== categoryFilter) return false;
      if (difficultyFilter !== ALL && (task.challenge_difficulty || NONE) !== difficultyFilter) return false;
      if (modeFilter !== ALL && (task.mode ?? "solve") !== modeFilter) return false;
      if (statusFilter !== ALL && task.status !== statusFilter) return false;
      return true;
    });
  }, [tasks, query, categoryFilter, difficultyFilter, modeFilter, statusFilter]);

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
    categoryFilter !== ALL ||
    difficultyFilter !== ALL ||
    modeFilter !== ALL ||
    statusFilter !== ALL;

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

      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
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
        <span className="text-muted-foreground text-xs tabular-nums">
          {filtered.length}/{tasks.length} 条
        </span>
        {hasFilters ? (
          <Button
            size="sm"
            variant="ghost"
            onClick={() => {
              setQuery("");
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
                <SortableHead
                  field="name"
                  label="题目"
                  activeField={sort.field}
                  direction={sort.direction}
                  onSort={toggleSort}
                  className="min-w-64"
                />
                <SortableHead
                  field="category"
                  label="赛道"
                  activeField={sort.field}
                  direction={sort.direction}
                  onSort={toggleSort}
                  className="w-24"
                />
                <SortableHead
                  field="difficulty"
                  label="难度"
                  activeField={sort.field}
                  direction={sort.direction}
                  onSort={toggleSort}
                  className="w-20"
                />
                <SortableHead
                  field="mode"
                  label="模式"
                  activeField={sort.field}
                  direction={sort.direction}
                  onSort={toggleSort}
                  className="w-28"
                />
                <SortableHead
                  field="status"
                  label="状态"
                  activeField={sort.field}
                  direction={sort.direction}
                  onSort={toggleSort}
                  className="w-28"
                />
                <SortableHead
                  field="dispatched"
                  label="派发时间"
                  activeField={sort.field}
                  direction={sort.direction}
                  onSort={toggleSort}
                  className="w-36"
                />
                <SortableHead
                  field="created"
                  label="创建时间"
                  activeField={sort.field}
                  direction={sort.direction}
                  onSort={toggleSort}
                  className="w-36"
                />
                <TableHead className="w-16 text-right">操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {loading && tasks.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={8} className="py-10 text-center text-muted-foreground text-sm">
                    加载中…
                  </TableCell>
                </TableRow>
              ) : null}
              {!loading && tasks.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={8} className="py-8">
                    <Empty className="border-none">
                      <EmptyHeader>
                        <EmptyTitle>还没有 CTF 题目</EmptyTitle>
                        <EmptyDescription>点右上角「新建题目」或「批量导入」开始。</EmptyDescription>
                      </EmptyHeader>
                    </Empty>
                  </TableCell>
                </TableRow>
              ) : null}
              {!loading && tasks.length > 0 && sorted.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={8} className="py-8">
                    <Empty className="border-none">
                      <EmptyHeader>
                        <EmptyTitle>没有符合筛选条件的题目</EmptyTitle>
                        <EmptyDescription>调整搜索词或清除筛选后重试。</EmptyDescription>
                      </EmptyHeader>
                    </Empty>
                  </TableCell>
                </TableRow>
              ) : null}
              {sorted.map((task) => (
                <TableRow key={task.id}>
                  <TableCell className="min-w-64">
                    <Link
                      className="font-medium hover:underline"
                      href={`/ctf/challenges/detail?id=${encodeURIComponent(task.id)}`}
                    >
                      {taskLabel(task)}
                    </Link>
                    {task.challenge_connection ? (
                      <div className="font-mono text-muted-foreground text-xs">{task.challenge_connection}</div>
                    ) : null}
                  </TableCell>
                  <TableCell>{task.challenge_category || <span className="text-muted-foreground">—</span>}</TableCell>
                  <TableCell>
                    {task.challenge_difficulty ? (
                      <StatusBadge domain="difficulty" value={task.challenge_difficulty} />
                    ) : (
                      <span className="text-muted-foreground">—</span>
                    )}
                  </TableCell>
                  <TableCell>
                    <span className="inline-flex items-center gap-1.5">
                      <StatusBadge domain="mode" value={task.mode ?? "solve"} />
                      {task.mode === "coach" && task.challenge_hint_mode ? (
                        <span className="text-muted-foreground text-xs">{task.challenge_hint_mode}</span>
                      ) : null}
                    </span>
                  </TableCell>
                  <TableCell>
                    <StatusBadge domain="task" value={task.status} dot />
                  </TableCell>
                  <TableCell>
                    {task.challenge_dispatched_at ? (
                      formatTime(task.challenge_dispatched_at)
                    ) : (
                      <span className="text-amber-600 dark:text-amber-400 text-xs">未派发</span>
                    )}
                  </TableCell>
                  <TableCell>{formatTime(task.created_at)}</TableCell>
                  <TableCell className="text-right">
                    <DeleteTaskDialog task={task} onDelete={deleteTask} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      </Card>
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
