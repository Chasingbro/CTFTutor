# Agent 入站接入说明与对话模板

本手册说明外部智能体（支持原生 MCP 或仅支持对话工具调用）如何通过静态 grant 令牌接入 CTFTutor 入站 MCP 端点 `POST /api/platform/mcp`。

> 合规红线：grant 通道提交 flag 仅登记 `state=intent` 候选等待人工审批，**绝不自证正确、绝不直接向外部 CTF 平台提交**；跨用户越权访问一律返回「任务不存在」；凭据与明文 flag 绝不进入 MCP 返回体或审计日志。

---

## 1. 两个入站 MCP 端点区分

| 端点 | 鉴权方式 | 适用对象 | 说明 |
|---|---|---|---|
| `POST /mcp` | 内存会话令牌（绑定 `session → task`） | 平台主动派发的本地/外接 CLI Worker | 随派发会话自动注入，结束后失效 |
| `POST /api/platform/mcp` | 静态 grant 令牌（前缀 `ctfg_...`） | 外部自主接入的 Agent / IDE / 脚本 | owner 可发放、限 scope、随时吊销 |

---

## 2. 申请 Grant 与 Scope 说明

由平台 `owner` 调用管理接口签发（仅返回一次明文令牌，请妥善保存，勿提交进仓库或文档）：

```bash
curl -sS -X POST http://127.0.0.1:9787/api/mcp/grants \
  -H "Authorization: Bearer <OWNER_JWT>" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "external-solver-agent",
    "scopes": ["tasks:read", "challenges:read", "probes:read", "hints:read", "flags:write", "writeups:read"],
    "days": 30
  }'
```

| Scope | 允许调用的工具 | 权限性质 |
|---|---|---|
| （无需额外 scope） | `ctftutor_whoami` | 只读（查看 grant 自身信息） |
| `tasks:read` | `ctftutor_list_tasks` | 只读（仅返回当前 owner 可见任务） |
| `challenges:read` | `ctftutor_get_challenge` | 只读（题面、赛道、靶机信息、checkpoint 状态） |
| `probes:read` | `ctftutor_get_probe_status` | 只读（最新探针 pass/fail 与耗时） |
| `hints:read` | `ctftutor_get_hint` | 只读（当前提示档位与已释放提示，不扣分不生成） |
| `flags:write` | `ctftutor_submit_flag` | 写候选（仅落 `state=intent` 待人工审批） |
| `writeups:read` | `ctftutor_export_writeup` | 只读（已完成任务 writeup，不含 flag/token） |

> 缺少对应 scope 时返回 JSON-RPC 错误码 `-32003`（`scope 不足`）；访问非本人权限任务返回 `isError: true` 且文本固定为 `任务不存在`。

---

## 3. JSON-RPC 调用示例

### 3.1 握手与拉取工具清单

```bash
curl -sS -X POST http://127.0.0.1:9787/api/platform/mcp \
  -H "Authorization: Bearer ctfg_YOUR_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

### 3.2 读取题面与已释放提示

```bash
curl -sS -X POST http://127.0.0.1:9787/api/platform/mcp \
  -H "Authorization: Bearer ctfg_YOUR_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ctftutor_get_challenge","arguments":{"task_id":101}}}'

curl -sS -X POST http://127.0.0.1:9787/api/platform/mcp \
  -H "Authorization: Bearer ctfg_YOUR_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ctftutor_get_hint","arguments":{"task_id":101}}}'
```

### 3.3 提议 Flag 候选（仅落 `state=intent`）

```bash
curl -sS -X POST http://127.0.0.1:9787/api/platform/mcp \
  -H "Authorization: Bearer ctfg_YOUR_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ctftutor_submit_flag","arguments":{"task_id":101,"flag":"flag{example_candidate}"}}}'
```

返回示例（不包含明文 flag，亦不返回 `approved`/`correct`）：

```json
{
  "jsonrpc": "2.0",
  "id": 4,
  "result": {
    "content": [
      {
        "type": "text",
        "text": "{\"intent_id\":12,\"message\":\"已登记平台提交候选，等待人工审批\",\"state\":\"intent\"}"
      }
    ],
    "isError": false
  }
}
```

---

## 4. 对话接入模板（Dialog-Prompt，适用于不支持原生 MCP 的智能体）

将以下模板直接粘贴为外部智能体的 System Prompt 或首轮指令（替换占位符 `<BASE_URL>` 与 `<TASK_ID>`）：

```markdown
你正在协助解决 CTFTutor 平台上的 CTF 题目（任务 ID: <TASK_ID>）。
请遵守以下协作协议：
1. 信息读取：调用 POST <BASE_URL>/api/platform/mcp（Bearer 令牌来自环境变量 CTFTUTOR_GRANT_TOKEN，严禁在回复中打印令牌明文），先用 `ctftutor_get_challenge` 获取题面与靶机地址，再用 `ctftutor_get_hint` 查看已释放提示。
2. 范围约束：仅对题面给出的授权靶机（或本地 127.0.0.1 / 已登记沙箱）执行探测，禁止越界扫描其他主机。
3. 候选提议：当你通过可复现步骤拿到疑似 flag 时，调用 `ctftutor_submit_flag`（参数 `task_id` 与 `flag`）提交为 `state=intent` 候选；不要声称已通过平台验证，也不要直接请求外部 CTF 平台提交接口。
4. 复盘输出：每次关键发现后给出简洁的可复现命令与结论，等待人类操作员审批或进一步指示。
```
