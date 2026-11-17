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

  // 建题与派发成功后都落到题目详情的执行页签；handler 在这里集中，避免两处路由字符串漂移。
  const openExecution = (taskId: string) => {
    router.push(`/ctf/challenges/detail?id=${encodeURIComponent(taskId)}&tab=execution`);
  };

  return (
    <div className="flex flex-col gap-6 p-6">
      <div>
        <h1 className="font-semibold text-2xl">新建题目</h1>
        <p className="mt-1 text-muted-foreground text-sm">
          题目信息 → 选择智能体 → 对齐预览 → 保存与指派；保存成功后才能指派。
        </p>
      </div>
      <ChallengeCreateWizard
        draftId={draftId || undefined}
        initialRevision={1}
        onSaved={openExecution}
        onDispatched={(taskId) => openExecution(taskId)}
        onClose={() => router.push("/ctf/challenges")}
      />
    </div>
  );
}
