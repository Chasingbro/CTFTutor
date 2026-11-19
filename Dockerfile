# syntax=docker/dockerfile:1
#
# 自建镜像（去上游计划 P0-T2/T3）：前端与 Go 都在镜像内编译，runtime 带全量
# CTF 工具链。只构 linux/amd64，不再依赖上游 release 的预编译二进制。
#
# 基础镜像：本机 Docker Hub 直连会被重置，构建前经 docker.1ms.run 预拉并重打 tag：
#   docker pull docker.1ms.run/library/node:22-bookworm   && docker tag docker.1ms.run/library/node:22-bookworm node:22-bookworm
#   docker pull docker.1ms.run/library/golang:1.26        && docker tag docker.1ms.run/library/golang:1.26 golang:1.26
#   docker pull docker.1ms.run/library/python:3.12-slim-bookworm && docker tag docker.1ms.run/library/python:3.12-slim-bookworm python:3.12-slim-bookworm
# GitHub 资产（Ghidra/jadx）构建期需注入代理（Docker Desktop 用 host.docker.internal）：
#   docker compose build --build-arg HTTP_PROXY=http://host.docker.internal:7897 --build-arg HTTPS_PROXY=http://host.docker.internal:7897

# ---------- 前端静态导出 ----------
FROM node:22-bookworm AS web-builder
WORKDIR /src/web
COPY web/package*.json ./
RUN npm ci --registry=https://registry.npmmirror.com --no-audit --no-fund
COPY web/ ./
RUN NEXT_EXPORT=1 npm run build:static

# ---------- Go 单二进制（内嵌前端） ----------
FROM golang:1.26 AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
# replace 指向本地副本，go mod download 前必须先有 third_party/norma/go.mod
COPY third_party/ third_party/
RUN go mod download
COPY . .
COPY --from=web-builder /src/web/out server/webui/dist
ARG VER=dev
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -tags embedui -trimpath \
      -ldflags "-s -w -buildid= -X main.version=${VER}" -o /out/ctftutor ./cmd/ctftutor

# ---------- 运行时 ----------
FROM python:3.12-slim-bookworm AS runtime
ARG HTTP_PROXY
ARG HTTPS_PROXY
# 发布身份：VER 为人读版本串，GIT_SHA 为构建时源码修订，两者都写入 OCI labels，
# 便于 scripts/build-runner-release.sh 出的清单回溯到具体提交（KTD2）。
ARG VER=dev
ARG GIT_SHA=unknown
LABEL org.opencontainers.image.title="ctftutor" \
      org.opencontainers.image.version="${VER}" \
      org.opencontainers.image.revision="${GIT_SHA}" \
      org.opencontainers.image.source="https://github.com/Chasingbro/CTFTutor"
# 国内镜像源直连，不走代理；NodeSource/GitHub 走注入的代理
ENV NO_PROXY=mirrors.tuna.tsinghua.edu.cn,registry.npmmirror.com,npmmirror.com,pypi.tuna.tsinghua.edu.cn,localhost,127.0.0.1
ENV DEBIAN_FRONTEND=noninteractive
# apt 换清华源（bookworm deb822 格式）
RUN sed -i 's|deb.debian.org|mirrors.tuna.tsinghua.edu.cn|g' /etc/apt/sources.list.d/debian.sources

# 1. 基础工具
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates ripgrep curl wget vim git jq unzip xz-utils \
    && rm -rf /var/lib/apt/lists/*

# 2. recon 常备件
RUN apt-get update && apt-get install -y --no-install-recommends \
      dnsutils iputils-ping netcat-openbsd inetutils-telnet whois nmap \
    && rm -rf /var/lib/apt/lists/*

# 3. 取证 / 逆向 / 二进制。tshark 的 debconf 提问会卡住非交互构建，先预置；
#    binwalk 走 apt（pypi 版在 py3.12 上不可靠）。upx/rizin 不在 bookworm 仓库
#    （main/contrib 均无），改走 GitHub release 静态包，见第 7b 层。
RUN echo "wireshark-common wireshark-common/install-setuid boolean false" | debconf-set-selections \
    && apt-get update && apt-get install -y --no-install-recommends \
      tshark sleuthkit testdisk gdb binutils file wabt fdisk parted \
      openjdk-17-jdk-headless build-essential binwalk \
    && rm -rf /var/lib/apt/lists/*

# 4. Node 20（bookworm 自带 apt nodejs 是 18，Playwright 要求 >=20）
RUN curl -fsSL https://deb.nodesource.com/setup_20.x | bash - \
    && apt-get install -y --no-install-recommends nodejs \
    && rm -rf /var/lib/apt/lists/*

# 5. Playwright 三件套（版本钉死，2026-11-18 取 latest 回填）+ chromium 预装。
#    浏览器二进制走 npmmirror；境外 CDN 偶发 TLS 中断，放宽超时并允许 5 次重试。
ENV PLAYWRIGHT_DOWNLOAD_HOST=https://npmmirror.com/mirrors/playwright/
ENV PLAYWRIGHT_DOWNLOAD_CONNECTION_TIMEOUT=180000
RUN npm install -g --registry=https://registry.npmmirror.com \
      @playwright/mcp@0.0.85 @playwright/cli@0.1.24 playwright@1.65.1 \
    && playwright-cli --help \
    && (ok=0; for i in 1 2 3 4 5; do if playwright install --with-deps chromium; then ok=1; break; fi; echo "playwright install retry $i"; sleep 5; done; [ "$ok" = 1 ]) \
    && playwright install --list \
    && rm -rf /var/lib/apt/lists/*

# 6. Python CTF 库（版本钉死；uncompyle6 在 py3.12 不可用，用 decompyle3）
RUN pip install --no-cache-dir -i https://pypi.tuna.tsinghua.edu.cn/simple \
      pwntools==4.15.1 pycryptodome==4.5.0 gmpy2==2.3.2 decompyle3==3.9.3 volatility3==2.28.2

# 7. Ghidra / jadx（GitHub release，版本钉死；需构建期代理）
#    代理长连接易断（HTTP/2 PROTOCOL_ERROR）：强制 HTTP/1.1 + 断点续传 + 全错误重试。
ARG GHIDRA_VERSION=12.2
ARG GHIDRA_DATE=20261016
ARG JADX_VERSION=1.5.6
RUN curl -fsSL --http1.1 -C - --retry 10 --retry-delay 5 --retry-all-errors -o /tmp/ghidra.zip \
      "https://github.com/NationalSecurityAgency/ghidra/releases/download/Ghidra_${GHIDRA_VERSION}_build/ghidra_${GHIDRA_VERSION}_PUBLIC_${GHIDRA_DATE}.zip" \
    && unzip -q /tmp/ghidra.zip -d /opt \
    && mv "/opt/ghidra_${GHIDRA_VERSION}_PUBLIC" /opt/ghidra \
    && rm /tmp/ghidra.zip \
    && curl -fsSL --http1.1 -C - --retry 10 --retry-delay 5 --retry-all-errors -o /tmp/jadx.zip \
      "https://github.com/skylot/jadx/releases/download/v${JADX_VERSION}/jadx-${JADX_VERSION}.zip" \
    && unzip -q /tmp/jadx.zip -d /opt/jadx \
    && rm /tmp/jadx.zip \
    && chmod +x /opt/jadx/bin/jadx /opt/ghidra/support/analyzeHeadless

# 7b. rizin / upx：bookworm 仓库（main/contrib）均无此二包，走 GitHub release
#     静态/预编译包，版本钉死；与 Ghidra/jadx 同走构建期代理。
ARG RIZIN_VERSION=0.9.1
ARG UPX_VERSION=5.3.0
RUN curl -fsSL --http1.1 -C - --retry 10 --retry-delay 5 --retry-all-errors -o /tmp/rizin.tar.xz \
      "https://github.com/rizinorg/rizin/releases/download/v${RIZIN_VERSION}/rizin-v${RIZIN_VERSION}-static-x86_64.tar.xz" \
    && mkdir -p /opt/rizin \
    && tar -xJf /tmp/rizin.tar.xz -C /opt/rizin \
    && rm /tmp/rizin.tar.xz \
    && ln -sf /opt/rizin/bin/* /usr/local/bin/ \
    && curl -fsSL --http1.1 -C - --retry 10 --retry-delay 5 --retry-all-errors -o /tmp/upx.tar.xz \
      "https://github.com/upx/upx/releases/download/v${UPX_VERSION}/upx-${UPX_VERSION}-amd64_linux.tar.xz" \
    && tar -xJf /tmp/upx.tar.xz -C /tmp \
    && install -m 0755 "/tmp/upx-${UPX_VERSION}-amd64_linux/upx" /usr/local/bin/upx \
    && rm -rf /tmp/upx.tar.xz "/tmp/upx-${UPX_VERSION}-amd64_linux" \
    && rizin -v && upx --version | head -1

# 7c. @playwright/mcp 0.0.85 默认找 chrome-for-testing（chromium-1254），
#     与 playwright@1.65.1 自带的 chromium-1255 不同版；按 MCP 自身版本补装。
RUN npx -y @playwright/mcp install-browser chrome-for-testing

# 8-9. 二进制与守护脚本（P0 阶段二进制名改为 ctftutor）。
#    start.sh 负责退出后按退出码重新拉起，并把 SIGTERM 转发给 ctftutor。
WORKDIR /app
COPY --from=go-builder /out/ctftutor /app/ctftutor
COPY start.sh /app/start.sh
RUN chmod +x /app/ctftutor /app/start.sh
COPY skills/ /app/skills/

# 10. data/（SQLite + jwt.key）持久化点
VOLUME ["/app/data"]
EXPOSE 8787 8788
ENTRYPOINT ["/app/start.sh"]
CMD ["-addr", ":8787", "-proxy", ":8788"]