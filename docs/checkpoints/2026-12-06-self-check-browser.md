# 服务自检浏览器验收（2026-12-06）

> 验收对象：`docs/plans/2026-12-04-self-check-impl.md` 的 Task 7/8。
> 方式：`./dev.sh` 开发栈（9817/9818/5196）+ headless Edge 原生 CDP；临时 owner/trainee 账号只用于本轮，口令落本机临时文件，验收后删除。

## 结果

| 检查 | owner | trainee |
|---|---|---|
| 登录 | 通过 | 通过 |
| JWT role | `owner` | `trainee` |
| “服务自检”导航链接 | 1 | 0 |
| `GET /api/system/self-check` | 200，`overall=healthy`，10 个服务 | 403 |
| 页面标题/后台服务/部署配置/手动探测/任务计数 | 全部渲染 | 采集失败占位 |
| API 响应 secret 扫描 | 未发现 DSN 凭据或 key 正文 | 不适用 |

## 功能

- Docker daemon、LLM 连通性、网络搜索三个手动探测按钮均可点击，探测区持久显示结果与耗时。
- 热配置 `workers` 修改后刷新仍保留，随后恢复原值；开发库无残留配置改动。
- `/system/settings` 仍渲染“系统配置”和“全局代理”，共享表单抽取未造成回归。
- `/function/tasks` 登录落地页在 4 秒等待后正常渲染；早先空文本样本是采样过早，不是路由缺失。

## 清理

- 临时 owner/trainee 账号已从开发库删除（残留计数 0）。
- 开发栈、headless Edge、临时 PostgreSQL 测试集群与开发 PostgreSQL 容器在本轮结束后停止。
- 临时口令、脚本、截图和浏览器 profile 不入仓库，验收后删除。

## 边界

- 本记录证明真实浏览器渲染、导航过滤、权限与配置持久化；不等同用户验收。
- LLM/搜索探测只验证“结果与耗时可见”，不把本机网络或外部服务可用性当作平台保证。

## Deferred-minor 收口

浏览器验收后继续关闭了账本中的安全与展示 Minor：

- registry 使用显式 `started` 状态；HTTP 依赖行、响应 `started_at` 与路径存在性已补。
- 出站代理空配置改为 `not_configured`；Docker 超时与成功消息长度已收敛。
- MCP 统计实际扫描数；复习提醒启动即 Beat；评测、MCP、归档错误日志统一脱敏。
- MOCK 自检路由与非有限 uptime/overall 防御已补；`pass/passwd/password/passphrase` 凭据遮蔽保留，`passed/passing` 不误遮蔽。
- `TestSelfCheck`、整包 server（307s）、agent、vet、tsc、5 个 node 测试与静态导出全部通过；两轮独立复审 CLEAN。
