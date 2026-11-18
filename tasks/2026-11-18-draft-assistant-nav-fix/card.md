---
status: done
acceptance_source: null
---

# 任务卡：「打开已保存的题目表单」点击无导航（DraftAssistantNavFix）

- 日期：2026-11-18
- 分支 / 工作树：`feat/draft-assistant-nav-fix` / `D:/_Project/CTFTutor-assistant-ui`
- 观测来源：真实浏览器补测 B05 行，见 [局部验收记录](../../docs/checkpoints/2026-11-17-unified-workspace-acceptance.md)

## 现象（已实测，不是猜测）

助手消息区的「打开已保存的题目表单」按钮**真实点击两次**，URL 与无障碍树均未变化，未出现新标签页；直接导航到同一链接地址可正常恢复该 draft 字段。组件位置：`web/src/components/ctf/draft-assistant.tsx` 的 `Link href={formUrl}` 分支（约 357 行），该按钮位于抽屉内。

## 任务

1. 先复现并给出根因证据（headless Edge + CDP 真实点击，或从组件事件链证明），不要只凭猜测改。
2. 修复点击导航，保持「直接导航可用」的现状不退化。
3. 不改 API、不改草稿存储；确需调整抽屉行为时，限制在助手组件及其就近子组件。

## 边界

- 只动 `web/src/`（主要 `components/ctf/draft-assistant.tsx`）；不动后端、平台适配层、agenthub。
- 不引入新依赖，不顺手重排 UI。
- 不代替验收：真实浏览器复测由验收会话执行。
- 并线避让：主工作树（`D:/_Project/CTFTutor`）正在由另一会话修改 `server/challenge_draft_assistant.go`（用户发言落库顺序），本卡不碰 `server/`；若根因在服务端，先停下汇报，不跨线改。

## 验证

- `cd web && npm run check`：**基线本身是红的**（master 8446204 实测 biome 284 errors / 170 warnings / 110 infos，全仓既有问题）。验收标准是**不新增**：改动前后对比数量，并对改动文件单独跑 `npx biome check <文件>`。
- 本地联调：`CTF_DEV_HTTP_PORT=9797 CTF_DEV_PROXY_PORT=9798 CTF_DEV_WEB_PORT=5194 ./dev.sh`；真实点击路径留截图或 AX 证据。
- 后端未改则不跑 `go test`，汇报里写明未跑及原因。若需跑：口令取 `docker exec ctftutor-postgres printenv POSTGRES_PASSWORD`（不回显、不写入任何文档），独立库 `ctftutor_draftfix_test`。

## 本轮记录（AGENTS 协作试行，收尾填写）

| 启动读取文档数/字节 | 实际改动文档数 | 纠正过期指令次数 | 用户必须行动次数 |
|---|---|---|---|
| 4 份 / 约 20KB（AGENTS.md、本卡、验收清单节选、architecture 索引） | 1（本卡） | 1：验收清单把「URL 仍带 draft」记为通过，与本轮实测不符 | 1：用真实浏览器复测 B05（本会话 headless 结果不作验收） |

## 本轮结论（2026-11-18，headless Edge + CDP）

- 复现：1280×720、对话 4 条消息时，锚点 `y=844–872` 落在 720 高视口外（页面高 1174），真实鼠标点击命中不到锚点，URL 与 AX 不变；`scrollIntoView` 后同一点击可正常跳转。
- 根因：草稿级动作放在消息滚动区末尾，对话变长后按钮被挤出视口；`Link/anchor` 本身与 `formUrl` 正常。
- 修复：动作移到卡片标题栏（非滚动区），标签不变；`challenge-create-state` 的 `load` 对旧草稿 `input` 做缺省合并，避免目标页在 `origins` 上崩溃。
- 未做：真实浏览器（Qoder Browser Connector）复测，留给验收会话。
- 主控独立复核（2026-11-18）：改动文件 biome 与 master 基线完全一致（2 errors / 1 warning），全仓总数未变（284/170/110）；独立 `tsc --noEmit` 零错误；`NEXT_EXPORT=1 next build` 静态导出 rc=0；提交 `a26a7d0`。状态置 done，等待用户验收。

## 收尾

- 提交到本分支，汇报根因、diff 摘要与验证输出；`accepted` 只能由用户给出。
- 合并由主控会话执行；验收会话随后复测 B05 与图片链路。
