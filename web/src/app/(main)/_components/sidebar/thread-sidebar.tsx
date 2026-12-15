"use client";

import * as React from "react";

import {
  Archive,
  ArchiveRestore,
  BookOpen,
  ChevronRight,
  Folder,
  FolderKanban,
  FolderPlus,
  ListChecks,
  Loader2,
  Plus,
  Search,
  Sparkles,
  Trash2,
  X,
} from "lucide-react";
import Link from "next/link";
import { usePathname, useRouter, useSearchParams } from "next/navigation";

import { emptyDeleteOptions } from "@/components/delete-task-dialog";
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
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { api } from "@/lib/api";
import type { Task, TaskArchive, TaskCategory } from "@/lib/types";
import { cn } from "@/lib/utils";

function statusDotClass(status: string): string {
  switch (status) {
    case "running":
      return "bg-sky-500 animate-pulse";
    case "done":
      return "bg-emerald-500";
    case "failed":
    case "timeout":
      return "bg-destructive";
    case "paused":
      return "bg-amber-500";
    default:
      return "bg-muted-foreground/45";
  }
}

function statusLabel(status: string): string {
  switch (status) {
    case "running":
      return "运行中";
    case "done":
      return "已完成";
    case "failed":
      return "失败";
    case "timeout":
      return "超时";
    case "paused":
      return "已暂停";
    case "stopped":
      return "已停止";
    default:
      return "待启动";
  }
}

type SingleDeleteTarget =
  | { kind: "task"; id: string; label: string }
  | { kind: "archive"; id: number; label: string };

function ThreadSidebarInner() {
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const router = useRouter();

  const normalizedPath = pathname.replace(/\/+$/, "");
  const activeTaskId =
    normalizedPath === "/ctf/challenges/detail" || normalizedPath === "/function/tasks/detail"
      ? (searchParams.get("id") ?? "")
      : "";

  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [categories, setCategories] = React.useState<TaskCategory[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [searchOpen, setSearchOpen] = React.useState(false);
  const [query, setQuery] = React.useState("");
  const [busyId, setBusyId] = React.useState<string>("");

  // 折叠的分组 key（"cat:<id>" / "ungrouped" / "archived"），默认已归档折叠，其余展开
  const [collapsedGroups, setCollapsedGroups] = React.useState<Record<string, boolean>>({
    archived: true,
  });

  // 行内新建题单
  const [creatingGroup, setCreatingGroup] = React.useState(false);
  const [newGroupName, setNewGroupName] = React.useState("");
  const [savingGroup, setSavingGroup] = React.useState(false);

  // 单条删除二次确认弹框目标（活跃题目 & 已归档通用）
  const [deleteTarget, setDeleteTarget] = React.useState<SingleDeleteTarget | null>(null);
  const [deletingSingle, setDeletingSingle] = React.useState(false);

  // 按分组开启批量模式（同一时间最多一个分组处于批量勾选态）
  const [batchGroupKey, setBatchGroupKey] = React.useState<string | null>(null);
  const [selectedIds, setSelectedIds] = React.useState<Set<string>>(() => new Set());
  const [batchBusy, setBatchBusy] = React.useState(false);

  // 已归档数据
  const [archives, setArchives] = React.useState<TaskArchive[]>([]);
  const [archiveTotal, setArchiveTotal] = React.useState<number | null>(null);
  const [archiveLoading, setArchiveLoading] = React.useState(false);

  const loadTasks = React.useCallback(async () => {
    try {
      const [res, cats] = await Promise.all([
        api.tasks(),
        api.taskCategories().catch(() => [] as TaskCategory[]),
      ]);
      setTasks(res.tasks);
      setCategories(cats);
    } catch {
      // 忽略瞬时刷新错误
    } finally {
      setLoading(false);
    }
  }, []);

  const loadArchives = React.useCallback(async () => {
    setArchiveLoading(true);
    try {
      const page = await api.taskArchives({ page: 1, size: 50 });
      setArchives(page.items);
      setArchiveTotal(page.total);
    } catch {
      // 忽略瞬时刷新错误
    } finally {
      setArchiveLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void loadTasks();
    void loadArchives();
    const timer = window.setInterval(() => {
      void loadTasks();
    }, 15_000);
    const onRefresh = () => {
      void loadTasks();
      void loadArchives();
    };
    window.addEventListener("focus", onRefresh);
    window.addEventListener("ctftutor:tasks-changed", onRefresh);
    return () => {
      window.clearInterval(timer);
      window.removeEventListener("focus", onRefresh);
      window.removeEventListener("ctftutor:tasks-changed", onRefresh);
    };
  }, [loadTasks, loadArchives]);

  const filteredTasks = React.useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return tasks;
    return tasks.filter(
      (t) =>
        (t.name || "").toLowerCase().includes(q) ||
        (t.description || "").toLowerCase().includes(q) ||
        (t.category_name || "").toLowerCase().includes(q) ||
        String(t.id).toLowerCase().includes(q),
    );
  }, [tasks, query]);

  const filteredArchives = React.useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return archives;
    return archives.filter(
      (a) =>
        (a.task_name || "").toLowerCase().includes(q) ||
        (a.task_description || "").toLowerCase().includes(q) ||
        String(a.id).includes(q),
    );
  }, [archives, query]);

  // 活跃任务分组：各自定义题单 + 未分组（均统一为可折叠分组长条）
  const activeSections = React.useMemo(() => {
    const byCatId = new Map<number, Task[]>();
    const ungrouped: Task[] = [];
    for (const t of filteredTasks) {
      if (t.category_id) {
        const list = byCatId.get(t.category_id) ?? [];
        list.push(t);
        byCatId.set(t.category_id, list);
      } else {
        ungrouped.push(t);
      }
    }
    const sections: { key: string; label: string; tasks: Task[]; categoryId?: number; isUngrouped?: boolean }[] = [];
    const seenIds = new Set<number>();
    for (const cat of categories) {
      seenIds.add(cat.id);
      const list = byCatId.get(cat.id) ?? [];
      if (query.trim() && list.length === 0) continue;
      sections.push({ key: `cat:${cat.id}`, label: cat.name, tasks: list, categoryId: cat.id });
    }
    for (const [cid, list] of byCatId.entries()) {
      if (seenIds.has(cid)) continue;
      sections.push({
        key: `cat:${cid}`,
        label: list[0]?.category_name || `题单 #${cid}`,
        tasks: list,
        categoryId: cid,
      });
    }
    sections.push({ key: "ungrouped", label: "未分组", tasks: ungrouped, isUngrouped: true });
    return sections;
  }, [filteredTasks, categories, query]);

  const toggleGroup = (key: string) => {
    setCollapsedGroups((prev) => {
      const nextCollapsed = !prev[key];
      if (!nextCollapsed && key === "archived") {
        void loadArchives();
      }
      return { ...prev, [key]: nextCollapsed };
    });
  };

  const toggleBatchForGroup = (key: string) => {
    if (batchGroupKey === key) {
      setBatchGroupKey(null);
      setSelectedIds(new Set());
      return;
    }
    // 开启批量时确保该分组处于展开状态
    setCollapsedGroups((prev) => ({ ...prev, [key]: false }));
    if (key === "archived") void loadArchives();
    setBatchGroupKey(key);
    setSelectedIds(new Set());
  };

  const handleCreateGroup = async () => {
    const name = newGroupName.trim();
    if (!name || savingGroup) return;
    setSavingGroup(true);
    try {
      await api.createTaskCategory(name);
      setNewGroupName("");
      setCreatingGroup(false);
      await loadTasks();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
    } catch {
      // 忽略
    } finally {
      setSavingGroup(false);
    }
  };

  const handleArchiveSingle = async (e: React.MouseEvent, task: Task) => {
    e.preventDefault();
    e.stopPropagation();
    setBusyId(`archive:${task.id}`);
    try {
      await api.archiveTask(task.id);
      setTasks((prev) => prev.filter((item) => item.id !== task.id));
      void loadArchives();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      if (activeTaskId === String(task.id)) {
        router.push("/ctf/challenges");
      }
    } catch {
      // 忽略
    } finally {
      setBusyId("");
    }
  };

  const handleRestoreSingle = async (e: React.MouseEvent, item: TaskArchive) => {
    e.preventDefault();
    e.stopPropagation();
    setBusyId(`restore:${item.id}`);
    try {
      await api.restoreTaskArchive(item.id);
      await Promise.all([loadTasks(), loadArchives()]);
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
    } catch {
      // 忽略
    } finally {
      setBusyId("");
    }
  };

  const handleConfirmSingleDelete = async () => {
    if (!deleteTarget || deletingSingle) return;
    const target = deleteTarget;
    setDeletingSingle(true);
    try {
      if (target.kind === "task") {
        await api.deleteTask(target.id, emptyDeleteOptions());
        setTasks((prev) => prev.filter((item) => String(item.id) !== target.id));
        if (activeTaskId === target.id) router.push("/ctf/challenges");
      } else {
        await api.deleteTaskArchive(target.id);
        setArchives((prev) => prev.filter((item) => item.id !== target.id));
        setArchiveTotal((prev) => (prev !== null && prev > 0 ? prev - 1 : prev));
      }
      setDeleteTarget(null);
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
    } catch {
      // 忽略
    } finally {
      setDeletingSingle(false);
    }
  };

  const toggleSelectId = (id: string, checked: boolean) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  };

  const toggleSelectAllInList = (ids: string[], checked: boolean) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      for (const id of ids) {
        if (checked) next.add(id);
        else next.delete(id);
      }
      return next;
    });
  };

  const handleBatchArchiveTasks = async () => {
    if (selectedIds.size === 0 || batchBusy) return;
    setBatchBusy(true);
    try {
      const ids = Array.from(selectedIds);
      await api.archiveTasks(ids);
      setTasks((prev) => prev.filter((t) => !selectedIds.has(String(t.id))));
      setSelectedIds(new Set());
      setBatchGroupKey(null);
      void loadArchives();
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      if (activeTaskId && ids.includes(activeTaskId)) router.push("/ctf/challenges");
    } catch {
      // 忽略
    } finally {
      setBatchBusy(false);
    }
  };

  const handleBatchDeleteTasks = async () => {
    if (selectedIds.size === 0 || batchBusy) return;
    setBatchBusy(true);
    try {
      const ids = Array.from(selectedIds);
      await Promise.allSettled(ids.map((id) => api.deleteTask(id, emptyDeleteOptions())));
      setTasks((prev) => prev.filter((t) => !selectedIds.has(String(t.id))));
      setSelectedIds(new Set());
      setBatchGroupKey(null);
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      if (activeTaskId && ids.includes(activeTaskId)) router.push("/ctf/challenges");
    } catch {
      // 忽略
    } finally {
      setBatchBusy(false);
    }
  };

  const handleBatchRestoreArchives = async () => {
    if (selectedIds.size === 0 || batchBusy) return;
    setBatchBusy(true);
    try {
      const ids = Array.from(selectedIds).map(Number).filter(Number.isFinite);
      await api.restoreTaskArchives(ids);
      setSelectedIds(new Set());
      setBatchGroupKey(null);
      await Promise.all([loadTasks(), loadArchives()]);
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
    } catch {
      // 忽略
    } finally {
      setBatchBusy(false);
    }
  };

  const handleBatchDeleteArchives = async () => {
    if (selectedIds.size === 0 || batchBusy) return;
    setBatchBusy(true);
    try {
      const ids = Array.from(selectedIds).map(Number).filter(Number.isFinite);
      await api.deleteTaskArchives(ids);
      setArchives((prev) => prev.filter((a) => !selectedIds.has(String(a.id))));
      setArchiveTotal((prev) => (prev !== null ? Math.max(0, prev - ids.length) : prev));
      setSelectedIds(new Set());
      setBatchGroupKey(null);
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
    } catch {
      // 忽略
    } finally {
      setBatchBusy(false);
    }
  };

  const renderTaskRow = (task: Task, inBatch: boolean) => {
    const idStr = String(task.id);
    const isActive = activeTaskId === idStr;
    const title = task.name?.trim() || task.description?.trim() || `题目 #${task.id}`;
    const archiving = busyId === `archive:${task.id}`;
    const checked = selectedIds.has(idStr);

    return (
      <div
        key={task.id}
        className={cn(
          "group/thread relative flex items-center gap-1.5 rounded-md px-2 py-1.5 text-xs transition-colors",
          isActive
            ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground"
            : "text-sidebar-foreground/85 hover:bg-sidebar-accent/60 hover:text-sidebar-accent-foreground",
        )}
      >
        {inBatch ? (
          <Checkbox
            checked={checked}
            onCheckedChange={(v) => toggleSelectId(idStr, v === true)}
            aria-label={`选择 ${title}`}
            className="size-3.5 shrink-0"
          />
        ) : null}

        <Link
          prefetch={false}
          href={`/ctf/challenges/detail?id=${encodeURIComponent(idStr)}`}
          className="flex min-w-0 flex-1 items-center gap-2"
          title={`${title}（${statusLabel(task.status)}）`}
          onClick={(e) => {
            if (inBatch) {
              e.preventDefault();
              toggleSelectId(idStr, !checked);
            }
          }}
        >
          <span className={cn("size-1.5 shrink-0 rounded-full", statusDotClass(task.status))} />
          <span className="truncate">{title}</span>
        </Link>

        {!inBatch ? (
          <div
            className={cn(
              "flex shrink-0 items-center gap-0.5 opacity-0 transition-opacity group-hover/thread:opacity-100 focus-within:opacity-100",
              archiving && "opacity-100",
            )}
          >
            <button
              type="button"
              disabled={archiving}
              onClick={(e) => void handleArchiveSingle(e, task)}
              title="归档此题目"
              aria-label={`归档 ${title}`}
              className="rounded p-0.5 text-muted-foreground hover:bg-background/80 hover:text-foreground"
            >
              {archiving ? <Loader2 className="size-3 animate-spin" /> : <Archive className="size-3" />}
            </button>
            <button
              type="button"
              onClick={(e) => {
                e.preventDefault();
                e.stopPropagation();
                setDeleteTarget({ kind: "task", id: idStr, label: title });
              }}
              title="删除此题目"
              aria-label={`删除 ${title}`}
              className="rounded p-0.5 text-muted-foreground hover:bg-destructive/15 hover:text-destructive"
            >
              <Trash2 className="size-3" />
            </button>
          </div>
        ) : null}
      </div>
    );
  };

  const archivedCollapsed = Boolean(collapsedGroups.archived);
  const archiveBatchActive = batchGroupKey === "archived";
  const archiveIds = filteredArchives.map((a) => String(a.id));
  const allArchivesSelected = archiveIds.length > 0 && archiveIds.every((id) => selectedIds.has(id));

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2 px-2 py-2">
      {/* 顶部工具行：点击搜索图标展开长框；右侧为建题助手、全部题库、新建题单、新建题目纯图标 */}
      <div className="flex items-center gap-1">
        {searchOpen || query ? (
          <div className="relative min-w-0 flex-1">
            <Search className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground/70" />
            <Input
              autoFocus
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              onBlur={() => {
                if (!query.trim()) setSearchOpen(false);
              }}
              onKeyDown={(e) => {
                if (e.key === "Escape") {
                  setQuery("");
                  setSearchOpen(false);
                }
              }}
              placeholder="筛选题目或题单…"
              className="h-7 rounded-md border-border bg-background pr-6 pl-7 text-xs shadow-none"
            />
            <button
              type="button"
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => {
                setQuery("");
                setSearchOpen(false);
              }}
              aria-label="收起搜索"
              className="absolute top-1/2 right-1.5 -translate-y-1/2 text-muted-foreground hover:text-foreground"
            >
              <X className="size-3" />
            </button>
          </div>
        ) : (
          <div className="flex flex-1 flex-col gap-1.5">
            <div className="flex items-center justify-between gap-1">
            <div className="flex items-center gap-0.5">
              <Button
                type="button"
                size="icon"
                variant="ghost"
                className="size-7 rounded-md text-muted-foreground hover:text-foreground"
                onClick={() => setSearchOpen(true)}
                title="搜索题目或题单"
                aria-label="搜索题目或题单"
              >
                <Search className="size-3.5" />
              </Button>
              <Button
                asChild
                size="icon"
                variant={normalizedPath === "/ctf/assistant" ? "secondary" : "ghost"}
                className="size-7 rounded-md text-muted-foreground hover:text-foreground"
                title="建题助手"
                aria-label="建题助手"
              >
                <Link prefetch={false} href="/ctf/assistant">
                  <Sparkles className="size-3.5" />
                </Link>
              </Button>
            </div>
            <div className="flex items-center gap-0.5">
              <Button
                type="button"
                size="icon"
                variant={creatingGroup ? "secondary" : "ghost"}
                className="size-7 rounded-md text-muted-foreground hover:text-foreground"
                onClick={() => setCreatingGroup((v) => !v)}
                title="新建题单分组"
                aria-label="新建题单分组"
              >
                <FolderPlus className="size-3.5" />
              </Button>
            </div>
          </div>
          <Button
            asChild
            size="sm"
            variant={normalizedPath === "/ctf/challenges" ? "default" : "outline"}
            className="h-8 w-full justify-start gap-2 rounded-lg px-2.5 text-xs font-medium shadow-xs"
            title="全部题库与批量分组"
            aria-label="全部题库与批量分组"
          >
            <Link prefetch={false} href="/ctf/challenges">
              <FolderKanban className="size-3.5 shrink-0" />
              <span>全部题库与批量分组</span>
            </Link>
          </Button>
          <Button
            asChild
            size="sm"
            variant={normalizedPath === "/ctf/history" ? "default" : "outline"}
            className="h-8 w-full justify-start gap-2 rounded-lg px-2.5 text-xs font-medium shadow-xs"
          >
            <Link prefetch={false} href="/ctf/history">
              <BookOpen className="size-3.5 shrink-0" />
              <span>题目档案</span>
            </Link>
          </Button>
          </div>
        )}
      </div>

      {/* 行内新建题单输入框 */}
      {creatingGroup ? (
        <div className="flex items-center gap-1 px-1">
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
            placeholder="输入题单名称…"
            className="h-7 flex-1 text-xs"
            disabled={savingGroup}
          />
          <Button
            type="button"
            size="sm"
            className="h-7 px-2 text-xs"
            disabled={!newGroupName.trim() || savingGroup}
            onClick={() => void handleCreateGroup()}
          >
            {savingGroup ? <Loader2 className="size-3 animate-spin" /> : "创建"}
          </Button>
          <Button
            type="button"
            size="icon"
            variant="ghost"
            className="size-7 shrink-0"
            onClick={() => {
              setCreatingGroup(false);
              setNewGroupName("");
            }}
            aria-label="取消新建题单"
          >
            <X className="size-3.5" />
          </Button>
        </div>
      ) : null}

      {/* 分组队列区域：各题单分组、未分组、已归档 —— 同等对象与交互 */}
      <div className="min-h-0 flex-1 space-y-1.5 overflow-y-auto pr-0.5">
        {loading && tasks.length === 0 ? (
          <div className="flex items-center gap-2 px-2 py-3 text-muted-foreground text-xs">
            <Loader2 className="size-3.5 animate-spin" />
            加载队列中…
          </div>
        ) : (
          <>
            {activeSections.map((section) => {
              const collapsed = Boolean(collapsedGroups[section.key]);
              const inBatch = batchGroupKey === section.key;
              const sectionIds = section.tasks.map((t) => String(t.id));
              const allSelected = sectionIds.length > 0 && sectionIds.every((id) => selectedIds.has(id));

              return (
                <div key={section.key} className="space-y-0.5">
                  <div className="group/section flex items-center gap-0.5 rounded-md pr-0.5 transition-colors hover:bg-sidebar-accent/50">
                    <button
                      type="button"
                      onClick={() => toggleGroup(section.key)}
                      className="flex min-w-0 flex-1 items-center gap-1.5 px-1.5 py-1 text-[11px] font-medium text-muted-foreground hover:text-foreground"
                    >
                      <ChevronRight
                        className={cn("size-3 shrink-0 transition-transform", !collapsed && "rotate-90")}
                      />
                      <Folder className="size-3 shrink-0 opacity-75" />
                      <span className="truncate">{section.label}</span>
                      <span className="ml-auto tabular-nums text-[10px] opacity-75">{section.tasks.length}</span>
                    </button>
                    <Button
                      asChild
                      size="icon"
                      variant="ghost"
                      className="size-6 shrink-0 rounded-md text-muted-foreground opacity-0 transition-opacity hover:text-foreground group-hover/section:opacity-100 focus-visible:opacity-100"
                      title={`在「${section.label}」下新建题目`}
                      aria-label={`在 ${section.label} 下新建题目`}
                    >
                      <Link
                        prefetch={false}
                        href={
                          section.categoryId
                            ? `/ctf/challenges/new?category=${encodeURIComponent(String(section.categoryId))}`
                            : "/ctf/challenges/new"
                        }
                      >
                        <Plus className="size-3.5" />
                      </Link>
                    </Button>
                    <Button
                      type="button"
                      size="icon"
                      variant={inBatch ? "secondary" : "ghost"}
                      className="size-6 shrink-0 rounded-md text-muted-foreground hover:text-foreground"
                      onClick={() => toggleBatchForGroup(section.key)}
                      title={inBatch ? "退出批量操作" : `批量操作「${section.label}」`}
                      aria-label={inBatch ? "退出批量操作" : `批量操作 ${section.label}`}
                    >
                      <ListChecks className="size-3.5" />
                    </Button>
                  </div>

                  {inBatch && !collapsed ? (
                    <div className="flex items-center justify-between gap-1 rounded-md border bg-sidebar-accent/40 px-2 py-1 text-[11px]">
                      <label className="flex cursor-pointer items-center gap-1.5 text-muted-foreground">
                        <Checkbox
                          checked={allSelected}
                          onCheckedChange={(v) => toggleSelectAllInList(sectionIds, v === true)}
                          className="size-3.5"
                        />
                        <span className="tabular-nums">已选 {selectedIds.size}</span>
                      </label>
                      <div className="flex items-center gap-1">
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          className="h-6 px-1.5 text-[11px]"
                          disabled={selectedIds.size === 0 || batchBusy}
                          onClick={() => void handleBatchArchiveTasks()}
                          title="批量归档所选题目"
                        >
                          {batchBusy ? <Loader2 className="size-3 animate-spin" /> : "归档"}
                        </Button>
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          className="h-6 px-1.5 text-[11px] text-destructive hover:bg-destructive/15 hover:text-destructive"
                          disabled={selectedIds.size === 0 || batchBusy}
                          onClick={() => void handleBatchDeleteTasks()}
                          title="批量删除所选题目（直接执行，无需确认）"
                        >
                          删除
                        </Button>
                      </div>
                    </div>
                  ) : null}

                  {!collapsed ? (
                    <div className="space-y-0.5 pl-2">
                      {section.tasks.length === 0 ? (
                        <div className="px-2 py-1 text-[11px] text-muted-foreground/70">暂无题目</div>
                      ) : (
                        section.tasks.map((t) => renderTaskRow(t, inBatch))
                      )}
                    </div>
                  ) : null}
                </div>
              );
            })}

            {/* 已归档：与「未分组」完全同等对象与功能（点击长条展开/收起 + 单条恢复/删除二次确认 + 批量恢复/删除无需确认） */}
            <div className="space-y-0.5 pt-1">
              <div className="flex items-center gap-0.5 rounded-md pr-0.5 transition-colors hover:bg-sidebar-accent/50">
                <button
                  type="button"
                  onClick={() => toggleGroup("archived")}
                  className="flex min-w-0 flex-1 items-center gap-1.5 px-1.5 py-1 text-[11px] font-medium text-muted-foreground hover:text-foreground"
                >
                  <ChevronRight
                    className={cn("size-3 shrink-0 transition-transform", !archivedCollapsed && "rotate-90")}
                  />
                  <Archive className="size-3 shrink-0 opacity-75" />
                  <span className="truncate">已归档</span>
                  <span className="ml-auto tabular-nums text-[10px] opacity-75">
                    {query.trim() ? filteredArchives.length : (archiveTotal ?? archives.length)}
                  </span>
                </button>
                <Button
                  type="button"
                  size="icon"
                  variant={archiveBatchActive ? "secondary" : "ghost"}
                  className="size-6 shrink-0 rounded-md text-muted-foreground hover:text-foreground"
                  onClick={() => toggleBatchForGroup("archived")}
                  title={archiveBatchActive ? "退出批量操作" : "批量操作「已归档」"}
                  aria-label={archiveBatchActive ? "退出批量操作" : "批量操作 已归档"}
                >
                  <ListChecks className="size-3.5" />
                </Button>
              </div>

              {archiveBatchActive && !archivedCollapsed ? (
                <div className="flex items-center justify-between gap-1 rounded-md border bg-sidebar-accent/40 px-2 py-1 text-[11px]">
                  <label className="flex cursor-pointer items-center gap-1.5 text-muted-foreground">
                    <Checkbox
                      checked={allArchivesSelected}
                      onCheckedChange={(v) => toggleSelectAllInList(archiveIds, v === true)}
                      className="size-3.5"
                    />
                    <span className="tabular-nums">已选 {selectedIds.size}</span>
                  </label>
                  <div className="flex items-center gap-1">
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      className="h-6 px-1.5 text-[11px]"
                      disabled={selectedIds.size === 0 || batchBusy}
                      onClick={() => void handleBatchRestoreArchives()}
                      title="批量恢复所选归档"
                    >
                      {batchBusy ? <Loader2 className="size-3 animate-spin" /> : "恢复"}
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      className="h-6 px-1.5 text-[11px] text-destructive hover:bg-destructive/15 hover:text-destructive"
                      disabled={selectedIds.size === 0 || batchBusy}
                      onClick={() => void handleBatchDeleteArchives()}
                      title="批量删除所选归档（直接执行，无需确认）"
                    >
                      删除
                    </Button>
                  </div>
                </div>
              ) : null}

              {!archivedCollapsed ? (
                <div className="space-y-0.5 pl-2">
                  {archiveLoading && archives.length === 0 ? (
                    <div className="flex items-center gap-1.5 px-2 py-2 text-muted-foreground text-[11px]">
                      <Loader2 className="size-3 animate-spin" />
                      读取归档…
                    </div>
                  ) : filteredArchives.length === 0 ? (
                    <div className="px-2 py-1 text-[11px] text-muted-foreground/70">暂无归档记录</div>
                  ) : (
                    filteredArchives.map((item) => {
                      const idStr = String(item.id);
                      const restoring = busyId === `restore:${item.id}`;
                      const label = item.task_name?.trim() || item.task_description?.trim() || `归档 #${item.id}`;
                      const checked = selectedIds.has(idStr);
                      return (
                        <div
                          key={item.id}
                          onClick={() => {
                            if (archiveBatchActive) toggleSelectId(idStr, !checked);
                          }}
                          className={cn(
                            "group/archive flex items-center gap-1.5 rounded-md px-2 py-1.5 text-xs text-muted-foreground transition-colors hover:bg-sidebar-accent/50 hover:text-foreground",
                            archiveBatchActive && "cursor-pointer",
                          )}
                        >
                          {archiveBatchActive ? (
                            <Checkbox
                              checked={checked}
                              onCheckedChange={(v) => toggleSelectId(idStr, v === true)}
                              onClick={(e) => e.stopPropagation()}
                              aria-label={`选择归档 ${label}`}
                              className="size-3.5 shrink-0"
                            />
                          ) : null}
                          <span className="size-1.5 shrink-0 rounded-full bg-muted-foreground/35" />
                          <span className="min-w-0 flex-1 truncate" title={label}>
                            {label}
                          </span>
                          {!archiveBatchActive ? (
                            <div
                              className={cn(
                                "flex shrink-0 items-center gap-0.5 opacity-0 transition-opacity group-hover/archive:opacity-100 focus-within:opacity-100",
                                restoring && "opacity-100",
                              )}
                            >
                              <button
                                type="button"
                                disabled={restoring}
                                onClick={(e) => void handleRestoreSingle(e, item)}
                                title="恢复到活跃队列"
                                aria-label={`恢复 ${label}`}
                                className="rounded p-0.5 text-muted-foreground hover:bg-background/80 hover:text-foreground"
                              >
                                {restoring ? (
                                  <Loader2 className="size-3 animate-spin" />
                                ) : (
                                  <ArchiveRestore className="size-3" />
                                )}
                              </button>
                              <button
                                type="button"
                                onClick={(e) => {
                                  e.preventDefault();
                                  e.stopPropagation();
                                  setDeleteTarget({ kind: "archive", id: item.id, label });
                                }}
                                title="永久删除此归档"
                                aria-label={`删除归档 ${label}`}
                                className="rounded p-0.5 text-muted-foreground hover:bg-destructive/15 hover:text-destructive"
                              >
                                <Trash2 className="size-3" />
                              </button>
                            </div>
                          ) : null}
                        </div>
                      );
                    })
                  )}
                </div>
              ) : null}
            </div>
          </>
        )}
      </div>

      {/* 单条删除二次确认弹框（活跃题目 & 已归档共用） */}
      <AlertDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(open) => !open && !deletingSingle && setDeleteTarget(null)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {deleteTarget?.kind === "archive" ? "确认删除该归档记录？" : "确认删除该题目？"}
            </AlertDialogTitle>
            <AlertDialogDescription>
              将永久删除「{deleteTarget?.label}」，此操作不可撤销。
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deletingSingle}>取消</AlertDialogCancel>
            <AlertDialogAction
              disabled={deletingSingle}
              onClick={(e) => {
                e.preventDefault();
                void handleConfirmSingleDelete();
              }}
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
            >
              {deletingSingle ? <Loader2 className="mr-1.5 size-3.5 animate-spin" /> : null}
              确认删除
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

export function ThreadSidebar() {
  return (
    <React.Suspense
      fallback={
        <div className="flex items-center gap-2 px-4 py-3 text-muted-foreground text-xs">
          <Loader2 className="size-3.5 animate-spin" />
          加载队列…
        </div>
      }
    >
      <ThreadSidebarInner />
    </React.Suspense>
  );
}
