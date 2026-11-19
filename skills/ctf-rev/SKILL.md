---
name: ctf-rev
description: CTF Reverse 赛道解题 playbook。遇到需要逆推校验逻辑获取 flag 的题目时使用。
---

# CTF Reverse 赛道 Playbook

## 第一步：文件识别

1. `file` 确认格式：ELF / PE / pyc / jar / wasm。
2. `strings` 找可疑常量、flag 前缀、报错文案、校验函数名。
3. 有壳先脱壳（UPX 等），再进入静态分析。

## 第二步：按语言分支

| 类型 | 工具 |
|---|---|
| C / C++ ELF | Ghidra / rizin 反编译主函数与校验函数（IDA 仅宿主机人工使用，镜像内不提供） |
| Python pyc | `uncompyle6` / `decompyle3`；高版本用 `pycdc` |
| Go 二进制 | 先找 `main.main`；符号通常保留 |
| Java / jar | `jadx` 反编译 |
| WASM | `wasm2wat` 转文本，或浏览器运行时下断点 |

## 第三步：恢复校验逻辑

1. 找到「输入 → 变换 → 与常量比较」这条链。
2. **优先写逆运算脚本**，而不是手工逐字节推。
3. 遇到反调试：先绕过（patch 跳转 / 改检查返回值），再继续。
4. 结果用脚本跑一遍验证：把算出的 flag 输入原程序，能过校验才算命中。

## 验收标准

- `file_exists`：写出算出的 flag 到文件，且非空。
- `predicate`：脚本能对候选值重新校验通过（幂等）。
- 纯静态推出来的答案必须再跑一次程序确认，不能只看逻辑推导。
