#!/usr/bin/env node
// 知识包质量对账：pack 详情 JSON vs 人工 gold JSON。
// 用法: node scripts/kb_metrics.mjs --pack <pack.json> --gold <gold.json> [--target-host host]
// 阈值来自计划书 §8.7 / §14.2；任一不达标退出 1。

import fs from "node:fs";

function arg(name, fallback = "") {
  const i = process.argv.indexOf(`--${name}`);
  return i > 0 ? process.argv[i + 1] : fallback;
}

const packPath = arg("pack");
const goldPath = arg("gold");
if (!packPath || !goldPath) {
  console.error("usage: node scripts/kb_metrics.mjs --pack <pack.json> --gold <gold.json> [--target-host host]");
  process.exit(2);
}

const pack = JSON.parse(fs.readFileSync(packPath, "utf8"));
const gold = JSON.parse(fs.readFileSync(goldPath, "utf8"));
const targetHosts = arg("target-host")
  .split(",")
  .map((s) => s.trim())
  .filter(Boolean);

const genNodes = pack.nodes.map((n) => n.id);
const goldNodes = gold.nodes.map((n) => n.id);
const genSet = new Set(genNodes);
const goldSet = new Set(goldNodes);
const nodeHit = genNodes.filter((id) => goldSet.has(id));
const nodePrecision = genNodes.length ? nodeHit.length / genNodes.length : 0;
const nodeRecall = goldNodes.length ? nodeHit.length / goldNodes.length : 0;

const edgeKey = (e) => `${e.src_id || e.src}>${e.dst_id || e.dst}:${e.kind}`;
const genEdges = pack.edges.map(edgeKey);
const goldEdges = gold.edges.map(edgeKey);
const genEdgeSet = new Set(genEdges);
const goldEdgeSet = new Set(goldEdges);
const edgeHit = genEdges.filter((k) => goldEdgeSet.has(k));
const edgePrecision = genEdges.length ? edgeHit.length / genEdges.length : 0;
const edgeRecall = goldEdges.length ? edgeHit.length / goldEdges.length : 0;

function evidenceIDs(raw) {
  if (!raw) return [];
  let v = raw;
  if (typeof raw === "string") {
    try {
      v = JSON.parse(raw);
    } catch {
      return [];
    }
  }
  return Array.isArray(v?.activity_ids) ? v.activity_ids : [];
}

const stepEvidence = pack.steps.filter((s) => (s.activity_ids || []).length > 0).length;
const nodeEvidence = (pack.pack_nodes || []).filter((p) => evidenceIDs(p.evidence).length > 0).length;
const usesEdges = pack.edges.filter((e) => e.kind === "uses");
const usesEvidence = usesEdges.filter((e) => evidenceIDs(e.evidence).length > 0).length;
const evidenceTotal = pack.steps.length + (pack.pack_nodes || []).length + usesEdges.length;
const evidenceCovered = stepEvidence + nodeEvidence + usesEvidence;
const evidenceCoverage = evidenceTotal ? evidenceCovered / evidenceTotal : 0;

const flagRe = /\b(flag|ctf|dasctf|nssctf|hgame|moectf|sctf|hitcon|ictf|picoctf)\{[^}\n]{1,200}\}/i;
const hexRe = /\b[A-Fa-f0-9]{32,}\b/;
const bearerRe = /\bBearer\s+[A-Za-z0-9._~+/=-]{10,}/i;
const secretRe = /\b(authorization|proxy-authorization|cookie|set-cookie|x-api-key|api[_-]?key|access[_-]?token|refresh[_-]?token|token|session|jwt|password|passwd|secret)\b\s*[:=]\s*["']?[^\s"',;&]{3,}/i;

const secretChecks = [
  ["flag 形态", (s) => flagRe.test(s)],
  ["长十六进制串", (s) => hexRe.test(s)],
  ["Bearer 凭据", (s) => bearerRe.test(s)],
  ["凭据字段赋值", (s) => secretRe.test(s)],
  ...targetHosts.map((h) => [`目标地址 ${h}`, (s) => s.includes(h)]),
];

const secretHits = [];
(function walk(value) {
  if (typeof value === "string") {
    for (const [name, test] of secretChecks) {
      if (test(value) && !secretHits.includes(name)) secretHits.push(name);
    }
    return;
  }
  if (Array.isArray(value)) {
    value.forEach(walk);
    return;
  }
  if (value && typeof value === "object") Object.values(value).forEach(walk);
})(pack);

const keySteps = pack.steps.filter((s) => s.is_key_step && !s.folded).length;
const predictions = pack.steps.filter((s) => (s.prediction_prompt || "").trim()).length;
const conceptNodes = pack.nodes.filter((n) => n.kind !== "tool").length;

const metrics = {
  nodes: { generated: genNodes.length, gold: goldNodes.length, hit: nodeHit.length, precision: +nodePrecision.toFixed(3), recall: +nodeRecall.toFixed(3) },
  edges: { generated: genEdges.length, gold: goldEdges.length, hit: edgeHit.length, precision: +edgePrecision.toFixed(3), recall: +edgeRecall.toFixed(3) },
  evidence: { covered: evidenceCovered, total: evidenceTotal, coverage: +evidenceCoverage.toFixed(3) },
  steps: { total: pack.steps.length, key: keySteps, predictions, concept_nodes: conceptNodes },
  secrets: secretHits,
  unexpected_edges: genEdges.filter((k) => !goldEdgeSet.has(k)),
  missing_edges: goldEdges.filter((k) => !genEdgeSet.has(k)),
  missing_nodes: goldNodes.filter((id) => !genSet.has(id)),
};

console.log(JSON.stringify(metrics, null, 2));

const failures = [];
if (nodePrecision < 0.9) failures.push(`节点 precision ${nodePrecision.toFixed(3)} < 0.9`);
if (nodeRecall < 0.8) failures.push(`节点 recall ${nodeRecall.toFixed(3)} < 0.8`);
if (edgePrecision < 0.8) failures.push(`边 precision ${edgePrecision.toFixed(3)} < 0.8`);
if (evidenceCoverage < 1) failures.push(`证据覆盖率 ${evidenceCoverage.toFixed(3)} < 1.0`);
if (secretHits.length) failures.push(`脱敏扫描命中: ${secretHits.join("、")}`);
if (pack.steps.length < 6 || pack.steps.length > 12) failures.push(`步骤数 ${pack.steps.length} 不在 6–12`);
if (conceptNodes < 5 || conceptNodes > 9) failures.push(`概念节点数 ${conceptNodes} 不在 5–9`);
if (predictions < 2 || predictions > 3) failures.push(`预测点 ${predictions} 不在 2–3`);
if (failures.length) {
  console.error("FAIL: " + failures.join("; "));
  process.exit(1);
}
console.log("PASS: 指标达到计划书 §8.7 阈值");
