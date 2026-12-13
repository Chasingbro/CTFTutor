# syntax=docker/dockerfile:1
# Arena Harness 托管（hosted_agent）用的 worker 镜像：工具链底座 + 固定的
# ctftutor-worker 二进制。运行契约见 docs/arena-image-contract.md。
#
# 底座沿用冻结的 ctf-toolbox-slim（与平台任务容器同一份工具链），所以镜像里带
# shell / nmap / gdb / python / Playwright 等解题工具；平台托管运行时没有通用外网，
# 解题只能用镜像内已有的工具。
# 镜像内不含管理 socket、平台凭据或宿主配置；attempt token 只经平台注入的进程环境进入。

ARG BASE=ctf-toolbox-slim:stage-20261204
FROM ${BASE}

# 二进制 root 拥有、其余只读可执行；解题工具的工作目录给一个可写位置。
COPY --chown=0:0 ctftutor-worker /opt/arena/ctftutor-worker
RUN chmod 0555 /opt/arena/ctftutor-worker \
 && install -d -m 0777 /workspace

# 离线知识库：技能 playbook 与静态语料只读进镜像，solver 的 search_local_kb 双源检索。
COPY --chown=0:0 skills/ /opt/arena/skills/
COPY --chown=0:0 kb-corpus/ /opt/arena/kb-corpus/
RUN chmod -R a+rX /opt/arena/skills /opt/arena/kb-corpus

WORKDIR /workspace
ENTRYPOINT ["/opt/arena/ctftutor-worker"]
