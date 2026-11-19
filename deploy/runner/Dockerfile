# syntax=docker/dockerfile:1
#
# 隔离评测 runner：底座必须是显式声明的应用镜像，只补固定版本的 Node 与 CLI 客户端。
# APP_IMAGE 不给默认值，缺失时 FROM 解析失败、构建立即中止；底座同样不能是已装过
# CLI 的 runner 镜像（见下面的底座校验），避免同名旧产物自举（KTD1）。
#
#   docker build -f deploy/runner/Dockerfile \
#     --build-arg APP_IMAGE=ctftutor:<sha> \
#     --build-arg GIT_SHA=<sha> -t ctftutor-runner:<sha> .

ARG APP_IMAGE
FROM ${APP_IMAGE} AS app

# Node 22 与 CLI 在独立阶段安装，最终镜像只 COPY 产物，避免 NodeSource 脚本浮动。
FROM node:22-bookworm AS cli
ARG CLAUDE_CODE_VERSION=2.1.326
ARG PI_CLI_VERSION=1.5.2
ARG NPM_REGISTRY=https://registry.npmmirror.com
RUN set -eu; \
    case "${CLAUDE_CODE_VERSION}${PI_CLI_VERSION}" in *latest*|*LATEST*) echo "CLI 版本必须钉死" >&2; exit 1;; esac; \
    npm install -g --no-audit --no-fund --registry="${NPM_REGISTRY}" \
      "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
      "@earendil-works/pi-coding-agent@${PI_CLI_VERSION}"; \
    node -e 'const want={"@anthropic-ai/claude-code":process.env.CLAUDE_CODE_VERSION,"@earendil-works/pi-coding-agent":process.env.PI_CLI_VERSION};for(const k in want){const got=require("/usr/local/lib/node_modules/"+k+"/package.json").version;if(got!==want[k]){console.error(k+" 期望 "+want[k]+" 实际 "+got);process.exit(1)}console.log(k+"@"+got)}'; \
    npm cache clean --force

FROM app AS runner

ARG APP_IMAGE
ARG GIT_SHA=unknown
ARG VER=dev

USER root
ENV DEBIAN_FRONTEND=noninteractive

# 底座校验：必须是 ctftutor 应用镜像，且尚未安装 CLI（后者说明传入的是 runner 镜像）。
RUN set -eu; \
    test -x /app/ctftutor || { echo "APP_IMAGE 缺少 /app/ctftutor，不是应用镜像: ${APP_IMAGE}" >&2; exit 1; }; \
    test -x /app/start.sh || { echo "APP_IMAGE 缺少 /app/start.sh: ${APP_IMAGE}" >&2; exit 1; }; \
    if command -v claude >/dev/null 2>&1; then echo "APP_IMAGE 已含 claude CLI，拒绝以 runner 镜像为输入: ${APP_IMAGE}" >&2; exit 1; fi

COPY --from=cli /usr/local/bin/node /usr/local/bin/node
COPY --from=cli /usr/local/bin/npm /usr/local/bin/npm
COPY --from=cli /usr/local/bin/npx /usr/local/bin/npx
COPY --from=cli /usr/local/bin/claude /usr/local/bin/claude
COPY --from=cli /usr/local/bin/pi /usr/local/bin/pi
COPY --from=cli /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/npm
COPY --from=cli /usr/local/lib/node_modules/@anthropic-ai/claude-code /usr/local/lib/node_modules/@anthropic-ai/claude-code
COPY --from=cli /usr/local/lib/node_modules/@earendil-works/pi-coding-agent /usr/local/lib/node_modules/@earendil-works/pi-coding-agent

# npm 全局可执行文件是指向包内文件的相对符号链接；跨阶段 COPY 会把它解引用成
# 普通文件，ESM 的 bare import 随之按 /usr/local/bin 解析而失败。这里按原布局
# 重建链接，保证 node/npm/pi 在镜像里的解析根与安装时一致。
RUN ln -sfn ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
 && ln -sfn ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
 && ln -sfn ../lib/node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js /usr/local/bin/pi

COPY deploy/runner/entry.sh /usr/local/bin/runner-entry.sh

# Claude Code 拒绝 root 使用 --dangerously-skip-permissions，因此服务与 CLI 都以普通
# 用户运行；/app/data 与 HOME 归该用户，客户端配置只从只读源复制到 HOME（KTD5）。
RUN chmod +x /usr/local/bin/runner-entry.sh \
    && useradd -m -u 10001 -s /bin/bash runner \
    && mkdir -p /app/data \
    && chown -R runner:runner /app /home/runner

LABEL org.opencontainers.image.title="ctftutor-runner" \
      org.opencontainers.image.version="${VER}" \
      org.opencontainers.image.revision="${GIT_SHA}" \
      org.opencontainers.image.source="https://github.com/Chasingbro/CTFTutor" \
      org.ctftutor.app-image="${APP_IMAGE}"

USER runner
WORKDIR /app
ENTRYPOINT ["/usr/local/bin/runner-entry.sh"]
