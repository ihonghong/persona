import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  buildDeliveryGatePayload,
  DELIVERY_GATE_MODES,
  deliveryGateLabelKey,
  findPRAuthReadFailure,
  GITHUB_CONNECTOR_AUTH_PATH,
  githubAuthStatusFromConnector,
  isPRAuthMissingCheck,
  normalizeDeliveryGate,
  parseDeliveryVerification,
  parseGitHubAuthStatus,
  resolveEffectiveGitHubAuthStatus,
  taskDeliveryVerification
} from '../entry/src/main/ets/core/DeliveryVerification.ts';
import { parseCoreTaskDetailResponse } from '../entry/src/main/ets/core/TasksKernel.ts';
import {
  ACTION_BATCH_MAX_DISPLAY_CHARS,
  ACTION_BATCH_MAX_ITEMS,
  buildActionBatchResolvePayload,
  formatActionBatchRemainingLabel,
  isActionBatchExpired,
  isActionBatchProposalInteraction,
  parseActionBatchSummary,
  parseLarkSentBatchReceipt,
  PROPOSE_EXTERNAL_ACTIONS_TOOL
} from '../entry/src/main/ets/core/ActionBatchApproval.ts';
import {
  buildCollabLarkChangePayload,
  buildCreateCollabGroupPayload,
  buildSetCollabEnabledPayload,
  canAssignCollabSeat,
  COLLAB_GROUPS_PATH,
  COLLAB_LARK_SETTING_PATH,
  COLLAB_SEATS,
  COLLAB_SETTING_PATH,
  collabDispatchFailureKey,
  collabGroupActionPath,
  collabGroupPath,
  collabLarkPendingReviewCount,
  collabMessageActionPath,
  collabRunActionPath,
  collabRunStatusLabelKey,
  collabSeatMemberInput,
  extractCollabMentions,
  isCollabTurnApprovalCard,
  mentionableCollabMembers,
  parseCollabGroupDetail,
  parseCollabGroupList,
  parseCollabLarkSetting,
  parseCollabSetting,
  safeCollabMemberLabel,
  splitCollabLateReplies
} from '../entry/src/main/ets/core/CollabGroups.ts';
import {
  parseMemoryDreamSource,
  parseMemoryFileToCard,
  parseMemoryIndexTitles
} from '../entry/src/main/ets/core/MemoryDreaming.ts';
import {
  cardDeliverableBadgeText,
  normalizeCardDeliverableLinks
} from '../entry/src/main/ets/core/CardLinks.ts';

function readRepoFile(relPath) {
  return readFileSync(new URL('../' + relPath, import.meta.url), 'utf8');
}

const stubs = new Map([
  ['wave54-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false) {
        super(code || 'request_failed');
        this.status = status;
        this.code = code;
        this.resultUnknown = resultUnknown;
        this.resultPending = resultPending;
      }
    }
    export class HubTransport {}
  `],
  ['wave54-stub:local-store', 'export class LocalStore {}'],
  ['wave54-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { return new MutationStore(); } }'],
  ['wave54-stub:arkts', 'export const util = { TextDecoder: { create: () => ({ decodeToString: () => "" }) } };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/Compatibility.ets') && specifier === '../core/ChatForwardWire') {
      return { url: new URL('../core/ChatForwardWire.ts', context.parentURL).href, shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport') return { url: 'wave54-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'wave54-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'wave54-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'wave54-stub:arkts', shortCircuit: true };
    if (specifier === '../core/DemoRichMediaFixtures') {
      return { url: new URL('../core/DemoRichMediaFixtures.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && (
      specifier === '../core/OutboundSenders' ||
      specifier === '../core/ClientLocale' ||
      specifier === '../core/SupervisionFleet'
    )) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier.endsWith('.ets') ? specifier : specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const {
  extractOwnerApprovalPhrase,
  interactionActionBatchView,
  interactionExpiresAt,
  interactionIsActionBatchExpired,
  interactionIsActionBatchProposal,
  interactionSessionAllowance
} = await import('../entry/src/main/ets/models/InteractionDecision.ets');

// ---------------------------------------------------------------------------
// Pillar A: GitHub Auth Delivery Notice (#33647, #33714)
// ---------------------------------------------------------------------------

test('Wave 54 Pillar A: delivery_verification parsing, freshest report selection & GitHub PR auth detection', () => {
  const older = parseDeliveryVerification({
    schema_version: 1,
    checked_at: '2026-12-16T08:00:00Z',
    checks: [{ kind: 'pr', status: 'verified', source: 'github', summary: 'PR merged' }]
  });
  const newer = parseDeliveryVerification({
    schema_version: 1,
    checked_at: '2026-12-16T09:30:00Z',
    checks: [
      { kind: 'pr', status: 'unverified', source: 'gitlab', reason: 'auth_missing', summary: 'GitLab token missing' },
      {
        kind: 'pr',
        status: 'unverified',
        url: 'https://github.com/nwverse/persona/pull/33647',
        reason: 'github_auth_missing',
        summary: 'Cannot inspect PR status because GitHub authentication is missing'
      }
    ]
  });
  assert.ok(older && newer);
  assert.equal(newer.checks.length, 2);

  const selected = taskDeliveryVerification({
    check: { delivery_verification: older },
    supervision: { check: { delivery_verification: newer } }
  });
  assert.equal(selected?.checked_at, '2026-12-16T09:30:00Z');

  // Excludes GitLab even if auth_missing reason matches, and checks EN/ZH summary heuristics
  assert.equal(isPRAuthMissingCheck(newer.checks[0]), false);
  assert.equal(isPRAuthMissingCheck(newer.checks[1]), true);
  assert.equal(isPRAuthMissingCheck({
    kind: 'pr',
    status: 'unverified',
    url: 'https://github.com/org/repo/pull/9',
    summary: '缺少 GitHub 认证令牌'
  }), true);
  assert.equal(isPRAuthMissingCheck({
    kind: 'pr',
    status: 'verified',
    source: 'github',
    reason: 'github_auth_missing',
    summary: 'GitHub auth missing'
  }), false);

  const taskLike = {
    phase: 'working',
    delivery_gate: 'merged',
    supervision: { check: { delivery_verification: newer } }
  };
  const failure = findPRAuthReadFailure(taskLike);
  assert.ok(failure);
  assert.deepEqual(failure.urls, ['https://github.com/nwverse/persona/pull/33647']);
  assert.equal(findPRAuthReadFailure({ ...taskLike, delivery_gate: 'off' }), null);
  assert.equal(findPRAuthReadFailure({ ...taskLike, phase: 'done' }), null);
  assert.equal(findPRAuthReadFailure({ ...taskLike, delivery_gate: '' }, 'off'), null);

  // TasksKernel integration preserves delivery_gate and freshest delivery_verification
  const parsedDetail = parseCoreTaskDetailResponse({
    task: {
      id: 't-gh-1',
      manager: 'mgr-1',
      title: 'Merge PR #99',
      phase: 'working',
      delivery_gate: 'merged',
      supervision: {
        check: {
          delivery_verification: {
            schema_version: 1,
            checked_at: '2026-12-16T09:30:00Z',
            checks: [{
              kind: 'pr',
              status: 'unverified',
              source: 'github',
              reason: 'github_auth_missing',
              url: 'https://github.com/org/repo/pull/99',
              summary: 'GitHub authentication required'
            }]
          }
        }
      }
    }
  });
  assert.equal(parsedDetail?.task.delivery_gate, 'merged');
  assert.equal(parsedDetail?.task.delivery_verification?.checks?.length, 1);
  const taskAuthFailure = findPRAuthReadFailure({
    phase: parsedDetail?.task.phase,
    delivery_gate: parsedDetail?.task.delivery_gate,
    delivery_verification: parsedDetail?.task.delivery_verification
  });
  assert.equal(taskAuthFailure?.urls[0], 'https://github.com/org/repo/pull/99');
});

test('Wave 54 Pillar A: Hub github_auth_status, connector fallback & delivery_gate modes', () => {
  assert.deepEqual(DELIVERY_GATE_MODES, ['off', 'merged', 'live']);
  assert.equal(GITHUB_CONNECTOR_AUTH_PATH, '/api/v1/connectors/github/auth');
  assert.equal(normalizeDeliveryGate('LIVE'), 'live');
  assert.equal(deliveryGateLabelKey('off'), 'delivery_gate_off');
  assert.deepEqual(buildDeliveryGatePayload('merged'), { delivery_gate: 'merged' });

  assert.deepEqual(parseGitHubAuthStatus({ state: 'ready', checked_at: '2026-12-16T10:00:00Z' }), {
    state: 'ready',
    reason: undefined,
    checked_at: '2026-12-16T10:00:00Z'
  });
  assert.equal(parseGitHubAuthStatus({ state: 'unknown_state' }), null);

  assert.deepEqual(githubAuthStatusFromConnector({
    source: 'machine',
    machine: 'mac-1',
    machines: [{ id: 'mac-1', state: 'signed_in' }]
  }), { state: 'ready' });
  assert.deepEqual(githubAuthStatusFromConnector({
    source: 'machine',
    machine: 'mac-1',
    machines: [{ id: 'mac-1', state: 'signed_in', missing: [{ scope: 'repo' }] }]
  }), { state: 'missing' });
  assert.deepEqual(githubAuthStatusFromConnector({
    source: 'machine',
    machine: 'mac-1',
    machines: [{ id: 'mac-1', state: 'no_gh' }]
  }), { state: 'missing' });
  assert.deepEqual(githubAuthStatusFromConnector({ source: 'device', scopes_known: true }), { state: 'ready' });
  assert.equal(githubAuthStatusFromConnector({ source: 'device', scopes_known: false }), null);

  // Explicit assistant github_auth_status wins over connector fallback
  const resolvedHub = resolveEffectiveGitHubAuthStatus(
    { github_auth_status: { state: 'ready' } },
    { state: 'missing' }
  );
  assert.equal(resolvedHub?.state, 'ready');
  const resolvedFallback = resolveEffectiveGitHubAuthStatus(
    { delivery_gate: 'merged' },
    { state: 'missing' }
  );
  assert.equal(resolvedFallback?.state, 'missing');
});

// ---------------------------------------------------------------------------
// Pillar B: Batch Personal Lark Message Approval (#33796)
// ---------------------------------------------------------------------------

test('Wave 54 Pillar B: exact batch personal Lark approval parsing, expiry & single-use security', () => {
  assert.equal(PROPOSE_EXTERNAL_ACTIONS_TOOL, 'propose_external_actions');
  assert.equal(ACTION_BATCH_MAX_ITEMS, 8);
  assert.equal(ACTION_BATCH_MAX_DISPLAY_CHARS, 12000);

  const summary = [
    'Review 2 personal Lark messages before 2026-12-17 04:00:00 UTC.',
    '1. Send as Alex via lark.send\nTo: "Release Team" oc_123\nIn reply to msg_1 ("Mina": "Can we ship?")\nText: "Shipping at 17:00 today."',
    '2. Send as Alex via lark.reply\nTo: "Design Review" oc_456\nText: "All screenshots verified on Phone & Foldable."'
  ].join('\n\n');

  const view = parseActionBatchSummary(summary, '2026-12-17T04:00:00Z', Date.parse('2026-12-17T03:55:00Z'));
  assert.equal(view.itemCount, 2);
  assert.equal(view.expired, false);
  assert.equal(view.remainingMs, 5 * 60 * 1000);
  assert.match(view.items[0].headerLine, /^1\. Send as Alex/);
  assert.equal(view.items[0].detailLines.length, 3);
  assert.equal(view.items[1].detailLines[1], 'Text: "All screenshots verified on Phone & Foldable."');

  assert.equal(isActionBatchExpired('2026-12-17T04:00:00Z', Date.parse('2026-12-17T04:00:00Z')), true);
  assert.deepEqual(formatActionBatchRemainingLabel(90_000), {
    key: 'action_batch_countdown',
    minutes: 1,
    seconds: 30
  });
  assert.deepEqual(buildActionBatchResolvePayload(true), { allow: true });

  const receipt = parseLarkSentBatchReceipt({
    account: 'alex@work',
    command: 'lark.reply',
    method: 'POST',
    path: '/messages',
    text: 'Shipping at 17:00 today.',
    message_ref: 'om_999',
    let_through: {
      batch_item: 1,
      kind: 'card',
      interaction_id: 'external-abc'
    }
  });
  assert.equal(receipt?.batchItem, 1);
  assert.equal(receipt?.interactionId, 'external-abc');
  assert.equal(receipt?.messageRef, 'om_999');

  // InteractionDecision model guards: blocks chat reply approval & Always allow for exact batch cards
  const batchRawObj = {
    id: 'external-abc',
    kind: 'permission',
    tool_name: 'propose_external_actions',
    owner_proposal: true,
    private: true,
    always_honored: false,
    expires_at: '2026-12-17T04:00:00Z',
    owner_approval_phrases: ['同意', 'approve'],
    summary
  };
  assert.equal(isActionBatchProposalInteraction(batchRawObj), true);
  assert.equal(extractOwnerApprovalPhrase(batchRawObj), '');

  const fakeDecision = {
    id: 'external-abc',
    kind: 'permission',
    session: 'sess-1',
    prompt: summary,
    raw: JSON.stringify(batchRawObj),
    fields: []
  };
  assert.equal(interactionIsActionBatchProposal(fakeDecision), true);
  assert.equal(interactionExpiresAt(fakeDecision), '2026-12-17T04:00:00Z');
  assert.equal(interactionSessionAllowance(fakeDecision), false);
  const decodedView = interactionActionBatchView(fakeDecision, Date.parse('2026-12-17T03:59:00Z'));
  assert.equal(decodedView?.itemCount, 2);
  assert.equal(interactionIsActionBatchExpired(fakeDecision, Date.parse('2026-12-17T04:01:00Z')), true);
});

// ---------------------------------------------------------------------------
// Pillar C: Collaboration Groups from Messages (#33909, #34099)
// ---------------------------------------------------------------------------

test('Wave 54 Pillar C: collab groups, seats, mentions, late replies, turn cards & Feishu per-request payloads', () => {
  assert.equal(COLLAB_SETTING_PATH, '/api/v1/settings/collab');
  assert.equal(COLLAB_LARK_SETTING_PATH, '/api/v1/settings/collab/lark');
  assert.equal(COLLAB_GROUPS_PATH, '/api/v1/collab/groups');
  assert.equal(COLLAB_SEATS.length, 4);

  const setting = parseCollabSetting({ enabled: true, writable: true });
  assert.deepEqual(setting, { enabled: true, writable: true });
  assert.deepEqual(buildSetCollabEnabledPayload(false), { enabled: false });

  // Never emit blanket enabled: true for Feishu liaison
  assert.deepEqual(buildCollabLarkChangePayload('enable_requests', 'grp-1'), {
    enable_requests: true,
    template_group_id: 'grp-1'
  });
  assert.deepEqual(buildCollabLarkChangePayload('approve_request', 'req-1'), { approve_request: 'req-1' });
  assert.deepEqual(buildCollabLarkChangePayload('share_summary', 'sum-1'), { share_summary: 'sum-1' });
  assert.deepEqual(buildCollabLarkChangePayload('revoke_binding', 'bind-1'), { revoke_binding: 'bind-1' });

  const lark = parseCollabLarkSetting({
    enabled: true,
    template_group_id: 'grp-1',
    topics: 1,
    requests: [{ id: 'req-1', chat_id: 'oc_1', chat_name: 'Eng', root_id: 'om_1', mode: 'topic', topic: 'Audit', members: ['architect'] }],
    bindings: [{ id: 'bind-1', chat_id: 'oc_2', root_id: 'om_2', mode: 'chat', group_id: 'grp-1', summary: { id: 'sum-1', text: 'Done' } }]
  });
  assert.equal(collabLarkPendingReviewCount(lark), 2);

  // Ensemble member cannot take chair seat, duplicate seat blocked
  assert.equal(canAssignCollabSeat('architect', 'ensemble', []), false);
  assert.equal(canAssignCollabSeat('implementer', 'ensemble', []), true);
  assert.equal(canAssignCollabSeat('reviewer', 'coding', ['reviewer']), false);

  const ensembleInput = collabSeatMemberInput('implementer', 'Implementer', {
    key: 'ensemble:ens-secret-999',
    kind: 'ensemble',
    label: 'Lark · ens-secret-999',
    machine: '',
    session: 'ens-secret-999'
  }, 1);
  assert.equal(ensembleInput.kind, 'personal_agent');
  assert.equal(ensembleInput.binding.endpoint_kind, 'ensemble_relay');
  assert.equal(ensembleInput.binding.conversation_id, 'ens-secret-999');

  const createPayload = buildCreateCollabGroupPayload('Release Group', 'Ship Wave 54', [ensembleInput]);
  assert.equal(createPayload['name'], 'Release Group');
  assert.equal(createPayload['topic'], 'Ship Wave 54');

  const detail = parseCollabGroupDetail({
    group: {
      id: 'grp-1',
      name: 'Release Group',
      visibility: 'owner',
      default_policy: { mode: 'roundtable', chair_id: 'architect' },
      active_run_id: 'run-1',
      epoch: 2,
      created_at: '2026-12-16T08:00:00Z',
      updated_at: '2026-12-16T09:00:00Z'
    },
    members: [
      {
        group_id: 'grp-1',
        participant_id: 'owner',
        display_name: 'Tony',
        kind: 'human',
        role: 'owner',
        binding: { endpoint_kind: 'human_device' },
        joined_at: '2026-12-16T08:00:00Z'
      },
      {
        group_id: 'grp-1',
        participant_id: 'architect',
        display_name: 'Architect',
        kind: 'persona_agent',
        role: 'chair',
        binding: { endpoint_kind: 'persona_conversation', conversation_id: 'conv-1' },
        joined_at: '2026-12-16T08:00:00Z'
      },
      {
        group_id: 'grp-1',
        participant_id: 'implementer',
        display_name: 'Lark · ens-secret-999',
        kind: 'personal_agent',
        role: 'member',
        binding: { endpoint_kind: 'ensemble_relay', conversation_id: 'ens-secret-999' },
        joined_at: '2026-12-16T08:00:00Z'
      }
    ],
    active_run: {
      id: 'run-1',
      group_id: 'grp-1',
      status: 'running',
      policy: { mode: 'roundtable' },
      epoch: 2,
      current_round: 1,
      causal_hops: 1,
      active_turn: { run_id: 'run-1', epoch: 2, turn_id: 'turn-1', speaker_id: 'architect', round: 1 },
      started_at: '2026-12-16T09:00:00Z',
      updated_at: '2026-12-16T09:01:00Z'
    },
    runs: [],
    messages: [
      {
        id: 'm-1', group_id: 'grp-1', epoch: 2, position: 1, revision: 1,
        sender_id: 'owner', sender_name: 'Tony', sender_kind: 'human',
        kind: 'statement', text: '@architect review @implementer and @unknown', created_at: '2026-12-16T09:00:00Z'
      },
      {
        id: 'm-2', group_id: 'grp-1', epoch: 2, position: 2, revision: 1,
        sender_id: 'architect', sender_name: 'Architect', sender_kind: 'persona_agent',
        kind: 'statement', text: 'Late reply', returned_after_takeover: true, created_at: '2026-12-16T09:02:00Z'
      }
    ]
  });
  assert.ok(detail);
  const split = splitCollabLateReplies(detail.messages);
  assert.equal(split.shown.length, 1);
  assert.equal(split.late.length, 1);

  const mentionables = mentionableCollabMembers(detail.members);
  assert.deepEqual(mentionables.map((m) => m.participant_id), ['architect', 'implementer']);
  const mentions = extractCollabMentions('@architect review @implementer @unknown', detail.members);
  assert.deepEqual(mentions.map((m) => m.user_id), ['architect', 'implementer']);

  // Redacts ensemble label containing raw conversation ID
  assert.equal(safeCollabMemberLabel(detail.members[2], 'Agent'), 'Agent');
  assert.equal(safeCollabMemberLabel(detail.members[1], 'Agent'), 'Architect');

  assert.equal(collabRunStatusLabelKey('waiting_decision'), 'collab_run_waiting_decision');
  assert.equal(collabDispatchFailureKey('dispatch_interrupted'), 'collab_dispatch_interrupted');
  assert.equal(collabGroupPath('grp/1'), '/api/v1/collab/groups/grp%2F1');
  assert.equal(collabRunActionPath('grp-1', 'run-1', 'summary'), '/api/v1/collab/groups/grp-1/runs/run-1/summary');
  assert.equal(collabGroupActionPath('grp-1', 'takeover'), '/api/v1/collab/groups/grp-1/takeover');
  assert.equal(collabMessageActionPath('grp-1', 'm-1', 'request-revision'), '/api/v1/collab/groups/grp-1/messages/m-1/request-revision');

  assert.equal(isCollabTurnApprovalCard({
    kind: 'permission',
    tool_name: 'collab_send',
    private: true,
    outward_write: true,
    decision_class: 'in_person',
    machine_id: '',
    session_id: '',
    tool_input: {
      permit: { group_id: 'grp-1', run_id: 'run-1', turn_id: 'turn-1', epoch: 2, speaker_id: 'architect' }
    }
  }, detail.active_run), true);
  assert.equal(parseCollabGroupList({ groups: [detail.group] }).length, 1);
});

// ---------------------------------------------------------------------------
// Pillar D: Pre-Acceptance Contract Audits (#26247 Memory & #22595 Deliverables)
// ---------------------------------------------------------------------------

test('Wave 54 Pillar D: Memory Dreaming & CardLinks deliverable audits remain intact', () => {
  const convSource = parseMemoryDreamSource('/persona/conv-42?machine=mac-1&manager=mgr-1&at=msg-9');
  assert.deepEqual(convSource, {
    session: 'conv-42',
    machine: 'mac-1',
    manager: 'mgr-1',
    item: 'msg-9'
  });
  assert.equal(parseMemoryDreamSource('/persona/conv-42?machine=..&manager=mgr-1'), undefined);
  assert.equal(parseMemoryDreamSource('https://evil.example/phish'), undefined);

  const indexMap = parseMemoryIndexTitles('- [Consolidated Preferences](dreaming.md) — Auto preferences');
  const card = parseMemoryFileToCard(
    {
      name: 'dreaming.md',
      content: '---\ntitle: Consolidated Preferences\ntype: user\ndescription: Auto preferences\n---\n\nPrefer concise diffs.',
      updated_at: '2026-12-16T08:00:00Z'
    },
    indexMap
  );
  assert.equal(card?.title, 'Consolidated Preferences');
  assert.equal(card?.category, 'user');

  const normalized = normalizeCardDeliverableLinks(
    [
      { label: 'Preview', url: 'https://example.com/app', kind: 'preview' },
      { label: '', url: 'https://example.com/app', kind: 'preview' }
    ],
    ['https://github.com/nwverse/persona/pull/100'],
    'todo-1'
  );
  assert.equal(normalized.length, 2);
  assert.equal(cardDeliverableBadgeText(normalized[0], (k) => k), 'deliverable_kind_preview');
});

// ---------------------------------------------------------------------------
// DemoRepository Wave 54 Endpoints & Component Governance Audit
// ---------------------------------------------------------------------------

test('Wave 54 DemoRepository handles GitHub delivery auth, settings/collab, collab/lark, and collab/groups', async () => {
  const repo = new DemoRepository();

  const docsDetail = await repo.call('/api/v1/tasks/demo-todo-docs', 'GET');
  const parsedDocs = parseCoreTaskDetailResponse(docsDetail);
  assert.equal(parsedDocs?.task.delivery_gate, 'merged');
  const prFailure = findPRAuthReadFailure({
    phase: parsedDocs?.task.phase,
    delivery_gate: parsedDocs?.task.delivery_gate,
    delivery_verification: parsedDocs?.task.delivery_verification
  });
  assert.equal(prFailure?.urls[0], 'https://github.com/example/releasedesk/pull/142');

  const ghAuth = await repo.call('/api/v1/connectors/github/auth', 'GET');
  assert.deepEqual(githubAuthStatusFromConnector(ghAuth), { state: 'missing' });

  const assistantBefore = await repo.call('/api/v1/assistant', 'GET');
  assert.equal(assistantBefore['delivery_gate'], 'merged');
  const assistantOff = await repo.call('/api/v1/assistant', 'PUT', { delivery_gate: 'off' });
  assert.equal(assistantOff['delivery_gate'], 'off');

  const collabBefore = await repo.call('/api/v1/settings/collab', 'GET');
  assert.equal(parseCollabSetting(collabBefore)?.enabled, true);

  const larkBefore = parseCollabLarkSetting(await repo.call('/api/v1/settings/collab/lark', 'GET'));
  assert.equal(larkBefore?.requests?.length, 1);
  assert.equal(larkBefore?.bindings?.length, 1);

  const afterApprove = parseCollabLarkSetting(
    await repo.call('/api/v1/settings/collab/lark', 'PUT', buildCollabLarkChangePayload('approve_request', 'req-demo-1'))
  );
  assert.equal(afterApprove?.requests?.length, 0);
  assert.equal(afterApprove?.bindings?.length, 2);

  const groupsRes = await repo.call('/api/v1/collab/groups', 'GET');
  assert.equal(parseCollabGroupList(groupsRes).length, 2);
});

test('Wave 54 ArkUI components avoid restricted buttons and include full font-scale bounds', () => {
  for (const rel of [
    'entry/src/main/ets/components/DeliveryGateAuthNotice.ets',
    'entry/src/main/ets/components/ActionBatchApprovalCard.ets',
    'entry/src/main/ets/components/CollabGroupsStatusCard.ets'
  ]) {
    const src = readRepoFile(rel);
    assert.doesNotMatch(src, /\bButton\s*\(/, `${rel} must remain governance-clean with no Button()`);
    assert.doesNotMatch(src, /\.onClick\s*\(/, `${rel} must remain governance-clean with no .onClick()`);
    const textCount = (src.match(/\bText\s*\(/g) || []).length;
    const minCount = (src.match(/\.minFontScale\s*\(/g) || []).length;
    const maxCount = (src.match(/\.maxFontScale\s*\(/g) || []).length;
    assert.equal(minCount, textCount, `${rel} every Text() must declare .minFontScale`);
    assert.equal(maxCount, textCount, `${rel} every Text() must declare .maxFontScale`);
  }
});

test('Wave 54 4-locale resources have identical keys and zero collisions with existing strings', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const loaded = locales.map((loc) =>
    JSON.parse(readRepoFile(`entry/src/main/resources/${loc}/element/wave54_collab_github_auth_batch.json`)).string
  );
  const baseKeys = loaded[0].map((e) => e.name);
  assert.equal(new Set(baseKeys).size, baseKeys.length);
  for (let i = 1; i < loaded.length; i += 1) {
    assert.deepEqual(loaded[i].map((e) => e.name), baseKeys, `${locales[i]} keys must match base`);
    for (const entry of loaded[i]) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0);
    }
  }
  const baseStringJson = JSON.parse(readRepoFile('entry/src/main/resources/base/element/string.json')).string;
  const existing = new Set(baseStringJson.map((e) => e.name));
  for (const key of baseKeys) {
    assert.equal(existing.has(key), false, `Wave 54 key ${key} must not collide with string.json`);
  }
});
