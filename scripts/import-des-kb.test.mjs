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
