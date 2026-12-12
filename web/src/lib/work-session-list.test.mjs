import assert from 'node:assert/strict';
import test from 'node:test';
import { groupWorkSessions, visibleWorkSessions, workSessionLabels } from './work-session-list.ts';

const item = (id, extra = {}) => ({ id: String(id), createdAt: '2026-12-11T10:00:00Z', status: 'done', ...extra });
const ids = (items) => items.map(({ id }) => id);

test('structured challenge groups ignore batch and title, and isolate inherited sources', () => {
  const rows = [
    item(1, { challengeKey: 'chal:a', raceGroupId: 'rg-1' }),
    item(2, { challengeKey: 'chal:a', raceGroupId: 'rg-2' }),
    item(3, { challengeKey: 'chal:b', title: 'same title' }),
    item(4, { challengeKey: 'chal:a', inherited: true, source_task_id: '12' }),
    item(5, { title: 'chal:a' }),
    item(6, { challengeKey: 'chal:a', inherited: true }),
  ];
  const groups = groupWorkSessions(rows, 'group');
  assert.deepEqual(groups.map(({ items }) => ids(items)), [['4'], ['3'], ['2', '1'], ['6', '5']]);
  assert.equal(groups.at(-1).label, '未分组');
  assert.deepEqual(workSessionLabels({ challenge_key: ' chal:a ', race_group_id: 'rg-2' }), { challengeKey: 'chal:a', raceGroupId: 'rg-2' });
  assert.deepEqual(workSessionLabels({ challenge_key: {}, summary: 'chal:a' }), { challengeKey: undefined, raceGroupId: undefined });
});

test('creation order is stable across fresh activity and breaks clock ties with exact numeric IDs', () => {
  const rows = [item('9007199254740992', { last_activity: 'later' }), item('9007199254740993'), item(2, { createdAt: '2026-12-11T11:00:00Z' })];
  assert.deepEqual(ids(groupWorkSessions(rows, 'time')[0].items), ['2', '9007199254740993', '9007199254740992']);
});

test('collapse only hides terminal rows and opens the group when a log target is hidden', () => {
  const rows = [item(1), item(2), item(3), item(4), item(5), item(6, { status: 'paused' })].reverse();
  assert.deepEqual(ids(visibleWorkSessions(rows, 3, false).items), ['6', '5', '4']);
  assert.deepEqual(ids(visibleWorkSessions(rows, 5, false).items), ['6', '5', '4', '3', '2']);
  assert.deepEqual(ids(visibleWorkSessions(rows.slice(0, 2), 5, false).items), ['6', '5']);
  assert.equal(visibleWorkSessions(rows, 3, false, '1').expanded, true);
  assert.deepEqual(ids(visibleWorkSessions(rows, 3, false, '1').items), ids(rows));
});
