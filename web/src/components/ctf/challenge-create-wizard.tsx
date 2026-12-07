"use client";

import * as React from "react";

import { useRouter } from "next/navigation";

import { Check, ChevronLeft, ChevronRight, Loader2, Sparkles } from "lucide-react";

import { CHALLENGE_NEW_INSTANCE_ID } from "@/components/assistant/adapters/challenge-adapter";
import { useAssistant } from "@/components/assistant/assistant-provider";
import { AssistantPanelBody } from "@/components/assistant/assistant-sidebar";

import {
  applyDefaultConnection,
  CREATE_STEPS,
  type CreateStep,
  canEnterStep,
  challengeCreateInitial,
  challengeCreateReducer,
  validateChallengeInput,
} from "@/components/ctf/challenge-create-state";
import { ChallengeFormFields } from "@/components/ctf/challenge-form-fields";
import { ChallengePlatformSource, type PlatformPick } from "@/components/ctf/challenge-platform-source";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api, http } from "@/lib/api";
import type {
  ChallengeDraft,
  ChallengeDraftFieldOrigin,
  ChallengeDraftFieldRule,
  ChallengeDraftInput,
  ChallengeDraftPreview,
} from "@/lib/types";
import { cn } from "@/lib/utils";

interface ConnectionRow {
  id: number;
  label: string;
  adapter_kind: string;
  status: string;
}

type Busy = "" | "load" | "save" | "preview" | "commit" | "dispatch";

export interface ChallengeCreateWizardProps {
  draftId?: string;
  /** 从指定题单分组点击「新建题目」进入时携带，建题成功后自动归入该分组。 */
  initialCategoryId?: number;
  /** 调用方已知的草稿版本；与服务端不一致说明草稿被别处改过，会提示并要求重新预览。 */
  initialRevision?: number;
  onSaved: (taskId: string) => void;
  /** 派发成功回调带上 task_id：调用方要跳到题目详情，仅有 session_id 找不到题。 */
  onDispatched: (taskId: string, sessionId: number) => void;
  onClose: () => void;
}

function errorStatus(err: unknown): number {
  const status = (err as { status?: unknown }).status;
  return typeof status === "number" ? status : 0;
}

function errorText(err: unknown, fallback: string): string {
  return err instanceof Error && err.message ? err.message : fallback;
}

/**
 * ChallengeCreateWizard 是「统一建题」的四步向导：题目信息 → 选择智能体 →
 * 对齐预览 → 保存与指派。所有读写都走草稿 API；第 4 步拆成「保存题目」与
 * 「指派智能体」两个可见阶段，保存成功后 task_id 固定，重试只重试指派。
 */
export function ChallengeCreateWizard({
  draftId: draftIdProp,
  initialCategoryId,
  initialRevision,
  onSaved,
  onDispatched,
  onClose,
}: ChallengeCreateWizardProps) {
  const router = useRouter();
  const [state, dispatch] = React.useReducer(challengeCreateReducer, undefined, () => challengeCreateInitial());
  const [draftId, setDraftId] = React.useState(draftIdProp ?? "");
  const [busy, setBusy] = React.useState<Busy>("");
  const [error, setError] = React.useState("");
  const [notice, setNotice] = React.useState("");
  const [preview, setPreview] = React.useState<ChallengeDraftPreview | null>(null);
  const [connections, setConnections] = React.useState<ConnectionRow[] | null>(null);
  const [defaultConnectionId, setDefaultConnectionId] = React.useState<number | null>(null);
  const defaultApplied = React.useRef(false);
  const [platform, setPlatform] = React.useState({ accountId: "", ground: "" });
  const [rules, setRules] = React.useState<ChallengeDraftFieldRule[]>([]);
  // 表单里尚未解析成功的 probe 行：这类内容没进 input，必须单独拦住。
  const [invalidProbeRows, setInvalidProbeRows] = React.useState<number[]>([]);
  const [showFieldErrors, setShowFieldErrors] = React.useState(false);

  React.useEffect(() => {
    let alive = true;
    void http<{ items: ChallengeDraftFieldRule[] }>("/ctf/drafts/field-rules")
      .then((res) => {
        if (alive) setRules(res.items ?? []);
      })
      .catch(() => {
        // 规则接口不可用时仍可提交；服务端校验与预览是最终裁决。
      });
    return () => {
      alive = false;
    };
  }, []);

  const inputIssues = validateChallengeInput(state.input, invalidProbeRows);
  const fieldLabel = (field: string) => rules.find((r) => r.field === field)?.label ?? field;
  const fieldErrors: Record<string, string> = {};
  if (showFieldErrors) {
    for (const issue of inputIssues) {
      if (!fieldErrors[issue.field]) fieldErrors[issue.field] = issue.message;
    }
  }

  // 已有草稿：进页即按服务端版本恢复，未保存草稿才在点「下一步」时创建。
  React.useEffect(() => {
    if (!draftIdProp) return;
    let alive = true;
    setBusy("load");
    void (async () => {
      try {
        const draft = await api.getChallengeDraft(draftIdProp);
        if (!alive) return;
        dispatch({ type: "load", draft });
        if (initialRevision !== undefined && initialRevision !== draft.revision) {
          setNotice(`草稿版本已变（${initialRevision} → ${draft.revision}），表单为最新内容，请重新预览`);
        }
      } catch (err) {
        if (alive) setError(errorText(err, "读取草稿失败"));
      } finally {
        if (alive) setBusy("");
      }
    })();
    return () => {
      alive = false;
    };
  }, [draftIdProp, initialRevision]);

  React.useEffect(() => {
    if (state.step !== 1 || connections !== null) return;
    let alive = true;
    void (async () => {
      try {
        const [res, defaultRes] = await Promise.all([
          http<{ items: ConnectionRow[] }>("/agenthub/connections"),
          http<{ connection_id: number | null }>("/agenthub/default-connection"),
        ]);
        if (alive) {
          setConnections(res.items.filter((c) => c.status !== "disabled"));
          setDefaultConnectionId(defaultRes.connection_id);
        }
      } catch (err) {
        if (alive) {
          setConnections([]);
          setError(errorText(err, "读取智能体连接失败"));
        }
      }
    })();
    return () => {
      alive = false;
    };
  }, [state.step, connections]);

  React.useEffect(() => {
    if (state.step !== 1 || connections === null || defaultApplied.current) return;
    defaultApplied.current = true;
    if (state.connectionExplicitlySelected || state.connectionId !== null) return;
    const next = applyDefaultConnection(
      state,
      defaultConnectionId,
      connections.map((connection) => connection.id),
    );
    if (next !== state) dispatch({ type: "selectConnection", id: next.connectionId });
  }, [state, state.step, connections, defaultConnectionId]);

  const blocked = busy !== "";

  /** 落库当前表单：无草稿时创建，有草稿时带 revision 全量更新。 */
  async function persistInput(connectionChange?: { id: number | null }): Promise<ChallengeDraft> {
    if (!draftId) {
      const created = await api.createChallengeDraft(state.input);
      setDraftId(created.id);
      return created;
    }
    const body: { revision: number; input: ChallengeDraftInput; connection_id?: number | null } = {
      revision: state.revision,
      input: state.input,
    };
    // 只带 connection_id 的两种意在契约里不同：省略=保留绑定，null=解绑。
    if (connectionChange) body.connection_id = connectionChange.id;
    else if (state.connectionExplicitlySelected) body.connection_id = state.connectionId;
    return api.updateChallengeDraft(draftId, body);
  }

  /** 409 说明草稿被并发改过或已建题：拉最新草稿覆盖本地状态，由调用方决定是否继续。 */
  async function reloadAfterConflict(err: unknown): Promise<boolean> {
    if (errorStatus(err) !== 409 || !draftId) return false;
    try {
      const draft = await api.getChallengeDraft(draftId);
      dispatch({ type: "load", draft });
      setPreview(null);
      return true;
    } catch {
      // 重新读取失败就只保留原错误信息，不覆盖。
      return false;
    }
  }

  async function previewPersisted(draft: ChallengeDraft) {
    const res = await api.previewChallengeDraft(draft.id, draft.revision);
    setPreview(res);
    dispatch({ type: "previewOk", revision: res.revision });
    dispatch({ type: "step", step: 2 });
  }

  const { focusTarget, closeAssistant } = useAssistant();
  const [inlineAssistantOpen, setInlineAssistantOpen] = React.useState(false);

  function toggleInlineAssistant() {
    const next = !inlineAssistantOpen;
    setInlineAssistantOpen(next);
    if (next) {
      closeAssistant();
      focusTarget(draftId || CHALLENGE_NEW_INSTANCE_ID);
    }
  }

  async function leaveStep0() {
    const issues = validateChallengeInput(state.input, invalidProbeRows);
    if (issues.length > 0) {
      setShowFieldErrors(true);
      setError("请先修正下方标出的字段");
      return;
    }
    setShowFieldErrors(false);
    setBusy("save");
    setError("");
    setNotice("");
    try {
      const draft = await persistInput();
      dispatch({ type: "load", draft });
      dispatch({ type: "step", step: 1 });
    } catch (err) {
      if (!(await reloadAfterConflict(err))) setError(errorText(err, "保存草稿失败"));
      else setError(errorText(err, "草稿已在别处更新，已重新载入"));
    } finally {
      setBusy("");
    }
  }

  async function leaveStep1() {
    setBusy("save");
    setError("");
    setNotice("");
    try {
      const draft = await persistInput({ id: state.connectionId });
      dispatch({ type: "load", draft });
      await previewPersisted(draft);
    } catch (err) {
      if (!(await reloadAfterConflict(err))) setError(errorText(err, "保存或预览失败"));
      else setError(errorText(err, "草稿已在别处更新，已重新载入"));
    } finally {
      setBusy("");
    }
  }

  async function refreshPreview() {
    if (!draftId) return;
    setBusy("preview");
    setError("");
    try {
      const draft = await persistInput();
      dispatch({ type: "load", draft });
      await previewPersisted(draft);
    } catch (err) {
      if (!(await reloadAfterConflict(err))) setError(errorText(err, "预览失败"));
      else setError(errorText(err, "草稿已在别处更新，已重新载入"));
    } finally {
      setBusy("");
    }
  }

  async function commitDraft() {
    if (!draftId || state.taskId) return;
    if (validateChallengeInput(state.input, invalidProbeRows).length > 0) {
      setShowFieldErrors(true);
      setError("表单仍有未修正的字段，请回到题目信息修改");
      return;
    }
    setBusy("commit");
    setError("");
    try {
      const res = await api.commitChallengeDraft(draftId, state.revision);
      const taskId = String(res.task_id);
      if (initialCategoryId) {
        await api.updateTaskCategory(taskId, initialCategoryId).catch(() => {
          // 分组归属失败不阻断建题主流程
        });
      }
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      dispatch({ type: "saved", taskId });
      // 没有绑定智能体时建题就是终点，直接交给调用方跳转。
      if (state.connectionId === null) onSaved(taskId);
    } catch (err) {
      if (!(await reloadAfterConflict(err))) setError(errorText(err, "建题失败"));
      else setError(errorText(err, "草稿已在别处更新，已重新载入"));
    } finally {
      setBusy("");
    }
  }

  async function dispatchAgent() {
    const taskId = state.taskId;
    if (!taskId || state.connectionId === null) return;
    setBusy("dispatch");
    setError("");
    try {
      const res = await http<{ session_id?: number; error_code?: string }>("/agenthub/dispatch", {
        method: "POST",
        body: JSON.stringify({ connection_id: state.connectionId, task_id: Number(taskId) }),
      });
      if (res.error_code) {
        dispatch({ type: "dispatchFailed", error: res.error_code });
        return;
      }
      dispatch({ type: "dispatchOk" });
      if (typeof res.session_id === "number") onDispatched(taskId, res.session_id);
    } catch (err) {
      // 题目已经保存，这里失败只能重试指派，绝不重提建题。
      dispatch({ type: "dispatchFailed", error: errorText(err, "指派失败") });
    } finally {
      setBusy("");
    }
  }

  function applyPlatformPick(items: PlatformPick[]) {
    const pick = items[0];
    if (!pick) {
      dispatch({ type: "edit", patch: { platform_remote_key: "" } });
      return;
    }
    const origins: Record<string, ChallengeDraftFieldOrigin> = {
      ...state.input.origins,
      name: "platform",
      category: "platform",
      difficulty: "platform",
    };
    dispatch({
      type: "edit",
      patch: {
        platform_remote_key: pick.remoteKey,
        name: pick.title,
        category: pick.category ?? state.input.category,
        difficulty: pick.difficulty ?? state.input.difficulty,
        source: "platform",
        origins,
      },
    });
  }

  const blockingIssues = preview?.blocking_errors ?? [];
  const warningIssues = preview?.warnings ?? [];
  const previewReady = state.previewRevision !== null && preview !== null;
  const stepLocked = state.taskId !== null;
  const savedTaskId = state.taskId;
  const prevStep = (state.step > 0 ? state.step - 1 : 0) as CreateStep;

  const goTo = (step: CreateStep) => {
    if (!canEnterStep(state, step)) return;
    dispatch({ type: "step", step });
  };

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-1.5">
        {CREATE_STEPS.map((label, index) => {
          const done = index < state.step;
          const current = index === state.step;
          return (
            <React.Fragment key={label}>
              <span
                className={cn(
                  "inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-medium text-xs",
                  done && "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400",
                  current && "border-primary/40 bg-primary/10 text-primary dark:text-blue-300",
                  !done && !current && "border-transparent text-muted-foreground",
                )}
              >
                {done ? <Check className="size-3" /> : null}
                {index + 1}. {label}
              </span>
              {index < CREATE_STEPS.length - 1 ? <ChevronRight className="size-3 text-muted-foreground" /> : null}
            </React.Fragment>
          );
        })}
        {draftId ? <Badge variant="outline">草稿 {draftId}</Badge> : null}
      </div>

      {notice ? <p className="text-amber-600 dark:text-amber-400 text-sm">{notice}</p> : null}
      {error ? <p className="text-destructive text-sm">{error}</p> : null}

      {/* 第一步：三个来源页签。平台面板常驻不卸载，避免切换页签丢掉账号/分页/搜索。 */}
      <div className={state.step === 0 ? "flex flex-col gap-3" : "hidden"}>
        <Tabs defaultValue="manual">
          <TabsList>
            <TabsTrigger value="manual" disabled={stepLocked}>
              手动填写
            </TabsTrigger>
            <TabsTrigger value="platform" disabled={stepLocked}>
              从 CTF 平台导入
            </TabsTrigger>
          </TabsList>
          <TabsContent value="manual" className="flex flex-col gap-3">
            <div className="flex items-center justify-between gap-2">
              <p className="text-muted-foreground text-sm">手动填写：直接用下方表单，或展开建题助手粘贴题面/截图自动整理回填。</p>
              <Button
                disabled={blocked || stepLocked}
                onClick={toggleInlineAssistant}
                size="sm"
                variant={inlineAssistantOpen ? "secondary" : "outline"}
              >
                <Sparkles className="size-3.5" />
                {inlineAssistantOpen ? "收起建题助手" : "打开建题助手"}
              </Button>
            </div>
            {inlineAssistantOpen ? (
              <div className="h-[460px] overflow-hidden rounded-xl border bg-background shadow-xs">
                <AssistantPanelBody
                  title="建题助手"
                  embedded
                  onClose={() => setInlineAssistantOpen(false)}
                />
              </div>
            ) : null}
          </TabsContent>
          <TabsContent value="platform" className="flex flex-col gap-2">
            <ChallengePlatformSource
              accountId={platform.accountId}
              ground={platform.ground}
              selectedKeys={state.input.platform_remote_key ? [state.input.platform_remote_key] : []}
              onSelectionChange={(_keys, items) => applyPlatformPick(items)}
              onContextChange={setPlatform}
              disabled={blocked}
            />
            <p className="text-muted-foreground text-xs">
              单选：选中题目会回填名称 / 赛道 / 难度并记下平台题 id；题面等其余字段仍需自己补。
            </p>
          </TabsContent>
        </Tabs>
        <ChallengeFormFields
          input={state.input}
          origins={state.input.origins}
          disabled={blocked}
          rules={rules}
          errors={fieldErrors}
          onProbeValidity={setInvalidProbeRows}
          onChange={(patch) => dispatch({ type: "edit", patch })}
        />
        {showFieldErrors && inputIssues.length > 0 ? (
          <p className="text-destructive text-sm">还有 {inputIssues.length} 项待修正，见各字段下方提示。</p>
        ) : null}
      </div>

      {/* 第二步：选择智能体。 */}
      {state.step === 1 ? (
        <div className="flex flex-col gap-2 text-sm">
          <span className="font-medium">指派给哪个智能体？（保存阶段才派发，这里只记绑定）</span>
          <label className="flex cursor-pointer items-center gap-2 rounded border p-2">
            <input
              type="radio"
              name="cc-connection"
              checked={state.connectionId === null}
              disabled={blocked}
              onChange={() => dispatch({ type: "selectConnection", id: null })}
            />
            <span>不指派（保存题目后手动派发）</span>
          </label>
          {connections === null ? <Loader2 className="size-4 animate-spin text-muted-foreground" /> : null}
          {connections?.length === 0 ? (
            <p className="text-muted-foreground text-xs">没有可用连接（已禁用的不列出）；可在智能体管理页新建。</p>
          ) : null}
          {connections?.map((c) => (
            <label key={c.id} className="flex cursor-pointer items-center gap-2 rounded border p-2">
              <input
                type="radio"
                name="cc-connection"
                checked={state.connectionId === c.id}
                disabled={blocked}
                onChange={() => dispatch({ type: "selectConnection", id: c.id })}
              />
              <span className="min-w-0 truncate">{c.label}</span>
              <Badge variant="outline">{c.adapter_kind}</Badge>
            </label>
          ))}
        </div>
      ) : null}

      {/* 第三步：预览。任何编辑都会把 previewRevision 置空，必须重新预览。 */}
      {state.step === 2 ? (
        <div className="flex flex-col gap-2 text-sm">
          {!previewReady ? (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-amber-600 dark:text-amber-400">表单已修改，预览作废，需重新预览后才能继续。</span>
              <Button size="sm" disabled={blocked} onClick={() => void refreshPreview()}>
                {busy === "preview" ? <Loader2 className="size-4 animate-spin" /> : null} 重新预览
              </Button>
            </div>
          ) : null}
          {previewReady && preview ? (
            <>
              {blockingIssues.length > 0 ? (
                <Alert variant="destructive">
                  <AlertTitle>阻塞项 {blockingIssues.length} 条</AlertTitle>
                  <AlertDescription>
                    <ul className="list-disc pl-4">
                      {blockingIssues.map((issue) => (
                        <li key={`${issue.field}-${issue.code}`}>
                          {fieldLabel(issue.field)}：{issue.message}
                        </li>
                      ))}
                    </ul>
                    <Button size="sm" variant="outline" disabled={blocked} onClick={() => goTo(0)}>
                      回到题目信息修改
                    </Button>
                  </AlertDescription>
                </Alert>
              ) : (
                <p className="text-emerald-600 dark:text-emerald-400">无阻塞项，可以保存建题。</p>
              )}
              {warningIssues.length > 0 ? (
                <div className="rounded border border-amber-500/40 bg-amber-500/10 p-2 text-amber-700 dark:text-amber-300 text-xs">
                  {warningIssues.map((issue) => (
                    <p key={`${issue.field}-${issue.code}`}>
                      {issue.field}：{issue.message}
                    </p>
                  ))}
                </div>
              ) : null}
              <div className="grid gap-1 text-xs">
                <span>
                  执行目标：{preview.target.host || "—"} · 回环 {preview.target.loopback ? "是" : "否"} · 需授权{" "}
                  {preview.target.needs_authorization ? "是" : "否"}
                </span>
                <span>
                  智能体连接：
                  {preview.connection
                    ? `${preview.connection.label}（${preview.connection.adapter_kind}）${preview.connection.available ? " 可用" : " 不可用"}`
                    : "未绑定（不指派）"}
                </span>
                <span className="text-muted-foreground">
                  字段来源：
                  {Object.entries(preview.origins).length === 0
                    ? "无标注"
                    : Object.entries(preview.origins)
                        .map(([field, origin]) => `${field}=${origin}`)
                        .join("、")}
                </span>
              </div>
            </>
          ) : null}
        </div>
      ) : null}

      {/* 第四步：保存与指派。进这一步的唯一入口是 saved（taskId 已固定），
          所以指派失败时只会重试指派，不会再走一遍建题。 */}
      {state.step === 3 ? (
        <div className="flex flex-col gap-2 text-sm">
          <p className="text-emerald-600 dark:text-emerald-400">已保存题目 #{savedTaskId}</p>
          {state.dispatchError ? (
            <p className="text-destructive">
              题目已保存 #{savedTaskId}，仅重试指派：{state.dispatchError}
            </p>
          ) : null}
          {state.connectionId === null ? (
            <p className="text-muted-foreground">未绑定智能体；可在题目详情页再派发。</p>
          ) : null}
          {state.connectionId !== null ? (
            <Button disabled={blocked} onClick={() => void dispatchAgent()}>
              {busy === "dispatch" ? <Loader2 className="size-4 animate-spin" /> : null}
              {state.dispatchError ? "重试指派" : "指派智能体"}
            </Button>
          ) : null}
          {state.connectionId !== null ? (
            <Button
              variant="ghost"
              size="sm"
              disabled={blocked}
              onClick={() => {
                if (savedTaskId) onSaved(savedTaskId);
              }}
            >
              稍后指派（关闭）
            </Button>
          ) : null}
        </div>
      ) : null}

      <div className="flex flex-wrap items-center gap-2">
        <Button variant="outline" disabled={blocked} onClick={onClose}>
          关闭
        </Button>
        {state.step > 0 && !stepLocked ? (
          <Button variant="outline" disabled={blocked || !canEnterStep(state, prevStep)} onClick={() => goTo(prevStep)}>
            <ChevronLeft /> 上一步
          </Button>
        ) : null}
        {state.step === 0 ? (
          <Button disabled={blocked} onClick={() => void leaveStep0()}>
            {busy === "save" ? <Loader2 className="size-4 animate-spin" /> : null} 下一步 <ChevronRight />
          </Button>
        ) : null}
        {state.step === 1 ? (
          <Button disabled={blocked} onClick={() => void leaveStep1()}>
            {busy === "save" ? <Loader2 className="size-4 animate-spin" /> : null} 下一步 <ChevronRight />
          </Button>
        ) : null}
        {state.step === 2 ? (
          // 保存与指派在状态机里是两步：建题（commit）先固定 taskId，指派随后单独进行。
          <Button disabled={blocked || !previewReady || blockingIssues.length > 0} onClick={() => void commitDraft()}>
            {busy === "commit" ? <Loader2 className="size-4 animate-spin" /> : null} 保存题目
          </Button>
        ) : null}
      </div>
    </div>
  );
}
