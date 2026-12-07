"use client";

// 全局填表副驾侧栏（P2：真实对接 /api/sidebar-assistant）。
// 桌面（≥lg）：主内容右侧固定列，可拖宽；窄屏：右侧 Sheet 抽屉。
// 关键约束：模态（Radix Dialog/Sheet）打开时侧栏必须保持可交互——
// Radix 的 hideOthers 会给 portal 外的容器强制 aria-hidden/inert，因此：
// 1. 桌面侧栏渲染进自己的 portal，z-[60] 高于 Radix 弹层（z-50）+ pointer-events-auto，
//    并带 data-assistant-sidebar="true" 标记；
// 2. 检测到模态打开时用 effect 持续剥掉侧栏容器上的 aria-hidden / inert，
//    MutationObserver 监听属性变化防止 hideOthers 重新写回；
// 3. 侧栏不注册 Escape/Tab 拦截，Escape 归当前打开的模态处理。
// 4. 关闭侧栏只收起 UI：进行中的 run 继续在服务端执行（取消是独立动作）。

import * as React from "react";

import {
  AlertTriangle,
  Ban,
  CheckCircle2,
  CircleSlash,
  Loader2,
  PanelRightCloseIcon,
  PanelRightOpenIcon,
  Plus,
  SendIcon,
  Square,
  Trash2,
  Undo2Icon,
  XIcon,
} from "lucide-react";
import { usePathname } from "next/navigation";
import { createPortal } from "react-dom";

import { Button } from "@/components/ui/button";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Textarea } from "@/components/ui/textarea";
import { useIsLg } from "@/hooks/use-lg";
import { api } from "@/lib/api";
import {
  clampLogText,
  formatToolDuration,
  LOGIN_WALL_GUIDANCE,
  loginWallHint,
  type ToolActivityCard,
  type ToolCallStatus,
} from "@/lib/sidebar-assistant";
import type { LLMProfile } from "@/lib/types";
import { cn } from "@/lib/utils";

import { useAssistant } from "./assistant-provider";
import { ProposalCard } from "./proposal-card";

const DEFAULT_WIDTH = 400;
const MIN_WIDTH = 320;
const MAX_WIDTH = 640;
const WIDTH_STORAGE_KEY = "assistant_sidebar_width";

const MODAL_OVERLAY_SELECTOR =
  "[data-slot='dialog-overlay'][data-state='open'], [data-slot='sheet-overlay'][data-state='open'], [data-slot='alert-dialog-overlay'][data-state='open']";

/** 模态共存检测：页面里存在打开的 Radix 弹层遮罩时返回 true。 */
function useModalOpen() {
  const [modalOpen, setModalOpen] = React.useState(false);
  React.useEffect(() => {
    const check = () => {
      setModalOpen(document.querySelector(MODAL_OVERLAY_SELECTOR) !== null);
    };
    const observer = new MutationObserver(check);
    observer.observe(document.body, {
      subtree: true,
      childList: true,
      attributes: true,
      attributeFilter: ["data-state"],
    });
    check();
    return () => observer.disconnect();
  }, []);
  return modalOpen;
}

/**
 * 模态打开时 Radix 的 hideOthers 会给 portal 外的元素强制写 aria-hidden/inert。
 * 侧栏必须保持可达：只要模态在开，就持续剥掉侧栏容器上的这两个属性；
 * MutationObserver 兜住 hideOthers 在 modalOpen 状态切换瞬间的重新写回。
 */
function useStripAriaHiddenWhileModalOpen(modalOpen: boolean, sidebarOpen: boolean) {
  React.useEffect(() => {
    if (!sidebarOpen) return;
    const container = document.querySelector<HTMLElement>("[data-assistant-sidebar='true']");
    if (!container) return;
    if (!modalOpen) return;
    const strip = () => {
      if (container.getAttribute("aria-hidden") !== null) container.removeAttribute("aria-hidden");
      if (container.getAttribute("inert") !== null) container.removeAttribute("inert");
      if (container.getAttribute("data-aria-hidden") !== null) container.removeAttribute("data-aria-hidden");
    };
    strip();
    const observer = new MutationObserver(strip);
    observer.observe(container, { attributes: true, attributeFilter: ["aria-hidden", "inert", "data-aria-hidden"] });
    return () => observer.disconnect();
  }, [modalOpen, sidebarOpen]);
}

function useSidebarWidth() {
  const [width, setWidth] = React.useState(DEFAULT_WIDTH);
  React.useEffect(() => {
    const raw = window.localStorage.getItem(WIDTH_STORAGE_KEY);
    const parsed = raw ? Number.parseInt(raw, 10) : Number.NaN;
    if (Number.isFinite(parsed) && parsed >= MIN_WIDTH && parsed <= MAX_WIDTH) setWidth(parsed);
  }, []);
  const persist = React.useCallback((next: number) => {
    setWidth(next);
    try {
      window.localStorage.setItem(WIDTH_STORAGE_KEY, String(next));
    } catch {
      // localStorage 不可用时仅保留内存宽度。
    }
  }, []);
  return [width, persist] as const;
}

function ShellEmptyState() {
  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-2 p-6 text-center">
      <p className="text-sm font-medium">没有已注册的表单</p>
      <p className="text-muted-foreground text-xs">打开题目编辑、平台连接等表单后，这里会出现对应的填表助手。</p>
    </div>
  );
}

function ConversationBar() {
  const { conversation, conversations, createConversation, switchConversation, deleteConversation } = useAssistant();
  const [creating, setCreating] = React.useState(false);
  const [showHistory, setShowHistory] = React.useState(false);

  return (
    <div className="flex items-center gap-1 border-b px-2 py-1.5">
      <Button
        variant="ghost"
        size="sm"
        disabled={creating}
        onClick={() => {
          setCreating(true);
          void createConversation().finally(() => setCreating(false));
        }}
        title="新建会话"
      >
        {creating ? <Loader2 className="animate-spin" /> : <Plus />}
        新建
      </Button>
      <Button variant="ghost" size="sm" onClick={() => setShowHistory((v) => !v)} aria-expanded={showHistory}>
        历史{conversations.length > 0 ? ` (${conversations.length})` : ""}
      </Button>
      {conversation?.title ? (
        <span className="text-muted-foreground ml-1 min-w-0 truncate text-xs">{conversation.title}</span>
      ) : null}
      {showHistory ? (
        <div className="absolute inset-x-0 top-full z-10 max-h-64 overflow-y-auto rounded-b border-b bg-background shadow-md">
          {conversations.length === 0 ? (
            <p className="text-muted-foreground p-3 text-xs">还没有历史会话。</p>
          ) : (
            conversations.map((c) => (
              <div
                key={c.id}
                className={cn(
                  "group flex items-center gap-1 px-2 py-1.5 text-xs hover:bg-muted",
                  c.id === conversation?.id && "bg-muted",
                )}
              >
                <button
                  type="button"
                  className="min-w-0 flex-1 truncate text-left"
                  onClick={() => {
                    setShowHistory(false);
                    void switchConversation(c.id);
                  }}
                >
                  {c.title || `会话 ${c.id}`}
                </button>
                <Button
                  variant="ghost"
                  size="sm"
                  className="opacity-0 transition group-hover:opacity-100"
                  aria-label={`删除会话 ${c.title || c.id}`}
                  onClick={() => void deleteConversation(c.id)}
                >
                  <Trash2 />
                </Button>
              </div>
            ))
          )}
        </div>
      ) : null}
    </div>
  );
}

const RUN_STATUS_TEXT: Record<string, string> = {
  queued: "已排队…",
  running: "助手正在工作…",
  failed: "运行失败",
  cancelled: "已停止",
};

const TOOL_STATUS_TEXT: Record<ToolCallStatus, string> = {
  running: "运行中",
  ok: "完成",
  failed: "失败",
  blocked: "已拦截",
};

function toolStatusIcon(card: ToolActivityCard, unfinished: boolean): React.ReactNode {
  if (card.status === "running") {
    if (unfinished) return <CircleSlash className="size-3.5 shrink-0 text-muted-foreground" />;
    return <Loader2 className="size-3.5 shrink-0 animate-spin" />;
  }
  if (card.status === "ok") {
    return <CheckCircle2 className="size-3.5 shrink-0 text-emerald-600 dark:text-emerald-400" />;
  }
  if (card.status === "blocked") {
    return <Ban className="size-3.5 shrink-0 text-amber-600 dark:text-amber-400" />;
  }
  return <AlertTriangle className="size-3.5 shrink-0 text-destructive" />;
}

/**
 * 工具活动卡：工具名 + 状态 + 脱敏摘要/耗时 + 错误与登录墙引导。
 * 摘要与错误经 clampLogText 限长；只渲染白名单字段（见 eventToolInfo），
 * 隐藏思维/原始 payload 在结构上进不了卡片。
 */
function ToolActivityCardView({ card, runActive }: { card: ToolActivityCard; runActive: boolean }) {
  const unfinished = card.status === "running" && !runActive;
  const statusIcon = toolStatusIcon(card, unfinished);
  // loginWall 标记是权威信号；未标记时按错误/摘要文本匹配兜底。
  const fallbackHint = card.error || card.summary ? loginWallHint(`${card.summary}\n${card.error}`) : null;
  const wallHint = card.loginWall ? LOGIN_WALL_GUIDANCE : fallbackHint;
  return (
    <div
      className="flex flex-col gap-1 rounded-md border bg-background p-2"
      data-slot="assistant-tool-card"
      data-status={unfinished ? "unfinished" : card.status}
    >
      <div className="flex min-w-0 items-center gap-1.5">
        {statusIcon}
        <span className="min-w-0 truncate font-medium">{card.tool}</span>
        <span
          className={cn(
            "shrink-0",
            card.status === "failed" && "text-destructive",
            card.status === "blocked" && "text-amber-600 dark:text-amber-400",
            unfinished && "text-muted-foreground",
          )}
        >
          {unfinished ? "未完成" : TOOL_STATUS_TEXT[card.status]}
        </span>
        {card.durationMs !== null && card.status !== "running" ? (
          <span className="text-muted-foreground ml-auto shrink-0 tabular-nums">
            {formatToolDuration(card.durationMs)}
          </span>
        ) : null}
      </div>
      {card.summary ? (
        <p className="text-muted-foreground whitespace-pre-wrap break-words">{clampLogText(card.summary)}</p>
      ) : null}
      {card.error ? (
        <p className="text-destructive whitespace-pre-wrap break-words">{clampLogText(card.error)}</p>
      ) : null}
      {wallHint ? <p className="text-amber-600 dark:text-amber-400">{wallHint}</p> : null}
    </div>
  );
}

function SidebarBody({
  onClose,
  inDrawer,
  title = "填表副驾",
  embedded = false,
}: {
  onClose: () => void;
  inDrawer: boolean;
  title?: string;
  embedded?: boolean;
}) {
  const {
    activeTarget,
    focusedInstanceId,
    focusTarget,
    messages,
    textActivity,
    errorActivity,
    toolActivities,
    runStatus,
    runError,
    cancelRequested,
    cancelling,
    reattachable,
    pendingProposals,
    images,
    uploading,
    lastUndo,
    undoLastApply,
    clearUserState,
    sendMessage,
    reattachRun,
    uploadImages,
    removeImage,
    cancelRun,
  } = useAssistant();
  const [draft, setDraft] = React.useState("");
  const [menuOpen, setMenuOpen] = React.useState(false);
  const [llmProfiles, setLlmProfiles] = React.useState<LLMProfile[]>([]);
  const [selectedProfileId, setSelectedProfileId] = React.useState<number>(0);
  const fileInput = React.useRef<HTMLInputElement>(null);
  const fileInputId = React.useId();
  const scrollRef = React.useRef<HTMLDivElement>(null);
  const busy = runStatus === "queued" || runStatus === "running";

  React.useEffect(() => {
    let alive = true;
    api
      .llmProfiles()
      .then((list) => {
        if (alive) setLlmProfiles(list);
      })
      .catch(() => {
        // 无权限或未配置 LLM 时保持默认模型选项
      });
    return () => {
      alive = false;
    };
  }, []);
  // 提案按 target 绑定：只展示当前激活目标的提案；跨页提案留在内存，
  // 用户切回目标页面、实例重新注册后自动出现（SFA-P2-05）。
  const targetProposals = pendingProposals.filter(
    (p) => activeTarget && p.target.instanceId === activeTarget.instanceId,
  );

  // 新消息/活动到达时滚到底部（仅在用户没有向上滚动时）。
  const lastMessageId = messages.at(-1)?.id;
  const activityCount = textActivity.length + errorActivity.length + toolActivities.length;
  React.useEffect(() => {
    // 两个依赖只作为「新消息/活动到达」信号触发滚动，值本身不参与逻辑。
    void lastMessageId;
    void activityCount;
    const el = scrollRef.current;
    if (!el) return;
    el.scrollTop = el.scrollHeight;
  }, [lastMessageId, activityCount]);

  function submit() {
    const text = draft.trim();
    if (!text || busy) return;
    setDraft("");
    void sendMessage(text, selectedProfileId);
  }

  return (
    <div className="flex h-full min-h-0 flex-col overflow-hidden bg-background" data-slot="assistant-sidebar-body">
      <div className="flex items-center gap-2 border-b px-3 py-2.5">
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <span className="truncate text-sm font-semibold">{title}</span>
          </div>
          <p className="text-muted-foreground truncate text-xs">
            {activeTarget ? `目标：${activeTarget.label}` : "当前没有聚焦的表单"}
          </p>
        </div>
        <Button variant="ghost" size="icon" onClick={onClose} aria-label={`关闭${title}`}>
          {inDrawer || embedded ? <XIcon /> : <PanelRightCloseIcon />}
        </Button>
      </div>

      <div className="relative">
        <ConversationBar />
      </div>

      <ScrollArea className="min-h-0 flex-1 overflow-hidden">
        <div className="flex flex-col gap-3 p-3" ref={scrollRef}>
          {!activeTarget && <ShellEmptyState />}

          {activeTarget && (
            <>
              {runError ? (
                <div className="flex flex-col gap-1 rounded-lg border border-destructive/40 bg-destructive/10 p-2 text-xs">
                  <p className="text-destructive break-words">{runError}</p>
                  {loginWallHint(runError) ? (
                    <p className="text-amber-600 break-words dark:text-amber-400">{loginWallHint(runError)}</p>
                  ) : null}
                </div>
              ) : null}

              {messages.length === 0 &&
              textActivity.length === 0 &&
              errorActivity.length === 0 &&
              toolActivities.length === 0 &&
              targetProposals.length === 0 ? (
                <div className="rounded-xl border border-dashed p-4 text-center">
                  <p className="text-sm font-medium">描述你想填的内容</p>
                  <p className="text-muted-foreground mt-1 text-xs">
                    文字或粘贴截图均可；提案生成后逐字段审核再回填，只写本地表单，不自动保存。
                  </p>
                </div>
              ) : null}

              <div className="flex flex-col gap-2">
                {messages.map((message) => (
                  <div
                    key={message.id}
                    className={cn(
                      "max-w-[85%] rounded-xl px-3 py-2 text-sm",
                      message.role === "user" ? "self-end bg-primary text-primary-foreground" : "self-start bg-muted",
                    )}
                  >
                    {message.text}
                    {message.role === "user" && message.pending ? (
                      <span className="ml-2 text-xs opacity-70">发送中…</span>
                    ) : null}
                  </div>
                ))}
              </div>

              {textActivity.length > 0 ? (
                <div className="flex flex-col gap-1 rounded-lg bg-muted/60 p-2 text-xs">
                  {textActivity.map((item) => (
                    <p key={`t${item.seq}`} className="whitespace-pre-wrap break-words">
                      {item.text}
                    </p>
                  ))}
                </div>
              ) : null}

              {toolActivities.length > 0 ? (
                <div className="flex flex-col gap-1.5 rounded-lg bg-muted/60 p-2 text-xs">
                  {toolActivities.map((card) => (
                    <ToolActivityCardView key={card.key} card={card} runActive={busy} />
                  ))}
                </div>
              ) : null}

              {errorActivity.length > 0 ? (
                <div className="flex flex-col gap-1 rounded-lg bg-muted/60 p-2 text-xs">
                  {errorActivity.map((item) => (
                    <p key={`e${item.seq}`} className="text-destructive whitespace-pre-wrap break-words">
                      {item.text}
                    </p>
                  ))}
                </div>
              ) : null}

              {reattachable ? (
                <Button variant="outline" size="sm" className="self-start" onClick={() => void reattachRun()}>
                  <Loader2 className="animate-spin" />
                  重新连接事件流
                </Button>
              ) : null}

              {busy ? (
                <div className="flex items-center gap-2 text-xs">
                  <Loader2 className="size-3.5 animate-spin" />
                  <span className="text-muted-foreground">
                    {cancelling || (cancelRequested && runStatus === "running")
                      ? "正在停止…"
                      : (RUN_STATUS_TEXT[runStatus] ?? runStatus)}
                  </span>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={cancelling || cancelRequested}
                    onClick={() => void cancelRun()}
                  >
                    <Square />
                    停止
                  </Button>
                </div>
              ) : null}

              {runStatus === "cancelled" ? (
                <p className="text-muted-foreground text-xs">
                  运行已停止：已停止运行的提案不可应用（残缺结果会被拒收）；可修改说明后重新发送。
                </p>
              ) : null}

              {runStatus === "failed" ? (
                <p className="text-muted-foreground text-xs">
                  运行失败：失败运行的提案不可应用；可修正说明后重新发送。
                </p>
              ) : null}

              {targetProposals.map((proposal) => (
                <ProposalCard key={proposal.id} proposal={proposal} />
              ))}

              {lastUndo && (
                <Button variant="outline" size="sm" className="self-start" onClick={undoLastApply}>
                  <Undo2Icon />
                  撤销上次应用（{lastUndo.fields.length} 个字段）
                </Button>
              )}

              {focusedInstanceId && focusedInstanceId !== activeTarget.instanceId && (
                <Button variant="ghost" size="sm" className="self-start" onClick={() => focusTarget(focusedInstanceId)}>
                  恢复聚焦目标
                </Button>
              )}
            </>
          )}
        </div>
      </ScrollArea>

      <div className="flex flex-col gap-2 border-t p-2">
        {images.length > 0 ? (
          <ul className="flex flex-wrap gap-1.5" aria-label="待发送图片">
            {images.map((img, index) => (
              <li key={img.id} className="flex items-center gap-1 rounded-md bg-muted px-1.5 py-0.5 text-xs">
                图片 {index + 1}
                <button
                  type="button"
                  aria-label={`删除图片 ${index + 1}`}
                  className="text-muted-foreground hover:text-destructive"
                  onClick={() => void removeImage(img.id)}
                >
                  <XIcon className="size-3.5" />
                </button>
              </li>
            ))}
          </ul>
        ) : null}
        <Textarea
          aria-label="给填表副驾的说明"
          className="min-h-16 min-w-0 resize-y text-sm"
          disabled={!activeTarget || busy}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
              e.preventDefault();
              submit();
            }
          }}
          onPaste={(e) => {
            const files = Array.from(e.clipboardData.files).filter((file) => file.type.startsWith("image/"));
            if (files.length === 0) return;
            e.preventDefault();
            void uploadImages(files);
          }}
          placeholder={activeTarget ? `告诉助手怎么填「${activeTarget.label}」…` : "先打开一个表单…"}
        />
        <div className="flex items-center gap-1.5">
          <input
            ref={fileInput}
            id={fileInputId}
            aria-label="上传图片"
            className="hidden"
            type="file"
            accept="image/png,image/jpeg"
            multiple
            disabled={!activeTarget || busy || uploading}
            onChange={(e) => {
              const files = Array.from(e.target.files ?? []);
              e.target.value = "";
              void uploadImages(files);
            }}
          />
          <Button
            variant="outline"
            size="sm"
            aria-controls={fileInputId}
            disabled={!activeTarget || busy || uploading}
            onClick={() => fileInput.current?.click()}
          >
            {uploading ? <Loader2 className="animate-spin" /> : null}
            粘贴/图片
          </Button>
          <Select
            value={String(selectedProfileId)}
            disabled={busy}
            onValueChange={(v) => setSelectedProfileId(Number(v) || 0)}
          >
            <SelectTrigger className="h-8 max-w-44 text-xs" aria-label="选择 LLM 模型">
              <SelectValue placeholder="默认模型" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="0">默认模型</SelectItem>
              {llmProfiles.map((p) => (
                <SelectItem key={p.id} value={String(p.id)}>
                  {p.name || p.model}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          {busy ? (
            <Button
              variant="outline"
              size="sm"
              className="ml-auto"
              disabled={cancelling || cancelRequested}
              onClick={() => void cancelRun()}
            >
              {cancelling || cancelRequested ? <Loader2 className="animate-spin" /> : <Square />}
              {cancelling || cancelRequested ? "正在停止…" : "停止"}
            </Button>
          ) : (
            <Button size="sm" className="ml-auto" disabled={!activeTarget || !draft.trim()} onClick={submit}>
              <SendIcon />
              发送
            </Button>
          )}
          <div className="relative">
            <Button variant="ghost" size="sm" aria-expanded={menuOpen} onClick={() => setMenuOpen((v) => !v)}>
              ⋯
            </Button>
            {menuOpen ? (
              <div className="absolute right-0 bottom-full z-10 mb-1 rounded-md border bg-background p-1 shadow-md">
                <Button
                  variant="ghost"
                  size="sm"
                  className="w-full justify-start"
                  onClick={() => {
                    setMenuOpen(false);
                    clearUserState();
                  }}
                >
                  清空本地状态
                </Button>
                <div className="text-muted-foreground px-2 py-1.5 text-left text-xs">
                  应用只回填本地表单，
                  <br />
                  不自动保存、提交或启动。
                </div>
              </div>
            ) : null}
          </div>
        </div>
        <p className="text-muted-foreground text-xs">
          Enter 发送 · Shift+Enter 换行 · PNG/JPEG ≤8MiB · 关闭侧栏不会取消进行中的任务
        </p>
      </div>
    </div>
  );
}

/** 可嵌入右侧 Side Panel 或页内对话框的助手主体。 */
export function AssistantPanelBody({
  onClose,
  title,
  embedded = false,
}: {
  onClose?: () => void;
  title?: string;
  embedded?: boolean;
}) {
  return <SidebarBody onClose={onClose ?? (() => {})} inDrawer={false} title={title} embedded={embedded} />;
}

export function AssistantSidebar() {
  const pathname = usePathname();
  const { open, openAssistant, closeAssistant } = useAssistant();
  const isDesktop = useIsLg();
  const modalOpen = useModalOpen();
  useStripAriaHiddenWhileModalOpen(modalOpen, open);
  const [width, setWidth] = useSidebarWidth();
  const [mounted, setMounted] = React.useState(false);
  const resizingRef = React.useRef(false);

  React.useEffect(() => setMounted(true), []);

  // 题目详情页已将「填表副驾」整合进页面自带的右侧 Side Panel；
  // 仅当有 Radix 模态框打开且副驾展开时，才在桌面端以 portal 浮出保证模态共存。
  const normalizedPath = (pathname ?? "").replace(/\/+$/, "");
  const inChallengeDetail = normalizedPath === "/ctf/challenges/detail";

  // 拖宽：从侧栏左缘向左拖；钳制在 MIN/MAX 内并持久化。
  function startResize(e: React.PointerEvent) {
    e.preventDefault();
    resizingRef.current = true;
    const startX = e.clientX;
    const startWidth = width;
    const onMove = (move: PointerEvent) => {
      const next = Math.min(MAX_WIDTH, Math.max(MIN_WIDTH, startWidth + (startX - move.clientX)));
      setWidth(next);
    };
    const onUp = () => {
      resizingRef.current = false;
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onUp);
    };
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
  }

  if (!mounted) return null;
  if (inChallengeDetail && !modalOpen) return null;

  // 窄屏：Sheet 抽屉（portal，z-50，天然在弹层体系内）。
  if (!isDesktop) {
    return (
      <Sheet open={open} onOpenChange={(o) => (o ? openAssistant() : closeAssistant())}>
        <SheetContent side="right" className="flex flex-col gap-0 p-0 sm:max-w-[min(26rem,92vw)]">
          <SheetHeader className="sr-only">
            <SheetTitle>填表副驾</SheetTitle>
            <SheetDescription>审核 AI 提案并回填当前表单；只写本地表单，不自动保存。</SheetDescription>
          </SheetHeader>
          <SidebarBody onClose={closeAssistant} inDrawer />
        </SheetContent>
      </Sheet>
    );
  }

  // 桌面：仅在展开时以右侧固定列呈现（收起态不再悬浮孤岛按钮，由顶栏/右侧面板统一触发）。
  if (!open) return null;

  return createPortal(
    <div
      data-slot="assistant-sidebar"
      data-assistant-sidebar="true"
      data-modal-open={modalOpen || undefined}
      className={cn(
        "pointer-events-auto fixed inset-y-0 right-0 z-[60] flex border-l bg-background transition-[opacity]",
        modalOpen && "opacity-90",
      )}
      style={{ width }}
    >
      <hr
        aria-orientation="vertical"
        aria-label="调整侧栏宽度"
        data-slot="assistant-sidebar-resize-handle"
        onPointerDown={startResize}
        className="hover:bg-primary/10 focus-visible:bg-primary/20 absolute inset-y-0 left-0 m-0 w-1.5 cursor-col-resize touch-none select-none border-none bg-transparent"
      />
      <div className="min-w-0 flex-1">
        <SidebarBody onClose={closeAssistant} inDrawer={false} />
      </div>
    </div>,
    document.body,
  );
}
