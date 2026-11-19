import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { checkRunnerRelease, composeDigest } from './check-runner-release.mjs';

const DB_PASS = ['standin', 'db', 'pass'].join('-');
const SHA = '0123456789ab';
const MARKER = 'STANDIN_SECRET';

const FILES = {
  Dockerfile: [
    '# syntax=docker/dockerfile:1',
    'FROM golang:1.26 AS go-builder',
    'ARG VER=dev',
    'RUN go build -ldflags "-s -w -X main.version=${VER}" -o /out/ctftutor ./cmd/ctftutor',
    'FROM python:3.12-slim-bookworm AS runtime',
    'ARG VER=dev',
    'ARG GIT_SHA=unknown',
    'LABEL org.opencontainers.image.title="ctftutor" \\',
    '      org.opencontainers.image.version="${VER}" \\',
    '      org.opencontainers.image.revision="${GIT_SHA}" \\',
    '      org.opencontainers.image.source="https://example.invalid/repo"',
    'ENTRYPOINT ["/app/start.sh"]',
    '',
  ].join('\n'),
  'deploy/runner/Dockerfile': [
    'ARG APP_IMAGE',
    'FROM ${APP_IMAGE} AS app',
    'FROM node:22-bookworm AS cli',
    'ARG CLAUDE_CODE_VERSION=2.1.326',
    'ARG PI_CLI_VERSION=1.5.2',
    'RUN npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" "@earendil-works/pi-coding-agent@${PI_CLI_VERSION}"',
    'FROM app AS runner',
    'COPY deploy/runner/entry.sh /usr/local/bin/runner-entry.sh',
    'RUN chmod +x /usr/local/bin/runner-entry.sh && useradd -m -u 10001 runner',
    'USER runner',
    'ENTRYPOINT ["/usr/local/bin/runner-entry.sh"]',
    '',
  ].join('\n'),
  'deploy/runner/Dockerfile.proxy': [
    'FROM node:22-bookworm',
    'WORKDIR /app',
    'COPY deploy/runner/proxy.mjs /app/proxy.mjs',
    'ENTRYPOINT ["node", "/app/proxy.mjs"]',
    '',
  ].join('\n'),
  'deploy/runner/Dockerfile.forwarder': [
    'FROM node:22-bookworm',
    'WORKDIR /app',
    'COPY deploy/runner/model-forward.mjs /app/model-forward.mjs',
    'ENTRYPOINT ["node", "/app/model-forward.mjs"]',
    '',
  ].join('\n'),
  'deploy/runner/entry.sh': [
    '#!/bin/sh',
    'set -eu',
    'FILES="claude/settings.json:.claude/settings.json"',
    'for pair in $FILES; do :; done',
    '',
  ].join('\n'),
  'deploy/runner/docker-compose.runner.yml': [
    'name: ctftutor-runner-acceptance',
    'services:',
    '  runner:',
    '    image: ${CTF_RUNNER_IMAGE:?需要镜像}',
    '  egress-proxy:',
    '    image: ${CTF_EGRESS_IMAGE:?需要镜像}',
    '  model-forward:',
    '    image: ${CTF_MODEL_FORWARD_IMAGE:?需要镜像}',
    '    environment:',
    '      UPSTREAM_PORT: ${CTF_MODEL_UPSTREAM_PORT:-3425}',
    '',
  ].join('\n'),
};

function composeConfig() {
  return {
    name: 'ctftutor-runner-acceptance',
    services: {
      'runner-pg': {
        image: 'postgres:16-alpine',
        networks: { internal: null },
        environment: { POSTGRES_USER: 'runner', POSTGRES_PASSWORD: 'local-only', POSTGRES_DB: 'ctftutor_runner_test' },
        volumes: [{ type: 'volume', source: 'pgdata', target: '/var/lib/postgresql/data' }],
      },
      runner: {
        image: 'ctftutor-runner:' + SHA,
        networks: { internal: null },
        environment: {
          CTF_PG_DSN: `postgres://runner:${DB_PASS}@runner-pg:5432/ctftutor_runner_test?sslmode=disable`,
          CTF_CLAUDE_BASE_URL: 'http://model-forward:3425',
          HTTP_PROXY: 'http://egress-proxy:3128',
          HTTPS_PROXY: 'http://egress-proxy:3128',
          NO_PROXY: 'runner-pg,model-forward,127.0.0.1,localhost',
        },
        volumes: [{ type: 'bind', source: '/repo/deploy/runner/empty-config', target: '/mnt/client-config', read_only: true }],
      },
      'egress-proxy': {
        image: 'ctftutor-egress-proxy:' + SHA,
        networks: { internal: null, egress: null },
        environment: { ALLOW_HOSTS: '', PORT: '3128' },
      },
      'model-forward': {
        image: 'ctftutor-model-forward:' + SHA,
        networks: { internal: null, egress: null },
        extra_hosts: ['host.docker.internal=host-gateway'],
        environment: { LISTEN_PORT: '3425', UPSTREAM_HOST: 'host.docker.internal', UPSTREAM_PORT: '3425' },
      },
    },
    networks: { internal: { internal: true }, egress: {} },
    volumes: { pgdata: { name: 'ctftutor-runner-acceptance_pgdata' } },
  };
}

function fixture(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ctf runner release '));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  for (const [relative, text] of Object.entries(FILES)) {
    fs.mkdirSync(path.dirname(path.join(root, relative)), { recursive: true });
    fs.writeFileSync(path.join(root, relative), text);
  }
  const put = (relative, text) => {
    fs.mkdirSync(path.dirname(path.join(root, relative)), { recursive: true });
    fs.writeFileSync(path.join(root, relative), text);
  };
  const config = composeConfig();
  const run = (options = {}) =>
    checkRunnerRelease(root, { renderCompose: () => JSON.parse(JSON.stringify(config)), ...options });
  return { root, put, run, config };
}

function manifest(config) {
  return {
    schema: 'ctftutor-runner-release/v1',
    source: { sha: SHA, dirty: false, ver: `release-${SHA}` },
    platform: 'linux/amd64',
    buildArgs: { VER: `release-${SHA}`, GIT_SHA: SHA },
    images: {
      app: { tag: `ctftutor:${SHA}`, id: 'sha256:' + 'a'.repeat(64) },
      runner: { tag: `ctftutor-runner:${SHA}`, id: 'sha256:' + 'b'.repeat(64) },
      egressProxy: { tag: `ctftutor-egress-proxy:${SHA}`, id: 'sha256:' + 'c'.repeat(64) },
      modelForward: { tag: `ctftutor-model-forward:${SHA}`, id: 'sha256:' + 'd'.repeat(64) },
    },
    clients: { node: '22.23.5', claude: '2.1.326', pi: '1.5.2' },
    compose: { file: 'deploy/runner/docker-compose.runner.yml', sha256: composeDigest(config) },
  };
}

const inspectOf = (record) => (tag) => {
  const entry = Object.values(record.images).find((image) => image.tag === tag);
  if (!entry) throw new Error(`未知镜像 ${tag}`);
  return { Id: entry.id };
};

test('合规 fixture 全绿', (t) => {
  const f = fixture(t);
  const { errors } = f.run();
  assert.deepEqual(errors, []);
});

test('Dockerfile.from-app 复活即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/Dockerfile.from-app', 'FROM ctftutor-runner:local\n');
  assert.match(f.run().errors.join(), /from-app/);
});

test('runner 以同名旧镜像为输入即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/Dockerfile', FILES['deploy/runner/Dockerfile'].replace('FROM ${APP_IMAGE} AS app', 'FROM ctftutor-runner:local'));
  assert.match(f.run().errors.join(), /同名/);
});

for (const [name, mutate, pattern] of [
  ['APP_IMAGE 缺默认校验', (text) => text.replace(/^ARG APP_IMAGE$/m, 'ARG APP_IMAGE=ctftutor:latest'), /兜底/],
  ['pi 未固定版本', (text) => text.replace('@earendil-works/pi-coding-agent@${PI_CLI_VERSION}', '@earendil-works/pi-coding-agent'), /pi CLI 版本固定/],
  ['pi 用 latest', (text) => text.replace('ARG PI_CLI_VERSION=1.5.2', 'ARG PI_CLI_VERSION=latest'), /pi 版本未固定|latest/],
  ['claude 缺 ARG', (text) => text.replace('ARG CLAUDE_CODE_VERSION=2.1.326\n', ''), /claude 缺少 ARG/],
  ['失去非 root 用户', (text) => text.replace('USER runner\n', ''), /非 root/],
  ['不再 COPY entry.sh', (text) => text.replace('COPY deploy/runner/entry.sh /usr/local/bin/runner-entry.sh\n', ''), /entry\.sh/],
]) {
  test(`runner Dockerfile 检查: ${name}`, (t) => {
    const f = fixture(t);
    f.put('deploy/runner/Dockerfile', mutate(FILES['deploy/runner/Dockerfile']));
    assert.match(f.run().errors.join(), pattern);
  });
}

test('proxy 继承应用镜像即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/Dockerfile.proxy', FILES['deploy/runner/Dockerfile.proxy'].replace('FROM node:22-bookworm', 'FROM ctftutor:local'));
  assert.match(f.run().errors.join(), /不继承应用镜像/);
});

test('forwarder 继承应用入口即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/Dockerfile.forwarder', 'FROM node:22-bookworm\nCOPY deploy/runner/entry.sh /usr/local/bin/runner-entry.sh\nENTRYPOINT ["/usr/local/bin/runner-entry.sh"]\n');
  assert.match(f.run().errors.join(), /不继承应用入口|只带自己的入口/);
});

test('代理改用多阶段 COPY 即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/Dockerfile.proxy', 'FROM node:22-bookworm AS cli\nFROM node:22-bookworm\nCOPY --from=cli /usr/local/bin/node /usr/local/bin/node\nCOPY deploy/runner/proxy.mjs /app/proxy.mjs\nENTRYPOINT ["node", "/app/proxy.mjs"]\n');
  assert.match(f.run().errors.join(), /多阶段/);
});

test('脚本 CRLF 即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/entry.sh', FILES['deploy/runner/entry.sh'].replace(/\n/g, '\r\n'));
  assert.match(f.run().errors.join(), /行尾 LF/);
});

test('entry.sh 保留 || true 静默分支即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/entry.sh', FILES['deploy/runner/entry.sh'].replace('set -eu\n', 'set -eu\ncp -a /mnt/x/. "$HOME"/x 2>/dev/null || true\n'));
  assert.match(f.run().errors.join(), /\|\| true/);
});

test('构建文件出现疑似凭据即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/Dockerfile.proxy', FILES['deploy/runner/Dockerfile.proxy'] + 'ENV TOKEN=' + ['sk','ant','api03standin'].join('-') + String.fromCharCode(10));
  assert.match(f.run().errors.join(), /Anthropic 令牌/);
});

test('编排文本出现替身秘密标记即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/docker-compose.runner.yml', FILES['deploy/runner/docker-compose.runner.yml'] + `# ${MARKER}\n`);
  assert.match(f.run().errors.join(), /替身秘密/);
});

test('编排硬编码口令即失败', (t) => {
  const f = fixture(t);
  f.put('deploy/runner/docker-compose.runner.yml', FILES['deploy/runner/docker-compose.runner.yml'] + '      POSTGRES_PASSWORD: hunter2\n');
  assert.match(f.run().errors.join(), /硬编码口令/);
});

for (const [name, mutate, pattern] of [
  ['runner 追加出口网', (config) => { config.services.runner.networks.egress = null; }, /只接 internal/],
  ['runner-pg 发布端口', (config) => { config.services['runner-pg'].ports = [{ host_ip: '127.0.0.1', published: '5433', target: 5432 }]; }, /不发布端口/],
  ['runner 发布端口', (config) => { config.services.runner.ports = [{ host_ip: '127.0.0.1', published: '9787', target: 8787 }]; }, /runner 不发布宿主端口/],
  ['egress 发布端口', (config) => { config.services['egress-proxy'].ports = [{ host_ip: '127.0.0.1', published: '3128', target: 3128 }]; }, /不发布端口/],
  ['internal 未声明 internal', (config) => { config.networks.internal = {}; }, /internal: true/],
  ['缺独立出口网', (config) => { delete config.networks.egress; }, /出口网络/],
  ['project 名冲突', (config) => { config.name = 'ctftutor'; }, /project 名独立/],
  ['runner 挂开发 data', (config) => { config.services.runner.volumes.push({ type: 'bind', source: '/repo/data', target: '/app/data' }); }, /最小且只读|socket\/data\/skills/],
  ['runner 挂 docker.sock', (config) => { config.services.runner.volumes.push({ type: 'bind', source: '/var/run/docker.sock', target: '/var/run/docker.sock' }); }, /最小且只读|socket\/data\/skills/],
  ['NO_PROXY 混入宿主别名', (config) => { config.services.runner.environment.NO_PROXY = 'runner-pg,host.docker.internal'; }, /NO_PROXY/],
  ['CONNECT 直连模型网关绕过 forwarder', (config) => { config.services.runner.environment.CTF_CLAUDE_BASE_URL = 'http://host.docker.internal:3425'; }, /forwarder/],
  ['runner 加特权', (config) => { config.services.runner.privileged = true; }, /无特权/],
  ['runner 挂 host-gateway', (config) => { config.services.runner.extra_hosts = ['host.docker.internal=host-gateway']; }, /host-gateway/],
  ['出口服务不接 internal', (config) => { config.services['egress-proxy'].networks = { egress: null }; }, /双网/],
]) {
  test(`编排检查: ${name}`, (t) => {
    const f = fixture(t);
    mutate(f.config);
    assert.match(f.run().errors.join(), pattern);
  });
}

test('清单与镜像一致时通过', (t) => {
  const f = fixture(t);
  const record = manifest(f.config);
  const { errors } = f.run({ manifest: record, inspectImage: inspectOf(record), imageHistory: () => 'RUN npm ci' });
  assert.deepEqual(errors, []);
});

for (const [name, mutate, pattern] of [
  ['标签与源码 SHA 不一致', (record) => { record.images.runner.tag = 'ctftutor-runner:ffffffffffff'; }, /标签带源码版本/],
  ['缺少客户端版本', (record) => { delete record.clients.pi; }, /客户端版本固定/],
  ['编排摘要不匹配', (record) => { record.compose.sha256 = 'f'.repeat(64); }, /编排摘要一致/],
  ['镜像 ID 与本地不一致', (record) => { record.images.app.id = 'sha256:' + 'e'.repeat(64); }, /与本地一致/],
  ['schema 不符', (record) => { record.schema = 'v0'; }, /schema/],
  ['含秘密字段', (record) => { record.token = 'x'; record.api_key = 'y'; }, /无秘密字段/],
]) {
  test(`清单检查: ${name}`, (t) => {
    const f = fixture(t);
    const pristine = manifest(f.config);
    const record = manifest(f.config);
    mutate(record);
    assert.match(f.run({ manifest: record, inspectImage: inspectOf(pristine) }).errors.join(), pattern);
  });
}

test('镜像构建历史出现替身秘密即失败', (t) => {
  const f = fixture(t);
  const record = manifest(f.config);
  const run = f.run({
    manifest: record,
    inspectImage: inspectOf(record),
    imageHistory: (tag) => (tag.includes('runner') ? `RUN echo ${MARKER}` : 'RUN ok'),
  });
  assert.match(run.errors.join(), /构建历史无替身秘密/);
});

test('清单可接受内存对象与文件路径两种输入', (t) => {
  const f = fixture(t);
  const record = manifest(f.config);
  const file = path.join(f.root, 'manifest.json');
  fs.writeFileSync(file, JSON.stringify(record));
  const { errors } = f.run({ manifest: file, inspectImage: inspectOf(record) });
  assert.deepEqual(errors, []);
});
