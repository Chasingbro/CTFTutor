"use client";

import * as React from "react";

import { useRouter, useSearchParams } from "next/navigation";

import { Loader2, Plus } from "lucide-react";

import { emptyChallengeDraftInput } from "@/components/ctf/challenge-create-state";
import { DraftAssistant } from "@/components/ctf/draft-assistant";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { ChallengeDraft } from "@/lib/types";

export default function ChallengeAssistantPage() {
  // useSearchParams 必须位于 Suspense 边界内才能静态导出。
  return (
    <React.Suspense fallback={null}>
      <ChallengeAssistantRoute />
    </React.Suspense>
  );
}

// 静态导出不支持动态路由，草稿 id 走 ?draft=；刷新与分享都靠这个参数续接。
function ChallengeAssistantRoute() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const [draftId, setDraftId] = React.useState(searchParams.get("draft") ?? "");
  const [draft, setDraft] = React.useState<ChallengeDraft | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState("");

  React.useEffect(() => {
    setDraftId(searchParams.get("draft") ?? "");
  }, [searchParams]);

  async function createDraft() {
    setBusy(true);
    setError("");
    try {
      const created = await api.createChallengeDraft({ ...emptyChallengeDraftInput(), source: "assistant" });
      setDraft(created);
      setDraftId(created.id);
      router.replace(`/ctf/assistant?draft=${encodeURIComponent(created.id)}`);
    } catch (err) {
      setError(err instanceof Error && err.message ? err.message : "新建草稿失败");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex flex-col gap-6 p-6">
      <div>
        <h1 className="font-semibold text-2xl">填题助手</h1>
        <p className="mt-1 text-muted-foreground text-sm">
          口述题目信息，助手整理成字段提案；确认后写回草稿，再进建题向导补全其余步骤。
        </p>
      </div>

      {error ? (
        <Alert variant="destructive">
          <AlertTitle>操作失败</AlertTitle>
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      ) : null}

      <div className="grid min-h-[560px] gap-4 lg:grid-cols-[280px_1fr]">
        <Card className="h-fit">
          <CardHeader>
            <CardTitle>草稿</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            <Button disabled={busy} onClick={createDraft} size="sm" type="button">
              {busy ? <Loader2 className="animate-spin" /> : <Plus />}
              新建草稿
            </Button>
            {draftId ? (
              <div className="space-y-1 text-sm">
                <p className="text-muted-foreground">当前草稿</p>
                <p className="break-all font-mono text-xs">{draftId}</p>
                {draft && draft.id === draftId ? (
                  <p className="text-muted-foreground">
                    版本 {draft.revision} · {draft.input.name || "未命名"}
                  </p>
                ) : null}
              </div>
            ) : (
              <p className="text-muted-foreground text-sm">还没有草稿，先新建一份再开始口述。</p>
            )}
            <p className="text-muted-foreground text-xs">地址栏带 ?draft=草稿 id 可直接续接已有草稿。</p>
          </CardContent>
        </Card>

        {draftId ? (
          <DraftAssistant draftId={draftId} onDraftChange={setDraft} />
        ) : (
          <Card>
            <CardContent className="flex h-full items-center justify-center text-muted-foreground text-sm">
              新建草稿后即可开始整理题目信息。
            </CardContent>
          </Card>
        )}
      </div>
    </div>
  );
}
