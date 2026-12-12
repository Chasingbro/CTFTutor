"use client";

import type { ReactNode } from "react";

import {
  Activity,
  Bell,
  Bot,
  Cpu,
  FileText,
  Gauge,
  Network,
  ShieldAlert,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Wrench,
  Workflow,
} from "lucide-react";
import Link from "next/link";
import { usePathname } from "next/navigation";

import { useCurrentUser } from "@/hooks/use-current-user";
import { cn } from "@/lib/utils";

type SettingsNavItem = {
  id: string;
  label: string;
  href: string;
  icon: React.ElementType;
  ownerOnly?: boolean;
};

const SETTINGS_HUB_ITEMS: SettingsNavItem[] = [
  { id: "settings", label: "系统配置", href: "/system/settings", icon: SlidersHorizontal },
  { id: "llm", label: "LLM 配置", href: "/system/llm", icon: Cpu },
  { id: "model-policy", label: "Agent 模型策略", href: "/system/model-policy", icon: Cpu },
  { id: "agent-hub", label: "智能体", href: "/ctf/agent-hub", icon: Bot },
  { id: "evaluations", label: "评测中心", href: "/ctf/evaluations", icon: Gauge },
  { id: "agents", label: "Agent 编排", href: "/system/agents", icon: Workflow },
  { id: "mcp", label: "MCP 服务", href: "/system/mcp", icon: Network },
  { id: "skills", label: "技能 (Skill)", href: "/system/skills", icon: Sparkles },
  { id: "tools", label: "工具链", href: "/system/tools", icon: Wrench },
  { id: "notify", label: "通知推送", href: "/system/notify", icon: Bell },
  { id: "intercept", label: "拦截规则", href: "/system/intercept", icon: ShieldAlert },
  { id: "approvals", label: "审批记录", href: "/system/intercept/approvals", icon: ShieldCheck },
  { id: "logs", label: "运行日志", href: "/system/logs", icon: FileText },
  { id: "self-check", label: "服务自检", href: "/system/self-check", icon: Activity, ownerOnly: true },
];

export function isSettingsHubPath(normalizedPathname: string): boolean {
  if (normalizedPathname === "/ctf/platform") {
    return false;
  }
  return (
    normalizedPathname.startsWith("/system/") ||
    normalizedPathname === "/ctf/agent-hub" ||
    normalizedPathname === "/ctf/evaluations"
  );
}

export function SettingsHubShell({ children }: { children: ReactNode }) {
  const pathname = usePathname();
  const normalized = pathname.replace(/\/+$/, "");
  const currentUser = useCurrentUser();
  const isOwner = currentUser.role === "owner";

  const items = SETTINGS_HUB_ITEMS.filter((item) => !item.ownerOnly || isOwner);

  const isActive = (href: string) => {
    if (href === "/system/intercept") {
      return normalized === "/system/intercept";
    }
    return normalized === href || normalized.startsWith(`${href}/`);
  };

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden lg:flex-row">
      {/* 移动端/中等屏：顶部紧凑横向切换条 */}
      <nav
        aria-label="全部设置导航"
        className="flex shrink-0 items-center gap-1 overflow-x-auto border-b bg-muted/20 px-3 py-2 lg:hidden"
      >
        {items.map((item) => {
          const Icon = item.icon;
          const active = isActive(item.href);
          return (
            <Link
              key={item.id}
              prefetch={false}
              href={item.href}
              className={cn(
                "inline-flex shrink-0 items-center gap-1.5 rounded-md px-2.5 py-1 text-xs transition-colors",
                active
                  ? "bg-background font-medium text-foreground shadow-xs ring-1 ring-border"
                  : "text-muted-foreground hover:bg-muted/60 hover:text-foreground",
              )}
            >
              <Icon className="size-3.5" />
              {item.label}
            </Link>
          );
        })}
      </nav>

      {/* 桌面端：左侧极简二级设置目录 */}
      <aside
        aria-label="全部设置导航"
        className="hidden w-48 shrink-0 overflow-y-auto border-r bg-muted/15 p-2.5 lg:block"
      >
        <div className="space-y-0.5">
          {items.map((item) => {
            const Icon = item.icon;
            const active = isActive(item.href);
            return (
              <Link
                key={item.id}
                prefetch={false}
                href={item.href}
                className={cn(
                  "flex items-center gap-2 rounded-md px-2.5 py-1.5 text-xs transition-colors",
                  active
                    ? "bg-background font-medium text-foreground shadow-xs ring-1 ring-border/70"
                    : "text-muted-foreground hover:bg-muted/60 hover:text-foreground",
                )}
              >
                <Icon className="size-3.5 shrink-0" />
                <span className="truncate">{item.label}</span>
              </Link>
            );
          })}
        </div>
      </aside>

      <div className="min-h-0 min-w-0 flex-1 overflow-x-hidden overflow-y-auto p-4 has-data-[content-padding=false]:p-0 md:p-6 md:has-data-[content-padding=false]:p-0">
        {children}
      </div>
    </div>
  );
}
