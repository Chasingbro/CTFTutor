# syntax=docker/dockerfile:1
# U6 隔离 Worker 镜像：基础工具链沿用 node:22-bookworm，并带上固定的 guest worker
# 二进制 /opt/ctftutor/ctftutor-worker（容器与 VM 共用同一路径与版本）。
# 资源上限、网络与硬化参数仍由执行器在 docker create/SSH 时注入，不固化在镜像里；
# 镜像内不含管理 socket、平台凭据或宿主客户端配置。

# ---------- 固定 worker 二进制 ----------
# 只取 cmd/ctftutor-worker 的依赖闭包（executor + worker），不把 server/db/web 带进
# 构建阶段；go.mod 的 replace 指向本地 norma 副本，下载前必须先有 third_party/。
FROM golang:1.26 AS worker-builder
WORKDIR /src
COPY go.mod go.sum ./
COPY third_party/ third_party/
RUN go mod download
COPY cmd/ctftutor-worker/ cmd/ctftutor-worker/
COPY executor/ executor/
COPY worker/ worker/
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
      -ldflags "-s -w -buildid=" -o /out/ctftutor-worker ./cmd/ctftutor-worker

# ---------- 运行时 ----------
FROM node:22-bookworm

ARG WORKER_UID=10001
ARG WORKER_GID=10001

RUN groupadd --gid "${WORKER_GID}" worker \
 && useradd --uid "${WORKER_UID}" --gid "${WORKER_GID}" --no-create-home \
      --shell /usr/sbin/nologin worker \
 && install -d -o "${WORKER_UID}" -g "${WORKER_GID}" \
      /workspace /workspace/work /workspace/artifacts

# 固定二进制：root 拥有、其余只读但可执行；运行进度由执行器只读挂载根约束。
COPY --from=worker-builder /out/ctftutor-worker /opt/ctftutor/ctftutor-worker
RUN chown 0:0 /opt/ctftutor/ctftutor-worker \
 && chmod 0555 /opt/ctftutor/ctftutor-worker

ENV HOME=/workspace \
    NODE_ENV=production

USER ${WORKER_UID}:${WORKER_GID}
WORKDIR /workspace

# 执行器以 --entrypoint 覆盖启动方式；单独启动只做 stdio supervisor 自检
# （缺 CTF_WORKER_* env 时以 2 退出，不执行任何真实任务）。
CMD ["/opt/ctftutor/ctftutor-worker"]
