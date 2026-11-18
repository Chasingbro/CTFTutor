"use client";

import * as React from "react";

import Link from "next/link";
import { useRouter } from "next/navigation";

import { ArrowUpRight, Loader2, Paperclip } from "lucide-react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type {
  ChallengeDraft,
  ChallengeDraftAssistantReply,
  ChallengeDraftImage,
  ChallengeDraftInput,
  ChallengeDraftMessage,
  ChallengeDraftPatchField,
  LLMProfile,
} from "@/lib/types";

import { createImagePreview, type ImagePreviewState } from "./draft-image-preview";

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

export interface DraftAssistantProps {
  draftId: string;
  onDraftChange?: (draft: ChallengeDraft) => void;
  onBusyChange?: (busy: boolean) => void;
}

export function DraftAssistant({ draftId, onDraftChange, onBusyChange }: DraftAssistantProps) {
  const router = useRouter();
  const [draft, setDraft] = React.useState<ChallengeDraft | null>(null);
  const [messages, setMessages] = React.useState<ChallengeDraftMessage[]>([]);
  const [images, setImages] = React.useState<ChallengeDraftImage[]>([]);
  const [reply, setReply] = React.useState<ChallengeDraftAssistantReply | null>(null);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [profileId, setProfileId] = React.useState(0);
  const [profileError, setProfileError] = React.useState("");
  const [text, setText] = React.useState("");
  const [busy, setBusy] = React.useState<Busy>("load");
  const [error, setError] = React.useState("");
  const [notice, setNotice] = React.useState("");
  const [visionNotice, setVisionNotice] = React.useState("");
  const fileInput = React.useRef<HTMLInputElement>(null);
  const profileSelectId = React.useId();
  const fileInputId = React.useId();
  const alive = React.useRef(true);
  const operation = React.useRef(false);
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
    void api
      .llmProfiles()
      .then((items) => {
        if (active) setProfiles(items);
      })
      .catch((err) => {
        if (active) setProfileError(errorText(err, "模型列表读取失败，仍可跟随全局模型"));
      });
    return () => {
      active = false;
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

  async function refreshDraft() {
    const latest = await api.getChallengeDraft(draftId);
    if (!alive.current) return;
    setDraft(latest);
    onDraftChange?.(latest);
  }

  async function send() {
    const body = text.trim();
    if ((!body && images.length === 0) || !draft || blocked || operation.current) return;
    operation.current = true;
    setBusy("send");
    setError("");
    setNotice("");
    setVisionNotice("");
    setReply(null);
    const localId = -Date.now();
    const optimistic: ChallengeDraftMessage = {
      id: localId,
      draft_id: draftId,
      role: "user",
      content: body || "[题目截图]",
      created_at: new Date().toISOString(),
    };
    setMessages((prev) => [...prev, optimistic]);
    let response: ChallengeDraftAssistantReply | null = null;
    try {
      response = await api.sendDraftMessage(draftId, {
        text: body,
        revision: draft.revision,
        imageIds: images.map((img) => img.id),
        llm_profile_id: profileId,
      });
      if (!alive.current) return;
      setReply(response);
      setText("");
      if (response.vision_error)
        setVisionNotice(response.assistant_text || "无法自动读取图片，请手动补充题目信息，图片已保留");
    } catch (err) {
      if (alive.current) setError(errorText(err, "发送失败"));
    } finally {
      // 即使模型失败，服务端也可能已保存用户消息；读回后不让本地发言消失。
      const results = await Promise.allSettled([api.draftMessages(draftId), refreshDraft()]);
      if (alive.current) {
        const history = results[0];
        if (history.status === "fulfilled") {
          const items = history.value;
          const savedUser = items.some((item) => item.role === "user" && item.id > (messages.at(-1)?.id ?? 0));
          setMessages(savedUser ? items : [...items, optimistic]);
        } else if (response) {
          const assistantText = response.assistant_text;
          setMessages((prev) => [
            ...prev,
            { ...optimistic, id: localId - 1, role: "assistant", content: assistantText },
          ]);
        }
        if (results.some((result) => result.status === "rejected"))
          setNotice("对话或草稿同步失败，请刷新后确认最新内容。");
        setBusy("");
      }
      operation.current = false;
    }
  }

  async function uploadImages(files: FileList | File[] | null) {
    if (!draft || blocked || operation.current || !files?.length) return;
    operation.current = true;
    setBusy("upload");
    setError("");
    setNotice("");
    try {
      if (images.length + files.length > MAX_DRAFT_IMAGES) throw new Error("每份草稿最多上传 4 张图片");
      for (const file of Array.from(files)) {
        if (!["image/png", "image/jpeg"].includes(file.type)) throw new Error("仅支持 PNG / JPEG 图片");
        if (file.size > 8 * (1 << 20)) throw new Error("单张图片不能超过 8MiB");
        await api.uploadDraftImage(draft.id, file);
      }
    } catch (err) {
      if (alive.current) setError(errorText(err, "上传图片失败"));
    } finally {
      // 部分图片可能已经入库，即使后续失败也必须取回 revision 和图片列表。
      const results = await Promise.allSettled([refreshDraft(), api.draftImages(draftId)]);
      if (alive.current) {
        if (results[1].status === "fulfilled") setImages(results[1].value);
        if (results.some((result) => result.status === "rejected")) {
          setDraft(null);
          setNotice("图片状态同步失败，请刷新后继续，避免使用旧版本。");
        }
        setBusy("");
      }
      operation.current = false;
    }
  }

  async function removeImage(imageId: string) {
    if (!draft || blocked || operation.current) return;
    operation.current = true;
    setBusy("upload");
    setError("");
    try {
      const { revision } = await api.deleteDraftImage(draft.id, imageId);
      if (!alive.current) return;
      const next = { ...draft, revision };
      setDraft(next);
      setImages((prev) => prev.filter((img) => img.id !== imageId));
      onDraftChange?.(next);
    } catch (err) {
      if (alive.current) setError(errorText(err, "删除图片失败"));
    } finally {
      if (alive.current) setBusy("");
      operation.current = false;
    }
  }

  function previewImage(imageId: string, index: number) {
    void imagePreview.current?.open(`图片 ${index + 1}`, () => api.draftImageBlob(draftId, imageId));
  }

  async function applyPatch() {
    if (!draft || !reply || blocked || operation.current) return;
    const merged: ChallengeDraftInput = { ...draft.input, ...reply.proposed_patch };
    operation.current = true;
    setBusy("apply");
    setError("");
    try {
      const updated = await api.updateChallengeDraft(draft.id, { revision: draft.revision, input: merged });
      if (!alive.current) return;
      setDraft(updated);
      setReply(null);
      setNotice("题目表单已保存，可继续打开编辑。");
      onDraftChange?.(updated);
      router.push(`/ctf/challenges/new?draft=${encodeURIComponent(draftId)}`);
    } catch (err) {
      if (alive.current) setError(errorText(err, "应用失败：草稿可能已在别处更新，请刷新后重试"));
    } finally {
      if (alive.current) setBusy("");
      operation.current = false;
    }
  }

  const patchKeys = reply ? PATCH_ORDER.filter((key) => (reply.proposed_patch[key] ?? "").trim()) : [];
  const savedKeys = draft ? PATCH_ORDER.filter((key) => (draft.input[key] ?? "").trim()) : [];
  const fields = patchKeys.length ? patchKeys : savedKeys;
  const formUrl = `/ctf/challenges/new?draft=${encodeURIComponent(draftId)}`;
  const globalProfile = profiles.find((profile) => profile.is_default);
  const statusText: Record<Busy, string> = {
    "": "确认表单后再创建题目，助手不会自动派题。",
    load: "读取对话中…",
    send: "助手正在整理题目信息，请稍候…",
    upload: "正在同步图片…",
    apply: "正在保存题目表单…",
  };

  return (
    <Card className="flex h-full min-w-0 flex-col">
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center justify-between gap-2">
          <span className="min-w-0 break-words">{draft?.input.name ? draft.input.name : "新对话"}</span>
          <span className="flex flex-wrap items-center gap-2">
            {/* 草稿级动作放在非滚动标题栏：对话区会随内容把消息末尾的同名按钮挤出视口。 */}
            {!patchKeys.length && savedKeys.length ? (
              <Button asChild size="sm" variant="outline">
                <Link href={formUrl}>
                  打开已保存的题目表单
                  <ArrowUpRight />
                </Link>
              </Button>
            ) : null}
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
        {visionNotice ? (
          <Alert>
            <AlertTitle>图片未能自动识别</AlertTitle>
            <AlertDescription>{visionNotice}</AlertDescription>
          </Alert>
        ) : null}
        <section
          className="min-h-48 min-w-0 flex-1 space-y-4 overflow-y-auto rounded-lg border p-3"
          aria-label="填题对话"
        >
          {busy === "load" ? <p className="text-muted-foreground text-sm">读取对话中…</p> : null}
          {busy !== "load" && messages.length === 0 ? (
            <p className="text-muted-foreground text-sm">描述题面或粘贴截图，助手会整理成可编辑的题目表单。</p>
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
          {fields.length ? (
            <div className="max-w-full space-y-3 rounded-xl border bg-muted/40 p-4 sm:max-w-[85%]">
              <p className="font-medium text-sm">助手 · {patchKeys.length ? "题目表单提案" : "已保存的题目表单"}</p>
              <dl className="space-y-2 text-sm">
                {fields.map((key) => (
                  <div key={key} className="min-w-0">
                    <dt className="text-muted-foreground text-xs">{PATCH_LABELS[key]}</dt>
                    <dd className="line-clamp-3 whitespace-pre-wrap break-words">
                      {patchKeys.length ? reply?.proposed_patch[key] : draft?.input[key]}
                    </dd>
                  </div>
                ))}
              </dl>
              {patchKeys.length ? (
                <Button disabled={blocked || !draft} onClick={applyPatch} size="sm" type="button">
                  {busy === "apply" ? <Loader2 className="animate-spin" /> : null}使用这份题目表单
                  <ArrowUpRight />
                </Button>
              ) : null}
            </div>
          ) : null}
          {reply?.questions?.length ? (
            <div className="rounded-xl bg-muted p-3 text-sm">
              <p className="mb-1 font-medium">还需要你补充</p>
              <ul className="list-disc space-y-1 pl-5">
                {reply.questions.map((question) => (
                  <li key={question}>{question}</li>
                ))}
              </ul>
            </div>
          ) : null}
          {reply?.rejected_fields?.length ? (
            <p className="text-muted-foreground text-xs">已过滤不支持的字段：{reply.rejected_fields.join(", ")}</p>
          ) : null}
        </section>
        <div className="space-y-3 rounded-xl border p-3">
          {images.length ? (
            <ul className="flex flex-wrap gap-2" aria-label="本轮题目截图">
              {images.map((img, index) => (
                <li key={img.id} className="flex items-center gap-1 rounded-md bg-muted p-1 text-xs">
                  <Button onClick={() => previewImage(img.id, index)} size="sm" variant="ghost" type="button">
                    图片 {index + 1} · {img.width}×{img.height}
                  </Button>
                  <Button
                    aria-label={`删除图片 ${index + 1}`}
                    disabled={blocked}
                    onClick={() => void removeImage(img.id)}
                    size="sm"
                    variant="ghost"
                    type="button"
                  >
                    删除
                  </Button>
                </li>
              ))}
            </ul>
          ) : null}
          <Textarea
            aria-label="题目信息"
            className="min-w-0 resize-y"
            disabled={!draft || blocked}
            onChange={(e) => setText(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing && e.nativeEvent.keyCode !== 229) {
                e.preventDefault();
                void send();
              }
            }}
            onPaste={(e) => {
              const files = Array.from(e.clipboardData.files).filter((file) => file.type.startsWith("image/"));
              if (files.length === 0) return;
              e.preventDefault();
              void uploadImages(files);
            }}
            placeholder="描述题目，或 Ctrl+V 粘贴截图…"
            rows={3}
            value={text}
          />
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <input
              ref={fileInput}
              id={fileInputId}
              aria-label="上传题目截图"
              className="hidden"
              type="file"
              accept="image/png,image/jpeg"
              multiple
              disabled={!draft || blocked || images.length >= MAX_DRAFT_IMAGES}
              onChange={(e) => {
                void uploadImages(e.target.files);
                e.target.value = "";
              }}
            />
            <Button
              aria-controls={fileInputId}
              disabled={!draft || blocked || images.length >= MAX_DRAFT_IMAGES}
              onClick={() => fileInput.current?.click()}
              size="sm"
              type="button"
              variant="outline"
            >
              <Paperclip />
              图片 {images.length}/{MAX_DRAFT_IMAGES}
            </Button>
            <label htmlFor={profileSelectId} className="text-muted-foreground text-xs">
              本轮模型
            </label>
            <select
              id={profileSelectId}
              className="min-w-0 max-w-full rounded-md border bg-background p-2 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring sm:max-w-64"
              disabled={blocked}
              value={profileId}
              onChange={(e) => setProfileId(Number(e.target.value))}
            >
              <option value={0}>跟随全局{globalProfile ? ` · ${globalProfile.name}` : ""}</option>
              {profiles.map((profile) => (
                <option key={profile.id} value={profile.id}>
                  {profile.name} · {profile.model}
                </option>
              ))}
            </select>
            <Button
              className="ml-auto"
              disabled={!draft || blocked || (!text.trim() && images.length === 0)}
              onClick={send}
              type="button"
            >
              {busy === "send" ? <Loader2 className="animate-spin" /> : null}发送
            </Button>
          </div>
          <p className="text-muted-foreground text-xs">
            Enter 发送 · Shift+Enter 换行 · PNG / JPEG，每张 ≤8MiB，最多 4 张
          </p>
          {profileError ? <p className="text-destructive text-xs">{profileError}</p> : null}
        </div>
        <p role="status" className="min-h-4 text-muted-foreground text-xs">
          {statusText[busy]}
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
            <DialogDescription>预览已上传的题目截图；按 Esc 或关闭按钮返回对话。</DialogDescription>
          </DialogHeader>
          {preview?.status === "loading" ? (
            <p role="status" className="flex items-center gap-2 text-muted-foreground text-sm">
              <Loader2 className="size-4 animate-spin" aria-hidden="true" />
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
