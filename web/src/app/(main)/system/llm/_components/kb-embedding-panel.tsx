"use client";

// 知识库向量化配置与增量同步。后端 ownerOnly：状态查询 / 保存配置 / 一键同步。
// API Key 永不回传明文，只用 api_key_set 表示是否已配置；留空保存即保持不变。

import * as React from "react";

import { DatabaseZapIcon, Loader2Icon, RefreshCwIcon, SaveIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api } from "@/lib/api";
import type { KBEmbeddingStatus } from "@/lib/types";

function MetricCard({ label, value, hint }: { label: string; value: React.ReactNode; hint?: string }) {
  return (
    <Card className="gap-0 py-3">
      <CardContent className="grid gap-1 px-4">
        <span className="text-muted-foreground text-xs">{label}</span>
        <span className="font-semibold text-lg tabular-nums">{value}</span>
        {hint ? <span className="text-muted-foreground text-[11px]">{hint}</span> : null}
      </CardContent>
    </Card>
  );
}

export function KBEmbeddingPanel() {
  const [status, setStatus] = React.useState<KBEmbeddingStatus | null>(null);
  const [loading, setLoading] = React.useState(true);
  const [saving, setSaving] = React.useState(false);
  const [syncing, setSyncing] = React.useState(false);

  const [baseUrl, setBaseUrl] = React.useState("");
  const [model, setModel] = React.useState("");
  const [apiKey, setApiKey] = React.useState("");
  const [clearKey, setClearKey] = React.useState(false);

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const s = await api.kbEmbeddingStatus();
      setStatus(s);
      setBaseUrl(s.base_url ?? "");
      setModel(s.model ?? "");
    } catch (e) {
      toast.error(`读取向量化状态失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function save() {
    if (saving) return;
    setSaving(true);
    try {
      const s = await api.updateKBEmbeddingConfig({
        base_url: baseUrl.trim(),
        model: model.trim(),
        api_key: apiKey.trim() || undefined,
        clear_api_key: clearKey,
      });
      setStatus(s);
      setApiKey("");
      setClearKey(false);
      toast.success("向量化配置已保存");
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  async function sync() {
    if (syncing) return;
    setSyncing(true);
    try {
      const r = await api.syncKBEmbeddings();
      if (r.error) {
        toast.error(`同步失败：${r.error}`, {
          description: `新增 ${r.newly_embedded} · 跳过 ${r.skipped} · 失败 ${r.failed}`,
        });
      } else {
        toast.success("向量同步完成", {
          description: `新增 ${r.newly_embedded} · 跳过 ${r.skipped} · 失败 ${r.failed} · 维度 ${r.dims} · 模型 ${r.model || "—"}`,
        });
      }
      await load();
    } catch (e) {
      toast.error(`同步出错：${(e as Error).message}`);
    } finally {
      setSyncing(false);
    }
  }

  const total = status?.total_nodes ?? 0;
  const embedded = status?.embedded ?? 0;
  const coverage = total > 0 ? Math.round((embedded / total) * 100) : 0;

  return (
    <div className="grid gap-4">
      <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-5">
        <MetricCard label="知识节点总数" value={total} />
        <MetricCard label="已向量化" value={embedded} hint={`覆盖率 ${coverage}%`} />
        <MetricCard label="内存索引条目" value={status?.index_size ?? 0} hint="进程内向量索引" />
        <MetricCard
          label="pg_trgm 模糊检索"
          value={
            <Badge
              variant="outline"
              className={
                status?.trigram
                  ? "border-emerald-500/50 text-emerald-600 dark:text-emerald-400"
                  : "text-muted-foreground"
              }
            >
              {status?.trigram ? "已启用" : "未启用"}
            </Badge>
          }
        />
        <MetricCard
          label="Embedding 混合检索"
          value={
            <Badge
              variant="outline"
              className={
                status?.enabled
                  ? "border-emerald-500/50 text-emerald-600 dark:text-emerald-400"
                  : "border-amber-500/50 text-amber-600 dark:text-amber-400"
              }
            >
              {status?.enabled ? "已启用" : "纯关键词降级"}
            </Badge>
          }
        />
      </div>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="flex items-center gap-2 text-sm">
            <DatabaseZapIcon className="size-4 text-primary" /> Embedding 配置
          </CardTitle>
          <CardDescription className="text-xs">
            配置兼容 OpenAI Embeddings 的接口（云端或本地 Ollama / vLLM），保存后即可增量同步知识节点向量。
          </CardDescription>
        </CardHeader>
        <CardContent className="grid gap-4">
          {loading ? (
            <div className="flex items-center gap-2 text-muted-foreground text-sm">
              <Loader2Icon className="size-4 animate-spin" /> 读取状态…
            </div>
          ) : null}

          <div className="grid gap-4 sm:grid-cols-2">
            <div className="grid gap-2">
              <Label htmlFor="kb-emb-base-url">Base URL</Label>
              <Input
                id="kb-emb-base-url"
                className="font-mono"
                placeholder="https://api.openai.com/v1 或 http://127.0.0.1:11434/v1"
                value={baseUrl}
                onChange={(e) => setBaseUrl(e.target.value)}
              />
            </div>
            <div className="grid gap-2">
              <Label htmlFor="kb-emb-model">Embedding 模型</Label>
              <Input
                id="kb-emb-model"
                className="font-mono"
                placeholder="text-embedding-3-small / bge-m3"
                value={model}
                onChange={(e) => setModel(e.target.value)}
              />
            </div>
          </div>

          <div className="grid gap-2">
            <Label htmlFor="kb-emb-api-key">API Key</Label>
            <Input
              id="kb-emb-api-key"
              type="password"
              placeholder={status?.api_key_set ? "已配置密钥，留空保持不变" : "sk-…"}
              value={apiKey}
              onChange={(e) => setApiKey(e.target.value)}
              disabled={clearKey}
            />
            {status?.api_key_set ? (
              <label className="flex items-center gap-2 text-muted-foreground text-xs">
                <input
                  type="checkbox"
                  className="size-3.5 accent-foreground"
                  checked={clearKey}
                  onChange={(e) => setClearKey(e.target.checked)}
                />
                清空已配置的密钥
              </label>
            ) : null}
          </div>

          <div className="flex flex-wrap gap-2">
            <Button onClick={save} disabled={saving}>
              {saving ? <Loader2Icon className="animate-spin" /> : <SaveIcon />}
              保存配置
            </Button>
            <Button variant="outline" onClick={sync} disabled={syncing}>
              {syncing ? <Loader2Icon className="animate-spin" /> : <RefreshCwIcon />}
              一键增量同步向量
            </Button>
            <Button variant="ghost" onClick={() => void load()} disabled={loading || syncing}>
              刷新状态
            </Button>
          </div>
        </CardContent>
      </Card>
    </div>
  );
}
