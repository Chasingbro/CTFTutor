"use client";

import {
  Background,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  type NodeProps,
  Position,
  ReactFlow,
  ReactFlowProvider,
  type Edge as RFEdge,
  type Node as RFNode,
  useReactFlow,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";
import * as React from "react";

import {
  AlertTriangle,
  ArrowRight,
  BookOpen,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Compass,
  Crosshair,
  Flame,
  GitBranch,
  Lightbulb,
  Lock,
  MessageSquarePlus,
  Pause,
  Pin,
  Play,
  Plus,
  RefreshCw,
  Search,
  ShieldCheck,
  Sparkles,
  X,
  XCircle,
} from "lucide-react";

import { ChallengeVaultInspector, phaseMeta } from "@/components/ctf/challenge-vault-panel";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type {
  ChallengeStatesResponse,
  Edge,
  IntelGraphResponse,
  IntelKBMatchesResponse,
  TaskChallengeState,
  TaskNode,
} from "@/lib/types";

interface ParsedPayload {
  summary?: string;
  text?: string;
  title?: string;
  direction?: string;
  goal?: string;
  detail?: string;
  dismiss_reason?: string;
  pinned?: boolean;
  evidence_refs?: Record<string, unknown>;
  challenge_key?: string;
  race_group_id?: string;
  branch_id?: string;
  strategy?: string;
  turn_used?: number;
  turn_budget?: number;
  reflection_count?: number;
  latest_action?: string;
  race_outcome?: string;
  continues_from?: number;
  continuation_depth?: number;
  prev_work_dir?: string;
}

function strategyLabel(key?: string): string {
  switch (key) {
    case "hypothesis_first":
      return "假设快攻";
    case "deep_analysis":
      return "源码深挖";
    case "waf_protocol":
      return "WAF绕过";
    case "scout_recon":
      return "L1侦察";
    default:
      return key || "";
  }
}

function parsePayload(raw?: string): ParsedPayload {
  if (!raw) return {};
  try {
    const obj = JSON.parse(raw);
    if (obj && typeof obj === "object") return obj as ParsedPayload;
  } catch {
    return { summary: raw };
  }
  return {};
}

function nodeLabel(n: TaskNode): string {
  const p = parsePayload(n.payload);
  return (p.summary || p.text || p.title || p.direction || p.goal || p.detail || `${n.type} #${n.id}`).trim();
}

function originBadge(origin?: string): { text: string; cls: string } {
  switch (origin) {
    case "human":
      return { text: "人", cls: "border-amber-500/40 bg-amber-500/15 text-amber-600 dark:text-amber-300" };
    case "probe":
      return { text: "探针", cls: "border-emerald-500/40 bg-emerald-500/15 text-emerald-600 dark:text-emerald-300" };
    case "planner":
      return { text: "规划", cls: "border-sky-500/40 bg-sky-500/15 text-sky-600 dark:text-sky-300" };
    case "worker":
    case "cli":
      return { text: "AI", cls: "border-indigo-500/40 bg-indigo-500/15 text-indigo-600 dark:text-indigo-300" };
    default:
      return { text: "未知", cls: "border-border bg-muted text-muted-foreground" };
  }
}

function isEditableIntelNode(n: TaskNode): boolean {
  if (n.inherited || n.origin === "probe") return false;
  if (n.type === "fact") return n.state !== "origin";
  return n.type === "finding" || n.type === "guidance";
}

function canAnchorGuidanceTarget(n: TaskNode): boolean {
  return !n.inherited && n.type !== "digest" && n.type !== "guidance";
}

function kindTitle(n: TaskNode): string {
  if (n.type === "fact" && n.state === "origin") return "起点";
  switch (n.type) {
    case "guidance":
      return "人工批注";
    case "fact":
      return n.state === "hypothesis" ? "待核实假设" : "线索";
    case "finding":
      return "突破发现";
    case "intent":
      return "探索意图";
    case "goal":
      return "目标";
    case "digest":
      return "冷图摘要";
    case "hint":
      return "提示";
    default:
      return n.type;
  }
}

function stateBadge(n: TaskNode): { text: string; cls: string } | null {
  if (n.type === "fact" && n.state === "origin") return null;
  switch (n.state) {
    case "running":
      return { text: "运行中", cls: "bg-sky-500/15 text-sky-600 dark:text-sky-300" };
    case "open":
      return { text: "待执行", cls: "bg-slate-500/15 text-slate-600 dark:text-slate-300" };
    case "done":
    case "confirmed":
    case "met":
      return {
        text: n.state === "confirmed" ? "已证实" : "完成",
        cls: "bg-emerald-500/15 text-emerald-600 dark:text-emerald-300",
      };
    case "hypothesis":
      return { text: "待核实", cls: "bg-violet-500/15 text-violet-600 dark:text-violet-300" };
    case "dismissed":
      return { text: "死路", cls: "bg-rose-500/15 text-rose-600 dark:text-rose-300" };
    case "active":
      return {
        text: n.type === "guidance" ? "待采纳" : "活跃",
        cls: "bg-amber-500/15 text-amber-600 dark:text-amber-300",
      };
    case "adopted":
      return { text: "已采纳", cls: "bg-emerald-500/15 text-emerald-600 dark:text-emerald-300" };
    case "archived":
      return { text: "已归档", cls: "bg-muted text-muted-foreground" };
    case "blocked":
    case "exhausted":
    case "stopped":
      return { text: n.state, cls: "bg-orange-500/15 text-orange-600 dark:text-orange-300" };
    default:
      return n.state ? { text: n.state, cls: "bg-muted text-muted-foreground" } : null;
  }
}

interface IntelRFNodeData {
  [key: string]: unknown;
  node: TaskNode;
  selected: boolean;
  dimmed: boolean;
  pulsing: boolean;
  canWrite: boolean;
  guidanceCount: number;
  onQuickAction: (nodeId: string, action: "guidance" | "pin" | "deadend") => void;
}

type IntelRFNode = RFNode<IntelRFNodeData, "intel">;

function IntelNodeCard({ data }: NodeProps<IntelRFNode>) {
  const { node, selected, dimmed, pulsing, canWrite, guidanceCount, onQuickAction } = data;
  const p = parsePayload(node.payload);
  const pinned = Boolean(p.pinned);
  const orig = originBadge(node.origin);
  const st = stateBadge(node);
  const isRunning = !node.inherited && node.type === "intent" && node.state === "running";
  const isDismissed = node.state === "dismissed";
  const isHypothesis = node.type === "fact" && node.state === "hypothesis";
  const isGuidance = node.type === "guidance";
  const isProbe = node.origin === "probe";

  let frameCls = "border-border border-l-4 border-l-slate-400 bg-card";
  if (isGuidance) {
    frameCls = "border-amber-500/70 border-l-4 border-l-amber-500 bg-amber-50/75 dark:bg-amber-950/35";
  } else if (node.type === "finding") {
    frameCls = "border-rose-500/70 border-l-4 border-l-rose-500 bg-rose-50/55 dark:bg-rose-950/30";
  } else if (isProbe) {
    frameCls = "border-emerald-500/70 border-l-4 border-l-emerald-500 bg-emerald-50/60 dark:bg-emerald-950/30";
  } else if (isDismissed) {
    frameCls = "border-dashed border-slate-400/60 border-l-4 border-l-slate-400 bg-muted/50 opacity-75";
  } else if (isHypothesis) {
    frameCls = "border-dashed border-violet-500/60 border-l-4 border-l-violet-500 bg-violet-50/35 dark:bg-violet-950/20";
  } else if (node.type === "fact" && node.state === "origin") {
    frameCls = "border-violet-500/60 border-l-4 border-l-violet-600 bg-violet-50/50 dark:bg-violet-950/30";
  } else if (node.type === "goal") {
    frameCls = "border-indigo-500/60 border-l-4 border-l-indigo-500 bg-indigo-50/45 dark:bg-indigo-950/25";
  } else if (isRunning) {
    frameCls = "border-sky-500/80 border-l-4 border-l-sky-500 bg-sky-50/65 dark:bg-sky-950/35";
  } else if (node.type === "intent" && (node.state === "exhausted" || node.state === "blocked")) {
    frameCls = "border-orange-500/70 border-l-4 border-l-orange-500 bg-orange-50/50 dark:bg-orange-950/25";
  } else if (node.type === "intent" && node.state === "done") {
    frameCls = "border-teal-500/65 border-l-4 border-l-teal-500 bg-teal-50/40 dark:bg-teal-950/20";
  } else if (node.type === "intent") {
    frameCls = "border-sky-400/60 border-l-4 border-l-sky-400 bg-card";
  } else if (node.type === "fact" && node.state === "confirmed") {
    frameCls = "border-emerald-500/60 border-l-4 border-l-emerald-500 bg-emerald-50/35 dark:bg-emerald-950/20";
  } else if (node.origin === "human") {
    frameCls = "border-amber-500/55 border-l-4 border-l-amber-500 bg-card";
  }

  return (
    <div
      className={[
        "group relative w-[240px] rounded-lg border px-3 py-2 shadow-xs transition-all",
        frameCls,
        selected ? "ring-2 ring-primary ring-offset-1 ring-offset-background" : "",
        dimmed ? "opacity-25" : "opacity-100",
        pulsing ? "ring-2 ring-amber-400 shadow-md" : "",
      ].join(" ")}
    >
      <Handle type="target" position={Position.Left} className="!size-2 !border-background !bg-muted-foreground/60" />
      <Handle type="source" position={Position.Right} className="!size-2 !border-background !bg-muted-foreground/60" />

      {/* 悬浮快捷操作条（仅具写权限且节点允许操作时显示） */}
      {canWrite && !node.inherited && (
        <div className="pointer-events-none absolute -top-7 right-1 flex items-center gap-1 rounded-md border bg-popover px-1 py-0.5 opacity-0 shadow-sm transition-opacity group-hover:pointer-events-auto group-hover:opacity-100">
          {canAnchorGuidanceTarget(node) && (
            <button
              type="button"
              title="挂载批注"
              onClick={(e) => {
                e.stopPropagation();
                onQuickAction(node.id, "guidance");
              }}
              className="rounded px-1.5 py-0.5 text-[10px] hover:bg-accent"
            >
              +批注
            </button>
          )}
          {isEditableIntelNode(node) && (
            <button
              type="button"
              title={pinned ? "取消置顶" : "置顶焦点"}
              onClick={(e) => {
                e.stopPropagation();
                onQuickAction(node.id, "pin");
              }}
              className="rounded px-1.5 py-0.5 text-[10px] hover:bg-accent"
            >
              {pinned ? "取消焦点" : "★焦点"}
            </button>
          )}
          {isEditableIntelNode(node) && node.type !== "guidance" && !isDismissed && (
            <button
              type="button"
              title="标记为死路"
              onClick={(e) => {
                e.stopPropagation();
                onQuickAction(node.id, "deadend");
              }}
              className="rounded px-1.5 py-0.5 text-[10px] text-rose-600 hover:bg-rose-500/10"
            >
              ✕死路
            </button>
          )}
        </div>
      )}

      {/* 顶栏：类型 + ID + 来源 + 状态 */}
      <div className="flex items-center justify-between gap-1 text-[10px]">
        <div className="flex min-w-0 items-center gap-1">
          {isRunning && <span className="size-2 shrink-0 animate-pulse rounded-full bg-sky-500" />}
          {isProbe && <ShieldCheck className="size-3 shrink-0 text-emerald-600" />}
          {isGuidance && <Lightbulb className="size-3 shrink-0 text-amber-600" />}
          <span className="truncate font-medium text-muted-foreground">
            {kindTitle(node)} #{node.id}
          </span>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <span className={`rounded border px-1 py-0 text-[9px] ${orig.cls}`}>{orig.text}</span>
          {st && <span className={`rounded px-1 py-0 text-[9px] font-medium ${st.cls}`}>{st.text}</span>}
        </div>
      </div>

      {/* 正文：1-2 行 summary */}
      <p
        title={nodeLabel(node)}
        className={[
          "mt-1 line-clamp-2 text-xs leading-snug text-foreground",
          isDismissed ? "line-through text-muted-foreground" : "",
        ].join(" ")}
      >
        {nodeLabel(node)}
      </p>

      {/* 融合策略 / 分支进度条（Worker 意图或赛马分支节点展示） */}
      {(p.strategy || p.race_outcome || (typeof p.turn_budget === "number" && p.turn_budget > 0)) && (
        <div className="mt-1.5 space-y-1">
          <div className="flex flex-wrap items-center gap-1 text-[9px]">
            {p.strategy && (
              <span className="rounded bg-indigo-500/15 px-1 py-0.5 font-medium text-indigo-700 dark:text-indigo-300">
                {strategyLabel(p.strategy)}
              </span>
            )}
            {p.race_outcome === "winner" && (
              <span className="rounded bg-emerald-500/15 px-1 py-0.5 font-medium text-emerald-700 dark:text-emerald-300">
                🏆 胜出
              </span>
            )}
            {p.race_outcome === "race_lost" && (
              <span className="rounded bg-muted px-1 py-0.5 text-muted-foreground">⏸ 已早停</span>
            )}
            {typeof p.reflection_count === "number" && p.reflection_count > 0 && (
              <span className="rounded bg-amber-500/15 px-1 py-0.5 text-amber-700 dark:text-amber-300">
                反思×{p.reflection_count}
              </span>
            )}
          </div>
          {typeof p.turn_budget === "number" && p.turn_budget > 0 && (
            <div className="flex items-center gap-1.5">
              <div className="h-1 flex-1 overflow-hidden rounded-full bg-muted">
                <div
                  className="h-full rounded-full bg-primary transition-all"
                  style={{ width: `${Math.min(100, Math.round(((p.turn_used ?? 0) / p.turn_budget) * 100))}%` }}
                />
              </div>
              <span className="font-mono text-[9px] text-muted-foreground tabular-nums">
                {p.turn_used ?? 0}/{p.turn_budget}轮
              </span>
            </div>
          )}
          {p.latest_action && isRunning && (
            <div className="truncate font-mono text-[9px] text-sky-600 dark:text-sky-400" title={p.latest_action}>
              ▶ {p.latest_action}
            </div>
          )}
        </div>
      )}

      {/* 底栏：焦点 / 批注计数 / 只读 */}
      <div className="mt-1.5 flex items-center justify-between gap-1 text-[10px] text-muted-foreground">
        <div className="flex items-center gap-1.5">
          {pinned && (
            <span className="inline-flex items-center gap-0.5 font-medium text-amber-600 dark:text-amber-400">
              <Pin className="size-2.5" /> 焦点
            </span>
          )}
          {guidanceCount > 0 && (
            <span className="inline-flex items-center gap-0.5 text-amber-600 dark:text-amber-400">
              <Lightbulb className="size-2.5" /> {guidanceCount} 批注
            </span>
          )}
        </div>
        {node.inherited && (
          <span className="inline-flex items-center gap-0.5 text-[9px]">
            <Lock className="size-2.5" /> 继承只读
          </span>
        )}
      </div>
    </div>
  );
}

interface TargetBoxData extends Record<string, unknown> {
  boxId: string;
  title: string;
  activeWorkers: number;
  clueCount: number;
  hasWinner: boolean;
  isDone: boolean;
  progressText?: string;
  latestAction?: string;
  primaryIntentId?: string;
  focusedMode: boolean;
  collapsed: boolean;
  challengeState?: TaskChallengeState;
  onEnterSubgraph: (boxId: string) => void;
  onJumpSession?: (intentId: string) => void;
}

type TargetBoxRFNode = RFNode<TargetBoxData, "targetBox">;

function TargetBoxNode({ data }: NodeProps<TargetBoxRFNode>) {
  const {
    boxId,
    title,
    activeWorkers,
    clueCount,
    hasWinner,
    isDone,
    progressText,
    latestAction,
    primaryIntentId,
    focusedMode,
    collapsed,
    challengeState,
    onEnterSubgraph,
    onJumpSession,
  } = data;

  const vaultBadges = challengeState ? (
    <div className="mt-1 flex flex-wrap items-center gap-1 text-[10px]">
      <span className={`rounded border px-1 py-0 font-medium ${phaseMeta(challengeState.phase).cls}`}>
        {phaseMeta(challengeState.phase).label}
      </span>
      {challengeState.flags_total > 0 ? (
        <span className="rounded border border-emerald-500/30 bg-emerald-500/10 px-1 py-0 font-mono text-emerald-700 dark:text-emerald-300">
          🚩 {challengeState.flags_solved}/{challengeState.flags_total}
        </span>
      ) : null}
      {challengeState.hot_container ? (
        <span className="rounded border border-emerald-500/40 bg-emerald-500/15 px-1 py-0 text-emerald-700 dark:text-emerald-300">
          🟢 热容器
        </span>
      ) : null}
      {challengeState.footholds.filter((f) => f.active).length > 0 ? (
        <span className="rounded bg-muted px-1 py-0 text-muted-foreground">
          立足点 {challengeState.footholds.filter((f) => f.active).length}
        </span>
      ) : null}
      {challengeState.tunnels.filter((t) => t.active).length > 0 ? (
        <span className="rounded bg-sky-500/10 px-1 py-0 text-sky-700 dark:text-sky-300">
          隧道 {challengeState.tunnels.filter((t) => t.active).length}
        </span>
      ) : null}
    </div>
  ) : null;

  // 总览视图下的紧凑子图卡片（已完成自动折叠为胶囊，在跑为固定大小子图卡，防止画布无限扩大）
  if (!focusedMode) {
    return (
      <div
        className={[
          "flex h-full w-full flex-col justify-between rounded-xl border-2 bg-card p-3 shadow-sm transition-colors hover:border-primary/60",
          activeWorkers > 0
            ? "border-sky-500/70 bg-sky-500/[0.04]"
            : hasWinner || isDone
              ? "border-emerald-500/45 bg-emerald-500/[0.03]"
              : "border-border/80",
        ].join(" ")}
      >
        <div className="flex items-center justify-between gap-2 text-xs">
          <div className="flex min-w-0 items-center gap-1.5">
            {activeWorkers > 0 ? (
              <span className="size-2 shrink-0 animate-pulse rounded-full bg-sky-500" />
            ) : hasWinner || isDone ? (
              <CheckCircle2 className="size-3.5 shrink-0 text-emerald-600" />
            ) : (
              <Crosshair className="size-3.5 shrink-0 text-muted-foreground" />
            )}
            <span className="truncate font-semibold text-foreground" title={title}>
              {title}
            </span>
          </div>
          <div className="flex shrink-0 items-center gap-1 text-[10px]">
            {activeWorkers > 0 ? (
              <span className="rounded bg-sky-500/15 px-1.5 py-0.5 font-medium text-sky-700 dark:text-sky-300">
                在跑·{activeWorkers}路
              </span>
            ) : isDone ? (
              <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 text-emerald-700 dark:text-emerald-300">
                已收束
              </span>
            ) : null}
            <span className="text-muted-foreground">{clueCount}线索</span>
          </div>
        </div>

        {vaultBadges}

        {!collapsed && (
          <div className="mt-1.5 space-y-1 text-[11px] text-muted-foreground">
            {progressText ? <div className="font-mono text-[10px] text-sky-700 dark:text-sky-300">{progressText}</div> : null}
            {latestAction ? (
              <div className="truncate font-mono text-[10px]" title={latestAction}>
                ▶ {latestAction}
              </div>
            ) : null}
          </div>
        )}

        <div className="mt-2 flex items-center justify-end gap-1.5 text-[10px]">
          {primaryIntentId && onJumpSession ? (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                onJumpSession(primaryIntentId);
              }}
              className="rounded border bg-background px-2 py-0.5 hover:bg-accent"
            >
              跳会话
            </button>
          ) : null}
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              onEnterSubgraph(boxId);
            }}
            className="rounded bg-primary/90 px-2 py-0.5 font-medium text-primary-foreground hover:bg-primary"
          >
            进入子图 →
          </button>
        </div>
      </div>
    );
  }

  // 单题专属子图容器（向右完整延伸）
  return (
    <div
      className={[
        "h-full w-full rounded-xl border-2 bg-card/45 shadow-sm backdrop-blur-[1px]",
        hasWinner
          ? "border-emerald-500/60 bg-emerald-500/[0.03]"
          : activeWorkers > 0
            ? "border-sky-500/60 bg-sky-500/[0.03]"
            : "border-border/80",
      ].join(" ")}
    >
      <div className="flex items-center justify-between gap-2 rounded-t-[10px] border-b bg-muted/50 px-3 py-1.5 text-xs">
        <div className="flex min-w-0 items-center gap-1.5">
          {activeWorkers > 0 ? (
            <span className="size-2 shrink-0 animate-pulse rounded-full bg-sky-500" />
          ) : hasWinner ? (
            <ShieldCheck className="size-3.5 shrink-0 text-emerald-600" />
          ) : (
            <Crosshair className="size-3.5 shrink-0 text-muted-foreground" />
          )}
          <span className="truncate font-semibold text-foreground" title={title}>
            {title}
          </span>
        </div>
        <div className="flex shrink-0 items-center gap-1.5 text-[10px] text-muted-foreground">
          {activeWorkers > 0 && (
            <span className="rounded bg-sky-500/15 px-1.5 py-0.5 font-medium text-sky-700 dark:text-sky-300">
              {activeWorkers} 路运行中
            </span>
          )}
          <span>{clueCount} 线索</span>
        </div>
      </div>
    </div>
  );
}

const nodeTypes = { intel: IntelNodeCard, targetBox: TargetBoxNode };
const RF_PRO_OPTIONS = { hideAttribution: true };

interface TargetBoxLayoutResult {
  boxes: TargetBoxRFNode[];
  positions: Map<string, { x: number; y: number; parentId?: string }>;
  hiddenNodeIds: Set<string>;
  focusedTitle?: string;
  focusedPrimaryIntentId?: string;
}

/**
 * 双层级目标大框布局（总览紧凑网格 ⇄ 单题专属子图）：
 * - 总览模式（focusedBoxId == null）：在跑目标显示为固定大小子图卡片，已完成/耗尽目标自动折叠为紧凑胶囊，
 *   全部按 3 列网格排列，保证单个窗口内画布不无限拉大。
 * - 单题子图模式（focusedBoxId != null）：原地切入该题专属视图，内部严格从左向右延伸完整线索链。
 */
function lookupChallengeState(
  map: Map<string, TaskChallengeState> | undefined,
  boxId: string,
  title: string,
): TaskChallengeState | undefined {
  if (!map || map.size === 0) return undefined;
  const raw = boxId.replace(/^(?:target-box|box):/, "");
  return (
    map.get(raw) ??
    map.get(`chal:${raw}`) ??
    map.get(raw.replace(/^chal:/, "")) ??
    map.get(title) ??
    map.get(`chal:${title}`)
  );
}

function layoutTargetBoxes(
  nodes: TaskNode[],
  edges: Edge[],
  focusedBoxId: string | null,
  onEnterSubgraph: (boxId: string) => void,
  onJumpSession?: (intentId: string) => void,
  challengeStatesMap?: Map<string, TaskChallengeState>,
): TargetBoxLayoutResult {
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const parentIntentOf = new Map<string, string>();
  const upstreamParentsOf = new Map<string, string[]>();
  const childrenMap = new Map<string, string[]>();
  for (const n of nodes) childrenMap.set(n.id, []);
  for (const e of edges) {
    if (!byId.has(e.src) || !byId.has(e.dst) || e.rel === "covers" || e.rel === "guides") continue;
    childrenMap.get(e.src)?.push(e.dst);
    const srcNode = byId.get(e.src);
    if (e.rel === "yields" && srcNode?.type === "intent") {
      parentIntentOf.set(e.dst, e.src);
    }
    if (e.rel === "continues" || e.rel === "derived_from") {
      const list = upstreamParentsOf.get(e.dst) ?? [];
      list.push(e.src);
      upstreamParentsOf.set(e.dst, list);
    }
  }

  // 解析节点归属的 challenge_key（历史旧图兼容：若意图自身未带 challenge_key，
  // 向上沿 continues / derived_from / yields 追溯最近一个带 challenge_key 的祖先）。
  const resolveChallengeKey = (id: string, visited: Set<string>): string | null => {
    if (visited.has(id)) return null;
    visited.add(id);
    const n = byId.get(id);
    if (!n) return null;
    const p = parsePayload(n.payload);
    if (p.challenge_key) return p.challenge_key;
    const pi = parentIntentOf.get(id);
    if (pi) {
      const ck = resolveChallengeKey(pi, visited);
      if (ck) return ck;
    }
    const ups = upstreamParentsOf.get(id);
    if (ups) {
      for (const up of ups) {
        const upNode = byId.get(up);
        // 避免穿透到任务起点 origin fact 把无关题混在一起
        if (upNode?.type === "fact" && upNode.state === "origin") continue;
        const ck = resolveChallengeKey(up, visited);
        if (ck) return ck;
      }
    }
    return null;
  };

  const groupKeyOf = (n: TaskNode): { key: string; title: string } => {
    const p = parsePayload(n.payload);
    const ck = p.challenge_key || resolveChallengeKey(n.id, new Set<string>());
    if (ck) {
      return { key: `box:${ck}`, title: ck.replace(/^chal:|^task:/, "目标 ") };
    }
    if (p.race_group_id) {
      return { key: `box:${p.race_group_id}`, title: `赛马组 ${p.race_group_id}` };
    }
    if (n.type === "intent") {
      // 无 challenge_key 的单题接力链：沿 continues 追溯链首，归入同一框避免分裂。
      let rootId = n.id;
      const seen = new Set<string>([rootId]);
      while (true) {
        const prev = (upstreamParentsOf.get(rootId) ?? []).find(
          (u) => !seen.has(u) && byId.get(u)?.type === "intent",
        );
        if (!prev) break;
        seen.add(prev);
        rootId = prev;
      }
      const rootNode = byId.get(rootId) ?? n;
      const lbl = nodeLabel(rootNode);
      const shortTitle = lbl.length > 34 ? `${lbl.slice(0, 34)}…` : lbl;
      return { key: `box:intent:${rootNode.id}`, title: `#${rootNode.id} · ${shortTitle}` };
    }
    const pi = parentIntentOf.get(n.id);
    if (pi && byId.has(pi)) {
      return groupKeyOf(byId.get(pi) as TaskNode);
    }
    return { key: "box:overview", title: "任务起点与全局线索" };
  };

  const groups = new Map<string, { title: string; nodes: TaskNode[] }>();
  for (const n of nodes) {
    const { key, title } = groupKeyOf(n);
    const cur = groups.get(key) ?? { title, nodes: [] };
    cur.nodes.push(n);
    groups.set(key, cur);
  }

  const boxes: TargetBoxRFNode[] = [];
  const positions = new Map<string, { x: number; y: number; parentId?: string }>();
  const hiddenNodeIds = new Set<string>();

  // 排序：在跑优先，其次最新
  const orderedGroups = Array.from(groups.entries()).sort(([ka, ga], [kb, gb]) => {
    const ra = ga.nodes.some((n) => n.type === "intent" && n.state === "running") ? 1 : 0;
    const rb = gb.nodes.some((n) => n.type === "intent" && n.state === "running") ? 1 : 0;
    if (ra !== rb) return rb - ra;
    if (ka === "box:overview") return -1;
    if (kb === "box:overview") return 1;
    return Number(gb.nodes[0]?.id ?? 0) - Number(ga.nodes[0]?.id ?? 0);
  });

  // 模式 A：总览紧凑 3 列网格（在跑=紧凑子图卡，已完成/其他=自动折叠胶囊，画布绝不无限扩大）
  if (!focusedBoxId || !groups.has(focusedBoxId)) {
    const COLS = 3;
    const CARD_W = 370;
    const GAP_X = 20;
    const GAP_Y = 16;
    const runningGroups = orderedGroups.filter(([, g]) => g.nodes.some((n) => n.type === "intent" && n.state === "running"));
    const restGroups = orderedGroups.filter(([, g]) => !g.nodes.some((n) => n.type === "intent" && n.state === "running"));

    let yBase = 0;
    if (runningGroups.length > 0) {
      const RUN_H = 122;
      runningGroups.forEach(([boxId, grp], idx) => {
        for (const n of grp.nodes) hiddenNodeIds.add(n.id);
        const intents = grp.nodes.filter((n) => n.type === "intent");
        const activeIntents = intents.filter((n) => n.state === "running");
        const firstActive = activeIntents[0] ?? intents[0];
        const fp = firstActive ? parsePayload(firstActive.payload) : {};
        const progressText =
          typeof fp.turn_budget === "number" && fp.turn_budget > 0
            ? `进度 ${fp.turn_used ?? 0}/${fp.turn_budget} 轮${fp.strategy ? ` · ${strategyLabel(fp.strategy)}` : ""}`
            : `进行中（${activeIntents.length} 路 Worker）`;
        const col = idx % COLS;
        const row = Math.floor(idx / COLS);
        boxes.push({
          id: boxId,
          type: "targetBox",
          position: { x: col * (CARD_W + GAP_X), y: yBase + row * (RUN_H + GAP_Y) },
          style: { width: CARD_W, height: RUN_H },
          data: {
            boxId,
            title: grp.title,
            activeWorkers: activeIntents.length,
            clueCount: grp.nodes.filter((n) => n.type === "fact" || n.type === "finding").length,
            hasWinner: grp.nodes.some((n) => parsePayload(n.payload).race_outcome === "winner" || n.type === "finding"),
            isDone: false,
            progressText,
            latestAction: fp.latest_action,
            primaryIntentId: firstActive?.id,
            focusedMode: false,
            collapsed: false,
            challengeState: lookupChallengeState(challengeStatesMap, boxId, grp.title),
            onEnterSubgraph,
            onJumpSession,
          },
        });
      });
      yBase += Math.ceil(runningGroups.length / COLS) * (RUN_H + GAP_Y) + 12;
    }

    const DONE_H = 74;
    restGroups.forEach(([boxId, grp], idx) => {
      for (const n of grp.nodes) hiddenNodeIds.add(n.id);
      const intents = grp.nodes.filter((n) => n.type === "intent");
      const firstIntent = intents[0];
      const isDone = intents.length > 0 && intents.every((n) => n.state === "done" || n.state === "exhausted" || n.state === "stopped");
      const col = idx % COLS;
      const row = Math.floor(idx / COLS);
      boxes.push({
        id: boxId,
        type: "targetBox",
        position: { x: col * (CARD_W + GAP_X), y: yBase + row * (DONE_H + GAP_Y) },
        style: { width: CARD_W, height: DONE_H },
        data: {
          boxId,
          title: grp.title,
          activeWorkers: 0,
          clueCount: grp.nodes.filter((n) => n.type === "fact" || n.type === "finding").length,
          hasWinner: grp.nodes.some((n) => parsePayload(n.payload).race_outcome === "winner" || n.type === "finding"),
          isDone,
          primaryIntentId: firstIntent?.id,
          focusedMode: false,
          collapsed: true,
          challengeState: lookupChallengeState(challengeStatesMap, boxId, grp.title),
          onEnterSubgraph,
          onJumpSession,
        },
      });
    });

    return { boxes, positions, hiddenNodeIds };
  }

  // 模式 B：单题专属子图（只渲染该目标大框与内部向右延伸的完整线索链）
  const grp = groups.get(focusedBoxId)!;
  const memberSet = new Set(grp.nodes.map((n) => n.id));
  for (const n of nodes) {
    if (!memberSet.has(n.id)) hiddenNodeIds.add(n.id);
  }
  const intents = grp.nodes.filter((n) => n.type === "intent");
  const activeWorkers = intents.filter((n) => n.state === "running").length;
  const clueCount = grp.nodes.filter((n) => n.type === "fact" || n.type === "finding").length;
  const hasWinner = grp.nodes.some(
    (n) => parsePayload(n.payload).race_outcome === "winner" || n.origin === "probe" || n.type === "finding",
  );

  const HEADER_H = 44;
  const PAD_X = 20;
  const PAD_Y = 16;
  const COL_W = 278;
  const ROW_H = 114;

  const localIn = new Map<string, number>();
  for (const n of grp.nodes) localIn.set(n.id, 0);
  for (const e of edges) {
    if (memberSet.has(e.src) && memberSet.has(e.dst) && e.rel !== "covers" && e.rel !== "guides") {
      localIn.set(e.dst, (localIn.get(e.dst) ?? 0) + 1);
    }
  }
  const depth = new Map<string, number>();
  const q: string[] = [];
  for (const n of grp.nodes) {
    if ((localIn.get(n.id) ?? 0) === 0) {
      depth.set(n.id, 0);
      q.push(n.id);
    }
  }
  while (q.length > 0) {
    const cur = q.shift() as string;
    const d = depth.get(cur) ?? 0;
    for (const nxt of childrenMap.get(cur) ?? []) {
      if (!memberSet.has(nxt)) continue;
      const prev = depth.get(nxt);
      if (prev === undefined || d + 1 > prev) {
        depth.set(nxt, Math.min(d + 1, 16));
        q.push(nxt);
      }
    }
  }
  for (const n of grp.nodes) {
    if (!depth.has(n.id)) depth.set(n.id, 0);
  }

  const cols = new Map<number, TaskNode[]>();
  let maxCol = 0;
  let maxRows = 1;
  for (const n of grp.nodes) {
    const c = depth.get(n.id) ?? 0;
    if (c > maxCol) maxCol = c;
    const arr = cols.get(c) ?? [];
    arr.push(n);
    cols.set(c, arr);
  }
  for (const [c, arr] of cols.entries()) {
    arr.sort((a, b) => Number(a.id) - Number(b.id));
    if (arr.length > maxRows) maxRows = arr.length;
    arr.forEach((n, idx) => {
      positions.set(n.id, {
        x: PAD_X + c * COL_W,
        y: HEADER_H + PAD_Y + idx * ROW_H,
        parentId: focusedBoxId,
      });
    });
  }

  const boxW = Math.max(420, PAD_X * 2 + (maxCol + 1) * COL_W - 24);
  const boxH = HEADER_H + PAD_Y * 2 + maxRows * ROW_H;

  boxes.push({
    id: focusedBoxId,
    type: "targetBox",
    position: { x: 0, y: 0 },
    style: { width: boxW, height: boxH },
    data: {
      boxId: focusedBoxId,
      title: grp.title,
      activeWorkers,
      clueCount,
      hasWinner,
      isDone: activeWorkers === 0,
      primaryIntentId: intents[0]?.id,
      focusedMode: true,
      collapsed: false,
      challengeState: lookupChallengeState(challengeStatesMap, focusedBoxId, grp.title),
      onEnterSubgraph,
      onJumpSession,
    },
  });

  return {
    boxes,
    positions,
    hiddenNodeIds,
    focusedTitle: grp.title,
    focusedPrimaryIntentId: intents[0]?.id,
  };
}

function layoutIntelGraph(nodes: TaskNode[], edges: Edge[]): Map<string, { x: number; y: number }> {
  // 分层拓扑布局（左→右因果流），guidance 放在其目标节点上方偏左，直观可见。
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const inDeg = new Map<string, number>();
  const children = new Map<string, string[]>();
  const guidesTarget = new Map<string, string>();
  for (const n of nodes) {
    inDeg.set(n.id, 0);
    children.set(n.id, []);
  }
  for (const e of edges) {
    if (!byId.has(e.src) || !byId.has(e.dst)) continue;
    if (e.rel === "guides") {
      if (!guidesTarget.has(e.src)) guidesTarget.set(e.src, e.dst);
      continue;
    }
    if (e.rel === "covers") continue;
    children.get(e.src)?.push(e.dst);
    inDeg.set(e.dst, (inDeg.get(e.dst) ?? 0) + 1);
  }

  const depth = new Map<string, number>();
  const queue: string[] = [];
  for (const n of nodes) {
    if (n.type === "guidance") continue;
    if ((inDeg.get(n.id) ?? 0) === 0) {
      depth.set(n.id, 0);
      queue.push(n.id);
    }
  }
  while (queue.length > 0) {
    const cur = queue.shift() as string;
    const d = depth.get(cur) ?? 0;
    for (const nxt of children.get(cur) ?? []) {
      const prev = depth.get(nxt);
      if (prev === undefined || d + 1 > prev) {
        depth.set(nxt, Math.min(d + 1, 24));
        queue.push(nxt);
      }
    }
  }
  for (const n of nodes) {
    if (n.type === "guidance") continue;
    if (!depth.has(n.id)) depth.set(n.id, 0);
  }

  const cols = new Map<number, TaskNode[]>();
  for (const n of nodes) {
    if (n.type === "guidance") continue;
    const col = depth.get(n.id) ?? 0;
    const list = cols.get(col) ?? [];
    list.push(n);
    cols.set(col, list);
  }

  const pos = new Map<string, { x: number; y: number }>();
  const colGap = 290;
  const rowGap = 112;
  for (const [col, list] of Array.from(cols.entries()).sort((a, b) => a[0] - b[0])) {
    list.sort((a, b) => Number(a.id) - Number(b.id));
    list.forEach((n, idx) => {
      pos.set(n.id, { x: col * colGap, y: idx * rowGap });
    });
  }

  // 把 guidance 放置在锚定目标节点附近（上方或左侧），未锚定的放最左顶部。
  let unanchoredIdx = 0;
  const perTargetCount = new Map<string, number>();
  for (const n of nodes) {
    if (n.type !== "guidance") continue;
    const tid = guidesTarget.get(n.id);
    if (tid && pos.has(tid)) {
      const tp = pos.get(tid) as { x: number; y: number };
      const k = perTargetCount.get(tid) ?? 0;
      perTargetCount.set(tid, k + 1);
      pos.set(n.id, { x: tp.x - 40, y: tp.y - 108 * (k + 1) });
    } else {
      pos.set(n.id, { x: -290, y: unanchoredIdx * 108 });
      unanchoredIdx += 1;
    }
  }
  return pos;
}

function computeLineageSpotlight(selectedId: string | null, edges: Edge[]): Set<string> | null {
  if (!selectedId) return null;
  const keep = new Set<string>([selectedId]);
  const parents = new Map<string, string[]>();
  const children = new Map<string, string[]>();
  for (const e of edges) {
    if (e.rel === "covers") continue;
    if (e.rel === "guides") {
      if (e.dst === selectedId) keep.add(e.src);
      if (e.src === selectedId) keep.add(e.dst);
      continue;
    }
    const ps = parents.get(e.dst) ?? [];
    ps.push(e.src);
    parents.set(e.dst, ps);
    const cs = children.get(e.src) ?? [];
    cs.push(e.dst);
    children.set(e.src, cs);
  }
  // 向上回溯完整因果链
  const stack = [selectedId];
  while (stack.length > 0) {
    const cur = stack.pop() as string;
    for (const p of parents.get(cur) ?? []) {
      if (!keep.has(p)) {
        keep.add(p);
        stack.push(p);
      }
    }
  }
  // 向下高亮直接产出
  for (const c of children.get(selectedId) ?? []) {
    keep.add(c);
  }
  return keep;
}

export interface IntelGraphWorkbenchProps {
  taskId: string;
  focusNodeId?: string | null;
  onSelectNodeChange?: (nodeId: string | null) => void;
  onJumpToExecution?: () => void;
  /** 点击线索/探索意图后直接跳转到该 Worker 对应的会话位置。 */
  onJumpToWorkerSession?: (intentId: string) => void;
  /** 窄栏模式（如右侧 Side Panel 内）：画布与详情上下排布，避免画布被挤压。 */
  compact?: boolean;
}

function resolveWorkerIntentId(node: TaskNode | null, nodes: TaskNode[], edges: Edge[]): string | null {
  if (!node) return null;
  if (node.type === "intent") return node.id;
  const byId = new Map(nodes.map((n) => [n.id, n]));
  for (const e of edges) {
    if (e.dst === node.id) {
      const src = byId.get(e.src);
      if (src?.type === "intent") return src.id;
    }
  }
  // 回溯一层（如 guidance -> fact -> intent）
  for (const e of edges) {
    if (e.dst === node.id) {
      for (const e2 of edges) {
        if (e2.dst === e.src) {
          const src2 = byId.get(e2.src);
          if (src2?.type === "intent") return src2.id;
        }
      }
    }
  }
  return null;
}

function IntelGraphWorkbenchInner({
  taskId,
  focusNodeId,
  onSelectNodeChange,
  onJumpToExecution,
  onJumpToWorkerSession,
  compact = false,
}: IntelGraphWorkbenchProps) {
  const rf = useReactFlow();

  const [graph, setGraph] = React.useState<IntelGraphResponse | null>(null);
  const [challengeStates, setChallengeStates] = React.useState<ChallengeStatesResponse | null>(null);
  const [inspectorTab, setInspectorTab] = React.useState<"node" | "vault">("node");
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");
  const [autoRefresh, setAutoRefresh] = React.useState(true);
  const [lastSync, setLastSync] = React.useState<string>("");

  // 选中与高亮脉冲
  const [selectedId, setSelectedId] = React.useState<string | null>(focusNodeId ?? null);
  const [pulsingIds, setPulsingIds] = React.useState<Set<string>>(new Set());
  const prevNodeStatesRef = React.useRef<Map<string, string>>(new Map());
  const prevGraphSigRef = React.useRef<string>("");
  const hasFittedRef = React.useRef(false);

  // 搜索与视图过滤
  const [searchText, setSearchText] = React.useState("");
  const [searchIndex, setSearchIndex] = React.useState(0);
  const [hideDeadEnds, setHideDeadEnds] = React.useState(true);
  const [onlyMainline, setOnlyMainline] = React.useState(false);
  const [onlyHuman, setOnlyHuman] = React.useState(false);
  const [targetBoxMode, setTargetBoxMode] = React.useState(true);
  const [focusedBoxId, setFocusedBoxId] = React.useState<string | null>(null);
  const handleEnterSubgraph = React.useCallback(
    (boxId: string) => {
      setFocusedBoxId(boxId);
      window.setTimeout(() => {
        try {
          void rf.fitView({ padding: 0.16, duration: 280 });
        } catch {
          // ignore
        }
      }, 60);
    },
    [rf],
  );
  const handleExitSubgraph = React.useCallback(() => {
    setFocusedBoxId(null);
    window.setTimeout(() => {
      try {
        void rf.fitView({ padding: 0.14, duration: 280 });
      } catch {
        // ignore
      }
    }, 60);
  }, [rf]);
  const [showFeed, setShowFeed] = React.useState(true);
  // 窄栏 compact 模式下默认折叠 MiniMap 缩略图，避免遮挡画布；需要时一键展开。
  const [showMiniMap, setShowMiniMap] = React.useState(!compact);

  // 快捷定位循环索引
  const jumpCursorRef = React.useRef<Record<string, number>>({});

  // 右侧精准干预表单状态（静默刷新不清空草稿）
  const [activeAction, setActiveAction] = React.useState<"guidance" | "fact" | "deadend" | "top_fact" | null>(null);
  const [guidanceText, setGuidanceText] = React.useState("");
  const [guidancePinned, setGuidancePinned] = React.useState(true);
  const [wakePlanner, setWakePlanner] = React.useState(true);
  const [factSummary, setFactSummary] = React.useState("");
  const [factDetail, setFactDetail] = React.useState("");
  const [deadEndReason, setDeadEndReason] = React.useState("");
  const [submitting, setSubmitting] = React.useState(false);
  const [actionError, setActionError] = React.useState("");
  const [conflictHint, setConflictHint] = React.useState("");
  const [notifyFeedback, setNotifyFeedback] = React.useState<Record<string, { requested: boolean; ts: string }>>({});

  // 关联 KB 参考
  const [kbOpen, setKbOpen] = React.useState(false);
  const [kbQuery, setKbQuery] = React.useState("");
  const [kbData, setKbData] = React.useState<IntelKBMatchesResponse | null>(null);
  const [kbLoading, setKbLoading] = React.useState(false);

  const loadChallengeStates = React.useCallback(async () => {
    try {
      const res = await api.getTaskChallengeStates(taskId);
      setChallengeStates(res);
    } catch {
      // ignore if endpoint unavailable or no permission
    }
  }, [taskId]);

  const loadGraph = React.useCallback(
    async (silent = false) => {
      if (!silent) setLoading(true);
      try {
        const [res] = await Promise.all([api.intelGraph(taskId), loadChallengeStates()]);
        // 检测新增或刚采纳的节点，触发 3s 脉冲光晕
        const prev = prevNodeStatesRef.current;
        const fresh = new Set<string>();
        if (prev.size > 0) {
          for (const n of res.nodes) {
            const oldState = prev.get(n.id);
            if (!oldState || (n.type === "guidance" && oldState !== "adopted" && n.state === "adopted")) {
              fresh.add(n.id);
            }
          }
        }
        const nextMap = new Map<string, string>();
        for (const n of res.nodes) nextMap.set(n.id, n.state);
        prevNodeStatesRef.current = nextMap;

        // 静默轮询结构签名比对：节点/边/状态无变化时跳过 setGraph，避免 ReactFlow 每 3s 无故重建布局与丢失视口。
        const sig = `${res.status}|${res.nodes.length}|${res.edges.length}|${res.nodes
          .map((n) => `${n.id}:${n.state}:${n.payload?.length ?? 0}`)
          .join(",")}`;
        if (!silent || sig !== prevGraphSigRef.current) {
          prevGraphSigRef.current = sig;
          setGraph(res);
        }
        setError("");
        setLastSync(new Date().toLocaleTimeString());
        if (fresh.size > 0) {
          setPulsingIds(fresh);
          window.setTimeout(() => setPulsingIds(new Set()), 3000);
        }
      } catch (e) {
        if (!silent) setError(e instanceof Error ? e.message : "加载情报图失败");
      } finally {
        if (!silent) setLoading(false);
      }
    },
    [taskId],
  );

  React.useEffect(() => {
    void loadGraph(false);
  }, [loadGraph]);

  // 任务活跃时 3s 静默轮询，不打断视口与草稿
  React.useEffect(() => {
    if (!autoRefresh) return;
    const isActive = graph?.status === "running" || (graph?.stats?.running_intents ?? 0) > 0;
    const interval = isActive ? 3000 : 10000;
    const timer = window.setInterval(() => {
      void loadGraph(true);
    }, interval);
    return () => window.clearInterval(timer);
  }, [autoRefresh, graph?.status, graph?.stats?.running_intents, loadGraph]);

  const focusAndCenterNode = React.useCallback(
    (nodeId: string) => {
      setSelectedId(nodeId);
      onSelectNodeChange?.(nodeId);
      // 若处于目标大框总览模式且目标节点被折叠在某个 box 内，先自动进入该题子图再居中。
      if (targetBoxMode && !focusedBoxId) {
        const nodeObj = (graph?.nodes ?? []).find((n) => n.id === nodeId);
        const ck = nodeObj ? parsePayload(nodeObj.payload).challenge_key : undefined;
        if (ck) {
          const boxId = `box:${ck}`;
          if (rf.getNode(boxId)) {
            setFocusedBoxId(boxId);
          }
        }
      }
      window.setTimeout(() => {
        const rfNode = rf.getNode(nodeId);
        if (rfNode) {
          let absX = rfNode.position.x;
          let absY = rfNode.position.y;
          if (rfNode.parentId) {
            const parent = rf.getNode(rfNode.parentId);
            if (parent) {
              absX += parent.position.x;
              absY += parent.position.y;
            }
          }
          if (Number.isFinite(absX) && Number.isFinite(absY)) {
            void rf.setCenter(absX + 120, absY + 44, { zoom: 1.0, duration: 320 });
            return;
          }
        }
        void rf.fitView({ padding: 0.16, duration: 280 });
      }, 90);
    },
    [rf, onSelectNodeChange, targetBoxMode, focusedBoxId, graph?.nodes],
  );

  // 响应外部深链 ?node=<id>（仅在 focusNodeId 真正变化且首次出现时居中，避免因父组件回调重建引发循环）
  const lastAppliedFocusRef = React.useRef<string | null>(null);
  React.useEffect(() => {
    if (!focusNodeId) {
      lastAppliedFocusRef.current = null;
      return;
    }
    if (lastAppliedFocusRef.current === focusNodeId) return;
    if (graph?.nodes.some((n) => n.id === focusNodeId)) {
      lastAppliedFocusRef.current = focusNodeId;
      focusAndCenterNode(focusNodeId);
    }
  }, [focusNodeId, graph?.nodes, focusAndCenterNode]);

  // 过滤可见节点与边
  const visibleNodes = React.useMemo(() => {
    const raw = graph?.nodes ?? [];
    return raw.filter((n) => {
      if (hideDeadEnds && n.state === "dismissed" && n.id !== selectedId) return false;
      if (onlyMainline && (n.state === "dismissed" || n.type === "digest")) return false;
      if (onlyHuman && n.origin !== "human" && n.type !== "guidance" && n.id !== selectedId) return false;
      return true;
    });
  }, [graph?.nodes, hideDeadEnds, onlyMainline, onlyHuman, selectedId]);

  const visibleIdSet = React.useMemo(() => new Set(visibleNodes.map((n) => n.id)), [visibleNodes]);

  const visibleEdges = React.useMemo(() => {
    return (graph?.edges ?? []).filter((e) => visibleIdSet.has(e.src) && visibleIdSet.has(e.dst) && e.rel !== "covers");
  }, [graph?.edges, visibleIdSet]);

  const challengeStatesMap = React.useMemo(() => {
    const m = new Map<string, TaskChallengeState>();
    for (const st of challengeStates?.states ?? []) {
      m.set(st.challenge_key, st);
      m.set(st.challenge_key.replace(/^chal:/, ""), st);
    }
    return m;
  }, [challengeStates]);

  const positions = React.useMemo(() => layoutIntelGraph(visibleNodes, visibleEdges), [visibleNodes, visibleEdges]);
  const targetBoxLayout = React.useMemo(
    () =>
      targetBoxMode
        ? layoutTargetBoxes(
            visibleNodes,
            visibleEdges,
            focusedBoxId,
            handleEnterSubgraph,
            onJumpToWorkerSession,
            challengeStatesMap,
          )
        : null,
    [targetBoxMode, visibleNodes, visibleEdges, focusedBoxId, handleEnterSubgraph, onJumpToWorkerSession, challengeStatesMap],
  );

  const spotlight = React.useMemo(() => computeLineageSpotlight(selectedId, visibleEdges), [selectedId, visibleEdges]);

  const guidanceCountByTarget = React.useMemo(() => {
    const m = new Map<string, number>();
    const activeGuidance = new Set(
      (graph?.nodes ?? []).filter((n) => n.type === "guidance" && n.state === "active").map((n) => n.id),
    );
    for (const e of graph?.edges ?? []) {
      if (e.rel === "guides" && activeGuidance.has(e.src)) {
        m.set(e.dst, (m.get(e.dst) ?? 0) + 1);
      }
    }
    return m;
  }, [graph?.nodes, graph?.edges]);

  const handleQuickAction = React.useCallback(
    async (nodeId: string, action: "guidance" | "pin" | "deadend") => {
      setSelectedId(nodeId);
      onSelectNodeChange?.(nodeId);
      setActionError("");
      setConflictHint("");
      const target = graph?.nodes.find((n) => n.id === nodeId);
      if (!target) return;
      if (action === "pin") {
        const curPinned = Boolean(parsePayload(target.payload).pinned);
        try {
          await api.patchIntelNode(taskId, nodeId, {
            expected_state: target.state,
            pinned: !curPinned,
          });
          await loadGraph(true);
        } catch (e) {
          setActionError(e instanceof Error ? e.message : "置顶操作失败");
        }
        return;
      }
      setActiveAction(action);
    },
    [graph?.nodes, loadGraph, onSelectNodeChange, taskId],
  );

  const rfNodes: RFNode[] = React.useMemo(() => {
    if (targetBoxMode && targetBoxLayout) {
      const childNodes: IntelRFNode[] = visibleNodes
        .filter((n) => !targetBoxLayout.hiddenNodeIds.has(n.id))
        .map((n) => {
          const p = targetBoxLayout.positions.get(n.id) ?? { x: 0, y: 0 };
          return {
            id: n.id,
            type: "intel",
            parentId: p.parentId,
            extent: p.parentId ? "parent" : undefined,
            position: { x: p.x, y: p.y },
            data: {
              node: n,
              selected: selectedId === n.id,
              dimmed: spotlight !== null && !spotlight.has(n.id),
              pulsing: pulsingIds.has(n.id),
              canWrite: Boolean(graph?.can_write),
              guidanceCount: guidanceCountByTarget.get(n.id) ?? 0,
              onQuickAction: handleQuickAction,
            },
          };
        });
      return [...targetBoxLayout.boxes, ...childNodes];
    }
    return visibleNodes.map((n) => {
      const p = positions.get(n.id) ?? { x: 0, y: 0 };
      return {
        id: n.id,
        type: "intel",
        position: p,
        data: {
          node: n,
          selected: selectedId === n.id,
          dimmed: spotlight !== null && !spotlight.has(n.id),
          pulsing: pulsingIds.has(n.id),
          canWrite: Boolean(graph?.can_write),
          guidanceCount: guidanceCountByTarget.get(n.id) ?? 0,
          onQuickAction: handleQuickAction,
        },
      };
    });
  }, [
    targetBoxMode,
    targetBoxLayout,
    visibleNodes,
    positions,
    selectedId,
    spotlight,
    pulsingIds,
    graph?.can_write,
    guidanceCountByTarget,
    handleQuickAction,
  ]);

  const rfEdges: RFEdge[] = React.useMemo(() => {
    const hidden = targetBoxMode && targetBoxLayout ? targetBoxLayout.hiddenNodeIds : null;
    return visibleEdges
      .filter((e) => !hidden || (!hidden.has(e.src) && !hidden.has(e.dst)))
      .map((e) => {
      const isGuides = e.rel === "guides";
      const isContinues = e.rel === "continues";
      const inSpot = spotlight === null || (spotlight.has(e.src) && spotlight.has(e.dst));
      const stroke = isGuides
        ? "#f59e0b"
        : isContinues
          ? "#0ea5e9"
          : e.rel === "yields"
            ? "#10b981"
            : e.rel === "proves"
              ? "#059669"
              : "#64748b";
      return {
        id: `${e.src}-${e.rel}-${e.dst}`,
        source: e.src,
        target: e.dst,
        animated: (isGuides || isContinues) && inSpot,
        label: isGuides ? "批注" : isContinues ? "接力" : undefined,
        style: {
          stroke,
          strokeWidth: isGuides || isContinues ? 2 : 1.5,
          strokeDasharray: isGuides ? "5 4" : isContinues ? "6 4" : undefined,
          opacity: inSpot ? 0.9 : 0.15,
        },
        markerEnd: { type: MarkerType.ArrowClosed, color: stroke, width: 14, height: 14 },
      };
    });
  }, [visibleEdges, spotlight]);

  // 初次加载适应画布
  React.useEffect(() => {
    if (!hasFittedRef.current && rfNodes.length > 0 && !focusNodeId) {
      hasFittedRef.current = true;
      window.setTimeout(() => {
        void rf.fitView({ padding: 0.2, duration: 300 });
      }, 80);
    }
  }, [rfNodes.length, focusNodeId, rf]);

  // 防止 focusedBoxId 在轮询重排后失效导致视图静默退回总览但视口仍停留在远端空白区（根治白屏 bug）
  React.useEffect(() => {
    if (!targetBoxMode || !focusedBoxId || !targetBoxLayout) return;
    const stillExists = targetBoxLayout.boxes.some((b) => b.id === focusedBoxId);
    if (!stillExists) {
      setFocusedBoxId(null);
      window.setTimeout(() => {
        try {
          void rf.fitView({ padding: 0.16, duration: 240 });
        } catch {
          // ignore
        }
      }, 60);
    }
  }, [targetBoxMode, focusedBoxId, targetBoxLayout, rf]);

  // 搜索匹配
  const searchMatches = React.useMemo(() => {
    const q = searchText.trim().toLowerCase();
    if (!q) return [];
    return visibleNodes.filter((n) => {
      const p = parsePayload(n.payload);
      return (
        n.id.toLowerCase().includes(q) ||
        nodeLabel(n).toLowerCase().includes(q) ||
        (p.dismiss_reason ?? "").toLowerCase().includes(q)
      );
    });
  }, [searchText, visibleNodes]);

  const jumpSearch = (delta = 0) => {
    if (searchMatches.length === 0) return;
    const nextIdx = (searchIndex + delta + searchMatches.length) % searchMatches.length;
    setSearchIndex(nextIdx);
    focusAndCenterNode(searchMatches[nextIdx].id);
  };

  // 一键快捷定位胶囊
  const quickBuckets = React.useMemo(() => {
    const all = graph?.nodes ?? [];
    const running = all.filter((n) => !n.inherited && n.type === "intent" && n.state === "running");
    const pendingGuidance = all.filter((n) => !n.inherited && n.type === "guidance" && n.state === "active");
    const pinned = all.filter(
      (n) => !n.inherited && n.state !== "dismissed" && Boolean(parsePayload(n.payload).pinned),
    );
    const breakthroughs = all.filter(
      (n) => !n.inherited && n.state !== "dismissed" && (n.origin === "probe" || n.type === "finding"),
    );
    const latest = [...all].sort((a, b) => Number(b.id) - Number(a.id)).slice(0, 5);
    return { running, pendingGuidance, pinned, breakthroughs, latest };
  }, [graph?.nodes]);

  const jumpBucket = (key: keyof typeof quickBuckets) => {
    const list = quickBuckets[key];
    if (list.length === 0) return;
    const cur = jumpCursorRef.current[key] ?? 0;
    const target = list[cur % list.length];
    jumpCursorRef.current[key] = (cur + 1) % list.length;
    if (target.state === "dismissed") setHideDeadEnds(false);
    focusAndCenterNode(target.id);
  };

  const selectedNode = React.useMemo(
    () => (graph?.nodes ?? []).find((n) => n.id === selectedId) ?? null,
    [graph?.nodes, selectedId],
  );

  // 计算选中 guidance 的锚定目标与采纳它的 intent
  const selectedRelations = React.useMemo(() => {
    if (!selectedNode)
      return { guidesTargets: [] as string[], adoptedBy: [] as string[], anchoredGuidances: [] as TaskNode[] };
    const edges = graph?.edges ?? [];
    const byId = new Map((graph?.nodes ?? []).map((n) => [n.id, n]));
    const guidesTargets = edges.filter((e) => e.rel === "guides" && e.src === selectedNode.id).map((e) => e.dst);
    const adoptedBy = edges
      .filter((e) => e.rel === "derived_from" && e.src === selectedNode.id && byId.get(e.dst)?.type === "intent")
      .map((e) => e.dst);
    const anchoredGuidances = edges
      .filter((e) => e.rel === "guides" && e.dst === selectedNode.id)
      .map((e) => byId.get(e.src))
      .filter((n): n is TaskNode => Boolean(n && n.type === "guidance"));
    return { guidesTargets, adoptedBy, anchoredGuidances };
  }, [selectedNode, graph?.edges, graph?.nodes]);

  // 底部实时脉冲条（最近 12 条重要情报节点）
  const intelFeed = React.useMemo(() => {
    return [...(graph?.nodes ?? [])]
      .filter((n) => !n.inherited && n.type !== "digest" && !(n.type === "fact" && n.state === "origin"))
      .sort((a, b) => Number(b.id) - Number(a.id))
      .slice(0, 12);
  }, [graph?.nodes]);

  const loadKBMatches = React.useCallback(
    async (q: string) => {
      setKbLoading(true);
      try {
        const res = await api.intelKBMatches(taskId, q);
        setKbData(res);
      } catch {
        setKbData({ nodes: [], steps: [] });
      } finally {
        setKbLoading(false);
      }
    },
    [taskId],
  );

  React.useEffect(() => {
    if (kbOpen && !kbData) {
      void loadKBMatches(kbQuery);
    }
  }, [kbOpen, kbData, kbQuery, loadKBMatches]);

  // 提交表单动作
  const submitGuidance = async () => {
    if (!guidanceText.trim()) return;
    setSubmitting(true);
    setActionError("");
    try {
      const targetIds = selectedNode && canAnchorGuidanceTarget(selectedNode) ? [Number(selectedNode.id)] : [];
      const res = await api.addIntelGuidance(taskId, {
        text: guidanceText.trim(),
        target_node_ids: targetIds,
        pinned: guidancePinned,
        wake_planner: wakePlanner,
      });
      setNotifyFeedback((prev) => ({
        ...prev,
        [res.node.id]: { requested: res.notify_requested, ts: new Date().toLocaleTimeString() },
      }));
      setGuidanceText("");
      setActiveAction(null);
      await loadGraph(true);
      focusAndCenterNode(res.node.id);
    } catch (e) {
      setActionError(e instanceof Error ? e.message : "提交批注失败");
    } finally {
      setSubmitting(false);
    }
  };

  const submitFact = async (asTopLevel: boolean) => {
    if (!factSummary.trim()) return;
    setSubmitting(true);
    setActionError("");
    try {
      const parentIds =
        !asTopLevel && selectedNode && !selectedNode.inherited && selectedNode.type !== "digest"
          ? [Number(selectedNode.id)]
          : [];
      const res = await api.addIntelFact(taskId, {
        summary: factSummary.trim(),
        detail: factDetail.trim() || undefined,
        parent_node_ids: parentIds,
        pinned: true,
        wake_planner: wakePlanner,
      });
      setFactSummary("");
      setFactDetail("");
      setActiveAction(null);
      await loadGraph(true);
      focusAndCenterNode(res.node.id);
    } catch (e) {
      setActionError(e instanceof Error ? e.message : "提交线索失败");
    } finally {
      setSubmitting(false);
    }
  };

  const submitDeadEnd = async (restore = false) => {
    if (!selectedNode) return;
    setSubmitting(true);
    setActionError("");
    setConflictHint("");
    try {
      await api.patchIntelNode(taskId, selectedNode.id, {
        expected_state: selectedNode.state,
        state: restore ? "confirmed" : "dismissed",
        dismiss_reason: restore ? "" : deadEndReason.trim(),
        wake_planner: !restore && wakePlanner,
      });
      setDeadEndReason("");
      setActiveAction(null);
      await loadGraph(true);
    } catch (e) {
      const msg = e instanceof Error ? e.message : "更新节点状态失败";
      if (msg.includes("409") || msg.includes("并发")) {
        setConflictHint("该节点状态已被其他操作更新，草稿已保留；请刷新最新状态后再确认。");
      } else {
        setActionError(msg);
      }
    } finally {
      setSubmitting(false);
    }
  };

  const stats = graph?.stats ?? {};

  return (
    <div className="flex flex-col gap-3">
      {/* HUD 态势条 */}
      <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-card px-3 py-2 text-xs">
        <div className="flex flex-wrap items-center gap-2">
          <Badge variant={graph?.status === "running" ? "default" : "secondary"} className="gap-1">
            {graph?.status === "running" ? <Flame className="size-3" /> : <Compass className="size-3" />}
            {graph?.status === "running" ? "运行中" : graph?.status || "空闲"}
          </Badge>
          <span className="text-muted-foreground">
            线索 <strong className="text-foreground">{stats.active_facts ?? 0}</strong>
          </span>
          <span className="text-muted-foreground">
            假设 <strong className="text-foreground">{stats.hypotheses ?? 0}</strong>
          </span>
          <span className="text-amber-600 dark:text-amber-400">
            待采纳批注 <strong>{stats.active_guidance ?? 0}</strong>
          </span>
          <span className="text-emerald-600 dark:text-emerald-400">
            已采纳 <strong>{stats.adopted_guidance ?? 0}</strong>
          </span>
          <span className="text-muted-foreground">
            死路 <strong className="text-foreground">{stats.dead_ends ?? 0}</strong>
          </span>
          <span className="text-emerald-600 dark:text-emerald-400">
            探针命中 <strong>{stats.probe_facts ?? 0}</strong>
          </span>
        </div>

        <div className="flex items-center gap-2">
          {graph?.can_write && (
            <Button
              size="sm"
              variant="outline"
              className="h-7 gap-1 text-xs"
              onClick={() => {
                setActionError("");
                setActiveAction("top_fact");
              }}
            >
              <Plus className="size-3.5" /> 新增线索
            </Button>
          )}
          <Button
            size="sm"
            variant="ghost"
            className="h-7 gap-1 text-xs"
            onClick={() => void rf.fitView({ padding: 0.16, duration: 240 })}
            title="重置画布缩放并居中显示全部节点"
          >
            <Crosshair className="size-3" /> 居中
          </Button>
          <Button size="sm" variant="ghost" className="h-7 gap-1 text-xs" onClick={() => setAutoRefresh((v) => !v)}>
            {autoRefresh ? <Pause className="size-3" /> : <Play className="size-3" />}
            {autoRefresh ? "自动刷新" : "已暂停"}
          </Button>
          <Button size="sm" variant="ghost" className="h-7 gap-1 text-xs" onClick={() => void loadGraph(false)}>
            <RefreshCw className={`size-3 ${loading ? "animate-spin" : ""}`} />
            {lastSync || "刷新"}
          </Button>
        </div>
      </div>

      {/* 截断提示条 */}
      {graph?.truncated && (
        <div className="flex items-center justify-between gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-1.5 text-xs text-amber-700 dark:text-amber-300">
          <span className="flex items-center gap-1.5">
            <AlertTriangle className="size-3.5" />
            图谱已达展示上限（2000 节点 / 5000 边），当前为截断视图。
          </span>
          <Button size="sm" variant="outline" className="h-6 text-xs" onClick={() => setOnlyMainline(true)}>
            仅看主干
          </Button>
        </div>
      )}

      {error && (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-xs text-destructive">
          {error}
        </div>
      )}

      {/* 搜索与筛选工具栏 */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-1.5">
          <div className="relative">
            <Search className="pointer-events-none absolute top-2 left-2.5 size-3.5 text-muted-foreground" />
            <Input
              value={searchText}
              onChange={(e) => {
                setSearchText(e.target.value);
                setSearchIndex(0);
              }}
              onKeyDown={(e) => {
                if (e.key === "Enter") jumpSearch(e.shiftKey ? -1 : 1);
              }}
              placeholder="搜索 #ID / 线索 / 死路原因…"
              className="h-8 w-56 pl-8 text-xs"
            />
          </div>
          {searchText.trim() && (
            <div className="flex items-center gap-1 text-xs text-muted-foreground">
              <span>
                {searchMatches.length === 0
                  ? "0/0"
                  : `${(searchIndex % searchMatches.length) + 1}/${searchMatches.length}`}
              </span>
              <Button size="sm" variant="outline" className="h-7 px-2 text-xs" onClick={() => jumpSearch(1)}>
                下一个
              </Button>
            </div>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-1.5 text-xs">
          {targetBoxMode && focusedBoxId ? (
            <div className="inline-flex items-center gap-1.5 rounded-md border border-primary/40 bg-primary/10 px-2 py-0.5 text-xs">
              <button
                type="button"
                onClick={handleExitSubgraph}
                className="font-medium text-primary hover:underline"
              >
                ← 返回总览
              </button>
              <span className="max-w-44 truncate text-muted-foreground">
                {targetBoxLayout?.focusedTitle || focusedBoxId}
              </span>
              {targetBoxLayout?.focusedPrimaryIntentId && onJumpToWorkerSession ? (
                <button
                  type="button"
                  onClick={() => onJumpToWorkerSession(targetBoxLayout.focusedPrimaryIntentId as string)}
                  className="rounded border bg-background px-1.5 py-0.5 text-[10px] hover:bg-accent"
                >
                  跳会话
                </button>
              ) : null}
            </div>
          ) : null}
          <Button
            size="sm"
            variant={targetBoxMode ? "default" : "outline"}
            className="h-7 px-2.5 text-xs"
            onClick={() => {
              setFocusedBoxId(null);
              setTargetBoxMode((v) => !v);
            }}
            title="按题目/目标紧凑网格总览，已完成自动折叠，点击进入单题子图"
          >
            {targetBoxMode ? "双层子图视图" : "经典拓扑视图"}
          </Button>
          <Button
            size="sm"
            variant={onlyMainline ? "default" : "outline"}
            className="h-7 text-xs"
            onClick={() => setOnlyMainline((v) => !v)}
          >
            仅主干
          </Button>
          <Button
            size="sm"
            variant={hideDeadEnds ? "secondary" : "outline"}
            className="h-7 text-xs"
            onClick={() => setHideDeadEnds((v) => !v)}
          >
            {hideDeadEnds ? "死路已折叠" : "显示死路"}
          </Button>
          <Button
            size="sm"
            variant={onlyHuman ? "default" : "outline"}
            className="h-7 text-xs"
            onClick={() => setOnlyHuman((v) => !v)}
          >
            仅人工干预
          </Button>
        </div>
      </div>

      {/* 颜色图例条：一眼区分节点类型与状态 */}
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-md border bg-muted/20 px-2.5 py-1.5 text-[11px] text-muted-foreground">
        <span className="inline-flex items-center gap-1">
          <span className="size-2.5 rounded-xs bg-violet-500" /> 起点/目标
        </span>
        <span className="inline-flex items-center gap-1">
          <span className="size-2.5 rounded-xs bg-sky-500" /> 探索意图(在跑)
        </span>
        <span className="inline-flex items-center gap-1">
          <span className="size-2.5 rounded-xs bg-teal-500" /> 意图(完成)
        </span>
        <span className="inline-flex items-center gap-1">
          <span className="size-2.5 rounded-xs bg-orange-500" /> 意图(超时/阻塞)
        </span>
        <span className="inline-flex items-center gap-1">
          <span className="size-2.5 rounded-xs bg-emerald-500" /> 已证实线索/探针
        </span>
        <span className="inline-flex items-center gap-1">
          <span className="size-2.5 rounded-xs bg-rose-500" /> 突破发现
        </span>
        <span className="inline-flex items-center gap-1">
          <span className="size-2.5 rounded-xs bg-amber-500" /> 人工批注/指导
        </span>
        <span className="inline-flex items-center gap-1">
          <span className="size-2.5 rounded-xs border border-dashed border-slate-400 bg-slate-300 dark:bg-slate-600" /> 死路/证伪
        </span>
      </div>

      {/* 主体：画布 + 检查与精准干预抽屉（窄栏模式上下排布，避免画布被挤压） */}
      <div className={compact ? "grid grid-cols-1 gap-3" : "grid grid-cols-1 gap-3 lg:grid-cols-[1fr_340px]"}>
        <div className="flex flex-col overflow-hidden rounded-lg border bg-card">
          <div className={compact ? "relative h-[340px] w-full" : "relative h-[68vh] min-h-[540px] w-full"}>
            {/* 左上角 5 颗一键定位胶囊 */}
            <div className="absolute top-2.5 left-2.5 z-10 flex flex-wrap gap-1.5">
              <button
                type="button"
                disabled={quickBuckets.running.length === 0}
                onClick={() => jumpBucket("running")}
                className="inline-flex items-center gap-1 rounded-full border bg-background/90 px-2.5 py-1 text-[11px] shadow-xs backdrop-blur hover:bg-accent disabled:opacity-40"
              >
                <Crosshair className="size-3 text-sky-500" /> 在跑 ({quickBuckets.running.length})
              </button>
              <button
                type="button"
                disabled={quickBuckets.pendingGuidance.length === 0}
                onClick={() => jumpBucket("pendingGuidance")}
                className="inline-flex items-center gap-1 rounded-full border bg-background/90 px-2.5 py-1 text-[11px] shadow-xs backdrop-blur hover:bg-accent disabled:opacity-40"
              >
                <Lightbulb className="size-3 text-amber-500" /> 待采纳 ({quickBuckets.pendingGuidance.length})
              </button>
              <button
                type="button"
                disabled={quickBuckets.pinned.length === 0}
                onClick={() => jumpBucket("pinned")}
                className="inline-flex items-center gap-1 rounded-full border bg-background/90 px-2.5 py-1 text-[11px] shadow-xs backdrop-blur hover:bg-accent disabled:opacity-40"
              >
                <Pin className="size-3 text-amber-500" /> 焦点 ({quickBuckets.pinned.length})
              </button>
              <button
                type="button"
                disabled={quickBuckets.breakthroughs.length === 0}
                onClick={() => jumpBucket("breakthroughs")}
                className="inline-flex items-center gap-1 rounded-full border bg-background/90 px-2.5 py-1 text-[11px] shadow-xs backdrop-blur hover:bg-accent disabled:opacity-40"
              >
                <ShieldCheck className="size-3 text-emerald-500" /> 突破 ({quickBuckets.breakthroughs.length})
              </button>
              <button
                type="button"
                disabled={quickBuckets.latest.length === 0}
                onClick={() => jumpBucket("latest")}
                className="inline-flex items-center gap-1 rounded-full border bg-background/90 px-2.5 py-1 text-[11px] shadow-xs backdrop-blur hover:bg-accent disabled:opacity-40"
              >
                <Sparkles className="size-3 text-primary" /> 最新
              </button>
            </div>

            {rfNodes.length === 0 && !loading ? (
              <div className="flex h-full flex-col items-center justify-center gap-2 text-sm text-muted-foreground">
                <GitBranch className="size-8 opacity-40" />
                <p>暂无情报链节点。派发 AI 自动解题或点击右上角「新增线索」即可建立图谱。</p>
              </div>
            ) : (
              <ReactFlow
                nodes={rfNodes}
                edges={rfEdges}
                nodeTypes={nodeTypes}
                onNodeClick={(_, node) => {
                  setSelectedId(node.id);
                  onSelectNodeChange?.(node.id);
                  setActionError("");
                  setConflictHint("");
                }}
                onPaneClick={() => {
                  setSelectedId(null);
                  onSelectNodeChange?.(null);
                }}
                minZoom={0.2}
                maxZoom={2}
                proOptions={RF_PRO_OPTIONS}
              >
                <Background gap={18} size={1} />
                <Controls showInteractive={false} />
                {showMiniMap ? (
                  <MiniMap
                    pannable
                    zoomable
                    style={{ width: compact ? 108 : 148, height: compact ? 70 : 96 }}
                    nodeColor={(n) => {
                      const nd = (n.data as IntelRFNodeData | undefined)?.node;
                      if (!nd) return "#94a3b8";
                      if (nd.type === "guidance") return "#f59e0b";
                      if (nd.origin === "probe") return "#10b981";
                      if (nd.type === "intent" && nd.state === "running") return "#0ea5e9";
                      if (nd.state === "dismissed") return "#cbd5e1";
                      return "#64748b";
                    }}
                  />
                ) : null}
                <div className="absolute right-2 bottom-2 z-10">
                  <Button
                    type="button"
                    size="sm"
                    variant="secondary"
                    className="h-6 px-2 text-[10px] opacity-85 shadow-sm hover:opacity-100"
                    onClick={() => setShowMiniMap((v) => !v)}
                  >
                    {showMiniMap ? "隐藏缩略图" : "缩略图"}
                  </Button>
                </div>
              </ReactFlow>
            )}
          </div>

          {/* 底部可折叠实时情报脉冲条 */}
          <div className="border-t bg-muted/20">
            <button
              type="button"
              onClick={() => setShowFeed((v) => !v)}
              className="flex w-full items-center justify-between px-3 py-1.5 text-xs font-medium text-muted-foreground hover:text-foreground"
            >
              <span>实时情报脉冲（最近 {intelFeed.length} 条 · 点击居中定位）</span>
              {showFeed ? <ChevronDown className="size-3.5" /> : <ChevronUp className="size-3.5" />}
            </button>
            {showFeed && (
              <div className="max-h-32 overflow-y-auto border-t px-2 py-1">
                {intelFeed.length === 0 ? (
                  <p className="px-2 py-2 text-xs text-muted-foreground">尚无图谱变更记录。</p>
                ) : (
                  intelFeed.map((n) => (
                    <button
                      key={n.id}
                      type="button"
                      onClick={() => focusAndCenterNode(n.id)}
                      className={[
                        "flex w-full items-center justify-between gap-2 rounded px-2 py-1 text-left text-xs hover:bg-accent",
                        selectedId === n.id ? "bg-accent/70 font-medium" : "",
                      ].join(" ")}
                    >
                      <span className="truncate">
                        <span className="mr-1.5 font-mono text-[10px] text-muted-foreground">#{n.id}</span>
                        <span className="mr-1.5 text-[10px] text-muted-foreground">[{kindTitle(n)}]</span>
                        {nodeLabel(n)}
                      </span>
                      <span className="shrink-0 font-mono text-[10px] text-muted-foreground">{n.state}</span>
                    </button>
                  ))
                )}
              </div>
            )}
          </div>
        </div>

        {/* 右侧：节点检查与活态战果账本抽屉 */}
        <div className="flex flex-col gap-3 rounded-lg border bg-card p-3 text-xs">
          <div className="flex items-center gap-1 border-b pb-2">
            <Button
              size="sm"
              variant={inspectorTab === "node" ? "secondary" : "ghost"}
              className="h-6 flex-1 text-[11px]"
              onClick={() => setInspectorTab("node")}
            >
              节点检查
            </Button>
            <Button
              size="sm"
              variant={inspectorTab === "vault" ? "secondary" : "ghost"}
              className="h-6 flex-1 gap-1 text-[11px]"
              onClick={() => setInspectorTab("vault")}
            >
              活态战果账本
              {(challengeStates?.states.length ?? 0) > 0 ? (
                <Badge variant="outline" className="h-4 px-1 text-[10px]">
                  {challengeStates?.states.length}
                </Badge>
              ) : null}
            </Button>
          </div>

          {inspectorTab === "vault" ? (
            <ChallengeVaultInspector
              taskId={taskId}
              data={challengeStates}
              selectedChallengeKey={
                selectedNode
                  ? parsePayload(selectedNode.payload).challenge_key ??
                    (focusedBoxId ? focusedBoxId.replace(/^(?:target-box|box):/, "") : null)
                  : focusedBoxId
                    ? focusedBoxId.replace(/^(?:target-box|box):/, "")
                    : null
              }
              onReload={loadChallengeStates}
            />
          ) : activeAction === "top_fact" ? (
            <div className="flex flex-col gap-2.5">
              <div className="flex items-center justify-between">
                <h3 className="font-semibold text-sm">新增顶层人工线索</h3>
                <Button size="icon" variant="ghost" className="size-6" onClick={() => setActiveAction(null)}>
                  <X className="size-3.5" />
                </Button>
              </div>
              <div className="space-y-1">
                <Label className="text-xs">一句话结论（必填）</Label>
                <Input
                  value={factSummary}
                  onChange={(e) => setFactSummary(e.target.value)}
                  placeholder="例如：登录接口存在 SQL 注入，但过滤了空格"
                  className="text-xs"
                />
              </div>
              <div className="space-y-1">
                <Label className="text-xs">补充细节（可选）</Label>
                <Textarea
                  value={factDetail}
                  onChange={(e) => setFactDetail(e.target.value)}
                  rows={3}
                  placeholder="逆向地址、验证报文或绕过思路…"
                  className="text-xs"
                />
              </div>
              <div className="flex items-center gap-2">
                <Checkbox id="top-wake" checked={wakePlanner} onCheckedChange={(v) => setWakePlanner(v === true)} />
                <Label htmlFor="top-wake" className="text-xs font-normal">
                  同时请求唤醒运行中的 AI 规划器
                </Label>
              </div>
              {actionError && <p className="text-destructive">{actionError}</p>}
              <Button size="sm" disabled={submitting || !factSummary.trim()} onClick={() => void submitFact(true)}>
                {submitting ? "提交中…" : "写入已证实线索"}
              </Button>
            </div>
          ) : !selectedNode ? (
            <div className="flex flex-1 flex-col items-center justify-center gap-2 py-10 text-center text-muted-foreground">
              <Crosshair className="size-7 opacity-40" />
              <p className="font-medium text-foreground">点击画布中任意节点</p>
              <p className="max-w-[240px] leading-relaxed">
                查看上游因果链、批注采纳状态，并直接在节点上挂载人工批注、延伸线索或标记死路。
              </p>
            </div>
          ) : (
            <div className="flex flex-col gap-3">
              {/* 节点头 */}
              <div className="flex items-start justify-between gap-2 border-b pb-2">
                <div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="font-mono font-semibold text-sm">#{selectedNode.id}</span>
                    <Badge variant="outline" className="text-[10px]">
                      {kindTitle(selectedNode)}
                    </Badge>
                    <span className={`rounded border px-1.5 py-0 text-[10px] ${originBadge(selectedNode.origin).cls}`}>
                      来源:{originBadge(selectedNode.origin).text}
                    </span>
                    {stateBadge(selectedNode) && (
                      <span className={`rounded px-1.5 py-0 text-[10px] ${stateBadge(selectedNode)?.cls}`}>
                        {stateBadge(selectedNode)?.text}
                      </span>
                    )}
                  </div>
                </div>
                <div className="flex items-center gap-1">
                  {(() => {
                    const targetIntentId = resolveWorkerIntentId(
                      selectedNode,
                      graph?.nodes ?? [],
                      graph?.edges ?? [],
                    );
                    if (!targetIntentId || !onJumpToWorkerSession) return null;
                    return (
                      <Button
                        size="sm"
                        variant="secondary"
                        className="h-6 gap-1 px-2 text-[11px]"
                        onClick={() => onJumpToWorkerSession(targetIntentId)}
                        title={`跳转到 Worker #${targetIntentId} 对应会话位置`}
                      >
                        <ArrowRight className="size-3" /> 跳转 Worker #{targetIntentId}
                      </Button>
                    );
                  })()}
                  <Button
                    size="icon"
                    variant="ghost"
                    className="size-6 shrink-0"
                    onClick={() => {
                      setSelectedId(null);
                      onSelectNodeChange?.(null);
                    }}
                  >
                    <X className="size-3.5" />
                  </Button>
                </div>
              </div>

              {/* 正文与详情 */}
              <div className="space-y-1.5">
                <p className="leading-relaxed text-foreground">{nodeLabel(selectedNode)}</p>
                {parsePayload(selectedNode.payload).detail && (
                  <pre className="max-h-36 overflow-auto whitespace-pre-wrap rounded bg-muted/50 p-2 font-mono text-[11px] text-muted-foreground">
                    {parsePayload(selectedNode.payload).detail}
                  </pre>
                )}
                {parsePayload(selectedNode.payload).dismiss_reason && (
                  <div className="rounded border border-rose-500/30 bg-rose-500/10 px-2.5 py-1.5 text-rose-700 dark:text-rose-300">
                    <strong>死路原因：</strong>
                    {parsePayload(selectedNode.payload).dismiss_reason}
                  </div>
                )}
              </div>

              {/* guidance 专属：三态生命周期回执 */}
              {selectedNode.type === "guidance" && (
                <div className="space-y-2 rounded-md border bg-muted/30 p-2.5">
                  <p className="font-medium text-foreground">批注反馈闭环</p>
                  <div className="flex flex-col gap-1.5 text-[11px]">
                    <div className="flex items-center gap-1.5 text-emerald-600 dark:text-emerald-400">
                      <CheckCircle2 className="size-3.5" />
                      <span>
                        1. 已保存
                        {selectedRelations.guidesTargets.length > 0
                          ? `（锚定 ${selectedRelations.guidesTargets.map((id) => `#${id}`).join(", ")}）`
                          : "（全局）"}
                      </span>
                    </div>
                    <div className="flex items-center gap-1.5 text-muted-foreground">
                      <Sparkles className="size-3.5 text-amber-500" />
                      <span>
                        2.{" "}
                        {notifyFeedback[selectedNode.id]?.requested
                          ? `已请求唤醒规划器（${notifyFeedback[selectedNode.id].ts}）`
                          : "已落库，将在规划器下一轮或下次运行读取"}
                      </span>
                    </div>
                    <div
                      className={`flex items-center justify-between gap-1 ${
                        selectedNode.state === "adopted"
                          ? "text-emerald-600 dark:text-emerald-400 font-medium"
                          : "text-muted-foreground"
                      }`}
                    >
                      <span className="flex items-center gap-1.5">
                        <ArrowRight className="size-3.5" />
                        3. {selectedNode.state === "adopted" ? "已被 AI 采纳" : "等待 AI 采纳"}
                      </span>
                      {selectedRelations.adoptedBy[0] && (
                        <button
                          type="button"
                          onClick={() => focusAndCenterNode(selectedRelations.adoptedBy[0])}
                          className="underline hover:text-primary"
                        >
                          定位到意图 #{selectedRelations.adoptedBy[0]} →
                        </button>
                      )}
                    </div>
                  </div>
                </div>
              )}

              {/* 指向该节点的已有人工批注 */}
              {selectedRelations.anchoredGuidances.length > 0 && (
                <div className="space-y-1">
                  <p className="font-medium text-muted-foreground">挂载到此节点的批注</p>
                  {selectedRelations.anchoredGuidances.map((g) => (
                    <button
                      key={g.id}
                      type="button"
                      onClick={() => focusAndCenterNode(g.id)}
                      className="flex w-full items-center justify-between gap-2 rounded border border-amber-500/30 bg-amber-500/10 px-2 py-1 text-left hover:bg-amber-500/20"
                    >
                      <span className="truncate">
                        #{g.id} {nodeLabel(g)}
                      </span>
                      <span className="shrink-0 text-[10px]">{g.state === "adopted" ? "已采纳" : "待采纳"}</span>
                    </button>
                  ))}
                </div>
              )}

              {/* 写权限动作按钮 */}
              {graph?.can_write ? (
                <div className="flex flex-col gap-2 border-t pt-2">
                  <div className="flex flex-wrap gap-1.5">
                    {canAnchorGuidanceTarget(selectedNode) && (
                      <Button
                        size="sm"
                        variant={activeAction === "guidance" ? "default" : "outline"}
                        className="h-7 gap-1 text-xs"
                        onClick={() => {
                          setActionError("");
                          setActiveAction(activeAction === "guidance" ? null : "guidance");
                        }}
                      >
                        <MessageSquarePlus className="size-3.5" /> 挂载批注
                      </Button>
                    )}
                    {!selectedNode.inherited && selectedNode.type !== "digest" && (
                      <Button
                        size="sm"
                        variant={activeAction === "fact" ? "default" : "outline"}
                        className="h-7 gap-1 text-xs"
                        onClick={() => {
                          setActionError("");
                          setActiveAction(activeAction === "fact" ? null : "fact");
                        }}
                      >
                        <Plus className="size-3.5" /> 延伸线索
                      </Button>
                    )}
                    {isEditableIntelNode(selectedNode) &&
                      selectedNode.type !== "guidance" &&
                      (selectedNode.state === "dismissed" ? (
                        <Button
                          size="sm"
                          variant="outline"
                          className="h-7 text-xs"
                          disabled={submitting}
                          onClick={() => void submitDeadEnd(true)}
                        >
                          恢复有效
                        </Button>
                      ) : (
                        <Button
                          size="sm"
                          variant={activeAction === "deadend" ? "destructive" : "outline"}
                          className="h-7 gap-1 text-xs"
                          onClick={() => {
                            setActionError("");
                            setActiveAction(activeAction === "deadend" ? null : "deadend");
                          }}
                        >
                          <XCircle className="size-3.5" /> 标为死路
                        </Button>
                      ))}
                  </div>

                  {/* 只读/调度说明 */}
                  {selectedNode.type === "intent" && selectedNode.state === "running" && onJumpToExecution && (
                    <div className="flex items-center justify-between rounded border bg-muted/40 px-2 py-1.5 text-[11px]">
                      <span className="text-muted-foreground">运行中意图不可直接改状态</span>
                      <button type="button" onClick={onJumpToExecution} className="font-medium text-primary underline">
                        去执行区停止
                      </button>
                    </div>
                  )}
                  {(selectedNode.inherited ||
                    selectedNode.origin === "probe" ||
                    (selectedNode.type === "fact" && selectedNode.state === "origin")) && (
                    <p className="text-[11px] text-muted-foreground">
                      <Lock className="mr-1 inline size-3" />
                      {selectedNode.origin === "probe"
                        ? "探针确定性裁决节点只读。"
                        : selectedNode.inherited
                          ? "继承自关联任务的节点只读。"
                          : "任务起点节点只读。"}
                    </p>
                  )}

                  {/* 挂载批注表单 */}
                  {activeAction === "guidance" && (
                    <div className="space-y-2 rounded-md border bg-muted/20 p-2.5">
                      <Label className="text-xs">针对 #{selectedNode.id} 挂载人工批注</Label>
                      <Textarea
                        value={guidanceText}
                        onChange={(e) => setGuidanceText(e.target.value)}
                        rows={3}
                        placeholder="写明具体指导方向、绕过点或纠偏建议…"
                        className="text-xs"
                      />
                      <div className="flex flex-wrap items-center gap-3">
                        <div className="flex items-center gap-1.5">
                          <Checkbox
                            id="g-pin"
                            checked={guidancePinned}
                            onCheckedChange={(v) => setGuidancePinned(v === true)}
                          />
                          <Label htmlFor="g-pin" className="text-[11px] font-normal">
                            置顶焦点
                          </Label>
                        </div>
                        <div className="flex items-center gap-1.5">
                          <Checkbox
                            id="g-wake"
                            checked={wakePlanner}
                            onCheckedChange={(v) => setWakePlanner(v === true)}
                          />
                          <Label htmlFor="g-wake" className="text-[11px] font-normal">
                            请求唤醒 AI
                          </Label>
                        </div>
                      </div>
                      <Button
                        size="sm"
                        className="w-full"
                        disabled={submitting || !guidanceText.trim()}
                        onClick={() => void submitGuidance()}
                      >
                        {submitting ? "提交中…" : "提交锚定批注"}
                      </Button>
                    </div>
                  )}

                  {/* 延伸线索表单 */}
                  {activeAction === "fact" && (
                    <div className="space-y-2 rounded-md border bg-muted/20 p-2.5">
                      <Label className="text-xs">从 #{selectedNode.id} 延伸人工线索</Label>
                      <Input
                        value={factSummary}
                        onChange={(e) => setFactSummary(e.target.value)}
                        placeholder="一句话结论（必填）"
                        className="text-xs"
                      />
                      <Textarea
                        value={factDetail}
                        onChange={(e) => setFactDetail(e.target.value)}
                        rows={2}
                        placeholder="可选细节/证据说明…"
                        className="text-xs"
                      />
                      <Button
                        size="sm"
                        className="w-full"
                        disabled={submitting || !factSummary.trim()}
                        onClick={() => void submitFact(false)}
                      >
                        {submitting ? "提交中…" : "写入子线索"}
                      </Button>
                    </div>
                  )}

                  {/* 标为死路表单 */}
                  {activeAction === "deadend" && (
                    <div className="space-y-2 rounded-md border border-rose-500/30 bg-rose-500/5 p-2.5">
                      <Label className="text-xs">将 #{selectedNode.id} 标记为死路</Label>
                      <Input
                        value={deadEndReason}
                        onChange={(e) => setDeadEndReason(e.target.value)}
                        placeholder="说明为什么此路不通，防 AI 重复尝试…"
                        className="text-xs"
                      />
                      <Button
                        size="sm"
                        variant="destructive"
                        className="w-full"
                        disabled={submitting}
                        onClick={() => void submitDeadEnd(false)}
                      >
                        {submitting ? "更新中…" : "确认标记死路"}
                      </Button>
                    </div>
                  )}

                  {/* 并发冲突保护条（保留草稿） */}
                  {conflictHint && (
                    <div className="flex items-center justify-between gap-2 rounded border border-amber-500/40 bg-amber-500/10 px-2 py-1.5 text-[11px] text-amber-700 dark:text-amber-300">
                      <span>{conflictHint}</span>
                      <Button
                        size="sm"
                        variant="outline"
                        className="h-6 shrink-0 text-[10px]"
                        onClick={() => {
                          setConflictHint("");
                          void loadGraph(true);
                        }}
                      >
                        刷新状态
                      </Button>
                    </div>
                  )}
                  {actionError && <p className="text-destructive">{actionError}</p>}
                </div>
              ) : (
                <p className="border-t pt-2 text-[11px] text-muted-foreground">
                  <Lock className="mr-1 inline size-3" /> 当前账号仅具只读查看权限。
                </p>
              )}

              {/* 关联已发布知识库参考（可折叠） */}
              <div className="border-t pt-2">
                <button
                  type="button"
                  onClick={() => setKbOpen((v) => !v)}
                  className="flex w-full items-center justify-between text-xs font-medium text-muted-foreground hover:text-foreground"
                >
                  <span className="flex items-center gap-1">
                    <BookOpen className="size-3.5" /> 关联已发布知识库参考
                  </span>
                  {kbOpen ? <ChevronUp className="size-3.5" /> : <ChevronDown className="size-3.5" />}
                </button>
                {kbOpen && (
                  <div className="mt-2 space-y-2">
                    <div className="flex gap-1">
                      <Input
                        value={kbQuery}
                        onChange={(e) => setKbQuery(e.target.value)}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") void loadKBMatches(kbQuery);
                        }}
                        placeholder="关键词筛选已发布技能…"
                        className="h-7 text-xs"
                      />
                      <Button
                        size="sm"
                        variant="outline"
                        className="h-7 text-xs"
                        onClick={() => void loadKBMatches(kbQuery)}
                      >
                        查
                      </Button>
                    </div>
                    {kbLoading ? (
                      <p className="text-[11px] text-muted-foreground">检索中…</p>
                    ) : (kbData?.nodes.length ?? 0) === 0 ? (
                      <p className="text-[11px] text-muted-foreground">暂无匹配的已发布知识节点。</p>
                    ) : (
                      <div className="max-h-40 space-y-1.5 overflow-y-auto">
                        {kbData?.nodes.map((kn) => (
                          <div key={kn.id} className="rounded border bg-muted/20 p-2">
                            <div className="flex items-center justify-between gap-1">
                              <span className="font-medium text-foreground">{kn.name}</span>
                              <Badge variant="secondary" className="text-[9px]">
                                {kn.category}
                              </Badge>
                            </div>
                            {graph?.can_write && canAnchorGuidanceTarget(selectedNode) && (
                              <button
                                type="button"
                                onClick={() => {
                                  setActiveAction("guidance");
                                  setGuidanceText((prev) =>
                                    prev
                                      ? `${prev}\n参考知识库「${kn.name}」思路排查。`
                                      : `参考知识库「${kn.name}」思路排查此节点。`,
                                  );
                                }}
                                className="mt-1 text-[10px] text-primary underline"
                              >
                                一键引用到批注草稿
                              </button>
                            )}
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

export function IntelGraphWorkbench(props: IntelGraphWorkbenchProps) {
  return (
    <ReactFlowProvider>
      <IntelGraphWorkbenchInner {...props} />
    </ReactFlowProvider>
  );
}

// ---------- 执行页内嵌「实时情报摘要卡」（与画布双向联动） ----------

export interface IntelSummaryCardProps {
  taskId: string | number;
  onJumpToIntelNode: (nodeId?: string) => void;
}

export function IntelSummaryCard({ taskId, onJumpToIntelNode }: IntelSummaryCardProps) {
  const [graph, setGraph] = React.useState<IntelGraphResponse | null>(null);

  React.useEffect(() => {
    let alive = true;
    const fetchOnce = async () => {
      try {
        const res = await api.intelGraph(taskId);
        if (alive) setGraph(res);
      } catch {
        // 静默降级
      }
    };
    void fetchOnce();
    const timer = window.setInterval(() => void fetchOnce(), 5000);
    return () => {
      alive = false;
      window.clearInterval(timer);
    };
  }, [taskId]);

  const latestItems = React.useMemo(() => {
    return [...(graph?.nodes ?? [])]
      .filter((n) => !n.inherited && n.type !== "digest" && !(n.type === "fact" && n.state === "origin"))
      .sort((a, b) => Number(b.id) - Number(a.id))
      .slice(0, 3);
  }, [graph?.nodes]);

  const stats = graph?.stats ?? {};

  return (
    <Card>
      <CardHeader className="pb-2">
        <div className="flex items-center justify-between gap-2">
          <div>
            <CardTitle className="flex items-center gap-1.5 text-sm">
              <GitBranch className="size-4 text-primary" /> 实时情报链摘要
            </CardTitle>
            <CardDescription className="text-xs">
              线索 {stats.active_facts ?? 0} · 焦点 {stats.pinned ?? 0} · 待采纳批注 {stats.active_guidance ?? 0} · 死路{" "}
              {stats.dead_ends ?? 0}
            </CardDescription>
          </div>
          <Button size="sm" variant="outline" className="h-7 gap-1 text-xs" onClick={() => onJumpToIntelNode()}>
            打开情报画布 <ArrowRight className="size-3" />
          </Button>
        </div>
      </CardHeader>
      <CardContent className="pt-0">
        {latestItems.length === 0 ? (
          <p className="text-xs text-muted-foreground">尚无落图情报；可进入情报画布手工录入初始线索或观察 AI 推进。</p>
        ) : (
          <div className="flex flex-col gap-1">
            {latestItems.map((n) => (
              <button
                key={n.id}
                type="button"
                onClick={() => onJumpToIntelNode(n.id)}
                className="flex items-center justify-between gap-2 rounded border border-transparent px-2 py-1 text-left text-xs hover:border-border hover:bg-accent/50"
              >
                <span className="truncate">
                  <span className="mr-1.5 font-mono text-[10px] text-muted-foreground">#{n.id}</span>
                  <span className="mr-1 text-[10px] text-muted-foreground">[{kindTitle(n)}]</span>
                  {nodeLabel(n)}
                </span>
                <span className="shrink-0 text-[10px] text-primary">定位 →</span>
              </button>
            ))}
          </div>
        )}
      </CardContent>
    </Card>
  );
}
