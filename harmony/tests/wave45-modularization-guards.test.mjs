import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

import {
  declaredCardActions,
  resolveDecisionCardActions
} from '../entry/src/main/ets/core/CardActions.ts';
import {
  demoSameManagedBlocks,
  demoSha256Hex,
  demoTranslateSegmentText,
  demoValidSpaceSlug,
  demoWatchWordsMap
} from '../entry/src/main/ets/core/DemoRichMediaFixtures.ts';

const testDir = new URL('.', import.meta.url);
const etsRoot = new URL('../entry/src/main/ets/', testDir);

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

test('CardActions recognizes ask_in_direction and target payload fields', () => {
  const declared = declaredCardActions({
    actions: [
      { key: 'ask_in_direction', target: 'dir-42' }
    ]
  });
  assert.ok(declared);
  assert.equal(declared.actions.length, 1);
  assert.equal(declared.actions[0].key, 'ask_in_direction');
  assert.equal(declared.actions[0].target, 'dir-42');

  const resolved = resolveDecisionCardActions({
    card: {
      actions: [
        { key: 'ask_in_direction', target: 'dir-42' }
      ]
    },
    inTray: true
  });
  assert.equal(resolved.askInDirection?.disabled, false);
  assert.equal(resolved.askInDirectionTarget, 'dir-42');
});

test('Wave 45 modularized Index.ets and Conversation.ets stay under line budgets and wire extracted helpers', () => {
  const indexSource = readFileSync(new URL('pages/Index.ets', etsRoot), 'utf8');
  const conversationSource = readFileSync(new URL('components/Conversation.ets', etsRoot), 'utf8');

  assert.ok(indexSource.split('\n').length < 6800, `Expected Index.ets < 6800 lines, got ${indexSource.split('\n').length}`);
  assert.ok(conversationSource.split('\n').length < 6500, `Expected Conversation.ets < 6500 lines, got ${conversationSource.split('\n').length}`);

  const routeHelpers = readFileSync(new URL('pages/IndexRouteHelpers.ets', etsRoot), 'utf8');
  const sheetHosts = readFileSync(new URL('pages/IndexSheetHosts.ets', etsRoot), 'utf8');
  const interactionHost = readFileSync(new URL('components/ConversationInteractionHost.ets', etsRoot), 'utf8');
  const controllers = readFileSync(new URL('components/ConversationControllers.ets', etsRoot), 'utf8');

  for (const name of ['runIndexApplyShareHandoff', 'indexPermissionChoiceTitle']) {
    assert.ok(routeHelpers.includes(`function ${name}`), `Missing ${name} in IndexRouteHelpers.ets`);
    assert.ok(indexSource.includes(name), `Index.ets should wire ${name}`);
  }
  assert.ok(!routeHelpers.includes('syncFoldPostureState'), 'Dead syncFoldPostureState helper should be removed');

  for (const sym of [
    'IndexPhoneMachineDirectoryHost',
    'IndexDetachedCodePane',
    'IndexActiveRecordingBanner',
    'indexSpaceSymbol',
    'indexSpaceColor',
    'indexSpaceTitle'
  ]) {
    assert.ok(sheetHosts.includes(sym), `Missing ${sym} in IndexSheetHosts.ets`);
    assert.ok(indexSource.includes(sym), `Index.ets should wire ${sym}`);
  }

  for (const sym of [
    'ConversationSuggestionChipsBar',
    'ConversationItemsLoadErrorBanner',
    'ConversationOfflineQueueHost',
    'ConversationTurnReviewHost'
  ]) {
    assert.ok(interactionHost.includes(`export struct ${sym}`), `Missing ${sym} in ConversationInteractionHost.ets`);
    assert.ok(conversationSource.includes(sym), `Conversation.ets should wire ${sym}`);
  }

  for (const sym of [
    'stripConversationDroppedSnippet',
    'conversationDropChipKey',
    'conversationDropChipSymbol'
  ]) {
    assert.ok(controllers.includes(`export function ${sym}`), `Missing ${sym} in ConversationControllers.ets`);
    assert.ok(conversationSource.includes(sym), `Conversation.ets should wire ${sym}`);
  }
});

test('Extracted ClientBootstrap and DemoRichMediaFixtures helpers preserve behavior', async () => {
  const bootstrap = await import('../entry/src/main/ets/models/ClientBootstrap.ets');
  assert.equal(bootstrap.validTodosV2QuietHours('22:00-07:00'), true);
  assert.equal(bootstrap.validTodosV2QuietHours('08:00-08:00'), false);
  const prefs = bootstrap.resolveClientTodosV2Prefs({
    todos_v2_auto_seen: 'subtasks',
    todos_v2_pending_review_sla_hours: 12,
    todos_v2_quiet_hours: '23:00-06:30'
  });
  assert.equal(prefs.todos_v2_auto_seen, 'subtasks');
  assert.equal(prefs.todos_v2_pending_review_sla_hours, 12);
  assert.equal(prefs.todos_v2_quiet_hours, '23:00-06:30');

  assert.equal(demoSha256Hex('abc'), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
  assert.equal(demoValidSpaceSlug('my-space'), true);
  assert.equal(demoValidSpaceSlug('main'), false);
  assert.equal(demoWatchWordsMap('en').active, 'Watching');
  assert.equal(demoSameManagedBlocks('<!-- persona:managed:a:begin -->x<!-- persona:managed:a:end -->', '<!-- persona:managed:a:begin -->x<!-- persona:managed:a:end -->'), true);
  assert.equal(demoTranslateSegmentText('Area', 'zh-Hans'), '领域');
});
