---
name: crypto-traffic-forensics
description: 密码与流量/取证工作流：先用 tshark、binwalk、exiftool、strings 做结构化特征提取，再用 gmpy2、sympy、pycryptodome、z3 求解密码问题；长计算走 bg_run 后台作业并设超时。遇到 RSA/AES/JWT/XOR、PCAP 流量或固件隐写样本时使用。
---

# 密码与流量取证 Playbook

**样本默认在隔离环境分析；不外传样本与凭据，攻击脚本只针对授权靶场。**

## 第一步：先识别样本类型与结构

```bash
# 文件与二进制识别
file sample; exiftool sample; binwalk sample; strings -n 6 sample | head -50
# 流量概览
tshark -r capture.pcap -q -z io,phs
tshark -r capture.pcap -Y http.request -T fields -e http.request.full_uri
```

输出并记录：文件类型、协议构成、可疑字符串、嵌入文件偏移。按类型分流到密码 / 流量 / 取证路线。

## 第二步：流量与取证提取

- **PCAP/PCAPNG**：`tshark --export-objects http` 或 `http.file_data` 导出对象；`follow,tcp,ascii` 看关键会话；有 `SSLKEYLOGFILE` 或私钥时解密 TLS；检查 DNS 长查询、ICMP data 等隐蔽信道并拼接片段。
- **固件与镜像**：`binwalk -e` 解包到独立目录；失败时按 magic 偏移 `dd` 切分或 `foremost` 雕复。
- **图片隐写**：依次试 `exiftool` 元数据、`zsteg`、`steghide`、尾部拼接与 LSB；密码从 strings/元数据/文件名找线索。
- 大文件先协议过滤或分段读取，避免一次性全量读入爆内存。

## 第三步：密码求解（先判弱点再动手）

- **RSA**：先解析 `n/e/c` 判模式——低指数小根、共模 `gcd`+扩展欧几里得、小私钥 Wiener 连分数、近因子 Fermat；用 `gmpy2`/`factordb` 秒级分解，`gmpy2.powmod` + `long_to_bytes` 还原明文。
- **AES**：ECB 按 16 字节重排/拼接块；CBC Padding Oracle 逐字节改写前一块并依据 padding 差异还原；Bit-Flipping 直接翻转前一块对应位。用 `pycryptodome` 实现并加失败重试。
- **JWT**：解码看 `alg/kid/jku`；试 `alg=none`、RS256→HS256（公钥作 HMAC 密钥）、`kid` 路径穿越或命令注入、弱密钥字典爆破。
- **XOR/流密码**：确认密钥流复用后 `c1^c2` 得 `m1^m2`；用 crib dragging 或已知明文还原；单段时按字节频率与可打印分数爆破；伪随机生成器可反推种子/状态。
- **通用**：长计算或大字典放 `bg_run` 后台并设合理超时；**反模式**是纯 Python `for i in range(2, n)` 试除大整数导致 2 分钟超时。

## 验证标准

- 明文/flag 符合题目格式，或导出对象与流量片段可自洽还原。
- 每条解出的结果记录使用的工具、参数弱点与复现命令，便于回查。
