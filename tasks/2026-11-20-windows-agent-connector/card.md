---
status: accepted
acceptance_source: docs/plans/2026-11-20-0002-feat-windows-agent-connector-plan.md
---

# 任务卡：Windows 本机智能体发现与模型配置复用

- 分支：`feat/windows-agent-connector`；工作树 `D:/_Project/CTFTutor-windows-connector`
- 基线：`2e3b368`（计划已收编 master）
- 计划：[docs/plans/2026-11-20-0002-feat-windows-agent-connector-plan.md](../../docs/plans/2026-11-20-0002-feat-windows-agent-connector-plan.md)
- 边界：本机 Windows 用户态连接器；不接管已有会话、不写回个人配置、不自动安装、不宣称宿主沙箱；真实模型调用需当次授权
- 验收：**2026-11-20 用户确认**；本轮范围限定为「连接器 + 外部 Claude/pi 识别与接入」（配对、发现、快速添加、授权、受管运行）；真实自动判题（V6）不作为本次验收项。

## 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| U1 合同与归属 | done | 设备/配对/发现/启动/命令 schema + DTO；授权状态、绑定字段、按执行位置的标签唯一性；独立库归属/迁移/秘密用例通过 |
| U2 配对与控制通道 | done | 配对单次/过期/版本拒绝、设备与用户 token 不可互换、撤销停机、长轮询重投递；connector DPAPI 实机通过 |
| U3 发现与快速添加 | done | 原生 `bin/claude.exe` 与 node bundle；`.cmd` 仅 unsupported+reason；state/reason 落库与展示；真实 smoke 两项 discovered |
| U4 profile 绑定与临时配置 | done | 能力矩阵、临时文件集合、快照指纹、源摘要与清理；Claude 拒绝 OpenAI-only，pi 生成对应 API 类型 |
| U5 Windows 运行与 MCP 中继 | done | Job Object（先归属后恢复）、取消/超时/命中后停树、seq/epoch、租约端点、评测拒绝、中继本机认证；runs 路由与派题 gate 已接线 |
| U6 快速添加与派题界面 | done（浏览器未验） | 快速添加/风险提示/授权/评测拒绝；tsc 0、biome 0、静态导出 0；API smoke 创建 pending、授权 200、未授权 409 |
| U7 假 CLI 全链与授权边界 | done（真机派题 blocked） | 服务端假 CLI 全链与双 owner 用例；真实 smoke 配对→发现→快速添加→授权；真实派题会启动模型，未执行 |
| U8 打包与授权真机验收 | done（V6 blocked） | `scripts/build-windows-connector.sh` + manifest；手册与 checkpoint；check-docs/lint 0；V6 待当次授权 |

## 门禁

| 门 | 状态 | 证据 |
|---|---|---|
| V1 合同与权限 | passed | db 338 PASS/0 FAIL；server 685 PASS/0 FAIL/5 已知 SKIP（独立库，最终回归） |
| V2 发现与配置 | passed | connector+cmd 94 PASS；真实 Claude 2.1.326 与 pi 1.5.2 均 `state=discovered` |
| V3 生命周期 | passed（有限承诺） | runs/serve/lease 定向用例、`-race`；取消经 lease 下发；Job 不承诺拦 WMI/schtasks 逃逸 |
| V4 协议闭环 | passed（假 CLI） | claim→start→events→lease stop→cleanup、MCP 中继 session 校验 |
| V5 页面回归 | partial | tsc/biome/静态导出通过；真实浏览器交互未验收 |
| V6 真机 | failed（链路通、裁决未达成） | 真实 Claude 跑远程手工题：49 回合/70,601 字符/49 工具回合，产出候选但无 checkpoint 可判；运行需连接 bypass + 部署开关，产品入口待补 |
| V7 文档与部署 | passed | 手册/manifest/check-docs/lint；干净构建 `manifest-7ae638f67453.json`（dirty=false） |

## 交接

- 用户行动：确认计划并授权开分支（2026-11-20）
- 正式部署：未触碰；当前 9787 仍运行上一轮 runner 发布栈
- 临时测试库与测试容器需在收尾清理（见本轮执行记录）
- 未证项：真实模型派题、浏览器验收、非管理员账户启动、Job 逃逸组合
