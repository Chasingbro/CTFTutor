"use client";

import * as React from "react";

import { Loader2, Play, RefreshCw, Square } from "lucide-react";
import { toast } from "sonner";

import { isWindowsConnection } from "@/components/ctf/agent-hub/connector-quick-add-state";
import { EvaluationCompare } from "@/components/ctf/evaluation-compare";
import { EvaluationMetricsCard } from "@/components/ctf/evaluation-metrics";
import { EvaluationReview } from "@/components/ctf/evaluation-review";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { http } from "@/lib/api";

interface BatchRow {
  id: number;
  title: string;
  status: string;
  runtime_kind: string;
  max_concurrency: number;
  max_attempts: number;
  block_reason: string;
  created_at: string;
}

interface ItemRow {
  id: number;
  ordinal: number;
  name: string;
  status: string;
  attempt_count: number;
}

interface AttemptRow {
  id: number;
  item_id: number;
  attempt_no: number;
  task_id: number | null;
  session_id: number | null;
  status: string;
  terminal_reason: string;
}

interface Summary {
  total_items: number;
  passed_items: number;
  attempt_counts?: Record<string, number>;
  item_counts?: Record<string, number>;
  attempts: number;
}

interface BatchDetail {
  batch: BatchRow;
  items: ItemRow[];
  attempts: AttemptRow[];
  summary: Summary;
}

const STATUS_TEXT: Record<string, string> = {
  pending: "待启动",
  running: "运行中",
  completed: "已完成",
  canceled: "已取消",
  interrupted: "已中断",
  blocked: "已阻塞",
  passed: "已解出",
  failed: "未解出",
  error: "执行错误",
  timeout: "超时",
};

function statusText(status: string): string {
  return STATUS_TEXT[status] ?? status;
}

/**
 * 固定评测页：选模板题与预算 → 启动批次 → 逐项尝试 → 汇总。
 * 只接受本地/隔离题与已适配客户端；每项尝试都在独立 task/session 中运行。
 */
export default function EvaluationsPage() {
  const [batches, setBatches] = React.useState<BatchRow[]>([]);
  const [connections, setConnections] = React.useState<
    { id: number; label: string; adapter_kind: string; execution_location?: string }[]
  >([]);
  const [selected, setSelected] = React.useState<number | null>(null);
  const [detail, setDetail] = React.useState<BatchDetail | null>(null);
  const [detailLoading, setDetailLoading] = React.useState(false);
  const [detailError, setDetailError] = React.useState("");
  const detailSeq = React.useRef(0);
  const selectedRef = React.useRef<number | null>(null);
  const [busy, setBusy] = React.useState("");
  const [error, setError] = React.useState("");
  const [hubDisabled, setHubDisabled] = React.useState(false);
  const [form, setForm] = React.useState({
    title: "",
    connectionId: "",
    taskIds: "",
    maxConcurrency: "1",
    maxAttempts: "1",
    attemptTimeout: "600",
    batchSeconds: "3600",
  });

  const loadBatches = React.useCallback(async () => {
    try {
      const res = await http<{ items?: BatchRow[] }>("/ctf/evaluations");
      setBatches(res.items ?? []);
      setError("");
      setSelected((cur) => (cur !== null && (res.items ?? []).some((b) => b.id === cur) ? cur : null));
    } catch (e) {
      // Agent 平台总开关关闭时整组路由 503：这是配置状态，不是页面错误。
      if ((e as { status?: number } | null)?.status === 503) {
        setHubDisabled(true);
        setBatches([]);
        setError("");
        return;
      }
      setError(e instanceof Error ? e.message : "读取批次失败");
    }
  }, []);

  React.useEffect(() => {
    void loadBatches();
    void http<{
      items?: { id: number; label: string; adapter_kind: string; status: string; execution_location?: string }[];
    }>("/agenthub/connections")
      .then((res) => setConnections((res.items ?? []).filter((c) => c.status !== "disabled")))
      .catch(() => setConnections([]));
  }, [loadBatches]);

  // 详情只跟随当前选中批次：请求带递增序号，只有「仍是最新且仍被选中」的响应才写入卡片。
  const loadDetail = React.useCallback((id: number) => {
    if (selectedRef.current !== id) return;
    const seq = ++detailSeq.current;
    setDetailLoading(true);
    setDetailError("");
    http<BatchDetail>(`/ctf/evaluations/${id}`)
      .then((res) => {
        if (seq !== detailSeq.current) return;
        setDetail(res);
        setDetailError("");
      })
      .catch((e) => {
        if (seq !== detailSeq.current) return;
        setDetail(null);
        setDetailError(e instanceof Error ? e.message : "读取批次详情失败");
      })
      .finally(() => {
        if (seq === detailSeq.current) setDetailLoading(false);
      });
  }, []);

  React.useEffect(() => {
    // 选择先落到 ref，再发起请求：动作回填等异步路径按 ref 判断是否还该写详情。
    selectedRef.current = selected;
    if (selected === null) {
      detailSeq.current += 1;
      setDetail(null);
      setDetailError("");
      setDetailLoading(false);
      return;
    }
    loadDetail(selected);
  }, [selected, loadDetail]);

  // Windows 连接不出现在可选列表；若表单里残留该值则明确拒绝（计划 R14/AE5）。
  const evaluationConnections = connections.filter((c) => !isWindowsConnection(c));
  const windowsSelected = connections.find((c) => String(c.id) === form.connectionId && isWindowsConnection(c)) ?? null;
  // 只渲染与当前选中批次一致的详情：切换瞬间不显示上一批次的表格与指标。
  const currentDetail = detail !== null && detail.batch.id === selected ? detail : null;

  async function create() {
    const ids = form.taskIds
      .split(/[,，\s]+/)
      .map((v) => Number(v.trim()))
      .filter((v) => Number.isInteger(v) && v > 0);
    if (ids.length === 0) {
      toast.error("至少填写一个模板题 id");
      return;
    }
    // 固定评测拒绝 Windows 连接（计划 U5/U6）：无人值守批次只跑容器/前端接入。
    if (windowsSelected) {
      toast.error("评测中心仅支持容器/前端接入，不能选择 Windows 连接");
      return;
    }
    setBusy("create");
    try {
      const res = await http<{ batch_id: number }>("/ctf/evaluations", {
        method: "POST",
        body: JSON.stringify({
          title: form.title,
          connection_id: Number(form.connectionId || 0),
          task_ids: ids,
          max_concurrency: Number(form.maxConcurrency),
          max_attempts: Number(form.maxAttempts),
          attempt_timeout_seconds: Number(form.attemptTimeout),
          batch_seconds: Number(form.batchSeconds),
        }),
      });
      toast.success(`已创建批次 #${res.batch_id}（待手动启动）`);
      setSelected(res.batch_id);
      await loadBatches();
    } catch (e) {
      setError(e instanceof Error ? e.message : "创建批次失败");
    } finally {
      setBusy("");
    }
  }

  async function act(id: number, action: "start" | "cancel" | "continue") {
    setBusy(action);
    try {
      await http(`/ctf/evaluations/${id}/${action}`, { method: "POST" });
      await loadBatches();
      // 只刷新仍在选中的批次；期间用户切换选择时 loadDetail 内部会放弃回填。
      if (selected === id) loadDetail(id);
    } catch (e) {
      setError(e instanceof Error ? e.message : "操作失败");
    } finally {
      setBusy("");
    }
  }

  return (
    <div className="flex flex-col gap-6 p-6">
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="font-semibold text-2xl tracking-tight">评测中心</h1>
          <p className="mt-1 text-muted-foreground text-sm">
            针对已授权的本地题集运行无人值守批量评测；每次尝试独立建题，仅由确定性探针判定解出。
          </p>
        </div>
        <Button variant="outline" onClick={() => void loadBatches()}>
          <RefreshCw className="size-4" /> 刷新
        </Button>
      </header>

      <EvaluationReview />
      {hubDisabled ? (
        <div className="rounded-md border bg-muted px-4 py-2 text-muted-foreground text-sm">
          智能体平台未启用：请先前往「智能体」添加并启用 claude-cli / pi-cli 连接，再创建评测批次。
        </div>
      ) : null}

      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-2 text-destructive text-sm">
          {error}
        </div>
      ) : null}

      <Card>
        <CardHeader>
          <CardTitle className="text-base">新建评测批次</CardTitle>
          <CardDescription>
            模板题需为 AI 解题模式且开启自动验证（仅含 Flag 类 Checkpoint）；暂不支持远程目标与平台在线题。
          </CardDescription>
        </CardHeader>
        <CardContent className="grid gap-3 sm:grid-cols-2">
          <div className="grid gap-1.5">
            <Label>标题</Label>
            <Input value={form.title} onChange={(e) => setForm({ ...form, title: e.target.value })} />
          </div>
          <div className="grid gap-1.5">
            <Label>客户端连接</Label>
            <Select value={form.connectionId} onValueChange={(v) => setForm({ ...form, connectionId: v })}>
              <SelectTrigger>
                <SelectValue placeholder="选择 claude-cli / pi-cli" />
              </SelectTrigger>
              <SelectContent>
                {evaluationConnections.map((c) => (
                  <SelectItem key={c.id} value={String(c.id)}>
                    {c.label}（{c.adapter_kind}）
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {windowsSelected ? (
              <span className="text-destructive text-xs">
                评测中心仅支持容器/前端接入，不能选择 Windows 连接「{windowsSelected.label}」。
              </span>
            ) : null}
          </div>
          <div className="grid gap-1.5 sm:col-span-2">
            <Label>模板题 id（逗号分隔）</Label>
            <Input
              value={form.taskIds}
              placeholder="例如 12, 15, 18"
              onChange={(e) => setForm({ ...form, taskIds: e.target.value })}
            />
          </div>
          <div className="grid grid-cols-2 gap-3 sm:col-span-2">
            <div className="grid gap-1.5">
              <Label>并发（1–3）</Label>
              <Input
                value={form.maxConcurrency}
                onChange={(e) => setForm({ ...form, maxConcurrency: e.target.value })}
              />
            </div>
            <div className="grid gap-1.5">
              <Label>每题尝试上限（1–2）</Label>
              <Input value={form.maxAttempts} onChange={(e) => setForm({ ...form, maxAttempts: e.target.value })} />
            </div>
            <div className="grid gap-1.5">
              <Label>单次尝试时限（秒）</Label>
              <Input
                value={form.attemptTimeout}
                onChange={(e) => setForm({ ...form, attemptTimeout: e.target.value })}
              />
            </div>
            <div className="grid gap-1.5">
              <Label>批次时限（秒）</Label>
              <Input value={form.batchSeconds} onChange={(e) => setForm({ ...form, batchSeconds: e.target.value })} />
            </div>
          </div>
          <div className="sm:col-span-2">
            <Button disabled={busy !== "" || Boolean(windowsSelected)} onClick={() => void create()}>
              {busy === "create" ? <Loader2 className="size-4 animate-spin" /> : null} 创建批次
            </Button>
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">批次列表</CardTitle>
          <CardDescription>创建后需显式启动；中断的批次恢复时只补跑未开始题项。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2 text-sm">
          {batches.length === 0 ? <span className="text-muted-foreground text-xs">还没有批次。</span> : null}
          {batches.map((b) => (
            <div
              key={b.id}
              className={`flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 transition-colors ${
                selected === b.id ? "border-primary bg-primary/5" : "hover:bg-accent/50"
              }`}
            >
              <button type="button" className="min-w-0 text-left" onClick={() => setSelected(b.id)}>
                <div className="truncate font-medium text-xs">
                  #{b.id} {b.title || "未命名批次"}
                </div>
                <div className="text-muted-foreground text-xs">
                  并发 {b.max_concurrency} · 尝试上限 {b.max_attempts} · {b.runtime_kind || "未声明协议"}
                  {b.block_reason ? ` · ${b.block_reason}` : ""}
                </div>
              </button>
              <div className="flex items-center gap-2">
                <Badge variant="outline">{statusText(b.status)}</Badge>
                {b.status === "pending" ? (
                  <Button size="sm" disabled={busy !== ""} onClick={() => void act(b.id, "start")}>
                    <Play className="size-3.5" /> 启动
                  </Button>
                ) : null}
                {b.status === "interrupted" ? (
                  <Button size="sm" variant="outline" disabled={busy !== ""} onClick={() => void act(b.id, "continue")}>
                    继续（仅未开始项）
                  </Button>
                ) : null}
                {b.status === "running" || b.status === "pending" ? (
                  <Button size="sm" variant="ghost" disabled={busy !== ""} onClick={() => void act(b.id, "cancel")}>
                    <Square className="size-3.5" /> 取消
                  </Button>
                ) : null}
              </div>
            </div>
          ))}
        </CardContent>
      </Card>

      {detailLoading ? (
        <p className="flex items-center text-muted-foreground text-xs">
          <Loader2 className="mr-2 size-3.5 animate-spin" />
          加载批次 #{selected} 详情…
        </p>
      ) : null}

      {detailError ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-2 text-destructive text-sm">
          {detailError}
        </div>
      ) : null}

      {currentDetail ? (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">
              批次 #{currentDetail.batch.id} · {currentDetail.batch.title || "未命名"}
            </CardTitle>
            <CardDescription>
              冻结 {currentDetail.summary.total_items} 题 · 解出 {currentDetail.summary.passed_items} · 尝试{" "}
              {currentDetail.summary.attempts}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-2 text-sm">
            {currentDetail.items.map((item) => {
              const attempts = currentDetail.attempts.filter((a) => a.item_id === item.id);
              return (
                <div key={item.id} className="rounded border px-3 py-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="truncate text-xs">
                      {item.ordinal}. {item.name}
                    </span>
                    <Badge variant="outline">{statusText(item.status)}</Badge>
                  </div>
                  {attempts.map((a) => (
                    <div key={a.id} className="mt-1 text-muted-foreground text-xs">
                      第 {a.attempt_no} 次：{statusText(a.status)}
                      {a.terminal_reason ? ` · ${a.terminal_reason}` : ""}
                      {a.task_id ? ` · 任务 #${a.task_id}` : ""}
                      {a.task_id ? (
                        <a className="ml-2 underline" href={`/ctf/challenges/detail?id=${a.task_id}&tab=execution`}>
                          查看执行
                        </a>
                      ) : null}
                    </div>
                  ))}
                </div>
              );
            })}
          </CardContent>
        </Card>
      ) : null}

      {currentDetail ? <EvaluationMetricsCard batchId={currentDetail.batch.id} /> : null}

      <EvaluationCompare batches={batches.map((b) => ({ id: b.id, title: b.title }))} />
    </div>
  );
}
