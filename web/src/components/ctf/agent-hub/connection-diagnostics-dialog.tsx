"use client";

import {
  Activity,
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  Loader2,
  RefreshCw,
  SlidersHorizontal,
  XCircle,
} from "lucide-react";
import Link from "next/link";
import * as React from "react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { api } from "@/lib/api";
import type { AgentConnRuntimeConfigResponse, AgentConnSelfCheckResponse } from "@/lib/types";

export function ConnectionSelfCheckDialog({
  connId,
  connLabel,
  open,
  onOpenChange,
}: {
  connId: number | null;
  connLabel: string;
  open: boolean;
  onOpenChange: (v: boolean) => void;
}) {
  const [loading, setLoading] = React.useState(false);
  const [data, setData] = React.useState<AgentConnSelfCheckResponse | null>(null);
  const [error, setError] = React.useState("");

  const runCheck = React.useCallback(async () => {
    if (!connId) return;
    setLoading(true);
    setError("");
    try {
      const res = await api.agentConnSelfCheck(connId);
      setData(res);
    } catch (e) {
      setError(e instanceof Error ? e.message : "深度自检失败");
    } finally {
      setLoading(false);
    }
  }, [connId]);

  React.useEffect(() => {
    if (open && connId) {
      setData(null);
      void runCheck();
    }
  }, [open, connId, runCheck]);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-base">
            <Activity className="size-4 text-primary" /> 智能体深度自检 · {connLabel}
          </DialogTitle>
          <DialogDescription>
            分别核查 CLI 可执行程序、本机工具链、配置种子可装载性、工作目录与已绑定 Skills（不泄露密钥、不自动发外部收费请求）。
          </DialogDescription>
        </DialogHeader>

        {loading && !data ? (
          <div className="flex items-center justify-center gap-2 py-8 text-muted-foreground text-sm">
            <Loader2 className="size-4 animate-spin" /> 正在执行深度自检…
          </div>
        ) : error ? (
          <div className="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive text-xs">
            {error}
          </div>
        ) : data ? (
          <div className="max-h-[55vh] space-y-2.5 overflow-y-auto pr-1">
            {data.items.map((item) => (
              <div key={item.id} className="rounded-md border p-2.5 text-xs">
                <div className="flex items-center justify-between gap-2">
                  <span className="flex items-center gap-1.5 font-medium text-foreground">
                    {item.status === "ok" ? (
                      <CheckCircle2 className="size-3.5 text-emerald-600" />
                    ) : item.status === "warn" ? (
                      <AlertTriangle className="size-3.5 text-amber-600" />
                    ) : (
                      <XCircle className="size-3.5 text-rose-600" />
                    )}
                    {item.name}
                  </span>
                  <Badge
                    variant={item.status === "error" ? "destructive" : "secondary"}
                    className={
                      item.status === "ok"
                        ? "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300"
                        : item.status === "warn"
                          ? "bg-amber-500/15 text-amber-700 dark:text-amber-300"
                          : ""
                    }
                  >
                    {item.status === "ok" ? "正常" : item.status === "warn" ? "提示" : "阻塞"}
                  </Badge>
                </div>
                <p className="mt-1 text-foreground">{item.summary}</p>
                {item.detail ? <p className="mt-1 text-muted-foreground leading-relaxed">{item.detail}</p> : null}
              </div>
            ))}
          </div>
        ) : null}

        <DialogFooter>
          <Button variant="outline" size="sm" disabled={loading} onClick={() => void runCheck()}>
            <RefreshCw className={`mr-1.5 size-3.5 ${loading ? "animate-spin" : ""}`} /> 重新检测
          </Button>
          <Button size="sm" onClick={() => onOpenChange(false)}>
            关闭
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function ConnectionRuntimeConfigDialog({
  connId,
  connLabel,
  open,
  onOpenChange,
}: {
  connId: number | null;
  connLabel: string;
  open: boolean;
  onOpenChange: (v: boolean) => void;
}) {
  const [loading, setLoading] = React.useState(false);
  const [saving, setSaving] = React.useState(false);
  const [cfg, setCfg] = React.useState<AgentConnRuntimeConfigResponse | null>(null);
  const [seedId, setSeedId] = React.useState("");
  const [selectedSkills, setSelectedSkills] = React.useState<string[]>([]);
  const [error, setError] = React.useState("");

  React.useEffect(() => {
    if (!open || !connId) return;
    setLoading(true);
    setError("");
    api
      .getAgentConnRuntimeConfig(connId)
      .then((res) => {
        setCfg(res);
        setSeedId(res.seed_id || "");
        setSelectedSkills(res.enabled_skills ?? []);
      })
      .catch((e) => setError(e instanceof Error ? e.message : "读取运行配置失败"))
      .finally(() => setLoading(false));
  }, [open, connId]);

  const toggleSkill = (name: string) => {
    setSelectedSkills((prev) => {
      if (prev.includes(name)) return prev.filter((x) => x !== name);
      if (cfg && prev.length >= cfg.max_skills) {
        toast.warning(`单个连接最多绑定 ${cfg.max_skills} 项技能`);
        return prev;
      }
      return [...prev, name];
    });
  };

  const save = async () => {
    if (!connId) return;
    setSaving(true);
    setError("");
    try {
      await api.putAgentConnRuntimeConfig(connId, { seed_id: seedId, enabled_skills: selectedSkills });
      toast.success("已保存连接运行配置与 Skills 绑定");
      onOpenChange(false);
    } catch (e) {
      setError(e instanceof Error ? e.message : "保存失败");
    } finally {
      setSaving(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-base">
            <SlidersHorizontal className="size-4 text-primary" /> 运行配置与 Skills 绑定 · {connLabel}
          </DialogTitle>
          <DialogDescription>
            选择服务端预置只读配置种子（防任意宿主机路径越权）并绑定已审阅的 CTF Skills。
          </DialogDescription>
        </DialogHeader>

        {loading ? (
          <div className="flex items-center justify-center gap-2 py-8 text-muted-foreground text-sm">
            <Loader2 className="size-4 animate-spin" /> 加载中…
          </div>
        ) : (
          <div className="space-y-4 text-xs">
            {error ? (
              <div className="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive">
                {error}
              </div>
            ) : null}

            <div className="space-y-1.5">
              <Label className="text-xs">配置种子槽位（Config Seed）</Label>
              <Select value={seedId || "__none__"} onValueChange={(v) => setSeedId(v === "__none__" ? "" : v)}>
                <SelectTrigger className="h-8 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(cfg?.available_seeds ?? []).map((s) => (
                    <SelectItem key={s.id || "__none__"} value={s.id || "__none__"}>
                      {s.label} {s.id ? (s.ready ? "（已就绪）" : "（未设置）") : ""}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-2">
              <div className="flex items-center justify-between">
                <Label className="text-xs">
                  已绑定 Skills（{selectedSkills.length} / {cfg?.max_skills ?? 8}）
                </Label>
                <Button asChild size="sm" variant="ghost" className="h-6 px-2 text-xs">
                  <Link href="/system/skills">
                    去导入/管理 Skill <ArrowRight className="ml-1 size-3" />
                  </Link>
                </Button>
              </div>
              <div className="grid max-h-48 grid-cols-2 gap-1.5 overflow-y-auto rounded-md border p-2">
                {(cfg?.available_skills ?? []).map((name) => {
                  const checked = selectedSkills.includes(name);
                  return (
                    <label
                      key={name}
                      className="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 hover:bg-accent"
                    >
                      <Checkbox checked={checked} onCheckedChange={() => toggleSkill(name)} />
                      <span className="truncate font-mono text-[11px]">{name}</span>
                    </label>
                  );
                })}
              </div>
            </div>
          </div>
        )}

        <DialogFooter>
          <Button variant="outline" size="sm" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button size="sm" disabled={loading || saving} onClick={() => void save()}>
            {saving ? "保存中…" : "保存配置"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
