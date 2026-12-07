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

  // 建题与派发成功后都落到题目详情的执行页签；带 sessionId 时直达刚派发的会话流。
  const openExecution = (taskId: string, sessionId?: number) => {
    const sess = typeof sessionId === "number" && sessionId > 0 ? `&session=${sessionId}` : "";
    router.push(`/ctf/challenges/detail?id=${encodeURIComponent(taskId)}&tab=execution${sess}`);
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
          按步骤填写题目信息、配置执行智能体并预览对齐，保存后即可派发解题。
        </p>
      </div>
      <ChallengeCreateWizard
        draftId={draftId || undefined}
        initialCategoryId={parsedCategoryId}
        initialRevision={1}
        onSaved={(taskId) => openExecution(taskId)}
        onDispatched={(taskId, sessionId) => openExecution(taskId, sessionId)}
        onClose={() => router.push("/ctf/challenges")}
      />
    </div>
  );
}
