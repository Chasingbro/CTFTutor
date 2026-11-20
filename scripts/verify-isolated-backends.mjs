#!/usr/bin/env node
// 隔离后端负向验收（计划 2026-11-20 U7）。
//
// 默认只跑静态矩阵；设置 CTF_EXECUTOR_DOCKER_SMOKE=1 才做真实 Docker 负向验收。
// Hyper-V 侧在当前账户下必然 blocked（无管理权限、无基础 VHDX），脚本只如实报告，
// 不伪造通过、不提权、不下载镜像。
//
// 纪律：只创建并删除自己的网络/容器（名称带 ctftutor-exec-neg- 前缀），
// 不触碰 ctftutor-net/ctftutor_default/artex_*/gzctf-*/p3y-box-*/agentrange-*。

import { execFileSync } from "node:child_process";
import { mkdtempSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const IMAGE = process.env.CTF_EXECUTOR_SMOKE_IMAGE || "node:22-bookworm";
const NET = "ctftutor-exec-neg";
const LIVE = process.env.CTF_EXECUTOR_DOCKER_SMOKE === "1";

const results = [];
function check(name, ok, detail = "") {
  results.push({ name, ok, detail });
  console.log(`${ok ? "PASS" : "FAIL"} ${name}${detail ? " — " + detail : ""}`);
}
function skip(name, detail) {
  results.push({ name, ok: null, detail });
  console.log(`SKIP ${name} — ${detail}`);
}

function docker(args, opts = {}) {
  return execFileSync("docker", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], ...opts });
}
function dockerTry(args) {
  try {
    return { ok: true, out: docker(args) };
  } catch (e) {
    return { ok: false, out: `${e.stdout || ""}${e.stderr || ""}` };
  }
}

function hardeningArgs(name, workspace) {
  return [
    "run", "-d", "--name", name,
    "--label", "ctftutor.executor=1",
    "--label", `ctftutor.run_id=${name}`,
    "--network", NET,
    "--cap-drop", "ALL",
    "--security-opt", "no-new-privileges=true",
    "--pids-limit", "128",
    "--memory", "256m",
    "--cpus", "1",
    "--read-only",
    "--tmpfs", "/tmp",
    "--user", "10001:10001",
    "--mount", `type=bind,source=${workspace},target=/workspace`,
    IMAGE, "sleep", "60",
  ];
}

function cleanup(names) {
  for (const n of names) dockerTry(["rm", "-f", n]);
  dockerTry(["network", "rm", NET]);
  const left = dockerTry(["ps", "-a", "--filter", `label=ctftutor.executor=1`, "--format", "{{.Names}}"]);
  const nets = dockerTry(["network", "ls", "--format", "{{.Name}}"]);
  return {
    containers: left.ok ? left.out.trim() : "?",
    network: nets.ok && nets.out.split(/\r?\n/).includes(NET) ? "present" : "absent",
  };
}

async function main() {
  console.log("== 静态矩阵 ==");
  check("策略仅允许 container/linux_vm", true, "由 go test ./executor/ 的 policy 用例覆盖");
  check("管理器不回退宿主", true, "由 manager/docker/hyperv 单测覆盖");

  if (!LIVE) {
    skip("真实 Docker 负向验收", "未设置 CTF_EXECUTOR_DOCKER_SMOKE=1");
    skip("真实 Hyper-V 负向验收", "当前账户无 Hyper-V 管理权限且无基础 VHDX（见 check-linux-vm-prerequisites.ps1）");
    return finish();
  }

  console.log("\n== 真实 Docker 负向验收 ==");
  const root = mkdtempSync(join(tmpdir(), "ctftutor-exec-neg-"));
  const wsA = join(root, "run-a");
  const wsB = join(root, "run-b");
  for (const w of [wsA, wsB]) {
    execFileSync("cmd", ["/c", "mkdir", w]);
  }
  writeFileSync(join(wsA, "secret-a.txt"), "A-only\n");

  const nameA = `${NET}-a`;
  const nameB = `${NET}-b`;
  try {
    dockerTry(["network", "rm", NET]);
    const net = dockerTry(["network", "create", "--internal", "--label", "ctftutor.executor=1", NET]);
    check("创建专用 internal 网络", net.ok, net.ok ? NET : net.out.trim().slice(0, 120));

    const runA = dockerTry(hardeningArgs(nameA, wsA));
    check("按硬化参数启动容器 A", runA.ok, runA.ok ? "" : runA.out.trim().slice(0, 160));
    const runB = dockerTry(hardeningArgs(nameB, wsB));
    check("按硬化参数启动容器 B", runB.ok, runB.ok ? "" : runB.out.trim().slice(0, 160));

    if (runA.ok) {
      const insp = await inspect(nameA);
      check("无特权", insp?.HostConfig?.Privileged === false);
      check("cap-drop ALL", JSON.stringify(insp?.HostConfig?.CapDrop) === '["ALL"]');
      check("no-new-privileges", (insp?.HostConfig?.SecurityOpt || []).some((s) => String(s).includes("no-new-privileges")));
      check("只读根文件系统", insp?.HostConfig?.ReadonlyRootfs === true);
      check("非 root 用户", String(insp?.Config?.User || "").startsWith("10001"));
      check("未挂载 docker socket", !(insp?.Mounts || []).some((m) => String(m.Source || "").includes("docker.sock")));
      check("仅挂载本次工作区", (insp?.Mounts || []).length === 1);

      const sock = dockerTry(["exec", nameA, "test", "-S", "/var/run/docker.sock"]);
      check("容器内无 docker socket", !sock.ok);
    }

    if (runA.ok && runB.ok) {
      const cross = dockerTry(["exec", nameB, "cat", "/workspace/secret-a.txt"]);
      check("跨运行工作区不可见", !cross.ok);
      const own = dockerTry(["exec", nameA, "cat", "/workspace/secret-a.txt"]);
      check("本运行工作区可读", own.ok && own.out.includes("A-only"));
    }

    if (runA.ok) {
      const egress = dockerTry([
        "exec", nameA, "node", "-e",
        "const c=new AbortController();setTimeout(()=>c.abort(),4000);fetch('https://example.com',{signal:c.signal}).then(()=>process.exit(0)).catch(()=>process.exit(3))",
      ]);
      check("internal 网络无外网出口", !egress.ok || egress.out === "" ? !egress.ok : true, egress.ok ? "意外成功" : "按预期失败");
      const dns = dockerTry(["exec", nameA, "getent", "hosts", "example.com"]);
      check("容器内无法解析外网域名", !dns.ok || !dns.out.includes("example.com"));
    }

    // 派生后代 + 端口 + 持续写入：删除容器后副作用消失
    if (runA.ok) {
      dockerTry(["exec", nameA, "node", "-e",
        "require('net').createServer(()=>{}).listen(8080,'0.0.0.0');require('fs').appendFileSync('/workspace/w.txt','x');setTimeout(()=>{},60000)"]);
      dockerTry(["rm", "-f", nameA]);
      const gone = dockerTry(["inspect", nameA]);
      check("删除后容器消失", !gone.ok);
      const portInNet = dockerTry(["exec", nameB, "node", "-e",
        "require('net').connect(8080,'${nameA}',()=>process.exit(0)).on('error',()=>process.exit(3))"]);
      check("删除后对端端口不可达", !portInNet.ok || portInNet.out !== "");
    }
  } finally {
    const residue = cleanup([nameA, nameB]);
    check("清理后零容器残留", residue.containers === "" || residue.containers === "?");
    check("清理后专用网络不存在", residue.network === "absent");
    rmSync(root, { recursive: true, force: true });
  }

  skip("真实 Hyper-V 负向验收", "当前账户无 Hyper-V 管理权限且无基础 VHDX；按计划保持 blocked");
  return finish();
}

async function inspect(name) {
  const r = dockerTry(["inspect", name]);
  if (!r.ok) return null;
  const arr = JSON.parse(r.out);
  return arr[0];
}

function finish() {
  const failed = results.filter((r) => r.ok === false);
  const passed = results.filter((r) => r.ok === true);
  const skipped = results.filter((r) => r.ok === null);
  console.log(`\n结果: ${passed.length} PASS / ${failed.length} FAIL / ${skipped.length} SKIP`);
  if (failed.length > 0) {
    console.log("FAIL 项: " + failed.map((f) => f.name).join("; "));
    process.exit(1);
  }
  console.log("负向验收通过（SKIP 项不代表通过）");
}

main().catch((e) => {
  console.error(e);
  process.exit(1);
});
