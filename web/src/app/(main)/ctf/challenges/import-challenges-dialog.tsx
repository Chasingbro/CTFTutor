"use client";

import * as React from "react";

import { Loader2, Upload } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { api } from "@/lib/api";
import type { CtfImportPreview } from "@/lib/types";

/**
 * 两段式批量导入弹窗：粘贴 CTFd 导出 JSON 或原生 ChallengeCard JSON → 预览映射 →
 * 确认后才写库。CTFd 的 category 是自由文本，直接入库会污染赛道统计，所以预览不可跳过。
 */
export function ImportChallengesDialog({ onImported }: { onImported: () => void }) {
  const [open, setOpen] = React.useState(false);
  const [raw, setRaw] = React.useState("");
  const [previews, setPreviews] = React.useState<CtfImportPreview[]>([]);
  const [busy, setBusy] = React.useState<"" | "preview" | "commit">("");
  const [error, setError] = React.useState("");
  const [notice, setNotice] = React.useState("");

  const reset = () => {
    setRaw("");
    setPreviews([]);
    setError("");
    setNotice("");
  };

  const onPreview = async () => {
    setBusy("preview");
    setError("");
    setNotice("");
    try {
      const parsed = JSON.parse(raw);
      const res = await api.previewChallengeImport(parsed);
      setPreviews(res.previews);
      setNotice(`解析出 ${res.count} 道题，确认后才会写库`);
    } catch (e) {
      setError(errorText(e));
      setPreviews([]);
    } finally {
      setBusy("");
    }
  };

  const onCommit = async () => {
    if (previews.length === 0) return;
    setBusy("commit");
    setError("");
    try {
      const res = await api.commitChallengeImport(previews);
      reset();
      setOpen(false);
      onImported();
      toast.success(`已导入 ${res.count} 道题`);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy("");
    }
  };

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button variant="outline">
          <Upload className="size-4" /> 批量导入
        </Button>
      </DialogTrigger>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>批量导入题目</DialogTitle>
          <DialogDescription>
            支持 CTFd 导出 JSON 与原生 ChallengeCard JSON（含 checkpoint）。第一段只解析预览，第二段确认后才写库。
          </DialogDescription>
        </DialogHeader>

        <div className="flex flex-col gap-3">
          <textarea
            className="min-h-40 w-full rounded-md border border-input bg-background p-3 font-mono text-xs"
            placeholder='{"name":"web-ssrf-01","category":"Web","description":"..."}'
            value={raw}
            onChange={(e) => {
              setRaw(e.target.value);
              // 改动原文即作废上一次解析：否则「确认导入」会静默写入旧预览。
              setPreviews([]);
              setNotice("");
            }}
          />
          {previews.length === 0 && raw.trim() !== "" ? (
            <p className="text-muted-foreground text-xs">内容已修改，请重新「解析预览」后再导入。</p>
          ) : null}
          <div className="flex flex-wrap gap-2">
            <Button onClick={() => void onPreview()} disabled={busy !== "" || raw.trim() === ""}>
              {busy === "preview" ? <Loader2 className="size-4 animate-spin" /> : null} 解析预览
            </Button>
            <Button onClick={() => void onCommit()} disabled={busy !== "" || previews.length === 0}>
              {busy === "commit" ? <Loader2 className="size-4 animate-spin" /> : null} 确认导入
              {previews.length > 0 ? ` (${previews.length})` : ""}
            </Button>
          </div>

          {error ? (
            <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
              {error}
            </div>
          ) : null}
          {notice ? (
            <div className="rounded-md border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-sm">{notice}</div>
          ) : null}

          {previews.length > 0 ? (
            <div className="overflow-x-auto">
              <table className="w-full text-sm">
                <thead className="text-left text-muted-foreground">
                  <tr>
                    <th className="py-2 pr-4">名称</th>
                    <th className="py-2 pr-4">赛道</th>
                    <th className="py-2 pr-4">预算</th>
                    <th className="py-2 pr-4">checkpoint</th>
                    <th className="py-2 pr-4">来源</th>
                    <th className="py-2">提示</th>
                  </tr>
                </thead>
                <tbody>
                  {previews.map((p) => (
                    <tr key={`${p.source}:${p.name}`} className="border-t">
                      <td className="py-2 pr-4">{p.name || "（未命名）"}</td>
                      <td className="py-2 pr-4">
                        {p.category || <span className="text-amber-600 dark:text-amber-400">待确认</span>}
                        {p.category_raw ? <span className="text-muted-foreground"> ({p.category_raw})</span> : null}
                      </td>
                      <td className="py-2 pr-4">{p.hint_budget}</td>
                      <td className="py-2 pr-4">{p.checkpoints?.length ?? 0}</td>
                      <td className="py-2 pr-4">{p.source}</td>
                      <td className="py-2 text-xs">
                        {(p.warnings ?? []).map((w) => (
                          <div key={w} className="text-amber-600 dark:text-amber-400">
                            {w}
                          </div>
                        ))}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </div>

        <DialogFooter>
          <Button variant="outline" onClick={() => setOpen(false)}>
            关闭
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
