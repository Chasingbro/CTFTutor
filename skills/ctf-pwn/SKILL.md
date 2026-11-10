---
name: ctf-pwn
description: CTF Pwn 赛道解题 playbook。遇到 ELF 二进制、远程 nc 服务、栈/堆利用类题目时使用。
---

# CTF Pwn 赛道 Playbook

**只在本地沙箱或 task_scope 登记的靶机范围内执行二进制与连接服务。**

## 第一步：识别保护与架构

1. `file chall` 确认架构、是否静态链接。
2. `checksec`（或手工看 ELF program headers）确认 NX / PIE / Canary / RELRO。
3. `strings` 找 flag 路径、提示字符串、可疑函数名。
4. 记一条 fact：保护组合与链接方式。

## 第二步：定位漏洞

| 症状 | 方向 |
|---|---|
| `gets` / `strcpy` / `read(buf, n)` 且 n 过大 | 栈溢出 |
| 用户输入直接进 `printf` | 格式化字符串 |
| malloc/free 混用且未清指针 | 堆 UAF |
| 溢出长度不足以放 shellcode | ROP / ret2libc |

## 第三步：构造利用

1. 先求偏移（cyclic 或递增加长）。
2. 有 Canary 先泄漏 canary，再构造覆盖。
3. 有 PIE 先泄漏基址，再算 gadget 地址。
4. 无 system/libc 时用 ret2libc，先泄漏 `puts@got`。
5. exploit 脚本用 pwntools，每一步打印实际字节数便于核对。

## 验收标准（必须由探针判定）

- `file_exists`：拿到 shell 后写出的文件（如 `/tmp/pwned`）存在且非空。
- `output_matches`：服务回显里出现预期的内部标记。
- **不要把「本地打通」当作「远程打通」**：远程必须再过一次探针。
