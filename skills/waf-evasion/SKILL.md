---
name: waf-evasion
description: 应用层/网络层 WAF 渐进式绕过工作流：辨识 403/406/429 拦截层、分块/编码/Content-Type/TLS 指纹绕过与低频降噪，严禁高速硬撞触发封 IP。遇到请求被 WAF 拦截时使用。
---

# WAF 渐进式绕过 Playbook

**仅在 task_scope 登记的靶机/CTF 授权环境内测试。遇拦截先降噪识别，再逐层绕过；不对外部真实资产扫描。**

## 第一步：辨识拦截层

1. 用单个低频请求确认状态码与响应特征：

   ```bash
   curl -s -i http://TARGET/ | head -n 20
   ```

2. 归因拦截类型（记 fact）：
   - `403 Forbidden` / `406 Not Acceptable` + `Server: cloudflare` / `ModSecurity` / `SafeLine` / `雷池` / `安全狗`：应用层或网络层 WAF 规则拦截。
   - `429 Too Many Requests` / `Retry-After`：速率限制或临时封禁。
   - 直接断连/空响应：可能是 TLS 指纹或 IP 层拦截。
3. 一旦命中 WAF/限速信号，系统会自动推入 WAF 规避实战卡；按卡片优先级逐步尝试，不盲目换招。

## 第二步：请求层绕过（由浅入深）

1. **分块传输**：`Transfer-Encoding: chunked` 拆散完整恶意串破坏正则匹配，用 socket 精确拼 chunk 长度与 CRLF。
2. **混合编码**：单 URL → 双 URL → Unicode → HTML 实体 → 十六进制，仅编码触发拦截的关键字符，验证后端解码次数。
3. **Content-Type 切换**：在 `urlencoded` / `multipart` / `application/json` / `text/plain` 间切换，利用 WAF 与后端解析差异。
4. **HPP 与方法覆盖**：重复同名参数（`?id=1&id=payload`）利用前后端取参差异；试 `X-HTTP-Method-Override` 改变方法语义。

## 第三步：TLS 指纹与浏览器仿真

普通 curl 被 403/Cloudflare/雷池拦截时，常是 JA3/TLS 指纹暴露：

```bash
python3 -c "from curl_cffi import requests; print(requests.get('http://TARGET/', impersonate='chrome').status_code)"
```

- 用 `curl_cffi` 的 `impersonate` 模拟 chrome/safari 指纹，并补齐 UA、Accept-Language、Referer。
- 复用同一会话 Cookie；仍被拦时改用 Playwright 等真实浏览器。
- 只改 User-Agent 不改 TLS 指纹通常无效。

## 第四步：低频降噪，避免封 IP

- 遇 `429` 立即降速：`ffuf -rate 5 -p 0.2 -t 1`，必要时单线程；观察 429 比例偏高继续降速或等 `Retry-After`。
- 随机化 UA / `X-Forwarded-For` 分散特征，但保持请求量低频。
- 记录已请求路径与状态码，避免对同一限速面重复撞。
- **反模式**：遇 403/429 仍高速全字典硬撞，会触发长期封 IP、任务直接失败。

## 验证标准

- 同一 payload 响应码从 403/406/429 变为后端业务响应，且后端按预期处理参数。
- 绕过只针对当前授权目标；拿到 Flag/证据后停止扫描，记录有效绕法与拦截层特征。
