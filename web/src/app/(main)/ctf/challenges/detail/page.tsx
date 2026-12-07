"use client";

import * as React from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import {
  BookOpen,
  Check,
  ChevronRight,
  Download,
  Loader2,
  Lock,
  Network,
  Paperclip,
  Play,
  RefreshCw,
  Rocket,
  Settings,
  Trash2,
  Upload,
  X,
} from "lucide-react";

import { AssetsTab } from "@/app/(main)/function/tasks/detail/_tabs/assets-tab";
import { BroadcastTab } from "@/app/(main)/function/tasks/detail/_tabs/broadcast-tab";
import { CoverageGraphTab } from "@/app/(main)/function/tasks/detail/_tabs/coverage-graph-tab";
import { FindingsTab } from "@/app/(main)/function/tasks/detail/_tabs/findings-tab";
import { GraphTab } from "@/app/(main)/function/tasks/detail/_tabs/graph-tab";
import { InterceptTab } from "@/app/(main)/function/tasks/detail/_tabs/intercept-tab";
import { OverviewTab } from "@/app/(main)/function/tasks/detail/_tabs/overview-tab";
import { ReportTab } from "@/app/(main)/function/tasks/detail/_tabs/report-tab";
import { IntelGraphWorkbench } from "@/components/ctf/intel-graph-workbench";
import { KnowledgeGraph } from "@/components/ctf/kb-graph";
import { KnowledgeSteps } from "@/components/ctf/kb-steps";
import { SolveRunSection } from "@/components/ctf/solve-run-section";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import { statusMeta } from "@/lib/status";
import type {
  CtfChallengeAggregate,
  CtfChallengeCard,
  CtfChallengeFile,
  CtfCheckpoint,
  CtfDiagnosis,
  CtfKBPack,
  CtfKBPackDetail,
  CtfScoreResponse,
  Stats,
  Task,
  TaskNode,
} from "@/lib/types";

import { AgentHubDispatchCard } from "./agent-hub-dispatch-card";
import { PlatformSummaryCard } from "./platform-summary-card";

const CATEGORIES = ["web", "pwn", "rev", "crypto", "forensics", "misc"];
const DIFFICULTIES = ["easy", "medium", "hard"];

export default function CtfChallengeDetailPage() {
  // useSearchParams 必须位于 Suspense 边界内才能静态导出。
  return (
    <React.Suspense fallback={null}>
      <CtfChallengeDetailRoute />
    </React.Suspense>
  );
}

// 静态导出（output: export）不支持动态路由，与 findings 详情页一致改用 ?id=。
// key 让同一路由换 id 时整体重挂载：授权勾选、checkpoint 选择等一次性状态不会串题。
const TAB_VALUES = new Set(["overview", "execution", "intel", "demo", "graph", "files", "settings"]);
const EXEC_SUB_TABS = [
  { value: "runs", label: "派发与实时会话" },
  { value: "overview", label: "任务总览" },
  { value: "graph", label: "探索链路" },
  { value: "broadcast", label: "播报板" },
  { value: "findings", label: "发现" },
  { value: "assets", label: "测试资产" },
  { value: "coverage", label: "资产覆盖图" },
  { value: "intercept", label: "拦截审批" },
  { value: "report", label: "报告" },
] as const;
const EXEC_SUB_VALUES = new Set<string>(EXEC_SUB_TABS.map((t) => t.value));

function CtfChallengeDetailRoute() {
  const searchParams = useSearchParams();
  const taskId = searchParams.get("id") ?? "";
  const tab = searchParams.get("tab") ?? "";
  const runParam = searchParams.get("session") ?? "";
  const nodeParam = searchParams.get("node") ?? "";
  const subParam = searchParams.get("sub") ?? "";
  return (
    <CtfChallengeDetailContent
      key={taskId}
      taskId={taskId}
      initialTab={TAB_VALUES.has(tab) ? tab : "overview"}
      initialSessionId={runParam}
      initialIntelNodeId={nodeParam || null}
      initialExecSub={EXEC_SUB_VALUES.has(subParam) ? subParam : "runs"}
    />
  );
}

function CtfChallengeDetailContent({
  taskId,
  initialTab,
  initialSessionId,
  initialIntelNodeId,
  initialExecSub,
}: {
  taskId: string;
  initialTab: string;
  initialSessionId: string;
  initialIntelNodeId: string | null;
  initialExecSub: string;
}) {
  const [agg, setAgg] = React.useState<CtfChallengeAggregate | null>(null);
  const [files, setFiles] = React.useState<CtfChallengeFile[]>([]);
  const [score, setScore] = React.useState<CtfScoreResponse | null>(null);
  const [diag, setDiag] = React.useState<CtfDiagnosis | null>(null);
  const [review, setReview] = React.useState<CtfDiagnosis | null>(null);
  const [reviewError, setReviewError] = React.useState("");
  const [error, setError] = React.useState("");
  const [notice, setNotice] = React.useState("");
  const [busy, setBusy] = React.useState("");
  const [authorized, setAuthorized] = React.useState(false);
  const [startEngine, setStartEngine] = React.useState(false);
  const [selectedCp, setSelectedCp] = React.useState("");
  const [flagInput, setFlagInput] = React.useState("");
  const [confirmL4, setConfirmL4] = React.useState(false);
  const [tab, setTab] = React.useState(initialTab);
  const [execSub, setExecSub] = React.useState(initialExecSub);
  const [intelNodeId, setIntelNodeId] = React.useState<string | null>(initialIntelNodeId);
  const [packs, setPacks] = React.useState<CtfKBPack[]>([]);
  const [packId, setPackId] = React.useState("");
  const [packDetail, setPackDetail] = React.useState<CtfKBPackDetail | null>(null);
  const [kbNotice, setKbNotice] = React.useState("");

  const load = React.useCallback(async () => {
    setError("");
    try {
      const [a, fs, sc, dg, pk] = await Promise.all([
        api.taskChallengeCard(taskId),
        api.challengeFiles(taskId),
        api.taskScore(taskId).catch(() => null),
        api.taskDiagnosis(taskId).catch(() => null),
        api.kbPacks(taskId).catch(() => [] as CtfKBPack[]),
      ]);
      setAgg(a);
      setFiles(fs);
      setScore(sc);
      setDiag(dg);
      setPacks(pk);
      // 学员只能看到已发布包；管理者优先选已发布，否则选待审阅/最新版本。
      setPackId((prev) => {
        if (prev && pk.some((p) => String(p.id) === prev)) return prev;
        const pick = pk.find((p) => p.status === "published") ?? pk.find((p) => p.status === "review") ?? pk[0];
        return pick ? String(pick.id) : "";
      });
      // 用函数式更新，避免把 selectedCp 放进 load 的依赖导致每次切 checkpoint 都整页重拉。
      setSelectedCp((prev) => {
        if (prev) return prev;
        return a.checkpoints.find((c) => !c.pass)?.id ?? a.checkpoints[0]?.id ?? "";
      });
    } catch (e) {
      setError(errorText(e));
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
  }, [load]);

  React.useEffect(() => {
    if (!packId) {
      setPackDetail(null);
      return;
    }
    let alive = true;
    void api
      .kbPack(packId)
      .then((d) => {
        if (alive) setPackDetail(d);
      })
      .catch(() => {
        if (alive) setPackDetail(null);
      });
    return () => {
      alive = false;
    };
  }, [packId]);

  // 提取在后台跑（分钟级），用 3 秒的 interval 轮询；状态离开 extracting 自动停。
  const extracting = packs.some((p) => p.status === "extracting");
  React.useEffect(() => {
    if (!extracting) return;
    const timer = window.setInterval(() => {
      void api
        .kbPacks(taskId)
        .then((pk) => {
          setPacks(pk);
          const active = pk.find((p) => p.status === "review" || p.status === "published" || p.status === "failed");
          if (active) {
            setPackId(String(active.id));
            // 详情在提取开始时是空步骤；状态落定后主动重取一次。
            if (active.status !== "extracting") {
              void api
                .kbPack(String(active.id))
                .then((d) => setPackDetail(d))
                .catch(() => {
                  /* 包可能刚被替换，下一次刷新再取 */
                });
            }
          }
        })
        .catch(() => {
          /* 下一轮再试 */
        });
    }, 3000);
    return () => window.clearInterval(timer);
  }, [extracting, taskId]);

  const generatePack = async () => {
    setBusy("kb");
    setKbNotice("");
    try {
      const res = await api.generateKBPack(taskId);
      setPackId(String(res.pack_id));
      setKbNotice("已开始后台提取知识包，通常 1–3 分钟；完成后在这里审阅。");
      setTab("demo");
      await load();
    } catch (e) {
      setKbNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const dispatch = async () => {
    if (!agg) return;
    setBusy("dispatch");
    setNotice("");
    // 已登记派发后再点，含义就是「启动引擎」，不再看勾选框。
    const wantEngine = agg.mode === "coach" ? (agg.challenge.dispatched_at ? true : startEngine) : true;
    try {
      const res = await api.startTask(taskId, {
        start_engine: wantEngine,
        target_authorized: authorized,
      });
      // 授权是「本次派发」的一次性确认，成功后立刻复位。
      setAuthorized(false);
      setNotice(res.engine_started ? "已派发并启动引擎" : "已登记派发（引擎未启动）");
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const generate = async (level: number) => {
    setBusy(`hint-${level}`);
    setNotice("");
    try {
      await api.generateHint(taskId, {
        level,
        checkpoint_id: selectedCp || undefined,
        confirm_l4: level === 4,
      });
      setNotice(`已生成并释放 L${level} 提示`);
      if (level === 4) setConfirmL4(false);
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const reviewDiagnosis = async () => {
    setBusy("diag-review");
    setReviewError("");
    try {
      setReview(await api.reviewDiagnosis(taskId));
    } catch (e) {
      setReviewError(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const upload = async (f: File | null) => {
    if (!f) return;
    setBusy("upload");
    setNotice("");
    try {
      await api.uploadChallengeFile(taskId, f);
      setNotice(`已上传 ${f.name}`);
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const runProbe = async (cp: CtfCheckpoint) => {
    setBusy(cp.id);
    setNotice("");
    try {
      const res = await api.runProbe(taskId, cp.id);
      setNotice(res.pass ? `✓ ${cp.id} 已通过` : `✗ ${cp.id} 未通过：${res.error || "条件不满足"}`);
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  // 人工验证：把候选 flag 交给 flag_match 探针裁决。所有可访问本题的人都能用，
  // 自动验证模式下也保留作为兜底。
  const submitFlag = async (checkpointId: string) => {
    const value = flagInput.trim();
    if (!value) {
      setNotice("请输入要验证的 flag");
      return;
    }
    setBusy("submit-flag");
    setNotice("");
    try {
      const res = await api.runProbe(taskId, checkpointId, value);
      setNotice(res.pass ? "✓ flag 已通过" : `✗ flag 未通过：${res.error || "哈希不匹配"}`);
      if (res.pass) setFlagInput("");
      await load();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  // 只有首次加载失败才整页报错；已有内容后的刷新失败走下方横幅，不丢已加载的聚合。
  if (!agg && error) {
    return (
      <div className="p-6">
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
        <Button className="mt-3" size="sm" variant="outline" onClick={() => void load()}>
          重试
        </Button>
      </div>
    );
  }
  if (!agg) {
    return (
      <div className="flex items-center gap-2 p-6 text-muted-foreground text-sm">
        <Loader2 className="size-4 animate-spin" /> 加载中…
      </div>
    );
  }

  const { task, challenge, checkpoints, hint_gate: gate, hints } = agg;
  const flagCheckpoint = checkpoints.find((c) => c.probe_type === "flag_match");
  const verifyMode = challenge.verify_mode === "auto" ? "auto" : "manual";
  const hit = checkpoints.filter((c) => c.pass).length;
  const dispatched = Boolean(challenge.dispatched_at);
  // 派发并启动后 status 离开 created；「仅登记派发」仍停在 created，此时还能编辑。
  const started = task.status !== "created";
  const terminal = task.status === "done" || task.status === "failed" || task.status === "timeout";
  const ctfMode = agg.mode === "solve" || agg.mode === "coach";
  const canGenerateKB =
    agg.can_manage && ctfMode && checkpoints.length > 0 && checkpoints.every((c) => c.pass) && !extracting;
  const graphNodes = packDetail
    ? packDetail.nodes.map((n) => {
        const pn = packDetail.pack_nodes.find((p) => p.node_id === n.id);
        return { ...n, role: pn?.role, step_nos: pn?.step_nos };
      })
    : [];

  return (
    <div className="flex flex-col gap-6 p-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <h1 className="font-semibold text-2xl">{task.name || task.description}</h1>
          <p className="mt-1 text-muted-foreground text-sm">{task.goal}</p>
          <div className="mt-2 flex flex-wrap items-center gap-2">
            <StatusBadge domain="mode" value={agg.mode} />
            <Badge variant="outline">{challenge.category || "未分类"}</Badge>
            {challenge.difficulty ? <StatusBadge domain="difficulty" value={challenge.difficulty} /> : null}
            <StatusBadge domain="task" value={task.status} dot />
            <span className="text-muted-foreground text-xs">
              验证：{verifyMode === "auto" ? "自动" : "人工"}
              {challenge.hint_mode ? ` · ${challenge.hint_mode}` : ""}
              {dispatched ? ` · 已派发于 ${challenge.dispatched_at}` : " · 未派发"}
            </span>
          </div>
        </div>
      </header>

      {error ? (
        <div className="flex items-center justify-between gap-3 rounded-md border border-destructive/40 bg-destructive/10 px-4 py-2 text-destructive text-sm">
          <span>{error}</span>
          <div className="flex gap-2">
            <Button size="sm" variant="outline" onClick={() => void load()}>
              重试
            </Button>
            <Button size="sm" variant="ghost" onClick={() => setError("")}>
              忽略
            </Button>
          </div>
        </div>
      ) : null}

      {notice ? (
        <div className="rounded-md border border-primary/30 bg-primary/10 px-4 py-3 text-sm">{notice}</div>
      ) : null}
      {kbNotice ? (
        <div className="rounded-md border border-primary/30 bg-primary/10 px-4 py-3 text-sm">{kbNotice}</div>
      ) : null}

      <Tabs value={tab} onValueChange={setTab}>
        <TabsList>
          <TabsTrigger value="overview">概览</TabsTrigger>
          <TabsTrigger value="execution">执行</TabsTrigger>
          {agg.mode === "solve" ? <TabsTrigger value="intel">情报链</TabsTrigger> : null}
          <TabsTrigger value="demo">解题演示</TabsTrigger>
          <TabsTrigger value="graph">知识图</TabsTrigger>
          <TabsTrigger value="files">
            <Paperclip className="mr-1 size-3.5" />
            工具与附件
          </TabsTrigger>
          {agg.can_manage && ctfMode ? (
            <TabsTrigger value="settings">
              <Settings className="mr-1 size-3.5" />
              题目设置
            </TabsTrigger>
          ) : null}
        </TabsList>

        <TabsContent value="overview" className="flex flex-col gap-4">
          <PlatformSummaryCard taskId={taskId} canManage={agg.can_manage && ctfMode} />
          <AgentHubDispatchCard taskId={taskId} visible={agg.can_manage && ctfMode} />
          <section className="grid gap-4 md:grid-cols-2">
            <Card>
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <Rocket className="size-4" /> 目标与派发
                </CardTitle>
                <CardDescription>远程靶机必须在 task_scope 登记；已派发后地址与模式冻结。</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2 text-sm">
                <p>
                  靶机： <span className="text-xs font-mono">{challenge.connection_info || "未填写"}</span>
                </p>
                <p>flag：{agg.has_flag ? "已设置（只存哈希）" : "未设置"}</p>
                <div className="flex flex-wrap gap-2">
                  {agg.scope.length === 0 ? (
                    <span className="text-xs text-muted-foreground">范围：仅回环地址免登记</span>
                  ) : (
                    agg.scope.map((s) => (
                      <span key={s.id} className="rounded border px-2 py-1 font-mono text-xs">
                        {s.kind}:{s.domain || s.net || s.value}
                      </span>
                    ))
                  )}
                </div>
                <div className="flex items-center gap-2">
                  <Checkbox checked={authorized} onCheckedChange={(v) => setAuthorized(v === true)} id="dt-auth" />
                  <Label htmlFor="dt-auth" className="text-sm font-normal">
                    确认该远程靶机由 CTF 平台下发并授权测试
                  </Label>
                </div>
                {agg.mode === "coach" && !dispatched ? (
                  <div className="flex items-center gap-2">
                    <Checkbox
                      checked={startEngine}
                      onCheckedChange={(v) => setStartEngine(v === true)}
                      id="dt-engine"
                    />
                    <Label htmlFor="dt-engine" className="text-sm font-normal">
                      派发时启动引擎（关闭则只登记派发）
                    </Label>
                  </div>
                ) : null}
                <div className="flex flex-wrap gap-2">
                  <Button
                    disabled={busy === "dispatch" || started || !agg.can_manage || !ctfMode}
                    onClick={() => void dispatch()}
                  >
                    {busy === "dispatch" ? <Loader2 className="size-4 animate-spin" /> : <Rocket className="size-4" />}
                    {started ? "已启动" : dispatched ? "启动引擎" : "派发"}
                  </Button>
                  {/* 编辑入口放到「题目设置」tab：已派发的题仍可补 flag / checkpoint。 */}
                  {agg.can_manage && ctfMode ? (
                    <Button variant="outline" onClick={() => setTab("settings")}>
                      <Settings className="size-4" /> 题目设置
                    </Button>
                  ) : null}
                </div>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle className="text-base">
                  checkpoint 进度 {hit}/{checkpoints.length}
                </CardTitle>
                <CardDescription>绿色 = 最近一次探针通过。判定只由确定性探针裁决。</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2">
                {flagCheckpoint ? (
                  <div className="rounded-md border border-dashed bg-muted/30 px-3 py-2">
                    <Label htmlFor="dt-flag" className="text-sm">
                      提交 flag（人工验证）
                    </Label>
                    <div className="mt-2 flex gap-2">
                      <Input
                        id="dt-flag"
                        value={flagInput}
                        onChange={(e) => setFlagInput(e.target.value)}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") void submitFlag(flagCheckpoint.id);
                        }}
                        placeholder="flag{...}"
                        className="font-mono text-sm"
                      />
                      <Button
                        size="sm"
                        disabled={busy === "submit-flag" || !flagInput.trim()}
                        onClick={() => void submitFlag(flagCheckpoint.id)}
                      >
                        {busy === "submit-flag" ? <Loader2 className="size-4 animate-spin" /> : null}
                        验证
                      </Button>
                    </div>
                    <p className="mt-1 text-xs text-muted-foreground">
                      交给 flag_match 探针比对哈希；
                      {verifyMode === "auto" ? "worker 也会自动提交一次。" : "本模式的 checkpoint 由人工提交。"}
                    </p>
                  </div>
                ) : null}
                {checkpoints.length === 0 ? (
                  <p className="text-sm text-muted-foreground">本题还没有定义 checkpoint。</p>
                ) : (
                  checkpoints.map((cp) => (
                    <div key={cp.id} className="flex items-center justify-between gap-3 rounded-md border px-3 py-2">
                      <div className="flex items-center gap-2 text-sm">
                        {cp.pass ? (
                          <Check className="size-4 text-emerald-600" />
                        ) : (
                          <X className="size-4 text-muted-foreground" />
                        )}
                        <span className="font-mono text-xs">{cp.id}</span>
                        <span>{cp.title}</span>
                        {cp.probe_type ? <span className="text-xs text-muted-foreground">{cp.probe_type}</span> : null}
                      </div>
                      {/* flag_match 需要候选值，走上方的人工提交框，避免空跑必然失败。 */}
                      {cp.probe_type === "flag_match" ? null : (
                        <Button size="sm" variant="outline" disabled={busy === cp.id} onClick={() => void runProbe(cp)}>
                          {busy === cp.id ? <Loader2 className="size-3 animate-spin" /> : <Play className="size-3" />}
                          跑探针
                        </Button>
                      )}
                    </div>
                  ))
                )}
              </CardContent>
            </Card>
          </section>

          {agg.mode === "coach" ? (
            <Card>
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <Lock className="size-4" /> 教练提示
                </CardTitle>
                <CardDescription>
                  逐级解锁；L4 需显式确认且 CCI 封顶 40。提示由教练 agent 生成，不允许包含 flag。
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-3">
                <div className="flex flex-wrap items-center gap-2">
                  <Select value={selectedCp} onValueChange={setSelectedCp}>
                    <SelectTrigger className="w-56">
                      <SelectValue placeholder="选择 checkpoint" />
                    </SelectTrigger>
                    <SelectContent>
                      {checkpoints.map((cp) => (
                        <SelectItem key={cp.id} value={cp.id}>
                          {cp.id} · {cp.title}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <span className="text-sm">
                    当前最高 <span className="font-semibold">L{gate.max_level}</span> · 已用{" "}
                    <span className="font-semibold">
                      {gate.used}/{gate.budget}
                    </span>
                    {gate.exhausted ? (
                      <span className="ml-2 text-amber-600 dark:text-amber-400">预算已用尽</span>
                    ) : null}
                  </span>
                </div>
                <div className="flex items-center gap-2">
                  <Checkbox checked={confirmL4} onCheckedChange={(v) => setConfirmL4(v === true)} id="dt-l4" />
                  <Label htmlFor="dt-l4" className="text-sm font-normal">
                    我确认要看 L4（具体操作；CCI 封顶 40）
                  </Label>
                </div>
                <div className="flex flex-wrap gap-2">
                  {[1, 2, 3, 4].map((lv) => {
                    const next = lv === gate.max_level + 1;
                    const already = lv <= gate.max_level;
                    const disabled =
                      !next ||
                      busy === `hint-${lv}` ||
                      terminal ||
                      gate.exhausted ||
                      (lv === 4 && !confirmL4) ||
                      // 后端要求已派发且有 checkpoint 才生成提示。
                      !dispatched ||
                      checkpoints.length === 0;
                    return (
                      <Button
                        key={lv}
                        size="sm"
                        variant={next ? "default" : "outline"}
                        disabled={disabled}
                        onClick={() => void generate(lv)}
                      >
                        <HintLevelIcon busy={busy === `hint-${lv}`} unlocked={already} />L{lv}
                      </Button>
                    );
                  })}
                </div>
                {!dispatched ? <p className="text-xs text-muted-foreground">先完成派发，提示才会解锁。</p> : null}
                {diag ? (
                  <p className="text-xs text-muted-foreground">
                    卡点类型：{diag.type} · {diag.label}
                    {diag.evidence[0] ? `（依据轨迹第 ${diag.evidence[0].seq} 行）` : ""}
                  </p>
                ) : null}
                {diag?.type === "unknown" ? (
                  <div className="flex flex-col gap-1">
                    <div className="flex items-center gap-2">
                      <Button
                        size="sm"
                        variant="outline"
                        disabled={busy === "diag-review"}
                        onClick={() => void reviewDiagnosis()}
                      >
                        {busy === "diag-review" ? "复核中…" : "LLM 复核"}
                      </Button>
                      {reviewError ? <span className="text-xs text-destructive">{reviewError}</span> : null}
                    </div>
                    {review ? (
                      <p className="text-xs text-muted-foreground">
                        LLM 复核：{review.type} · {review.label}
                        {review.evidence[0] ? `（依据轨迹第 ${review.evidence[0].seq} 行）` : ""} —— {review.advice}
                      </p>
                    ) : null}
                  </div>
                ) : null}
                <div className="flex flex-col gap-2">
                  {hints.length === 0 ? (
                    <p className="text-sm text-muted-foreground">还没有生成过提示。</p>
                  ) : (
                    hints.map((h) => (
                      <div key={h.id} className="rounded-md border px-3 py-2 text-sm">
                        <div className="flex items-center justify-between text-xs text-muted-foreground">
                          <span>
                            L{h.level} · 绑定 {h.unlocks.join(", ")}
                          </span>
                          <span>{h.created_at}</span>
                        </div>
                        <p className="mt-1 whitespace-pre-wrap">{h.text}</p>
                      </div>
                    ))
                  )}
                </div>
                {score ? (
                  <p className="text-xs text-muted-foreground">
                    CCI {score.score.cci} / 100 · H {score.score.hints_used}/{score.score.hint_budget}
                    {score.score.capped ? "（已封顶 40）" : ""}
                  </p>
                ) : null}
              </CardContent>
            </Card>
          ) : null}
        </TabsContent>

        <TabsContent value="execution" className="flex flex-col gap-4">
          {/* 第二行二级 Tab 栏：将原任务视图所有页面内嵌在「执行」下方，按需挂载不留残留 SSE。 */}
          {tab === "execution" ? (
            <>
              {agg.can_manage ? (
                <div className="flex flex-wrap items-center gap-1 rounded-lg border bg-muted/30 p-1">
                  {EXEC_SUB_TABS.map((sub) => (
                    <Button
                      key={sub.value}
                      size="sm"
                      variant={execSub === sub.value ? "default" : "ghost"}
                      className="h-7 px-2.5 text-xs"
                      onClick={() => {
                        setExecSub(sub.value);
                        if (typeof window !== "undefined") {
                          const u = new URL(window.location.href);
                          u.searchParams.set("tab", "execution");
                          u.searchParams.set("sub", sub.value);
                          window.history.replaceState(null, "", u.toString());
                        }
                      }}
                    >
                      {sub.label}
                    </Button>
                  ))}
                </div>
              ) : null}

              {!agg.can_manage || execSub === "runs" ? (
                <SolveRunSection
                  taskID={taskId}
                  taskStatus={task.status}
                  canManage={agg.can_manage && ctfMode}
                  initialSessionId={initialSessionId}
                  onJumpToIntelNode={
                    agg.mode === "solve"
                      ? (nodeId) => {
                          setIntelNodeId(nodeId ?? null);
                          setTab("intel");
                          if (typeof window !== "undefined") {
                            const u = new URL(window.location.href);
                            u.searchParams.set("tab", "intel");
                            if (nodeId) u.searchParams.set("node", nodeId);
                            else u.searchParams.delete("node");
                            window.history.replaceState(null, "", u.toString());
                          }
                        }
                      : undefined
                  }
                />
              ) : null}
              {agg.can_manage && execSub === "overview" ? <EmbeddedOverviewTab taskId={taskId} /> : null}
              {agg.can_manage && execSub === "graph" ? <GraphTab taskId={taskId} /> : null}
              {agg.can_manage && execSub === "broadcast" ? <BroadcastTab taskId={taskId} /> : null}
              {agg.can_manage && execSub === "findings" ? <FindingsTab taskId={taskId} /> : null}
              {agg.can_manage && execSub === "assets" ? <AssetsTab taskId={taskId} /> : null}
              {agg.can_manage && execSub === "coverage" ? (
                <CoverageGraphTab taskId={taskId} coverageEnabled={task.coverage_enabled} />
              ) : null}
              {agg.can_manage && execSub === "intercept" ? <InterceptTab taskId={taskId} /> : null}
              {agg.can_manage && execSub === "report" ? <ReportTab taskId={taskId} /> : null}
            </>
          ) : null}
        </TabsContent>

        {agg.mode === "solve" ? (
          <TabsContent value="intel" className="flex flex-col gap-4">
            {tab === "intel" ? (
              <IntelGraphWorkbench
                taskId={taskId}
                focusNodeId={intelNodeId}
                onSelectNodeChange={(nid) => {
                  setIntelNodeId(nid);
                  if (typeof window !== "undefined") {
                    const u = new URL(window.location.href);
                    u.searchParams.set("tab", "intel");
                    if (nid) u.searchParams.set("node", nid);
                    else u.searchParams.delete("node");
                    window.history.replaceState(null, "", u.toString());
                  }
                }}
                onJumpToExecution={() => setTab("execution")}
              />
            ) : null}
          </TabsContent>
        ) : null}

        <TabsContent value="demo" className="flex flex-col gap-4">
          <PackToolbar
            packs={packs}
            packId={packId}
            onSelect={setPackId}
            canManage={agg.can_manage}
            canGenerate={canGenerateKB}
            generating={busy === "kb"}
            onGenerate={() => void generatePack()}
            onRefresh={() => void load()}
            blockReason={
              checkpoints.length === 0
                ? "本题还没有 checkpoint，无法提取知识包。"
                : !checkpoints.every((c) => c.pass)
                  ? "所有 checkpoint 通过后才能提取知识包。"
                  : ""
            }
          />
          {packDetail && (packDetail.pack.status === "published" || agg.can_manage) ? (
            <KnowledgeSteps detail={packDetail} />
          ) : (
            <Card>
              <CardContent className="flex flex-col gap-2 p-4 text-sm">
                {extracting ? (
                  <span className="flex items-center gap-2 text-muted-foreground">
                    <Loader2 className="size-4 animate-spin" /> 知识包正在后台提取（两遍 LLM +
                    确定性校验），完成后自动出现。
                  </span>
                ) : packDetail?.pack.status === "failed" ? (
                  <span className="text-destructive">提取失败：{packDetail.pack.error || "未知原因"}</span>
                ) : (
                  <span className="text-muted-foreground">
                    还没有已发布的知识包。管理者在 checkpoint 全部通过后可生成，审阅通过后学员可见。
                  </span>
                )}
              </CardContent>
            </Card>
          )}
        </TabsContent>

        <TabsContent value="graph" className="flex flex-col gap-4">
          <PackToolbar
            packs={packs}
            packId={packId}
            onSelect={setPackId}
            canManage={agg.can_manage}
            canGenerate={canGenerateKB}
            generating={busy === "kb"}
            onGenerate={() => void generatePack()}
            onRefresh={() => void load()}
            blockReason=""
          />
          <Card>
            <CardHeader className="pb-2">
              <CardTitle className="flex items-center gap-2 text-base">
                <Network className="size-4" /> 本题知识子图
              </CardTitle>
              <CardDescription>
                {packDetail ? `${graphNodes.length} 个节点 · ${packDetail.edges.length} 条关系` : "没有可展示的知识包"}
              </CardDescription>
            </CardHeader>
            <CardContent>
              <KnowledgeGraph
                nodes={graphNodes}
                edges={packDetail?.edges ?? []}
                emptyHint="知识包发布后，这里会显示本题的概念、技法与工具关系。"
                className="h-[560px]"
              />
            </CardContent>
          </Card>
          {packs.length > 0 ? (
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="text-base">版本历史</CardTitle>
                <CardDescription>同一题可以多次提取，旧版本保留用于对比。</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2">
                {packs.map((p) => (
                  <div
                    key={p.id}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm"
                  >
                    <div className="flex items-center gap-2">
                      <Badge variant={p.status === "published" ? "default" : "outline"}>{p.status}</Badge>
                      <span className="font-mono text-xs">
                        v{p.version} · #{p.id}
                      </span>
                      <span className="text-muted-foreground text-xs">{p.title || "（无标题）"}</span>
                    </div>
                    <div className="flex gap-2">
                      <Button size="sm" variant="ghost" onClick={() => setPackId(String(p.id))}>
                        查看
                      </Button>
                      {agg.can_manage ? (
                        <Button size="sm" variant="outline" asChild>
                          <Link href={`/ctf/knowledge/review?pack=${p.id}`}>审阅</Link>
                        </Button>
                      ) : null}
                    </div>
                  </div>
                ))}
              </CardContent>
            </Card>
          ) : null}
        </TabsContent>

        <TabsContent value="files" className="flex flex-col gap-4">
          <Card>
            <CardHeader>
              <CardTitle className="text-base">附件</CardTitle>
              <CardDescription>
                参考答案（answer / solve_script）只对 owner 与教练可见，且永不进入 agent 上下文。
              </CardDescription>
            </CardHeader>
            <CardContent className="flex flex-col gap-2">
              {agg.can_manage ? (
                <div className="flex items-center gap-2">
                  <Input
                    type="file"
                    disabled={busy === "upload"}
                    onChange={(e) => {
                      void upload(e.target.files?.[0] ?? null);
                      e.target.value = "";
                    }}
                  />
                  {busy === "upload" ? (
                    <Loader2 className="size-4 animate-spin" />
                  ) : (
                    <Upload className="size-4 text-muted-foreground" />
                  )}
                </div>
              ) : null}
              {files.length === 0 ? (
                <p className="text-sm text-muted-foreground">暂无附件。</p>
              ) : (
                files.map((f) => (
                  <div
                    key={f.id}
                    className="flex items-center justify-between gap-3 rounded-md border px-3 py-2 text-sm"
                  >
                    <span className="font-mono text-xs">
                      <span className="text-muted-foreground">[{f.role}]</span> {f.filename}{" "}
                      <span className="text-muted-foreground">({formatBytes(f.size_bytes)})</span>
                    </span>
                    <a className="text-primary hover:underline" href={api.challengeFileUrl(taskId, f.id)}>
                      下载
                    </a>
                  </div>
                ))
              )}
            </CardContent>
          </Card>
        </TabsContent>
        {agg.can_manage && ctfMode ? (
          <TabsContent value="settings" className="flex flex-col gap-4">
            <ChallengeSettingsPanel
              taskId={taskId}
              agg={agg}
              onSaved={() => void load()}
              onOpenOverview={() => setTab("overview")}
            />
          </TabsContent>
        ) : null}
      </Tabs>
    </div>
  );
}

function PackToolbar({
  packs,
  packId,
  onSelect,
  canManage,
  canGenerate,
  generating,
  onGenerate,
  onRefresh,
  blockReason,
}: {
  packs: CtfKBPack[];
  packId: string;
  onSelect: (id: string) => void;
  canManage: boolean;
  canGenerate: boolean;
  generating: boolean;
  onGenerate: () => void;
  onRefresh: () => void;
  blockReason: string;
}) {
  const selected = packs.find((p) => String(p.id) === packId);
  const [exporting, setExporting] = React.useState(false);
  const [exportErr, setExportErr] = React.useState("");
  const exportPack = async () => {
    setExporting(true);
    setExportErr("");
    try {
      await api.downloadKBExportZip(packId);
    } catch (e) {
      setExportErr(e instanceof Error ? e.message : String(e));
    } finally {
      setExporting(false);
    }
  };
  return (
    <Card>
      <CardContent className="flex flex-wrap items-center gap-2 p-4 text-sm">
        <BookOpen className="size-4 text-muted-foreground" />
        <Select value={packId} onValueChange={onSelect} disabled={packs.length === 0}>
          <SelectTrigger className="w-72">
            <SelectValue placeholder="还没有知识包" />
          </SelectTrigger>
          <SelectContent>
            {packs.map((p) => (
              <SelectItem key={p.id} value={String(p.id)}>
                v{p.version} · {p.status} · {p.title || `#${p.id}`}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Button size="sm" variant="outline" onClick={onRefresh}>
          <RefreshCw className="size-4" /> 刷新
        </Button>
        {canManage && selected?.status === "published" ? (
          <Button size="sm" variant="outline" disabled={exporting} onClick={() => void exportPack()}>
            {exporting ? <Loader2 className="size-4 animate-spin" /> : <Download className="size-4" />}
            导出此包
          </Button>
        ) : null}
        {canManage && packId ? (
          <Button size="sm" variant="outline" asChild>
            <Link href={`/ctf/knowledge/review?pack=${packId}`}>审阅 / 发布</Link>
          </Button>
        ) : null}
        {canManage ? (
          <Button size="sm" disabled={!canGenerate || generating} onClick={onGenerate}>
            {generating ? <Loader2 className="size-4 animate-spin" /> : <BookOpen className="size-4" />}
            生成知识包
          </Button>
        ) : null}
        {blockReason && canManage ? <span className="text-muted-foreground text-xs">{blockReason}</span> : null}
        {exportErr ? <span className="text-destructive text-xs">{exportErr}</span> : null}
      </CardContent>
    </Card>
  );
}

function ChallengeSettingsPanel({
  taskId,
  agg,
  onSaved,
  onOpenOverview,
}: {
  taskId: string;
  agg: CtfChallengeAggregate;
  onSaved: () => void;
  onOpenOverview: () => void;
}) {
  const { challenge, checkpoints } = agg;
  // 旧任务的卡片可能没有 category / difficulty，空值回退到下拉框的默认项。
  const [category, setCategory] = React.useState(challenge.category?.trim() ? challenge.category : "web");
  const [difficulty, setDifficulty] = React.useState(challenge.difficulty?.trim() ? challenge.difficulty : "easy");
  const [hintBudget, setHintBudget] = React.useState(challenge.hint_budget ?? 5);
  const [notes, setNotes] = React.useState(challenge.notes ?? "");
  const [verifyMode, setVerifyMode] = React.useState<"manual" | "auto">(challenge.verify_mode ?? "manual");
  // 回退值只是下拉框的显示默认项：没动过的字段不提交，避免把空 category/difficulty 改写成 web/easy。
  const [dirty, setDirty] = React.useState({
    category: false,
    difficulty: false,
    hintBudget: false,
    notes: false,
  });
  const [flag, setFlag] = React.useState("");
  const [busy, setBusy] = React.useState("");
  const [notice, setNotice] = React.useState("");
  // 派发后验证方式冻结，后端会回 409；这里提前禁用避免无效提交。
  const verifyFrozen = Boolean(challenge.dispatched_at);
  const hit = checkpoints.filter((c) => c.pass).length;

  const save = async () => {
    setBusy("save");
    setNotice("");
    const nextFlag = flag.trim();
    // checkpoint 不从表单提交：GET 视图混有 pass/evaluated，整块回传会静默丢掉探针定义。
    try {
      // 只提交改动过的字段：后端把空串 / 零值当作「不修改」，回传回退默认值会覆盖原始空值。
      const card: Partial<CtfChallengeCard> = {};
      if (dirty.category) card.category = category;
      if (dirty.difficulty) card.difficulty = difficulty;
      if (dirty.hintBudget) card.hint_budget = hintBudget;
      if (dirty.notes) card.notes = notes;
      if (agg.mode === "solve") card.verify_mode = verifyMode;
      await api.updateChallengeCard(taskId, {
        challenge_card: card,
        flag: nextFlag || undefined,
      });
      setFlag("");
      setDirty({ category: false, difficulty: false, hintBudget: false, notes: false });
      setNotice(nextFlag ? "已保存；flag 已同步到 flag_match checkpoint，可在「概览」提交验证。" : "已保存。");
      onSaved();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const removeCheckpoint = async (cp: CtfCheckpoint) => {
    if (!window.confirm(`删除 checkpoint「${cp.id} · ${cp.title}」？该探针的历史结果会一并删除。`)) {
      return;
    }
    setBusy(`delete-${cp.id}`);
    setNotice("");
    try {
      await api.deleteTaskCheckpoint(taskId, cp.id);
      setNotice(`已删除 ${cp.id}`);
      onSaved();
    } catch (e) {
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <Settings className="size-4" /> 基本设置
          </CardTitle>
          <CardDescription>派发后靶机地址、模式与验证方式冻结；flag 与 checkpoint 仍可修正。</CardDescription>
        </CardHeader>
        <CardContent className="grid gap-3">
          <div className="grid grid-cols-2 gap-3">
            <div className="grid gap-1.5">
              <Label>赛道</Label>
              <Select
                value={category}
                onValueChange={(v) => {
                  setCategory(v);
                  setDirty((d) => ({ ...d, category: true }));
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {CATEGORIES.map((c) => (
                    <SelectItem key={c} value={c}>
                      {c}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="grid gap-1.5">
              <Label>难度</Label>
              <Select
                value={difficulty}
                onValueChange={(v) => {
                  setDifficulty(v);
                  setDirty((d) => ({ ...d, difficulty: true }));
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {DIFFICULTIES.map((d) => (
                    <SelectItem key={d} value={d}>
                      {statusMeta("difficulty", d).label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>
          <div className="grid gap-1.5">
            <Label>提示预算</Label>
            <Input
              type="number"
              min={1}
              value={hintBudget}
              onChange={(e) => {
                setHintBudget(Number(e.target.value) || 5);
                setDirty((d) => ({ ...d, hintBudget: true }));
              }}
            />
          </div>
          {agg.mode === "solve" ? (
            <div className="grid gap-1.5">
              <Label>验证方式{verifyFrozen ? "（已派发，冻结）" : ""}</Label>
              <Select
                value={verifyMode}
                onValueChange={(v) => setVerifyMode(v as "manual" | "auto")}
                disabled={verifyFrozen}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="manual">人工提交（平台手动验证）</SelectItem>
                  <SelectItem value="auto">自动提交（worker 用 submit_flag）</SelectItem>
                </SelectContent>
              </Select>
            </div>
          ) : null}
          <div className="grid gap-1.5">
            <Label>备注</Label>
            <Input
              value={notes}
              onChange={(e) => {
                setNotes(e.target.value);
                setDirty((d) => ({ ...d, notes: true }));
              }}
            />
          </div>
          <div className="grid gap-1.5">
            <Label>重设 flag（留空不改；只存 SHA-256）</Label>
            <Input value={flag} onChange={(e) => setFlag(e.target.value)} placeholder="flag{...}" />
          </div>
          <p className="text-xs text-muted-foreground">
            当前 flag：{agg.has_flag ? "已设置" : "未设置"}。保存 flag 会自动生成或同步 flag_match
            checkpoint；靶机地址建题后不可修改。
          </p>
          <div className="flex flex-wrap gap-2">
            <Button disabled={busy === "save"} onClick={() => void save()}>
              {busy === "save" ? <Loader2 className="size-4 animate-spin" /> : null} 保存
            </Button>
            {agg.has_flag ? (
              <Button variant="outline" onClick={onOpenOverview}>
                去概览提交 flag
              </Button>
            ) : null}
          </div>
          {notice ? <p className="text-sm">{notice}</p> : null}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">
            checkpoint 列表 {hit}/{checkpoints.length}
          </CardTitle>
          <CardDescription>
            file_exists / output_matches / port_open 等自定义探针通过导入或 API 添加；这里只做删除。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {checkpoints.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              本题还没有 checkpoint。填写并保存 flag 会自动生成一条 flag_match。
            </p>
          ) : (
            checkpoints.map((cp) => (
              <div key={cp.id} className="flex items-center justify-between gap-3 rounded-md border px-3 py-2">
                <div className="flex items-center gap-2 text-sm">
                  {cp.pass ? (
                    <Check className="size-4 text-emerald-600" />
                  ) : (
                    <X className="size-4 text-muted-foreground" />
                  )}
                  <span className="font-mono text-xs">{cp.id}</span>
                  <span>{cp.title}</span>
                  {cp.probe_type ? <span className="text-xs text-muted-foreground">{cp.probe_type}</span> : null}
                </div>
                <Button
                  size="sm"
                  variant="ghost"
                  className="text-destructive"
                  disabled={busy === `delete-${cp.id}`}
                  onClick={() => void removeCheckpoint(cp)}
                >
                  {busy === `delete-${cp.id}` ? (
                    <Loader2 className="size-3 animate-spin" />
                  ) : (
                    <Trash2 className="size-3" />
                  )}
                  删除
                </Button>
              </div>
            ))
          )}
        </CardContent>
      </Card>
    </>
  );
}

/** HintLevelIcon 把三态图标从嵌套三元里抽出来，便于阅读。 */
function HintLevelIcon({ busy, unlocked }: { busy: boolean; unlocked: boolean }) {
  if (busy) return <Loader2 className="size-3 animate-spin" />;
  if (unlocked) return <Check className="size-3" />;
  return <ChevronRight className="size-3" />;
}

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

function EmbeddedOverviewTab({ taskId }: { taskId: string }) {
  const [task, setTask] = React.useState<Task | null>(null);
  const [stats, setStats] = React.useState<Stats | null>(null);
  const [intents, setIntents] = React.useState<TaskNode[]>([]);

  const reload = React.useCallback(async () => {
    try {
      const [t, s, ints] = await Promise.all([api.task(taskId), api.stats(taskId), api.intents(taskId)]);
      setTask(t);
      setStats(s);
      setIntents(ints);
    } catch {
      // 忽略瞬时拉取失败，保持当前可见状态
    }
  }, [taskId]);

  React.useEffect(() => {
    void reload();
  }, [reload]);

  const rerunIntent = React.useCallback(
    async (intentId: string) => {
      await api.rerunIntent(taskId, intentId);
      await reload();
    },
    [taskId, reload],
  );

  const rerunBlocked = React.useCallback(async () => {
    await api.rerunBlocked(taskId);
    await reload();
  }, [taskId, reload]);

  return (
    <OverviewTab
      taskId={taskId}
      task={task}
      stats={stats}
      intents={intents}
      onRerunIntent={rerunIntent}
      onRerunBlocked={rerunBlocked}
    />
  );
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
