import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { pathToFileURL, fileURLToPath } from 'node:url';
import test from 'node:test';

const script = fileURLToPath(new URL('./check-docs.mjs', import.meta.url));
const { checkDocs } = await import(pathToFileURL(script));
function fixture(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ctf docs '));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const put = (p, text) => { fs.mkdirSync(path.dirname(path.join(root, p)), { recursive: true }); fs.writeFileSync(path.join(root, p), text); };
  put('AGENTS.md', '# Contract\n');
  put('.context/PROJECT_STATE.md', '热状态');
  put('docs/index.md', '[card](../tasks/topic/card.md)');
  put('tasks/topic/card.md', '---\nstatus: done\nacceptance_source: null\n---\n[plan](../../docs/index.md)');
  put('feedback/page.html', '<script>throw new Error("must not execute")</script>');
  put('.doc-keeper.json', JSON.stringify({ projectDocInputs: { 'docs/index.md': ['server/'] } }));
  return { root, put, run: (base) => checkDocs(root, { base }) };
}
test('valid fixtures compile scripts without executing; no base means unevaluated', t => {
  const f = fixture(t), r = f.run();
  assert.deepEqual(r.errors, []); assert.match(r.messages.join('\n'), /时效: 未评估/);
  assert.deepEqual(r.coverage, { budgets: 2, cards: 1, feedback: 1, references: 2 });
});
for (const [size, passes] of [[4096, true], [4097, false]]) test(`UTF-8 budget ${size}`, t => {
  const f = fixture(t); f.put('.context/PROJECT_STATE.md', '中'.repeat(1365) + 'a'.repeat(size - 4095));
  assert.equal(f.run().errors.length === 0, passes);
});
test('contract budget rejects 8193 bytes', t => { const f = fixture(t); f.put('AGENTS.md', 'x'.repeat(8193)); assert.match(f.run().errors.join(), /8192/); });
test('invalid inline JavaScript fails', t => { const f = fixture(t); f.put('feedback/page.html', "<script>const s='bad\nline';</script>"); assert.match(f.run().errors.join(), /脚本/); });
for (const dir of ['tasks', 'feedback']) test(`empty ${dir} fails coverage`, t => {
  const f = fixture(t); fs.rmSync(path.join(f.root, dir), { recursive: true }); fs.mkdirSync(path.join(f.root, dir)); assert.match(f.run().errors.join(), /零|0/);
});
test('missing inline script fails rather than silently skipping', t => { const f = fixture(t); f.put('feedback/page.html', '<p>no script</p>'); assert.match(f.run().errors.join(), /脚本/); });
for (const status of ['bogus', '', 'accepted']) test(`invalid/missing source status ${status}`, t => {
  const f = fixture(t); f.put('tasks/topic/card.md', `---\nstatus: ${status}\n---`); assert.ok(f.run().errors.length > 0);
});
for (const source of ['../outside.md', 'C:/outside.md', 'missing.md']) test(`reject acceptance source ${source}`, t => {
  const f = fixture(t); f.put('tasks/topic/card.md', `---\nstatus: accepted\nacceptance_source: ${source}\n---`); assert.ok(f.run().errors.length > 0);
});
test('accepted requires real repository source; fragment is allowed', t => {
  const f = fixture(t); f.put('tasks/topic/card.md', '---\nstatus: accepted\nacceptance_source: docs/index.md#answer\n---'); assert.deepEqual(f.run().errors, []);
});
test('symlink cannot escape source containment', t => {
  const f = fixture(t), outside = fs.mkdtempSync(path.join(os.tmpdir(), 'ctf outside '));
  t.after(() => fs.rmSync(outside, { recursive: true, force: true })); fs.writeFileSync(path.join(outside, 'source.md'), 'outside');
  fs.symlinkSync(outside, path.join(f.root, 'escape'), process.platform === 'win32' ? 'junction' : 'dir');
  f.put('tasks/topic/card.md', '---\nstatus: accepted\nacceptance_source: escape/source.md\n---'); assert.ok(f.run().errors.length > 0);
});
for (const [name, html, passes] of [
  ['authorization checked', '<fieldset><legend>重启服务授权</legend><label><input value="允许执行" checked>允许执行</label></fieldset>', false],
  ['ordinary preference checked', '<fieldset><legend>界面偏好</legend><label><input value="紧凑" checked>紧凑</label></fieldset>', true],
  ['authorization unselected', '<fieldset><legend>消耗订阅额度</legend><input value="现在就跑"></fieldset>', true],
  ['data-card authorization', '<section class="card"><h2>合并授权</h2><input checked value="允许合并"></section>', false],
]) test(name, t => { const f = fixture(t); f.put('feedback/page.html', html + '<script>void 0;</script>'); assert.equal(f.run().errors.length === 0, passes); });
test('broken index link fails', t => { const f = fixture(t); f.put('docs/index.md', '[missing](missing.md)'); assert.ok(f.run().errors.length > 0); });
test('invalid base is hard failure even without code changes', t => { const f = fixture(t); assert.ok(f.run('not-a-sha; whoami').errors.length > 0); });
test('well-formed nonexistent base is rejected by git rev-parse without a shell', t => {
  const f = fixture(t), base = '0'.repeat(40);
  const init = spawnSync('git', ['init'], { cwd: f.root, encoding: 'utf8', shell: false });
  assert.equal(init.status, 0, init.stderr);
  const verify = spawnSync('git', ['rev-parse', '--verify', `${base}^{commit}`], { cwd: f.root, encoding: 'utf8', shell: false });
  assert.equal(verify.error, undefined);
  assert.notEqual(verify.status, 0);
  assert.match(verify.stderr, /fatal:/);
  assert.deepEqual(f.run(base).errors, ['时效/配置: git 比较失败或 --base SHA 不存在']);
});
test('git mapping compares changes, only advises review, handles spaces and no shell', t => {
  const f = fixture(t);
  const git = (...args) => { const r = spawnSync('git', args, { cwd: f.root, encoding: 'utf8', shell: false }); assert.equal(r.status, 0, r.stderr); return r.stdout.trim(); };
  git('init'); git('add', 'AGENTS.md', '.context/PROJECT_STATE.md', 'tasks/topic/card.md', 'docs/index.md', 'feedback/page.html', '.doc-keeper.json');
  git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-m', 'fixture baseline');
  const base = git('rev-parse', 'HEAD'); f.put('server/a.go', 'package server'); git('add', 'server/a.go');
  const r = f.run(base); assert.deepEqual(r.errors, []); assert.match(r.messages.join(), /代码变更需复审/); assert.match(r.messages.join(), /不是.*过期|不等于.*过期/);
});
test('CLI anchors repo to import.meta.url outside caller cwd', t => {
  const f = fixture(t); const cli = spawnSync(process.execPath, [script], { cwd: f.root, encoding: 'utf8', shell: false });
  assert.match(cli.stdout, /覆盖/); assert.doesNotMatch(cli.stdout, /cards=1\b/);
});
