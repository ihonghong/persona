import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const HARMONY_ROOT = path.resolve(HERE, '..');
const REPO_ROOT = path.resolve(HARMONY_ROOT, '..');
const ETS_ROOT = path.join(HARMONY_ROOT, 'entry', 'src', 'main', 'ets');

let nextFakeFetch = async () => ({ statusCode: 200, headers: {} });

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.endsWith('.so')) {
      return { url: 'w43b-stub:so', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w43b-stub:kit:' + specifier, shortCircuit: true };
    }
    if (
      context.parentURL?.includes('/entry/src/main/ets/') &&
      specifier.startsWith('.')
    ) {
      if (specifier === './NativeScreenVideo') {
        return { url: 'w43b-stub:NativeScreenVideo', shortCircuit: true };
      }
      if (/\.(?:ts|ets)$/.test(specifier)) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const base = new URL(specifier, context.parentURL);
      const target = existsSync(new URL(base.href + '.ts')) ? base.href + '.ts' : base.href + '.ets';
      return { url: target, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w43b-stub:so') {
      return { format: 'module', shortCircuit: true, source: 'export default undefined;' };
    }
    if (url === 'w43b-stub:NativeScreenVideo') {
      return { format: 'module', shortCircuit: true, source: 'export class NativeScreenVideo {}' };
    }
    if (url === 'w43b-stub:kit:@kit.ArkTS') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          class URLValue extends URL {
            static parseURL(raw, base) { return new URLValue(raw, base); }
          }
          export const url = { URL: URLValue };
          export const util = {
            TextEncoder: class {
              static create() { return new this(); }
              encodeInto(v) { return new TextEncoder().encode(v); }
            },
            TextDecoder: {
              create: () => ({
                decodeToString: (u8) => Buffer.from(u8).toString('utf8')
              })
            },
            generateRandomUUID: () => crypto.randomUUID()
          };
        `
      };
    }
    if (url === 'w43b-stub:kit:@kit.RemoteCommunicationKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const rcp = {
            Request: class Request {
              constructor(url, method, headers, content) {
                this.url = url;
                this.method = method;
                this.headers = headers;
                this.content = content;
                this.destination = undefined;
                this.configuration = undefined;
                this.cacheControl = undefined;
              }
            },
            createSession() {
              return {
                async fetch(req) {
                  return await globalThis.__w43bRcpFetch(req);
                },
                cancel() {},
                close() {}
              };
            }
          };
        `
      };
    }
    if (url.startsWith('w43b-stub:kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {}, warn() {}, error() {} };
          export const common = {};
          export const cert = {};
          export const connection = {};
          export const socket = {};
          export const cryptoFramework = {};
          export const bundleManager = {
            BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
            getBundleInfoForSelfSync: () => ({ name: 'com.nwverse.persona', versionCode: 1000000 })
          };
          export const i18n = { getSystemLanguage: () => 'en-US' };
          export const deviceInfo = { osFullName: '5.0', sdkApiVersion: 26 };
        `
      };
    }
    if ((url.endsWith('.ts') || url.endsWith('.ets')) && url.startsWith('file://') && url.includes('/entry/src/main/ets/')) {
      const src = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src, { mode: 'strip' }) };
    }
    return next(url, context);
  }
});

globalThis.__w43bRcpFetch = async (req) => await nextFakeFetch(req);

const agentComm = await import(new URL('../entry/src/main/ets/core/AgentCommunication.ts', import.meta.url).href);
const autonomyAudit = await import(new URL('../entry/src/main/ets/core/AutonomyAudit.ts', import.meta.url).href);
const heldMessage = await import(new URL('../entry/src/main/ets/core/HeldMessage.ts', import.meta.url).href);
const transportPolicy = await import(new URL('../entry/src/main/ets/core/TransportPolicy.ts', import.meta.url).href);
const { EndpointConfig, HttpFailure, HubTransport } = await import(
  new URL('../entry/src/main/ets/platform/HubTransport.ets', import.meta.url).href
);

function readEts(rel) {
  return readFileSync(path.join(ETS_ROOT, rel), 'utf8');
}

function stripComments(src) {
  return src.replace(/\/\/[^\n]*/g, '').replace(/\/\*[\s\S]*?\*\//g, '');
}

test('HubTransport preserves HTTP 202 JSON body for POST /api/v1/assistant/outbound-messages (#22499)', async () => {
  assert.equal(transportPolicy.isOutboundMessagesApprovalPost('POST', '/api/v1/assistant/outbound-messages'), true);
  assert.equal(transportPolicy.isOutboundMessagesApprovalPost('POST', '/api/v1/assistant/outbound-messages?manager=m1'), true);
  assert.equal(transportPolicy.isOutboundMessagesApprovalPost('GET', '/api/v1/assistant/outbound-messages'), false);
  assert.equal(transportPolicy.isOutboundMessagesApprovalPost('POST', '/api/v1/assistant'), false);

  const hub = new HubTransport(new EndpointConfig('https://desk.test', 'hub-1', 'tok-1'));
  nextFakeFetch = async (req) => {
    const payload = new TextEncoder().encode(JSON.stringify({ approval_id: 'ix_appr_202', status: 'pending' }));
    if (typeof req.destination === 'function') {
      req.destination(payload.buffer);
    }
    return { statusCode: 202, headers: { 'content-type': 'application/json' } };
  };

  const body = await hub.request('/api/v1/assistant/outbound-messages', 'POST', JSON.stringify({ agent_communication: true }));
  const parsed = agentComm.parseOutboundTogglePostResponse(JSON.parse(body));
  assert.deepEqual(parsed, { status: 'pending', approvalId: 'ix_appr_202' });

  // Other non-outbound-approval POST routes returning 202 still fail closed as pending HttpFailure(202).
  await assert.rejects(
    hub.request('/api/v1/assistant', 'POST', JSON.stringify({ name: 'test' })),
    (err) => err instanceof HttpFailure && err.status === 202 && err.resultPending === true
  );
});

test('AgentCommunication: default-off switch parsing, headers, polling & path encoding', () => {
  assert.equal(agentComm.AGENT_COMM_POLL_INTERVAL_MS, 1500);
  assert.equal(agentComm.AGENT_COMM_POLL_TIMEOUT_MS, 60000);

  assert.deepEqual(agentComm.parseOutboundMessagesResponse(undefined), {
    identity: 'bot',
    privacy: '',
    agentCommunication: false,
    approvalId: ''
  });
  assert.equal(agentComm.parseOutboundMessagesResponse({ agent_communication: 'true' }).agentCommunication, false);
  assert.equal(agentComm.parseOutboundMessagesResponse({ agent_communication: null }).agentCommunication, false);
  assert.deepEqual(
    agentComm.parseOutboundMessagesResponse({
      identity: 'user',
      privacy: 'rules_and_model',
      agent_communication: true,
      approval_id: 'ap_1'
    }),
    {
      identity: 'user',
      privacy: 'rules_and_model',
      agentCommunication: true,
      approvalId: 'ap_1'
    }
  );

  assert.equal(agentComm.outboundMessagesPath(), '/api/v1/assistant/outbound-messages');
  assert.equal(agentComm.outboundMessagesPath(' ap/1 '), '/api/v1/assistant/outbound-messages?approval=ap%2F1');
  assert.equal(agentComm.agentCommunicationGrantsPath(), '/api/v1/assistant/standing-authorizations');
  assert.equal(
    agentComm.revokeAgentCommunicationGrantPath('sa/123'),
    '/api/v1/assistant/standing-authorizations/sa%2F123'
  );
  assert.equal(agentComm.agentCommunicationHeaders('   '), undefined);
  assert.deepEqual(agentComm.agentCommunicationHeaders(' mgr_1 '), { 'X-Persona-Manager': 'mgr_1' });

  assert.deepEqual(agentComm.buildToggleAgentCommunicationPayload(true), { agent_communication: true });
  assert.deepEqual(agentComm.buildToggleAgentCommunicationPayload(false), { agent_communication: false });

  assert.deepEqual(agentComm.parseOutboundTogglePostResponse({ status: 'pending', approval_id: 'ap_9' }), {
    status: 'pending',
    approvalId: 'ap_9'
  });
  assert.deepEqual(agentComm.parseOutboundTogglePostResponse({ status: 'unchanged' }), {
    status: 'unchanged',
    approvalId: ''
  });
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'approved' }), 'approved');
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'declined' }), 'declined');
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'failed' }), 'failed');
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'pending' }), 'pending');
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'other' }), 'unknown');
});

test('AgentCommunication: scoped delegation extraction, filtering, TimeRule deadlines & error classification', () => {
  const nowMs = Date.parse('2026-12-08T10:00:00Z');
  const raw = {
    revision: 7,
    authorizations: [
      {
        id: 'sa_normal_tool',
        actions: ['merge'],
        source: 'chat',
        granted_at: '2026-12-08T08:00:00Z',
        reversible: true
      },
      {
        id: 'sa_comm_1',
        granted_at: '2026-12-08T09:00:00Z',
        reversible: true,
        actions: ['send'],
        source: 'owner_card',
        messages: {
          channel: 'lark',
          target: 'oc_1',
          scenario: 'Deploy updates',
          identity: 'user',
          delegation: {
            machine_id: 'm1',
            session_id: 's1',
            todo_id: 'td_1',
            recipients: ['Alice', 'Alice', 'Release Room'],
            topic: 'Share rollout progress',
            expires_at: '2026-12-08T12:30:00Z',
            allow_groups: true,
            allow_everyone: false
          }
        }
      },
      {
        id: 'sa_comm_expired',
        granted_at: '2026-12-07T09:00:00Z',
        reversible: true,
        messages: {
          identity: 'bot',
          delegation: {
            machine_id: 'm2',
            session_id: 's2',
            todo_id: '',
            recipients: ['Bob'],
            topic: 'Expired update',
            expires_at: '2026-12-08T09:00:00Z',
            allow_groups: false,
            allow_everyone: true
          }
        }
      }
    ]
  };

  const extracted = agentComm.extractAgentCommunicationGrants(raw);
  assert.equal(extracted.revision, 7);
  assert.equal(extracted.grants.length, 2);
  assert.equal(extracted.grants[0].id, 'sa_comm_1');
  assert.deepEqual(extracted.grants[0].delegation.recipients, ['Alice', 'Release Room']);
  assert.equal(extracted.grants[0].identity, 'user');
  assert.equal(extracted.grants[0].delegation.allowGroups, true);
  assert.equal(extracted.grants[0].delegation.allowEveryone, false);

  const activeDeadline = agentComm.formatGrantDeadlineDisplay('2026-12-08T12:30:00Z', nowMs, 'en', 'UTC');
  assert.equal(activeDeadline.status, 'active');
  assert.ok(activeDeadline.exactTime.length > 0);
  assert.ok(activeDeadline.aheadText.length > 0);

  const expiredDeadline = agentComm.formatGrantDeadlineDisplay('2026-12-08T09:00:00Z', nowMs, 'en', 'UTC');
  assert.equal(expiredDeadline.status, 'expired');
  assert.equal(expiredDeadline.aheadText, '');

  const missingDeadline = agentComm.formatGrantDeadlineDisplay('', nowMs, 'en', 'UTC');
  assert.equal(missingDeadline.status, 'none');

  assert.equal(
    agentComm.filterAgentCommunicationGrants(extracted.grants, { todoId: 'td_1', nowMs }).length,
    1
  );
  assert.equal(
    agentComm.filterAgentCommunicationGrants(extracted.grants, { machineId: 'm2', sessionId: 's2', nowMs }).length,
    1
  );
  assert.equal(
    agentComm.filterAgentCommunicationGrants(extracted.grants, { includeExpired: false, nowMs }).length,
    1
  );

  const afterRemove = agentComm.removeRevokedAgentCommunicationGrant(extracted.grants, 'sa_comm_1');
  assert.deepEqual(
    afterRemove.map((g) => g.id),
    ['sa_comm_expired']
  );

  assert.equal(agentComm.classifyOutboundError(403, 'forbidden', ''), 'forbidden');
  assert.equal(agentComm.classifyOutboundError(409, 'conflict', ''), 'conflict');
  assert.equal(agentComm.classifyOutboundError(400, 'bad_input', JSON.stringify({ error: 'invalid' })), 'bad_request');
  assert.equal(agentComm.classifyOutboundError(503, '', ''), 'unavailable');
  assert.equal(agentComm.classifyRevokeAgentCommunicationError(404, '', JSON.stringify({ error: 'not found' })), 'already_removed');
});

test('AutonomyAudit: query builders, all 17 action kinds, TimeRule formatting, rawBody doc.go errors & autopull helpers', () => {
  assert.equal(autonomyAudit.AUTONOMOUS_ACTION_KINDS.length, 17);
  for (const kind of autonomyAudit.AUTONOMOUS_ACTION_KINDS) {
    assert.notEqual(autonomyAudit.actionKindLabelKey(kind), 'autonomy_kind_other');
  }
  assert.equal(autonomyAudit.actionKindLabelKey('unknown_future_kind'), 'autonomy_kind_other');

  assert.equal(autonomyAudit.callerRoleLabelKey('main'), 'autonomy_role_main');
  assert.equal(autonomyAudit.callerRoleLabelKey('direction_leader'), 'autonomy_role_direction_leader');
  assert.equal(autonomyAudit.callerRoleLabelKey('background_supervisor'), 'autonomy_role_background_supervisor');
  assert.equal(autonomyAudit.callerRoleLabelKey('supervised_task'), 'autonomy_role_supervised_task');
  assert.equal(autonomyAudit.callerRoleLabelKey('mystery'), 'autonomy_role_unknown');

  assert.equal(autonomyAudit.rollbackStateLabelKey('available'), 'autonomy_state_available');
  assert.equal(autonomyAudit.rollbackStateLabelKey('rolled_back'), 'autonomy_state_rolled_back');
  assert.equal(autonomyAudit.rollbackStateLabelKey('unsupported'), 'autonomy_state_unsupported');

  assert.equal(autonomyAudit.autonomyAuditListPath(), '/api/v1/assistant/autonomy/audit');
  assert.equal(
    autonomyAudit.autonomyAuditListPath({ limit: 25, actionKind: 'persona_settings', callerRole: 'main', reversible: 'true' }),
    '/api/v1/assistant/autonomy/audit?limit=25&action_kind=persona_settings&caller_role=main&reversible=true'
  );
  assert.equal(
    autonomyAudit.autonomyAuditRollbackPath('aud/1'),
    '/api/v1/assistant/autonomy/audit/aud%2F1/rollback'
  );
  assert.deepEqual(autonomyAudit.autonomyAuditHeaders('m_lead'), { 'X-Persona-Manager': 'm_lead' });

  const parsed = autonomyAudit.parseAutonomyAuditListResponse({
    total: 2,
    entries: [
      {
        id: 'aud_1',
        recorded_at: '2026-12-08T09:15:00Z',
        tier: 'autonomous',
        caller_role: 'direction_leader',
        action_kind: 'persona_settings',
        tool_name: 'assistant_settings',
        target: 'assistant.autopull_idle_directions',
        summary: 'Enabled autopull for idle directions',
        before_summary: 'false',
        after_summary: 'true',
        reversible: true,
        rollback_state: 'available'
      },
      {
        id: 'aud_2',
        recorded_at: '2026-12-08T08:00:00Z',
        tier: 'autonomous',
        caller_role: 'background_supervisor',
        action_kind: 'outbound_mail',
        summary: 'Sent status mail',
        reversible: false,
        rollback_state: 'unsupported'
      }
    ]
  });

  assert.equal(parsed.total, 2);
  assert.equal(parsed.entries.length, 2);
  assert.equal(parsed.entries[0].rollbackState, 'available');
  assert.equal(parsed.entries[1].rollbackState, 'unsupported');

  const nowMs = Date.parse('2026-12-08T10:00:00Z');
  const times = autonomyAudit.formatAutonomyAuditTimestamps(parsed.entries[0], nowMs, 'en', 'UTC');
  assert.ok(times.recordedShort.length > 0);
  assert.ok(times.recordedExact.length > 0);

  const rolledBack = autonomyAudit.parseAutonomyRollbackResponse({
    summary: 'Restored autopull_idle_directions to false',
    entry: {
      id: 'aud_1',
      recorded_at: '2026-12-08T09:15:00Z',
      caller_role: 'direction_leader',
      action_kind: 'persona_settings',
      reversible: true,
      rollback_state: 'rolled_back',
      rolled_back_at: '2026-12-08T10:00:00Z'
    }
  });
  const replaced = autonomyAudit.replaceRolledBackEntry(parsed.entries, rolledBack.entry);
  assert.equal(replaced[0].rollbackState, 'rolled_back');
  assert.equal(replaced[1].rollbackState, 'unsupported');

  // Exact doc.go error strings parsed cleanly from rawBody
  assert.equal(
    autonomyAudit.autonomyAuditErrorKey(
      autonomyAudit.classifyAutonomyAuditError(409, 'conflict', JSON.stringify({ error: 'autonomous audit entry was already rolled back' }))
    ),
    'autonomy_error_already_rolled_back'
  );
  assert.equal(
    autonomyAudit.autonomyAuditErrorKey(
      autonomyAudit.classifyAutonomyAuditError(400, 'bad_request', JSON.stringify({ error: 'autonomous audit entry is not reversible' }))
    ),
    'autonomy_error_not_reversible'
  );
  assert.equal(
    autonomyAudit.autonomyAuditErrorKey(
      autonomyAudit.classifyAutonomyAuditError(400, 'bad_request', 'rollback cannot escalate assistant.orchestration_policy to autonomous')
    ),
    'autonomy_error_escalation'
  );
  assert.equal(
    autonomyAudit.autonomyAuditErrorKey(
      autonomyAudit.classifyAutonomyAuditError(409, 'conflict', JSON.stringify({ error: 'autonomous rollback conflict: target changed' }))
    ),
    'autonomy_error_conflict'
  );
  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(403, 'forbidden', '')), 'autonomy_error_forbidden');
  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(404, 'not_found', '')), 'autonomy_error_not_found');
  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(503, 'internal', '')), 'autonomy_error_unavailable');

  assert.equal(autonomyAudit.isAutopullIdleDirectionsSupported({ autopull_idle_directions: false }), true);
  assert.equal(autonomyAudit.isAutopullIdleDirectionsSupported({ orchestration_policy: 'autonomous' }), false);
  assert.equal(autonomyAudit.resolveAutopullIdleDirections({ autopull_idle_directions: true }), true);
  assert.equal(autonomyAudit.resolveAutopullIdleDirections({}, false), false);
  assert.deepEqual(autonomyAudit.buildAutopullIdleDirectionsPayload(true), { autopull_idle_directions: true });
});

test('HeldMessage: parsing, mismatch_unknown without {from}, empty unknown cause, 6-line fold & option resolution', () => {
  const rawEnvelope = JSON.stringify({
    interaction: {
      dialog: {
        detail: 'Fallback text',
        held: {
          cause: 'mismatch',
          deliver: '1',
          deny: '2',
          from: 'Worker Alpha',
          from_runtime: 'Codex',
          from_session: 'sess_123',
          text: 'Line 1\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6\nLine 7'
        }
      }
    }
  });

  const held = heldMessage.parseHeldMessage(rawEnvelope, 'Prompt fallback');
  assert.ok(held);
  assert.equal(held.cause, 'mismatch');
  assert.equal(held.pressable, true);
  assert.equal(heldMessage.heldDisplaySender(held), 'Worker Alpha · Codex');
  assert.deepEqual(heldMessage.heldWhy('mismatch', 'Worker Alpha'), {
    key: 'held_why_mismatch',
    from: 'Worker Alpha'
  });
  assert.deepEqual(heldMessage.heldWhy('mismatch', ''), {
    key: 'held_why_mismatch_unknown',
    from: ''
  });
  assert.deepEqual(heldMessage.heldWhy('no_mode', ''), { key: 'held_why_no_mode', from: '' });
  assert.deepEqual(heldMessage.heldWhy('setting', ''), { key: 'held_why_setting', from: '' });
  assert.deepEqual(heldMessage.heldWhy('unexpected', 'Worker Alpha'), { key: '', from: '' });
  assert.deepEqual(heldMessage.heldWhy('', ''), { key: '', from: '' });

  const preview = heldMessage.heldMessagePreview(heldMessage.heldBodyText(held), 6);
  assert.equal(preview.truncated, true);
  assert.equal(preview.text.split('\n').length, 6);

  assert.equal(heldMessage.heldResolutionOption(held, 'deliver'), '1');
  assert.equal(heldMessage.heldResolutionOption(held, 'deny'), '2');
  assert.equal(heldMessage.heldResolutionSummaryKey(held, '1'), 'held_delivered');
  assert.equal(heldMessage.heldResolutionSummaryKey(held, '2'), 'held_not_delivered');
  assert.equal(heldMessage.heldResolutionSummaryKey(held, '3'), '');

  const noKeys = heldMessage.parseHeldMessage({
    dialog: {
      detail: 'Only screen snippet',
      held: { cause: 'setting', deliver: '', deny: '' }
    }
  });
  assert.ok(noKeys);
  assert.equal(noKeys.pressable, false);
  assert.equal(heldMessage.heldBodyText(noKeys), 'Only screen snippet');
  assert.equal(heldMessage.heldResolutionOption(noKeys, 'deliver'), '');

  assert.equal(heldMessage.parseHeldMessage({ dialog: { options: [] } }), undefined);
});

test('Wave 43B 4-locale JSON files share identical keys and have zero collisions', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = {};
  for (const loc of locales) {
    const dir = path.join(HARMONY_ROOT, 'entry/src/main/resources', loc, 'element');
    const waveFile = path.join(dir, 'wave43b_autonomy_comms_held.json');
    assert.equal(existsSync(waveFile), true, `Missing ${loc} wave43b resource JSON`);
    const waveData = JSON.parse(readFileSync(waveFile, 'utf8'));
    const names = waveData.string.map((entry) => entry.name);
    assert.equal(names.length, new Set(names).size, `Duplicate keys inside ${loc} wave43b JSON`);
    for (const entry of waveData.string) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0, `${loc}:${entry.name} non-empty`);
    }
    keySets[loc] = new Set(names);
    assert.equal(keySets[loc].has('held_why_mismatch_unknown'), true, `${loc} must include held_why_mismatch_unknown`);

    const existing = new Set();
    for (const fname of readdirSync(dir)) {
      if (!fname.endsWith('.json') || fname === 'wave43b_autonomy_comms_held.json') continue;
      const other = JSON.parse(readFileSync(path.join(dir, fname), 'utf8'));
      for (const item of other.string || []) {
        existing.add(item.name);
      }
    }
    const collisions = names.filter((name) => existing.has(name));
    assert.deepEqual(collisions, [], `Collisions in ${loc}: ${collisions.join(', ')}`);
  }

  for (const loc of locales.slice(1)) {
    assert.deepEqual([...keySets[loc]].sort(), [...keySets.base].sort(), `${loc} keys differ from base`);
  }
});

test('Wave 43B UI components obey Colors/Tokens, a11y, FlexWrap, zero dead exports & cross-client rules', () => {
  const ownedCode = [
    'core/AgentCommunication.ts',
    'core/AutonomyAudit.ts',
    'core/HeldMessage.ts',
    'components/AgentCommunicationScopesCard.ets',
    'components/AutonomyAuditSheet.ets',
    'components/HeldMessageCard.ets',
    'components/PhoneAgentSettingsPage.ets',
    'components/SettingsV2View.ets',
    'components/SettingsV2Subpages.ets',
    'components/InteractionDecisionForm.ets',
    'components/AgentPendingCards.ets',
    'components/CardDetailsSheet.ets'
  ];

  for (const rel of ownedCode) {
    const clean = stripComments(readEts(rel));
    assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(clean), false, `${rel} must contain no raw #hex colors`);
  }

  const subpagesSrc = readEts('components/SettingsV2Subpages.ets');
  assert.equal(subpagesSrc.includes('JSON.stringify'), false);
  assert.match(subpagesSrc, /export struct OutboundSafetySettingsSection/);
  assert.match(subpagesSrc, /export struct AutonomyAutomationSettingsSection/);
  assert.doesNotMatch(subpagesSrc, /typeof res\['orchestration_policy'\] === 'string'/);
  assert.match(subpagesSrc, /\.enabled\(this\.canEditAutopull\(\)\)/);

  // Every Flex in new components must wrap & alignContent Center, ForEach keys free of JSON.stringify,
  // and every Button in new components must declare accessibilityText.
  for (const rel of [
    'components/AgentCommunicationScopesCard.ets',
    'components/AutonomyAuditSheet.ets',
    'components/HeldMessageCard.ets'
  ]) {
    const src = readEts(rel);
    const flexBlocks = src.match(/Flex\(\{[\s\S]*?\}\)/g) || [];
    for (const block of flexBlocks) {
      assert.match(block, /wrap:\s*FlexWrap\.Wrap/, `${rel} Flex missing FlexWrap.Wrap`);
      assert.match(block, /alignContent:\s*FlexAlign\.Center/, `${rel} Flex missing alignContent: FlexAlign.Center`);
    }
    const forEachBlocks = src.match(/ForEach\([\s\S]*?\n\s*\)/g) || [];
    for (const block of forEachBlocks) {
      assert.equal(block.includes('JSON.stringify'), false, `${rel} ForEach must not use JSON.stringify in keys`);
    }
    const btnMatches = [...src.matchAll(/\bButton\(/g)];
    assert.ok(btnMatches.length > 0, `${rel} expected Buttons`);
    for (let i = 0; i < btnMatches.length; i++) {
      const start = btnMatches[i].index;
      const end = i + 1 < btnMatches.length ? btnMatches[i + 1].index : src.length;
      const slice = src.slice(start, Math.min(end, start + 900));
      assert.match(slice, /\.accessibilityText\(/, `${rel} Button at offset ${start} missing .accessibilityText()`);
    }
  }

  // Zero dead exports in new pure TS modules: every exported constant/function must be referenced in .ets files.
  const allEtsContents = [
    'components/AgentCommunicationScopesCard.ets',
    'components/AutonomyAuditSheet.ets',
    'components/HeldMessageCard.ets',
    'components/PhoneAgentSettingsPage.ets',
    'components/SettingsV2Subpages.ets',
    'components/InteractionDecisionForm.ets',
    'components/AgentPendingCards.ets'
  ].map((rel) => readEts(rel)).join('\n');

  for (const modRel of ['core/AgentCommunication.ts', 'core/AutonomyAudit.ts', 'core/HeldMessage.ts']) {
    const modSrc = readEts(modRel);
    const valExports = [...modSrc.matchAll(/^export (?:const|function) ([A-Za-z0-9_]+)/gm)].map((m) => m[1]);
    for (const name of valExports) {
      assert.equal(
        new RegExp(`\\b${name}\\b`).test(allEtsContents),
        true,
        `Dead export ${name} in ${modRel} not referenced in .ets components`
      );
    }
  }

  const auditSrc = readEts('components/AutonomyAuditSheet.ets');
  assert.equal(/\bprivate total\b/.test(auditSrc), false, 'AutonomyAuditSheet must not keep unused @Local total');

  const heldCardSrc = readEts('components/HeldMessageCard.ets');
  assert.match(heldCardSrc, /if\s*\(this\.held\.from\b/);
  assert.equal(heldCardSrc.includes('fromSession'), false, 'HeldMessageCard must not expose internal fromSession');

  const v2ViewSrc = readEts('components/SettingsV2View.ets');
  assert.match(v2ViewSrc, /this\.category === 'safety'[\s\S]*OutboundSafetySettingsSection/);
  assert.match(v2ViewSrc, /this\.category === 'automation'[\s\S]*AutonomyAutomationSettingsSection/);

  const agentSettingsSrc = readEts('components/PhoneAgentSettingsPage.ets');
  assert.match(agentSettingsSrc, /saveAutopullIdleDirections/);
  assert.match(agentSettingsSrc, /AutonomyAuditSheet/);
  assert.match(agentSettingsSrc, /AgentCommunicationScopesCard/);
  assert.doesNotMatch(agentSettingsSrc, /isAutopullIdleDirectionsSupported\(this\.form\.data\)\s*\|\|\s*isKnownOrchestrationPolicy/);
  assert.match(agentSettingsSrc, /id\('settings\.agent\.autonomy\.audit'\)/);

  const formSrc = readEts('components/InteractionDecisionForm.ets');
  assert.match(formSrc, /HeldMessageCard\(/);
  assert.match(formSrc, /heldResolutionOption/);
  assert.match(formSrc, /heldResolutionSummaryKey/);
  assert.match(formSrc, /hideOriginal:\s*this\.detailsHideOriginal/);
  assert.match(formSrc, /aboutToDisappear[\s\S]*this\.clearSecrets\(\)/);

  const pendingSrc = readEts('components/AgentPendingCards.ets');
  assert.match(pendingSrc, /parseHeldMessage/);

  const detailsSrc = readEts('components/CardDetailsSheet.ets');
  assert.match(detailsSrc, /senderText:\s*string\s*=\s*''/);
  assert.match(detailsSrc, /hideOriginal:\s*boolean\s*=\s*false/);

  const trackingYaml = readFileSync(path.join(REPO_ROOT, 'spec/cross-client-tracking.yaml'), 'utf8');
  assert.match(trackingYaml, /id:\s*agent-communication-grants[\s\S]*harmony:\s*\n\s*status:\s*(experiment|shipped)/);
});
