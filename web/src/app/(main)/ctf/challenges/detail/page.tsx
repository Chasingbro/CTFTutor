"use client";

import * as React from "react";

import { useSearchParams } from "next/navigation";

import { Check, ChevronRight, Loader2, Lock, Play, X } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { CtfChallengeFile, CtfCheckpoint, CtfDiagnosis, CtfHintGate, CtfScoreResponse, Task } from "@/lib/types";

/**
 * 题目详情页（计划书 A7 / B6 / C6 / D8）。
 *
 * 一页承载四件事：题面与附件、checkpoint 进度条、hint ladder 状态与预算、CCI 评分。
 * 指导模式下探针的 observed 会被后端替换成占位，界面因此不需要再做隐藏。
 */
export default function CtfChallengeDetailPage() {
  // useSearchParams 必须位于 Suspense 边界内才能静态导出。
  return (
    <React.Suspense fallback={null}>
      <CtfChallengeDetailContent />
    </React.Suspense>
  );
}

function CtfChallengeDetailContent() {
  // 静态导出（output: export）不支持动态路由，与 findings 详情页一致改用 ?id=。
  const searchParams = useSearchParams();
  const taskId = searchParams.get("id") ?? "";

  const [task, setTask] = React.useState<Task | null>(null);
  const [checkpoints, setCheckpoints] = React.useState<CtfCheckpoint[]>([]);
  const [files, setFiles] = React.useState<CtfChallengeFile[]>([]);
  const [gate, setGate] = React.useState<CtfHintGate | null>(null);
  const [score, setScore] = React.useState<CtfScoreResponse | null>(null);
  const [diag, setDiag] = React.useState<CtfDiagnosis | null>(null);
  const [error, setError] = React.useState("");
  const [busy, setBusy] = React.useState("");
  const [notice, setNotice] = React.useState("");

  const load = React.useCallback(async () => {
    setError("");
    try {
      const [t, cps, fs, g, sc, dg] = await Promise.all([
        api.task(taskId),
        api.taskCheckpoints(taskId),
        api.challengeFiles(taskId),
        api.hintGate(taskId),
        api.taskScore(taskId).catch(() => null),
        api.taskDiagnosis(taskId).catch(() => null),
      ]);
      setTask(t);
      setCheckpoints(cps);
      setFiles(fs);
      setGate(g);
      setScore(sc);
      setDiag(dg);
    } catch (e) {
      setError(errorText(e));
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
  }, [load]);

  const runProbe = async (cp: CtfCheckpoint, value?: string) => {
    setBusy(cp.id);
    setNotice("");
    try {
      const res = await api.runProbe(taskId, cp.id, value);
      setNotice(res.pass ? `✓ ${cp.id} 已通过` : `✗ ${cp.id} 未通过：${res.error || "条件不满足"}`);
      await load();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const requestHint = async (level: number) => {
    setBusy(`hint-${level}`);
    setNotice("");
    // 每条 hint 必须绑定 checkpoint（§6.2 硬规则 2）。优先绑未命中的那一个；
    // 若已全部命中（例如复盘场景），退到 flag 或最后一个，避免空 unlocks 被后端拒。
    const pending = checkpoints.filter((c) => !c.pass).map((c) => c.id);
    const unlocks =
      pending.length > 0
        ? pending.slice(0, 1)
        : [checkpoints.find((c) => c.id === "flag")?.id ?? checkpoints[checkpoints.length - 1]?.id].filter(
            (id): id is string => Boolean(id),
          );
    if (unlocks.length === 0) {
      setNotice("本题还没有 checkpoint，无法绑定提示");
      setBusy("");
      return;
    }
    try {
      const res = await api.requestHint(taskId, {
        level,
        text: `L${level} 提示（请在教练对话中补充正文）`,
        unlocks,
        confirm_l4: level === 4,
      });
      setGate(res.gate);
      setNotice(`已释放 L${level}（绑定 ${unlocks.join(", ")}）`);
    } catch (e) {
      // 闸门的 409 带 missing / exhausted，直接展示给用户。
      setNotice(errorText(e));
    } finally {
      setBusy("");
    }
  };

  if (error) {
    return (
      <div className="p-6">
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
      </div>
    );
  }
  if (!task) {
    return (
      <div className="flex items-center gap-2 p-6 text-muted-foreground text-sm">
        <Loader2 className="size-4 animate-spin" /> 加载中…
      </div>
    );
  }

  const hit = checkpoints.filter((c) => c.pass).length;

  return (
    <div className="flex flex-col gap-6 p-6">
      <header>
        <h1 className="font-semibold text-2xl">{task.name || task.description}</h1>
        <p className="mt-1 text-muted-foreground text-sm">{task.goal}</p>
        {score ? (
          <p className="mt-2 text-sm">
            CCI <span className="font-semibold">{score.score.cci}</span> / 100 · C {score.score.c.toFixed(2)} · E{" "}
            {score.score.e.toFixed(2)} · H {score.score.hints_used}/{score.score.hint_budget}
            {score.score.capped ? <span className="ml-2 text-amber-600">（已封顶 40）</span> : null}
          </p>
        ) : (
          <p className="mt-2 text-muted-foreground text-sm">尚未评分（需要先定义 checkpoint）</p>
        )}
      </header>

      {notice ? (
        <div className="rounded-md border border-sky-400/40 bg-sky-400/10 px-4 py-3 text-sm">{notice}</div>
      ) : null}

      <section className="grid gap-4 md:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle className="text-base">
              checkpoint 进度 {hit}/{checkpoints.length}
            </CardTitle>
            <CardDescription>绿色 = 最近一次探针通过。判定只由确定性探针裁决。</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            {checkpoints.length === 0 ? (
              <p className="text-muted-foreground text-sm">本题还没有定义 checkpoint。</p>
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
                  </div>
                  <Button size="sm" variant="outline" disabled={busy === cp.id} onClick={() => void runProbe(cp)}>
                    {busy === cp.id ? <Loader2 className="size-3 animate-spin" /> : <Play className="size-3" />}
                    跑探针
                  </Button>
                </div>
              ))
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <Lock className="size-4" /> hint ladder
            </CardTitle>
            <CardDescription>逐级解锁，不能跳级；预算用尽后 CCI 封顶 40。</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <p className="text-sm">
              当前最高 <span className="font-semibold">L{gate?.max_level ?? 0}</span> · 已用{" "}
              <span className="font-semibold">
                {gate?.used ?? 0}/{gate?.budget ?? 5}
              </span>
              {(gate?.exhausted ?? false) ? <span className="ml-2 text-amber-600">预算已用尽</span> : null}
            </p>
            <div className="flex flex-wrap gap-2">
              {[1, 2, 3, 4].map((lv) => {
                const unlocked = lv <= (gate?.max_level ?? 0);
                const next = lv === (gate?.max_level ?? 0) + 1;
                return (
                  <Button
                    key={lv}
                    size="sm"
                    variant={next ? "default" : "outline"}
                    disabled={!next || busy === `hint-${lv}` || (gate?.exhausted ?? false)}
                    onClick={() => void requestHint(lv)}
                  >
                    <HintLevelIcon busy={busy === `hint-${lv}`} unlocked={unlocked} />L{lv}
                  </Button>
                );
              })}
            </div>
            {diag ? (
              <p className="text-muted-foreground text-xs">
                卡点类型：{diag.type} · {diag.label}
                {diag.evidence[0] ? `（依据轨迹第 ${diag.evidence[0].seq} 行）` : ""}
              </p>
            ) : null}
          </CardContent>
        </Card>
      </section>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">附件</CardTitle>
          <CardDescription>
            参考答案（answer / solve_script）只对 owner 与教练可见，且永不进入 agent 上下文。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {files.length === 0 ? (
            <p className="text-muted-foreground text-sm">暂无附件。</p>
          ) : (
            files.map((f) => (
              <div key={f.id} className="flex items-center justify-between gap-3 rounded-md border px-3 py-2 text-sm">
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
    </div>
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

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
