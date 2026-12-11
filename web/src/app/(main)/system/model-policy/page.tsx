"use client";

import * as React from "react";

import Link from "next/link";

import { CpuIcon, ExternalLinkIcon, InfoIcon, RefreshCwIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { api } from "@/lib/api";
import {
  buildModelPolicyRows,
  createResolutionController,
  MODEL_POLICY_SOURCES,
  type ModelPolicyResolutionState,
  type ModelPolicyRow,
} from "@/lib/model-policy";
import { statusMeta } from "@/lib/status";
import type { Task } from "@/lib/types";
import { cn } from "@/lib/utils";

// Radix Select 不接受空字符串 value，用哨兵表示「未选择任务」。
const NO_TASK = "__none";

function statusClass(status: ModelPolicyRow["status"]): string {
  // 「配置可解析」只是解析结论，调用未验证，用信息色而不是「成功」绿。
  if (status === "resolvable" || status === "inherited") {
    return "border-sky-500/40 bg-sky-500/10 text-sky-700 dark:text-sky-300";
  }
  if (status === "unavailable") {
    return "border-red-500/40 bg-red-500/10 text-red-600 dark:text-red-400";
  }
  return "border-border bg-muted text-muted-foreground";
}

function taskLabel(t: Task): string {
  const raw = (t.name ?? "").trim() || t.description.trim() || `任务 ${t.id}`;
  const clipped = raw.length > 48 ? `${raw.slice(0, 48)}…` : raw;
  return `${clipped} · #${t.id}`;
}

function RoleRow({ row }: { row: ModelPolicyRow }) {
  return (
    <div className="flex flex-col gap-1.5 rounded-md border p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium">{row.label}</span>
        <Badge variant="outline" className={cn("shrink-0", statusClass(row.status))}>
          {row.statusLabel}
        </Badge>
      </div>
      <dl className="grid grid-cols-1 gap-x-4 gap-y-1 text-xs sm:grid-cols-3">
        <div className="flex gap-1.5">
          <dt className="text-muted-foreground shrink-0">模型</dt>
          <dd className="break-all">{row.model || "—"}</dd>
        </div>
        <div className="flex gap-1.5">
          <dt className="text-muted-foreground shrink-0">配置</dt>
          <dd className="break-all">{row.profileName || "—"}</dd>
        </div>
        <div className="flex gap-1.5">
          <dt className="text-muted-foreground shrink-0">来源</dt>
          <dd className="break-all" title={row.sourceDetail || undefined}>
            {row.sourceLabel}
          </dd>
        </div>
      </dl>
      {row.reason && <p className="text-xs text-red-600 dark:text-red-400">不可用原因：{row.reason}</p>}
      {row.note && <p className="text-muted-foreground text-xs">{row.note}</p>}
      {row.href && (
        <Link
          href={row.href}
          className="text-muted-foreground hover:text-foreground inline-flex w-fit items-center gap-1 text-xs underline underline-offset-4"
        >
          前往系统配置 · 评测复盘
          <ExternalLinkIcon className="size-3" />
        </Link>
      )}
    </div>
  );
}

export default function ModelPolicyPage() {
  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [taskId, setTaskId] = React.useState("");
  const [loadingTasks, setLoadingTasks] = React.useState(true);
  const [tasksError, setTasksError] = React.useState("");

  // 解析请求走「只认最后一次」的控制器：切换任务、连点刷新、取消选择或卸载时，
  // 旧请求的 success/error 都不会再写回状态。
  const [controller] = React.useState(() => createResolutionController(api.taskLLMResolution));
  const [resolution, setResolution] = React.useState<ModelPolicyResolutionState>(() => controller.getState());

  React.useEffect(() => {
    const unsubscribe = controller.subscribe(setResolution);
    return () => {
      unsubscribe();
      controller.dispose();
    };
  }, [controller]);

  React.useEffect(() => {
    let alive = true;
    setLoadingTasks(true);
    api
      .tasks()
      .then((r) => {
        if (!alive) return;
        setTasks(r.tasks);
        setTaskId((cur) => cur || r.tasks[0]?.id || "");
        setTasksError("");
      })
      .catch((cause: unknown) => {
        if (!alive) return;
        setTasksError(cause instanceof Error ? cause.message : String(cause));
      })
      .finally(() => {
        if (alive) setLoadingTasks(false);
      });
    return () => {
      alive = false;
    };
  }, []);

  const loadResolution = React.useCallback(() => controller.load(taskId), [controller, taskId]);

  React.useEffect(() => {
    controller.load(taskId);
  }, [taskId, controller]);

  const matchesSelection = resolution.taskId === taskId;
  const resolutions = matchesSelection ? resolution.resolutions : null;
  const loadingResolution = matchesSelection ? resolution.loading : taskId !== "";
  const resolutionError = matchesSelection ? resolution.error : "";
  const rows = React.useMemo(() => buildModelPolicyRows(resolutions), [resolutions]);
  const selected = tasks.find((t) => t.id === taskId);
  let taskPlaceholder = "选择任务";
  if (loadingTasks) {
    taskPlaceholder = "加载任务列表…";
  } else if (tasks.length === 0) {
    taskPlaceholder = "暂无任务";
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto p-4 md:p-6">
      <header className="flex flex-col gap-1">
        <h1 className="flex items-center gap-2 text-lg font-semibold">
          <CpuIcon className="size-5" />
          Agent 模型策略
        </h1>
        <p className="text-muted-foreground text-sm">
          只读查看各角色当前的 LLM
          配置解析结果、来源与不可用原因。本页不写入任何配置，也不改变角色绑定、模型路由或调度。
        </p>
      </header>

      <div className="flex items-start gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-700 dark:text-amber-300">
        <InfoIcon className="mt-px size-4 shrink-0" />
        <div className="flex flex-col gap-1">
          <p>
            这里展示的是<b>配置解析</b>：服务端按「Agent 绑定 → 任务配置链 → 全局激活配置 →
            环境变量」的顺序解析出该角色此刻命中的模型配置。
          </p>
          <p>
            它不等于证据，也不代表该配置能跑通：解析过程不发起调用，无法证明某个历史回合或之后某轮实际用了哪个模型。
            运行中切链、熔断与环境变化都不在本页跟踪。
          </p>
        </div>
      </div>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">任务上下文</CardTitle>
          <CardDescription>
            角色解析依赖具体任务（任务可选自带 LLM 配置链）。选择一个任务查看它当前的解析结果。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-wrap items-center gap-2">
          <Select value={taskId || NO_TASK} onValueChange={setTaskId} disabled={loadingTasks || tasks.length === 0}>
            <SelectTrigger className="w-full max-w-md" size="sm">
              <SelectValue placeholder={taskPlaceholder} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={NO_TASK} disabled>
                选择任务
              </SelectItem>
              {tasks.map((t) => (
                <SelectItem key={t.id} value={t.id}>
                  {taskLabel(t)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={loadResolution}
            disabled={!taskId || loadingResolution}
          >
            <RefreshCwIcon className={cn("size-4", loadingResolution && "animate-spin")} />
            刷新
          </Button>
          {selected && (
            <span className="text-muted-foreground text-xs">
              任务状态 {statusMeta("task", selected.status).label}
              {selected.mode ? ` · 模式 ${statusMeta("mode", selected.mode).label}` : ""}
            </span>
          )}
          {tasksError && <p className="w-full text-xs text-red-600">任务列表加载失败：{tasksError}</p>}
          {resolutionError && <p className="w-full text-xs text-red-600">解析失败：{resolutionError}</p>}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">角色矩阵</CardTitle>
          <CardDescription>前三个角色来自后端解析接口；Scout 由 Worker 推导，审计角色尚未上线。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {rows.map((row) => (
            <RoleRow key={row.key} row={row} />
          ))}
          {!taskId && !loadingTasks && tasks.length > 0 && (
            <p className="text-muted-foreground text-xs">选择任务后显示解析结果。</p>
          )}
          {!loadingTasks && tasks.length === 0 && !tasksError && (
            <p className="text-muted-foreground text-xs">
              当前没有任务。创建任务后可在
              <Link href="/function/tasks" className="mx-1 underline underline-offset-4">
                任务列表
              </Link>
              查看。
            </p>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">来源含义</CardTitle>
          <CardDescription>与后端解析顺序一致，越靠前优先级越高，命中即停止。</CardDescription>
        </CardHeader>
        <CardContent className="grid grid-cols-1 gap-2 text-xs md:grid-cols-2">
          {Object.entries(MODEL_POLICY_SOURCES).map(([key, info]) => (
            <div key={key} className="flex flex-col gap-0.5 rounded-md border p-2">
              <span className="font-medium">
                {info.label}
                <span className="text-muted-foreground ml-1 font-normal">{key}</span>
              </span>
              <span className="text-muted-foreground">{info.detail}</span>
            </div>
          ))}
        </CardContent>
      </Card>
    </div>
  );
}
