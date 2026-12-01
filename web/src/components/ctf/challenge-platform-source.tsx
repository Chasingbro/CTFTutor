"use client";

import * as React from "react";

import { Loader2, Sparkles } from "lucide-react";

import {
  type CatalogCandidate,
  type CatalogFilterSnapshot,
  catalogFilterInstanceId,
  catalogFilterTarget,
  createCatalogFilterAdapter,
} from "@/components/assistant/adapters/catalog-adapter";
import { useAssistant, useRegisterFormAdapter } from "@/components/assistant/assistant-provider";
import type { FormAdapter } from "@/components/assistant/form-contract";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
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
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState("");
  // SFA-P4-02：当前 rangeKey 的拉取成功完成后才写入；每次请求开始与失败路径都会
  // 显式清空，确保未重新成功加载前 loadedRangeKey !== rangeKey，期间不注册
  // FormAdapter、不开放 AI 找题，避免新世代实例把上一代 challenges 当作候选。
  const [loadedRangeKey, setLoadedRangeKey] = React.useState("");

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
    const rangeKey = `${acctID}|${ground}|${page}`;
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
      setError("");
      callbacksRef.current.onSelectionChange([], []);
    }

    if (!acctID) {
      setNeedCollection(true);
      setBusy(false);
      setLoadedRangeKey(rangeKey);
      return;
    }

    void (async () => {
      setBusy(true);
      setError("");
      setLoadedRangeKey("");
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
        // 走到这里说明全部 await 的 stale 检查已通过且无异常，本次 rangeKey 拉取成功完成。
        setLoadedRangeKey(rangeKey);
      } catch (err) {
        if (!isStaleRequest(seq, seqRef.current)) {
          setError(err instanceof Error ? err.message : "拉取题目失败");
          setLoadedRangeKey("");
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

  // —— P4：平台找题 FormAdapter。只在账号与范围就绪且当前范围数据加载成功
  // （rangeReady && !busy && loadedRangeKey === rangeKey，SFA-P4-02）时注册；
  // 换代加载中或加载失败期间不注册，新世代实例绝不读取上一代 challenges 候选。
  // 候选快照仅含当前页已主动加载的非秘密条目，建议候选必须是快照成员；
  // 回填只改本地搜索词与勾选，不触发刷新 / 请求 / 导入 / 预览 / 建题。 ——
  const { focusTarget, openAssistant } = useAssistant();
  const blocked = Boolean(disabled);
  const rangeReady = Boolean(accountId) && (!needCollection || Boolean(ground));

  // 候选加载世代（SFA-P4-02）：账号/集合/页码任一变化即开始新一轮加载，
  // 渲染期同步递增世代并换新实例——instanceId 与新身份同一 commit 生效，
  // 旧 adapter 注销时 endInstance 旧实例，慢响应期间旧候选/旧提案不可用。
  const rangeKey = `${accountId}|${ground}|${page}`;
  const [generation, setGeneration] = React.useState(0);
  const [prevRangeKey, setPrevRangeKey] = React.useState(rangeKey);
  if (prevRangeKey !== rangeKey) {
    setPrevRangeKey(rangeKey);
    setGeneration((g) => g + 1);
  }
  const instanceId = catalogFilterInstanceId({ accountId, ground, generation });
  const candidates = React.useMemo<CatalogCandidate[]>(
    () =>
      challenges.map((c) => ({
        id: c.id,
        title: c.name,
        category: textOrUndefined(c.category) ?? "",
        difficulty: textOrUndefined(c.difficulty) ?? "",
      })),
    [challenges],
  );
  // revision：search / 勾选 / 已加载候选任一变化即推进，作为冲突检测的快速信号。
  const revisionRef = React.useRef(0);
  const revisionSigRef = React.useRef("");
  const revisionSig = `${page}|${total}|${totalPage}|${search}|${selectedKeys.join(",")}|${candidates.length}`;
  if (revisionSigRef.current !== revisionSig) {
    revisionSigRef.current = revisionSig;
    revisionRef.current += 1;
  }
  const snapshotRef = React.useRef<CatalogFilterSnapshot>({
    search: "",
    selectedKeys: [],
    candidates: [],
    total: 0,
    page: 1,
    totalPage: 0,
    revision: 0,
  });
  snapshotRef.current = { search, selectedKeys, candidates, total, page, totalPage, revision: revisionRef.current };
  const emitSelectionRef = React.useRef(emitSelection);
  emitSelectionRef.current = emitSelection;

  const adapterStable = rangeReady && !busy && loadedRangeKey === rangeKey;
  const adapter = React.useMemo<FormAdapter | null>(() => {
    if (!adapterStable) return null;
    return createCatalogFilterAdapter(
      catalogFilterTarget({
        pageKey: "challenge-create",
        instanceId,
        label: "平台找题筛选",
        route: "/ctf/challenges/new",
      }),
      () => snapshotRef.current,
      (next) => {
        if (next.search !== snapshotRef.current.search) setSearch(next.search);
        if (next.selectedKeys !== snapshotRef.current.selectedKeys) {
          emitSelectionRef.current(next.selectedKeys);
        }
      },
    );
  }, [adapterStable, instanceId]);

  useRegisterFormAdapter(adapter, 0);

  const openAssistantForThisFilter = React.useCallback(() => {
    focusTarget(instanceId);
    openAssistant(instanceId);
  }, [focusTarget, openAssistant, instanceId]);
  const filteredChallenges = challenges.filter(
    (c) => !search.trim() || c.name.toLowerCase().includes(search.trim().toLowerCase()),
  );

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
            <p className="text-muted-foreground text-xs">
              AI 只在当前已加载的 {challenges.length} 题中匹配（该范围共 {total} 题，当前第 {page}/
              {Math.max(totalPage, 1)} 页）；不使用平台凭据，也不会自动刷新列表。
            </p>
            <Button
              size="sm"
              variant="secondary"
              className="w-fit"
              disabled={blocked || busy || loadedRangeKey !== rangeKey}
              onClick={openAssistantForThisFilter}
            >
              <Sparkles />让 AI 帮填
            </Button>
            <p className="text-muted-foreground text-xs">
              建议经你逐项确认后只改本地勾选与搜索词；候选勾选不会自动导入、预览或建题。
            </p>
          </TabsContent>
        </Tabs>
      ) : null}
    </div>
  );
}
