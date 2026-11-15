"use client";

import * as React from "react";

import { Loader2, Rocket } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { CtfChallengeCard } from "@/lib/types";

type TaskMode = "solve" | "coach";
type HintMode = NonNullable<CtfChallengeCard["hint_mode"]>;
type VerifyMode = NonNullable<CtfChallengeCard["verify_mode"]>;

const CATEGORIES = ["web", "pwn", "rev", "crypto", "forensics", "misc"];
const DIFFICULTIES = ["easy", "medium", "hard"];
const HINT_MODES: { value: HintMode; label: string }[] = [
  { value: "teaching", label: "教学（逐步讲解）" },
  { value: "hints-only", label: "仅提示（不主动讲课）" },
  { value: "competition", label: "比赛（尽量少提示）" },
];

/** 新建题目并可选立即派发。远程靶机必须显式勾选授权。 */
export function NewChallengeDialog({ onCreated }: { onCreated: () => void }) {
  const [open, setOpen] = React.useState(false);
  const [busy, setBusy] = React.useState<"" | "save" | "dispatch">("");
  const [error, setError] = React.useState("");

  const [name, setName] = React.useState("");
  const [category, setCategory] = React.useState("web");
  const [difficulty, setDifficulty] = React.useState("easy");
  const [description, setDescription] = React.useState("");
  const [goal, setGoal] = React.useState("拿到 flag");
  const [connection, setConnection] = React.useState("");
  const [mode, setMode] = React.useState<TaskMode>("solve");
  const [hintMode, setHintMode] = React.useState<HintMode>("teaching");
  const [verifyMode, setVerifyMode] = React.useState<VerifyMode>("manual");
  const [hintBudget, setHintBudget] = React.useState(5);
  const [flag, setFlag] = React.useState("");
  const [file, setFile] = React.useState<File | null>(null);
  const [authorized, setAuthorized] = React.useState(false);
  const [startEngine, setStartEngine] = React.useState(false);
  const [createdId, setCreatedId] = React.useState("");

  const reset = () => {
    setName("");
    setDescription("");
    setConnection("");
    setFlag("");
    setFile(null);
    setAuthorized(false);
    setStartEngine(false);
    setError("");
    setCreatedId("");
    setVerifyMode("manual");
  };

  // 关闭弹窗时清掉「一次性授权」与明文 flag：靶机 A 的授权不能带到靶机 B。
  const resetForClose = () => {
    setAuthorized(false);
    setStartEngine(false);
    setFlag("");
    setFile(null);
    setError("");
    setCreatedId("");
  };

  const create = async (dispatch: boolean) => {
    if (description.trim() === "") {
      setError("题面不能为空");
      return;
    }
    // 建题成功后重点「仅保存」既不会再建题也不会再提交字段，直接说明而不是静默关窗。
    if (createdId && !dispatch) {
      setError(
        `题目已创建（#${createdId}），此弹窗不会再保存字段修改；请到题目详情页编辑，或点击「保存并派发」重试派发`,
      );
      return;
    }
    setBusy(dispatch ? "dispatch" : "save");
    setError("");
    // 上一轮已经建好题（附件或派发失败后重试）时只重试后续步骤，避免重复建题。
    let taskId = createdId;
    try {
      if (!taskId) {
        const task = await api.createTask({
          name: name.trim(),
          description,
          goal: goal.trim() || "拿到 flag",
          mode,
          deferStart: true,
          flag: flag.trim() || undefined,
          challengeCard: {
            category,
            difficulty,
            hint_budget: hintBudget,
            connection_info: connection.trim() || undefined,
            hint_mode: mode === "coach" ? hintMode : undefined,
            verify_mode: mode === "solve" ? verifyMode : undefined,
          },
        });
        taskId = task.id;
        setCreatedId(task.id);
        // 任务已落库就先刷新列表：后续任一步失败，这道题也不会「消失」。
        onCreated();
        if (file && file.size > 0) {
          try {
            await api.uploadChallengeFile(task.id, file);
          } catch (e) {
            setError(`题目已建（#${task.id}），但附件上传失败：${errorText(e)}；请到题目详情页重新上传`);
            return;
          }
        }
      }
      if (dispatch) {
        try {
          const res = await api.startTask(taskId, {
            // solve 一律启动引擎；coach 由勾选框决定。
            start_engine: mode === "solve" ? true : startEngine,
            target_authorized: authorized,
          });
          // coach 不启动引擎是预期行为；solve 请求了引擎却没启动才是异常。
          if (mode === "solve" && !res.engine_started) {
            setError(`已建题 #${taskId}，但引擎未启动，请到题目详情页重试派发`);
            return;
          }
        } catch (e) {
          setError(`已建题 #${taskId}，派发失败：${errorText(e)}；可到题目详情页重试派发`);
          return;
        }
      }
      reset();
      setOpen(false);
      onCreated();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy("");
    }
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(v) => {
        setOpen(v);
        if (!v) resetForClose();
      }}
    >
      <DialogTrigger asChild>
        <Button>
          <Rocket className="size-4" /> 新建题目
        </Button>
      </DialogTrigger>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>新建 CTF 题目</DialogTitle>
          <DialogDescription>
            填题面与靶机地址；「保存并派发」会登记范围并按模式启动引擎。flag 只以哈希入库。
          </DialogDescription>
        </DialogHeader>

        {createdId ? (
          <p className="text-amber-600 text-sm">
            题目已创建（#{createdId}），后续字段修改不会保存；可重试「保存并派发」或关闭后到题目详情页编辑。
          </p>
        ) : null}

        <div className="grid gap-3">
          <div className="grid gap-1.5">
            <Label htmlFor="nc-name">题目名称</Label>
            <Input id="nc-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="web-ssrf-01" />
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="grid gap-1.5">
              <Label>赛道</Label>
              <Select value={category} onValueChange={setCategory}>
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
              <Label>难度</Label>
              <Select value={difficulty} onValueChange={setDifficulty}>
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
            <Label htmlFor="nc-desc">题面</Label>
            <Textarea
              id="nc-desc"
              className="min-h-28"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              placeholder="粘贴 CTF 平台下发的题目描述"
            />
          </div>

          <div className="grid gap-1.5">
            <Label htmlFor="nc-goal">目标</Label>
            <Input id="nc-goal" value={goal} onChange={(e) => setGoal(e.target.value)} />
          </div>

          <div className="grid gap-1.5">
            <Label htmlFor="nc-conn">容器 / 靶机地址</Label>
            <Input
              id="nc-conn"
              value={connection}
              onChange={(e) => setConnection(e.target.value)}
              placeholder="http://10.1.2.3:32768 或 nc 10.1.2.3 31337（端口形式请写成 10.1.2.3:31337）"
            />
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="grid gap-1.5">
              <Label>任务模式</Label>
              <Select
                value={mode}
                onValueChange={(v) => {
                  const next = v as TaskMode;
                  setMode(next);
                  // 自动验证只属于 solve；切到 coach 时回到人工提交。
                  if (next === "coach") setVerifyMode("manual");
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
            <div className="grid gap-1.5">
              <Label>提示预算</Label>
              <Input
                type="number"
                min={1}
                max={20}
                value={hintBudget}
                onChange={(e) => setHintBudget(Number(e.target.value) || 5)}
              />
            </div>
          </div>

          {mode === "solve" ? (
            <div className="grid gap-1.5">
              <Label>checkpoint 验证方式</Label>
              <Select value={verifyMode} onValueChange={(v) => setVerifyMode(v as VerifyMode)}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="manual">人工提交（平台手动验证 flag）</SelectItem>
                  <SelectItem value="auto">自动提交（worker 用 submit_flag 验证）</SelectItem>
                </SelectContent>
              </Select>
              <p className="text-muted-foreground text-xs">
                自动验证会额外运行除 flag 外的全部 checkpoint；派发后验证方式冻结。
              </p>
            </div>
          ) : null}

          {mode === "coach" ? (
            <div className="grid gap-1.5">
              <Label>教练子档</Label>
              <Select value={hintMode} onValueChange={(v) => setHintMode(v as HintMode)}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {HINT_MODES.map((h) => (
                    <SelectItem key={h.value} value={h.value}>
                      {h.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          ) : null}

          <div className="grid gap-1.5">
            <Label htmlFor="nc-flag">flag（可选，只存 SHA-256）</Label>
            <Input id="nc-flag" value={flag} onChange={(e) => setFlag(e.target.value)} placeholder="flag{...}" />
          </div>

          <div className="grid gap-1.5">
            <Label htmlFor="nc-file">附件（可选）</Label>
            <Input id="nc-file" type="file" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
          </div>

          <div className="flex items-center gap-2">
            <Checkbox checked={authorized} onCheckedChange={(v) => setAuthorized(v === true)} id="nc-auth" />
            <Label htmlFor="nc-auth" className="font-normal text-sm">
              我确认这个远程靶机由当前 CTF 平台下发，授权本次测试
            </Label>
          </div>

          {mode === "coach" ? (
            <div className="flex items-center gap-2">
              <Checkbox checked={startEngine} onCheckedChange={(v) => setStartEngine(v === true)} id="nc-engine" />
              <Label htmlFor="nc-engine" className="font-normal text-sm">
                派发后启动引擎（默认关闭：只登记派发，不消耗 LLM）
              </Label>
            </div>
          ) : null}

          {error ? <p className="text-destructive text-sm">{error}</p> : null}
        </div>

        <DialogFooter>
          <Button variant="outline" disabled={busy !== "" || createdId !== ""} onClick={() => void create(false)}>
            {busy === "save" ? <Loader2 className="size-4 animate-spin" /> : null} 仅保存
          </Button>
          <Button disabled={busy !== ""} onClick={() => void create(true)}>
            {busy === "dispatch" ? <Loader2 className="size-4 animate-spin" /> : <Rocket className="size-4" />}{" "}
            保存并派发
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
