# CTF 平台账号与凭据精简（U1–U5）验收记录

- **对应计划**：[2026-11-23-1110-refactor-platform-account-ui-plan.md](../plans/2026-11-23-1110-refactor-platform-account-ui-plan.md)
- **当前状态**：`accepted`（2026-11-24 用户实测确认，本地开发栈 `http://localhost:5175/ctf/platform` 验收通过）
- **日期**：2026-11-24

## 分层验证结果

| 层级 | 命令 / 入口 | 结果 | 说明 |
|---|---|---|---|
| 后端协议与数据 | `go test -count=1 ./probe/ ./score/ ./coach/ ./report/ ./platform/...` | `passed` | 全包 PASS（无 SKIP） |
| 服务契约（隔离库 `artex_test`） | `go test -json -count=1 -run "TestPlatform\|TestAdapter" ./server/` | `passed` | 独立测试库真实执行，覆盖账号地址隔离、单来源凭据替换、统一只读探活、错误码白名单、并发 disabled 守卫、模板目标锁定 |
| 数据库包 | `go test -count=1 ./db/` | `partial` | `platform_*` 相关迁移与 CRUD 全 PASS；复用测试库时非平台表（`agent_pairings`/`llm_profiles`/`companies`）存在 5 项既有主键残留 FAIL |
| TypeScript 类型门 | `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false` | `passed` | 0 错误 |
| 前端静态导出 | `NEXT_EXPORT=1 next build` | `passed` | 40/40 静态页面导出成功（含 `/ctf/platform`） |
| 浏览器冒烟（本地假接口） | `node scripts/platform-account-ui-smoke.mjs` | `passed` | Edge Headless CDP + `web/out`：覆盖默认折叠与无静默探活、AE1/AE3/AE4、行级并发草稿保护、MCP 折叠清密、适配器跨模板清密、禁用 UI、1440px/375px 无溢出、0 控制台错误 |
| 只读代码审查 | `magpie/passion8/gpt-6.1-sol`（T6-BE / T6-FE） | `passed` | 后端 6 项阻断与前端 5 项阻断均已修复并复审闭合 |
| 文档门禁 | `node scripts/check-docs.mjs` | `passed` | 预算与链接校验通过（`.context/PROJECT_STATE.md` ≤ 4KB） |

## 未执行项（按项目规则留待授权）

- **Docker 镜像重建与运行栈重启**：未执行 `ctftutor:local` 重建及共享服务重启。
- **真实第三方 CTF 平台 / 付费运行**：未访问任何真实外部 CTF 平台（所有出站测试均使用本机 `httptest.Server` 与合成凭据）。
