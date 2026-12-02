import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { sha256File, backupSkill, applyAppend, restoreSkill, verifyPatchShape } from './skill-apply.mjs';

function tempRoot() {
  return fs.mkdtempSync(path.join(os.tmpdir(), 'skill-'));
}

function tempSkill(name = 'ctf-web', body = '# CTF Web\n') {
  const root = tempRoot();
  fs.mkdirSync(path.join(root, name), { recursive: true });
  fs.writeFileSync(path.join(root, name, 'SKILL.md'), body);
  return root;
}

test('追加保留原文且可回滚', () => {
  const dir = tempRoot();
  fs.mkdirSync(path.join(dir, 'ctf-web'), { recursive: true });
  const f = path.join(dir, 'ctf-web', 'SKILL.md');
  fs.writeFileSync(f, '# CTF Web\n');
  const before = sha256File(f);
  const stamp = backupSkill(dir, 'ctf-web', 't1');
  applyAppend(dir, 'ctf-web', '\n## 常见坑\n- 上传目录先确认可执行。\n');
  assert.match(fs.readFileSync(f, 'utf8'), /上传目录/);
  restoreSkill(dir, 'ctf-web', stamp);
  assert.equal(sha256File(f), before);
});

test('追加保留原文字节且返回前后 sha', () => {
  const original = '# CTF Web\n\n已有内容。\n';
  const root = tempSkill('ctf-web', original);
  const file = path.join(root, 'ctf-web', 'SKILL.md');
  const preSha = sha256File(file);
  const result = applyAppend(root, 'ctf-web', '\n## 常见坑\n- 先看 robots.txt。\n');

  assert.equal(result.path, file);
  assert.equal(result.beforeSha, preSha);
  assert.notEqual(result.afterSha, result.beforeSha);
  const text = fs.readFileSync(file, 'utf8');
  assert.equal(text, `${original}\n## 常见坑\n- 先看 robots.txt。\n`);
  assert.equal(result.afterSha, sha256File(file));
});

test('追加前补齐缺失的结尾换行，并用换行收尾', () => {
  const root = tempSkill('ctf-web', '# CTF Web'); // 无结尾换行
  const file = path.join(root, 'ctf-web', 'SKILL.md');
  applyAppend(root, 'ctf-web', '## 追加');
  assert.equal(fs.readFileSync(file, 'utf8'), '# CTF Web\n## 追加\n');
});

test('备份返回 data/skill-backups/<stamp>/<skill>/SKILL.md 且内容一致', () => {
  const root = tempSkill('ctf-web', '# CTF Web\n');
  const source = path.join(root, 'ctf-web', 'SKILL.md');
  const backup = backupSkill(root, 'ctf-web', '20261201T000000Z');

  assert.equal(backup, path.join(root, 'data', 'skill-backups', '20261201T000000Z', 'ctf-web', 'SKILL.md'));
  assert.equal(fs.readFileSync(backup, 'utf8'), fs.readFileSync(source, 'utf8'));
  assert.equal(sha256File(backup), sha256File(source));
});

test('同 stamp 目录已存在时拒绝备份，不覆盖既有备份', () => {
  const root = tempSkill('ctf-web', '# v1\n');
  backupSkill(root, 'ctf-web', 't1');
  fs.writeFileSync(path.join(root, 'ctf-web', 'SKILL.md'), '# v2\n');
  assert.throws(() => backupSkill(root, 'ctf-web', 't1'), /已存在|exist/i);

  const backup = path.join(root, 'data', 'skill-backups', 't1', 'ctf-web', 'SKILL.md');
  assert.equal(fs.readFileSync(backup, 'utf8'), '# v1\n');
});

test('restoreSkill 接受 stamp 名与 backupSkill 返回的路径，并返回原始 sha', () => {
  const root = tempSkill('ctf-web', '# CTF Web\n');
  const file = path.join(root, 'ctf-web', 'SKILL.md');
  const before = sha256File(file);

  const backupPath = backupSkill(root, 'ctf-web', 'by-name');
  applyAppend(root, 'ctf-web', '\n## 坑\n- x\n');
  const restored = restoreSkill(root, 'ctf-web', 'by-name');
  assert.equal(restored.sha, before);
  assert.equal(restored.path, file);
  assert.equal(sha256File(file), before);

  applyAppend(root, 'ctf-web', '\n## 坑\n- y\n');
  const restoredByPath = restoreSkill(root, 'ctf-web', backupPath);
  assert.equal(restoredByPath.sha, before);
  assert.equal(fs.readFileSync(file, 'utf8'), '# CTF Web\n');
});

test('备份缺失时 restoreSkill 报错且不改动文件', () => {
  const root = tempSkill('ctf-web', '# CTF Web\n');
  const file = path.join(root, 'ctf-web', 'SKILL.md');
  const before = sha256File(file);
  assert.throws(() => restoreSkill(root, 'ctf-web', 'nope'), /不存在|missing/i);
  assert.equal(sha256File(file), before);
});

test('verifyPatchShape 拒绝空补丁', () => {
  for (const patch of ['', '   \n\n', null, undefined, 42]) {
    const verdict = verifyPatchShape(patch);
    assert.equal(verdict.ok, false);
    assert.match(verdict.reason, /空/);
  }
});

test('verifyPatchShape 拒绝超过 20 行的补丁', () => {
  const ok20 = Array.from({ length: 20 }, (_, i) => `- 第 ${i + 1} 行`).join('\n');
  assert.equal(verifyPatchShape(ok20).ok, true);

  const bad21 = Array.from({ length: 21 }, (_, i) => `- 第 ${i + 1} 行`).join('\n');
  const verdict = verifyPatchShape(bad21);
  assert.equal(verdict.ok, false);
  assert.match(verdict.reason, /20/);
});

test('verifyPatchShape 拒绝超过 2000 字节的补丁', () => {
  const multibyte = '附'.repeat(700); // 2100 字节，行数只有 1
  const verdict = verifyPatchShape(multibyte);
  assert.equal(verdict.ok, false);
  assert.match(verdict.reason, /2000/);
  assert.equal(verifyPatchShape('a'.repeat(2000)).ok, true);
});

test('verifyPatchShape 拒绝恰好为 --- 的行', () => {
  assert.equal(verifyPatchShape('## 坑\n- a\n').ok, true);
  const verdict = verifyPatchShape('## 坑\n---\n- a\n');
  assert.equal(verdict.ok, false);
  assert.match(verdict.reason, /---/);
});

test('applyAppend 拒绝不合形补丁且不改动文件', () => {
  const root = tempSkill('ctf-web', '# CTF Web\n');
  const file = path.join(root, 'ctf-web', 'SKILL.md');
  const before = sha256File(file);
  assert.throws(() => applyAppend(root, 'ctf-web', '   '), /空/);
  assert.throws(() => applyAppend(root, 'ctf-web', '---\n## x\n'), /---/);
  assert.throws(() => applyAppend(root, 'ctf-web', Array.from({ length: 21 }, () => '- x').join('\n')), /20/);
  assert.equal(sha256File(file), before);
  assert.equal(fs.readdirSync(path.join(root, 'ctf-web')).length, 1);
});

test('缺少 SKILL.md 的技能目录被拒绝', () => {
  const root = tempRoot();
  fs.mkdirSync(path.join(root, 'ctf-empty'), { recursive: true });
  assert.throws(() => sha256File(path.join(root, 'ctf-empty', 'SKILL.md')), /ENOENT|no such file/i);
  assert.throws(() => backupSkill(root, 'ctf-empty', 't1'), /SKILL\.md/);
  assert.throws(() => applyAppend(root, 'ctf-empty', '## x\n'), /SKILL\.md/);
});

test('拒绝逃出技能根目录的 skill 名与含分隔符的 stamp', () => {
  const root = tempSkill('ctf-web');
  for (const skill of ['../ctf-web', '..\\ctf-web', 'a/../b', '/etc', 'a/b', '']) {
    assert.throws(() => backupSkill(root, skill, 't1'), /skill/i, `backupSkill 接受了 ${JSON.stringify(skill)}`);
    assert.throws(() => applyAppend(root, skill, '## x\n'), /skill/i, `applyAppend 接受了 ${JSON.stringify(skill)}`);
    assert.throws(() => restoreSkill(root, skill, 't1'), /skill/i, `restoreSkill 接受了 ${JSON.stringify(skill)}`);
  }
  for (const stamp of ['../escape', 'a/b', 'a\\b', '', '..']) {
    assert.throws(() => backupSkill(root, 'ctf-web', stamp), /stamp/i, `backupSkill 接受了 ${JSON.stringify(stamp)}`);
    assert.throws(() => restoreSkill(root, 'ctf-web', stamp), /stamp/i, `restoreSkill 接受了 ${JSON.stringify(stamp)}`);
  }
});

test('恢复备份后工作区不残留临时文件', () => {
  const root = tempSkill('ctf-web');
  const backup = backupSkill(root, 'ctf-web', 't1');
  applyAppend(root, 'ctf-web', '## 追加\n');
  restoreSkill(root, 'ctf-web', 't1');
  assert.ok(fs.existsSync(backup));
  assert.deepEqual(fs.readdirSync(path.join(root, 'ctf-web')), ['SKILL.md']);
  assert.deepEqual(fs.readdirSync(path.dirname(backup)), ['SKILL.md']);
});
