"use client";

import * as React from "react";

import { Activity, BookOpen, ChevronRight, Cpu, History, Plug, Settings2, SlidersHorizontal } from "lucide-react";
import Link from "next/link";
import { usePathname } from "next/navigation";
import { useShallow } from "zustand/react/shallow";

import { BrandMark } from "@/components/brand-mark";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarHeader,
  SidebarResizeHandle,
  SidebarTrigger,
} from "@/components/ui/sidebar";
import { APP_CONFIG } from "@/config/app-config";
import { useCurrentUser } from "@/hooks/use-current-user";
import { cn } from "@/lib/utils";
import { usePreferencesStore } from "@/stores/preferences/preferences-provider";

import { NavUser } from "./nav-user";
import { ThemeSwitcher } from "./theme-switcher";
import { ThreadSidebar } from "./thread-sidebar";

const SETTINGS_PATHS = [
  "/ctf/platform",
  "/system/",
  "/ctf/agent-hub",
  "/ctf/evaluations",
  "/ctf/knowledge",
];

function isSettingsRoute(pathname: string) {
  const norm = pathname.replace(/\/+$/, "");
  return SETTINGS_PATHS.some((p) => norm === p.replace(/\/+$/, "") || norm.startsWith(p));
}

export function AppSidebar({ ...props }: React.ComponentProps<typeof Sidebar>) {
  const currentUser = useCurrentUser();
  const pathname = usePathname();
  const normalizedPath = pathname.replace(/\/+$/, "");
  const inSettings = isSettingsRoute(pathname);
  const [settingsOpen, setSettingsOpen] = React.useState(inSettings);

  React.useEffect(() => {
    if (inSettings) setSettingsOpen(true);
  }, [inSettings]);

  const { sidebarVariant, sidebarCollapsible, isSynced } = usePreferencesStore(
    useShallow((s) => ({
      sidebarVariant: s.sidebarVariant,
      sidebarCollapsible: s.sidebarCollapsible,
      isSynced: s.isSynced,
    })),
  );

  const variant = isSynced ? sidebarVariant : props.variant;

  const isPlatform = normalizedPath === "/ctf/platform";
  const isLLM = normalizedPath === "/system/llm";
  const isKnowledge = normalizedPath === "/ctf/knowledge";
  const isRuntimeRetros = normalizedPath === "/system/runtime-retros";
  const isSelfCheck = normalizedPath === "/system/self-check";
  const isAllSettings = inSettings && !isPlatform && !isLLM && !isKnowledge && !isRuntimeRetros && !isSelfCheck;
  const isOwner = currentUser.role === "owner";

  return (
    <Sidebar {...props} variant="sidebar" collapsible="offcanvas" className="border-r">
      {/* 极简 Codex 顶头：品牌 + 侧栏折叠按钮（box-border h-12 与右侧顶栏底线严格对齐） */}
      <SidebarHeader className="box-border h-12 shrink-0 flex-row items-center justify-between border-b px-3 py-0">
        <Link prefetch={false} href="/ctf/challenges" className="flex min-w-0 items-center gap-2">
          <BrandMark size={22} className="shrink-0" />
          <span className="truncate font-semibold text-sm tracking-tight">{APP_CONFIG.name}</span>
        </Link>
        <SidebarTrigger className="size-7 text-muted-foreground hover:text-foreground" />
      </SidebarHeader>

      {/* 核心主区：新建题目 + 实时题目线程列表（可归档） */}
      <SidebarContent className="overflow-hidden">
        <ThreadSidebar />
      </SidebarContent>

      {/* 底部：折叠系统设置入口（平台接入 / LLM 配置 / 全部设置） + 用户与主题 */}
      <SidebarFooter className="gap-1.5 border-t p-2">
        <div>
          <button
            type="button"
            onClick={() => setSettingsOpen((v) => !v)}
            className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-xs font-medium text-muted-foreground transition-colors hover:bg-sidebar-accent/60 hover:text-foreground"
          >
            <Settings2 className="size-3.5 shrink-0" />
            <span className="flex-1 text-left">系统设置</span>
            <ChevronRight className={cn("size-3.5 transition-transform", settingsOpen && "rotate-90")} />
          </button>

          {settingsOpen ? (
            <div className="mt-1 space-y-0.5 pl-2">
              <Link
                prefetch={false}
                href="/ctf/platform"
                className={cn(
                  "flex items-center gap-2 rounded-md px-2 py-1.5 text-xs transition-colors",
                  isPlatform
                    ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground"
                    : "text-sidebar-foreground/80 hover:bg-sidebar-accent/60 hover:text-sidebar-accent-foreground",
                )}
              >
                <Plug className="size-3.5 shrink-0" />
                <span>平台接入</span>
              </Link>
              <Link
                prefetch={false}
                href="/ctf/knowledge"
                className={cn(
                  "flex items-center gap-2 rounded-md px-2 py-1.5 text-xs transition-colors",
                  isKnowledge
                    ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground"
                    : "text-sidebar-foreground/80 hover:bg-sidebar-accent/60 hover:text-sidebar-accent-foreground",
                )}
              >
                <BookOpen className="size-3.5 shrink-0" />
                <span>知识库</span>
              </Link>
              <Link
                prefetch={false}
                href="/system/runtime-retros"
                className={cn(
                  "flex items-center gap-2 rounded-md px-2 py-1.5 text-xs transition-colors",
                  isRuntimeRetros
                    ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground"
                    : "text-sidebar-foreground/80 hover:bg-sidebar-accent/60 hover:text-sidebar-accent-foreground",
                )}
              >
                <History className="size-3.5 shrink-0" />
                <span>复盘中心</span>
              </Link>
              <Link
                prefetch={false}
                href="/system/llm"
                className={cn(
                  "flex items-center gap-2 rounded-md px-2 py-1.5 text-xs transition-colors",
                  isLLM
                    ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground"
                    : "text-sidebar-foreground/80 hover:bg-sidebar-accent/60 hover:text-sidebar-accent-foreground",
                )}
              >
                <Cpu className="size-3.5 shrink-0" />
                <span>LLM 配置</span>
              </Link>
              {isOwner ? (
                <Link
                  prefetch={false}
                  href="/system/self-check"
                  className={cn(
                    "flex items-center gap-2 rounded-md px-2 py-1.5 text-xs transition-colors",
                    isSelfCheck
                      ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground"
                      : "text-sidebar-foreground/80 hover:bg-sidebar-accent/60 hover:text-sidebar-accent-foreground",
                  )}
                >
                  <Activity className="size-3.5 shrink-0" />
                  <span>服务自检</span>
                </Link>
              ) : null}
              <Link
                prefetch={false}
                href="/system/settings"
                className={cn(
                  "flex items-center gap-2 rounded-md px-2 py-1.5 text-xs transition-colors",
                  isAllSettings
                    ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground"
                    : "text-sidebar-foreground/80 hover:bg-sidebar-accent/60 hover:text-sidebar-accent-foreground",
                )}
              >
                <SlidersHorizontal className="size-3.5 shrink-0" />
                <span>全部设置</span>
              </Link>
            </div>
          ) : null}
        </div>

        <div className="flex items-center gap-1 border-t pt-1.5">
          <div className="min-w-0 flex-1">
            <NavUser user={currentUser} />
          </div>
          <ThemeSwitcher />
        </div>
      </SidebarFooter>
      <SidebarResizeHandle />
    </Sidebar>
  );
}
