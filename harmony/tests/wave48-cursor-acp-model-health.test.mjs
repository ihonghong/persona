import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';

const composerQueue = await import('../entry/src/main/ets/core/ComposerQueue.ts');
const permissions = await import('../entry/src/main/ets/core/PhoneSettingsPermissions.ts');
const tokenUsage = await import('../entry/src/main/ets/core/TokenUsage.ts');
const registry = await import('../entry/src/main/ets/core/SettingsV2Registry.ts');
const fleetHealth = await import('../entry/src/main/ets/core/LauncherFleetHealth.ts');
const switchAll = await import('../entry/src/main/ets/core/ModelSwitchAll.ts');

const harmonyRoot = resolve(import.meta.dirname, '..');
const etsRoot = resolve(harmonyRoot, 'entry/src/main/ets');
const resRoot = resolve(harmonyRoot, 'entry/src/main/resources');

test('Pillar A1 (Cursor ACP): ComposerQueue honors explicit queue_edit and queue_send_now capabilities strictly', () => {
  // Cursor ACP declaring queue_send_now: true and queue_edit: false -> Send Now enabled, edit/delete/reorder disabled
  const cursorSendOnly = composerQueue.extractComposerQueue({
    queued: ['Run build'],
    agent: 'cursor',
    source_kind: 'runtime',
    capabilities: { send: true, queue_send_now: true, queue_edit: false }
  });
  assert.equal(cursorSendOnly.steersQueue, true);
  assert.equal(cursorSendOnly.editableQueue, false);
  assert.equal(cursorSendOnly.reordersQueue, false);

  // Cursor ACP declaring both queue_send_now: true and queue_edit: true -> all queue actions enabled
  const cursorFull = composerQueue.extractComposerQueue({
    queued: ['One', 'Two'],
    agent: 'cursor',
    source_kind: 'runtime',
    capabilities: { send: true, queue_send_now: true, queue_edit: true }
  });
  assert.equal(cursorFull.steersQueue, true);
  assert.equal(cursorFull.editableQueue, true);
  assert.equal(cursorFull.reordersQueue, true);

  // Explicit false overrides legacy Claude-in-pane heuristics
  const claudeRestricted = composerQueue.extractComposerQueue({
    queued: ['Wait'],
    agent: 'claude',
    pane_id: 'pane-1',
    capabilities: { send: true, queue_send_now: false, queue_edit: false }
  });
  assert.equal(claudeRestricted.steersQueue, false);
  assert.equal(claudeRestricted.editableQueue, false);
  assert.equal(claudeRestricted.reordersQueue, false);

  // Legacy agy without explicit queue_edit cannot edit/reorder; send=false disables all
  const agyLegacy = composerQueue.extractComposerQueue({ queued: ['Msg'], agent: 'agy', capabilities: { send: true } });
  assert.equal(agyLegacy.editableQueue, false);
  assert.equal(agyLegacy.reordersQueue, false);
  const blockedSend = composerQueue.extractComposerQueue({
    queued: ['Msg'],
    agent: 'cursor',
    capabilities: { send: false, queue_send_now: true, queue_edit: true }
  });
  assert.equal(blockedSend.steersQueue, false);
  assert.equal(blockedSend.editableQueue, false);
  assert.equal(blockedSend.reordersQueue, false);
});

test('Pillar A2: Cursor permission modes, TokenUsage naming, SettingsV2 search, and DiscoveredLaunchersSection wiring', () => {
  assert.deepEqual(permissions.purposePermissionChoices('agent.new', true, 'launcher.cursor', 'cursor', []), [
    'bypassPermissions',
    'acceptEdits',
    'plan',
    'default'
  ]);
  assert.deepEqual(permissions.purposePermissionChoices('inbox.agent', true, 'launcher.cursor', 'cursor', []), [
    'bypassPermissions',
    'acceptEdits',
    'default'
  ]);
  assert.deepEqual(permissions.purposePermissionChoices('agent.new', true, 'launcher.omp', 'omp', []), []);

  assert.equal(tokenUsage.formatAgentDisplayName('cursor', 'All'), 'Cursor');
  assert.equal(tokenUsage.formatAgentDisplayName('cursor-agent', 'All'), 'Cursor');
  assert.equal(tokenUsage.formatAgentDisplayName('cursor_agent', 'All'), 'Cursor');

  const ctx = { pairedHub: true, features: [], hasScreenSharing: true, hasAlarms: true, advanced: true };
  assert.equal(registry.searchSettingsV2('cursor', ctx).entries.some((m) => m.entry.id === 'phone_agent_followup'), true);
  assert.equal(registry.searchSettingsV2('discovered tools', ctx).entries.some((m) => m.entry.id === 'launchers'), true);

  const stripSrc = readFileSync(resolve(etsRoot, 'components/ComposerTopStrip.ets'), 'utf8');
  assert.match(stripSrc, /this\.queue\.editableQueue && !this\.busy/);
  assert.match(stripSrc, /this\.queue\.reordersQueue && index > 0 && !this\.busy/);

  const ctrlSrc = readFileSync(resolve(etsRoot, 'components/ConversationControllers.ets'), 'utf8');
  assert.match(ctrlSrc, /!queueState\.editableQueue/);
  assert.match(ctrlSrc, /!queueState\.reordersQueue/);

  const discoveredSrc = readFileSync(resolve(etsRoot, 'components/SettingsV2Subpages.ets'), 'utf8');
  assert.match(discoveredSrc, /\/api\/v1\/execution\/discovered/);
});

test('Pillar B (#33661): LauncherFleetHealth detects blocked default launchers, affected purposes, and fallbacks', () => {
  const purposes = [
    { id: 'agent.new', title: 'New Agents', effective: { provider: 'launcher.claude' } },
    { id: 'assistant', title: 'Assistant', effective: { provider: 'launcher.claude' } },
    { id: 'kb', title: 'Background', effective: { provider: 'openai' } }
  ];
  const providers = [
    { id: 'launcher.claude', name: 'Claude Code', health: 'down', hidden: false },
    { id: 'launcher.codex', name: 'Codex', health: 'ok', hidden: false }
  ];

  // healthy case
  assert.equal(fleetHealth.evaluateDefaultLauncherHealth(purposes, providers, {}).state, 'all_blocked');
  assert.equal(
    fleetHealth.evaluateDefaultLauncherHealth(
      purposes,
      [{ id: 'launcher.claude', health: 'ok' }, { id: 'launcher.codex', health: 'ok' }],
      {}
    ).state,
    'healthy'
  );

  // partial_blocked via K1 array + explicit recommended_fallback
  const partial = fleetHealth.evaluateDefaultLauncherHealth(purposes, providers, {
    default_agent_launcher_healthy: false,
    blocked_launchers: [{ launcher: 'claude', blocked_machines: 1, healthy_machines: 1, error: 'Auth expired' }],
    recommended_fallback: 'launcher.codex'
  });
  assert.equal(partial.state, 'partial_blocked');
  assert.equal(partial.launcher, 'claude');
  assert.deepEqual(partial.affectedPurposes, ['New Agents', 'Assistant']);
  assert.equal(partial.recommendedFallback, 'codex');
  assert.equal(partial.blockedSummary?.error, 'Auth expired');

  // all_blocked via K1 map + automatic provider fallback
  const mapAllBlocked = fleetHealth.evaluateDefaultLauncherHealth(purposes, providers, {
    blocked_launchers: { 'launcher.claude': 'Not signed in' }
  });
  assert.equal(mapAllBlocked.state, 'all_blocked');
  assert.equal(mapAllBlocked.recommendedFallback, 'codex');

  const settingsSrc = readFileSync(resolve(etsRoot, 'components/SettingsPage.ets'), 'utf8');
  assert.match(settingsSrc, /evaluateDefaultLauncherHealth/);
  assert.match(settingsSrc, /models\.launcher_health_banner/);
});

test('Pillar C (#33671/#33740/#33872): ModelSwitchAll honors background_opt_in, skips background_kept safely, and checks legacy confirm', () => {
  // Older hub omits background_opt_in -> false, requires legacy confirm unless tiers_only
  const legacySources = switchAll.parseModelSwitchSources({
    sources: [{ provider: 'launcher.codex', name: 'Codex', group: 'launcher', health: 'ok', models: [{ id: 'gpt-5', efforts: ['medium', 'high'] }] }],
    balanced: false
  });
  assert.equal(legacySources.backgroundOptIn, false);
  assert.equal(switchAll.requiresLegacyBackgroundSwitchConfirm(legacySources, false), true);
  assert.equal(switchAll.requiresLegacyBackgroundSwitchConfirm(legacySources, true), false);
  assert.equal(
    'include_background' in switchAll.buildModelSwitchAllRequest({
      provider: 'launcher.codex',
      expectedRevision: 'rev-1',
      dryRun: true,
      backgroundOptIn: false,
      includeBackground: true
    }),
    false
  );

  // Capable hub advertises background_opt_in: true -> no legacy confirm, omits include_background unless opted in
  const capableSources = switchAll.parseModelSwitchSources({
    sources: [{ provider: 'launcher.codex', name: 'Codex', group: 'launcher', health: 'ok', models: [] }],
    balanced: true,
    background_opt_in: true
  });
  assert.equal(capableSources.backgroundOptIn, true);
  assert.equal(switchAll.requiresLegacyBackgroundSwitchConfirm(capableSources, false), false);
  const defaultBody = switchAll.buildModelSwitchAllRequest({
    provider: 'launcher.codex',
    expectedRevision: 'rev-2',
    dryRun: false,
    backgroundOptIn: true,
    includeBackground: false,
    includeOverrides: true
  });
  assert.equal('include_background' in defaultBody, false);
  assert.equal(defaultBody.include_overrides, true);

  const optedInBody = switchAll.buildModelSwitchAllRequest({
    provider: 'launcher.codex',
    expectedRevision: 'rev-2',
    dryRun: false,
    backgroundOptIn: true,
    includeBackground: true
  });
  assert.equal(optedInBody.include_background, true);

  // Result & closed SkipCode decoding + background_kept partitioning
  const parsedResult = switchAll.parseModelSwitchAllResult({
    dry_run: true,
    applied: false,
    revision: 'rev-3',
    changes: [{ kind: 'default', id: 'agent.new' }],
    skipped: [
      { kind: 'default', id: 'kb', name: 'Background processing', code: 'background_kept', reason: 'Rate limits' },
      { kind: 'override', id: 'inbox.triage', name: 'Inbox triage', code: 'background_kept', reason: 'Under kb' },
      { kind: 'conversation', id: 'c1', name: 'Pinned chat', code: 'pinned_conversation', reason: 'Pinned' },
      { kind: 'default', id: 'future', name: 'Future', code: 'some_unseen_code', reason: 'Future skip' }
    ],
    undo_receipt: 'receipt-xyz'
  });
  assert.equal(parsedResult.changesCount, 1);
  assert.equal(parsedResult.skipped[3].code, 'unknown');
  const partitioned = switchAll.partitionModelSwitchSkips(parsedResult.skipped);
  assert.equal(partitioned.keptByDefault.length, 2);
  assert.equal(partitioned.otherSkips.length, 2);
  assert.equal(switchAll.isSwitchAllUndoAvailable(parsedResult.undoReceipt, true), true);
  assert.equal(switchAll.isSwitchAllUndoAvailable('', true), false);
});

test('Wave 48 4-locale string files are complete with zero duplicate key collisions', () => {
  const expectedKeys = [
    'launcher_health_all_blocked_title',
    'launcher_health_partial_blocked_title',
    'launcher_health_affected_purposes',
    'launcher_health_recommended_fallback',
    'model_switch_include_background',
    'model_switch_include_background_hint',
    'model_switch_kept_by_default',
    'model_switch_legacy_background_confirm',
    'cursor_default_permission_mode_title',
    'cursor_default_permission_mode_hint'
  ];

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const filePath = resolve(resRoot, `${locale}/element/wave48_cursor_model_health.json`);
    assert.equal(existsSync(filePath), true, `Missing locale file: ${filePath}`);
    const parsed = JSON.parse(readFileSync(filePath, 'utf8'));
    const keys = new Map();
    for (const entry of parsed.string || []) {
      assert.equal(typeof entry.value, 'string');
      assert.notEqual(entry.value.trim(), '', `Empty translation for ${locale}:${entry.name}`);
      keys.set(entry.name, entry.value);
    }
    for (const key of expectedKeys) {
      assert.equal(keys.has(key), true, `Missing key ${key} in ${locale}`);
    }
    const elemDir = resolve(resRoot, `${locale}/element`);
    for (const fileName of readdirSync(elemDir)) {
      if (fileName === 'wave48_cursor_model_health.json' || !fileName.endsWith('.json')) continue;
      const other = JSON.parse(readFileSync(resolve(elemDir, fileName), 'utf8'));
      for (const entry of other.string || []) {
        assert.equal(keys.has(entry.name), false, `Duplicate key ${entry.name} in ${locale}/element/${fileName}`);
      }
    }
  }
});
