// 知识节点、Skills 与工具共用一条导航；三页仍是各自独立路由，不合并数据与权限。
export type KnowledgeSettingsSection = "nodes" | "skills" | "tools";

export type KnowledgeSettingsNavItem = {
  id: KnowledgeSettingsSection;
  label: string;
  href: string;
};

export const KNOWLEDGE_SETTINGS_NAV: readonly KnowledgeSettingsNavItem[] = [
  { id: "nodes", label: "知识节点", href: "/ctf/knowledge" },
  { id: "skills", label: "Skills", href: "/system/skills" },
  { id: "tools", label: "工具", href: "/system/tools" },
];

export function knowledgeSettingsActiveId(pathname: string): KnowledgeSettingsSection | null {
  const normalized = pathname.replace(/\/+$/, "") || "/";
  const hit = KNOWLEDGE_SETTINGS_NAV.find((item) => normalized === item.href || normalized.startsWith(`${item.href}/`));
  return hit ? hit.id : null;
}
