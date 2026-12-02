---
name: ctf-intel-graph
description: CTF 自动解题（solve）情报图谱与跨题知识库操作规范。开题、接力续跑、卡壳检索手法、记录因果线索、响应人类节点批注或证伪死路时使用。
---

# CTF 情报图谱与知识库操作纪律

适用于 `mode=solve` 自动解题任务。本规范约束你如何消费与维护「题内实时情报链图」及只读检索「跨题已发布知识库」。

## 一、开题与接力：先读图，再动手

1. **首步查图**：调用 `intel_graph_summary`（或在 `get_work_context` 中优先阅读 `operator_guidance` 与 `facts`）。
2. **最高优先级响应人工批注**：
   - 若存在 `active_guidance`（`origin=human`）或 `pinned_focus` 节点，必须优先沿其锚定的 `target_node_ids` 推进，不要无视人类介入另起炉灶。
   - 若实测结果与人工批注冲突，**不得**删除或否定人工节点；新增一条带实测证据的 `fact` 并说明冲突点供人类复核。
3. **严禁撞南墙**：凡在 `dead_ends`（`state=dismissed`）中出现的分支与 `dismiss_reason`，禁止重复相同 payload 或思路，除非出现改变前提的新证据。

## 二、卡壳检索：先查跨题已发布知识库

1. 连续 2 次尝试无进展，或识别到陌生框架/密码体制/协议特征时，调用 `kb_search(category, query)` 检索已发布知识节点与通用解题步骤。
2. 命中相关概念后，调用 `kb_node_neighbors(node_id)` 顺着 `prereq` / `alternative` / `uses` 边查找前置检查项与替代绕过手法。
3. 知识库内容仅作方法参考，不构成对本题的事实证明；所有结论仍须在本题靶机或附件上实证。

## 三、写图纪律：串成因果链，拒绝“毛线球”

1. **只写原子结论**：原始扫描、长 HTTP 报文或脚本完整 stdout **禁止**直接塞进 `fact`；只在 `summary` 写 1–2 句“改变攻击面认知或推进推理链”的结论。
2. **显式串因果边**：调用 `record_fact` 时尽量传入 `parent_node_ids`（指向触发该发现的上游节点），让图谱自动形成 `derived_from` 因果链，而不是孤立散点。
3. **区分假设与实证**：
   - 尚未复现验证的推测传 `state="hypothesis"`；
   - 已通过命令/报文实证的结论传 `state="confirmed"`。
4. **主动剪枝留坑位**：确认某条假设/路径走不通时，调用 `mark_intel_dead_end(node_id, reason)` 写明证伪原因，避免后续 worker 或换模型接力时重复消耗预算。
5. **裁决边界不可逾越**：图上的 `fact` / `finding` 均不等于通关；flag 与 checkpoint 必须走确定性探针或 `submit_flag` 裁决。
