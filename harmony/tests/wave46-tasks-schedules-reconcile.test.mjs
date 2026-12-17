import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

registerSnapshotTaskpool();

const testDir = new URL('.', import.meta.url);
const etsRoot = new URL('../entry/src/main/ets/', testDir);
const resRoot = new URL('../entry/src/main/resources/', testDir);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') {
      return { url: 'wave46:kit:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.endsWith('.so') || specifier.startsWith('@ohos.')) {
      return { url: 'wave46:client-boundary:' + specifier, shortCircuit: true };
    }
    if (['./ClientModel', '../platform/HubTransport'].includes(specifier) && context.parentURL?.endsWith('/ManagementModel.ets')) {
      return { url: 'wave46:mgmt-native', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../platform/') && !specifier.includes('SessionSnapshotWorker')) {
      return { url: 'wave46:client-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && (specifier.includes('/design/') || specifier === './ChatAttachments' || specifier === './DeviceLook' || specifier === './ReplyTranslationStore' || specifier === './SshTunnel' || specifier === './KnowledgeRecording')) {
      return { url: 'wave46:client-boundary:' + specifier, shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts')) && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('wave46:kit:')) {
      if (url === 'wave46:kit:@kit.ArkTS') {
        globalThis.__wave46UUID = randomUUID;
        return { format: 'module', shortCircuit: true, source: 'export const util = { generateRandomUUID: () => globalThis.__wave46UUID() }; export const url = { URL }; export const taskpool = { async execute(fn, ...args) { return fn(...args); } };' };
      }
      if (url === 'wave46:kit:@kit.PerformanceAnalysisKit') {
        return { format: 'module', shortCircuit: true, source: 'export const hilog = { info() {}, warn() {}, error() {} };' };
      }
      return { format: 'module', shortCircuit: true, source: 'export default {};' };
    }
    if (url === 'wave46:mgmt-native') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export class ClientModel {} export class HttpFailure extends Error {}'
      };
    }
    if (url.startsWith('wave46:client-boundary:')) {
      globalThis.__wave46UUID = globalThis.__wave46UUID || randomUUID;
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {} };
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', resultUnknown = false, resultPending = false, userMessage = '') {
              super(code);
              this.status = status;
              this.code = code;
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
              this.userMessage = userMessage;
            }
          }
          export class HubTransport { async request(...args) { return globalThis.wave46ClientRequest(...args); } close() {} }
          export class EndpointConfig {}
          export class CredentialVault {}
          export class LocalStore {
            data = new Map();
            revision() { return 0; }
            accepts() { return true; }
            async put(k, v) { this.data.set(k, v); }
            async get(k) { return this.data.get(k) || ''; }
            async remove(k) { this.data.delete(k); }
            allowHub() {}
            async purgeHub() {}
          }
          export class HubRepository {}
          export class TranscriptModel { async open() {} close() {} }
          export class SessionWorkspace {}
          export class SshTunnel { initialize() {} stop() {} async bind() {} async acquire() {} async forget() {} }
          export class KnowledgeRecording { static async forgetProfile() {} }
          export const dictationPreference = { choice: 'auto', last: '', load() {}, remember() {} };
          export const deviceLook = { async forgetHub() {} };
          export class Pairing {}
          export class PairingTarget {}
          export class ChatAttachments { static allowHub() {} static async forgetHub() {} static suppressStoredSnapshot() {} static async commitStoredSnapshot() {} }
          export function clearImagePreviews() {}
          export const common = {};
          export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ versionCode: 1000000 }) };
          export const preferences = { async getPreferences() { return { getSync: () => '', putSync() {}, async flush() {} }; } };
          export const replyTranslationStore = { pauseAll() {}, resumeAll() {}, resetAll() {}, async loadLocalPrefs() {} };
          export class ReplyTranslationOwner {}
          export const url = { URL };
          export const util = { TextEncoder: class { encodeInto(v) { return new TextEncoder().encode(v); } }, generateRandomUUID: () => globalThis.__wave46UUID() };
          export const tr = (k) => k;
          export const Strings = { refresh() {} };
          export const i18n = { getSystemLanguage() { return 'zh-CN'; }, System: { setAppPreferredLanguage() {} } };
          export const segment = encodeURIComponent;
          export const withSourceContext = (t) => t;
          export const messageDisplay = (t) => t;
          export const nativeNotifications = { async clear() {}, features() { return ['elicitation']; } };
          export const nativeLiveView = { async initialize() {}, async receiveFleetEvent() {}, async syncFromModel() {}, async stopNow() {}, setForeground() {} };
          export function decodeContinuationState() { return undefined; }
          export async function clearWidgetSnapshot() {}
          export function scheduleWidgetSnapshotSync() {}
          export const conversationTopicsStore = { forgetHub() {}, invalidate() {}, reconnect() {} };
          export function parseReplyTokenUsage() { return undefined; }
          export class IndexedArchiveStore { allowHub() {} hubEpoch() { return 0; } isOpen() { return false; } isScopeCurrent() { return true; } async open() {} async close() {} async purgeHub() {} async clearOnDemo() {} async search() { return []; } }
          export class LocalAiBridge { allowHub() {} async initialize() {} async release() {} async purgeHub() {} async indexImage() { return false; } async searchImages() { return []; } }
          export class ConfidentialVault { probeCapability() { return { capabilitySupported: false }; } async remove() {} }
          export const nativePushKit = { diagnosticsSnapshot() { return { status: 'idle' }; } };
        `
      };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const code = readFileSync(new URL(url), 'utf8').replace(/@Concurrent\s+|@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(code), shortCircuit: true };
  }
});

const outcomes = await import('../entry/src/main/ets/core/ScheduledRunOutcomes.ts');
const notifications = await import('../entry/src/main/ets/core/AssistantNotifications.ts');
const inboxHistory = await import('../entry/src/main/ets/core/InboxHistoryTab.ts');
const overview = await import('../entry/src/main/ets/core/OverviewCore.ts');
const pendingSummary = await import('../entry/src/main/ets/core/PendingWriteSummary.ts');
const tasksKernel = await import('../entry/src/main/ets/core/TasksKernel.ts');
const { ManagementModel, ManagementRow } = await import('../entry/src/main/ets/models/ManagementModel.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { MutationStore } = await import('../entry/src/main/ets/models/MutationStore.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

test('Pillar A1: ScheduledRunOutcomes decodes all 8 phases, unknown/delivery_unknown, and tones accurately', () => {
  assert.equal(outcomes.decodeScheduledRunPhase('accepted', 'ok'), 'accepted');
  assert.equal(outcomes.decodeScheduledRunPhase('running', ''), 'running');
  assert.equal(outcomes.decodeScheduledRunPhase('unconfirmed', 'ok'), 'unconfirmed');
  assert.equal(outcomes.decodeScheduledRunPhase('succeeded', 'ok'), 'succeeded');
  assert.equal(outcomes.decodeScheduledRunPhase('failed', 'ok'), 'failed');
  assert.equal(outcomes.decodeScheduledRunPhase('skipped', ''), 'skipped');
  assert.equal(outcomes.decodeScheduledRunPhase('future_new_phase', 'ok'), 'unknown');
  assert.equal(outcomes.decodeScheduledRunPhase('succeeded', 'ok', { deliveryUnknown: true }), 'unconfirmed');
  assert.equal(outcomes.decodeScheduledRunPhase('', 'ok'), 'legacy_ran');
  assert.equal(outcomes.decodeScheduledRunPhase('', 'ok', { quiet: true }), 'succeeded');

  assert.equal(outcomes.isConfirmedScheduledSuccess('succeeded'), true);
  assert.equal(outcomes.isConfirmedScheduledSuccess('accepted'), false);
  assert.equal(outcomes.isConfirmedScheduledSuccess('legacy_ran'), false);
  assert.equal(outcomes.isConfirmedScheduledSuccess('unconfirmed'), false);
  assert.equal(outcomes.isConfirmedScheduledSuccess('unknown'), false);

  assert.equal(outcomes.isUnresolvedScheduledPhase('accepted'), true);
  assert.equal(outcomes.isUnresolvedScheduledPhase('running'), true);
  assert.equal(outcomes.isUnresolvedScheduledPhase('unconfirmed'), true);
  assert.equal(outcomes.isUnresolvedScheduledPhase('unknown'), true);
  assert.equal(outcomes.isUnresolvedScheduledPhase('succeeded'), false);
  assert.equal(outcomes.isUnresolvedScheduledPhase('failed'), false);

  assert.equal(outcomes.scheduledRunPhaseTone('succeeded'), 'positive');
  assert.equal(outcomes.scheduledRunPhaseTone('accepted'), 'progress');
  assert.equal(outcomes.scheduledRunPhaseTone('unconfirmed'), 'warning');
  assert.equal(outcomes.scheduledRunPhaseTone('failed'), 'danger');
  assert.equal(outcomes.scheduledRunPhaseTone('legacy_ran'), 'neutral');
});

test('Pillar A2: extractScheduledRunRecords prefers run_states over runs and resolves execution vs source chat', () => {
  const payload = {
    run_states: [
      {
        id: 'run-state-1',
        title: 'Morning brief',
        phase: 'unconfirmed',
        status: 'ok',
        delivery_unknown: true,
        origin_machine_id: 'mac-orig',
        origin_session_id: 'sess-orig',
        last_phase_at: '2026-12-17T08:00:00Z'
      },
      {
        id: 'run-state-2',
        title: 'Evening check',
        phase: 'succeeded',
        status: 'ok',
        machine_id: 'mac-exec',
        session_id: 'sess-exec',
        last_phase_at: '2026-12-17T09:00:00Z'
      }
    ],
    runs: [{ id: 'legacy-1', title: 'Legacy', status: 'ok' }]
  };
  const decoded = outcomes.extractScheduledRunRecords(payload);
  assert.equal(decoded.length, 2);
  assert.equal(decoded[0].id, 'run-state-1');
  assert.equal(decoded[0].phase, 'unconfirmed');
  const sourceTarget = outcomes.resolveScheduledRunChatTarget(decoded[0]);
  assert.deepEqual(sourceTarget, {
    kind: 'source',
    machineId: 'mac-orig',
    sessionId: 'sess-orig',
    labelKey: 'scheduled_run_open_source_chat'
  });
  const execTarget = outcomes.resolveScheduledRunChatTarget(decoded[1]);
  assert.deepEqual(execTarget, {
    kind: 'execution',
    machineId: 'mac-exec',
    sessionId: 'sess-exec',
    labelKey: 'scheduled_run_open_chat'
  });
  assert.equal(outcomes.resolveScheduledRunChatTarget({ sessionId: 'only-sess' }), null);

  const fallbackOnly = outcomes.extractScheduledRunRecords({ runs: [{ id: 'legacy-1', title: 'Legacy', status: 'ok' }] });
  assert.equal(fallbackOnly.length, 1);
  assert.equal(fallbackOnly[0].phase, 'legacy_ran');
});

test('Pillar A3 (#33650): resolveScheduleExecutionSummary shows source_title and never leaks Assistant defaults when execution absent', () => {
  const trMap = (k) => k === 'schedule_execution_continue_chat' ? 'Continue original chat' : k;
  const withExec = outcomes.resolveScheduleExecutionSummary({
    session_id: 'sess-1',
    execution: {
      mode: 'continue',
      source_title: 'PR triage thread',
      computer: 'Studio',
      launcher: 'Codex',
      model: 'gpt-5',
      effort: 'high'
    }
  }, trMap);
  assert.equal(withExec.continuing, true);
  assert.equal(withExec.sourceTitle, 'PR triage thread');
  assert.equal(withExec.hasConfirmedExecution, true);
  assert.equal(withExec.summaryLine, 'Continue original chat · PR triage thread · Studio · Codex · gpt-5 · high');

  const untitledExec = outcomes.resolveScheduleExecutionSummary({
    continue_session: true,
    execution: { mode: 'continue', source_title: '' }
  }, trMap);
  assert.equal(untitledExec.continuing, true);
  assert.equal(untitledExec.sourceTitle, '');
  assert.equal(untitledExec.hasConfirmedExecution, true);
  assert.equal(untitledExec.summaryLine, 'Continue original chat');

  const unmarkedContinuing = outcomes.resolveScheduleExecutionSummary({
    origin_session_id: 'sess-orig',
    default_model: 'global-assistant-default'
  }, trMap);
  assert.equal(unmarkedContinuing.continuing, true);
  assert.equal(unmarkedContinuing.hasConfirmedExecution, false);
  assert.equal(unmarkedContinuing.summaryLine, 'Continue original chat');
  assert.equal(unmarkedContinuing.summaryLine.includes('global-assistant-default'), false);
});

test('Pillar A4: Notifications, InboxHistory, Overview, and ManagementModel propagate run_states and phases safely', async () => {
  const fallbackNotifs = notifications.runsToFallbackNotifications({
    run_states: [
      { id: 'r-accepted', title: 'Draft', phase: 'accepted', origin_machine_id: 'm1', origin_session_id: 's0', last_phase_at: '2026-12-17T08:00:00Z' },
      { id: 'r-ok', title: 'Done', phase: 'succeeded', status: 'ok', machine_id: 'm1', session_id: 's2', last_phase_at: '2026-12-17T08:05:00Z' },
      { id: 'r-ok-2', title: 'Done', phase: 'succeeded', status: 'ok', machine_id: 'm1', session_id: 's3', last_phase_at: '2026-12-17T08:10:00Z' }
    ]
  });
  assert.equal(fallbackNotifs.length, 3);
  assert.equal(fallbackNotifs[0].run_phase, 'accepted');
  assert.equal(fallbackNotifs[0].origin_session_id, 's0');

  const entries = notifications.notificationsEntriesFromRecords(fallbackNotifs, '');
  const acceptedEntry = entries.find((entry) => entry.id === 'run:r-accepted');
  assert.equal(acceptedEntry?.destination?.kind, 'session');
  assert.equal(acceptedEntry?.destination?.sessionId, 's0');

  const history = notifications.buildUnifiedHistoryItems({ entries });
  assert.equal(inboxHistory.historyItemTone(history.find((i) => i.id === 'run:r-accepted')), 'neutral');
  assert.equal(inboxHistory.historyItemTone(history.find((i) => i.id === 'run:r-ok')), 'ok');
  const merged = inboxHistory.mergeRoutineRuns(history);
  assert.equal(merged.some((row) => row.kind === 'run' && row.items.length === 2), true);
  assert.equal(merged.some((row) => row.kind === 'single' && row.item.id === 'run:r-accepted'), true);

  const parsedRoutines = overview.parseOverviewRoutinesList({
    tasks: [{ id: 't1', title: 'Morning sync', enabled: true, next_run_at: '2026-12-17T09:30:00Z', last_phase: 'unconfirmed', last_phase_at: '2026-12-17T08:00:00Z' }]
  });
  assert.equal(parsedRoutines[0].lastPhase, 'unconfirmed');
  const sched = overview.buildOverviewScheduleAndCalendar([], [], parsedRoutines, Date.parse('2026-12-17T09:00:00Z'));
  assert.equal(sched.timelineItems[0].routineOutcomePhase, 'unconfirmed');

  const mgmtClient = {
    profile: { id: 'hub-1', manager: 'personal' },
    forgottenEpoch: 0,
    scope: () => 'hub-1/personal',
    connectionGeneration: () => 1,
    owns: () => true,
    features: [],
    repo: () => ({
      call: async (path) => {
        if (path === '/api/v1/assistant/tasks') return { tasks: [{ id: 't1', title: 'Task 1', prompt: 'p', repeat: 'daily' }] };
        if (path === '/api/v1/assistant/runs') {
          return {
            run_states: [
              { id: 'rs-1', title: 'Task 1', phase: 'unconfirmed', origin_machine_id: 'm-orig', origin_session_id: 's-orig' },
              { id: 'rs-missing', title: 'Task 1', phase: 'failed', session_id: 'only-sess' }
            ]
          };
        }
        return {};
      }
    })
  };
  const mgmt = new ManagementModel();
  await mgmt.load('schedules', mgmtClient);
  assert.equal(mgmt.scheduleRuns.length, 2);
  assert.equal(mgmt.scheduleRuns[0].detail, 'unconfirmed');
  const chatTarget = mgmt.scheduleRunChat(mgmtClient, mgmt.scheduleRuns[0]);
  assert.equal(chatTarget?.machine, 'm-orig');
  assert.equal(chatTarget?.session, 's-orig');
  assert.equal(mgmt.scheduleRunChatTarget(mgmtClient, mgmt.scheduleRuns[0])?.labelKey, 'scheduled_run_open_source_chat');
  assert.equal(mgmt.scheduleRunChat(mgmtClient, mgmt.scheduleRuns[1]), undefined);
});

test('Pillar B (#25822): unconfirmed unknown writes unblock cleanly on !client_ops or 404 while restore() and 5xx stay fail-closed', async () => {
  assert.equal(pendingSummary.canReleaseUnconfirmedReceipt({ id: '1', state: 'unknown', requiresReceipt: true, confirmedPending: false }), true);
  assert.equal(pendingSummary.canReleaseUnconfirmedReceipt({ id: '1', state: 'unknown', requiresReceipt: true, confirmedPending: true }), false);
  assert.equal(pendingSummary.canReleaseUnconfirmedReceipt({ id: '1', state: 'pending', requiresReceipt: true, confirmedPending: false }), false);
  assert.equal(pendingSummary.canAcknowledgeMissingReceiptFields('unknown', false), true);
  assert.equal(pendingSummary.canAcknowledgeMissingReceiptFields('unknown', true), false);
  assert.equal(pendingSummary.canAcknowledgeMissingReceiptFields('pending', false), false);

  const { HttpFailure, LocalStore } = await import('wave46:client-boundary:../platform/HubTransport');
  const model = testFixture(ClientModel, stopClientTimers)();
  model.local = new LocalStore();
  model.profile = { id: 'hub-1', manager: 'personal' };
  model.connected = true;
  model.selected = new ResourceRow('chat-1', 'Chat', 'conversation');
  const makeRepo = () => new HubRepository({ hubId: 'hub-1', managerId: 'personal' }, model.local, () => {
    model.unresolvedWrites = model.repository?.mutations?.blocked() || [];
  }, 'personal');
  model.repository = makeRepo();

  const restoreInterruptedPending = async (path) => {
    const admitted = await model.repository.mutations.begin(path, 'POST', '{}');
    MutationStore.forgetHub(model.local, 'hub-1');
    model.repository = makeRepo();
    await model.repository.mutations.load();
    model.unresolvedWrites = model.repository.mutations.blocked();
    const restored = model.repository.mutations.record(admitted.id);
    assert.ok(restored);
    assert.equal(restored.state, 'unknown');
    assert.equal(restored.requiresReceipt, true);
    assert.equal(restored.confirmedPending, false);
    // Direct acknowledge stays fail-closed while requiresReceipt is still true
    await model.repository.mutations.acknowledge(restored.id);
    assert.equal(model.repository.mutations.blocked().some((item) => item.id === restored.id), true);
    return restored;
  };

  try {
    // Case 1: Without client_ops, reconcileWrites releases unconfirmed requiresReceipt so owner can dismiss via Checked
    const rec1 = await restoreInterruptedPending('/messages/1');
    model.features = [];
    await model.reconcileWrites();
    assert.equal(rec1.requiresReceipt, false);
    assert.equal(pendingSummary.pickDismissibleUnknownWrite(model.unresolvedWrites)?.id, rec1.id);
    await model.acknowledgeWrite(rec1.id);
    assert.equal(model.repository.mutations.blocked().some((item) => item.id === rec1.id), false);

    // Case 2: Restore fail-closed on HTTP 500 with client_ops enabled
    const rec2 = await restoreInterruptedPending('/messages/2');
    model.features = ['client_ops'];
    model.repository.call = async () => { throw new HttpFailure(500, 'server_error', false); };
    await model.reconcileWrites();
    assert.equal(rec2.requiresReceipt, true);

    // Case 3: On HTTP 404 for /api/v1/ops/<id>, reconcileWrites clears requiresReceipt,
    // and subsequent acknowledgeWrite on HTTP 404 still dismisses cleanly without surfacing an error
    model.repository.call = async () => { throw new HttpFailure(404, 'not_found', false); };
    await model.reconcileWrites();
    assert.equal(rec2.requiresReceipt, false);
    model.error = '';
    await model.acknowledgeWrite(rec2.id);
    assert.equal(model.error, '');
    assert.equal(model.repository.mutations.blocked().some((item) => item.id === rec2.id), false);

    // Case 4: acknowledgeWrite directly on HTTP 404 for blocked unconfirmed unknown record releases & acknowledges cleanly
    const rec3 = await restoreInterruptedPending('/messages/3');
    model.error = '';
    model.repository.call = async () => { throw new HttpFailure(404, 'not_found', false); };
    await model.acknowledgeWrite(rec3.id);
    assert.equal(model.error, '');
    assert.equal(model.repository.mutations.blocked().some((item) => item.id === rec3.id), false);
  } finally {
    stopClientTimers(model);
  }
});

test('Pillar C (#26743/#26928) & Wave 46 static/4-locale guards: single Tasks home and complete translations', () => {
  assert.equal(tasksKernel.hasPersonalTodosModule({ features: [], roster: [] }), false);
  assert.equal(tasksKernel.resolveSplitTodoSide({ rowKind: 'todo', itemType: 'personal', isAgentTask: false }, false), 'core_tasks');
  assert.equal(tasksKernel.resolveSplitTodoSide({ rowKind: 'task' }, false), 'core_tasks');
  assert.equal(tasksKernel.resolveSplitTodoSide(null, false), 'core_tasks');

  const coreTasksView = readFileSync(new URL('components/CoreTasksView.ets', etsRoot), 'utf8');
  assert.match(coreTasksView, /core_tasks_blocked_by_section/);
  assert.match(coreTasksView, /core_tasks_blocks_section/);
  assert.match(coreTasksView, /gate\.target_title/);

  const settingsSrc = readFileSync(new URL('components/SettingsPage.ets', etsRoot), 'utf8');
  const overviewSrc = readFileSync(new URL('components/OverviewPage.ets', etsRoot), 'utf8');
  const mgmtSrc = readFileSync(new URL('models/ManagementModel.ets', etsRoot), 'utf8');
  const clientSrc = readFileSync(new URL('models/ClientModel.ets', etsRoot), 'utf8');
  assert.match(settingsSrc, /resolveScheduleExecutionSummary/);
  assert.match(settingsSrc, /scheduledRunPhaseLabelKey/);
  assert.match(overviewSrc, /scheduledRunPhaseLabelKey/);
  assert.match(mgmtSrc, /extractScheduledRunRecords/);
  assert.match(clientSrc, /canReleaseUnconfirmedWriteFields/);

  const expectedKeys = [
    'scheduled_run_phase_accepted',
    'scheduled_run_phase_running',
    'scheduled_run_phase_unconfirmed',
    'scheduled_run_phase_succeeded',
    'scheduled_run_phase_failed',
    'scheduled_run_phase_skipped',
    'scheduled_run_phase_legacy_ran',
    'scheduled_run_phase_unknown',
    'scheduled_run_open_chat',
    'scheduled_run_open_source_chat',
    'schedule_execution_continue_chat'
  ];
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const file = resolve(resRoot.pathname, loc, 'element', 'wave46_tasks_schedules.json');
    const json = JSON.parse(readFileSync(file, 'utf8'));
    const names = json.string.map((entry) => entry.name);
    assert.deepEqual(names, expectedKeys, `${loc} key list mismatch`);
    assert.ok(json.string.every((entry) => typeof entry.value === 'string' && entry.value.trim().length > 0), `${loc} has empty translation`);
  }
});
