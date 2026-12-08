"use client";

import * as React from "react";

import { ActivityIcon, RefreshCwIcon, ShieldCheckIcon, SlidersHorizontalIcon } from "lucide-react";
import { toast } from "sonner";

import { RuntimeSettingsForm } from "@/components/system/runtime-settings-form";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import {
  formatUptime,
  groupSelfCheckServices,
  overallSelfCheckLabel,
  selfCheckStatusLabel,
  selfCheckTone,
} from "@/lib/self-check";
import type { SelfCheckFeatureFlag, SelfCheckResponse, SelfCheckService } from "@/lib/types";

function toneClass(status: SelfCheckService["status"]): string {
  const tone = selfCheckTone(status);
  if (tone === "ok") return "border-emerald-500/40 bg-emerald-500/10 text-emerald-600";
  if (tone === "warn") return "border-amber-500/40 bg-amber-500/10 text-amber-600";
  if (tone === "danger") return "border-red-500/40 bg-red-500/10 text-red-600";
  return "border-border bg-muted text-muted-foreground";
}

function ServiceRow({ svc }: { svc: SelfCheckService }) {
  return (
    <div className="flex flex-col gap-1 rounded-md border p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium">{svc.label}</span>
        <Badge variant="outline" className={toneClass(svc.status)}>
          {selfCheckStatusLabel(svc.status)}
        </Badge>
      </div>
      <div className="text-muted-foreground text-xs">
        {svc.kind}
        {svc.interval_seconds ? ` · 周期 ${svc.interval_seconds}s` : ""}
        {svc.last_beat ? ` · 心跳 ${svc.last_beat}` : ""}
      </div>
      {svc.detail && <p className="text-sm">{svc.detail}</p>}
      {svc.last_error && <p className="text-xs text-red-600">{svc.last_error}</p>}
      {(svc.last_failure || svc.failure_count > 0) && (
        <p className="text-muted-foreground text-xs">
          {svc.failure_count > 0 && <span>历史失败 {svc.failure_count} 次</span>}
          {svc.last_failure_at && <span>{svc.failure_count > 0 ? " · " : ""}{svc.last_failure_at}</span>}
          {svc.last_failure && <span className="block break-all">{svc.last_failure}</span>}
        </p>
      )}
    </div>
  );
}

function servicesWithUnknownKind(
  services: SelfCheckService[],
  background: SelfCheckService[],
  dependencies: SelfCheckService[],
): SelfCheckService[] {
  const known = new Set([...background, ...dependencies].map((svc) => svc.key));
  return services.filter((svc) => !known.has(svc.key));
}

export default function SelfCheckPage() {
  const [data, setData] = React.useState<SelfCheckResponse | null>(null);
  const [error, setError] = React.useState("");
  const [loading, setLoading] = React.useState(false);
  const [probes, setProbes] = React.useState<Record<string, { ok: boolean; elapsed_ms: number; message: string }>>({});
  const [probeBusy, setProbeBusy] = React.useState("");
  const [flagBusy, setFlagBusy] = React.useState("");

  const load = React.useCallback(() => {
    setLoading(true);
    return api
      .selfCheck()
      .then((next) => {
        setData(next);
        setError("");
      })
      .catch((cause: unknown) => setError(cause instanceof Error ? cause.message : String(cause)))
      .finally(() => setLoading(false));
  }, []);

  React.useEffect(() => {
    void load();
    const timer = window.setInterval(() => {
      if (document.visibilityState === "visible") void load();
    }, 10_000);
    return () => window.clearInterval(timer);
  }, [load]);

  const runDocker = async () => {
    setProbeBusy("docker");
    try {
      const result = await api.probeSelfCheck("docker");
      setProbes((prev) => ({ ...prev, docker: { ok: result.ok, elapsed_ms: result.elapsed_ms, message: result.message } }));
    } catch (cause) {
      setProbes((prev) => ({ ...prev, docker: { ok: false, elapsed_ms: 0, message: "请求失败" } }));
      toast.error("Docker 探测失败：" + (cause instanceof Error ? cause.message : String(cause)));
    } finally {
      setProbeBusy("");
    }
  };

  const runLLM = async () => {
    setProbeBusy("llm");
    const start = Date.now();
    try {
      const cfg = await api.getLLM();
      const result = await api.testLLM(
        cfg.provider, cfg.model, cfg.base_url, "", cfg.proxy ?? "",
        cfg.thinking_type ?? "", cfg.reasoning_effort ?? "",
      );
      const elapsed = result.latency_ms ?? (Date.now() - start);
      setProbes((prev) => ({ ...prev, llm: { ok: result.ok, elapsed_ms: elapsed, message: result.ok ? `模型 ${cfg.model} 回复正常` : (result.error || "不可用") } }));
      if (result.ok) toast.success(`LLM 可用 · ${elapsed}ms`);
      else toast.error(result.error || "LLM 不可用");
    } catch (cause) {
      setProbes((prev) => ({ ...prev, llm: { ok: false, elapsed_ms: Date.now() - start, message: "请求失败" } }));
      toast.error("LLM 探测失败：" + (cause instanceof Error ? cause.message : String(cause)));
    } finally {
      setProbeBusy("");
    }
  };

  const runSearch = async () => {
    setProbeBusy("search");
    const start = Date.now();
    try {
      const result = await api.testWebSearch({});
      const elapsed = Date.now() - start;
      setProbes((prev) => ({ ...prev, search: { ok: result.ok, elapsed_ms: elapsed, message: result.ok ? `${result.count ?? 0} 条结果` : (result.error || "不可用") } }));
      if (result.ok) toast.success(`搜索可用 · ${result.count ?? 0} 条`);
      else toast.error(result.error || "搜索不可用");
    } catch (cause) {
      setProbes((prev) => ({ ...prev, search: { ok: false, elapsed_ms: Date.now() - start, message: "请求失败" } }));
      toast.error("搜索探测失败：" + (cause instanceof Error ? cause.message : String(cause)));
    } finally {
      setProbeBusy("");
    }
  };

  const toggleFeatureFlag = async (flag: SelfCheckFeatureFlag, next: boolean) => {
    setFlagBusy(flag.key);
    try {
      await api.setSettings({ [flag.key]: next });
      toast.success(`${flag.label}已${next ? "开启" : "关闭"}`);
      await load();
    } catch (cause) {
      toast.error(`切换「${flag.label}」失败：` + (cause instanceof Error ? cause.message : String(cause)));
    } finally {
      setFlagBusy("");
    }
  };

  const services = data?.services ?? [];
  const featureFlags = data?.feature_flags ?? [];
  const groups = groupSelfCheckServices(services);
  const unknownServices = servicesWithUnknownKind(services, groups.background, groups.dependencies);

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 text-xl font-semibold tracking-tight">
            <ShieldCheckIcon className="size-5" /> 服务自检
          </h1>
          <p className="text-muted-foreground text-sm">
            {data ? `整体 ${overallSelfCheckLabel(data.overall)} · 运行 ${formatUptime(data.uptime_seconds)} · 任务 ${data.counts?.known ? `${data.counts.active_tasks} 运行 / ${data.counts.queued_tasks} 排队` : "计数未知"} · ${data.collected_at || "时间未知"}` : "正在采集服务状态"}
          </p>
        </div>
        <Button variant="outline" onClick={() => void load()} disabled={loading}>
          <RefreshCwIcon className={loading ? "animate-spin" : ""} /> 刷新
        </Button>
      </div>

      {error && <div className="rounded-md border border-red-500/40 bg-red-500/10 p-3 text-sm text-red-600">采集失败：{error}（显示上次成功数据）</div>}

      <Tabs defaultValue="overview">
        <TabsList>
          <TabsTrigger value="overview">概览</TabsTrigger>
          <TabsTrigger value="config">运行配置</TabsTrigger>
        </TabsList>
        <TabsContent value="overview" className="mt-4 flex flex-col gap-4">
          <div className="grid gap-4 md:grid-cols-2">
            <Card>
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base"><ActivityIcon className="size-4" /> 后台服务</CardTitle>
                <CardDescription>定时循环超过 3 个周期无心跳会显示“心跳超时”。</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2">
                {groups.background.map((svc) => <ServiceRow key={svc.key} svc={svc} />)}
                {groups.background.length === 0 && <p className="text-muted-foreground text-sm">暂无已注册后台服务。</p>}
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle className="text-base">依赖与执行</CardTitle>
                <CardDescription>DB、LLM、代理与隔离后端只读状态。</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2">
                {groups.dependencies.map((svc) => <ServiceRow key={svc.key} svc={svc} />)}
                {unknownServices.length > 0 && (
                  <>
                    <p className="text-xs text-amber-600">存在未知服务类型，已按依赖展示。</p>
                    {unknownServices.map((svc) => <ServiceRow key={svc.key} svc={svc} />)}
                  </>
                )}
              </CardContent>
            </Card>
          </div>

          <Card>
            <CardHeader>
              <CardTitle className="flex items-center gap-2 text-base">
                <SlidersHorizontalIcon className="size-4" /> 后台功能开关清单
              </CardTitle>
              <CardDescription>
                所有后台功能开关均在此可见并支持实时启停（若由环境变量锁定，需修改启动环境后重启）。
              </CardDescription>
            </CardHeader>
            <CardContent className="grid gap-2 md:grid-cols-2">
              {featureFlags.map((flag) => (
                <div
                  key={flag.key}
                  data-testid={`selfcheck-flag-${flag.key}`}
                  className="flex items-start justify-between gap-3 rounded-md border p-3"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-sm font-medium">{flag.label}</span>
                      <Badge
                        variant="outline"
                        className={
                          flag.enabled
                            ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-600"
                            : "border-amber-500/40 bg-amber-500/10 text-amber-600"
                        }
                      >
                        {flag.enabled ? "已开启" : "已关闭"}
                      </Badge>
                      {flag.env_locked && (
                        <Badge variant="secondary" className="text-[10px]">
                          环境变量锁定 {flag.env_var}
                        </Badge>
                      )}
                    </div>
                    <p className="text-muted-foreground text-xs">{flag.description}</p>
                    <code className="text-muted-foreground block text-[11px]">{flag.setting_key}</code>
                  </div>
                  <Switch
                    checked={flag.enabled}
                    disabled={flag.env_locked || flagBusy === flag.key}
                    onCheckedChange={(v) => void toggleFeatureFlag(flag, v)}
                    aria-label={flag.label}
                  />
                </div>
              ))}
              {featureFlags.length === 0 && (
                <p className="text-muted-foreground text-sm">暂无已注册功能开关。</p>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className="text-base">部署配置（只读）</CardTitle>
              <CardDescription>密钥只显示存在性；DSN 密码已脱敏。</CardDescription>
            </CardHeader>
            <CardContent className="grid gap-2 md:grid-cols-2">
              {(data?.deployment ?? []).map((item) => (
                <div key={item.key} className="rounded border p-2 text-sm">
                  <div className="text-muted-foreground text-xs">{item.label}</div>
                  <div className="break-all">{item.value || "未提供"}</div>
                  {item.note && <div className="text-muted-foreground text-xs">{item.note}</div>}
                </div>
              ))}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className="text-base">手动探测</CardTitle>
              <CardDescription>会向外部服务发真实请求；只在需要时点击。</CardDescription>
            </CardHeader>
            <CardContent className="flex flex-wrap items-center gap-2">
              <Button variant="outline" onClick={() => void runDocker()} disabled={probeBusy !== ""}>Docker daemon</Button>
              <Button variant="outline" onClick={() => void runLLM()} disabled={probeBusy !== ""}>LLM 连通性</Button>
              <Button variant="outline" onClick={() => void runSearch()} disabled={probeBusy !== ""}>网络搜索</Button>
              {Object.entries(probes).length > 0 && (
                <div className="flex w-full flex-col gap-1">
                  {Object.entries(probes).map(([kind, r]) => (
                    <span key={kind} className="text-xs">
                      <span className={r.ok ? "text-emerald-600" : "text-red-600"}>{r.ok ? "可用" : "不可用"}</span>
                      {" · "}{kind} · {r.elapsed_ms}ms · {r.message}
                    </span>
                  ))}
                </div>
              )}
              {probeBusy && <span className="text-muted-foreground text-xs">探测中…</span>}
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value="config" className="mt-4">
          <RuntimeSettingsForm showHeading={false} />
        </TabsContent>
      </Tabs>
    </div>
  );
}
