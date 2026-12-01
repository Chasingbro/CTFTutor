"use client";

import * as React from "react";

import { useSearchParams } from "next/navigation";

import { ArrowUpRight } from "lucide-react";

import { DraftAssistant } from "@/components/ctf/draft-assistant";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import type { ChallengeDraft } from "@/lib/types";

// P2 改造：本页不再提供第二套新建聊天入口。填表对话由全局侧栏副驾承载
//（题目表单页点「让 AI 帮填」）；这里只保留旧草稿的历史只读查看，
// 与进入原草稿对应的题目表单继续编辑。
export default function ChallengeAssistantPage() {
  return (
    <React.Suspense fallback={null}>
      <ChallengeAssistantRoute />
    </React.Suspense>
  );
}

function ChallengeAssistantRoute() {
  const searchParams = useSearchParams();
  const [draftId, setDraftId] = React.useState(searchParams.get("draft") ?? "");
  const [draft, setDraft] = React.useState<ChallengeDraft | null>(null);
  const [, setAssistantBusy] = React.useState(false);
  const [error] = React.useState("");

  React.useEffect(() => {
    setDraftId(searchParams.get("draft") ?? "");
  }, [searchParams]);

  return (
    <div className="flex min-w-0 flex-col gap-6 p-4 sm:p-6">
      <div>
        <h1 className="font-semibold text-2xl tracking-tight">建题助手（历史）</h1>
        <p className="mt-1 text-muted-foreground text-sm">
          填表对话已迁移到全局侧栏：在题目表单页点「让 AI 帮填」。本页只用于查看旧草稿的历史对话，
          或进入对应的题目表单继续编辑。
        </p>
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
            <CardTitle>草稿</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            <Button asChild size="sm" type="button">
              <a href="/ctf/challenges/new">打开新建题目表单</a>
            </Button>
            {draftId ? (
              <div className="space-y-1 text-sm">
                <p className="text-muted-foreground">当前草稿</p>
                <p className="break-words font-medium">
                  {draft?.id === draftId ? draft.input.name || "未命名草稿" : "读取中…"}
                </p>
                {draft?.id === draftId ? (
                  <>
                    <p className="text-muted-foreground text-xs">草稿版本 {draft.revision}</p>
                    <Button asChild size="sm" variant="outline" type="button">
                      <a href={`/ctf/challenges/new?draft=${encodeURIComponent(draftId)}`}>
                        进入题目表单
                        <ArrowUpRight />
                      </a>
                    </Button>
                  </>
                ) : null}
              </div>
            ) : (
              <p className="text-muted-foreground text-sm">
                通过旧链接（?draft=…）访问草稿历史；新建填表请直接用题目表单页的侧栏助手。
              </p>
            )}
            <p className="text-muted-foreground text-xs">本页对话只读；新提案不会在这里产生。</p>
          </CardContent>
        </Card>
        {draftId ? (
          <DraftAssistant key={draftId} draftId={draftId} onDraftChange={setDraft} onBusyChange={setAssistantBusy} />
        ) : (
          <Card>
            <CardContent className="flex h-full min-h-64 flex-col items-center justify-center gap-4 p-8 text-center">
              <div className="space-y-1">
                <p className="font-medium text-sm">没有指定草稿</p>
                <p className="max-w-sm text-muted-foreground text-xs">
                  填表对话已迁移到全局侧栏副驾：打开新建题目表单，点「让 AI 帮填」即可开始。
                </p>
              </div>
              <Button asChild size="sm" type="button">
                <a href="/ctf/challenges/new">打开新建题目表单</a>
              </Button>
            </CardContent>
          </Card>
        )}
      </div>
    </div>
  );
}
