"use client";

import * as React from "react";

import { AlertCircle, ChevronDown, KeyRound, Loader2, RefreshCw } from "lucide-react";
import { toast } from "sonner";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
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
import { http } from "@/lib/api";

import type { AdapterSummary } from "./adapter-workbench";
import { type CredentialFieldDef, CredentialFields } from "./credential-fields";
import { Hint } from "./hint";

export interface PlatformAccount {
  id: number;
  platform: string;
  adapter_id?: number;
  label: string;
  identity_kind: string;
  status: string;
  last_error_code?: string;
  configured?: boolean;
  base_url?: string;
  effective_base_url?: string;
  credential_source?: "secret" | "ref";
}

interface AdapterSpecDetail {
  base_url?: string;
  auth?: {
    mode?: string;
    credential_fields?: CredentialFieldDef[];
  };
}

// Arena 内置适配器没有 platform_adapters 行，凭据只有 PAT 且必须走 credential_ref。
const ARENA_KEY = "arena";
const ARENA_DEFAULT_BASE_URL = "https://cyber-arena.chaitin.cn";

function validateCredentialRefShape(raw: string): string | null {
  const ref = raw.trim();
  if (!ref) return "请填写凭据引用";
  if (!ref.startsWith("env:") && !ref.startsWith("file:")) {
    return "凭据引用只支持 env:NAME 或 file:路径";
  }
  if (ref.length <= 4) return "凭据引用缺少变量名或路径";
  return null;
}

function validateClientBaseURL(raw: string): string | null {
  const s = raw.trim();
  if (!s) return null;
  let parsed: URL;
  try {
    parsed = new URL(s);
  } catch {
    return "请输入有效的平台地址（例如 https://ctf.example.com）";
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    return "平台地址仅支持 http:// 或 https://";
  }
  if (parsed.username || parsed.password) {
    return "平台地址不能包含用户名或密码";
  }
  if (parsed.search || parsed.hash) {
    return "平台地址不能包含查询参数（?）或锚点（#）";
  }
  return null;
}

function deriveIdentityKind(authMode?: string): string {
  const m = (authMode ?? "").toLowerCase();
  if (m === "cookie") return "cookie";
  if (m === "signed" || m === "signed-query" || m === "signed_key") return "signed_key";
  return "api_token";
}

function isFieldRequired(f: CredentialFieldDef, authMode?: string): boolean {
  if (!f.required_when) return true;
  const rw = f.required_when.toLowerCase().trim();
  const m = (authMode ?? "").toLowerCase().trim();
  if (!m) return false;
  return (
    rw === m ||
    rw.startsWith(`${m}-`) ||
    m.startsWith(`${rw}-`) ||
    rw.includes(m) ||
    (m === "signed-query" && rw.includes("signed"))
  );
}

function suggestDefaultLabel(platformKey: string, existingLabels: string[]): string {
  const base = platformKey === "ctf2" ? "ctf2-main" : `${platformKey}-1`;
  if (!existingLabels.includes(base)) return base;
  for (let i = 2; i < 100; i++) {
    const cand = `${platformKey}-${i}`;
    if (!existingLabels.includes(cand)) return cand;
  }
  return `${platformKey}-${Date.now() % 1000}`;
}

export function AccountDialog({
  open,
  onOpenChange,
  mode,
  account,
  adapters,
  adaptersError,
  onRetryAdapters,
  existingLabels,
  onSaved,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  mode: "create" | "edit";
  account?: PlatformAccount | null;
  adapters: AdapterSummary[];
  adaptersError?: string;
  onRetryAdapters?: () => void;
  existingLabels: string[];
  onSaved: (result: {
    id: number;
    tested?: boolean;
    testStatus?: string;
    testErrorCode?: string;
  }) => Promise<void> | void;
}) {
  const [platformKey, setPlatformKey] = React.useState("ctf2");
  const [label, setLabel] = React.useState("");
  const [labelDirty, setLabelDirty] = React.useState(false);

  // CTF2 credentials
  const [ctf2Kind, setCtf2Kind] = React.useState<"agent" | "pat">("agent");
  const [ctf2Source, setCtf2Source] = React.useState<"secret" | "ref">("secret");
  const [token, setToken] = React.useState("");
  const [credRef, setCredRef] = React.useState("");

  // Non-CTF2 credentials & address
  const [baseURL, setBaseURL] = React.useState("");
  const [confirmAddressChange, setConfirmAddressChange] = React.useState(false);
  const [credValues, setCredValues] = React.useState<Record<string, string>>({});

  // Edit mode explicit credential replacement
  const [replaceCreds, setReplaceCreds] = React.useState(false);

  // Adapter spec state with race-guard
  const [specLoading, setSpecLoading] = React.useState(false);
  const [specError, setSpecError] = React.useState("");
  const [specDetail, setSpecDetail] = React.useState<AdapterSpecDetail | null>(null);
  const fetchSeqRef = React.useRef(0);

  // Collapsible & errors
  const [advOpen, setAdvOpen] = React.useState(false);
  const [formError, setFormError] = React.useState("");
  const [fieldErrors, setFieldErrors] = React.useState<Record<string, string>>({});
  const [submitting, setSubmitting] = React.useState<"save" | "save-test" | null>(null);

  const labelInputRef = React.useRef<HTMLInputElement>(null);
  const credRefInputRef = React.useRef<HTMLInputElement>(null);
  const baseURLInputRef = React.useRef<HTMLInputElement>(null);
  const tokenInputRef = React.useRef<HTMLInputElement>(null);
  const dialogEpochRef = React.useRef(0);
  const existingLabelsRef = React.useRef(existingLabels);
  existingLabelsRef.current = existingLabels;
  const accountRef = React.useRef(account);
  accountRef.current = account;

  const isCTF2 = platformKey === "ctf2";
  const isArena = platformKey === ARENA_KEY;
  const isBuiltinAdapter = isCTF2 || isArena;
  const currentAdapter = React.useMemo(
    () => adapters.find((a) => a.key === platformKey || (account?.adapter_id && a.id === account.adapter_id)),
    [adapters, platformKey, account?.adapter_id],
  );

  const resetSecrets = React.useCallback(() => {
    setToken("");
    setCredRef("");
    setCredValues({});
    setReplaceCreds(false);
    setConfirmAddressChange(false);
  }, []);

  // Initialize state only when dialog opens or target account identity changes (never on background list refresh)
  const accountId = account ? account.id : null;
  // biome-ignore lint/correctness/useExhaustiveDependencies: accountId intentionally re-keys the init effect; the account object itself is read via ref so background list refreshes never reset the form.
  React.useEffect(() => {
    dialogEpochRef.current += 1;
    const target = accountRef.current;
    if (!open) {
      resetSecrets();
      setFormError("");
      setFieldErrors({});
      setAdvOpen(false);
      setSubmitting(null);
      return;
    }
    if (mode === "edit" && target) {
      const pKey = target.platform || "ctf2";
      setPlatformKey(pKey);
      setLabel(target.label);
      setLabelDirty(true);
      setCtf2Kind(target.identity_kind === "pat" ? "pat" : "agent");
      setCtf2Source(target.credential_source === "ref" ? "ref" : "secret");
      setBaseURL(target.base_url || target.effective_base_url || "");
      resetSecrets();
      setAdvOpen(false);
      setFormError("");
      setFieldErrors({});
    } else {
      setPlatformKey("ctf2");
      setLabel(suggestDefaultLabel("ctf2", existingLabelsRef.current));
      setLabelDirty(false);
      setCtf2Kind("agent");
      setCtf2Source("secret");
      setBaseURL("");
      resetSecrets();
      setAdvOpen(false);
      setFormError("");
      setFieldErrors({});
    }
  }, [open, mode, accountId, resetSecrets]);

  const loadAdapterSpec = React.useCallback(
    async (targetKey: string, adapterId?: number) => {
      if (targetKey === "ctf2" || targetKey === ARENA_KEY) {
        fetchSeqRef.current += 1;
        setSpecLoading(false);
        setSpecError("");
        setSpecDetail(null);
        return;
      }
      const ad = adapters.find((a) => (adapterId ? a.id === adapterId : a.key === targetKey));
      if (!ad) {
        fetchSeqRef.current += 1;
        setSpecLoading(false);
        setSpecError(adaptersError ?? `未找到平台「${targetKey}」的配置信息，请重试`);
        setSpecDetail(null);
        return;
      }
      const seq = ++fetchSeqRef.current;
      setSpecLoading(true);
      setSpecError("");
      setSpecDetail(null);
      try {
        const res = await http<{ spec?: AdapterSpecDetail }>(`/platform/adapters/${ad.id}`);
        if (fetchSeqRef.current !== seq) return;
        const sp = res.spec ?? {};
        setSpecDetail(sp);
        if (mode === "create") {
          setBaseURL(sp.base_url ?? "");
        } else if (account && !account.base_url && !account.effective_base_url && sp.base_url) {
          setBaseURL(sp.base_url);
        }
      } catch (err) {
        if (fetchSeqRef.current !== seq) return;
        setSpecError(err instanceof Error ? err.message : "加载平台字段失败");
      } finally {
        if (fetchSeqRef.current === seq) {
          setSpecLoading(false);
        }
      }
    },
    [adapters, adaptersError, mode, account],
  );

  React.useEffect(() => {
    if (!open) return;
    void loadAdapterSpec(platformKey, mode === "edit" ? account?.adapter_id : undefined);
  }, [open, platformKey, mode, account?.adapter_id, loadAdapterSpec]);

  function handlePlatformChange(nextKey: string) {
    setPlatformKey(nextKey);
    resetSecrets();
    setFormError("");
    setFieldErrors({});
    setSpecDetail(null);
    setSpecError("");
    setBaseURL("");
    if (!labelDirty) {
      setLabel(suggestDefaultLabel(nextKey, existingLabels));
    }
  }

  const templateBaseURL = (specDetail?.base_url ?? "").trim();
  const oldEffectiveURL = (account?.effective_base_url ?? templateBaseURL).trim();
  const nextEffectiveURL = (baseURL.trim() || templateBaseURL).trim();
  const addressChanged = mode === "edit" && !isCTF2 && nextEffectiveURL !== oldEffectiveURL;

  const mustProvideCredentials = mode === "create" || replaceCreds || addressChanged;

  function validateForm(): boolean {
    const errs: Record<string, string> = {};
    if (!label.trim()) {
      errs.label = "请填写账号名称";
    }
    if (isArena) {
      const urlErr = validateClientBaseURL(baseURL);
      if (urlErr) {
        errs.base_url = urlErr;
      }
      if (addressChanged && !confirmAddressChange) {
        errs.confirm_address = "请勾选确认修改平台地址";
      }
    } else if (!isCTF2) {
      if (specLoading) {
        setFormError("正在加载平台必填字段，请稍候");
        return false;
      }
      if (specError || !specDetail) {
        setFormError(specError || "平台字段加载失败，无法保存");
        return false;
      }
      const urlErr = validateClientBaseURL(baseURL);
      if (urlErr) {
        errs.base_url = urlErr;
      } else if (!nextEffectiveURL) {
        errs.base_url = "请填写平台地址";
      }
      if (addressChanged && !confirmAddressChange) {
        errs.confirm_address = "请勾选确认修改平台地址";
      }
    }

    if (mustProvideCredentials) {
      if (isCTF2) {
        if (ctf2Source === "ref") {
          if (!credRef.trim()) {
            errs.credential_ref = "请填写凭据引用";
          }
        } else if (!token.trim()) {
          errs.token = "请填写 Token";
        }
      } else if (isArena) {
        const refErr = validateCredentialRefShape(credRef);
        if (refErr) errs.credential_ref = refErr;
      } else {
        const fields = specDetail?.auth?.credential_fields ?? [];
        const authMode = specDetail?.auth?.mode;
        for (const f of fields) {
          if (isFieldRequired(f, authMode) && !(credValues[f.name] ?? "").trim()) {
            errs[f.name] = `请填写 ${f.label || f.name}`;
          }
        }
      }
    }

    setFieldErrors(errs);
    const keys = Object.keys(errs);
    if (keys.length === 0) {
      setFormError("");
      return true;
    }

    setFormError("请修正标红字段后再保存");
    // Auto-expand advanced section and focus first invalid field (R8)
    if (errs.credential_ref) {
      setAdvOpen(true);
      requestAnimationFrame(() => credRefInputRef.current?.focus());
    } else if (errs.label) {
      labelInputRef.current?.focus();
    } else if (errs.base_url) {
      baseURLInputRef.current?.focus();
    } else if (errs.token) {
      tokenInputRef.current?.focus();
    } else {
      const firstCredErr = keys.find((k) => k !== "confirm_address");
      if (firstCredErr) {
        const el = document.querySelector<HTMLInputElement>(`[data-testid="cred-${firstCredErr}"]`);
        el?.focus();
      }
    }
    return false;
  }

  async function handleSubmit(andTest: boolean) {
    if (!validateForm()) return;
    const submitEpoch = dialogEpochRef.current;
    setSubmitting(andTest ? "save-test" : "save");
    setFormError("");

    try {
      let savedId: number;
      if (mode === "create") {
        let identityKind = deriveIdentityKind(specDetail?.auth?.mode);
        if (isCTF2) identityKind = ctf2Kind;
        else if (isArena) identityKind = "pat";
        const body: Record<string, unknown> = {
          label: label.trim(),
          adapter_key: platformKey,
          identity_kind: identityKind,
        };
        if (isArena) {
          body.base_url = baseURL.trim();
          body.credential_ref = credRef.trim();
        } else if (!isCTF2) {
          const trimmedBase = baseURL.trim();
          body.base_url = trimmedBase === templateBaseURL ? "" : trimmedBase;
          body.credentials = credValues;
        } else if (ctf2Source === "ref") {
          body.credential_ref = credRef.trim();
        } else {
          body.token = token.trim();
        }
        const created = await http<{ id: number }>("/platform/accounts", {
          method: "POST",
          body: JSON.stringify(body),
        });
        savedId = created.id;
      } else if (account) {
        const body: Record<string, unknown> = {
          label: label.trim(),
        };
        if (isCTF2) {
          body.identity_kind = ctf2Kind;
        }
        if (isArena) {
          const trimmedBase = baseURL.trim();
          if (trimmedBase !== (account.base_url ?? "").trim()) {
            body.base_url = trimmedBase;
          }
          if (addressChanged) {
            body.confirm_address_change = true;
          }
          if (mustProvideCredentials) {
            body.credential_ref = credRef.trim();
          }
        } else if (!isCTF2) {
          const trimmedBase = baseURL.trim();
          const normalizedOverride = trimmedBase === templateBaseURL ? "" : trimmedBase;
          if (normalizedOverride !== (account.base_url ?? "").trim()) {
            body.base_url = normalizedOverride;
          }
          if (addressChanged) {
            body.confirm_address_change = true;
          }
        }
        if (mustProvideCredentials && !isArena) {
          if (isCTF2) {
            if (ctf2Source === "ref") {
              body.credential_ref = credRef.trim();
            } else {
              body.token = token.trim();
            }
          } else {
            body.credentials = credValues;
          }
        }
        await http(`/platform/accounts/${account.id}`, {
          method: "PUT",
          body: JSON.stringify(body),
        });
        savedId = account.id;
      } else {
        return;
      }

      if (dialogEpochRef.current === submitEpoch) {
        resetSecrets();
      }

      if (!andTest) {
        toast.success(mode === "create" ? "账号已保存" : "账号已更新");
        await onSaved({ id: savedId, tested: false });
        if (dialogEpochRef.current === submitEpoch) {
          onOpenChange(false);
        }
        return;
      }

      toast.success(mode === "create" ? "账号已保存，正在测试连接…" : "账号已更新，正在测试连接…");
      try {
        const res = await http<{
          status: string;
          error_code?: string;
          unverifiable?: boolean;
          summary?: string;
        }>(`/platform/accounts/${savedId}/test`, { method: "POST" });

        if (res.status === "ok") {
          toast.success(res.summary || "连接测试通过");
        } else if (res.unverifiable || res.error_code === "unverifiable") {
          toast.warning(res.summary || "该平台暂无只读验证能力，无法验证");
        } else {
          toast.error(`账号已保存，但连接测试失败：${res.summary || res.error_code || "unknown"}`);
        }
        await onSaved({
          id: savedId,
          tested: true,
          testStatus: res.status,
          testErrorCode: res.error_code,
        });
        if (dialogEpochRef.current === submitEpoch) {
          onOpenChange(false);
        }
      } catch (testErr) {
        toast.error(`账号已保存，但测试请求失败：${testErr instanceof Error ? testErr.message : "未知错误"}`);
        await onSaved({ id: savedId, tested: true, testStatus: "error" });
        if (dialogEpochRef.current === submitEpoch) {
          onOpenChange(false);
        }
      }
    } catch (err) {
      if (dialogEpochRef.current === submitEpoch) {
        setFormError(err instanceof Error ? err.message : "保存失败");
      }
    } finally {
      if (dialogEpochRef.current === submitEpoch) {
        setSubmitting(null);
      }
    }
  }

  let platformDisplayName = currentAdapter?.label || platformKey;
  if (platformKey === "ctf2") platformDisplayName = "CTF2（内置）";
  else if (platformKey === ARENA_KEY) platformDisplayName = "Arena（长亭）";

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next && submitting !== null) return;
        onOpenChange(next);
      }}
    >
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <KeyRound className="size-4 text-primary" />
            {mode === "create" ? "添加平台账号" : `管理账号「${account ? account.label : ""}」`}
          </DialogTitle>
          <DialogDescription>
            {mode === "create"
              ? "选择平台并填写必要地址与凭据；低频选项已收拢在高级选项中。"
              : "默认仅修改账号名称或地址；如需更换凭据，请显式开启“替换凭据”。"}
          </DialogDescription>
        </DialogHeader>

        <form
          className="flex flex-col gap-4"
          onSubmit={(e) => {
            e.preventDefault();
            void handleSubmit(false);
          }}
        >
          {formError ? (
            <Alert variant="destructive" role="alert">
              <AlertCircle className="size-4" />
              <AlertDescription>{formError}</AlertDescription>
            </Alert>
          ) : null}

          {mode === "edit" && account?.status === "disabled" ? (
            <Alert role="status">
              <AlertDescription className="text-xs">
                此账号当前处于<strong>已禁用</strong>状态。更新名称或凭据不会重新启用该账号。
              </AlertDescription>
            </Alert>
          ) : null}

          {/* Platform selector (create) or read-only badge (edit) */}
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="acct-platform" className="text-xs font-medium">
                平台
              </Label>
              {mode === "create" ? (
                <Select value={platformKey} onValueChange={handlePlatformChange} disabled={submitting !== null}>
                  <SelectTrigger id="acct-platform" data-testid="acct-platform-select">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="ctf2">CTF2（内置）</SelectItem>
                    <SelectItem value={ARENA_KEY}>Arena（长亭）</SelectItem>
                    {adapters
                      .filter((a) => a.key !== "ctf2")
                      .map((a) => (
                        <SelectItem key={a.id} value={a.key}>
                          {a.label}
                        </SelectItem>
                      ))}
                  </SelectContent>
                </Select>
              ) : (
                <Input id="acct-platform" value={platformDisplayName} disabled readOnly />
              )}
              {adaptersError && mode === "create" ? (
                <div className="flex items-center gap-2 text-xs text-destructive">
                  <span>平台列表加载失败：{adaptersError}</span>
                  {onRetryAdapters ? (
                    <Button type="button" size="sm" variant="ghost" className="h-6 px-1.5" onClick={onRetryAdapters}>
                      <RefreshCw className="mr-1 size-3" /> 重试
                    </Button>
                  ) : null}
                </div>
              ) : null}
            </div>

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="acct-label" className="text-xs font-medium">
                账号名称 <span className="text-destructive">*</span>
              </Label>
              <Input
                ref={labelInputRef}
                id="acct-label"
                data-testid="acct-label-input"
                disabled={submitting !== null}
                aria-invalid={Boolean(fieldErrors.label)}
                value={label}
                onChange={(e) => {
                  setLabel(e.target.value);
                  setLabelDirty(true);
                }}
                placeholder="例如 main-agent"
              />
              {fieldErrors.label ? (
                <p className="text-destructive text-xs" role="alert">
                  {fieldErrors.label}
                </p>
              ) : null}
            </div>
          </div>

          {/* Non-CTF2 base_url */}
          {!isCTF2 ? (
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="acct-base-url" className="flex items-center gap-1.5 text-xs font-medium">
                <span>平台地址</span>
                {isArena ? null : <span className="text-destructive">*</span>}
                <Hint
                  text={
                    isArena
                      ? "留空使用 Arena 线上基址；本地联调可填回环地址"
                      : "账号级非秘密地址；修改仅影响当前账号，不影响同平台其他账号或共享模板"
                  }
                  example={isArena ? ARENA_DEFAULT_BASE_URL : "https://ctf.example.com"}
                />
              </Label>
              <Input
                ref={baseURLInputRef}
                id="acct-base-url"
                data-testid="acct-base-url-input"
                disabled={submitting !== null || specLoading}
                aria-invalid={Boolean(fieldErrors.base_url)}
                value={baseURL}
                onChange={(e) => setBaseURL(e.target.value)}
                placeholder={templateBaseURL || (isArena ? ARENA_DEFAULT_BASE_URL : "https://ctf.example.com")}
              />
              {fieldErrors.base_url ? (
                <p className="text-destructive text-xs" role="alert">
                  {fieldErrors.base_url}
                </p>
              ) : null}

              {addressChanged ? (
                <div className="mt-1 flex flex-col gap-1.5 rounded-md border border-amber-500/40 bg-amber-500/10 p-2.5 text-xs">
                  <div className="flex items-start gap-2">
                    <Checkbox
                      id="acct-confirm-addr"
                      checked={confirmAddressChange}
                      onCheckedChange={(v) => setConfirmAddressChange(v === true)}
                    />
                    <Label htmlFor="acct-confirm-addr" className="cursor-pointer leading-snug font-normal">
                      确认修改此账号的平台地址（为防凭据发往错误目标，需同时重新输入完整凭据）
                    </Label>
                  </div>
                  {fieldErrors.confirm_address ? (
                    <p className="text-destructive text-xs" role="alert">
                      {fieldErrors.confirm_address}
                    </p>
                  ) : null}
                </div>
              ) : null}
            </div>
          ) : null}

          {/* Spec loading / error state for spec 适配器 */}
          {!isBuiltinAdapter && specLoading ? (
            <div className="text-muted-foreground flex items-center gap-2 rounded-md border p-3 text-xs">
              <Loader2 className="size-4 animate-spin" /> 正在加载平台必填凭据字段…
            </div>
          ) : null}
          {!isBuiltinAdapter && specError ? (
            <Alert variant="destructive" role="alert">
              <AlertCircle className="size-4" />
              <AlertDescription className="flex items-center justify-between gap-2 text-xs">
                <span>加载平台字段失败：{specError}</span>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => void loadAdapterSpec(platformKey, account?.adapter_id)}
                >
                  <RefreshCw className="mr-1 size-3" /> 重试
                </Button>
              </AlertDescription>
            </Alert>
          ) : null}

          {/* Edit mode credential summary & replace toggle */}
          {mode === "edit" && account ? (
            <div className="flex flex-col gap-2 rounded-md border p-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-col gap-0.5">
                  <span className="text-xs font-medium">当前凭据</span>
                  <span className="text-muted-foreground text-xs">
                    {account.configured === false
                      ? "未配置凭据"
                      : account.credential_source === "ref"
                        ? "已配置（外部引用，只写不读）"
                        : "已配置（加密密钥，只写不读）"}
                  </span>
                </div>
                {!addressChanged ? (
                  <Button
                    type="button"
                    size="sm"
                    variant={replaceCreds ? "secondary" : "outline"}
                    data-testid="toggle-replace-creds"
                    onClick={() => {
                      if (replaceCreds) {
                        setReplaceCreds(false);
                        setToken("");
                        setCredRef("");
                        setCredValues({});
                        setFieldErrors({});
                      } else {
                        setReplaceCreds(true);
                      }
                    }}
                  >
                    {replaceCreds ? "取消替换" : "替换凭据"}
                  </Button>
                ) : null}
              </div>
              {!isBuiltinAdapter && account.credential_source === "ref" ? (
                <p className="text-muted-foreground text-xs">
                  当前非 CTF2 平台暂不支持编辑外部凭据引用，如需更新请替换为密钥凭据。
                </p>
              ) : null}
            </div>
          ) : null}

          {/* Credential inputs */}
          {mustProvideCredentials && isCTF2 && ctf2Source === "secret" ? (
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="acct-ctf2-token" className="flex items-center gap-1.5 text-xs font-medium">
                <span>{ctf2Kind === "pat" ? "PAT Token" : "Agent Token"}</span>
                <span className="text-destructive">*</span>
                <Hint text="只写不读，加密保存" example="默认使用 Agent Token" />
              </Label>
              <Input
                ref={tokenInputRef}
                id="acct-ctf2-token"
                data-testid="acct-ctf2-token"
                type="password"
                autoComplete="new-password"
                disabled={submitting !== null}
                aria-invalid={Boolean(fieldErrors.token)}
                aria-describedby={fieldErrors.token ? "acct-ctf2-token-error" : undefined}
                value={token}
                onChange={(e) => setToken(e.target.value)}
                placeholder="粘贴 Token（不会回显）"
              />
              {fieldErrors.token ? (
                <p id="acct-ctf2-token-error" className="text-destructive text-xs" role="alert">
                  {fieldErrors.token}
                </p>
              ) : null}
            </div>
          ) : null}
          {mustProvideCredentials && !isCTF2 && isArena ? (
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="acct-arena-ref" className="flex items-center gap-1.5 text-xs font-medium">
                <span>PAT 凭据引用</span>
                <span className="text-destructive">*</span>
                <Hint
                  text="Arena PAT 只写不读：用 env:变量名 或 file:绝对路径 指向本地 token 文件，正文不入库"
                  example="file:/abs/path/arena-pat 或 env:ARENA_PAT"
                />
              </Label>
              <Input
                ref={credRefInputRef}
                id="acct-arena-ref"
                data-testid="acct-arena-ref"
                autoComplete="off"
                disabled={submitting !== null}
                aria-invalid={Boolean(fieldErrors.credential_ref)}
                value={credRef}
                onChange={(e) => setCredRef(e.target.value)}
                placeholder="例如 env:ARENA_PAT（保存后不回显）"
              />
              {fieldErrors.credential_ref ? (
                <p className="text-destructive text-xs" role="alert">
                  {fieldErrors.credential_ref}
                </p>
              ) : null}
            </div>
          ) : null}
          {mustProvideCredentials && !isCTF2 && !isArena && specDetail ? (
            <CredentialFields
              fields={specDetail.auth?.credential_fields ?? []}
              value={credValues}
              onChange={setCredValues}
              errors={fieldErrors}
              disabled={submitting !== null}
            />
          ) : null}

          {/* Account-level advanced options (CTF2 PAT / credential_ref) */}
          {isCTF2 ? (
            <Collapsible open={advOpen} onOpenChange={setAdvOpen} className="rounded-md border">
              <CollapsibleTrigger asChild>
                <button
                  type="button"
                  data-testid="acct-adv-trigger"
                  className="flex w-full items-center justify-between px-3 py-2 text-left text-xs font-medium hover:bg-muted/50"
                >
                  <span>账号高级选项（身份类型 / 外部凭据引用）</span>
                  <ChevronDown
                    className={`size-4 transition-transform motion-reduce:transition-none ${advOpen ? "rotate-180" : ""}`}
                  />
                </button>
              </CollapsibleTrigger>
              <CollapsibleContent className="flex flex-col gap-3 border-t px-3 py-3">
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="acct-ctf2-kind" className="text-xs font-medium">
                    身份类型
                  </Label>
                  <Select
                    value={ctf2Kind}
                    onValueChange={(v) => setCtf2Kind(v === "pat" ? "pat" : "agent")}
                    disabled={submitting !== null}
                  >
                    <SelectTrigger id="acct-ctf2-kind" data-testid="acct-ctf2-kind">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="agent">Agent（默认）</SelectItem>
                      <SelectItem value="pat">PAT（个人访问令牌）</SelectItem>
                    </SelectContent>
                  </Select>
                </div>

                {mustProvideCredentials ? (
                  <div className="flex flex-col gap-2">
                    <Label className="text-xs font-medium">凭据来源</Label>
                    <div className="flex gap-2">
                      <Button
                        type="button"
                        size="sm"
                        variant={ctf2Source === "secret" ? "default" : "outline"}
                        onClick={() => {
                          setCtf2Source("secret");
                          setCredRef("");
                        }}
                      >
                        直接输入 Token
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        variant={ctf2Source === "ref" ? "default" : "outline"}
                        data-testid="acct-ctf2-source-ref"
                        onClick={() => {
                          setCtf2Source("ref");
                          setToken("");
                        }}
                      >
                        外部凭据引用（只写）
                      </Button>
                    </div>
                    {ctf2Source === "ref" ? (
                      <div className="flex flex-col gap-1.5">
                        <Label htmlFor="acct-cred-ref" className="text-xs font-medium">
                          凭据引用 <span className="text-destructive">*</span>
                        </Label>
                        <Input
                          ref={credRefInputRef}
                          id="acct-cred-ref"
                          data-testid="acct-cred-ref"
                          autoComplete="off"
                          disabled={submitting !== null}
                          aria-invalid={Boolean(fieldErrors.credential_ref)}
                          value={credRef}
                          onChange={(e) => setCredRef(e.target.value)}
                          placeholder="例如 env:CTF2_AGENT_TOKEN（保存后不回显）"
                        />
                        {fieldErrors.credential_ref ? (
                          <p className="text-destructive text-xs" role="alert">
                            {fieldErrors.credential_ref}
                          </p>
                        ) : null}
                      </div>
                    ) : null}
                  </div>
                ) : null}
              </CollapsibleContent>
            </Collapsible>
          ) : null}

          <DialogFooter className="gap-2 sm:gap-2">
            <Button type="button" variant="ghost" disabled={submitting !== null} onClick={() => onOpenChange(false)}>
              取消
            </Button>
            <Button
              type="submit"
              variant="outline"
              data-testid="acct-save-btn"
              disabled={submitting !== null || (!isCTF2 && (specLoading || Boolean(specError)))}
            >
              {submitting === "save" ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : null}
              保存
            </Button>
            <Button
              type="button"
              data-testid="acct-save-test-btn"
              disabled={
                submitting !== null ||
                (!isCTF2 && (specLoading || Boolean(specError))) ||
                (mode === "edit" && account?.status === "disabled")
              }
              onClick={() => void handleSubmit(true)}
            >
              {submitting === "save-test" ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : null}
              保存并测试
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
