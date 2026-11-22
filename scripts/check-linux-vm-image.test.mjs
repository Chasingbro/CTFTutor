import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import {
  checkCloudInitMetaData,
  checkCloudInitUserData,
  checkVmPolicy,
} from './check-linux-vm-image.mjs';

const REPO = fileURLToPath(new URL('../', import.meta.url));
const read = (rel) => fs.readFileSync(path.join(REPO, rel), 'utf8');
const failed = (checks) => checks.filter((check) => !check.ok).map((check) => check.name);

const POLICY = read('deploy/executor/vm/policy.yml');
const USER_DATA = read('deploy/executor/vm/cloud-init/user-data');
const META_DATA = read('deploy/executor/vm/cloud-init/meta-data');

// 每个变异样本都必须真的改动了文本，避免样本没变却悄悄通过。
function mutate(text, from, to) {
  const next = text.replace(from, to);
  assert.notEqual(next, text, `变异未生效: ${String(from)}`);
  return next;
}

test('真实 VM 策略通过全部静态检查', () => {
  assert.deepEqual(failed(checkVmPolicy(POLICY)), []);
});

test('登记 linux_vm 以外的后端会被拒绝', () => {
  assert.ok(failed(checkVmPolicy(mutate(POLICY, '  - linux_vm', '  - container'))).includes('登记 linux_vm 后端'));
  assert.ok(failed(checkVmPolicy(mutate(POLICY, '  - linux_vm', ''))).includes('登记 linux_vm 后端'));
});

test('工作区根必须是绝对占位路径且不含个人目录', () => {
  const rel = mutate(POLICY, 'workspace_root: D:/ctftutor/executor/vm/workspaces', 'workspace_root: workspaces');
  assert.ok(failed(checkVmPolicy(rel)).includes('工作区根为绝对占位路径'));
  const personal = mutate(
    POLICY,
    'workspace_root: D:/ctftutor/executor/vm/workspaces',
    'workspace_root: C:/Users/someone/workspaces',
  );
  assert.ok(failed(checkVmPolicy(personal)).includes('工作区根不含个人目录'));
});

test('资源上限必须为正且不超过策略上限', () => {
  const cases = [
    ['vcpus: 2', 'vcpus: 0', '资源上限 vcpus 为正'],
    ['vcpus: 2', 'vcpus: 4', '资源上限 vcpus 不超上限'],
    ['memory_bytes: 4294967296', 'memory_bytes: 0', '资源上限 memory_bytes 为正'],
    ['memory_bytes: 4294967296', 'memory_bytes: 8589934592', '资源上限 memory_bytes 不超上限'],
    ['disk_bytes: 42949672960', 'disk_bytes: -1', '资源上限 disk_bytes 为正'],
    ['disk_bytes: 42949672960', 'disk_bytes: 137438953472', '资源上限 disk_bytes 不超上限'],
    ['artifact_bytes: 268435456', 'artifact_bytes: 0', '资源上限 artifact_bytes 为正'],
    ['artifact_bytes: 268435456', 'artifact_bytes: 2147483648', '资源上限 artifact_bytes 不超上限'],
  ];
  for (const [from, to, name] of cases) {
    const names = failed(checkVmPolicy(mutate(POLICY, from, to)));
    assert.ok(names.includes(name), `${from} → ${to} 未被 ${name} 发现: ${names.join(',')}`);
  }
});

test('并发必须是 1', () => {
  assert.ok(failed(checkVmPolicy(mutate(POLICY, 'concurrency: 1', 'concurrency: 2'))).includes('并发为 1'));
  assert.ok(failed(checkVmPolicy(mutate(POLICY, 'concurrency: 1', 'concurrency: 0'))).includes('并发为 1'));
});

test('每盘必须显式登记布尔 secure_boot，示例只授权 Kali Off', () => {
  assert.match(POLICY, /^    secure_boot: false$/m);
  for (const replacement of ['', '    secure_boot: "false"', '    secure_boot: 0', '    secure_boot: auto']) {
    assert.ok(failed(checkVmPolicy(mutate(POLICY, /^    secure_boot: false$/m, replacement))).includes('VHDX 显式登记 secure_boot 布尔值'));
  }
  assert.deepEqual(failed(checkVmPolicy(mutate(POLICY, 'secure_boot: false', 'secure_boot: true'))), []);
});

test('基础 VHDX 必须登记 ID 与 sha256 摘要', () => {
  assert.ok(
    failed(checkVmPolicy(mutate(POLICY, /^  - id: .*$/m, ''))).includes('VHDX 已登记 ID'),
  );
  assert.ok(
    failed(checkVmPolicy(mutate(POLICY, /digest: "sha256:0+"/, 'digest: "md5:abc"'))).includes(
      'VHDX 按 sha256 摘要登记',
    ),
  );
  assert.ok(
    failed(checkVmPolicy(mutate(POLICY, /^    digest:.*$/m, ''))).includes('VHDX 按 sha256 摘要登记'),
  );
  assert.ok(
    failed(checkVmPolicy(mutate(POLICY, /digest: "sha256:0+"/, 'digest: "sha256:abc"'))).includes(
      'VHDX 按 sha256 摘要登记',
    ),
  );
});

test('基础 VHDX 路径必须是绝对占位路径且不含个人目录', () => {
  const rel = mutate(
    POLICY,
    'path: D:/ctftutor/executor/vm/images/linux-worker-base.vhdx',
    'path: images/linux-worker-base.vhdx',
  );
  assert.ok(failed(checkVmPolicy(rel)).includes('VHDX 路径为绝对占位路径'));
  const personal = mutate(
    POLICY,
    'path: D:/ctftutor/executor/vm/images/linux-worker-base.vhdx',
    'path: D:/_Project/CTFTutor/base.vhdx',
  );
  assert.ok(failed(checkVmPolicy(personal)).includes('VHDX 路径不含个人目录'));
});

test('不得登记 host、Default Switch 或既有业务网络', () => {
  const names = ['host', 'Default Switch', 'bridge', 'ctftutor-net', 'ctftutor_default', 'artex_default'];
  for (const name of names) {
    const text = mutate(POLICY, 'name: ctftutor-executor-vm-internal', `name: ${name}`);
    const found = failed(checkVmPolicy(text));
    assert.ok(found.includes('网络名不是保留网络'), `${name} 未被拒绝: ${found.join(',')}`);
  }
});

test('网络必须登记为内部模式', () => {
  const text = mutate(POLICY, 'mode: internal', 'mode: external');
  assert.ok(failed(checkVmPolicy(text)).includes('登记内部网络'));
});

test('真实 cloud-init 模板通过全部静态检查', () => {
  assert.deepEqual(failed(checkCloudInitUserData(USER_DATA)), []);
  assert.deepEqual(failed(checkCloudInitMetaData(META_DATA)), []);
});

test('模板不得允许 root 登录', () => {
  const cases = [
    mutate(USER_DATA, 'disable_root: true', 'disable_root: false'),
    mutate(USER_DATA, '- name: worker', '- name: root'),
    mutate(USER_DATA, 'PermitRootLogin no', 'PermitRootLogin yes'),
    mutate(USER_DATA, 'AllowUsers worker', 'AllowUsers worker root'),
  ];
  for (const text of cases) {
    assert.ok(failed(checkCloudInitUserData(text)).includes('禁止 root 登录'), text.slice(0, 40));
  }
});

test('模板不得开放 SSH 密码登录', () => {
  const cases = [
    mutate(USER_DATA, 'ssh_pwauth: false', 'ssh_pwauth: true'),
    mutate(USER_DATA, 'PasswordAuthentication no', 'PasswordAuthentication yes'),
  ];
  for (const text of cases) {
    assert.ok(failed(checkCloudInitUserData(text)).includes('禁止 SSH 密码登录'), text.slice(0, 40));
  }
});

test('模板不得含明文口令', () => {
  const cases = [
    mutate(USER_DATA, '    lock_passwd: true', '    lock_passwd: true\n    plain_text_passwd: hunter2'),
    `${USER_DATA}\nchpasswd:\n  list: |\n    worker:hunter2\n`,
    mutate(USER_DATA, 'users:', 'users:\n  - name: other\n    passwd: $6$plaintext'),
  ];
  for (const text of cases) {
    assert.ok(failed(checkCloudInitUserData(text)).includes('无明文口令'), text.slice(0, 40));
  }
});

test('模板不得含私钥正文', () => {
  const text = `${USER_DATA}\nssh_keys:\n  ed25519_private: |\n    -----BEGIN OPENSSH PRIVATE KEY-----\n`;
  assert.ok(failed(checkCloudInitUserData(text)).includes('无私钥正文'));
});

test('模板不得引用本机绝对真实路径', () => {
  const cases = [
    `${USER_DATA}\n# D:/_Project/CTFTutor\n`,
    `${USER_DATA}\n# C:/Users/someone/key\n`,
    `${META_DATA}\n# C:/Users/someone/seed/\n`,
  ];
  assert.ok(failed(checkCloudInitUserData(cases[0])).includes('无本机绝对路径'));
  assert.ok(failed(checkCloudInitUserData(cases[1])).includes('无本机绝对路径'));
  assert.ok(failed(checkCloudInitMetaData(cases[2])).includes('无本机绝对路径'));
});

test('模板必须关闭无关服务', () => {
  const text = mutate(USER_DATA, /runcmd:[\s\S]*$/, 'runcmd: []\n');
  assert.ok(failed(checkCloudInitUserData(text)).includes('关闭无关服务'));
});

test('主机名与 instance-id 必须是运行时占位符', () => {
  assert.ok(
    failed(checkCloudInitUserData(mutate(USER_DATA, 'hostname: __INSTANCE_ID__', 'hostname: fixed-vm'))).includes(
      '主机名使用运行时占位符',
    ),
  );
  assert.ok(
    failed(checkCloudInitMetaData(mutate(META_DATA, '__INSTANCE_ID__', 'vm-01'))).includes(
      'instance-id 使用运行时占位符',
    ),
  );
});
