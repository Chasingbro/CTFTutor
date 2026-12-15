import { BookOpen, Bot, Flag, Gauge, type LucideIcon, Plug, Settings2, Sparkles } from "lucide-react";

export type NavBadge = "new" | "soon";

export interface NavSubItem {
  id: string;
  title: string;
  url: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
  ownerOnly?: boolean;
}

interface NavItemBase {
  id: string;
  title: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
  ownerOnly?: boolean;
}

export interface NavMainLinkItem extends NavItemBase {
  url: string;
  subItems?: never;
}

export interface NavMainParentItem extends NavItemBase {
  subItems: NavSubItem[];
}

export type NavMainItem = NavMainLinkItem | NavMainParentItem;

export interface NavGroup {
  id: number;
  label?: string;
  items: NavMainItem[];
}

export const sidebarItems: NavGroup[] = [
  {
    id: 1,
    label: "CTF 教学",
    items: [
      { id: "ctf-questions", title: "题库与任务", url: "/ctf/challenges", icon: Flag },
      { id: "study-history", title: "题目档案", url: "/ctf/history", icon: BookOpen },
      { id: "ctf-assistant", title: "建题助手", url: "/ctf/assistant", icon: Sparkles },
      { id: "ctf-agent-hub", title: "智能体", url: "/ctf/agent-hub", icon: Bot },
      { id: "ctf-evaluations", title: "评测中心", url: "/ctf/evaluations", icon: Gauge },
      { id: "ctf-platform", title: "平台接入", url: "/ctf/platform", icon: Plug },
    ],
  },
  {
    id: 2,
    label: "系统与配置",
    items: [
      {
        id: "settings-root",
        title: "配置中心",
        icon: Settings2,
        subItems: [
          { id: "llm", title: "模型配置 (LLM)", url: "/system/llm" },
          { id: "agents", title: "Agent 编排", url: "/system/agents" },
          { id: "mcp", title: "MCP 服务", url: "/system/mcp" },
          { id: "skills", title: "技能 (Skill)", url: "/system/skills" },
          { id: "tools", title: "工具链", url: "/system/tools" },
          { id: "notify", title: "通知推送", url: "/system/notify" },
          { id: "intercept", title: "拦截规则", url: "/system/intercept" },
          { id: "approvals", title: "审批记录", url: "/system/intercept/approvals" },
          { id: "logs", title: "运行日志", url: "/system/logs" },
          { id: "self-check", title: "服务自检", url: "/system/self-check", ownerOnly: true },
          { id: "settings", title: "系统配置", url: "/system/settings" },
        ],
      },
    ],
  },
];

export function filterSidebarItems(groups: NavGroup[], isOwner: boolean): NavGroup[] {
  if (isOwner) return groups;
  const out: NavGroup[] = [];
  for (const group of groups) {
    const items: NavMainItem[] = [];
    for (const item of group.items) {
      if (item.ownerOnly) continue;
      if ("subItems" in item && item.subItems) {
        const subItems = item.subItems.filter((sub) => !sub.ownerOnly);
        if (subItems.length > 0) items.push({ ...item, subItems });
      } else {
        items.push(item);
      }
    }
    if (items.length > 0) out.push({ ...group, items });
  }
  return out;
}
