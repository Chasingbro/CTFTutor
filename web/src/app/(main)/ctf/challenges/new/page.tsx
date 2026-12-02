"use client";

import * as React from "react";

import { useRouter, useSearchParams } from "next/navigation";

import { ChallengeCreateWizard } from "@/components/ctf/challenge-create-wizard";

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

  // 建题与派发成功后都落到题目详情的执行页签；带 sessionId 时直达刚派发的会话流。
  const openExecution = (taskId: string, sessionId?: number) => {
    const sess = typeof sessionId === "number" && sessionId > 0 ? `&session=${sessionId}` : "";
    router.push(`/ctf/challenges/detail?id=${encodeURIComponent(taskId)}&tab=execution${sess}`);
  };

  return (
    <div className="flex flex-col gap-6 p-6">
      <div>
        <h1 className="font-semibold text-2xl tracking-tight">新建题目</h1>
        <p className="mt-1 text-muted-foreground text-sm">
          按步骤填写题目信息、配置执行智能体并预览对齐，保存后即可派发解题。
        </p>
      </div>
      <ChallengeCreateWizard
        draftId={draftId || undefined}
        initialRevision={1}
        onSaved={(taskId) => openExecution(taskId)}
        onDispatched={(taskId, sessionId) => openExecution(taskId, sessionId)}
        onClose={() => router.push("/ctf/challenges")}
      />
    </div>
  );
}
