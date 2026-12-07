"use client";

import * as React from "react";

import {
  CHALLENGE_NEW_INSTANCE_ID,
  challengeFormTarget,
  createChallengeAdapter,
} from "@/components/assistant/adapters/challenge-adapter";
import { useRegisterFormAdapter } from "@/components/assistant/assistant-provider";
import type { FormAdapter } from "@/components/assistant/form-contract";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import type {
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
  if (!origin || origin === "unknown") return null;
  return (
    <Badge variant="secondary" className="ml-1">
      {ORIGIN_LABEL[origin]}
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
  /** 表单实例标识：草稿 id；未保存草稿缺省为 "new"。 */
  instanceId?: string;
  /** 草稿版本号，作为 adapter revision 的基座。 */
  revision?: number;
  /** 表单聚焦请求来自侧栏「让 AI 帮填」时的回调（模态内表单用于浮层提升）。 */
  onRequestAssistantFocus?: (instanceId: string) => void;
}

function FieldError({ message }: { message?: string }) {
  return message ? <p className="text-destructive text-xs">{message}</p> : null;
}

/**
 * ChallengeFormFields 是建题向导第一步的受控字段集：只把改动作为 patch 抛给
 * 调用方，自身不持有表单权威状态（checkpoint 的 probe 原文除外：非法 JSON 必须
 * 能停留在输入框里，不能因为解析失败就把用户刚敲的字抹掉）。
 *
 * P2：组件内部维护受控快照并注册 FormAdapter（formKey="challenge_draft"），
 * 让全局填表副驾可以读取快照并原子回填。adapter revision 以服务端草稿版本为
 * 基座、回填只推进尾号，保证「用户未改任何字段时 revision 不漂移」；
 * applyPatch 通过 onChange 抛 patch，由向导 reducer 落入同一状态流。
 */
export function ChallengeFormFields({
  input,
  origins,
  disabled = false,
  onChange,
  rules = [],
  errors = {},
  onProbeValidity,
  instanceId,
  revision = 0,
}: ChallengeFormFieldsProps) {
  const resolvedInstanceId = instanceId ?? CHALLENGE_NEW_INSTANCE_ID;
  // 受控快照 ref：adapter 的读取与回填都经过它；props 更新时同步。
  const snapshotRef = React.useRef({ input, revision, recordId: resolvedInstanceId });
  snapshotRef.current = { input, revision, recordId: resolvedInstanceId };
  const onChangeRef = React.useRef(onChange);
  onChangeRef.current = onChange;
  // 回填次数：revision 尾号随本地回填推进，让 checkPatch 的冲突检测有快速信号。
  const localAppliesRef = React.useRef(0);
  const lastCommittedInputRef = React.useRef(input);

  // props.input 变化可能来自用户输入（onChange 回流）或外部加载（draft load）。
  // 用户输入回流时保持回填尾号；外部加载（整对象替换，含 source/origins 变化）时清零。
  if (input !== lastCommittedInputRef.current) {
    const externalLoad =
      input.checkpoints !== lastCommittedInputRef.current.checkpoints ||
      input.attachment_ids !== lastCommittedInputRef.current.attachment_ids ||
      input.source !== lastCommittedInputRef.current.source;
    if (externalLoad) localAppliesRef.current = 0;
    lastCommittedInputRef.current = input;
  }

  const adapter = React.useMemo<FormAdapter>(() => {
    return createChallengeAdapter(
      challengeFormTarget({
        pageKey: "challenge-create",
        instanceId: resolvedInstanceId,
        recordId: resolvedInstanceId === CHALLENGE_NEW_INSTANCE_ID ? undefined : resolvedInstanceId,
        label: instanceId ? `题目表单（草稿 ${instanceId}）` : "新建题目表单",
        route: instanceId ? `/ctf/challenges/new?draft=${encodeURIComponent(instanceId)}` : "/ctf/challenges/new",
      }),
      () => ({
        input: snapshotRef.current.input,
        // adapter revision = 服务端草稿版本 * 100 + 本地回填次数。
        revision: snapshotRef.current.revision * 100 + localAppliesRef.current,
        recordId: snapshotRef.current.recordId,
      }),
      (next) => {
        // 原子回填：把六个可写叶子里的变化作为 patch 抛给向导 reducer；
        // proposal 回填触发零业务写请求（保存仍由页面按钮显式发起）。
        localAppliesRef.current += 1;
        const prev = snapshotRef.current.input;
        const patch: Partial<ChallengeDraftInput> = {};
        for (const key of ["name", "description", "goal", "category", "difficulty", "connection_info"] as const) {
          if (next.input[key] !== prev[key]) patch[key] = next.input[key];
        }
        if (Object.keys(patch).length > 0) onChangeRef.current(patch);
      },
    );
  }, [resolvedInstanceId, instanceId]);

  useRegisterFormAdapter(adapter, 0);

  const field = (key: string): ChallengeDraftFieldOrigin | undefined => origins[key];
  const rule = (key: string) => rules.find((r) => r.field === key);
  const requiredMark = (key: string) => (rule(key)?.required ? <span className="text-destructive"> *</span> : null);

  React.useEffect(() => {
    onProbeValidity?.([]);
  }, [onProbeValidity]);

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
              flag 验证方式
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
                <SelectItem value="manual">手动提交和验证</SelectItem>
                <SelectItem value="auto">AI 自动提交和验证（需平台支持 submit_flag）</SelectItem>
              </SelectContent>
            </Select>
            {input.verify_mode === "auto" ? (
              <p className="text-muted-foreground text-xs">
                AI 解出 flag 后将通过绑定平台的 submit_flag 自动提交并验证，请确保目标平台已配置 submit_flag。
              </p>
            ) : null}
          </div>
        ) : null}
        <FieldError message={errors.verify_mode} />
      </div>
    </div>
  );
}
