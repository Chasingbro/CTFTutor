"use client";

import * as React from "react";

import { CloudDownload, Loader2 } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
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
  is_solved?: boolean;
}

interface PreviewItem {
  remote_key: string;
  title: string;
  status: string;
  suite_mode: string;
  local_task_id: number;
  alignment: { fields: Record<string, { status: string; reason?: string }> };
}

/**
 * 从 CTF2 拉题：练习场 → 题目勾选（分页）→ 对齐预览（pending 可 override）。
 * 建题动作为 M1 能力，本弹窗先提供预览与 override 结果。
 */
export function ImportPlatformDialog({ onImported }: { onImported: () => void }) {
  const [open, setOpen] = React.useState(false);
  const [accounts, setAccounts] = React.useState<Account[]>([]);
  const [accountID, setAccountID] = React.useState("");
  const [practices, setPractices] = React.useState<Practice[]>([]);
  const [practiceTotal, setPracticeTotal] = React.useState(0);
  const [ground, setGround] = React.useState("");
  const [needCollection, setNeedCollection] = React.useState(true);
  const [chLoaded, setChLoaded] = React.useState(false);
  const [challenges, setChallenges] = React.useState<PlatformChallenge[]>([]);
  const [page, setPage] = React.useState(1);
  const [totalPage, setTotalPage] = React.useState(0);
  const [total, setTotal] = React.useState(0);
  const [selected, setSelected] = React.useState<Record<string, boolean>>({});
  const [previews, setPreviews] = React.useState<PreviewItem[]>([]);
  const [mode, setMode] = React.useState("solve");
  const [overrides, setOverrides] = React.useState<Record<string, { category?: string; difficulty?: string }>>({});
  const [busy, setBusy] = React.useState<"" | "load" | "preview" | "commit">("");
  const [error, setError] = React.useState("");

  const reset = () => {
    setPreviews([]);
    setSelected({});
    setError("");
  };

  React.useEffect(() => {
    if (!open) return;
    void (async () => {
      try {
        const res = await http<{ items: Account[] }>("/platform/accounts");
        setAccounts(res.items ?? []);
      } catch (err) {
        setError(err instanceof Error ? err.message : "读取平台账号失败（平台功能可能未启用）");
      }
    })();
  }, [open]);

  async function loadPractices(id: string) {
    setAccountID(id);
    setPractices([]);
    setGround("");
    setChLoaded(false);
    reset();
    setBusy("load");
    // 适配器不支持 list_collections 时整步跳过（判据只看 unsupported，不按平台名硬编码）。
    const acct = accounts.find((a) => String(a.id) === id);
    const adapterKey = acct?.platform ?? "ctf2";
    // ctf2 走内置 typed client，练习场始终存在；其余适配器按 unsupported 判定。
    let need = true;
    if (adapterKey !== "ctf2") {
      try {
        const ares = await http<{ items: { key: string; unsupported: string[] }[] }>("/platform/adapters");
        const ad = (ares.items ?? []).find((x) => x.key === adapterKey);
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
      setPractices(res.items ?? []);
      setPracticeTotal(res.total ?? 0);
    } catch (err) {
      setError(err instanceof Error ? err.message : "拉取练习场失败");
    } finally {
      setBusy("");
    }
  }

  async function loadChallenges(acctID: string, g: string, p: number) {
    setGround(g);
    setPage(p);
    reset();
    setBusy("load");
    try {
      const path = g
        ? `/platform/accounts/${acctID}/practice/${g}/challenges?page=${p}&limit=100`
        : `/platform/accounts/${acctID}/challenges?page=${p}&limit=100`;
      const res = await http<{ items: PlatformChallenge[]; total: number; total_page: number }>(path);
      setChallenges(res.items ?? []);
      setTotal(res.total ?? 0);
      setTotalPage(res.total_page ?? 0);
      setChLoaded(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : "拉取题目失败");
    } finally {
      setBusy("");
    }
  }

  async function runPreview() {
    const ids = Object.keys(selected).filter((k) => selected[k]);
    if (!accountID || (needCollection && !ground) || ids.length === 0) {
      toast.error("先选择练习场与至少一道题");
      return;
    }
    setBusy("preview");
    setError("");
    try {
      const res = await http<{ items: PreviewItem[] }>("/platform/pull/preview", {
        method: "POST",
        body: JSON.stringify({ account_id: Number(accountID), ground, challenge_ids: ids, overrides }),
      });
      setPreviews(res.items ?? []);
      toast.success("已写入对齐账本");
    } catch (err) {
      setError(err instanceof Error ? err.message : "预览失败");
    } finally {
      setBusy("");
    }
  }

  const pendingCount = previews.filter((p) => p.status === "pending").length;

  async function commit() {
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
      toast.success(`已建 ${res.items?.length ?? 0} 个任务`);
      onImported();
      setOpen(false);
      reset();
    } catch (err) {
      setError(err instanceof Error ? err.message : "建题失败");
    } finally {
      setBusy("");
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(v) => {
        setOpen(v);
        if (!v) reset();
      }}
    >
      <DialogTrigger asChild>
        <Button size="sm" variant="outline">
          <CloudDownload className="size-4" /> 从 CTF2 拉题
        </Button>
      </DialogTrigger>
      <DialogContent className="max-h-[85vh] max-w-4xl overflow-y-auto">
        <DialogHeader>
          <DialogTitle>从 CTF2 拉题</DialogTitle>
          <DialogDescription>
            未知赛道/难度会进入 pending 并阻断建题，需要人工对齐；选择题 v1 不支持。
          </DialogDescription>
        </DialogHeader>

        <div className="flex flex-wrap items-center gap-2">
          <Select value={accountID} onValueChange={(v) => void loadPractices(v)}>
            <SelectTrigger className="w-48">
              <SelectValue placeholder="选择平台账号" />
            </SelectTrigger>
            <SelectContent>
              {accounts.map((a) => (
                <SelectItem key={a.id} value={String(a.id)}>
                  {a.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          {needCollection && practices.length > 0 ? (
            <Select value={ground} onValueChange={(v) => void loadChallenges(accountID, v, 1)}>
              <SelectTrigger className="w-56">
                <SelectValue placeholder="选择练习场" />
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
          {!needCollection ? (
            <span className="text-muted-foreground text-xs">该适配器无集合概念，已直接列出全部题目</span>
          ) : null}
          {practiceTotal > practices.length ? (
            <span className="text-muted-foreground text-xs">
              已取 {practices.length}/共 {practiceTotal}（平台无翻页参数）
            </span>
          ) : null}
        </div>

        {error ? <p className="text-destructive text-sm">{error}</p> : null}
        {busy === "load" ? (
          <div className="text-muted-foreground flex items-center gap-2 text-sm">
            <Loader2 className="size-4 animate-spin" /> 加载中…
          </div>
        ) : null}

        {ground || (!needCollection && chLoaded) ? (
          <div className="flex flex-col gap-2">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-10" />
                  <TableHead>题名</TableHead>
                  <TableHead>赛道</TableHead>
                  <TableHead>难度</TableHead>
                  <TableHead>模式</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {challenges.map((c) => (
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
                    <TableCell className="text-muted-foreground">{c.flag_completion_mode ?? "single"}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            <div className="flex items-center gap-2 text-xs">
              <span className="text-muted-foreground">
                共 {total} 题，第 {page}/{Math.max(totalPage, 1)} 页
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
              <Button size="sm" disabled={busy !== ""} onClick={() => void runPreview()}>
                {busy === "preview" ? <Loader2 className="size-4 animate-spin" /> : null} 预览对齐
              </Button>
            </div>
          </div>
        ) : null}

        {previews.length > 0 ? (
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
              </div>
            ) : null}
          </div>
        ) : null}

        <DialogFooter>
          <Button variant="outline" onClick={() => setOpen(false)}>
            关闭
          </Button>
          <Select value={mode} onValueChange={setMode}>
            <SelectTrigger className="w-28">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="solve">AI 解题</SelectItem>
              <SelectItem value="coach">指导</SelectItem>
            </SelectContent>
          </Select>
          <Button disabled={busy !== "" || pendingCount > 0 || previews.length === 0} onClick={() => void commit()}>
            {busy === "commit" ? <Loader2 className="size-4 animate-spin" /> : null} 建卡片
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
