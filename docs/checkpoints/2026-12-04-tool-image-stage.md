# 阶段工具镜像快照（2026-12-04）

> 这是本轮阶段的冻结工具镜像。后续应用开发使用 `./dev.sh`；不要重建本镜像，直到明确进入下一阶段。

## 镜像

| 用途 | 标签 | 镜像 ID | 大小 |
|---|---|---|---|
| 默认 slim | `ctf-toolbox-slim:stage-20261204` | `sha256:9a4766444ad435fb6ce3f3204917f785fba4017f966f61e9dcdccad1f6df9eb2` | 4.82GB |
| 完整工具链 | `ctf-toolbox:stage-20261204` | `sha256:1b316479dbf049a9ae79522a33c3ed04cd489f96a737e23ba2440f50aed630d9` | 7.47GB |

源码修订：`a88fb00a98bddf3d48fb62daeabb25bef563f65c`。`ctf-toolbox-slim:local` 指向同一 slim 镜像 ID。

## 内容边界

slim 保留 Node 20、Playwright/Chromium、nmap、gdb、binutils、pwntools、pycryptodome、gmpy2、rizin、upx、binwalk、wabt 与 CTF skills；移除了 Ghidra、jadx、JDK、tshark/wireshark、sleuthkit、testdisk、fdisk/parted 及编译工具链。完整版仍保留这些取证与 Java 逆向工具。

## 验收证据

- 隔离 compose project + 临时数据目录/数据库卷启动，`/api/health` 返回 `{"ok":true}`。
- 退役表为空；`assets`、`findings`、`task_scope`、`review_notification_channels`、`intercept_rules`、`intercept_pending` 存在；`tasks.mode` 默认 `solve`，CHECK 仅 solve/coach。
- owner 初始化与登录成功；`/api/tasks`、`/api/intercept/rules` 返回 200；`/api/traffic`、`/api/asset-intercept/rules`、`/api/tasks/1/intercept-rules` 返回 404。
- `nmap`、`gdb`、`python3 -c import pwn,Crypto,gmpy2`、`rizin`、`upx`、`binwalk`、`playwright`、`playwright-cli` 通过；`tshark`、`java`、`ghidraRun`、`jadx`、`fls`、`photorec`、`testdisk` 不存在。
- 镜像 skills 仅 `ctf-*` 与 `playwright-cli`；启动日志无 schema/seed/panic/fatal 错误。

## 构建方式与限制

2026-12-04 的 Docker 网络对 Debian 主包索引持续低速（约 1–16KB/s），从零 `docker build` 无法在合理时间完成。slim 镜像由已验收的完整镜像删除重型工具后展平生成；Dockerfile 的 `ctf-toolbox-slim` / `ctf-toolbox` 双 target 已保留，网络恢复后可重新做干净构建并复用本快照的验收判据。

## 使用约定

- 应用开发：`./dev.sh`；前端/后端改动走开发栈，不重启或重建工具镜像。
- 需要容器运行：`CTF_APP_IMAGE=ctf-toolbox-slim:stage-20261204`；完整工具链用 `ctf-toolbox:stage-20261204`。
- 验收前保留镜像 ID；不要执行 `docker image prune` 删除该标签。
