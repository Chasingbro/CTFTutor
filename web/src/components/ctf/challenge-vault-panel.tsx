"use client";

import * as React from "react";

import {
  Activity,
  Binary,
  Cloud,
  Eye,
  EyeOff,
  Flag,
  Flame,
  KeyRound,
  Network,
  Plus,
  RefreshCw,
  Server,
  Terminal,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { api } from "@/lib/api";
import type {
  ChallengePhase,
  ChallengeStatesResponse,
  ChallengeStateManualPatch,
  TaskChallengeState,
} from "@/lib/types";

export function phaseMeta(phase: ChallengePhase | string): { label: string; cls: string } {
  switch (phase) {
    case "completed":
      return {
        label: "已通关",
        cls: "border-emerald-500/40 bg-emerald-500/15 text-emerald-700 dark:text-emerald-300",
      };
    case "intranet_lateral":
      return {
        label: "Phase 2 横向",
        cls: "border-violet-500/40 bg-violet-500/15 text-violet-700 dark:text-violet-300",
      };
    default:
      return {
        label: "Phase 1 破口",
        cls: "border-amber-500/40 bg-amber-500/15 text-amber-700 dark:text-amber-300",
      };
  }
}

export function profileMeta(profile: string): { label: string; cls: string } {
  if (profile === "binary") {
    return {
      label: "binary · 二进制",
      cls: "border-indigo-500/40 bg-indigo-500/15 text-indigo-700 dark:text-indigo-300",
    };
  }
  if (profile === "cloud") {
    return {
      label: "cloud · 云原生",
      cls: "border-sky-500/40 bg-sky-500/15 text-sky-700 dark:text-sky-300",
    };
  }
  return {
    label: "pentest · 渗透",
    cls: "border-amber-500/40 bg-amber-500/15 text-amber-700 dark:text-amber-300",
  };
}

/**
 * 活态战果账本面板（S4 面板 2）：嵌入情报图右侧 Inspector，支持按题查看立足点/凭据/隧道/内网主机
 * 与 foothold.sh，并在 canWrite=true 时执行人工纠偏（标失效/恢复、切换阶段、补录凭据与内网主机）。
 */
export function ChallengeVaultInspector({
  taskId,
  data,
  selectedChallengeKey,
  onReload,
}: {
  taskId: string | number;
  data: ChallengeStatesResponse | null;
  selectedChallengeKey?: string | null;
  onReload: () => Promise<void> | void;
}) {
  const states = data?.states ?? [];
  const canWrite = Boolean(data?.can_write);
  const [activeKey, setActiveKey] = React.useState<string>("");
  const [revealedCreds, setRevealedCreds] = React.useState<Record<string, boolean>>({});
  const [busy, setBusy] = React.useState(false);
  const [profileBusy, setProfileBusy] = React.useState<"pentest" | "binary" | "cloud" | null>(null);

  // 人工补录凭据/内网主机表单
  const [credHost, setCredHost] = React.useState("");
  const [credSvc, setCredSvc] = React.useState("ssh");
  const [credUser, setCredUser] = React.useState("");
  const [credSecret, setCredSecret] = React.useState("");
  const [hostIP, setHostIP] = React.useState("");
  const [hostName, setHostName] = React.useState("");
  const [hostPorts, setHostPorts] = React.useState("");

  React.useEffect(() => {
    if (selectedChallengeKey) {
      const hit = states.find(
        (s) =>
          s.challenge_key === selectedChallengeKey ||
          s.challenge_key === `chal:${selectedChallengeKey}` ||
          s.challenge_key.replace(/^chal:/, "") === selectedChallengeKey.replace(/^chal:/, ""),
      );
      if (hit) {
        setActiveKey(hit.challenge_key);
        return;
      }
    }
    if (states.length > 0 && !states.some((s) => s.challenge_key === activeKey)) {
      setActiveKey(states[0].challenge_key);
    }
  }, [selectedChallengeKey, states, activeKey]);

  const current: TaskChallengeState | undefined = states.find((s) => s.challenge_key === activeKey) ?? states[0];

  const applyPatch = async (ck: string, patchBody: ChallengeStateManualPatch, okMsg: string) => {
    setBusy(true);
    try {
      await api.patchTaskChallengeState(taskId, ck, patchBody);
      toast.success(okMsg);
      await onReload();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "更新战果账本失败");
    } finally {
      setBusy(false);
    }
  };

  // 题级 Profile 一键热切：切换后刷新账本，让 active_profiles 徽章即时生效。
  const switchProfile = async (profile: "pentest" | "binary" | "cloud") => {
    if (!current) return;
    setProfileBusy(profile);
    try {
      await api.activateChallengeProfile(taskId, current.challenge_key, {
        profile,
        reason: "人工前端切换",
      });
      toast.success(
        `已激活 ${profile === "binary" ? "Binary" : profile === "cloud" ? "Cloud" : "Pentest"} 工具箱`,
      );
      await onReload();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "切换题目 Profile 失败");
    } finally {
      setProfileBusy(null);
    }
  };

  if (states.length === 0) {
    return (
      <div className="flex flex-col items-center justify-center gap-2 py-8 text-center text-muted-foreground text-xs">
        <Terminal className="size-6 opacity-40" />
        <p className="font-medium text-foreground">暂无题目活态战果记录</p>
        <p className="max-w-[240px] leading-relaxed">
          当 Worker 调用 <code className="rounded bg-muted px-1">update_foothold_state</code> 或启动多阶段题目容器后，
          立足点、凭据、隧道与热容器状态会实时汇聚在此。
        </p>
      </div>
    );
  }

  const pm = current ? phaseMeta(current.phase) : phaseMeta("recon_entry");

  return (
    <div className="flex flex-col gap-3 text-xs">
      {/* 题目选择器 */}
      <div className="flex items-center justify-between gap-2">
        <Select value={current?.challenge_key ?? ""} onValueChange={setActiveKey}>
          <SelectTrigger className="h-7 flex-1 text-xs">
            <SelectValue placeholder="选择题目" />
          </SelectTrigger>
          <SelectContent>
            {states.map((st) => (
              <SelectItem key={st.challenge_key} value={st.challenge_key} className="text-xs">
                {st.challenge_key} · {phaseMeta(st.phase).label}
                {st.flags_total > 0 ? ` (${st.flags_solved}/${st.flags_total})` : ""}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Button size="icon" variant="ghost" className="size-7" onClick={() => void onReload()} title="刷新账本">
          <RefreshCw className="size-3.5" />
        </Button>
      </div>

      {current ? (
        <>
          {/* 阶段与热容器概览 */}
          <div className="flex flex-wrap items-center gap-1.5 rounded-md border bg-muted/20 p-2">
            <span className={`rounded border px-1.5 py-0.5 text-[10px] font-medium ${pm.cls}`}>{pm.label}</span>
            {(current.active_profiles && current.active_profiles.length > 0
              ? current.active_profiles
              : ["pentest"]
            ).map((p) => {
              const pm2 = profileMeta(p);
              return (
                <Badge key={p} variant="outline" className={`h-5 px-1.5 text-[10px] ${pm2.cls}`}>
                  {pm2.label}
                </Badge>
              );
            })}
            {current.flags_total > 0 ? (
              <Badge variant="outline" className="h-5 gap-1 px-1.5 text-[10px]">
                <Flag className="size-2.5 text-emerald-500" />
                {current.flags_solved}/{current.flags_total}
              </Badge>
            ) : null}
            {current.hot_container ? (
              <Badge
                variant="outline"
                className="h-5 gap-1 border-emerald-500/40 bg-emerald-500/10 px-1.5 text-[10px] text-emerald-700 dark:text-emerald-300"
              >
                <Flame className="size-2.5" /> 热容器在线
              </Badge>
            ) : (
              <Badge variant="secondary" className="h-5 px-1.5 text-[10px]">
                冷态
              </Badge>
            )}
            <Button
              size="sm"
              variant="outline"
              disabled={profileBusy !== null}
              className="h-5 gap-1 px-1.5 text-[10px]"
              onClick={() => void switchProfile("binary")}
              title="切换到二进制/逆向工具箱（强推理模型）"
            >
              <Binary className="size-2.5" />
              {profileBusy === "binary" ? "切换中…" : "激活 Binary 工具箱"}
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={profileBusy !== null}
              className="h-5 gap-1 px-1.5 text-[10px]"
              onClick={() => void switchProfile("pentest")}
              title="切换到 Web/内网渗透工具箱"
            >
              <Network className="size-2.5" />
              {profileBusy === "pentest" ? "切换中…" : "激活 Pentest 工具箱"}
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={profileBusy !== null}
              className="h-5 gap-1 px-1.5 text-[10px]"
              onClick={() => void switchProfile("cloud")}
              title="切换到云原生/K8s 逃逸工具箱"
            >
              <Cloud className="size-2.5" />
              {profileBusy === "cloud" ? "切换中…" : "激活 Cloud 工具箱"}
            </Button>
            {canWrite ? (
              <Select
                value={current.phase}
                disabled={busy}
                onValueChange={(v) =>
                  void applyPatch(current.challenge_key, { phase: v as ChallengePhase }, "已切换题目阶段")
                }
              >
                <SelectTrigger className="ml-auto h-6 w-[112px] text-[10px]">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="recon_entry" className="text-xs">
                    Phase 1 破口
                  </SelectItem>
                  <SelectItem value="intranet_lateral" className="text-xs">
                    Phase 2 横向
                  </SelectItem>
                  <SelectItem value="completed" className="text-xs">
                    已通关
                  </SelectItem>
                </SelectContent>
              </Select>
            ) : null}
          </div>

          {current.repro_script ? (
            <div className="rounded border bg-muted/30 px-2 py-1.5 font-mono text-[11px]">
              <span className="text-muted-foreground">恢复脚本: </span>
              <span className="break-all text-foreground">{current.repro_script}</span>
            </div>
          ) : null}

          {/* 立足点 */}
          <div className="space-y-1.5">
            <div className="flex items-center gap-1 font-medium text-muted-foreground">
              <Terminal className="size-3" /> 立足点 ({current.footholds.length})
            </div>
            {current.footholds.length === 0 ? (
              <p className="text-[11px] text-muted-foreground">暂无立足点记录</p>
            ) : (
              <div className="space-y-1.5">
                {current.footholds.map((f) => (
                  <div
                    key={f.id}
                    className={`rounded border p-2 ${f.active ? "border-border" : "border-dashed opacity-60"}`}
                  >
                    <div className="flex items-center justify-between gap-1">
                      <span className="font-mono font-medium">
                        {f.host} <Badge variant="secondary" className="ml-1 h-4 px-1 text-[10px]">{f.access_kind}</Badge>
                      </span>
                      {canWrite ? (
                        <Button
                          size="sm"
                          variant="ghost"
                          disabled={busy}
                          className="h-5 px-1.5 text-[10px]"
                          onClick={() =>
                            void applyPatch(
                              current.challenge_key,
                              { toggle_foothold_id: f.id, toggle_foothold_active: !f.active },
                              f.active ? "已标记立足点失效" : "已恢复立足点",
                            )
                          }
                        >
                          {f.active ? "标记失效" : "恢复有效"}
                        </Button>
                      ) : null}
                    </div>
                    {f.endpoint ? <div className="mt-0.5 break-all font-mono text-[10px] text-muted-foreground">{f.endpoint}</div> : null}
                    {f.note ? <div className="mt-0.5 text-[11px] text-muted-foreground">{f.note}</div> : null}
                  </div>
                ))}
              </div>
            )}
          </div>

          {/* 隧道 */}
          <div className="space-y-1.5">
            <div className="flex items-center gap-1 font-medium text-muted-foreground">
              <Network className="size-3" /> 活跃隧道 ({current.tunnels.length})
            </div>
            {current.tunnels.length === 0 ? (
              <p className="text-[11px] text-muted-foreground">暂无隧道记录</p>
            ) : (
              <div className="space-y-1.5">
                {current.tunnels.map((tn) => (
                  <div
                    key={tn.id}
                    className={`rounded border p-2 ${tn.active ? "border-sky-500/40 bg-sky-500/[0.04]" : "border-dashed opacity-60"}`}
                  >
                    <div className="flex items-center justify-between gap-1">
                      <span className="font-mono font-medium">
                        {tn.kind} @ {tn.local_addr}
                      </span>
                      {canWrite ? (
                        <Button
                          size="sm"
                          variant="ghost"
                          disabled={busy}
                          className="h-5 px-1.5 text-[10px]"
                          onClick={() =>
                            void applyPatch(
                              current.challenge_key,
                              { toggle_tunnel_id: tn.id, toggle_tunnel_active: !tn.active },
                              tn.active ? "已标记隧道失效（下一接力不再复用）" : "已恢复隧道",
                            )
                          }
                        >
                          {tn.active ? "标记失效" : "恢复"}
                        </Button>
                      ) : null}
                    </div>
                    {tn.target_cidr ? (
                      <div className="mt-0.5 font-mono text-[10px] text-muted-foreground">网段: {tn.target_cidr}</div>
                    ) : null}
                    {tn.note ? <div className="mt-0.5 text-[11px] text-muted-foreground">{tn.note}</div> : null}
                  </div>
                ))}
              </div>
            )}
          </div>

          {/* 凭据（默认遮蔽，点击显隐） */}
          <div className="space-y-1.5">
            <div className="flex items-center gap-1 font-medium text-muted-foreground">
              <KeyRound className="size-3" /> 内网凭据 ({current.creds.length})
            </div>
            {current.creds.length === 0 ? (
              <p className="text-[11px] text-muted-foreground">暂无凭据记录</p>
            ) : (
              <div className="space-y-1">
                {current.creds.map((c) => {
                  const shown = Boolean(revealedCreds[c.id]);
                  return (
                    <div key={c.id} className="rounded border p-2 font-mono text-[11px]">
                      <div className="flex items-center justify-between gap-1">
                        <span className="truncate font-medium">
                          {c.host || "*"} / {c.service || "other"} · {c.username || "-"}
                        </span>
                        <Button
                          size="icon"
                          variant="ghost"
                          className="size-5 shrink-0"
                          onClick={() => setRevealedCreds((m) => ({ ...m, [c.id]: !m[c.id] }))}
                          title={shown ? "遮蔽密文" : "显示密文"}
                        >
                          {shown ? <EyeOff className="size-3" /> : <Eye className="size-3" />}
                        </Button>
                      </div>
                      <div className="mt-0.5 break-all text-muted-foreground">
                        {shown ? c.secret || "(empty)" : "••••••••••••"}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>

          {/* 内网主机 */}
          <div className="space-y-1.5">
            <div className="flex items-center gap-1 font-medium text-muted-foreground">
              <Server className="size-3" /> 已发现内网主机 ({current.hosts.length})
            </div>
            {current.hosts.length === 0 ? (
              <p className="text-[11px] text-muted-foreground">暂无内网主机</p>
            ) : (
              <div className="space-y-1">
                {current.hosts.map((h) => (
                  <div key={h.ip} className="rounded border px-2 py-1.5 font-mono text-[11px]">
                    <span className="font-medium">{h.ip}</span>
                    {h.hostname ? <span className="ml-1 text-muted-foreground">({h.hostname})</span> : null}
                    {h.ports ? <div className="text-[10px] text-muted-foreground">ports: {h.ports}</div> : null}
                    {h.services ? <div className="text-[10px] text-muted-foreground">svc: {h.services}</div> : null}
                  </div>
                ))}
              </div>
            )}
          </div>

          {/* 人工补录（仅可写用户可见） */}
          {canWrite ? (
            <div className="space-y-2 rounded-md border border-dashed p-2">
              <div className="font-medium text-[11px] text-muted-foreground">人工补录（写入后立即注入下一接力 Worker）</div>
              <div className="grid grid-cols-2 gap-1.5">
                <Input
                  placeholder="凭据主机/IP"
                  value={credHost}
                  onChange={(e) => setCredHost(e.target.value)}
                  className="h-6 text-[11px]"
                />
                <Input
                  placeholder="服务(ssh/http)"
                  value={credSvc}
                  onChange={(e) => setCredSvc(e.target.value)}
                  className="h-6 text-[11px]"
                />
                <Input
                  placeholder="用户名"
                  value={credUser}
                  onChange={(e) => setCredUser(e.target.value)}
                  className="h-6 text-[11px]"
                />
                <Input
                  placeholder="密码/Token"
                  value={credSecret}
                  onChange={(e) => setCredSecret(e.target.value)}
                  className="h-6 text-[11px]"
                />
              </div>
              <Button
                size="sm"
                variant="outline"
                disabled={busy || (!credUser.trim() && !credSecret.trim())}
                className="h-6 w-full gap-1 text-[11px]"
                onClick={() => {
                  void applyPatch(
                    current.challenge_key,
                    {
                      add_cred: {
                        host: credHost.trim(),
                        service: credSvc.trim() || "other",
                        username: credUser.trim(),
                        secret: credSecret.trim(),
                      },
                    },
                    "已补录凭据",
                  ).then(() => {
                    setCredUser("");
                    setCredSecret("");
                  });
                }}
              >
                <Plus className="size-3" /> 追加凭据
              </Button>

              <div className="grid grid-cols-3 gap-1.5 pt-1">
                <Input
                  placeholder="内网 IP"
                  value={hostIP}
                  onChange={(e) => setHostIP(e.target.value)}
                  className="h-6 text-[11px]"
                />
                <Input
                  placeholder="主机名"
                  value={hostName}
                  onChange={(e) => setHostName(e.target.value)}
                  className="h-6 text-[11px]"
                />
                <Input
                  placeholder="端口"
                  value={hostPorts}
                  onChange={(e) => setHostPorts(e.target.value)}
                  className="h-6 text-[11px]"
                />
              </div>
              <Button
                size="sm"
                variant="outline"
                disabled={busy || !hostIP.trim()}
                className="h-6 w-full gap-1 text-[11px]"
                onClick={() => {
                  void applyPatch(
                    current.challenge_key,
                    {
                      add_host: {
                        ip: hostIP.trim(),
                        hostname: hostName.trim() || undefined,
                        ports: hostPorts.trim() || undefined,
                      },
                    },
                    "已补录内网主机并同步至资产台账",
                  ).then(() => {
                    setHostIP("");
                    setHostName("");
                    setHostPorts("");
                  });
                }}
              >
                <Plus className="size-3" /> 追加内网主机
              </Button>
            </div>
          ) : null}
        </>
      ) : null}
    </div>
  );
}

/**
 * 多阶段渗透效能审计卡（S4 面板 3）：嵌入任务复盘视图，量化展示热容器复用率、自动续命、
 * 里程碑奖励、熔断次数与各题 Phase 1/2 推进状态。
 */
export function MultistageEfficiencyAuditCard({ taskId }: { taskId: string | number }) {
  const [data, setData] = React.useState<ChallengeStatesResponse | null>(null);
  const [loading, setLoading] = React.useState(false);

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const res = await api.getTaskChallengeStates(taskId);
      setData(res);
    } catch {
      setData(null);
    } finally {
      setLoading(false);
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
  }, [load]);

  if (loading && !data) return null;
  if (!data || data.states.length === 0) return null;

  const s = data.summary;
  const reusePct = Math.round((s.hot_reuse_rate || 0) * 100);

  return (
    <div className="rounded border">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-2.5 py-1.5">
        <span className="flex items-center gap-1.5 font-medium">
          <Activity className="size-3.5 text-violet-500" />
          多阶段渗透效能审计卡
          <Badge variant="outline" className="text-[10px]">
            {s.total_challenges} 题
          </Badge>
        </span>
        <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
          <span>Phase1: {s.phase1_count}</span>
          <span>·</span>
          <span className="text-violet-600 dark:text-violet-400">Phase2: {s.phase2_count}</span>
          <span>·</span>
          <span className="text-emerald-600 dark:text-emerald-400">通关: {s.completed_count}</span>
        </div>
      </div>

      <div className="grid grid-cols-2 gap-2 p-2.5 sm:grid-cols-5">
        <div className="rounded border bg-muted/20 px-2 py-1.5">
          <div className="text-[10px] text-muted-foreground">热容器复用率</div>
          <div className="font-mono font-semibold text-sm text-emerald-600 dark:text-emerald-400">{reusePct}%</div>
          <div className="text-[10px] text-muted-foreground">
            复用 {s.hot_reuses} / 重启 {s.container_restarts}
          </div>
        </div>
        <div className="rounded border bg-muted/20 px-2 py-1.5">
          <div className="text-[10px] text-muted-foreground">自动续命</div>
          <div className="font-mono font-semibold text-sm">{s.auto_continuations}</div>
          <div className="text-[10px] text-muted-foreground">执行面零 Planner 占坑</div>
        </div>
        <div className="rounded border bg-muted/20 px-2 py-1.5">
          <div className="text-[10px] text-muted-foreground">里程碑重置</div>
          <div className="font-mono font-semibold text-sm text-violet-600 dark:text-violet-400">
            {s.milestone_bonuses}
          </div>
          <div className="text-[10px] text-muted-foreground">Milestone Bonus</div>
        </div>
        <div className="rounded border bg-muted/20 px-2 py-1.5">
          <div className="text-[10px] text-muted-foreground">触发熔断</div>
          <div className="font-mono font-semibold text-sm text-amber-600 dark:text-amber-400">{s.circuit_breaks}</div>
          <div className="text-[10px] text-muted-foreground">零进展/达上限交回</div>
        </div>
        <div className="rounded border bg-muted/20 px-2 py-1.5">
          <div className="text-[10px] text-muted-foreground">Flag 进度</div>
          <div className="font-mono font-semibold text-sm">
            {s.flags_solved}/{s.flags_total || s.total_challenges}
          </div>
          <div className="text-[10px] text-muted-foreground">热容器在线: {s.hot_containers}</div>
        </div>
      </div>

      <div className="divide-y border-t">
        {data.states.map((st) => {
          const pm = phaseMeta(st.phase);
          return (
            <div key={st.challenge_key} className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 text-[11px]">
              <div className="flex items-center gap-1.5">
                <span className="font-mono font-medium">{st.challenge_key}</span>
                <span className={`rounded border px-1 py-0 text-[10px] ${pm.cls}`}>{pm.label}</span>
                {st.hot_container ? (
                  <span className="rounded bg-emerald-500/15 px-1 text-[10px] text-emerald-700 dark:text-emerald-300">
                    热容器
                  </span>
                ) : null}
              </div>
              <div className="flex flex-wrap items-center gap-2 text-muted-foreground">
                <span>立足点 {st.footholds.filter((f) => f.active).length}</span>
                <span>隧道 {st.tunnels.filter((t) => t.active).length}</span>
                <span>凭据 {st.creds.length}</span>
                <span>内网主机 {st.hosts.length}</span>
                <span>续命 {st.metrics.auto_continuations}</span>
                <span>热复用 {st.metrics.hot_reuses}</span>
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}
