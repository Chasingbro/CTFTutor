---
title: 实测批注 4 项修复与增强计划（LLM 自检修复、高级服务按需引导、任务视图内嵌二级栏、智能体深度自检与配置/Skills 导入）
type: design
date: 2026-12-02
status: draft-for-review
---

# 实测批注 4 项修复与增强计划

> 本计划针对 2026-12-02 用户在实时测试栈上的 4 条页面批注，继续在当前分支 `fix/dispatch-selfcheck-unified-challenges` 落地。

## 1. 修复 LLM 引擎自检与任务就绪预检 SQL 缺陷（批注 1）

- **根因**：`server/self_check_api.go` 与 `server/unified_run_status_api.go` 手写了不存在的 `is_active` 列（真实列名为 `is_default`，且 `db/config.go` 已提供权威方法 `ListProfiles()`、`ActiveProfile()`、`TaskLLMProfiles(taskID)`）。
- **修法**：
  - 彻底删除手写 SQL，统一复用 `s.m.pg.ListProfiles()`、`s.m.pg.ActiveProfile()` 与 `s.m.pg.TaskLLMProfiles(taskID)`（并兼容内存 `s.engine.Ready()`）；
  - 即使尚未显式勾选 `is_default`，只要 `ListProfiles()` 非空或 `s.engine.Ready()` 为真，准确反映“已有模型（默认/已激活）”或“需设默认”，绝不报错阻塞。

## 2. 隔离执行器改为「可选高级服务（按需安装与启用）」（批注 2）

- **问题**：`/system/self-check` 将未启动的 `ctftutor-executor` 标成黄色“注意 / 降级”且未给出任何启动方式。
- **改法**：
  - 后端 `GET /api/system/self-check` 新增可选状态值 `"optional"`（不拉低总体 `overall` 健康度），当无在线隔离执行器时返回 `status: "optional"`、标题标明「隔离执行器（可选高级服务）」；
  - 附带结构化 `setup_guide`（按需安装与启动步骤：编译/启动 `cmd/ctftutor-executor` 的精确命令、配置说明与文档路径 `docs/deploy.md` / `deploy/executor/`）；
  - 前端自检卡片支持「optional（可选未启用）」柔和徽章，并提供**可折叠的“查看按需安装与启动命令（一键复制）”**面板。

## 3. 题目「执行」Tab 下方第二行内嵌原任务视图全部子页面（批注 3）

- **问题**：`/ctf/challenges/detail` 顶部「打开任务视图」迫使用户跳到独立的 `/function/tasks/detail`。
- **改法**：
  - 移除 `/ctf/challenges/detail` 顶部的「打开任务视图」跳转按钮；
  - 在「执行」Tab 内，把原任务视图全部子页面收敛为**第二行二级 Tab 栏**（复用已有零耦合组件，**仅在选中对应二级 Tab 时按需挂载**，防多 SSE/请求同时并发）：
    - `派发与实时会话`（默认，含 3 后端合一派发 + 内置 LLM `SessionsTab` / 外接 CLI `TaskExecutionPanel`）
    - `总览`（`OverviewTab`）
    - `探索链路`（`GraphTab`）
    - `播报板`（`BroadcastTab`）
    - `发现`（`FindingsTab`）
    - `复测`（`RetestsTab`）
    - `测试资产`（`AssetsTab`）
    - `资产覆盖图`（`CoverageGraphTab`）
    - `拦截审批`（`InterceptTab`）
    - `报告`（`ReportTab`）
  - 同步在 URL 保留 `?tab=execution&sub=<subtab>`，刷新不丢位置。

## 4. 智能体连接深度自检 + 配置导入 / Skills 导入绑定（批注 4）

- **问题**：`/ctf/agent-hub` 上 `pi-cli` 显示“可用”，但真派题时因隔离目录缺登录态/模型而秒退；缺少面向每个智能体连接的运行工具链自检、配置导入与 Skills 绑定。
- **改法**：
  1. **连接级深度自检接口 `POST /api/agenthub/connections/{id}/self-check`（owner-only）**：
     - 针对 CLI 连接（`claude-cli` / `pi-cli` / `custom-cli`）逐项实测并返回结构化清单（`ok | warn | error` + 修复指引）：
       - `binary`：CLI 可执行文件在 PATH 中可解析及 `--version` 输出（受 5s 超时保护）；
       - `toolchain`：宿主机必备工具探测（`python3`/`python`、`curl`、`git`、`node`）；
       - `auth_config`：运行配置/凭据就绪态（`pi-cli` 检查 `CTF_PI_CONFIG_SEED` 或连接配置种子目录内是否存在 `auth.json`/`settings.json`，绝不回显凭据内容；`claude-cli` 检查用户 `.claude` 配置目录可读性）；
       - `mcp_workdir`：`data/agent-work` 与 MCP 临时配置目录可写性；
       - `skills`：绑定的 Skills 在 `skills/` 目录下全部存在且 `SKILL.md` 可读。
     - 针对 API 连接（`openai-chat` / `anthropic` / `http-template`）：校验凭据存在性、BaseURL、Model 字段，并显式提醒其为对话式 API 而非自主命令循环。
  2. **连接级配置导入与 Skills 绑定**：
     - 在 `settings` 或 `agent_connections`（以 `agent_connection_config:<id>` JSON 存非敏感运行配置，如 `config_seed_dir`、`enabled_skills[]`、`extra_prompt`；**严禁存或回显明文 API Key**）提供 `GET/PUT /api/agenthub/connections/{id}/runtime-config`（owner-only）：
       - **配置导入（Config Seed）**：支持为 `pi-cli` / `claude-cli` 配置本机种子目录路径（严格校验为已存在的本地目录且非系统根目录），启动 `pi-cli` 时若环境变量未设 `CTF_PI_CONFIG_SEED`，自动回落使用该连接的 `config_seed_dir` 播种；
       - **Skills 绑定与导入**：列出当前 `skills/` 全部可用技能（含 `ctf-intel-graph` 与六大赛道 playbook）供逐项勾选绑定到该连接，并提供「导入新 Skill（上传/粘贴 `SKILL.md` 走既有 `/api/skills`）」快捷入口；派发 CLI 时将已绑定技能摘要自动注入初始任务指引。
  3. **前端 `/ctf/agent-hub` 连接卡片增强**：
     - 每个连接右侧增加 **「深度自检」** 与 **「运行配置 / Skills」** 按钮；点击弹出抽屉/弹窗展示逐项自检绿/黄/红结果与一键修复建议，以及配置种子路径与 Skills 勾选/导入面板。

## 5. 安全与工程红线

- 所有新增写/自检接口严格 `requireOwner`（`agent-hub` 既定权限模型），绝不向非 owner 暴露本机路径或环境变量；
- `config_seed_dir` 仅接受本机已存在目录，播种时仅白名单复制既有允许文件（`auth.json`、`settings.json`），不复制任意目录；
- 子进程 `--version` 探活强制 5s 超时 + 不经过 shell 拼接（argv 直构，防命令注入）。
