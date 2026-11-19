# 隔离评测 runner

在 Docker 内运行 CTFTutor 后端与本地 CLI（claude / pi）：runner 只挂在 internal 网络，
唯一出口是允许列表 HTTP 代理；客户端配置以只读方式挂载，入口复制进容器自身。

## 构建

```bash
# 推荐：按源码 SHA 依次构建 应用 → runner → 出口组件，并写发布清单
scripts/build-runner-release.sh
# 或单独构建：APP_IMAGE 无默认值，缺失即失败
docker build -t ctftutor-runner:<sha> -f deploy/runner/Dockerfile --build-arg APP_IMAGE=ctftutor:<sha> .
docker build -t ctftutor-egress-proxy:<sha> -f deploy/runner/Dockerfile.proxy .
docker build -t ctftutor-model-forward:<sha> -f deploy/runner/Dockerfile.forwarder .
```

底座 `APP_IMAGE` 必须是从同一源码 SHA 构建的应用镜像；`ctftutor-runner` 只在其上补固定版本的 Node 与客户端。
验收编排见 `docker-compose.runner.yml`（独立 project，不再作为主栈 overlay）。

客户端配置改为 `CTF_CONFIG_SRC`（默认 `/mnt/client-config`）下的四个声明文件：
`claude/settings.json`、`claude/.claude.json`、`pi/agent/auth.json`、`pi/agent/settings.json`；
下面「启动」段的旧挂法和端口示例尚未同步，完整手册待发布验收（U6）重写。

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

### 本机 Magpie 作为模型出口（Claude 走 DeepSeek）

宿主 Claude 常把 `ANTHROPIC_BASE_URL` 指向本机 Magpie（`127.0.0.1:3425`）。容器里的
`127.0.0.1` 不是宿主，因此加一个只转发 3425 的转发器，而不是放开 host 回环：

```bash
docker build -t ctftutor-model-forward:local -f deploy/runner/Dockerfile.forwarder .
docker run -d --name ctftutor-model --network bridge \
  -e LISTEN_PORT=3425 -e UPSTREAM_HOST=host.docker.internal -e UPSTREAM_PORT=3425 \
  ctftutor-model-forward:local
docker network connect ctftutor-secure ctftutor-model
```

runner 增加 `-e CTF_CLAUDE_BASE_URL=http://ctftutor-model:3425`，并把
`ctftutor-model` 加入 `NO_PROXY`。入口只在容器内的 `settings.json` 副本上改写
`ANTHROPIC_BASE_URL`（宿主文件不动）；令牌仍来自同一份挂载配置。转发器只连
这一个端口，不接受任意目标。

**必须非 root 运行**：Claude Code 拒绝 root 使用 `--dangerously-skip-permissions`，
容器内以普通用户启动（镜像内 `useradd runner` + `USER runner`），`/app/data` 归该用户。
第三方模型名只会产生 `unrecognized_model` 的 stderr 警告，不影响实际请求。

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
