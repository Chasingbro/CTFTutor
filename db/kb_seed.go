package db

// kbSeedNodes 是内置知识节点（计划书 §7.6 D4：至少 30 个）。
// id 用「赛道-技术点」形式，便于 checkpoint 的 concept 字段直接引用。
var kbSeedNodes = []KBNode{
	// web
	{ID: "http-parsing", Name: "HTTP 报文解析", Category: "web"},
	{ID: "sqli-basic", Name: "SQL 注入基础", Category: "web"},
	{ID: "sqli-blind", Name: "SQL 盲注", Category: "web"},
	{ID: "xss-reflected", Name: "反射型 XSS", Category: "web"},
	{ID: "ssrf-basic", Name: "SSRF 基础", Category: "web"},
	{ID: "ssrf-internal", Name: "SSRF 打内网", Category: "web"},
	{ID: "ssti-basic", Name: "模板注入（SSTI）", Category: "web"},
	{ID: "file-upload-bypass", Name: "文件上传绕过", Category: "web"},
	{ID: "deserialization-php", Name: "PHP 反序列化", Category: "web"},
	{ID: "jwt-forgery", Name: "JWT 伪造", Category: "web"},
	{ID: "path-traversal", Name: "路径穿越", Category: "web"},
	{ID: "command-injection", Name: "命令注入", Category: "web"},
	{ID: "race-condition", Name: "竞态条件", Category: "web"},
	{ID: "type-juggling", Name: "类型混淆", Category: "web"},
	{ID: "prototype-pollution", Name: "原型链污染", Category: "web"},
	// pwn
	{ID: "buffer-overflow", Name: "栈溢出基础", Category: "pwn"},
	{ID: "rop-chain", Name: "ROP 链构造", Category: "pwn"},
	{ID: "format-string", Name: "格式化字符串", Category: "pwn"},
	{ID: "heap-uaf", Name: "堆 UAF", Category: "pwn"},
	{ID: "ret2libc", Name: "ret2libc", Category: "pwn"},
	{ID: "canary-bypass", Name: "Canary 绕过", Category: "pwn"},
	{ID: "pie-bypass", Name: "PIE 绕过", Category: "pwn"},
	{ID: "shellcode", Name: "shellcode 编写", Category: "pwn"},
	// reverse
	{ID: "elf-basics", Name: "ELF 文件结构", Category: "rev"},
	{ID: "static-analysis", Name: "静态分析", Category: "rev"},
	{ID: "dynamic-debug", Name: "动态调试", Category: "rev"},
	{ID: "python-decompile", Name: "Python 反编译", Category: "rev"},
	{ID: "go-reverse", Name: "Go 程序逆向", Category: "rev"},
	{ID: "anti-debug", Name: "反调试绕过", Category: "rev"},
	// crypto
	{ID: "rsa-low-exponent", Name: "RSA 低指数攻击", Category: "crypto"},
	{ID: "rsa-common-modulus", Name: "RSA 共模攻击", Category: "crypto"},
	{ID: "aes-ecb", Name: "AES ECB 模式弱点", Category: "crypto"},
	{ID: "xor-cipher", Name: "异或密码", Category: "crypto"},
	{ID: "classic-cipher", Name: "古典密码", Category: "crypto"},
	{ID: "hash-length-extension", Name: "哈希长度扩展", Category: "crypto"},
	// misc / forensics
	{ID: "forensics-pcap", Name: "流量分析", Category: "misc"},
	{ID: "forensics-disk", Name: "磁盘镜像分析", Category: "misc"},
	{ID: "stego-basic", Name: "隐写基础", Category: "misc"},
	{ID: "file-carving", Name: "文件雕复", Category: "misc"},
}

// kbSeedPrereqs 是内置前置关系（节点 → 依赖）。
var kbSeedPrereqs = [][2]string{
	{"sqli-blind", "sqli-basic"},
	{"ssrf-internal", "ssrf-basic"},
	{"ssrf-internal", "http-parsing"},
	{"ssti-basic", "http-parsing"},
	{"jwt-forgery", "http-parsing"},
	{"rop-chain", "buffer-overflow"},
	{"ret2libc", "rop-chain"},
	{"canary-bypass", "buffer-overflow"},
	{"pie-bypass", "elf-basics"},
	{"heap-uaf", "elf-basics"},
	{"format-string", "elf-basics"},
	{"rsa-common-modulus", "rsa-low-exponent"},
	{"dynamic-debug", "elf-basics"},
	{"anti-debug", "dynamic-debug"},
	{"go-reverse", "static-analysis"},
	{"python-decompile", "static-analysis"},
	{"forensics-disk", "file-carving"},
}

// SeedKB 幂等写入内置知识节点与前置边。已有的用户改名不被覆盖（name 用
// DO NOTHING 而非 UPDATE），前置边用 ON CONFLICT DO NOTHING。
func (d *DB) SeedKB() error {
	for _, node := range kbSeedNodes {
		if _, err := d.Exec(`
INSERT INTO kb_nodes(id, name, category, material) VALUES ($1,$2,$3,'[]')
ON CONFLICT (id) DO NOTHING`, node.ID, node.Name, node.Category); err != nil {
			return err
		}
	}
	for _, edge := range kbSeedPrereqs {
		if _, err := d.Exec(`
INSERT INTO kb_prereq(node_id, prereq_id) VALUES ($1,$2)
ON CONFLICT DO NOTHING`, edge[0], edge[1]); err != nil {
			return err
		}
	}
	return nil
}

// KbSeedNodeCount 暴露种子规模，供测试断言「至少 30 个节点」。
func KbSeedNodeCount() int { return len(kbSeedNodes) }

// ctfTrackTemplates 是预置的 6 个赛道模板（计划书 A8）。建题时可选赛道，
// 模板只提供描述与目标的骨架，具体题面与 checkpoint 仍由出题人填写。
var ctfTrackTemplates = []struct {
	NKey, Name, Description, Goal string
}{
	{"ctf-web", "CTF · Web", "Web 题模板：靶机地址 + 源码/附件。按「摸攻击面 → 选方向 → 证伪」推进。",
		"拿到 flag（必须是经确定性探针校验的字符串）"},
	{"ctf-pwn", "CTF · Pwn", "Pwn 题模板：ELF 二进制 + libc + 远程 nc。先识别保护，再定位漏洞、构造利用。",
		"打通远程服务并拿到 flag"},
	{"ctf-rev", "CTF · Reverse", "Reverse 题模板：待逆推的二进制/字节码。优先写逆运算脚本而非手工推导。",
		"算出正确输入并拿到 flag"},
	{"ctf-crypto", "CTF · Crypto", "Crypto 题模板：密文与参数。先判问题类型，再套用已知攻击。",
		"恢复明文并拿到 flag"},
	{"ctf-misc", "CTF · Misc", "Misc 题模板：隐写/编码套娃/脑洞。逐层剥离，每层记一条 fact。",
		"解出最终内容并拿到 flag"},
	{"ctf-forensics", "CTF · Forensics", "Forensics 题模板：流量包/磁盘/内存镜像。只读分析，不写回原始证据。",
		"提取出目标证据并拿到 flag"},
}

// SeedCTFTemplates 幂等写入 6 个赛道模板。用户改名不被覆盖。
func (d *DB) SeedCTFTemplates() error {
	for _, t := range ctfTrackTemplates {
		if _, err := d.Exec(`
INSERT INTO task_templates(name, nkey, description, goal) VALUES ($1,$2,$3,$4)
ON CONFLICT (nkey) DO NOTHING`, t.Name, t.NKey, t.Description, t.Goal); err != nil {
			return err
		}
	}
	return nil
}

// CTFTrackTemplateCount 暴露模板规模，供测试断言「6 个赛道模板」。
func CTFTrackTemplateCount() int { return len(ctfTrackTemplates) }
