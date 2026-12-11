import assert from 'node:assert/strict';
import test from 'node:test';
import { KNOWLEDGE_SETTINGS_NAV, knowledgeSettingsActiveId } from './knowledge-settings-nav.ts';

test('navigation keeps the three existing routes in order', () => {
  assert.deepEqual(
    KNOWLEDGE_SETTINGS_NAV.map(({ id, label, href }) => [id, label, href]),
    [
      ['nodes', '知识节点', '/ctf/knowledge'],
      ['skills', 'Skills', '/system/skills'],
      ['tools', '工具', '/system/tools'],
    ],
  );
});

test('active section resolves exact paths and nested routes', () => {
  assert.equal(knowledgeSettingsActiveId('/ctf/knowledge'), 'nodes');
  assert.equal(knowledgeSettingsActiveId('/ctf/knowledge/'), 'nodes');
  assert.equal(knowledgeSettingsActiveId('/system/skills'), 'skills');
  assert.equal(knowledgeSettingsActiveId('/system/tools'), 'tools');
  assert.equal(knowledgeSettingsActiveId('/system/tools/wizard/'), 'tools');
});

test('unrelated and sibling-prefix paths stay unmatched', () => {
  assert.equal(knowledgeSettingsActiveId('/system/skills-archive'), null);
  assert.equal(knowledgeSettingsActiveId('/ctf/knowledge-graph'), null);
  assert.equal(knowledgeSettingsActiveId('/system/settings'), null);
  assert.equal(knowledgeSettingsActiveId('/'), null);
});
