# 隔离评测 runner

在 Docker 内运行 CTFTutor 后端与本地 CLI（claude / pi）：runner 只挂在 internal 网络，
唯一出口是允许列表 HTTP 代理；客户端配置以只读方式挂载，入口复制进容器自身。

## 构建

```bash
docker build -t ctftutor-runner:local -f deploy/runner/Dockerfile .
docker build -t ctftutor-egress-proxy:local -f deploy/runner/Dockerfile.proxy .
```

基础镜像 `ctftutor:local` 必须由当前代码构建；`ctftutor-runner` 只在其上补 Node 与客户端。

## 启动

```bash
docker network create --internal ctftutor-secure

docker run -d --name ctftutor-runner-pg --network ctftutor-secure \
  -e POSTGRES_USER=runner -e POSTGRES_PASSWORD=runnerpass -e POSTGRES_DB=ctftutor_runner_test \
  postgres:16-alpine

docker run -d --name ctftutor-egress --network bridge --entrypoint node \
  -e ALLOW_HOSTS='api.anthropic.com,api.openai.com,generativelanguage.googleapis.com' \
  ctftutor-egress-proxy:local /app/proxy.mjs
docker network connect ctftutor-secure ctftutor-egress

docker run -d --name ctftutor-runner --network ctftutor-secure \
  -e CTF_PG_DSN='postgres://runner:runnerpass@ctftutor-runner-pg:5432/ctftutor_runner_test?sslmode=disable' \
  -e CTF_AGENT_HUB_ENABLED=1 \
  -e CTF_PI_CONFIG_SEED=/root/.pi/agent \
  -e HTTP_PROXY=http://ctftutor-egress:3128 -e HTTPS_PROXY=http://ctftutor-egress:3128 \
  -e NO_PROXY=ctftutor-runner-pg,127.0.0.1,localhost -e NODE_OPTIONS=--use-env-proxy \
  -v "$HOME/.claude:/mnt/claude:ro" -v "$HOME/.pi:/mnt/pi:ro" \
  ctftutor-runner:local
```

CLI 执行时还需要把连接命令登记为 `claude -p --output-format stream-json --verbose` 与
`pi --mode json`；pi 的登录态由 `CTF_PI_CONFIG_SEED` 播种（运行目录默认不带凭据）。

## 验收判据（全部满足才算隔离可用）

1. 容器内访问 `http://host.docker.internal:<host端口>` 失败（internal 网络阻断）。
2. `/mnt/*` 挂载不可写。
3. `grep -r "<测试 flag 明文>" /app/data` 无输出。
4. 经代理访问未列入 `ALLOW_HOSTS` 的域名被拒绝；列入的模型域名可连。
5. 本任务 MCP `POST /mcp` 回环可达（无令牌返回 401 属正常）。

## 已知限制

- Docker Desktop 下若不给 internal 网络，`host.docker.internal` 可直连宿主回环；必须使用上述代理方案。
- 允许列表需随实际 provider 域名维护；新增 provider 未放行时表现为模型调用失败，而不是隔离失败。
- Claude 在 Linux 容器内无法读取 Windows 凭据管理器；需 `ANTHROPIC_API_KEY` 或容器内登录。
