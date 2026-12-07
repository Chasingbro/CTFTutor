# 快速上手

从服务已启动到跑出第一个任务。全程约 15 分钟，其中配 LLM 占大头。

前置条件：已完成 [deploy.md](../deploy.md) 的部署，`curl -s localhost:9787/api/health` 返回 `{"ok":true}`。

## 第 0 步：确认服务健康

目的：排除环境问题，避免把"服务没起来"误判成"任务跑不动"。

```bash
curl -s localhost:9787/api/health
docker compose ps
```

预期：health 返回 `{"ok":true,"service":"ctftutor","version":"..."}`；
两个容器 `ctftutor-ctftutor-1`、`ctftutor-postgres-1` 均为 Up（后者 healthy）。

出错：容器没起就先看 `docker compose logs --tail=50 ctftutor`，按 [../deploy.md](../deploy.md) 的排障表处理。

## 第 1 步：配置 LLM

目的：没有 LLM 时引擎空转，任务创建后不会真正执行。

先确认当前状态——后端日志出现下面这行就说明尚未配置：

```bash
docker compose logs ctftutor | grep "LLM provider"
# no LLM provider configured — engine idle until set via /api/llm or env
```

两条路径任选其一。

**路径 A：环境变量**

编辑 `.env`，填入密钥后重启：

```bash
# .env
ANTHROPIC_API_KEY=sk-ant-...
# 或
OPENAI_API_KEY=sk-...
```

```bash
docker compose up -d
```

**路径 B：界面配置**

进入「系统 → LLM」，新建一条配置，填写 Provider、Model、Base URL、API Key。
表单可拉取模型列表，也有测试连通性入口。

预期：保存后后端日志不再出现 `engine idle`。

补充说明：

- 同一 Provider 可配多条，按轮询使用；某条失败会兜底到其他条目。
- 任务级可绑定不同配置，用于把便宜模型分配给 worker、强模型分配给 planner。
- 配置项在「系统 → LLM」的抽屉里新建或编辑，两者共用同一套表单。

## 第 2 步：新建题目

在「CTF 教学 → 题库」使用建题向导，填写题目名称和题面。首次可用一道本地离线练习题；不需要连接靶机时，地址留空。已有题目时直接从题库打开。细节见[建题与会话核对步骤](operations.md#建题输入与会话显示分别检查)。

## 第 3 步：查看任务与验证结果

从题目详情打开任务视图。先看总览确认状态，再看会话和运行记录了解过程。模型自述成功或进程退出不等于解题完成：按题目的验证方式检查已验证 flag、检查点或人工复核结果。教学模式下，从当前检查点获取分级提示。

## 下一步

- 想理解它为什么能自主推进 → [concepts.md](concepts.md)
- 日常使用与调参 → [operations.md](operations.md)
- 系统整体架构与功能 → [../../README.md](../../README.md)
