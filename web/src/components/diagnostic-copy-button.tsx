"use client";

import * as React from "react";

import { CopyIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { copyText } from "@/lib/utils";

export function DiagnosticCopyButton({
  build,
  label,
  className,
}: {
  build: () => string;
  label?: string;
  className?: string;
}) {
  const [busy, setBusy] = React.useState(false);

  async function copy() {
    if (busy) return;
    setBusy(true);
    try {
      const ok = await copyText(build());
      if (ok) toast.success("诊断信息已复制");
      else toast.error("复制失败，请检查浏览器剪贴板权限");
    } catch (error) {
      toast.error(`复制失败：${(error as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Button
      type="button"
      size="xs"
      variant="ghost"
      className={className}
      onClick={() => void copy()}
      disabled={busy}
      title={label ?? "复制诊断"}
      aria-label={label ?? "复制诊断"}
    >
      <CopyIcon />
      {label ? <span className="max-sm:hidden">{label}</span> : null}
    </Button>
  );
}
