"use client";

import * as React from "react";

import {
  Check,
  ChevronLeft,
  ChevronRight,
  Cpu,
  GitBranch,
  Loader2,
  Paperclip,
  Play,
  Plug,
  Save,
  ShieldAlert,
  Sparkles,
  Trash2,
  Zap,
} from "lucide-react";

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
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api, http } from "@/lib/api";
import type {
  ChallengeDraft,
  ChallengeDraftFieldOrigin,
  ChallengeDraftFieldRule,
  ChallengeDraftInput,
  ChallengeDraftPreview,
  LLMProfile,
} from "@/lib/types";
import { cn } from "@/lib/utils";

interface ConnectionRow {
  id: number;
  label: string;
  adapter_kind: string;
  status: string;
}

interface StrategyItem {
  id: string;
  name: string;
  description: string;
  allowed_tools: string[];
}

export type LaunchMode = "builtin" | "race" | "external" | "save_only";

export interface LaunchTarget {
  sub: "overview" | "runs" | "race";
  sessionId?: number;
}

type Busy = "" | "load" | "save" | "preview" | "commit" | "launch";

export interface ChallengeCreateWizardProps {
  draftId?: string;
  /** 从指定题单分组点击「新建题目」进入时携带，建题成功后自动归入该分组。 */
  initialCategoryId?: number;
  /** 调用方已知的草稿版本；与服务端不一致说明草稿被别处改过，会提示并要求重新预览。 */
  initialRevision?: number;
  onSaved: (taskId: string) => void;
  /** 派发/启动成功回调：带上 taskId 与精准目标子页签（overview / runs / race）。 */
  onDispatched: (taskId: string, sessionId: number) => void;
  onLaunched?: (taskId: string, target: LaunchTarget) => void;
  onClose: () => void;
}

function errorStatus(err: unknown): number {
  const status = (err as { status?: unknown }).status;
  return typeof status === "number" ? status : 0;
}

function errorText(err: unknown, fallback: string): string {
  return err instanceof Error && err.message ? err.message : fallback;
}

function recommendedStrategiesForCategory(category: string): string[] {
  switch (category.toLowerCase()) {
    case "web":
      return ["web", "recon"];
    case "pwn":
    case "rev":
      return ["pwn_rev", "recon"];
    case "crypto":
      return ["crypto", "misc_forensics"];
    case "misc":
    case "forensics":
      return ["misc_forensics", "recon"];
    default:
      return ["recon", "web"];
  }
}

function formatFileSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

/**
 * ChallengeCreateWizard 是与现有解题引擎完全对齐的三步向导：
 * 1. 题目信息（手动 / 建题助手 / 平台导入 + 附件挂载）
 * 2. 解题配置（内置主 Agent / 多策略赛马 / 外接 CLI / 仅保存 + 模型 Profile）
 * 3. 确认并启动（靶机范围预览 + ScopeGuard 授权确认 + 保存与一键启动）
 */
export function ChallengeCreateWizard({
  draftId: draftIdProp,
  initialCategoryId,
  initialRevision,
  onSaved,
  onDispatched,
  onLaunched,
  onClose,
}: ChallengeCreateWizardProps) {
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
  const [invalidProbeRows, setInvalidProbeRows] = React.useState<number[]>([]);
  const [showFieldErrors, setShowFieldErrors] = React.useState(false);

  // 附件队列（建题 commit 后自动上传到该任务）
  const [pendingFiles, setPendingFiles] = React.useState<File[]>([]);
  const fileInputRef = React.useRef<HTMLInputElement | null>(null);

  // 第 2 步：统一解题通道配置
  const [launchMode, setLaunchMode] = React.useState<LaunchMode>("builtin");
  const [llmProfiles, setLlmProfiles] = React.useState<LLMProfile[]>([]);
  const [selectedProfileId, setSelectedProfileId] = React.useState<string>("default");
  const [strategies, setStrategies] = React.useState<StrategyItem[]>([]);
  const [maxBranches, setMaxBranches] = React.useState(3);
  const [raceStrategies, setRaceStrategies] = React.useState<string[]>(["web", "recon"]);
  const [raceConnIds, setRaceConnIds] = React.useState<number[]>([]);
  const [raceStrategiesTouched, setRaceStrategiesTouched] = React.useState(false);
  const [maxTokens, setMaxTokens] = React.useState("1000000");
  const [maxToolCalls, setMaxToolCalls] = React.useState("60");
  const [maxWallMin, setMaxWallMin] = React.useState("15");
  const [maxStalls, setMaxStalls] = React.useState("8");
  const [enableReflection, setEnableReflection] = React.useState(true);
  const [enableTreeSearch, setEnableTreeSearch] = React.useState(true);

  // 第 3 步：远程靶机授权确认（ScopeGuard）
  const [targetAuthorized, setTargetAuthorized] = React.useState(false);

  // 当题目赛道变化且用户未手动改过赛马策略时，自动同步推荐策略
  React.useEffect(() => {
    if (!raceStrategiesTouched) {
      setRaceStrategies(recommendedStrategiesForCategory(state.input.category));
    }
  }, [state.input.category, raceStrategiesTouched]);

  React.useEffect(() => {
    let alive = true;
    void http<{ items: ChallengeDraftFieldRule[] }>("/ctf/drafts/field-rules")
      .then((res) => {
        if (alive) setRules(res.items ?? []);
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, []);

  // 进入第 2 步时加载 LLM 模型列表、多策略清单与外接 CLI 连接
  React.useEffect(() => {
    if (state.step !== 1) return;
    let alive = true;
    if (llmProfiles.length === 0) {
      void api
        .llmProfiles()
        .then((list) => {
          if (alive) setLlmProfiles(list);
        })
        .catch(() => {});
    }
    if (strategies.length === 0) {
      void api
        .engineStrategies()
        .then((res) => {
          if (!alive) return;
          setStrategies(res.strategies ?? []);
          if (res.max_branches) setMaxBranches(res.max_branches);
        })
        .catch(() => {});
    }
    if (connections === null) {
      void (async () => {
        try {
          const [res, defaultRes] = await Promise.all([
            http<{ items: ConnectionRow[] }>("/agenthub/connections"),
            http<{ connection_id: number | null }>("/agenthub/default-connection"),
          ]);
          if (alive) {
            setConnections((res.items ?? []).filter((c) => c.status !== "disabled"));
            setDefaultConnectionId(defaultRes.connection_id);
          }
        } catch {
          if (alive) setConnections([]);
        }
      })();
    }
    return () => {
      alive = false;
    };
  }, [state.step, connections, llmProfiles.length, strategies.length]);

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

  const inputIssues = validateChallengeInput(state.input, invalidProbeRows);
  const fieldLabel = (field: string) => rules.find((r) => r.field === field)?.label ?? field;
  const fieldErrors: Record<string, string> = {};
  if (showFieldErrors) {
    for (const issue of inputIssues) {
      if (!fieldErrors[issue.field]) fieldErrors[issue.field] = issue.message;
    }
  }

  // 已有草稿：进页即按服务端版本恢复
  React.useEffect(() => {
    if (!draftIdProp) return;
    let alive = true;
    setBusy("load");
    void (async () => {
      try {
        const draft = await api.getChallengeDraft(draftIdProp);
        if (!alive) return;
        dispatch({ type: "load", draft });
        if (draft.connection_id !== null) {
          setLaunchMode("external");
        }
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

  const blocked = busy !== "";
  const totalRaceBranches = raceStrategies.length + raceConnIds.length;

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
    if (connectionChange) body.connection_id = connectionChange.id;
    else if (state.connectionExplicitlySelected) body.connection_id = state.connectionId;
    return api.updateChallengeDraft(draftId, body);
  }

  async function reloadAfterConflict(err: unknown): Promise<boolean> {
    if (errorStatus(err) !== 409 || !draftId) return false;
    try {
      const draft = await api.getChallengeDraft(draftId);
      dispatch({ type: "load", draft });
      setPreview(null);
      return true;
    } catch {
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

  function handleFilePick(files: FileList | null) {
    if (!files || files.length === 0) return;
    setPendingFiles((prev) => {
      const existing = new Set(prev.map((f) => `${f.name}:${f.size}`));
      const next = [...prev];
      for (const file of Array.from(files)) {
        const key = `${file.name}:${file.size}`;
        if (!existing.has(key)) {
          next.push(file);
          existing.add(key);
        }
      }
      return next;
    });
  }

  function removePendingFile(index: number) {
    setPendingFiles((prev) => prev.filter((_, i) => i !== index));
  }

  function toggleRaceStrategy(id: string) {
    setRaceStrategiesTouched(true);
    setRaceStrategies((prev) => {
      if (prev.includes(id)) return prev.filter((x) => x !== id);
      if (prev.length + raceConnIds.length >= maxBranches) return prev;
      return [...prev, id];
    });
  }

  function toggleRaceConn(id: number) {
    setRaceConnIds((prev) => {
      if (prev.includes(id)) return prev.filter((x) => x !== id);
      if (raceStrategies.length + prev.length >= maxBranches) return prev;
      return [...prev, id];
    });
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
    if (launchMode === "external" && state.connectionId === null) {
      setError("请选择一个外接 CLI 连接，或切换为内置主 Agent / 多策略赛马");
      return;
    }
    if (launchMode === "race" && totalRaceBranches === 0) {
      setError("多策略赛马至少需要勾选 1 路策略或外接 CLI");
      return;
    }
    setBusy("save");
    setError("");
    setNotice("");
    try {
      const connId = launchMode === "external" ? state.connectionId : null;
      const draft = await persistInput({ id: connId });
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
      const connId = launchMode === "external" ? state.connectionId : null;
      const draft = await persistInput({ id: connId });
      dispatch({ type: "load", draft });
      await previewPersisted(draft);
    } catch (err) {
      if (!(await reloadAfterConflict(err))) setError(errorText(err, "预览失败"));
      else setError(errorText(err, "草稿已在别处更新，已重新载入"));
    } finally {
      setBusy("");
    }
  }

  function finishNavigate(taskId: string, target: LaunchTarget) {
    if (onLaunched) {
      onLaunched(taskId, target);
      return;
    }
    if (target.sessionId && target.sessionId > 0) {
      onDispatched(taskId, target.sessionId);
      return;
    }
    onSaved(taskId);
  }

  async function runPostCommitSetup(taskId: string) {
    if (initialCategoryId) {
      await api.updateTaskCategory(taskId, initialCategoryId).catch(() => {});
    }
    if (selectedProfileId !== "default") {
      const pid = Number(selectedProfileId);
      if (Number.isFinite(pid) && pid > 0) {
        await api.updateTaskLLMProfiles(taskId, [pid], pid).catch(() => {});
      }
    }
    if (pendingFiles.length > 0) {
      for (const file of pendingFiles) {
        await api.uploadChallengeFile(taskId, file, "material").catch(() => {});
      }
    }
    window.dispatchEvent(new Event("ctftutor:tasks-changed"));
  }

  async function launchSavedTask(taskId: string) {
    const needsAuth = Boolean(preview?.target.needs_authorization);
    if (needsAuth && !targetAuthorized) {
      dispatch({ type: "dispatchFailed", error: "请先勾选确认远程目标授权后再启动" });
      return;
    }

    setBusy("launch");
    setError("");
    try {
      if (launchMode === "save_only") {
        dispatch({ type: "dispatchOk" });
        finishNavigate(taskId, { sub: "overview" });
        return;
      }

      if (launchMode === "builtin") {
        await api.startTask(taskId, {
          start_engine: state.input.mode !== "coach",
          target_authorized: targetAuthorized,
          seed_first_intent: state.input.mode !== "coach",
        });
        dispatch({ type: "dispatchOk" });
        finishNavigate(taskId, { sub: "runs" });
        return;
      }

      if (launchMode === "race") {
        await api.startEngineRace(taskId, {
          strategies: raceStrategies,
          connection_ids: state.input.benchmark?.enabled ? [] : raceConnIds,
          target_authorized: targetAuthorized,
          max_tokens: Number(maxTokens) || 1000000,
          max_tool_calls: Number(maxToolCalls) || 60,
          max_wall_seconds: (Number(maxWallMin) || 15) * 60,
          max_consecutive_stalls: Number(maxStalls) || 8,
          enable_reflection: enableReflection,
          enable_tree_search: enableTreeSearch,
        });
        dispatch({ type: "dispatchOk" });
        finishNavigate(taskId, { sub: "race" });
        return;
      }

      if (launchMode === "external" && state.connectionId !== null) {
        if (needsAuth && targetAuthorized) {
          await api.startTask(taskId, {
            start_engine: false,
            target_authorized: true,
            seed_first_intent: false,
          }).catch(() => {});
        }
        const res = await http<{ session_id?: number; error_code?: string }>("/agenthub/dispatch", {
          method: "POST",
          body: JSON.stringify({ connection_id: state.connectionId, task_id: Number(taskId) }),
        });
        if (res.error_code) {
          dispatch({ type: "dispatchFailed", error: res.error_code });
          return;
        }
        dispatch({ type: "dispatchOk" });
        finishNavigate(taskId, { sub: "runs", sessionId: res.session_id });
      }
    } catch (err) {
      dispatch({ type: "dispatchFailed", error: errorText(err, "启动解题失败") });
    } finally {
      setBusy("");
    }
  }

  async function commitAndMaybeLaunch(shouldLaunch: boolean) {
    if (!draftId) return;
    if (state.taskId) {
      if (shouldLaunch) await launchSavedTask(state.taskId);
      else finishNavigate(state.taskId, { sub: "overview" });
      return;
    }
    if (validateChallengeInput(state.input, invalidProbeRows).length > 0) {
      setShowFieldErrors(true);
      setError("表单仍有未修正的字段，请回到题目信息修改");
      return;
    }
    if (shouldLaunch && preview?.target.needs_authorization && !targetAuthorized) {
      setError("该题包含远程目标，请先勾选下方授权确认后再启动解题（或点击「仅保存题目」）");
      return;
    }

    setBusy("commit");
    setError("");
    let createdTaskId = "";
    try {
      const res = await api.commitChallengeDraft(draftId, state.revision);
      createdTaskId = String(res.task_id);
      await runPostCommitSetup(createdTaskId);
      dispatch({ type: "saved", taskId: createdTaskId });
    } catch (err) {
      if (!(await reloadAfterConflict(err))) setError(errorText(err, "建题失败"));
      else setError(errorText(err, "草稿已在别处更新，已重新载入"));
      setBusy("");
      return;
    }
    setBusy("");

    if (!shouldLaunch || launchMode === "save_only") {
      finishNavigate(createdTaskId, { sub: "overview" });
      return;
    }
    await launchSavedTask(createdTaskId);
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

  const selectedProfile = llmProfiles.find((p) => String(p.id) === selectedProfileId);
  const selectedConn = connections?.find((c) => c.id === state.connectionId);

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

      {/* 第 1 步：题目信息 + 建题助手 + 附件挂载 */}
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

        {/* 可选题目附件（建题时自动上传到该任务） */}
        <div className="flex flex-col gap-2 rounded-lg border bg-muted/15 p-3">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 text-sm font-medium">
              <Paperclip className="size-4 text-muted-foreground" />
              <span>题目附件（可选）</span>
              {pendingFiles.length > 0 ? <Badge variant="secondary">{pendingFiles.length} 个</Badge> : null}
            </div>
            <div>
              <input
                ref={fileInputRef}
                type="file"
                multiple
                className="hidden"
                onChange={(e) => {
                  handleFilePick(e.target.files);
                  e.target.value = "";
                }}
              />
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={blocked || stepLocked}
                onClick={() => fileInputRef.current?.click()}
              >
                选择附件
              </Button>
            </div>
          </div>
          {pendingFiles.length === 0 ? (
            <p className="text-muted-foreground text-xs">
              可在此先挂载题目压缩包、二进制或源码文件，保存建题后将自动上传至题目工作目录。
            </p>
          ) : (
            <div className="flex flex-col gap-1.5">
              {pendingFiles.map((file, idx) => (
                <div
                  key={`${file.name}-${file.size}-${idx}`}
                  className="flex items-center justify-between gap-2 rounded border bg-background px-2.5 py-1.5 text-xs"
                >
                  <span className="truncate font-mono">{file.name}</span>
                  <div className="flex shrink-0 items-center gap-2">
                    <span className="text-muted-foreground">{formatFileSize(file.size)}</span>
                    <Button
                      type="button"
                      size="icon-sm"
                      variant="ghost"
                      disabled={blocked || stepLocked}
                      onClick={() => removePendingFile(idx)}
                    >
                      <Trash2 className="size-3.5 text-muted-foreground" />
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>

        {showFieldErrors && inputIssues.length > 0 ? (
          <p className="text-destructive text-sm">还有 {inputIssues.length} 项待修正，见各字段下方提示。</p>
        ) : null}
      </div>

      {/* 第 2 步：解题配置（与详情页 3 条通道 + 统一工作引擎完全对齐） */}
      {state.step === 1 ? (
        <div className="flex flex-col gap-4 text-sm">
          {state.input.benchmark?.enabled ? (
            <div className="rounded-md border border-primary/30 bg-primary/5 px-3 py-2 text-xs">
              <strong>Agent 无人评测模式：</strong>仅开放 <strong>内置主 Agent</strong> 与 <strong>多策略赛马（内置策略）</strong>，不支持外接 CLI。
            </div>
          ) : null}
          <div className="grid gap-2 sm:grid-cols-2">
            {(
              [
                {
                  id: "builtin",
                  title: "内置主 Agent",
                  desc: "使用平台内置 LLM 引擎与完整工具链推进解题（支持模型切换与教学模式）",
                  icon: Cpu,
                },
                {
                  id: "race",
                  title: "多策略赛马（统一引擎）",
                  desc: "同时运行 1–3 路异构策略，带预算早停、CRAKEN 自反思与 Tree-Search 回溯",
                  icon: Zap,
                },
                {
                  id: "external",
                  title: "外接 CLI 单路",
                  desc: "直接派发到已接入的外部智能体（Claude Code / Codex / pi-cli 等）",
                  icon: Plug,
                },
                {
                  id: "save_only",
                  title: "仅保存暂不启动",
                  desc: "先建立题目卡片与附件，进入任务总览后再手动选择通道启动",
                  icon: Save,
                },
              ] as const
            )
              .filter((opt) => !(state.input.benchmark?.enabled && opt.id === "external"))
              .map((opt) => {
              const Icon = opt.icon;
              const active = launchMode === opt.id;
              return (
                <button
                  key={opt.id}
                  type="button"
                  disabled={blocked}
                  onClick={() => {
                    setLaunchMode(opt.id);
                    setError("");
                  }}
                  className={cn(
                    "flex flex-col items-start gap-1 rounded-lg border p-3 text-left transition-colors",
                    active
                      ? "border-primary bg-primary/5 ring-1 ring-primary/30"
                      : "hover:bg-muted/40",
                  )}
                >
                  <div className="flex items-center gap-2 font-medium">
                    <Icon className={cn("size-4", active ? "text-primary" : "text-muted-foreground")} />
                    <span>{opt.title}</span>
                  </div>
                  <p className="text-muted-foreground text-xs">{opt.desc}</p>
                </button>
              );
            })}
          </div>

          {/* 内置主 Agent / 多策略赛马共享的模型 Profile 选择 */}
          {launchMode === "builtin" || launchMode === "race" ? (
            <div className="grid gap-3 rounded-lg border bg-muted/15 p-3 sm:grid-cols-2">
              <div className="grid gap-1.5">
                <Label className="text-xs">任务专属 LLM 模型配置</Label>
                <Select value={selectedProfileId} onValueChange={setSelectedProfileId} disabled={blocked}>
                  <SelectTrigger className="h-8 text-xs">
                    <SelectValue placeholder="跟随全局激活模型" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="default">跟随全局激活模型</SelectItem>
                    {llmProfiles.map((p) => (
                      <SelectItem key={p.id} value={String(p.id)}>
                        {p.name} ({p.model})
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="grid gap-1.5">
                <Label className="text-xs">运行模式</Label>
                <Select
                  value={state.input.mode}
                  onValueChange={(v) =>
                    dispatch({ type: "edit", patch: { mode: v as ChallengeDraftInput["mode"] } })
                  }
                  disabled={blocked || launchMode === "race"}
                >
                  <SelectTrigger className="h-8 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="solve">solve · 自主解题</SelectItem>
                    <SelectItem value="coach">coach · 教学引导（不自动提交）</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
          ) : null}

          {/* 多策略赛马配置面板 */}
          {launchMode === "race" ? (
            <div className="flex flex-col gap-3 rounded-lg border bg-muted/15 p-3">
              <div className="flex flex-col gap-1.5">
                <div className="flex items-center justify-between text-xs">
                  <span className="font-medium">勾选参赛策略（已选 {totalRaceBranches}/{maxBranches} 路）</span>
                  <span className="text-muted-foreground">已按赛道「{state.input.category}」自动推荐</span>
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {strategies.map((s) => {
                    const active = raceStrategies.includes(s.id);
                    const disabled = !active && totalRaceBranches >= maxBranches;
                    return (
                      <Button
                        key={s.id}
                        type="button"
                        size="sm"
                        variant={active ? "default" : "outline"}
                        disabled={blocked || disabled}
                        onClick={() => toggleRaceStrategy(s.id)}
                        className="h-7 px-2.5 text-xs"
                        title={s.description}
                      >
                        {s.name}
                      </Button>
                    );
                  })}
                </div>
              </div>

              {!state.input.benchmark?.enabled && connections && connections.length > 0 ? (
                <div className="flex flex-col gap-1.5">
                  <span className="text-muted-foreground text-xs">可选混跑外接 CLI（计入 {maxBranches} 路总上限）</span>
                  <div className="flex flex-wrap gap-1.5">
                    {connections.map((c) => {
                      const active = raceConnIds.includes(c.id);
                      const disabled = !active && totalRaceBranches >= maxBranches;
                      return (
                        <Button
                          key={c.id}
                          type="button"
                          size="sm"
                          variant={active ? "default" : "outline"}
                          disabled={blocked || disabled}
                          onClick={() => toggleRaceConn(c.id)}
                          className="h-7 px-2.5 text-xs"
                        >
                          {c.label} ({c.adapter_kind})
                        </Button>
                      );
                    })}
                  </div>
                </div>
              ) : null}

              <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                <div className="grid gap-1">
                  <Label className="text-[11px] text-muted-foreground">Token 上限</Label>
                  <Input className="h-7 font-mono text-xs" value={maxTokens} onChange={(e) => setMaxTokens(e.target.value)} />
                </div>
                <div className="grid gap-1">
                  <Label className="text-[11px] text-muted-foreground">工具上限</Label>
                  <Input className="h-7 font-mono text-xs" value={maxToolCalls} onChange={(e) => setMaxToolCalls(e.target.value)} />
                </div>
                <div className="grid gap-1">
                  <Label className="text-[11px] text-muted-foreground">时长（分）</Label>
                  <Input className="h-7 font-mono text-xs" value={maxWallMin} onChange={(e) => setMaxWallMin(e.target.value)} />
                </div>
                <div className="grid gap-1">
                  <Label className="text-[11px] text-muted-foreground">无进展早停</Label>
                  <Input className="h-7 font-mono text-xs" value={maxStalls} onChange={(e) => setMaxStalls(e.target.value)} />
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  size="sm"
                  variant={enableReflection ? "default" : "outline"}
                  onClick={() => setEnableReflection((v) => !v)}
                  className="h-7 gap-1.5 px-2.5 text-xs"
                >
                  <Sparkles className="size-3.5" /> CRAKEN 自反思检索：{enableReflection ? "开启" : "关闭"}
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant={enableTreeSearch ? "default" : "outline"}
                  onClick={() => setEnableTreeSearch((v) => !v)}
                  className="h-7 gap-1.5 px-2.5 text-xs"
                >
                  <GitBranch className="size-3.5" /> Tree-Search 快照回溯：{enableTreeSearch ? "开启" : "关闭"}
                </Button>
              </div>
            </div>
          ) : null}

          {/* 外接 CLI 单路选择 */}
          {launchMode === "external" ? (
            <div className="flex flex-col gap-2 rounded-lg border bg-muted/15 p-3">
              <span className="font-medium text-xs">选择外接 CLI 连接</span>
              {connections === null ? <Loader2 className="size-4 animate-spin text-muted-foreground" /> : null}
              {connections?.length === 0 ? (
                <p className="text-muted-foreground text-xs">暂无可用连接；可先在「系统设置 → 全部设置」中接入外部 CLI。</p>
              ) : null}
              {connections?.map((c) => (
                <label key={c.id} className="flex cursor-pointer items-center gap-2 rounded border bg-background p-2">
                  <input
                    type="radio"
                    name="cc-connection"
                    checked={state.connectionId === c.id}
                    disabled={blocked}
                    onChange={() => dispatch({ type: "selectConnection", id: c.id })}
                  />
                  <span className="min-w-0 truncate text-xs">{c.label}</span>
                  <Badge variant="outline" className="text-[10px]">{c.adapter_kind}</Badge>
                </label>
              ))}
            </div>
          ) : null}
        </div>
      ) : null}

      {/* 第 3 步：确认并启动（合并对齐预览 + 授权确认 + 保存/启动） */}
      {state.step === 2 ? (
        <div className="flex flex-col gap-3 text-sm">
          {savedTaskId ? (
            <Alert>
              <AlertTitle>已保存题目 #{savedTaskId}</AlertTitle>
              <AlertDescription className="flex flex-col gap-2">
                {state.dispatchError ? (
                  <p className="text-destructive">启动失败（题目已保存，无需重建）：{state.dispatchError}</p>
                ) : (
                  <p>题目已保存，可直接重试启动或进入题目总览。</p>
                )}
                <div className="flex flex-wrap gap-2">
                  {launchMode !== "save_only" ? (
                    <Button size="sm" disabled={blocked} onClick={() => void launchSavedTask(savedTaskId)}>
                      {busy === "launch" ? <Loader2 className="size-3.5 animate-spin" /> : <Play className="size-3.5" />}
                      重试启动
                    </Button>
                  ) : null}
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={blocked}
                    onClick={() => finishNavigate(savedTaskId, { sub: "overview" })}
                  >
                    进入题目总览
                  </Button>
                </div>
              </AlertDescription>
            </Alert>
          ) : null}

          {!savedTaskId && !previewReady ? (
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
                    <Button size="sm" variant="outline" disabled={blocked} onClick={() => goTo(0)} className="mt-2">
                      回到题目信息修改
                    </Button>
                  </AlertDescription>
                </Alert>
              ) : (
                <p className="text-emerald-600 dark:text-emerald-400 text-xs font-medium">
                  校验通过，无阻塞项，可以直接保存或一键启动解题。
                </p>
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

              <div className="grid gap-1.5 rounded-lg border bg-muted/15 p-3 text-xs">
                <div>
                  <span className="text-muted-foreground">题目：</span>
                  <span className="font-medium">{state.input.name}</span>
                  <Badge variant="outline" className="ml-2 text-[10px]">{state.input.category}</Badge>
                  <Badge variant="outline" className="ml-1 text-[10px]">{state.input.mode}</Badge>
                </div>
                <div>
                  <span className="text-muted-foreground">执行目标：</span>
                  <span className="font-mono">{preview.target.host || "无远程靶机（纯本地/附件）"}</span>
                  <span className="ml-2 text-muted-foreground">
                    · 回环 {preview.target.loopback ? "是" : "否"} · 需授权 {preview.target.needs_authorization ? "是" : "否"}
                  </span>
                </div>
                <div>
                  <span className="text-muted-foreground">执行通道：</span>
                  {launchMode === "builtin"
                    ? `内置主 Agent（模型：${selectedProfile ? `${selectedProfile.name} / ${selectedProfile.model}` : "全局默认"}）`
                    : launchMode === "race"
                      ? `多策略赛马（${raceStrategies.join(" + ")}${raceConnIds.length > 0 ? ` + ${raceConnIds.length} 路外接 CLI` : ""} · 反思 ${enableReflection ? "开" : "关"} · 回溯 ${enableTreeSearch ? "开" : "关"}）`
                      : launchMode === "external"
                        ? `外接 CLI：${selectedConn ? `${selectedConn.label} (${selectedConn.adapter_kind})` : "未选择"}`
                        : "仅保存暂不启动"}
                </div>
                {pendingFiles.length > 0 ? (
                  <div>
                    <span className="text-muted-foreground">待上传附件：</span>
                    <span>{pendingFiles.map((f) => f.name).join("、")}</span>
                  </div>
                ) : null}
              </div>

              {preview.target.needs_authorization ? (
                <label className="flex cursor-pointer items-start gap-2.5 rounded-lg border border-amber-500/40 bg-amber-500/5 p-3 text-xs">
                  <Checkbox
                    checked={targetAuthorized}
                    onCheckedChange={(v) => setTargetAuthorized(v === true)}
                    disabled={blocked}
                    className="mt-0.5"
                  />
                  <div className="flex flex-col gap-0.5">
                    <span className="flex items-center gap-1 font-medium text-amber-700 dark:text-amber-300">
                      <ShieldAlert className="size-3.5" /> 远程靶机 ScopeGuard 授权确认
                    </span>
                    <span className="text-muted-foreground">
                      我确认已获得目标 <span className="font-mono text-foreground">{preview.target.host}</span> 的合法 CTF 测试授权，允许写入任务白名单并启动出站探针。
                    </span>
                  </div>
                </label>
              ) : null}
            </>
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
            {busy === "save" ? <Loader2 className="size-4 animate-spin" /> : null} 下一步：解题配置 <ChevronRight />
          </Button>
        ) : null}
        {state.step === 1 ? (
          <Button disabled={blocked} onClick={() => void leaveStep1()}>
            {busy === "save" ? <Loader2 className="size-4 animate-spin" /> : null} 下一步：确认预览 <ChevronRight />
          </Button>
        ) : null}
        {state.step === 2 && !savedTaskId ? (
          <>
            {launchMode !== "save_only" ? (
              <Button
                disabled={
                  blocked ||
                  !previewReady ||
                  blockingIssues.length > 0 ||
                  (Boolean(preview?.target.needs_authorization) && !targetAuthorized)
                }
                onClick={() => void commitAndMaybeLaunch(true)}
              >
                {busy === "commit" || busy === "launch" ? (
                  <Loader2 className="size-4 animate-spin" />
                ) : (
                  <Play className="size-4" />
                )}
                保存并启动
              </Button>
            ) : null}
            <Button
              variant={launchMode === "save_only" ? "default" : "outline"}
              disabled={blocked || !previewReady || blockingIssues.length > 0}
              onClick={() => void commitAndMaybeLaunch(false)}
            >
              {busy === "commit" ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}
              仅保存题目
            </Button>
          </>
        ) : null}
      </div>
    </div>
  );
}
