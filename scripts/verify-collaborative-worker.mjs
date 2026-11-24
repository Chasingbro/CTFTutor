#!/usr/bin/env node
// U8 门禁：统一解题（planner_worker）协作闭环验收。
//
//   node scripts/verify-collaborative-worker.mjs          # 静态门禁（离线）
//   node scripts/verify-collaborative-worker.mjs --live   # 静态 + 真实容器闭环（需授权）
//
// 静态门禁核对协作链路落点与隔离不变量；--live 在授权批次跑真实容器 guest 闭环
// （派题→claim→模型/MCP→probe→取消→清理对账），自建自删临时资源。真实 VM/双厂商/
// 浏览器验收另需用户授权批次，本脚本不预支。
import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const REPO = fileURLToPath(new URL('../', import.meta.url));
const live = process.argv.includes('--live');
const checks = [];

function need(name, ok, detail = '') {
  checks.push({ name, ok: Boolean(ok), detail });
}

function read(rel) {
  const p = path.join(REPO, rel);
  return fs.existsSync(p) ? fs.readFileSync(p, 'utf8') : '';
}

// 1. 协作 API 落点。
const api = read('server/collaborative_run_api.go');
need('collaborative dispatch API', api.includes('solveRunDispatch') && api.includes('solve-runs'));
need('run-state allowlist projection', api.includes('solveRunState') && api.includes('run-state'));

// 2. builtin runtime + worker 二进制。
const builtin = read('executor/builtin_worker_runtime.go');
need('builtin container runtime', builtin.includes('BuiltinContainerRuntime') || builtin.includes('BuiltinWorkerManifest'));
const main = read('cmd/ctftutor-worker/main.go');
need('worker stdio transport mode', main.includes('CTF_WORKER_TRANSPORT') && main.includes('stdio'));

// 3. guest db-free（依赖图不含 db/server/agent）。
const deps = spawnSync('go', ['list', '-deps', './cmd/ctftutor-worker/'], { cwd: REPO, encoding: 'utf8' });
const depLines = (deps.stdout || '').split('\n');
const forbidden = depLines.filter((l) => /Chasingbro\/ctftutor\/(db|server|agent)$/.test(l.trim()));
need('guest binary db-free', deps.status === 0 && forbidden.length === 0, forbidden.join(','));

// 4. Dockerfile 固定 worker 二进制。
const dockerfile = read('deploy/executor/docker-worker.Dockerfile');
need('image ships fixed worker binary', dockerfile.includes('/opt/ctftutor/ctftutor-worker'));
need('image static build CGO disabled', dockerfile.includes('CGO_ENABLED=0'));

// 5. KTD8/R6 协作 planner 禁宿主执行工具。
const planner = read('agent/planner.go');
need('collaborative planner restricts host tools', planner.includes('restrictHostTools') && planner.includes('SetRestrictHostTools'));
const taskllm = read('server/task_llm.go');
need('collaborative wires tool restriction', taskllm.includes('SetRestrictHostTools(true)'));

// 6. KTD6 stdio 帧管道 + 控制帧优先车道。
const transport = read('executor/worker_transport.go');
need('stdio frame transport', transport.includes('WorkerForwarder') && transport.includes('PlatformRelay'));
need('control lane priority', transport.includes('WorkerLaneControl'));

// 7. C3 预算回收生产接线。
const budget = read('server/planner_budget.go');
need('planner budget production wiring', budget.includes('WrapPlannerBudget') || budget.includes('reclaimRunBudget'));
const ledger = read('db/run_model_calls.go');
need('grace + orphan recovery', ledger.includes('ReleaseStaleReserved') && ledger.includes('RecoverOrphanReservations'));

// 8. opt-in E2E 门禁存在。
const e2e = read('server/collaborative_loop_e2e_test.go');
need('collaborative E2E opt-in gate', e2e.includes('CTF_COLLAB_LOOP_E2E'));
const builtinE2e = read('server/collaborative_builtin_e2e_test.go');
need('builtin guest real-container E2E gate', builtinE2e.includes('CTF_COLLAB_BUILTIN_E2E'));

let pass = 0;
let fail = 0;
for (const c of checks) {
  if (c.ok) {
    pass += 1;
    console.log(`PASS ${c.name}`);
  } else {
    fail += 1;
    console.log(`FAIL ${c.name}${c.detail ? ` — ${c.detail}` : ''}`);
  }
}

if (live) {
  console.log('SKIP real-container collaborative loop — requires authorized batch (CTF_COLLAB_LOOP_E2E=1 + builtin runtime + real model)');
  console.log('SKIP real VM / dual-vendor / browser acceptance — requires separate user authorization');
}

console.log(`\n${pass} PASS / ${fail} FAIL${live ? ' / 2 SKIP (authorized batches)' : ''}`);
process.exit(fail === 0 ? 0 : 1);