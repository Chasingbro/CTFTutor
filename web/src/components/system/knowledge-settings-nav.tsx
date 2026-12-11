"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";

import { BookOpen, Sparkles, Wrench } from "lucide-react";

import {
  KNOWLEDGE_SETTINGS_NAV,
  type KnowledgeSettingsSection,
  knowledgeSettingsActiveId,
} from "@/lib/knowledge-settings-nav";
import { cn } from "@/lib/utils";

const SECTION_ICONS: Record<KnowledgeSettingsSection, typeof BookOpen> = {
  nodes: BookOpen,
  skills: Sparkles,
  tools: Wrench,
};

// 三页共用同一条导航，仅切换路由；不承载任何数据、权限或编辑逻辑。
export function KnowledgeSettingsNav() {
  const pathname = usePathname();
  const activeId = knowledgeSettingsActiveId(pathname);

  return (
    <div className="flex shrink-0 overflow-x-auto" data-testid="knowledge-settings-nav">
      <nav
        aria-label="知识节点、Skills 与工具导航"
        className="inline-flex items-center gap-0.5 rounded-lg border bg-muted/20 p-0.5"
      >
        {KNOWLEDGE_SETTINGS_NAV.map((item) => {
          const Icon = SECTION_ICONS[item.id];
          const active = item.id === activeId;
          return (
            <Link
              key={item.id}
              prefetch={false}
              href={item.href}
              aria-current={active ? "page" : undefined}
              className={cn(
                "inline-flex shrink-0 items-center gap-1.5 rounded-md px-2.5 py-1 text-xs transition-colors",
                active
                  ? "bg-background font-medium text-foreground shadow-xs ring-1 ring-border"
                  : "text-muted-foreground hover:bg-muted/60 hover:text-foreground",
              )}
            >
              <Icon className="size-3.5" aria-hidden="true" />
              {item.label}
            </Link>
          );
        })}
      </nav>
    </div>
  );
}
