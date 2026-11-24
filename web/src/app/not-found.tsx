"use client";

import Link from "next/link";

import { ArrowLeft } from "lucide-react";

import { Button } from "@/components/ui/button";

export default function NotFound() {
  return (
    <div className="flex h-dvh flex-col items-center justify-center gap-4 px-6 text-center">
      <span className="rounded-full border bg-muted/60 px-3 py-1 font-mono text-xs font-medium text-muted-foreground">
        404
      </span>
      <div className="space-y-1.5">
        <h1 className="font-semibold text-2xl tracking-tight">页面不存在</h1>
        <p className="max-w-md text-muted-foreground text-sm">你访问的页面可能已被移除、重命名或暂时不可用。</p>
      </div>
      <Link prefetch={false} replace href="/ctf/challenges">
        <Button variant="outline">
          <ArrowLeft className="size-4" /> 返回题库
        </Button>
      </Link>
    </div>
  );
}
