import {
  buildModelPolicyRows,
  createResolutionController,
  MODEL_POLICY_SOURCES,
  modelPolicySource,
} from './model-policy.ts';
import assert from 'node:assert/strict';
import test from 'node:test';

const res = (extra = {}) => ({
  name: 'p1',
  format: 'openai',
  model: 'm-1',
  source: 'agent_binding',
  available: true,
  ...extra,
});

const byKey = (rows) => Object.fromEntries(rows.map((r) => [r.key, r]));
const roles = (rows) => rows.map((r) => r.key);

// 可控合成 Promise：手动决定哪个请求先 settle，用来复现竞态顺序。
function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const flush = () => new Promise((r) => setImmediate(r));

test('每个来源都有中文标签，未识别的来源原样显示且不推断', () => {
  assert.deepEqual(Object.keys(MODEL_POLICY_SOURCES).sort(), [
    'agent_binding',
    'environment',
    'global',
    'global_profile',
    'task_chain',
  ]);
  assert.equal(modelPolicySource('task_chain').label, '任务配置链');
  assert.equal(modelPolicySource('environment').label, '环境变量');
  assert.equal(modelPolicySource('brand_new_source').label, 'brand_new_source');
  assert.match(modelPolicySource('brand_new_source').detail, /未识别/);
  assert.equal(modelPolicySource(undefined).label, '未知来源');
});

test('三个执行角色按各自解析结果显示来源、模型与可用性', () => {
  const rows = buildModelPolicyRows({
    mainagent: res({ name: 'main-profile', model: 'gpt-x', source: 'agent_binding' }),
    planner: res({ name: 'planner-profile', model: 'claude-y', source: 'task_chain' }),
    worker: res({ name: '全局配置', model: 'env-z', format: '', source: 'environment' }),
  });
  const rows_ = byKey(rows);
  assert.equal(rows_.mainagent.status, 'resolvable');
  assert.equal(rows_.mainagent.statusLabel, '配置可解析');
  assert.equal(rows_.mainagent.sourceLabel, 'Agent 绑定');
  assert.equal(rows_.mainagent.model, 'gpt-x');
  assert.equal(rows_.planner.sourceLabel, '任务配置链');
  assert.equal(rows_.planner.model, 'claude-y');
  assert.equal(rows_.worker.sourceLabel, '环境变量');
  assert.equal(rows_.worker.profileName, '全局配置');
});

test('不可用时保留服务端原因，不清空来源标签', () => {
  const [mainagent] = buildModelPolicyRows({
    mainagent: { name: '', format: '', model: '', source: 'task_chain', available: false, reason: '任务 LLM 配置链额度已耗尽' },
    planner: res(),
    worker: res(),
  });
  assert.equal(mainagent.status, 'unavailable');
  assert.equal(mainagent.statusLabel, '不可用');
  assert.equal(mainagent.reason, '任务 LLM 配置链额度已耗尽');
  assert.equal(mainagent.sourceLabel, '任务配置链');
  assert.equal(mainagent.model, '');
});

test('完全没有可用配置时仍给出全局来源与原因', () => {
  const rows = byKey(
    buildModelPolicyRows({
      mainagent: { name: '', format: '', model: '', source: 'global', available: false, reason: '没有可用的 LLM 配置' },
      planner: res(),
      worker: res(),
    }),
  );
  assert.equal(rows.mainagent.statusLabel, '不可用');
  assert.equal(rows.mainagent.sourceLabel, '无可用配置');
  assert.equal(rows.mainagent.reason, '没有可用的 LLM 配置');
});

test('Scout 从 Worker 推导，标明继承而不是独立模型', () => {
  const rows = byKey(
    buildModelPolicyRows({
      mainagent: res(),
      planner: res(),
      worker: res({ name: 'worker-profile', model: 'w-model', source: 'global_profile' }),
    }),
  );
  assert.equal(rows.scout.status, 'inherited');
  assert.equal(rows.scout.statusLabel, '继承 Worker · 配置可解析');
  assert.equal(rows.scout.model, 'w-model');
  assert.equal(rows.scout.profileName, 'worker-profile');
  assert.equal(rows.scout.sourceLabel, '继承 Worker · 全局激活配置');
  assert.match(rows.scout.note, /推导/);
  assert.notEqual(rows.scout.model, undefined);
});

test('绿色状态只声明配置可解析，不暗示调用可用', () => {
  const rows = buildModelPolicyRows({
    mainagent: res(),
    planner: res({ available: false, name: '', model: '', source: 'global', reason: '没有可用的 LLM 配置' }),
    worker: res(),
  });
  const r = byKey(rows);
  assert.equal(r.mainagent.statusLabel, '配置可解析');
  assert.doesNotMatch(r.mainagent.statusLabel, /可用/);
  assert.match(r.mainagent.note, /未验证/);
  assert.equal(r.planner.statusLabel, '不可用');
  // Scout 继承 Worker 的解析结果，同样不能暗示验证过调用。
  assert.doesNotMatch(r.scout.statusLabel, /可用/);
  assert.match(r.scout.note, /未验证/);
});

test('Worker 不可用时 Scout 同步显示不可用并带同一原因', () => {
  const rows = byKey(
    buildModelPolicyRows({
      mainagent: res(),
      planner: res(),
      worker: { name: '', format: '', model: '', source: 'agent_binding', available: false, reason: 'LLM 配置未设置 API Key' },
    }),
  );
  assert.equal(rows.scout.status, 'unavailable');
  assert.equal(rows.scout.statusLabel, '继承 Worker · 不可用');
  assert.equal(rows.scout.reason, 'LLM 配置未设置 API Key');
});

test('审计行恒为未接入，评审行只给对方设置页入口', () => {
  const rows = byKey(buildModelPolicyRows(null));
  assert.equal(rows.audit.status, 'not_wired');
  assert.equal(rows.audit.statusLabel, '未接入');
  assert.equal(rows.audit.model, '');
  assert.match(rows.audit.note, /尚未上线/);
  assert.equal(rows.reviewer.status, 'external');
  assert.equal(rows.reviewer.href, '/system/settings');
  assert.match(rows.reviewer.note, /不会回退/);
});

test('未加载时三个执行角色与 Scout 都标未加载，行顺序稳定', () => {
  const rows = buildModelPolicyRows(null);
  assert.deepEqual(roles(rows), ['mainagent', 'planner', 'worker', 'scout', 'audit', 'reviewer']);
  for (const key of ['mainagent', 'planner', 'worker', 'scout']) {
    assert.equal(byKey(rows)[key].statusLabel, '未加载');
  }
  assert.deepEqual(roles(buildModelPolicyRows(undefined)), roles(rows));
});

test('切换任务后旧请求迟到的 success 不覆盖新任务结果', async () => {
  const pending = new Map();
  const controller = createResolutionController((id) => {
    const d = deferred();
    pending.set(id, d);
    return d.promise;
  });

  controller.load('A');
  assert.equal(controller.getState().taskId, 'A');
  assert.equal(controller.getState().loading, true);

  controller.load('B');
  // 切换瞬间必须清空上一任务的结果与错误，只保留加载态。
  assert.deepEqual(controller.getState(), { taskId: 'B', resolutions: null, error: '', loading: true });

  pending.get('B').resolve({ mainagent: res({ model: 'from-B' }), planner: res(), worker: res() });
  await flush();
  pending.get('A').resolve({ mainagent: res({ model: 'from-A' }), planner: res(), worker: res() });
  await flush();

  const state = controller.getState();
  assert.equal(state.taskId, 'B');
  assert.equal(state.loading, false);
  assert.equal(state.error, '');
  assert.equal(state.resolutions.mainagent.model, 'from-B');
});

test('旧请求迟到的 error 不污染新任务状态', async () => {
  const pending = new Map();
  const controller = createResolutionController((id) => {
    const d = deferred();
    pending.set(id, d);
    return d.promise;
  });

  controller.load('A');
  controller.load('B');
  pending.get('A').reject(new Error('A 失败'));
  await flush();
  assert.equal(controller.getState().error, '');
  assert.equal(controller.getState().loading, true);

  pending.get('B').resolve({ mainagent: res({ model: 'from-B' }), planner: res(), worker: res() });
  await flush();
  assert.equal(controller.getState().resolutions.mainagent.model, 'from-B');
  assert.equal(controller.getState().error, '');
});

test('快速刷新同一任务只认最后一次请求的结果', async () => {
  const requests = [];
  const controller = createResolutionController((id) => {
    const d = deferred();
    requests.push({ id, d });
    return d.promise;
  });

  controller.load('A');
  controller.load('A');
  requests[1].d.resolve({ mainagent: res({ model: 'second' }), planner: res(), worker: res() });
  await flush();
  requests[0].d.resolve({ mainagent: res({ model: 'first' }), planner: res(), worker: res() });
  await flush();

  assert.equal(controller.getState().resolutions.mainagent.model, 'second');
  assert.equal(controller.getState().loading, false);
});

test('取消选择与卸载都会清空或作废在途请求', async () => {
  const requests = [];
  const controller = createResolutionController((id) => {
    const d = deferred();
    requests.push({ id, d });
    return d.promise;
  });

  controller.load('A');
  controller.load('');
  assert.deepEqual(controller.getState(), { taskId: '', resolutions: null, error: '', loading: false });

  controller.load('B');
  controller.dispose();
  requests.at(-1).d.resolve({ mainagent: res({ model: 'late' }), planner: res(), worker: res() });
  await flush();
  // 卸载后不再回流任何状态。
  assert.equal(controller.getState().resolutions, null);
  assert.equal(controller.getState().loading, true);
});

test('订阅者在每次状态变化时拿到最新状态', async () => {
  const seen = [];
  const controller = createResolutionController(() =>
    Promise.resolve({ mainagent: res(), planner: res(), worker: res() }),
  );
  const unsubscribe = controller.subscribe((state) => seen.push(state.loading));
  controller.load('A');
  await flush();
  unsubscribe();
  controller.load('A');
  await flush();
  assert.deepEqual(seen, [true, false]);
});
