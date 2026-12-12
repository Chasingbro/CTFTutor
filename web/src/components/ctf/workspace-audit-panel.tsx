"use client";

import * as React from "react";

import { FolderTree, Loader2, RefreshCw, ShieldAlert } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { http } from "@/lib/api";

interface WorkspaceIndexEntry {
  task_id: number;
  rel_path: string;
  size_bytes: number;
  sha256?: string;
  mtime: string;
  kind: string;
  intent_id?: number;
  unique_code?: string;
  purpose?: string;
  sensitive: boolean;
  source: string;
}

interface WorkspaceIndexResp {
  entries: WorkspaceIndexEntry[];
  flag_pool?: unknown;
  flag_pool_at?: string | null;
  flag_pool_size: number;
}

function formatSize(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

export function WorkspaceAuditPanel({ taskId }: { taskId: string }) {
  const [data, setData] = React.useState<WorkspaceIndexResp | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [error, setError] = React.useState("");
  const [groupBy, setGroupBy] = React.useState<"timeline" | "challenge">("timeline");

  const load = React.useCallback(
    async (rescan: boolean) => {
      if (!taskId) return;
      setLoading(true);
      setError("");
      try {
        const res = rescan
          ? await http<WorkspaceIndexResp>(`/tasks/${encodeURIComponent(taskId)}/workspace-index/refresh`, {
              method: "POST",
            })
          : await http<WorkspaceIndexResp>(`/tasks/${encodeURIComponent(taskId)}/workspace-index`);
        setData(res);
      } catch (e) {
        setError(e instanceof Error ? e.message : "读取工作区索引失败");
      } finally {
        setLoading(false);
      }
    },
    [taskId],
  );

  React.useEffect(() => {
    void load(true);
  }, [load]);

  const entries = data?.entries ?? [];
  const groups = React.useMemo(() => {
    if (groupBy === "timeline") return [{ key: "按时间线", rows: entries }];
    const map = new Map<string, WorkspaceIndexEntry[]>();
    for (const e of entries) {
      const k = e.unique_code || "（未归属题目）";
      const list = map.get(k);
      if (list) list.push(e);
      else map.set(k, [e]);
    }
    return [...map.entries()].map(([key, rows]) => ({ key, rows }));
  }, [entries, groupBy]);

  return (
    <div className="flex flex-col gap-3 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="inline-flex items-center gap-1 font-medium">
            <FolderTree className="size-3.5" /> 任务工作区审计
          </span>
          <Badge variant="secondary" className="font-mono text-[11px]">
            产物 {entries.length}
          </Badge>
          <Badge variant="outline" className="font-mono text-[11px]">
            敏感 {entries.filter((e) => e.sensitive).length}
          </Badge>
          <Badge variant="outline" className="font-mono text-[11px]">
            flag 池快照 {data?.flag_pool_size ?? 0}
            {data?.flag_pool_at ? ` · ${new Date(data.flag_pool_at).toLocaleString()}` : ""}
          </Badge>
        </div>
        <div className="flex items-center gap-1.5">
          <div className="inline-flex rounded border p-0.5">
            <Button
              type="button"
              size="sm"
              variant={groupBy === "timeline" ? "secondary" : "ghost"}
              className="h-6 px-2 text-[11px]"
              onClick={() => setGroupBy("timeline")}
            >
              时间线
            </Button>
            <Button
              type="button"
              size="sm"
              variant={groupBy === "challenge" ? "secondary" : "ghost"}
              className="h-6 px-2 text-[11px]"
              onClick={() => setGroupBy("challenge")}
            >
              按题号
            </Button>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-6 px-2 text-[11px]"
            onClick={() => void load(true)}
            disabled={loading}
          >
            {loading ? <Loader2 className="mr-1 size-3 animate-spin" /> : <RefreshCw className="mr-1 size-3" />}
            重扫
          </Button>
        </div>
      </div>

      {error ? (
        <div className="rounded border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive">{error}</div>
      ) : null}

      {entries.length === 0 ? (
        <div className="rounded border p-6 text-center text-muted-foreground">
          {loading ? "正在扫描任务工作区…" : "工作区暂无产物"}
        </div>
      ) : (
        groups.map((g) => (
          <div key={g.key} className="rounded border">
            <div className="border-b bg-muted/30 px-2.5 py-1.5 font-medium">
              {g.key} <span className="text-muted-foreground">({g.rows.length})</span>
            </div>
            <div className="divide-y">
              {g.rows.map((e) => (
                <div key={e.rel_path} className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5">
                  <div className="flex min-w-0 flex-1 items-center gap-2">
                    {e.sensitive ? <ShieldAlert className="size-3.5 shrink-0 text-amber-500" /> : null}
                    <span className="truncate font-mono">{e.rel_path}</span>
                    {e.sensitive ? (
                      <Badge
                        variant="outline"
                        className="h-4 shrink-0 px-1 text-[10px] text-amber-600 dark:text-amber-400"
                      >
                        敏感
                      </Badge>
                    ) : null}
                    {e.source === "agent" ? (
                      <Badge variant="secondary" className="h-4 shrink-0 px-1 text-[10px]">
                        已登记
                      </Badge>
                    ) : null}
                    {e.purpose ? <span className="min-w-0 truncate text-muted-foreground">{e.purpose}</span> : null}
                  </div>
                  <div className="flex shrink-0 items-center gap-2 font-mono text-[11px] text-muted-foreground">
                    {e.intent_id ? <span>i{e.intent_id}</span> : null}
                    <span>{formatSize(e.size_bytes)}</span>
                    <span>{new Date(e.mtime).toLocaleString()}</span>
                  </div>
                </div>
              ))}
            </div>
          </div>
        ))
      )}
    </div>
  );
}
