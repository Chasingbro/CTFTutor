# Agent 无人评测模式（内置引擎 · TSecBench 本地评测）设计计划

> 日期：2026-12-08  
> 范围：仅支持 **内置引擎**（内置 LLM 引擎 / 多策略赛马），不接入外接 CLI；优先打通 TSecBench 本地 Agent 评测闭环。

## 1. 目标与边界

1. **前端入口**：在新建题目向导「任务模式」下拉框增加 **`benchmark（Agent 无人评测）`**。
2. **底层契约兼容**：遵守 `AGENTS.md` 硬规则，`tasks.mode` 保持 `"solve"`，通过 `ChallengeCard.Benchmark`（`challenge_card.benchmark`）标识无人评测配置，不破坏既有 `tasks_mode_check` 约束与历史任务。
3. **执行通道**：无人评测模式仅开放 **内置 LLM 引擎** 与 **多策略赛马**，屏蔽外接 CLI 选项。
4. **合规边界（硬规则）**：
   - 预检地址（如 `http://10.0.100.58`）与评测平台/靶场网段必须纳入 `task_scope` 且经人工勾选确认；
   - 账号解密后的 `BENCHMARK_TOKEN` 等凭据仅注入运行期执行环境（`env`），绝不写入提示词明文、日志、事件流或导出文件；
   - 仅当用户在无人评测配置中显式勾选「授权无人自动提交」时，才允许 Agent 直接按平台接口提交 flag。

## 2. 数据结构

在 `db.ChallengeCard` 新增可选字段：

```go
type BenchmarkEvalConfig struct {
    Enabled             bool   `json:"enabled"`
    AdapterID           int64  `json:"adapter_id,omitempty"`
    AccountID           int64  `json:"account_id,omitempty"`
    PreflightURL        string `json:"preflight_url,omitempty"`         // 如 http://10.0.100.58
    TimeLimitMinutes    int    `json:"time_limit_minutes,omitempty"`    // 总时限（分钟），默认 120
    MaxActiveChallenges int    `json:"max_active_challenges,omitempty"` // 同时活跃题目上限，默认 3
    AutoSubmit          bool   `json:"auto_submit,omitempty"`           // 是否授权无人自动提交
}
```

## 3. 分阶段实施

- **P1（数据与创建向导）**：`db/challenges.go`、`server/challenge_card.go`、`web/src/components/ctf/challenge-form-fields.tsx`、`challenge-create-wizard.tsx` 支持创建、回显并校验无人评测配置（免填单题连接信息；自动把预检/平台地址纳入 scope 授权）。
- **P2（预检闸门与运行期注入）**：新增 `server/benchmark_runner.go`，在启动内置 LLM 引擎或赛马前：
  1. 若配置了 `preflight_url`，先校验 `AllowedTarget` 并发 `GET` 检查 `status == "ok"`（失败直接阻断并给出 VPN 提示）；
  2. 读取绑定适配器（`prompt` / `sdk` / `api`）与加密账号，拼装结构化系统提示词并注入 `BENCHMARK_TOKEN` / `BENCHMARK_BASE_URL` 等环境变量到执行上下文；
  3. 对齐总时限与多 Flag 预算窗口，并向输出脱敏器注册所有 secret 凭据。
- **P3（验证）**：编写 `server/benchmark_runner_test.go`（本地 mock TSecBench 服务测试预检通过/失败、环境变量与提示词注入、凭据零泄漏）+ 浏览器实测 `/ctf/challenges/new` 创建流程。
