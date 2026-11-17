"use client";

import * as React from "react";

import { ChevronLeft, ChevronRight, Loader2 } from "lucide-react";
import { toast } from "sonner";

import { ChallengePlatformSource } from "@/components/ctf/challenge-platform-source";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { http } from "@/lib/api";

interface PreviewItem {
  remote_key: string;
  title: string;
  status: string;
  suite_mode: string;
  local_task_id: number;
  alignment: { fields: Record<string, { status: string; reason?: string }> };
}

interface AgentConn {
  id: number;
  label: string;
  adapter_kind: string;
  status: string;
}

const STEPS = ["平台与范围", "选题", "对齐预览", "指派"] as const;

/**
 * ImportAgentDialog 是「从 CTF 平台拉题」的主流程：账号内嵌 → 选题（人工 /
 * AI 一句话）→ 对齐预览 → 指派智能体。前两步的取数全部由
 * ChallengePlatformSource 负责，本组件只管预览账本、override 与指派。
 */
export function ImportAgentDialog({
  open,
  onOpenChange,
  onImported,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onImported: () => void;
}) {
  const [step, setStep] = React.useState(0);
  const [accountId, setAccountId] = React.useState("");
  const [ground, setGround] = React.useState("");
  const [selectedKeys, setSelectedKeys] = React.useState<string[]>([]);
  const [previews, setPreviews] = React.useState<PreviewItem[]>([]);
  const [mode, setMode] = React.useState("solve");
  const [overrides, setOverrides] = React.useState<Record<string, { category?: string; difficulty?: string }>>({});
  const [connections, setConnections] = React.useState<AgentConn[]>([]);
  const [assignTo, setAssignTo] = React.useState("none");
  const [busy, setBusy] = React.useState<"" | "preview" | "commit">("");
  const [error, setError] = React.useState("");

  const reset = React.useCallback(() => {
    setStep(0);
    setAccountId("");
    setGround("");
    setSelectedKeys([]);
    setPreviews([]);
    setOverrides({});
    setAssignTo("none");
    setError("");
  }, []);

  React.useEffect(() => {
    if (!open) return;
    void (async () => {
      try {
        const cres = await http<{ items: AgentConn[] }>("/agenthub/connections").catch(() => ({ items: [] }));
        setConnections(cres.items);
      } catch (err) {
        setError(err instanceof Error ? err.message : "读取智能体连接失败");
      }
    })();
  }, [open]);

  async function runPreview() {
    if (!accountId || selectedKeys.length === 0) {
      toast.error("先选择范围与至少一道题");
      return;
    }
    setBusy("preview");
    setError("");
    try {
      const res = await http<{ items: PreviewItem[] }>("/platform/pull/preview", {
        method: "POST",
        body: JSON.stringify({ account_id: Number(accountId), ground, challenge_ids: selectedKeys, overrides }),
      });
      setPreviews(res.items);
      setStep(2);
      toast.success("已写入对齐账本");
    } catch (err) {
      setError(err instanceof Error ? err.message : "预览失败");
    } finally {
      setBusy("");
    }
  }

  const pendingCount = previews.filter((p) => p.status === "pending").length;

  async function commitAndAssign() {
    const keys = previews.filter((p) => p.status === "aligned" && !p.local_task_id).map((p) => p.remote_key);
    if (keys.length === 0) {
      toast.error("没有可建题的已对齐题目（pending 需先 override）");
      return;
    }
    setBusy("commit");
    setError("");
    try {
      const res = await http<{ items: { task_id: number }[] }>("/platform/pull/commit", {
        method: "POST",
        body: JSON.stringify({ remote_keys: keys, mode }),
      });
      const created = res.items.map((it) => it.task_id);
      toast.success(`已建 ${created.length} 个任务`);
      if (assignTo !== "none" && created.length > 0) {
        let ok = 0;
        for (const taskID of created) {
          try {
            await http("/agenthub/dispatch", {
              method: "POST",
              body: JSON.stringify({ connection_id: Number(assignTo), task_id: taskID }),
            });
            ok += 1;
          } catch (err) {
            toast.error(`任务 #${taskID} 派发失败：${err instanceof Error ? err.message : "未知错误"}`);
          }
        }
        if (ok > 0) toast.success(`已派发 ${ok} 个任务`);
      }
      onImported();
      onOpenChange(false);
      reset();
    } catch (err) {
      setError(err instanceof Error ? err.message : "建题失败");
    } finally {
      setBusy("");
    }
  }

  const stepOneAction =
    previews.length > 0 ? (
      <Button onClick={() => setStep(2)}>
        查看预览 <ChevronRight />
      </Button>
    ) : (
      <Button disabled={busy !== "" || selectedKeys.length === 0} onClick={() => void runPreview()}>
        {busy === "preview" ? <Loader2 className="size-4 animate-spin" /> : null} 预览对齐
      </Button>
    );

  return (
    <Dialog
      open={open}
      onOpenChange={(v) => {
        if (!v && busy !== "") return;
        onOpenChange(v);
        if (!v) reset();
      }}
    >
      <DialogContent className="max-h-[90dvh] w-[calc(100vw-2rem)] overflow-x-hidden overflow-y-auto sm:max-w-5xl">
        <DialogHeader>
          <DialogTitle>从 CTF 平台拉题</DialogTitle>
          <DialogDescription>
            账号在本流程内选择（不跳转配置页）；未知赛道/难度会进入 pending 并阻断建题。
          </DialogDescription>
        </DialogHeader>

        <div className="flex items-center gap-1 text-xs">
          {STEPS.map((s, i) => (
            <React.Fragment key={s}>
              <span
                className={
                  i === step
                    ? "rounded bg-primary px-2 py-0.5 text-primary-foreground"
                    : "rounded px-2 py-0.5 text-muted-foreground"
                }
              >
                {i + 1}. {s}
              </span>
              {i < STEPS.length - 1 ? <ChevronRight className="size-3 text-muted-foreground" /> : null}
            </React.Fragment>
          ))}
        </div>

        {error ? <p className="text-destructive text-sm">{error}</p> : null}

        {/* 两步骤共用同一实例：上一步返回时不重建，分页/搜索/AI 结果不丢。 */}
        <div className={step <= 1 ? undefined : "hidden"}>
          <ChallengePlatformSource
            accountId={accountId}
            ground={ground}
            selectedKeys={selectedKeys}
            onSelectionChange={(keys) => setSelectedKeys(keys)}
            onContextChange={(v) => {
              setAccountId(v.accountId);
              setGround(v.ground);
            }}
            disabled={busy !== ""}
          />
        </div>

        {step === 2 ? (
          <div className="flex flex-col gap-1 text-sm">
            <span className="font-medium">
              对齐结果：{previews.length} 题，pending {pendingCount} 题
            </span>
            {previews.map((p) => (
              <div key={p.remote_key} className="text-muted-foreground text-xs">
                {p.title} · {p.status} · suite={p.suite_mode}
                {p.status === "pending"
                  ? ` · 待确认：${Object.entries(p.alignment.fields)
                      .filter(([, f]) => f.status === "pending")
                      .map(([k]) => k)
                      .join("、")}`
                  : ""}
              </div>
            ))}
            {pendingCount > 0 ? (
              <div className="flex flex-col gap-2 rounded border p-2">
                {previews
                  .filter((p) => p.status === "pending")
                  .map((p) => (
                    <div key={p.remote_key} className="flex flex-wrap items-center gap-2 text-xs">
                      <span className="w-40 truncate">{p.title}</span>
                      <Select
                        value={overrides[p.remote_key]?.category ?? ""}
                        onValueChange={(v) =>
                          setOverrides((o) => ({ ...o, [p.remote_key]: { ...o[p.remote_key], category: v } }))
                        }
                      >
                        <SelectTrigger className="h-7 w-28">
                          <SelectValue placeholder="赛道" />
                        </SelectTrigger>
                        <SelectContent>
                          {["web", "pwn", "rev", "crypto", "forensics", "misc"].map((c) => (
                            <SelectItem key={c} value={c}>
                              {c}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <Select
                        value={overrides[p.remote_key]?.difficulty ?? ""}
                        onValueChange={(v) =>
                          setOverrides((o) => ({ ...o, [p.remote_key]: { ...o[p.remote_key], difficulty: v } }))
                        }
                      >
                        <SelectTrigger className="h-7 w-24">
                          <SelectValue placeholder="难度" />
                        </SelectTrigger>
                        <SelectContent>
                          {["easy", "medium", "hard"].map((d) => (
                            <SelectItem key={d} value={d}>
                              {d}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                  ))}
                <Button size="sm" variant="outline" disabled={busy !== ""} onClick={() => void runPreview()}>
                  应用 override 并重新预览
                </Button>
                <Button
                  size="sm"
                  variant="ghost"
                  disabled={busy !== ""}
                  onClick={() => {
                    setPreviews((prev) => prev.filter((p) => p.status === "aligned"));
                    setStep(3);
                  }}
                >
                  跳过 pending 项并继续
                </Button>
              </div>
            ) : null}
          </div>
        ) : null}

        {step === 3 ? (
          <div className="flex flex-wrap items-center gap-2">
            <Select value={mode} onValueChange={setMode}>
              <SelectTrigger className="w-32">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="solve">AI 解题</SelectItem>
                <SelectItem value="coach">指导</SelectItem>
              </SelectContent>
            </Select>
            <Select value={assignTo} onValueChange={setAssignTo}>
              <SelectTrigger className="w-56">
                <SelectValue placeholder="指派智能体（可选）" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="none">不指派（默认，稍后手动）</SelectItem>
                {connections
                  .filter((c) => c.status !== "disabled")
                  .map((c) => (
                    <SelectItem key={c.id} value={String(c.id)}>
                      {c.label}
                    </SelectItem>
                  ))}
              </SelectContent>
            </Select>
            {assignTo !== "none" ? (
              <Badge variant="outline">
                {connections.find((c) => String(c.id) === assignTo)?.adapter_kind === "openai-chat" ||
                connections.find((c) => String(c.id) === assignTo)?.adapter_kind === "anthropic"
                  ? "API 型 · 会话式解题"
                  : "CLI 型"}
              </Badge>
            ) : null}
            <span className="text-muted-foreground text-xs">
              建题 {previews.filter((p) => p.status === "aligned" && !p.local_task_id).length} 个
            </span>
          </div>
        ) : null}

        <DialogFooter className="flex-wrap gap-2">
          <Button variant="outline" onClick={() => onOpenChange(false)} disabled={busy !== ""}>
            关闭
          </Button>
          {step > 0 ? (
            <Button variant="outline" onClick={() => setStep((s) => s - 1)} disabled={busy !== ""}>
              <ChevronLeft /> 上一步
            </Button>
          ) : null}
          {step === 0 ? (
            <Button disabled={!accountId} onClick={() => setStep(1)}>
              下一步 <ChevronRight />
            </Button>
          ) : null}
          {step === 1 ? stepOneAction : null}
          {step === 2 ? (
            <Button disabled={pendingCount > 0 || previews.length === 0} onClick={() => setStep(3)}>
              下一步 <ChevronRight />
            </Button>
          ) : null}
          {step === 3 ? (
            <Button disabled={busy !== "" || previews.length === 0} onClick={() => void commitAndAssign()}>
              {busy === "commit" ? <Loader2 className="size-4 animate-spin" /> : null} 建卡片并指派
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
