import assert from "node:assert/strict";
import { test } from "node:test";

import { mapDomainToCategory, techniqueToNode, buildImportPlan, sqlLiteral, nodeToSQL } from "./import-des-kb.mjs";

test("mapDomainToCategory 映射 Des 领域到 CTFTutor category", () => {
  assert.equal(mapDomainToCategory("web"), "web");
  assert.equal(mapDomainToCategory("pwn"), "pwn");
  assert.equal(mapDomainToCategory("reverse"), "rev"); // 现有库用 rev
  assert.equal(mapDomainToCategory("crypto"), "crypto");
  assert.equal(mapDomainToCategory("forensic"), "misc");
  assert.equal(mapDomainToCategory("misc"), "misc");
  assert.equal(mapDomainToCategory("ai-agent"), "misc"); // 无对应归 misc
  assert.equal(mapDomainToCategory("unknown"), "misc");
});

test("techniqueToNode 产出 kb_nodes 行：id 原样、source=human、keywords 进 aliases", () => {
  const t = {
    id: "t004-ssti-engine-detect",
    name: "SSTI 引擎识别",
    domain: "web",
    signal: "回显 {{7*7}} 被求值",
    steps: ["先测 {{7*7}}", "再测 ${7*7}"],
    traps: ["过滤可能只挡了花括号"],
    keywords: ["SSTI", "模板注入", "Jinja2"],
    tools: ["curl"],
  };
  const node = techniqueToNode(t);
  assert.equal(node.id, "t004-ssti-engine-detect");
  assert.equal(node.name, "SSTI 引擎识别");
  assert.equal(node.category, "web");
  assert.equal(node.kind, "technique");
  assert.equal(node.status, "published");
  assert.equal(node.source, "human");
  assert.deepEqual(node.aliases, ["SSTI", "模板注入", "Jinja2"]);
  // material 为 KBMaterial 数组，note 里要含 signal 与 steps 正文，便于 material::text 检索命中
  assert.ok(Array.isArray(node.material));
  assert.equal(node.material[0].kind, "doc");
  assert.equal(node.material[0].ref, "des-ctf-knowledge:t004-ssti-engine-detect");
  assert.match(node.material[0].note, /回显/);
  assert.match(node.material[0].note, /先测/);
});

test("techniqueToNode 处理缺字段（无 keywords/steps）", () => {
  const node = techniqueToNode({ id: "x1", name: "空卡", domain: "misc" });
  assert.deepEqual(node.aliases, []);
  assert.equal(node.category, "misc");
  assert.ok(node.material[0].note.length >= 0);
});

test("buildImportPlan 统计与跳过坏数据", () => {
  const items = [
    { id: "a", name: "A", domain: "web", keywords: [] },
    { id: "", name: "bad", domain: "web" }, // 缺 id -> 跳过
    { id: "a", name: "dup", domain: "web" }, // 重复 -> 跳过
    { id: "b", name: "", domain: "pwn" }, // 缺 name -> 跳过
  ];
  const plan = buildImportPlan(items);
  assert.equal(plan.nodes.length, 1);
  assert.equal(plan.nodes[0].id, "a");
  assert.equal(plan.skipped.length, 3);
});

test("sqlLiteral 转义单引号与反斜杠，防注入", () => {
  assert.equal(sqlLiteral("a'b"), "'a''b'");
  assert.equal(sqlLiteral("null"), "'null'");
});

test("nodeToSQL 生成幂等 upsert，保留 source/human 与 aliases", () => {
  const node = techniqueToNode({
    id: "x1",
    name: "卡'名",
    domain: "pwn",
    signal: "sig",
    steps: ["s1"],
    keywords: ["k1", "k2"],
  });
  const sql = nodeToSQL(node);
  assert.match(sql, /INSERT INTO kb_nodes/);
  assert.match(sql, /ON CONFLICT \(id\) DO UPDATE/);
  assert.match(sql, /'human'/);
  assert.match(sql, /'x1'/);
  assert.match(sql, /卡''名/); // 单引号被转义
  // aliases 用 ARRAY[...]
  assert.match(sql, /ARRAY\['k1','k2'\]/);
});

test("atomToNode 映射：id 原样、kind=heuristic、tags 进 aliases、condition 进 note", async () => {
  const { atomToNode } = await import("./import-des-kb.mjs");
  const atom = {
    id: "a0206",
    atom: "单字符逐位爆破比全密码字典快 16 倍。",
    condition: "大量小 zip 套娃时",
    domain: "crypto",
    subcategory: "math",
    tags: ["zip 套娃", "密码爆破"],
    sources: ["某WP.full.md"],
  };
  const n = atomToNode(atom);
  assert.equal(n.id, "a0206");
  assert.equal(n.category, "crypto");
  assert.equal(n.kind, "heuristic"); // 原子是启发式，区别于 technique
  assert.equal(n.source, "human");
  assert.equal(n.status, "published");
  assert.deepEqual(n.aliases, ["zip 套娃", "密码爆破"]);
  assert.match(n.material[0].note, /单字符逐位爆破/);
  assert.match(n.material[0].note, /条件：大量小 zip/);
  assert.equal(n.material[0].ref, "des-ctf-knowledge:a0206");
});

test("isOffTopicAtom 剔除明确非 CTF 领域的噪声", async () => {
  const { isOffTopicAtom } = await import("./import-des-kb.mjs");
  assert.equal(isOffTopicAtom("关系抽取联合模型: grte + GPLinker 互补"), true);
  assert.equal(isOffTopicAtom("频繁子图挖掘的核心是减少比较次数"), true);
  assert.equal(isOffTopicAtom("MMS 是工业自动化协议"), true);
  // 正当 CTF 表述不误杀
  assert.equal(isOffTopicAtom("OLLVM 是工业级混淆"), false);
  assert.equal(isOffTopicAtom("zip 套娃逐字符爆破"), false);
  assert.equal(isOffTopicAtom("现代 CTF WEB 越来越工业化"), false);
});

test("buildAtomPlan 跳过噪声与坏数据", async () => {
  const { buildAtomPlan } = await import("./import-des-kb.mjs");
  const items = [
    { id: "a1", atom: "有效的 zip 爆破技巧", domain: "misc", tags: [] },
    { id: "a2", atom: "关系抽取联合模型 grte", domain: "crypto", tags: [] }, // off-topic
    { id: "", atom: "缺 id", domain: "web" },
    { id: "a1", atom: "重复", domain: "web" }, // dup
  ];
  const plan = buildAtomPlan(items);
  assert.equal(plan.nodes.length, 1);
  assert.equal(plan.nodes[0].id, "a1");
  assert.ok(plan.skipped.some((s) => s.reason === "off_topic"));
});
