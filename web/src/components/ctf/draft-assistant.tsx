"use client";

import * as React from "react";

import Link from "next/link";

import { ArrowUpRight, Loader2 } from "lucide-react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type {
  ChallengeDraft,
  ChallengeDraftAssistantReply,
  ChallengeDraftImage,
  ChallengeDraftInput,
  ChallengeDraftMessage,
  ChallengeDraftPatchField,
} from "@/lib/types";

const PATCH_ORDER: ChallengeDraftPatchField[] = [
  "name",
  "description",
  "goal",
  "category",
  "difficulty",
  "connection_info",
];

const PATCH_LABELS: Record<ChallengeDraftPatchField, string> = {
  name: "题目名称",
  description: "题面描述",
  goal: "目标",
  category: "赛道",
  difficulty: "难度",
  connection_info: "连接信息",
};

type Busy = "" | "load" | "send" | "apply" | "upload";

const MAX_DRAFT_IMAGES = 4;

function errorText(err: unknown, fallback: string): string {
  return err instanceof Error && err.message ? err.message : fallback;
}

function formatBytes(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KB`;
  return `${n} B`;
}

export interface DraftAssistantProps {
  draftId: string;
  /** 应用提案成功后回调，方便调用方同步自己的草稿副本。 */
  onDraftChange?: (draft: ChallengeDraft) => void;
}

/**
 * DraftAssistant 是单份草稿的文字填题助手：只把用户口述整理成字段提案，
 * 点「应用到草稿」才带着当前 revision 走 PUT。提案不落库，助手回复只存
 * assistant_text，所以刷新后仍能看到对话但看不到旧提案。
 */
export function DraftAssistant({ draftId, onDraftChange }: DraftAssistantProps) {
  const [draft, setDraft] = React.useState<ChallengeDraft | null>(null);
  const [messages, setMessages] = React.useState<ChallengeDraftMessage[]>([]);
  const [images, setImages] = React.useState<ChallengeDraftImage[]>([]);
  const [reply, setReply] = React.useState<ChallengeDraftAssistantReply | null>(null);
  const [text, setText] = React.useState("");
  const [busy, setBusy] = React.useState<Busy>("");
  const [error, setError] = React.useState("");
  const [notice, setNotice] = React.useState("");
  const [visionNotice, setVisionNotice] = React.useState("");

  React.useEffect(() => {
    if (!draftId) return;
    let alive = true;
    setBusy("load");
    setError("");
    setNotice("");
    setVisionNotice("");
    setReply(null);
    void (async () => {
      try {
        const [nextDraft, items, imageItems] = await Promise.all([
          api.getChallengeDraft(draftId),
          api.draftMessages(draftId),
          api.draftImages(draftId),
        ]);
        if (!alive) return;
        setDraft(nextDraft);
        setMessages(items);
        setImages(imageItems);
      } catch (err) {
        if (alive) setError(errorText(err, "读取草稿失败"));
      } finally {
        if (alive) setBusy("");
      }
    })();
    return () => {
      alive = false;
    };
  }, [draftId]);

  const blocked = busy !== "";

  async function send() {
    const body = text.trim();
    if (!body || !draft || blocked) return;
    setBusy("send");
    setError("");
    setNotice("");
    setVisionNotice("");
    try {
      // 带上 revision：别处改过草稿时后端直接 409，避免把旧提案套到新内容上。
      // 草稿上的截图随本条消息一起送去识别，识别结果只作本轮证据。
      const next = await api.sendDraftMessage(draftId, {
        text: body,
        revision: draft.revision,
        imageIds: images.map((img) => img.id),
      });
      const [items, latest] = await Promise.all([api.draftMessages(draftId), api.getChallengeDraft(draftId)]);
      setMessages(items);
      setDraft(latest);
      setReply(next);
      setText("");
      if (next.vision_error) {
        setVisionNotice(next.assistant_text || "无法自动读取图片，请手动补充题目信息，图片已保留");
      }
    } catch (err) {
      setError(errorText(err, "发送失败"));
    } finally {
      setBusy("");
    }
  }

  async function uploadImages(files: FileList | null) {
    if (!draft || blocked || !files || files.length === 0) return;
    setBusy("upload");
    setError("");
    setNotice("");
    setVisionNotice("");
    let latestRevision = draft.revision;
    try {
      for (const file of Array.from(files)) {
        const uploaded = await api.uploadDraftImage(draft.id, file);
        latestRevision = uploaded.revision;
      }
      const next = { ...draft, revision: latestRevision };
      setDraft(next);
      setImages(await api.draftImages(draft.id));
      onDraftChange?.(next);
    } catch (err) {
      setError(errorText(err, "上传图片失败"));
    } finally {
      setBusy("");
    }
  }

  async function removeImage(imageId: string) {
    if (!draft || blocked) return;
    setBusy("upload");
    setError("");
    setNotice("");
    setVisionNotice("");
    try {
      const { revision } = await api.deleteDraftImage(draft.id, imageId);
      const next = { ...draft, revision };
      setDraft(next);
      setImages((prev) => prev.filter((img) => img.id !== imageId));
      onDraftChange?.(next);
    } catch (err) {
      setError(errorText(err, "删除图片失败"));
    } finally {
      setBusy("");
    }
  }

  async function previewImage(imageId: string) {
    if (!draft) return;
    try {
      const blob = await api.draftImageBlob(draft.id, imageId);
      const url = URL.createObjectURL(blob);
      window.open(url, "_blank", "noopener,noreferrer");
      // 新窗口自己持有该 URL，稍后再回收，避免用户还没加载完就被撤销。
      setTimeout(() => URL.revokeObjectURL(url), 60_000);
    } catch (err) {
      setError(errorText(err, "读取图片失败"));
    }
  }

  async function applyPatch() {
    if (!draft || !reply || blocked) return;
    const merged: ChallengeDraftInput = { ...draft.input, ...reply.proposed_patch };
    setBusy("apply");
    setError("");
    setNotice("");
    try {
      const updated = await api.updateChallengeDraft(draft.id, { revision: draft.revision, input: merged });
      setDraft(updated);
      setReply(null);
      setNotice(`已应用到草稿（版本 ${updated.revision}）`);
      onDraftChange?.(updated);
    } catch (err) {
      setError(errorText(err, "应用失败：草稿可能已在别处更新，请刷新后重试"));
    } finally {
      setBusy("");
    }
  }

  const patchKeys = reply ? PATCH_ORDER.filter((key) => (reply.proposed_patch[key] ?? "").trim() !== "") : [];
  const questions = reply?.questions ?? [];
  const rejected = reply?.rejected_fields ?? [];

  return (
    <Card className="flex h-full flex-col">
      <CardHeader>
        <CardTitle className="flex items-center justify-between gap-2">
          <span>填题助手</span>
          <Badge variant="outline">草稿版本 {draft?.revision ?? "-"}</Badge>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex min-h-0 flex-1 flex-col gap-3">
        {error ? (
          <Alert variant="destructive">
            <AlertTitle>操作失败</AlertTitle>
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        ) : null}
        {notice ? (
          <Alert>
            <AlertTitle>已完成</AlertTitle>
            <AlertDescription>{notice}</AlertDescription>
          </Alert>
        ) : null}
        {visionNotice ? (
          <Alert>
            <AlertTitle>图片未能自动识别</AlertTitle>
            <AlertDescription>{visionNotice}</AlertDescription>
          </Alert>
        ) : null}

        <div className="min-h-32 flex-1 space-y-3 overflow-y-auto rounded-lg border p-3">
          {busy === "load" ? (
            <p className="flex items-center gap-2 text-muted-foreground text-sm">
              <Loader2 className="size-4 animate-spin" /> 读取对话中
            </p>
          ) : messages.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              用一段话描述题目：题面、附件内容、目标、赛道和难度。助手只整理信息，不执行题目。
            </p>
          ) : (
            messages.map((m) => (
              <div key={m.id} className="text-sm">
                <span className="mr-2 font-medium text-muted-foreground">{m.role === "user" ? "我" : "助手"}</span>
                <span className="whitespace-pre-wrap">{m.content}</span>
              </div>
            ))
          )}
        </div>

        {questions.length > 0 ? (
          <div className="rounded-lg border p-3">
            <p className="mb-1 font-medium text-sm">还需要你补充</p>
            <ul className="list-disc space-y-1 pl-5 text-sm">
              {questions.map((q) => (
                <li key={q}>{q}</li>
              ))}
            </ul>
          </div>
        ) : null}

        {patchKeys.length > 0 ? (
          <div className="space-y-2 rounded-lg border p-3">
            <p className="font-medium text-sm">建议的字段（尚未写入草稿）</p>
            <dl className="space-y-1 text-sm">
              {patchKeys.map((key) => (
                <div key={key} className="flex gap-2">
                  <dt className="w-24 shrink-0 text-muted-foreground">{PATCH_LABELS[key]}</dt>
                  <dd className="whitespace-pre-wrap break-all">{reply?.proposed_patch[key]}</dd>
                </div>
              ))}
            </dl>
            <Button disabled={blocked} onClick={applyPatch} size="sm" type="button">
              {busy === "apply" ? <Loader2 className="animate-spin" /> : null}
              应用到草稿
            </Button>
          </div>
        ) : null}

        {rejected.length > 0 ? (
          <Alert variant="destructive">
            <AlertTitle>已过滤越界字段</AlertTitle>
            <AlertDescription>助手回复里的这些键不在白名单内，已丢弃：{rejected.join(", ")}</AlertDescription>
          </Alert>
        ) : null}

        <div className="space-y-2 rounded-lg border p-3">
          <p className="font-medium text-sm">
            题目截图（{images.length}/{MAX_DRAFT_IMAGES}）
          </p>
          <p className="text-muted-foreground text-xs">
            仅支持 PNG / JPEG，单张不超过 8MiB；发送消息时会随本轮一起识别。
          </p>
          {images.length > 0 ? (
            <ul className="space-y-1 text-sm">
              {images.map((img, index) => (
                <li className="flex flex-wrap items-center gap-2" key={img.id}>
                  <span className="text-muted-foreground">图片 {index + 1}</span>
                  <span>
                    {img.width}×{img.height}
                  </span>
                  <span className="text-muted-foreground">{formatBytes(img.size_bytes)}</span>
                  <Button onClick={() => void previewImage(img.id)} size="sm" type="button" variant="outline">
                    预览
                  </Button>
                  <Button
                    disabled={blocked}
                    onClick={() => void removeImage(img.id)}
                    size="sm"
                    type="button"
                    variant="ghost"
                  >
                    删除
                  </Button>
                </li>
              ))}
            </ul>
          ) : null}
          <input
            accept="image/png,image/jpeg"
            className="block w-full text-sm file:mr-2 file:rounded-md file:border file:px-2 file:py-1"
            disabled={!draft || blocked || images.length >= MAX_DRAFT_IMAGES}
            multiple
            onChange={(e) => {
              void uploadImages(e.target.files);
              e.target.value = "";
            }}
            type="file"
          />
        </div>

        <Textarea
          disabled={!draft || blocked}
          onChange={(e) => setText(e.target.value)}
          placeholder="例如：这是一道 PHP 反序列化题，附件给了源码，目标是拿到 flag"
          rows={3}
          value={text}
        />

        <div className="flex flex-wrap items-center gap-2">
          <Button disabled={!draft || blocked || text.trim() === ""} onClick={send} type="button">
            {busy === "send" ? <Loader2 className="animate-spin" /> : null}
            发送
          </Button>
          <Button asChild disabled={!draft} size="sm" variant="outline">
            <Link href={`/ctf/challenges/new?draft=${encodeURIComponent(draftId)}`}>
              打开题目表单
              <ArrowUpRight />
            </Link>
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}
