import type { Activity } from "./types";

// Pure grouping/classification helpers for the session Transcript. Kept out of the
// component so the display rules (round folding, thinking privacy, per-step detail
// failures) can be exercised with synthetic activities.

export type Group =
  | { type: "user"; key: number; step: Activity; intent?: boolean }
  | { type: "answer"; key: number; step: Activity }
  | { type: "round"; key: number; label: string; worker: string; steps: Activity[] }
  | { type: "tool"; key: number; worker: string; use?: Activity; result?: Activity }
  | { type: "msg"; key: number; worker: string; steps: Activity[] }
  | { type: "intercept"; key: number; step: Activity };

const DEFAULT_ROUND_LABEL = "新一轮";

export function roundLabel(step: Activity): string {
  return step.summary || DEFAULT_ROUND_LABEL;
}

// Consecutive markers with the same label from the same agent form one record run.
// Each marker keeps its own seq/ts; the run count is descriptive, never a retry or
// execution count. A different label or agent starts a new entry.
export function roundsFoldWith(
  previous: { label: string; worker: string } | null | undefined,
  step: Activity,
): boolean {
  return Boolean(previous && previous.label === roundLabel(step) && previous.worker === step.worker);
}

export function groupSteps(steps: Activity[], chat: boolean): Group[] {
  const out: Group[] = [];
  const byToolId = new Map<string, Extract<Group, { type: "tool" }>>();
  for (const s of steps) {
    if (s.kind === "usage") continue; // live token-usage marker — not a rendered step
    if (s.kind === "round") {
      const previous = out[out.length - 1];
      if (
        previous?.type === "round" &&
        roundsFoldWith(previous, s) &&
        previous.steps[0].intent_id === s.intent_id &&
        previous.steps[0].main_seg === s.main_seg &&
        previous.steps[0].source_task_id === s.source_task_id
      ) {
        previous.steps.push(s);
      } else {
        out.push({ type: "round", key: s.seq, label: roundLabel(s), worker: s.worker, steps: [s] });
      }
      continue;
    }
    if (s.kind === "intercept_request") {
      out.push({ type: "intercept", key: s.seq, step: s });
      continue;
    }
    if (s.kind === "user" || s.kind === "intent") {
      // human turn OR the LLM-generated intent leading a worker session — both are
      // right-aligned bubbles; `intent` swaps the avatar to a non-human icon.
      out.push({ type: "user", key: s.seq, step: s, intent: s.kind === "intent" });
      continue;
    }
    // In a chat (main agent) the assistant's text/result IS the answer — render it
    // full (markdown), never collapsed. thinking still folds into a compact block.
    if (s.kind === "result" || (chat && s.kind === "text")) {
      out.push({ type: "answer", key: s.seq, step: s });
      continue;
    }
    if (s.kind === "tool_use") {
      const g: Extract<Group, { type: "tool" }> = { type: "tool", key: s.seq, worker: s.worker, use: s };
      if (s.tool_use_id) byToolId.set(s.tool_use_id, g);
      out.push(g);
      continue;
    }
    if (s.kind === "tool_result") {
      // bind to its tool_use by id (NOT adjacency — tools can run in parallel)
      const g = s.tool_use_id ? byToolId.get(s.tool_use_id) : undefined;
      if (g && !g.result) g.result = s;
      else out.push({ type: "tool", key: s.seq, worker: s.worker, result: s }); // orphan result
      continue;
    }
    const last = out[out.length - 1];
    if (last && last.type === "msg" && last.worker === s.worker) last.steps.push(s);
    else out.push({ type: "msg", key: s.seq, worker: s.worker, steps: [s] });
  }
  return out;
}

export function kindLabel(kind: string): string {
  return kind === "thinking" ? "推理" : kind === "result" ? "总结" : "说明";
}

// Thinking bodies are private. The list response may already carry a body; only its
// length may be shown, and it is never fetched again. Missing/unstored bodies are
// reported as unknown rather than inferred from the summary.
export function thinkingLength(step: Activity): number | null {
  if (typeof step.detail_len === "number" && step.detail_len > 0) return step.detail_len;
  if (typeof step.detail !== "string" || step.detail.length === 0) return null;
  return Array.from(step.detail).length;
}

export function thinkingMarkerText(length: number | null): string {
  return length == null ? "推理 · 长度未知" : `推理 · ${length} 字符`;
}

export function thinkingMarker(step: Activity): string {
  return thinkingMarkerText(thinkingLength(step));
}

// Collapsed message text: visible fragments only. A thinking-only message becomes a
// marker, never its summary (which may quote the private reasoning).
export function messageBody(steps: Activity[]): string {
  const visible = steps.filter((s) => s.kind !== "thinking");
  if (visible.length > 0) return visible.map((s) => s.summary).join("  ") || "…";
  const markers = steps.filter((s) => s.kind === "thinking").map(thinkingMarker);
  return markers.join("  ") || "…";
}

// Expanded rows fetch detail for all steps (including thinking when not already inlined).
export function messageDetailTargets(steps: Activity[]): Activity[] {
  return steps;
}

export type DetailState =
  | { status: "loading" }
  | { status: "loaded"; text: string }
  | { status: "summary"; text: string }
  | { status: "failed"; message: string }
  | { status: "denied"; message: string };

// A denied read must not be presented as content, even if an older response had
// loaded it: callers replace the whole per-step state, so no cache survives.
export function isAccessDenied(error: unknown): boolean {
  if (error && typeof error === "object") {
    const status = (error as { status?: unknown }).status;
    if (status === 401 || status === 403) return true;
  }
  const message =
    error instanceof Error
      ? error.message
      : typeof error === "string"
        ? error
        : String((error as { message?: unknown } | null)?.message ?? "");
  return /无权限|未授权|forbidden|unauthori[sz]ed|access denied|\bdenied\b/i.test(message);
}

export function detailErrorState(error: unknown): DetailState {
  return isAccessDenied(error)
    ? { status: "denied", message: "无权限查看详情" }
    : { status: "failed", message: "详情加载失败" };
}

// Empty stored detail means only the summary is available; it is labelled as such
// instead of being passed off as a fully loaded body.
export function detailResultState(text: string, summary: string): DetailState {
  return text.length > 0 ? { status: "loaded", text } : { status: "summary", text: summary };
}

export type MessageDetailItem =
  | { kind: "thinking"; seq: number; label: string; length: number | null; state: DetailState }
  | { kind: "step"; seq: number; label: string; state: DetailState };

export function messageDetailItems(steps: Activity[], states: Record<number, DetailState>): MessageDetailItem[] {
  return steps.map((step) => {
    if (step.kind === "thinking") {
      const inline = typeof step.detail === "string" && step.detail.length > 0 ? step.detail : "";
      const state: DetailState =
        states[step.seq] ?? (inline ? { status: "loaded", text: inline } : { status: "loading" });
      return {
        kind: "thinking",
        seq: step.seq,
        label: kindLabel(step.kind),
        length: thinkingLength(step),
        state,
      };
    }
    return {
      kind: "step",
      seq: step.seq,
      label: kindLabel(step.kind),
      state: states[step.seq] ?? { status: "loading" },
    };
  });
}
