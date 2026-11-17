// Node 直接跑 .ts（类型剥离），但 .tsx 不在其支持范围（ERR_UNKNOWN_FILE_EXTENSION），
// 所以这里读出组件源码里的 isStaleRequest 函数体执行，断言的是真实实现而不是另抄一份。
// 参与 new Function 的字符串来自本仓库源文件（构建期固定内容），不拼接任何运行时输入。
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const sourcePath = fileURLToPath(new URL("./challenge-platform-source.tsx", import.meta.url));
const source = readFileSync(sourcePath, "utf8");
const match = source.match(
  /export function isStaleRequest\(started: number, current: number\): boolean \{([\s\S]*?)\n\}/,
);
assert.ok(match, "challenge-platform-source.tsx 里找不到 isStaleRequest 的导出定义");

const isStaleRequest = new Function("started", "current", match[1]) as (started: number, current: number) => boolean;

assert.equal(isStaleRequest(1, 2), true);
assert.equal(isStaleRequest(2, 2), false);
assert.equal(isStaleRequest(0, 0), false);

console.log("challenge-platform-source stale guard: ok");
