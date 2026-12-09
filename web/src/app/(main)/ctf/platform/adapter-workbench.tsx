"use client";

import * as React from "react";

import { Download, FileText, FlaskConical, Globe, Loader2, Plus, RefreshCw, ShieldCheck, Sparkles, Upload } from "lucide-react";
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
  integrationMode: "api" | "sdk" | "prompt";
  base_url: string;
  authMode: string;
  header: string;
  prefix: string;
  creds: CredentialFieldDef[];
  sdkRuntime: string;
  sdkPackage: string;
  sdkInstallHint: string;
  sdkEntrypoint: string;
  sdkEnvMap: string;
  sdkCommands: string;
  promptSystemTemplate: string;
  promptDocPath: string;
  promptWorkflowSteps: string;
  promptSubmitInstruction: string;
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
    integrationMode: "api",
    base_url: "",
    authMode: "bearer",
    header: "",
    prefix: "",
    creds: [{ name: "api_token", label: "API Token", secret: true }],
    sdkRuntime: "python",
    sdkPackage: "",
    sdkInstallHint: "",
    sdkEntrypoint: "",
    sdkEnvMap: '{\n  "BENCHMARK_TOKEN": "credential:api_token",\n  "BENCHMARK_BASE_URL": "{{base_url}}"\n}',
    sdkCommands: '{\n  "list_challenges": "",\n  "submit_flag": ""\n}',
    promptSystemTemplate: "",
    promptDocPath: "",
    promptWorkflowSteps: "",
    promptSubmitInstruction: "",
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

  const out: Record<string, unknown> = {
    ...base,
    spec_version: 1,
    key: d.key.trim(),
    label: d.label.trim(),
    provenance: d.provenance,
    integration_mode: d.integrationMode,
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

  if (d.integrationMode === "sdk") {
    let envMap: Record<string, string> = {};
    let commands: Record<string, string> = {};
    if (d.sdkEnvMap.trim()) {
      try {
        envMap = JSON.parse(d.sdkEnvMap);
      } catch {
        throw new Error("SDK env_map 不是合法 JSON");
      }
    }
    if (d.sdkCommands.trim()) {
      try {
        commands = JSON.parse(d.sdkCommands);
      } catch {
        throw new Error("SDK commands 不是合法 JSON");
      }
    }
    out.sdk = {
      runtime: d.sdkRuntime || "python",
      package: d.sdkPackage.trim(),
      install_hint: d.sdkInstallHint.trim(),
      entrypoint: d.sdkEntrypoint.trim(),
      env_map: envMap,
      commands,
    };
    delete out.prompt;
  } else if (d.integrationMode === "prompt") {
    out.prompt = {
      system_template: d.promptSystemTemplate.trim(),
      doc_path: d.promptDocPath.trim(),
      workflow_steps: d.promptWorkflowSteps
        .split(/\r?\n/)
        .map((x) => x.trim())
        .filter(Boolean),
      env_vars: d.creds.filter((f) => f.name.trim()),
      submit_instruction: d.promptSubmitInstruction.trim(),
    };
    delete out.sdk;
  } else {
    delete out.sdk;
    delete out.prompt;
  }

  return out;
}

function parseDraft(spec: Record<string, unknown>, summary: AdapterSummary): Draft {
  const d = emptyDraft();
  d.base = JSON.parse(JSON.stringify(spec));
  d.id = summary.id;
  d.kind = summary.kind;
  d.key = String(spec.key ?? "");
  d.label = String(spec.label ?? "");
  d.provenance = String(spec.provenance ?? "custom");
  const mode = String(spec.integration_mode ?? "api");
  d.integrationMode = mode === "sdk" || mode === "prompt" ? mode : "api";
  d.base_url = String(spec.base_url ?? "");
  const auth = (spec.auth ?? {}) as Record<string, unknown>;
  d.authMode = String(auth.mode ?? "bearer");
  d.header = String(auth.header ?? "");
  d.prefix = String(auth.prefix ?? "");
  const fields = (auth.credential_fields ?? []) as CredentialFieldDef[];
  if (Array.isArray(fields) && fields.length > 0) d.creds = fields;
  const sdk = (spec.sdk ?? null) as Record<string, unknown> | null;
  if (sdk) {
    d.sdkRuntime = String(sdk.runtime ?? "python");
    d.sdkPackage = String(sdk.package ?? "");
    d.sdkInstallHint = String(sdk.install_hint ?? "");
    d.sdkEntrypoint = String(sdk.entrypoint ?? "");
    d.sdkEnvMap = sdk.env_map ? JSON.stringify(sdk.env_map, null, 2) : "{}";
    d.sdkCommands = sdk.commands ? JSON.stringify(sdk.commands, null, 2) : "{}";
  }
  const prompt = (spec.prompt ?? null) as Record<string, unknown> | null;
  if (prompt) {
    d.promptSystemTemplate = String(prompt.system_template ?? "");
    d.promptDocPath = String(prompt.doc_path ?? "");
    const steps = prompt.workflow_steps;
    d.promptWorkflowSteps = Array.isArray(steps) ? steps.map(String).join("\n") : "";
    d.promptSubmitInstruction = String(prompt.submit_instruction ?? "");
    const evs = prompt.env_vars as CredentialFieldDef[] | undefined;
    if (Array.isArray(evs) && evs.length > 0 && d.integrationMode === "prompt") d.creds = evs;
  }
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

  // AI 三源智能解析（自然语言 / 导入 .md / 在线文档 URL）
  const [aiSourceOpen, setAiSourceOpen] = React.useState(false);
  const [aiText, setAiText] = React.useState("");
  const [aiDocs, setAiDocs] = React.useState("");
  const [aiDocName, setAiDocName] = React.useState("");
  const [aiDocUrl, setAiDocUrl] = React.useState("");
  const [aiGenerating, setAiGenerating] = React.useState(false);
  const mdInputRef = React.useRef<HTMLInputElement | null>(null);

  // 快速导入连接器弹窗
  const [importOpen, setImportOpen] = React.useState(false);
  const [importText, setImportText] = React.useState("");
  const [importKeyOverride, setImportKeyOverride] = React.useState("");
  const [importOverwrite, setImportOverwrite] = React.useState(false);
  const [importBusy, setImportBusy] = React.useState(false);
  const importFileRef = React.useRef<HTMLInputElement | null>(null);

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
      if (draft.id === a.id) setOpen(false);
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "删除失败");
    }
  }

  async function generateFromSource() {
    if (!aiText.trim() && !aiDocs.trim() && !aiDocUrl.trim()) {
      toast.error("请至少填写自然语言说明、导入 .md 文件或输入在线文档 URL");
      return;
    }
    setAiGenerating(true);
    setErrors([]);
    setNotes([]);
    try {
      const res = await http<{
        draft: Record<string, unknown>;
        raw_spec?: Record<string, unknown>;
        notes?: string[];
        errors?: string[];
      }>("/platform/adapters/suggest", {
        method: "POST",
        body: JSON.stringify({
          integration_mode: draft.integrationMode,
          text: aiText,
          docs: aiDocs,
          doc_url: aiDocUrl,
        }),
      });
      const specObj = (res.draft ?? res.raw_spec ?? {}) as Record<string, unknown>;
      if (!specObj.integration_mode) {
        specObj.integration_mode = draft.integrationMode;
      }
      const next = parseDraft(specObj, {
        id: draft.id ?? 0,
        key: String(specObj.key ?? draft.key),
        label: String(specObj.label ?? draft.label),
        kind: "custom",
        provenance: "custom",
        capabilities: [],
        unsupported: [],
        status: "unverified",
      });
      next.id = draft.id;
      next.kind = draft.kind === "preset" ? "custom" : draft.kind;
      setDraft(next);
      setNotes(res.notes ?? []);
      setErrors(res.errors ?? []);
      toast.success("已按所选模式生成适配器草稿，请核对后保存");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "AI 生成失败");
    } finally {
      setAiGenerating(false);
    }
  }

  async function exportAdapter(id: number, key: string) {
    try {
      const res = await http<{ bundle: Record<string, unknown>; notes?: string[] }>(
        `/platform/adapters/${id}/export`,
      );
      const blob = new Blob([JSON.stringify(res.bundle, null, 2)], { type: "application/json;charset=utf-8" });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = `${key || "adapter"}.connector.json`;
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
      const stripped = res.notes?.length ?? 0;
      toast.success(
        stripped > 0
          ? `已导出连接器（已自动剥离 ${stripped} 项敏感字段，不含任何 token）`
          : "已导出连接器（不含任何 token 或敏感凭证）",
      );
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "导出失败");
    }
  }

  async function importConnector() {
    if (!importText.trim()) {
      toast.error("请先上传 .json 文件或粘贴连接器内容");
      return;
    }
    let parsedBundle: unknown;
    try {
      parsedBundle = JSON.parse(importText);
    } catch {
      toast.error("连接器内容不是合法 JSON");
      return;
    }
    setImportBusy(true);
    try {
      const res = await http<{ id: number; key: string; notes?: string[]; overwritten?: boolean }>(
        "/platform/adapters/import",
        {
          method: "POST",
          body: JSON.stringify({
            bundle: parsedBundle,
            key_override: importKeyOverride.trim(),
            overwrite: importOverwrite,
          }),
        },
      );
      toast.success(res.overwritten ? `已覆盖更新连接器 ${res.key}` : `已快速导入连接器 ${res.key}`);
      setImportOpen(false);
      setImportText("");
      setImportKeyOverride("");
      await load();
      onSaved?.();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "导入失败");
    } finally {
      setImportBusy(false);
    }
  }

  const secretFields = draft.creds.filter((f) => f.secret);

  return (
    <Card className="flex flex-col gap-3 p-4" data-testid="adapter-section">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2 text-sm font-medium">
          <ShieldCheck className="size-4" /> 平台接口与认证（统一标准模板）
          <Hint
            text="所有平台配置统一为标准 Spec 存储与执行；文档/Prompt/OpenAPI/SDK 仅作为配置导入来源标注。"
            example="一次性评测 Token 与临时 .ovpn 请在「发起无人评测」中绑定，无需落库到可复用层。"
          />
        </div>
        <div className="flex items-center gap-2">
          <Button size="sm" variant="outline" onClick={() => setImportOpen(true)} data-testid="adapter-import">
            <Upload className="size-4" /> 快速导入
          </Button>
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
          const srcRaw = (a as unknown as { config_source?: string }).config_source || (a.kind === "preset" ? "preset" : "manual");
          const srcLabel =
            srcRaw === "preset"
              ? "官方预设"
              : srcRaw === "openapi"
                ? "OpenAPI 导入"
                : srcRaw === "doc"
                  ? "文档解析"
                  : srcRaw === "prompt"
                    ? "Prompt 提取"
                    : srcRaw === "sdk"
                      ? "SDK 解析"
                      : "手动配置";
          const authMode = (a as unknown as { auth_mode?: string }).auth_mode;
          return (
            <button
              key={a.id}
              type="button"
              data-testid={`adapter-card-${a.key}`}
              className="hover:bg-accent flex flex-col gap-1.5 rounded-md border p-3 text-left transition-colors"
              onClick={() => void openAdapter(a)}
            >
              <div className="flex items-center justify-between gap-2">
                <span className="truncate text-sm font-medium">{a.label}</span>
                <Badge className={pv.className}>{pv.text}</Badge>
              </div>
              <div className="text-muted-foreground flex flex-wrap items-center gap-1.5 text-xs">
                <code>{a.key}</code>
                <Badge variant="outline" className="h-4 px-1.5 text-[10px] font-normal">
                  来源：{srcLabel}
                </Badge>
                {authMode ? (
                  <span className="text-[11px]">· 认证 {authMode}</span>
                ) : null}
              </div>
              <div className="text-muted-foreground flex items-center justify-between text-xs">
                <span>已配置能力 {(a.capabilities ?? []).length} 项</span>
                <span>{a.status === "ok" ? "● 可用" : a.status === "error" ? "● 异常" : "○ 未验证"}</span>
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
          className="max-h-[88vh] w-[75vw] max-w-3xl sm:max-w-3xl overflow-y-auto"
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

          <div className="bg-muted/40 flex flex-col gap-2 rounded-md border p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <p className="text-muted-foreground text-xs">
                支持导入 <strong>.md 文档</strong>、<strong>在线文档 URL</strong> 或 <strong>自然语言</strong> 自动生成 API / SDK / 提示词 适配器草稿。
              </p>
              <div className="flex items-center gap-1.5">
                <Button
                  size="sm"
                  variant={aiSourceOpen ? "secondary" : "outline"}
                  type="button"
                  onClick={() => setAiSourceOpen((v) => !v)}
                >
                  <FileText className="size-3.5" /> {aiSourceOpen ? "收起文档解析" : "MD / URL / 自然语言解析"}
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  type="button"
                  onClick={openAssistantForThisForm}
                  data-testid="adapter-ai-fill"
                >
                  <Sparkles className="size-3.5" /> 助手对话
                </Button>
              </div>
            </div>

            {aiSourceOpen ? (
              <div className="flex flex-col gap-2 rounded-md border bg-background p-2.5 text-xs">
                <div className="flex flex-wrap items-center gap-2">
                  <input
                    ref={mdInputRef}
                    type="file"
                    accept=".md,.markdown,.txt"
                    className="hidden"
                    onChange={(e) => {
                      const file = e.target.files?.[0];
                      if (!file) return;
                      setAiDocName(file.name);
                      void file.text().then((txt) => setAiDocs(txt.slice(0, 64 * 1024)));
                      e.target.value = "";
                    }}
                  />
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="h-7 gap-1 px-2.5 text-xs"
                    onClick={() => mdInputRef.current?.click()}
                  >
                    <Upload className="size-3" /> 导入 .md 文件
                  </Button>
                  {aiDocName ? (
                    <Badge variant="secondary" className="text-[10px]">
                      已载入：{aiDocName}（{aiDocs.length} 字符）
                    </Badge>
                  ) : null}
                  <div className="flex min-w-[220px] flex-1 items-center gap-1.5">
                    <Globe className="size-3.5 shrink-0 text-muted-foreground" />
                    <Input
                      className="h-7 text-xs"
                      placeholder="或粘贴在线文档 URL（如 https://tsecbench.zc.tencent.com/#integration）"
                      value={aiDocUrl}
                      onChange={(e) => setAiDocUrl(e.target.value)}
                    />
                  </div>
                </div>
                <Textarea
                  rows={3}
                  className="text-xs"
                  placeholder="自然语言说明（可选，例如：参考 TSecBench 用提示词接入，读取 /opt/bench/TSecBench-Challenges-API.md，通过环境变量 BENCHMARK_TOKEN 认证）"
                  value={aiText}
                  onChange={(e) => setAiText(e.target.value)}
                />
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[11px] text-muted-foreground">
                    当前目标接入方式：<strong>{draft.integrationMode.toUpperCase()}</strong>（不会保存任何明文 token）
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    disabled={aiGenerating}
                    onClick={() => void generateFromSource()}
                  >
                    {aiGenerating ? <Loader2 className="size-3.5 animate-spin" /> : <Sparkles className="size-3.5" />}
                    AI 生成草稿
                  </Button>
                </div>
              </div>
            ) : null}
          </div>

          <div className="grid gap-2 md:grid-cols-2">
            <label className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">接入方式（integration_mode）</span>
              <Select
                value={draft.integrationMode}
                onValueChange={(v) => setDraft({ ...draft, integrationMode: v as "api" | "sdk" | "prompt" })}
              >
                <SelectTrigger className="w-full min-w-0">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="api">API 接入（REST / HTTP 声明式）</SelectItem>
                  <SelectItem value="sdk">SDK 接入（Python / Node / Shell / Go）</SelectItem>
                  <SelectItem value="prompt">提示词接入（Prompt + 环境变量 + 协议文档）</SelectItem>
                </SelectContent>
              </Select>
            </label>
            <label className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">key</span>
              <Input
                value={draft.key}
                onChange={(e) => setDraft({ ...draft, key: e.target.value })}
                disabled={!!draft.id}
              />
            </label>
            <label className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">展示名</span>
              <Input value={draft.label} onChange={(e) => setDraft({ ...draft, label: e.target.value })} />
            </label>
            <label className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">来源</span>
              <Select value={draft.provenance} onValueChange={(v) => setDraft({ ...draft, provenance: v })}>
                <SelectTrigger className="w-full min-w-0">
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
            <label className="flex flex-col gap-1 md:col-span-2">
              <span className="text-muted-foreground flex items-center gap-1 text-xs">
                base_url <Hint text="可留空，账号里填" example="http://127.0.0.1:8000" />
              </span>
              <Input value={draft.base_url} onChange={(e) => setDraft({ ...draft, base_url: e.target.value })} />
            </label>
          </div>

          {draft.integrationMode === "sdk" ? (
            <div className="flex flex-col gap-2 rounded-md border bg-muted/15 p-3">
              <span className="text-xs font-medium">SDK 接入配置（严禁写入明文 token，请用 credential:字段名 引用）</span>
              <div className="grid gap-2 md:grid-cols-2">
                <label className="flex min-w-0 flex-col gap-1">
                  <span className="text-muted-foreground text-xs">运行环境</span>
                  <Select value={draft.sdkRuntime} onValueChange={(v) => setDraft({ ...draft, sdkRuntime: v })}>
                    <SelectTrigger className="h-8 w-full min-w-0 text-xs">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="python">Python</SelectItem>
                      <SelectItem value="node">Node.js</SelectItem>
                      <SelectItem value="shell">Shell / CLI</SelectItem>
                      <SelectItem value="go">Go</SelectItem>
                    </SelectContent>
                  </Select>
                </label>
                <label className="flex flex-col gap-1">
                  <span className="text-muted-foreground text-xs">包名 / SDK 名</span>
                  <Input
                    className="h-8 text-xs"
                    placeholder="如 tsecbench-sdk"
                    value={draft.sdkPackage}
                    onChange={(e) => setDraft({ ...draft, sdkPackage: e.target.value })}
                  />
                </label>
                <label className="flex flex-col gap-1">
                  <span className="text-muted-foreground text-xs">安装命令提示</span>
                  <Input
                    className="h-8 font-mono text-xs"
                    placeholder="如 pip install tsecbench-sdk"
                    value={draft.sdkInstallHint}
                    onChange={(e) => setDraft({ ...draft, sdkInstallHint: e.target.value })}
                  />
                </label>
                <label className="flex flex-col gap-1">
                  <span className="text-muted-foreground text-xs">入口命令</span>
                  <Input
                    className="h-8 font-mono text-xs"
                    placeholder="如 python -m tsecbench"
                    value={draft.sdkEntrypoint}
                    onChange={(e) => setDraft({ ...draft, sdkEntrypoint: e.target.value })}
                  />
                </label>
              </div>
              <div className="grid gap-2 md:grid-cols-2">
                <label className="flex flex-col gap-1">
                  <span className="text-muted-foreground text-xs">env_map（JSON，只放占位引用）</span>
                  <Textarea
                    rows={3}
                    className="font-mono text-xs"
                    value={draft.sdkEnvMap}
                    onChange={(e) => setDraft({ ...draft, sdkEnvMap: e.target.value })}
                  />
                </label>
                <label className="flex flex-col gap-1">
                  <span className="text-muted-foreground text-xs">commands（JSON）</span>
                  <Textarea
                    rows={3}
                    className="font-mono text-xs"
                    value={draft.sdkCommands}
                    onChange={(e) => setDraft({ ...draft, sdkCommands: e.target.value })}
                  />
                </label>
              </div>
            </div>
          ) : null}

          {draft.integrationMode === "prompt" ? (
            <div className="flex flex-col gap-2 rounded-md border bg-muted/15 p-3">
              <span className="text-xs font-medium">提示词接入配置（参考 TSecBench 协议提示词注入）</span>
              <label className="flex flex-col gap-1">
                <span className="text-muted-foreground text-xs">容器内 / 本地协议文档路径（可选）</span>
                <Input
                  className="h-8 font-mono text-xs"
                  placeholder="如 /opt/bench/TSecBench-Challenges-API.md"
                  value={draft.promptDocPath}
                  onChange={(e) => setDraft({ ...draft, promptDocPath: e.target.value })}
                />
              </label>
              <label className="flex flex-col gap-1">
                <span className="text-muted-foreground text-xs">系统接入提示词模板（必填）</span>
                <Textarea
                  rows={4}
                  className="text-xs"
                  placeholder="描述 Agent 在该平台上的角色、读取环境/API 文档方式、探测与利用边界..."
                  value={draft.promptSystemTemplate}
                  onChange={(e) => setDraft({ ...draft, promptSystemTemplate: e.target.value })}
                />
              </label>
              <label className="flex flex-col gap-1">
                <span className="text-muted-foreground text-xs">标准执行步骤（每行一步）</span>
                <Textarea
                  rows={2}
                  className="text-xs"
                  placeholder="1. 读取环境文档&#10;2. 探测靶标并利用&#10;3. 将 flag 提议为候选"
                  value={draft.promptWorkflowSteps}
                  onChange={(e) => setDraft({ ...draft, promptWorkflowSteps: e.target.value })}
                />
              </label>
              <label className="flex flex-col gap-1">
                <span className="text-muted-foreground text-xs">Flag 提交指令约束</span>
                <Input
                  className="h-8 text-xs"
                  placeholder="如：拿到 flag 后写入全局候选池，等待人工确认审批"
                  value={draft.promptSubmitInstruction}
                  onChange={(e) => setDraft({ ...draft, promptSubmitInstruction: e.target.value })}
                />
              </label>
              <div className="text-muted-foreground rounded border bg-background/60 px-2.5 py-1.5 text-[11px]">
                <strong>环境变量声明（env_vars）：</strong>自动同步下方「认证 → 凭据字段」声明（当前：
                {draft.creds
                  .filter((f) => f.name.trim())
                  .map((f) => f.name.trim())
                  .join(", ") || "无"}
                ），导出时仅保留变量名声明，不包含任何明文值。
              </div>
            </div>
          ) : null}

          <div className="flex flex-col gap-2">
            <span className="flex items-center gap-1 text-xs font-medium">
              认证 <Hint text="secret 字段用 ! 前缀" example="api_token,!secret" />
            </span>
            <div className="grid gap-2 md:grid-cols-3">
              <Select value={draft.authMode} onValueChange={(v) => setDraft({ ...draft, authMode: v })}>
                <SelectTrigger className="w-full min-w-0">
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
              key={draft.creds.map((f) => (f.secret ? `!${f.name}` : f.name)).join(",")}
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
              <>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => void exportAdapter(draft.id!, draft.key)}
                  disabled={busy}
                  data-testid="adapter-export"
                >
                  <Download className="size-4" /> 快速导出（无凭据）
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => void probe()}
                  disabled={busy}
                  data-testid="adapter-probe"
                >
                  <FlaskConical className="size-4" /> 体检
                </Button>
              </>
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

      {/* 快速导入连接器弹窗 */}
      <Dialog open={importOpen} onOpenChange={setImportOpen}>
        <DialogContent className="max-w-xl">
          <DialogHeader>
            <DialogTitle>快速导入连接器（JSON）</DialogTitle>
            <DialogDescription>
              支持导入导出的连接器包（.connector.json）或裸 Spec JSON；系统会自动剥离任何误带的 token/凭据并校验后入库。
            </DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-3 text-xs">
            <div className="flex items-center gap-2">
              <input
                ref={importFileRef}
                type="file"
                accept=".json"
                className="hidden"
                onChange={(e) => {
                  const file = e.target.files?.[0];
                  if (!file) return;
                  void file.text().then((txt) => setImportText(txt));
                  e.target.value = "";
                }}
              />
              <Button type="button" size="sm" variant="outline" onClick={() => importFileRef.current?.click()}>
                <Upload className="size-3.5" /> 选择 .json 文件
              </Button>
              <Input
                className="h-8 flex-1 text-xs"
                placeholder="可选：覆盖导入后的 key（留空沿用文件内 key）"
                value={importKeyOverride}
                onChange={(e) => setImportKeyOverride(e.target.value)}
              />
            </div>
            <Textarea
              rows={8}
              className="font-mono text-xs"
              placeholder='粘贴连接器 JSON，例如 { "schema_version": 1, "spec": { ... } }'
              value={importText}
              onChange={(e) => setImportText(e.target.value)}
            />
            <label className="flex items-center gap-2">
              <Switch checked={importOverwrite} onCheckedChange={setImportOverwrite} />
              <span>若同名自定义适配器已存在，覆盖更新</span>
            </label>
            <div className="flex justify-end gap-2">
              <Button type="button" size="sm" variant="outline" onClick={() => setImportOpen(false)}>
                取消
              </Button>
              <Button type="button" size="sm" disabled={importBusy} onClick={() => void importConnector()}>
                {importBusy ? <Loader2 className="size-3.5 animate-spin" /> : <Upload className="size-3.5" />}
                导入连接器
              </Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>
    </Card>
  );
}
