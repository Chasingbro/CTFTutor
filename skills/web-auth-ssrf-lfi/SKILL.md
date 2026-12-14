---
name: web-auth-ssrf-lfi
description: CTF 鉴权绕过（JWT/Session/OAuth）、SSRF 内网探测与任意文件读取/写入（LFI/路径穿越）排查 SOP。遇到 token 校验、内网请求或文件参数题面时使用。
---

# 鉴权绕过 / SSRF / 任意文件读写 Playbook

适用于 task_scope 登记靶机上的登录态与文件访问类题目。**只在授权范围内发包，禁止请求未登记地址。**

## 触发条件

- 出现三段式 JWT（`eyJ...`）、Session Cookie、OAuth 授权回调（`code` / `state` / `redirect_uri`）。
- 参数里出现 URL、回调地址、预览/抓取/截图类功能（SSRF 入口）。
- 参数里出现文件名、路径、模板名或语言标识（`file=`、`path=`、`page=`、`lang=`，LFI / 路径穿越入口）。

## 第一步：JWT 与会话鉴权绕过

1. 先拆 JWT 看清结构（不盲爆破）：

   ```bash
   python3 -c "import base64,json,sys;t=sys.argv[1].split('.');[print(json.dumps(json.loads(base64.urlsafe_b64decode(p+'='*(-len(p)%4))),ensure_ascii=False)) for p in t[:2]]" "<jwt>"
   ```

   关注 `alg`、`kid`、`jku`/`x5u`、`exp` 与角色声明。
2. 按判据分支：`alg=none`（改 alg 不签名）、弱密钥（用题面或源码里的密钥，不盲爆破）、`kid` 目录穿越或注入、`jku` 指向可控地址。
3. Session 类：确认 Cookie 是否可预测、是否缺 HttpOnly/SameSite、登录前后 session 是否固定。
4. OAuth：检查 `state` 是否校验、`redirect_uri` 是否可改到任意域、授权码是否可重放。

## 第二步：SSRF 内网探测

1. 先用无害回显确认参数确实由服务端发起请求：对比「不可达地址」与「可控回显点」的响应差异。
2. 确认协议白名单：除 `http://`/`https://` 外是否放行 `gopher://`、`dict://`、`file://`。
3. 端口探测只在授权网段内做，并发与超时收紧：

   ```bash
   ffuf -u 'http://<target>/fetch?url=http://127.0.0.1:FUZZ/' -w <portlist> -mc all -fs <baseline_size> -t 5 -timeout 5
   ```

4. 拿到内网响应后先记录「端口 + 响应特征」再判断服务类型，不要凭状态码下结论。

## 第三步：任意文件读取 / 写入

1. 先测最浅的路径穿越：`../../../../etc/passwd`，再试编码变形（`%2e%2e%2f`、双重编码、绝对路径、`file://`）。
2. 确认读取边界：能否读 `/proc/self/environ`、应用配置、源码备份；读到的内容必须落到 `record_fact`。
3. 写入类题目先确认写入目录是否可执行、是否有后缀白名单，再决定写配置、写日志还是写计划任务。

## 验证与常见坑

- 「响应变长」不是漏洞，必须拿到可复现的确定性内容（如 `/etc/passwd` 首行、内网服务 Banner）。
- 无回显场景不要误判为失败：改用时间差或带外回显确认，并写清判据。
- 常见坑：反向代理重写让路径穿越失效；改了 `alg` 但服务端仍按旧算法校验；SSRF 被 IP 黑名单或 DNS 重绑定拦住。
- 越权结论一律由探针裁决：所有「已绕过」都要走 `run_probe` / `submit_flag`。
