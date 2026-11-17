# 计划012 P0/P1 执行与主目录应用记录

状态：2026-11-17 P0/P1 已逐项应用主目录；轮换与用户验收仍开放，P2–P4未执行，不代表整份计划 done/accepted。

## 范围与证据

- 主来源 3cb2401；隔离基线 766745b，先校正29个治理文件，不复制产品源码、凭据或依赖。
- 来源元信息：[SHA256清单](../../changelog/2026-11-16-doc-governance-source-sha256.json)。每次复制前计算，含原热状态哈希而不含原值。
- 热状态唯一匹配一条认证叙述，替换7行；同一19行历史块其余12行及全文其他行均原样保留到脱敏快照。
- 原热状态由 git 跟踪；主可变文档及新快照已脱敏；历史提交及可能的其他传播仍未消除。凭据轮换未授权，未检查有效性，未读取配置、未重启。轮换须维护者单独授权，覆盖应用及测试连接；回滚不能恢复泄露旧值。
- 脚本修复前：2 PASS / 1 FAIL（编排 SyntaxError）；修复后3 PASS / 0 FAIL。
- 通用 lint v0.7.0：0 error / 0 warning；不代表预算/语义/浏览器全覆盖，旧源码缺文件也未通过复制源码消除。
- 隔离阶段浏览器连接返回3个同类Edge，未猜选；2026-11-17 改用独立临时profile的headless Edge + CDP，真实点击两页共8 PASS / 0 FAIL，详见应用复验。
- Go/DB/产品UI未运行：仅治理修改，且隔离源码旧于主开发线；不宣称产品全绿。

## 旧热状态标题去向

完整旧正文（仅认证叙述脱敏）保存在 [历史快照](../../changelog/2026-11-16-project-state-snapshot.md)。

| 原标题 | 当前 owner / 去向 |
|---|---|
| 当前阶段 | 热状态活跃项；三张功能卡；统一工作区设计/实施计划（只读） |
| 本地开发环境（2026-11-10） | 操作入口 docs/deploy.md；旧实例信息仅留历史快照 |
| 已完成 | 历史快照（保留全部旧记录，非当前操作入口） |
| 验证基线 | 历史快照（保留全部旧记录，非当前操作入口） |
| 已完成的前端与实机验收（本轮补做） | 历史快照（保留全部旧记录，非当前操作入口） |
| 未完成 / 已知边界 | 下表逐项登记；历史快照保留原上下文 |
| 下一步建议 | 下表逐项登记；历史快照保留原上下文 |
| 实跑验收记录（2026-11-09，真实二进制 + 真实 PG） | 历史快照（保留全部旧记录，非当前操作入口） |
| 造出的三道真题（均可被参考答案解出） | 历史快照（保留全部旧记录，非当前操作入口） |
| 验收结论（每条都有实际输出佐证） | 历史快照（保留全部旧记录，非当前操作入口） |
| 实跑中发现并修复的 5 个真实缺陷 | 历史快照（保留全部旧记录，非当前操作入口） |

## 未决项去向

| 未决项 | owner / 状态 |
|---|---|
| 图片/平台真链路、三档布局、Turbopack异常 | 统一工作区实施计划Task13；尚未完成，不回退最新交付事实 |
| claude真机及编排/适配层合并 | merge 38f3f8e后续记录解决；旧问卷题失效，不重复申请授权 |
| pi headless、有效平台账号链路 | 编排任务卡，未实测 |
| NSSCTF统计相关操作、GZCTF | 适配层任务卡；待独立授权/无实例 |
| 外部API、SSE、coach可见性 | AgentPlatformHub任务卡；原边界保留 |
| plans008/009/010及solver凭据访问限制 | plans/README与原编号计划；本轮不实施 |
| 测试数据清理、pack10是否发布、pack6误报边 | 本快照记录待维护者独立授权/决定；不改真实库 |
| shortest_path下界、通用三题G1/G2、v2移动端、v3闸门 | 本记录保留技术债入口；后续另派工，不据旧PASS关闭 |
| 复盘导出、删除checkpoint、unknown复核真实点击 | 本记录保留未验证门，后续独立产品验证 |
| Windows失败、上游失败、共享库污染 | 历史快照保留版本/环境；本轮未复验 |
| 所有用户未答Q/R及accepted | feedback/*.md事实源；不代填，不关闭复盘 |
| 轮换、传播审阅 | 本记录保持开放；反馈页浏览器技术门已补测，不替代用户验收 |

## P0/P1 reviewer 修订

- AgentPlatformHub 卡的 Q1–Q6 已明确为历史设计快照，不再作为开工授权门禁；当前对账区分实现与产品取舍，未补造用户确认或 accepted。Q6 的 assistant profile 优先仅为原倾向，实际 `ahSuggest` 调用全局 provider，取舍仍未决。
- 新增 checkpoint 的公共归属以主目录 `.gitignore` 核验，不以旧 worktree 的排除规则误判。主目录只读执行 `git check-ignore -v -- docs/checkpoints/2026-11-16-doc-governance.md` 无输出、exit 1；加 `--no-index` 亦无输出、exit 1，确认未被忽略。隔离旧规则仍命中 `.gitignore:42:/docs/*`；本轮不改任何 `.gitignore`，交接时须显式纳入该公共文件。
- 2026-11-17 经来源哈希复核，14份变更与3份新产物已逐项应用主目录；保留全部并行修改，不提交。
- 本次复验：UTF-8 字节预算 2 PASS / 0 FAIL（AGENTS 8,187/8,192；热状态 1,543/4,096）；三份反馈 HTML 的 `vm.Script` 编译 3 PASS / 0 FAIL；通用 lint v0.7.0 `--strict` 为 0 error / 0 warning；`git diff --check` 无空白错误。未重跑全产品或浏览器交互，不扩大既有验证结论。

## 后续与边界

P2–P4不执行；未新增检查器、配置或产品源码。三张旧卡保留done技术交付并显式无accepted来源。
本轮不能整体关闭：轮换未授权、用户反馈与验收仍开放；浏览器技术门已补测，仍需主代理审阅应用diff。
部署文档与docs/plans仅做来源快照校正，未作为本轮修改；统一工作区链接保留。

## 真正相对主快照修改及来源哈希

| 文件 | 来源 SHA256 |
|---|---|
| AGENTS.md | 285e057c4b0009f7dba61a445c19b5258518474071da34b882a78b3411806b34 |
| README.md | 1cf33bb5b111f6c7220846daf4ba8184adf02d483e3a9c15e5da99c0370cf506 |
| docs/index.md | 95580b652e0e6d61094191b6b7f5172f682068ba7cdecd59e535a0acbd57cfae |
| docs/architecture.md | c8069ae7fe3aea85542ba30536ab686eda8d9bcc7f99f91b2861fc5e987b60f6 |
| changelog/README.md | 4865c5965bf58fc1f0e539722302d95bb30f1111aebdce149ccbd35a98d988ce |
| plans/README.md | 2af8f1c34f3dfe961550f5306691a80e57b8ce4b6c3e7b9e9fbbf38374c0df06 |
| tasks/2026-11-15-agent-platform-hub/card.md | e0f3995132a5f3f5c96080c96bce19a54002670de5b61c101c921adb0709e667 |
| tasks/2026-11-16-agent-orchestration/card.md | 09a3ad8b2feaa9e87c1c042a6b1a9d85bfd11d7b6827f52972f60a4a71c6e41f |
| tasks/2026-11-16-platform-adapter-framework/card.md | ae9f616f78baca8935775da2bbe1f1ef25b369035b2ad33c02c51a2488dc9c93 |
| feedback/2026-11-16-agent-orchestration.md | 1ab28ecfea5b7f62d4906edeb9135ea3e12ebda0cad4d4e4c81965c49c2a51cc |
| feedback/2026-11-16-platform-adapter-framework.md | b386982071df7be7a75152058ad68f83cfb2f162bec8db0b4e3a2068e00bac5c |
| feedback/2026-11-16-agent-orchestration.html | 424897f97be12c34ae656468500cd5801922a43109dc69384b4f48c93fd7fe71 |
| feedback/2026-11-16-platform-adapter-framework.html | 5d9aced1f8b66fc217b8cb5c3c109b18a64846ce1350a4154456ae44bc83f353 |
| .context/PROJECT_STATE.md | 13c2bc1843a05bc06628b0124a0139d9cbfdbb57f13eedc3fc5d2c7f1a4d1f06 |

应用前来源漂移文件数：0（14个真正变更文件全部匹配；29项来源复核全部匹配）。上表与JSON是历史来源SHA，不是应用后的当前校验值。

## 2026-11-17 主目录应用与真实复验

- 主 HEAD：3cb2401b0f20b59f5c42e76047bda9a9550419cf。29项来源哈希全匹配；真正14份相对来源变更逐项应用，另新增快照、来源JSON和本记录3份。未复制只读校正的deploy/docs/plans；AGENTS协作试行与统一工作区并行更新保留。
- 热状态无来源漂移；内存逐行核对仅7行认证叙述替换为1行，其余前后正文与脱敏快照一致。应用后刷新主状态，不覆盖新增事实；快照旧文件名保留。
- 浏览器技能返回3个同类Edge，未选用户实例、未改连接设置。替代命令为Node内置child_process启动独立临时profile的msedge.exe --headless=new --remote-debugging-pipe，CDP Page.navigate载入两份file页面，以Input.dispatchMouseEvent真实点击。Edge 157.0.4341.60：每页缺R阻止复制、完整回答复制、未选授权不混入、clipboard失败回退各1 PASS，共8 PASS / 0 FAIL。clipboard仅stub接收LOCAL_TEST文本；未保存或提交用户问卷，实例已关闭。临时profile留系统临时目录，不影响用户profile。
- 主命令：Node fs.statSync预算2 PASS / 0 FAIL（AGENTS 8187/8192；热状态1636/4096）；三页vm.Script编译3 PASS / 0 FAIL；node lint_docs.mjs --root 主目录 --strict：v0.7.0，0 error / 0 warning；git diff --check：exit0、diagnostic_lines 0（捕获输出未打印原diff）。
- 三个新文件逐个git check-ignore -v：均exit1、output_bytes 0，确认未忽略。check_stale.sh --git docs：检查0篇、缺covers跳过1篇，不能证明文档最新。
- 历史敏感检查全程本地内存计数：初始反引号候选3项、命中1；密码邻接启发式1项、子串命中11，说明普通标识符/单词误报，不能据此宣称秘密扫描通过。一次诊断脚本SyntaxError已修正。最终确认旧认证7行不在新快照，历史HEAD仍有原叙述；不打印旧值。精确旧秘密字面量识别未可靠完成，传播审阅仍开放。
- 未运行Go/DB/产品UI；本轮仅治理静态HTML。未轮换、未测试口令、未读配置凭据、未重启、未改库、未改.gitignore、未commit/push/merge。P2–P4及用户accepted仍未完成。

## 2026-11-17 P2 收口复验（覆盖前文 P2 未执行的阶段状态）

- 已逐项对照计划012第220–257行与当前 `.doc-keeper.json`、`scripts/check-docs.mjs`、`scripts/check-docs.test.mjs`：配置与检查器保留原实现，不扩展框架。结构检查不证明用户真实确认，projectDocInputs 不替代通用 covers；公开证据是仓库配置、测试及本记录，不依赖本机材料作为唯一来源。
- 首次复验：24 PASS / 0 FAIL / 0 SKIP；真实 checker 因 AGENTS 8244/8192 字节失败。仅压缩本轮新增命令说明共52字节至8192，保留协作试行及全部安全边界；中途8193字节复验仍失败，未记为完成。
- 修正后 `node --test scripts/check-docs.test.mjs`：24 PASS / 0 FAIL / 0 SKIP；`node scripts/check-docs.mjs`：PASS errors=0，budgets=2/cards=3/feedback=3/references=38，时效明确未评估。
- `node scripts/check-docs.mjs --base 2b4957f`：PASS errors=0，同样覆盖计数；architecture/deploy 均提示代码变更需语义复审，不认证内容最新，也不为消告警改写它们。
- `node "$HOME/.agents/skills/doc-keeper/scripts/lint_docs.mjs" --root . --strict`：v0.7.0，0 error / 0 warning；限定P2七个路径的 `git diff --check`：exit0，无空白诊断。四个公开新产物的 `git check-ignore -v` 无输出、exit1，未被忽略。
- 写前 SHA256 复核 AGENTS、热状态、plans索引及本记录均无并行漂移；仅修改命令说明并追加现有三份记录。已有其他源码/文档修改原样保留，不混入本次交付。
- 结论：P2技术门完成，未授予用户 accepted。P3因并行冲突且用户选择暂停，明确 blocked；未修改 deploy 或其他P3目标；P4未执行。未新增问卷、任务卡或metrics，未读凭据、重启、改库、commit/push。

## 2026-11-17 P3恢复与P2复验

- 当前主目录 master 2b4957f，无 MERGE_HEAD；功能分支3cb2401直接继承该基线。14处stash apply冲突逐文件写入stage3，标记前字节对账14/14一致；仅精确add这些冲突路径。其余功能分支新增/修改基线按git show恢复，未删除4个旧组件，未改变HEAD或创建merge。stash fd4c780仍保留，未跟踪文件未清理；ancestry与删除项由主代理收尾。
- deploy与stash内容一致，未发现持续写入；去上游仍为待拍板计划，保留已有开发段落，不实施计划中的镜像/配置改造。修正当前克隆挂载、setup用户名、Air/fallback；README与常用修改手册链接canonical操作入口。architecture保留独立库逐包JSON与退出码统计；两份11-16实施计划仅修未来复验区，不追改历史实测。
- `node --test scripts/check-docs.test.mjs`：24 PASS / 0 FAIL / 0 SKIP。checker无base与`--base 2b4957f`均硬检查PASS errors=0，覆盖budgets=2/cards=3/feedback=3/references=38；前者明确未评估时效，后者architecture/deploy仅提示需语义复审。strict lint v0.7.0：0 error / 0 warning。
- 本地tsc `--noEmit --incremental false` exit0；draft-sse纯逻辑7 PASS，加建题状态与平台stale guard两文件2 PASS，共9 PASS / 0 FAIL / 0 SKIP。Node提示MODULE_TYPELESS_PACKAGE_JSON，未改package配置。
- Git Bash的npm shim exit126（同路径node为目录）；改用npm.cmd成功启动检查但biome exit1：177 files，227 errors / 258 warnings / 109 infos；未扩大范围格式化或修全仓问题，不声明产品门通过。
- P3文档修正可交审阅，非用户accepted。未跑Go/DB、浏览器四路径/三档布局、构建/部署或线上请求：本轮不重启服务、不读凭据、不连开发库，完整产品验证交独立验证者。P4、历史传播与轮换、问卷R1–R3仍开放，无新问卷或metrics。

## 2026-11-17 小治理收口复验

- 主目录 `integration/doc-governance-unified-workspace`；只补不存在SHA负例、012唯一状态行及摘要、导航表空行、临时日志示例与本记录。checker、`.gitignore`、server/db/web及其他并行改动不动。
- `node --test scripts/check-docs.test.mjs`：25 PASS / 0 FAIL / 0 SKIP；新增40位合法但不存在SHA在临时Git仓库实际执行 `rev-parse --verify` 返回非零且含 `fatal:`，checker报SHA不存在；均不使用shell。
- `node scripts/check-docs.mjs` 与 `--base 2b4957f`：均PASS errors=0，budgets=2/cards=3/feedback=3/references=39；无base明确未评估时效，有base仍提示architecture/deploy需语义复审。strict lint v0.7.0：0 error / 0 warning。
- architecture示例 `bash -n`：exit0；改为系统临时目录 `mktemp`、`umask 077`及退出清理，不展示原日志，保留实际退出码和PASS/FAIL/SKIP统计。未执行示例中的Go/数据库测试。`git diff --check`：exit0、stdout_bytes=0，stderr仅23条既有LF/CRLF转换警告，无空白错误。
- 未读凭据、未轮换、未重启或连接测试库/服务，未commit；P4真实两任务观察、用户验收、历史传播审阅与轮换仍开放。

## 2026-11-17 P3技术交付与整合边界

- 来源：主基线 `2b4957f` + 功能 `3cb2401` + uncommitted overlay；当前分支 `integration/doc-governance-unified-workspace`，尚未commit。14处冲突已解、stash保留，4个旧组件删除已落实；原功能分支尚未merge，不补造最终commit。
- P0–P3已实现并技术复验；P3审核修正包含系统临时目录 `mktemp` 日志、`umask 077` 与退出清理，以及状态owner收敛。当前状态归热状态，计划012唯一状态归 [plans索引](../../plans/README.md)，本记录仅留阶段证据，前文“未执行/blocked”是旧阶段快照。
- P2最近交接证据：checker测试25 PASS / 0 FAIL / 0 SKIP；硬检查errors=0，strict lint 0 error / 0 warning；AGENTS 8192/8192字节，本轮不改根契约。本文档收尾门禁另以本次实际输出为准。
- 开发脚本隔离模拟证据：非法/重复端口exit2；端口占用/PG不可达exit1；WINPID按第4列映射，清理保留退出码0/7/130/143。仅模拟验证，本轮未真实taskkill进程树验收，不扩大为Windows树清理已实测。
- P3技术交付不等于用户accepted；P4两个真实任务观察、用户复盘、历史传播审阅与轮换仍开放。P4是后续观察，不自动跳过，也不阻塞本次已授权本地merge；整份012保持IN PROGRESS。Task4技术任务由主代理收尾，不由本轮文档写者改状态。
- 产品独立验证与待出结果见 [统一验收清单](2026-11-17-unified-workspace-acceptance.md#13-技术证据摘要非用户验收)；不据本记录关闭Task13，不新增问卷、metrics或目录。

## 2026-11-17 整合保存与验证交接

- 整合提交 `c1186d1` 已保存88文件，tree `949f58125f3952294e681d091c9bea917dc57a1f`；普通merge `a47f1f2` 保留功能分支 `3cb2401` 原17提交，合并树与整合提交一致。当前分支 `integration/doc-governance-unified-workspace`；master仍为 `2b4957f`，不是已合master。stash `fd4c780` 保留，4个旧组件删除已落实，`.qoder/` 不提交。前文“尚未commit/merge”仅为历史阶段记录。
- P0–P3技术交付与25项doc tests通过不关闭整份012；P4、用户反馈、传播审阅及轮换仍开放。产品回归与UI阻塞的最新交接见 [技术证据](2026-11-17-unified-workspace-acceptance.md#13-技术证据摘要非用户验收)，不据历史“全绿/已验证浏览器”扩大当前结论。
- 本轮仅更新既有热状态、两份checkpoint及architecture能力落点；未改AGENTS、源码、package/lock，未commit。用户验收checkbox保持未勾选，未置accepted；当前前端未停，未轮换、未真实外部请求或消耗额度。
