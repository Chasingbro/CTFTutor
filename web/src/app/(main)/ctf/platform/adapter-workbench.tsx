"use client";

import * as React from "react";

import { FlaskConical, Plus, RefreshCw, ShieldCheck, Sparkles } from "lucide-react";
import { toast } from "sonner";

import {
  createPlatformSpecAdapter,
  type PlatformSpecEditable,
  platformSpecFormTarget,
} from "@/components/assistant/adapters/platform-spec-adapter";
import { useAssistant, useRegisterFormAdapter } from "@/components/assistant/assistant-provider";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";

import { type CredentialFieldDef, CredentialFields } from "./credential-fields";
import { Hint } from "./hint";

export interface AdapterSummary {
  id: number;
  key: string;
  label: string;
  kind: "preset" | "custom";
  provenance: "official" | "opensource" | "reverse-engineered" | "custom";
  capabilities: string[];
  unsupported: string[];
  status: string;
  last_error_code?: string;
  last_probe_at?: string | null;
}

interface ProbeStep {
  capability: string;
  method: string;
  url: string;
  http_status: number;
  raw_snippet: string;
  extracted?: Record<string, unknown>;
  err?: string;
}

interface ProbeReport {
  adapter_key: string;
  ok: boolean;
  steps: ProbeStep[];
}

const CAPS = ["list_collections", "list_challenges", "challenge_detail", "attachments", "submit_flag"] as const;
type Cap = (typeof CAPS)[number];

const CAP_LABELS: Record<Cap, string> = {
  list_collections: "集合/比赛列表",
  list_challenges: "题目列表",
  challenge_detail: "题目详情",
  attachments: "附件下载",
  submit_flag: "提交 flag",
};

const PROVENANCE: Record<string, { text: string; className: string }> = {
  official: { text: "官方", className: "bg-emerald-500/15 text-emerald-700 dark:text-emerald-400" },
  opensource: { text: "开源", className: "bg-sky-100 text-sky-800" },
  "reverse-engineered": { text: "逆向观察", className: "bg-amber-500/15 text-amber-700 dark:text-amber-400" },
  custom: { text: "自定义", className: "bg-muted text-muted-foreground" },
};

interface OpDraft {
  method: string;
  url: string;
  extract: string;
  evidence: string;
}

interface Draft {
  id: number | null;
  kind: string;
  key: string;
  label: string;
  provenance: string;
  base_url: string;
  authMode: string;
  header: string;
  prefix: string;
  creds: CredentialFieldDef[];
  ops: Record<string, OpDraft | null>;
  attachmentsMode: string;
  attachmentsEvidence: string;
  // 原始 spec：表单没覆盖的字段（body/envelope/item_map/pagination/sign…）原样往返。
  base: Record<string, unknown> | null;
}

function emptyDraft(): Draft {
  const ops: Record<string, OpDraft | null> = {};
  for (const c of CAPS) ops[c] = null;
  return {
    id: null,
    kind: "custom",
    key: "",
    label: "",
    provenance: "custom",
    base_url: "",
    authMode: "bearer",
    header: "",
    prefix: "",
    creds: [{ name: "api_token", label: "API Token", secret: true }],
    ops,
    attachmentsMode: "none",
    attachmentsEvidence: "",
    base: null,
  };
}

function buildSpec(d: Draft): Record<string, unknown> {
  const base = d.base ? (JSON.parse(JSON.stringify(d.base)) as Record<string, unknown>) : {};
  const baseAuth = (base.auth ?? {}) as Record<string, unknown>;
  const baseCaps = (base.capabilities ?? {}) as Record<string, unknown>;
  const capabilities: Record<string, unknown> = {};
  const evidence: Record<string, string> = { ...((base.evidence ?? {}) as Record<string, string>) };

  for (const c of CAPS) {
    if (c === "attachments") {
      if (d.attachmentsMode === "none") {
        capabilities[c] = null;
        delete evidence[c];
      } else {
        const prev = (baseCaps[c] ?? {}) as Record<string, unknown>;
        capabilities[c] = { ...prev, mode: d.attachmentsMode };
        if (d.attachmentsEvidence.trim()) evidence[c] = d.attachmentsEvidence.trim();
        else delete evidence[c];
      }
      continue;
    }
    const op = d.ops[c];
    if (!op?.url.trim()) {
      capabilities[c] = null;
      delete evidence[c];
      continue;
    }
    const prev = (baseCaps[c] ?? {}) as Record<string, unknown>;
    const next: Record<string, unknown> = { ...prev, method: op.method || "GET", url: op.url.trim() };
    if (op.extract.trim()) {
      try {
        next.extract = JSON.parse(op.extract);
      } catch {
        throw new Error(`${CAP_LABELS[c]} 的 extract 不是合法 JSON`);
      }
    } else {
      delete next.extract;
    }
    capabilities[c] = next;
    if (op.evidence.trim()) evidence[c] = op.evidence.trim();
    else delete evidence[c];
  }

  const extras = ((base.unsupported ?? []) as string[]).filter((x) => !(CAPS as readonly string[]).includes(x));
  const unsupported = [...extras, ...CAPS.filter((c) => capabilities[c] === null)];

  return {
    ...base,
    spec_version: 1,
    key: d.key.trim(),
    label: d.label.trim(),
    provenance: d.provenance,
    base_url: d.base_url.trim(),
    auth: {
      ...baseAuth,
      mode: d.authMode,
      header: d.header.trim(),
      prefix: d.prefix.trim(),
      credential_fields: d.creds.filter((f) => f.name.trim()),
    },
    capabilities,
    unsupported,
    evidence,
  };
}

function parseDraft(spec: Record<string, unknown>, summary: AdapterSummary): Draft {
  const d = emptyDraft();
  d.base = JSON.parse(JSON.stringify(spec));
  d.id = summary.id;
  d.kind = summary.kind;
  d.key = String(spec.key ?? "");
  d.label = String(spec.label ?? "");
  d.provenance = String(spec.provenance ?? "custom");
  d.base_url = String(spec.base_url ?? "");
  const auth = (spec.auth ?? {}) as Record<string, unknown>;
  d.authMode = String(auth.mode ?? "bearer");
  d.header = String(auth.header ?? "");
  d.prefix = String(auth.prefix ?? "");
  const fields = (auth.credential_fields ?? []) as CredentialFieldDef[];
  if (Array.isArray(fields) && fields.length > 0) d.creds = fields;
  const caps = (spec.capabilities ?? {}) as Record<string, unknown>;
  const evidence = (spec.evidence ?? {}) as Record<string, string>;
  for (const c of CAPS) {
    if (c === "attachments") {
      const a = caps[c] as Record<string, unknown> | null;
      d.attachmentsMode = a?.mode ? String(a.mode) : "none";
      d.attachmentsEvidence = evidence[c] ?? "";
      continue;
    }
    const op = caps[c] as Record<string, unknown> | null;
    if (!op) continue;
    d.ops[c] = {
      method: String(op.method ?? "GET"),
      url: String(op.url ?? ""),
      extract: op.extract ? JSON.stringify(op.extract, null, 2) : "",
      evidence: evidence[c] ?? "",
    };
  }
  return d;
}

/** 把 adapter 回填后的可编辑子集合并回完整 Draft；id/kind/base 等未涉及字段原样保留。 */
function mergeEditable(prev: Draft, editable: PlatformSpecEditable): Draft {
  return {
    ...prev,
    key: editable.key,
    label: editable.label,
    provenance: editable.provenance,
    base_url: editable.base_url,
    authMode: editable.authMode,
    header: editable.header,
    prefix: editable.prefix,
    creds: editable.creds,
    ops: editable.ops,
    attachmentsMode: editable.attachmentsMode,
    attachmentsEvidence: editable.attachmentsEvidence,
  };
}

export interface BoundAccountLite {
  id: number;
  label: string;
  platform: string;
  adapter_id?: number;
}

// 模块级单调递增：跨卸载/重挂载仍全局唯一，确保 instanceId 不复用旧值。
let nextAdapterInstanceSeq = 0;

// SFA-P6-02：侧栏打开时弹窗保持非模态共存——指针/焦点「外部」事件落在
// [data-assistant-sidebar] 内时不关弹窗、不把焦点抢回内容区（Escape 关闭不变）。
function preventDismissFromSidebar(e: { detail?: { originalEvent?: Event | null }; preventDefault(): void }) {
  const target = e.detail?.originalEvent?.target as Element | null;
  if (target?.closest?.("[data-assistant-sidebar]")) e.preventDefault();
}

export function AdapterSection({ accounts = [], onSaved }: { accounts?: BoundAccountLite[]; onSaved?: () => void }) {
  const [items, setItems] = React.useState<AdapterSummary[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [open, setOpen] = React.useState(false);
  // 由模块级 nextAdapterInstanceSeq 喂入：每次打开弹窗取新值，instanceId 跨挂载不复用，
  // 旧实例的晚到提案不会落到新开的表单上。
  const [instanceSeq, setInstanceSeq] = React.useState(0);
  const [draft, setDraft] = React.useState<Draft>(emptyDraft);
  const [errors, setErrors] = React.useState<string[]>([]);
  const [notes, setNotes] = React.useState<string[]>([]);
  const [busy, setBusy] = React.useState(false);
  const [report, setReport] = React.useState<ProbeReport | null>(null);
  const [probeCreds, setProbeCreds] = React.useState<Record<string, string>>({});
  const [probeBase, setProbeBase] = React.useState("");

  const { openAssistant, focusTarget, open: assistantOpen } = useAssistant();

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const res = await http<{ items: AdapterSummary[] }>("/platform/adapters");
      setItems(res.items ?? []);
    } catch {
      setItems([]);
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  // 侧栏副驾：把当前弹窗的 spec 草稿注册为 platform_adapter_spec 表单实例（模态层 layer 1）。
  // 回填只改本地 draft，保存/校验/体检仍由下方按钮显式发起，绝不自动触发。
  const draftRef = React.useRef(draft);
  draftRef.current = draft;
  const revisionRef = React.useRef(0);
  const instanceId = draft.id !== null ? `adapter-${draft.id}-${instanceSeq}` : `adapter-new-${instanceSeq}`;

  const adapter = React.useMemo(
    () =>
      createPlatformSpecAdapter(
        platformSpecFormTarget({
          pageKey: "ctf-platform-adapters",
          instanceId,
          recordId: draft.id !== null ? String(draft.id) : undefined,
          label: draft.id !== null ? `适配器配置 #${draft.id}` : "新建适配器",
          route: "/ctf/platform",
        }),
        () => ({ editable: draftRef.current, revision: revisionRef.current, recordId: instanceId }),
        (next) => {
          revisionRef.current = next.revision;
          setDraft((prev) => mergeEditable(prev, next.editable));
        },
      ),
    [instanceId, draft.id],
  );
  useRegisterFormAdapter(open ? adapter : null, 1);

  const openAssistantForThisForm = React.useCallback(() => {
    focusTarget(instanceId);
    openAssistant(instanceId);
  }, [focusTarget, openAssistant, instanceId]);

  async function openAdapter(a: AdapterSummary) {
    setErrors([]);
    setNotes([]);
    setReport(null);
    setProbeCreds({});
    try {
      const res = await http<{ adapter: AdapterSummary; spec: Record<string, unknown> }>(`/platform/adapters/${a.id}`);
      setInstanceSeq(++nextAdapterInstanceSeq);
      setDraft(parseDraft(res.spec ?? {}, res.adapter ?? a));
      setProbeBase(String(res.spec?.base_url ?? ""));
      setOpen(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "读取适配器失败");
    }
  }

  function openBlank() {
    setInstanceSeq(++nextAdapterInstanceSeq);
    setDraft(emptyDraft());
    setErrors([]);
    setNotes([]);
    setReport(null);
    setProbeCreds({});
    setProbeBase("");
    setOpen(true);
  }

  async function validate() {
    setBusy(true);
    setErrors([]);
    try {
      const spec = buildSpec(draft);
      const res = await http<{ errors: string[] }>("/platform/adapters/validate", {
        method: "POST",
        body: JSON.stringify({ spec }),
      });
      setErrors(res.errors ?? []);
      if ((res.errors ?? []).length === 0) toast.success("校验通过");
    } catch (err) {
      setErrors([err instanceof Error ? err.message : "校验失败"]);
    } finally {
      setBusy(false);
    }
  }

  const boundAccounts = React.useMemo(() => {
    if (!draft.id) return [];
    return accounts.filter((a) => (a.adapter_id ? a.adapter_id === draft.id : a.platform === draft.key));
  }, [accounts, draft.id, draft.key]);

  async function save() {
    if (draft.id && boundAccounts.length > 0) {
      const names = boundAccounts.map((a) => a.label).join("、");
      if (
        !window.confirm(
          `此模板为共享模板，当前影响 ${boundAccounts.length} 个账号（${names}）。修改目标地址将被后端拒绝；确定保存配置更改吗？`,
        )
      ) {
        return;
      }
    }
    setBusy(true);
    setErrors([]);
    try {
      const spec = buildSpec(draft);
      if (draft.id) {
        await http(`/platform/adapters/${draft.id}`, {
          method: "PUT",
          body: JSON.stringify({ label: draft.label.trim(), spec }),
        });
      } else {
        await http("/platform/adapters", {
          method: "POST",
          body: JSON.stringify({
            key: draft.key.trim(),
            label: draft.label.trim(),
            kind: "custom",
            provenance: draft.provenance,
            spec,
          }),
        });
      }
      toast.success("已保存");
      setProbeCreds({});
      setReport(null);
      setOpen(false);
      await load();
      onSaved?.();
    } catch (err) {
      setErrors([err instanceof Error ? err.message : "保存失败"]);
    } finally {
      setBusy(false);
    }
  }

  async function probe() {
    if (!draft.id) {
      toast.error("先保存适配器再体检");
      return;
    }
    setBusy(true);
    setReport(null);
    try {
      const res = await http<{ report: ProbeReport }>(`/platform/adapters/${draft.id}/probe`, {
        method: "POST",
        body: JSON.stringify({ base_url: probeBase.trim(), credentials: probeCreds }),
      });
      setReport(res.report);
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "体检失败");
    } finally {
      setBusy(false);
    }
  }

  async function remove(a: AdapterSummary) {
    if (!window.confirm(`删除自定义适配器「${a.label}」？`)) return;
    try {
      await http(`/platform/adapters/${a.id}`, { method: "DELETE" });
      toast.success("已删除");
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "删除失败");
    }
  }

  const secretFields = draft.creds.filter((f) => f.secret);

  return (
    <Card className="flex flex-col gap-3 p-4" data-testid="adapter-section">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2 text-sm font-medium">
          <ShieldCheck className="size-4" /> 平台接口与认证（共享模板）
          <Hint text="凭据永不回显" example="「逆向观察」预设接入前核对服务条款" />
        </div>
        <div className="flex items-center gap-2">
          <Button size="sm" variant="outline" onClick={() => void load()} disabled={loading}>
            <RefreshCw className="size-4" /> 刷新
          </Button>
          <Button size="sm" onClick={openBlank} data-testid="adapter-new">
            <Plus className="size-4" /> 新建
          </Button>
        </div>
      </div>
      <div className="grid gap-2 md:grid-cols-2 xl:grid-cols-3">
        {items.map((a) => {
          const pv = PROVENANCE[a.provenance] ?? PROVENANCE.custom;
          return (
            <button
              key={a.id}
              type="button"
              data-testid={`adapter-card-${a.key}`}
              className="hover:bg-accent flex flex-col gap-1 rounded-md border p-3 text-left"
              onClick={() => void openAdapter(a)}
            >
              <div className="flex items-center justify-between gap-2">
                <span className="truncate text-sm font-medium">{a.label}</span>
                <Badge className={pv.className}>{pv.text}</Badge>
              </div>
              <div className="text-muted-foreground flex items-center gap-2 text-xs">
                <code>{a.key}</code>
                <span>{a.kind === "preset" ? "预设" : "自定义"}</span>
                <span>· {a.status === "ok" ? "可用" : a.status === "error" ? "异常" : "未验证"}</span>
              </div>
              <div className="text-muted-foreground text-xs">
                支持 {a.capabilities.length} 项 / 不支持 {a.unsupported.length} 项
              </div>
            </button>
          );
        })}
        {!loading && items.length === 0 && <div className="text-muted-foreground text-xs">尚未加载到适配器</div>}
      </div>

      {/* SFA-P6-02：侧栏打开时关闭 Radix 模态焦点陷阱（modal=false），否则
          FocusScope 把键盘焦点锁在弹窗内，点侧栏输入框无法获得焦点、无法输入。 */}
      <Dialog
        open={open}
        modal={!assistantOpen}
        onOpenChange={(next) => {
          setOpen(next);
          if (!next) {
            setProbeCreds({});
            setReport(null);
          }
        }}
      >
        <DialogContent
          className="max-h-[85vh] max-w-3xl overflow-y-auto"
          onPointerDownOutside={preventDismissFromSidebar}
          onFocusOutside={preventDismissFromSidebar}
          onInteractOutside={preventDismissFromSidebar}
        >
          <DialogHeader>
            <DialogTitle>{draft.id ? "适配器配置（共享模板）" : "新建适配器"}</DialogTitle>
            <DialogDescription>
              一份 spec 描述「这个平台怎么调」。每个启用的能力都必须给出文档原文摘录，否则保存会被拒。
            </DialogDescription>
          </DialogHeader>

          {draft.id && boundAccounts.length > 0 ? (
            <div
              className="rounded-md border border-amber-500/40 bg-amber-500/10 p-2.5 text-xs"
              data-testid="adapter-bound-accounts-notice"
            >
              <strong>共享模板范围：</strong>当前绑定了 {boundAccounts.length} 个账号（
              {boundAccounts.map((a) => a.label).join("、")}
              ）。为保护已保存凭据，后端禁止修改模板目标地址（base_url 或能力
              URL）；如需切换地址，请新建模板或修改单个账号地址。
            </div>
          ) : null}

          <div className="bg-muted/40 flex flex-wrap items-center justify-between gap-2 rounded-md p-3">
            <p className="text-muted-foreground text-xs">
              用侧栏副驾整理平台文档：提案逐字段审核后只回填到本表单草稿，不会自动保存、校验或点击体检。
            </p>
            <Button
              size="sm"
              variant="outline"
              type="button"
              onClick={openAssistantForThisForm}
              data-testid="adapter-ai-fill"
            >
              <Sparkles className="size-4" /> 让 AI 帮填
            </Button>
          </div>

          <div className="grid gap-2 md:grid-cols-2">
            <label className="flex flex-col gap-1">
              <span className="text-muted-foreground text-xs">key</span>
              <Input
                value={draft.key}
                onChange={(e) => setDraft({ ...draft, key: e.target.value })}
                disabled={!!draft.id}
              />
            </label>
            <label className="flex flex-col gap-1">
              <span className="text-muted-foreground text-xs">展示名</span>
              <Input value={draft.label} onChange={(e) => setDraft({ ...draft, label: e.target.value })} />
            </label>
            <label className="flex flex-col gap-1">
              <span className="text-muted-foreground text-xs">来源</span>
              <Select value={draft.provenance} onValueChange={(v) => setDraft({ ...draft, provenance: v })}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="official">官方</SelectItem>
                  <SelectItem value="opensource">开源</SelectItem>
                  <SelectItem value="reverse-engineered">逆向观察</SelectItem>
                  <SelectItem value="custom">自定义</SelectItem>
                </SelectContent>
              </Select>
            </label>
            <label className="flex flex-col gap-1">
              <span className="text-muted-foreground flex items-center gap-1 text-xs">
                base_url <Hint text="可留空，账号里填" example="http://127.0.0.1:8000" />
              </span>
              <Input value={draft.base_url} onChange={(e) => setDraft({ ...draft, base_url: e.target.value })} />
            </label>
          </div>

          <div className="flex flex-col gap-2">
            <span className="flex items-center gap-1 text-xs font-medium">
              认证 <Hint text="secret 字段用 ! 前缀" example="api_token,!secret" />
            </span>
            <div className="grid gap-2 md:grid-cols-3">
              <Select value={draft.authMode} onValueChange={(v) => setDraft({ ...draft, authMode: v })}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="bearer">bearer</SelectItem>
                  <SelectItem value="token-prefix">token-prefix</SelectItem>
                  <SelectItem value="custom-header">custom-header</SelectItem>
                  <SelectItem value="cookie-csrf">cookie-csrf</SelectItem>
                  <SelectItem value="signed-query">signed-query</SelectItem>
                  <SelectItem value="none">none</SelectItem>
                </SelectContent>
              </Select>
              <Input
                placeholder="header（如 Authorization）"
                value={draft.header}
                onChange={(e) => setDraft({ ...draft, header: e.target.value })}
              />
              <Input
                placeholder="prefix（token-prefix 用，如 Token）"
                value={draft.prefix}
                onChange={(e) => setDraft({ ...draft, prefix: e.target.value })}
              />
            </div>
            <Input
              placeholder="凭据字段名（逗号分隔）"
              defaultValue={draft.creds.map((f) => (f.secret ? `!${f.name}` : f.name)).join(",")}
              onBlur={(e) => {
                const prev = new Map(draft.creds.map((f) => [f.name, f]));
                const creds = e.target.value
                  .split(",")
                  .map((s) => s.trim())
                  .filter(Boolean)
                  .map((s) =>
                    s.startsWith("!")
                      ? {
                          ...(prev.get(s.slice(1)) ?? {}),
                          name: s.slice(1),
                          label: prev.get(s.slice(1))?.label ?? s.slice(1),
                          secret: true,
                        }
                      : { ...(prev.get(s) ?? {}), name: s, label: prev.get(s)?.label ?? s, secret: false },
                  );
                setDraft({ ...draft, creds: creds.length ? creds : draft.creds });
              }}
            />
          </div>

          <div className="flex flex-col gap-3">
            <span className="flex items-center gap-1 text-xs font-medium">
              能力 <Hint text="关闭的进 unsupported" example="每个启用能力须附文档摘录" />
            </span>
            {CAPS.map((c) => {
              if (c === "attachments") {
                return (
                  <div key={c} className="rounded-md border p-3">
                    <div className="flex items-center justify-between">
                      <span className="text-sm">{CAP_LABELS[c]}</span>
                      <Select
                        value={draft.attachmentsMode}
                        onValueChange={(v) => setDraft({ ...draft, attachmentsMode: v })}
                      >
                        <SelectTrigger className="w-40">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="none">不支持</SelectItem>
                          <SelectItem value="direct_url">direct_url</SelectItem>
                          <SelectItem value="signed_url">signed_url</SelectItem>
                        </SelectContent>
                      </Select>
                    </div>
                    {draft.attachmentsMode !== "none" && (
                      <Input
                        placeholder="文档原文摘录（≥20 字符，必填）"
                        value={draft.attachmentsEvidence}
                        onChange={(e) => setDraft({ ...draft, attachmentsEvidence: e.target.value })}
                      />
                    )}
                  </div>
                );
              }
              const op = draft.ops[c];
              return (
                <div key={c} className="flex flex-col gap-2 rounded-md border p-3">
                  <div className="flex items-center justify-between">
                    <span className="text-sm">{CAP_LABELS[c]}</span>
                    <Switch
                      checked={!!op}
                      onCheckedChange={(v) =>
                        setDraft({
                          ...draft,
                          ops: {
                            ...draft.ops,
                            [c]: v ? { method: "GET", url: "{{base_url}}/", extract: "", evidence: "" } : null,
                          },
                        })
                      }
                    />
                  </div>
                  {op && (
                    <>
                      <div className="grid gap-2 md:grid-cols-4">
                        <Select
                          value={op.method}
                          onValueChange={(v) =>
                            setDraft({ ...draft, ops: { ...draft.ops, [c]: { ...op, method: v } } })
                          }
                        >
                          <SelectTrigger>
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectItem value="GET">GET</SelectItem>
                            <SelectItem value="POST">POST</SelectItem>
                            <SelectItem value="PUT">PUT</SelectItem>
                            <SelectItem value="DELETE">DELETE</SelectItem>
                          </SelectContent>
                        </Select>
                        <Input
                          className="md:col-span-3"
                          placeholder="{{base_url}}/api/…"
                          value={op.url}
                          onChange={(e) =>
                            setDraft({ ...draft, ops: { ...draft.ops, [c]: { ...op, url: e.target.value } } })
                          }
                        />
                      </div>
                      <Textarea
                        className="min-h-16 font-mono text-xs"
                        placeholder='extract JSON，如 {"items": "$.data"}'
                        value={op.extract}
                        onChange={(e) =>
                          setDraft({ ...draft, ops: { ...draft.ops, [c]: { ...op, extract: e.target.value } } })
                        }
                      />
                      <Input
                        placeholder="文档原文摘录（≥20 字符，必填）"
                        value={op.evidence}
                        onChange={(e) =>
                          setDraft({ ...draft, ops: { ...draft.ops, [c]: { ...op, evidence: e.target.value } } })
                        }
                      />
                    </>
                  )}
                </div>
              );
            })}
          </div>

          {errors.length > 0 && (
            <div
              className="rounded-md border border-red-500/40 bg-red-500/10 p-3 text-xs text-red-800 dark:text-red-300"
              data-testid="adapter-errors"
            >
              <div className="mb-1 font-medium">校验未通过（{errors.length}）</div>
              <ul className="list-disc pl-4">
                {errors.map((e) => (
                  <li key={e}>{e}</li>
                ))}
              </ul>
            </div>
          )}
          {notes.length > 0 && (
            <div className="rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-900 dark:text-amber-300">
              {notes.map((n) => (
                <div key={n}>{n}</div>
              ))}
            </div>
          )}

          <div className="flex flex-wrap items-center gap-2">
            <Button
              size="sm"
              variant="outline"
              onClick={() => void validate()}
              disabled={busy}
              data-testid="adapter-validate"
            >
              校验
            </Button>
            {draft.kind === "preset" ? (
              <Button
                size="sm"
                data-testid="adapter-copy"
                onClick={() => {
                  setDraft({
                    ...draft,
                    id: null,
                    kind: "custom",
                    key: `${draft.key}-copy`,
                    label: `${draft.label}（副本）`,
                  });
                  setNotes(["已复制为自定义：保存后得到一份可编辑的副本，预设本身保持只读"]);
                }}
              >
                复制为自定义
              </Button>
            ) : (
              <Button
                size="sm"
                onClick={() => void save()}
                disabled={busy || errors.length > 0}
                title={errors.length > 0 ? "先修掉校验错误再保存" : undefined}
                data-testid="adapter-save"
              >
                保存
              </Button>
            )}
            {draft.id !== null && (
              <Button
                size="sm"
                variant="outline"
                onClick={() => void probe()}
                disabled={busy}
                data-testid="adapter-probe"
              >
                <FlaskConical className="size-4" /> 体检
              </Button>
            )}
          </div>

          {draft.id !== null && (
            <div className="flex flex-col gap-2 rounded-md border p-3">
              <span className="flex items-center gap-1 text-xs font-medium">
                体检 <Hint text="真实凭据只读请求" example="结果不落库" />
              </span>
              <Input
                placeholder="base_url（如 http://127.0.0.1:8000）"
                value={probeBase}
                onChange={(e) => setProbeBase(e.target.value)}
              />
              <CredentialFields fields={secretFields} value={probeCreds} onChange={setProbeCreds} />
            </div>
          )}

          {report && (
            <div className="flex flex-col gap-2" data-testid="adapter-report">
              <div
                className={`text-xs font-medium ${report.ok ? "text-emerald-600 dark:text-emerald-400" : "text-red-600 dark:text-red-400"}`}
              >
                {report.ok ? "体检通过" : "体检未通过"}
              </div>
              {report.steps.map((st) => (
                <div key={st.capability} className="grid gap-2 md:grid-cols-2">
                  <div>
                    <div className="text-muted-foreground mb-1 text-xs">
                      原始响应（{st.method} {st.capability} · HTTP {st.http_status}）
                    </div>
                    <pre className="max-h-40 overflow-auto rounded bg-muted p-2 text-xs" data-testid="probe-raw">
                      {st.raw_snippet || "(空)"}
                    </pre>
                  </div>
                  <div>
                    <div className="text-muted-foreground mb-1 text-xs">提取值</div>
                    <pre className="max-h-40 overflow-auto rounded bg-muted p-2 text-xs" data-testid="probe-extracted">
                      {JSON.stringify(st.extracted ?? {}, null, 2)}
                    </pre>
                    {st.err && <div className="mt-1 text-xs text-red-600 dark:text-red-400">{st.err}</div>}
                  </div>
                </div>
              ))}
            </div>
          )}

          {draft.kind === "preset" && (
            <p className="text-muted-foreground flex items-center gap-1 text-xs">
              预设只读 <Hint text="升级会被内置覆盖" example="要改先「复制为自定义」" />
            </p>
          )}

          {draft.kind === "custom" && draft.id !== null && (
            <div>
              <Button
                size="sm"
                variant="destructive"
                onClick={() => void remove({ id: draft.id!, key: draft.key, label: draft.label } as AdapterSummary)}
              >
                删除这个适配器
              </Button>
            </div>
          )}
        </DialogContent>
      </Dialog>
    </Card>
  );
}
