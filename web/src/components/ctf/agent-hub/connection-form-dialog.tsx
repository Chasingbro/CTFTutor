"use client";

import * as React from "react";

import { Loader2, Sparkles } from "lucide-react";
import { toast } from "sonner";

import {
  type ConnectionFormSnapshot,
  connectionFormTarget,
  createConnectionAdapter,
} from "@/components/assistant/adapters/connection-adapter";
import { useAssistant, useRegisterFormAdapter } from "@/components/assistant/assistant-provider";
import type { FormAdapter } from "@/components/assistant/form-contract";
import { Button } from "@/components/ui/button";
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
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";

import type { AgentConnection } from "./connection-card-grid";

const KIND_OPTIONS = [
  { value: "openai-chat", label: "OpenAI 兼容（chat/completions）" },
  { value: "anthropic", label: "Anthropic（v1/messages）" },
  { value: "http-template", label: "规则模板（自定义 HTTP）" },
  { value: "claude-cli", label: "本机 claude（CLI 智能体）" },
  { value: "pi-cli", label: "本机 pi（CLI 智能体，JSON 事件）" },
  { value: "custom-cli", label: "自定义命令（CLI 智能体）" },
];

function isCLIKind(kind: string): boolean {
  return kind === "claude-cli" || kind === "pi-cli" || kind === "custom-cli";
}

// SFA-P4-03：实例 ID 序列取模块级单调递增计数。组件内 useState 卸载重挂载后会
// 从 0 重新计数并复用旧 instanceId，让上一轮会话的晚到提案进入新一轮弹窗；
// 模块级计数在同一页面生命周期内绝不回退。
let nextConnectionOpenSeq = 0;

// SFA-P6-02：侧栏打开时弹窗保持非模态共存——指针/焦点「外部」事件落在
// [data-assistant-sidebar] 内时不关弹窗、不把焦点抢回内容区（Escape 关闭不变）。
function preventDismissFromSidebar(e: { detail?: { originalEvent?: Event | null }; preventDefault(): void }) {
  const target = e.detail?.originalEvent?.target as Element | null;
  if (target?.closest?.("[data-assistant-sidebar]")) e.preventDefault();
}

interface ConnectionFormDialogProps {
  open: boolean;
  editing: AgentConnection | null;
  onOpenChange: (open: boolean) => void;
  onSaved: () => void;
}

export function ConnectionFormDialog({ open, editing, onOpenChange, onSaved }: ConnectionFormDialogProps) {
  const [label, setLabel] = React.useState("");
  const [kind, setKind] = React.useState("openai-chat");
  const [baseURL, setBaseURL] = React.useState("");
  const [model, setModel] = React.useState("");
  const [token, setToken] = React.useState("");
  const [credentialRef, setCredentialRef] = React.useState("");
  const [isLocal, setIsLocal] = React.useState(false);
  const [template, setTemplate] = React.useState("");
  const [command, setCommand] = React.useState("");
  const [workdir, setWorkdir] = React.useState("");
  const [timeoutMs, setTimeoutMs] = React.useState("0");
  const [bypassPerms, setBypassPerms] = React.useState(true);
  const [busy, setBusy] = React.useState(false);

  // 打开时按编辑目标回填（凭据只写不读）。
  React.useEffect(() => {
    if (!open) return;
    setLabel(editing ? editing.label : "");
    if (editing) {
      setKind(editing.adapter_kind);
      setBaseURL(editing.base_url);
      setModel(editing.model);
      setCommand(editing.command);
      setWorkdir(editing.workdir);
      setTimeoutMs(String(editing.timeout_ms));
      setBypassPerms(editing.bypass_perms);
    } else {
      setKind("openai-chat");
      setBaseURL("");
      setModel("");
      setCommand("");
      setWorkdir("");
      setTimeoutMs("0");
      setBypassPerms(true);
    }
    setToken("");
    setCredentialRef("");
    setTemplate("");
  }, [open, editing]);

  const cliMode = isCLIKind(kind);

  // 每次打开都换新实例 ID（SFA-P4-03）：固定 ID 会让上一轮会话的晚到提案
  // 借同一 instanceId 进入新一轮弹窗；序列取自模块级递增计数器，卸载重挂载后
  // 也绝不从 0 重新开始复用。渲染期调整状态，使 instanceId 与 open 翻转在
  // 同一 commit 生效。
  const [openSeq, setOpenSeq] = React.useState(() => (open ? ++nextConnectionOpenSeq : 0));
  const [prevOpen, setPrevOpen] = React.useState(open);
  if (prevOpen !== open) {
    setPrevOpen(open);
    if (open) setOpenSeq(++nextConnectionOpenSeq);
  }
  const instanceId = `agenthub-conn-${editing ? editing.id : "new"}-${openSeq}`;

  // —— P4：平台连接 FormAdapter（弹窗打开时以更高 layer 注册；关闭/取消/保存
  // 显式 endInstance，注销路径再由 hook cleanup 兜底）。快照与回填只接触五个
  // 非秘密输入；token / credential_ref / command / workdir / bypass_perms
  // 不进上下文也不可回填。 ——
  const revisionRef = React.useRef(1);
  const revisionSigRef = React.useRef<string | null>(null);
  const revisionSig = [label, kind, baseURL, model, template].join("\u0000");
  if (revisionSigRef.current !== revisionSig) {
    revisionSigRef.current = revisionSig;
    revisionRef.current += 1;
  }
  const snapshotRef = React.useRef<ConnectionFormSnapshot>({
    label: "",
    adapterKind: "openai-chat",
    baseUrl: "",
    model: "",
    templateText: "",
    cliMode: false,
    editing: false,
    revision: 1,
  });
  snapshotRef.current = {
    label,
    adapterKind: kind,
    baseUrl: baseURL,
    model,
    templateText: template,
    cliMode,
    editing: Boolean(editing),
    revision: revisionRef.current,
  };

  const { focusTarget, openAssistant, endInstance, open: assistantOpen } = useAssistant();

  const handleOpenChange = React.useCallback(
    (next: boolean) => {
      if (!next) endInstance(instanceId);
      onOpenChange(next);
    },
    [endInstance, instanceId, onOpenChange],
  );

  const adapter = React.useMemo<FormAdapter | null>(() => {
    if (!open) return null;
    return createConnectionAdapter(
      connectionFormTarget({
        instanceId,
        recordId: editing ? String(editing.id) : undefined,
        label: editing ? `连接表单（编辑 ${editing.label}）` : "添加平台连接表单",
      }),
      () => snapshotRef.current,
      (next) => {
        setLabel(next.label);
        setKind(next.adapterKind);
        setBaseURL(next.baseUrl);
        setModel(next.model);
        setTemplate(next.templateText);
      },
    );
  }, [open, editing, instanceId]);

  useRegisterFormAdapter(adapter, 10);

  const openAssistantForThisForm = React.useCallback(() => {
    focusTarget(instanceId);
    openAssistant(instanceId);
  }, [focusTarget, openAssistant, instanceId]);

  const save = async () => {
    if (!label.trim()) {
      toast.error("label 不能为空");
      return;
    }
    if (!cliMode) {
      if (!editing && !baseURL.trim()) {
        toast.error("base_url 不能为空");
        return;
      }
      if (!token.trim() && !credentialRef.trim() && !editing) {
        toast.error("token 与 credential_ref 至少填一个");
        return;
      }
    }
    setBusy(true);
    try {
      const body: Record<string, unknown> = {
        label: label.trim(),
        adapter_kind: kind,
        is_local_endpoint: isLocal,
      };
      if (cliMode) {
        if (command.trim()) body.command = command.trim();
        if (workdir.trim()) body.workdir = workdir.trim();
        body.timeout_ms = Number(timeoutMs) || 0;
        body.bypass_perms = bypassPerms;
      } else {
        if (!editing || baseURL.trim()) body.base_url = baseURL.trim();
        if (model.trim()) body.model = model.trim();
        if (token.trim()) body.token = token.trim();
        if (credentialRef.trim()) body.credential_ref = credentialRef.trim();
        if (kind === "http-template" && template.trim()) body.template = JSON.parse(template);
      }
      if (editing) {
        await http(`/agenthub/connections/${editing.id}`, { method: "PUT", body: JSON.stringify(body) });
        toast.success("已保存");
      } else {
        await http("/agenthub/connections", { method: "POST", body: JSON.stringify(body) });
        toast.success("已创建，建议点「测试」探活");
      }
      // 保存成功即离开本实例：先终结再交还父层关闭，晚到提案不再入列。
      endInstance(instanceId);
      onSaved();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "保存失败");
    } finally {
      setBusy(false);
    }
  };

  return (
    // SFA-P6-02：侧栏打开时关闭 Radix 模态焦点陷阱（modal=false），否则
    // FocusScope 把键盘焦点锁在弹窗内，点侧栏输入框无法获得焦点、无法输入。
    <Dialog open={open} modal={!assistantOpen} onOpenChange={handleOpenChange}>
      <DialogContent
        className="max-h-[85vh] overflow-y-auto sm:max-w-lg"
        onPointerDownOutside={preventDismissFromSidebar}
        onFocusOutside={preventDismissFromSidebar}
        onInteractOutside={preventDismissFromSidebar}
      >
        <DialogHeader>
          <DialogTitle>{editing ? "编辑连接" : "添加 Agent 平台连接"}</DialogTitle>
          <DialogDescription>凭据只在服务端加密存储；flag 正确性由本平台探针裁决。</DialogDescription>
        </DialogHeader>

        <div className="flex flex-col gap-3">
          <div className="rounded-lg border border-dashed p-3">
            <div className="flex items-center justify-between gap-2">
              <p className="text-muted-foreground text-xs">
                让 AI 帮填名称、适配器、base_url、模型与模板，审核后逐字段回填；token 等凭据与 CLI
                命令永远不会出现在侧栏助手的上下文里。
              </p>
              <Button size="sm" variant="secondary" onClick={openAssistantForThisForm}>
                <Sparkles />让 AI 帮填
              </Button>
            </div>
          </div>

          <div className="grid gap-1.5">
            <Label>名称</Label>
            <Input value={label} onChange={(e) => setLabel(e.target.value)} placeholder="DeepSeek 主力" />
          </div>
          <div className="grid gap-1.5">
            <Label>适配器</Label>
            <Select value={kind} onValueChange={setKind}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {KIND_OPTIONS.map((o) => (
                  <SelectItem key={o.value} value={o.value}>
                    {o.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          {cliMode ? (
            <>
              <div className="grid gap-1.5">
                <Label>command（空格分词，argv 直构）</Label>
                <Input
                  className="font-mono text-xs"
                  value={command}
                  onChange={(e) => setCommand(e.target.value)}
                  placeholder="claude -p --output-format stream-json --verbose"
                />
                <div className="text-muted-foreground text-xs">
                  不支持引号参数；首段命令须在 PATH 中可执行。claude-cli 会自动追加 --mcp-config 指向本平台 MCP 端点。
                </div>
              </div>
              <div className="grid gap-1.5">
                <Label>工作目录（可选）</Label>
                <Input value={workdir} onChange={(e) => setWorkdir(e.target.value)} placeholder="D:\ctf-work" />
              </div>
              <div className="grid gap-2 sm:grid-cols-2">
                <div className="grid gap-1.5">
                  <Label>超时（毫秒，0=默认）</Label>
                  <Input
                    type="number"
                    value={timeoutMs}
                    onChange={(e) => setTimeoutMs(e.target.value)}
                    min={0}
                    max={86400000}
                  />
                </div>
                <label className="flex items-center gap-2 self-end pb-2 text-muted-foreground text-xs">
                  <input type="checkbox" checked={bypassPerms} onChange={(e) => setBypassPerms(e.target.checked)} />
                  跳过权限确认（headless 必需）
                </label>
              </div>
            </>
          ) : (
            <>
              <div className="grid gap-1.5">
                <Label>base_url</Label>
                <Input
                  value={baseURL}
                  onChange={(e) => setBaseURL(e.target.value)}
                  placeholder="https://api.deepseek.com"
                />
                <label className="flex items-center gap-2 text-muted-foreground text-xs">
                  <input type="checkbox" checked={isLocal} onChange={(e) => setIsLocal(e.target.checked)} />
                  本地/内网端点（http 明文或回环/私网地址必须勾选）
                </label>
              </div>
              <div className="grid gap-1.5">
                <Label>模型（openai-chat / anthropic 必填）</Label>
                <Input value={model} onChange={(e) => setModel(e.target.value)} placeholder="deepseek-chat" />
              </div>
              <div className="grid gap-1.5">
                <Label>凭据（只写不回显）</Label>
                <Input
                  type="password"
                  value={token}
                  onChange={(e) => setToken(e.target.value)}
                  placeholder={editing ? "留空保持不变" : "API key / token"}
                />
                <Input
                  value={credentialRef}
                  onChange={(e) => setCredentialRef(e.target.value)}
                  placeholder="或引用：env:NAME / file:/abs/path"
                />
              </div>
              {kind === "http-template" ? (
                <div className="grid gap-1.5">
                  <Label>请求模板（JSON）</Label>
                  <Textarea
                    rows={8}
                    className="font-mono text-xs"
                    value={template}
                    onChange={(e) => setTemplate(e.target.value)}
                    placeholder={`{"method":"POST","url":"{{base_url}}/run","body":"{\\"prompt\\": {{message_json}}}","reply_extract":"$.output.text"}`}
                  />
                </div>
              ) : null}
            </>
          )}
        </div>

        <DialogFooter>
          <Button variant="outline" onClick={() => handleOpenChange(false)}>
            取消
          </Button>
          <Button disabled={busy} onClick={save}>
            {busy ? <Loader2 className="animate-spin" /> : null} 保存
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
