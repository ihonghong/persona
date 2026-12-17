import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');
const TEST_ABILITY_PATH = path.join(ROOT, 'harmony/entry/src/ohosTest/ets/testability/TestAbility.ets');
const WAVE56_VISUAL_PATH = path.join(ROOT, 'harmony/entry/src/ohosTest/ets/test/Wave56VisualAcceptance.test.ets');
const LIST_TEST_PATH = path.join(ROOT, 'harmony/entry/src/ohosTest/ets/test/List.test.ets');

test('TestAbility wires Wave55MegaE2E and Wave56VisualAcceptance cleanly', () => {
  const src = fs.readFileSync(TEST_ABILITY_PATH, 'utf8');
  assert.match(src, /import wave55MegaE2ETests from '\.\.\/test\/Wave55MegaE2E\.test';/);
  assert.match(src, /import wave56VisualAcceptanceTests from '\.\.\/test\/Wave56VisualAcceptance\.test';/);
  assert.match(src, /classArg === 'Wave55MegaE2E' \|\| classArg === 'Wave55MegaE2ETest'/);
  assert.match(src, /classArg === 'Wave56VisualAcceptance' \|\| classArg === 'Wave56VisualAcceptanceTest'/);
  assert.match(src, /wave55MegaE2ETests\(\);[\s\S]*nativeTransportTests/);
  assert.match(src, /fixtureArgument\('cardDark'\) === '1'/);

  const listSrc = fs.readFileSync(LIST_TEST_PATH, 'utf8');
  assert.match(listSrc, /wave55MegaE2ETests\(\);/);
  assert.match(listSrc, /wave56VisualAcceptanceTests\(\);/);
});

test('Wave56VisualAcceptance stays ArkTS-strict and covers Waves 46-55 UI checkpoints', () => {
  const src = fs.readFileSync(WAVE56_VISUAL_PATH, 'utf8');
  assert.match(src, /describe\('Wave56VisualAcceptance'/);
  assert.equal(/\bany\b/.test(src), false, 'ArkTS strict forbids explicit any');
  assert.equal(/\bunknown\b/.test(src), false, 'ArkTS strict forbids explicit unknown');
  for (const id of [
    'assistant.chart.v17',
    'assistant.chart.v17.canvas',
    'core_tasks.detail.workflow',
    'core_tasks.detail.link.group',
    'core_tasks.detail.delivery_pr_auth_notice',
    'todo.decisions.section',
    'knowledge.open_memory',
    'assistant.memory.dreaming',
    'assistant.memory.history.current',
    'assistant.memory.history.close',
    'interaction.permission.action_batch',
    'settings_v2.home'
  ]) {
    assert.ok(src.includes(id), `Expected Wave56VisualAcceptance to check UI component id "${id}"`);
  }
});

test('knowledge.open_memory capsule uses barTouchRegion instead of square touchRegion', () => {
  const kbPath = path.join(ROOT, 'harmony/entry/src/main/ets/components/KnowledgeWorkspacePage.ets');
  const kbSrc = fs.readFileSync(kbPath, 'utf8');
  const idx = kbSrc.indexOf("id('knowledge.open_memory')");
  assert.ok(idx > 0, 'Expected knowledge.open_memory id in KnowledgeWorkspacePage.ets');
  const snippet = kbSrc.slice(Math.max(0, idx - 320), idx + 40);
  assert.ok(snippet.includes('ButtonStyles.barTouchRegion(36)'), 'knowledge.open_memory capsule must use barTouchRegion(36)');
  assert.equal(snippet.includes('ButtonStyles.touchRegion(36)'), false);
});