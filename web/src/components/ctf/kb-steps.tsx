"use client";

import * as React from "react";

import Link from "next/link";

import { BookOpen, Check, ChevronDown, ChevronRight, Eye, Lightbulb, Terminal, Wrench } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Progress } from "@/components/ui/progress";
import { Textarea } from "@/components/ui/textarea";
import type { CtfKBPackDetail, CtfKBStep } from "@/lib/types";
import { cn } from "@/lib/utils";

const readKey = (packId: number) => `ctfkb:read:${packId}`;
const recapKey = (packId: number) => `ctfkb:recap:${packId}`;

function loadRead(packId: number): Set<number> {
  try {
    const raw = window.localStorage.getItem(readKey(packId));
    const arr: unknown = raw ? JSON.parse(raw) : [];
    return new Set(Array.isArray(arr) ? arr.filter((v): v is number => typeof v === "number") : []);
  } catch {
    return new Set();
  }
}

function storeRead(packId: number, read: Set<number>) {
  try {
    window.localStorage.setItem(readKey(packId), JSON.stringify([...read]));
  } catch {
    /* 隐私模式下不可写：仅在本次会话内生效 */
  }
}

export function loadRecap(packId: number): string {
  try {
    return window.localStorage.getItem(recapKey(packId)) ?? "";
  } catch {
    return "";
  }
}

function StepRow({
  step,
  packId,
  read,
  onToggleRead,
}: {
  step: CtfKBStep;
  packId: number;
  read: Set<number>;
  onToggleRead: (no: number) => void;
}) {
  const [open, setOpen] = React.useState(!step.folded);
  const [revealed, setRevealed] = React.useState(false);
  const isRead = read.has(step.step_no);
  const foldable = step.folded && step.is_key_step !== true;

  return (
    <div
      className={cn(
        "rounded-lg border",
        isRead ? "border-emerald-300/60 bg-emerald-50/40 dark:border-emerald-800/50 dark:bg-emerald-950/20" : "bg-card",
      )}
    >
      <div className="flex items-start gap-2 px-3 py-2.5">
        <button
          type="button"
          aria-label={isRead ? "标记为未读" : "标记为已读"}
          onClick={() => onToggleRead(step.step_no)}
          className={cn(
            "mt-0.5 flex size-5 shrink-0 items-center justify-center rounded-full border transition-colors",
            isRead
              ? "border-emerald-500 bg-emerald-500 text-white"
              : "border-muted-foreground/40 text-transparent hover:border-emerald-500",
          )}
        >
          <Check className="size-3" />
        </button>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-muted-foreground font-mono text-xs">#{step.step_no}</span>
            <span className="text-sm font-medium">{step.title}</span>
            {step.is_key_step ? (
              <Badge variant="outline" className="px-1.5 py-0 text-[10px]">
                关键
              </Badge>
            ) : null}
            {foldable ? (
              <Badge variant="outline" className="px-1.5 py-0 text-[10px] text-muted-foreground">
                折叠项
              </Badge>
            ) : null}
          </div>
          {step.prediction_prompt ? (
            <div className="mt-2 rounded-md border border-sky-300/50 bg-sky-50/60 px-2.5 py-2 text-xs dark:border-sky-800/50 dark:bg-sky-950/30">
              <p className="flex items-start gap-1.5">
                <Lightbulb className="mt-0.5 size-3.5 shrink-0 text-sky-600" />
                <span>先想一想：{step.prediction_prompt}</span>
              </p>
              {revealed ? (
                <p className="mt-1.5 border-sky-300/40 border-t pt-1.5 text-muted-foreground">
                  {step.prediction_answer || "（无参考答案）"}
                </p>
              ) : (
                <Button size="sm" variant="ghost" className="mt-1 h-6 px-1.5 text-xs" onClick={() => setRevealed(true)}>
                  看答案
                </Button>
              )}
            </div>
          ) : null}
          {open ? (
            <div className="mt-2 grid gap-1.5 text-xs leading-relaxed">
              {step.observation ? (
                <p className="flex gap-1.5">
                  <Eye className="mt-0.5 size-3.5 shrink-0 text-blue-500" />
                  <span>
                    <span className="text-muted-foreground">观察：</span>
                    {step.observation}
                  </span>
                </p>
              ) : null}
              {step.hypothesis ? (
                <p className="flex gap-1.5">
                  <Lightbulb className="mt-0.5 size-3.5 shrink-0 text-violet-500" />
                  <span>
                    <span className="text-muted-foreground">假设：</span>
                    {step.hypothesis}
                  </span>
                </p>
              ) : null}
              {step.action ? (
                <p className="flex gap-1.5">
                  <Terminal className="mt-0.5 size-3.5 shrink-0 text-amber-500" />
                  <span>
                    <span className="text-muted-foreground">操作：</span>
                    {step.action}
                  </span>
                </p>
              ) : null}
              {step.result ? (
                <p className="flex gap-1.5">
                  <Check className="mt-0.5 size-3.5 shrink-0 text-emerald-500" />
                  <span>
                    <span className="text-muted-foreground">结果：</span>
                    {step.result}
                  </span>
                </p>
              ) : null}
              <div className="mt-1 flex flex-wrap items-center gap-1.5">
                {step.tool_node_id ? (
                  <Link
                    href={`/ctf/knowledge/detail?id=${encodeURIComponent(step.tool_node_id)}`}
                    className="inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] hover:bg-accent"
                  >
                    <Wrench className="size-3" />
                    {step.tool_node_id}
                  </Link>
                ) : null}
                {step.concept_ids.map((cid) => (
                  <Link
                    key={cid}
                    href={`/ctf/knowledge/detail?id=${encodeURIComponent(cid)}`}
                    className="inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] hover:bg-accent"
                  >
                    <BookOpen className="size-3" />
                    {cid}
                  </Link>
                ))}
                {step.activity_ids.length ? (
                  <span className="text-muted-foreground font-mono text-[10px]">
                    轨迹 {step.activity_ids.map((a) => `#${a}`).join(" ")}
                  </span>
                ) : null}
              </div>
            </div>
          ) : null}
          {foldable ? (
            <Button size="sm" variant="ghost" className="mt-1 h-6 px-1.5 text-xs" onClick={() => setOpen((v) => !v)}>
              {open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
              {open ? "收起" : "展开（含失败/重复输出）"}
            </Button>
          ) : null}
        </div>
        <span className="text-muted-foreground shrink-0 font-mono text-[10px]">pack #{packId}</span>
      </div>
    </div>
  );
}

export function KnowledgeSteps({ detail }: { detail: CtfKBPackDetail }) {
  const packId = detail.pack.id;
  const [keyOnly, setKeyOnly] = React.useState(false);
  const [read, setRead] = React.useState<Set<number>>(new Set());
  const [recap, setRecap] = React.useState("");
  const [savedAt, setSavedAt] = React.useState("");

  React.useEffect(() => {
    setRead(loadRead(packId));
    setRecap(loadRecap(packId));
  }, [packId]);

  const toggleRead = (no: number) => {
    setRead((prev) => {
      const next = new Set(prev);
      if (next.has(no)) next.delete(no);
      else next.add(no);
      storeRead(packId, next);
      return next;
    });
  };

  const saveRecap = () => {
    try {
      window.localStorage.setItem(recapKey(packId), recap);
      setSavedAt(new Date().toLocaleTimeString("zh-CN", { hour12: false }));
    } catch {
      setSavedAt("保存失败（浏览器禁用了本地存储）");
    }
  };

  const steps = keyOnly ? detail.steps.filter((s) => s.is_key_step) : detail.steps;
  const readCount = detail.steps.filter((s) => read.has(s.step_no)).length;
  const pct = detail.steps.length ? Math.round((readCount / detail.steps.length) * 100) : 0;

  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">解题步骤</CardTitle>
          <CardDescription>
            每一步都对应一条确定性轨迹。先读观察与假设，自己预测下一步再展开操作。已读进度只存在本机浏览器。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-3">
            <Progress value={pct} className="w-40" />
            <span className="text-muted-foreground text-xs">
              已读 {readCount}/{detail.steps.length}
            </span>
            <Button size="sm" variant={keyOnly ? "default" : "outline"} onClick={() => setKeyOnly((v) => !v)}>
              只看关键步骤
            </Button>
          </div>
          {steps.length === 0 ? (
            <p className="text-muted-foreground text-sm">没有可展示的步骤。</p>
          ) : (
            <div className="flex flex-col gap-2">
              {steps.map((s) => (
                <StepRow key={s.step_no} step={s} packId={packId} read={read} onToggleRead={toggleRead} />
              ))}
            </div>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">三句话复述</CardTitle>
          <CardDescription>
            读完步骤后，用自己的话写三句：这题考什么、关键一步是什么、下次怎么复用。只存本机。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          <Textarea
            value={recap}
            onChange={(e) => setRecap(e.target.value)}
            rows={4}
            placeholder={"1. 这题的关键概念是……\n2. 突破点是……\n3. 下次遇到类似信号，我会先……"}
          />
          <div className="flex items-center gap-2">
            <Button size="sm" onClick={saveRecap}>
              保存复述
            </Button>
            {savedAt ? <span className="text-muted-foreground text-xs">已保存 {savedAt}</span> : null}
          </div>
        </CardContent>
      </Card>
    </div>
  );
}
