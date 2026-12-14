# 工具底座镜像 stage-20261214（P2-2）：在冻结的 stage-20261204 slim 上叠加
# CVE/渗透工具。旧 tag 不动；回滚 = 换回 BASE=ctf-toolbox-slim:stage-20261204。
# 计划：docs/plans/2026-12-14-retro-judge-skills-regression.md
#
# 构建（GitHub 资产注入宿主代理；apt 走底座现成的国内源直连）：
#   docker build -f deploy/toolbox/Dockerfile -t ctf-toolbox-slim:stage-20261214
#     --build-arg HTTPS_PROXY=http://host.docker.internal:7897 <空 context 目录>
# 冒烟（离线判据）：
#   node scripts/verify-toolbox-image.mjs ctf-toolbox-slim:stage-20261214
#
# 刻意不写 "# syntax=docker/dockerfile:1"：本文件不用高级语法，而该指令会让
# BuildKit 去 Docker Hub 拉前端镜像（本机直连会被重置）。

ARG BASE=ctf-toolbox-slim:stage-20261204
FROM ${BASE}

ARG HTTP_PROXY
ARG HTTPS_PROXY
ENV DEBIAN_FRONTEND=noninteractive

# 1. apt：sqlmap / checksec / jq（bookworm 仓库已有；jq 底座本就有，装一次保底）
RUN apt-get update \
    && apt-get install -y --no-install-recommends sqlmap checksec jq \
    && rm -rf /var/lib/apt/lists/*

# 2. nuclei + ffuf：GitHub release 静态包，版本钉死。
#    nuclei 真身放 nuclei-bin，/usr/local/bin/nuclei 换成强制 -duc 的薄封装：
#    离线靶场里任何调用都不会触发模板联网更新（调用方自己带 -duc 也照样透传）。
ARG NUCLEI_VERSION=3.11.1
ARG FFUF_VERSION=2.3.0
RUN set -eux; \
    curl -fsSL --http1.1 --retry 10 --retry-delay 5 --retry-all-errors -o /tmp/nuclei.zip \
      "https://github.com/projectdiscovery/nuclei/releases/download/v${NUCLEI_VERSION}/nuclei_${NUCLEI_VERSION}_linux_amd64.zip"; \
    unzip -q -o /tmp/nuclei.zip -d /tmp/nuclei; \
    install -m 0755 "$(find /tmp/nuclei -maxdepth 1 -type f -name nuclei | head -1)" /usr/local/bin/nuclei-bin; \
    rm -rf /tmp/nuclei /tmp/nuclei.zip; \
    printf '#!/bin/sh\nfor a in "$@"; do\n  case "$a" in -duc|-disable-update-check) exec /usr/local/bin/nuclei-bin "$@";; esac\ndone\nexec /usr/local/bin/nuclei-bin -duc "$@"\n' > /usr/local/bin/nuclei; \
    chmod 0755 /usr/local/bin/nuclei; \
    curl -fsSL --http1.1 --retry 10 --retry-delay 5 --retry-all-errors -o /tmp/ffuf.tar.gz \
      "https://github.com/ffuf/ffuf/releases/download/v${FFUF_VERSION}/ffuf_${FFUF_VERSION}_linux_amd64.tar.gz"; \
    mkdir -p /tmp/ffuf && tar -xzf /tmp/ffuf.tar.gz -C /tmp/ffuf; \
    install -m 0755 "$(find /tmp/ffuf -type f -name ffuf | head -1)" /usr/local/bin/ffuf; \
    rm -rf /tmp/ffuf /tmp/ffuf.tar.gz; \
    nuclei -version; ffuf -V

# 3. nuclei 模板：v10.x 起仓库改为「协议优先」布局（CVE 在 http/cves、code/cves …）。
#    只保留精选子集（http 的 cves/exposed-panels/misconfiguration + 各协议 cves + helpers），
#    其余全删以控体积、去噪声；helpers 是部分模板的依赖，删掉会让模板加载报错。
#    另建三个顶层软链（cves / exposed-panels / misconfiguration）指向 http/ 下同名目录，
#    让既有技能与冒烟脚本里的 /opt/nuclei-templates/<类>/ 路径继续可用。
ARG NUCLEI_TEMPLATES_VERSION=10.5.4
RUN set -eux; \
    url="https://github.com/projectdiscovery/nuclei-templates/archive/refs/tags/v${NUCLEI_TEMPLATES_VERSION}.tar.gz"; \
    ok=0; \
    for i in 1 2 3 4 5 6; do \
      if curl -fsSL --http1.1 --retry 3 --retry-delay 5 --retry-all-errors -C - -o /tmp/nt.tar.gz "$url"; then ok=1; break; fi; \
      echo "proxy attempt $i failed"; sleep 15; \
    done; \
    if [ "$ok" != 1 ]; then \
      rm -f /tmp/nt.tar.gz; \
      for i in 1 2 3 4; do \
        if env -u HTTPS_PROXY -u https_proxy -u HTTP_PROXY -u http_proxy \
             curl -fsSL --http1.1 --retry 3 --retry-delay 5 --retry-all-errors -o /tmp/nt.tar.gz "$url"; then ok=1; break; fi; \
        echo "direct attempt $i failed"; sleep 15; \
      done; \
    fi; \
    [ "$ok" = 1 ]; \
    tar -tzf /tmp/nt.tar.gz >/dev/null; \
    mkdir -p /tmp/nt /opt/nuclei-templates; \
    tar -xzf /tmp/nt.tar.gz -C /tmp/nt; \
    src="$(find /tmp/nt -maxdepth 1 -type d -name 'nuclei-templates-*' | head -1)"; \
    for d in http/cves http/exposed-panels http/misconfiguration \
             code/cves dast/cves headless/cves javascript/cves network/cves \
             websocket/cves cloud/kubernetes/cves http/javascript/cves helpers; do \
      if [ -d "$src/$d" ]; then \
        mkdir -p "/opt/nuclei-templates/$(dirname "$d")"; \
        cp -r "$src/$d" "/opt/nuclei-templates/$(dirname "$d")/"; \
      fi; \
    done; \
    ln -sfn http/cves /opt/nuclei-templates/cves; \
    ln -sfn http/exposed-panels /opt/nuclei-templates/exposed-panels; \
    ln -sfn http/misconfiguration /opt/nuclei-templates/misconfiguration; \
    rm -rf /tmp/nt /tmp/nt.tar.gz; \
    ln -sfn /opt/nuclei-templates /root/nuclei-templates; \
    find /opt/nuclei-templates -type f -name '*.yaml' | wc -l; \
    test -d /opt/nuclei-templates/cves

# 4. pwntools：镜像内关闭导入时的联网版本检查（离线靶场里既慢又吵）
RUN printf '[update]\ninterval=never\n' > /etc/pwn.conf && cat /etc/pwn.conf
