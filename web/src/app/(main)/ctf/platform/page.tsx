"use client";

import * as React from "react";

import { AlertCircle, KeyRound, Loader2, MoreHorizontal, Plug, Plus, RefreshCw, ShieldOff, Trash2 } from "lucide-react";
import { toast } from "sonner";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Label } from "@/components/ui/label";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { http } from "@/lib/api";

import { AccountDialog, AccountForm, type PlatformAccount } from "./account-dialog";
import { AdapterSection, type AdapterSummary } from "./adapter-workbench";
import { ArenaSection } from "./arena-section";
import { MCPGrantsSection } from "./mcp-grants-section";
import { VPNSection } from "./vpn-section";

const IDENTITY_LABELS: Record<string, string> = {
  agent: "Agent",
  pat: "PAT",
  api_token: "API Token",
  cookie: "Cookie",
  signed_key: "签名密钥",
};

const STATUS_META: Record<string, { label: string; className: string }> = {
  ok: { label: "可用", className: "bg-emerald-500/15 text-emerald-700 dark:text-emerald-400" },
  unverified: { label: "未验证", className: "bg-muted text-muted-foreground" },
  error: { label: "异常", className: "bg-red-500/15 text-red-700 dark:text-red-400" },
  unverifiable: { label: "无法验证", className: "bg-amber-500/15 text-amber-700 dark:text-amber-400" },
  disabled: { label: "已禁用", className: "bg-muted text-muted-foreground opacity-80" },
};

function statusBadgeFor(a: PlatformAccount): { label: string; className: string } {
  if (a.status === "error" && a.last_error_code === "unverifiable") {
    return STATUS_META.unverifiable;
  }
  return STATUS_META[a.status] ?? { label: a.status, className: "bg-muted text-muted-foreground" };
}

const PANE_TABS = [
  { key: "templates", label: "建立模板" },
  { key: "add", label: "添加账号" },
  { key: "manage", label: "管理账号" },
] as const;

function isAuthErrorCode(code?: string): boolean {
  if (!code) return false;
  const c = code.toLowerCase();
  return c === "http_401" || c === "unauthorized" || c === "token_expired" || c === "invalid_token";
}

export default function PlatformPage() {
  const [items, setItems] = React.useState<PlatformAccount[]>([]);
  const [adapters, setAdapters] = React.useState<AdapterSummary[]>([]);
  const [adaptersError, setAdaptersError] = React.useState("");
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");
  const [rowErrors, setRowErrors] = React.useState<Record<number, string>>({});
  const [testingIds, setTestingIds] = React.useState<Record<number, boolean>>({});
  const [mutatingIds, setMutatingIds] = React.useState<Record<number, boolean>>({});

  // Dialog state
  const [dialogOpen, setDialogOpen] = React.useState(false);
  const [dialogMode, setDialogMode] = React.useState<"create" | "edit">("create");
  const [editingAccount, setEditingAccount] = React.useState<PlatformAccount | null>(null);

  // 窄屏（<1280px）顶部三标签：模板 / 添加 / 管理；宽屏三方格并列时忽略该值
  const [pane, setPane] = React.useState<"templates" | "add" | "manage">("manage");
  const [manageTab, setManageTab] = React.useState("accounts");

  const load = React.useCallback(async () => {
    setLoading(true);
    setError("");
    setAdaptersError("");
    try {
      const [res, ares] = await Promise.all([
        http<{ items: PlatformAccount[] }>("/platform/accounts"),
        http<{ items: AdapterSummary[] }>("/platform/adapters").catch((err) => {
          setAdaptersError(err instanceof Error ? err.message : "读取平台适配器失败");
          return { items: [] };
        }),
      ]);
      setItems(res.items ?? []);
      setAdapters(ares.items ?? []);
    } catch (err) {
      setError(err instanceof Error ? err.message : "读取平台账号失败");
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  const adapterMap = React.useMemo(() => {
    const m = new Map<string, AdapterSummary>();
    for (const ad of adapters) m.set(ad.key, ad);
    return m;
  }, [adapters]);

  const groupedAccounts = React.useMemo(() => {
    const groups = new Map<string, PlatformAccount[]>();
    for (const acct of items) {
      const key = acct.platform || "ctf2";
      const list = groups.get(key) ?? [];
      list.push(acct);
      groups.set(key, list);
    }
    return Array.from(groups.entries()).map(([key, accounts]) => {
      const ad = adapterMap.get(key);
      let displayName = ad?.label || key;
      if (key === "ctf2") displayName = "CTF2（内置）";
      else if (key === "arena") displayName = "Arena（长亭）";
      const unknownAdapter = key !== "ctf2" && key !== "arena" && !ad && !adaptersError;
      return { key, displayName, unknownAdapter, accounts };
    });
  }, [items, adapterMap, adaptersError]);

  function openCreateDialog() {
    setDialogMode("create");
    setEditingAccount(null);
    setDialogOpen(true);
  }

  function openEditDialog(acct: PlatformAccount) {
    setDialogMode("edit");
    setEditingAccount(acct);
    setDialogOpen(true);
  }

  async function probeAccount(acct: PlatformAccount) {
    if (acct.status === "disabled") return;
    setTestingIds((prev) => ({ ...prev, [acct.id]: true }));
    setRowErrors((prev) => {
      const next = { ...prev };
      delete next[acct.id];
      return next;
    });
    try {
      const res = await http<{
        status: string;
        error_code?: string;
        unverifiable?: boolean;
        summary?: string;
      }>(`/platform/accounts/${acct.id}/test`, { method: "POST" });

      if (res.status === "ok") {
        toast.success(res.summary || `「${acct.label}」连接可用`);
      } else if (res.unverifiable || res.error_code === "unverifiable") {
        const msg = res.summary || "该平台暂无只读验证能力，无法验证";
        toast.warning(msg);
        setRowErrors((prev) => ({ ...prev, [acct.id]: msg }));
      } else {
        const msg = res.summary || `连接失败：${res.error_code || "unknown"}`;
        toast.error(msg);
        setRowErrors((prev) => ({ ...prev, [acct.id]: msg }));
      }
      await load();
    } catch (err) {
      const msg = err instanceof Error ? err.message : "测试请求失败";
      toast.error(msg);
      setRowErrors((prev) => ({ ...prev, [acct.id]: msg }));
    } finally {
      setTestingIds((prev) => ({ ...prev, [acct.id]: false }));
    }
  }

  async function disableAccount(acct: PlatformAccount) {
    setMutatingIds((prev) => ({ ...prev, [acct.id]: true }));
    try {
      await http(`/platform/accounts/${acct.id}/disable`, { method: "POST" });
      toast.success(`账号「${acct.label}」已禁用`);
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "禁用失败");
    } finally {
      setMutatingIds((prev) => ({ ...prev, [acct.id]: false }));
    }
  }

  const [deleteTarget, setDeleteTarget] = React.useState<PlatformAccount | null>(null);
  const [deletePreviewLoading, setDeletePreviewLoading] = React.useState(false);
  const [deletePreview, setDeletePreview] = React.useState<{
    tasks: Array<{ id: number; name: string; status: string; mode: string }>;
    challenge_count: number;
    has_vpn: boolean;
  } | null>(null);
  const [deleteLinkedTasks, setDeleteLinkedTasks] = React.useState(true);
  const [deleting, setDeleting] = React.useState(false);

  async function openDeleteDialog(acct: PlatformAccount) {
    setDeleteTarget(acct);
    setDeletePreview(null);
    setDeleteLinkedTasks(true);
    setDeletePreviewLoading(true);
    try {
      const preview = await http<{
        tasks: Array<{ id: number; name: string; status: string; mode: string }>;
        challenge_count: number;
        has_vpn: boolean;
      }>(`/platform/accounts/${acct.id}/delete-preview`);
      setDeletePreview(preview);
      setDeleteLinkedTasks(preview.tasks.length > 0 || preview.challenge_count > 0 || preview.has_vpn);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "读取关联任务失败");
      setDeleteTarget(null);
    } finally {
      setDeletePreviewLoading(false);
    }
  }

  async function confirmDeleteAccount() {
    if (!deleteTarget) return;
    const acct = deleteTarget;
    setDeleting(true);
    setMutatingIds((prev) => ({ ...prev, [acct.id]: true }));
    try {
      const qs = deleteLinkedTasks ? "?delete_tasks=true" : "";
      const res = await http<{ ok: boolean; deleted_tasks?: number }>(`/platform/accounts/${acct.id}${qs}`, {
        method: "DELETE",
      });
      const n = res.deleted_tasks ?? 0;
      toast.success(n > 0 ? `账号「${acct.label}」已删除，同时清理了 ${n} 个关联任务` : `账号「${acct.label}」已删除`);
      setDeleteTarget(null);
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "删除失败");
    } finally {
      setDeleting(false);
      setMutatingIds((prev) => ({ ...prev, [acct.id]: false }));
    }
  }

  const existingLabels = React.useMemo(() => items.map((a) => a.label), [items]);

  const handleSaved = React.useCallback(
    async (res: { id: number; tested?: boolean; testStatus?: string; testErrorCode?: string }) => {
      if (res.tested && res.testStatus !== "ok") {
        const msg =
          res.testErrorCode === "unverifiable"
            ? "该平台暂无只读验证能力，无法验证"
            : `连接测试未通过：${res.testErrorCode || "error"}`;
        setRowErrors((prev) => ({ ...prev, [res.id]: msg }));
      } else {
        setRowErrors((prev) => {
          const next = { ...prev };
          delete next[res.id];
          return next;
        });
      }
      await load();
    },
    [load],
  );

  const accountsPane =
    loading && items.length === 0 ? (
      <Card className="p-6">
        <div className="text-muted-foreground flex items-center gap-2 text-sm">
          <Loader2 className="size-4 animate-spin" /> 正在加载平台账号…
        </div>
      </Card>
    ) : items.length === 0 ? (
      <Card className="flex flex-col items-center justify-center gap-3 p-10 text-center" data-testid="empty-accounts">
        <KeyRound className="text-muted-foreground size-8" />
        <div className="flex flex-col gap-1">
          <h2 className="text-base font-medium">还没有接入任何平台账号</h2>
          <p className="text-muted-foreground text-sm">
            在「添加账号」中选择 CTF 平台并填写凭据，即可开始拉题与连接验证。
          </p>
        </div>
        <Button onClick={openCreateDialog} data-testid="empty-add-account-btn" className="xl:hidden">
          <Plus className="size-4" /> 添加第一个账号
        </Button>
      </Card>
    ) : (
      <div className="flex flex-col gap-4" data-testid="platform-groups">
        {groupedAccounts.map((group) => (
          <Card key={group.key} className="flex flex-col gap-3 p-4" data-testid={`platform-group-${group.key}`}>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <h2 className="text-sm font-semibold">{group.displayName}</h2>
                <Badge variant="secondary" className="text-xs">
                  {group.accounts.length} 个账号
                </Badge>
                {group.unknownAdapter ? (
                  <Badge variant="outline" className="text-xs text-amber-600 dark:text-amber-400">
                    未找到对应适配器（仅保留账号展示）
                  </Badge>
                ) : null}
              </div>
            </div>

            <div className="flex flex-col divide-y">
              {group.accounts.map((acct) => {
                const badge = statusBadgeFor(acct);
                const isTesting = Boolean(testingIds[acct.id]);
                const isMutating = Boolean(mutatingIds[acct.id]);
                const rowErr = rowErrors[acct.id];
                const authBroken = acct.status === "error" && isAuthErrorCode(acct.last_error_code);

                return (
                  <div
                    key={acct.id}
                    data-testid={`account-row-${acct.id}`}
                    className="flex flex-col gap-2 py-3 first:pt-1 last:pb-1"
                  >
                    <div className="flex min-w-0 flex-col gap-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-medium text-sm">{acct.label}</span>
                        <Badge variant="outline" className="text-xs font-normal">
                          {IDENTITY_LABELS[acct.identity_kind] ?? acct.identity_kind}
                        </Badge>
                        <Badge className={`border-0 text-xs ${badge.className}`}>{badge.label}</Badge>
                        {acct.credential_source === "ref" ? (
                          <span className="text-muted-foreground text-xs">外部引用</span>
                        ) : null}
                      </div>

                      <div className="text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
                        {acct.effective_base_url ? (
                          <span className="truncate font-mono" title={acct.effective_base_url}>
                            {acct.effective_base_url}
                          </span>
                        ) : null}
                        {acct.last_error_code ? (
                          <span className="text-destructive">错误码：{acct.last_error_code}</span>
                        ) : null}
                      </div>

                      {rowErr ? (
                        <p className="text-destructive text-xs" role="alert">
                          {rowErr}
                        </p>
                      ) : null}
                    </div>

                    <div className="flex flex-wrap items-center gap-2 shrink-0">
                      <Button
                        size="sm"
                        variant={authBroken ? "default" : "outline"}
                        data-testid={`manage-creds-${acct.id}`}
                        disabled={isMutating}
                        onClick={() => openEditDialog(acct)}
                      >
                        <KeyRound className="mr-1.5 size-3.5" />
                        {authBroken ? "更新凭据" : "管理凭据"}
                      </Button>
                      <Button
                        size="sm"
                        variant="outline"
                        data-testid={`test-account-${acct.id}`}
                        disabled={isTesting || isMutating || acct.status === "disabled"}
                        onClick={() => void probeAccount(acct)}
                      >
                        {isTesting ? <Loader2 className="mr-1.5 size-3.5 animate-spin" /> : null}
                        测试连接
                      </Button>
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <Button
                            size="sm"
                            variant="ghost"
                            aria-label={`账号 ${acct.label} 更多操作`}
                            data-testid={`more-actions-${acct.id}`}
                            disabled={isMutating}
                          >
                            <MoreHorizontal className="size-4" />
                          </Button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end">
                          <DropdownMenuItem
                            disabled={acct.status === "disabled" || isMutating}
                            onClick={() => void disableAccount(acct)}
                          >
                            <ShieldOff className="mr-2 size-4" />
                            {acct.status === "disabled" ? "已禁用" : "禁用账号"}
                          </DropdownMenuItem>
                          <DropdownMenuItem
                            className="text-destructive focus:text-destructive"
                            disabled={isMutating}
                            onClick={() => void openDeleteDialog(acct)}
                          >
                            <Trash2 className="mr-2 size-4" /> 删除账号
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    </div>
                    {acct.platform === "arena" ? (
                      <ArenaSection account={{ id: acct.id, label: acct.label }} />
                    ) : null}
                  </div>
                );
              })}
            </div>
          </Card>
        ))}
      </div>
    );

  return (
    <div className="flex h-full min-h-0 flex-col gap-3">
      <header className="flex shrink-0 flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 font-semibold text-2xl tracking-tight">
            <Plug className="size-6 text-primary" /> 平台账号管理
          </h1>
          <p className="mt-1 text-muted-foreground text-sm">
            建立模板 → 添加账号 → 管理账号；VPN 通道与入站 MCP 授权在「管理账号」的标签页里。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button variant="outline" onClick={() => void load()} disabled={loading}>
            <RefreshCw className={`size-4 ${loading ? "animate-spin" : ""}`} /> 刷新
          </Button>
          <Button data-testid="add-account-btn" className="xl:hidden" onClick={openCreateDialog}>
            <Plus className="size-4" /> 添加账号
          </Button>
        </div>
      </header>

      {error ? (
        <Alert variant="destructive" role="alert" className="shrink-0">
          <AlertCircle className="size-4" />
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      ) : null}

      <div className="flex shrink-0 gap-2 xl:hidden" role="tablist" aria-label="平台账号页分区">
        {PANE_TABS.map((t) => (
          <Button
            key={t.key}
            type="button"
            role="tab"
            aria-selected={pane === t.key}
            size="sm"
            variant={pane === t.key ? "default" : "outline"}
            data-testid={`pane-tab-${t.key}`}
            onClick={() => setPane(t.key)}
          >
            {t.label}
          </Button>
        ))}
      </div>

      <div className="grid min-h-0 flex-1 grid-rows-[minmax(0,1fr)] gap-3 xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_minmax(0,1.25fr)]">
        {/* 列 1：建立模板 */}
        <div
          className={`min-h-0 space-y-3 overflow-y-auto pr-1 ${pane === "templates" ? "block" : "hidden"} xl:block`}
          data-testid="pane-templates"
        >
          <AdapterSection accounts={items} onSaved={() => void load()} />
        </div>

        {/* 列 2：添加账号 */}
        <div
          className={`min-h-0 space-y-3 overflow-y-auto pr-1 ${pane === "add" ? "block" : "hidden"} xl:block`}
          data-testid="pane-add"
        >
          <Card className="flex flex-col gap-3 p-4" data-testid="add-account-pane">
            <div className="flex items-center gap-2 text-sm font-medium">
              <Plus className="size-4" /> 添加账号
            </div>
            <AccountForm
              mode="create"
              account={null}
              adapters={adapters}
              adaptersError={adaptersError}
              onRetryAdapters={() => void load()}
              existingLabels={existingLabels}
              onSaved={handleSaved}
            />
          </Card>
        </div>

        {/* 列 3：管理账号（VPN 通道与入站 MCP 授权收进底部标签页） */}
        <div
          className={`min-h-0 space-y-3 overflow-y-auto pr-1 ${pane === "manage" ? "block" : "hidden"} xl:block`}
          data-testid="pane-manage"
        >
          <Tabs value={manageTab} onValueChange={setManageTab} className="flex flex-col gap-3">
            <TabsList>
              <TabsTrigger value="accounts">账号</TabsTrigger>
              <TabsTrigger value="vpn">VPN 通道</TabsTrigger>
              <TabsTrigger value="mcp">入站 MCP 授权</TabsTrigger>
            </TabsList>
            <TabsContent value="accounts" className="flex flex-col gap-3">
              {accountsPane}
            </TabsContent>
            <TabsContent value="vpn">
              <VPNSection />
            </TabsContent>
            <TabsContent value="mcp">
              <MCPGrantsSection parentOpen={manageTab === "mcp"} />
            </TabsContent>
          </Tabs>
        </div>
      </div>

      <Dialog
        open={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open && !deleting) setDeleteTarget(null);
        }}
      >
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>确认删除平台账号「{deleteTarget?.label}」</DialogTitle>
            <DialogDescription>删除后账号凭据与配置不可恢复，请确认是否顺带清理关联任务。</DialogDescription>
          </DialogHeader>
          {deletePreviewLoading ? (
            <div className="flex items-center gap-2 py-4 text-muted-foreground text-sm">
              <Loader2 className="size-4 animate-spin" /> 正在统计该账号关联的任务与账本…
            </div>
          ) : deletePreview ? (
            <div className="space-y-3 py-1 text-sm">
              {deletePreview.tasks.length > 0 ? (
                <div className="space-y-1.5">
                  <div className="font-medium text-xs text-muted-foreground">
                    关联任务（共 {deletePreview.tasks.length} 个）：
                  </div>
                  <div className="max-h-40 space-y-1 overflow-y-auto rounded-md border bg-muted/30 p-2">
                    {deletePreview.tasks.map((t) => (
                      <div key={t.id} className="flex items-center justify-between gap-2 text-xs">
                        <span className="truncate">
                          #{t.id} {t.name || "未命名任务"}
                        </span>
                        <Badge variant="outline" className="shrink-0 text-[10px]">
                          {t.status}
                        </Badge>
                      </div>
                    ))}
                  </div>
                </div>
              ) : (
                <p className="text-muted-foreground text-xs">该账号下暂无关联任务。</p>
              )}

              {deletePreview.tasks.length > 0 || deletePreview.challenge_count > 0 || deletePreview.has_vpn ? (
                <div className="flex items-start gap-2 rounded-md border border-destructive/30 bg-destructive/5 p-2.5">
                  <Checkbox
                    id="delete-account-linked-tasks"
                    checked={deleteLinkedTasks}
                    onCheckedChange={(v) => setDeleteLinkedTasks(Boolean(v))}
                    className="mt-0.5"
                  />
                  <Label
                    htmlFor="delete-account-linked-tasks"
                    className="cursor-pointer font-normal text-xs leading-relaxed"
                  >
                    同时清理该账号关联的 {deletePreview.tasks.length} 个任务
                    {deletePreview.challenge_count > 0 ? `、${deletePreview.challenge_count} 条题目账本` : ""}
                    {deletePreview.has_vpn ? "及绑定的 VPN 通道容器" : ""}
                  </Label>
                </div>
              ) : null}
            </div>
          ) : null}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setDeleteTarget(null)} disabled={deleting}>
              取消
            </Button>
            <Button
              type="button"
              variant="destructive"
              onClick={() => void confirmDeleteAccount()}
              disabled={deleting || deletePreviewLoading}
            >
              {deleting ? <Loader2 className="mr-1.5 size-4 animate-spin" /> : <Trash2 className="mr-1.5 size-4" />}
              确认删除
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <AccountDialog
        open={dialogOpen}
        onOpenChange={setDialogOpen}
        mode={dialogMode}
        account={editingAccount}
        adapters={adapters}
        adaptersError={adaptersError}
        onRetryAdapters={() => void load()}
        existingLabels={existingLabels}
        onSaved={handleSaved}
      />
    </div>
  );
}
