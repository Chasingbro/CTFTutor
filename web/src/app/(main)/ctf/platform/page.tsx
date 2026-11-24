"use client";

import * as React from "react";

import { Check, Copy, Loader2, Plug, Plus, RefreshCw, ShieldOff } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { http } from "@/lib/api";

import { AdapterSection, type AdapterSummary } from "./adapter-workbench";
import { type CredentialFieldDef, CredentialFields } from "./credential-fields";
import { Hint } from "./hint";
import { VPNSection } from "./vpn-section";

interface MCPGrant {
  id: number;
  name: string;
  owner_id: number;
  scopes: string[];
  prefix: string;
  revoked: boolean;
}

const ALL_SCOPES = ["tasks:read", "challenges:read", "probes:read", "writeups:read"];

interface PlatformAccount {
  id: number;
  label: string;
  identity_kind: string;
  status: string;
  last_error_code?: string;
}

const STATUS_LABELS: Record<string, string> = {
  unverified: "未验证",
  ok: "可用",
  error: "异常",
  disabled: "已禁用",
};

export default function PlatformPage() {
  const [items, setItems] = React.useState<PlatformAccount[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");
  const [label, setLabel] = React.useState("");
  const [kind, setKind] = React.useState("agent");
  const [token, setToken] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [grants, setGrants] = React.useState<MCPGrant[]>([]);
  const [grantName, setGrantName] = React.useState("");
  const [grantScopes, setGrantScopes] = React.useState<string[]>(["tasks:read"]);
  const [grantDays, setGrantDays] = React.useState(30);
  const [newToken, setNewToken] = React.useState("");
  const [adapters, setAdapters] = React.useState<AdapterSummary[]>([]);
  const [adapterKey, setAdapterKey] = React.useState("ctf2");
  const [credFields, setCredFields] = React.useState<CredentialFieldDef[]>([]);
  const [credValues, setCredValues] = React.useState<Record<string, string>>({});

  const load = React.useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [res, gres] = await Promise.all([
        http<{ items: PlatformAccount[] }>("/platform/accounts"),
        http<{ items: MCPGrant[] }>("/mcp/grants").catch(() => ({ items: [] })),
      ]);
      setItems(res.items ?? []);
      setGrants(gres.items ?? []);
      const ares = await http<{ items: AdapterSummary[] }>("/platform/adapters").catch(() => ({ items: [] }));
      setAdapters(ares.items ?? []);
    } catch (err) {
      setError(err instanceof Error ? err.message : "读取失败");
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  // 选中适配器后按它的 spec 渲染凭据字段；ctf2 保持原有的单 token 表单。
  React.useEffect(() => {
    const ad = adapters.find((a) => a.key === adapterKey);
    if (!ad) {
      setCredFields([]);
      return;
    }
    let alive = true;
    void http<{ spec: { auth?: { credential_fields?: CredentialFieldDef[] } } }>(`/platform/adapters/${ad.id}`)
      .then((res) => {
        if (!alive) return;
        setCredFields(res.spec?.auth?.credential_fields ?? []);
      })
      .catch(() => alive && setCredFields([]));
    return () => {
      alive = false;
    };
  }, [adapterKey, adapters]);

  async function createAccount() {
    if (!label.trim()) {
      toast.error("请填写标签");
      return;
    }
    if (adapterKey === "ctf2" && !token.trim()) {
      toast.error("请填写 token");
      return;
    }
    setBusy(true);
    try {
      if (adapterKey === "ctf2") {
        await http("/platform/accounts", {
          method: "POST",
          body: JSON.stringify({ label: label.trim(), identity_kind: kind, token: token.trim() }),
        });
      } else {
        const missing = credFields.filter((f) => f.secret && !credValues[f.name]?.trim());
        if (missing.length > 0) {
          toast.error(`缺少凭据：${missing.map((f) => f.label || f.name).join("、")}`);
          return;
        }
        await http("/platform/accounts", {
          method: "POST",
          body: JSON.stringify({
            label: label.trim(),
            adapter_key: adapterKey,
            identity_kind: "api_token",
            credentials: credValues,
          }),
        });
      }
      setLabel("");
      setToken("");
      setCredValues({});
      toast.success("账号已创建");
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "创建失败");
    } finally {
      setBusy(false);
    }
  }

  async function probeAccount(id: number) {
    setBusy(true);
    try {
      const res = await http<{ status: string; error_code?: string }>(`/platform/accounts/${id}/test`, {
        method: "POST",
      });
      if (res.status === "ok") {
        toast.success("探活通过");
      } else {
        const code = res.error_code || "unknown";
        toast.error(
          code === "TOKEN_EXPIRED" || code === "unauthorized"
            ? `探活失败：${code}（token 无效或过期；请确认复制的是 Agent token，或改用 PAT）`
            : `探活失败：${code}`,
        );
      }
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "探活失败");
    } finally {
      setBusy(false);
    }
  }

  async function _deleteAccount(id: number, label: string) {
    if (!window.confirm(`删除账号「${label}」？账本非空时会被拒绝。`)) return;
    setBusy(true);
    try {
      await http(`/platform/accounts/${id}`, { method: "DELETE" });
      toast.success("账号已删除");
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "删除失败");
    } finally {
      setBusy(false);
    }
  }

  async function disableAccount(id: number) {
    setBusy(true);
    try {
      await http(`/platform/accounts/${id}/disable`, { method: "POST" });
      toast.success("账号已禁用");
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "禁用失败");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex flex-col gap-6 p-6">
      <header>
        <h1 className="flex items-center gap-2 font-semibold text-2xl tracking-tight">
          <Plug className="size-6 text-primary" /> 平台接入
        </h1>
        <p className="mt-1 text-muted-foreground text-sm">
          统一管理外部 CTF 平台适配器、VPN 专用通道、平台凭据账号与入站 MCP 授权。
        </p>
      </header>
      <AdapterSection />
      <VPNSection />

      <Card className="flex flex-col gap-3 p-4">
        <div className="flex items-center gap-2 text-sm font-medium">
          <Plug className="size-4" /> CTF2 平台账号
          <Hint text="token 加密不回显" example="平台归属在 Agent 侧，本地只记操作人" />
        </div>
        <div className="flex flex-wrap items-end gap-2">
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">标签</span>
            <Input className="w-40" value={label} onChange={(e) => setLabel(e.target.value)} placeholder="main-agent" />
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">身份类型</span>
            <Select value={kind} onValueChange={setKind}>
              <SelectTrigger className="w-32">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="agent">Agent</SelectItem>
                <SelectItem value="pat">PAT</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">适配器</span>
            <Select value={adapterKey} onValueChange={setAdapterKey}>
              <SelectTrigger className="w-44">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="ctf2">CTF2（内置）</SelectItem>
                {adapters
                  .filter((a) => a.key !== "ctf2")
                  .map((a) => (
                    <SelectItem key={a.id} value={a.key}>
                      {a.label}
                    </SelectItem>
                  ))}
              </SelectContent>
            </Select>
          </div>
          {adapterKey === "ctf2" ? (
            <div className="flex flex-col gap-1">
              <span className="text-muted-foreground flex items-center gap-1 text-xs">
                Token <Hint text="只写不读" example="CTF2 用 Agent token 或 PAT" />
              </span>
              <Input
                className="w-64"
                type="password"
                autoComplete="new-password"
                value={token}
                onChange={(e) => setToken(e.target.value)}
                placeholder="只写不读"
              />
            </div>
          ) : (
            <CredentialFields fields={credFields} value={credValues} onChange={setCredValues} />
          )}
          <Button disabled={busy} onClick={createAccount}>
            <Plus className="size-4" /> 添加
          </Button>
          <Button variant="outline" disabled={busy} onClick={() => void load()}>
            <RefreshCw className="size-4" /> 刷新
          </Button>
        </div>
      </Card>

      <Card className="p-4">
        {error ? <p className="text-destructive text-sm">{error}</p> : null}
        {loading ? (
          <div className="text-muted-foreground flex items-center gap-2 text-sm">
            <Loader2 className="size-4 animate-spin" /> 加载中…
          </div>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>标签</TableHead>
                <TableHead>身份</TableHead>
                <TableHead>状态</TableHead>
                <TableHead>最近错误</TableHead>
                <TableHead className="text-right">操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.length === 0 ? (
                <TableRow>
                  <TableCell className="text-muted-foreground" colSpan={5}>
                    还没有平台账号。
                  </TableCell>
                </TableRow>
              ) : (
                items.map((a) => (
                  <TableRow key={a.id}>
                    <TableCell>{a.label}</TableCell>
                    <TableCell>{a.identity_kind}</TableCell>
                    <TableCell>{STATUS_LABELS[a.status] ?? a.status}</TableCell>
                    <TableCell className="text-muted-foreground">{a.last_error_code || "—"}</TableCell>
                    <TableCell className="text-right">
                      <Button size="sm" variant="outline" disabled={busy} onClick={() => void probeAccount(a.id)}>
                        测试
                      </Button>
                      <Button
                        size="sm"
                        variant="ghost"
                        className="ml-2"
                        disabled={busy || a.status === "disabled"}
                        onClick={() => void disableAccount(a.id)}
                      >
                        禁用
                      </Button>
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        )}
      </Card>

      <Card className="flex flex-col gap-3 p-4">
        <div className="flex items-center gap-2 text-sm font-medium">
          <Plug className="size-4" /> 入站 MCP grant
          <Hint text="外部 agent 只读调用" example="grant token 调 /api/platform/mcp" />
        </div>
        <div className="flex flex-wrap items-end gap-2">
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">名称</span>
            <Input className="w-40" value={grantName} onChange={(e) => setGrantName(e.target.value)} />
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground flex items-center gap-1 text-xs">
              scopes <Hint text="只读工具授权范围" example="tasks:read" />
            </span>
            <div className="flex gap-2">
              {ALL_SCOPES.map((sc) => (
                <label key={sc} className="flex items-center gap-1 text-xs">
                  <input
                    type="checkbox"
                    checked={grantScopes.includes(sc)}
                    onChange={(e) =>
                      setGrantScopes((prev) => (e.target.checked ? [...prev, sc] : prev.filter((x) => x !== sc)))
                    }
                  />
                  {sc}
                </label>
              ))}
            </div>
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">有效天数（≤90）</span>
            <Input
              className="w-24"
              type="number"
              value={grantDays}
              onChange={(e) => setGrantDays(Number(e.target.value))}
            />
          </div>
          <Button
            disabled={busy || !grantName.trim() || grantScopes.length === 0}
            onClick={async () => {
              setBusy(true);
              try {
                const res = await http<{ token: string }>("/mcp/grants", {
                  method: "POST",
                  body: JSON.stringify({ name: grantName.trim(), scopes: grantScopes, days: grantDays }),
                });
                setNewToken(res.token);
                setGrantName("");
                await load();
              } catch (err) {
                toast.error(err instanceof Error ? err.message : "创建失败");
              } finally {
                setBusy(false);
              }
            }}
          >
            <Plus className="size-4" /> 创建 grant
          </Button>
        </div>
        {newToken ? (
          <div className="flex items-center gap-2 rounded border border-amber-500/40 bg-amber-500/10 p-2 text-xs">
            <Check className="size-4 text-amber-600 dark:text-amber-400" />
            <code className="font-mono">{newToken}</code>
            <Button
              size="sm"
              variant="ghost"
              onClick={() => {
                void navigator.clipboard.writeText(newToken);
                toast.success("已复制");
              }}
            >
              <Copy className="size-3.5" />
            </Button>
            <span className="text-muted-foreground inline-flex items-center gap-1">
              仅显示一次 <Hint text="刷新后无法再查看" example="请立即复制保存" />
            </span>
          </div>
        ) : null}
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>名称</TableHead>
              <TableHead>前缀</TableHead>
              <TableHead>scopes</TableHead>
              <TableHead>状态</TableHead>
              <TableHead className="text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {grants.length === 0 ? (
              <TableRow>
                <TableCell className="text-muted-foreground" colSpan={5}>
                  还没有 grant。
                </TableCell>
              </TableRow>
            ) : (
              grants.map((g) => (
                <TableRow key={g.id}>
                  <TableCell>{g.name}</TableCell>
                  <TableCell className="font-mono text-xs">{g.prefix}…</TableCell>
                  <TableCell className="text-xs">{g.scopes.join(", ")}</TableCell>
                  <TableCell>{g.revoked ? "已撤销" : "有效"}</TableCell>
                  <TableCell className="text-right">
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={busy || g.revoked}
                      onClick={async () => {
                        setBusy(true);
                        try {
                          await http(`/mcp/grants/${g.id}/revoke`, { method: "POST" });
                          toast.success("已撤销");
                          await load();
                        } catch (err) {
                          toast.error(err instanceof Error ? err.message : "撤销失败");
                        } finally {
                          setBusy(false);
                        }
                      }}
                    >
                      <ShieldOff className="size-3.5" /> 撤销
                    </Button>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </Card>
    </div>
  );
}
