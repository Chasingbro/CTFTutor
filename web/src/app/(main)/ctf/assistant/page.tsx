"use client";

import * as React from "react";

import { useRouter, useSearchParams } from "next/navigation";

import { Loader2, Plus, Sparkles } from "lucide-react";

import { emptyChallengeDraftInput } from "@/components/ctf/challenge-create-state";
import { DraftAssistant } from "@/components/ctf/draft-assistant";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { ChallengeDraft } from "@/lib/types";

export default function ChallengeAssistantPage() {
  return (
    <React.Suspense fallback={null}>
      <ChallengeAssistantRoute />
    </React.Suspense>
  );
}

function ChallengeAssistantRoute() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const [draftId, setDraftId] = React.useState(searchParams.get("draft") ?? "");
  const [draft, setDraft] = React.useState<ChallengeDraft | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [assistantBusy, setAssistantBusy] = React.useState(false);
  const [error, setError] = React.useState("");
  const creating = React.useRef(false);

  React.useEffect(() => {
    setDraftId(searchParams.get("draft") ?? "");
  }, [searchParams]);

  async function createDraft() {
    if (busy || assistantBusy || creating.current) return;
    creating.current = true;
    setBusy(true);
    setError("");
    try {
      const created = await api.createChallengeDraft({ ...emptyChallengeDraftInput(), source: "assistant" });
      setDraft(created);
      setDraftId(created.id);
      router.replace(`/ctf/assistant?draft=${encodeURIComponent(created.id)}`);
    } catch (err) {
      setError(err instanceof Error && err.message ? err.message : "新建对话失败");
    } finally {
      creating.current = false;
      setBusy(false);
    }
  }

  return (
    <div className="flex min-w-0 flex-col gap-6 p-4 sm:p-6">
      <div>
        <h1 className="font-semibold text-2xl">建题助手</h1>
        <p className="mt-1 text-muted-foreground text-sm">描述题目或粘贴截图，确认助手整理的题目表单后继续编辑。</p>
      </div>
      {error ? (
        <Alert variant="destructive">
          <AlertTitle>操作失败</AlertTitle>
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      ) : null}
      <div className="grid min-h-[560px] min-w-0 gap-4 lg:grid-cols-[240px_minmax(0,1fr)]">
        <Card className="h-fit min-w-0">
          <CardHeader>
            <CardTitle>对话</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            <Button disabled={busy || assistantBusy} onClick={createDraft} size="sm" type="button">
              {busy ? <Loader2 className="animate-spin" /> : <Plus />}新对话
            </Button>
            {draftId ? (
              <div className="space-y-1 text-sm">
                <p className="text-muted-foreground">当前题目</p>
                <p className="break-words font-medium">
                  {draft?.id === draftId ? draft.input.name || "新对话" : "读取中…"}
                </p>
                {draft?.id === draftId ? (
                  <p className="text-muted-foreground text-xs">草稿版本 {draft.revision}</p>
                ) : null}
              </div>
            ) : (
              <p className="text-muted-foreground text-sm">新建对话，开始整理一道题目。</p>
            )}
            <p className="text-muted-foreground text-xs">每个对话对应一份题目草稿，可通过当前地址继续编辑。</p>
          </CardContent>
        </Card>
        {draftId ? (
          <DraftAssistant key={draftId} draftId={draftId} onDraftChange={setDraft} onBusyChange={setAssistantBusy} />
        ) : (
          <Card>
            <CardContent className="flex h-full min-h-48 flex-col items-center justify-center gap-2 p-6 text-muted-foreground text-sm">
              <Sparkles className="size-6 opacity-50" />
              <p>点击「新对话」，描述题目或粘贴截图。</p>
            </CardContent>
          </Card>
        )}
      </div>
    </div>
  );
}
