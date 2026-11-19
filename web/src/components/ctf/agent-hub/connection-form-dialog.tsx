"use client";

import * as React from "react";

import { Loader2, Sparkles } from "lucide-react";
import { toast } from "sonner";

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

interface ConnectionFormDialogProps {
  open: boolean;
  editing: AgentConnection | null;
  onOpenChange: (open: boolean) => void;
  onSaved: () => void;
}

interface SuggestDraft {
  adapter_kind: string;
  base_url: string;
  model: string;
  auth_style?: string;
  template?: unknown;
  notes?: string;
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
  const [suggestText, setSuggestText] = React.useState("");
  const [suggesting, setSuggesting] = React.useState(false);
  const [suggestNotes, setSuggestNotes] = React.useState("");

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
    setSuggestText("");
    setSuggestNotes("");
    setTemplate("");
  }, [open, editing]);

  const cliMode = isCLIKind(kind);

  const runSuggest = async () => {
    if (!suggestText.trim()) {
      toast.error("先一句话描述你要接入的平台");
      return;
    }
    setSuggesting(true);
    try {
      const res = await http<{ draft: SuggestDraft }>("/agenthub/suggest", {
        method: "POST",
        body: JSON.stringify({ text: suggestText.trim() }),
      });
      setKind(res.draft.adapter_kind);
      setBaseURL(res.draft.base_url);
      setModel(res.draft.model);
      if (res.draft.template) setTemplate(JSON.stringify(res.draft.template, null, 2));
      setSuggestNotes(res.draft.notes ?? "");
      toast.success("已回填草稿，请确认后保存；凭据仍需手动填写");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "生成草稿失败");
    } finally {
      setSuggesting(false);
    }
  };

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
      onSaved();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "保存失败");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{editing ? "编辑连接" : "添加 Agent 平台连接"}</DialogTitle>
          <DialogDescription>凭据只在服务端加密存储；flag 正确性由本平台探针裁决。</DialogDescription>
        </DialogHeader>

        <div className="flex flex-col gap-3">
          {cliMode ? null : (
            <div className="rounded-lg border border-dashed p-3">
              <Label className="text-muted-foreground text-xs">一句话让 AI 帮我填（可选）</Label>
              <div className="mt-1 flex gap-2">
                <Input
                  placeholder="例如：接入 DeepSeek 的 chat API"
                  value={suggestText}
                  onChange={(e) => setSuggestText(e.target.value)}
                />
                <Button size="sm" variant="secondary" disabled={suggesting} onClick={runSuggest}>
                  {suggesting ? <Loader2 className="animate-spin" /> : <Sparkles />} 生成
                </Button>
              </div>
              {suggestNotes ? <div className="mt-1 text-muted-foreground text-xs">{suggestNotes}</div> : null}
            </div>
          )}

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
          <Button variant="outline" onClick={() => onOpenChange(false)}>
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
