#!/usr/bin/env node
// 把 D:\_Project\Des-CTF-Knowledge 的技法卡（techniques.json）导入 CTFTutor 知识库。
// 只导技法卡（67 张，质量最高）；原子层/长文留待 B/C 阶段。
//
// 用法：
//   node scripts/import-des-kb.mjs --dry-run          # 只打印计划，不写库
//   node scripts/import-des-kb.mjs                    # 直接 upsert（PG）
//   node scripts/import-des-kb.mjs --src <dir>        # 指定 Des 仓库根
//
// 依赖：pg（仓库 node 依赖）或 psql。优先用 pg，失败回落到临时 SQL 文件交给 psql。
// idempotent：按 id upsert，重跑覆盖正文（source 保持 human），不产生重复。

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const repo = fileURLToPath(new URL("../", import.meta.url));

const DOMAIN_MAP = {
  web: "web",
  pwn: "pwn",
  reverse: "rev", // 现有库 category 用 rev
  crypto: "crypto",
  forensic: "misc",
  misc: "misc",
  "ai-agent": "misc", // 无对应 category，归 misc
};

export function mapDomainToCategory(domain) {
  return DOMAIN_MAP[String(domain || "").trim()] || "misc";
}

// note 内容用 signal + steps + traps 拼成便于检索的正文；不塞入超长 evidence。
function buildNote(t) {
  const parts = [];
  if (t.signal) parts.push(`信号：${t.signal}`);
  if (Array.isArray(t.steps) && t.steps.length) {
    parts.push("步骤：\n" + t.steps.map((s, i) => `${i + 1}. ${s}`).join("\n"));
  }
  if (Array.isArray(t.traps) && t.traps.length) {
    parts.push("坑：\n" + t.traps.map((s) => `- ${s}`).join("\n"));
  }
  if (t.distinguish) parts.push(`区分：${t.distinguish}`);
  return parts.join("\n\n").trim();
}

// techniqueToNode 把一张技法卡映射成 kb_nodes 行（结构对齐 db.KBNode / UpsertKBNode）。
export function techniqueToNode(t) {
  const id = String(t.id || "").trim();
  const keywords = Array.isArray(t.keywords) ? t.keywords.filter((k) => typeof k === "string" && k.trim()) : [];
  return {
    id,
    name: String(t.name || "").trim(),
    category: mapDomainToCategory(t.domain),
    kind: "technique",
    status: "published",
    source: "human",
    aliases: keywords,
    material: [
      {
        kind: "doc",
        ref: `des-ctf-knowledge:${id}`,
        note: buildNote(t),
      },
    ],
    teaching: {},
  };
}

// buildImportPlan 过滤坏数据（缺 id / 缺 name / 重复 id），返回待导入节点与跳过清单。
export function buildImportPlan(items) {
  const seen = new Set();
  const nodes = [];
  const skipped = [];
  for (const t of items) {
    const id = String(t?.id || "").trim();
    const name = String(t?.name || "").trim();
    if (!id) {
      skipped.push({ reason: "missing_id", item: t });
      continue;
    }
    if (!name) {
      skipped.push({ reason: "missing_name", item: t });
      continue;
    }
    if (seen.has(id)) {
      skipped.push({ reason: "duplicate_id", item: t });
      continue;
    }
    seen.add(id);
    nodes.push(techniqueToNode(t));
  }
  return { nodes, skipped };
}

// ---------- SQL 生成（不经 node 的 pg 模块，直接交给 psql 执行）----------
// 单引号转义为两个单引号，PostgreSQL 标准字符串字面量；不处理反斜杠转义
// （standard_conforming_strings 默认 on）。
export function sqlLiteral(s) {
  return "'" + String(s).replaceAll("'", "''") + "'";
}

function arrayLiteral(values) {
  if (!Array.isArray(values) || values.length === 0) return "'{}'";
  return "ARRAY[" + values.map((v) => sqlLiteral(v)).join(",") + "]";
}

// nodeToSQL 为单个节点生成幂等 upsert 语句。保留 source / kind / status / aliases，
// 与 db.UpsertKBNode 语义一致；material/teaching 用 ::jsonb 转型。
export function nodeToSQL(n) {
  const material = JSON.stringify(n.material ?? []);
  const teaching = JSON.stringify(n.teaching ?? {});
  return (
    `INSERT INTO kb_nodes(id, name, category, material, kind, status, aliases, teaching, source) VALUES (` +
    `${sqlLiteral(n.id)}, ${sqlLiteral(n.name)}, ${sqlLiteral(n.category)}, ${sqlLiteral(material)}::jsonb, ` +
    `${sqlLiteral(n.kind)}, ${sqlLiteral(n.status)}, ${arrayLiteral(n.aliases)}, ${sqlLiteral(teaching)}::jsonb, ` +
    `${sqlLiteral(n.source)}) ` +
    `ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, category=EXCLUDED.category, ` +
    `material=EXCLUDED.material, kind=EXCLUDED.kind, status=EXCLUDED.status, ` +
    `aliases=EXCLUDED.aliases, teaching=EXCLUDED.teaching, source=EXCLUDED.source, updated_at=now();`
  );
}

function buildSQL(nodes) {
  const header = "-- 由 scripts/import-des-kb.mjs 生成：Des-CTF-Knowledge 技法卡导入（幂等 upsert）\nBEGIN;\n";
  const body = nodes.map((n) => nodeToSQL(n)).join("\n");
  const footer = "\nCOMMIT;\n";
  return header + body + footer;
}

// ---------- 原子层（B 阶段）：atoms.json -> kb_nodes(kind=heuristic) ----------
// 明显非 CTF 领域的原子（AI 竞赛/工业协议/知识图谱等）剔除；「工业级」「工业化」
// 这类正当 CTF 表述不能误杀，所以只匹配明确的领域专名。
const OFF_TOPIC_RE = /关系抽取|知识图谱|推荐系统|用户画像|频繁子图|grte|GPLinker|MMS \(Manufacturing|工业自动化协议/;

export function isOffTopicAtom(text) {
  return OFF_TOPIC_RE.test(String(text || ""));
}

// atomToNode 把一条技法原子映射成 kb_nodes 行：kind=heuristic，atom 文本 + 条件进 note，
// tags 进 aliases（原子没有显式 keywords，tags 是最接近的检索信号）。
export function atomToNode(a) {
  const id = String(a.id || "").trim();
  const tags = Array.isArray(a.tags) ? a.tags.filter((k) => typeof k === "string" && k.trim()) : [];
  const parts = [];
  if (a.atom) parts.push(String(a.atom).trim());
  if (a.condition && String(a.condition).trim()) parts.push(`条件：${String(a.condition).trim()}`);
  if (a.subcategory) parts.push(`子类：${a.subcategory}`);
  return {
    id,
    name: String(a.atom || "").trim().slice(0, 80) || id, // 原子无独立 name，用正文前 80 字
    category: mapDomainToCategory(a.domain),
    kind: "heuristic",
    status: "published",
    source: "human",
    aliases: tags,
    material: [
      {
        kind: "doc",
        ref: `des-ctf-knowledge:${id}`,
        note: parts.join("\n\n").trim(),
      },
    ],
    teaching: {},
  };
}

// buildAtomPlan 过滤：缺 id/atom、重复、非 CTF 噪声。
export function buildAtomPlan(items) {
  const seen = new Set();
  const nodes = [];
  const skipped = [];
  for (const a of items) {
    const id = String(a?.id || "").trim();
    const text = String(a?.atom || "").trim();
    if (!id) {
      skipped.push({ reason: "missing_id", item: a });
      continue;
    }
    if (!text) {
      skipped.push({ reason: "missing_atom", item: a });
      continue;
    }
    if (seen.has(id)) {
      skipped.push({ reason: "duplicate_id", item: a });
      continue;
    }
    if (isOffTopicAtom(text)) {
      skipped.push({ reason: "off_topic", item: a });
      continue;
    }
    seen.add(id);
    nodes.push(atomToNode(a));
  }
  return { nodes, skipped };
}

function loadTechniques(srcDir) {
  const file = path.join(srcDir, "techniques", "techniques.json");
  const raw = JSON.parse(fs.readFileSync(file, "utf8"));
  const arr = Array.isArray(raw) ? raw : Object.values(raw).find(Array.isArray);
  if (!arr) throw new Error("techniques.json 结构无法识别（未找到数组）");
  return arr;
}

function loadAtoms(srcDir) {
  const file = path.join(srcDir, "techniques", "atoms.json");
  const raw = JSON.parse(fs.readFileSync(file, "utf8"));
  const arr = Array.isArray(raw) ? raw : Object.values(raw).find(Array.isArray);
  if (!arr) throw new Error("atoms.json 结构无法识别（未找到数组）");
  return arr;
}

async function main() {
  const args = process.argv.slice(2);
  const dry = args.includes("--dry-run");
  const emitIdx = args.indexOf("--emit-sql");
  const emitFile = emitIdx >= 0 ? args[emitIdx + 1] : "";
  const srcIdx = args.indexOf("--src");
  const srcDir = srcIdx >= 0 ? args[srcIdx + 1] : "D:/_Project/Des-CTF-Knowledge";
  const layerIdx = args.indexOf("--layer");
  const layer = layerIdx >= 0 ? args[layerIdx + 1] : "techniques"; // techniques | atoms

  const isAtoms = layer === "atoms";
  const items = isAtoms ? loadAtoms(srcDir) : loadTechniques(srcDir);
  const plan = isAtoms ? buildAtomPlan(items) : buildImportPlan(items);

  const byCat = {};
  for (const n of plan.nodes) byCat[n.category] = (byCat[n.category] || 0) + 1;

  console.log(`层：${layer === "atoms" ? "原子(heuristic)" : "技法卡(technique)"}，来源：${srcDir}`);
  console.log(`总数：${items.length}，待导入：${plan.nodes.length}，跳过：${plan.skipped.length}`);
  console.log(`分类分布：${JSON.stringify(byCat)}`);
  if (plan.skipped.length) {
    const reasons = {};
    for (const s of plan.skipped) reasons[s.reason] = (reasons[s.reason] || 0) + 1;
    console.log(`跳过原因：${JSON.stringify(reasons)}`);
  }

  if (emitFile) {
    fs.writeFileSync(emitFile, buildSQL(plan.nodes), "utf8");
    console.log(`已生成 SQL：${emitFile}（${plan.nodes.length} 条 upsert，事务包裹）`);
    return;
  }

  if (dry) {
    console.log("--dry-run：不写库。样例：");
    console.log(JSON.stringify(plan.nodes[0], null, 2));
    return;
  }

  console.error("请指定 --dry-run 或 --emit-sql <file>（写库走 psql 执行生成的 SQL）。");
  process.exit(2);
}

if (process.argv[1] && fileURLToPath(import.meta.url) === path.resolve(process.argv[1])) {
  main().catch((err) => {
    console.error("导入失败:", err.message);
    process.exit(1);
  });
}
