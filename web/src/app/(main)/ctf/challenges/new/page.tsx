"use client";

import * as React from "react";

import { useRouter, useSearchParams } from "next/navigation";

import { Badge } from "@/components/ui/badge";
import { ChallengeCreateWizard } from "@/components/ctf/challenge-create-wizard";
import { api } from "@/lib/api";

export default function NewChallengePage() {
  // useSearchParams 必须位于 Suspense 边界内才能静态导出。
  return (
    <React.Suspense fallback={null}>
      <NewChallengeRoute />
    </React.Suspense>
  );
}

// 静态导出（output: export）不支持动态路由，草稿 id 走 ?draft=。
function NewChallengeRoute() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const draftId = searchParams.get("draft") ?? "";
  const categoryParam = searchParams.get("category") ?? "";
  const parsedCategoryId = /^\d+$/.test(categoryParam) ? Number(categoryParam) : undefined;
  const [categoryName, setCategoryName] = React.useState("");

  React.useEffect(() => {
    if (!parsedCategoryId) {
      setCategoryName("");
      return;
    }
    let alive = true;
    api
      .taskCategories()
      .then((cats) => {
        if (!alive) return;
        const hit = cats.find((c) => c.id === parsedCategoryId);
        setCategoryName(hit?.name ?? "");
      })
      .catch(() => {
        if (alive) setCategoryName("");
      });
    return () => {
      alive = false;
    };
  }, [parsedCategoryId]);

  // 建题与启动成功后精准落到新版原子子页签（overview / runs / race）。
  const openDetail = (taskId: string, sub: "overview" | "runs" | "race" = "overview", sessionId?: number) => {
    const sess = typeof sessionId === "number" && sessionId > 0 ? `&session=${sessionId}` : "";
    router.push(`/ctf/challenges/detail?id=${encodeURIComponent(taskId)}&sub=${sub}${sess}`);
  };

  return (
    <div className="flex flex-col gap-6 p-6">
      <div>
        <div className="flex flex-wrap items-center gap-2">
          <h1 className="font-semibold text-2xl tracking-tight">新建题目</h1>
          {parsedCategoryId ? (
            <Badge variant="secondary" className="text-xs font-normal">
              归属分组：{categoryName || `#${parsedCategoryId}`}
            </Badge>
          ) : null}
        </div>
        <p className="mt-1 text-muted-foreground text-sm">
          填写题目信息、选择解题通道（内置主 Agent / 多策略赛马 / 外接 CLI）并确认范围，保存后一键启动。
        </p>
      </div>
      <ChallengeCreateWizard
        draftId={draftId || undefined}
        initialCategoryId={parsedCategoryId}
        initialRevision={1}
        onSaved={(taskId) => openDetail(taskId, "overview")}
        onDispatched={(taskId, sessionId) => openDetail(taskId, "runs", sessionId)}
        onLaunched={(taskId, target) => openDetail(taskId, target.sub, target.sessionId)}
        onClose={() => router.push("/ctf/challenges")}
      />
    </div>
  );
}
