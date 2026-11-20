# Linux VM 基础镜像与资源策略（U4）

本目录只交付**策略、guest 初始化模板、预检与离线校验**。它不创建 VM、不建虚拟交换机、
不下载任何镜像，也不保存凭据。真实 VM 启动仍由 U5 实现，且需管理员/Hyper-V
Administrators 授权。

## 边界

- 基础 VHDX **只读**保存 Worker、工具版本和 guest 初始化能力；不在其中保存任何 token、
  私钥、个人配置或解题数据。
- 每次运行创建**独立差分盘**和**唯一 VM 标识**（`instance-id`），运行结束删除；基础盘
  不回写，两个 session 的运行盘互不可见。
- 单次运行上限由 `policy.yml` 的 `limits` 决定：2 vCPU / 4 GiB RAM / 40 GiB 差分盘 /
  256 MiB 制品；并发 1。
- 网络只登记内部交换机 `ctftutor-executor-vm-internal`；`host`、`Default Switch` 和既有
  业务网络不得出现在策略里。

## 基础镜像构建（需要管理员或 Hyper-V Administrators）

所有步骤都在宿主上手工执行一次；产物放在策略登记的 `disks` 首项 `path`（占位
`D:/ctftutor/executor/vm/images/`），不入仓库、不入 `upstream/`。

1. 取 Linux cloud image（发行版官方镜像，例如 Ubuntu 24.04 cloud image），记录发行版与
   构建日期。下载属外部网络动作，需单独授权。
2. 转成第二代 VM 可用的 VHDX（固定或动态大小均可，建议先固定大小再压回动态），
   不要跳过这一步直接把 raw/qcow2 塞进 Hyper-V。
3. 首次启动只挂载本目录的 `cloud-init/user-data`、`meta-data`，确认：
   - 只有 `worker` 一个非 root 账户，root 登录失败；
   - `sshd` 拒绝密码认证（`PermitRootLogin no`、`PasswordAuthentication no`）；
   - `snapd`、`ModemManager`、`bluetooth`、`cups`、`avahi-daemon` 已关闭或 mask。
4. 在 guest 内固化 Worker 与工具版本，删除 cloud-init 的首次启动痕迹与所有临时凭据，
   然后关机。
5. 把 VHDX 设为只读（`Set-ItemProperty -Name IsReadOnly`）或放在只读目录，并为
   差分盘预留可写目录。
6. 计算并登记指纹（见下节）。

`cloud-init/` 中的 `__INSTANCE_ID__`、`__WORKER_PUBLIC_KEY__` 是占位符，管理器每次运行
替换；模板不得出现明文口令、私钥正文或本机真实个人路径。

## 指纹登记

```powershell
Get-FileHash -Algorithm SHA256 -LiteralPath <disks[0].path>
```

把结果写成 `sha256:<64 位小写十六进制>` 填入 `policy.yml` 的 `disks` 首项 `digest`，并把
构建日期、发行版、工具版本记进发布记录。`policy.yml` 里当前是全零占位值，预检会以
「基础 VHDX 指纹未登记」阻止启动，而不是当作已就绪。

## 需要授权或提权的步骤

| 步骤 | 要求 | 说明 |
|---|---|---|
| 启用 Hyper-V 功能 | 管理员 | `Enable-WindowsOptionalFeature -FeatureName Microsoft-Hyper-V-All`，需重启 |
| 加入 Hyper-V Administrators | 管理员 | 否则 `Get-VMSwitch` 等 cmdlet 报权限不足 |
| 创建内部虚拟交换机 | 管理员或 Hyper-V Administrators | 仅内部交换机，不桥接宿主物理网卡 |
| 创建/启动/销毁 VM 与差分盘 | 管理员或 Hyper-V Administrators | 由 U5 的受信管理器执行 |
| 取得云镜像并生成基础 VHDX | 管理员 + 网络授权 | 下载与磁盘构建都需要明确同意 |

本单元不提供任何绕过：不提权、不改 ACL、不改执行策略、不借用既有 VM 或业务网络。

## 当前本机为何 blocked

- 当前账户未提升，且不在 `Hyper-V Administrators` 组，`Get-VMSwitch` 返回权限不足；
- 本机不存在任何 `.vhdx`，基础镜像从未构建，`policy.yml` 的 `digest` 仍是占位值；
- 因此 `scripts/check-linux-vm-prerequisites.ps1` 在本机以非零退出并给出权限/镜像原因，
  这是**预期 blocked**，不是脚本缺陷。真实 VM 启动冒烟在获得授权与基础镜像前不得记为通过。

## 校验

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check-linux-vm-prerequisites.ps1
```

```bash
node scripts/check-linux-vm-image.mjs
node --test scripts/check-linux-vm-image.test.mjs
```

前者是只读预检（Hyper-V cmdlet、管理权限、内存与磁盘余量、基础 VHDX 与指纹、网络名
是否保留网络），任何一项不满足即非零退出；后者只做策略与模板的静态一致性检查，不需要
Windows 或 Hyper-V。
