"use client";

import * as React from "react";

import { Loader2, Network, Plus, RefreshCw } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";

interface VPNConnection {
  id: number;
  account_id: number;
  kind: string;
  label: string;
  allowed_cidrs: string[];
  status: string;
  socks_addr: string;
  last_error_code: string;
  refcount: number;
  split_tunnel: boolean;
  probe_target: string;
}

interface AccountLite {
  id: number;
  label: string;
}

const STATUS_META: Record<string, { label: string; className: string }> = {
  stopped: { label: "已停止", className: "bg-muted text-muted-foreground" },
  starting: { label: "启动中", className: "bg-blue-100 text-blue-700" },
  running: { label: "运行中", className: "bg-green-100 text-green-700" },
  degraded: { label: "降级", className: "bg-amber-100 text-amber-700" },
  error: { label: "异常", className: "bg-red-100 text-red-700" },
};

const KIND_LABELS: Record<string, string> = {
  wireguard: "WireGuard",
  openvpn: "OpenVPN",
  host: "宿主客户端",
};

export function VPNSection() {
  const [conns, setConns] = React.useState<VPNConnection[]>([]);
  const [accounts, setAccounts] = React.useState<AccountLite[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [busy, setBusy] = React.useState(false);

  const [accountId, setAccountId] = React.useState("");
  const [kind, setKind] = React.useState("wireguard");
  const [label, setLabel] = React.useState("");
  const [cidrs, setCidrs] = React.useState("");
  const [config, setConfig] = React.useState("");
  const [probeTarget, setProbeTarget] = React.useState("");
  const [splitTunnel, setSplitTunnel] = React.useState(true);
  const [confirmGlobal, setConfirmGlobal] = React.useState(false);

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const [cres, ares] = await Promise.all([
        http<{ items: VPNConnection[] }>("/platform/vpn/connections"),
        http<{ items: AccountLite[] }>("/platform/accounts").catch(() => ({ items: [] })),
      ]);
      setConns(cres.items ?? []);
      setAccounts(ares.items ?? []);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "读取 VPN 连接失败");
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function create() {
    const parsedCidrs = cidrs
      .split(/[,，\s]+/)
      .map((s) => s.trim())
      .filter(Boolean);
    if (!accountId || parsedCidrs.length === 0) {
      toast.error("请选择账号并登记网段");
      return;
    }
    const body: Record<string, unknown> = {
      account_id: Number(accountId),
      kind,
      label: label.trim(),
      allowed_cidrs: parsedCidrs,
    };
    if (kind === "host") {
      body.probe_target = probeTarget.trim();
      body.split_tunnel = splitTunnel;
      body.confirm_global_route = confirmGlobal;
    } else {
      body.config = config;
    }
    setBusy(true);
    try {
      await http("/platform/vpn/connections", { method: "POST", body: JSON.stringify(body) });
      toast.success("连接已登记");
      setLabel("");
      setCidrs("");
      setConfig("");
      setProbeTarget("");
      setConfirmGlobal(false);
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "登记失败");
    } finally {
      setBusy(false);
    }
  }

  async function action(id: number, op: "start" | "stop" | "health" | "delete") {
    if (op === "delete" && !window.confirm("删除该 VPN 连接？配置与登记一并清除。")) return;
    setBusy(true);
    try {
      if (op === "delete") {
        await http(`/platform/vpn/connections/${id}`, { method: "DELETE" });
        toast.success("连接已删除");
      } else if (op === "health") {
        await http(`/platform/vpn/connections/${id}/health`);
        toast.success("探活完成");
      } else {
        await http(`/platform/vpn/connections/${id}/${op}`, { method: "POST" });
        toast.success(op === "start" ? "连接已启动" : "连接已停止");
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "操作失败");
    } finally {
      setBusy(false);
      // 失败也要刷新：start 探针失败会把状态置 error，不刷新则状态列停留在旧值。
      await load();
    }
  }

  const accountLabel = (id: number) => accounts.find((a) => a.id === id)?.label ?? `#${id}`;

  return (
    <Card className="flex flex-col gap-3 p-4">
      <div className="flex items-center gap-2 text-sm font-medium">
        <Network className="size-4" /> VPN 连接
      </div>
      <p className="text-muted-foreground text-xs">
        连接级网段白名单 + 任务级精确 host 双层登记；VPN 只是路径，ScopeGuard 闸门不变。 配置正文只写服务端
        secrets，任何时候不回显。宿主客户端模式由你自行启停客户端，后端只登记与探活。
      </p>
      <div className="flex flex-wrap items-end gap-2">
        <div className="flex flex-col gap-1">
          <span className="text-muted-foreground text-xs">平台账号</span>
          <Select value={accountId} onValueChange={setAccountId}>
            <SelectTrigger className="w-40">
              <SelectValue placeholder="选择账号" />
            </SelectTrigger>
            <SelectContent>
              {accounts.map((a) => (
                <SelectItem key={a.id} value={String(a.id)}>
                  {a.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div className="flex flex-col gap-1">
          <span className="text-muted-foreground text-xs">类型</span>
          <Select value={kind} onValueChange={setKind}>
            <SelectTrigger className="w-36">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="wireguard">WireGuard</SelectItem>
              <SelectItem value="openvpn">OpenVPN</SelectItem>
              <SelectItem value="host">宿主客户端</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div className="flex flex-col gap-1">
          <span className="text-muted-foreground text-xs">标签</span>
          <Input className="w-32" value={label} onChange={(e) => setLabel(e.target.value)} placeholder="可选" />
        </div>
        <div className="flex flex-col gap-1">
          <span className="text-muted-foreground text-xs">登记网段（逗号分隔）</span>
          <Input className="w-52" value={cidrs} onChange={(e) => setCidrs(e.target.value)} placeholder="10.99.0.0/24" />
        </div>
        {kind === "host" ? (
          <>
            <div className="flex flex-col gap-1">
              <span className="text-muted-foreground text-xs">可达性探针（网段内 IP:port）</span>
              <Input
                className="w-48"
                value={probeTarget}
                onChange={(e) => setProbeTarget(e.target.value)}
                placeholder="10.99.0.1:8080"
              />
            </div>
            <label className="flex items-center gap-1 text-xs">
              <input type="checkbox" checked={splitTunnel} onChange={(e) => setSplitTunnel(e.target.checked)} />
              客户端为 split-tunnel
            </label>
            {!splitTunnel ? (
              <label className="flex items-center gap-1 text-xs text-amber-700">
                <input type="checkbox" checked={confirmGlobal} onChange={(e) => setConfirmGlobal(e.target.checked)} />
                我确认该客户端强制全局路由
              </label>
            ) : null}
          </>
        ) : (
          <div className="flex w-full flex-col gap-1">
            <span className="text-muted-foreground text-xs">
              {kind === "openvpn"
                ? "OpenVPN 配置（含 remote 行；证书/密钥文件自行放入连接 secrets 目录）"
                : "WireGuard 配置（AllowedIPs 会被强制覆盖为登记网段）"}
            </span>
            <Textarea
              className="h-24 font-mono text-xs"
              value={config}
              onChange={(e) => setConfig(e.target.value)}
              placeholder="只写不读"
            />
          </div>
        )}
        <Button disabled={busy} onClick={() => void create()}>
          <Plus className="size-4" /> 登记
        </Button>
        <Button variant="outline" disabled={busy} onClick={() => void load()}>
          <RefreshCw className="size-4" /> 刷新
        </Button>
      </div>
      {loading ? (
        <div className="text-muted-foreground flex items-center gap-2 text-sm">
          <Loader2 className="size-4 animate-spin" /> 加载中…
        </div>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>账号</TableHead>
              <TableHead>类型</TableHead>
              <TableHead>登记网段</TableHead>
              <TableHead>状态</TableHead>
              <TableHead>引用</TableHead>
              <TableHead>最近错误</TableHead>
              <TableHead className="text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {conns.length === 0 ? (
              <TableRow>
                <TableCell className="text-muted-foreground" colSpan={7}>
                  还没有 VPN 连接。
                </TableCell>
              </TableRow>
            ) : (
              conns.map((c) => {
                const meta = STATUS_META[c.status] ?? { label: c.status, className: "" };
                const active = c.status === "running" || c.status === "starting";
                return (
                  <TableRow key={c.id}>
                    <TableCell>
                      {accountLabel(c.account_id)}
                      {c.label ? <span className="text-muted-foreground ml-1 text-xs">({c.label})</span> : null}
                    </TableCell>
                    <TableCell>{KIND_LABELS[c.kind] ?? c.kind}</TableCell>
                    <TableCell className="font-mono text-xs">
                      {c.allowed_cidrs.join(", ")}
                      {c.kind === "host" ? (
                        <div className="text-muted-foreground">
                          探针 {c.probe_target || "—"} · {c.split_tunnel ? "split-tunnel" : "全局路由（已确认）"}
                        </div>
                      ) : null}
                    </TableCell>
                    <TableCell>
                      <Badge variant="outline" className={meta.className}>
                        {meta.label}
                      </Badge>
                    </TableCell>
                    <TableCell>{c.refcount}</TableCell>
                    <TableCell className="text-muted-foreground text-xs">{c.last_error_code || "—"}</TableCell>
                    <TableCell className="text-right">
                      <Button
                        size="sm"
                        variant="outline"
                        disabled={busy || active}
                        onClick={() => void action(c.id, "start")}
                      >
                        启动
                      </Button>
                      <Button
                        size="sm"
                        variant="ghost"
                        className="ml-1"
                        disabled={busy || c.status === "stopped"}
                        onClick={() => void action(c.id, "stop")}
                      >
                        停止
                      </Button>
                      <Button
                        size="sm"
                        variant="ghost"
                        className="ml-1"
                        disabled={busy}
                        onClick={() => void action(c.id, "health")}
                      >
                        探活
                      </Button>
                      <Button
                        size="sm"
                        variant="ghost"
                        className="ml-1"
                        disabled={busy}
                        onClick={() => void action(c.id, "delete")}
                      >
                        删除
                      </Button>
                    </TableCell>
                  </TableRow>
                );
              })
            )}
          </TableBody>
        </Table>
      )}
    </Card>
  );
}
