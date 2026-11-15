"use client";

import { ArrowLeft } from "lucide-react";

import { Button } from "@/components/ui/button";

// DrawerBackButton 供各子视图返回连接卡片网格；独立成文件避免与面板循环导入。
export function DrawerBackButton({ onBack, label }: { onBack: () => void; label: string }) {
  return (
    <Button variant="ghost" size="sm" className="-ml-2" onClick={onBack}>
      <ArrowLeft /> {label}
    </Button>
  );
}
