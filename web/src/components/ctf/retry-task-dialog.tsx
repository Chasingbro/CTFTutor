"use client";

import * as React from "react";

import { Loader2, RotateCcw } from "lucide-react";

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
import { api } from "@/lib/api";
import type { LLMProfile } from "@/lib/types";

export function RetryTaskDialog({
  taskId,
  currentConnection,
  disabled = false,
  onRetried,
}: {
  taskId: string;
  currentConnection: string;
  disabled?: boolean;
  onRetried: () => void;
}) {
  const [open, setOpen] = React.useState(false);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [profileId, setProfileId] = React.useState<string>("0");
  const [connectionInfo, setConnectionInfo] = React.useState(currentConnection);
  const [authorized, setAuthorized] = React.useState(true);
  const [resetHistory, setResetHistory] = React.useState(false);
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState("");

  React.useEffect(() => {
    if (!open) return;
    setConnectionInfo(currentConnection);
    setError("");
    void api
      .llmProfiles()
      .then((list) => setProfiles(list))
      .catch(() => {});
  }, [open, currentConnection]);

  const submit = async () => {
    setBusy(true);
    setError("");
    try {
      await api.retryTask(taskId, {
        llm_profile_id: Number(profileId) || 0,
        connection_info: connectionInfo.trim(),
        target_authorized: authorized,
        reset_history: resetHistory,
      });
      setOpen(false);
      window.dispatchEvent(new Event("ctftutor:tasks-changed"));
      onRetried();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button
          type="button"
          variant="ghost"
          size="sm"
          disabled={disabled}
          className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
          title="重试任务（支持换模型、换靶场地址、继续或覆盖历史）"
        >
          <RotateCcw className="size-3.5" />
          <span className="hidden sm:inline">重试</span>
        </Button>
      </DialogTrigger>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>重试当前任务</DialogTitle>
          <DialogDescription>
            可切换指定模型、更新重启后的新靶场地址，并选择在原有历史上继续或清空历史重新开始。
          </DialogDescription>
        </DialogHeader>

        <div className="flex flex-col gap-3.5 py-2 text-sm">
          <div className="grid gap-1.5">
            <Label>切换模型（LLM Profile）</Label>
            <Select value={profileId} onValueChange={setProfileId}>
              <SelectTrigger>
                <SelectValue placeholder="保持当前模型" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="0">保持当前任务模型</SelectItem>
                {profiles.map((p) => (
                  <SelectItem key={p.id} value={String(p.id)}>
                    {p.name || p.model} ({p.format})
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          <div className="grid gap-1.5">
            <Label htmlFor="retry-conn">靶场地址（留空则保持不变）</Label>
            <Input
              id="retry-conn"
              value={connectionInfo}
              onChange={(e) => setConnectionInfo(e.target.value)}
              placeholder="http://... 或 host:port"
              className="font-mono text-xs"
            />
            {connectionInfo.trim() && connectionInfo.trim() !== currentConnection.trim() ? (
              <label className="flex cursor-pointer items-center gap-2 pt-1 text-xs text-muted-foreground">
                <Checkbox checked={authorized} onCheckedChange={(v) => setAuthorized(v === true)} />
                确认新靶场地址由 CTF 平台下发并授权测试
              </label>
            ) : null}
          </div>

          <div className="grid gap-2">
            <Label>历史处理方式</Label>
            <label className="flex cursor-pointer items-start gap-2 rounded-md border p-2.5 text-xs">
              <input
                type="radio"
                name="retry-mode"
                checked={!resetHistory}
                onChange={() => setResetHistory(false)}
                className="mt-0.5"
              />
              <div>
                <div className="font-medium text-foreground">在原有历史上继续</div>
                <div className="text-muted-foreground">保留已有的探索图、会话记录与发现，使用新配置接着推进。</div>
              </div>
            </label>
            <label className="flex cursor-pointer items-start gap-2 rounded-md border p-2.5 text-xs">
              <input
                type="radio"
                name="retry-mode"
                checked={resetHistory}
                onChange={() => setResetHistory(true)}
                className="mt-0.5"
              />
              <div>
                <div className="font-medium text-foreground">新开任务并覆盖当前历史</div>
                <div className="text-muted-foreground">
                  清空本题旧的探索链路、会话活动与待复核 Flag，以干净上下文从头解题。
                </div>
              </div>
            </label>
          </div>

          {error ? <p className="text-destructive text-xs">{error}</p> : null}
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" disabled={busy} onClick={() => setOpen(false)}>
            取消
          </Button>
          <Button type="button" disabled={busy} onClick={() => void submit()}>
            {busy ? <Loader2 className="size-3.5 animate-spin" /> : <RotateCcw className="size-3.5" />}
            {resetHistory ? "清空历史并重新开始" : "应用并继续执行"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
