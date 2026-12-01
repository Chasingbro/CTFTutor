"use client";

import * as React from "react";

import { Check, Copy, Plug, Plus, ShieldOff, X } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { http } from "@/lib/api";

import { Hint } from "./hint";

export interface MCPGrant {
  id: number;
  name: string;
  owner_id: number;
  scopes: string[];
  prefix: string;
  revoked: boolean;
}

const ALL_SCOPES = ["tasks:read", "challenges:read", "probes:read", "writeups:read"];

export function MCPGrantsSection({ parentOpen = true }: { parentOpen?: boolean }) {
  const [grants, setGrants] = React.useState<MCPGrant[]>([]);
  const [grantName, setGrantName] = React.useState("");
  const [grantScopes, setGrantScopes] = React.useState<string[]>(["tasks:read"]);
  const [grantDays, setGrantDays] = React.useState(30);
  const [newToken, setNewToken] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const openEpochRef = React.useRef(0);
  const parentOpenRef = React.useRef(parentOpen);
  parentOpenRef.current = parentOpen;

  const load = React.useCallback(async () => {
    try {
      const res = await http<{ items: MCPGrant[] }>("/mcp/grants");
      setGrants(res.items ?? []);
    } catch {
      setGrants([]);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  // 折叠/关闭高级区域时清空一次性明文 token，并使在途创建请求的展示失效。
  React.useEffect(() => {
    if (!parentOpen) {
      openEpochRef.current += 1;
      setNewToken("");
    }
  }, [parentOpen]);

  return (
    <Card className="flex flex-col gap-3 p-4" data-testid="mcp-grants-section">
      <div className="flex items-center gap-2 text-sm font-medium">
        <Plug className="size-4" /> 入站 MCP 授权（外部智能体只读访问）
        <Hint text="用于外部智能体只读访问本平台，与出站平台登录凭据无关" example="grant token 调 /api/platform/mcp" />
      </div>
      <div className="flex flex-wrap items-end gap-3">
        <div className="flex flex-col gap-1">
          <Label htmlFor="mcp-grant-name" className="text-muted-foreground text-xs">
            名称
          </Label>
          <Input
            id="mcp-grant-name"
            className="w-40"
            value={grantName}
            onChange={(e) => setGrantName(e.target.value)}
            placeholder="例如 local-agent"
          />
        </div>
        <div className="flex flex-col gap-1">
          <span className="text-muted-foreground flex items-center gap-1 text-xs">
            授权范围 <Hint text="只读工具授权范围" example="tasks:read" />
          </span>
          <div className="flex flex-wrap gap-2 py-1">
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
          <Label htmlFor="mcp-grant-days" className="text-muted-foreground text-xs">
            有效天数（≤90）
          </Label>
          <Input
            id="mcp-grant-days"
            className="w-24"
            type="number"
            value={grantDays}
            onChange={(e) => setGrantDays(Number(e.target.value))}
          />
        </div>
        <Button
          disabled={busy || !grantName.trim() || grantScopes.length === 0}
          data-testid="mcp-create-btn"
          onClick={async () => {
            const reqEpoch = openEpochRef.current;
            setBusy(true);
            try {
              const res = await http<{ token: string }>("/mcp/grants", {
                method: "POST",
                body: JSON.stringify({ name: grantName.trim(), scopes: grantScopes, days: grantDays }),
              });
              if (parentOpenRef.current && openEpochRef.current === reqEpoch) {
                setNewToken(res.token);
              }
              setGrantName("");
              await load();
            } catch (err) {
              toast.error(err instanceof Error ? err.message : "创建失败");
            } finally {
              setBusy(false);
            }
          }}
        >
          <Plus className="size-4" /> 创建授权
        </Button>
      </div>
      {newToken ? (
        <div
          className="flex flex-wrap items-center gap-2 rounded border border-amber-500/40 bg-amber-500/10 p-2 text-xs"
          data-testid="mcp-new-token"
        >
          <Check className="size-4 text-amber-600 dark:text-amber-400" />
          <code className="font-mono break-all">{newToken}</code>
          <Button
            size="sm"
            variant="ghost"
            aria-label="复制 token"
            onClick={() => {
              void navigator.clipboard.writeText(newToken);
              toast.success("已复制");
            }}
          >
            <Copy className="size-3.5" />
          </Button>
          <span className="text-muted-foreground inline-flex items-center gap-1">
            仅显示一次 <Hint text="关闭或刷新后无法再查看" example="请立即复制保存" />
          </span>
          <Button
            size="sm"
            variant="ghost"
            aria-label="隐藏一次性 token"
            onClick={() => setNewToken("")}
            className="ml-auto"
          >
            <X className="size-3.5" />
          </Button>
        </div>
      ) : null}
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>名称</TableHead>
            <TableHead>前缀</TableHead>
            <TableHead>授权范围</TableHead>
            <TableHead>状态</TableHead>
            <TableHead className="text-right">操作</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {grants.length === 0 ? (
            <TableRow>
              <TableCell className="text-muted-foreground" colSpan={5}>
                还没有入站 MCP 授权。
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
  );
}
