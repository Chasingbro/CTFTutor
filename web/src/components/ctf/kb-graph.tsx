"use client";
"use no memo";

import * as React from "react";

import Link from "next/link";

import {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  type NodeProps,
  Panel,
  Position,
  ReactFlow,
  ReactFlowProvider,
  type Edge as RFEdge,
  type Node as RFNode,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";

import { ArrowRight, BookOpen, Lightbulb, type LucideIcon, Wrench } from "lucide-react";

import { ScrollArea } from "@/components/ui/scroll-area";
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import type { CtfKBEdge, CtfKBGraphNode, CtfKBKind, CtfKBTeaching } from "@/lib/types";
import { cn } from "@/lib/utils";

export const kbKindMeta: Record<CtfKBKind, { label: string; icon: LucideIcon; hex: string; iconBg: string }> = {
  concept: { label: "概念", icon: BookOpen, hex: "#3b82f6", iconBg: "bg-blue-500" },
  technique: { label: "技法", icon: Lightbulb, hex: "#8b5cf6", iconBg: "bg-violet-500" },
  tool: { label: "工具", icon: Wrench, hex: "#f59e0b", iconBg: "bg-amber-500" },
  heuristic: { label: "经验", icon: ArrowRight, hex: "#10b981", iconBg: "bg-emerald-500" },
};

export const kbEdgeMeta: Record<string, { label: string; hex: string; dashed?: boolean }> = {
  prereq: { label: "前置", hex: "#64748b" },
  part_of: { label: "属于", hex: "#3b82f6" },
  alternative: { label: "替代", hex: "#f59e0b", dashed: true },
  uses: { label: "使用", hex: "#8b5cf6", dashed: true },
};

const COL_W = 300;
const ROW_H = 120;

type KBNodeData = { node: CtfKBGraphNode };
type KBRFNode = RFNode<KBNodeData, "kb">;

// computeKBLayout 取最长路径分层；遇到环就退化成按输入顺序排布，保证不会死循环。
function computeKBLayout(nodes: CtfKBGraphNode[], edges: KBEdgeForLayout[]): Map<string, { x: number; y: number }> {
  const order = nodes.map((n) => n.id);
  const idset = new Set(order);
  const valid = edges.filter((e) => idset.has(e.src_id) && idset.has(e.dst_id) && e.src_id !== e.dst_id);
  const succ = new Map<string, string[]>();
  const indeg = new Map<string, number>(order.map((id) => [id, 0]));
  for (const e of valid) {
    const arr = succ.get(e.src_id);
    if (arr) arr.push(e.dst_id);
    else succ.set(e.src_id, [e.dst_id]);
    indeg.set(e.dst_id, (indeg.get(e.dst_id) ?? 0) + 1);
  }
  const layer = new Map<string, number>(order.map((id) => [id, 0]));
  const queue = order.filter((id) => (indeg.get(id) ?? 0) === 0);
  for (let qi = 0; qi < queue.length; qi++) {
    const u = queue[qi];
    for (const v of succ.get(u) ?? []) {
      layer.set(v, Math.max(layer.get(v) ?? 0, (layer.get(u) ?? 0) + 1));
      const d = (indeg.get(v) ?? 0) - 1;
      indeg.set(v, d);
      if (d === 0) queue.push(v);
    }
  }
  const maxLayer = Math.max(0, ...layer.values());
  const columns: string[][] = Array.from({ length: maxLayer + 1 }, () => []);
  for (const id of order) columns[layer.get(id) ?? 0].push(id);
  const maxCount = Math.max(1, ...columns.map((c) => c.length));
  const midline = ((maxCount - 1) * ROW_H) / 2;
  const pos = new Map<string, { x: number; y: number }>();
  columns.forEach((ids, c) => {
    const startY = midline - ((ids.length - 1) * ROW_H) / 2;
    ids.forEach((id, i) => {
      pos.set(id, { x: c * COL_W, y: startY + i * ROW_H });
    });
  });
  return pos;
}

type KBEdgeForLayout = { src_id: string; dst_id: string };

function KBNodeCard({ data, selected }: NodeProps<KBRFNode>) {
  const n = data.node;
  const meta = kbKindMeta[n.kind] ?? kbKindMeta.concept;
  const Icon = meta.icon;
  return (
    <div
      className={cn(
        "w-[220px] cursor-pointer rounded-2xl border-2 transition-colors",
        selected ? "border-blue-500" : "border-transparent",
      )}
    >
      <div className="group relative rounded-[14px] border border-black/[0.06] bg-white shadow-sm transition-shadow hover:shadow-lg dark:border-white/10 dark:bg-neutral-900">
        <Handle
          type="target"
          position={Position.Left}
          className="!size-2 !border-2 !border-neutral-300 !bg-white opacity-0 transition-opacity group-hover:opacity-100 dark:!border-neutral-600 dark:!bg-neutral-800"
        />
        <div className="flex items-center gap-2 px-3 pt-3 pb-1.5">
          <span className={cn("flex size-6 shrink-0 items-center justify-center rounded-lg shadow-sm", meta.iconBg)}>
            <Icon className="size-3.5 text-white" />
          </span>
          <span className="grow truncate text-[13px] font-semibold text-neutral-700 dark:text-neutral-100">
            {n.name}
          </span>
        </div>
        <div className="line-clamp-2 px-3 pb-2 text-[12px] leading-snug text-neutral-500 dark:text-neutral-400">
          {n.teaching?.definition || n.id}
        </div>
        <div className="flex items-center justify-between gap-2 px-3 pb-2.5">
          <span className="text-[10px] text-neutral-400 dark:text-neutral-500">
            {meta.label}
            {n.role === "introduced" ? " · 本题引入" : ""}
          </span>
          <span className="shrink-0 font-mono text-[10px] text-neutral-400 dark:text-neutral-500">{n.id}</span>
        </div>
        <Handle
          type="source"
          position={Position.Right}
          className="!size-2 !border-2 !border-neutral-300 !bg-white opacity-0 transition-opacity group-hover:opacity-100 dark:!border-neutral-600 dark:!bg-neutral-800"
        />
      </div>
    </div>
  );
}

const nodeTypes = { kb: KBNodeCard };

function TeachingBlock({ teaching }: { teaching: CtfKBTeaching }) {
  const rows: { label: string; items: string[] }[] = [
    { label: "识别信号", items: teaching.recognition ?? [] },
    { label: "操作步骤", items: teaching.procedure ?? [] },
    { label: "工具", items: teaching.tools ?? [] },
    { label: "坑位", items: teaching.pitfalls ?? [] },
  ];
  return (
    <div className="flex flex-col gap-3">
      {teaching.definition ? (
        <p className="text-sm leading-relaxed whitespace-pre-wrap">{teaching.definition}</p>
      ) : null}
      {rows.map((r) =>
        r.items.length === 0 ? null : (
          <section key={r.label}>
            <h4 className="text-muted-foreground mb-1 text-xs font-medium">{r.label}</h4>
            <ul className="list-disc pl-5 text-sm leading-relaxed">
              {r.items.map((s, i) => (
                <li key={i}>{s}</li>
              ))}
            </ul>
          </section>
        ),
      )}
    </div>
  );
}

function KBNodeSheet({ node, onOpenChange }: { node: CtfKBGraphNode | null; onOpenChange: (open: boolean) => void }) {
  const meta = node ? (kbKindMeta[node.kind] ?? kbKindMeta.concept) : null;
  const Icon = meta?.icon;
  return (
    <Sheet open={node !== null} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-md">
        {node && meta && Icon ? (
          <>
            <SheetHeader className="border-b p-4">
              <div className="flex items-center gap-2.5 pr-8">
                <span
                  className={cn("flex size-8 shrink-0 items-center justify-center rounded-lg shadow-sm", meta.iconBg)}
                >
                  <Icon className="size-4 text-white" />
                </span>
                <div className="min-w-0">
                  <SheetTitle className="leading-tight">{node.name}</SheetTitle>
                  <span className="text-muted-foreground font-mono text-xs">{node.id}</span>
                </div>
              </div>
            </SheetHeader>
            <ScrollArea className="min-h-0 flex-1">
              <div className="flex flex-col gap-4 p-4">
                {node.teaching ? (
                  <TeachingBlock teaching={node.teaching} />
                ) : (
                  <p className="text-muted-foreground text-sm">该节点还没有教学正文。</p>
                )}
                {node.step_nos?.length ? (
                  <p className="text-muted-foreground text-xs">出现于步骤 {node.step_nos.join("、")}</p>
                ) : null}
                <Link
                  href={`/ctf/knowledge/detail?id=${encodeURIComponent(node.id)}`}
                  className="text-primary text-sm hover:underline"
                >
                  打开节点详情与本题例子 →
                </Link>
              </div>
            </ScrollArea>
          </>
        ) : null}
      </SheetContent>
    </Sheet>
  );
}

function KBGraphInner({
  nodes,
  edges,
  emptyHint,
  interactive = true,
}: {
  nodes: CtfKBGraphNode[];
  edges: CtfKBEdge[];
  emptyHint: string;
  interactive: boolean;
}) {
  const [selected, setSelected] = React.useState<CtfKBGraphNode | null>(null);
  const layout = React.useMemo(() => computeKBLayout(nodes, edges), [nodes, edges]);
  const nodesById = React.useMemo(() => new Map(nodes.map((n) => [n.id, n])), [nodes]);

  React.useEffect(() => {
    setSelected((cur) => (cur ? (nodesById.get(cur.id) ?? cur) : cur));
  }, [nodesById]);

  const rfNodes = React.useMemo<KBRFNode[]>(
    () =>
      nodes.map((n) => ({
        id: n.id,
        type: "kb" as const,
        position: layout.get(n.id) ?? { x: 0, y: 0 },
        data: { node: n },
        sourcePosition: Position.Right,
        targetPosition: Position.Left,
      })),
    [nodes, layout],
  );

  const rfEdges = React.useMemo<RFEdge[]>(
    () =>
      edges
        .filter((e) => nodesById.has(e.src_id) && nodesById.has(e.dst_id))
        .map((e, i) => {
          const meta = kbEdgeMeta[e.kind] ?? kbEdgeMeta.prereq;
          return {
            id: `kbe${e.id ?? i}-${e.src_id}-${e.dst_id}-${e.kind}`,
            source: e.src_id,
            target: e.dst_id,
            label: meta.label,
            type: "default",
            labelShowBg: false,
            labelStyle: { fontSize: 10, fontWeight: 600, fill: meta.hex },
            style: {
              stroke: meta.hex,
              strokeWidth: 2,
              strokeOpacity: 0.6,
              strokeDasharray: meta.dashed ? "6 4" : undefined,
            },
            markerEnd: { type: MarkerType.ArrowClosed, color: meta.hex, width: 14, height: 14 },
          } satisfies RFEdge;
        }),
    [edges, nodesById],
  );

  return (
    <>
      <ReactFlow
        nodes={rfNodes}
        edges={rfEdges}
        onNodeClick={interactive ? (_, n) => setSelected(n.data.node) : undefined}
        nodeTypes={nodeTypes}
        nodesDraggable={interactive}
        nodesConnectable={false}
        elementsSelectable={interactive}
        fitView
        fitViewOptions={{ padding: 0.2 }}
        proOptions={{ hideAttribution: true }}
        onlyRenderVisibleElements
        minZoom={0.1}
        className="!bg-[#f0f2f7] dark:!bg-neutral-950"
      >
        <Background
          variant={BackgroundVariant.Dots}
          gap={16}
          size={1}
          className="text-neutral-400/50 dark:text-neutral-700/60"
        />
        <Controls
          showInteractive={false}
          className="!rounded-lg !border !shadow-sm [&>button]:!border-border [&>button]:!bg-card [&>button:hover]:!bg-accent [&_svg]:!fill-foreground"
        />
        <MiniMap
          pannable
          zoomable
          className="!rounded-lg !border !bg-card !shadow-sm"
          maskColor="rgb(148 163 184 / 0.18)"
          nodeColor={(node) => {
            const data = node.data as KBNodeData | undefined;
            return data?.node ? (kbKindMeta[data.node.kind]?.hex ?? "#94a3b8") : "#94a3b8";
          }}
          nodeStrokeWidth={0}
          nodeBorderRadius={4}
        />
        <Panel position="top-left">
          <div className="bg-card/95 flex flex-col gap-2 rounded-lg border p-3 text-xs shadow-sm backdrop-blur">
            {nodes.length === 0 ? <span className="text-muted-foreground">{emptyHint}</span> : null}
            <div className="flex flex-wrap gap-x-3 gap-y-1.5">
              {(Object.keys(kbKindMeta) as CtfKBKind[]).map((k) => {
                const m = kbKindMeta[k];
                const Icon = m.icon;
                return (
                  <span key={k} className="text-foreground inline-flex items-center gap-1.5">
                    <span className={cn("flex size-4 items-center justify-center rounded", m.iconBg)}>
                      <Icon className="size-2.5 text-white" />
                    </span>
                    {m.label}
                  </span>
                );
              })}
            </div>
            <div className="border-border/60 text-muted-foreground flex flex-wrap gap-x-3 gap-y-1.5 border-t pt-2">
              {Object.entries(kbEdgeMeta).map(([k, v]) => (
                <span key={k} className="inline-flex items-center gap-1.5">
                  <span className="h-0.5 w-4 rounded-full" style={{ backgroundColor: v.hex }} />
                  {v.label}
                </span>
              ))}
            </div>
          </div>
        </Panel>
      </ReactFlow>
      <KBNodeSheet node={selected} onOpenChange={(o) => !o && setSelected(null)} />
    </>
  );
}

export function KnowledgeGraph({
  nodes,
  edges,
  className,
  emptyHint = "暂无知识节点",
  interactive = true,
}: {
  nodes: CtfKBGraphNode[];
  edges: CtfKBEdge[];
  className?: string;
  emptyHint?: string;
  interactive?: boolean;
}) {
  return (
    <div className={cn("w-full overflow-hidden rounded-xl", className)}>
      <ReactFlowProvider>
        <KBGraphInner nodes={nodes} edges={edges} emptyHint={emptyHint} interactive={interactive} />
      </ReactFlowProvider>
    </div>
  );
}
