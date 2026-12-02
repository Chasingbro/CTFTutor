// 技能补丁宿主侧应用（benchmark harness P5-1）：sha256 → 备份 → 追加 → 恢复。
// 只允许追加：不改 frontmatter、不新建技能目录；服务端不写 skills/，写盘仅发生在宿主机工作区。
// 备份根为 <skillRoot>/data/skill-backups/<stamp>/<skill>/SKILL.md，stamp 由调用方给 UTC 时间戳。
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';

const SKILL_FILE = 'SKILL.md';
const BACKUP_ROOT = path.join('data', 'skill-backups');
const MAX_PATCH_LINES = 20;
const MAX_PATCH_BYTES = 2000;

function sha256(data) {
  return crypto.createHash('sha256').update(data).digest('hex');
}

export function sha256File(file) {
  return sha256(fs.readFileSync(file));
}

// skill 与 stamp 都必须是单一路径段：含分隔符或 . / .. 一律拒绝，避免写出技能根或备份根。
function assertSegment(value, label) {
  if (typeof value !== 'string' || value.trim() === '') {
    throw new Error(`${label} 不能为空`);
  }
  if (/[\\/]/.test(value)) {
    throw new Error(`${label} 不得包含路径分隔符: ${value}`);
  }
  if (value === '.' || value === '..') {
    throw new Error(`${label} 不得为相对路径片段: ${value}`);
  }
  if (value.includes(':') || value.includes('\0')) {
    throw new Error(`${label} 含非法字符: ${value}`);
  }
}

function skillFile(skillRoot, skill) {
  assertSegment(skill, 'skill');
  const root = path.resolve(skillRoot);
  const skillDir = path.resolve(root, skill);
  if (path.relative(root, skillDir) !== skill) {
    throw new Error(`skill 路径越界: ${skill}`);
  }
  const file = path.join(skillDir, SKILL_FILE);
  if (!fs.existsSync(file) || !fs.statSync(file).isFile()) {
    throw new Error(`技能缺少 ${SKILL_FILE}: ${skill}`);
  }
  return file;
}

// 备份先写临时文件再 rename，避免半截备份被误当作可恢复副本。
function writeAtomic(file, data, mode) {
  const temp = `${file}.tmp-${crypto.randomBytes(6).toString('hex')}`;
  try {
    fs.writeFileSync(temp, data, mode === undefined ? undefined : { mode });
    fs.renameSync(temp, file);
  } catch (error) {
    fs.rmSync(temp, { force: true });
    throw error;
  }
}

function ensureTrailingNewline(buffer) {
  if (buffer.length && buffer[buffer.length - 1] === 0x0a) return buffer;
  return Buffer.concat([buffer, Buffer.from('\n')]);
}

// 行数按「排除末尾换行产生的空段、其余空行照算」统计，比只数非空行更严。
export function verifyPatchShape(patch) {
  if (typeof patch !== 'string' || patch.trim() === '') {
    return { ok: false, reason: '补丁为空' };
  }
  const bytes = Buffer.byteLength(patch, 'utf8');
  if (bytes > MAX_PATCH_BYTES) {
    return { ok: false, reason: `补丁 ${bytes} 字节超过 ${MAX_PATCH_BYTES} 字节上限` };
  }
  const lines = patch.replace(/\r\n/g, '\n').split('\n');
  if (lines[lines.length - 1] === '') lines.pop();
  if (lines.length > MAX_PATCH_LINES) {
    return { ok: false, reason: `补丁 ${lines.length} 行超过 ${MAX_PATCH_LINES} 行上限` };
  }
  if (lines.some(line => line.trimEnd() === '---')) {
    return { ok: false, reason: '补丁不得包含 --- 行：会改写 frontmatter 边界' };
  }
  return { ok: true };
}

export function backupSkill(skillRoot, skill, stamp) {
  const file = skillFile(skillRoot, skill);
  assertSegment(stamp, 'stamp');
  const dir = path.resolve(skillRoot, BACKUP_ROOT, stamp, skill);
  if (fs.existsSync(dir)) {
    throw new Error(`备份目录已存在，拒绝覆盖: ${dir}`);
  }
  fs.mkdirSync(dir, { recursive: true });

  const data = fs.readFileSync(file);
  const backupPath = path.join(dir, SKILL_FILE);
  writeAtomic(backupPath, data, fs.statSync(file).mode & 0o777);
  const copied = sha256File(backupPath);
  if (copied !== sha256(data)) {
    throw new Error(`备份 sha 校验失败: ${backupPath}`);
  }
  return backupPath;
}

export function applyAppend(skillRoot, skill, patch) {
  const verdict = verifyPatchShape(patch);
  if (!verdict.ok) throw new Error(`补丁不合形: ${verdict.reason}`);
  const file = skillFile(skillRoot, skill);

  const before = fs.readFileSync(file);
  const next = Buffer.concat([ensureTrailingNewline(before), ensureTrailingNewline(Buffer.from(patch, 'utf8'))]);
  writeAtomic(file, next, fs.statSync(file).mode & 0o777);
  return { path: file, beforeSha: sha256(before), afterSha: sha256File(file) };
}

// 第三参数接受 stamp 名，也接受 backupSkill 的返回值（绝对路径），两者都要求落在备份根内。
function backupFile(skillRoot, skill, stamp) {
  const backupRoot = path.resolve(skillRoot, BACKUP_ROOT);
  const looksLikePath = typeof stamp === 'string'
    && (stamp.includes('/') || stamp.includes('\\') || path.isAbsolute(stamp) || stamp.endsWith(SKILL_FILE));
  if (!looksLikePath) {
    assertSegment(stamp, 'stamp');
    return path.join(backupRoot, stamp, skill, SKILL_FILE);
  }
  const resolved = path.isAbsolute(stamp) ? path.resolve(stamp) : path.resolve(skillRoot, stamp);
  if (!resolved.startsWith(backupRoot + path.sep)) {
    throw new Error(`stamp 非法：备份路径越出备份根 ${stamp}`);
  }
  if (path.basename(resolved) !== SKILL_FILE || path.basename(path.dirname(resolved)) !== skill) {
    throw new Error(`stamp 非法：备份路径与技能不匹配 ${stamp}`);
  }
  return resolved;
}

export function restoreSkill(skillRoot, skill, stamp) {
  const file = skillFile(skillRoot, skill);
  const backupPath = backupFile(skillRoot, skill, stamp);
  if (!fs.existsSync(backupPath) || !fs.statSync(backupPath).isFile()) {
    throw new Error(`备份不存在或不是文件: ${backupPath}`);
  }
  const data = fs.readFileSync(backupPath);
  writeAtomic(file, data, fs.statSync(file).mode & 0o777);
  const sha = sha256File(file);
  if (sha !== sha256(data)) {
    throw new Error(`恢复后 sha 校验失败: ${file}`);
  }
  return { path: file, sha };
}
