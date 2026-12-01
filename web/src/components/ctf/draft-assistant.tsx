"use client";

// 题目草稿助手入口（P2 改造后）：
// - 内嵌聊天输入与「使用这份题目表单」（PUT 持久化 + 跳页）已移除——
//   新的填表对话由全局侧栏副驾承载，提案经审核后只回填本地表单；
// - 本组件保留旧草稿的历史对话只读视图 + 「让 AI 帮填」按钮
//   （聚焦当前草稿表单实例并打开侧栏）+ 历史截图管理。

import * as React from "react";

import Link from "next/link";

import { ArrowUpRight, Trash2 } from "lucide-react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { api } from "@/lib/api";
import type { ChallengeDraft, ChallengeDraftImage, ChallengeDraftMessage } from "@/lib/types";

import { createImagePreview, type ImagePreviewState } from "./draft-image-preview";

type Busy = "" | "load" | "upload";

function errorText(err: unknown, fallback: string): string {
  return err instanceof Error && err.message ? err.message : fallback;
}

export interface DraftAssistantProps {
  draftId: string;
  onDraftChange?: (draft: ChallengeDraft) => void;
  onBusyChange?: (busy: boolean) => void;
}

export function DraftAssistant({ draftId, onDraftChange, onBusyChange }: DraftAssistantProps) {
  const [draft, setDraft] = React.useState<ChallengeDraft | null>(null);
  const [messages, setMessages] = React.useState<ChallengeDraftMessage[]>([]);
  const [images, setImages] = React.useState<ChallengeDraftImage[]>([]);
  const [busy, setBusy] = React.useState<Busy>("load");
  const [error, setError] = React.useState("");
  const [notice, setNotice] = React.useState("");
  const fileInput = React.useRef<HTMLInputElement>(null);
  const fileInputId = React.useId();
  const alive = React.useRef(true);
  const blocked = busy !== "";
  const [preview, setPreview] = React.useState<ImagePreviewState | null>(null);
  const imagePreview = React.useRef<ReturnType<typeof createImagePreview> | null>(null);

  React.useEffect(() => {
    const controller = createImagePreview(setPreview);
    imagePreview.current = controller;
    setPreview(null);
    return () => {
      controller.dispose();
      imagePreview.current = null;
    };
  }, []);

  React.useEffect(() => {
    onBusyChange?.(blocked);
  }, [blocked, onBusyChange]);

  React.useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  React.useEffect(() => {
    let active = true;
    imagePreview.current?.close();
    setBusy("load");
    void Promise.all([api.getChallengeDraft(draftId), api.draftMessages(draftId), api.draftImages(draftId)])
      .then(([next, items, imageItems]) => {
        if (!active) return;
        setDraft(next);
        setMessages(items);
        setImages(imageItems);
        onDraftChange?.(next);
      })
      .catch((err) => {
        if (active) setError(errorText(err, "读取草稿失败"));
      })
      .finally(() => {
        if (active) setBusy("");
      });
    return () => {
      active = false;
    };
  }, [draftId, onDraftChange]);

  async function uploadImages(files: FileList | File[] | null) {
    if (!draft || blocked || !files?.length) return;
    setBusy("upload");
    setError("");
    setNotice("");
    try {
      if (images.length + files.length > 4) throw new Error("每份草稿最多上传 4 张图片");
      for (const file of Array.from(files)) {
        if (!["image/png", "image/jpeg"].includes(file.type)) throw new Error("仅支持 PNG / JPEG 图片");
        if (file.size > 8 * (1 << 20)) throw new Error("单张图片不能超过 8MiB");
        await api.uploadDraftImage(draft.id, file);
      }
    } catch (err) {
      if (alive.current) setError(errorText(err, "上传图片失败"));
    } finally {
      // 部分图片可能已经入库，即使后续失败也必须取回 revision 和图片列表。
      const results = await Promise.allSettled([api.getChallengeDraft(draftId), api.draftImages(draftId)]);
      if (alive.current) {
        if (results[0].status === "fulfilled") {
          setDraft(results[0].value);
          onDraftChange?.(results[0].value);
        }
        if (results[1].status === "fulfilled") setImages(results[1].value);
        if (results.some((result) => result.status === "rejected")) {
          setNotice("图片状态同步失败，请刷新后继续，避免使用旧版本。");
        }
        setBusy("");
      }
    }
  }

  function previewImage(imageId: string, index: number) {
    void imagePreview.current?.open(`图片 ${index + 1}`, () => api.draftImageBlob(draftId, imageId));
  }

  const formUrl = `/ctf/challenges/new?draft=${encodeURIComponent(draftId)}`;

  return (
    <Card className="flex h-full min-w-0 flex-col">
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center justify-between gap-2">
          <span className="min-w-0 break-words">{draft?.input.name ? draft.input.name : "草稿助手"}</span>
          <span className="flex flex-wrap items-center gap-2">
            <Badge variant="outline">草稿版本 {draft?.revision ?? "-"}</Badge>
          </span>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex min-h-0 min-w-0 flex-1 flex-col gap-3">
        {error ? (
          <Alert variant="destructive">
            <AlertTitle>操作失败</AlertTitle>
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        ) : null}
        {notice ? (
          <Alert>
            <AlertDescription>{notice}</AlertDescription>
          </Alert>
        ) : null}

        <Alert>
          <AlertTitle>填表对话已迁移到全局侧栏</AlertTitle>
          <AlertDescription>
            在题目表单页点「让 AI 帮填」打开侧栏副驾：文字或截图描述题目，提案经逐字段审核后只回填本地表单，
            不会自动保存或跳页。下方保留本草稿的历史对话与截图。
          </AlertDescription>
        </Alert>

        <div className="flex flex-wrap items-center gap-2">
          <Button asChild size="sm">
            <Link href={formUrl}>
              进入题目表单
              <ArrowUpRight />
            </Link>
          </Button>
          <p className="text-muted-foreground text-xs">在表单页点「让 AI 帮填」即可继续用侧栏助手整理题目信息。</p>
        </div>

        <section
          className="min-h-48 min-w-0 flex-1 space-y-4 overflow-y-auto rounded-lg border p-3"
          aria-label="历史对话"
        >
          {busy === "load" ? <p className="text-muted-foreground text-sm">读取历史对话中…</p> : null}
          {busy !== "load" && messages.length === 0 ? (
            <p className="text-muted-foreground text-sm">这份草稿还没有历史对话。</p>
          ) : null}
          {busy !== "load" &&
            messages.map((message) => (
              <div key={message.id} className={`flex ${message.role === "user" ? "justify-end" : "justify-start"}`}>
                <div
                  className={`max-w-[95%] space-y-1 rounded-xl px-3 py-2 text-sm sm:max-w-[85%] ${message.role === "user" ? "bg-primary text-primary-foreground" : "bg-muted"}`}
                >
                  <p className="font-medium text-xs">{message.role === "user" ? "我" : "助手"}</p>
                  <p className="whitespace-pre-wrap break-words">{message.content || "[题目截图]"}</p>
                </div>
              </div>
            ))}
        </section>

        <div className="space-y-3 rounded-xl border p-3">
          <div className="flex flex-wrap items-center gap-2">
            <input
              ref={fileInput}
              id={fileInputId}
              aria-label="上传题目截图"
              className="hidden"
              type="file"
              accept="image/png,image/jpeg"
              multiple
              disabled={!draft || blocked || images.length >= 4}
              onChange={(e) => {
                void uploadImages(e.target.files);
                e.target.value = "";
              }}
            />
            <Button
              aria-controls={fileInputId}
              disabled={!draft || blocked || images.length >= 4}
              onClick={() => fileInput.current?.click()}
              size="sm"
              type="button"
              variant="outline"
            >
              上传截图 {images.length}/4
            </Button>
            <span className="text-muted-foreground text-xs">PNG / JPEG，每张 ≤8MiB</span>
          </div>
          {images.length ? (
            <ul className="flex flex-wrap gap-2" aria-label="题目截图">
              {images.map((img, index) => (
                <li key={img.id} className="flex items-center gap-1 rounded-md bg-muted p-1 text-xs">
                  <Button onClick={() => previewImage(img.id, index)} size="sm" variant="ghost" type="button">
                    图片 {index + 1} · {img.width}×{img.height}
                  </Button>
                  <Trash2 className="text-muted-foreground mr-1 size-3.5" aria-hidden="true" />
                </li>
              ))}
            </ul>
          ) : null}
        </div>
        <p role="status" className="min-h-4 text-muted-foreground text-xs">
          {busy === "load" ? "读取草稿中…" : busy === "upload" ? "正在同步图片…" : ""}
        </p>
      </CardContent>
      <Dialog
        open={preview !== null}
        onOpenChange={(open) => {
          if (!open) imagePreview.current?.close();
        }}
      >
        <DialogContent className="min-w-0 sm:max-w-4xl">
          <DialogHeader className="min-w-0 pr-8">
            <DialogTitle>题目截图预览 · {preview?.label}</DialogTitle>
            <DialogDescription>预览已上传的题目截图；按 Esc 或关闭按钮返回。</DialogDescription>
          </DialogHeader>
          {preview?.status === "loading" ? (
            <p role="status" className="text-muted-foreground flex items-center gap-2 text-sm">
              正在加载图片…
            </p>
          ) : null}
          {preview?.status === "error" ? (
            <Alert variant="destructive">
              <AlertTitle>图片预览失败</AlertTitle>
              <AlertDescription>{preview.error}</AlertDescription>
            </Alert>
          ) : null}
          {preview?.url ? (
            <img
              key={preview.url}
              src={preview.url}
              alt={`题目截图 · ${preview.label}`}
              className="mx-auto block h-auto max-h-[65dvh] w-auto max-w-full object-contain"
              onLoad={() => imagePreview.current?.loaded(preview.url)}
              onError={() => imagePreview.current?.failed(preview.url)}
            />
          ) : null}
        </DialogContent>
      </Dialog>
    </Card>
  );
}
