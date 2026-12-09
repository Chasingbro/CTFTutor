"use client";

import { Cpu, Flame, Loader2, Send } from "lucide-react";
import Link from "next/link";
import * as React from "react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { http } from "@/lib/api";
import type { UnifiedRunStatusResponse } from "@/lib/types";

export type SolveBackend = "builtin_llm" | "builtin_race" | "direct_cli" | "planner_worker";

export interface DispatchConnection {
  id: number;
  label: string;
  adapter_kind?: string;
  execution_location?: string;
}

export interface DispatchProfile {
  id: number;
  name: string;
  model: string;
  format: string;
}

export interface SolveDispatchPanelProps {
  taskID: number | string;
  connections?: DispatchConnection[];
  profiles?: DispatchProfile[];
  runStatus?: UnifiedRunStatusResponse | null;
  initialStrategy?: SolveBackend;
  onDispatched?: (info: { backend: SolveBackend; sessionID?: number }) => void;
}

export function SolveDispatchPanel({
  taskID,
  runStatus,
  initialStrategy = "builtin_llm",
  onDispatched,
}: SolveDispatchPanelProps) {
  const normalizedInit: "builtin_llm" | "builtin_race" =
    initialStrategy === "builtin_race" ? "builtin_race" : "builtin_llm";
  const [strategy, setStrategy] = React.useState<"builtin_llm" | "builtin_race">(normalizedInit);
  const [branches, setBranches] = React.useState<number>(2);
  const [enableReflection, setEnableReflection] = React.useState<boolean>(true);
  const [enableTreeSearch, setEnableTreeSearch] = React.useState<boolean>(true);
  const [flagMode, setFlagMode] = React.useState<"single" | "multi">("single");
  const [targetAuthorized, setTargetAuthorized] = React.useState<boolean>(false);
  const [submitting, setSubmitting] = React.useState(false);

  const llmReady = runStatus?.builtin.llm_ready ?? true;
  const allowed = runStatus?.allowed_actions;
  const disabledByRole = Boolean(allowed && !allowed.can_dispatch_builtin);

  const submit = async () => {
    setSubmitting(true);
    try {
      if (strategy === "builtin_race") {
        await http(`/tasks/${taskID}/dispatch`, {
          method: "POST",
          body: JSON.stringify({
            mode: "race",
            branches,
            enable_reflection: enableReflection,
            enable_tree_search: enableTreeSearch,
            flag_mode: flagMode,
            target_authorized: targetAuthorized,
          }),
        });
        toast.success(`内置多路赛马已启动（${branches} 路专精策略并发）`);
        onDispatched?.({ backend: "builtin_race" });
      } else {
        await http(`/tasks/${taskID}/dispatch`, {
          method: "POST",
          body: JSON.stringify({
            mode: "single",
            target_authorized: targetAuthorized,
          }),
        });
        toast.success("内置 LLM 解题引擎已启动");
        onDispatched?.({ backend: "builtin_llm" });
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "派发失败");
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="space-y-4">
      <div className="space-y-1.5">
        <Label>统一执行模式（内置引擎底座）</Label>
        <Select value={strategy} onValueChange={(v) => setStrategy(v as "builtin_llm" | "builtin_race")}>
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="builtin_llm">
              <span className="inline-flex items-center gap-1.5">
                <Cpu className="size-3.5" /> 内置 LLM 引擎（自主规划 + 多 Worker + 统一情报图谱）
              </span>
            </SelectItem>
            <SelectItem value="builtin_race">
              <span className="inline-flex items-center gap-1.5">
                <Flame className="size-3.5" /> 内置多路赛马（2–3 路专精策略并发 + 自反思 + 树搜索）
              </span>
            </SelectItem>
          </SelectContent>
        </Select>
      </div>

      <div className="space-y-3 rounded-md border bg-muted/20 p-3 text-xs">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span>
            模型状态：{" "}
            <strong className={llmReady ? "text-emerald-600 dark:text-emerald-400" : "text-rose-600 dark:text-rose-400"}>
              {runStatus?.builtin.llm_reason || (llmReady ? "就绪" : "未配置 LLM")}
            </strong>
          </span>
          {!llmReady ? (
            <Button asChild size="sm" variant="outline" className="h-6 text-xs">
              <Link href="/system/llm">去配置模型</Link>
            </Button>
          ) : null}
        </div>

        {strategy === "builtin_race" ? (
          <div className="space-y-2.5 border-t pt-2.5">
            <div className="grid grid-cols-2 gap-3">
              <div className="space-y-1">
                <Label className="text-xs">并发策略路数</Label>
                <Select value={String(branches)} onValueChange={(v) => setBranches(Number(v))}>
                  <SelectTrigger className="h-8 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="2">2 路（direct + recon）</SelectItem>
                    <SelectItem value="3">3 路（direct + recon + exploit）</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1">
                <Label className="text-xs">Flag 模式</Label>
                <Select value={flagMode} onValueChange={(v) => setFlagMode(v as "single" | "multi")}>
                  <SelectTrigger className="h-8 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="single">单 Flag（命中后快速收敛）</SelectItem>
                    <SelectItem value="multi">多 Flag（非阻塞持续探索）</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
            <div className="flex flex-wrap gap-4">
              <div className="flex items-center gap-1.5">
                <Checkbox
                  id="unified-race-reflection"
                  checked={enableReflection}
                  onCheckedChange={(v) => setEnableReflection(v === true)}
                />
                <Label htmlFor="unified-race-reflection" className="cursor-pointer font-normal text-xs">
                  开启 CRAKEN 自反思
                </Label>
              </div>
              <div className="flex items-center gap-1.5">
                <Checkbox
                  id="unified-race-tree"
                  checked={enableTreeSearch}
                  onCheckedChange={(v) => setEnableTreeSearch(v === true)}
                />
                <Label htmlFor="unified-race-tree" className="cursor-pointer font-normal text-xs">
                  开启 Tree-Search 回溯
                </Label>
              </div>
            </div>
          </div>
        ) : null}

        <div className="flex items-center gap-2 border-t pt-2.5">
          <Checkbox
            id="unified-auth-scope"
            checked={targetAuthorized}
            onCheckedChange={(v) => setTargetAuthorized(v === true)}
          />
          <Label htmlFor="unified-auth-scope" className="cursor-pointer font-normal text-xs">
            远程靶机时确认已获授权（本地 127.0.0.1 回环地址免勾选）
          </Label>
        </div>
      </div>

      <Button type="button" onClick={() => void submit()} disabled={submitting || disabledByRole || !llmReady} className="w-full">
        {submitting ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : <Send className="mr-1.5 size-4" />}
        {strategy === "builtin_race" ? `启动内置 ${branches} 路赛马` : "启动内置 LLM 引擎"}
      </Button>
    </div>
  );
}
