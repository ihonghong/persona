import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolve } from 'node:path';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
      if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8')
      .replace(/@ObservedV2\s*/g, '')
      .replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(cleaned), shortCircuit: true };
  }
});

const guards = await import('../entry/src/main/ets/core/AutomationGovernanceGuards.ts');
const webPublish = await import('../entry/src/main/ets/core/WebPublish.ts');
const registry = await import('../entry/src/main/ets/core/SettingsV2Registry.ts');
const { PhoneAgentSettings, FOLLOW_FIELD_HINTS, FOLLOW_FIELDS } = await import('../entry/src/main/ets/models/PhoneAgentSettings.ets');

const harmonyRoot = resolve(import.meta.dirname, '..');
const etsRoot = resolve(harmonyRoot, 'entry/src/main/ets');
const resRoot = resolve(harmonyRoot, 'entry/src/main/resources');

function makePhoneAgentHarness(callFn) {
  const state = { generation: 1, scope: 'hub-1/personal', manager: 'personal' };
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: state.manager },
    machines: [],
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (gen, scope) => gen === state.generation && scope === state.scope,
    repo: () => ({ call: callFn })
  };
  return { model, state };
}

test('Pillar A1 (#26458/#30002): AutomationGovernanceGuards omits missing fields, enforces manager ownership, and verifies echoes', () => {
  // Older hubs omit all 4 fields -> unsupported/empty without inventing defaults
  assert.equal(guards.isParkWatchAutoApproveSupported({ manager: 'personal' }), false);
  assert.equal(guards.resolveParkWatchAutoApprove({ manager: 'personal' }), false);
  assert.deepEqual(guards.resolveLandingGuardRows({ manager: 'personal' }), []);
  assert.equal(guards.isParkWatchAutoApproveSupported(undefined), false);
  assert.deepEqual(guards.resolveLandingGuardRows(null), []);

  // Governance field classification & unconfirmed keys
  for (const field of ['park_watch_auto_approve', ...guards.LANDING_GUARD_FIELDS]) {
    assert.equal(guards.isGovernanceGuardField(field), true);
  }
  assert.equal(guards.isGovernanceGuardField('agent_tasks'), false);
  assert.equal(guards.governanceGuardUnconfirmedKey('park_watch_auto_approve'), 'park_watch_unconfirmed');
  assert.equal(guards.governanceGuardUnconfirmedKey('accept_goal_landing_check'), 'accept_landing_guard_unconfirmed');

  // Owner read-only check matches Web rules
  assert.equal(guards.isAssistantProfileOwnerEditable({ manager: 'personal' }, 'personal'), true);
  assert.equal(guards.isAssistantProfileOwnerEditable({ manager: 'other' }, 'personal'), false);
  assert.equal(guards.isAssistantProfileOwnerEditable({}, 'personal'), true);
  assert.equal(guards.isAssistantProfileOwnerEditable(undefined, 'personal'), false);

  // Generic & specialized echo checks
  assert.deepEqual(guards.buildParkWatchAutoApprovePayload(true), { park_watch_auto_approve: true });
  assert.equal(guards.verifyGovernanceGuardEcho({ manager: 'personal', park_watch_auto_approve: true }, 'park_watch_auto_approve', 'personal', true), true);
  assert.equal(guards.verifyGovernanceGuardEcho({ manager: 'other', park_watch_auto_approve: true }, 'park_watch_auto_approve', 'personal', true), false);
  assert.equal(guards.verifyGovernanceGuardEcho({ manager: 'personal', park_watch_auto_approve: false }, 'park_watch_auto_approve', 'personal', true), false);

  const profile = {
    manager: 'personal',
    accept_goal_landing_check: true,
    accept_unlanded_followup_required: false,
    handoff_requires_structure: true
  };
  assert.deepEqual(guards.resolveLandingGuardRows(profile), [
    { field: 'accept_goal_landing_check', on: true },
    { field: 'accept_unlanded_followup_required', on: false },
    { field: 'handoff_requires_structure', on: true }
  ]);
  for (const field of guards.LANDING_GUARD_FIELDS) {
    assert.deepEqual(guards.buildLandingGuardPayload(field, true), { [field]: true });
    assert.equal(guards.landingGuardLabelKey(field), field);
    assert.equal(guards.landingGuardHintKey(field), `${field}_hint`);
    assert.equal(guards.verifyLandingGuardEcho({ manager: 'personal', [field]: true }, field, 'personal', true), true);
    assert.equal(guards.verifyLandingGuardEcho({ manager: 'other', [field]: true }, field, 'personal', true), false);
  }
});

test('Pillar A2: PhoneAgentSettings, PhoneAgentSettingsPage & SettingsV2Registry handle Command watches and Acceptance/handoff guards safely', async () => {
  for (const field of guards.AUTOMATION_GUARD_FIELDS) {
    assert.equal(FOLLOW_FIELDS[field], field);
    assert.equal(FOLLOW_FIELD_HINTS[field], `${field}_hint`);
  }

  let profile = {
    manager: 'personal',
    agent_tasks: true,
    park_watch_auto_approve: false,
    accept_goal_landing_check: false,
    accept_unlanded_followup_required: false,
    handoff_requires_structure: false
  };
  let mode = 'ok';
  const writes = [];
  const { model } = makePhoneAgentHarness(async (path, verb = 'GET', body = {}) => {
    assert.equal(path, '/api/v1/assistant');
    if (verb === 'GET') return { ...profile };
    writes.push(body);
    if (mode === 'unconfirmed') return { manager: 'personal', [Object.keys(body)[0]]: !Object.values(body)[0] };
    if (mode === 'wrong_manager') return { manager: 'other', ...body };
    profile = { ...profile, ...body };
    return { ...profile };
  });

  const form = new PhoneAgentSettings();
  await form.open(model, 'phone_agent_followup');

  // Unconfirmed echo rolls back optimistic change and sets localized notice
  mode = 'unconfirmed';
  assert.equal(await form.setOption('park_watch_auto_approve', true), false);
  assert.equal(form.data.park_watch_auto_approve, false);
  assert.equal(form.notice, 'park_watch_unconfirmed');

  // Mismatched manager echo also rolls back safely
  mode = 'wrong_manager';
  assert.equal(await form.setOption('accept_goal_landing_check', true), false);
  assert.equal(form.data.accept_goal_landing_check, false);
  assert.equal(form.notice, 'accept_landing_guard_unconfirmed');

  // Confirmed sparse 1-key writes succeed and update data
  mode = 'ok';
  for (const field of guards.AUTOMATION_GUARD_FIELDS) {
    assert.equal(await form.setOption(field, true), true);
    assert.equal(form.data[field], true);
  }
  assert.deepEqual(writes.slice(-4), [
    { park_watch_auto_approve: true },
    { accept_goal_landing_check: true },
    { accept_unlanded_followup_required: true },
    { handoff_requires_structure: true }
  ]);

  // Owner mismatch refuses write before transport
  const foreignHarness = makePhoneAgentHarness(async () => ({ manager: 'other', park_watch_auto_approve: false }));
  const readOnlyForm = new PhoneAgentSettings();
  await readOnlyForm.open(foreignHarness.model, 'phone_agent_followup');
  assert.equal(await readOnlyForm.setOption('park_watch_auto_approve', true), false);

  // Page & Settings v2 wiring
  const pageSrc = readFileSync(resolve(etsRoot, 'components/PhoneAgentSettingsPage.ets'), 'utf8');
  assert.match(pageSrc, /FOLLOW_FIELD_HINTS/);
  assert.match(pageSrc, /canEditFollowKey/);
  assert.match(pageSrc, /!this\.model\.demo \|\| !isGovernanceGuardField\(key\)/);
  assert.match(pageSrc, /settingsV2StateStore\.ingestAssistantRecord\(this\.model,\s*this\.form\.data\)/);

  const ctx = { pairedHub: true, features: [], hasScreenSharing: true, hasAlarms: true, advanced: true };
  for (const query of ['command watches', 'landing check', 'structured handoff', '命令监控', '验收落地']) {
    const res = registry.searchSettingsV2(query, ctx);
    assert.equal(res.entries.some((match) => match.entry.id === 'phone_agent_followup'), true, `Missing search match for ${query}`);
  }
});

test('Pillar B (#27909): published-pages-owner-device-enrollment maps 403 owner_enrollment_required & renders Retry notice across 4 locales', () => {
  assert.equal(webPublish.mapWebPublishConflict({ status: 403, code: 'owner_enrollment_required' }), 'web_publish_owner_enrollment');
  assert.notEqual(webPublish.mapWebPublishConflict({ status: 403, code: 'other_error' }), 'web_publish_owner_enrollment');
  assert.notEqual(webPublish.mapWebPublishConflict({ status: 500, code: 'owner_enrollment_required' }), 'web_publish_owner_enrollment');

  const webPageSrc = readFileSync(resolve(etsRoot, 'components/WebPublishPage.ets'), 'utf8');
  assert.match(webPageSrc, /showApprovalIfRequired/);
  assert.match(webPageSrc, /else if \(this\.approvalRequired\)/);
  assert.match(webPageSrc, /identity:\s*'web_publish\.approval'/);
  assert.match(webPageSrc, /actionLabel:\s*tr\('retry'\)/);

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const raw = JSON.parse(readFileSync(resolve(resRoot, `${locale}/element/wave40_terminal_removals.json`), 'utf8'));
    const names = new Set((raw.string || []).map((item) => item.name));
    assert.equal(names.has('web_publish_owner_enrollment_title'), true, `${locale} missing title`);
    assert.equal(names.has('web_publish_owner_enrollment'), true, `${locale} missing body`);
  }
});

test('Wave 47 4-locale string files are complete with zero duplicate key collisions', () => {
  const expectedKeys = [
    'park_watch_title',
    'park_watch_auto_approve',
    'park_watch_auto_approve_hint',
    'park_watch_unconfirmed',
    'accept_landing_guards_title',
    'accept_goal_landing_check',
    'accept_goal_landing_check_hint',
    'accept_unlanded_followup_required',
    'accept_unlanded_followup_required_hint',
    'handoff_requires_structure',
    'handoff_requires_structure_hint',
    'accept_landing_guard_unconfirmed'
  ];

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const filePath = resolve(resRoot, `${locale}/element/wave47_automation_guards.json`);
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
      if (fileName === 'wave47_automation_guards.json' || !fileName.endsWith('.json')) continue;
      const other = JSON.parse(readFileSync(resolve(elemDir, fileName), 'utf8'));
      for (const entry of other.string || []) {
        assert.equal(keys.has(entry.name), false, `Duplicate key ${entry.name} in ${locale}/element/${fileName}`);
      }
    }
  }
});
