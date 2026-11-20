#!/usr/bin/env node
// U3 门禁：静态检查容器后端最终会交给 docker 的参数，再用受控真实 smoke 证明
// 创建、启动、回收与销毁在真机上可用。
//
//   node scripts/verify-container-isolation.mjs             # 只做静态检查（离线）
//   node scripts/verify-container-isolation.mjs --live      # 静态 + 真实 smoke
//   CTF_EXECUTOR_DOCKER_SMOKE=1 node scripts/verify-container-isolation.mjs
//   CTF_EXECUTOR_DOCKER_SMOKE=0 node scripts/verify-container-isolation.mjs --live
//
// smoke 只自建以 ctftutor-executor-smoke 命名的专用网络和 ctftutor-exec-smoke*
// 容器，结束后核验无残留；不使用业务容器、业务网络或任何凭据。
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const REPO = fileURLToPath(new URL('../', import.meta.url));
const BACKEND = path.join(REPO, 'executor', 'docker_backend.go');
const DOCKERFILE = path.join(REPO, 'deploy', 'executor', 'docker-worker.Dockerfile');
const POLICY = path.join(REPO, 'deploy', 'executor', 'docker-policy.yml');
const SMOKE_NETWORK = 'ctftutor-executor-smoke';
const SMOKE_NETWORK_LABEL = 'ctftutor.executor.smoke=1';
const SMOKE_BASE_IMAGE = 'node:22-bookworm';
const SMOKE_CONTAINER_PREFIX = 'ctftutor-exec-smoke';

function need(checks, name, ok, detail = '') {
  checks.push({ name, ok: Boolean(ok), detail });
}

// 顶层键片段：只取该键下方缩进块，遇到下一个顶格键即结束。
export function yamlSection(text, key) {
  const lines = text.split(/\r?\n/);
  const out = [];
  let inside = false;
  for (const line of lines) {
    if (new RegExp(`^${key}:`).test(line)) {
      inside = true;
      continue;
    }
    if (inside) {
      if (/^\S/.test(line)) break;
      out.push(line);
    }
  }
  return out.join('\n');
}

export function checkBackendSource(src) {
  const checks = [];
  const required = [
    ['使用 exec.CommandContext 结构化调用', /exec\.CommandContext\(/],
    ['cap-drop ALL', /"--cap-drop",\s*"ALL"/],
    ['no-new-privileges', /"--security-opt",\s*"no-new-privileges=true"/],
    ['pids-limit', /"--pids-limit"/],
    ['内存上限', /"--memory"/],
    ['CPU 上限', /"--cpus"/],
    ['只读根文件系统', /"--read-only"/],
    ['tmpfs 可写目录', /"--tmpfs"/],
    ['固定非 root 用户', /containerUser\s*=\s*"10001:10001"/],
    ['只挂本次工作区', /"--mount",\s*"type=bind,source="\s*\+\s*filepath\.ToSlash\(workspace\)/],
    ['执行器标签', /dockerLabelExecutor\s*=\s*"ctftutor\.executor"/],
    ['运行标签', /dockerLabelRunID\s*=\s*"ctftutor\.run_id"/],
    ['网络只取 Spec', /"--network",\s*spec\.Network/],
    ['按摘要引用镜像', /append\(args, spec\.ImageDigest\)/],
  ];
  for (const [name, pattern] of required) {
    need(checks, name, pattern.test(src));
  }
  const forbidden = [
    ['禁止特权模式', /"--privileged"/],
    ['禁止管理 socket', /docker\.sock/],
    ['禁止 shell 解释', /"\/bin\/sh"|"sh",\s*"-c"|cmd\.exe/],
    ['禁止额外卷挂载', /"--volume",\s*"/],
    ['禁止宿主业务目录', /\/app\/data|client-config|jwt\.key|\.env\b/],
    ['禁止个人路径', /[A-Za-z]:[\\/]+Users|[Dd]:[\\/]+_Project/],
  ];
  for (const [name, pattern] of forbidden) {
    need(checks, name, !pattern.test(src), pattern.test(src) ? src.match(pattern)[0] : '');
  }
  const mounts = (src.match(/"--mount"/g) || []).length;
  need(checks, '只有一个工作区挂载点', mounts === 1, `实际 ${mounts}`);
  need(checks, '网络不写死 host', !/"--network",\s*"host"/.test(src));
  return checks;
}

export function checkWorkerDockerfile(src) {
  const checks = [];
  need(checks, '基于 node:22-bookworm', /^FROM\s+node:22-bookworm\b/m.test(src));
  need(checks, '工作区固定挂载点', /^WORKDIR\s+\/workspace/m.test(src));
  const users = [...src.matchAll(/^USER\s+(.+)$/gm)].map((m) => m[1].trim());
  const lastUser = users.length ? users[users.length - 1] : '';
  need(checks, '最后切换为非 root 用户', Boolean(lastUser) && !/^(root|0)(:|\s|$)/.test(lastUser), lastUser);
  need(checks, '不安装 docker CLI', !/apt-get[^\n]*docker|apk[^\n]*docker/.test(src));
  need(checks, '无管理 socket', !/docker\.sock/.test(src));
  need(checks, '无凭据型环境变量', !/ENV[^\n]*(TOKEN|PASSWORD|SECRET|API_KEY)/i.test(src));
  need(checks, '无代码/配置拷贝', !/^\s*COPY\s/m.test(src));
  return checks;
}

export function checkPolicySource(text) {
  const checks = [];
  const backends = yamlSection(text, 'backends');
  need(checks, '登记容器后端', /-\s*container\b/.test(backends));
  need(checks, '不登记 VM 后端', !/-\s*linux_vm\b/.test(backends));

  const rootMatch = text.match(/^workspace_root:\s*"?([^"\s]+)"?/m);
  const root = rootMatch ? rootMatch[1] : '';
  need(checks, '工作区根为绝对占位路径', /^(\/|[A-Za-z]:\/)/.test(root), root);
  need(checks, '工作区根不含个人目录', !/Users|_Project|AppData/i.test(root), root);

  for (const key of ['vcpus', 'memory_bytes', 'disk_bytes', 'artifact_bytes']) {
    const match = text.match(new RegExp(`^\\s*${key}:\\s*(\\d+)\\s*$`, 'm'));
    need(checks, `资源上限 ${key} 为正`, Boolean(match) && Number(match[1]) > 0, match ? match[1] : 'missing');
  }
  need(checks, '镜像按 sha256 摘要登记', /digest:\s*"?sha256:[0-9a-f]{64}"?/.test(text));

  const networks = yamlSection(text, 'networks');
  need(checks, '登记内部网络', /-\s*name:\s*\S+/.test(networks) && /mode:\s*internal/.test(networks), networks.trim());
  need(checks, '不登记业务/宿主网络', !/name:\s*(host|bridge|none|ctftutor_default|ctftutor-net|artex_|gzctf-|p3y-box-|agentrange-)/.test(networks));
  return checks;
}

function docker(args, options = {}) {
  return spawnSync('docker', args, { encoding: 'utf8', timeout: 120000, ...options });
}

function dockerOk(result) {
  return result.status === 0;
}

function output(result) {
  return `${result.stdout || ''}${result.stderr || ''}`.trim();
}

function liveSmoke(log) {
  const failures = [];
  const fail = (name, detail = '') => {
    failures.push(name);
    log('FAIL', name, detail);
  };
  const pass = (name, detail = '') => log('PASS', name, detail);

  const version = docker(['version', '--format', '{{.Server.Version}}']);
  if (!dockerOk(version)) {
    return { blocked: true, reason: `Docker 不可用: ${output(version).split('\n')[0] || '无输出'}` };
  }
  pass('Docker 可用', version.stdout.trim());

  const image = docker(['image', 'inspect', '--format', '{{.Id}}', SMOKE_BASE_IMAGE]);
  if (!dockerOk(image)) {
    return { blocked: true, reason: `本机缺少 ${SMOKE_BASE_IMAGE}，不拉取` };
  }
  const digest = image.stdout.trim();
  pass('基础镜像已存在', digest.slice(0, 19));

  const existing = docker(['network', 'inspect', '--format', '{{index .Labels "ctftutor.executor.smoke"}}', SMOKE_NETWORK]);
  if (dockerOk(existing)) {
    if (existing.stdout.trim() !== '1') {
      return { blocked: true, reason: `网络 ${SMOKE_NETWORK} 已存在且不属于 smoke，拒绝删除` };
    }
    docker(['network', 'rm', SMOKE_NETWORK]);
  }
  const created = docker(['network', 'create', '--internal', '--label', SMOKE_NETWORK_LABEL, SMOKE_NETWORK]);
  if (!dockerOk(created)) {
    return { blocked: true, reason: `无法创建 smoke 网络: ${output(created).split('\n')[0]}` };
  }
  pass('smoke 网络已创建', SMOKE_NETWORK);

  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'ctftutor-executor-smoke-'));
  const workspaceRoot = path.join(tmp, 'workspaces').replaceAll('\\', '/');
  const policyPath = path.join(tmp, 'policy.yml');
  const runId = `smoke-${Date.now()}`;
  fs.writeFileSync(
    policyPath,
    [
      'version: "smoke"',
      'backends:',
      '  - container',
      `workspace_root: ${JSON.stringify(workspaceRoot)}`,
      'limits:',
      '  vcpus: 1',
      '  memory_bytes: 536870912',
      '  disk_bytes: 1073741824',
      '  artifact_bytes: 16777216',
      'images:',
      '  - id: docker-worker',
      `    digest: ${JSON.stringify(digest)}`,
      'networks:',
      `  - name: ${SMOKE_NETWORK}`,
      '    mode: internal',
      '',
    ].join('\n'),
  );

  try {
    const test = spawnSync(
      'go',
      ['test', './executor/', '-run', '^TestDockerBackendLiveSmoke$', '-count=1', '-v'],
      {
        cwd: REPO,
        encoding: 'utf8',
        timeout: 180000,
        env: {
          ...process.env,
          CTF_EXECUTOR_DOCKER_SMOKE: '1',
          CTF_EXECUTOR_DOCKER_POLICY: policyPath,
          CTF_EXECUTOR_DOCKER_SMOKE_RUN_ID: runId,
        },
      },
    );
    const out = output(test);
    if (test.stdout) process.stdout.write(test.stdout);
    if (test.stderr) process.stderr.write(test.stderr);
    if (test.status !== 0) {
      fail('真实 smoke', out.split('\n').find((line) => line.includes('FAIL')) || `退出码 ${test.status}`);
    } else if (/\bSKIP\b/.test(test.stdout || '')) {
      fail('真实 smoke', '用例被跳过，不能记为通过');
    } else {
      pass('真实 smoke');
    }
  } finally {
    const leftovers = docker(['ps', '--all', '--filter', 'label=ctftutor.executor=1', '--format', '{{.Names}}']);
    const names = (leftovers.stdout || '').split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
    for (const name of names) {
      if (name.startsWith(SMOKE_CONTAINER_PREFIX)) {
        docker(['rm', '--force', name]);
      } else {
        fail('发现非 smoke 残留容器（不自动删除）', name);
      }
    }
    const remaining = docker(['ps', '--all', '--filter', 'label=ctftutor.executor=1', '--format', '{{.Names}}']);
    const remainingNames = (remaining.stdout || '').split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
    if (remainingNames.length === 0) {
      pass('smoke 容器无残留');
    } else {
      fail('smoke 容器仍有残留', remainingNames.join(','));
    }

    docker(['network', 'rm', SMOKE_NETWORK]);
    const networkGone = docker(['network', 'inspect', SMOKE_NETWORK]);
    if (!dockerOk(networkGone)) {
      pass('smoke 网络已清理');
    } else {
      fail('smoke 网络仍存在', SMOKE_NETWORK);
    }
    fs.rmSync(tmp, { recursive: true, force: true });
  }
  return { blocked: false, failures };
}

function main(argv) {
  const liveFlag = argv.includes('--live');
  const toggle = process.env.CTF_EXECUTOR_DOCKER_SMOKE;
  const runLive = toggle === '1' || (liveFlag && toggle !== '0');

  const failures = [];
  const print = (status, name, detail = '') => {
    console.log(`${status} ${name}${detail ? ` (${detail})` : ''}`);
  };
  const report = (group, checks) => {
    for (const check of checks) {
      const status = check.ok ? 'PASS' : 'FAIL';
      print(status, `${group}: ${check.name}`, check.ok ? '' : check.detail);
      if (!check.ok) failures.push(`${group}: ${check.name}`);
    }
  };

  report('backend', checkBackendSource(fs.readFileSync(BACKEND, 'utf8')));
  report('dockerfile', checkWorkerDockerfile(fs.readFileSync(DOCKERFILE, 'utf8')));
  report('policy', checkPolicySource(fs.readFileSync(POLICY, 'utf8')));

  // 用真实策略解析器复核占位策略（工作区占位路径按 Windows 宿主书写）。
  if (process.platform === 'win32') {
    const check = spawnSync('go', ['run', './cmd/ctftutor-executor', 'check', '-policy', POLICY], {
      cwd: REPO,
      encoding: 'utf8',
      timeout: 120000,
    });
    if (check.status === 0) {
      print('PASS', 'policy: 策略可被 executor 解析');
    } else {
      print('FAIL', 'policy: 策略可被 executor 解析', output(check).split('\n')[0]);
      failures.push('policy: 策略可被 executor 解析');
    }
  } else {
    print('SKIP', 'policy: 策略可被 executor 解析（占位路径按 Windows 宿主书写）');
  }

  if (!runLive) {
    print('SKIP', '真实 Docker smoke（未启用 --live 或 CTF_EXECUTOR_DOCKER_SMOKE=1）');
  } else {
    const result = liveSmoke(print);
    if (result.blocked) {
      print('BLOCKED', '真实 Docker smoke', result.reason);
      process.exitCode = 3;
      return;
    }
    failures.push(...result.failures);
  }

  if (failures.length) {
    console.log(`\nFAIL 共 ${failures.length} 项`);
    process.exitCode = 1;
  } else {
    console.log('\nPASS 静态检查通过');
    process.exitCode = 0;
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main(process.argv.slice(2));
}
