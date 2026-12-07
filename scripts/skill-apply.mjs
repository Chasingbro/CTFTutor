// 技能补丁宿主侧应用（benchmark harness P5-1）：sha256 → 备份 → 追加 → 恢复。
// 只允许追加：不改 frontmatter、不新建技能目录；服务端不写 skills/，写盘仅发生在宿主机工作区。
// 备份根与技能根解耦：默认 <cwd>/data/skill-backups/<stamp>/<skill>/SKILL.md（已被 /.gitignore 覆盖），
// 调用方也可显式传入备份根；否则 `--skill-root ./skills` 会把备份写进受版本控制的 skills/ 目录树。
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';

const SKILL_FILE = 'SKILL.md';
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

// Windows 上 path.relative 不区分盘符大小写，比字符串前缀比较更稳。
function isInside(root, target) {
  const rel = path.relative(root, target);
  return rel !== '' && rel !== '..' && !rel.startsWith(`..${path.sep}`) && !path.isAbsolute(rel);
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

// 补丁里的 CR 与 CRLF 统一成 LF：孤立的 \r 不换行，能把 `---` 行藏在别的行里绕过形状检查。
function normalizePatch(patch) {
  return typeof patch === 'string' ? patch.replace(/\r\n?/g, '\n') : patch;
}

// 行数按「排除末尾换行产生的空段、其余空行照算」统计，比只数非空行更严。
export function verifyPatchShape(patch) {
  if (typeof patch !== 'string' || patch.trim() === '') {
    return { ok: false, reason: '补丁为空' };
  }
  const text = normalizePatch(patch);
  const bytes = Buffer.byteLength(text, 'utf8');
  if (bytes > MAX_PATCH_BYTES) {
    return { ok: false, reason: `补丁 ${bytes} 字节超过 ${MAX_PATCH_BYTES} 字节上限` };
  }
  const lines = text.split('\n');
  if (lines[lines.length - 1] === '') lines.pop();
  if (lines.length > MAX_PATCH_LINES) {
    return { ok: false, reason: `补丁 ${lines.length} 行超过 ${MAX_PATCH_LINES} 行上限` };
  }
  if (lines.some(line => line.trimEnd() === '---')) {
    return { ok: false, reason: '补丁不得包含 --- 行：会改写 frontmatter 边界' };
  }
  return { ok: true };
}

export function backupSkill(skillRoot, skill, stamp, backupsRoot = path.resolve('data', 'skill-backups')) {
  const file = skillFile(skillRoot, skill);
  assertSegment(stamp, 'stamp');
  // 先读源文件并算定 sha 再建目录：读取失败时不留下空的 <stamp>/<skill> 目录。
  const data = fs.readFileSync(file);
  const sourceSha = sha256(data);

  const dir = path.resolve(backupsRoot, stamp, skill);
  if (fs.existsSync(dir)) {
    throw new Error(`备份目录已存在，拒绝覆盖: ${dir}`);
  }
  fs.mkdirSync(dir, { recursive: true });

  const backupPath = path.join(dir, SKILL_FILE);
  writeAtomic(backupPath, data, fs.statSync(file).mode & 0o777);
  if (sha256File(backupPath) !== sourceSha) {
    throw new Error(`备份 sha 校验失败: ${backupPath}`);
  }
  return backupPath;
}

export function applyAppend(skillRoot, skill, patch) {
  const verdict = verifyPatchShape(patch);
  if (!verdict.ok) throw new Error(`补丁不合形: ${verdict.reason}`);
  const file = skillFile(skillRoot, skill);

  const before = fs.readFileSync(file);
  const addition = Buffer.from(normalizePatch(patch), 'utf8');
  const next = Buffer.concat([ensureTrailingNewline(before), ensureTrailingNewline(addition)]);
  writeAtomic(file, next, fs.statSync(file).mode & 0o777);
  return { path: file, beforeSha: sha256(before), afterSha: sha256File(file) };
}

// 第三参数接受 stamp 名，也接受 backupSkill 的返回值（绝对路径），两者都要求落在备份根内。
// 相对路径按当前工作目录解析，因为备份根与技能根已无父子关系。
function backupFile(skill, stampOrPath, backupsRoot) {
  const backupRoot = path.resolve(backupsRoot);
  const looksLikePath = typeof stampOrPath === 'string'
    && (stampOrPath.includes('/') || stampOrPath.includes('\\') || path.isAbsolute(stampOrPath) || stampOrPath.endsWith(SKILL_FILE));
  if (!looksLikePath) {
    assertSegment(stampOrPath, 'stamp');
    return path.join(backupRoot, stampOrPath, skill, SKILL_FILE);
  }
  const resolved = path.resolve(stampOrPath);
  if (!isInside(backupRoot, resolved)) {
    throw new Error(`stamp 非法：备份路径越出备份根 ${stampOrPath}`);
  }
  if (path.basename(resolved) !== SKILL_FILE || path.basename(path.dirname(resolved)) !== skill) {
    throw new Error(`stamp 非法：备份路径与技能不匹配 ${stampOrPath}`);
  }
  return resolved;
}

export function restoreSkill(skillRoot, skill, stampOrPath, backupsRoot = path.resolve('data', 'skill-backups')) {
  const file = skillFile(skillRoot, skill);
  const backupPath = backupFile(skill, stampOrPath, backupsRoot);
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
