import { BookOpen, Bot, ShieldCheck } from "lucide-react";

import { BrandMark } from "@/components/brand-mark";

const HIGHLIGHTS = [
  {
    icon: Bot,
    title: "双模式解题闭环",
    desc: "支持 AI 自主解题与人类选手分步受指导训练",
  },
  {
    icon: ShieldCheck,
    title: "确定性探针裁决",
    desc: "Flag 与 Checkpoint 均由确定性探针校验，拒绝幻觉自证",
  },
  {
    icon: BookOpen,
    title: "轨迹知识图谱",
    desc: "自动将解题轨迹沉淀为可检索、可复用的概念图谱",
  },
] as const;

export function AuthHeroPanel() {
  return (
    <div className="relative hidden flex-col justify-between overflow-hidden bg-gradient-to-br from-slate-950 via-indigo-950 to-violet-950 p-10 text-white lg:flex lg:w-[42%]">
      <div
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 bg-[radial-gradient(circle_at_25%_20%,rgba(124,58,237,0.28),transparent_48%),radial-gradient(circle_at_80%_75%,rgba(59,130,246,0.22),transparent_45%)]"
      />
      <div
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 opacity-20"
        style={{
          backgroundImage:
            "linear-gradient(to right, rgba(255,255,255,0.08) 1px, transparent 1px), linear-gradient(to bottom, rgba(255,255,255,0.08) 1px, transparent 1px)",
          backgroundSize: "32px 32px",
        }}
      />

      <div className="relative flex items-center gap-3">
        <BrandMark size={38} />
        <div className="leading-tight">
          <div className="font-semibold text-base tracking-tight">CTFTutor</div>
          <div className="text-xs text-white/65">CTF 解题与教学闭环工作台</div>
        </div>
      </div>

      <div className="relative my-auto space-y-6 py-10">
        <span className="inline-flex items-center rounded-full border border-white/15 bg-white/10 px-3 py-1 font-medium text-xs text-white/90 backdrop-blur-sm">
          AI 驱动 · 确定性验证
        </span>
        <div className="space-y-3">
          <h1 className="font-semibold text-3xl leading-snug tracking-tight">
            让每一道 CTF 题，
            <br />
            都成为可验证的实战课堂
          </h1>
          <p className="max-w-md text-sm leading-relaxed text-white/70">
            集成多智能体调度、本地与沙箱靶场隔离、确定性探针裁决与知识图谱沉淀，服务个人训练与战队教学。
          </p>
        </div>

        <div className="grid gap-3 pt-2">
          {HIGHLIGHTS.map((item) => (
            <div
              key={item.title}
              className="flex items-start gap-3 rounded-xl border border-white/10 bg-white/5 p-3.5 backdrop-blur-sm"
            >
              <div className="flex size-8 shrink-0 items-center justify-center rounded-lg bg-white/10 text-violet-200">
                <item.icon className="size-4" />
              </div>
              <div className="space-y-0.5">
                <div className="font-medium text-sm text-white">{item.title}</div>
                <div className="text-xs text-white/65">{item.desc}</div>
              </div>
            </div>
          ))}
        </div>
      </div>

      <div className="relative text-xs text-white/50">仅限授权本地环境与已声明靶场使用 · AGPL-3.0</div>
    </div>
  );
}
