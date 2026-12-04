"use client";

import * as React from "react";

import { BellIcon, PlusIcon, SendIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api";
import type { NotificationChannel, NotificationMeta } from "@/lib/types";

import { CHANNEL_FIELDS, type ChannelForm, emptyForm, KIND_LABEL, parseKV } from "./_components/channel-fields";
import { ConfigField } from "./_components/channel-form";

// 本页只负责编排：加载渠道、维护表单状态、调用接口。知识库复习到期时，
// 后端会经由这里配置的启用渠道同步发送提醒；本页不涉及任何投递队列或历史。
export default function NotifyPage() {
  const [meta, setMeta] = React.useState<NotificationMeta | null>(null);
  const [channels, setChannels] = React.useState<NotificationChannel[]>([]);

  const [open, setOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<NotificationChannel | null>(null);
  const [form, setForm] = React.useState<ChannelForm>(emptyForm("dingtalk"));
  const [saving, setSaving] = React.useState(false);
  const [testing, setTesting] = React.useState(false);
  const [globalSaving, setGlobalSaving] = React.useState(false);

  const load = React.useCallback(() => {
    api
      .notifyMeta()
      .then(setMeta)
      .catch((e) => toast.error(`读取提醒配置失败：${(e as Error).message}`));
    // 渠道列表加载失败要报出来：静默失败会显示成「一个渠道都没有」，
    // 用户会以为配置丢了，比直接报错更让人慌。
    api
      .notifyChannels()
      .then(setChannels)
      .catch((e) => toast.error(`读取渠道列表失败：${(e as Error).message}`));
  }, []);
  React.useEffect(() => {
    load();
  }, [load]);

  function setF(patch: Partial<ChannelForm>) {
    setForm((f) => ({ ...f, ...patch }));
  }
  function setCfg(key: string, value: unknown) {
    setForm((f) => ({ ...f, config: { ...f.config, [key]: value } }));
  }

  function openAdd() {
    setEditing(null);
    setForm(emptyForm(meta?.kinds[0]?.kind ?? "dingtalk"));
    setOpen(true);
  }

  function openEdit(ch: NotificationChannel) {
    setEditing(ch);
    setForm({
      name: ch.name,
      kind: ch.kind,
      enabled: ch.enabled,
      // 后端回显的 config 里凭据是掩码值；原样放进表单，提交时原样送回，
      // 后端据此保留库中原值。
      config: { ...ch.config },
    });
    setOpen(true);
  }

  // buildConfig 把表单状态转成渠道 config。
  //
  // 掩码值（"__masked__..."）原样送回 → 后端解读为「这个字段没改，保留库中原值」；
  // 其余一律按用户输入提交，空串即「清空该字段」。
  function buildConfig(): Record<string, unknown> {
    const defs = CHANNEL_FIELDS[form.kind] ?? [];
    const out: Record<string, unknown> = {};
    for (const d of defs) {
      const raw = form.config[d.key];
      if (d.kind === "switch") {
        out[d.key] = raw === true;
        continue;
      }
      if (typeof raw === "string" && raw.startsWith("__masked__")) {
        out[d.key] = raw;
        continue;
      }
      if (d.kind === "number") {
        const n = Number(raw);
        out[d.key] = Number.isFinite(n) && n > 0 ? n : 0;
        continue;
      }
      if (d.kind === "kv") {
        out[d.key] = parseKV(String(raw ?? ""));
        continue;
      }
      if (d.kind === "list") {
        out[d.key] = String(raw ?? "")
          .split(/[\s,，]+/)
          .map((s) => s.trim())
          .filter(Boolean);
        continue;
      }
      out[d.key] = String(raw ?? "").trim();
    }
    return out;
  }

  async function saveForm() {
    if (!form.name.trim()) {
      toast.error("请填写渠道名称");
      return;
    }
    setSaving(true);
    try {
      const payload = {
        name: form.name.trim(),
        kind: form.kind,
        enabled: form.enabled,
        config: buildConfig(),
      };
      if (editing) {
        await api.notifyUpdateChannel(editing.id, payload);
        toast.success("已保存");
        setOpen(false);
      } else {
        await api.notifyCreateChannel(payload);
        toast.success("已添加渠道");
        setOpen(false);
      }
      load();
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  async function testChannel() {
    if (!editing) return;
    setTesting(true);
    try {
      const r = await api.notifyTestChannel(editing.id);
      toast.success(`已发出测试消息（${r.latency_ms} ms），请到群里确认`);
    } catch (e) {
      // 后端把渠道返回的原始错误如实回传，这是排查配置的唯一线索，原样展示。
      toast.error(`测试失败：${(e as Error).message}`, { duration: 12000 });
    } finally {
      setTesting(false);
    }
  }

  async function removeChannel(ch: NotificationChannel) {
    try {
      await api.notifyDeleteChannel(ch.id);
      toast.success(`已删除：${ch.name}`);
      setOpen(false);
      load();
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
    }
  }

  async function toggleEnabled(ch: NotificationChannel) {
    try {
      await api.notifyUpdateChannel(ch.id, { enabled: !ch.enabled });
      load();
    } catch (e) {
      toast.error(`操作失败：${(e as Error).message}`);
    }
  }

  async function toggleGlobal(on: boolean) {
    setGlobalSaving(true);
    try {
      await api.setSettings({ notify_enabled: on });
      setMeta((m) => (m ? { ...m, enabled: on } : m));
      toast.success(on ? "复习提醒已开启" : "复习提醒已暂停");
    } catch (e) {
      toast.error(`操作失败：${(e as Error).message}`);
    } finally {
      setGlobalSaving(false);
    }
  }

  const fields = CHANNEL_FIELDS[form.kind] ?? [];
  const secretKeys = new Set(meta?.kinds.find((k) => k.kind === form.kind)?.secret_keys ?? []);

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">复习提醒</h1>
          <p className="text-muted-foreground text-sm">
            知识库节点到期时，经启用的渠道推送复习提醒 · 支持钉钉 / 飞书 / 企业微信 / Webhook / Telegram / 邮件
          </p>
        </div>
        {meta && (
          // 用 div 而不是 label：Switch 自带 aria-label，外面再套一层 label
          // 既关联不到任何原生控件，又会让点击文字看起来应该能切换。
          <div className="flex shrink-0 items-center gap-2 text-sm">
            <span className="text-muted-foreground">总开关</span>
            <Switch
              checked={meta.enabled}
              disabled={globalSaving}
              onCheckedChange={toggleGlobal}
              aria-label="复习提醒总开关"
            />
          </div>
        )}
      </div>

      {meta && (
        <p className="text-muted-foreground text-sm">
          已启用 {meta.stats.channels_on} / {meta.stats.channels} 个渠道
        </p>
      )}

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
        <button
          type="button"
          onClick={openAdd}
          className="text-foreground/70 border-foreground/70 hover:bg-muted/60 hover:shadow-sm flex min-h-[130px] flex-col items-center justify-center gap-2 rounded-xl border border-dashed transition"
        >
          <PlusIcon className="size-6" />
          <span className="text-sm">添加渠道</span>
        </button>

        {channels.map((ch) => (
          <Card
            key={ch.id}
            onClick={() => openEdit(ch)}
            className="hover:border-primary/60 cursor-pointer gap-3 transition hover:shadow-sm"
          >
            <CardHeader>
              <div className="flex items-center gap-2">
                <BellIcon className="text-muted-foreground size-4 shrink-0" />
                <CardTitle className="truncate text-base">{ch.name}</CardTitle>
                {/* 卡片整体可点（进入编辑），所以这两个控件必须各自吞掉冒泡，
                    否则开关/删除会顺带触发编辑。把 stopPropagation 挂在控件自己
                    身上，而不是套一层 div：套 div 会造出一个「看起来可交互但没有
                    角色」的静态元素，既触发 a11y 告警，语义上也说不通。 */}
                <div className="ml-auto flex items-center gap-2">
                  <Switch
                    checked={ch.enabled}
                    onCheckedChange={() => toggleEnabled(ch)}
                    onClick={(e) => e.stopPropagation()}
                    aria-label="启用"
                  />
                  <Button
                    size="icon"
                    variant="outline"
                    aria-label="删除"
                    onClick={(e) => {
                      e.stopPropagation();
                      // void 显式丢弃 Promise：removeChannel 自己 catch 并 toast，
                      // 这里不需要 await（onClick 不是 async）。
                      void removeChannel(ch);
                    }}
                  >
                    <Trash2Icon className="text-destructive" />
                  </Button>
                </div>
              </div>
            </CardHeader>
            <CardContent className="grid gap-3">
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant="outline">{KIND_LABEL[ch.kind] ?? ch.kind}</Badge>
                {!ch.enabled && <Badge variant="outline">已停用</Badge>}
              </div>
            </CardContent>
          </Card>
        ))}
      </div>

      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent side="right" className="w-full data-[side=right]:sm:max-w-lg">
          <SheetHeader>
            <SheetTitle>{editing ? editing.name : "添加提醒渠道"}</SheetTitle>
            <SheetDescription>{KIND_LABEL[form.kind] ?? form.kind}</SheetDescription>
          </SheetHeader>

          <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4">
            <div className="grid gap-4 py-4">
              <div className="grid gap-2">
                <Label>渠道类型</Label>
                <Select
                  value={form.kind}
                  onValueChange={(v) => {
                    // 换类型等于换一套凭据字段，不能把旧配置合并进来。
                    setF({ kind: v, config: {} });
                  }}
                  disabled={!!editing}
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {(meta?.kinds ?? []).map((k) => (
                      <SelectItem key={k.kind} value={k.kind}>
                        {KIND_LABEL[k.kind] ?? k.kind}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                {editing && (
                  <p className="text-muted-foreground text-xs">
                    渠道类型不可修改——改了类型等于换一套凭据，请新建渠道。
                  </p>
                )}
              </div>

              <div className="grid gap-2">
                <Label htmlFor="n-name">渠道名称</Label>
                <Input
                  id="n-name"
                  placeholder="复习提醒群 / 我的邮箱"
                  value={form.name}
                  onChange={(e) => setF({ name: e.target.value })}
                />
              </div>

              {fields.length === 0 ? (
                <p className="text-muted-foreground text-sm">
                  该渠道的表单尚未定义（前端缺 CHANNEL_FIELDS 条目），请补全后再试。
                </p>
              ) : (
                fields.map((d) => (
                  <ConfigField
                    key={d.key}
                    def={d}
                    value={form.config[d.key]}
                    isSecret={secretKeys.has(d.key)}
                    onChange={(v) => setCfg(d.key, v)}
                  />
                ))
              )}

              <div className="flex items-center gap-2 text-sm">
                <Switch checked={form.enabled} onCheckedChange={(v) => setF({ enabled: v })} aria-label="启用" />
                启用该渠道
              </div>
            </div>

            <div className="flex gap-2 pt-2 pb-6">
              <Button onClick={saveForm} disabled={saving}>
                {editing ? "保存" : "添加"}
              </Button>
              {editing && (
                <Button variant="outline" onClick={testChannel} disabled={testing}>
                  <SendIcon /> 发送测试消息
                </Button>
              )}
            </div>
          </div>
        </SheetContent>
      </Sheet>
    </div>
  );
}
