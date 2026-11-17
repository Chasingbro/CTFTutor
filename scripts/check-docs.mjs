#!/usr/bin/env node
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const repo = fileURLToPath(new URL('../', import.meta.url));
const statuses = new Set(['planned', 'active', 'blocked', 'done', 'accepted', 'deferred', 'dropped']);
const authorization = /授权|重启|额度|订阅|合并|提交.*平台|全链路|现在就跑|允许执行/;
const empty = value => !value || /^(null|~)$/i.test(value);

function contained(root, target) {
  const relative = path.relative(root, target);
  return relative !== '..' && !relative.startsWith(`..${path.sep}`) && !path.isAbsolute(relative);
}

export function checkDocs(root, { base } = {}) {
  root = fs.realpathSync(root);
  const errors = [], messages = [];
  const coverage = { budgets: 0, cards: 0, feedback: 0, references: 0 };
  const fail = message => errors.push(message);
  function local(raw, from = root) {
    const value = decodeURIComponent(raw.split('#')[0].split('?')[0]);
    if (!value || path.isAbsolute(value) || /^[A-Za-z]:|^\\\\/.test(value)) throw new Error('必须是仓库内相对路径');
    const target = path.resolve(from, value);
    if (!contained(root, target) || !contained(root, fs.realpathSync(target))) throw new Error('路径越出仓库');
    return target;
  }
  function reference(raw, from, owner) {
    try { local(raw, from); coverage.references++; }
    catch { fail(`${owner}: 引用不存在或越界 (${raw})`); }
  }
  function scan(dir, predicate) {
    const found = [];
    function walk(current) {
      for (const entry of fs.readdirSync(current, { withFileTypes: true })) {
        const target = path.join(current, entry.name);
        if (entry.isSymbolicLink()) { fail(`${dir}: 不扫描符号链接 ${entry.name}`); continue; }
        if (entry.isDirectory()) walk(target);
        else if (entry.isFile() && predicate(entry.name)) found.push(target);
      }
    }
    try { walk(local(dir)); } catch { fail(`${dir}: 目录不存在或不可读取`); }
    if (!found.length) fail(`${dir}: 扫描零对象 (0)`);
    return found;
  }
  function links(file) {
    const text = fs.readFileSync(file, 'utf8');
    for (const m of text.matchAll(/\[[^\]]*\]\((<[^>]+>|[^)]+)\)/g)) {
      const raw = m[1].replace(/^<|>$/g, '').trim();
      if (!raw || /^(?:[a-z][a-z\d+.-]*:|#)/i.test(raw)) continue;
      reference(raw, path.dirname(file), path.relative(root, file));
    }
  }
  for (const [file, max] of [['AGENTS.md', 8192], ['.context/PROJECT_STATE.md', 4096]]) {
    try {
      const size = fs.statSync(local(file)).size; coverage.budgets++;
      if (size > max) fail(`${file}: ${size} 字节超过 ${max}`);
    } catch { fail(`${file}: 预算文件缺失`); }
  }
  for (const file of scan('tasks', name => name === 'card.md')) {
    coverage.cards++;
    const text = fs.readFileSync(file, 'utf8');
    const front = text.match(/^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)/)?.[1];
    const fields = {};
    for (const line of (front ?? '').split(/\r?\n/)) {
      const m = line.match(/^([a-z_]+):\s*(.*?)\s*$/);
      if (m) fields[m[1]] = m[2].replace(/^(['"])(.*)\1$/, '$2');
    }
    const owner = path.relative(root, file);
    if (!statuses.has(fields.status)) fail(`${owner}: 非法或缺失 status`);
    if (fields.status === 'accepted' && empty(fields.acceptance_source)) fail(`${owner}: accepted 缺少 acceptance_source`);
    for (const field of ['acceptance_source', 'plan', 'feedback']) {
      if (!empty(fields[field])) reference(fields[field], root, `${owner} ${field}`);
    }
    links(file);
  }
  for (const file of scan('feedback', name => name.endsWith('.html'))) {
    coverage.feedback++;
    const html = fs.readFileSync(file, 'utf8'), owner = path.relative(root, file);
    const scripts = [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script\s*>/gi)];
    if (!scripts.length) fail(`${owner}: 未扫描到内联脚本`);
    for (const [, attributes, script] of scripts) {
      if (/\bsrc\s*=/i.test(attributes)) { fail(`${owner}: 外部脚本未覆盖`); continue; }
      try { new vm.Script(script, { filename: owner }); } catch { fail(`${owner}: 内联脚本语法失败`); }
    }
    // 现有反馈既使用 fieldset，也使用 section.card；只检查授权语境的默认选择。
    const blocks = [...html.matchAll(/<(fieldset|section)\b[^>]*>([\s\S]*?)<\/\1\s*>/gi)];
    for (const [, , block] of blocks) {
      const context = block.replace(/<script\b[^>]*>[\s\S]*?<\/script>/gi, '').replace(/<[^>]*>/g, ' ');
      for (const input of block.matchAll(/<input\b[^>]*>/gi)) {
        if (/\schecked(?:\s|=|\/>|>)/i.test(input[0]) && authorization.test(context + input[0])) fail(`${owner}: 授权题默认选中`);
      }
    }
  }
  for (const file of ['docs/index.md', 'plans/README.md']) {
    const target = path.join(root, file);
    if (fs.existsSync(target)) links(target);
    else if (file === 'docs/index.md') fail(`${file}: 索引缺失`);
  }
  try {
    const config = JSON.parse(fs.readFileSync(local('.doc-keeper.json'), 'utf8'));
    if (!base) messages.push('时效: 未评估（未提供 --base）');
    else {
      if (!/^[a-f\d]{7,40}$/i.test(base)) throw new Error('--base 必须是有效 commit SHA');
      function git(args) {
        const result = spawnSync('git', args, { cwd: root, encoding: 'utf8', shell: false, maxBuffer: 8 * 1024 * 1024 });
        if (result.error) throw new Error('BLOCKED: git 工具不可用');
        if (result.status !== 0) throw new Error('git 比较失败或 --base SHA 不存在');
        return result.stdout;
      }
      git(['rev-parse', '--verify', `${base}^{commit}`]);
      const mapping = config.projectDocInputs;
      if (!mapping || !Object.keys(mapping).length) throw new Error('projectDocInputs 缺失或为空');
      for (const [doc, inputs] of Object.entries(mapping)) {
        local(doc);
        if (!Array.isArray(inputs) || !inputs.length || inputs.some(p => typeof p !== 'string' || p.startsWith('-') || p.startsWith(':') || p.includes('..') || path.isAbsolute(p))) throw new Error('projectDocInputs 必须为仓库相对 git pathspec 数组');
        const excludes = [':(exclude)upstream/**', ':(exclude)**/node_modules/**', ':(exclude)**/.next/**', ':(exclude)web/out/**'];
        const code = git(['diff', '--name-only', '-z', base, '--', ...inputs, ...excludes]);
        const untracked = git(['ls-files', '--others', '--exclude-standard', '-z', '--', ...inputs, ...excludes]);
        const changed = code || untracked;
        const docChanged = git(['diff', '--name-only', '-z', base, '--', doc]) || git(['ls-files', '--others', '--exclude-standard', '-z', '--', doc]);
        messages.push(changed
          ? `${doc}: 代码变更需复审；文档${docChanged ? '同轮已变更，仍需语义审阅' : '未同轮变更，仅告警，不强迫触碰'}；代码变化不等于内容过期`
          : `${doc}: 映射代码未变化（不是内容时效认证）`);
      }
    }
  } catch (error) { fail(`时效/配置: ${error.message}`); }
  messages.push('covers: 本地 projectDocInputs 不替代通用 covers；语义时效和用户真实确认需人工审阅');
  return { errors, messages, coverage };
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const args = process.argv.slice(2);
  if (args.length && (args.length !== 2 || args[0] !== '--base')) {
    console.error('用法: node scripts/check-docs.mjs [--base SHA]'); process.exitCode = 2;
  } else {
    const result = checkDocs(repo, { base: args[1] });
    console.log(`覆盖: budgets=${result.coverage.budgets} cards=${result.coverage.cards} feedback=${result.coverage.feedback} references=${result.coverage.references}`);
    for (const message of result.messages) console.log(message);
    for (const error of result.errors) console.error(`FAIL: ${error}`);
    console.log(`硬检查: ${result.errors.length ? 'FAIL' : 'PASS'} errors=${result.errors.length}`);
    process.exitCode = result.errors.length ? 1 : 0;
  }
}
