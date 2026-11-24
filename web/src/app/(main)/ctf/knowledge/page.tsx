"use client";

import * as React from "react";

import Link from "next/link";

import { BookOpen, Download, FolderSync, Loader2, Search } from "lucide-react";

import { KnowledgeGraph } from "@/components/ctf/kb-graph";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { api } from "@/lib/api";
import type { CtfKBGraph, CtfKBSearchHit } from "@/lib/types";

const CATEGORIES = ["web", "pwn", "rev", "crypto", "forensics", "misc"];
const ALL = "all";

export default function CtfKnowledgePage() {
  const [category, setCategory] = React.useState(ALL);
  const [query, setQuery] = React.useState("");
  const [hits, setHits] = React.useState<CtfKBSearchHit[]>([]);
  const [graph, setGraph] = React.useState<CtfKBGraph | null>(null);
  const [loading, setLoading] = React.useState(true);
  const [searching, setSearching] = React.useState(false);
  const [exporting, setExporting] = React.useState<"dir" | "zip" | "">("");
  const [exportMsg, setExportMsg] = React.useState("");
  const [error, setError] = React.useState("");

  React.useEffect(() => {
    let alive = true;
    setLoading(true);
    setError("");
    void api
      .kbGraph({ category: category === ALL ? undefined : category })
      .then((g) => {
        if (alive) setGraph(g);
      })
      .catch((e) => {
        if (alive) setError(errorText(e));
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [category]);

  const search = async () => {
    const q = query.trim();
    if (!q) {
      setHits([]);
      return;
    }
    setSearching(true);
    setError("");
    try {
      setHits(await api.kbSearch(q, category === ALL ? undefined : category));
    } catch (e) {
      setError(errorText(e));
    } finally {
      setSearching(false);
    }
  };

  const exportTo = async (mode: "dir" | "zip") => {
    setExporting(mode);
    setError("");
    setExportMsg("");
    try {
      if (mode === "zip") {
        await api.downloadKBExportZip();
        setExportMsg("已下载 zip 快照。");
      } else {
        const res = await api.exportKBPacks();
        setExportMsg(`已导出 ${res.files.length} 个文件到 ${res.dir}`);
      }
    } catch (e) {
      setError(errorText(e));
    } finally {
      setExporting("");
    }
  };

  return (
    <div className="flex flex-col gap-6 p-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="font-semibold text-2xl tracking-tight">知识库</h1>
          <p className="mt-1 text-muted-foreground text-sm">
            沉淀自真实解题轨迹的 CTF 知识图谱。点击任意节点即可查看核心概念、识别信号、实操步骤与关联例题。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button variant="outline" disabled={!!exporting} onClick={() => void exportTo("dir")}>
            {exporting === "dir" ? <Loader2 className="size-4 animate-spin" /> : <FolderSync className="size-4" />}
            导出到 Obsidian
          </Button>
          <Button variant="outline" disabled={!!exporting} onClick={() => void exportTo("zip")}>
            {exporting === "zip" ? <Loader2 className="size-4 animate-spin" /> : <Download className="size-4" />}
            导出压缩包
          </Button>
        </div>
      </header>

      {exportMsg ? (
        <div className="rounded-md border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-emerald-700 text-sm dark:text-emerald-400">
          {exportMsg}
        </div>
      ) : null}

      {error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
      ) : null}

      <div className="flex flex-wrap items-center gap-2">
        <div className="flex items-center gap-2">
          <Input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void search();
            }}
            placeholder="搜概念 / 技法 / 工具，回车搜索"
            className="w-72"
          />
          <Button variant="outline" disabled={searching} onClick={() => void search()}>
            {searching ? <Loader2 className="size-4 animate-spin" /> : <Search className="size-4" />}
            搜索
          </Button>
        </div>
        <Select value={category} onValueChange={setCategory}>
          <SelectTrigger className="w-40">
            <SelectValue placeholder="全部赛道" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部赛道</SelectItem>
            {CATEGORIES.map((c) => (
              <SelectItem key={c} value={c}>
                {c}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>

      {hits.length > 0 ? (
        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="text-base">搜索结果 {hits.length}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            {hits.map((h) => (
              <Link
                key={h.id}
                href={`/ctf/knowledge/detail?id=${encodeURIComponent(h.id)}`}
                className="flex items-start justify-between gap-3 rounded-md border px-3 py-2 text-sm transition-colors hover:bg-accent"
              >
                <span className="flex min-w-0 items-start gap-2">
                  <BookOpen className="mt-0.5 size-4 shrink-0 text-blue-500" />
                  <span className="min-w-0">
                    <span className="font-medium">{h.name}</span>
                    <span className="text-muted-foreground ml-2 font-mono text-xs">{h.id}</span>
                    <span className="text-muted-foreground mt-0.5 block truncate text-xs">
                      {h.teaching?.definition || "（无定义）"}
                    </span>
                  </span>
                </span>
                <Badge variant="outline" className="shrink-0">
                  命中 {h.reason}
                </Badge>
              </Link>
            ))}
          </CardContent>
        </Card>
      ) : null}

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">概念关系图</CardTitle>
          <CardDescription>
            {graph ? `${graph.nodes.length} 个节点 · ${graph.edges.length} 条关系` : "加载中…"}
            {graph?.truncated ? " · 已截断展示" : ""}
          </CardDescription>
        </CardHeader>
        <CardContent>
          {loading ? (
            <div className="flex h-[520px] items-center justify-center text-muted-foreground text-sm">
              <Loader2 className="mr-2 size-4 animate-spin" /> 加载知识图…
            </div>
          ) : (
            <KnowledgeGraph
              nodes={graph?.nodes ?? []}
              edges={graph?.edges ?? []}
              emptyHint="还没有已发布的知识节点。先在题目详情页生成并审阅知识包。"
              className="h-[520px]"
            />
          )}
        </CardContent>
      </Card>
    </div>
  );
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
