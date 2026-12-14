---
name: pwn-crash-poc
description: C/C++ 内存破坏崩溃复现、ASan/gdb 栈回溯定位与最小触发 PoC 合成 SOP。遇到崩溃判据（exit_code / sanitizer 报告）题面时使用。
---

# C/C++ 崩溃复现与最小 PoC Playbook

适用于按「程序是否崩溃 / 退出码 / sanitizer 报告」判分的二进制题。**只在本地沙箱或 task_scope 登记靶机内运行样本。**

## 触发条件

- 题面要求「让程序崩溃」「触发 ASan/UBSan 报错」「exit_code 变为指定值」。
- 附件是 C/C++ 源码或 ELF，需要构造输入（argv、stdin、文件、socket）使其走到漏洞路径。

## 第一步：先看清保护与输入入口

```bash
file ./chall
checksec --file=./chall
```

记一条 fact：架构、链接方式、NX / PIE / Canary / RELRO 组合，以及程序从哪里读输入。

## 第二步：用 sanitizer 把崩溃变成可读证据

本地用 ASan 重编译只为定位，不改判分逻辑：

```bash
gcc -g -O0 -fsanitize=address,undefined -o chall_asan ./chall.c
./chall_asan < input.bin
```

报告里的 `ERROR: AddressSanitizer: heap-buffer-overflow` 与栈回溯第一帧就是定位点，把完整报错摘要记进 `record_fact`。

## 第三步：gdb 定点复现与栈回溯

```bash
gdb -q -batch -ex run -ex bt -ex 'info registers' --args ./chall < input.bin
```

- `SIGSEGV` 时先看 `bt`，再看 `info registers` 与 `x/16gx $rsp`。
- 输入偏移用 pwntools 的 cyclic 定位：

  ```bash
  python3 -c "from pwn import *; print(cyclic(256).decode('latin1'))"
  ```

## 第四步：合成最小 PoC

1. 从「能崩」缩到「最小能崩」：逐段裁剪输入，每次确认崩溃类型不变。
2. 固定随机性：本地 `setarch -R` 关 ASLR、固定环境变量与工作目录，保证可复现。
3. PoC 用脚本产出输入文件，不手工拼字节：

   ```bash
   python3 -c "open('input.bin','wb').write(b'A'*128 + b'\x00'*8)"
   ```

## 崩溃判定的预期信号

- `exit 139`（SIGSEGV）、`134`（SIGABRT，常伴 glibc/ASan abort）、`132`（SIGILL）通常是**漏洞已触发的预期成功信号**，不是失败。
- 出现上述退出码且可稳定复现，立即把「信号 + 偏移 + 输入」记成 fact，进入利用/确认阶段，**禁止对同一输入反复重跑期待不同结果**。
- 用 `echo $?` 精确取值，区分「程序自身退出码」与「信号 128+signo」的换算，别把崩溃信号误当程序正常返回。

## 2 分钟前台超时预算管理

- 前台单次执行控制在 2 分钟内：长编译、字典爆破、大输入枚举一律**拆批**（如每批 ≤50 个候选）或 `nohup ... &` 后台化。
- 后台任务把中间结果落盘（`> run.log 2>&1`、分批输出文件），每批回来先读盘再决定下一批，避免超时被杀后从零重来。
- 预期会超时的步骤先给「预计耗时 + 分批大小」，不要用一条大命令在前台硬等超时。

## 验证与常见坑

- 判据是崩溃类型与退出码，不是「看起来崩了」：记录 `echo $?` 与 sanitizer/信号类型。
- 本地崩溃不等于远程崩溃：远程必须用同一输入再过一次探针。
- 常见坑：PIE/ASLR 让偏移每次不同；输入被 `fgets` 截断导致 PoC 长度失效；用 `-O2` 重编译后内联改变了崩溃点。
- 涉及 exit_code 判据时，先确认目标退出码与信号映射，再决定是制造崩溃还是正常退出。
