"use client";

import * as React from "react";

import { BarChart3, BookOpen, ChevronDown, ChevronUp, Loader2, RefreshCw, Search, Sparkles } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { api } from "@/lib/api";
import type { CtfKBNode, KBGlobalSearchResponse, KBUsageResponse } from "@/lib/types";

const CATEGORIES = ["", "web", "pwn", "rev", "crypto", "misc"] as const;

// kind 优先级：概念/技法/工具在前，长尾启发式原子在后，避免 2000+ 原子淹没精编知识。
const KIND_RANK: Record<string, number> = { concept: 0, technique: 1, tool: 2, heuristic: 3 };
const KIND_LABEL: Record<string, string> = {
  concept: "概念",
  technique: "技法",
  tool: "工具",
  heuristic: "原子",
};
function kindRank(kind?: string): number {
  return KIND_RANK[kind ?? ""] ?? 4;
}

// 左列一次最多渲染的节点数；其余用「加载更多」增量展开，避免 2500+ DOM 卡顿。
const NODE_PAGE = 60;

export default function KnowledgePage() {
  const [category, setCategory] = React.useState<string>("");
  const [query, setQuery] = React.useState("");
  const [nodes, setNodes] = React.useState<CtfKBNode[]>([]);
  const [result, setResult] = React.useState<KBGlobalSearchResponse | null>(null);
  const [loadingNodes, setLoadingNodes] = React.useState(true);
  const [searching, setSearching] = React.useState(false);
  const [error, setError] = React.useState("");
  const [visible, setVisible] = React.useState(NODE_PAGE);
  const [usage, setUsage] = React.useState<KBUsageResponse | null>(null);
  const [usageOpen, setUsageOpen] = React.useState(true);

  const loadUsage = React.useCallback(async () => {
    try {
      setUsage(await api.kbUsage());
    } catch {
      setUsage(null);
    }
  }, []);

  React.useEffect(() => {
    void loadUsage();
  }, [loadUsage]);

  const loadNodes = React.useCallback(async (cat: string) => {
    setLoadingNodes(true);
    setError("");
    setVisible(NODE_PAGE);
    try {
      const list = await api.kbNodes(cat || undefined);
      // 按 kind 优先级排序，再按 name，让精编知识（概念/技法/工具）排在原子之前。
      const sorted = [...list].sort((a, b) => {
        const r = kindRank(a.kind) - kindRank(b.kind);
        if (r !== 0) return r;
        return a.name.localeCompare(b.name, "zh");
      });
      setNodes(sorted);
    } catch (e) {
      setError(e instanceof Error ? e.message : "加载知识节点失败");
      setNodes([]);
    } finally {
      setLoadingNodes(false);
    }
  }, []);

  React.useEffect(() => {
    void loadNodes(category);
  }, [category, loadNodes]);

  const runSearch = React.useCallback(
    async (q: string) => {
      const trimmed = q.trim();
      if (!trimmed) {
        setResult(null);
        return;
      }
      setSearching(true);
      setError("");
      try {
        const res = await api.kbSearch({ q: trimmed, category: category || undefined, limit: 20 });
        setResult(res);
      } catch (e) {
        setError(e instanceof Error ? e.message : "检索失败");
        setResult(null);
      } finally {
        setSearching(false);
      }
    },
    [category],
  );

  const renderNodes = React.useCallback(() => {
    if (loadingNodes) {
      return <p className="text-muted-foreground text-xs">加载中…</p>;
    }
    if (nodes.length === 0) {
      return (
        <p className="text-muted-foreground text-xs" data-testid="kb-nodes-empty">
          该分类暂无节点。
        </p>
      );
    }
    return (
      <>
        {nodes.slice(0, visible).map((n) => (
          <div key={n.id} className="rounded border bg-muted/20 p-2" data-testid="kb-node-row">
            <div className="flex items-start justify-between gap-1">
              <span className="font-medium text-foreground text-sm break-all">{n.name}</span>
              <div className="flex shrink-0 gap-1">
                <Badge variant="outline" className="text-[9px]">
                  {KIND_LABEL[n.kind] ?? n.kind}
                </Badge>
                <Badge variant="secondary" className="text-[9px]">
                  {n.category}
                </Badge>
              </div>
            </div>
            {n.aliases.length > 0 ? (
              <p className="text-muted-foreground mt-1 line-clamp-2 text-[11px]">别名：{n.aliases.join("、")}</p>
            ) : null}
          </div>
        ))}
        {nodes.length > visible ? (
          <Button
            variant="outline"
            size="sm"
            className="w-full"
            onClick={() => setVisible((v) => v + NODE_PAGE)}
            data-testid="kb-load-more"
          >
            加载更多（{visible}/{nodes.length}）
          </Button>
        ) : null}
      </>
    );
  }, [loadingNodes, nodes, visible]);

  return (
    <div className="flex h-full min-h-0 flex-col gap-3">
      <header className="flex shrink-0 flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 text-2xl font-semibold tracking-tight">
            <BookOpen className="size-6 text-primary" /> 知识库
          </h1>
          <p className="text-muted-foreground text-sm">
            本地 skills playbook、已发布知识节点与历史知识包步骤；离线解题时 Agent 也检索同一份知识。
          </p>
        </div>
        <Button variant="outline" size="sm" onClick={() => void loadNodes(category)} data-testid="kb-refresh">
          <RefreshCw className="size-4" /> 刷新
        </Button>
      </header>

      {error ? (
        <p className="text-destructive text-sm" role="alert">
          {error}
        </p>
      ) : null}

      <div className="flex shrink-0 flex-wrap items-center gap-2">
        <div className="flex items-center gap-1">
          {CATEGORIES.map((c) => (
            <Button
              key={c || "all"}
              type="button"
              size="sm"
              variant={category === c ? "default" : "outline"}
              onClick={() => setCategory(c)}
              data-testid={`kb-cat-${c || "all"}`}
            >
              {c ? c.toUpperCase() : "全部"}
            </Button>
          ))}
        </div>
        <div className="flex flex-1 items-center gap-1">
          <Input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void runSearch(query);
            }}
            placeholder="检索知识点 / 技法 / 历史步骤（如 SSTI、UPX、RSA 共模）"
            className="h-8"
            data-testid="kb-search-input"
          />
          <Button size="sm" onClick={() => void runSearch(query)} disabled={searching} data-testid="kb-search-btn">
            {searching ? <Loader2 className="size-4 animate-spin" /> : <Search className="size-4" />} 检索
          </Button>
        </div>
      </div>

      {/* 调用统计框：AI 检索命中知识点的累计次数 + 按调用次数排序 */}
      <Card className="shrink-0 p-3" data-testid="kb-usage-card">
        <button
          type="button"
          onClick={() => setUsageOpen((v) => !v)}
          className="flex w-full items-center justify-between text-sm font-medium"
        >
          <span className="flex items-center gap-1.5">
            <BarChart3 className="size-4 text-primary" /> 调用统计
            <span className="text-muted-foreground text-xs">
              累计 {usage ? usage.total : "…"} 次
            </span>
          </span>
          {usageOpen ? <ChevronUp className="size-4" /> : <ChevronDown className="size-4" />}
        </button>
        {usageOpen ? (
          <div className="mt-2">
            {!usage || usage.nodes.length === 0 ? (
              <p className="text-muted-foreground text-xs" data-testid="kb-usage-empty">
                暂无调用记录。Agent 通过 search_local_kb / 外部 kb_search 命中知识点后会计入。
              </p>
            ) : (
              <div className="max-h-40 space-y-1 overflow-y-auto pr-1" data-testid="kb-usage-list">
                {usage.nodes
                  .filter((n) => n.calls > 0)
                  .slice(0, 20)
                  .map((n, i) => (
                    <div
                      key={n.node_id}
                      className="flex items-center justify-between gap-2 rounded border bg-muted/20 px-2 py-1 text-xs"
                      data-testid="kb-usage-row"
                    >
                      <span className="flex min-w-0 items-center gap-1.5">
                        <span className="text-muted-foreground w-4 shrink-0 text-right">{i + 1}.</span>
                        <span className="truncate">{n.name}</span>
                        <Badge variant="outline" className="shrink-0 text-[9px]">
                          {KIND_LABEL[n.kind] ?? n.kind}
                        </Badge>
                      </span>
                      <span className="shrink-0 font-medium tabular-nums" data-testid="kb-usage-calls">
                        {n.calls}
                      </span>
                    </div>
                  ))}
                {usage.nodes.every((n) => n.calls === 0) ? (
                  <p className="text-muted-foreground text-xs">暂无被调用的知识点。</p>
                ) : null}
              </div>
            )}
          </div>
        ) : null}
      </Card>

      <div className="grid min-h-0 flex-1 grid-rows-[minmax(0,1fr)] gap-3 xl:grid-cols-[minmax(0,320px)_minmax(0,1fr)]">
        {/* 左：概念节点 */}
        <Card className="flex min-h-0 flex-col p-4" data-testid="kb-nodes-pane">
          <div className="mb-2 flex items-center justify-between text-sm font-medium">
            <span>知识节点</span>
            <span className="text-muted-foreground text-xs">{nodes.length} 个</span>
          </div>
          <div className="min-h-0 flex-1 space-y-1.5 overflow-y-auto pr-1">{renderNodes()}</div>
        </Card>

        {/* 右：检索结果（步骤 + skills） */}
        <Card className="flex min-h-0 flex-col p-4" data-testid="kb-results-pane">
          <CardHeader className="p-0">
            <CardTitle className="text-sm">检索结果</CardTitle>
            <CardDescription className="text-xs">
              {result
                ? `节点 ${result.nodes.length} · 步骤 ${result.steps.length} · skills ${result.skills.length}`
                : "输入关键词后检索已发布知识包步骤与本地 skills 命中。"}
            </CardDescription>
          </CardHeader>
          <CardContent className="mt-2 min-h-0 flex-1 space-y-3 overflow-y-auto p-0">
            {!result ? (
              <p className="text-muted-foreground text-xs" data-testid="kb-results-idle">
                暂无检索结果。
              </p>
            ) : (
              <>
                <section>
                  <h3 className="mb-1 flex items-center gap-1 text-xs font-medium">
                    <Sparkles className="size-3.5" /> skills 命中
                  </h3>
                  {result.skills.length === 0 ? (
                    <p className="text-muted-foreground text-[11px]">无 skills 命中。</p>
                  ) : (
                    <div className="space-y-1.5">
                      {result.skills.map((h) => (
                        <div key={h.chunk_id} className="rounded border bg-muted/20 p-2" data-testid="kb-skill-row">
                          <div className="flex items-center justify-between gap-1">
                            <span className="text-foreground text-xs font-medium">
                              {h.skill_name} / {h.heading}
                            </span>
                            <Badge variant="outline" className="text-[9px]">
                              {h.score}
                            </Badge>
                          </div>
                          <p className="text-muted-foreground mt-1 text-[11px] leading-relaxed">{h.snippet}</p>
                        </div>
                      ))}
                    </div>
                  )}
                </section>

                <section>
                  <h3 className="mb-1 text-xs font-medium">知识包步骤</h3>
                  {result.steps.length === 0 ? (
                    <p className="text-muted-foreground text-[11px]">无匹配的已发布步骤。</p>
                  ) : (
                    <div className="space-y-1.5">
                      {result.steps.map((st) => (
                        <div key={`${st.title}|${st.observation ?? ""}`} className="rounded border bg-muted/20 p-2" data-testid="kb-step-row">
                          <div className="text-foreground text-xs font-medium">{st.title}</div>
                          {st.observation ? (
                            <p className="text-muted-foreground mt-1 text-[11px]">{st.observation}</p>
                          ) : null}
                          {st.action ? (
                            <p className="text-muted-foreground mt-1 font-mono text-[11px]">{st.action}</p>
                          ) : null}
                        </div>
                      ))}
                    </div>
                  )}
                </section>

                <section>
                  <h3 className="mb-1 text-xs font-medium">知识节点命中</h3>
                  {result.nodes.length === 0 ? (
                    <p className="text-muted-foreground text-[11px]">无匹配的已发布节点。</p>
                  ) : (
                    <div className="space-y-1.5">
                      {result.nodes.map((n) => (
                        <div key={n.id} className="rounded border bg-muted/20 p-2" data-testid="kb-search-node-row">
                          <div className="flex items-start justify-between gap-1">
                            <span className="text-foreground text-xs font-medium break-all">{n.name}</span>
                            <div className="flex shrink-0 gap-1">
                              {n.kind ? (
                                <Badge variant="outline" className="text-[9px]">
                                  {KIND_LABEL[n.kind] ?? n.kind}
                                </Badge>
                              ) : null}
                              <Badge variant="secondary" className="text-[9px]">
                                {n.category}
                              </Badge>
                            </div>
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </section>
              </>
            )}
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
