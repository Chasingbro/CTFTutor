"use client";

import * as React from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import { ArrowLeft, CheckCircle2, Loader2, RefreshCw, Save, XCircle } from "lucide-react";

import { KnowledgeGraph, kbKindMeta } from "@/components/ctf/kb-graph";
import { KBReportEditor } from "@/components/ctf/kb-report-editor";
import { isWriteupV2, ReportOverview } from "@/components/ctf/kb-steps";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { CtfKBPackDetail, CtfKBPackReport, CtfKBStep } from "@/lib/types";

const STATUS_LABEL: Record<string, string> = {
  extracting: "提取中",
  review: "待审阅",
  published: "已发布",
  failed: "提取失败",
  archived: "已驳回",
};

const EMPTY_REPORT: CtfKBPackReport = {
  goal: "",
  environment: [],
  prerequisites: [],
  plan: [],
  decisions: [],
  pitfalls: [],
  conclusion: "",
  reuse: [],
};

// 与后端 kbWriteupGateRequired 对齐：v1 模板没有整篇报告，不能走报告编辑。
function writeupGateRequired(version?: string): boolean {
  const v = (version ?? "").trim();
  if (v === "" || v === "kb-extract-v1") return false;
  const m = /^kb-extract-v(\d+)$/.exec(v);
  if (m) return Number(m[1]) >= 2;
  return true;
}

export default function CtfKnowledgeReviewPage() {
  return (
    <React.Suspense fallback={null}>
      <CtfKnowledgeReviewRoute />
    </React.Suspense>
  );
}

function CtfKnowledgeReviewRoute() {
  const searchParams = useSearchParams();
  const packId = searchParams.get("pack") ?? "";
  return <CtfKnowledgeReviewContent key={packId} packId={packId} />;
}

function StepReviewItem({
  step,
  editable,
  onChange,
}: {
  step: CtfKBStep;
  editable: boolean;
  onChange: (patch: Partial<CtfKBStep>) => void;
}) {
  const findings = step.log_findings ?? [];
  const updateFinding = (index: number, meaning: string) => {
    const next = [...findings];
    next[index] = { ...next[index], meaning };
    onChange({ log_findings: next });
  };
  return (
    <details className="rounded-md border px-3 py-2" open={step.is_key_step}>
      <summary className="cursor-pointer text-sm">
        <span className="text-muted-foreground mr-2 font-mono text-xs">#{step.step_no}</span>
        <span className="font-medium">{step.title}</span>
        {step.is_key_step ? (
          <Badge variant="outline" className="ml-2 px-1.5 py-0 text-[10px]">
            关键
          </Badge>
        ) : null}
        {step.folded ? (
          <Badge variant="outline" className="ml-1 px-1.5 py-0 text-[10px] text-muted-foreground">
            折叠
          </Badge>
        ) : null}
      </summary>
      <div className="mt-2 grid gap-1 text-xs leading-relaxed">
        {step.observation ? (
          <p>
            <span className="text-muted-foreground">观察：</span>
            {step.observation}
          </p>
        ) : null}
        {step.hypothesis ? (
          <p>
            <span className="text-muted-foreground">假设：</span>
            {step.hypothesis}
          </p>
        ) : null}
        {step.action ? (
          <p>
            <span className="text-muted-foreground">操作：</span>
            {step.action}
          </p>
        ) : null}
        {step.result ? (
          <p>
            <span className="text-muted-foreground">结果：</span>
            {step.result}
          </p>
        ) : null}
        {!editable && step.goal ? (
          <p>
            <span className="text-muted-foreground">目的：</span>
            {step.goal}
          </p>
        ) : null}
        {editable ? (
          <div className="grid gap-1">
            <Label className="text-muted-foreground text-xs">目的（可编辑）</Label>
            <Textarea rows={2} value={step.goal ?? ""} onChange={(e) => onChange({ goal: e.target.value })} />
          </div>
        ) : null}
        {step.command ? (
          <div>
            <p className="text-muted-foreground">命令 / 请求：</p>
            <pre className="overflow-x-auto rounded bg-muted/40 p-2 font-mono text-[11px]">{step.command}</pre>
          </div>
        ) : null}
        {findings.map((f, i) => (
          <div key={i} className="rounded border px-2 py-1">
            {f.line ? (
              <pre className="overflow-x-auto whitespace-pre-wrap font-mono text-[11px]">{f.line}</pre>
            ) : null}
            {editable ? (
              <div className="grid gap-1">
                <Label className="text-muted-foreground text-xs">日志解读</Label>
                <Textarea rows={2} value={f.meaning} onChange={(e) => updateFinding(i, e.target.value)} />
              </div>
            ) : (
              <p className="text-muted-foreground">解读：{f.meaning}</p>
            )}
          </div>
        ))}
        {step.log_full ? (
          <details className="rounded border px-2 py-1">
            <summary className="cursor-pointer text-muted-foreground">
              完整日志{step.log_truncated ? "（已截断）" : ""}
            </summary>
            <pre className="mt-1 max-h-60 overflow-auto rounded bg-muted/40 p-2 font-mono text-[11px]">
              {step.log_full}
            </pre>
          </details>
        ) : null}
        {!editable && step.decision ? (
          <p>
            <span className="text-muted-foreground">判断与下一步：</span>
            {step.decision}
          </p>
        ) : null}
        {editable ? (
          <div className="grid gap-1">
            <Label className="text-muted-foreground text-xs">判断与下一步（可编辑）</Label>
            <Textarea rows={2} value={step.decision ?? ""} onChange={(e) => onChange({ decision: e.target.value })} />
          </div>
        ) : null}
        {editable ? (
          <label className="flex items-center gap-2 pt-1 text-xs">
            <input
              type="checkbox"
              checked={step.folded}
              onChange={(e) => onChange({ folded: e.target.checked })}
            />
            折叠此步（学员需手动展开）
          </label>
        ) : null}
        {step.prediction_prompt ? (
          <p>
            <span className="text-muted-foreground">预测题：</span>
            {step.prediction_prompt}（参考：{step.prediction_answer || "无"}）
          </p>
        ) : null}
        <p className="flex flex-wrap gap-1.5 pt-1">
          {step.tool_node_id ? <Badge variant="secondary">工具 {step.tool_node_id}</Badge> : null}
          {step.concept_ids.map((c) => (
            <Badge key={c} variant="secondary">
              {c}
            </Badge>
          ))}
          {step.activity_ids.length ? (
            <Badge variant="outline">轨迹 {step.activity_ids.map((a) => `#${a}`).join(" ")}</Badge>
          ) : (
            <Badge variant="destructive">缺少轨迹证据</Badge>
          )}
        </p>
      </div>
    </details>
  );
}

function CtfKnowledgeReviewContent({ packId }: { packId: string }) {
  const [detail, setDetail] = React.useState<CtfKBPackDetail | null>(null);
  const [title, setTitle] = React.useState("");
  const [summary, setSummary] = React.useState("");
  const [report, setReport] = React.useState<CtfKBPackReport | null>(null);
  const [steps, setSteps] = React.useState<CtfKBStep[]>([]);
  const [notes, setNotes] = React.useState("");
  const [busy, setBusy] = React.useState("");
  const [error, setError] = React.useState("");
  const [issues, setIssues] = React.useState<string[]>([]);
  const [notice, setNotice] = React.useState("");
  const [conflict, setConflict] = React.useState(false);

  const load = React.useCallback(async () => {
    if (!packId) {
      setError("缺少 pack 参数");
      return;
    }
    setError("");
    try {
      const d = await api.kbPack(packId);
      setDetail(d);
      setTitle(d.pack.title);
      setSummary(d.pack.summary);
      setReport(d.pack.report ?? null);
      setSteps(d.steps);
      setConflict(false);
    } catch (e) {
      setError(errorText(e));
    }
  }, [packId]);

  React.useEffect(() => {
    void load();
  }, [load]);

  const save = async () => {
    setBusy("save");
    setError("");
    setIssues([]);
    setNotice("");
    setConflict(false);
    try {
      const body: Parameters<typeof api.patchKBPack>[1] = {
        title,
        summary,
        steps,
        expected_updated_at: detail?.pack.updated_at,
      };
      if (report) body.report = report;
      await api.patchKBPack(packId, body);
      setNotice("已保存");
      await load();
    } catch (e) {
      if ((e as { status?: number }).status === 409) {
        setConflict(true);
      } else {
        setError(errorText(e));
        setIssues((e as { issues?: string[] }).issues ?? []);
      }
    } finally {
      setBusy("");
    }
  };

  const refresh = async () => {
    setBusy("refresh");
    await load();
    setBusy("");
  };

  const updateStep = (stepNo: number, patch: Partial<CtfKBStep>) => {
    setSteps((prev) => prev.map((s) => (s.step_no === stepNo ? { ...s, ...patch } : s)));
  };

  const review = async (action: "publish" | "reject") => {
    setBusy(action);
    setError("");
    setIssues([]);
    setNotice("");
    try {
      const res = await api.reviewKBPack(packId, action, notes);
      setNotice(action === "publish" ? "已发布，学员现在可以看到这个知识包" : "已驳回，包被归档");
      if (res.status) {
        await load();
      }
    } catch (e) {
      setError(errorText(e));
      setIssues((e as { issues?: string[] }).issues ?? []);
    } finally {
      setBusy("");
    }
  };

  if (error && !detail) {
    return (
      <div className="flex flex-col gap-3 p-6">
        <BackLink />
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
      </div>
    );
  }
  if (!detail) {
    return (
      <div className="flex items-center gap-2 p-6 text-muted-foreground text-sm">
        <Loader2 className="size-4 animate-spin" /> 加载知识包…
      </div>
    );
  }

  const { pack, nodes, pack_nodes, edges } = detail;
  const writeup = isWriteupV2(pack.report);
  const canEditContent = pack.status === "review" && writeupGateRequired(pack.prompt_version);
  const graphNodes = nodes.map((n) => {
    const pn = pack_nodes.find((p) => p.node_id === n.id);
    return { ...n, role: pn?.role, step_nos: pn?.step_nos };
  });
  const introduced = pack_nodes.filter((p) => p.role === "introduced").length;
  const canReview = pack.status === "review";

  return (
    <div className="flex flex-col gap-6 p-6">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <BackLink />
        <div className="flex items-center gap-2">
          <Button variant="outline" asChild>
            <Link href={`/ctf/challenges/detail?id=${pack.task_id}`}>打开题目</Link>
          </Button>
        </div>
      </div>

      {conflict ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-400/40 bg-amber-400/10 px-4 py-3 text-sm">
          <span>知识包已被其他人修改，本地编辑没有保存。刷新会丢弃当前改动。</span>
          <Button size="sm" variant="outline" disabled={busy === "refresh"} onClick={() => void refresh()}>
            {busy === "refresh" ? <Loader2 className="size-4 animate-spin" /> : <RefreshCw className="size-4" />}
            刷新
          </Button>
        </div>
      ) : null}
      {notice ? (
        <div className="rounded-md border border-emerald-400/40 bg-emerald-400/10 px-4 py-3 text-sm">{notice}</div>
      ) : null}
      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
          {issues.length > 0 ? (
            <ul className="mt-2 list-disc pl-5">
              {issues.map((s, i) => (
                <li key={i}>{s}</li>
              ))}
            </ul>
          ) : null}
        </div>
      ) : null}

      <header>
        <h1 className="font-semibold text-2xl">{pack.title || `知识包 #${pack.id}`}</h1>
        <p className="mt-1 flex flex-wrap items-center gap-2 text-muted-foreground text-sm">
          <Badge variant={pack.status === "published" ? "default" : "outline"}>
            {STATUS_LABEL[pack.status] ?? pack.status}
          </Badge>
          <span className="font-mono text-xs">
            pack #{pack.id} · v{pack.version}
          </span>
          <span className="text-xs">任务 #{pack.task_id}</span>
          {pack.model ? <span className="text-xs">模型 {pack.model}</span> : null}
          {pack.prompt_version ? <span className="text-xs">提示词 {pack.prompt_version}</span> : null}
        </p>
        {pack.error ? <p className="mt-1 text-destructive text-xs">失败原因：{pack.error}</p> : null}
        {pack.review_notes ? <p className="mt-1 text-xs">审阅备注：{pack.review_notes}</p> : null}
      </header>

      {canEditContent ? (
        <KBReportEditor
          key={`${pack.id}-${pack.updated_at}`}
          value={report ?? EMPTY_REPORT}
          onChange={setReport}
        />
      ) : writeup && pack.report ? (
        <ReportOverview report={pack.report} />
      ) : null}

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">标题与摘要</CardTitle>
          <CardDescription>
            摘要会出现在题库和知识包列表里；保存会同时提交报告与步骤编辑，不改变状态。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <div className="grid gap-1.5">
            <Label>标题</Label>
            <Input value={title} onChange={(e) => setTitle(e.target.value)} />
          </div>
          <div className="grid gap-1.5">
            <Label>摘要</Label>
            <Textarea value={summary} onChange={(e) => setSummary(e.target.value)} rows={3} />
          </div>
          <div>
            <Button size="sm" variant="outline" disabled={busy === "save"} onClick={() => void save()}>
              {busy === "save" ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}
              保存
            </Button>
          </div>
        </CardContent>
      </Card>

      <div className="grid gap-3 md:grid-cols-4">
        <Stat label="步骤" value={`${steps.length}`} hint={`关键 ${steps.filter((s) => s.is_key_step).length}`} />
        <Stat label="节点" value={`${nodes.length}`} hint={`本题引入 ${introduced}`} />
        <Stat label="关系" value={`${edges.length}`} hint="uses 需要轨迹证据" />
        <Stat
          label="轨迹引用"
          value={`${new Set(steps.flatMap((s) => s.activity_ids)).size}`}
          hint="去重后的 activity 数"
        />
      </div>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">步骤（{steps.length}）</CardTitle>
          <CardDescription>每条都要能追到 activity；缺证据的步骤会在发布校验时被拒。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {steps.map((s) => (
            <StepReviewItem
              key={s.step_no}
              step={s}
              editable={canEditContent}
              onChange={(patch) => updateStep(s.step_no, patch)}
            />
          ))}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">本题子图</CardTitle>
          <CardDescription>
            {nodes.length} 个节点 · {edges.length} 条关系
          </CardDescription>
        </CardHeader>
        <CardContent>
          <KnowledgeGraph nodes={graphNodes} edges={edges} emptyHint="没有节点" className="h-[420px]" />
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">节点清单</CardTitle>
          <CardDescription>introduced = 本题首次引入；used = 复用已有节点。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {nodes.map((n) => {
            const meta = kbKindMeta[n.kind] ?? kbKindMeta.concept;
            const pn = pack_nodes.find((p) => p.node_id === n.id);
            return (
              <div
                key={n.id}
                className="flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm"
              >
                <div className="flex min-w-0 items-center gap-2">
                  <span className={`flex size-5 shrink-0 items-center justify-center rounded ${meta.iconBg}`}>
                    <meta.icon className="size-3 text-white" />
                  </span>
                  <Link
                    href={`/ctf/knowledge/detail?id=${encodeURIComponent(n.id)}`}
                    className="truncate font-medium hover:underline"
                  >
                    {n.name}
                  </Link>
                  <span className="text-muted-foreground font-mono text-xs">{n.id}</span>
                  <Badge variant="outline" className="px-1.5 py-0 text-[10px]">
                    {meta.label}
                  </Badge>
                  <Badge
                    variant={pn?.role === "introduced" ? "default" : "secondary"}
                    className="px-1.5 py-0 text-[10px]"
                  >
                    {pn?.role === "introduced" ? "本题引入" : "复用"}
                  </Badge>
                </div>
                <span className="text-muted-foreground text-xs">
                  {pn?.step_nos?.length ? `步骤 ${pn.step_nos.join("、")}` : "无步骤关联"}
                </span>
              </div>
            );
          })}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">发布审阅</CardTitle>
          <CardDescription>
            {canReview
              ? "发布前会重跑确定性校验（轨迹证据、脱敏、teaching 完整度）。通过后学员可见。"
              : `当前状态为 ${STATUS_LABEL[pack.status] ?? pack.status}，不可再次审阅。`}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <div className="grid gap-1.5">
            <Label>审阅备注（可选）</Label>
            <Textarea value={notes} onChange={(e) => setNotes(e.target.value)} rows={2} />
          </div>
          <div className="flex gap-2">
            <Button disabled={!canReview || busy !== ""} onClick={() => void review("publish")}>
              {busy === "publish" ? <Loader2 className="size-4 animate-spin" /> : <CheckCircle2 className="size-4" />}
              通过并发布
            </Button>
            <Button variant="destructive" disabled={!canReview || busy !== ""} onClick={() => void review("reject")}>
              {busy === "reject" ? <Loader2 className="size-4 animate-spin" /> : <XCircle className="size-4" />}
              驳回
            </Button>
          </div>
        </CardContent>
      </Card>
    </div>
  );
}

function Stat({ label, value, hint }: { label: string; value: string; hint: string }) {
  return (
    <div className="rounded-lg border px-4 py-3">
      <p className="text-muted-foreground text-xs">{label}</p>
      <p className="font-semibold text-2xl">{value}</p>
      <p className="text-muted-foreground text-xs">{hint}</p>
    </div>
  );
}

function BackLink() {
  return (
    <Button variant="ghost" size="sm" asChild>
      <Link href="/ctf/knowledge">
        <ArrowLeft className="size-4" /> 返回知识库
      </Link>
    </Button>
  );
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
