import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { stopClientTimers } from './support/test-resources.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const HARMONY_ROOT = path.resolve(HERE, '..');
const REPO_ROOT = path.resolve(HARMONY_ROOT, '..');
const ETS_ROOT = path.join(HARMONY_ROOT, 'entry', 'src', 'main', 'ets');

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.endsWith('.so')) {
      return { url: 'w41b-stub:so', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w41b-stub:kit:' + specifier, shortCircuit: true };
    }
    if (
      context.parentURL?.includes('/entry/src/main/ets/') &&
      specifier.startsWith('.')
    ) {
      const stubSpecifiers = new Set([
        './MutationStore',
        '../platform/LocalStore',
        '../platform/NativeNotifications',
        '../platform/NativeLiveView',
        '../platform/CredentialVault',
        '../platform/Pairing',
        '../platform/DictationPreference',
        '../platform/NativePreview',
        '../platform/NativeFormSync',
        './NativeScreenVideo',
        '../design/Strings',
        '../platform/Haptics',
        './ToastCenter',
        './SshTunnel',
        './KnowledgeRecording',
        './DeviceLook',
        './ConversationTopicsStore',
        './ChatAttachments',
        './SessionWorkspace',
        './TranscriptModel',
        '../core/ContinuationState',
        '../platform/NativeCore',
        '../platform/NativePushKit',
        '../platform/IndexedArchiveStore',
        '../platform/LocalAiBridge',
        '../platform/ConfidentialVault',
        '../platform/WidgetSnapshot',
        './ReplyTranslationStore',
        './TokenUsageParser'
      ]);
      if (stubSpecifiers.has(specifier)) {
        return { url: 'w41b-stub:' + specifier, shortCircuit: true };
      }
      if (/\.(?:ts|ets)$/.test(specifier)) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const base = new URL(specifier, context.parentURL);
      const target = existsSync(new URL(base.href + '.ts')) ? base.href + '.ts' : base.href + '.ets';
      return { url: target, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      const target = specifier.endsWith('.ts') ? specifier : specifier + '.ts';
      return { url: new URL(target, context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w41b-stub:so') {
      return { format: 'module', shortCircuit: true, source: 'export default undefined;' };
    }
    if (url === 'w41b-stub:kit:@kit.ArkTS') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          class URLValue extends URL {
            static parseURL(raw, base) { return new URLValue(raw, base); }
            get params() { return this.searchParams; }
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
    if (url === 'w41b-stub:kit:@kit.RemoteCommunicationKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const rcp = new Proxy({}, {
            get(_t, prop) {
              const active = globalThis.__w41bRcp || {
                Request: class { constructor(target, method, headers, body) { Object.assign(this, { target, method, headers, body }); } },
                createSession: () => ({ close() {}, cancel() {}, async fetch() { return { statusCode: 200, headers: {} }; } })
              };
              return active[prop];
            }
          });
        `
      };
    }
    if (url.startsWith('w41b-stub:kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {}, warn() {}, error() {} };
          export const common = {};
          export const cert = { EncodingFormat: { FORMAT_PEM: 0 } };
          export const connection = {};
          export const socket = {};
          export const cryptoFramework = {};
          export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0, GET_BUNDLE_INFO_WITH_APPLICATION: 0 }, getBundleInfoForSelfSync: () => ({ name: 'com.nwverse.persona', versionName: '1.0.0', versionCode: 1000000 }) };
          export const preferences = { async getPreferences() { return { getSync: () => '', putSync() {}, async flush() {} }; } };
          export const wantAgent = { OperationType: { START_ABILITY: 0 }, WantAgentFlags: { UPDATE_PRESENT_FLAG: 0 }, async getWantAgent() { return {}; } };
          export const notificationManager = { async isNotificationEnabled() { return false; }, async cancelAll() {} };
          export const i18n = { getSystemLanguage: () => 'en-US', System: { getSystemLanguage: () => 'en-US', setAppPreferredLanguage() {} } };
          export const deviceInfo = { marketName: 'HarmonyPhone', osFullName: '5.0', sdkApiVersion: 26 };
        `
      };
    }
    if (url.startsWith('w41b-stub:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const NativeScreenVideo = {};
          export class MutationRecord {}
          export class MutationStore { static forgetHub() {} static shared() { return undefined; } }
          export class LocalStore {
            data = new Map();
            revision() { return 0; }
            accepts() { return true; }
            async open() {}
            async close() {}
            async put(k, v) { this.data.set(k, v); }
            async get(k) { return this.data.get(k) || ''; }
            async remove(k) { this.data.delete(k); }
            allowHub() {}
            async purgeHub() {}
          }
          export class CredentialVault { async get() { return null; } async put() {} async remove() {} }
          export class TranscriptModel { async open() {} close() {} }
          export class SessionWorkspace {}
          export class SshTunnel { initialize() {} stop() {} async bind() {} async acquire() { return undefined; } async forget() {} }
          export class Pairing { static async reachable(p) { return p; } }
          export class PairingTarget {}
          export class KnowledgeRecording { static async forgetProfile() {} }
          export const dictationPreference = { choice: 'auto', last: '', load() {}, remember() {} };
          export const deviceLook = { async forgetHub() {} };
          export class ChatAttachments { static allowHub() {} static async forgetHub() {} }
          export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexConversations(){} async indexMessages(){} async indexKnowledge(){} }
          export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
          export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
          export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
          export function clearImagePreviews() {}
          export const tr = k => k;
          export const trError = k => k;
          export const Strings = { refresh() {} };
          export const Haptics = { tap() {}, selection() {}, success() {}, error() {} };
          export const toastCenter = { error() {}, success() {}, info() {} };
          export const nativeNotifications = { async initialize() {}, async clear() {}, features() { return ['managers', 'counts_view']; }, receive() {} };
          export const nativeLiveView = { async initialize() {}, async receiveFleetEvent() {}, async syncFromModel() {}, async stopNow() {}, setForeground() {} };
          export function decodeContinuationState() { return undefined; }
          export async function clearWidgetSnapshot() {}
          export function scheduleWidgetSnapshotSync() {}
          export const conversationTopicsStore = { forgetHub() {}, invalidate() {}, reconnect() {} };
          export function parseReplyTokenUsage() { return undefined; }
          export const replyTranslationStore = { resetAll() {}, bindOwner() {} };
          export class ReplyTranslationOwner {}
        `
      };
    }
    if (url.endsWith('.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned), shortCircuit: true };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { EndpointConfig, HttpFailure, HubTransport, maxRequestBytesFor } = await import(
  '../entry/src/main/ets/platform/HubTransport.ets'
);
const { buildNewAgentHandOffRawJson, combineNewAgentHandOffNotes } = await import(
  '../entry/src/main/ets/core/TasksKernel.ts'
);

function readEts(rel) {
  return readFileSync(path.join(ETS_ROOT, rel), 'utf8');
}

function readRepo(rel) {
  return readFileSync(path.join(REPO_ROOT, rel), 'utf8');
}

test('1. ClientModel increments assistantSettingsRevision on live read_settings WS events', () => {
  const model = new ClientModel();
  try {
    const startRev = model.assistantSettingsRevision;
    model.event(JSON.stringify({ type: 'read_settings', manual: true }));
    assert.equal(model.assistantSettingsRevision, startRev + 1);

    model.event(JSON.stringify({ type: 'read_settings', manual: false }));
    assert.equal(model.assistantSettingsRevision, startRev + 2);
  } finally {
    stopClientTimers(model);
  }

  const agentSettingsSrc = readEts('components/PhoneAgentSettingsPage.ets');
  assert.match(
    agentSettingsSrc,
    /@Monitor\('model\.assistantSettingsRevision'\)[\s\S]*?loadReadSettings\(\)/
  );
});

test('2. HubTransport allows 6 MiB JSON uploads only for POST /api/v1/skills/import while preserving 4 MiB default', async () => {
  const FOUR_MIB = 4 * 1024 * 1024;
  const SIX_MIB = 6 * 1024 * 1024;

  assert.equal(maxRequestBytesFor('POST', '/api/v1/skills/import'), SIX_MIB);
  assert.equal(maxRequestBytesFor('post', '/api/v1/skills/import?manager=work'), SIX_MIB);
  assert.equal(maxRequestBytesFor('GET', '/api/v1/skills/import'), FOUR_MIB);
  assert.equal(maxRequestBytesFor('POST', '/api/v1/skills'), FOUR_MIB);
  assert.equal(maxRequestBytesFor('POST', '/api/v1/assistant'), FOUR_MIB);
  assert.equal(maxRequestBytesFor('POST', '/api/v1/sessions/m1/s1/messages', 8 * 1024 * 1024), 8 * 1024 * 1024);

  const seenBodies = [];
  globalThis.__w41bRcp = {
    Request: class {
      constructor(target, method, headers, body) {
        Object.assign(this, { target, method, headers, body });
      }
    },
    createSession: () => ({
      close() {},
      cancel() {},
      async fetch(req) {
        seenBodies.push({ target: req.target, method: req.method, len: req.body?.length || 0 });
        const buf = Buffer.from(JSON.stringify({ status: 'preview', reference: 'ref_big' }), 'utf8');
        req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
        return { statusCode: 200, headers: { 'content-type': 'application/json' } };
      }
    })
  };

  try {
    const transport = new HubTransport(
      new EndpointConfig('https://hub.example.test', 'hub-1', 'dev-token', '', 'work')
    );

    const body45MiB = JSON.stringify({ op: 'preview', archive: 'A'.repeat(4.5 * 1024 * 1024) });
    const okRes = JSON.parse(await transport.request('/api/v1/skills/import', 'POST', body45MiB));
    assert.equal(okRes.reference, 'ref_big');
    const okWithResp = await transport.requestWithResponse('/api/v1/skills/import', 'POST', body45MiB);
    assert.equal(okWithResp.status, 200);
    assert.equal(seenBodies.length, 2);

    const over6MiB = JSON.stringify({ op: 'preview', archive: 'A'.repeat(6 * 1024 * 1024 + 64) });
    await assert.rejects(
      () => transport.request('/api/v1/skills/import', 'POST', over6MiB),
      (err) => err instanceof HttpFailure && err.code === 'request_too_large'
    );

    await assert.rejects(
      () => transport.request('/api/v1/assistant', 'POST', body45MiB),
      (err) => err instanceof HttpFailure && err.code === 'request_too_large'
    );
    assert.equal(seenBodies.length, 2, 'oversized requests must fail before network dispatch');

    transport.close();
  } finally {
    delete globalThis.__w41bRcp;
  }
});

test('3. SettingsV2Subpages repository alias Flex specifies alignContent: FlexAlign.Center', () => {
  const subpagesSrc = readEts('components/SettingsV2Subpages.ets');
  assert.match(
    subpagesSrc,
    /if\s*\(item\.aliases\.length > 0\)\s*\{\s*Flex\(\{\s*wrap:\s*FlexWrap\.Wrap,\s*alignContent:\s*FlexAlign\.Center,/
  );
});

test('4. CoreTasksView assigns selectedTaskId/Manager before loadTaskDetail, skips loadList in directDetailOnly, and combines handoff notes', () => {
  assert.equal(
    combineNewAgentHandOffNotes('Existing task context', 'Focus on regression tests'),
    'Existing task context\n\nFocus on regression tests'
  );
  assert.equal(combineNewAgentHandOffNotes('  Existing task context  ', '   '), 'Existing task context');
  assert.equal(combineNewAgentHandOffNotes('', '  Only instruction  '), 'Only instruction');
  assert.equal(combineNewAgentHandOffNotes('  ', '  '), '');

  const rawJson = JSON.parse(
    buildNewAgentHandOffRawJson(
      'task-1',
      'Polish Wave 41B',
      combineNewAgentHandOffNotes('Keep context', 'Run release HAP'),
      'work'
    )
  );
  assert.deepEqual(rawJson, {
    id: 'task-1',
    title: 'Polish Wave 41B',
    notes: 'Keep context\n\nRun release HAP',
    manager: 'work'
  });

  const coreTasksSrc = readEts('components/CoreTasksView.ets');
  assert.match(
    coreTasksSrc,
    /const handOffNotes = combineNewAgentHandOffNotes\(d\.task\.notes,\s*this\.handOffInstruction\);/
  );
  assert.match(
    coreTasksSrc,
    /private openInitialTaskDetail\([\s\S]*?this\.selectedTaskId = this\.initialTaskId;\s*this\.selectedTaskManager = targetManager;\s*void this\.loadTaskDetail\(this\.initialTaskId,\s*targetManager\);/
  );
  assert.match(coreTasksSrc, /aboutToAppear\(\):\s*void\s*\{[\s\S]*?this\.openInitialTaskDetail\(true\);/);
  assert.match(coreTasksSrc, /onInitialTaskChanged\(\):\s*void\s*\{[\s\S]*?this\.openInitialTaskDetail\(true\);/);
  assert.match(coreTasksSrc, /onContextChanged\(\):\s*void\s*\{[\s\S]*?this\.openInitialTaskDetail\(false\);/);

  const deleteMatch = coreTasksSrc.match(/private async performDeleteTask\([\s\S]*?\n  \}/);
  assert.ok(deleteMatch, 'performDeleteTask should exist');
  assert.match(deleteMatch[0], /if\s*\(!this\.directDetailOnly\)\s*\{\s*await this\.loadList\(true\);\s*\}/);

  const mutMatch = coreTasksSrc.match(/private async runTaskMutation\([\s\S]*?\n  \}/);
  assert.ok(mutMatch, 'runTaskMutation should exist');
  assert.match(mutMatch[0], /if\s*\(this\.directDetailOnly\)\s*\{\s*await this\.loadTaskDetail\(taskId,\s*manager\);/);
});

test('6. VerifyDrawerSheet hides Return when !hasLiveBriefRoute() and decisionOutcome === pending', () => {
  const verifySrc = readEts('components/VerifyDrawerSheet.ets');
  const canReturnMatch = verifySrc.match(/private canReturn\(\):\s*boolean\s*\{[\s\S]*?\n  \}/);
  assert.ok(canReturnMatch, 'canReturn method should exist');
  assert.match(
    canReturnMatch[0],
    /if\s*\(!this\.hasLiveBriefRoute\(\)\s*&&\s*this\.feed\.decisionOutcome\(this\.verifyReturnKey\(\)\)\s*===\s*'pending'\)\s*return false;/
  );
});

test('7. cross-client-tracking.yaml reflects promoted Wave 40 shipped entries, Core Tasks graduation, and gap labeled-task-deliverables', () => {
  const yamlText = readRepo('spec/cross-client-tracking.yaml');
  const extractHarmonyBlock = (id) => {
    const start = yamlText.indexOf(`- id: ${id}`);
    assert.ok(start >= 0, `Missing tracking item ${id}`);
    const nextIdx = yamlText.indexOf('\n  - id: ', start + 1);
    const section = nextIdx >= 0 ? yamlText.slice(start, nextIdx) : yamlText.slice(start);
    const hIdx = section.indexOf('\n      harmony:\n');
    assert.ok(hIdx >= 0, `Missing harmony block for ${id}`);
    const exitIdx = section.indexOf('\n    exit_bar:', hIdx);
    return section.slice(hIdx, exitIdx);
  };

  for (const id of [
    'settings-v2',
    'home-terminal-space',
    'withdrawn-messages',
    'card-reply-plan-b',
    'sent-quote-bar',
    'machine-remove',
    'assistant-conversation-delete',
    'extension-hosted-connectors'
  ]) {
    const block = extractHarmonyBlock(id);
    assert.match(block, /status:\s*shipped/, `Expected ${id} harmony.status to be shipped`);
  }

  const tasksBlock = extractHarmonyBlock('tasks-kernel');
  assert.match(tasksBlock, /status:\s*shipped/);
  assert.match(tasksBlock, /tasks_contracts_v1/);
  assert.match(tasksBlock, /tasks_write_routes_v1/);
  assert.match(tasksBlock, /CoreTaskIdle/);
  assert.match(tasksBlock, /directDetailOnly/);
  assert.match(tasksBlock, /#25612/);

  const labeledBlock = extractHarmonyBlock('labeled-task-deliverables');
  assert.match(labeledBlock, /status:\s*(experiment|shipped)/);
});
