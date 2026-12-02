import { Activity, Bot, Flag, Gauge, type LucideIcon, Network, Plug, Settings2, Sparkles } from "lucide-react";

export type NavBadge = "new" | "soon";

export interface NavSubItem {
  id: string;
  title: string;
  url: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
}

interface NavItemBase {
  id: string;
  title: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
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
      { id: "ctf-assistant", title: "建题助手", url: "/ctf/assistant", icon: Sparkles },
      { id: "ctf-agent-hub", title: "智能体", url: "/ctf/agent-hub", icon: Bot },
      { id: "ctf-knowledge", title: "知识库", url: "/ctf/knowledge", icon: Network },
      { id: "ctf-evaluations", title: "评测中心", url: "/ctf/evaluations", icon: Gauge },
      { id: "ctf-platform", title: "平台接入", url: "/ctf/platform", icon: Plug },
      { id: "system-self-check", title: "服务自检", url: "/system/self-check", icon: Activity },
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
          { id: "asset-intercept", title: "资产拦截", url: "/system/intercept/assets" },
          { id: "approvals", title: "审批记录", url: "/system/intercept/approvals" },
          { id: "logs", title: "运行日志", url: "/system/logs" },
          { id: "settings", title: "系统配置", url: "/system/settings" },
        ],
      },
    ],
  },
];
