import type { Activity } from "./types";

const COMPLETION_BLOCK =
  /^(?:候选 flag 待人工平台验证|最近一次候选 flag 被人工判定未通过|没有可验证的完成条件|checkpoint 尚未全部通过)/;

function auditLabel(a: Activity): string | undefined {
  if (a.kind === "intercept_request") return "工具调用已拦截（待审批）";
  if (a.kind === "llm_failover") return "模型故障转移";
  if (a.kind === "llm_switch") return "模型切换";
  if (a.kind === "result") {
    if (/^[（(]?达到(?:运行预算上限|步数上限|单次运行的墙钟预算)/.test(a.summary)) return "运行预算耗尽";
    if (/^(?:[（(]运行被中断：)?(?:人工停止|人工暂停|任务暂停|用户暂停|用户取消|用户停止)/.test(a.summary)) return;
    if (a.is_error) return "运行异常终止";
  }
  if (a.kind === "tool_result" && a.is_error) {
    if (/^(?:Command timed out|工具执行超时)/i.test(a.summary)) return "本地工具超时";
    if (/^(?:unknown tool|tool not found|工具不可用)/i.test(a.summary)) return "工具不可用";
    if (/^(?:failed to start|启动失败)/i.test(a.summary)) return "工具启动失败";
    // agent/docker_bash.go stamps bare exit codes as "Exit error: <err>\n<out>".
    if (/^Exit error:/i.test(a.summary)) return "工具异常退出";
    if (/^(?:exit status|exit code|退出码)/i.test(a.summary)) return "工具异常退出";
    if (/^(?:tool execution interrupted|工具执行被中断)/i.test(a.summary)) return "工具执行被中断";
    // guard/guard.go:138 prefixes platform-governance blocks with this tag; other
    // "Blocked by hook" reasons (停滞自反思 / 规划者纠偏) are strategy steering.
    if (/^Blocked by hook:\s*【CTFTutor 平台管控/.test(a.summary)) return "权限拦截（平台管控）";
    if (/^Blocked by hook:/.test(a.summary)) return "策略拦截（hook 纠偏）";
    return "工具执行错误";
  }
  // server/challenge_completion.go blocks finalization with these exact reasons;
  // emitted under worker=system (goalless finalize, engine.go:1149) AND worker=planner
  // (planner goal-met gate, engine.go:1198), so match on text, not worker.
  if (a.kind === "text" && COMPLETION_BLOCK.test(a.summary)) return "完成性阻塞";
  // System warnings (e.g. restore degraded) and errored text/notices across workers
  // (system, mainagent) are actionable; benign text (排队/候选 flag/收尾说明) is not.
  if (a.kind === "system") return "系统告警";
  if (a.kind === "text" && a.is_error) return "运行错误";
}

export function auditActivity(a: Activity): Activity | undefined {
  const summary = auditLabel(a);
  if (!summary) return;
  return {
    seq: a.seq, ts: a.ts, kind: a.kind, worker: a.worker,
    intent_id: a.intent_id, main_seg: a.main_seg,
    tool: a.tool && /^[a-z0-9_.:-]{1,80}$/i.test(a.tool) ? a.tool : undefined,
    summary,
  };
}

export function summarizeAudit(events: readonly (Activity | undefined)[]) {
  const seen = new Set<number>();
  const groups = new Map<string, { event: Activity; count: number }>();
  for (const event of events) {
    if (!event || seen.has(event.seq)) continue;
    seen.add(event.seq);
    const key = JSON.stringify([event.worker, event.intent_id, event.main_seg, event.tool, event.summary]);
    const previous = groups.get(key);
    groups.set(key, {
      count: (previous?.count ?? 0) + 1,
      event: previous && previous.event.seq > event.seq ? previous.event : event,
    });
  }
  return [...groups.values()].sort((a, b) => a.event.seq - b.event.seq);
}
