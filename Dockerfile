# syntax=docker/dockerfile:1
#
# 自建镜像（去上游计划 P0-T2/T3）：前端与 Go 都在镜像内编译。默认构建
# ctf-toolbox-slim（Web/Pwn + 浏览器 + 基础逆向）；ctf-toolbox 为完整
# 取证/Java 逆向工具链。只构 linux/amd64，不依赖上游预编译二进制。
#
# 基础镜像：本机 Docker Hub 直连会被重置，构建前经 docker.1ms.run 预拉并重打 tag：
#   docker pull docker.1ms.run/library/node:22-bookworm   && docker tag docker.1ms.run/library/node:22-bookworm node:22-bookworm
#   docker pull docker.1ms.run/library/golang:1.26        && docker tag docker.1ms.run/library/golang:1.26 golang:1.26
#   docker pull docker.1ms.run/library/python:3.12-slim-bookworm && docker tag docker.1ms.run/library/python:3.12-slim-bookworm python:3.12-slim-bookworm
# GitHub 资产构建期需注入代理（Docker Desktop 用 host.docker.internal）：
#   docker compose build --build-arg HTTPS_PROXY=http://host.docker.internal:7897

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

# ---------- 运行时基础（slim 与 full 共用） ----------
FROM node:22-bookworm AS node-dist

FROM python:3.12-slim-bookworm AS runtime-base
ARG HTTP_PROXY
ARG HTTPS_PROXY
# 国内镜像源直连，不走代理；npm/GitHub/Playwright 走注入的代理
ENV NO_PROXY=mirrors.aliyun.com,registry.npmmirror.com,npmmirror.com,pypi.tuna.tsinghua.edu.cn,localhost,127.0.0.1
ENV DEBIAN_FRONTEND=noninteractive
# apt 换阿里云源（bookworm deb822 格式）；清华源在 Docker 网络内偶发 502。
RUN sed -i 's|deb.debian.org|mirrors.aliyun.com|g' /etc/apt/sources.list.d/debian.sources \
    && printf 'Acquire::ForceIPv4 "true";\nAcquire::Retries "5";\n' > /etc/apt/apt.conf.d/99ctftutor

# 1. 基础工具 + 网络/Web/Pwn 工具合并为单次 apt 更新。
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
      ca-certificates ripgrep curl wget vim git jq unzip xz-utils \
      dnsutils iputils-ping netcat-openbsd inetutils-telnet whois nmap \
      file binutils gdb wabt binwalk \
    && rm -rf /var/lib/apt/lists/*

# 2. Python CTF 核心库（slim 也保留）
RUN pip install --no-cache-dir -i https://pypi.tuna.tsinghua.edu.cn/simple \
      pwntools==4.15.1 pycryptodome==4.5.0 gmpy2==2.3.2

# 3. Node 22 从官方镜像复制，避免 NodeSource 再触发一次 apt 全量索引。
COPY --from=node-dist /usr/local/bin/node /usr/local/bin/node
COPY --from=node-dist /usr/local/bin/npm /usr/local/bin/npm
COPY --from=node-dist /usr/local/bin/npx /usr/local/bin/npx
COPY --from=node-dist /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN node --version && npm --version

# 5. Playwright 三件套（版本钉死）+ chromium 预装；Web CTF 浏览器自动化依赖它。
ENV PLAYWRIGHT_DOWNLOAD_HOST=https://npmmirror.com/mirrors/playwright/
ENV PLAYWRIGHT_DOWNLOAD_CONNECTION_TIMEOUT=180000
RUN npm install -g --registry=https://registry.npmmirror.com \
      @playwright/mcp@0.0.85 @playwright/cli@0.1.24 playwright@1.65.1 \
    && playwright-cli --help \
    && (ok=0; for i in 1 2 3 4 5; do if playwright install --with-deps chromium; then ok=1; break; fi; echo "playwright install retry $i"; sleep 5; done; [ "$ok" = 1 ]) \
    && playwright install --list \
    && rm -rf /var/lib/apt/lists/*

# 6. rizin / upx：bookworm 仓库无此二包，走 GitHub release 静态包。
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

# 7. @playwright/mcp 0.0.85 默认找 chrome-for-testing（chromium-1254），
#    与 playwright@1.65.1 自带的 chromium-1255 不同版；按 MCP 自身版本补装。
RUN npx -y @playwright/mcp install-browser chrome-for-testing

# 8. 二进制与守护脚本；slim 与 full 共用。
WORKDIR /app
COPY --from=go-builder /out/ctftutor /app/ctftutor
COPY start.sh /app/start.sh
RUN chmod +x /app/ctftutor /app/start.sh
COPY skills/ /app/skills/

VOLUME ["/app/data"]
EXPOSE 8787 8788
ARG VER=dev
ARG GIT_SHA=unknown
LABEL org.opencontainers.image.title="ctftutor" \
      org.opencontainers.image.version="${VER}" \
      org.opencontainers.image.revision="${GIT_SHA}" \
      org.opencontainers.image.source="https://github.com/Chasingbro/CTFTutor"
ENTRYPOINT ["/app/start.sh"]
CMD ["-addr", ":8787", "-proxy", ":8788"]

# ---------- 默认精简镜像：Web/Pwn、Python、浏览器与基础逆向 ----------
FROM runtime-base AS ctf-toolbox-slim

# ---------- 完整工具链镜像：在 slim 上补取证、Java 逆向与 Ghidra ----------
FROM ctf-toolbox-slim AS ctf-toolbox
ARG HTTP_PROXY
ARG HTTPS_PROXY
# tshark 的 debconf 提问会卡住非交互构建；JDK 供 Ghidra/jadx 使用。
RUN echo "wireshark-common wireshark-common/install-setuid boolean false" | debconf-set-selections \
    && apt-get update && apt-get install -y --no-install-recommends \
      tshark sleuthkit testdisk fdisk parted openjdk-17-jdk-headless build-essential \
    && rm -rf /var/lib/apt/lists/*

# 9. Python 取证/反编译扩展（完整镜像独有）
RUN pip install --no-cache-dir -i https://pypi.tuna.tsinghua.edu.cn/simple \
      decompyle3==3.9.3 volatility3==2.28.2

# 10. Ghidra / jadx（GitHub release，版本钉死；仅完整镜像）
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
