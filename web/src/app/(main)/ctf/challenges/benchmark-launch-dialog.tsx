"use client";

import * as React from "react";

import { useRouter } from "next/navigation";

import { CheckCircle2, Loader2, Play, Plus, ShieldCheck, Upload, XCircle } from "lucide-react";
import { toast } from "sonner";

import { StudyBoardField } from "@/components/ctf/study-board-field";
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
import { api, http } from "@/lib/api";
import { resolveBoard } from "@/lib/study-history.mjs";
import type { TaskCategory } from "@/lib/types";

interface BenchmarkProfile {
  account_id: number;
  label: string;
  status: string;
  base_url: string;
  adapter_id: number;
  adapter_key?: string;
  adapter_label?: string;
  has_credentials: boolean;
  vpn_connection_id?: number;
  vpn_kind?: string;
  vpn_label?: string;
  vpn_status?: string;
  vpn_allowed_cidrs?: string[];
  ready: boolean;
}

interface AdapterOption {
  id: number;
  key: string;
  label: string;
  base_url?: string;
  integration_mode?: string;
}

interface CheckItem {
  name: string;
  label: string;
  ok: boolean;
  detail: string;
  latency_ms: number;
}

export function BenchmarkLaunchDialog({ onLaunched }: { onLaunched?: (taskId: number) => void }) {
  const router = useRouter();
  const [open, setOpen] = React.useState(false);
  const [loading, setLoading] = React.useState(false);
  const [profiles, setProfiles] = React.useState<BenchmarkProfile[]>([]);
  const [adapters, setAdapters] = React.useState<AdapterOption[]>([]);
  const [toolImage, setToolImage] = React.useState("ctf-toolbox-slim:local");

  const [selectedAccountId, setSelectedAccountId] = React.useState<number>(0);
  const [showEditor, setShowEditor] = React.useState(false);

  // 一体化平台配置表单（适配器 + 账号凭据 + OpenVPN）
  const [formLabel, setFormLabel] = React.useState("TSecBench v1");
  const [formAdapterId, setFormAdapterId] = React.useState<number>(0);
  const [formBaseUrl, setFormBaseUrl] = React.useState("https://tsecbench.zc.tencent.com");
  const [formToken, setFormToken] = React.useState("");
  const [formCidrs, setFormCidrs] = React.useState("10.0.0.0/8");
  const [formVpnText, setFormVpnText] = React.useState("");
  const [formVpnFileName, setFormVpnFileName] = React.useState("");
  const [savingProfile, setSavingProfile] = React.useState(false);
  const vpnFileRef = React.useRef<HTMLInputElement | null>(null);

  // 体检与发起参数
  const [preflightUrl, setPreflightUrl] = React.useState("http://10.0.100.58");
  const [checking, setChecking] = React.useState(false);
  const [checkResult, setCheckResult] = React.useState<{ ok: boolean; checks: CheckItem[] } | null>(null);

  const [runName, setRunName] = React.useState("");
  const [boardInput, setBoardInput] = React.useState("");
  const [boards, setBoards] = React.useState<string[] | null>(null);
  const [boardError, setBoardError] = React.useState(false);
  const board = resolveBoard(boardInput, boards ?? []).name;
  const [categories, setCategories] = React.useState<TaskCategory[]>([]);
  const [selectedCategoryId, setSelectedCategoryId] = React.useState<string>("__none__");
  const [accessMode, setAccessMode] = React.useState<"ephemeral" | "reusable">("ephemeral");
  const [ephemAdapterId, setEphemAdapterId] = React.useState<number>(0);
  const [ephemBaseUrl, setEphemBaseUrl] = React.useState("");
  const [ephemToken, setEphemToken] = React.useState("");
  const [ephemVpnConfig, setEphemVpnConfig] = React.useState("");
  const [ephemVpnKind, setEphemVpnKind] = React.useState<"openvpn" | "wireguard">("openvpn");
  const [ephemVpnCidr, setEphemVpnCidr] = React.useState("10.0.0.0/8");

  const [timeLimit, setTimeLimit] = React.useState("120");
  const [maxActive, setMaxActive] = React.useState("3");
  const [autoSubmit, setAutoSubmit] = React.useState(true);
  const [targetAuthorized, setTargetAuthorized] = React.useState(false);
  const [attitudeStrategy, setAttitudeStrategy] = React.useState<"easy_first" | "hard_first" | "score_ratio" | "balanced" | "custom">("easy_first");
  const [customDirective, setCustomDirective] = React.useState("");
  const [scoutFirst, setScoutFirst] = React.useState(true);
  const [easyConcurrency, setEasyConcurrency] = React.useState("1");
  const [mediumConcurrency, setMediumConcurrency] = React.useState("2");
  const [hardConcurrency, setHardConcurrency] = React.useState("2");
  const [scoutSlots, setScoutSlots] = React.useState("1");
  const [networkMode, setNetworkMode] = React.useState<"auto" | "local_online" | "remote_offline">("remote_offline");
  const [launching, setLaunching] = React.useState(false);

  const loadProfiles = React.useCallback(async () => {
    setLoading(true);
    try {
      const [res, cats] = await Promise.all([
        http<{
          profiles: BenchmarkProfile[];
          adapters: AdapterOption[];
          tool_image?: string;
        }>("/ctf/benchmark/profiles"),
        api.taskCategories().catch(() => [] as TaskCategory[]),
      ]);
      setCategories(cats);
      const list = res.profiles ?? [];
      const ads = res.adapters ?? [];
      setProfiles(list);
      setAdapters(ads);
      if (res.tool_image) setToolImage(res.tool_image);
      setSelectedAccountId((prev) => {
        if (prev > 0 && list.some((p) => p.account_id === prev)) return prev;
        return list[0]?.account_id ?? 0;
      });
      if (ads.length > 0) {
        setFormAdapterId((prev) => {
          if (prev > 0) return prev;
          const tsec = ads.find((a) => a.key.toLowerCase().includes("tsec"));
          return tsec?.id ?? ads[0].id;
        });
      }
      if (list.length === 0) setShowEditor(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "读取评测平台配置失败");
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    if (open) {
      setCheckResult(null);
      setBoardInput("");
      setBoards(null);
      setBoardError(false);
      let active = true;
      void http<string[]>("/study-records?view=boards")
        .then((names) => { if (active) setBoards(names); })
        .catch(() => { if (active) setBoardError(true); });
      void loadProfiles();
      return () => { active = false; };

    }
  }, [open, loadProfiles]);

  const selectedProfile = React.useMemo(
    () => profiles.find((p) => p.account_id === selectedAccountId) ?? null,
    [profiles, selectedAccountId],
  );

  const handleVpnFile = async (file: File) => {
    if (file.size > 512 * 1024) {
      toast.error("VPN 配置文件不能超过 512KB");
      return;
    }
    const text = await file.text();
    setFormVpnText(text);
    setFormVpnFileName(file.name);
  };

  const handleSaveProfile = async () => {
    if (!formLabel.trim() || formAdapterId <= 0) {
      toast.error("请填写配置名称并选择平台适配器");
      return;
    }
    setSavingProfile(true);
    try {
      const cidrs = formCidrs
        .split(/[,\s]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      const res = await http<{ account_id: number }>("/ctf/benchmark/profiles", {
        method: "POST",
        body: JSON.stringify({
          label: formLabel.trim(),
          adapter_id: formAdapterId,
          base_url: formBaseUrl.trim(),
          token: formToken.trim(),
          vpn_config: formVpnText.trim(),
          vpn_allowed_cidrs: cidrs.length > 0 ? cidrs : ["10.0.0.0/8"],
        }),
      });
      toast.success("已保存平台连接配置（账号 + 凭据 + OpenVPN）");
      setFormToken("");
      setFormVpnText("");
      setFormVpnFileName("");
      setShowEditor(false);
      await loadProfiles();
      setSelectedAccountId(res.account_id);
      setCheckResult(null);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "保存平台配置失败");
    } finally {
      setSavingProfile(false);
    }
  };

  const handleCheck = async () => {
    if (selectedAccountId <= 0) {
      toast.error("请先选择一个平台配置");
      return;
    }
    setChecking(true);
    setCheckResult(null);
    try {
      const res = await http<{ ok: boolean; checks: CheckItem[] }>(
        `/ctf/benchmark/profiles/${selectedAccountId}/check`,
        {
          method: "POST",
          body: JSON.stringify({ preflight_url: preflightUrl.trim() }),
        },
      );
      setCheckResult(res);
      if (res.ok) {
        toast.success("容器内端到端体检全部通过（tun0 内网 + eth0 公网 API 双通）");
      } else {
        toast.error("体检未通过，请查看具体红灯项");
      }
      void loadProfiles();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "体检失败");
    } finally {
      setChecking(false);
    }
  };

  const handleLaunch = async () => {
    if (!boards || !board) return;
    if (accessMode === "reusable" && selectedAccountId <= 0) {
      toast.error("请先选择一个可复用平台账号，或切换为「一次性临时接入」");
      return;
    }
    if (accessMode === "ephemeral") {
      const targetAd = ephemAdapterId || adapters[0]?.id || 0;
      if (targetAd <= 0) {
        toast.error("请先选择一个平台接口模板");
        return;
      }
      if (!ephemToken.trim()) {
        toast.error("请输入本次评测的一次性临时 Token");
        return;
      }
    }
    if (!targetAuthorized) {
      toast.error("请先勾选目标靶场与 VPN 网段评测授权");
      return;
    }
    setLaunching(true);
    try {
      const categoryIdNum =
        selectedCategoryId !== "__none__" && Number(selectedCategoryId) > 0 ? Number(selectedCategoryId) : undefined;
      const strategyPayload = {
        attitude_strategy: attitudeStrategy,
        custom_directive: attitudeStrategy === "custom" ? customDirective.trim() : "",
        scout_first: scoutFirst,
        easy_concurrency: Math.max(1, Math.min(3, Number(easyConcurrency) || 1)),
        medium_concurrency: Math.max(1, Math.min(3, Number(mediumConcurrency) || 2)),
        hard_concurrency: Math.max(1, Math.min(3, Number(hardConcurrency) || 2)),
        scout_slots: Math.max(0, Math.min(2, Number(scoutSlots) || 0)),
        network_mode: networkMode,
      };
      const bodyPayload =
        accessMode === "ephemeral"
          ? {
              ephemeral: true,
              adapter_id: ephemAdapterId || adapters[0]?.id || 0,
              base_url: ephemBaseUrl.trim(),
              token: ephemToken.trim(),
              vpn_kind: ephemVpnKind,
              vpn_config: ephemVpnConfig.trim(),
              vpn_allowed_cidrs: ephemVpnCidr
                .split(",")
                .map((s) => s.trim())
                .filter(Boolean),
              name: runName.trim(),
              category_id: categoryIdNum,
              preflight_url: preflightUrl.trim(),
              time_limit_minutes: Number(timeLimit) || 120,
              max_active_challenges: Number(maxActive) || 3,
              auto_submit: autoSubmit,
              target_authorized: targetAuthorized,
              strategy: strategyPayload,
            }
          : {
              account_id: selectedAccountId,
              name: runName.trim(),
              category_id: categoryIdNum,
              preflight_url: preflightUrl.trim(),
              time_limit_minutes: Number(timeLimit) || 120,
              max_active_challenges: Number(maxActive) || 3,
              auto_submit: autoSubmit,
              target_authorized: targetAuthorized,
              strategy: strategyPayload,
            };
      const res = await http<{ task_id: number }>("/ctf/benchmark/launch", {
        method: "POST",
        body: JSON.stringify({ ...bodyPayload, board }),
      });
      if (categoryIdNum && res.task_id > 0) {
        await api.updateTaskCategory(String(res.task_id), categoryIdNum).catch(() => {});
      }
      toast.success(
        accessMode === "ephemeral"
          ? `无人评测已启动（任务 #${res.task_id}，临时 Token 与 VPN 仅绑定本任务，暂停/结束自动回收）`
          : `无人评测已启动（任务 #${res.task_id}，工具容器已挂载 OpenVPN 隧道）`,
      );
      setOpen(false);
      onLaunched?.(res.task_id);
      router.push(`/ctf/challenges/detail?id=${res.task_id}`);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "发起无人评测失败");
    } finally {
      setLaunching(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button variant="outline">
          <Play className="size-4" /> 发起无人评测
        </Button>
      </DialogTrigger>
      <DialogContent className="max-h-[90vh] w-[92vw] max-w-3xl overflow-y-auto sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>发起线上无人评测（Docker 工具容器 + OpenVPN L3 透明路由）</DialogTitle>
          <DialogDescription>
            脱离单题建题向导：无需预先填写靶机地址、容器位置或单题题面。Worker 在 {toolImage} 容器内与 OpenVPN
            共享网络命名空间，免疫宿主机 Clash 代理。
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-4 py-2">
          {/* 1. 平台接入方式：一次性临时接入（随任务回收） vs 复用长期账号 */}
          <div className="space-y-3 rounded-md border p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <Label className="font-medium text-sm">1. 平台接入凭据与 VPN 通道</Label>
              <div className="inline-flex rounded-md border p-0.5 text-xs">
                <Button
                  type="button"
                  size="sm"
                  variant={accessMode === "ephemeral" ? "default" : "ghost"}
                  className="h-6 px-2.5 text-xs"
                  onClick={() => setAccessMode("ephemeral")}
                >
                  一次性临时接入（随任务回收）
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant={accessMode === "reusable" ? "default" : "ghost"}
                  className="h-6 px-2.5 text-xs"
                  onClick={() => setAccessMode("reusable")}
                >
                  复用长期账号
                </Button>
              </div>
            </div>

            {accessMode === "ephemeral" ? (
              <div className="space-y-2.5 rounded-md border border-dashed bg-muted/20 p-3 text-xs">
                <p className="text-[11px] text-muted-foreground">
                  临时 Token 与 `.ovpn` 仅绑定到本次评测任务，不写入全局可复用列表；任务暂停或删除时自动停毁 VPN 容器，避免网段冲突。
                </p>
                <div className="grid grid-cols-2 gap-2.5">
                  <div className="space-y-1">
                    <Label className="text-xs">平台接口模板</Label>
                    <Select
                      value={String(ephemAdapterId || adapters[0]?.id || "")}
                      onValueChange={(v) => setEphemAdapterId(Number(v))}
                    >
                      <SelectTrigger className="h-8 text-xs">
                        <SelectValue placeholder="选择平台接口模板" />
                      </SelectTrigger>
                      <SelectContent>
                        {adapters.map((ad) => (
                          <SelectItem key={ad.id} value={String(ad.id)} className="text-xs">
                            {ad.label} ({ad.key})
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                  <div className="space-y-1">
                    <Label className="text-xs">平台 Base URL（留空沿用模板默认）</Label>
                    <Input
                      value={ephemBaseUrl}
                      onChange={(e) => setEphemBaseUrl(e.target.value)}
                      placeholder="https://..."
                      className="h-8 text-xs"
                    />
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-2.5">
                  <div className="space-y-1">
                    <Label className="text-xs">本次临时 Token（加密绑定到本任务）</Label>
                    <Input
                      type="password"
                      value={ephemToken}
                      onChange={(e) => setEphemToken(e.target.value)}
                      placeholder="粘贴本次评测临时 Token"
                      className="h-8 text-xs"
                    />
                  </div>
                  <div className="space-y-1">
                    <Label className="text-xs">VPN 允许网段（CIDR）</Label>
                    <Input
                      value={ephemVpnCidr}
                      onChange={(e) => setEphemVpnCidr(e.target.value)}
                      placeholder="10.0.0.0/8"
                      className="h-8 text-xs"
                    />
                  </div>
                </div>
                <div className="space-y-1">
                  <div className="flex items-center justify-between">
                    <Label className="text-xs">本次临时 VPN 配置（.ovpn / .conf，可选）</Label>
                    <label className="inline-flex cursor-pointer items-center gap-1 rounded border bg-background px-2 py-0.5 text-[11px] hover:bg-accent">
                      上传 .ovpn / .conf
                      <input
                        type="file"
                        accept=".ovpn,.conf,.txt"
                        className="hidden"
                        onChange={(e) => {
                          const f = e.target.files?.[0];
                          if (!f) return;
                          const reader = new FileReader();
                          reader.onload = () => {
                            const txt = String(reader.result || "");
                            setEphemVpnConfig(txt);
                            if (txt.toLowerCase().includes("[interface]")) setEphemVpnKind("wireguard");
                            else setEphemVpnKind("openvpn");
                            toast.success(`已读取临时 VPN 配置：${f.name}`);
                          };
                          reader.readAsText(f);
                        }}
                      />
                    </label>
                  </div>
                  <Textarea
                    value={ephemVpnConfig}
                    onChange={(e) => setEphemVpnConfig(e.target.value)}
                    placeholder="上传或粘贴本次评测的一次性 .ovpn / WireGuard 配置（留空则直连）"
                    className="h-20 font-mono text-[11px]"
                  />
                </div>
              </div>
            ) : (
            <div className="space-y-2">
              <div className="flex items-center justify-end">
                <Button type="button" size="sm" variant="ghost" onClick={() => setShowEditor((v) => !v)}>
                  <Plus className="mr-1 size-3.5" />
                  {showEditor ? "收起新建" : "新建长期配置"}
                </Button>
              </div>

            {loading ? (
              <div className="flex items-center gap-2 text-muted-foreground text-xs">
                <Loader2 className="size-3.5 animate-spin" /> 加载配置中…
              </div>
            ) : profiles.length > 0 ? (
              <div className="space-y-2">
                <Select
                  value={selectedAccountId > 0 ? String(selectedAccountId) : ""}
                  onValueChange={(v) => {
                    setSelectedAccountId(Number(v));
                    setCheckResult(null);
                  }}
                >
                  <SelectTrigger>
                    <SelectValue placeholder="选择一个平台连接配置" />
                  </SelectTrigger>
                  <SelectContent>
                    {profiles.map((p) => (
                      <SelectItem key={p.account_id} value={String(p.account_id)}>
                        {p.label} ({p.adapter_label || p.adapter_key || "未绑适配器"}) ·{" "}
                        {p.vpn_connection_id ? `VPN:${p.vpn_status || "stopped"}` : "未绑VPN"}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>

                {selectedProfile ? (
                  <div className="flex flex-wrap items-center gap-2 rounded bg-muted/40 p-2 text-xs">
                    <Badge variant="outline">
                      适配器：{selectedProfile.adapter_label || selectedProfile.adapter_key || "无"}
                    </Badge>
                    <Badge variant={selectedProfile.has_credentials ? "secondary" : "destructive"}>
                      {selectedProfile.has_credentials ? "凭据已加密登记" : "缺少凭据"}
                    </Badge>
                    <Badge variant={selectedProfile.vpn_status === "running" ? "secondary" : "outline"}>
                      VPN：{selectedProfile.vpn_kind || "未配置"} / {selectedProfile.vpn_status || "未登记"}
                    </Badge>
                    {selectedProfile.vpn_allowed_cidrs?.length ? (
                      <span className="text-muted-foreground">
                        CIDR: {selectedProfile.vpn_allowed_cidrs.join(", ")}
                      </span>
                    ) : null}
                  </div>
                ) : null}
              </div>
            ) : (
              <p className="text-muted-foreground text-xs">
                暂无平台配置，请在下方一步完成「账号 + Token + .ovpn」登记。
              </p>
            )}

            {/* 内联新建一体化平台配置 */}
            {showEditor ? (
              <div className="mt-3 space-y-3 rounded border border-dashed p-3">
                <div className="grid grid-cols-2 gap-3">
                  <div className="space-y-1">
                    <Label className="text-xs">配置名称</Label>
                    <Input
                      value={formLabel}
                      onChange={(e) => setFormLabel(e.target.value)}
                      placeholder="例如：线上评测账号 A"
                    />
                  </div>
                  <div className="space-y-1">
                    <Label className="text-xs">平台适配器</Label>
                    <Select
                      value={formAdapterId > 0 ? String(formAdapterId) : ""}
                      onValueChange={(v) => setFormAdapterId(Number(v))}
                    >
                      <SelectTrigger>
                        <SelectValue placeholder="选择适配器" />
                      </SelectTrigger>
                      <SelectContent>
                        {adapters.map((a) => (
                          <SelectItem key={a.id} value={String(a.id)}>
                            {a.label} ({a.key})
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-3">
                  <div className="space-y-1">
                    <Label className="text-xs">平台 API Base URL</Label>
                    <Input
                      value={formBaseUrl}
                      onChange={(e) => setFormBaseUrl(e.target.value)}
                      placeholder="https://tsecbench.zc.tencent.com"
                    />
                  </div>
                  <div className="space-y-1">
                    <Label className="text-xs">平台 Token（加密入库）</Label>
                    <Input
                      type="password"
                      value={formToken}
                      onChange={(e) => setFormToken(e.target.value)}
                      placeholder="粘贴 BENCHMARK_TOKEN"
                    />
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-3">
                  <div className="space-y-1">
                    <Label className="text-xs">OpenVPN / WireGuard 配置文件（.ovpn）</Label>
                    <div className="flex items-center gap-2">
                      <input
                        ref={vpnFileRef}
                        type="file"
                        accept=".ovpn,.conf,.txt"
                        className="hidden"
                        onChange={(e) => {
                          const f = e.target.files?.[0];
                          if (f) void handleVpnFile(f);
                        }}
                      />
                      <Button type="button" variant="outline" size="sm" onClick={() => vpnFileRef.current?.click()}>
                        <Upload className="mr-1 size-3.5" />
                        {formVpnFileName || "选择 .ovpn 文件"}
                      </Button>
                    </div>
                  </div>
                  <div className="space-y-1">
                    <Label className="text-xs">VPN 允许网段（CIDR）</Label>
                    <Input value={formCidrs} onChange={(e) => setFormCidrs(e.target.value)} placeholder="10.0.0.0/8" />
                  </div>
                </div>
                <div className="flex justify-end">
                  <Button type="button" size="sm" onClick={handleSaveProfile} disabled={savingProfile}>
                    {savingProfile ? <Loader2 className="mr-1 size-3.5 animate-spin" /> : null}
                    保存平台配置
                  </Button>
                </div>
              </div>
            ) : null}
            </div>
            )}
          </div>

          {/* 2. 容器内端到端一键体检（仅复用长期账号时展示） */}
          {accessMode === "reusable" ? (
          <div className="space-y-2 rounded-md border p-3">
            <div className="flex items-center justify-between gap-2">
              <Label className="font-medium text-sm">2. 容器内一键端到端体检（测 tun0 靶场内网 + eth0 平台 API）</Label>
              <Button
                type="button"
                size="sm"
                variant="secondary"
                onClick={handleCheck}
                disabled={checking || selectedAccountId <= 0}
              >
                {checking ? (
                  <Loader2 className="mr-1 size-3.5 animate-spin" />
                ) : (
                  <ShieldCheck className="mr-1 size-3.5" />
                )}
                运行体检
              </Button>
            </div>
            <div className="space-y-1">
              <Label className="text-xs text-muted-foreground">预检地址（内网连通校验 URL，留空则按适配器默认）</Label>
              <Input value={preflightUrl} onChange={(e) => setPreflightUrl(e.target.value)} />
            </div>
            {checkResult ? (
              <div className="space-y-1.5 pt-1">
                {checkResult.checks.map((c) => (
                  <div key={c.name} className="flex items-start gap-2 rounded bg-muted/40 p-2 text-xs">
                    {c.ok ? (
                      <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-emerald-600" />
                    ) : (
                      <XCircle className="mt-0.5 size-4 shrink-0 text-destructive" />
                    )}
                    <div className="min-w-0 flex-1">
                      <div className="font-medium">
                        {c.label} <span className="font-normal text-muted-foreground">({c.latency_ms}ms)</span>
                      </div>
                      <div className="break-all text-muted-foreground">{c.detail}</div>
                    </div>
                  </div>
                ))}
              </div>
            ) : null}
          </div>
          ) : null}

          {/* 3. 评测运行参数（零靶机/容器字段） */}
          <div className="space-y-3 rounded-md border p-3">
            <Label className="font-medium text-sm">3. 评测运行参数（动态拉题，无需填写靶机/容器位置）</Label>
            {boards ? (
              <StudyBoardField value={boardInput} names={boards} onChange={setBoardInput} required />
            ) : (
              <p role="status" className="text-xs text-muted-foreground">
                {boardError ? "读取题单失败，请关闭并重新打开窗口。" : "正在读取评测题单…"}
              </p>
            )}
            <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
              <div className="space-y-1">
                <Label className="text-xs">任务名称（可选）</Label>
                <Input value={runName} onChange={(e) => setRunName(e.target.value)} placeholder="自动生成" />
              </div>
              <div className="space-y-1">
                <Label className="text-xs">任务文件夹（可选，仅整理）</Label>
                <Select value={selectedCategoryId} onValueChange={setSelectedCategoryId}>
                  <SelectTrigger className="h-9 text-xs">
                    <SelectValue placeholder="不分组" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="__none__" className="text-xs">
                      不分组
                    </SelectItem>
                    {categories.map((cat) => (
                      <SelectItem key={cat.id} value={String(cat.id)} className="text-xs">
                        {cat.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1">
                <Label className="text-xs">总时限（分钟）</Label>
                <Input
                  type="number"
                  min={10}
                  max={720}
                  value={timeLimit}
                  onChange={(e) => setTimeLimit(e.target.value)}
                />
              </div>
              <div className="space-y-1">
                <Label className="text-xs">同时活跃题数上限</Label>
                <Input
                  type="number"
                  min={1}
                  max={10}
                  value={maxActive}
                  onChange={(e) => setMaxActive(e.target.value)}
                />
              </div>
            </div>
            <div className="grid grid-cols-2 gap-3 pt-1">
              <div className="space-y-1">
                <Label className="text-xs">做题态度倾向（盘中可切换）</Label>
                <Select value={attitudeStrategy} onValueChange={(v) => setAttitudeStrategy(v as typeof attitudeStrategy)}>
                  <SelectTrigger className="h-8 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="easy_first" className="text-xs">稳分保底（先易后难）</SelectItem>
                    <SelectItem value="hard_first" className="text-xs">冲刺高分（先难后易）</SelectItem>
                    <SelectItem value="score_ratio" className="text-xs">性价比优先（分值/耗时）</SelectItem>
                    <SelectItem value="balanced" className="text-xs">混排均衡（2 易/中 + 1 难）</SelectItem>
                    <SelectItem value="custom" className="text-xs">自定义意图（按提示词优先派题）</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1">
                <Label className="text-xs">网络隔离与知识检索</Label>
                <Select value={networkMode} onValueChange={(v) => setNetworkMode(v as typeof networkMode)}>
                  <SelectTrigger className="h-8 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="remote_offline" className="text-xs">强制离线（仅本地知识库 + 历史题解）</SelectItem>
                    <SelectItem value="auto" className="text-xs">自动（远程评测离线 / 本地可联网）</SelectItem>
                    <SelectItem value="local_online" className="text-xs">允许联网搜索（本地调试）</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
            {attitudeStrategy === "custom" ? (
              <div className="space-y-1 pt-1">
                <Label className="text-xs">自定义派题意图（Prompt，盘中可随时修改）</Label>
                <Textarea
                  value={customDirective}
                  onChange={(e) => setCustomDirective(e.target.value)}
                  rows={2}
                  placeholder="例如：优先解 b-03 和 b-01；只解 Web 类题目；最多只解 2 道题。若留空或 Planner 无法理解，将自动按默认策略执行。"
                  className="text-xs"
                />
              </div>
            ) : null}
            <div className="grid grid-cols-4 gap-2 pt-1">
              <div className="space-y-1">
                <Label className="text-[11px] text-muted-foreground">Easy 单题路数</Label>
                <Input type="number" min={1} max={3} value={easyConcurrency} onChange={(e) => setEasyConcurrency(e.target.value)} className="h-7 text-xs" />
              </div>
              <div className="space-y-1">
                <Label className="text-[11px] text-muted-foreground">Medium 上限</Label>
                <Input type="number" min={1} max={3} value={mediumConcurrency} onChange={(e) => setMediumConcurrency(e.target.value)} className="h-7 text-xs" />
              </div>
              <div className="space-y-1">
                <Label className="text-[11px] text-muted-foreground">Hard 上限</Label>
                <Input type="number" min={1} max={3} value={hardConcurrency} onChange={(e) => setHardConcurrency(e.target.value)} className="h-7 text-xs" />
              </div>
              <div className="space-y-1">
                <Label className="text-[11px] text-muted-foreground">Scout 独立槽位</Label>
                <Input type="number" min={0} max={2} value={scoutSlots} onChange={(e) => setScoutSlots(e.target.value)} className="h-7 text-xs" />
              </div>
            </div>
            <div className="flex flex-col gap-2 pt-1">
              <div className="flex items-center gap-2 text-xs">
                <Checkbox
                  id="benchmark-scout-first"
                  checked={scoutFirst}
                  onCheckedChange={(v) => setScoutFirst(Boolean(v))}
                />
                <Label htmlFor="benchmark-scout-first" className="cursor-pointer font-normal text-xs">
                  中难题先派独立 L1 Scout 侦察兵摸底，再自动分叉多路异构攻克
                </Label>
              </div>
              <div className="flex items-center gap-2 text-xs">
                <Checkbox
                  id="benchmark-auto-submit"
                  checked={autoSubmit}
                  onCheckedChange={(v) => setAutoSubmit(Boolean(v))}
                />
                <Label htmlFor="benchmark-auto-submit" className="cursor-pointer font-normal text-xs">
                  允许无人评测自动提交验证通过的 Flag
                </Label>
              </div>
              <div className="flex items-center gap-2 text-xs">
                <Checkbox
                  id="benchmark-target-authorized"
                  checked={targetAuthorized}
                  onCheckedChange={(v) => setTargetAuthorized(Boolean(v))}
                />
                <Label htmlFor="benchmark-target-authorized" className="cursor-pointer font-normal text-xs">
                  确认已获目标评测平台与 VPN 允许网段（{selectedProfile?.vpn_allowed_cidrs?.join(", ") || "10.0.0.0/8"}
                  ）的合法评测授权
                </Label>
              </div>
            </div>
          </div>
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => setOpen(false)}>
            取消
          </Button>
          <Button
            type="button"
            onClick={handleLaunch}
            disabled={
              !boards ||
              !board ||
              launching ||
              !targetAuthorized ||
              (accessMode === "reusable" ? selectedAccountId <= 0 : !ephemToken.trim())
            }
          >
            {launching ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : <Play className="mr-1.5 size-4" />}
            立即发起无人评测
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
