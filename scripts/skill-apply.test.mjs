import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { sha256File, backupSkill, applyAppend, restoreSkill, verifyPatchShape } from './skill-apply.mjs';

// 技能根模拟 `--skill-root ./skills`，备份根独立且落在临时目录内，用完即删。
function layout(t, name = 'ctf-web', body = '# CTF Web\n') {
  const base = fs.mkdtempSync(path.join(os.tmpdir(), 'skill-'));
  t.after(() => fs.rmSync(base, { recursive: true, force: true }));
  const skillRoot = path.join(base, 'skills');
  const backupsRoot = path.join(base, 'data', 'skill-backups');
  fs.mkdirSync(path.join(skillRoot, name), { recursive: true });
  fs.writeFileSync(path.join(skillRoot, name, 'SKILL.md'), body);
  return { base, skillRoot, backupsRoot, file: path.join(skillRoot, name, 'SKILL.md') };
}

test('追加保留原文且可回滚', t => {
  const { skillRoot, backupsRoot, file } = layout(t);
  const before = sha256File(file);
  const stamp = backupSkill(skillRoot, 'ctf-web', 't1', backupsRoot);
  applyAppend(skillRoot, 'ctf-web', '\n## 常见坑\n- 上传目录先确认可执行。\n');
  assert.match(fs.readFileSync(file, 'utf8'), /上传目录/);
  restoreSkill(skillRoot, 'ctf-web', stamp, backupsRoot);
  assert.equal(sha256File(file), before);
});

test('追加保留原文字节且返回前后 sha', t => {
  const original = '# CTF Web\n\n已有内容。\n';
  const { skillRoot, file } = layout(t, 'ctf-web', original);
  const preSha = sha256File(file);
  const result = applyAppend(skillRoot, 'ctf-web', '\n## 常见坑\n- 先看 robots.txt。\n');

  assert.equal(result.path, file);
  assert.equal(result.beforeSha, preSha);
  assert.notEqual(result.afterSha, result.beforeSha);
  const text = fs.readFileSync(file, 'utf8');
  assert.equal(text, `${original}\n## 常见坑\n- 先看 robots.txt。\n`);
  assert.equal(result.afterSha, sha256File(file));
});

test('追加前补齐缺失的结尾换行，并用换行收尾', t => {
  const { skillRoot, file } = layout(t, 'ctf-web', '# CTF Web'); // 无结尾换行
  applyAppend(skillRoot, 'ctf-web', '## 追加');
  assert.equal(fs.readFileSync(file, 'utf8'), '# CTF Web\n## 追加\n');
});

test('备份落在显式备份根下且内容一致', t => {
  const { skillRoot, backupsRoot, file } = layout(t);
  const backup = backupSkill(skillRoot, 'ctf-web', '20261201T000000Z', backupsRoot);

  assert.equal(backup, path.join(backupsRoot, '20261201T000000Z', 'ctf-web', 'SKILL.md'));
  assert.equal(fs.readFileSync(backup, 'utf8'), fs.readFileSync(file, 'utf8'));
  assert.equal(sha256File(backup), sha256File(file));
});

test('./skills 风格的技能根只在备份根下留下备份文件', t => {
  const { skillRoot, backupsRoot } = layout(t);

  const backup = backupSkill(skillRoot, 'ctf-web', '20261202T000000Z', backupsRoot);
  assert.equal(backup, path.join(backupsRoot, '20261202T000000Z', 'ctf-web', 'SKILL.md'));

  // 技能根除了原技能目录不得多出任何东西（尤其不能出现 data/）
  assert.deepEqual(fs.readdirSync(skillRoot), ['ctf-web']);
  assert.deepEqual(fs.readdirSync(path.join(skillRoot, 'ctf-web')), ['SKILL.md']);
  assert.equal(fs.existsSync(path.join(skillRoot, 'data')), false);

  applyAppend(skillRoot, 'ctf-web', '## 追加\n');
  restoreSkill(skillRoot, 'ctf-web', '20261202T000000Z', backupsRoot);
  assert.deepEqual(fs.readdirSync(skillRoot), ['ctf-web']);
});

test('默认备份根是 cwd/data/skill-backups，不写进技能根', t => {
  const cwd = process.cwd();
  t.after(() => process.chdir(cwd));
  const { base, skillRoot } = layout(t);
  process.chdir(base);

  const backup = backupSkill(skillRoot, 'ctf-web', 't1');
  assert.equal(backup, path.join(base, 'data', 'skill-backups', 't1', 'ctf-web', 'SKILL.md'));
  assert.equal(fs.existsSync(path.join(skillRoot, 'data')), false);
});

test('同 stamp 目录已存在时拒绝备份，不覆盖既有备份', t => {
  const { skillRoot, backupsRoot, file } = layout(t, 'ctf-web', '# v1\n');
  backupSkill(skillRoot, 'ctf-web', 't1', backupsRoot);
  fs.writeFileSync(file, '# v2\n');
  assert.throws(() => backupSkill(skillRoot, 'ctf-web', 't1', backupsRoot), /已存在|exist/i);

  const backup = path.join(backupsRoot, 't1', 'ctf-web', 'SKILL.md');
  assert.equal(fs.readFileSync(backup, 'utf8'), '# v1\n');
});

test('源文件读取失败时不留下空备份目录', t => {
  const { skillRoot, backupsRoot, file } = layout(t);
  const realReadFileSync = fs.readFileSync;
  fs.readFileSync = (target, ...rest) => {
    if (path.resolve(target) === path.resolve(file)) {
      throw new Error(`EACCES: 读取失败 ${target}`);
    }
    return realReadFileSync.call(fs, target, ...rest);
  };
  t.after(() => {
    fs.readFileSync = realReadFileSync;
  });

  assert.throws(() => backupSkill(skillRoot, 'ctf-web', 't1', backupsRoot), /EACCES/);
  assert.equal(fs.existsSync(path.join(backupsRoot, 't1')), false);
  assert.deepEqual(fs.readdirSync(skillRoot), ['ctf-web']);
});

test('restoreSkill 接受 stamp 名与 backupSkill 返回的路径，并返回原始 sha', t => {
  const { skillRoot, backupsRoot, file } = layout(t);
  const before = sha256File(file);

  const backupPath = backupSkill(skillRoot, 'ctf-web', 'by-name', backupsRoot);
  applyAppend(skillRoot, 'ctf-web', '\n## 坑\n- x\n');
  const restored = restoreSkill(skillRoot, 'ctf-web', 'by-name', backupsRoot);
  assert.equal(restored.sha, before);
  assert.equal(restored.path, file);
  assert.equal(sha256File(file), before);

  applyAppend(skillRoot, 'ctf-web', '\n## 坑\n- y\n');
  const restoredByPath = restoreSkill(skillRoot, 'ctf-web', backupPath, backupsRoot);
  assert.equal(restoredByPath.sha, before);
  assert.equal(fs.readFileSync(file, 'utf8'), '# CTF Web\n');
});

test('备份缺失时 restoreSkill 报错且不改动文件', t => {
  const { skillRoot, backupsRoot, file } = layout(t);
  const before = sha256File(file);
  assert.throws(() => restoreSkill(skillRoot, 'ctf-web', 'nope', backupsRoot), /不存在|missing/i);
  assert.equal(sha256File(file), before);
});

test('路径形式 stamp 越出备份根或与技能不匹配时被拒绝', t => {
  const { base, skillRoot, backupsRoot } = layout(t);
  const outside = path.join(base, 'outside', 't1', 'ctf-web', 'SKILL.md');
  fs.mkdirSync(path.dirname(outside), { recursive: true });
  fs.writeFileSync(outside, '# 越界\n');
  assert.throws(() => restoreSkill(skillRoot, 'ctf-web', outside, backupsRoot), /备份根/);

  const mismatch = path.join(backupsRoot, 't1', 'other-skill', 'SKILL.md');
  fs.mkdirSync(path.dirname(mismatch), { recursive: true });
  fs.writeFileSync(mismatch, '# 别的技能\n');
  assert.throws(() => restoreSkill(skillRoot, 'ctf-web', mismatch, backupsRoot), /不匹配/);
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

test('verifyPatchShape 先把 CR 与 CRLF 归一成 LF 再做形状检查', () => {
  assert.equal(verifyPatchShape('## 坑\r\n- a\r\n').ok, true);

  const loneCr = verifyPatchShape('## 坑\r---\r- a\r');
  assert.equal(loneCr.ok, false);
  assert.match(loneCr.reason, /---/);

  const crlf = verifyPatchShape('## 坑\r\n---\r\n- a\r\n');
  assert.equal(crlf.ok, false);
  assert.match(crlf.reason, /---/);
});

test('applyAppend 把 CRLF 补丁归一成 LF 后追加', t => {
  const { skillRoot, file } = layout(t, 'ctf-web', '# CTF Web\n');
  applyAppend(skillRoot, 'ctf-web', '## 坑\r\n- 先看 robots.txt\r\n');
  assert.equal(fs.readFileSync(file, 'utf8'), '# CTF Web\n## 坑\n- 先看 robots.txt\n');
});

test('applyAppend 拒绝不合形补丁且不改动文件', t => {
  const { skillRoot, file } = layout(t);
  const before = sha256File(file);
  assert.throws(() => applyAppend(skillRoot, 'ctf-web', '   '), /空/);
  assert.throws(() => applyAppend(skillRoot, 'ctf-web', '---\n## x\n'), /---/);
  assert.throws(() => applyAppend(skillRoot, 'ctf-web', Array.from({ length: 21 }, () => '- x').join('\n')), /20/);
  assert.throws(() => applyAppend(skillRoot, 'ctf-web', '附'.repeat(700)), /2000/);
  assert.equal(sha256File(file), before);
  assert.equal(fs.readdirSync(path.join(skillRoot, 'ctf-web')).length, 1);
});

test('缺少 SKILL.md 的技能目录被拒绝', t => {
  const { skillRoot, backupsRoot } = layout(t);
  fs.mkdirSync(path.join(skillRoot, 'ctf-empty'), { recursive: true });
  assert.throws(() => sha256File(path.join(skillRoot, 'ctf-empty', 'SKILL.md')), /ENOENT|no such file/i);
  assert.throws(() => backupSkill(skillRoot, 'ctf-empty', 't1', backupsRoot), /SKILL\.md/);
  assert.throws(() => applyAppend(skillRoot, 'ctf-empty', '## x\n'), /SKILL\.md/);
});

test('拒绝逃出技能目录的 skill 名与非法 stamp', t => {
  const { skillRoot, backupsRoot } = layout(t);
  for (const skill of ['../ctf-web', '..\\ctf-web', 'a/../b', '/etc', 'a/b', '']) {
    assert.throws(
      () => backupSkill(skillRoot, skill, 't1', backupsRoot),
      /skill/i,
      `backupSkill 接受了 ${JSON.stringify(skill)}`,
    );
    assert.throws(() => applyAppend(skillRoot, skill, '## x\n'), /skill/i, `applyAppend 接受了 ${JSON.stringify(skill)}`);
    assert.throws(
      () => restoreSkill(skillRoot, skill, 't1', backupsRoot),
      /skill/i,
      `restoreSkill 接受了 ${JSON.stringify(skill)}`,
    );
  }
  for (const stamp of ['../escape', 'a/b', 'a\\b', '', '..', '2026-12-01T00:00:00Z']) {
    assert.throws(
      () => backupSkill(skillRoot, 'ctf-web', stamp, backupsRoot),
      /stamp/i,
      `backupSkill 接受了 ${JSON.stringify(stamp)}`,
    );
    assert.throws(
      () => restoreSkill(skillRoot, 'ctf-web', stamp, backupsRoot),
      /stamp/i,
      `restoreSkill 接受了 ${JSON.stringify(stamp)}`,
    );
  }
});

test('恢复备份后工作区不残留临时文件', t => {
  const { skillRoot, backupsRoot } = layout(t);
  const backup = backupSkill(skillRoot, 'ctf-web', 't1', backupsRoot);
  applyAppend(skillRoot, 'ctf-web', '## 追加\n');
  restoreSkill(skillRoot, 'ctf-web', 't1', backupsRoot);
  assert.ok(fs.existsSync(backup));
  assert.deepEqual(fs.readdirSync(path.join(skillRoot, 'ctf-web')), ['SKILL.md']);
  assert.deepEqual(fs.readdirSync(path.dirname(backup)), ['SKILL.md']);
});
