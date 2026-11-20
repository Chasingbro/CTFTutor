import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import {
  checkBackendSource,
  checkPolicySource,
  checkWorkerDockerfile,
  yamlSection,
} from './verify-container-isolation.mjs';

const REPO = fileURLToPath(new URL('../', import.meta.url));
const read = (rel) => fs.readFileSync(path.join(REPO, rel), 'utf8');
const failed = (checks) => checks.filter((check) => !check.ok).map((check) => check.name);

test('真实 docker_backend.go 通过全部静态检查', () => {
  const checks = checkBackendSource(read('executor/docker_backend.go'));
  assert.deepEqual(failed(checks), []);
});

test('缺少硬化项会被静态检查发现', () => {
  const src = read('executor/docker_backend.go');
  const cases = [
    ['--cap-drop ALL', src.replace('"--cap-drop", "ALL",', ''), 'cap-drop ALL'],
    ['no-new-privileges', src.replace('"--security-opt", "no-new-privileges=true",', ''), 'no-new-privileges'],
    ['只读根文件系统', src.replace('"--read-only",', ''), '只读根文件系统'],
    ['固定非 root 用户', src.replace('containerUser        = "10001:10001"', ''), '固定非 root 用户'],
    ['只挂本次工作区', src.replace('filepath.ToSlash(workspace)', 'workspace'), '只挂本次工作区'],
  ];
  for (const [name, mutated, expect] of cases) {
    const names = failed(checkBackendSource(mutated));
    assert.ok(names.includes(expect), `${name} 未被发现: ${names.join(',')}`);
  }
});

test('出现特权、socket 或额外挂载会被静态检查发现', () => {
  const src = read('executor/docker_backend.go');
  assert.ok(failed(checkBackendSource(`${src}\n// "--privileged"`)).includes('禁止特权模式'));
  assert.ok(failed(checkBackendSource(`${src}\nconst leak = "/var/run/docker.sock"`)).includes('禁止管理 socket'));
  assert.ok(failed(checkBackendSource(`${src}\nconst extra = "--volume", "/data"`)).includes('禁止额外卷挂载'));
  assert.ok(
    failed(checkBackendSource(`${src}\nconst extraMount = "--mount"`)).includes('只有一个工作区挂载点'),
  );
});

test('真实 Dockerfile 通过静态检查', () => {
  assert.deepEqual(failed(checkWorkerDockerfile(read('deploy/executor/docker-worker.Dockerfile'))), []);
});

test('Dockerfile 末尾切回 root、挂 socket 或改基线会被发现', () => {
  const src = read('deploy/executor/docker-worker.Dockerfile');
  assert.ok(failed(checkWorkerDockerfile(`${src}\nUSER root\n`)).includes('最后切换为非 root 用户'));
  assert.ok(
    failed(checkWorkerDockerfile(`${src}\nRUN mount /var/run/docker.sock /sock`)).includes('无管理 socket'),
  );
  assert.ok(failed(checkWorkerDockerfile(src.replace('FROM node:22-bookworm', 'FROM ubuntu:24.04'))).includes('基于 node:22-bookworm'));
  assert.ok(
    failed(checkWorkerDockerfile(`${src}\nENV API_TOKEN=placeholder`)).includes('无凭据型环境变量'),
  );
});

test('真实策略通过静态检查', () => {
  assert.deepEqual(failed(checkPolicySource(read('deploy/executor/docker-policy.yml'))), []);
});

test('策略登记 VM、个人路径或业务网络会被发现', () => {
  const src = read('deploy/executor/docker-policy.yml');
  assert.ok(failed(checkPolicySource(src.replace('  - container', '  - container\n  - linux_vm'))).includes('不登记 VM 后端'));
  assert.ok(
    failed(checkPolicySource(src.replace(/workspace_root:.*/, 'workspace_root: C:/Users/someone/workspaces'))).includes(
      '工作区根不含个人目录',
    ),
  );
  assert.ok(
    failed(checkPolicySource(src.replace('ctftutor-executor-internal', 'host'))).includes('不登记业务/宿主网络'),
  );
  assert.ok(
    failed(checkPolicySource(src.replace('mode: internal', 'mode: bridge'))).includes('登记内部网络'),
  );
});

test('yamlSection 只取顶层键的下方缩进块', () => {
  const text = ['backends:', '  - container', 'limits:', '  vcpus: 1', ''].join('\n');
  assert.match(yamlSection(text, 'backends'), /- container/);
  assert.doesNotMatch(yamlSection(text, 'backends'), /vcpus/);
});
