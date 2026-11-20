# syntax=docker/dockerfile:1
# U3 隔离 Worker 基础镜像：只提供 Node 运行时与固定工作区挂载点。
# 资源上限、网络与硬化参数由执行器在 docker create 时注入，不固化在镜像里；
# 镜像内不含管理 socket、平台凭据或宿主客户端配置。
#
# 构建前需本机已有 node:22-bookworm；构建不访问 Docker Hub 之外的资源。
FROM node:22-bookworm

ARG WORKER_UID=10001
ARG WORKER_GID=10001

RUN groupadd --gid "${WORKER_GID}" worker \
 && useradd --uid "${WORKER_UID}" --gid "${WORKER_GID}" --no-create-home \
      --shell /usr/sbin/nologin worker \
 && install -d -o "${WORKER_UID}" -g "${WORKER_GID}" \
      /workspace /workspace/work /workspace/artifacts

ENV HOME=/workspace \
    NODE_ENV=production

USER ${WORKER_UID}:${WORKER_GID}
WORKDIR /workspace

# 实际运行命令由 U6 的一次性运行载荷注入；单独启动只用于镜像自检。
CMD ["node", "--version"]
