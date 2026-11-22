"use client";

import * as React from "react";

import { Loader2 } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";

export interface PlatformPick {
  /** 平台侧题目 id，即账本 remote_key 的末段，也是 pull/preview 的 challenge_ids 元素。 */
  remoteKey: string;
  title: string;
  category?: string;
  difficulty?: string;
}

/** 异步结果是否已过期：请求发起时的序号与当前序号不一致即丢弃。 */
export function isStaleRequest(started: number, current: number): boolean {
  return started !== current;
}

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
}

interface SuggestItem {
  remote_key: string;
  title: string;
  category?: string;
  difficulty?: string;
  points?: number;
  reason?: string;
}

export interface ChallengePlatformSourceProps {
  accountId?: string;
  ground?: string;
  selectedKeys: string[];
  onSelectionChange: (keys: string[], items: PlatformPick[]) => void;
  onContextChange: (v: { accountId: string; ground: string }) => void;
  disabled?: boolean;
}

function textOrUndefined(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

function rememberPick(map: Map<string, PlatformPick>, pick: PlatformPick) {
  map.set(pick.remoteKey, pick);
}

/** 账本 remote_key 的末段是平台侧题目 id，人工列表的勾选键也是它。 */
function pickKeyOf(remoteKey: string): string {
  return remoteKey.split(":").pop() ?? "";
}

/**
 * ChallengePlatformSource 只负责「平台来源 → 选定题目」：账号、集合、分页、
 * 人工勾选与 AI 找题。预览/建题/指派全部由调用方负责，本组件不发任何带副作用的请求。
 */
export function ChallengePlatformSource({
  accountId = "",
  ground = "",
  selectedKeys,
  onSelectionChange,
  onContextChange,
  disabled = false,
}: ChallengePlatformSourceProps) {
  const [accounts, setAccounts] = React.useState<Account[]>([]);
  const [practices, setPractices] = React.useState<Practice[]>([]);
  const [practiceTotal, setPracticeTotal] = React.useState(0);
  const [needCollection, setNeedCollection] = React.useState(true);
  const [challenges, setChallenges] = React.useState<PlatformChallenge[]>([]);
  const [page, setPage] = React.useState(1);
  const [totalPage, setTotalPage] = React.useState(0);
  const [total, setTotal] = React.useState(0);
  const [search, setSearch] = React.useState("");
  const [tab, setTab] = React.useState("manual");
  const [aiText, setAiText] = React.useState("");
  const [aiBusy, setAiBusy] = React.useState(false);
  const [aiItems, setAiItems] = React.useState<SuggestItem[]>([]);
  const [aiTruncated, setAiTruncated] = React.useState(false);
  const [aiPicked, setAiPicked] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState("");

  // 每次异步取数自增；回包时序号对不上就丢弃，避免旧账号/旧集合的慢响应覆盖新结果。
  const seqRef = React.useRef(0);
  const prevAccountRef = React.useRef<string | null>(null);
  const accountsRef = React.useRef<Account[]>([]);
  const picksRef = React.useRef(new Map<string, PlatformPick>());
  // 调用方回调通常每次渲染都是新函数，用 ref 承接，避免把它写进取数 effect 的依赖。
  const callbacksRef = React.useRef({ onSelectionChange, onContextChange });
  React.useEffect(() => {
    callbacksRef.current = { onSelectionChange, onContextChange };
  });

  function emitSelection(keys: string[]) {
    const items = keys.map((k) => picksRef.current.get(k)).filter((v): v is PlatformPick => v !== undefined);
    callbacksRef.current.onSelectionChange(keys, items);
  }

  React.useEffect(() => {
    seqRef.current += 1;
    const seq = seqRef.current;
    const acctID = accountId;
    const firstRun = prevAccountRef.current === null;
    const accountChanged = prevAccountRef.current !== acctID;
    prevAccountRef.current = acctID;

    // 首次挂载可能带着外部还原的账号与勾选，此时不算「换账号」，不清空调用方状态。
    if (accountChanged && !firstRun) {
      picksRef.current.clear();
      setPractices([]);
      setPracticeTotal(0);
      setChallenges([]);
      setTotal(0);
      setTotalPage(0);
      setPage(1);
      setSearch("");
      setTab("manual");
      setAiText("");
      setAiItems([]);
      setAiTruncated(false);
      setAiPicked("");
      setError("");
      callbacksRef.current.onSelectionChange([], []);
    }

    if (!acctID) {
      setNeedCollection(true);
      setBusy(false);
      return;
    }

    void (async () => {
      setBusy(true);
      setError("");
      try {
        let list = accountsRef.current;
        if (list.length === 0) {
          const ares = await http<{ items: Account[] }>("/platform/accounts");
          if (isStaleRequest(seq, seqRef.current)) return;
          list = ares.items;
          accountsRef.current = list;
          setAccounts(list);
        }
        const adapterKey = list.find((a) => String(a.id) === acctID)?.platform ?? "ctf2";
        let need = true;
        if (adapterKey !== "ctf2") {
          // 适配器不支持 list_collections 时直接列全部题目，不显示集合下拉。
          const ares = await http<{ items: { key: string; unsupported: string[] }[] }>("/platform/adapters").catch(
            () => ({ items: [] as { key: string; unsupported: string[] }[] }),
          );
          if (isStaleRequest(seq, seqRef.current)) return;
          need = !(ares.items.find((x) => x.key === adapterKey)?.unsupported ?? []).includes("list_collections");
        }
        setNeedCollection(need);

        if (need && (accountChanged || firstRun)) {
          const pres = await http<{ items: Practice[]; total: number }>(
            `/platform/accounts/${acctID}/practice?limit=100`,
          );
          if (isStaleRequest(seq, seqRef.current)) return;
          setPractices(pres.items);
          setPracticeTotal(pres.total);
        }

        if (!need || ground) {
          const path = ground
            ? `/platform/accounts/${acctID}/practice/${ground}/challenges?page=${page}&limit=100`
            : `/platform/accounts/${acctID}/challenges?page=${page}&limit=100`;
          const res = await http<{ items: PlatformChallenge[]; total: number; total_page: number }>(path);
          if (isStaleRequest(seq, seqRef.current)) return;
          const items = res.items;
          for (const c of items) {
            rememberPick(picksRef.current, {
              remoteKey: c.id,
              title: c.name,
              category: textOrUndefined(c.category),
              difficulty: textOrUndefined(c.difficulty),
            });
          }
          setChallenges(items);
          setTotal(res.total);
          setTotalPage(res.total_page);
        } else {
          setChallenges([]);
          setTotal(0);
          setTotalPage(0);
        }
      } catch (err) {
        if (!isStaleRequest(seq, seqRef.current)) {
          setError(err instanceof Error ? err.message : "拉取题目失败");
        }
      } finally {
        if (!isStaleRequest(seq, seqRef.current)) setBusy(false);
      }
    })();
  }, [accountId, ground, page]);

  function pickAccount(id: string) {
    setPage(1);
    callbacksRef.current.onContextChange({ accountId: id, ground: "" });
  }

  function pickGround(g: string) {
    setPage(1);
    callbacksRef.current.onContextChange({ accountId, ground: g });
  }

  function togglePick(key: string, checked: boolean) {
    if (checked) {
      if (!selectedKeys.includes(key)) emitSelection([...selectedKeys, key]);
      return;
    }
    emitSelection(selectedKeys.filter((k) => k !== key));
  }

  async function runAiSuggest() {
    if (!accountId || (needCollection && !ground)) {
      toast.error("先在上一步选择账号与范围");
      return;
    }
    if (!aiText.trim()) {
      toast.error("先一句话描述想找什么题");
      return;
    }
    seqRef.current += 1;
    const seq = seqRef.current;
    setAiBusy(true);
    setError("");
    try {
      const res = await http<{ items: SuggestItem[]; truncated: boolean }>("/platform/challenges/suggest", {
        method: "POST",
        body: JSON.stringify({ account_id: Number(accountId), ground, text: aiText.trim() }),
      });
      if (isStaleRequest(seq, seqRef.current)) return;
      const items = res.items;
      for (const it of items) {
        const key = pickKeyOf(it.remote_key);
        if (key) {
          rememberPick(picksRef.current, {
            remoteKey: key,
            title: it.title,
            category: it.category,
            difficulty: it.difficulty,
          });
        }
      }
      setAiItems(items);
      setAiTruncated(!!res.truncated);
      setAiPicked("");
      if (items.length === 0) {
        toast.info("没有找到匹配的题，换个说法或用人工选定");
      }
    } catch (err) {
      if (!isStaleRequest(seq, seqRef.current)) {
        setError(err instanceof Error ? err.message : "AI 找题失败");
      }
    } finally {
      if (!isStaleRequest(seq, seqRef.current)) setAiBusy(false);
    }
  }

  function confirmAiPick() {
    if (!aiPicked) {
      toast.error("先选中一道题");
      return;
    }
    const key = pickKeyOf(aiPicked);
    if (key && !selectedKeys.includes(key)) emitSelection([...selectedKeys, key]);
    setTab("manual");
    toast.success("已加入勾选，确认后预览对齐");
  }

  const blocked = Boolean(disabled);
  const filteredChallenges = challenges.filter(
    (c) => !search.trim() || c.name.toLowerCase().includes(search.trim().toLowerCase()),
  );
  const rangeReady = Boolean(accountId) && (!needCollection || Boolean(ground));

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <Select value={accountId} onValueChange={pickAccount} disabled={disabled}>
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
        {needCollection && accountId ? (
          <Select value={ground} onValueChange={pickGround} disabled={disabled}>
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
        {!needCollection && accountId ? (
          <span className="text-muted-foreground text-xs">该适配器无集合概念，已直接列出全部题目</span>
        ) : null}
        {practiceTotal > practices.length ? (
          <span className="text-muted-foreground text-xs">
            已取 {practices.length}/共 {practiceTotal}
          </span>
        ) : null}
        {busy ? <Loader2 className="size-4 animate-spin text-muted-foreground" /> : null}
      </div>

      {error ? <p className="text-destructive text-sm">{error}</p> : null}

      {rangeReady ? (
        <Tabs value={tab} onValueChange={setTab}>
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
                disabled={disabled}
                onChange={(e) => setSearch(e.target.value)}
              />
              <span className="text-muted-foreground text-xs">
                已选 {selectedKeys.length} 题 · 共 {total} 题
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
                        checked={selectedKeys.includes(c.id)}
                        disabled={disabled}
                        onCheckedChange={(v) => togglePick(c.id, v === true)}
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
                disabled={blocked || busy || page <= 1}
                onClick={() => setPage((p) => p - 1)}
              >
                上一页
              </Button>
              <Button
                size="sm"
                variant="outline"
                disabled={blocked || busy || page >= totalPage}
                onClick={() => setPage((p) => p + 1)}
              >
                下一页
              </Button>
            </div>
          </TabsContent>
          <TabsContent value="ai" className="flex flex-col gap-2">
            <div className="flex gap-2">
              <Textarea
                rows={2}
                placeholder="例如：来一道 web 简单的、带附件的题"
                value={aiText}
                disabled={disabled}
                onChange={(e) => setAiText(e.target.value)}
              />
              <Button size="sm" disabled={blocked || aiBusy} onClick={() => void runAiSuggest()}>
                {aiBusy ? <Loader2 className="size-4 animate-spin" /> : null} 找题
              </Button>
            </div>
            {aiTruncated ? (
              <p className="text-amber-600 dark:text-amber-400 text-xs">
                题库超过 500 题已截断，建议把范围说得更具体。
              </p>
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
                      disabled={disabled}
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
                <Button size="sm" variant="secondary" disabled={blocked || !aiPicked} onClick={confirmAiPick}>
                  确认选中
                </Button>
              </div>
            ) : null}
          </TabsContent>
        </Tabs>
      ) : null}
    </div>
  );
}
