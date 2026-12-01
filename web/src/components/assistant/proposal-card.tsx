"use client";

// 提案审核卡（P2）：逐字段勾选 + 原值/当前值/建议值三方对比 + 建议值人工编辑
// （保留 user_edited 标记）+ 冲突/拒绝原因提示 + 应用与撤销。
// 应用只走本地 adapter.applyPatch 回填，不发任何业务保存请求；
// 回执（PATCH /proposals/{id}）异步发送，失败不回滚本地输入，仅提示可重发。

import * as React from "react";

import { AlertTriangle, Loader2 } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { clampLogText, type ProposalSource } from "@/lib/sidebar-assistant";

import { type PendingProposal, type PendingProposalField, useAssistant } from "./assistant-provider";
import type { FieldValue, FormField } from "./form-contract";
import { checkPatch, fieldValueEquals } from "./form-state";

const BASIS_LABEL: Record<PendingProposalField["basis"], string> = {
  extracted: "原文提取",
  transformed: "格式转换",
  inferred: "推断待确认",
  user_edited: "用户编辑",
};

const SOURCE_KIND_LABEL: Record<ProposalSource["kind"], string> = {
  web: "网页",
  image: "图片",
  python: "脚本",
  text: "文本",
};

const REJECT_REASON_TEXT: Record<string, string> = {
  wrong_target: "目标已切换，提案不能跨表单应用",
  conflict: "字段当前值与提案基线不一致（冲突），请重新生成提案",
  invalid: "提案包含非法字段或值，已整批拒绝",
  closed: "目标表单已关闭",
  proposal_not_found: "提案已不存在",
  run_not_completed: "所属运行尚未完成，提案暂不可应用",
  run_cancelled: "所属运行已停止，提案作废不可应用",
  run_failed: "所属运行已失败，提案作废不可应用",
};

function FieldValueView({ value }: { value: FieldValue }) {
  if (value === null || value === undefined) return <span className="text-muted-foreground italic">空</span>;
  if (typeof value === "boolean") return <span>{value ? "是" : "否"}</span>;
  if (typeof value === "string") {
    return value === "" ? <span className="text-muted-foreground italic">空</span> : <span>{value}</span>;
  }
  return <span className="break-all font-mono text-xs">{JSON.stringify(value)}</span>;
}

/** 字符串字段的行内编辑控件；多行内容（>60 字符或含换行）用 Textarea。 */
function SuggestedValueEditor({ value, onCommit }: { value: FieldValue; onCommit: (next: FieldValue) => void }) {
  const [text, setText] = React.useState(typeof value === "string" ? value : JSON.stringify(value));
  const multiline = typeof value === "string" && (value.length > 60 || value.includes("\n"));
  const commit = () => {
    if (typeof value === "string") {
      if (text !== value) onCommit(text);
      return;
    }
    // 非字符串字段不在卡内编辑（保持原建议值），避免误导性地写坏类型。
  };
  if (!multiline) {
    return (
      <Input
        className="h-7 text-xs"
        value={text}
        aria-label="编辑建议值"
        onChange={(e) => setText(e.target.value)}
        onBlur={commit}
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            commit();
          }
        }}
      />
    );
  }
  return (
    <Textarea
      className="min-h-16 text-xs"
      value={text}
      aria-label="编辑建议值"
      onChange={(e) => setText(e.target.value)}
      onBlur={commit}
    />
  );
}

/** 「当前」一栏的实时值：目标未注册 / 字段已不存在 / 正常值三种形态。 */
function CurrentValueCell({ liveFields, liveField }: { liveFields: FormField[] | null; liveField: FormField | null }) {
  if (liveFields === null) {
    return <span className="text-muted-foreground italic">目标未注册，切回目标页面后可对比</span>;
  }
  if (liveField === null) {
    return <span className="text-amber-600 italic dark:text-amber-400">字段已不存在于目标表单</span>;
  }
  return <FieldValueView value={liveField.value} />;
}

export function ProposalCard({ proposal }: { proposal: PendingProposal }) {
  const {
    applyProposal,
    discardProposal,
    sendProposalReceipt,
    setProposalFieldSelection,
    setProposalFieldValue,
    getCurrentFieldValues,
    lastUndo,
    undoLastApply,
  } = useAssistant();
  const [rejectReason, setRejectReason] = React.useState("");
  const [receiptHint, setReceiptHint] = React.useState("");

  // 实时读取目标表单字段（渲染期取 adapter.getFields()）：真正三方对比 + 冲突提示；
  // 实例未注册时为 null（跨页提案切回目标页后恢复实时读取）。
  const liveFields: FormField[] | null = getCurrentFieldValues(proposal.target.instanceId);

  // 来源链：sourceIds → 后端登记的来源详情（kind/title/location/excerpt）；
  // 未登记的 id 只展示 ID 本身，绝不虚构详情。
  const sourcesById = React.useMemo(() => new Map(proposal.sources.map((s) => [s.id, s])), [proposal.sources]);

  const fields = proposal.fields;
  const allSelected = fields.length > 0 && fields.every((f) => f.selected);
  const noneSelected = !fields.some((f) => f.selected);

  function handleApply() {
    setRejectReason("");
    setReceiptHint("");
    const outcome = applyProposal(proposal.id);
    if (!outcome.ok) {
      setRejectReason(REJECT_REASON_TEXT[outcome.reason] ?? `应用被拒绝：${outcome.reason}`);
    }
  }

  async function handleDiscard() {
    discardProposal(proposal.id);
    // 丢弃也发回执；失败静默（提案已从本地移除，服务端可在超时后自行收敛）。
    await sendProposalReceipt(proposal.id, "discarded");
  }

  return (
    <div className="flex flex-col gap-3 rounded-xl border bg-card p-3 text-sm" data-slot="assistant-proposal-card">
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <Badge variant="secondary">提案</Badge>
          <span className="truncate font-medium">{proposal.target.label}</span>
        </div>
        <Button variant="ghost" size="sm" onClick={() => void handleDiscard()}>
          丢弃
        </Button>
      </div>

      <div className="flex flex-col gap-2">
        {fields.map((field) => {
          const liveField = liveFields?.find((lf) => lf.fieldId === field.fieldId) ?? null;
          // 冲突判据与 checkPatch 一致：当前值 ≠ 提案冻结的 originalValue 即偏离基线，
          // 应用时会被 conflict 拒绝；目标未注册或字段已不存在同样按不可应用提示。
          const conflict = liveField !== null && !fieldValueEquals(liveField.value, field.originalValue);
          const label = liveField?.label ?? field.label;
          return (
            <div
              key={field.fieldId}
              className="flex flex-col gap-1.5 rounded-lg border p-2.5"
              data-selected={field.selected}
            >
              <div className="flex items-center gap-2">
                <Checkbox
                  checked={field.selected}
                  onCheckedChange={(checked) => setProposalFieldSelection(proposal.id, field.fieldId, checked === true)}
                />
                <span className="min-w-0 truncate font-medium">{label}</span>
                {field.basis === "user_edited" ? (
                  <Badge
                    variant="outline"
                    className="ml-auto shrink-0 border-amber-500/50 text-amber-600 dark:text-amber-400"
                  >
                    {BASIS_LABEL[field.basis]}
                  </Badge>
                ) : (
                  <Badge variant="outline" className="ml-auto shrink-0">
                    {BASIS_LABEL[field.basis]}
                  </Badge>
                )}
              </div>
              <div className={`grid gap-1 pl-6 text-xs ${field.selected ? "" : "opacity-60"}`}>
                <div className="flex min-w-0 gap-1.5">
                  <span className="w-12 shrink-0 text-muted-foreground">原值</span>
                  <span className="min-w-0 flex-1 truncate">
                    <FieldValueView value={field.originalValue} />
                  </span>
                </div>
                <div className="flex min-w-0 items-start gap-1.5">
                  <span className="w-12 shrink-0 text-muted-foreground">当前</span>
                  <span
                    className={`min-w-0 flex-1 truncate ${
                      conflict ? "font-medium text-amber-600 dark:text-amber-400" : ""
                    }`}
                  >
                    <CurrentValueCell liveFields={liveFields} liveField={liveField} />
                  </span>
                  {conflict ? (
                    <span
                      className="flex shrink-0 items-center gap-1 text-amber-600 dark:text-amber-400"
                      title="当前值已偏离提案基线，应用将被拒绝"
                    >
                      <AlertTriangle className="size-3.5 shrink-0" />
                      已变化
                    </span>
                  ) : null}
                </div>
                <div className="flex min-w-0 items-start gap-1.5">
                  <span className="w-12 shrink-0 text-muted-foreground">建议</span>
                  <span className="min-w-0 flex-1">
                    {typeof field.suggestedValue === "string" ? (
                      <SuggestedValueEditor
                        value={field.suggestedValue}
                        onCommit={(next) => setProposalFieldValue(proposal.id, field.fieldId, next)}
                      />
                    ) : (
                      <FieldValueView value={field.suggestedValue} />
                    )}
                  </span>
                </div>
                {field.sourceIds.length > 0 && (
                  <div className="flex min-w-0 items-start gap-1.5 text-muted-foreground">
                    <span className="w-12 shrink-0">来源</span>
                    <div className="flex min-w-0 flex-1 flex-col gap-1">
                      {field.sourceIds.map((sid) => {
                        const source = sourcesById.get(sid);
                        if (!source) {
                          // 后端未登记详情（P2 无来源工具时为空）：只展示 ID，不虚构。
                          return (
                            <span key={sid} className="truncate font-mono">
                              {sid}（详情未登记）
                            </span>
                          );
                        }
                        return (
                          <div key={sid} className="flex min-w-0 flex-col gap-0.5">
                            <div className="flex min-w-0 items-center gap-1.5">
                              <Badge variant="outline" className="shrink-0">
                                {SOURCE_KIND_LABEL[source.kind]}
                              </Badge>
                              <span className="min-w-0 truncate">
                                {source.title || source.location || source.url || source.id}
                              </span>
                            </div>
                            {source.excerpt ? <p className="break-words">{clampLogText(source.excerpt, 160)}</p> : null}
                          </div>
                        );
                      })}
                    </div>
                  </div>
                )}
              </div>
            </div>
          );
        })}
      </div>

      {rejectReason ? (
        <p className="text-destructive flex items-start gap-1 text-xs">
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
          {rejectReason}
        </p>
      ) : null}
      {proposal.stale ? (
        <p className="flex items-start gap-1 text-xs text-amber-600 dark:text-amber-400">
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
          所属运行已停止或失败，提案不可应用；可丢弃后重新生成。
        </p>
      ) : null}
      {proposal.runPending ? (
        <p className="text-muted-foreground flex items-start gap-1 text-xs">
          <Loader2 className="mt-0.5 size-3.5 shrink-0 animate-spin" />
          等待本轮运行完成，完成后即可应用提案字段。
        </p>
      ) : null}
      {receiptHint ? <p className="text-amber-600 dark:text-amber-400 text-xs">{receiptHint}</p> : null}
      {proposal.receiptState === "sending" ? (
        <p className="text-muted-foreground flex items-center gap-1 text-xs">
          <Loader2 className="size-3 animate-spin" />
          正在同步回执…
        </p>
      ) : null}
      {proposal.receiptState === "failed" ? (
        <div className="flex items-center gap-2 text-xs">
          <span className="text-amber-600 dark:text-amber-400">回执同步失败（本地结果不受影响）</span>
          <Button variant="outline" size="sm" onClick={() => void sendProposalReceipt(proposal.id, "discarded")}>
            重发丢弃回执
          </Button>
        </div>
      ) : null}

      <div className="flex items-center gap-2">
        <Button size="sm" disabled={noneSelected || proposal.stale || proposal.runPending} onClick={handleApply}>
          应用勾选字段
        </Button>
        <Button
          size="sm"
          variant="outline"
          disabled={allSelected || proposal.stale}
          onClick={() => {
            for (const f of fields) setProposalFieldSelection(proposal.id, f.fieldId, true);
          }}
        >
          全选
        </Button>
        {lastUndo && (
          <Button size="sm" variant="ghost" onClick={undoLastApply}>
            撤销上次应用
          </Button>
        )}
      </div>
      <p className="text-muted-foreground text-xs">
        应用只回填本地表单草稿，不会自动保存、提交或启动；原页面按钮仍是唯一保存入口。
      </p>
    </div>
  );
}

// 供调试/审计使用：静态校验提案与给定 adapter 的可应用性，不产生副作用。
export function previewProposalVerdict(
  adapter: Parameters<typeof checkPatch>[0],
  proposal: PendingProposal,
): { ok: true } | { ok: false; reason: string } {
  const result = checkPatch(adapter, {
    proposalId: proposal.id,
    target: proposal.target,
    expectedRevision: proposal.baseRevision,
    fields: proposal.fields.map((f) => ({
      fieldId: f.fieldId,
      expectedValue: f.originalValue,
      value: f.suggestedValue,
    })),
  });
  return result.ok ? { ok: true } : { ok: false, reason: result.reason };
}
