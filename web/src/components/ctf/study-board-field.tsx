"use client";

import * as React from "react";

import { Input } from "@/components/ui/input";
import { resolveBoard } from "@/lib/study-history.mjs";

export function StudyBoardField({
  value,
  names,
  onChange,
  required = false,
}: {
  value: string;
  names: string[];
  onChange: (name: string) => void;
  required?: boolean;
}) {
  const id = React.useId();
  const board = resolveBoard(value, names);
  return (
    <div className="min-w-0 space-y-1 text-xs">
      <label htmlFor={id}>评测题单{required ? "（必填）" : "（选填）"}</label>
      <Input
        id={id}
        value={value}
        required={required}
        maxLength={80}
        list={id + "-names"}
        aria-describedby={id + "-hint"}
        placeholder="选择已有或输入新名称，如 TSecBench v1"
        onChange={(e) => onChange(e.target.value)}
      />
      <datalist id={id + "-names"}>
        {names.map((name) => (
          <option key={name} value={name} />
        ))}
      </datalist>
      {names.length > 0 && (
        <div className="flex flex-wrap gap-1">
          {names.slice(0, 5).map((name) => (
            <button
              type="button"
              key={name}
              className="max-w-full break-all rounded border px-2 py-1 hover:bg-muted aria-pressed:bg-secondary"
              aria-pressed={board.name === name}
              onClick={() => onChange(name)}
            >
              {name}
            </button>
          ))}
        </div>
      )}
      <p id={id + "-hint"} aria-live="polite" className="break-words text-muted-foreground">
        {board.name
          ? (board.existing ? "绑定已有题单 · " : "新建题单 · ") + board.name
          : "同名题单跨平台合并。不同版本请分别命名。"}
      </p>
    </div>
  );
}
