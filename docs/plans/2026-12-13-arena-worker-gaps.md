# Arena 托管 worker 短板修复：files 读取 / 多 flag 槽 / 离线知识库

状态：A/B/C 已实施并验收；阶段 D 校准已完成（2026-12-13）：CG-50 轨迹导出复盘 → ScrubSolverEnv + Start 60s 两项修复 → v3 镜像 `stage-20261213c` 连通性测试 8 阶段全 PASS。剩余：是否重跑比赛 attempt 待用户单独确认（消耗配额）；files 真实形状待真实 attempt 数据校准。前置事实与线上实测结论见 [arena-image-contract.md](../arena-image-contract.md)「线上实测」。

**目标**：补齐 Arena 托管 worker 的三个解题能力短板——题面附件不读（files 端点未接）、多 flag 槽语义缺失、无离线知识检索——使下一次托管 attempt 能看到完整题目材料、正确处理多槽题、并利用镜像内知识兜底。

**不做事项**：slim 镜像变体（归档直传已解决分发，砍 Playwright 伤 Web 题，`deferred`）；DB 知识库（kb_nodes）导出（第一版只嵌 `skills/`，范围膨胀风险）；线上重跑 attempt（阶段 D 独立等用户拍板）；不改 solver 触发条件、不动 stdio/http 分支、不重建冻结的 `ctf-toolbox-slim` 底座。

## 事实基线（探索结论，实施前不再重查）

- files 端点：`GET <solver>/challenges/files?unique_code=` 列出/下载题面与附件；**响应形状手册未给**，按线上实测教训一律宽容解析（参考 `parseChallengeList`/`flexInt` 的先例）。
- 多 flag：`flag_count` 是槽位数，submit 响应可带 `matched_flag_index`（平台 mock 出现过，真实响应未证实）；evaluator 题用 `kind:"text"|"file_ref" + value` 替代 `flag`。worker 现有 `CorrectFlagCount < TotalFlagCount` 继续解的骨架在 [worker/solver.go](../../worker/solver.go)。
- 知识检索：[engine/skill_search.go](../../engine/skill_search.go) 的 `SearchSkills` 是零依赖纯函数（token 重合度打分扫 `skills/*/SKILL.md`，snippet ≤320 rune），正是 remote_offline 设计；`skills/` 仅 113K、8 个 CTF 方向。
- 工具框架：norma `Registry.Add(CoreTool)`（[third_party/norma/tool/registry.go](../../third_party/norma/tool/registry.go)）；worker 现用 `tool.DefaultTools()`。

## 阶段

- [x] **A. files 读取**（先做，mandate 构造一次收口）
  - `platform/solver/arena.go`：加 `FilesList` / `FilesGet`（`path` 参数、宽容解析、错误不折叠）。
  - `worker/solver.go`：start 成功后拉 files；statement 全文截断（≤2000 rune）进 mandate；handout 落盘 `/workspace/handouts/<unique_code>/`，mandate 只给路径清单——附件用已有 Read/Grep 工具按需读，不全文塞 context。
  - 容忍矩阵：files 404/形状异常/超长不阻断解题主流程，只记日志。
- [x] **B. 多 flag 槽**
  - submit 响应宽容解析 `matched_flag_index`（flexInt 可选，缺失时按 `correct_flag_count` 差值推断）；mandate 写槽位语义（"N flags, M solved"）。
  - submit body 加 `kind` 可选字段（`text`/`file_ref`，flag 填进 `value`）；仅实现字段通道，不实现文件上传流。
- [x] **C. 离线知识库**
  - `worker/core.go`：`CoreConfig` 加 tools 扩展点，`Registry.Add` 追加只读工具 `search_local_kb`（复用 `engine.SearchSkills`，指向镜像内 `/opt/arena/skills`；目录缺失时工具降级返回空并提示）。
  - `deploy/arena/Dockerfile`：`COPY skills/ /opt/arena/skills/`；mandate 离线提示沿用本地平台措辞。
  - 镜像新 tag `stage-c`（build-arena-worker.sh 不变），旧 tag/夺旗猫引用不动。
- [x] **D. 线上校准（校准部分）**（独立于 A–C，等 CG-50 attempt `01a26b37` 终态后由用户拍板启动）
  - 导出轨迹 → 按真实题面校准 files 形状与多 flag 语义 → 新镜像跑官方连通性测试（8 阶段须再全 PASS）→ 是否重跑比赛 attempt 单独确认（消耗配额）。

## 验收（每条一个可判定证据）

1. 假 solver 面 files 全形状单测（宽容解析、404 容忍、截断、落盘路径）通过；多 flag 槽 / `kind` 用例更新后 `go test ./worker/ ./platform/solver/ ./cmd/ctftutor-worker/ -count=1` 全绿。
2. `search_local_kb` 工具 schema 与检索命中单测通过；`skills/` 目录缺失时工具不炸。
3. 容器冒烟（fake_arena 全链路）不回归；镜像内 `/opt/arena/skills` 可读。
4. 契约文档、architecture 同步；热状态 ≤4KB；`node scripts/check-docs.mjs` PASS。

## 工作区 / 授权 / 回滚

- 工作区：主树当前分支，与 Arena 托管适配同一批未提交改动之上继续；不建隔离树。
- 文件清单——必改：`platform/solver/arena.go`、`worker/solver.go`、`worker/solver_env.go`(如需)、`worker/core.go`、`deploy/arena/Dockerfile`、三个测试文件、契约文档、architecture；明确不改：`server/`、`agent/`、前端、`db/`、冻结底座镜像。
- 实施与验证全在本机；**本地 commit / push / 线上写操作（镜像上传、连通性测试、重跑 attempt）均不在本计划授权内**，逐项另行确认。
- 回滚：纯代码 + 单测，git revert 即回；镜像新 tag 独立，旧引用不动。

## 新会话 Prompt

> 在 CTFTutor 读取 `docs/plans/2026-12-13-arena-worker-gaps.md` 与 `docs/arena-image-contract.md`。按阶段 A→B→C 顺序实施（D 等用户拍板）：先 files 读取（宽容解析 + handout 落盘 + mandate 截断），再多 flag 槽反馈（matched_flag_index/kind），最后离线知识库（search_local_kb 工具 + Dockerfile 嵌 skills/）。改动只限计划文件清单；每个阶段跑对应单测与冒烟，两轮自审后进入下一阶段；未经授权不提交、不上传镜像、不跑线上操作。
