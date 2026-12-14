"use client";

import * as React from "react";

import { Loader2, Radar, Shield, SlidersHorizontal, WifiOff } from "lucide-react";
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
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";

export const ATTITUDE_OPTIONS = [
  { value: "easy_first", label: "稳分保底（先易后难）", desc: "优先清空 Easy/常规 Medium 稳定拿分，再攻克 Hard" },
  { value: "hard_first", label: "冲刺高分（先难后易）", desc: "优先启动 Hard 高分题并给足多路并攻窗口" },
  { value: "score_ratio", label: "性价比优先", desc: "按单位预计耗时得分最高排序抢分" },
  { value: "balanced", label: "混排均衡", desc: "保持约 2 易/中 + 1 难混排，防全槽位卡死" },
  {
    value: "custom",
    label: "自定义意图（按提示词优先派题）",
    desc: "由 Planner 按下方自然语言意图优先/限定派发；若无法理解意图则自动按默认策略执行",
  },
] as const;

export const NETWORK_MODE_OPTIONS = [
  { value: "auto", label: "自动隔离（本地可联网 / 远程评测离线）" },
  { value: "remote_offline", label: "强制离线（禁外网搜索，仅走本地知识库与历史题解）" },
  { value: "local_online", label: "允许联网搜索（本地调试模式）" },
] as const;

interface StrategySettingsDialogProps {
  taskId: string | number;
}

export function StrategySettingsDialog({ taskId }: StrategySettingsDialogProps) {
  const [open, setOpen] = React.useState(false);
  const [loading, setLoading] = React.useState(false);
  const [saving, setSaving] = React.useState(false);
  const [attitude, setAttitude] = React.useState<"easy_first" | "hard_first" | "score_ratio" | "balanced" | "custom">("easy_first");
  const [customDirective, setCustomDirective] = React.useState("");
  const [scoutFirst, setScoutFirst] = React.useState(true);
  const [easyN, setEasyN] = React.useState("1");
  const [mediumN, setMediumN] = React.useState("2");
  const [hardN, setHardN] = React.useState("2");
  const [scoutSlots, setScoutSlots] = React.useState("1");
  const [networkMode, setNetworkMode] = React.useState<"auto" | "local_online" | "remote_offline">("auto");
  const [effectiveOffline, setEffectiveOffline] = React.useState(false);
  const [multiFlagTurnBudget, setMultiFlagTurnBudget] = React.useState("70");
  const [maxContinuationDepth, setMaxContinuationDepth] = React.useState("4");
  const [hotContainerTTLSec, setHotContainerTTLSec] = React.useState("300");
  const [milestoneBonusEnabled, setMilestoneBonusEnabled] = React.useState(true);
  const [phase2SingleChain, setPhase2SingleChain] = React.useState(true);

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const res = await api.getTaskStrategyConfig(taskId);
      setAttitude(res.strategy.attitude_strategy);
      setCustomDirective(res.strategy.custom_directive ?? "");
      setScoutFirst(Boolean(res.strategy.scout_first));
      setEasyN(String(res.strategy.easy_concurrency));
      setMediumN(String(res.strategy.medium_concurrency));
      setHardN(String(res.strategy.hard_concurrency));
      setScoutSlots(String(res.strategy.scout_slots));
      setNetworkMode(res.strategy.network_mode);
      setEffectiveOffline(res.effective_offline);
      setMultiFlagTurnBudget(String(res.strategy.multi_flag_turn_budget ?? 70));
      setMaxContinuationDepth(String(res.strategy.max_continuation_depth ?? 4));
      setHotContainerTTLSec(String(res.strategy.hot_container_ttl_sec ?? 300));
      setMilestoneBonusEnabled(res.strategy.milestone_bonus_enabled !== false);
      setPhase2SingleChain(res.strategy.phase2_single_chain !== false);
    } catch {
      // ignore
    } finally {
      setLoading(false);
    }
  }, [taskId]);

  React.useEffect(() => {
    if (open) void load();
  }, [open, load]);

  const handleSave = async () => {
    setSaving(true);
    try {
      const res = await api.updateTaskStrategyConfig(taskId, {
        attitude_strategy: attitude,
        custom_directive: customDirective.trim(),
        scout_first: scoutFirst,
        easy_concurrency: Math.max(1, Math.min(3, Number(easyN) || 1)),
        medium_concurrency: Math.max(1, Math.min(3, Number(mediumN) || 2)),
        hard_concurrency: Math.max(1, Math.min(3, Number(hardN) || 2)),
        scout_slots: Math.max(0, Math.min(2, Number(scoutSlots) || 0)),
        network_mode: networkMode,
        multi_flag_turn_budget: Math.max(30, Math.min(120, Number(multiFlagTurnBudget) || 70)),
        max_continuation_depth: Math.max(0, Math.min(8, Number(maxContinuationDepth) || 4)),
        hot_container_ttl_sec: Math.max(30, Math.min(1800, Number(hotContainerTTLSec) || 300)),
        milestone_bonus_enabled: milestoneBonusEnabled,
        phase2_single_chain: phase2SingleChain,
      });
      setEffectiveOffline(res.effective_offline);
      toast.success("策略配置已更新并唤醒 Planner 立即生效");
      setOpen(false);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "保存策略失败");
    } finally {
      setSaving(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-7 text-muted-foreground hover:text-foreground"
          title="外置赛马、分难度并发与离线策略设置（盘中可随时调整）"
          aria-label="调度策略"
        >
          <SlidersHorizontal className="size-3.5" />
        </Button>
      </DialogTrigger>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>外置引擎调度与隔离策略</DialogTitle>
          <DialogDescription>
            执行、侦察与赛马由 Planner 主动内置发起；此处参数可随时热更新，盘中也可直接让主 Agent 对话修改。
          </DialogDescription>
        </DialogHeader>

        {loading ? (
          <div className="flex items-center justify-center gap-2 py-8 text-muted-foreground text-xs">
            <Loader2 className="size-4 animate-spin" /> 加载策略中…
          </div>
        ) : (
          <div className="space-y-4 py-1 text-xs">
            <div className="space-y-1.5">
              <Label className="text-xs font-medium">做题态度倾向</Label>
              <Select value={attitude} onValueChange={(v) => setAttitude(v as typeof attitude)}>
                <SelectTrigger className="h-8 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {ATTITUDE_OPTIONS.map((o) => (
                    <SelectItem key={o.value} value={o.value} className="text-xs">
                      {o.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <p className="text-[11px] text-muted-foreground">
                {ATTITUDE_OPTIONS.find((o) => o.value === attitude)?.desc}
              </p>
              {attitude === "custom" ? (
                <div className="space-y-1 pt-1">
                  <Label className="text-[11px] font-medium">自定义派题意图（Prompt）</Label>
                  <Textarea
                    value={customDirective}
                    onChange={(e) => setCustomDirective(e.target.value)}
                    rows={3}
                    placeholder="例如：优先解 b-03 和 b-01；只解 Web 类题目；最多只解 2 道题。若留空或 Planner 无法理解，将自动按默认策略执行。"
                    className="text-xs"
                  />
                </div>
              ) : null}
            </div>

            <div className="space-y-2 rounded-md border p-3">
              <div className="flex items-center justify-between">
                <Label className="text-xs font-medium">分难度单题并发路数（共享同题容器，不挤占平台槽位）</Label>
              </div>
              <div className="grid grid-cols-4 gap-2">
                <div className="space-y-1">
                  <Label className="text-[11px] text-muted-foreground">Easy 路数</Label>
                  <Input type="number" min={1} max={3} value={easyN} onChange={(e) => setEasyN(e.target.value)} className="h-7 text-xs" />
                </div>
                <div className="space-y-1">
                  <Label className="text-[11px] text-muted-foreground">Medium 上限</Label>
                  <Input type="number" min={1} max={3} value={mediumN} onChange={(e) => setMediumN(e.target.value)} className="h-7 text-xs" />
                </div>
                <div className="space-y-1">
                  <Label className="text-[11px] text-muted-foreground">Hard 上限</Label>
                  <Input type="number" min={1} max={3} value={hardN} onChange={(e) => setHardN(e.target.value)} className="h-7 text-xs" />
                </div>
                <div className="space-y-1">
                  <Label className="text-[11px] text-muted-foreground">Scout 槽位</Label>
                  <Input type="number" min={0} max={2} value={scoutSlots} onChange={(e) => setScoutSlots(e.target.value)} className="h-7 text-xs" />
                </div>
              </div>
              <label className="flex cursor-pointer items-center gap-2 pt-1 text-xs">
                <Checkbox checked={scoutFirst} onCheckedChange={(v) => setScoutFirst(Boolean(v))} />
                <Radar className="size-3.5 text-sky-500" />
                中难题先派独立 L1 Scout 侦察兵摸底，再分叉多路并攻
              </label>
            </div>

            <div className="space-y-1.5 rounded-md border p-3">
              <div className="flex items-center justify-between">
                <Label className="flex items-center gap-1.5 text-xs font-medium">
                  <Shield className="size-3.5 text-indigo-500" /> 网络隔离与知识检索策略
                </Label>
                {effectiveOffline ? (
                  <Badge variant="outline" className="h-5 gap-1 border-amber-500/40 px-1.5 text-[10px] text-amber-700 dark:text-amber-300">
                    <WifiOff className="size-2.5" /> 当前离线知识库模式
                  </Badge>
                ) : null}
              </div>
              <Select value={networkMode} onValueChange={(v) => setNetworkMode(v as typeof networkMode)}>
                <SelectTrigger className="h-8 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {NETWORK_MODE_OPTIONS.map((o) => (
                    <SelectItem key={o.value} value={o.value} className="text-xs">
                      {o.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <p className="text-[11px] text-muted-foreground">
                离线模式下自动禁用外网搜索，全部 Agent 统一改用「本地知识库 + 历史已解题经验检索（search_local_kb）」。
              </p>
            </div>

            <div className="space-y-2 rounded-md border p-3">
              <Label className="text-xs font-medium">多阶段渗透与弹性预算（Hard / 多 Flag）</Label>
              <div className="grid grid-cols-3 gap-2">
                <div className="space-y-1">
                  <Label className="text-[11px] text-muted-foreground">多 Flag 步数上限</Label>
                  <Input
                    type="number"
                    min={30}
                    max={120}
                    value={multiFlagTurnBudget}
                    onChange={(e) => setMultiFlagTurnBudget(e.target.value)}
                    className="h-7 text-xs"
                  />
                </div>
                <div className="space-y-1">
                  <Label className="text-[11px] text-muted-foreground">最大接力深度</Label>
                  <Input
                    type="number"
                    min={0}
                    max={8}
                    value={maxContinuationDepth}
                    onChange={(e) => setMaxContinuationDepth(e.target.value)}
                    className="h-7 text-xs"
                  />
                </div>
                <div className="space-y-1">
                  <Label className="text-[11px] text-muted-foreground">热容器保活(秒)</Label>
                  <Input
                    type="number"
                    min={30}
                    max={1800}
                    value={hotContainerTTLSec}
                    onChange={(e) => setHotContainerTTLSec(e.target.value)}
                    className="h-7 text-xs"
                  />
                </div>
              </div>
              <label className="flex cursor-pointer items-center gap-2 pt-0.5 text-xs">
                <Checkbox checked={milestoneBonusEnabled} onCheckedChange={(v) => setMilestoneBonusEnabled(Boolean(v))} />
                里程碑奖励（拿到新 Flag 或首立足点时重置续命深度消耗，保留零进展熔断）
              </label>
              <label className="flex cursor-pointer items-center gap-2 text-xs">
                <Checkbox checked={phase2SingleChain} onCheckedChange={(v) => setPhase2SingleChain(Boolean(v))} />
                Phase 2 单链收敛（拿到立足点进入内网横向后自动收敛为 1 条主攻长链）
              </label>
            </div>
          </div>
        )}

        <DialogFooter>
          <Button type="button" variant="outline" size="sm" onClick={() => setOpen(false)}>
            取消
          </Button>
          <Button type="button" size="sm" disabled={saving || loading} onClick={() => void handleSave()}>
            {saving ? <Loader2 className="mr-1.5 size-3.5 animate-spin" /> : null}
            保存并立即生效
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
