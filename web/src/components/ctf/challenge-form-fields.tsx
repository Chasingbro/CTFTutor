"use client";

import * as React from "react";

import { Plus, Upload } from "lucide-react";
import { toast } from "sonner";

import {
  CHALLENGE_NEW_INSTANCE_ID,
  challengeFormTarget,
  createChallengeAdapter,
} from "@/components/assistant/adapters/challenge-adapter";
import { useRegisterFormAdapter } from "@/components/assistant/assistant-provider";
import type { FormAdapter } from "@/components/assistant/form-contract";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";
import type {
  BenchmarkEvalConfig,
  ChallengeDraftFieldOrigin,
  ChallengeDraftFieldRule,
  ChallengeDraftInput,
} from "@/lib/types";

const CATEGORIES = ["web", "pwn", "rev", "crypto", "forensics", "misc"];
const DIFFICULTIES = ["easy", "medium", "hard"];

const ORIGIN_LABEL: Record<ChallengeDraftFieldOrigin, string> = {
  user: "手动",
  image: "图片",
  platform: "平台",
  unknown: "未知",
};

function OriginBadge({ origin }: { origin: ChallengeDraftFieldOrigin | undefined }) {
  if (!origin || origin === "unknown") return null;
  return (
    <Badge variant="secondary" className="ml-1">
      {ORIGIN_LABEL[origin]}
    </Badge>
  );
}

export interface ChallengeFormFieldsProps {
  input: ChallengeDraftInput;
  origins: Record<string, ChallengeDraftFieldOrigin>;
  disabled?: boolean;
  onChange: (patch: Partial<ChallengeDraftInput>) => void;
  /** 服务端字段规则（必填与说明）；缺省时不标注必填，但表单仍提示两处必填。 */
  rules?: ChallengeDraftFieldRule[];
  /** 字段错误，键为草稿字段名；由向导在提交/预览前给出。 */
  errors?: Record<string, string>;
  /** 当前尚未解析成功的 probe 行下标，用于阻止把旧合法对象当成已提交内容。 */
  onProbeValidity?: (invalidRows: number[]) => void;
  /** 表单实例标识：草稿 id；未保存草稿缺省为 "new"。 */
  instanceId?: string;
  /** 草稿版本号，作为 adapter revision 的基座。 */
  revision?: number;
  /** 表单聚焦请求来自侧栏「让 AI 帮填」时的回调（模态内表单用于浮层提升）。 */
  onRequestAssistantFocus?: (instanceId: string) => void;
}

function FieldError({ message }: { message?: string }) {
  return message ? <p className="text-destructive text-xs">{message}</p> : null;
}

/**
 * ChallengeFormFields 是建题向导第一步的受控字段集：只把改动作为 patch 抛给
 * 调用方，自身不持有表单权威状态（checkpoint 的 probe 原文除外：非法 JSON 必须
 * 能停留在输入框里，不能因为解析失败就把用户刚敲的字抹掉）。
 *
 * P2：组件内部维护受控快照并注册 FormAdapter（formKey="challenge_draft"），
 * 让全局填表副驾可以读取快照并原子回填。adapter revision 以服务端草稿版本为
 * 基座、回填只推进尾号，保证「用户未改任何字段时 revision 不漂移」；
 * applyPatch 通过 onChange 抛 patch，由向导 reducer 落入同一状态流。
 */
export function ChallengeFormFields({
  input,
  origins,
  disabled = false,
  onChange,
  rules = [],
  errors = {},
  onProbeValidity,
  instanceId,
  revision = 0,
}: ChallengeFormFieldsProps) {
  const [adapters, setAdapters] = React.useState<Array<{ id: number; key: string; label: string; kind: string }>>([]);
  const [accounts, setAccounts] = React.useState<Array<{ id: number; label: string; platform: string; adapter_id?: number; base_url?: string }>>([]);
  const [vpns, setVpns] = React.useState<Array<{ id: number; account_id?: number; label: string; kind?: string; status: string }>>([]);
  const [vpnUploading, setVpnUploading] = React.useState(false);
  const [vpnStarting, setVpnStarting] = React.useState(false);
  const [vpnStatusMsg, setVpnStatusMsg] = React.useState<{ ok: boolean; text: string } | null>(null);
  const vpnFileInputRef = React.useRef<HTMLInputElement | null>(null);
  const [quickAcctOpen, setQuickAcctOpen] = React.useState(false);
  const [quickAcctLabel, setQuickAcctLabel] = React.useState("");
  const [quickAcctBaseURL, setQuickAcctBaseURL] = React.useState("https://tsecbench.zc.tencent.com");
  const [quickAcctToken, setQuickAcctToken] = React.useState("");
  const [quickAcctBusy, setQuickAcctBusy] = React.useState(false);
  const isBenchmark = !!input.benchmark?.enabled;

  React.useEffect(() => {
    if (!isBenchmark) return;
    let cancelled = false;
    void Promise.all([
      http<{ items: Array<{ id: number; key: string; label: string; kind: string }> }>("/platform/adapters").catch(() => ({ items: [] })),
      http<{ items: Array<{ id: number; label: string; platform: string; adapter_id?: number; base_url?: string }> }>("/platform/accounts").catch(() => ({ items: [] })),
      http<{ items: Array<{ id: number; account_id?: number; label: string; kind?: string; status: string }> }>("/platform/vpn/connections").catch(() => ({ items: [] })),
    ]).then(([adRes, acRes, vpnRes]) => {
      if (cancelled) return;
      setAdapters(adRes.items ?? []);
      setAccounts(acRes.items ?? []);
      setVpns(vpnRes.items ?? []);
    });
    return () => {
      cancelled = true;
    };
  }, [isBenchmark]);

  const handleQuickCreateAccount = async () => {
    const adapterId = Number(input.benchmark?.adapter_id) || 0;
    const ad = adapters.find((a) => a.id === adapterId);
    if (!ad) {
      toast.error("请先在左侧选择一个平台适配器");
      return;
    }
    const label = quickAcctLabel.trim() || `${ad.label} 账号`;
    const baseURL = quickAcctBaseURL.trim();
    const token = quickAcctToken.trim();
    if (!token) {
      toast.error("请填写 BENCHMARK_TOKEN / 平台凭据");
      return;
    }
    setQuickAcctBusy(true);
    try {
      // 读取所选适配器实际声明的 credential_fields，按真实字段名（如 benchmark_token / BENCHMARK_TOKEN / api_token）填充凭据。
      const creds: Record<string, string> = {};
      try {
        const adDetail = await http<{ spec?: { auth?: { credential_fields?: Array<{ name?: string; secret?: boolean }> } } }>(
          `/platform/adapters/${ad.id}`,
        );
        const fields = adDetail.spec?.auth?.credential_fields ?? [];
        for (const f of fields) {
          const fname = (f.name ?? "").trim();
          if (!fname) continue;
          if (fname.toUpperCase().includes("BASE_URL")) {
            if (baseURL) creds[fname] = baseURL;
          } else {
            creds[fname] = token;
          }
        }
      } catch {
        // 读取失败时回退写入常见字段名
      }
      if (Object.keys(creds).length === 0) {
        creds.BENCHMARK_TOKEN = token;
        creds.benchmark_token = token;
      }
      const created = await http<{ id: number; account?: { id: number } }>("/platform/accounts", {
        method: "POST",
        body: JSON.stringify({
          label,
          adapter_key: ad.key,
          identity_kind: "pat",
          base_url: baseURL,
          credentials: creds,
        }),
      });
      const newId = created.id ?? created.account?.id ?? 0;
      const acRes = await http<{ items: Array<{ id: number; label: string; platform: string; adapter_id?: number; base_url?: string }> }>(
        "/platform/accounts",
      ).catch(() => ({ items: [] }));
      setAccounts(acRes.items ?? []);
      if (newId > 0) {
        updateBenchmark({ account_id: newId });
      }
      setQuickAcctToken("");
      setQuickAcctLabel("");
      setQuickAcctOpen(false);
      setVpnStatusMsg(null);
      toast.success(`已创建并选中平台账号「${label}」，现在可以直接上传 .ovpn`);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "创建平台账号失败");
    } finally {
      setQuickAcctBusy(false);
    }
  };

  const handleBenchmarkVPNUpload = async (file: File) => {
    const accountId = Number(input.benchmark?.account_id) || 0;
    if (accountId <= 0) {
      const msg = "请先在上方选择「绑定平台账号」，再上传 VPN 配置文件";
      setVpnStatusMsg({ ok: false, text: msg });
      toast.error(msg);
      return;
    }
    if (file.size > 512 * 1024) {
      const msg = "VPN 配置文件超过 512KB 上限";
      setVpnStatusMsg({ ok: false, text: msg });
      toast.error(msg);
      return;
    }
    setVpnUploading(true);
    setVpnStatusMsg({ ok: true, text: `正在上传 ${file.name}…` });
    try {
      const text = await file.text();
      const lower = file.name.toLowerCase();
      const kind =
        lower.endsWith(".ovpn") || /\bremote\s+\S+/i.test(text) || text.includes("<ca>")
          ? "openvpn"
          : "wireguard";
      let allowedCidrs = ["10.0.0.0/8"];
      const wgMatch = text.match(/AllowedIPs\s*=\s*([^\r\n]+)/i);
      if (wgMatch?.[1]) {
        const cleaned = wgMatch[1]
          .split(",")
          .map((s) => s.trim())
          .filter((s) => s && s !== "0.0.0.0/0" && s !== "::/0");
        if (cleaned.length > 0) allowedCidrs = cleaned;
      }
      // 若当前账号已有旧 VPN 连接，先自动清理再登记新配置，避免 409 冲突。
      const existing = vpns.find((v) => v.account_id === accountId);
      if (existing) {
        await http(`/platform/vpn/connections/${existing.id}`, { method: "DELETE" }).catch(() => undefined);
      }
      const created = await http<{ id: number; account_id?: number; label: string; kind?: string; status: string }>(
        "/platform/vpn/connections",
        {
          method: "POST",
          body: JSON.stringify({
            account_id: accountId,
            kind,
            label: file.name.replace(/\.(ovpn|conf|txt)$/i, "").slice(0, 48),
            allowed_cidrs: allowedCidrs,
            config: text,
          }),
        },
      );
      const listRes = await http<{ items: Array<{ id: number; account_id?: number; label: string; kind?: string; status: string }> }>(
        "/platform/vpn/connections",
      ).catch(() => ({ items: [] }));
      setVpns(listRes.items ?? []);
      updateBenchmark({ vpn_connection_id: created.id });
      const okMsg = `已上传并登记「${file.name}」（#${created.id}，状态：${created.status}），请点击右侧「启动 VPN」`;
      setVpnStatusMsg({ ok: true, text: okMsg });
      toast.success(okMsg);
    } catch (err) {
      const errMsg = err instanceof Error ? err.message : "上传 VPN 配置失败";
      setVpnStatusMsg({ ok: false, text: `上传失败：${errMsg}` });
      toast.error(errMsg);
    } finally {
      setVpnUploading(false);
    }
  };

  const handleBenchmarkVPNStart = async () => {
    const vpnId = Number(input.benchmark?.vpn_connection_id) || 0;
    if (vpnId <= 0) return;
    setVpnStarting(true);
    setVpnStatusMsg({ ok: true, text: `正在启动 VPN #${vpnId}…` });
    try {
      await http(`/platform/vpn/connections/${vpnId}/start`, { method: "POST" });
      const listRes = await http<{ items: Array<{ id: number; label: string; kind?: string; status: string }> }>(
        "/platform/vpn/connections",
      ).catch(() => ({ items: [] }));
      setVpns(listRes.items ?? []);
      const cur = (listRes.items ?? []).find((v) => v.id === vpnId);
      const msg = `VPN #${vpnId} 已启动（当前状态：${cur?.status ?? "running"}）`;
      setVpnStatusMsg({ ok: true, text: msg });
      toast.success(msg);
    } catch (err) {
      const errMsg = err instanceof Error ? err.message : "启动 VPN 失败";
      setVpnStatusMsg({ ok: false, text: `启动失败：${errMsg}` });
      toast.error(errMsg);
    } finally {
      setVpnStarting(false);
    }
  };

  const updateBenchmark = (patch: Partial<BenchmarkEvalConfig>) => {
    const cur: BenchmarkEvalConfig = input.benchmark ?? {
      enabled: true,
      time_limit_minutes: 120,
      max_active_challenges: 3,
      auto_submit: true,
    };
    onChange({ benchmark: { ...cur, ...patch } });
  };
  const resolvedInstanceId = instanceId ?? CHALLENGE_NEW_INSTANCE_ID;
  // 受控快照 ref：adapter 的读取与回填都经过它；props 更新时同步。
  const snapshotRef = React.useRef({ input, revision, recordId: resolvedInstanceId });
  snapshotRef.current = { input, revision, recordId: resolvedInstanceId };
  const onChangeRef = React.useRef(onChange);
  onChangeRef.current = onChange;
  // 回填次数：revision 尾号随本地回填推进，让 checkPatch 的冲突检测有快速信号。
  const localAppliesRef = React.useRef(0);
  const lastCommittedInputRef = React.useRef(input);

  // props.input 变化可能来自用户输入（onChange 回流）或外部加载（draft load）。
  // 用户输入回流时保持回填尾号；外部加载（整对象替换，含 source/origins 变化）时清零。
  if (input !== lastCommittedInputRef.current) {
    const externalLoad =
      input.checkpoints !== lastCommittedInputRef.current.checkpoints ||
      input.attachment_ids !== lastCommittedInputRef.current.attachment_ids ||
      input.source !== lastCommittedInputRef.current.source;
    if (externalLoad) localAppliesRef.current = 0;
    lastCommittedInputRef.current = input;
  }

  const adapter = React.useMemo<FormAdapter>(() => {
    return createChallengeAdapter(
      challengeFormTarget({
        pageKey: "challenge-create",
        instanceId: resolvedInstanceId,
        recordId: resolvedInstanceId === CHALLENGE_NEW_INSTANCE_ID ? undefined : resolvedInstanceId,
        label: instanceId ? `题目表单（草稿 ${instanceId}）` : "新建题目表单",
        route: instanceId ? `/ctf/challenges/new?draft=${encodeURIComponent(instanceId)}` : "/ctf/challenges/new",
      }),
      () => ({
        input: snapshotRef.current.input,
        // adapter revision = 服务端草稿版本 * 100 + 本地回填次数。
        revision: snapshotRef.current.revision * 100 + localAppliesRef.current,
        recordId: snapshotRef.current.recordId,
      }),
      (next) => {
        // 原子回填：把六个可写叶子里的变化作为 patch 抛给向导 reducer；
        // proposal 回填触发零业务写请求（保存仍由页面按钮显式发起）。
        localAppliesRef.current += 1;
        const prev = snapshotRef.current.input;
        const patch: Partial<ChallengeDraftInput> = {};
        for (const key of ["name", "description", "goal", "category", "difficulty", "connection_info"] as const) {
          if (next.input[key] !== prev[key]) patch[key] = next.input[key];
        }
        if (Object.keys(patch).length > 0) onChangeRef.current(patch);
      },
    );
  }, [resolvedInstanceId, instanceId]);

  useRegisterFormAdapter(adapter, 0);

  const field = (key: string): ChallengeDraftFieldOrigin | undefined => origins[key];
  const rule = (key: string) => rules.find((r) => r.field === key);
  const requiredMark = (key: string) => (rule(key)?.required ? <span className="text-destructive"> *</span> : null);

  React.useEffect(() => {
    onProbeValidity?.([]);
  }, [onProbeValidity]);

  return (
    <div className="grid gap-3">
      {/* 第一项：任务模式（决定下方表单字段差异） */}
      <div className="grid gap-3 md:grid-cols-2">
        <div className="grid min-w-0 gap-1.5">
          <Label>
            任务模式
            <OriginBadge origin={field("mode")} />
          </Label>
          <Select
            value={isBenchmark ? "benchmark" : input.mode}
            disabled={disabled}
            onValueChange={(v) => {
              if (v === "benchmark") {
                onChange({
                  mode: "solve",
                  verify_mode: "auto",
                  goal: input.goal === "拿到 flag" ? "完成本场无人评测并获取尽可能多的有效 flag" : input.goal,
                  benchmark: input.benchmark?.enabled
                    ? input.benchmark
                    : {
                        enabled: true,
                        adapter_id: 0,
                        account_id: 0,
                        preflight_url: "http://10.0.100.58",
                        time_limit_minutes: 120,
                        max_active_challenges: 3,
                        auto_submit: true,
                      },
                });
                return;
              }
              const mode = v === "coach" ? "coach" : "solve";
              // 自动验证只属于 solve；切到 coach 时回到人工提交；切出 benchmark 时关闭无人评测配置。
              onChange(
                mode === "coach"
                  ? { mode, verify_mode: "manual", benchmark: undefined }
                  : { mode, benchmark: undefined },
              );
            }}
          >
            <SelectTrigger className="w-full min-w-0">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="solve">solve（AI 自主解题）</SelectItem>
              <SelectItem value="benchmark">benchmark（Agent 无人评测 · 内置引擎）</SelectItem>
              <SelectItem value="coach">coach（指导选手）</SelectItem>
            </SelectContent>
          </Select>
        </div>
        {input.mode === "solve" && !isBenchmark ? (
          <div className="grid min-w-0 gap-1.5">
            <Label>
              flag 验证方式
              <OriginBadge origin={field("verify_mode")} />
            </Label>
            <Select
              value={input.verify_mode}
              disabled={disabled}
              onValueChange={(v) => onChange({ verify_mode: v === "auto" ? "auto" : "manual" })}
            >
              <SelectTrigger className="w-full min-w-0">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="manual">手动提交和验证</SelectItem>
                <SelectItem value="auto">AI 自动提交和验证（需平台支持 submit_flag）</SelectItem>
              </SelectContent>
            </Select>
            {input.verify_mode === "auto" ? (
              <p className="text-muted-foreground text-xs">
                AI 解出 flag 后将通过绑定平台的 submit_flag 自动提交并验证，请确保目标平台已配置 submit_flag。
              </p>
            ) : null}
          </div>
        ) : null}
        <FieldError message={errors.verify_mode} />
      </div>

      <div className="grid gap-1.5">
        <Label htmlFor="cc-name">
          {isBenchmark ? "评测任务名称" : "题目名称"}
          {requiredMark("name")}
          <OriginBadge origin={field("name")} />
        </Label>
        <Input
          id="cc-name"
          value={input.name}
          disabled={disabled}
          aria-invalid={Boolean(errors.name)}
          onChange={(e) => onChange({ name: e.target.value })}
          placeholder={isBenchmark ? "如 TSecBench-202612-本地评测" : "web-ssrf-01"}
        />
        <FieldError message={errors.name} />
      </div>

      {isBenchmark ? (
        <>
          <div
            className="flex flex-col gap-3 rounded-lg border border-primary/30 bg-primary/5 p-3.5"
            data-testid="benchmark-eval-config"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <p className="text-sm font-medium">Agent 无人评测配置（内置引擎 · TSecBench 本地评测）</p>
                <p className="text-muted-foreground text-xs">
                  仅使用平台内置 LLM 引擎或多策略赛马执行；凭据从加密账号注入进程环境变量，不落提示词与日志。
                </p>
              </div>
              <Badge variant="outline" className="text-[11px]">内置引擎专用</Badge>
            </div>
            <div className="grid gap-3 md:grid-cols-2">
              <div className="grid min-w-0 gap-1.5">
                <Label className="text-xs">平台适配器 *</Label>
                <Select
                  value={input.benchmark?.adapter_id ? String(input.benchmark.adapter_id) : ""}
                  disabled={disabled}
                  onValueChange={(v) => updateBenchmark({ adapter_id: Number(v) || 0 })}
                >
                  <SelectTrigger className="h-8 w-full min-w-0 text-xs">
                    <SelectValue placeholder="选择已配置的适配器（如 tsecbench-prompt）" />
                  </SelectTrigger>
                  <SelectContent>
                    {adapters.map((a) => (
                      <SelectItem key={a.id} value={String(a.id)}>
                        {a.label}（{a.key}）
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <FieldError message={errors.benchmark} />
              </div>
              <div className="grid min-w-0 gap-1.5">
                <div className="flex items-center justify-between gap-2">
                  <Label className="text-xs">绑定平台账号（注入 Token / BaseURL）</Label>
                  <button
                    type="button"
                    disabled={disabled}
                    onClick={() => setQuickAcctOpen((v) => !v)}
                    className="text-primary inline-flex items-center gap-0.5 text-[11px] hover:underline"
                  >
                    <Plus className="size-3" /> {quickAcctOpen ? "收起" : "快捷新建账号"}
                  </button>
                </div>
                <Select
                  value={input.benchmark?.account_id ? String(input.benchmark.account_id) : "none"}
                  disabled={disabled}
                  onValueChange={(v) => updateBenchmark({ account_id: v === "none" ? 0 : Number(v) || 0 })}
                >
                  <SelectTrigger className="h-8 w-full min-w-0 text-xs">
                    <SelectValue placeholder="可选：选择平台账号" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="none">不绑定（使用宿主机已有环境变量）</SelectItem>
                    {accounts.map((ac) => (
                      <SelectItem key={ac.id} value={String(ac.id)}>
                        {ac.label}（{ac.platform}）
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              {quickAcctOpen ? (
                <div className="grid gap-2 rounded-md border bg-background p-3 md:col-span-2">
                  <p className="text-xs font-medium">快捷新建平台账号（凭据加密保存，仅注入运行期环境变量）</p>
                  <div className="grid gap-2 md:grid-cols-3">
                    <Input
                      className="h-8 text-xs"
                      placeholder="账号名称（留空自动命名）"
                      value={quickAcctLabel}
                      disabled={quickAcctBusy}
                      onChange={(e) => setQuickAcctLabel(e.target.value)}
                    />
                    <Input
                      className="h-8 font-mono text-xs"
                      placeholder="BENCHMARK_BASE_URL"
                      value={quickAcctBaseURL}
                      disabled={quickAcctBusy}
                      onChange={(e) => setQuickAcctBaseURL(e.target.value)}
                    />
                    <Input
                      type="password"
                      className="h-8 font-mono text-xs"
                      placeholder="BENCHMARK_TOKEN *"
                      value={quickAcctToken}
                      disabled={quickAcctBusy}
                      onChange={(e) => setQuickAcctToken(e.target.value)}
                    />
                  </div>
                  <div className="flex items-center justify-end gap-2">
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      className="h-7 text-xs"
                      disabled={quickAcctBusy}
                      onClick={() => setQuickAcctOpen(false)}
                    >
                      取消
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      className="h-7 text-xs"
                      disabled={quickAcctBusy}
                      onClick={() => void handleQuickCreateAccount()}
                    >
                      {quickAcctBusy ? "创建中…" : "创建并选中"}
                    </Button>
                  </div>
                </div>
              ) : null}
              <div className="grid min-w-0 gap-1.5 md:col-span-2">
                <div className="flex items-center justify-between gap-2">
                  <Label className="text-xs">VPN 通道（OpenVPN / WireGuard）</Label>
                  <a
                    href="/ctf/platform"
                    target="_blank"
                    rel="noreferrer"
                    className="text-primary text-[11px] hover:underline"
                  >
                    管理/启停 VPN →
                  </a>
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <input
                    ref={vpnFileInputRef}
                    type="file"
                    accept=".ovpn,.conf,.txt"
                    className="hidden"
                    onChange={(e) => {
                      const f = e.target.files?.[0];
                      if (f) void handleBenchmarkVPNUpload(f);
                      e.target.value = "";
                    }}
                  />
                  <Select
                    value={input.benchmark?.vpn_connection_id ? String(input.benchmark.vpn_connection_id) : "host"}
                    disabled={disabled || vpnUploading}
                    onValueChange={(v) => updateBenchmark({ vpn_connection_id: v === "host" ? 0 : Number(v) || 0 })}
                  >
                    <SelectTrigger className="h-8 min-w-0 flex-1 overflow-hidden text-xs">
                      <SelectValue placeholder="使用宿主机已连 VPN（直连）" />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="host">使用宿主机已连 VPN（直连）</SelectItem>
                      {vpns.map((v) => (
                        <SelectItem key={v.id} value={String(v.id)}>
                          {v.label}（{v.kind || "vpn"} · {v.status}）
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="h-8 shrink-0 gap-1 px-2.5 text-xs"
                    disabled={disabled || vpnUploading || vpnStarting}
                    onClick={() => vpnFileInputRef.current?.click()}
                    title="从本地上传 .ovpn 或 .conf 配置文件"
                  >
                    <Upload className="size-3.5" /> {vpnUploading ? "上传中…" : "上传 .ovpn"}
                  </Button>
                  {(Number(input.benchmark?.vpn_connection_id) || 0) > 0 ? (
                    <Button
                      type="button"
                      size="sm"
                      variant="secondary"
                      className="h-8 shrink-0 px-2.5 text-xs"
                      disabled={disabled || vpnUploading || vpnStarting}
                      onClick={() => void handleBenchmarkVPNStart()}
                    >
                      {vpnStarting ? "启动中…" : "启动 VPN"}
                    </Button>
                  ) : null}
                </div>
                {vpnStatusMsg ? (
                  <p
                    className={
                      vpnStatusMsg.ok
                        ? "text-xs text-emerald-600 dark:text-emerald-400"
                        : "text-destructive text-xs"
                    }
                  >
                    {vpnStatusMsg.ok ? "✓ " : "✗ "}
                    {vpnStatusMsg.text}
                  </p>
                ) : null}
              </div>
              <div className="grid min-w-0 gap-1.5">
                <Label className="text-xs">VPN 联通预检 URL（可选）</Label>
                <Input
                  className="h-8 font-mono text-xs"
                  placeholder="如 http://10.0.100.58（启动前校验 status=ok）"
                  value={input.benchmark?.preflight_url ?? ""}
                  disabled={disabled}
                  onChange={(e) => updateBenchmark({ preflight_url: e.target.value })}
                />
              </div>
              <div className="grid grid-cols-2 gap-2">
                <div className="grid gap-1.5">
                  <Label className="text-xs">总时限（分钟）</Label>
                  <Input
                    type="number"
                    min={5}
                    max={1440}
                    className="h-8 text-xs"
                    value={input.benchmark?.time_limit_minutes ?? 120}
                    disabled={disabled}
                    onChange={(e) => updateBenchmark({ time_limit_minutes: Number(e.target.value) || 120 })}
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label className="text-xs">并发活跃题数上限</Label>
                  <Input
                    type="number"
                    min={1}
                    max={10}
                    className="h-8 text-xs"
                    value={input.benchmark?.max_active_challenges ?? 3}
                    disabled={disabled}
                    onChange={(e) => updateBenchmark({ max_active_challenges: Number(e.target.value) || 3 })}
                  />
                </div>
              </div>
            </div>
            <label className="flex items-center gap-2 text-xs">
              <Checkbox
                checked={!!input.benchmark?.auto_submit}
                disabled={disabled}
                onCheckedChange={(v) => updateBenchmark({ auto_submit: v === true })}
              />
              <span>授权 Agent 无人自动提交 Flag（获取 flag 后直接按平台接口提交并同步记录到候选池）</span>
            </label>
          </div>

          <div className="grid gap-1.5">
            <Label htmlFor="cc-goal">补充目标 / 备注（可选）</Label>
            <Input
              id="cc-goal"
              value={input.goal}
              disabled={disabled}
              onChange={(e) => onChange({ goal: e.target.value })}
              placeholder="如：优先攻克 web 简单题，注意每题完成后及时关闭容器"
            />
          </div>
        </>
      ) : (
        <>
          <div className="grid grid-cols-2 gap-3">
            <div className="grid gap-1.5">
              <Label>
                赛道
                <OriginBadge origin={field("category")} />
              </Label>
              <Select value={input.category} disabled={disabled} onValueChange={(v) => onChange({ category: v })}>
                <SelectTrigger className="w-full min-w-0">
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
              <Label>
                难度
                <OriginBadge origin={field("difficulty")} />
              </Label>
              <Select value={input.difficulty} disabled={disabled} onValueChange={(v) => onChange({ difficulty: v })}>
                <SelectTrigger className="w-full min-w-0">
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
            <Label htmlFor="cc-desc">
              题面
              {requiredMark("description")}
              <OriginBadge origin={field("description")} />
            </Label>
            <Textarea
              id="cc-desc"
              className="min-h-28"
              value={input.description}
              disabled={disabled}
              aria-invalid={Boolean(errors.description)}
              onChange={(e) => onChange({ description: e.target.value })}
              placeholder="粘贴 CTF 平台下发的题目描述"
            />
            <FieldError message={errors.description} />
          </div>

          <div className="grid gap-1.5">
            <Label htmlFor="cc-goal">
              目标
              <OriginBadge origin={field("goal")} />
            </Label>
            <Input
              id="cc-goal"
              value={input.goal}
              disabled={disabled}
              onChange={(e) => onChange({ goal: e.target.value })}
            />
          </div>

          <div className="grid gap-1.5">
            <Label htmlFor="cc-conn">
              容器 / 靶机地址
              <OriginBadge origin={field("connection_info")} />
            </Label>
            <Input
              id="cc-conn"
              value={input.connection_info}
              disabled={disabled}
              onChange={(e) => onChange({ connection_info: e.target.value })}
              placeholder="http://10.1.2.3:32768 或 nc 10.1.2.3 31337（端口形式请写成 10.1.2.3:31337）"
            />
            <p className="text-muted-foreground text-xs">
              {rule("connection_info")?.hint ?? "离线附件题可留空；填写时必须可解析"}
            </p>
            <FieldError message={errors.connection_info} />
          </div>
        </>
      )}
    </div>
  );
}
