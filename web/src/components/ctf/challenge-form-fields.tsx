"use client";

import * as React from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import type {
  ChallengeDraftCheckpointInput,
  ChallengeDraftFieldOrigin,
  ChallengeDraftFieldRule,
  ChallengeDraftInput,
} from "@/lib/types";

const CATEGORIES = ["web", "pwn", "rev", "crypto", "forensics", "misc"];
const DIFFICULTIES = ["easy", "medium", "hard"];

const ORIGIN_LABEL: Record<ChallengeDraftFieldOrigin, string> = {
  user: "手动",
  image: "图片",
  platform: "平台",
  unknown: "未知",
};

function OriginBadge({ origin }: { origin: ChallengeDraftFieldOrigin | undefined }) {
  const value = origin ?? "unknown";
  return (
    <Badge variant={value === "unknown" ? "outline" : "secondary"} className="ml-1">
      {ORIGIN_LABEL[value]}
    </Badge>
  );
}

export interface ChallengeFormFieldsProps {
  input: ChallengeDraftInput;
  origins: Record<string, ChallengeDraftFieldOrigin>;
  disabled?: boolean;
  onChange: (patch: Partial<ChallengeDraftInput>) => void;
  /** 服务端字段规则（必填与说明）；缺省时不标注必填，但表单仍提示两处必填。 */
  rules?: ChallengeDraftFieldRule[];
  /** 字段错误，键为草稿字段名；由向导在提交/预览前给出。 */
  errors?: Record<string, string>;
  /** 当前尚未解析成功的 probe 行下标，用于阻止把旧合法对象当成已提交内容。 */
  onProbeValidity?: (invalidRows: number[]) => void;
}

function FieldError({ message }: { message?: string }) {
  return message ? <p className="text-destructive text-xs">{message}</p> : null;
}

/**
 * ChallengeFormFields 是建题向导第一步的受控字段集：只把改动作为 patch 抛给
 * 调用方，自身不持有表单权威状态（checkpoint 的 probe 原文除外：非法 JSON 必须
 * 能停留在输入框里，不能因为解析失败就把用户刚敲的字抹掉）。
 */
export function ChallengeFormFields({
  input,
  origins,
  disabled = false,
  onChange,
  rules = [],
  errors = {},
  onProbeValidity,
}: ChallengeFormFieldsProps) {
  const [probeText, setProbeText] = React.useState<Record<number, string>>({});
  const [probeError, setProbeError] = React.useState<Record<number, string>>({});

  const field = (key: string): ChallengeDraftFieldOrigin | undefined => origins[key];
  const rule = (key: string) => rules.find((r) => r.field === key);
  const requiredMark = (key: string) => (rule(key)?.required ? <span className="text-destructive"> *</span> : null);

  React.useEffect(() => {
    const rows = Object.keys(probeError)
      .filter((key) => probeError[Number(key)])
      .map(Number)
      .sort((a, b) => a - b);
    onProbeValidity?.(rows);
  }, [probeError, onProbeValidity]);

  function patchCheckpoint(index: number, next: Partial<ChallengeDraftCheckpointInput>) {
    onChange({
      checkpoints: input.checkpoints.map((cp, i) => (i === index ? { ...cp, ...next } : cp)),
    });
  }

  function changeProbe(index: number, text: string) {
    setProbeText((prev) => ({ ...prev, [index]: text }));
    let parsed: unknown;
    try {
      parsed = JSON.parse(text);
    } catch {
      setProbeError((prev) => ({ ...prev, [index]: "probe 不是合法 JSON" }));
      return;
    }
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
      setProbeError((prev) => ({ ...prev, [index]: "probe 必须是 JSON 对象" }));
      return;
    }
    setProbeError((prev) => ({ ...prev, [index]: "" }));
    patchCheckpoint(index, { probe: parsed as Record<string, unknown> });
  }

  function removeCheckpoint(index: number) {
    onChange({ checkpoints: input.checkpoints.filter((_, i) => i !== index) });
    // 删行会让后续下标前移，原文缓存随之作废。
    setProbeText({});
    setProbeError({});
  }

  return (
    <div className="grid gap-3">
      <div className="grid gap-1.5">
        <Label htmlFor="cc-name">
          题目名称
          {requiredMark("name")}
          <OriginBadge origin={field("name")} />
        </Label>
        <Input
          id="cc-name"
          value={input.name}
          disabled={disabled}
          aria-invalid={Boolean(errors.name)}
          onChange={(e) => onChange({ name: e.target.value })}
          placeholder="web-ssrf-01"
        />
        <FieldError message={errors.name} />
      </div>

      <div className="grid grid-cols-2 gap-3">
        <div className="grid gap-1.5">
          <Label>
            赛道
            <OriginBadge origin={field("category")} />
          </Label>
          <Select value={input.category} disabled={disabled} onValueChange={(v) => onChange({ category: v })}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {CATEGORIES.map((c) => (
                <SelectItem key={c} value={c}>
                  {c}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div className="grid gap-1.5">
          <Label>
            难度
            <OriginBadge origin={field("difficulty")} />
          </Label>
          <Select value={input.difficulty} disabled={disabled} onValueChange={(v) => onChange({ difficulty: v })}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {DIFFICULTIES.map((d) => (
                <SelectItem key={d} value={d}>
                  {d}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      </div>

      <div className="grid gap-1.5">
        <Label htmlFor="cc-desc">
          题面
          {requiredMark("description")}
          <OriginBadge origin={field("description")} />
        </Label>
        <Textarea
          id="cc-desc"
          className="min-h-28"
          value={input.description}
          disabled={disabled}
          aria-invalid={Boolean(errors.description)}
          onChange={(e) => onChange({ description: e.target.value })}
          placeholder="粘贴 CTF 平台下发的题目描述"
        />
        <FieldError message={errors.description} />
      </div>

      <div className="grid gap-1.5">
        <Label htmlFor="cc-goal">
          目标
          <OriginBadge origin={field("goal")} />
        </Label>
        <Input
          id="cc-goal"
          value={input.goal}
          disabled={disabled}
          onChange={(e) => onChange({ goal: e.target.value })}
        />
      </div>

      <div className="grid gap-1.5">
        <Label htmlFor="cc-conn">
          容器 / 靶机地址
          <OriginBadge origin={field("connection_info")} />
        </Label>
        <Input
          id="cc-conn"
          value={input.connection_info}
          disabled={disabled}
          onChange={(e) => onChange({ connection_info: e.target.value })}
          placeholder="http://10.1.2.3:32768 或 nc 10.1.2.3 31337（端口形式请写成 10.1.2.3:31337）"
        />
        <p className="text-muted-foreground text-xs">
          {rule("connection_info")?.hint ?? "离线附件题可留空；填写时必须可解析"}
        </p>
        <FieldError message={errors.connection_info} />
      </div>

      <div className="grid grid-cols-2 gap-3">
        <div className="grid gap-1.5">
          <Label>
            任务模式
            <OriginBadge origin={field("mode")} />
          </Label>
          <Select
            value={input.mode}
            disabled={disabled}
            onValueChange={(v) => {
              const mode = v === "coach" ? "coach" : "solve";
              // 自动验证只属于 solve；切到 coach 时回到人工提交。
              onChange(mode === "coach" ? { mode, verify_mode: "manual" } : { mode });
            }}
          >
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="solve">solve（AI 自主解题）</SelectItem>
              <SelectItem value="coach">coach（指导选手）</SelectItem>
            </SelectContent>
          </Select>
        </div>
        {input.mode === "solve" ? (
          <div className="grid gap-1.5">
            <Label>
              checkpoint 验证方式
              <OriginBadge origin={field("verify_mode")} />
            </Label>
            <Select
              value={input.verify_mode}
              disabled={disabled}
              onValueChange={(v) => onChange({ verify_mode: v === "auto" ? "auto" : "manual" })}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="manual">人工提交（平台手动验证 flag）</SelectItem>
                <SelectItem value="auto">自动提交（worker 用 submit_flag 验证）</SelectItem>
              </SelectContent>
            </Select>
          </div>
        ) : null}
        <FieldError message={errors.verify_mode} />
      </div>

      <div className="grid gap-2">
        <div className="flex items-center justify-between">
          <Label>
            checkpoints
            <OriginBadge origin={field("checkpoints")} />
          </Label>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={disabled}
            onClick={() => onChange({ checkpoints: [...input.checkpoints, { id: "", title: "", probe: {} }] })}
          >
            添加 checkpoint
          </Button>
        </div>
        <FieldError message={errors.checkpoints} />
        {input.checkpoints.length === 0 ? (
          <p className="text-muted-foreground text-xs">未配置 checkpoint 时只有 flag 判定；可稍后在题目详情补充。</p>
        ) : null}
        {input.checkpoints.map((cp, index) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: checkpoint 行没有稳定 id（id 本身是可编辑字段），行内输入按位置绑定。
          <div key={`${index}-${cp.id}`} className="grid gap-2 rounded border p-2">
            <div className="grid grid-cols-2 gap-2">
              <Input
                value={cp.id}
                disabled={disabled}
                placeholder="checkpoint id（如 step-1）"
                onChange={(e) => patchCheckpoint(index, { id: e.target.value })}
              />
              <Input
                value={cp.title}
                disabled={disabled}
                placeholder="标题（学员可读）"
                onChange={(e) => patchCheckpoint(index, { title: e.target.value })}
              />
            </div>
            <Textarea
              rows={3}
              className="font-mono text-xs"
              value={probeText[index] ?? JSON.stringify(cp.probe, null, 2)}
              disabled={disabled}
              placeholder='{"type":"file_exists","path":"flag.txt"}'
              onChange={(e) => changeProbe(index, e.target.value)}
            />
            {probeError[index] ? <p className="text-destructive text-xs">{probeError[index]}</p> : null}
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="w-fit"
              disabled={disabled}
              onClick={() => removeCheckpoint(index)}
            >
              删除
            </Button>
          </div>
        ))}
      </div>
    </div>
  );
}
