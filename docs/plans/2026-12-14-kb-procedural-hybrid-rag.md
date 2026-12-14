# 知识库程序性实战化与混合语义检索升级计划（K1–K5）

状态：**已落地（K1–K5 代码、38 张种子卡与前后端单测/类型检查全部通过，待提交与实题对照验收）**（2026-12-14）。
前置基线：`a0d6143` 已完成 `search_local_kb` 相关性打分、最低阈值与场景白名单过滤，并已补齐 19 项离线工具镜像（`ctf-toolbox-slim:stage-20261214-lateral`）。本计划在现有 Postgres（`postgres:16-alpine`，无需替换 PG 镜像、零 pgdata 迁移风险）之上，将知识库从「2,500 条一句碎语词典」升级为 **混合语义检索 + 可执行程序性实战卡（Playbook）+ L1 指纹主动推送 + 死路反例闭环**。

## 实测基线与设计依据

1. **本地 `kb_nodes` 体检**：共约 2,550 条节点，其中 **2,432 条（95.3%）为 `heuristic`**（平均 36–42 字陈述句），`technique` 仅 76 条、`concept` 42 条；无 `cve`/`ops_panel`/`intranet` 专属实战卡；`search_local_kb` 未联表返回 `kb_steps` 正文。
2. **学术与开源对账**：
   - **CRAKEN (NYU-LLM-CTF 2025)**：单次 `ILIKE` 词面检索无法跨别名/中英文召回（如 `ThinkPHP` vs `TP5`），需语义+词面混合召回与自反思迭代检索；
   - **SPEM / $\text{Mem}^p$ / SkillCache (2025–2026)**：渗透需要「前置指纹 → 参数化命令 → 预期观测信号 → 失败分支」的**程序性记忆（Executable Playbook）**，而非静态原理碎语；
   - **PentAGI / Episodic Memory (2025)**：需在「公共 CVE/技术库」「跨任务情景记忆（含高频死路反例）」「任务内活态账本」三层协同，并由 L1 指纹触发**主动推送**而非仅靠模型被动检索；
   - **EnIGMA (ICML 2025) / CHECKMATE**：坚持“小而狠、面向验证执行”，不盲目灌入数万条低质语料稀释上下文。

## 关键架构决策（零 PG 镜像切换风险）

实查 `ctftutor-postgres`（`postgres:16-alpine`）已内置 `pg_trgm 1.6`，未预装 `pgvector`。为避免更换 PG 容器镜像带来的数据卷风险，同时实现完整的路线 B 向量混合检索：
- **向量存储**：在 Postgres 幂等新建 `kb_node_embeddings(node_id TEXT PRIMARY KEY, model TEXT, dims INT, vec REAL[], content_hash TEXT, updated_at TIMESTAMPTZ)`，原样兼容 `postgres:16-alpine`；
- **极速检索**：后端内存维护 L2 归一化 `[]float32` 向量缓存（3,000 节点 × 1024 维仅占 ~12 MB，纯 Go 余弦点积 < 1.5 ms），与 Postgres `pg_trgm` + 加权词面检索通过 **RRF（Reciprocal Rank Fusion）** 融合排序；
- **离线/无 Embedding 优雅降级**：在未配置 Embedding API 或离线环境（仅查询时无 Embedding 服务）下，自动回退 `pg_trgm` + 词面加权 + `kind` 权重，绝不报错阻塞解题。

---

## 实施项分解（K1–K5）

- [ ] **阶段 K1：Schema 扩展 + `search_local_kb` 联表 `kb_steps` 与 `kind` 加权**
  - **K1-1 幂等 Schema 升级**（`db/schema.sql`）：
    - `DO $$` 条件重建 `kb_nodes_kind_check`，在既有 `concept`/`technique`/`tool`/`heuristic` 基础上新增 **`playbook`**（可执行程序性实战卡）与 **`antipattern`**（高频死路避坑卡）；
    - `kb_nodes` 新增列 `playbook JSONB NOT NULL DEFAULT '{}'`（结构：`fingerprints[]`、`scenario`、`preconditions[]`、`verify_cmd`、`exploit_steps[]`、`expected_signal`、`fallback_branches[]`、`pitfalls[]`）；
    - 新增表 `kb_node_embeddings`；启用 `CREATE EXTENSION IF NOT EXISTS pg_trgm`（失败时静默降级）。
  - **K1-2 检索深度与排序升级**（`server/agent_fusion_tools.go`）：
    - 命中 `kb_nodes` 时联表带出 `playbook` 结构化字段与关联 `kb_steps`（title/command/observation/decision，有界截断防膨胀）；
    - 排序按 `kind` 权重分级：`playbook (×2.0)` / `antipattern (×1.6)` / `technique (×1.5)` > `tool (×1.2)` > `concept (×1.0)` > `heuristic (×0.6)`，彻底压住一句碎语。
  - **验收**：独立库 `artex_test` 迁移幂等通过；单测验证 `playbook` 节点返回可执行命令且排名高于同词 `heuristic`。

- [ ] **阶段 K2：OpenAI 兼容 Embedding 管线 + 内存向量索引 + RRF 混合召回**
  - **K2-1 Embedding 配置与客户端**（`server/kb_embedding.go`、`db/settings`）：
    - 复用系统设置/LLM 凭据体系，新增独立 Embedding 配置（`embedding_base_url`、`embedding_api_key`、`embedding_model` 如 `text-embedding-3-small` / `BAAI/bge-m3`，支持在 `/system/llm` 页配置与一键测试连接 + 一键全量/增量建索引）；
    - 基于 `content_hash` 增量计算，只对新增/改动节点调用 Embedding API。
  - **K2-2 RRF 混合检索引擎**（`server/kb_vector.go`）：
    - 内存缓存 L2 归一化向量，提供 `HybridSearchKB(ctx, query, category, scenario, limit)`：
      - 路 1（语义向量 Top-30，余弦相似度阈值 `>= 0.38`）；
      - 路 2（Postgres `pg_trgm` + 加权关键词 Top-30）；
      - 按 `RRF(k=60) × kind_weight` 融合重排，同时保留分类/场景强过滤；
    - 接入 `search_local_kb` 与前端知识库搜索接口。
  - **验收**：mock Embedding provider 单测验证「别名/中英文跨词面召回（如 `ThinkPHP 5.0.23` 命中 `TP5 invokefunction`）」、相似度阈值截断与无 Embedding 降级。

- [ ] **阶段 K3：L1 指纹驱动「主动推卡」引擎（被动查 → 主动送上门）**
  - **K3-1 指纹抽取与确定性匹配**（`server/kb_fingerprint_push.go`、`server/benchmark_scheduler.go`）：
    - 在 L1 确定性快扫（HTTP Header / 标题 / 端口指纹）或 `record_fact` / `update_foothold_state` 写入新组件指纹时，按 `playbook.fingerprints` 正则/子串确定性匹配 `playbook` 与 `antipattern` 卡（零 LLM Token）；
    - 将匹配到的 Top 1–3 张卡片（含关联 `antipattern` 避坑提示）写入该题 `task_challenge_state` 或直接由 `agent/worker.go` 在 Worker 启动时**置顶注入**（独立小块 `【指纹自动匹配实战卡与避坑提示】`，严格有界 ≤ 1.5 KB），并同步记入 `task_kb_node_hits`。
  - **验收**：单测验证模拟 L1 扫出 `1Panel` / `Nginx` / `ThinkPHP` 指纹后，Worker 启动系统提示词自动出现对应实战卡与避坑提示。

- [ ] **阶段 K4：高频「死路反例（Anti-Pattern）」情景记忆 + Judge 双向沉淀闭环**
  - **K4-1 Judge 扩展反例提案**（`server/task_runtime_retro_judge.go`）：
    - 复盘 Judge 不仅提 `kb_proposals`（`kind: playbook | technique`），同时识别本次任务中消耗多轮却证实无效的死路（如 `dismissed` 节点与高耗尽 intent），生成 `kind: antipattern` 的避坑卡提案（含 `fingerprints`、`why_deadend`、`alternative_action`），仍走人工审批后落库为 `published`（绝不自动污染主库）。
  - **K4-2 历史经验双轨返回**（`server/agent_fusion_tools.go`）：
    - `search_local_kb` 的历史经验段除返回 `confirmed` 成功线索外，额外返回最多 2 条同组件/同指纹的 `antipattern` 避坑警告，防止跨任务重复踩坑。
  - **验收**：单测验证 Judge 解析 `antipattern` 提案、人工采纳落库及后续检索召回避坑提示。

- [ ] **阶段 K5：首批高密度「可执行实战卡」语料建设 + 前端管理与验收**
  - **K5-1 精品实战卡种子包（100+ 张，宁缺毋滥）**：
    - 在 `kb/playbooks/`（或 seed JSONL）沉淀首批面向真实多阶段渗透的结构化卡片，覆盖 4 大高频场景：
      1. `ops_panel`（运维/开发面板：1Panel、Jenkins、GitLab、Grafana、Harbor、Nexus、宝塔等）；
      2. `web_business`（企业门户/OA/框架：Spring/Shiro/Fastjson/ThinkPHP/Struts2、LFI 日志投毒、SQLi `INTO OUTFILE`、上传/验证码绕过）；
      3. `intranet_lateral`（内网横向零试错命令链：`fscan`、`chisel`/`gost` + `proxychains4`、`hydra`、`impacket`、SSH/MySQL/Redis 凭据复用）；
      4. `antipattern`（首批 20 条高频死路避坑卡）。
  - **K5-2 前端联动**：
    - `/system/llm` 新增 Embedding 配置区与「构建/刷新向量索引」按钮（显示已向量化节点占比）；
    - 详情页「知识库命中」独立 Tab 区分展示「主动指纹推卡」「语义/关键词检索命中」「避坑反例命中」。
  - **验收**：独立库 `artex_test` 全绿、`tsc --noEmit` 通过、实题验证指纹推卡与混合召回命中率。

---

## 阶段表

| 阶段 | 依赖 | 核心产物 | 验收标准 |
|---|---|---|---|
| K1 Schema + 联表 `kb_steps` + `kind` 加权 | `a0d6143` | `playbook`/`antipattern` 类型、`kb_node_embeddings`、联表正文返回 | 已完成（`artex_test` PASS） |
| K2 Embedding + 内存向量 + RRF 混合检索 | K1 | `kb_embedding.go`、`kb_vector.go`、RRF 融合与离线降级 | 已完成（`artex_test` PASS） |
| K3 L1 指纹主动推卡 | K1 | `kb_fingerprint_push.go`、Worker 置顶注入实战卡（≤1500B） | 已完成（`artex_test` PASS） |
| K4 死路反例（Anti-Pattern）+ Judge 闭环 | K1 | Judge `playbook`/`antipattern` 提案、`#2775 rc-4` 检索日志修复、`[避坑]` 提示 | 已完成（`artex_test` PASS） |
| K5 首批精品实战卡 + 前端配置/命中面板 | K2–K4 | 38 张种子卡（`seed_playbooks.jsonl` + 幂等加载器）、`/system/llm` Embedding 面板、`TaskKBHitsCard` 细分 | 已完成（`tsc` + `artex_test` PASS，待实题对照） |

## 风险与边界
- **不替换 PG 镜像**：用 `REAL[]` + 内存归一化点积替代 `pgvector` 扩展，彻底规避 `ctftutor-postgres` 换镜像/重导数据风险；若未来升级 `pgvector` 镜像可平滑无缝切换。
- **不污染上下文**：主动推送的实战卡与避坑提示严格限制 Top 1–3 条且总长 ≤ 1.5 KB，低于相似度/关键词阈值宁可返回 0 条。
- **离线评测兼容**：若评测任务开启强制离线，向量索引在赛前离线预计算完毕；查询阶段若本地无 Embedding 服务，自动无缝降级 `pg_trgm` + 词面加权 + 指纹确定性匹配。
