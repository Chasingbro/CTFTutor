"use client";

import { Input } from "@/components/ui/input";

import { Hint } from "./hint";

export interface CredentialFieldDef {
  name: string;
  label?: string;
  secret: boolean;
  required_when?: string;
}

/**
 * 按适配器 spec 的 credential_fields 渲染凭据输入。
 * 已保存的账号只显示尾 4 位；编辑框留空表示不修改，明文永不回填。
 */
export function CredentialFields({
  fields,
  value,
  onChange,
  savedTail,
}: {
  fields: CredentialFieldDef[];
  value: Record<string, string>;
  onChange: (next: Record<string, string>) => void;
  savedTail?: Record<string, string>;
}) {
  return (
    <div className="flex flex-wrap items-end gap-2">
      {fields.map((f) => {
        const tail = savedTail?.[f.name];
        return (
          <div key={f.name} className="flex flex-col gap-1">
            <span className="text-muted-foreground flex items-center gap-1 text-xs">
              {f.label || f.name}
              {f.required_when ? <Hint text="满足条件时必填" example={f.required_when} /> : null}
            </span>
            <Input
              className="w-52"
              type={f.secret ? "password" : "text"}
              autoComplete="off"
              data-testid={`cred-${f.name}`}
              placeholder={tail ? `已保存 ${tail}（留空不变）` : f.secret ? "粘贴凭据" : f.name}
              value={value[f.name] ?? ""}
              onChange={(e) => onChange({ ...value, [f.name]: e.target.value })}
            />
          </div>
        );
      })}
    </div>
  );
}
