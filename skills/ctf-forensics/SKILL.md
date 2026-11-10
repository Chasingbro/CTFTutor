---
name: ctf-forensics
description: CTF Forensics 赛道解题 playbook。遇到流量包、磁盘镜像、内存镜像取证题目时使用。
---

# CTF Forensics 赛道 Playbook

## 第一步：识别证据类型

1. `file` 确认是 pcap / pcapng / raw 镜像 / E01。
2. pcap 先看协议分布：`tshark -r cap.pcap -q -z io,phs`。
3. 镜像先确认分区表：`fdisk -l` 或 `mmls`。
4. 记一条 fact：证据类型与时间范围。

## 第二步：按证据类型分支

### 流量包

1. 提取 HTTP 对象：`tshark --export-objects http,out`。
2. 找认证凭据：过滤 `http.authorization`、`ftp`、`telnet`。
3. 找隐蔽信道：DNS 查询里的长域名、ICMP payload。
4. 重组 TCP 流：`tshark -z follow,tcp,ascii,<stream>`。

### 磁盘镜像

1. 先看分区，再挂载只读（`mount -o ro,loop`）。
2. 找已删除文件：`photorec` / `testdisk` / `fls + icat`。
3. 找浏览器历史、聊天记录、回收站。

### 内存镜像

1. `volatility3` 先 `windows.info` / `linux.pslist`。
2. 找进程、网络连接、命令行历史。
3. 关键字搜索：`vol -f mem.raw windows.strings | grep flag`。

## 验收标准

- `file_exists`：提取出的证据文件存在且非空。
- `output_matches`：提取内容匹配锚定正则。
- 只读挂载：任何情况下不要写回原始镜像。
