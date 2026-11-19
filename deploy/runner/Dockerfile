# 隔离评测 runner：在 ctftutor:local 之上补 Node 与本地 CLI 客户端。
# 客户端登录态由 compose/run 以只读方式挂载到 /mnt/*，入口脚本复制进容器自身
# 文件系统；宿主文件不被容器改写。
FROM ctftutor:local

USER root
ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl gnupg git \
    && curl -fsSL https://deb.nodesource.com/setup_22.x | bash - \
    && apt-get install -y --no-install-recommends nodejs \
    && npm install -g --no-audit --no-fund \
        --registry=https://registry.npmmirror.com \
        @anthropic-ai/claude-code \
        @earendil-works/pi-coding-agent \
    && npm cache clean --force \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/*

COPY deploy/runner/entry.sh /usr/local/bin/runner-entry.sh
RUN chmod +x /usr/local/bin/runner-entry.sh

ENTRYPOINT ["/usr/local/bin/runner-entry.sh"]
