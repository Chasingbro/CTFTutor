# P1–P3 能力域补齐计划：云原生逃逸（Cloud）、白盒源码审计（Audit）与密码流量取证（Crypto/Forensics）（C1–C4）

状态：**C1–C4 全部落地并通过分层验收（`ctf-toolbox-cloud:local` 7/7 PASS、`ctf-toolbox-pentest:local` 28/28 PASS、`ctf-toolbox-binary:local` 12/12 PASS、82 张种子卡校验 0 错、`artex_test` PASS、`tsc --noEmit` 0 错误）**（2026-12-15）。
前置基线：`f3e4e41`（D1–D5 已落地 `ctf-toolbox-pentest:local` 22/22 PASS、`ctf-toolbox-binary:local` 12/12 PASS、多 Profile 热切与 10 分钟空闲 TTL 回收、`bg_run` 后台作业、隧道探活、WAF 规避及 58 张种子实战卡）。

## 目标与架构取舍

在 D1–D5 架构上一次性补齐剩余三大综合攻防能力域，同时**严控镜像数量，避免镜像膨胀**：

1. **三套专精镜像覆盖全部 6 大能力域**（全部共享 `ctf-toolbox-slim:stage-20261214` 底座层，落在 `E:\DockerData`）：
   - `ctf-toolbox-pentest:local`（现有升级）：Web + 内网横向 + WAF 规避 + **P2 白盒源码审计**（`ripgrep`、`fd`、离线规则扫描）+ **P3 轻量流量与密码取证**（`tshark`、`binwalk`、`exiftool`、`pycryptodome`、`gmpy2`、`sympy`、`scapy`）。
   - `ctf-toolbox-binary:local`（现有不动）：Pwn + Rev + Fuzzing（A+B）。
   - `ctf-toolbox-cloud:local`（**新建，P1 专属**）：`kubectl`、`crictl`、`cdk`（容器/K8s 逃逸评估工具）、`etcdctl`、`trivy`、`yq`、`boto3` + 离线云/K8s 枚举脚本。
2. **多 Profile 路由扩展至三域**：`pentest | binary | cloud`，复用 `EnsureBenchmarkWorkerContainerForProfile`、共享 VPN / `/work` 卷、引用计数 + 10 分钟空闲 TTL 回收、`activate_profile` 盘中热切与前端一键切换。
3. **合规边界（硬规则）**：全部云/K8s/审计/取证工具与实战卡严格限定在 `ScopeGuard` / `task_scope` 授权靶场内运行，不越界探测外部云租户或宿主机非目标网络。

---

## 分阶段实施计划（C1–C4）

### C1：工具镜像底座补齐与离线烟测（`cloud` 新建 + `pentest` 增量补齐）
- **文件落点**：
  - 新建 `deploy/toolbox/Dockerfile.cloud`（`ARG BASE=ctf-toolbox-slim:stage-20261214`）：
    - 静态二进制（走代理失败自动直连 `fetch()`）：`kubectl`、`cdk`（`cdk-team/CDK`）、`etcdctl`、`crictl`、`trivy`、`yq`。
    - Python：`boto3`、`kubernetes` 客户端（清华 PyPI 直连提速）。
    - 构建末自检 `kubectl version --client`、`cdk --help`、`etcdctl version`、`crictl --version`、`trivy --version`、`python3 -c "import boto3, kubernetes"`。
  - 更新 `deploy/toolbox/Dockerfile.pentest`（在现有层后增量追加，命中前面全部缓存）：
    - apt：`ripgrep`、`fd-find`、`tshark`（非交互 `wireshark-common`）、`binwalk`、`exiftool`、`libgmp-dev`。
    - pip（清华源直连）：`pycryptodome`、`gmpy2`、`sympy`、`scapy`。
  - 更新 `scripts/verify-toolbox-image.mjs`：
    - 新增 `--profile cloud`（7 项离线 `--network none` 校验：`kubectl`/`cdk`/`etcdctl`/`crictl`/`trivy`/`yq`/`boto3+kubernetes`）。
    - `--profile pentest` 增补 6 项离线校验（`rg`/`tshark`/`binwalk`/`pycryptodome`/`gmpy2+sympy`/`scapy` → 共 28 项）。
- **验收标准**：`ctf-toolbox-cloud:local`（7/7）与更新后的 `ctf-toolbox-pentest:local`（28/28，并重打 `ctf-toolbox-slim:local`）在 `--network none` 离线烟测 100% PASS。

### C2：`cloud` Profile 路由、容器热切与测试
- **文件落点**：
  - `server/benchmark_container.go`：新增 `ProfileCloud = "cloud"`、`CTF_TOOL_IMAGE_CLOUD`（默认 `ctf-toolbox-cloud:local`），`CleanupBenchmarkWorkerContainer` 清理列表加入 `ProfileCloud`。
  - `server/domain_profile.go`：
    - `NormalizeDomainProfile` 放行 `"cloud"`；
    - `InferChallengeProfile` 识别云/容器/K8s 特征（`k8s`/`kubernetes`/`docker.sock`/`container escape`/`容器逃逸`/`pod`/`serviceaccount`/`kubelet`/`etcd`/`169.254.169.254`/`imds`/`iam`/`s3`/`oss`/`harbor`/`helm`）返回 `ProfileCloud`；
    - `ResolveProfileModelKey` 为 `cloud` 返回 `"worker-cloud"`（未绑定时自动回退 `worker`）；
    - `activateProfileTool` 允许激活 `"cloud"` 并懒拉起 `-cloud` 容器（镜像未就绪时优雅降级主容器）。
  - `server/challenge_state_api.go` & `server/benchmark_scheduler.go`：`POST /api/tasks/{id}/challenges/{key}/profile` 放行 `"cloud"`，调度器支持按 `cloud` Profile 租用与释放容器。
  - `server/domain_profile_test.go`：补充 `cloud` 初判、租约 TTL 回收与任务清理单测。
- **验收标准**：`go vet ./db/ ./agent/ ./server/` 0 告警；`artex_test` 集成与单测全 PASS（0 SKIP）。

### C3：24 张高密度种子实战卡 + 3 份新 Skill + 云/源码/取证自动推卡
- **文件落点**：
  - `kb/playbooks/seed_playbooks.jsonl`：在现有 58 张基础上追加 **24 张（总计 82 张）**：
    - **`cloud_k8s`（10 张，9 playbook + 1 antipattern）**：Docker Socket 逃逸、特权容器 `cgroup`/`nsenter` 逃逸、K8s ServiceAccount Token + RBAC 权限枚举与提权、Kubelet `10250` 未授权命令执行、K8s API Server / Dashboard 未授权、etcd `2379` 读 Secret 与证书、云 Metadata `169.254.169.254`（IMDSv1/v2）凭据提取、S3/OSS/COS 公开桶与 STS 越权、私有镜像仓库/Harbor 凭据提取、反模式（容器内盲扫宿主机外网触发越权/超时）。
    - **`source_audit`（7 张，6 playbook + 1 antipattern）**：`rg` 路由入口→危险 Sink 反向污点追踪法、Java 反序列化/SpEL/JNDI/MyBatis 审计清单、PHP 反序列化/LFI/变量覆盖/SSRF 审计清单、Python SSTI/pickle/yaml/eval 审计清单、Go 路径穿越/SSRF/模板注入/命令拼接审计清单、Node.js 原型链污染与沙箱逃逸审计清单、反模式（逐文件通读大仓库耗光上下文）。
    - **`crypto_forensics`（7 张，6 playbook + 1 antipattern）**：RSA 低指数/共模/Wiener/Fermat 与 `gmpy2` 速解、AES-ECB 块拼接与 CBC Padding Oracle 自动化、`tshark` PCAP 协议流提取与 HTTP/TLS 解密、`binwalk`/`exiftool` 固件与隐写雕复、JWT 弱密钥/alg=none/kid 注入伪造、异或/流密码已知明文与频率分析、反模式（手写纯 Python 大数分解超时）。
  - 新建 3 份 Skill：
    - `skills/cloud-k8s-escape/SKILL.md`
    - `skills/source-code-audit/SKILL.md`
    - `skills/crypto-traffic-forensics/SKILL.md`
  - `server/kb_fingerprint_push.go`：增加云/容器指纹（`/.dockerenv`、`docker.sock`、`kubernetes.default`、`169.254.169.254`、`10250`、`2379`）、白盒源码仓库特征（`.java`/`.php`/`.py`/`pom.xml`/`package.json`/`go.mod`）与流量/密码特征（`.pcap`/`.pcapng`/`rsa`/`aes`/`cbc`/`padding`）的自动推卡加权（仍严格 ≤ 1500B）。
- **验收标准**：`seed_playbooks.jsonl` 82/82 JSONL schema 校验 0 错；`artex_test` 验证 82 张幂等加载与云/源码/取证指纹推卡命中。

### C4：前端三域 Profile 徽章/热切与模型槽位
- **文件落点**：
  - `web/src/lib/api.ts`：`activateChallengeProfile` 参数类型扩展为 `"pentest" | "binary" | "cloud"`。
  - `web/src/components/ctf/challenge-vault-panel.tsx`：新增 `cloud · 云原生`（sky/cyan 语义配色）徽章与「激活 Cloud 工具箱」按钮。
  - `web/src/app/(main)/system/agents/page.tsx`：提示条同步补充 `worker-cloud` 槽位说明。
- **验收标准**：`cd web && npx tsc --noEmit` 0 错误。

---

## 阶段依赖与验证总表

| 阶段 | 依赖 | 核心产物 | 验收门禁 |
|---|---|---|---|
| **C1** 镜像底座 | `f3e4e41` | `Dockerfile.cloud` + `Dockerfile.pentest` 增量 + `verify-toolbox-image.mjs` | 已完成（`cloud` 7/7 + `pentest` 28/28 `--network none` PASS） |
| **C2** `cloud` Profile 路由 | C1 | `benchmark_container.go`、`domain_profile.go`、`challenge_state_api.go` | 已完成（`go vet` + `artex_test` PASS） |
| **C3** 24 张种子卡 + 3 Skill + 推卡 | C2 | 82 张 `seed_playbooks.jsonl`、3 份 `SKILL.md`、`kb_fingerprint_push.go` | 已完成（82/82 JSONL 校验 + `artex_test` PASS） |
| **C4** 前端三域热切 | C2 | `challenge-vault-panel.tsx`、`api.ts`、`system/agents/page.tsx` | 已完成（`tsc --noEmit` 0 错误） |
