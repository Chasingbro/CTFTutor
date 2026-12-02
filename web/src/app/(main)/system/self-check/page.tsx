"use client";

import {
  Activity,
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Copy,
  RefreshCw,
  Sparkles,
  XCircle,
} from "lucide-react";
import Link from "next/link";
import * as React from "react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { SelfCheckItem, SystemSelfCheckResponse } from "@/lib/types";

function statusIcon(item: SelfCheckItem) {
  if (item.optional && item.status === "ok") return <Sparkles className="size-4 text-muted-foreground" />;
  if (item.status === "ok") return <CheckCircle2 className="size-4 text-emerald-600 dark:text-emerald-400" />;
  if (item.status === "warn") return <AlertTriangle className="size-4 text-amber-600 dark:text-amber-400" />;
  return <XCircle className="size-4 text-rose-600 dark:text-rose-400" />;
}

function statusBadge(status: SelfCheckItem["status"], optional?: boolean) {
  if (optional && status === "ok") {
    return <Badge variant="secondary">可选 · 按需启用</Badge>;
  }
  if (status === "ok") {
    return (
      <Badge className="bg-emerald-500/15 text-emerald-700 hover:bg-emerald-500/15 dark:text-emerald-300">就绪</Badge>
    );
  }
  if (status === "warn") {
    return (
      <Badge className="bg-amber-500/15 text-amber-700 hover:bg-amber-500/15 dark:text-amber-300">注意 / 降级</Badge>
    );
  }
  return <Badge variant="destructive">阻塞</Badge>;
}

export default function SystemSelfCheckPage() {
  const [data, setData] = React.useState<SystemSelfCheckResponse | null>(null);
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");
  const [openGuides, setOpenGuides] = React.useState<Record<string, boolean>>({});

  const load = React.useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await api.systemSelfCheck();
      setData(res);
    } catch (e) {
      setError(e instanceof Error ? e.message : "服务自检请求失败");
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  const counts = data?.counts ?? { ok: 0, warn: 0, error: 0, optional: 0 };

  return (
    <div className="flex flex-col gap-5 p-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 font-semibold text-2xl tracking-tight">
            <Activity className="size-6 text-primary" /> 服务自检
          </h1>
          <p className="mt-1 text-muted-foreground text-sm">
            一次性检查数据库、LLM 引擎、Agent 平台与 CLI、可选高级服务与 Skills 是否就绪，快速定位任务跑不起来的原因。
          </p>
        </div>
        <Button variant="outline" size="sm" disabled={loading} onClick={() => void load()}>
          <RefreshCw className={`mr-1.5 size-4 ${loading ? "animate-spin" : ""}`} />
          重新检测
        </Button>
      </div>

      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
      ) : null}

      <Card>
        <CardHeader className="pb-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <CardTitle className="text-base">总体运行状态</CardTitle>
              <CardDescription>
                {data?.checked_at ? `最近检测时间：${new Date(data.checked_at).toLocaleString()}` : "正在检测中…"}
              </CardDescription>
            </div>
            {data ? statusBadge(data.overall) : null}
          </div>
        </CardHeader>
        <CardContent className="flex flex-wrap gap-6 text-sm">
          <div>
            核心就绪：<strong className="text-emerald-600 dark:text-emerald-400">{counts.ok}</strong>
          </div>
          <div>
            可选未启用：<strong className="text-muted-foreground">{counts.optional ?? 0}</strong>
          </div>
          <div>
            注意 / 降级：<strong className="text-amber-600 dark:text-amber-400">{counts.warn}</strong>
          </div>
          <div>
            阻塞：<strong className="text-rose-600 dark:text-rose-400">{counts.error}</strong>
          </div>
        </CardContent>
      </Card>

      <div className="grid gap-4 md:grid-cols-2">
        {(data?.items ?? []).map((item) => {
          const guideOpen = Boolean(openGuides[item.id]);
          return (
            <Card key={item.id}>
              <CardHeader className="pb-2">
                <div className="flex items-start justify-between gap-2">
                  <CardTitle className="flex items-center gap-2 text-sm">
                    {statusIcon(item)}
                    {item.name}
                  </CardTitle>
                  {statusBadge(item.status, item.optional)}
                </div>
                <CardDescription className="text-foreground text-xs">{item.summary}</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2.5 pt-0 text-xs">
                {item.detail ? <p className="leading-relaxed text-muted-foreground">{item.detail}</p> : null}

                {item.setup_guide ? (
                  <div className="rounded-md border bg-muted/25 p-2.5">
                    <button
                      type="button"
                      onClick={() => setOpenGuides((prev) => ({ ...prev, [item.id]: !prev[item.id] }))}
                      className="flex w-full items-center justify-between font-medium text-foreground text-xs"
                    >
                      <span>{item.setup_guide.title}</span>
                      {guideOpen ? <ChevronUp className="size-3.5" /> : <ChevronDown className="size-3.5" />}
                    </button>
                    {guideOpen ? (
                      <div className="mt-2 space-y-2 text-[11px] text-muted-foreground">
                        <ol className="space-y-1 leading-relaxed">
                          {item.setup_guide.steps.map((step) => (
                            <li key={step}>{step}</li>
                          ))}
                        </ol>
                        {item.setup_guide.command ? (
                          <div className="flex items-start justify-between gap-2 rounded bg-background/80 p-2 font-mono text-[10px] text-foreground">
                            <code className="break-all">{item.setup_guide.command}</code>
                            <Button
                              type="button"
                              size="icon"
                              variant="ghost"
                              className="size-6 shrink-0"
                              title="复制命令"
                              onClick={() => {
                                void navigator.clipboard.writeText(item.setup_guide?.command ?? "");
                                toast.success("已复制命令模板");
                              }}
                            >
                              <Copy className="size-3" />
                            </Button>
                          </div>
                        ) : null}
                        {item.setup_guide.doc_path ? (
                          <p className="font-mono text-[10px]">参考文档：{item.setup_guide.doc_path}</p>
                        ) : null}
                      </div>
                    ) : null}
                  </div>
                ) : null}

                {item.action_url && item.action_label ? (
                  <div>
                    <Button asChild size="sm" variant="outline" className="h-7 text-xs">
                      <Link href={item.action_url}>
                        {item.action_label} <ArrowRight className="ml-1 size-3" />
                      </Link>
                    </Button>
                  </div>
                ) : null}
              </CardContent>
            </Card>
          );
        })}
      </div>
    </div>
  );
}
