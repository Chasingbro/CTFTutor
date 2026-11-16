"use client";

import * as React from "react";

import { ChevronLeft, ChevronRight, Loader2 } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";

interface Account {
  id: number;
  label: string;
  platform?: string;
}

interface Practice {
  id: string;
  name: string;
}

interface PlatformChallenge {
  id: string;
  name: string;
  category?: unknown;
  difficulty?: unknown;
  flag_completion_mode?: string;
}

interface PreviewItem {
  remote_key: string;
  title: string;
  status: string;
  suite_mode: string;
  local_task_id: number;
  alignment: { fields: Record<string, { status: string; reason?: string }> };
}

interface SuggestItem {
  remote_key: string;
  title: string;
  category?: string;
  difficulty?: string;
  points?: number;
  reason?: string;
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
 * AI 一句话）→ 对齐预览 → 指派智能体。v1 不建题目录以外的对象。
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
  const [accounts, setAccounts] = React.useState<Account[]>([]);
  const [accountID, setAccountID] = React.useState("");
  const [practices, setPractices] = React.useState<Practice[]>([]);
  const [practiceTotal, setPracticeTotal] = React.useState(0);
  const [ground, setGround] = React.useState("");
  const [needCollection, setNeedCollection] = React.useState(true);
  const [challenges, setChallenges] = React.useState<PlatformChallenge[]>([]);
  const [page, setPage] = React.useState(1);
  const [totalPage, setTotalPage] = React.useState(0);
  const [total, setTotal] = React.useState(0);
  const [search, setSearch] = React.useState("");
  const [selected, setSelected] = React.useState<Record<string, boolean>>({});
  const [previews, setPreviews] = React.useState<PreviewItem[]>([]);
  const [mode, setMode] = React.useState("solve");
  const [overrides, setOverrides] = React.useState<Record<string, { category?: string; difficulty?: string }>>({});
  const [connections, setConnections] = React.useState<AgentConn[]>([]);
  const [assignTo, setAssignTo] = React.useState("none");
  const [aiText, setAiText] = React.useState("");
  const [aiBusy, setAiBusy] = React.useState(false);
  const [aiItems, setAiItems] = React.useState<SuggestItem[]>([]);
  const [aiTruncated, setAiTruncated] = React.useState(false);
  const [aiPicked, setAiPicked] = React.useState("");
  const [busy, setBusy] = React.useState<"" | "load" | "preview" | "commit">("");
  const [error, setError] = React.useState("");

  const reset = React.useCallback(() => {
    setStep(0);
    setAccountID("");
    setPractices([]);
    setGround("");
    setChallenges([]);
    setSelected({});
    setPreviews([]);
    setOverrides({});
    setSearch("");
    setAssignTo("none");
    setAiText("");
    setAiItems([]);
    setAiPicked("");
    setError("");
  }, []);

  React.useEffect(() => {
    if (!open) return;
    void (async () => {
      try {
        const [ares, cres] = await Promise.all([
          http<{ items: Account[] }>("/platform/accounts"),
          http<{ items: AgentConn[] }>("/agenthub/connections").catch(() => ({ items: [] })),
        ]);
        setAccounts(ares.items ?? []);
        setConnections(cres.items ?? []);
      } catch (err) {
        setError(err instanceof Error ? err.message : "读取平台账号失败（平台功能可能未启用）");
      }
    })();
  }, [open]);

  async function loadPractices(id: string) {
    setAccountID(id);
    setPractices([]);
    setGround("");
    setChallenges([]);
    setSelected({});
    setPreviews([]);
    setBusy("load");
    const acct = accounts.find((a) => String(a.id) === id);
    const adapterKey = acct?.platform ?? "ctf2";
    let need = true;
    if (adapterKey !== "ctf2") {
      try {
        const ares = await http<{ items: { key: string; unsupported: string[] }[] }>("/platform/adapters");
        const ad = ares.items.find((x) => x.key === adapterKey);
        need = !(ad?.unsupported ?? []).includes("list_collections");
      } catch {
        need = true;
      }
    }
    setNeedCollection(need);
    if (!need) {
      await loadChallenges(id, "", 1);
      setBusy("");
      return;
    }
    try {
      const res = await http<{ items: Practice[]; total: number }>(`/platform/accounts/${id}/practice?limit=100`);
      setPractices(res.items);
      setPracticeTotal(res.total);
    } catch (err) {
      setError(err instanceof Error ? err.message : "拉取练习场失败");
    } finally {
      setBusy("");
    }
  }

  async function loadChallenges(acctID: string, g: string, p: number) {
    setGround(g);
    setPage(p);
    setBusy("load");
    try {
      const path = g
        ? `/platform/accounts/${acctID}/practice/${g}/challenges?page=${p}&limit=100`
        : `/platform/accounts/${acctID}/challenges?page=${p}&limit=100`;
      const res = await http<{ items: PlatformChallenge[]; total: number; total_page: number }>(path);
      setChallenges(res.items);
      setTotal(res.total);
      setTotalPage(res.total_page);
    } catch (err) {
      setError(err instanceof Error ? err.message : "拉取题目失败");
    } finally {
      setBusy("");
    }
  }

  async function runPreview() {
    const ids = Object.keys(selected).filter((k) => selected[k]);
    if (!accountID || (needCollection && !ground) || ids.length === 0) {
      toast.error("先选择范围与至少一道题");
      return;
    }
    setBusy("preview");
    setError("");
    try {
      const res = await http<{ items: PreviewItem[] }>("/platform/pull/preview", {
        method: "POST",
        body: JSON.stringify({ account_id: Number(accountID), ground, challenge_ids: ids, overrides }),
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

  async function runAiSuggest() {
    if (!accountID || (needCollection && !ground)) {
      toast.error("先在上一步选择账号与范围");
      return;
    }
    if (!aiText.trim()) {
      toast.error("先一句话描述想找什么题");
      return;
    }
    setAiBusy(true);
    setError("");
    try {
      const res = await http<{ items: SuggestItem[]; truncated: boolean }>("/platform/challenges/suggest", {
        method: "POST",
        body: JSON.stringify({ account_id: Number(accountID), ground, text: aiText.trim() }),
      });
      setAiItems(res.items);
      setAiTruncated(!!res.truncated);
      setAiPicked("");
      if (res.items.length === 0) {
        toast.info("没有找到匹配的题，换个说法或用人工选定");
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : "AI 找题失败");
    } finally {
      setAiBusy(false);
    }
  }

  function confirmAiPick() {
    if (!aiPicked) {
      toast.error("先选中一道题");
      return;
    }
    // remote_key 末段是平台侧题目 id；写入勾选态后回到人工列表确认。
    const id = aiPicked.split(":").pop() ?? "";
    if (id) setSelected((s) => ({ ...s, [id]: true }));
    toast.success("已加入勾选，确认后预览对齐");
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

  const selectedCount = Object.values(selected).filter(Boolean).length;
  const filteredChallenges = challenges.filter(
    (c) => !search.trim() || c.name.toLowerCase().includes(search.trim().toLowerCase()),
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

        {step === 0 ? (
          <div className="flex flex-wrap items-center gap-2">
            <Select value={accountID} onValueChange={(v) => void loadPractices(v)}>
              <SelectTrigger className="w-48">
                <SelectValue placeholder="选择平台账号" />
              </SelectTrigger>
              <SelectContent>
                {accounts.map((a) => (
                  <SelectItem key={a.id} value={String(a.id)}>
                    {a.label}
                    {a.platform ? ` · ${a.platform}` : ""}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {needCollection && accountID ? (
              <Select value={ground} onValueChange={(v) => void loadChallenges(accountID, v, 1)}>
                <SelectTrigger className="w-56">
                  <SelectValue placeholder="选择练习场/集合" />
                </SelectTrigger>
                <SelectContent>
                  {practices.map((p) => (
                    <SelectItem key={p.id} value={p.id}>
                      {p.name || p.id}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            ) : null}
            {!needCollection && accountID ? (
              <span className="text-muted-foreground text-xs">该适配器无集合概念，已直接列出全部题目</span>
            ) : null}
            {practiceTotal > practices.length ? (
              <span className="text-muted-foreground text-xs">
                已取 {practices.length}/共 {practiceTotal}
              </span>
            ) : null}
            {busy === "load" ? <Loader2 className="size-4 animate-spin text-muted-foreground" /> : null}
          </div>
        ) : null}

        {step === 1 ? (
          <Tabs defaultValue="manual">
            <TabsList>
              <TabsTrigger value="manual">人工选定</TabsTrigger>
              <TabsTrigger value="ai">让 AI 帮我找</TabsTrigger>
            </TabsList>
            <TabsContent value="manual" className="flex flex-col gap-2">
              <div className="flex items-center gap-2">
                <Input
                  className="w-56"
                  placeholder="搜索题名"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                />
                <span className="text-muted-foreground text-xs">
                  已选 {selectedCount} 题 · 共 {total} 题
                </span>
              </div>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-10" />
                    <TableHead>题名</TableHead>
                    <TableHead>赛道</TableHead>
                    <TableHead>难度</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {filteredChallenges.map((c) => (
                    <TableRow key={c.id}>
                      <TableCell>
                        <Checkbox
                          checked={!!selected[c.id]}
                          onCheckedChange={(v) => setSelected((s) => ({ ...s, [c.id]: v === true }))}
                        />
                      </TableCell>
                      <TableCell>{c.name}</TableCell>
                      <TableCell className="text-muted-foreground">{String(c.category ?? "—")}</TableCell>
                      <TableCell className="text-muted-foreground">{String(c.difficulty ?? "—")}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
              <div className="flex items-center gap-2 text-xs">
                <span className="text-muted-foreground">
                  第 {page}/{Math.max(totalPage, 1)} 页
                </span>
                <Button
                  size="sm"
                  variant="outline"
                  disabled={page <= 1 || busy !== ""}
                  onClick={() => void loadChallenges(accountID, ground, page - 1)}
                >
                  上一页
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  disabled={page >= totalPage || busy !== ""}
                  onClick={() => void loadChallenges(accountID, ground, page + 1)}
                >
                  下一页
                </Button>
                <Button size="sm" disabled={busy !== "" || selectedCount === 0} onClick={() => void runPreview()}>
                  {busy === "preview" ? <Loader2 className="size-4 animate-spin" /> : null} 预览对齐
                </Button>
              </div>
            </TabsContent>
            <TabsContent value="ai" className="flex flex-col gap-2">
              <div className="flex gap-2">
                <Textarea
                  rows={2}
                  placeholder="例如：来一道 web 简单的、带附件的题"
                  value={aiText}
                  onChange={(e) => setAiText(e.target.value)}
                />
                <Button size="sm" disabled={aiBusy} onClick={() => void runAiSuggest()}>
                  {aiBusy ? <Loader2 className="size-4 animate-spin" /> : null} 找题
                </Button>
              </div>
              {aiTruncated ? (
                <p className="text-amber-600 text-xs">题库超过 500 题已截断，建议把范围说得更具体。</p>
              ) : null}
              {aiItems.length > 0 ? (
                <div className="flex flex-col gap-1">
                  {aiItems.map((it) => (
                    <label
                      key={it.remote_key}
                      className="flex cursor-pointer items-start gap-2 rounded border p-2 text-xs hover:bg-muted/50"
                    >
                      <input
                        type="radio"
                        name="ai-pick"
                        checked={aiPicked === it.remote_key}
                        onChange={() => setAiPicked(it.remote_key)}
                      />
                      <span className="min-w-0">
                        <span className="font-medium">{it.title}</span>
                        <span className="text-muted-foreground">
                          {" "}
                          · {it.category ?? "—"} · {it.difficulty ?? "—"}
                          {it.points ? ` · ${it.points} 分` : ""}
                        </span>
                        {it.reason ? <span className="block text-muted-foreground">{it.reason}</span> : null}
                      </span>
                    </label>
                  ))}
                  <Button size="sm" variant="secondary" disabled={!aiPicked} onClick={confirmAiPick}>
                    确认选中
                  </Button>
                </div>
              ) : null}
            </TabsContent>
          </Tabs>
        ) : null}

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
            <Button
              disabled={!accountID || (needCollection && !ground) || challenges.length === 0}
              onClick={() => setStep(1)}
            >
              下一步 <ChevronRight />
            </Button>
          ) : null}
          {step === 1 ? (
            <Button disabled={previews.length === 0} onClick={() => setStep(2)}>
              查看预览 <ChevronRight />
            </Button>
          ) : null}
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
