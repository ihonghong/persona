import assert from 'node:assert/strict';
import test from 'node:test';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, readdirSync, existsSync } from 'node:fs';
import { testFixture } from './support/test-resources.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'mock:arkts', shortCircuit: true };
    if ((context.parentURL?.endsWith('/models/ExtensionUI.ets') || context.parentURL?.endsWith('/models/InboxSources.ets'))) {
      if (specifier === './ClientModel') return { url: 'mock:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'mock:repository', shortCircuit: true };
      if (specifier === '../design/Strings') return { url: 'mock:strings', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      const base = new URL(specifier, context.parentURL); return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'mock:arkts') return { format: 'module', source: "export const url = { URL: { parseURL: value => new URL(value) } }; export const util = { TextEncoder: { create: () => ({ encodeInto: value => new TextEncoder().encode(value) }) }, generateRandomUUID: () => 'id-' + Math.random().toString(16).slice(2) };", shortCircuit: true };
    if (url === 'mock:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'mock:repository') return { format: 'module', source: 'export function segment(value) { return encodeURIComponent(value); }', shortCircuit: true };
    if (url === 'mock:strings') return { format: 'module', source: 'export function tr(value) { return value; }', shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const tree = await import('../entry/src/main/ets/core/ExtensionViewTree.ts');
const { parseConversationIntent } = await import('../entry/src/main/ets/core/ExtensionConversation.ts');
const { resolveViewVisibility } = await import('../entry/src/main/ets/core/ViewExpr.ts');
const { ExtensionUIModel } = await import('../entry/src/main/ets/models/ExtensionUI.ets');
const createExtensionUI = testFixture(ExtensionUIModel, model => model.dispose());

function workspaceFixture(name) {
  return JSON.parse(readFileSync(new URL(`../../schema/extension/examples/${name}.json`, import.meta.url), 'utf8'));
}

const discussion = workspaceFixture('ActionResult.conversation').conversation;
const conversationFeature = 'extension_ui_conversation_v1';
const discussView = viewWith({ type: 'button', key: 'discuss', title: 'Discuss', action: { id: 'discuss' } });

function conversationHost(presentation = 'page') {
  const opened = [], closed = [];
  return { presentation, opened, closed, available: () => true,
    open(visit) { opened.push(visit); return true; }, close(visit) { closed.push(visit); } };
}

function bindDiscussion(model, client, host, options = {}) {
  model.bind(client, options.extension ?? 'example', options.ui ?? 'home', options.context, options.view,
    options.compact, options.onLink, true, options.state, false, false, host);
}

function viewWith(item) {
  return { sections: [{ key: 'section', items: [item] }] };
}

function streamSnapshot(view, version = 1, epoch = 'epoch-1') {
  return { protocol: 1, session: 'session-1', epoch, version, root_key: 'root', view };
}

function fixtureClient(options = {}) {
  const manager = options.manager || 'manager-1';
  const state = { handlers: [], sent: [], calls: [], connected: true, generation: 1, request: options.request || (async () => JSON.stringify({ view: { sections: [] } })) };
  const repository = {
    transport: {
      send(raw) { state.sent.push(JSON.parse(raw)); return true; },
      async request(path, method, body) { return state.request(path, method, body); },
      async requestBytes() { return { data: new ArrayBuffer(0), contentType: '' }; }
    },
    async call(path, method, body, op, admit) {
      state.calls.push({ path, method, body, op, admitted: admit ? admit() : true });
      return options.call ? options.call(path, method, body, op, admit) : {};
    }
  };
  const client = {
    profile: { id: 'profile-1', manager },
    get connected() { return state.connected; },
    features: options.features || [],
    connectionGeneration() { return state.generation; },
    scope() { return 'hub:' + manager; },
    owns(generation, scope) { return generation === state.generation && scope === 'hub:' + manager; },
    observeEvents(listener) { state.handlers.push(listener); return () => { state.handlers = state.handlers.filter((item) => item !== listener); }; },
    repo() { return repository; }
  };
  return { client, state, repository };
}

test('the shared workspace examples and schema boundaries agree on both action transports', () => {
  const definitions = JSON.parse(readFileSync(new URL('../../schema/extension/workspace.schema.json', import.meta.url), 'utf8')).$defs;
  const minimal = workspaceFixture('UIStreamServerEnvelope.conversation').receipt.result;
  assert.deepEqual(parseConversationIntent(minimal), minimal.conversation);
  assert.deepEqual(parseConversationIntent({ conversation: discussion, toast: 'Ready' }), discussion);
  assert.equal(parseConversationIntent(workspaceFixture('invalid/UIStreamServerEnvelope.conversation-send').receipt.result), undefined);
  for (const presentation of definitions.WorkspacePresentation.enum) {
    const conversation = { ...discussion, presentation };
    assert.deepEqual(parseConversationIntent({ conversation }), conversation);
  }
  for (const [field, prefix, min, max] of [['scope', '', 1, 32], ['prompt_id', '', 1, 32],
    ['object_ref', 'obj_', 4, 64], ['context_ref', 'ctx_', 4, 64]]) {
    const ref = definitions.ConversationIntent.properties[field].$ref.split('/').at(-1);
    const pattern = new RegExp(definitions[ref].pattern);
    for (const value of [min - 1, min, max, max + 1].map(size => prefix + 'a'.repeat(size))
      .concat(['0-x_y', '_bad', ' bad', 'bad\n', 'obj_ABC0', 'ctx_12g4', 'ctx_ffff', 'obj_1234'])) {
      const result = parseConversationIntent({ conversation: { ...discussion, [field]: value } });
      assert.equal(Boolean(result), pattern.test(value), `${field}: ${value}`);
    }
  }
  for (const field of Object.keys(definitions.ConversationIntent.properties)) {
    for (const value of [null, false, 1234, ['abcd'], {}, '']) {
      assert.equal(parseConversationIntent({ conversation: { ...discussion, [field]: value } }), undefined, field);
    }
  }
  for (const field of ['session_id', 'machine_id', 'send_now', 'system_prompt', 'tools', 'constructor', '__proto__']) {
    assert.equal(parseConversationIntent({ conversation: { ...discussion, [field]: false } }), undefined);
  }
  for (const conversation of [null, [], 'text', { scope: 'list' }, { object_ref: 'obj_1234' }, { ...discussion, presentation: 'modal' }]) {
    assert.equal(parseConversationIntent({ conversation }), undefined);
  }
  for (const conflict of [{ open_url: '' }, { push: null }, { pop: false }]) {
    assert.equal(parseConversationIntent({ conversation: discussion, ...conflict }), undefined);
  }
});

test('HTTP render/action and stream open require both the hub feature and a live full-page conversation host', async () => {
  for (const stream of [false, true]) {
    for (const mode of ['page', 'sheet', 'old-hub', 'missing', 'unavailable', 'no-manager', 'no-profile', 'invalid-ui', 'compact']) {
      const host = mode === 'missing' ? undefined : conversationHost(mode === 'sheet' ? 'sheet' : 'page');
      if (mode === 'unavailable') host.available = () => false;
      const reads = [], model = createExtensionUI();
      const features = stream ? ['extension_ui_stream_v1'] : [];
      if (mode !== 'old-hub') features.push(conversationFeature);
      const fixture = fixtureClient({ features,
        request: async (_path, _method, body) => { reads.push(JSON.parse(body)); return JSON.stringify({ view: discussView }); },
        call: async () => ({ view: discussView }) });
      if (mode === 'no-manager') fixture.client.profile.manager = '';
      if (mode === 'no-profile') fixture.client.profile.id = '';
      model.setNavigationHandler(() => assert.fail('ordinary navigation is not a conversation host'));
      const context = { item: 'original', conversation_presentations: ['panel'] };
      bindDiscussion(model, fixture.client, host, { context, compact: mode === 'compact', ui: mode === 'invalid-ui' ? 'bad/ui' : 'home' });
      await new Promise(resolve => setImmediate(resolve));
      const expected = ['page', 'sheet'].includes(mode) ? [mode] : undefined;
      const sent = fixture.state.sent[0]?.request ?? reads[0];
      assert.deepEqual(sent.context.conversation_presentations, expected, `${mode} stream=${stream}`);
      assert.equal(sent.context.item, 'original');
      assert.deepEqual(context.conversation_presentations, ['panel']);
      if (reads.length) {
        await model.performAction('discuss', 'discuss');
        assert.deepEqual(fixture.state.calls[0].body.context.conversation_presentations, expected);
      } else {
        model.receive(JSON.stringify({ type: 'extension_ui_stream', kind: 'snapshot', request_id: sent.request_id,
          snapshot: streamSnapshot(discussView) }));
      }
      model.dispose();
    }
  }
});

function openDiscussionStream() {
  const reads = [], model = createExtensionUI();
  const { client, state } = fixtureClient({ features: ['extension_ui_stream_v1', conversationFeature],
    request: async (_path, _method, body) => { reads.push(JSON.parse(body)); return JSON.stringify({ view: discussView }); },
    call: async () => ({ view: discussView }) });
  bindDiscussion(model, client, conversationHost('sheet'), { context: { item: 'original' }, state: 'checkpoint' });
  const receive = (request, frame) => model.receive(JSON.stringify({ type: 'extension_ui_stream', manager: 'manager-1',
    request_id: request.request_id, ...frame }));
  const fail = (request, code) => receive(request, { kind: 'error', error: { code } });
  const first = state.sent[0].request;
  assert.deepEqual(first.context.conversation_presentations, ['sheet']);
  return { model, client, state, reads, first, receive, fail };
}

test('invalid initial open retries the same stream without presentations and remembers the downgrade on expiry', () => {
  const { model, state, reads, first, receive, fail } = openDiscussionStream();
  fail(first, 'invalid');
  assert.equal(state.sent.length, 2);
  const retry = state.sent[1].request;
  const { conversation_presentations, ...context } = first.context;
  assert.notEqual(retry.request_id, first.request_id);
  assert.deepEqual(retry, { ...first, request_id: retry.request_id, context });
  fail(first, 'rejected');
  receive(retry, { kind: 'snapshot', snapshot: streamSnapshot(discussView) });
  assert.equal(model.isStream(), true);
  assert.equal(model.isReady(), true);
  assert.equal(model.error, '');
  model.refresh();
  fail(state.sent.at(-1).request, 'expired');
  const reopened = state.sent.at(-1).request;
  assert.equal(reopened.request, 'open');
  assert.deepEqual(reopened.context, context);
  receive(reopened, { kind: 'snapshot', snapshot: streamSnapshot(discussView) });
  assert.equal(model.isReady(), true);
  assert.equal(reads.length, 0);
});

test('only negotiation or rejection of the stripped open falls back to HTTP without presentations', async () => {
  for (const code of ['negotiation', 'rejected', 'invalid']) {
    const { model, state, reads, first, fail } = openDiscussionStream();
    fail(first, 'invalid');
    fail(state.sent.at(-1).request, code);
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(state.sent.length, 2);
    if (code === 'invalid') {
      assert.equal(model.phase, 'failed');
      assert.equal(reads.length, 0);
      continue;
    }
    assert.equal(model.isReady(), true);
    assert.equal(model.isStream(), false);
    assert.equal(reads.length, 1);
    assert.equal(reads[0].context.conversation_presentations, undefined);
    await model.performAction('discuss', 'discuss');
    assert.equal(state.calls[0].body.context.conversation_presentations, undefined);
  }
});

test('a pending open cannot replay presentations after reconnecting to a stream-only hub', () => {
  const { model, client, state, fail } = openDiscussionStream();
  client.features = ['extension_ui_stream_v1'];
  state.generation++;
  model.connectionChanged();
  const retry = state.sent.at(-1).request;
  assert.equal(retry.context.conversation_presentations, undefined);
  fail(retry, 'invalid');
  assert.equal(state.sent.length, 2);
  assert.equal(model.phase, 'failed');
});

test('conversation actions cannot smuggle a second navigation or fall through to an implicit render', async () => {
  const results = [workspaceFixture('invalid/ActionResult.conversation-navigation'),
    workspaceFixture('invalid/ActionResult.conversation-target'), { conversation: null, pop: true },
    { conversation: discussion, push: { ui: 'other' } }, { conversation: discussion, pop: false }];
  for (const result of results) {
    const host = conversationHost(), effects = [], model = createExtensionUI();
    let reads = 0;
    const fixture = fixtureClient({ features: [conversationFeature], call: async () => result, request: async () => { reads++; return '{}'; } });
    model.setNavigationHandler(effect => effects.push(effect));
    bindDiscussion(model, fixture.client, host, { view: discussView, onLink: address => effects.push(address) });
    await model.performAction('discuss', 'discuss');
    assert.equal(model.error, 'extension_ui_open_invalid');
    assert.equal(model.canInteract(), true);
    assert.deepEqual(effects, []);
    assert.deepEqual(host.opened, []);
    assert.equal(reads, 0);
  }
});

test('only the host can hand off a verified row, once and while the same discussion is active', async () => {
  const host = conversationHost(), model = createExtensionUI(), effects = [];
  let conversation = discussion;
  const fixture = fixtureClient({ features: [conversationFeature], call: async () => ({ conversation }) });
  const row = { kind: 'conversation', group: 'profile-1', manager: 'manager-1', machine: 'computer', session: 'logical' };
  const deferred = Promise.withResolvers();
  fixture.client.resolveSessionByIds = () => deferred.promise;
  model.setNavigationHandler(effect => effects.push(effect));
  bindDiscussion(model, fixture.client, host, { view: discussView });
  await model.performAction('discuss', 'discuss');
  assert.deepEqual(effects, []);
  const first = host.opened[0];
  const pending = first.openBoundSession('computer', 'logical');
  conversation = { ...discussion, object_ref: 'obj_0000' };
  await model.performAction('discuss', 'discuss');
  deferred.resolve(row);
  assert.equal(await pending, false);
  assert.deepEqual(effects, []);
  const current = host.opened[1];
  assert.deepEqual(await Promise.all([current.openBoundSession('computer', 'logical'),
    current.openBoundSession('computer', 'logical')]), [true, false]);
  assert.equal(effects.length, 1);
  assert.equal(effects[0].kind, 'conversation');
  assert.equal(effects[0].conversationRow, row);
  assert.equal(await current.openBoundSession('computer', 'logical'), false);
});

async function pendingDiscussion(result = { conversation: discussion }, host = conversationHost()) {
  const fixture = fixtureClient({ features: ['extension_ui_stream_v1', conversationFeature] });
  const model = createExtensionUI(), navigations = [];
  model.setNavigationHandler(effect => navigations.push(effect));
  bindDiscussion(model, fixture.client, host, { onLink: address => navigations.push(address) });
  const receive = frame => model.receive(JSON.stringify({ type: 'extension_ui_stream', manager: 'manager-1', ...frame }));
  const snapshot = (version, request = undefined, epoch = 'epoch-1') => receive({ kind: 'snapshot',
    request_id: request?.request_id, snapshot: streamSnapshot(discussView, version, epoch) });
  snapshot(1, fixture.state.sent[0].request);
  await model.performAction('discuss', 'discuss');
  const request = fixture.state.sent.at(-1).request;
  assert.equal(request.request, 'event');
  const { session, epoch, event_id } = request.interaction;
  const receipt = (overrides = {}, manager = 'manager-1') => receive({ kind: 'receipt', manager, request_id: request.request_id,
    receipt: { session, epoch, event_id, status: 'accepted', version: 2, result, ...overrides } });
  return { ...fixture, model, host, navigations, receive, receipt, snapshot };
}

test('invalid on a conversation event recovers the snapshot without reopening or replaying the write', async () => {
  const { model, state, receive } = await pendingDiscussion();
  const event = state.sent.at(-1).request;
  receive({ kind: 'error', request_id: event.request_id, error: { code: 'invalid' } });
  assert.deepEqual(state.sent.map(frame => frame.request.request), ['open', 'event', 'snapshot']);
  assert.equal(model.uncertainEventId, event.interaction.event_id);
});

test('stream conversation navigation waits for its version, consumes one event and never replays', async () => {
  for (const first of ['receipt', 'snapshot']) {
    const { model, host, receipt, snapshot, receive, navigations } = await pendingDiscussion();
    receipt({ event_id: 'another-event' });
    receipt({ epoch: 'another-epoch' });
    receipt({ session: 'another-session' });
    receipt({}, 'another-manager');
    receipt({}, '');
    if (first === 'receipt') receipt(); else snapshot(2);
    assert.equal(model.busy, true);
    assert.equal(host.opened.length, 0);
    if (first === 'receipt') {
      receive({ kind: 'delta', delta: { protocol: 1, session: 'session-1', epoch: 'epoch-1',
        base_version: 1, version: 2, operations: [] } });
    } else receipt();
    receipt();
    receipt({ result: { open_url: 'https://example.com/replay' } });
    snapshot(2);
    assert.equal(host.opened.length, 1);
    assert.deepEqual(host.opened[0].intent, discussion);
    assert.equal(host.opened[0].isCurrent(), true);
    assert.equal(model.canInteract(), true);
    assert.deepEqual(navigations, []);
    receive({ kind: 'closed', session: 'session-1' });
    assert.equal(host.opened[0].isCurrent(), false);
    assert.deepEqual(host.closed, host.opened);
    model.dispose();
  }
});

test('a new stream epoch retires the old discussion without reviving it on a stale snapshot', async () => {
  const { model, state, host, receipt, snapshot } = await pendingDiscussion();
  receipt(); snapshot(2);
  const visit = host.opened[0];
  visit.draft = 'Local question';
  model.refresh();
  snapshot(1, state.sent.at(-1).request, 'epoch-2');
  snapshot(2); receipt();
  assert.equal(visit.isCurrent(), false);
  assert.equal(visit.draft, '');
  assert.deepEqual(host.closed, [visit]);
  assert.equal(host.opened.length, 1);
  assert.equal(model.getSnapshot().epoch, 'epoch-2');
});

test('stream rejects invalid combinations without navigating to any alternative', async () => {
  for (const result of [workspaceFixture('invalid/UIStreamServerEnvelope.conversation-send').receipt.result,
    { conversation: discussion, open_url: 'https://example.com/', push: { ui: 'other' } },
    { conversation: discussion, pop: true }, { conversation: discussion, push: { ui: 'other' } }]) {
    const { model, host, receipt, snapshot, navigations } = await pendingDiscussion(result);
    snapshot(2); receipt(); receipt();
    assert.deepEqual(navigations, []);
    assert.deepEqual(host.opened, []);
    assert.equal(model.error, 'extension_ui_open_invalid');
    assert.equal(model.canInteract(), true);
    model.dispose();
  }
});

test('receipts from a previous visit settle without opening on resume, even when queued before hiding', async () => {
  for (const timing of ['before', 'hidden', 'resumed']) {
    const { model, host, state, receipt, snapshot } = await pendingDiscussion();
    if (timing === 'before') receipt();
    model.setVisible(false);
    if (timing === 'hidden') receipt();
    model.setVisible(true);
    const resume = state.sent.at(-1).request;
    assert.equal(resume.request, 'resume');
    snapshot(2, resume);
    receipt();
    assert.equal(model.canInteract(), true, timing);
    assert.deepEqual(host.opened, [], timing);
    model.dispose();
  }
});

test('revocation removes a version-fenced result before a replacement stream can reuse its IDs', async () => {
  const { model, host, state, snapshot, receipt } = await pendingDiscussion();
  receipt();
  model.invalidateAuthorization();
  model.setVisible(false);
  model.refresh();
  assert.equal(state.sent.at(-1).request.request, 'close');
  model.setVisible(true);
  const open = state.sent.at(-1).request;
  assert.equal(open.request, 'open');
  snapshot(2, open);
  receipt();
  assert.deepEqual(host.opened, []);
  assert.equal(model.notice, '');
  assert.equal(model.canInteract(), true);
});

test('only an advertised and still enabled presentation may handle an action result', async () => {
  for (const initial of [false, true]) {
    const host = conversationHost();
    host.available = () => initial;
    const { model, receipt, snapshot } = await pendingDiscussion({ conversation: discussion }, host);
    host.available = () => !initial;
    receipt(); snapshot(2);
    assert.deepEqual(host.opened, []);
    assert.equal(model.error, 'extension_ui_open_invalid');
    model.dispose();
  }
  const host = conversationHost();
  host.open = () => false;
  for (const presenter of [undefined, host]) {
    const model = createExtensionUI();
    const fixture = fixtureClient({ features: [conversationFeature], call: async () => ({ conversation: discussion }) });
    bindDiscussion(model, fixture.client, presenter, { view: discussView });
    await model.performAction('discuss', 'discuss');
    assert.equal(model.error, 'extension_ui_open_invalid');
    assert.equal(model.canInteract(), true);
  }
});

test('a conversation belongs to one page visit and object, not to a refresh or focus token', async t => {
  t.mock.timers.enable({ apis: ['setTimeout', 'Date'] });
  const host = conversationHost(), model = createExtensionUI();
  const view = { ...discussView, state: 'checkpoint', refresh_after: 30, model: { filter: 'all' },
    sections: [{ items: [...discussView.sections[0].items, { type: 'field', key: 'note', name: 'note', value: 'saved' }] }] };
  const reads = [];
  let conversation = discussion;
  const fixture = fixtureClient({ features: [conversationFeature], call: async () => ({ conversation }), request: async (_path, _method, body) => {
    reads.push(JSON.parse(body).state); return JSON.stringify({ view });
  } });
  bindDiscussion(model, fixture.client, host, { view });
  const discuss = () => model.performAction('discuss', 'discuss');
  await discuss();
  assert.equal(reads.length, 0);
  const first = host.opened[0];
  assert.deepEqual(first.origin, { profileId: 'profile-1', managerId: 'manager-1', extensionId: 'example', uiId: 'home' });
  assert.deepEqual(first.intent, discussion);
  first.draft = 'Unsent question';
  model.setFieldValue('note', 'Local edit');
  model.setDataModelValue('filter', 'selected');
  model.receive(JSON.stringify({ type: 'extension_ui', manager: 'manager-1', extension: 'example', id: 'home', invalidate: true }));
  t.mock.timers.tick(0);
  await new Promise(resolve => setImmediate(resolve));
  t.mock.timers.tick(30000);
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(reads, ['checkpoint', 'checkpoint']);
  assert.equal(first.isCurrent(), true);
  assert.equal(model.fieldValue('note'), 'Local edit');
  assert.equal(model.dataModel.filter, 'selected');
  assert.equal(host.opened.length, 1);
  conversation = { ...discussion, context_ref: 'ctx_0000', prompt_id: 'another' };
  await discuss();
  assert.equal(first.isCurrent(), false);
  const second = host.opened[1];
  assert.equal(second.draft, 'Unsent question');
  conversation = { ...discussion, object_ref: 'obj_0000' };
  await discuss();
  assert.equal(second.isCurrent(), false);
  assert.equal(host.opened[2].draft, '');
  host.opened[2].draft = 'Different object';
  conversation = { ...conversation, scope: 'other' };
  await discuss();
  assert.equal(host.opened[3].draft, '');
  assert.equal(host.opened[3].isCurrent(), true);
  model.setVisible(false);
  model.setVisible(true);
  assert.equal(host.opened[3].isCurrent(), false);
  assert.deepEqual(host.closed, host.opened);
  assert.equal(fixture.state.calls.length, 4);
});

test('a retired or hidden HTTP action cannot open after the route is usable again', async () => {
  for (const change of ['hide', 'revoke', 'profile', 'manager', 'extension', 'state', 'context', 'dispose']) {
    const host = conversationHost(), model = createExtensionUI(), deferred = Promise.withResolvers();
    const fixture = fixtureClient({ features: [conversationFeature], call: () => deferred.promise, request: async () => JSON.stringify({ view: discussView }) });
    const bind = options => bindDiscussion(model, fixture.client, host, { view: discussView, ...options });
    bind();
    const pending = model.performAction('discuss', 'discuss');
    assert.equal(fixture.state.calls.length, 1);
    if (change === 'hide' || change === 'revoke') {
      if (change === 'revoke') model.invalidateAuthorization();
      model.setVisible(false); model.setVisible(true);
    } else if (change === 'profile' || change === 'manager') {
      fixture.client.profile[change === 'profile' ? 'id' : 'manager'] = 'other';
      model.connectionChanged(); bind();
    } else if (change === 'dispose') {
      model.dispose(); bind();
    } else bind({ [change]: change === 'context' ? { item: 'other' } : 'other' });
    await new Promise(resolve => setImmediate(resolve));
    deferred.resolve({ conversation: discussion, view: { title: 'Stale', sections: [] } });
    await pending;
    assert.equal(host.opened.length, 0, change);
    assert.notEqual(model.view.title, 'Stale', change);
    assert.equal(model.canInteract(), true, change);
    model.dispose();
  }
});

test('changing the owner, route, host or grant detaches the active visit and its draft', async () => {
  for (const change of ['profile', 'manager', 'extension', 'ui', 'state', 'context', 'host', 'revoke', 'dispose']) {
    const fixture = fixtureClient({ features: [conversationFeature], call: async () => ({ conversation: discussion }),
      request: async () => JSON.stringify({ view: discussView }) });
    const host = conversationHost('sheet'), model = createExtensionUI();
    bindDiscussion(model, fixture.client, host, { view: discussView });
    await model.performAction('discuss', 'discuss');
    const visit = host.opened[0];
    visit.draft = 'Local question';
    if (change === 'profile' || change === 'manager') {
      fixture.client.profile[change === 'profile' ? 'id' : 'manager'] = 'other';
      model.connectionChanged();
    } else if (change === 'revoke') model.invalidateAuthorization();
    else if (change === 'dispose') model.dispose();
    else if (change === 'host') bindDiscussion(model, fixture.client, undefined, { view: discussView });
    else bindDiscussion(model, fixture.client, host, { [change]: change === 'context' ? { item: 'new' } : 'new' });
    assert.equal(visit.isCurrent(), false, change);
    assert.equal(visit.draft, '', change);
    assert.deepEqual(host.closed, [visit], change);
    model.dispose();
    assert.equal(host.closed.length, 1);
  }
});

test('a legacy view can change bound visibility locally without calling the Hub', async () => {
  const f = fixtureClient();
  const model = createExtensionUI();
  const view = viewWith({ type: 'button', key: 'choose', title: 'Show details', action: { id: 'choose', set: { tab: 'details' } } });
  view.model = { tab: 'summary' };
  view.sections[0].visible = { $expr: ['eq', { $expr: ['get', 'tab'] }, 'details'] };
  model.bind(f.client, 'extension', 'home', {}, view);

  const visible = () => resolveViewVisibility(view.sections[0].visible, model.dataModel);
  assert.equal(visible(), false);
  const initialRevision = model.dataModelRevision;
  await model.performAction('choose', 'choose');
  assert.equal(visible(), true);
  assert.equal(model.dataModelRevision, initialRevision + 1);
  assert.equal(model.setDataModelValue('tab', 'summary'), true);
  assert.equal(visible(), false);
  assert.deepEqual(f.state.calls, []);
  assert.deepEqual(f.state.sent, []);
  assert.equal(view.model.tab, 'summary');
});

test('all showcase view fixtures remain readable inputs for the form/action adapters', () => {
  const directory = new URL('../../schema/extension/examples/showcase/', import.meta.url);
  const fixtures = readdirSync(directory).filter((name) => name.endsWith('.json'));
  assert.ok(fixtures.length >= 35);
  for (const name of fixtures) {
    const view = JSON.parse(readFileSync(new URL(name, directory), 'utf8'));
    assert.ok(Array.isArray(view.sections), name);
    assert.doesNotThrow(() => tree.extensionUIActionSlotsForView(view, 'root'), name);
    assert.doesNotThrow(() => tree.extensionUIFieldValues(view, new Map()), name);
  }
});

test('graph action slots expose only node actions on the graph component key', () => {
  const view = viewWith({
    type: 'graph', key: 'pipeline', action: { id: 'graph-root' }, nodes: [
      { id: 'first', title: 'First step', action: { id: 'inspect-first' } },
      { title: 'Missing identifier', action: { id: 'unaddressable' } }
    ]
  });
  assert.deepEqual(tree.extensionUIActionSlotsForView(view, 'root'),
    [{ key: 'pipeline', event: 'press', action: { id: 'inspect-first' } }]);
  assert.deepEqual(tree.extensionUIActionSlots(streamSnapshot(view)), []);
});

test('action slots use native callback events and hide unknown-node actions', () => {
  const view = {
    search: { action: { id: 'search' } },
    filter: { name: 'filter', action: { id: 'filter' } },
    tabs: { name: 'tab', action: { id: 'tab' } },
    sections: [{ items: [
      { type: 'button', key: 'button', action: { id: 'button' } },
      { type: 'comment_thread', key: 'discussion', reply: { id: 'reply' } },
      { type: 'diff', key: 'patch', comment: { id: 'comment' }, draft: { id: 'draft' }, context: { id: 'context' }, mark_viewed: { id: 'viewed' } },
      { type: 'not-supported', key: 'future', action: { id: 'unsafe' } }
    ] }]
  };
  const slots = tree.extensionUIActionSlotsForView(view, 'root');
  const callback = (id) => slots.find((slot) => slot.action.id === id);
  assert.deepEqual(['search', 'filter', 'tab'].map((id) => callback(id).event), ['change', 'change', 'change']);
  assert.equal(callback('reply').event, 'submit');
  assert.equal(callback('comment').event, 'submit');
  assert.equal(callback('draft').event, 'submit');
  assert.equal(callback('context').event, 'press');
  assert.equal(callback('viewed').event, 'press');
  assert.equal(callback('unsafe'), undefined);
});

test('field collection keeps intentional empty drafts and excludes secret fields', () => {
  const view = viewWith({ type: 'field', name: 'comment', label: 'Comment', kind: 'text' });
  view.sections[0].items.push({ type: 'field', key: 'secret-key', name: 'password', label: 'Password', kind: 'secret', value: 'never-prefill' });
  const values = tree.extensionUIFieldValues(view, new Map([['@item:0:0', ''], ['secret-key', 'secret-draft']]));
  assert.equal(values.comment, '');
  assert.equal(Object.hasOwn(values, 'password'), false);
});

test('stream reducer rejects version gaps and snapshots from a retired epoch', () => {
  const snapshot = streamSnapshot({ sections: [{ key: 'section', items: [{ key: 'text', type: 'text', text: 'hello' }] }] });
  const initial = tree.reduceExtensionUIStream(undefined, 'snapshot', snapshot);
  assert.equal(initial.recover, false);
  const gap = tree.reduceExtensionUIStream(initial.snapshot, 'delta', {
    protocol: 1, session: snapshot.session, epoch: snapshot.epoch, base_version: 0, version: 1, operations: []
  });
  assert.equal(gap.recover, true);
  const staleEpoch = tree.reduceExtensionUIStream(initial.snapshot, 'snapshot', streamSnapshot(snapshot.view, 2, 'old-epoch'), false);
  assert.equal(staleEpoch.recover, true);
});

test('hidden first mount waits, then suspends an open response that races with hiding', () => {
  const f = fixtureClient({ features: ['extension_ui_stream_v1'] });
  const model = createExtensionUI();
  model.bind(f.client, 'demo', 'main', {}, undefined, false, () => {}, false);
  assert.equal(f.state.sent.length, 0);
  model.setVisible(true);
  const open = f.state.sent[f.state.sent.length - 1];
  const requestId = open.request.request_id;
  model.setVisible(false);
  model.receive(JSON.stringify({ type: 'extension_ui_stream', kind: 'snapshot', request_id: requestId,
    snapshot: streamSnapshot({ sections: [{ key: 'section', items: [{ key: 'label', type: 'text', text: 'hidden' }] }] }) }));
  assert.equal(f.state.sent[f.state.sent.length - 1].request.request, 'suspend');
  assert.equal(model.phase, 'suspended');
  model.dispose();
});

test('secret drafts stay local and are cleared when the page hides', () => {
  const f = fixtureClient();
  const model = createExtensionUI();
  const view = { sections: [{ key: 'section', items: [
    { type: 'field', key: 'secret', name: 'password', label: 'Password', kind: 'secret' },
    { type: 'field', key: 'plain', name: 'note', label: 'Note', kind: 'text' }
  ] }] };
  model.bind(f.client, 'demo', 'main', {}, view, false, () => {}, true);
  model.setFieldValue('secret', 'in-memory-only', true);
  model.setFieldValue('plain', 'visible');
  assert.equal(model.fieldValues(false).password, undefined);
  assert.equal(model.fieldValues(true).password, 'in-memory-only');
  model.setVisible(false);
  assert.equal(model.fieldValues(true).password, undefined);
  model.dispose();
});

test('confirmed legacy action is rejected if its captured revision changes', async () => {
  const f = fixtureClient();
  const model = createExtensionUI();
  const view = viewWith({ type: 'button', key: 'delete', title: 'Delete', action: { id: 'delete', confirm: 'Delete this item?' } });
  model.bind(f.client, 'demo', 'main', {}, view, false, () => {}, true);
  const pending = model.performAction('delete', 'delete', 'press', { __role: 'destructive' }, 'Delete');
  const token = model.confirmationToken;
  assert.ok(token);
  model.revision++;
  model.confirmAction(token, true);
  await assert.rejects(pending, /request_updated/);
  assert.equal(f.state.calls.length, 0);
  assert.equal(model.error, 'request_updated');
  model.dispose();
});

test('page push and action return are sent to the parent native navigation owner', async () => {
  const f = fixtureClient();
  const model = createExtensionUI();
  const view = viewWith({ type: 'button', key: 'details', title: 'Details', action: { id: 'open', push: { ui: 'detail', state: '{"id":"42"}', title: 'Item 42' } } });
  const effects = [];
  model.bind(f.client, 'demo', 'main', { placement: 'extension_page' }, view, false, () => {}, true);
  model.setNavigationHandler((effect) => effects.push(effect));
  await model.performAction('details', 'open', 'press');
  assert.equal(effects[0].kind, 'push');
  assert.equal(effects[0].extensionId, 'demo');
  assert.equal(effects[0].uiId, 'detail');
  assert.equal(effects[0].state, '{"id":"42"}');
  assert.deepEqual(effects[0].context, { placement: 'extension_page' });
  model.popPage(true);
  assert.equal(effects[1].kind, 'pop');
  model.dispose();
});

test('ambiguous streamed actions stay locked and retry the same event only after its version is consumed', async () => {
  const originalTimeout = globalThis.setTimeout;
  globalThis.setTimeout = (() => 1);
  try {
    const f = fixtureClient({ features: ['extension_ui_stream_v1'] });
    const model = createExtensionUI();
    const view = viewWith({ type: 'button', key: 'send', title: 'Send', action: { id: 'send' } });
    model.bind(f.client, 'demo', 'main', {}, view, false, () => {}, true);
    const page = model.stack[0];
    page.stream = true;
    page.snapshot = streamSnapshot(view, 1);
    page.view = view;
    model.view = view;
    model.phase = 'ready';
    await model.performAction('send', 'send', 'press');
    const first = f.state.sent[f.state.sent.length - 1].request;
    const interaction = JSON.stringify(first.interaction);
    const eventId = first.interaction.event_id;
    model.receive(JSON.stringify({ type: 'extension_ui_stream', kind: 'receipt', request_id: first.request_id,
      receipt: { session: 'session-1', epoch: 'epoch-1', event_id: eventId, status: 'ambiguous', version: 2 } }));
    assert.equal(model.busy, true);
    assert.equal(model.uncertainEventId, '');
    model.receive(JSON.stringify({ type: 'extension_ui_stream', kind: 'delta', delta: {
      protocol: 1, session: 'session-1', epoch: 'epoch-1', base_version: 1, version: 2, operations: []
    } }));
    assert.equal(model.busy, false);
    assert.equal(model.uncertainEventId, eventId);
    assert.equal(model.canInteract(), false);
    model.retryUncertainEvent(eventId);
    const replay = f.state.sent[f.state.sent.length - 1].request;
    assert.equal(replay.interaction.event_id, eventId);
    assert.equal(JSON.stringify(replay.interaction), interaction);
    assert.equal(model.busy, true);
    assert.equal(model.uncertainEventId, eventId);
    model.receive(JSON.stringify({ type: 'extension_ui_stream', kind: 'receipt', request_id: replay.request_id,
      receipt: { session: 'session-1', epoch: 'epoch-1', event_id: eventId, status: 'ambiguous', version: 2 } }));
    assert.equal(model.busy, false);
    assert.equal(model.uncertainEventId, eventId);
    model.retryUncertainEvent(eventId);
    assert.equal(model.busy, true);
    model.dispose();
  } finally { globalThis.setTimeout = originalTimeout; }
});

test('legacy refresh failure remains visibly successful after the action reply is acknowledged', async () => {
  const f = fixtureClient({ request: async () => { throw new Error('refresh_failed'); }, call: async () => ({}) });
  const model = createExtensionUI();
  const view = viewWith({ type: 'button', key: 'save', title: 'Save', action: { id: 'save' } });
  model.bind(f.client, 'demo', 'main', {}, view, false, () => {}, true);
  await model.performAction('save', 'save', 'press');
  assert.equal(f.state.calls.length, 1);
  assert.equal(model.notice, 'extension_ui_action_completed');
  assert.equal(model.error, 'refresh_failed');
  model.dispose();
});


test('unrelated stream errors cannot fail another native extension page', () => {
  const f = fixtureClient(), model = createExtensionUI();
  model.bind(f.client, 'extension', 'home', {}, { sections: [] });
  model.phase = 'ready'; model.receiveError({ error: { code: 'expired' } }, 'another-page-request');
  assert.equal(model.phase, 'ready'); assert.equal(model.error, ''); model.dispose();
});

test('same-owner reconnect adopts the new connection and resumes without replaying an action', async () => {
  const f = fixtureClient({ features: ['extension_ui_stream_v1'] }), model = createExtensionUI();
  model.bind(f.client, 'extension', 'home');
  const page = model.currentPage(); page.stream = true; page.snapshot = streamSnapshot({ sections: [] });
  model.phase = 'ready'; f.state.generation++; model.connectionChanged();
  assert.equal(model.generation, f.state.generation); assert.equal(model.phase, 'recovering');
  assert.equal(f.state.sent.at(-1).request.request, 'resume');
  assert.equal(f.state.sent.filter(frame => frame.request.request === 'event').length, 0);
  model.dispose();
});


test('a same-key ordinary replacement cannot reveal an earlier secret draft', () => {
  const f = fixtureClient(), model = createExtensionUI();
  model.bind(f.client, 'extension', 'home', {}, viewWith({type:'field',kind:'secret',key:'credential',name:'credential'}));
  model.setFieldValue('credential', 'private-value', true);
  assert.equal(model.fieldValue('credential'), 'private-value');
  const page = model.currentPage(); page.view = viewWith({type:'field',kind:'text',key:'credential',name:'credential'}); model.publishPage(page, true);
  assert.equal(model.fieldValue('credential'), ''); assert.equal(model.secrets.has('credential'), false); model.dispose();
});


test('an unsupported initial component open falls back to a legacy read exactly once', async () => {
  const f = fixtureClient({ features: ['extension_ui_stream_v1'] }), model = createExtensionUI();
  let reads = 0; f.state.request = async () => { reads++; return JSON.stringify({ view: { title: 'Legacy page', sections: [] } }); };
  model.bind(f.client, 'extension', 'legacy'); const request = f.state.sent.at(-1).request;
  model.receiveError({error:{code:'rejected'}},request.request_id);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(reads,1); assert.equal(model.currentPage().preferLegacy,true); assert.equal(model.phase,'ready'); assert.equal(model.pageTitle,'Legacy page');
  model.receiveError({error:{code:'rejected'}},request.request_id); await Promise.resolve(); assert.equal(reads,1); model.dispose();
});

test('an initial authorization refusal never falls back to HTTP', async () => {
  const f = fixtureClient({ features: ['extension_ui_stream_v1'] }), model = createExtensionUI(); let reads=0;
  f.state.request = async () => { reads++; return '{}'; };
  model.bind(f.client,'extension','private'); const request=f.state.sent.at(-1).request;
  model.receiveError({error:{code:'forbidden'}},request.request_id); await Promise.resolve();
  assert.equal(reads,0); assert.equal(model.phase,'failed'); model.dispose(); assert.equal(f.state.handlers.length,0);
});


test('stream delta shape and escaped version numbers reject invalid precision',()=>{
 const initial=tree.reduceExtensionUIStream(undefined,'snapshot',streamSnapshot({sections:[]})).snapshot;
 for(const operations of [undefined,{}]){const delta={protocol:1,session:initial.session,epoch:initial.epoch,base_version:1,version:2};if(operations!==undefined)delta.operations=operations;assert.equal(tree.reduceExtensionUIStream(initial,'delta',delta).recover,true);}
 assert.throws(()=>tree.parseExtensionUIFrame('{"type":"extension_ui_stream","snapshot":{"\\u0076ersion":9007199254740991.1}}'));
 const fresh=tree.reduceExtensionUIStream(initial,'snapshot',streamSnapshot({sections:[]},1,'new-epoch'),true);assert.equal(fresh.recover,false);assert.equal(fresh.snapshot.epoch,'new-epoch');
});

test('repeated identical route binding keeps the latest server state',()=>{
 const f=fixtureClient(),model=createExtensionUI();model.bind(f.client,'extension','home',{}, {state:'latest',sections:[]},false,()=>{},true,'initial');
 const page=model.currentPage();model.bind(f.client,'extension','home',{},undefined,false,()=>{},true,'initial');assert.equal(model.currentPage(),page);assert.equal(model.pageState(),'latest');model.dispose();
});

test('the first multichoice toggle preserves server preselection',()=>{
 const f=fixtureClient(),model=createExtensionUI();model.bind(f.client,'extension','home',{},viewWith({type:'field',kind:'multichoice',key:'choices',name:'choices',value:['a','b']}));
 assert.deepEqual(JSON.parse(model.toggleValue('choices','a')),['b']);assert.deepEqual(JSON.parse(model.toggleValue('choices','c')),['b','c']);model.dispose();
});


test('legacy timed refresh and targeted invalidation keep state and drafts, and pause offscreen',async()=>{
 const originalTimeout=globalThis.setTimeout,originalClear=globalThis.clearTimeout,originalNow=Date.now;let now=1000,next=0;const timers=new Map();
 globalThis.setTimeout=(callback,delay)=>{const id=++next;timers.set(id,{callback:()=>{timers.delete(id);callback();},delay});return id;};globalThis.clearTimeout=id=>timers.delete(id);Date.now=()=>now;
 const f=fixtureClient();let reads=0;f.state.request=async(_path,_method,body)=>{reads++;if(reads>1)assert.equal(JSON.parse(body).state,'checkpoint');return JSON.stringify({view:{state:'checkpoint',refresh_after:30,sections:[{items:[{type:'field',key:'draft',name:'draft',value:'server'}]}]}});};
 const model=createExtensionUI();
 try{
  model.bind(f.client,'extension','home');await new Promise(resolve=>setImmediate(resolve));model.setFieldValue('draft','Local edit');
  assert.equal(reads,1);assert.equal([...timers.values()][0].delay,30000);now+=30000;[...timers.values()][0].callback();await new Promise(resolve=>setImmediate(resolve));assert.equal(reads,2);assert.equal(model.fieldValue('draft'),'Local edit');
  model.setVisible(false);assert.equal(timers.size,0);model.receive(JSON.stringify({type:'extension_ui',extension:'other',invalidate:true}));assert.equal(model.currentPage().dirty,false);
  model.receive(JSON.stringify({type:'extension_ui',extension:'extension',id:'other',invalidate:true}));assert.equal(model.currentPage().dirty,false);
  model.receive(JSON.stringify({type:'extension_ui',extension:'extension',id:'home',invalidate:true}));assert.equal(model.currentPage().dirty,true);assert.equal(reads,2);
  model.setVisible(true);await new Promise(resolve=>setImmediate(resolve));assert.equal(reads,3);assert.equal(model.fieldValue('draft'),'Local edit');assert.equal(model.currentPage().dirty,false);
 }finally{model.dispose();globalThis.setTimeout=originalTimeout;globalThis.clearTimeout=originalClear;Date.now=originalNow;}
});

test('legacy line replies correlate native code context by page, component, path and side',async()=>{
 const f=fixtureClient({call:async()=>({lines:{path:'file.ts',side:'old',start:2,lines:['hidden line'],total:10}})}),model=createExtensionUI();
 model.bind(f.client,'extension','home',{},viewWith({type:'code',key:'code',path:'file.ts',context:{id:'context'}}));
 await model.performAction('code','context','press',{path:'file.ts',side:'old',from:2,to:2});
 assert.deepEqual(model.lineResultFor('code').lines,['hidden line']);assert.equal(model.lineResultFor('code').side,'old');assert.deepEqual(model.lineResultFor('another'),{});
 model.lineResultJSON='';model.handleLegacyResult(model.currentPage(),{lines:{path:'file.ts',side:'new',start:2,lines:['wrong side']}},'code',{path:'file.ts',side:'old'});
 assert.deepEqual(model.lineResultFor('code'),{});model.dispose();
});


test('a failed timed legacy refresh stops instead of retrying an expired deadline in a loop',async()=>{
 const oldTimeout=globalThis.setTimeout,oldClear=globalThis.clearTimeout;let next=0,reads=0;const timers=new Map();
 globalThis.setTimeout=(callback,delay)=>{const id=++next;timers.set(id,{callback:()=>{timers.delete(id);callback();},delay});return id;};globalThis.clearTimeout=id=>timers.delete(id);
 const f=fixtureClient({request:async()=>{reads++;throw Error('offline');}}),model=createExtensionUI();
 try{model.bind(f.client,'extension','home',{}, {refresh_after:30,sections:[]});assert.equal(timers.size,1);[...timers.values()][0].callback();await new Promise(resolve=>setImmediate(resolve));assert.equal(reads,1);assert.equal(model.phase,'failed');assert.equal(timers.size,0);assert.equal(model.currentPage().refreshDeadline,0);}finally{model.dispose();globalThis.setTimeout=oldTimeout;globalThis.clearTimeout=oldClear;}
});


test('HTTP code context accepts its larger character-based budget and omitted requested side',async()=>{
 for(const lines of [Array.from({length:700},()=> 'x'.repeat(100)),['汉'.repeat(10000)],['🟢'.repeat(12000)]]){
  const f=fixtureClient({call:async()=>({lines:{path:'file.ts',start:2,lines,total:20000}})}),model=createExtensionUI();model.bind(f.client,'extension','home',{},viewWith({type:'code',key:'code',path:'file.ts',context:{id:'context'}}));
  await model.performAction('code','context','press',{path:'file.ts',side:'old',from:2,to:'end'});
  assert.deepEqual(model.lineResultFor('code').lines,lines);assert.equal(model.lineResultFor('code').side,'old');model.dispose();
 }
});

test('streamed code context retains the smaller result budget',()=>{
 const f=fixtureClient(),model=createExtensionUI();model.bind(f.client,'extension','home',{},viewWith({type:'code',key:'code',path:'file.ts',context:{id:'context'}}));
 model.storeLineResult(model.currentPage(),'code','file.ts','new',{path:'file.ts',side:'new',start:1,lines:Array.from({length:700},()=> 'x'.repeat(100))},true);
 assert.deepEqual(model.lineResultFor('code'),{});model.dispose();
});


test('native control confirmation stays pending until cancel or the actual HTTP acknowledgement',async()=>{
 const f=fixtureClient(),model=createExtensionUI(),view=viewWith({type:'button',key:'volume',action:{id:'volume',confirm:'Change volume?'}});
 model.bind(f.client,'extension','home',{},view);let settled=false;
 const cancelled=model.performAction('volume','volume').then(()=>{settled=true;},error=>{settled=true;throw error;});
 await Promise.resolve();assert.equal(settled,false);model.confirmAction(model.confirmationToken,false);await assert.rejects(cancelled,/cancelled/);assert.equal(f.state.calls.length,0);
 let finish;f.repository.call=async()=>new Promise(resolve=>{finish=resolve;});settled=false;
 const accepted=model.performAction('volume','volume').then(()=>{settled=true;});model.confirmAction(model.confirmationToken,true);
 await Promise.resolve();assert.equal(settled,false);finish({toast:'Saved'});await accepted;assert.equal(settled,true);model.dispose();
});

function confirmedStreamFixture() {
  const f = fixtureClient({ features: ['extension_ui_stream_v1'] }), model = createExtensionUI();
  const action = { id: 'save', submit: true, confirm: 'Save this note?' };
  const view = viewWith({ type: 'button', key: 'save', title: 'Save', action });
  model.bind(f.client, 'demo', 'main', {}, view, false, () => {}, true);
  const page = model.stack[0]; page.stream = true; page.snapshot = streamSnapshot(view); page.view = view; model.view = view; model.phase = 'ready';
  const ix = { id: 'native-permission', manager: 'manager-1', machine_id: '', session_id: 'session-1', kind: 'permission', tool_name: 'extension.ui',
    summary: action.confirm, tool_input: { confirm: action.confirm, submit: true, id: 'save' }, expires_at: new Date(Date.now() + 30000).toISOString() };
  const approve = async () => { const pending = model.performAction('save', 'save'); model.confirmAction(model.confirmationToken, true); await pending; };
  const emit = (interaction = ix, type = 'interaction') => model.receive(JSON.stringify(type === 'interactions' ? { type, interactions: [interaction] } : { type, interaction }));
  const writes = () => f.state.calls.filter(call => call.path.startsWith('/api/v1/interactions/'));
  return { ...f, model, page, ix, approve, emit, writes };
}

test('a stream host gate completes only the exact action already confirmed by the user and only once', async () => {
  const f = confirmedStreamFixture();
  try {
    f.emit(); assert.equal(f.writes().length, 0);
    await f.approve(); f.emit(); f.emit(); f.emit(f.ix, 'interactions');
    assert.equal(f.writes().length, 1);
    const write = f.writes()[0]; assert.equal(write.path, '/api/v1/interactions/native-permission/resolve');
    assert.deepEqual(write.body, { allow: true }); assert.equal(write.method, 'POST'); assert.equal(write.admitted, true);
  } finally { f.model.dispose(); }
});

test('foreign, input-bearing, expired and changed host gates never inherit page consent', async () => {
  const f = confirmedStreamFixture();
  try {
    await f.approve();
    const changes = [
      { manager: 'other' }, { machine_id: 'agent-machine' }, { session_id: 'other-page' }, { kind: 'question' }, { tool_name: 'Bash' },
      { secret: true }, { requires_input: true }, { fields: [{ name: 'password' }] }, { questions: [{ question: 'Answer?' }] }, { elicitation: {} },
      { summary: 'Different action' }, { tool_input: { ...f.ix.tool_input, authority: true } }, { tool_input: { id: 'save', confirm: f.ix.summary } },
      { expires_at: new Date(Date.now() - 1000).toISOString() }, { expires_at: 'invalid' }
    ];
    for (const [index, delta] of changes.entries()) f.emit({ ...f.ix, id: 'foreign-' + index, ...delta });
    assert.equal(f.writes().length, 0);
    f.page.snapshot.epoch = 'replaced'; f.emit(); assert.equal(f.writes().length, 0);
    f.page.snapshot.epoch = 'epoch-1'; f.page.snapshot.version = 2; f.emit(); assert.equal(f.writes().length, 0);
  } finally { f.model.dispose(); }
});

test('host gate admission is rechecked after visibility or model ownership changes', async () => {
  let admission;
  const f = confirmedStreamFixture();
  f.repository.call = async (_path, _method, _body, _op, admit) => { admission = admit; return {}; };
  try {
    await f.approve(); f.emit(); assert.equal(admission(), true);
    f.model.active = false; assert.equal(admission(), false);
    f.model.active = true; f.state.generation++; assert.equal(admission(), false);
  } finally { f.model.dispose(); }
});

test('cancelled consent and an unconfirmed pending stream event cannot resolve host permission', async () => {
  const f = confirmedStreamFixture();
  try {
    const pending = f.model.performAction('save', 'save');
    f.model.confirmAction(f.model.confirmationToken, false); await assert.rejects(pending, /cancelled/);
    f.emit(); assert.equal(f.writes().length, 0);
    await f.approve(); for (const event of f.model.events.values()) event.confirmed = false;
    f.emit(); assert.equal(f.writes().length, 0);
  } finally { f.model.dispose(); }
});


test('late hello upgrades a restored route to stream and retires the earlier legacy read', async () => {
  let complete;
  const f = fixtureClient({ request: () => new Promise(resolve => { complete = resolve; }) }), model = createExtensionUI();
  try {
    model.bind(f.client, 'demo', 'main');
    assert.equal(model.stack[0].stream, false);
    f.client.features.push('extension_ui_stream_v1'); model.connectionChanged();
    const request = f.state.sent.at(-1).request;
    assert.equal(request.request, 'open'); assert.equal(model.stack[0].stream, true);
    const view = viewWith({ type: 'text', key: 'stream', text: 'Current stream' });
    model.receive(JSON.stringify({ type: 'extension_ui_stream', manager: 'manager-1', kind: 'snapshot', request_id: request.request_id, snapshot: streamSnapshot(view) }));
    complete(JSON.stringify({ view: viewWith({ type: 'text', key: 'legacy', text: 'Late legacy' }) }));
    await Promise.resolve(); await Promise.resolve();
    assert.equal(model.isStream(), true); assert.equal(model.view.sections[0].items[0].text, 'Current stream'); assert.equal(model.phase, 'ready');
  } finally { model.dispose(); }
});


test('late stream negotiation falling back to an existing legacy view preserves its draft', async () => {
  const view = viewWith({ type: 'field', key: 'note', name: 'note', kind: 'text', value: 'Server note' });
  const f = fixtureClient({ request: async () => JSON.stringify({ view }) }), model = createExtensionUI();
  try {
    model.bind(f.client, 'demo', 'main', {}, view); model.setFieldValue('note', 'Unsent note');
    f.client.features.push('extension_ui_stream_v1'); model.connectionChanged();
    const request = f.state.sent.at(-1).request;
    model.receive(JSON.stringify({ type: 'extension_ui_stream', manager: 'manager-1', kind: 'error', request_id: request.request_id, error: { code: 'negotiation' } }));
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(model.isStream(), false); assert.equal(model.phase, 'ready');
    assert.equal(model.fieldValue('note'), 'Unsent note'); assert.equal(model.stack[0].preferLegacy, true);
  } finally { model.dispose(); }
});

test('an unsolicited server close retires the page before old snapshots or actions can revive it', async()=>{
  const f=fixtureClient({features:['extension_ui_stream_v1']}),model=createExtensionUI();
  const view=viewWith({type:'field',key:'note',name:'note',value:'server'});
  model.bind(f.client,'example','home',{},view,false,()=>{},true);
  const page=model.currentPage();page.stream=true;page.snapshot=streamSnapshot(view);page.view=view;model.phase='ready';model.setFieldValue('note','Retained draft');
  model.receive(JSON.stringify({type:'extension_ui_stream',kind:'closed',session:'another-page',request_id:''}));assert.equal(model.canInteract(),true);
  model.receive(JSON.stringify({type:'extension_ui_stream',kind:'closed',session:'session-1',request_id:''}));
  assert.equal(model.canInteract(),false);assert.equal(model.phase,'failed');assert.equal(model.fieldValue('note'),'Retained draft');
  assert.deepEqual(model.view,{sections:[]});assert.equal(model.viewVersion,0);
  model.receive(JSON.stringify({type:'extension_ui_stream',kind:'snapshot',snapshot:streamSnapshot(view,2)}));assert.equal(model.canInteract(),false);
  model.refresh();const request=f.state.sent.at(-1).request;assert.equal(request.request,'open');
  model.receive(JSON.stringify({type:'extension_ui_stream',kind:'snapshot',request_id:request.request_id,snapshot:{...streamSnapshot(view),session:'fresh-session'}}));
  assert.equal(model.canInteract(),true);assert.equal(model.fieldValue('note'),'Retained draft');model.dispose();
});

test('revoked legacy pages wait for a fresh render and retain only the unsent ordinary draft', async()=>{
  const reads=[];
  const f=fixtureClient({request:()=>new Promise(resolve=>reads.push(resolve))});
  const model=createExtensionUI(),view=viewWith({type:'field',key:'note',name:'note',value:'server'});
  model.bind(f.client,'example','home',{},view,false,()=>{},true);model.setFieldValue('note','Local edit');
  try {
    model.refresh();assert.equal(reads.length,1);
    model.invalidateAuthorization();model.setVisible(false);
    reads.shift()(JSON.stringify({view}));await new Promise(resolve=>setImmediate(resolve));
    assert.deepEqual(model.view,{sections:[]});assert.equal(model.canInteract(),false);
    model.setVisible(true);assert.equal(reads.length,1);
    assert.deepEqual(model.view,{sections:[]});assert.equal(model.canInteract(),false);
    reads.shift()(JSON.stringify({view:{...view,title:'Fresh page'}}));await new Promise(resolve=>setImmediate(resolve));
    assert.equal(model.canInteract(),true);assert.equal(model.view.title,'Fresh page');
    assert.equal(model.fieldValue('note'),'Local edit');
  } finally { model.dispose(); }
});

test('directory revocation closes a known stream once and closes a detached late open',async()=>{
  for(const established of [false,true]){
    const f=fixtureClient({features:['extension_ui_stream_v1']}),model=createExtensionUI();
    model.bind(f.client,'example','home',{},undefined,false,()=>{},true);
    const open=f.state.sent.at(-1).request,view=viewWith({type:'text',key:'text',text:'Old page'});
    try {
    if(established) model.receive(JSON.stringify({type:'extension_ui_stream',kind:'snapshot',request_id:open.request_id,snapshot:streamSnapshot(view)}));
    model.invalidateAuthorization();model.setVisible(false);model.invalidateAuthorization();
    assert.deepEqual(model.view,{sections:[]});
    if(!established){
      const raw=JSON.stringify({type:'extension_ui_stream',kind:'snapshot',request_id:open.request_id,snapshot:streamSnapshot(view)});
      assert.equal(model.detachedOpens.size,1);
      for(const handler of [...f.state.handlers])handler(raw);
      assert.equal(model.detachedOpens.size,0);
    }
    const closes=f.state.sent.filter(frame=>frame.request.request==='close');
    assert.equal(closes.length,1);assert.equal(closes[0].request.session,'session-1');
    assert.equal(model.canInteract(),false);assert.deepEqual(model.view,{sections:[]});
    } finally { for(const key of model.detachedOpens.keys())model.clearDetachedOpen(key);model.dispose(); }
  }
});

test('retired legacy and stream pages cannot expose earlier code context under the same component identity',async()=>{
  for(const streamed of [false,true]){
    const view=viewWith({type:'code',key:'code',path:'file.ts',context:{id:'context'}});
    const f=fixtureClient({features:streamed?['extension_ui_stream_v1']:[],request:async()=>JSON.stringify({view})}),model=createExtensionUI();
    model.bind(f.client,'example','home',{},view,false,()=>{},true);
    const page=model.currentPage();
    if(streamed){page.stream=true;page.snapshot=streamSnapshot(view);}
    const identity=model.presentationKey;
    model.storeLineResult(page,'code','file.ts','new',{path:'file.ts',side:'new',start:1,lines:['Earlier private context']},streamed);
    assert.deepEqual(model.lineResultFor('code').lines,['Earlier private context']);
    model.invalidateAuthorization();model.setVisible(false);
    assert.notEqual(model.presentationKey,identity);assert.deepEqual(model.lineResultFor('code'),{});
    model.setVisible(true);
    if(streamed){const open=f.state.sent.at(-1).request;model.receive(JSON.stringify({type:'extension_ui_stream',kind:'snapshot',request_id:open.request_id,snapshot:{...streamSnapshot(view),session:'new-session'}}));}
    else await new Promise(resolve=>setImmediate(resolve));
    assert.equal(model.canInteract(),true);assert.deepEqual(model.lineResultFor('code'),{});assert.notEqual(model.presentationKey,identity);model.dispose();
  }
});

test('unchanged directory polling does not invalidate a native confirmation waiting longer than five seconds',async(t)=>{
  t.mock.timers.enable({apis:['setTimeout']});
  const {ExtensionNavigation}=await import('../entry/src/main/ets/models/ExtensionNavigation.ets');
  let writes=0;const view=viewWith({type:'button',key:'save',title:'Save',action:{id:'save',confirm:'Save this item?'}});
  const f=fixtureClient({features:['extensions','extension_ui_slots'],call:async(path,method)=>{
    if(method==='POST'){writes++;return {view};}return {ui:[{extension:'example',id:'home',title:'Example',placement:'nav_page'}]};}});
  const directory=new ExtensionNavigation(),model=createExtensionUI();
  t.after(() => directory.dispose());
  directory.bind(f.client);await directory.refresh();
  model.bind(f.client,'example','home',{},view,false,()=>{},true);let published=directory.revision;
  try{
    const result=model.performAction('save','save','press').then(()=>null,error=>error),token=model.confirmationToken;assert.ok(token);
    t.mock.timers.tick(5000);await new Promise(resolve=>setImmediate(resolve));
    // The Index refreshRevision -> ExtensionPage monitor connection, using both actual models.
    if(published!==directory.revision){published=directory.revision;model.refresh();await new Promise(resolve=>setImmediate(resolve));}
    model.confirmAction(token,true);assert.equal(await result,null);assert.equal(writes,1);
  }finally{directory.dispose();model.dispose();}
});

test('a page retired during a write stays inactive while a late receipt settles only its captured outcome',async()=>{
  for(const status of ['accepted','ambiguous']){
    const links=[],f=fixtureClient({features:['extension_ui_stream_v1']}),model=createExtensionUI();
    const view=viewWith({type:'button',key:'save',title:'Save',action:{id:'save'}});
    model.bind(f.client,'example','home',{},view,false,address=>links.push(address),true);
    const page=model.currentPage();page.stream=true;page.snapshot=streamSnapshot(view);page.view=view;model.phase='ready';
    await model.performAction('save','save','press');const request=f.state.sent.at(-1).request;
    model.receive(JSON.stringify({type:'extension_ui_stream',kind:'closed',session:'session-1',request_id:''}));
    assert.equal(model.uncertainEventId,request.interaction.event_id);assert.equal(model.canInteract(),false);
    const receipt={session:'session-1',epoch:'epoch-1',event_id:request.interaction.event_id,status,version:2};
    if(status==='accepted')receipt.result={open_url:'https://example.com/retired'};
    model.receive(JSON.stringify({type:'extension_ui_stream',kind:'receipt',request_id:request.request_id,receipt}));
    assert.equal(model.canInteract(),false);assert.deepEqual(links,[]);
    if(status==='accepted'){assert.equal(model.uncertainEventId,'');assert.equal(model.notice,'extension_ui_action_completed');}
    else assert.equal(model.uncertainEventId,request.interaction.event_id);
    model.dispose();
  }
});

test('a pure stream mount applies normal receipts only after their version is consumed and releases busy',async()=>{
  const links=[],f=fixtureClient({features:['extension_ui_stream_v1']}),model=createExtensionUI();
  const view=viewWith({type:'button',key:'save',title:'Save',action:{id:'save'}});
  model.bind(f.client,'example','home',{},undefined,false,address=>links.push(address),true);
  await Promise.resolve();const open=f.state.sent.at(-1).request;assert.equal(open.request,'open');
  model.receive(JSON.stringify({type:'extension_ui_stream',kind:'snapshot',request_id:open.request_id,snapshot:streamSnapshot(view)}));
  assert.equal(model.canInteract(),true);await model.performAction('save','save','press');const request=f.state.sent.at(-1).request;
  model.receive(JSON.stringify({type:'extension_ui_stream',kind:'receipt',request_id:request.request_id,receipt:{session:'session-1',epoch:'epoch-1',event_id:request.interaction.event_id,status:'accepted',version:2,result:{open_url:'https://example.com/completed'}}}));
  assert.deepEqual(links,[]);assert.equal(model.busy,true);
  model.receive(JSON.stringify({type:'extension_ui_stream',kind:'snapshot',snapshot:streamSnapshot(view,2)}));
  assert.deepEqual(links,['https://example.com/completed']);assert.equal(model.busy,false);assert.equal(model.canInteract(),true);model.dispose();
});

test('manager-drawn Inbox Sources keeps its reserved route, owner and presentation links during navigation', async () => {
  const reads = [], links = [];
  const view = viewWith({ type: 'button', key: 'graph', title: 'Relationships', action: { id: 'open-graph' } });
  const fixture = fixtureClient({
    manager: 'a/b',
    request: async (path, method, body) => {
      reads.push([path, method, JSON.parse(body)]);
      return JSON.stringify({ view });
    },
    call: async () => ({ open_url: 'persona://sources-graph', view }),
  });
  const model = createExtensionUI();
  model.bind(fixture.client, '-subscriptions', 'pages', { assistant: 'Ada', graph: true }, undefined, true, url => links.push(url), true, '', true);
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(reads[0], ['/api/v1/subscriptions/-/ui?manager=a%2Fb', 'POST', { context: { assistant: 'Ada', graph: true, ui_version: 17, unsupported: ['scene', 'map'] }, state: '' }]);
  await model.performAction('graph', 'open-graph');
  assert.deepEqual(links, ['persona://sources-graph']);
  assert.equal(fixture.state.calls[0].path, reads[0][0]);
  assert.equal(fixture.state.calls[0].body.action, 'open-graph');
  model.dispose();
  model.bind(fixture.client, '-subscriptions', 'pages', {}, view, true, url => links.push(url));
  await model.performAction('graph', 'open-graph');
  assert.equal(fixture.state.calls.at(-1).path, '/api/v1/extensions/-subscriptions/-/ui/pages');
  assert.equal(links.length, 1);
  model.dispose();
});

test('subscription setup links accept bounded text on the app-owned route', async () => {
  const { inboxSourcesLink } = await import('../entry/src/main/ets/core/WireCompatibility.ts');
  assert.deepEqual(inboxSourcesLink('jarvis://ask/?text=C%2B%2B%20%E5%A5%BD'), { kind: 'ask', text: 'C++ 好' });
  assert.deepEqual(inboxSourcesLink('persona://sources-graph'), { kind: 'graph', text: '' });
  for (const bad of ['https://ask?text=x', 'persona://ask/other?text=x', 'persona://ask@other?text=x', 'persona://ask?text=%20', 'persona://ask?text=%xy', 'persona://ask?text=' + 'x'.repeat(8001)]) assert.equal(inboxSourcesLink(bad), undefined, bad.slice(0,32));
});

test('source relationships preserve manager ordering, overlapping destinations and the nested settings back path', async () => {
  const { InboxSourcesGraph, InboxSourcesNavigation } = await import('../entry/src/main/ets/models/InboxSources.ets');
  const nav = new InboxSourcesNavigation();
  nav.reset(); const home = nav.current();
  nav.push('', 'Source Relationships', true); const graphPage = nav.current();
  nav.push('object:12', 'Mail');
  nav.setTitle(home.serial, 'A page that is no longer open');
  assert.equal(nav.title, 'Mail');
  assert.equal(nav.back(), true); assert.equal(nav.current().serial, graphPage.serial);
  assert.equal(nav.back(), true); assert.equal(nav.current().serial, home.serial); assert.equal(nav.back(), false);
  const graph = new InboxSourcesGraph();
  graph.data = {
    extensions: [{ id: 'local' }, { id: 'work' }],
    reads: [{ id: 'in', extension: 'local' }, { id: 'sync', extension: 'work' }],
    sources: [{ id: '1', read: 'sync', reading: false, to: ['kb'] }, { id: '2', read: 'in', reading: true, to: ['inbox','kb'] }],
  };
  assert.deepEqual(['all','inbox','kb','idle'].map(filter => graph.count(filter)), [2,1,2,1]);
  assert.deepEqual(graph.groups().map(g => [g.entry.id, g.sources[0].id]), [['local','2'],['work','1']]);
  graph.filter = 'idle';
  assert.deepEqual(graph.groups().map(g => g.entry.id), ['work']);
  graph.clear(); assert.equal(graph.count('all'), 0); assert.equal(graph.filter, 'all');
});

test('the Health rings open only their reserved HTTP form, even when the Hub advertises streaming extensions',async()=>{
  for(const kind of ['water','protein']) {
    const captured=[], f=fixtureClient({features:['extension_ui_stream_v1'],request:async(path,method,raw)=>{
      captured.push([path,method,JSON.parse(raw)]);
      return JSON.stringify({view:{title:kind,sections:[{items:[{type:'text',text:kind}]}]}});
    }});
    const pending=()=>new Promise(resolve=>setImmediate(resolve)),model=createExtensionUI();
    model.bind(f.client,'-health-intake','pages',{locale:'en-US'},undefined,false,()=>{},true,JSON.stringify({kind}),false,true);
    await pending();assert.deepEqual(captured[0],['/api/v1/assistant/health/intake/ui?space=health','POST',{state:JSON.stringify({kind}),context:{locale:'en-US',ui_version:17,unsupported:['scene','map']}}]);assert.equal(model.phase,'ready');
    assert.equal(model.isStream(),false);assert.equal(f.state.sent.length,0);model.dispose();
    const plugin=createExtensionUI();plugin.bind(f.client,'-health-intake','pages',{},undefined,true,()=>{},true,'',false,false);
    await pending();assert.equal(captured.at(-1)[0],'/api/v1/extensions/-health-intake/-/ui/pages');plugin.dispose();
  }
});
