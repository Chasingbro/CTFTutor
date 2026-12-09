"use client";

import * as React from "react";

import { useRouter } from "next/navigation";

import { CheckCircle2, Loader2, Play, Plus, ShieldCheck, Upload, XCircle } from "lucide-react";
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
import { http } from "@/lib/api";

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
  const [timeLimit, setTimeLimit] = React.useState("120");
  const [maxActive, setMaxActive] = React.useState("3");
  const [autoSubmit, setAutoSubmit] = React.useState(true);
  const [targetAuthorized, setTargetAuthorized] = React.useState(false);
  const [launching, setLaunching] = React.useState(false);

  const loadProfiles = React.useCallback(async () => {
    setLoading(true);
    try {
      const res = await http<{
        profiles: BenchmarkProfile[];
        adapters: AdapterOption[];
        tool_image?: string;
      }>("/ctf/benchmark/profiles");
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
      void loadProfiles();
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
    if (selectedAccountId <= 0) {
      toast.error("请先选择一个平台配置");
      return;
    }
    if (!targetAuthorized) {
      toast.error("请先勾选目标靶场与 VPN 网段评测授权");
      return;
    }
    setLaunching(true);
    try {
      const res = await http<{ task_id: number }>("/ctf/benchmark/launch", {
        method: "POST",
        body: JSON.stringify({
          account_id: selectedAccountId,
          name: runName.trim(),
          preflight_url: preflightUrl.trim(),
          time_limit_minutes: Number(timeLimit) || 120,
          max_active_challenges: Number(maxActive) || 3,
          auto_submit: autoSubmit,
          target_authorized: targetAuthorized,
        }),
      });
      toast.success(`无人评测已启动（任务 #${res.task_id}，工具容器已挂载 OpenVPN 隧道）`);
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
          {/* 1. 平台连接配置选择 */}
          <div className="space-y-2 rounded-md border p-3">
            <div className="flex items-center justify-between">
              <Label className="font-medium text-sm">1. 选择平台连接配置（适配器 + 账号凭据 + OpenVPN）</Label>
              <Button type="button" size="sm" variant="ghost" onClick={() => setShowEditor((v) => !v)}>
                <Plus className="mr-1 size-3.5" />
                {showEditor ? "收起新建" : "新建平台配置"}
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
                      placeholder="TSecBench v1"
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

          {/* 2. 容器内端到端一键体检 */}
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
              <Label className="text-xs text-muted-foreground">预检地址（TSecBench 默认 http://10.0.100.58）</Label>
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

          {/* 3. 评测运行参数（零靶机/容器字段） */}
          <div className="space-y-3 rounded-md border p-3">
            <Label className="font-medium text-sm">3. 评测运行参数（动态拉题，无需填写靶机/容器位置）</Label>
            <div className="grid grid-cols-3 gap-3">
              <div className="space-y-1">
                <Label className="text-xs">任务名称（可选）</Label>
                <Input value={runName} onChange={(e) => setRunName(e.target.value)} placeholder="自动生成" />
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
            <div className="flex flex-col gap-2 pt-1">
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
            disabled={launching || selectedAccountId <= 0 || !targetAuthorized}
          >
            {launching ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : <Play className="mr-1.5 size-4" />}
            立即发起无人评测
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
