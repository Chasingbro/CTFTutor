"use client";

import * as React from "react";

import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

import { Hint } from "./hint";

export interface CredentialFieldDef {
  name: string;
  label?: string;
  secret: boolean;
  required_when?: string;
}

/**
 * 按适配器 spec 的 credential_fields 渲染凭据输入。
 * 遵循只写不读原则：永不回显已有秘密或尾号；进入替换模式时需补齐全部必填字段。
 */
export function CredentialFields({
  fields,
  value,
  onChange,
  errors,
  disabled,
  idPrefix = "cred",
}: {
  fields: CredentialFieldDef[];
  value: Record<string, string>;
  onChange: (next: Record<string, string>) => void;
  errors?: Record<string, string>;
  disabled?: boolean;
  idPrefix?: string;
}) {
  if (fields.length === 0) {
    return <p className="text-muted-foreground text-xs">该平台适配器未声明额外凭据字段。</p>;
  }

  return (
    <div className="grid gap-3 sm:grid-cols-2">
      {fields.map((f) => {
        const inputId = `${idPrefix}-${f.name}`;
        const errId = `${inputId}-error`;
        const fieldErr = errors?.[f.name];
        const isConditional = Boolean(f.required_when);
        return (
          <div key={f.name} className="flex flex-col gap-1.5">
            <Label htmlFor={inputId} className="flex items-center gap-1.5 text-xs font-medium">
              <span>{f.label || f.name}</span>
              {!isConditional ? (
                <span className="text-destructive" aria-hidden="true">
                  *
                </span>
              ) : (
                <Hint text="满足条件时必填" example={f.required_when} />
              )}
              <span className="text-muted-foreground font-normal">{f.secret ? "（秘密）" : "（非秘密）"}</span>
            </Label>
            <Input
              id={inputId}
              type={f.secret ? "password" : "text"}
              autoComplete={f.secret ? "new-password" : "off"}
              disabled={disabled}
              aria-invalid={Boolean(fieldErr)}
              aria-describedby={fieldErr ? errId : undefined}
              data-testid={`cred-${f.name}`}
              placeholder={f.secret ? "粘贴或输入凭据" : `输入 ${f.label || f.name}`}
              value={value[f.name] ?? ""}
              onChange={(e) => onChange({ ...value, [f.name]: e.target.value })}
            />
            {fieldErr ? (
              <p id={errId} className="text-destructive text-xs" role="alert">
                {fieldErr}
              </p>
            ) : null}
          </div>
        );
      })}
    </div>
  );
}
