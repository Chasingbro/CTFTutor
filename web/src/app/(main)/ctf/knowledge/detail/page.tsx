"use client";

import * as React from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import { ArrowLeft, BookOpen, Loader2 } from "lucide-react";

import { kbEdgeMeta, kbKindMeta } from "@/components/ctf/kb-graph";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { CtfKBEdge, CtfKBNodeDetail } from "@/lib/types";

export default function CtfKnowledgeDetailPage() {
  return (
    <React.Suspense fallback={null}>
      <CtfKnowledgeDetailRoute />
    </React.Suspense>
  );
}

function CtfKnowledgeDetailRoute() {
  const searchParams = useSearchParams();
  const id = searchParams.get("id") ?? "";
  return <CtfKnowledgeDetailContent key={id} id={id} />;
}

function EdgeList({ nodeId, edges }: { nodeId: string; edges: CtfKBEdge[] }) {
  if (edges.length === 0) {
    return <p className="text-muted-foreground text-sm">暂无已发布的关系。</p>;
  }
  return (
    <div className="flex flex-col gap-1.5">
      {edges.map((e, i) => {
        const meta = kbEdgeMeta[e.kind] ?? kbEdgeMeta.prereq;
        const other = e.src_id === nodeId ? e.dst_id : e.src_id;
        const dir = e.src_id === nodeId ? "→" : "←";
        return (
          <Link
            key={`${e.id ?? i}-${e.src_id}-${e.dst_id}`}
            href={`/ctf/knowledge/detail?id=${encodeURIComponent(other)}`}
            className="flex items-center justify-between gap-2 rounded-md border px-3 py-1.5 text-sm hover:bg-accent"
          >
            <span className="flex items-center gap-2">
              <span className="h-0.5 w-4 rounded-full" style={{ backgroundColor: meta.hex }} />
              <span className="text-muted-foreground text-xs">{meta.label}</span>
              <span className="font-mono text-xs">
                {dir} {other}
              </span>
            </span>
            <span className="text-muted-foreground text-xs">{e.evidence ? "有轨迹证据" : ""}</span>
          </Link>
        );
      })}
    </div>
  );
}

function CtfKnowledgeDetailContent({ id }: { id: string }) {
  const [detail, setDetail] = React.useState<CtfKBNodeDetail | null>(null);
  const [error, setError] = React.useState("");

  React.useEffect(() => {
    if (!id) {
      setError("缺少节点 id");
      return;
    }
    let alive = true;
    setError("");
    void api
      .kbNode(id)
      .then((d) => {
        if (alive) setDetail(d);
      })
      .catch((e) => {
        if (alive) setError(errorText(e));
      });
    return () => {
      alive = false;
    };
  }, [id]);

  if (error) {
    return (
      <div className="flex flex-col gap-3 p-6">
        <BackLink />
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
          {error}
        </div>
      </div>
    );
  }
  if (!detail) {
    return (
      <div className="flex items-center gap-2 p-6 text-muted-foreground text-sm">
        <Loader2 className="size-4 animate-spin" /> 加载节点…
      </div>
    );
  }

  const { node, examples, edges } = detail;
  const meta = kbKindMeta[node.kind] ?? kbKindMeta.concept;
  const Icon = meta.icon;
  const teaching = node.teaching;

  return (
    <div className="flex flex-col gap-6 p-6">
      <BackLink />

      <header className="flex flex-wrap items-start gap-3">
        <span className={`flex size-10 shrink-0 items-center justify-center rounded-lg shadow-sm ${meta.iconBg}`}>
          <Icon className="size-5 text-white" />
        </span>
        <div className="min-w-0">
          <h1 className="font-semibold text-2xl">{node.name}</h1>
          <p className="mt-0.5 flex flex-wrap items-center gap-2 text-muted-foreground text-sm">
            <span className="font-mono text-xs">{node.id}</span>
            <Badge variant="outline">{meta.label}</Badge>
            {node.category ? <Badge variant="outline">{node.category}</Badge> : null}
            {node.aliases.length ? <span className="text-xs">别名：{node.aliases.join(" / ")}</span> : null}
          </p>
        </div>
      </header>

      <div className="grid gap-4 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader className="pb-2">
            <CardTitle className="flex items-center gap-2 text-base">
              <BookOpen className="size-4" /> 教学正文
            </CardTitle>
            <CardDescription>六项结构来自计划书 §6.3；定义与步骤都引用确定性轨迹。</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4 text-sm">
            {teaching?.definition ? <p className="leading-relaxed whitespace-pre-wrap">{teaching.definition}</p> : null}
            {teaching?.recognition?.length ? (
              <section>
                <h3 className="mb-1 font-medium text-xs text-muted-foreground">识别信号</h3>
                <ul className="list-disc space-y-1 pl-5">
                  {teaching.recognition.map((s, i) => (
                    <li key={i}>{s}</li>
                  ))}
                </ul>
              </section>
            ) : null}
            {teaching?.procedure?.length ? (
              <section>
                <h3 className="mb-1 font-medium text-xs text-muted-foreground">操作步骤</h3>
                <ol className="list-decimal space-y-1 pl-5">
                  {teaching.procedure.map((s, i) => (
                    <li key={i}>{s}</li>
                  ))}
                </ol>
              </section>
            ) : null}
            <div className="grid gap-4 md:grid-cols-2">
              <section>
                <h3 className="mb-1 font-medium text-xs text-muted-foreground">工具</h3>
                {teaching?.tools?.length ? (
                  <div className="flex flex-wrap gap-1.5">
                    {teaching.tools.map((t, i) => (
                      <Badge key={i} variant="secondary">
                        {t}
                      </Badge>
                    ))}
                  </div>
                ) : (
                  <p className="text-muted-foreground text-xs">未绑定工具</p>
                )}
              </section>
              <section>
                <h3 className="mb-1 font-medium text-xs text-muted-foreground">坑位</h3>
                {teaching?.pitfalls?.length ? (
                  <ul className="list-disc space-y-1 pl-5">
                    {teaching.pitfalls.map((p, i) => (
                      <li key={i}>{p}</li>
                    ))}
                  </ul>
                ) : (
                  <p className="text-muted-foreground text-xs">暂无</p>
                )}
              </section>
            </div>
            {!teaching ? <p className="text-muted-foreground">该节点还没有教学正文。</p> : null}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="text-base">关系</CardTitle>
            <CardDescription>{edges.length} 条已发布关系</CardDescription>
          </CardHeader>
          <CardContent>
            <EdgeList nodeId={node.id} edges={edges} />
          </CardContent>
        </Card>
      </div>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">本题例子（{examples.length}）</CardTitle>
          <CardDescription>同一个概念在不同题目里的出现位置；点进去可查完整解题步骤。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {examples.length === 0 ? (
            <p className="text-muted-foreground text-sm">还没有已发布的知识包引用这个节点。</p>
          ) : (
            examples.map((ex, i) => (
              <div
                key={`${ex.pack_id}-${ex.step_no}-${i}`}
                className="flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm"
              >
                <div className="min-w-0">
                  <p className="truncate font-medium">{ex.task_name || ex.pack_title}</p>
                  <p className="text-muted-foreground text-xs">
                    步骤 #{ex.step_no} · {ex.step_title}
                    {ex.activity_ids?.length ? ` · 轨迹 ${ex.activity_ids.map((a) => `#${a}`).join(" ")}` : ""}
                  </p>
                </div>
                <div className="flex gap-2">
                  <Button size="sm" variant="outline" asChild>
                    <Link href={`/ctf/challenges/detail?id=${ex.task_id}`}>打开题目</Link>
                  </Button>
                  <Button size="sm" variant="ghost" asChild>
                    <Link href={`/ctf/knowledge/review?pack=${ex.pack_id}`}>读知识包</Link>
                  </Button>
                </div>
              </div>
            ))
          )}
        </CardContent>
      </Card>
    </div>
  );
}

function BackLink() {
  return (
    <div>
      <Button variant="ghost" size="sm" asChild>
        <Link href="/ctf/knowledge">
          <ArrowLeft className="size-4" /> 返回知识库
        </Link>
      </Button>
    </div>
  );
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
