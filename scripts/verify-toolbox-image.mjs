#!/usr/bin/env node
// 工具底座镜像冒烟（L1，零 LLM 成本、零外网依赖）。
//
// 用法：
//   node scripts/verify-toolbox-image.mjs [镜像:tag] [--profile default|pentest|binary|cloud] [--json]
//   默认镜像随 profile：default=ctf-toolbox-slim:stage-20261214
//                     pentest=ctf-toolbox-pentest:local
//                     binary=ctf-toolbox-binary:local
//                     cloud=ctf-toolbox-cloud:local
//
// 判据：每个检查都在 `docker run --rm --network none` 的临时容器里跑，
// 因此「工具可用」同时证明它不依赖外网（离线靶场/评测环境必须成立）。
// 任何一项必需检查失败，进程以非零码退出；报告里逐项给出命令、退出码与首行输出。
import { spawnSync } from 'node:child_process';

const DEFAULT_IMAGES = {
  default: 'ctf-toolbox-slim:stage-20261214',
  pentest: 'ctf-toolbox-pentest:local',
  binary: 'ctf-toolbox-binary:local',
  cloud: 'ctf-toolbox-cloud:local',
};
const TIMEOUT_MS = 180_000;

const args = process.argv.slice(2);
const asJson = args.includes('--json');
let profile = 'default';
let image = null;
for (let i = 0; i < args.length; i++) {
  const a = args[i];
  if (a === '--json') continue;
  if (a === '--profile') {
    profile = args[++i];
    continue;
  }
  if (a.startsWith('--profile=')) {
    profile = a.slice('--profile='.length);
    continue;
  }
  if (a.startsWith('--')) continue;
  if (image === null) image = a;
}
if (!Object.prototype.hasOwnProperty.call(DEFAULT_IMAGES, profile)) {
  const msg = `未知 profile：${profile}（支持 default / pentest / binary / cloud）`;
  if (asJson) console.log(JSON.stringify({ profile, ok: false, error: msg }, null, 2));
  else console.error(msg);
  process.exit(2);
}
if (image === null) image = DEFAULT_IMAGES[profile];

// 每项：name、cmd（在容器内用 sh -lc 执行）、expect（对合并输出的断言）、required。
const CHECKS = [
  {
    name: 'nuclei 可执行',
    cmd: 'command -v nuclei && nuclei -version',
    expect: out => /nuclei/i.test(out),
    required: true,
  },
  {
    name: 'nuclei 离线模板存在',
    cmd: 'find /opt/nuclei-templates -type f -name "*.yaml" | wc -l',
    expect: out => Number.parseInt(firstLine(out), 10) > 0,
    required: true,
    detail: out => `模板数=${firstLine(out)}`,
  },
  {
    name: 'nuclei 精选 cves 子集存在',
    cmd: 'test -d /opt/nuclei-templates/cves && echo present',
    expect: out => /present/.test(out),
    required: true,
  },
  {
    name: 'nuclei -duc 离线可用（不触发模板更新）',
    // 目标不可达是预期的，所以退出码不作为判据；判据是「nuclei 真的存在并运行了，
    // 且既没有未知参数错误，也没有尝试联网更新模板」。工具缺失必须判红，不能假通过。
    cmd: 'command -v nuclei >/dev/null 2>&1 || { echo "nuclei-missing"; exit 0; }; nuclei -duc -t /opt/nuclei-templates/cves/ -u http://127.0.0.1:9/ -silent -nc -timeout 2 -retries 0 2>&1; echo "rc=$?"',
    expect: out =>
      !/nuclei-missing|not found/i.test(out) &&
      !/unknown flag|unknown shorthand/i.test(out) &&
      !/no templates (were )?(found|provided)/i.test(out) &&
      !/failed to update|unable to update|downloading templates/i.test(out),
    required: true,
  },
  { name: 'ffuf 可执行', cmd: 'ffuf -V', expect: out => /ffuf/i.test(out), required: true },
  { name: 'sqlmap 可执行', cmd: 'sqlmap --version', expect: out => /sqlmap/i.test(out), required: true },
  {
    // 版本号在 pwnlib 上（pwn 本身没有 __version__），别再被 AttributeError 误判成缺工具。
    name: 'pwntools 可导入',
    cmd: 'python3 -c "import pwn, pwnlib; print(pwnlib.__version__)"',
    expect: out => /\d+\.\d+/.test(out),
    required: true,
  },
  {
    // 离线靶场里每次 import pwn 都去连 PyPI 查更新，既慢又吵；新镜像必须关掉。
    // 关闭方式：镜像内写 /etc/pwn.conf 的 [update] interval=never（或等效配置）。
    name: 'pwntools 导入不触发联网更新检查',
    cmd: 'python3 -c "import pwn" 2>&1',
    expect: out => !/Checking for new versions of pwntools/i.test(out) && !/PyPI/i.test(out),
    required: true,
  },
  {
    name: 'checksec 可执行',
    cmd: 'command -v checksec && (checksec --version 2>&1 || true)',
    expect: out => /checksec/i.test(out),
    required: true,
  },
  { name: 'nmap 可执行', cmd: 'nmap --version', expect: out => /nmap/i.test(out), required: true },
  { name: 'gdb 可执行', cmd: 'gdb --version', expect: out => /gdb/i.test(out), required: true },
  { name: 'jq 可执行', cmd: 'jq --version', expect: out => /jq/i.test(out), required: true },
  { name: 'hydra 可执行', cmd: 'hydra -h 2>&1 | head -n 2', expect: out => /hydra/i.test(out), required: true },
  { name: 'proxychains4 可执行', cmd: 'command -v proxychains4', expect: out => /proxychains4/.test(out), required: true },
  { name: 'socat 可执行', cmd: 'socat -V 2>&1 | head -n 2', expect: out => /socat/i.test(out), required: true },
  { name: 'chisel 可执行', cmd: 'chisel --version 2>&1', expect: out => /\d+\.\d+/.test(out), required: true },
  { name: 'gost 可执行', cmd: 'gost -V 2>&1', expect: out => /gost/i.test(out), required: true },
  { name: 'fscan 可执行', cmd: 'command -v fscan && (fscan -h 2>&1 | head -n 2 || true)', expect: out => /fscan/i.test(out), required: true },
  { name: 'impacket 可导入', cmd: 'python3 -c "import impacket; print(impacket.__file__)"', expect: out => /impacket/.test(out), required: true },
];

const PENTEST_EXTRA = [
  {
    name: 'curl_cffi 可导入',
    cmd: 'python3 -c "import curl_cffi; print(curl_cffi.__file__)"',
    expect: out => /curl_cffi/.test(out),
    required: true,
  },
  {
    name: 'httpx 可执行',
    cmd: 'command -v httpx && httpx -version 2>&1',
    expect: out => /httpx/i.test(out) && /\d+\.\d+/.test(out),
    required: true,
  },
  {
    name: 'WAF 规避字典存在',
    cmd: 'test -s /opt/wordlists/waf-bypass-headers.txt && wc -l < /opt/wordlists/waf-bypass-headers.txt',
    expect: out => Number.parseInt(firstLine(out), 10) > 0,
    required: true,
    detail: out => `条目数=${firstLine(out)}`,
  },
  { name: 'rg (ripgrep) 可执行', cmd: 'rg --version | head -n 1', expect: out => /ripgrep/i.test(out), required: true },
  { name: 'tshark 可执行', cmd: 'tshark --version | head -n 1', expect: out => /tshark/i.test(out), required: true },
  { name: 'binwalk 可执行', cmd: 'binwalk -h 2>&1 | head -n 2', expect: out => /binwalk/i.test(out), required: true },
  {
    name: 'pycryptodome 可导入',
    cmd: 'python3 -c "import Crypto; print(Crypto.__version__)"',
    expect: out => /\d+\.\d+/.test(out),
    required: true,
  },
  {
    name: 'gmpy2+sympy 可导入',
    cmd: 'python3 -c "import gmpy2, sympy; print(gmpy2.version(), sympy.__version__)"',
    expect: out => /\d+\.\d+/.test(out),
    required: true,
  },
  {
    name: 'scapy 可导入',
    cmd: 'python3 -c "import scapy; print(scapy.__version__)"',
    expect: out => /\d+\.\d+/.test(out),
    required: true,
  },
];

const CLOUD_CHECKS = [
  { name: 'kubectl 可执行', cmd: 'kubectl version --client', expect: out => /Client Version/i.test(out), required: true },
  { name: 'cdk 可执行', cmd: 'command -v cdk && (cdk --help 2>&1 | head -n 2)', expect: out => /cdk/i.test(out), required: true },
  { name: 'etcdctl 可执行', cmd: 'etcdctl version', expect: out => /etcdctl/i.test(out), required: true },
  { name: 'crictl 可执行', cmd: 'crictl --version', expect: out => /crictl/i.test(out), required: true },
  { name: 'trivy 可执行', cmd: 'trivy --version | head -n 2', expect: out => /Version:\s*\d+\.\d+/i.test(out), required: true },
  { name: 'yq 可执行', cmd: 'yq --version', expect: out => /yq/i.test(out), required: true },
  {
    name: 'boto3+kubernetes 可导入',
    cmd: 'python3 -c "import boto3, kubernetes; print(boto3.__version__)"',
    expect: out => /\d+\.\d+/.test(out),
    required: true,
  },
];

const BINARY_CHECKS = [
  { name: 'gdb 可执行', cmd: 'gdb --version', expect: out => /gdb/i.test(out), required: true },
  {
    name: 'pwntools 可导入',
    cmd: 'python3 -c "import pwn, pwnlib; print(pwnlib.__version__)"',
    expect: out => /\d+\.\d+/.test(out),
    required: true,
  },
  {
    name: 'pwntools 导入不触发联网更新检查',
    cmd: 'python3 -c "import pwn" 2>&1',
    expect: out => !/Checking for new versions of pwntools/i.test(out) && !/PyPI/i.test(out),
    required: true,
  },
  {
    name: 'checksec 可执行',
    cmd: 'command -v checksec && (checksec --version 2>&1 || true)',
    expect: out => /checksec/i.test(out),
    required: true,
  },
  { name: 'ROPgadget 可执行', cmd: 'ROPgadget --version 2>&1', expect: out => /ROPgadget/i.test(out), required: true },
  { name: 'patchelf 可执行', cmd: 'patchelf --version 2>&1', expect: out => /patchelf/i.test(out), required: true },
  { name: 'capstone 反汇编引擎可导入', cmd: 'python3 -c "import capstone; print(capstone.__version__)"', expect: out => /\d+\.\d+/.test(out), required: true },
  { name: 'qemu-x86_64 可执行', cmd: 'qemu-x86_64 --version 2>&1', expect: out => /qemu/i.test(out), required: true },
  { name: 'afl-fuzz 可执行', cmd: 'afl-fuzz -h 2>&1 | head -n 2', expect: out => /afl/i.test(out), required: true },
  {
    name: 'clang -fsanitize=address 可用',
    cmd: 'd=$(mktemp -d) && printf "int main(void){return 0;}\\n" > "$d/t.c" && clang -fsanitize=address -o "$d/t" "$d/t.c" && "$d/t" && echo asan-ok; rc=$?; rm -rf "$d"; exit $rc',
    expect: out => /asan-ok/.test(out),
    required: true,
  },
  { name: 'z3 可导入', cmd: 'python3 -c "import z3; print(z3.get_version_string())"', expect: out => /\d+\.\d+/.test(out), required: true },
  { name: 'gef.py 存在', cmd: 'test -s /opt/gef/gef.py && echo present', expect: out => /present/.test(out), required: true },
];

const PROFILE_CHECKS = {
  default: CHECKS,
  pentest: [...CHECKS, ...PENTEST_EXTRA],
  binary: BINARY_CHECKS,
  cloud: CLOUD_CHECKS,
};

function docker(argv, timeout = TIMEOUT_MS) {
  const r = spawnSync('docker', argv, { encoding: 'utf8', timeout });
  return { code: r.status, out: (r.stdout || '') + (r.stderr || ''), error: r.error };
}

function firstLine(text) {
  return text.split(/\r?\n/).map(l => l.trim()).filter(Boolean)[0] || '';
}

function inspectImage() {
  const r = docker(['image', 'inspect', image, '--format', '{{.Id}}|{{.Size}}'], 60_000);
  if (r.code !== 0) return null;
  const [id, size] = r.out.trim().split('|');
  return { id, sizeBytes: Number.parseInt(size, 10) };
}

function runCheck(check) {
  const r = docker(['run', '--rm', '--network', 'none', '--entrypoint', '/bin/sh', image, '-lc', check.cmd]);
  const out = r.out || '';
  const ok = r.code === 0 ? check.expect(out) : false;
  const detail = check.detail ? check.detail(out) : firstLine(out);
  return {
    name: check.name,
    required: check.required,
    ok,
    exitCode: r.code,
    detail,
    error: r.error ? String(r.error.message || r.error) : '',
  };
}

const meta = inspectImage();
if (!meta) {
  const msg = `镜像不存在或 docker 不可用：${image}`;
  if (asJson) console.log(JSON.stringify({ image, profile, ok: false, error: msg }, null, 2));
  else console.error(msg);
  process.exit(2);
}

const results = PROFILE_CHECKS[profile].map(runCheck);
const failed = results.filter(r => r.required && !r.ok);
const report = {
  image,
  profile,
  imageId: meta.id,
  imageSizeBytes: meta.sizeBytes,
  network: 'none（离线判据）',
  passed: results.length - failed.length,
  failed: failed.length,
  results,
};

if (asJson) {
  console.log(JSON.stringify(report, null, 2));
} else {
  console.log(`镜像 ${image}`);
  console.log(`  profile=${profile}`);
  console.log(`  id=${meta.id}`);
  console.log(`  size=${(meta.sizeBytes / 1024 / 1024 / 1024).toFixed(2)}GB`);
  console.log('  网络=none（离线判据）');
  for (const r of results) {
    const mark = r.ok ? 'PASS' : 'FAIL';
    console.log(`  [${mark}] ${r.name} (exit=${r.exitCode}) ${r.detail}`);
    if (!r.ok && r.error) console.log(`         error=${r.error}`);
  }
  console.log(`汇总：PASS ${report.passed} / FAIL ${report.failed}`);
}

process.exit(failed.length === 0 ? 0 : 1);
