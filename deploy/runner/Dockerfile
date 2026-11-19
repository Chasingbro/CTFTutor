# 隔离评测 runner：在 ctftutor:local 之上补 Node 与本地 CLI 客户端。
# 客户端登录态由 compose/run 以只读方式挂载到 /mnt/*，入口脚本复制进容器自身
# 文件系统；宿主文件不被容器改写。
FROM ctftutor:local

USER root
ENV DEBIAN_FRONTEND=noninteractive

# claude-code 版本与宿主一致，减少行为差异；第三方模型名在本版本只产生
# stderr 警告（unrecognized_model），不影响请求。
ARG CLAUDE_CODE_VERSION=2.1.326
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl gnupg git \
    && curl -fsSL https://deb.nodesource.com/setup_22.x | bash - \
    && apt-get install -y --no-install-recommends nodejs \
    && npm install -g --no-audit --no-fund \
        --registry=https://registry.npmmirror.com \
        "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
        @earendil-works/pi-coding-agent \
    && npm cache clean --force \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/*

COPY deploy/runner/entry.sh /usr/local/bin/runner-entry.sh
# Claude Code 拒绝 root 使用 --dangerously-skip-permissions，因此服务与 CLI 都以
# 普通用户运行；/app/data 归该用户，客户端配置从 /mnt 只读复制到 $HOME。
RUN chmod +x /usr/local/bin/runner-entry.sh \
    && useradd -m -u 10001 runner \
    && mkdir -p /app/data \
    && chown -R runner:runner /app
USER runner

ENTRYPOINT ["/usr/local/bin/runner-entry.sh"]
