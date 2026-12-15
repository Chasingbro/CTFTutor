"use client";

import type { ReactNode } from "react";

import { ChevronLeft, ChevronRight, PanelRightClose, PanelRightOpen } from "lucide-react";
import { usePathname, useRouter } from "next/navigation";

import { useAssistant } from "@/components/assistant/assistant-provider";
import { Button } from "@/components/ui/button";
import { SidebarTrigger, useSidebar } from "@/components/ui/sidebar";

import { SettingsHubShell, isSettingsHubPath } from "./settings-hub-shell";

// 题目详情页与旧任务详情页采用全高 Codex 三栏布局，不叠加通用外层头部与 padding。
function isFullBleed(pathname: string) {
  const p = (() => {
    try {
      return decodeURIComponent(pathname);
    } catch {
      return pathname;
    }
  })();
  const normalized = p.replace(/\/+$/, "");
  return (
    normalized === "/ctf/challenges/detail" ||
    normalized.startsWith("/function/tasks/")
  );
}

const PAGE_TITLES: Record<string, string> = {
  "/ctf/challenges": "题库与任务",
  "/ctf/history": "题目档案",
  "/ctf/challenges/new": "新建题目",
  "/ctf/assistant": "建题助手",
  "/ctf/platform": "平台接入",
  "/ctf/knowledge": "知识库",
  "/system/runtime-retros": "全部设置 · 复盘中心",
  "/ctf/agent-hub": "全部设置 · 智能体",
  "/ctf/evaluations": "全部设置 · 评测中心",
  "/system/llm": "全部设置 · LLM 配置",
  "/system/model-policy": "全部设置 · Agent 模型策略",
  "/system/settings": "全部设置 · 系统配置",
  "/system/agents": "全部设置 · Agent 编排",
  "/system/mcp": "全部设置 · MCP 服务",
  "/system/skills": "全部设置 · 技能",
  "/system/tools": "全部设置 · 工具链",
  "/system/notify": "全部设置 · 通知推送",
  "/system/intercept": "全部设置 · 拦截规则",
  "/system/intercept/approvals": "全部设置 · 审批记录",
  "/system/logs": "全部设置 · 运行日志",
  "/system/self-check": "全部设置 · 服务自检",
};

export function MainContent({ children }: { children: ReactNode }) {
  const pathname = usePathname();
  const router = useRouter();
  const { open: sidebarOpen, isMobile } = useSidebar();
  const { open: assistantOpen, openAssistant, closeAssistant } = useAssistant();
  const normalized = pathname.replace(/\/+$/, "");

  if (isFullBleed(pathname)) {
    return <div className="flex h-dvh min-h-0 min-w-0 flex-1 flex-col overflow-hidden">{children}</div>;
  }

  const pageTitle = PAGE_TITLES[normalized] ?? "";
  const inSettingsHub = isSettingsHubPath(normalized);

  return (
    <div className="flex h-dvh max-h-dvh min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      {/* 极简去后台感顶栏：固定在视口顶部，不随下方内容滚动消失 */}
      <header className="z-30 box-border flex h-12 shrink-0 items-center justify-between gap-2 border-b bg-background/95 px-4 backdrop-blur-md">
        <div className="flex min-w-0 items-center gap-2">
          {!sidebarOpen || isMobile ? (
            <SidebarTrigger className="size-7 text-muted-foreground hover:text-foreground" />
          ) : null}
          <div className="flex shrink-0 items-center gap-0.5">
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="size-7 text-muted-foreground hover:text-foreground"
              onClick={() => router.back()}
              title="返回上一个面板"
              aria-label="返回上一个面板"
            >
              <ChevronLeft className="size-4" />
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="size-7 text-muted-foreground hover:text-foreground"
              onClick={() => router.forward()}
              title="前进到下一个面板"
              aria-label="前进到下一个面板"
            >
              <ChevronRight className="size-4" />
            </Button>
          </div>
          {pageTitle ? (
            <span className="truncate font-medium text-sm tracking-tight text-foreground/90">{pageTitle}</span>
          ) : null}
        </div>
        <div className="flex items-center gap-1.5">
          <Button
            type="button"
            variant={assistantOpen ? "secondary" : "ghost"}
            size="icon"
            className="size-7 text-muted-foreground hover:text-foreground"
            onClick={() => (assistantOpen ? closeAssistant() : openAssistant())}
            title={assistantOpen ? "收起右侧助手" : "打开右侧助手"}
            aria-label={assistantOpen ? "收起右侧助手" : "打开右侧助手"}
          >
            {assistantOpen ? <PanelRightClose className="size-4" /> : <PanelRightOpen className="size-4" />}
          </Button>
        </div>
      </header>

      {inSettingsHub ? (
        <SettingsHubShell>{children}</SettingsHubShell>
      ) : (
        <div className="min-h-0 min-w-0 flex-1 overflow-x-hidden overflow-y-auto p-4 has-data-[content-padding=false]:p-0 md:p-6 md:has-data-[content-padding=false]:p-0">
          {children}
        </div>
      )}
    </div>
  );
}
