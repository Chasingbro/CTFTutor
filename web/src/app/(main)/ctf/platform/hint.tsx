"use client";

import { Info } from "lucide-react";

import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";

export function Hint({ text, example }: { text: string; example?: string }) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <button
          type="button"
          aria-label={text}
          className="text-muted-foreground/70 hover:text-foreground inline-flex cursor-help"
        >
          <Info className="size-3" />
        </button>
      </TooltipTrigger>
      <TooltipContent className="flex-col items-start gap-0.5">
        <span>{text}</span>
        {example ? <span className="opacity-70">例：{example}</span> : null}
      </TooltipContent>
    </Tooltip>
  );
}
