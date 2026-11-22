"use client";

import * as React from "react";

import { AlertTriangle, ChevronLeft, Laptop, Loader2, RefreshCw, Search, ShieldAlert } from "lucide-react";
import { toast } from "sonner";

import {
  type ConnectionLike,
  DISCOVERY_STAGE_TEXT,
  defaultConnectionLabel,
  discoveryStage,
  findExistingConnection,
  profileCompatibility,
  type QuickAddContext,
  type QuickAddStep,
  quickAddBlockReason,
  quickAddInitial,
  quickAddReducer,
  runtimeLabel,
  windowsConnectionPayload,
} from "@/components/ctf/agent-hub/connector-quick-add-state";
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
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { cn } from "@/lib/utils";
import { useAgentHubStore } from "@/stores/agent-hub/agent-hub-store";

const STEP_ORDER: QuickAddStep[] = ["connector", "discovery", "config", "confirm"];

const STEP_TITLES: Record<QuickAddStep, string> = {
  connector: "选择电脑",
  discovery: "选择客户端",
  config: "模型来源",
  confirm: "确认添加",
};

const STAGE_CLASS: Record<string, string> = {
  discovered: "border-muted-foreground/40 text-muted-foreground",
  config_checked: "border-amber-500/60 text-amber-700 dark:text-amber-400",
  verified: "border-emerald-500/60 text-emerald-700 dark:text-emerald-400",
  stale: "border-destructive/60 text-destructive",
};

function timeText(iso?: string | null): string {
  if (!iso) return "从未";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "时间未知";
  return d.toLocaleString("zh-CN", { hour12: false });
}

interface ConnectorQuickAddProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  // 现有连接（由连接列表传入）：同一发现项已添加过就不再新建，重复点击保持幂等。
  connections: ConnectionLike[];
  onAdded: () => void;
}

// ConnectorQuickAdd 是「发现本机智能体」的快速添加入口：配对 → 发现 → 模型来源 →
// 兼容性提示 → 连接级一次性确认 → 添加。全程不需要用户填写 command/workdir/env，
// 这些由本机发现结果生成（计划 R1/KTD3）。
export function ConnectorQuickAdd({ open, onOpenChange, connections, onAdded }: ConnectorQuickAddProps) {
  const [state, dispatch] = React.useReducer(quickAddReducer, quickAddInitial);

  const connectors = useAgentHubStore((s) => s.connectors);
  const connectorsLoading = useAgentHubStore((s) => s.connectorsLoading);
  const connectorsError = useAgentHubStore((s) => s.connectorsError);
  const backendAvailable = useAgentHubStore((s) => s.backendAvailable);
  const pairing = useAgentHubStore((s) => s.pairing);
  const pairingBusy = useAgentHubStore((s) => s.pairingBusy);
  const pairingError = useAgentHubStore((s) => s.pairingError);
  const discoveries = useAgentHubStore((s) => s.discoveries);
  const discoveryLoading = useAgentHubStore((s) => s.discoveryLoading);
  const discoveryError = useAgentHubStore((s) => s.discoveryError);
  const profiles = useAgentHubStore((s) => s.profiles);
  const profilesLoading = useAgentHubStore((s) => s.profilesLoading);
  const profilesError = useAgentHubStore((s) => s.profilesError);
  const addBusy = useAgentHubStore((s) => s.addBusy);
  const addError = useAgentHubStore((s) => s.addError);
  const loadConnectors = useAgentHubStore((s) => s.loadConnectors);
  const createPairing = useAgentHubStore((s) => s.createPairing);
  const loadDiscoveries = useAgentHubStore((s) => s.loadDiscoveries);
  const requestDiscover = useAgentHubStore((s) => s.requestDiscover);
  const loadProfiles = useAgentHubStore((s) => s.loadProfiles);
  const addWindowsConnection = useAgentHubStore((s) => s.addWindowsConnection);

  // 打开即回到第一步，并刷新已配对电脑与可用 LLM 配置。
  React.useEffect(() => {
    if (!open) return;
    dispatch({ type: "reset" });
    void loadConnectors();
    void loadProfiles();
  }, [open, loadConnectors, loadProfiles]);

  React.useEffect(() => {
    if (!open || state.connectorId === null) return;
    void loadDiscoveries(state.connectorId);
  }, [open, state.connectorId, loadDiscoveries]);

  const connector = connectors.find((c) => c.id === state.connectorId) ?? null;
  const discoveryList = state.connectorId === null ? [] : (discoveries[state.connectorId] ?? []);
  const discovery = discoveryList.find((d) => d.id === state.discoveryId) ?? null;
  const profile = profiles.find((p) => String(p.id) === state.profileId) ?? null;
  const ctx: QuickAddContext = {
    runtimeKind: discovery?.runtime_kind ?? "",
    profileFormat: profile?.format,
  };
  const blockReason = quickAddBlockReason(state, ctx);
  const compat =
    discovery && profile && state.configSource === "llm_profile"
      ? profileCompatibility(discovery.runtime_kind, profile.format)
      : null;
  const existing = findExistingConnection(connections, state.connectorId, state.discoveryId);

  const stepIndex = STEP_ORDER.indexOf(state.step);

  const next = () => {
    if (blockReason) {
      toast.error(blockReason);
      return;
    }
    const target = STEP_ORDER[stepIndex + 1];
    if (target) dispatch({ type: "step", step: target });
  };

  const back = () => {
    const target = STEP_ORDER[stepIndex - 1];
    if (target) dispatch({ type: "step", step: target });
  };

  const submit = async () => {
    const payload = windowsConnectionPayload(state);
    if (!payload) {
      toast.error("先选择电脑与客户端");
      return;
    }
    if (blockReason) {
      toast.error(blockReason);
      return;
    }
    if (existing) {
      toast.info(`该客户端已添加为连接 #${existing.id}`);
      return;
    }
    const id = await addWindowsConnection(payload);
    if (id === null) return;
    toast.success(`已添加 Windows 连接 #${id}；建议先在题目详情派一道已授权的题验证`);
    onAdded();
    onOpenChange(false);
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Laptop className="size-4" /> 发现本机智能体
          </DialogTitle>
          <DialogDescription>
            {STEP_TITLES[state.step]}（{stepIndex + 1}/{STEP_ORDER.length}）· 在已配对的 Windows
            电脑上执行新进程，不影响你已打开的客户端。
          </DialogDescription>
        </DialogHeader>

        {!backendAvailable ? (
          <div className="rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-amber-800 dark:text-amber-300 text-xs dark:text-amber-400">
            后端未启用：Windows 连接器接口暂不可用。仍可用「添加连接」的手动表单接入容器内 CLI 或 HTTP 平台。
          </div>
        ) : null}

        {state.step === "connector" ? (
          <div className="flex flex-col gap-2">
            <div className="flex flex-wrap gap-2">
              <Button size="sm" variant="outline" disabled={connectorsLoading} onClick={() => void loadConnectors()}>
                {connectorsLoading ? <Loader2 className="animate-spin" /> : <RefreshCw />} 刷新
              </Button>
              <Button size="sm" variant="secondary" disabled={pairingBusy} onClick={() => void createPairing()}>
                {pairingBusy ? <Loader2 className="animate-spin" /> : <ShieldAlert />} 生成配对码
              </Button>
            </div>
            {pairingError ? <p className="text-destructive text-xs">{pairingError}</p> : null}
            {connectorsError ? <p className="text-destructive text-xs">{connectorsError}</p> : null}

            {pairing ? (
              <div className="rounded-lg border border-dashed p-3">
                <div className="text-muted-foreground text-xs">配对码（只在本次显示，过期后重新生成）</div>
                <div className="mt-1 select-all font-mono font-semibold text-lg tracking-wider">{pairing.code}</div>
                <div className="mt-1 text-muted-foreground text-xs">有效期至 {timeText(pairing.expires_at)}。</div>
                <div className="text-muted-foreground text-xs">
                  在 Windows 上启动连接器并输入配对码；本机会显示账户与部署指纹供核对，配对码不进 URL。
                </div>
                {pairing.deployment_fingerprint ? (
                  <div className="mt-1 truncate font-mono text-muted-foreground text-xs">
                    部署指纹：{pairing.deployment_fingerprint}
                  </div>
                ) : null}
              </div>
            ) : null}

            {connectors.length === 0 && !connectorsLoading ? (
              <p className="text-muted-foreground text-xs">还没有已配对的电脑。先生成配对码并在 Windows 上完成配对。</p>
            ) : null}

            <div className="flex flex-col gap-1.5">
              {connectors.map((c) => (
                <button
                  key={c.id}
                  type="button"
                  onClick={() => dispatch({ type: "select-connector", connectorId: c.id })}
                  className={cn(
                    "flex items-center justify-between gap-2 rounded-lg border px-3 py-2 text-left transition-colors hover:bg-muted/50",
                    state.connectorId === c.id ? "border-primary" : "",
                  )}
                >
                  <div className="min-w-0">
                    <div className="truncate font-medium text-sm">{c.label || c.hostname || `电脑 #${c.id}`}</div>
                    <div className="truncate text-muted-foreground text-xs">
                      {c.hostname || "未知主机"} · {c.os || "Windows"} · {c.version || "版本未知"}
                    </div>
                    <div className="text-muted-foreground text-xs">最近心跳：{timeText(c.last_seen_at)}</div>
                  </div>
                  <Badge
                    variant="outline"
                    className={
                      c.status === "active"
                        ? "border-emerald-500/60 text-emerald-700 dark:text-emerald-400"
                        : "text-muted-foreground"
                    }
                  >
                    {c.status === "active" ? "已配对" : "已撤销"}
                  </Badge>
                </button>
              ))}
            </div>
          </div>
        ) : null}

        {state.step === "discovery" ? (
          <div className="flex flex-col gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <Button
                size="sm"
                variant="outline"
                disabled={discoveryLoading || state.connectorId === null}
                onClick={() => state.connectorId !== null && void loadDiscoveries(state.connectorId)}
              >
                {discoveryLoading ? <Loader2 className="animate-spin" /> : <RefreshCw />} 刷新
              </Button>
              <Button
                size="sm"
                disabled={discoveryLoading || state.connectorId === null}
                onClick={() => state.connectorId !== null && void requestDiscover(state.connectorId)}
              >
                <Search /> 重新发现
              </Button>
            </div>
            <p className="text-muted-foreground text-xs">
              发现只读取安装位置与版本，不启动模型；配置就绪与真实调用验证是两件不同的事。
            </p>
            {discoveryError ? <p className="text-destructive text-xs">{discoveryError}</p> : null}

            {discoveryList.length === 0 && !discoveryLoading ? (
              <p className="text-muted-foreground text-xs">
                还没有发现结果。确认连接器在线后点「重新发现」；发现的请求由连接器下次轮询时领取。
              </p>
            ) : null}

            <div className="flex flex-col gap-1.5">
              {discoveryList.map((d) => {
                const stage = discoveryStage(d.status);
                const blocked = Boolean(d.state && d.state !== "discovered");
                const added = findExistingConnection(connections, state.connectorId, d.id);
                return (
                  <button
                    key={d.id}
                    type="button"
                    disabled={blocked}
                    onClick={() =>
                      dispatch({
                        type: "select-discovery",
                        discoveryId: d.id,
                        label: defaultConnectionLabel({
                          runtimeKind: d.runtime_kind,
                          version: d.version,
                          hostname: connector?.hostname,
                        }),
                      })
                    }
                    className={cn(
                      "flex items-start justify-between gap-2 rounded-lg border px-3 py-2 text-left transition-colors hover:bg-muted/50",
                      state.discoveryId === d.id ? "border-primary" : "",
                    )}
                  >
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="truncate font-medium text-sm">{runtimeLabel(d.runtime_kind)}</span>
                        <Badge variant="outline" className="px-1.5 py-0 font-normal text-xs">
                          {d.version || "版本未知"}
                        </Badge>
                        {added ? <Badge variant="secondary">已添加 #{added.id}</Badge> : null}
                        {blocked ? <Badge variant="destructive">不可用</Badge> : null}
                      </div>
                      <div className="truncate text-muted-foreground text-xs">
                        {d.label || d.client_key} · 最近检查：{timeText(d.updated_at ?? d.discovered_at)}
                        {blocked && d.reason ? ` · ${d.reason}` : ""}
                      </div>
                    </div>
                    <Badge variant="outline" className={cn("shrink-0", STAGE_CLASS[stage])}>
                      {DISCOVERY_STAGE_TEXT[stage]}
                    </Badge>
                  </button>
                );
              })}
            </div>
          </div>
        ) : null}

        {state.step === "config" ? (
          <div className="flex flex-col gap-2">
            <div className="grid gap-1.5">
              <Label>模型来源</Label>
              <div className="grid gap-1.5 sm:grid-cols-2">
                <button
                  type="button"
                  onClick={() => dispatch({ type: "config-source", source: "client" })}
                  className={cn(
                    "rounded-lg border px-3 py-2 text-left",
                    state.configSource === "client" ? "border-primary" : "",
                  )}
                >
                  <div className="font-medium text-sm">沿用客户端配置</div>
                  <div className="text-muted-foreground text-xs">
                    使用该客户端在本机已有的登录与模型设置；平台不读取、不上传这些凭据。
                  </div>
                </button>
                <button
                  type="button"
                  onClick={() => dispatch({ type: "config-source", source: "llm_profile" })}
                  className={cn(
                    "rounded-lg border px-3 py-2 text-left",
                    state.configSource === "llm_profile" ? "border-primary" : "",
                  )}
                >
                  <div className="font-medium text-sm">使用平台 LLM 配置</div>
                  <div className="text-muted-foreground text-xs">
                    运行前按本机确认的一次性授权下发配置；只对新运行生效，不改客户端个人配置。
                  </div>
                </button>
              </div>
            </div>

            {state.configSource === "llm_profile" ? (
              <div className="grid gap-1.5">
                <Label>平台配置</Label>
                <Select
                  value={state.profileId ?? ""}
                  onValueChange={(v) => dispatch({ type: "profile", profileId: v })}
                >
                  <SelectTrigger>
                    <SelectValue placeholder={profilesLoading ? "读取中…" : "选择一个 LLM 配置"} />
                  </SelectTrigger>
                  <SelectContent>
                    {profiles.map((p) => (
                      <SelectItem key={String(p.id)} value={String(p.id)}>
                        {p.name}（{p.format} · {p.model}）
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                {profilesError ? <p className="text-destructive text-xs">{profilesError}</p> : null}
                {profile ? (
                  <div className="text-muted-foreground text-xs">
                    协议 {profile.format} · 模型 {profile.model} · 凭据
                    {profile.api_key_hint ? ` ${profile.api_key_hint}` : "已保存在平台"}
                  </div>
                ) : null}
              </div>
            ) : null}

            {compat ? (
              <div
                className={cn(
                  "rounded-md border px-3 py-2 text-xs",
                  compat.ok
                    ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400"
                    : "border-destructive/40 bg-destructive/10 text-destructive",
                )}
              >
                {compat.ok
                  ? `${runtimeLabel(discovery?.runtime_kind ?? "")} 支持该协议，可继续。`
                  : `不兼容：${compat.reason}`}
              </div>
            ) : null}

            <p className="text-muted-foreground text-xs">
              代理地址、reasoning、重试等字段不做等价迁移；不支持的项会在连接器本机预览里逐项提示。
            </p>
          </div>
        ) : null}

        {state.step === "confirm" ? (
          <div className="flex flex-col gap-2">
            <div className="rounded-lg border px-3 py-2 text-xs">
              <div className="grid gap-1">
                <div>
                  <span className="text-muted-foreground">电脑：</span>
                  {connector?.label || "未选择"}（{connector?.hostname || "主机未知"}）
                </div>
                <div>
                  <span className="text-muted-foreground">客户端：</span>
                  {discovery ? `${runtimeLabel(discovery.runtime_kind)} ${discovery.version}` : "未选择"}
                </div>
                <div>
                  <span className="text-muted-foreground">模型来源：</span>
                  {state.configSource === "client" ? "沿用客户端配置" : `平台配置 ${profile?.name ?? ""}`}
                </div>
                <div>
                  <span className="text-muted-foreground">执行位置：</span>
                  受信任 Windows 执行，非容器沙箱
                </div>
              </div>
            </div>

            <div className="grid gap-1.5">
              <Label>连接名</Label>
              <Input
                value={state.label}
                onChange={(e) => dispatch({ type: "label", label: e.target.value })}
                placeholder="默认由发现项生成，可修改"
              />
            </div>

            <div className="flex items-start gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs">
              <Checkbox
                id="qa-risk"
                className="mt-0.5"
                checked={state.riskAcknowledged}
                onCheckedChange={(v) => dispatch({ type: "ack-risk", value: v === true })}
              />
              <Label htmlFor="qa-risk" className="font-normal text-xs leading-relaxed">
                我确认这条连接在我选中的 Windows 电脑上以宿主进程执行（不是容器沙箱）：平台只能停止本次新进程，
                不能阻止该 CLI 自己联网，也不影响我已有的客户端与会话。授权会记在该连接上，可随时撤销。
              </Label>
            </div>

            <div className="rounded-md border border-dashed px-3 py-2">
              <div className="flex items-center gap-2 text-xs">
                <Checkbox
                  id="qa-bypass"
                  checked={state.bypassPerms}
                  onCheckedChange={(v) => dispatch({ type: "bypass", value: v === true })}
                />
                <Label htmlFor="qa-bypass" className="font-normal text-xs">
                  高级：跳过客户端的权限确认
                </Label>
              </div>
              {state.bypassPerms ? (
                <div className="mt-2 flex items-start gap-2 text-destructive text-xs">
                  <Checkbox
                    id="qa-bypass-ack"
                    className="mt-0.5"
                    checked={state.bypassAcknowledged}
                    onCheckedChange={(v) => dispatch({ type: "ack-bypass", value: v === true })}
                  />
                  <Label htmlFor="qa-bypass-ack" className="font-normal text-destructive text-xs leading-relaxed">
                    我理解这会允许 CLI 无需逐条确认就在本机执行工具与命令；只在我信任的题目与目标上使用。
                  </Label>
                </div>
              ) : null}
            </div>

            {addError ? <p className="text-destructive text-xs">{addError}</p> : null}
            {existing ? (
              <p className="text-muted-foreground text-xs">该客户端已添加为连接 #{existing.id}，不会重复创建。</p>
            ) : null}
            {blockReason ? (
              <p className="flex items-center gap-1 text-amber-700 text-xs dark:text-amber-400">
                <AlertTriangle className="size-3.5" /> {blockReason}
              </p>
            ) : null}
          </div>
        ) : null}

        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          {stepIndex > 0 ? (
            <Button variant="ghost" onClick={back}>
              <ChevronLeft /> 上一步
            </Button>
          ) : null}
          {state.step === "confirm" ? (
            <Button disabled={addBusy || Boolean(blockReason) || Boolean(existing)} onClick={() => void submit()}>
              {addBusy ? <Loader2 className="animate-spin" /> : null} 添加连接
            </Button>
          ) : (
            <Button disabled={Boolean(blockReason)} onClick={next}>
              下一步
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
