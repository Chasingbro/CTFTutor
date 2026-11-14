"use client";

import * as React from "react";

import { Loader2, Plug, Plus, RefreshCw } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { http } from "@/lib/api";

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

  const load = React.useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await http<{ items: PlatformAccount[] }>("/platform/accounts");
      setItems(res.items ?? []);
    } catch (err) {
      setError(err instanceof Error ? err.message : "读取失败");
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function createAccount() {
    if (!label.trim() || !token.trim()) {
      toast.error("请填写标签与 token");
      return;
    }
    setBusy(true);
    try {
      await http("/platform/accounts", {
        method: "POST",
        body: JSON.stringify({ label: label.trim(), identity_kind: kind, token: token.trim() }),
      });
      setLabel("");
      setToken("");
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
      const res = await http<{ status: string }>(`/platform/accounts/${id}/test`, { method: "POST" });
      toast[res.status === "ok" ? "success" : "error"](res.status === "ok" ? "探活通过" : "探活失败");
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "探活失败");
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
    <div className="flex flex-col gap-4 p-4">
      <Card className="flex flex-col gap-3 p-4">
        <div className="flex items-center gap-2 text-sm font-medium">
          <Plug className="size-4" /> CTF2 平台账号
        </div>
        <p className="text-muted-foreground text-xs">
          平台归属在 Agent 侧；本地只记录操作人与审批人。token 加密存储，任何时候不回显。
        </p>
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
            <span className="text-muted-foreground text-xs">Token</span>
            <Input
              className="w-64"
              type="password"
              autoComplete="new-password"
              value={token}
              onChange={(e) => setToken(e.target.value)}
              placeholder="只写不读"
            />
          </div>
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
        <p className="text-muted-foreground mt-3 text-xs">
          入站 MCP grant 管理（创建/一次性显示/撤销）在 M3 里程碑提供。
        </p>
      </Card>
    </div>
  );
}
