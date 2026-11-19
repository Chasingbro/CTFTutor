#!/usr/bin/env node
// runner 发布静态门禁（V1）：构建输入、隔离编排与发布清单的自洽性检查。
// 只读仓库文件，不构建镜像、不联网；镜像身份核对在传入 --manifest 时用 docker inspect。
//
//   node scripts/check-runner-release.mjs                    # 仓库根静态检查
//   node scripts/check-runner-release.mjs --manifest dist/runner-release/manifest-<sha>.json
//   node scripts/check-runner-release.mjs --compose-digest   # 打印编排摘要，供构建脚本写入清单
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const REPO = fileURLToPath(new URL('../', import.meta.url));
const COMPOSE_FILE = 'deploy/runner/docker-compose.runner.yml';
const MANIFEST_SCHEMA = 'ctftutor-runner-release/v1';
const EXPECTED_SERVICES = ['runner-pg', 'runner', 'egress-proxy', 'model-forward'];
const ALLOWED_NO_PROXY = ['runner-pg', 'model-forward', '127.0.0.1', 'localhost'];
const SECRET_PATTERNS = [
  [/sk-ant-[A-Za-z0-9_-]{8,}/, 'Anthropic 令牌'],
  [/-----BEGIN [A-Z ]*PRIVATE KEY-----/, '私钥'],
  [/xox[baprs]-[A-Za-z0-9-]{6,}/, 'Slack 令牌'],
  [/AKIA[0-9A-Z]{12,}/, 'AWS 访问键'],
  [/gh[pousr]_[A-Za-z0-9]{16,}/, 'GitHub 令牌'],
];
const DEFAULT_FORBID = ['STANDIN_SECRET', 'STANDIN-CRED'];

export const images = {
  app: 'ctftutor:static-check',
  runner: 'ctftutor-runner:static-check',
  egressProxy: 'ctftutor-egress-proxy:static-check',
  modelForward: 'ctftutor-model-forward:static-check',
};

export function composeEnv(overrides = {}) {
  return {
    CTF_RUNNER_IMAGE: images.runner,
    CTF_EGRESS_IMAGE: images.egressProxy,
    CTF_MODEL_FORWARD_IMAGE: images.modelForward,
    CTF_RUNNER_DB_PASSWORD: "static-acceptance-only",
    CTF_ALLOW_HOSTS: 'api.anthropic.com:443',
    ...overrides,
  };
}

export function renderCompose(root, overrides = {}) {
  const result = spawnSync('docker', ['compose', '-f', COMPOSE_FILE, 'config', '--format', 'json'], {
    cwd: root,
    env: { ...process.env, ...composeEnv(overrides) },
    encoding: 'utf8',
  });
  if (result.error) throw new Error(`无法执行 docker compose: ${result.error.message}`);
  if (result.status !== 0) throw new Error(`docker compose config 退出 ${result.status}: ${(result.stderr || '').trim().split('\n')[0]}`);
  return JSON.parse(result.stdout);
}

function stable(value) {
  if (Array.isArray(value)) return `[${value.map(stable).join(',')}]`;
  if (value && typeof value === 'object') {
    return `{${Object.keys(value).sort().map(key => `${JSON.stringify(key)}:${stable(value[key])}`).join(',')}}`;
  }
  return JSON.stringify(value);
}

// 摘要只绑定编排结构：镜像标签/摘要、发布端口、卷名前缀与含密环境变量按可变项剔除。
export function composeDigest(config) {
  const clone = JSON.parse(JSON.stringify(config));
  delete clone.name;
  const secretEnv = /password|passwd|token|secret|api[_-]?key|dsn/i;
  for (const service of Object.values(clone.services || {})) {
    if (service.image) service.image = '<image>';
    for (const port of service.ports || []) port.published = '<published>';
    if (service.environment && typeof service.environment === 'object') {
      for (const key of Object.keys(service.environment)) {
        if (secretEnv.test(key)) service.environment[key] = '<redacted>';
      }
    }
  }
  for (const volume of Object.values(clone.volumes || {})) {
    if (volume && typeof volume === 'object') delete volume.name;
  }
  return crypto.createHash('sha256').update(stable(clone)).digest('hex');
}

function readText(root, relative) {
  try {
    return fs.readFileSync(path.join(root, relative), 'utf8');
  } catch {
    return null;
  }
}

function hasCrlf(text) {
  return /\r\n/.test(text);
}

function secretFindings(text) {
  return SECRET_PATTERNS.filter(([pattern]) => pattern.test(text)).map(([, label]) => label);
}

function publishedPorts(service) {
  return (service.ports || []).map(port => ({
    hostIp: port.host_ip || '',
    published: String(port.published || ''),
    target: String(port.target || ''),
  }));
}

function bindMounts(service) {
  return (service.volumes || [])
    .filter(volume => volume.type === 'bind')
    .map(volume => ({ source: String(volume.source || ''), target: String(volume.target || ''), readOnly: Boolean(volume.read_only) }));
}

export function checkRunnerRelease(root = REPO, options = {}) {
  const results = [];
  const errors = [];
  const record = (name, ok, detail = '') => {
    const status = ok === 'skip' ? 'skip' : ok ? 'pass' : 'fail';
    results.push({ name, status, detail });
    if (status === 'fail') errors.push(`${name}: ${detail}`);
    return status !== 'fail';
  };
  const forbid = options.forbid && options.forbid.length ? options.forbid : DEFAULT_FORBID;
  const read = relative => readText(root, relative);

  // ---- U1 构建输入 ----
  const rootDockerfile = read('Dockerfile');
  if (rootDockerfile === null) record('Dockerfile 存在', false, '仓库根缺少 Dockerfile');
  else {
    record('Dockerfile 保留 VER 注入', /ARG\s+VER\b/.test(rootDockerfile) && /-X\s+main\.version=\$\{VER\}/.test(rootDockerfile), '缺少 ARG VER 或 -X main.version 注入');
    const labels = ['revision', 'version', 'source'].filter(key => new RegExp(`org\\.opencontainers\\.image\\.${key}=`).test(rootDockerfile));
    record('Dockerfile 写入 OCI 标签', labels.length === 3, `缺少标签: ${['revision', 'version', 'source'].filter(k => !labels.includes(k)).join(',')}`);
    record('Dockerfile 接受 GIT_SHA', /ARG\s+GIT_SHA\b/.test(rootDockerfile) && /opencontainers\.image\.revision="\$\{GIT_SHA\}"/.test(rootDockerfile), 'GIT_SHA 未写入 revision 标签');
    record('Dockerfile 无秘密', secretFindings(rootDockerfile).length === 0, `出现 ${secretFindings(rootDockerfile).join(',')}`);
    record('Dockerfile 行尾 LF', !hasCrlf(rootDockerfile), '包含 CRLF');
  }

  const runnerDockerfile = read('deploy/runner/Dockerfile');
  if (runnerDockerfile === null) record('runner Dockerfile 存在', false, 'deploy/runner/Dockerfile 缺失');
  else {
    record('runner 以显式 APP_IMAGE 为输入', /^ARG\s+APP_IMAGE\s*$/m.test(runnerDockerfile) && /^FROM\s+\$\{APP_IMAGE\}/m.test(runnerDockerfile), '缺少无默认值的 ARG APP_IMAGE 或 FROM ${APP_IMAGE}');
    record('runner 不给 APP_IMAGE 兜底', !/^ARG\s+APP_IMAGE\s*=\s*\S/m.test(runnerDockerfile), 'APP_IMAGE 带默认值，缺失时不会失败');
    record('runner 不依赖同名旧产物', !/^FROM\s+ctftutor-runner\b/m.test(runnerDockerfile), 'FROM 引用了 ctftutor-runner 自身同名镜像');
    // 版本固定：ARG 声明了确切版本，安装行引用该 ARG 而不是裸包名或 latest。
    const escape = value => value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    const cliPinned = (pkg, argName, field) => {
      const declaration = runnerDockerfile.match(new RegExp(`^ARG\\s+${argName}(?:=(\\S*))?\\s*$`, 'm'));
      if (!declaration) return `${field} 缺少 ARG ${argName}`;
      const version = declaration[1];
      if (!version) return `${field} 的 ARG ${argName} 无默认值（须在构建时显式提供）`;
      if (!/^\d+\.\d+\.\d+$/.test(version)) return `${field} 版本未固定: ${version}`;
      const install = new RegExp(`${escape(pkg)}@(?:\\$\\{${argName}\\}|${escape(version)})`);
      if (!install.test(runnerDockerfile)) return `${field} 安装行未引用 ${argName}`;
      if (new RegExp(`${escape(pkg)}@latest`).test(runnerDockerfile)) return `${field} 使用了 latest`;
      return null;
    };
    for (const [pkg, argName, field] of [
      ['@anthropic-ai/claude-code', 'CLAUDE_CODE_VERSION', 'claude'],
      ['@earendil-works/pi-coding-agent', 'PI_CLI_VERSION', 'pi'],
    ]) {
      const problem = cliPinned(pkg, argName, field);
      record(`${field} CLI 版本固定`, problem === null, problem || '');
    }
    record('runner 使用本机 Node 22 基础镜像', /^FROM\s+node:22-bookworm\s+AS\s+cli/im.test(runnerDockerfile), '未从 node:22-bookworm 多阶段 COPY');
    record('runner 复制 entry.sh 进镜像', /COPY\s+deploy\/runner\/entry\.sh\s+\/usr\/local\/bin\/runner-entry\.sh/.test(runnerDockerfile), '未把 entry.sh 装入镜像');
    record('runner 保留非 root 用户与入口', /USER\s+runner/.test(runnerDockerfile) && /ENTRYPOINT\s+\["\/usr\/local\/bin\/runner-entry\.sh"\]/.test(runnerDockerfile), '缺少 USER runner 或 entrypoint');
    record('runner 无秘密', secretFindings(runnerDockerfile).length === 0, `出现 ${secretFindings(runnerDockerfile).join(',')}`);
    record('runner Dockerfile 行尾 LF', !hasCrlf(runnerDockerfile), '包含 CRLF');
  }

  record('Dockerfile.from-app 已淘汰', !fs.existsSync(path.join(root, 'deploy/runner/Dockerfile.from-app')), '同名旧镜像复制捷径复活');

  for (const [file, entry, kind] of [
    ['deploy/runner/Dockerfile.proxy', 'proxy.mjs', 'ENTRYPOINT'],
    ['deploy/runner/Dockerfile.forwarder', 'model-forward.mjs', 'ENTRYPOINT'],
  ]) {
    const text = read(file);
    if (text === null) {
      record(`${file} 存在`, false, '文件缺失');
      continue;
    }
    const base = (text.match(/^FROM\s+(\S+)/m) || [])[1] || '';
    record(`${file} 不继承应用镜像`, base === 'node:22-bookworm', `基础镜像为 ${base || '(空)'}`);
    record(`${file} 不继承应用入口`, !/\/app\/start\.sh|runner-entry\.sh/.test(text), '引用了应用/runner 入口');
    record(`${file} 只带自己的入口`, new RegExp(`COPY\\s+\\S+\\s+/app/${entry.replace('.', '\\.')}`).test(text) && new RegExp(`${kind}\\s+\\[.*${entry.replace('.', '\\.')}`).test(text), `未 COPY 或未以 ${kind} 启动 /app/${entry}`);
    record(`${file} 不复制其它阶段产物`, !/--from=/.test(text), '使用了多阶段 COPY，可能带进应用镜像内容');
    record(`${file} 无秘密`, secretFindings(text).length === 0, `出现 ${secretFindings(text).join(',')}`);
    record(`${file} 行尾 LF`, !hasCrlf(text), '包含 CRLF');
  }

  const shellScripts = [];
  for (const dir of ['', 'scripts', 'deploy/runner']) {
    const abs = path.join(root, dir);
    if (!fs.existsSync(abs)) continue;
    for (const name of fs.readdirSync(abs)) {
      if (name.endsWith('.sh')) shellScripts.push(path.posix.join(dir, name));
    }
  }
  for (const file of shellScripts) {
    const text = read(file);
    record(`${file} 行尾 LF`, text === null || !hasCrlf(text), '包含 CRLF');
    record(`${file} 无秘密`, text === null || secretFindings(text).length === 0, '出现疑似凭据');
  }
  const entry = read('deploy/runner/entry.sh');
  if (entry !== null) {
    record('entry.sh 不吞掉复制失败', !/\|\|\s*true/.test(entry), '存在 || true 静默分支');
    record('entry.sh 只处理声明文件', /FILES=/.test(entry) && !/cp\s+-a\s+\S+\/\.\s/.test(entry), '看起来仍在整目录复制');
    record('entry.sh 有可移植 shebang', /^#!\/bin\/sh\r?\n/.test(entry), '缺少 #!/bin/sh');
    // 仓库在 Windows 上 core.fileMode=false，索引一律 100644；可执行性由 Dockerfile 保证。
    record('镜像内为入口加执行位', runnerDockerfile !== null && /chmod \+x \/usr\/local\/bin\/runner-entry\.sh/.test(runnerDockerfile), 'runner Dockerfile 未 chmod +x 入口');
  }

  // ---- U2 隔离拓扑 ----
  const composeText = read(COMPOSE_FILE);
  if (composeText === null) record('验收编排存在', false, `${COMPOSE_FILE} 缺失`);
  else {
    record('编排文本无 docker.sock', !/docker\.sock/.test(composeText), '出现 docker.sock');
    record('编排镜像身份来自清单', /image:\s*\$\{CTF_RUNNER_IMAGE:/.test(composeText) && /image:\s*\$\{CTF_EGRESS_IMAGE:/.test(composeText) && /image:\s*\$\{CTF_MODEL_FORWARD_IMAGE:/.test(composeText), 'runner/出口组件镜像写死或缺少必填校验');
    record('编排无明确秘密值', secretFindings(composeText).length === 0 && !/POSTGRES_PASSWORD:\s*(?!\$\{)\S/.test(composeText), '出现硬编码口令');
    record('编排行尾 LF', !hasCrlf(composeText), '包含 CRLF');

    let config = null;
    try {
      config = options.renderCompose ? options.renderCompose(root) : renderCompose(root);
    } catch (error) {
      record('编排可渲染', false, error.message);
    }
    if (config) {
      const services = config.services || {};
      record('编排 project 名独立', config.name === 'ctftutor-runner-acceptance', `project 名为 ${config.name || '(空)'}`);
      record('编排服务集合固定', EXPECTED_SERVICES.every(name => services[name]) && Object.keys(services).length === EXPECTED_SERVICES.length, `实际服务: ${Object.keys(services).join(',')}`);
      const networks = config.networks || {};
      record('internal 网络为 internal', Boolean(networks.internal && networks.internal.internal === true), 'internal 网络未声明 internal: true');
      record('出口网络独立于 internal', Boolean(networks.egress) && networks.internal !== networks.egress, '缺少独立出口网络');
      const runner = services.runner || {};
      const runnerNets = Object.keys(runner.networks || {});
      record('runner 只接 internal', runnerNets.length === 1 && runnerNets[0] === 'internal', `runner 网络: ${runnerNets.join(',') || '(空)'}`);
      for (const name of ['egress-proxy', 'model-forward']) {
        const nets = Object.keys((services[name] || {}).networks || {});
        record(`${name} 双网`, nets.includes('internal') && nets.includes('egress') && nets.length === 2, `${name} 网络: ${nets.join(',') || '(空)'}`);
      }
      const portOwner = Object.entries(services).filter(([, service]) => (service.ports || []).length && service !== runner);
      record('后端与出口服务不发布端口', portOwner.length === 0, `发布端口的服务: ${portOwner.map(([name]) => name).join(',') || '(无)'}`);
      // Docker 丢弃只挂 internal 网络的容器的宿主端口绑定，管理入口只能经显式本地隧道。
      const runnerPorts = publishedPorts(runner);
      record('runner 不发布宿主端口', runnerPorts.length === 0, `发布: ${JSON.stringify(runnerPorts)}`);
      record('runner 无 host-gateway', !(runner.extra_hosts || []).length, `extra_hosts: ${(runner.extra_hosts || []).join(',')}`);
      const runnerBinds = bindMounts(runner);
      record('runner 挂载最小且只读', runnerBinds.length === 1 && runnerBinds[0].target === '/mnt/client-config' && runnerBinds[0].readOnly, `runner 绑定: ${JSON.stringify(runnerBinds)}`);
      const allBinds = Object.values(services).flatMap(bindMounts);
      record('全栈不挂 socket/data/skills', allBinds.every(bind => !/docker\.sock|[\\/](data|skills)([\\/]|$)/i.test(bind.source)), `可疑绑定: ${allBinds.map(bind => bind.source).join(',')}`);
      const runnerEnv = runner.environment || {};
      record('runner 出口经 egress 代理', /egress-proxy:3128$/.test(String(runnerEnv.HTTP_PROXY || '')) && /egress-proxy:3128$/.test(String(runnerEnv.HTTPS_PROXY || '')), `proxy 变量: ${runnerEnv.HTTP_PROXY || '(空)'}`);
      record('runner 模型出口经 forwarder', /^http:\/\/model-forward:3425/.test(String(runnerEnv.CTF_CLAUDE_BASE_URL || '')), `CTF_CLAUDE_BASE_URL: ${runnerEnv.CTF_CLAUDE_BASE_URL || '(空)'}`);
      const noProxy = String(runnerEnv.NO_PROXY || '').split(',').map(entry => entry.trim()).filter(Boolean);
      record('NO_PROXY 只含 DB/回环/内部服务', noProxy.length > 0 && noProxy.every(entry => ALLOWED_NO_PROXY.includes(entry)), `NO_PROXY: ${noProxy.join(',') || '(空)'}`);
      record('无特权/宿主网络', Object.values(services).every(service => service.privileged !== true && service.network_mode !== 'host' && !(service.cap_add || []).length), '存在 privileged/network_mode: host/cap_add');
      record('无默认 bridge 兜底', Object.values(services).every(service => Object.keys(service.networks || {}).length > 0), '存在未声明网络的服务');
      const forward = (services['model-forward'] || {}).environment || {};
      record('forwarder 上游单端口', /^\d+$/.test(String(forward.UPSTREAM_PORT || '')) && Boolean(forward.UPSTREAM_HOST), `上游: ${forward.UPSTREAM_HOST}:${forward.UPSTREAM_PORT}`);
    }
  }

  // ---- 发布清单 ----
  if (options.manifest) {
    let manifest = null;
    try {
      manifest = typeof options.manifest === 'string' ? JSON.parse(fs.readFileSync(options.manifest, 'utf8')) : options.manifest;
    } catch (error) {
      record('清单可解析', false, error.message);
    }
    if (manifest) {
      record('清单 schema', manifest.schema === MANIFEST_SCHEMA, `schema 为 ${manifest.schema}`);
      const source = manifest.source || {};
      const shaOk = /^[0-9a-f]{12}(-dirty)?$/.test(String(source.sha || ''));
      record('清单源码 SHA', shaOk, `sha 为 ${source.sha}`);
      record('清单 VER', typeof source.ver === 'string' && source.ver.length > 0, '缺少 source.ver');
      const expectedTails = [];
      const tagList = [];
      for (const [key, slot] of [['app', 'app'], ['runner', 'runner'], ['egressProxy', 'egressProxy'], ['modelForward', 'modelForward']]) {
        const image = (manifest.images || {})[key];
        if (!image) {
          record(`清单镜像 ${key}`, false, '缺失');
          continue;
        }
        record(`清单镜像 ${key} 标签带源码版本`, typeof image.tag === 'string' && image.tag.endsWith(`:${source.sha}`), `tag 为 ${image.tag}`);
        record(`清单镜像 ${key} ID`, /^sha256:[0-9a-f]{64}$/.test(String(image.id || '')), `id 为 ${image.id}`);
        tagList.push({ key, tag: image.tag });
        if (image.id) expectedTails.push(image);
      }
      const clients = manifest.clients || {};
      record('清单客户端版本固定', /^\d+\.\d+\.\d+$/.test(String(clients.claude || '')) && /^\d+\.\d+\.\d+$/.test(String(clients.pi || '')) && /^v?\d+\.\d+\.\d+$/.test(String(clients.node || '')), `clients: ${JSON.stringify(clients)}`);
      record('清单记录平台', typeof manifest.platform === 'string' && manifest.platform.includes('/'), `platform 为 ${manifest.platform}`);
      const composeInfo = manifest.compose || {};
      record('清单记录编排文件', composeInfo.file === COMPOSE_FILE, `compose.file 为 ${composeInfo.file}`);
      if (composeInfo.sha256) {
        try {
          const digest = composeDigest(options.renderCompose ? options.renderCompose(root) : renderCompose(root));
          record('清单编排摘要一致', composeInfo.sha256 === digest, `清单 ${composeInfo.sha256} != 实测 ${digest}`);
        } catch (error) {
          record('清单编排摘要可核对', false, error.message);
        }
      } else {
        record('清单编排摘要存在', false, '缺少 compose.sha256');
      }
      const text = JSON.stringify(manifest);
      record('清单无秘密', secretFindings(text).length === 0, `出现 ${secretFindings(text).join(',')}`);
      const secretKeys = Object.keys(manifest).filter(key => /^(password|passwd|token|secret|api[_-]?key)$/i.test(key));
      record('清单无秘密字段', secretKeys.length === 0, `字段: ${secretKeys.join(',')}`);
      if (options.inspectImage) {
        for (const { key, tag } of tagList) {
          const image = manifest.images[key];
          try {
            const actual = options.inspectImage(tag);
            record(`清单镜像 ${key} 与本地一致`, actual && actual.Id === image.id, `清单 ${image.id} != 实测 ${actual && actual.Id}`);
          } catch (error) {
            record(`清单镜像 ${key} 与本地一致`, false, error.message);
          }
        }
      } else {
        record('清单镜像与本地一致', 'skip', '未提供 inspectImage，跳过 docker inspect');
      }
      if (options.imageHistory) {
        for (const { key, tag } of tagList) {
          const history = options.imageHistory(tag) || '';
          const hit = forbid.filter(marker => history.includes(marker));
          record(`镜像 ${key} 构建历史无替身秘密`, hit.length === 0, `历史中出现 ${hit.join(',')}`);
        }
      }
    }
  }

  // ---- 替身秘密标记（Dockerfile/脚本/编排） ----
  for (const file of ['Dockerfile', 'deploy/runner/Dockerfile', 'deploy/runner/Dockerfile.proxy', 'deploy/runner/Dockerfile.forwarder', 'deploy/runner/entry.sh', COMPOSE_FILE, ...shellScripts]) {
    const text = read(file);
    if (text === null) continue;
    const hit = forbid.filter(marker => text.includes(marker));
    if (hit.length) record(`${file} 无替身秘密标记`, false, `出现 ${hit.join(',')}`);
  }

  return { results, errors };
}

function main(argv) {
  let root = REPO;
  let manifest;
  let digestOnly = false;
  const forbid = [];
  for (let index = 0; index < argv.length; index++) {
    const arg = argv[index];
    if (arg === '--root') root = path.resolve(argv[++index]);
    else if (arg === '--manifest') manifest = path.resolve(argv[++index]);
    else if (arg === '--compose-digest') digestOnly = true;
    else if (arg === '--forbid') forbid.push(argv[++index]);
    else {
      console.error(`未知参数: ${arg}`);
      return 2;
    }
  }
  if (digestOnly) {
    console.log(composeDigest(renderCompose(root)));
    return 0;
  }
  const inspectImage = tag => {
    const result = spawnSync('docker', ['image', 'inspect', '--format', '{{json .}}', tag], { encoding: 'utf8' });
    if (result.status !== 0) throw new Error(`docker image inspect ${tag} 失败`);
    return JSON.parse(result.stdout);
  };
  const imageHistory = tag => {
    const result = spawnSync('docker', ['image', 'history', '--no-trunc', '--format', '{{.CreatedBy}}', tag], { encoding: 'utf8' });
    if (result.status !== 0) throw new Error(`docker image history ${tag} 失败`);
    return result.stdout;
  };
  const { results, errors } = checkRunnerRelease(root, {
    manifest,
    forbid,
    inspectImage: manifest ? inspectImage : undefined,
    imageHistory: manifest ? imageHistory : undefined,
  });
  for (const item of results) {
    const suffix = item.detail && item.status !== 'pass' ? ` (${item.detail})` : '';
    console.log(`${item.status.toUpperCase()} ${item.name}${suffix}`);
  }
  const pass = results.filter(item => item.status === 'pass').length;
  const skip = results.filter(item => item.status === 'skip').length;
  console.log(`checks=${results.length} pass=${pass} fail=${errors.length} skip=${skip}`);
  return errors.length ? 1 : 0;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  process.exitCode = main(process.argv.slice(2));
}
