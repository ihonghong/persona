import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { createServer } from 'node:http'
import { appendFileSync, chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, rmSync, symlinkSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { PACKAGES, RpcError, packageHash, readShipped, storeVersion } from '../../runtime-sdk/index.js'
import { startFakeNode, until as waitUntil } from '../../runtime-sdk/testing/fake-node.js'
import { conversationRpc, createDesktopRuntime, extractModelEntries, resolveModel, rpc, findHub } from '../lib/desktop.js'
import { cleanUserText } from '../lib/map.js'

const DESKTOP_ENTRY = fileURLToPath(new URL('../desktop.mjs', import.meta.url))

const desktopWaitCases = [
  ['permission', 'summary', { requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' } },
    { tool_name: 'Bash', tool_input: { command: 'pwd', description: '' } },
    { allow: true }, { runCommand: { confirm: true, proposedCommandLine: 'pwd', submittedCommandLine: 'pwd' } }],
  ['permission', 'rpc', { requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd', cwd: '/workspace/command' }, cwd: '/workspace/step' },
    { cwd: '/workspace/command' }, { allow: true }, { runCommand: { confirm: true, proposedCommandLine: 'pwd', submittedCommandLine: 'pwd' } }],
  ['permission', 'transcript', { requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' }, cwd: '/workspace/step' },
    { cwd: '/workspace/step' }, { allow: true }, { runCommand: { confirm: true, proposedCommandLine: 'pwd', submittedCommandLine: 'pwd' } }],
  ['question', 'rpc', { requestedInteraction: { askQuestion: { questions: [
    { question: 'Which color?', options: [{ id: 'b', text: 'Blue' }] }, { question: 'Which label?' },
  ] } } }, { questions: [
    { question: 'Which color?', multi_select: false, options: [{ label: 'Blue' }] },
    { question: 'Which label?', multi_select: false, options: [] },
  ] }, { answers: { 'Which color?': 'Blue', 'Which label?': 'Example' } },
  { askQuestion: { responses: [{ question: 'Which color?', selectedOptionIds: ['b'] }, { question: 'Which label?', writeInResponse: 'Example' }] } }],
  ['plan', 'transcript', { type: 'PLANNER_RESPONSE', tool_calls: [
    { name: 'write_to_file', args: { ArtifactMetadata: '{"RequestFeedback":true}', CodeContent: 'Review the plan.' } },
  ] }, { plan: 'Review the plan.' }, { approve: true }, { approvalInteraction: { confirm: true } }],
  ['permission', 'rpc', { requestedInteraction: { filePermission: { absolutePathUri: 'file:///example' } } },
    { tool_input: { file_path: 'file:///example' } }, { allow: true }],
]

for (const [kind, source, step, cardFields, reply, nativeReply] of desktopWaitCases) {
  test(`desktop ${kind} from ${source} ${nativeReply ? 'forwards the reply once' : 'withdraws when Desktop answers first'}`, async t => {
    const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-wait-'))
    t.after(() => rmSync(dir, { recursive: true, force: true }))
    const cascadeId = '11111111-2222-4333-8444-555555555555', trajectoryId = 'native-trajectory'
    const session_id = 'desktop-agy-' + cascadeId, stepIndex = 4
    const waiting = { ...step, status: source === 'transcript' ? 'WAITING' : 'CORTEX_STEP_STATUS_WAITING' }
    const node = await startFakeNode(t, { strict: true }), handled = []
    let resolved = false, deferReply, lists = 0
    node.resolve = () => new Promise(resolve => { deferReply = resolve })
    const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, workingPollMs: 35, pollMs: 25,
      discover: async () => ({}), call: async (_, method, params) => {
        if (method === 'GetAllCascadeTrajectories') {
          lists++
          return { trajectorySummaries: { [cascadeId]: { trajectoryId, lastModifiedTime: new Date().toISOString(),
            status: source === 'rpc' && !resolved ? 'CASCADE_RUN_STATUS_RUNNING' : 'CASCADE_RUN_STATUS_IDLE',
            ...(source === 'summary' ? { waitingSteps: resolved ? [] : [{ stepIndex, step: waiting }] } : {}),
          } } }
        }
        if (method === 'GetCascadeTrajectorySteps' && source === 'rpc') return {
          steps: [...Array(stepIndex).fill({}), resolved ? { status: 'CORTEX_STEP_STATUS_DONE' } : waiting],
        }
        if (method === 'HandleCascadeUserInteraction') handled.push(params)
        return {}
      } })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('Desktop session listed', () => node.last('runtime.sessions')?.sessions[0])
    if (source === 'transcript') {
      const folder = join(dir, 'brain', cascadeId, '.system_generated', 'logs')
      mkdirSync(folder, { recursive: true })
      await node.peer.call('session.watch', { session_id })
      writeFileSync(join(folder, 'transcript.jsonl'), JSON.stringify({ step_index: stepIndex, ...waiting }) + '\n')
    }
    await waitUntil('one pending card', () => deferReply)
    assert.equal(node.last('runtime.sessions').sessions[0].status, 'blocked')
    const card = node.asked[0], listed = lists
    assert.deepEqual([card.kind, card.session_id], [kind, session_id])
    if (step.runCommand && !step.runCommand.cwd && !step.cwd) assert.equal(Object.hasOwn(card, 'cwd'), false)
    for (const [key, value] of Object.entries(cardFields)) assert.deepEqual(card[key], value)
    await waitUntil('Desktop polled with card pending', () => lists >= listed + 2)
    assert.equal(node.asked.length, 1)
    if (nativeReply) {
      deferReply(reply)
      await waitUntil('Desktop received the response', () => handled.length)
      assert.deepEqual(handled, [{ cascadeId, interaction: { trajectoryId, stepIndex, ...nativeReply } }])
    } else {
      resolved = true
      await waitUntil('card withdrawn', () => node.last('interaction.cancel')?.id === card.id)
      deferReply(reply)
      await waitUntil('session idle again', () => node.last('runtime.sessions').sessions[0].status === 'idle')
      assert.deepEqual(handled, [])
    }
  })
}

for (const failure of ['ECONNREFUSED', 'HTTP 500']) {
  test(`desktop interaction delivery recovers from ${failure}`, async t => {
    const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-delivery-'))
    t.after(() => rmSync(dir, { recursive: true, force: true }))
    const id = '11111111-2222-4333-8444-555555555555', deliveries = [], replies = [], decided = new Set()
    const node = await startFakeNode(t)
    let discoveries = 0, polls = 0
    node.resolve = card => {
      assert.ok(!decided.has(card.id), 'the node must accept each new card ID')
      return new Promise(resolve => replies.push(reply => { decided.add(card.id); resolve(reply) }))
    }
    const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, workingPollMs: 25,
      hubCacheMs: 60000, discover: async () => ({ generation: ++discoveries }),
      call: async (hub, method, params) => {
        if (method === 'GetAllCascadeTrajectories') {
          polls++
          return { trajectorySummaries: { [id]: { trajectoryId: id, waitingSteps: [
            { stepIndex: 4, step: { status: 'WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' } } },
          ] } } }
        }
        if (method === 'HandleCascadeUserInteraction') {
          deliveries.push({ generation: hub.generation, params })
          if (deliveries.length === 1) throw Object.assign(new Error(failure), { code: failure })
        }
        return {}
      } })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('initial card', () => replies.length === 1)
    replies[0]({ allow: true })
    if (failure === 'HTTP 500') {
      await waitUntil('failed delivery is re-asked', () => replies.length === 2)
      assert.notEqual(node.asked[0].id, node.asked[1].id)
      assert.match(node.asked[0].id, /-1$/)
      assert.equal(node.asked[1].id, node.asked[0].id.replace(/-1$/, '-2'))
      replies[1]({ allow: true })
    }
    await waitUntil('delivery retried', () => deliveries.length === 2)
    assert.deepEqual(deliveries.map(row => row.generation), failure === 'ECONNREFUSED' ? [1, 2] : [1, 1])
    assert.deepEqual(deliveries[0].params, deliveries[1].params)
    const settled = polls
    await waitUntil('polls after successful delivery', () => polls >= settled + 2)
    assert.equal(node.asked.length, failure === 'ECONNREFUSED' ? 1 : 2)
  })
}

test('desktop reads the active hub directory unless a directory was explicit', async t => {
  const root = mkdtempSync(join(tmpdir(), 'desktop-agy-data-')), primary = join(root, 'primary'), ide = join(root, 'ide')
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const id = '11111111-2222-4333-8444-555555555555', session_id = 'desktop-agy-' + id
  for (const [base, model] of [[primary, 'pro'], [ide, 'flash']]) {
    const folder = join(base, 'brain', id, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    writeFileSync(join(base, 'settings.json'), JSON.stringify({ model }))
    writeFileSync(join(folder, 'transcript.jsonl'), JSON.stringify({ step_index: 0, type: 'USER_INPUT', content: model }) + '\n')
    const db = new DatabaseSync(join(base, 'conversation_summaries.db'))
    db.exec(`CREATE TABLE conversation_summaries (conversation_id TEXT, status TEXT, not_fully_idle INTEGER,
      killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT, parent_conversation_id TEXT)`)
    db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, 1, ?, ?, ?, ?)').run(id, 'IDLE', '', '[]', '', base === ide ? 'parent' : null)
    db.close()
  }
  for (const dir of [undefined, primary]) {
    const node = await startFakeNode(t)
    let active = ide
    const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0,
      discover: async () => ({ dir: active }), call: async (_, method) => method === 'GetAllCascadeTrajectories'
        ? { trajectorySummaries: { [id]: { lastModifiedTime: new Date().toISOString() } } } : {} })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('session inventory', () => node.last('runtime.sessions')?.sessions.length)
    for (active of [ide, primary, ide]) {
      const expected = dir || active, model = expected === ide ? 'flash' : 'pro'
      const catalog = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
      assert.equal(catalog.models.find(row => row.default).id, model)
      assert.equal((await node.peer.call('session.items', { session_id })).items[0].text, model)
      const lists = node.all('runtime.sessions').length
      runtime.sessionsChanged(0)
      await waitUntil('updated inventory', () => node.all('runtime.sessions').length > lists)
      assert.equal(!!node.last('runtime.sessions').sessions[0].agent_introduced, expected === ide)
    }
    runtime.stop()
  }
})

test('desktop reloads cached models when the hub port or directory changes', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-catalog-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t), loads = []
  const hubs = [
    { dir, httpPort: 12345, model: 'pro' },
    { dir, httpPort: 12346, model: 'flash' },
    { dir: join(dir, 'ide'), httpPort: 12346, model: 'flash_lite' },
  ]
  let active = hubs[0]
  const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0,
    discover: async () => active, call: async () => ({ trajectorySummaries: {} }),
    discoverModels: async hub => { loads.push(hub.model); return { models: [{ id: hub.model }] } },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  for (active of hubs) {
    const catalog = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop' })
    assert.deepEqual(catalog.models.map(model => model.id), [active.model])
    const loaded = loads.length
    assert.deepEqual(await node.peer.call('launchers.models', { launcher: 'antigravity-desktop' }), catalog)
    assert.equal(loads.length, loaded, 'unchanged hubs keep their cached catalog')
  }
  assert.deepEqual(loads, hubs.map(hub => hub.model))
})

test('desktop findHub selects newest live hub, breaks mtime ties by port, and skips dead processes or ports', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-multi-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  mkdirSync(join(dir, 'daemon'))
  const servers = [createServer(), createServer()]
  for (const server of servers) {
    await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
    t.after(() => new Promise(resolve => server.close(resolve)))
  }
  const [low, high] = servers.map(server => server.address().port).sort((a, b) => a - b)
  const writeHub = (port, time, pid = process.pid) => {
    const path = join(dir, 'daemon', `hub_${port}.json`)
    writeFileSync(path, JSON.stringify({ pid, httpPort: port, csrfToken: 'tok' }), { mode: 0o600 })
    utimesSync(path, time, time)
  }
  writeHub(low, 2000)
  writeHub(high, 1000)
  assert.equal((await findHub(dir)).httpPort, low)
  assert.equal((await findHub(dir)).dir, dir)
  writeHub(high, 2000)
  assert.equal((await findHub(dir)).httpPort, high)
  const kill = process.kill.bind(process), deadPid = 2147483647
  t.mock.method(process, 'kill', (pid, signal) => {
    if (pid === deadPid) throw Object.assign(new Error('dead'), { code: 'ESRCH' })
    assert.equal(signal, 0)
    return kill(pid, signal)
  })
  writeHub(high, 3000, deadPid)
  assert.equal((await findHub(dir)).httpPort, low)
  t.mock.method(process, 'kill', () => { throw Object.assign(new Error('permission'), { code: 'EPERM' }) })
  assert.equal((await findHub(dir)).httpPort, high)
  const highServer = servers.find(server => server.address().port === high)
  await new Promise(resolve => highServer.close(resolve))
  assert.equal((await findHub(dir)).httpPort, low)
})

test('desktop findHub discovers antigravity-ide with omitted dir and scopes all explicit directories', async t => {
  const home = mkdtempSync(join(tmpdir(), 'desktop-agy-ide-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const server = createServer()
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => new Promise(resolve => server.close(resolve)))
  const port = server.address().port
  const dir = join(home, '.gemini', 'antigravity'), ide = join(home, '.gemini', 'antigravity-ide')
  const writeHub = (base, token, time) => {
    mkdirSync(join(base, 'daemon'), { recursive: true })
    const path = join(base, 'daemon', `hub_${port}.json`)
    writeFileSync(path, JSON.stringify({ pid: process.pid, httpPort: port, csrfToken: token }), { mode: 0o600 })
    utimesSync(path, time, time)
  }
  const discover = () => JSON.parse(execFileSync(process.execPath, ['--input-type=module', '-e', `
    import { findHub } from ${JSON.stringify(new URL('../lib/desktop.js', import.meta.url).href)};
    const results = [];
    for (const dir of [undefined, ${JSON.stringify(dir)}, ${JSON.stringify(ide)}, ${JSON.stringify(join(home, 'custom'))}]) results.push((await findHub(dir))?.csrfToken ?? null);
    console.log(JSON.stringify(results));
  `], { env: { ...process.env, HOME: home, USERPROFILE: home }, encoding: 'utf8', timeout: 5000 }))
  writeHub(ide, 'ide', 1000)
  assert.deepEqual(discover(), ['ide', null, 'ide', null])
  writeHub(dir, 'desktop', 2000)
  assert.deepEqual(discover(), ['desktop', 'desktop', 'ide', null])
  writeHub(ide, 'ide', 3000)
  assert.deepEqual(discover(), ['ide', 'desktop', 'ide', null])
})

test('desktop initializes first message for empty trajectory sessions without ConversationService', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-empty-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '66666666-7777-4888-8999-aaaaaaaaaaaa', sent = []
  let index = -1
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({ dir, socketPath: node.path, defaultModel: 'pro', workingPollMs: 0,
    discover: async () => ({}), call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: { [id]: { stepCount: 0, lastUserInputStepIndex: index } } }
      if (method === 'GetCascadeTrajectorySteps') return { steps: [{ systemMessage: {} }] }
      if (method === 'SendUserCascadeMessage') sent.push(params)
      return {}
    } })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  for (index of [-1, undefined, 0]) {
    await node.peer.call('session.send', { session_id: 'desktop-agy-' + id, text: 'First message' })
    assert.deepEqual(sent.at(-1).cascadeConfig, { plannerConfig: { requestedModel: { model: 'pro' } } })
  }
})

test('desktop attaches to existing sessions, follows transcripts, and routes only their controls', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const key = '11111111-2222-4333-8444-555555555555'
  const session_id = 'desktop-agy-' + key
  const folder = join(dir, 'brain', key, '.system_generated', 'logs')
  mkdirSync(folder, { recursive: true })
  const file = join(folder, 'transcript.jsonl')
  writeFileSync(file, JSON.stringify({ step_index: 0, type: 'USER_INPUT', content: 'hi' }) + '\n')
  const node = await startFakeNode(t)
  const calls = []
  const cascadeConfig = { plannerConfig: { planModel: "test-model" } }
  const runtime = createDesktopRuntime({ dir, socketPath: node.path, discover: async () => ({}),
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: { [key]: {
        summary: 'test session', lastModifiedTime: new Date().toISOString(), stepCount: 1,
      } } }
      if (method === 'GetCascadeTrajectorySteps') return { steps: [{ userInput: { userConfig: cascadeConfig } }] }
      calls.push({ method, params })
      return {}
    } })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  const until = async fn => {
    for (let i = 0; i < 100 && !fn(); i++) await delay(25)
    assert.ok(fn())
  }
  await until(() => node.last('runtime.sessions'))
  assert.equal(node.last('runtime.sessions').sessions[0].session_id, session_id)
  const read = await node.peer.call('session.items', { session_id })
  assert.equal(read.items[0].text, 'hi')
  await node.peer.call('session.watch', { session_id })
  appendFileSync(file, [
    { step_index: 1, type: 'PLANNER_RESPONSE', content: 'hello' },
    { step_index: 2, type: 'GENERIC', content: 'captured', media: [{ mime_type: 'image/png', uri: 'capture.png' }] },
  ].map((step) => JSON.stringify(step)).join('\n') + '\n')
  await until(() => node.last('session.items'))
  assert.deepEqual(node.last('session.items').items.map((item) => item.kind), ['text', 'tool_result'])
  assert.deepEqual((await node.peer.call('session.items', { session_id })).items.map((item) => item.kind), ['text', 'text', 'tool_result'])
  await node.peer.call('session.send', { session_id, text: 'next', client_msg_id: 'one' })
  await node.peer.call('session.send', { session_id, text: 'next', client_msg_id: 'one' })
  await node.peer.call('session.interrupt', { session_id })
  await assert.rejects(node.peer.call('session.send', { session_id: 'agy-' + key, text: 'wrong' }), { code: 'not_found' })
  assert.deepEqual(calls, [
    { method: 'SendUserCascadeMessage', params: { cascadeId: key, items: [{ text: 'next' }], cascadeConfig, clientMessageId: 'one' } },
    { method: 'CancelCascadeInvocation', params: { cascadeId: key } },
  ])
})

test('desktop creates new conversations via ConversationService, selects models, and sends follow-ups', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-start-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const createdId = '22222222-3333-4444-8555-666666666666'
  const emptyId = '33333333-4444-4555-8666-777777777777'
  const convCalls = []
  const lsCalls = []
  const conversations = new Map()
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method, params) => {
      convCalls.push({ method, params })
      if (method === 'ListModels') {
        return {
          models: [
            { id: 'gemini-4-neon-high', displayName: 'Gemini 4 Neon (High)', default: true },
            { id: 'gemini-4-neon-low', displayName: 'Gemini 4 Neon (Low)' },
            { id: 'pro', displayName: 'Antigravity Pro (Auto)' },
          ],
        }
      }
      if (method === 'CreateConversation') {
        const id = params.prompt?.length ? createdId : emptyId
        const conv = {
          id,
          metadata: { createTime: '2026-11-25T10:00:00.000Z', tags: params.tags || [] },
          annotations: params.title ? { title: params.title } : {},
          state: { runState: params.prompt?.length ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: '2026-11-25T10:00:00.000Z' },
        }
        conversations.set(id, conv)
        return { conversation: conv }
      }
      if (method === 'ListConversations') {
        return { conversations: [...conversations.values()].filter(c => !c.annotations?.archived) }
      }
      if (method === 'GetConversation') {
        const found = conversations.get(params.conversationId)
        if (!found) throw new Error('not found')
        return { conversation: found }
      }
      return {}
    },
    call: async (_, method, params) => {
      lsCalls.push({ method, params })
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: {} }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  assert.equal(node.hello.runtime, 'antigravity-desktop')
  assert.equal(node.hello.launcher, 'antigravity-desktop')
  assert.equal(node.hello.caps.start, true)
  assert.equal(node.hello.caps.models, true)
  assert.equal(node.hello.caps.rename, true)
  assert.equal(node.hello.caps.archive, true)

  const catalog = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
  assert.equal(catalog.agent, 'antigravity-desktop')
  assert.deepEqual(catalog.models, [
    { id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)', default: true, efforts: ['low', 'high'], default_effort: 'high' },
    { id: 'gemini-4-neon-low', name: 'Gemini 4 Neon (Low)', default: false, efforts: ['low', 'high'], default_effort: 'low' },
    { id: 'pro', name: 'Antigravity Pro (Auto)', default: false, efforts: [] },
  ])
  assert.equal(node.last('runtime.launchers').launchers[0].model, 'gemini-4-neon-high')

  // Start with prompt, workspace cwd, context, explicit model + effort override, and client_msg_id.
  const started = await node.peer.call('session.start', {
    cwd: '/workspace/project-a',
    prompt: 'Summarize the changes',
    context: 'Branch: main',
    model: 'Gemini 4 Neon (High)',
    effort: 'low',
    title: 'Desktop review',
    client_msg_id: 'start-msg-1',
  })
  assert.equal(started.session.session_id, 'desktop-agy-' + createdId)
  assert.equal(started.session.model, 'gemini-4-neon-low')
  assert.equal(started.session.status, 'working')
  assert.equal(started.session.cwd, '/workspace/project-a')
  assert.equal(started.session.started_by_persona, true)
  assert.equal(started.session.launcher, 'antigravity-desktop')

  const createCall = convCalls.find(c => c.method === 'CreateConversation')
  assert.equal(createCall.params.model, 'gemini-4-neon-low')
  assert.equal(createCall.params.title, 'Desktop review')
  assert.deepEqual(createCall.params.tags, ['persona'])
  assert.match(createCall.params.prompt[0].text, /Working directory: \/workspace\/project-a/)
  assert.match(createCall.params.prompt[0].text, /Branch: main/)
  assert.match(createCall.params.prompt[0].text, /Summarize the changes$/)

  // Verify exported transcript attaches recorded client_msg_id and strips context blocks.
  const logsDir = join(dir, 'brain', createdId, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  writeFileSync(join(logsDir, 'transcript.jsonl'), JSON.stringify({
    step_index: 0,
    type: 'USER_INPUT',
    source: 'USER_EXPLICIT',
    content: createCall.params.prompt[0].text,
  }) + '\n')
  const items = await node.peer.call('session.items', { session_id: started.session.session_id })
  assert.equal(items.items[0].text, 'Summarize the changes')
  assert.equal(items.items[0].client_msg_id, 'start-msg-1')

  // Start idle session without prompt and initialize its first send with the selected model.
  const idle = await node.peer.call('session.start', { cwd: '/workspace/home', model: 'pro', effort: 'high' })
  assert.equal(idle.session.session_id, 'desktop-agy-' + emptyId)
  assert.equal(idle.session.model, 'pro')
  assert.equal(idle.session.status, 'idle')
  const emptyCreate = convCalls.filter(c => c.method === 'CreateConversation')[1]
  assert.equal(emptyCreate.params.prompt, undefined)
  assert.equal(emptyCreate.params.model, 'pro')

  await node.peer.call('session.send', { session_id: idle.session.session_id, text: 'First follow-up', client_msg_id: 'follow-1' })
  const sendCall = lsCalls.find(c => c.method === 'SendUserCascadeMessage')
  assert.deepEqual(sendCall.params, {
    cascadeId: emptyId,
    items: [{ text: 'First follow-up' }],
    cascadeConfig: { plannerConfig: { requestedModel: { model: 'pro' } } },
    clientMessageId: 'follow-1',
  })

  // Inline images support the runtime wire MIME and aliases; paths become escaped local file URIs.
  const images = [{ mime: 'image/jpeg', data: 'aGVsbG8=' }, { mime_type: 'image/webp', data: 'd29ybGQ=' }, { mimeType: 'image/png', path: '/workspace/photo #1.png' }]
  const media = [{ media: { mimeType: 'image/jpeg', inlineData: 'aGVsbG8=' } }, { media: { mimeType: 'image/webp', inlineData: 'd29ybGQ=' } }, { media: { mimeType: 'image/png', uri: 'file:///workspace/photo%20%231.png' } }]
  await node.peer.call('session.send', { session_id: idle.session.session_id, text: 'Describe these', images })
  assert.deepEqual(lsCalls.filter(c => c.method === 'SendUserCascadeMessage').at(-1).params.items, [{ text: 'Describe these' }, ...media])
  await node.peer.call('session.send', { session_id: idle.session.session_id, images })
  assert.deepEqual(lsCalls.filter(c => c.method === 'SendUserCascadeMessage').at(-1).params.items, media)
  const imageStart = await node.peer.call('session.start', { cwd: '/workspace/home', images, model: 'pro' })
  assert.equal(imageStart.session.status, 'working')
  assert.deepEqual(convCalls.filter(c => c.method === 'CreateConversation').at(-1).params.prompt, media)
  await node.peer.call('session.start', { prompt: 'Describe these', images, model: 'pro' })
  assert.deepEqual(convCalls.filter(c => c.method === 'CreateConversation').at(-1).params.prompt, [{ text: 'Describe these' }, ...media])
})

test('desktop supports rename, reversible archive/unarchive, settled interrupt, and probe filtering', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-life-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const activeId = '44444444-5555-4666-8777-888888888888'
  const probeId = '55555555-6666-4777-8888-999999999999'
  const sessionId = 'desktop-agy-' + activeId
  const convState = new Map([
    [activeId, {
      id: activeId,
      metadata: { createTime: new Date().toISOString(), tags: ['persona'] },
      annotations: { title: 'Initial Title', archived: false },
      state: { runState: 'RUN_STATE_RUNNING', updateTime: new Date().toISOString() },
    }],
    [probeId, {
      id: probeId,
      metadata: { createTime: new Date().toISOString(), tags: ['persona-probe'] },
      annotations: { title: 'Probe' },
      state: { runState: 'RUN_STATE_IDLE', updateTime: new Date().toISOString() },
    }],
  ])
  let cancelCount = 0
  let getPollsAfterCancel = 0
  const updates = []
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    interruptPollMs: 10,
    interruptTimeoutMs: 500,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        return { conversations: [...convState.values()].filter(c => !c.annotations?.archived) }
      }
      if (method === 'GetConversation') {
        const entry = convState.get(params.conversationId)
        if (!entry) throw new Error('missing')
        if (cancelCount > 0 && ++getPollsAfterCancel >= 2) entry.state.runState = 'RUN_STATE_IDLE'
        // Exercise top-level { state } response shape (in addition to { conversation }).
        return { state: entry.state }
      }
      if (method === 'UpdateConversation') {
        updates.push(params)
        const entry = convState.get(params.conversationId)
        entry.annotations = { ...entry.annotations, ...params.annotations }
        return {}
      }
      return {}
    },
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: {} }
      if (method === 'CancelCascadeInvocation') {
        cancelCount++
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('active session listed without probe', () => {
    const list = node.last('runtime.sessions')?.sessions
    return list?.length === 1 && list[0].session_id === sessionId && list[0].title === 'Initial Title' && list[0].status === 'working'
  })

  // Interrupt settles once GetConversation reports RUN_STATE_IDLE.
  const interrupted = await node.peer.call('session.interrupt', { session_id: sessionId })
  assert.deepEqual(interrupted, { ok: true, settled: true })
  assert.equal(cancelCount, 1)

  // Rename updates annotations and reflected session title.
  await node.peer.call('session.rename', { session_id: sessionId, title: 'Renamed Session' })
  await waitUntil('renamed title pushed', () => node.last('runtime.sessions')?.sessions?.[0]?.title === 'Renamed Session')

  // Archive hides the conversation cleanly; unarchive restores it.
  await node.peer.call('session.archive', { session_id: sessionId })
  await waitUntil('archived session removed', () => node.last('runtime.sessions')?.sessions?.length === 0)

  await node.peer.call('session.unarchive', { session_id: sessionId })
  await waitUntil('unarchived session restored', () => node.last('runtime.sessions')?.sessions?.[0]?.session_id === sessionId)

  assert.deepEqual(updates, [
    { conversationId: activeId, annotations: { title: 'Renamed Session' } },
    { conversationId: activeId, annotations: { archived: true } },
    { conversationId: activeId, annotations: { archived: false } },
  ])
})

test('desktop falls back to GetCascadeModelConfigData, settings, transcripts, and aliases cleanly', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-models-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  writeFileSync(join(dir, 'settings.json'), JSON.stringify({ model: 'gemini-4-neon-high' }))
  const observedId = '66666666-7777-4888-8999-aaaaaaaaaaaa'
  const logsDir = join(dir, 'brain', observedId, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  writeFileSync(join(logsDir, 'transcript.jsonl'), JSON.stringify({
    step_index: 0,
    type: 'PLANNER_RESPONSE',
    status: 'DONE',
    model: 'claude-opus-5-5-high',
    content: 'Done.',
  }) + '\n')

  const node = await startFakeNode(t)
  let configDataResponse = {
    clientModelConfigs: [
      { label: 'Opaque', modelOrAlias: { model: 'MODEL_PLACEHOLDER_M99' } },
    ],
  }
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method) => {
      if (method === 'ListModels') throw new Error('HTTP 404')
      if (method === 'ListConversations') {
        return {
          conversations: [{
            id: observedId,
            metadata: { createTime: new Date().toISOString() },
            state: { runState: 'RUN_STATE_IDLE', updateTime: new Date().toISOString() },
          }],
        }
      }
      return {}
    },
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: {} }
      if (method === 'GetCascadeModelConfigData') return configDataResponse
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('observed session listed with done status', () =>
    node.last('runtime.sessions')?.sessions?.[0]?.status === 'done' &&
    node.last('runtime.sessions')?.sessions?.[0]?.model === 'claude-opus-5-5-high')

  // Opaque MODEL_PLACEHOLDER_* entries are ignored; fallback uses settings + observed transcript models + auto aliases.
  const fallback = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
  assert.deepEqual(fallback.models.map(m => m.id), ['gemini-4-neon-high', 'claude-opus-5-5-high', 'pro', 'flash', 'flash_lite'])
  assert.equal(fallback.models[0].default, true)

  // When GetCascadeModelConfigData exposes real model IDs, discovery uses them and honors its default override.
  configDataResponse = {
    clientModelConfigs: [
      { label: 'Gemini 4 Neon (High)', modelOrAlias: { alias: 'gemini-4-neon-high' } },
      { label: 'Gemini 4 Neon (Medium)', modelOrAlias: { alias: 'gemini-4-neon-medium' } },
    ],
    defaultOverrideModelConfig: { modelOrAlias: { alias: 'gemini-4-neon-medium' } },
  }
  const refreshed = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
  assert.deepEqual(refreshed.models, [
    { id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)', default: false, efforts: ['medium', 'high'], default_effort: 'high' },
    { id: 'gemini-4-neon-medium', name: 'Gemini 4 Neon (Medium)', default: true, efforts: ['medium', 'high'], default_effort: 'medium' },
  ])
})

test('desktop HTTP RPC clients send expected Connect and LanguageServer headers and retry hub restarts', async t => {
  const seen = []
  const server = createServer((req, res) => {
    const chunks = []
    req.on('data', chunk => chunks.push(chunk))
    req.on('end', () => {
      const body = JSON.parse(Buffer.concat(chunks).toString('utf8') || '{}')
      seen.push({ url: req.url, headers: req.headers, body })
      if (req.url.endsWith('/FailMethod')) {
        res.writeHead(400, { 'content-type': 'application/json' })
        res.end(JSON.stringify({ message: 'invalid request' }))
        return
      }
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ ok: true, method: req.url }))
    })
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => server.close())
  const { port } = server.address()
  const hub = { httpPort: port, csrfToken: 'test-csrf-token' }

  const convRes = await conversationRpc(hub, 'CreateConversation', { model: 'pro', tags: ['persona'] })
  assert.equal(convRes.ok, true)
  const lsRes = await rpc(hub, 'GetAllCascadeTrajectories', {})
  assert.equal(lsRes.ok, true)
  await assert.rejects(conversationRpc(hub, 'FailMethod', {}), /HTTP 400: invalid request/)

  assert.equal(seen[0].url, '/product.v1.ConversationService/CreateConversation')
  assert.equal(seen[0].headers['connect-protocol-version'], '1')
  assert.equal(seen[0].headers['x-antigravity-csrf-token'], 'test-csrf-token')
  assert.deepEqual(seen[0].body, { model: 'pro', tags: ['persona'] })
  assert.equal(seen[1].url, '/exa.language_server_pb.LanguageServerService/GetAllCascadeTrajectories')
  assert.equal(seen[1].headers['x-codeium-csrf-token'], 'test-csrf-token')

  // Verify hub rediscovery retry on ECONNREFUSED.
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-retry-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  let discoverCalls = 0
  const freshId = '77777777-8888-4999-8aaa-bbbbbbbbbbbb'
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    hubCacheMs: 60000,
    workingPollMs: 0,
    discover: async () => ({ httpPort: ++discoverCalls === 1 ? 1 : 2, csrfToken: 'tok' }),
    conversationCall: async (target, method) => {
      if (method === 'ListConversations') return { conversations: [] }
      if (method === 'CreateConversation') {
        if (target.httpPort === 1) throw Object.assign(new Error('refused'), { code: 'ECONNREFUSED' })
        return { conversation: { id: freshId, state: { runState: 'RUN_STATE_IDLE' } } }
      }
      return {}
    },
    call: async () => ({ trajectorySummaries: {} }),
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  const started = await node.peer.call('session.start', { model: 'pro' })
  assert.equal(started.session.session_id, 'desktop-agy-' + freshId)
  assert.equal(discoverCalls, 2)
})

test('extractModelEntries and resolveModel handle aliases, effort levels, and invalid options', () => {
  const { entries, defaultId } = extractModelEntries({
    clientModelConfigs: [
      { label: 'Skip Enum', modelOrAlias: { model: 'MODEL_PLACEHOLDER_M1' } },
      { label: 'Gemini 4 Neon (High)', modelOrAlias: { alias: 'gemini-4-neon-high' } },
      { label: 'Gemini 4 Neon (Low)', modelOrAlias: { alias: 'gemini-4-neon-low' } },
    ],
    defaultOverrideModelConfig: { modelOrAlias: { alias: 'gemini-4-neon-low' } },
  })
  assert.deepEqual(entries, [
    { id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)' },
    { id: 'gemini-4-neon-low', name: 'Gemini 4 Neon (Low)' },
  ])
  assert.equal(defaultId, 'gemini-4-neon-low')

  const catalog = [
    { id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)', default: true },
    { id: 'gemini-4-neon-low', name: 'Gemini 4 Neon (Low)', default: false },
    { id: 'pro', name: 'Antigravity Pro (Auto)', default: false },
  ]
  assert.equal(resolveModel('gemini-4-neon-high', 'low', catalog), 'gemini-4-neon-low')
  assert.equal(resolveModel('gemini-4-neon', 'low', catalog), 'gemini-4-neon-low')
  assert.equal(resolveModel('pro', 'high', catalog), 'pro')
  assert.equal(resolveModel('', '', catalog), 'gemini-4-neon-high')
  assert.equal(resolveModel('custom-model', '', catalog), 'custom-model')

  assert.throws(() => createDesktopRuntime({ runtime: 'bad id' }), /Unsupported Antigravity desktop runtime id/)
  assert.throws(() => createDesktopRuntime({ launcher: '1bad' }), /Unsupported Antigravity desktop launcher name/)
})

test('desktop handles offline hub, paginated listing, unsettled interrupt, and invalid CreateConversation responses', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-edge-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const page1Id = '88888888-9999-4aaa-8bbb-cccccccccccc'
  const page2Id = '99999999-aaaa-4bbb-8ccc-dddddddddddd'
  let online = false
  const updates = []
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    interruptPollMs: 5,
    interruptTimeoutMs: 25,
    discover: async () => (online ? { httpPort: 12345, csrfToken: 'tok' } : undefined),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        if (!params.pageToken) {
          return {
            conversations: [{
              id: page1Id,
              metadata: { createTime: new Date().toISOString() },
              annotations: { title: 'Page 1' },
              state: { runState: 'RUN_STATE_RUNNING', updateTime: new Date().toISOString() },
            }],
            nextPageToken: 'p2',
          }
        }
        return {
          conversations: [{
            id: page2Id,
            metadata: { createTime: new Date().toISOString() },
            annotations: { title: 'Page 2' },
            state: { runState: 'RUN_STATE_IDLE', updateTime: new Date().toISOString() },
          }],
        }
      }
      if (method === 'CreateConversation') return { conversation: { id: 'not-a-uuid' } }
      if (method === 'GetConversation') {
        if (params.conversationId === page1Id) return { conversation: { id: page1Id, state: { runState: 'RUN_STATE_RUNNING' } } }
        throw new Error('missing')
      }
      if (method === 'UpdateConversation') {
        updates.push(params)
        return {}
      }
      return {}
    },
    call: async () => ({ trajectorySummaries: {} }),
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('offline yields empty list', () => Array.isArray(node.last('runtime.sessions')?.sessions) && node.last('runtime.sessions').sessions.length === 0)
  await assert.rejects(node.peer.call('session.start', { prompt: 'hi' }), /Antigravity Desktop is offline/)
  await assert.rejects(node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true }), /Antigravity Desktop is offline/)

  online = true
  await runtime.pushNow()
  await waitUntil('both pages listed', () => node.last('runtime.sessions')?.sessions?.length === 2)
  assert.deepEqual(
    node.last('runtime.sessions').sessions.map(s => s.session_id).sort(),
    ['desktop-agy-' + page1Id, 'desktop-agy-' + page2Id].sort(),
  )

  await assert.rejects(node.peer.call('session.start', { model: 'pro' }), /returned no conversation ID/)
  await assert.rejects(
    node.peer.call('session.send', { session_id: 'desktop-agy-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee', text: 'hi' }),
    { code: 'not_found' },
  )

  // Blank rename is a clean no-op.
  await node.peer.call('session.rename', { session_id: 'desktop-agy-' + page1Id, title: '   ' })
  assert.equal(updates.length, 0)

  // Interrupt that stays running past deadline resolves without settled: true.
  const interrupted = await node.peer.call('session.interrupt', { session_id: 'desktop-agy-' + page1Id })
  assert.deepEqual(interrupted, { ok: true })
})

test('desktop.mjs CLI forwards runtime, launcher, display-name, and model flags and exits cleanly on SIGTERM', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-cli-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const child = spawn(process.execPath, [
    DESKTOP_ENTRY,
    '--socket', node.path,
    '--desktop-dir', dir,
    '--runtime', 'antigravity-desktop-alt',
    '--launcher', 'antigravity-desktop-alt',
    '--display-name', 'Desktop Alt',
    '--model', 'pro',
  ], { stdio: ['ignore', 'pipe', 'pipe'] })
  t.after(async () => {
    if (child.exitCode === null) {
      child.kill('SIGTERM')
      await new Promise(resolve => child.once('exit', resolve))
    }
  })

  await node.ready
  assert.equal(node.hello.runtime, 'antigravity-desktop-alt')
  assert.equal(node.hello.launcher, 'antigravity-desktop-alt')
  assert.equal(node.hello.launcher_model, 'pro')
  assert.equal(node.hello.name, 'Desktop Alt')
  assert.equal(node.hello.caps.start, true)
  assert.equal(node.hello.caps.models, true)
  assert.equal(node.hello.caps.archive, true)

  child.kill('SIGTERM')
  const [code] = await new Promise(resolve => child.once('exit', (...args) => resolve(args)))
  assert.equal(code, 0)
})

test('desktop merges trajectory-only sessions when ListConversations returns empty or omits them, while keeping archived/probe rows excluded', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-merge-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const legacyId = 'aaaaaaaa-1111-4222-8333-444444444444'
  const probeId = 'bbbbbbbb-1111-4222-8333-444444444444'
  const archivedId = 'cccccccc-1111-4222-8333-444444444444'
  const legacySession = 'desktop-agy-' + legacyId
  const nowIso = new Date().toISOString()
  const cascadeConfig = { plannerConfig: { planModel: 'gemini-4-neon-high' } }
  const sent = []
  let conversations = []
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method) => {
      if (method === 'ListConversations') return { conversations }
      return {}
    },
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [legacyId]: {
              summary: 'Desktop UI conversation',
              lastModifiedTime: nowIso,
              stepCount: 2,
              workspaces: [{ workspaceFolderAbsoluteUri: 'file:///workspace/desktop-repo' }],
            },
            [probeId]: { summary: 'Probe trajectory', lastModifiedTime: nowIso, stepCount: 1 },
            [archivedId]: { summary: 'Archived trajectory', lastModifiedTime: nowIso, stepCount: 1 },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        return { steps: [{ userInput: { userConfig: cascadeConfig } }] }
      }
      if (method === 'SendUserCascadeMessage') {
        sent.push(params)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // Case 1: ListConversations returns [] while trajectories are non-empty.
  await waitUntil('trajectory sessions merged when ListConversations is empty', () =>
    node.last('runtime.sessions')?.sessions?.some(s => s.session_id === legacySession))
  const row = node.last('runtime.sessions').sessions.find(s => s.session_id === legacySession)
  assert.equal(row.title, 'Desktop UI conversation')
  assert.equal(row.cwd, '/workspace/desktop-repo')

  // Existing Desktop-UI session remains attachable and sendable with its cascadeConfig.
  await node.peer.call('session.send', { session_id: legacySession, text: 'hello legacy', client_msg_id: 'legacy-1' })
  assert.deepEqual(sent, [
    { cascadeId: legacyId, items: [{ text: 'hello legacy' }], cascadeConfig, clientMessageId: 'legacy-1' },
  ])

  // Case 2: Probe and archived rows returned by ListConversations are excluded even if still in trajectories.
  conversations = [
    { id: probeId, metadata: { tags: ['persona-probe'], createTime: nowIso }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } },
    { id: archivedId, annotations: { archived: true }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } },
  ]
  await runtime.pushNow()
  await waitUntil('probe and archived rows filtered while legacy trajectory remains', () => {
    const ids = node.last('runtime.sessions')?.sessions?.map(s => s.session_id) || []
    return ids.length === 1 && ids[0] === legacySession
  })

  // Case 3: Archiving legacySession keeps it hidden even though it stays in trajectorySummaries; unarchiving restores it.
  await node.peer.call('session.archive', { session_id: legacySession })
  await waitUntil('archived trajectory session hidden', () => node.last('runtime.sessions')?.sessions?.length === 0)
  await node.peer.call('session.unarchive', { session_id: legacySession })
  await waitUntil('unarchived trajectory session restored', () =>
    node.last('runtime.sessions')?.sessions?.length === 1 &&
    node.last('runtime.sessions').sessions[0].session_id === legacySession)
})

test('desktop list never reports the Go zero space timestamp that V8 parses as 2001', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-zero-time-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const zeroId = 'dddddddd-1111-4222-8333-555555555555'
  const zeroSession = 'desktop-agy-' + zeroId
  // The exact value conversation_summaries.db / trajectory records carry for a 0-step session:
  // a space (not T) separator and an explicit offset. V8 Date.parse maps it to 2001-01-01.
  const zeroSpace = '0001-01-01 00:00:00+00:00'
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 25,
    workingPollMs: 0,
    refreshMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method) => method === 'ListConversations' ? { conversations: [] } : {},
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [zeroId]: {
              summary: 'Zero-time empty trajectory',
              lastModifiedTime: zeroSpace,
              status: 'CASCADE_RUN_STATUS_RUNNING',
              stepCount: 0,
            },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('zero-time running trajectory listed', () =>
    node.last('runtime.sessions')?.sessions?.some(s => s.session_id === zeroSession))
  const row = node.last('runtime.sessions').sessions.find(s => s.session_id === zeroSession)
  assert.ok(row, 'the running zero-time trajectory must stay listed (pinned active)')
  // The raw space zero string must never reach the wire as updated_at; with no real time source the
  // field is omitted and the Go node stamps ingestion time (or a normalized recent ISO is sent).
  assert.ok(row.updated_at === undefined || row.updated_at === null || Date.parse(row.updated_at) >= Date.UTC(2026, 0, 1),
    `zero timestamp leaked as updated_at=${JSON.stringify(row.updated_at)} (parsed ${Date.parse(row.updated_at)})`)
  assert.notEqual(row.updated_at, zeroSpace)
  assert.notEqual(row.updated_at, '2001-01-01T00:00:00.000Z')
})

test('desktop list falls through a zero-space lastModifiedTime to a valid createdTime', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-zero-fallback-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const fallbackId = 'eeeeeeee-1111-4222-8333-666666666666'
  const fallbackSession = 'desktop-agy-' + fallbackId
  const createdIso = '2026-12-01T00:05:00.000Z'
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 25,
    workingPollMs: 0,
    refreshMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method) => method === 'ListConversations' ? { conversations: [] } : {},
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [fallbackId]: {
              summary: 'Zero modified but valid created',
              // Non-empty Go zero time: a plain || chain would short-circuit here and drop createdTime.
              lastModifiedTime: '0001-01-01 00:00:00+00:00',
              createdTime: createdIso,
              status: 'CASCADE_RUN_STATUS_RUNNING',
              stepCount: 1,
            },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('fallback trajectory listed', () =>
    node.last('runtime.sessions')?.sessions?.some(s => s.session_id === fallbackSession))
  const row = node.last('runtime.sessions').sessions.find(s => s.session_id === fallbackSession)
  assert.ok(row, 'the trajectory must stay listed')
  // The invalid zero lastModifiedTime must not short-circuit the priority chain: the valid createdTime wins.
  assert.equal(row.updated_at, createdIso)
  assert.notEqual(row.updated_at, '0001-01-01 00:00:00+00:00')
  assert.ok(Date.parse(row.updated_at) > Date.UTC(2026, 0, 1), `fallback time too old: ${row.updated_at}`)
})

test('desktop findHub skips symlinked and null-JSON hub files, postJson rejects non-object/oversized replies, and send wraps context cleanly', async t => {
  // 1. postJson rejects null/primitive JSON and oversized (>16 MiB) responses cleanly once.
  const rpcServer = createServer((req, res) => {
    if (req.url?.endsWith('/NullResp')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end('null')
      return
    }
    if (req.url?.endsWith('/PrimitiveResp')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end('42')
      return
    }
    if (req.url?.endsWith('/ArrayResp')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify([{ id: 'model-a', name: 'Model A' }]))
      return
    }
    if (req.url?.endsWith('/TruncatedResp')) {
      res.writeHead(200, { 'content-type': 'application/json', 'content-length': '100' })
      res.write('{"partial":')
      setTimeout(() => req.socket.destroy(), 5)
      return
    }
    if (req.url?.endsWith('/HugeResp')) {
      res.writeHead(200, { 'content-type': 'application/json' })
      const chunk = Buffer.alloc(1024 * 1024, 'a')
      for (let i = 0; i < 18; i++) {
        if (res.destroyed) break
        res.write(chunk)
      }
      res.end()
      return
    }
    if (req.url?.endsWith('/ListConversations')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ conversations: [] }))
      return
    }
    if (req.url?.endsWith('/GetAllCascadeTrajectories')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ trajectorySummaries: {} }))
      return
    }
    res.writeHead(200, { 'content-type': 'application/json' }).end('{}')
  })
  await new Promise(resolve => rpcServer.listen(0, '127.0.0.1', resolve))
  t.after(() => new Promise(resolve => rpcServer.close(resolve)))
  const port = rpcServer.address().port
  const hub = { httpPort: port, csrfToken: 'tok-valid' }

  await assert.rejects(rpc(hub, 'NullResp', {}), /returned non-object JSON/)
  await assert.rejects(rpc(hub, 'PrimitiveResp', {}), /returned non-object JSON/)
  await assert.rejects(rpc(hub, 'HugeResp', {}), /Desktop RPC response is too large/)
  await assert.rejects(rpc(hub, 'TruncatedResp', {}), /response truncated|aborted|socket hang up|ECONNRESET/i)
  assert.deepEqual(await conversationRpc(hub, 'ArrayResp', {}), [{ id: 'model-a', name: 'Model A' }])

  // 2. Default discover (findHub) skips a symlink hub file (ELOOP), a JSON `null` hub file, and a hub directory (EISDIR), and finds the live hub.
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-findhub-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const daemonDir = join(dir, 'daemon')
  mkdirSync(daemonDir, { recursive: true })
  const dummyTarget = join(dir, 'outside.json')
  writeFileSync(dummyTarget, '{}', { mode: 0o600 })
  symlinkSync(dummyTarget, join(daemonDir, 'hub_1.json'))
  writeFileSync(join(daemonDir, 'hub_2.json'), 'null', { mode: 0o600 })
  mkdirSync(join(daemonDir, 'hub_3.json'))
  const validHubPath = join(daemonDir, `hub_${port}.json`)
  writeFileSync(validHubPath, JSON.stringify({ pid: process.pid, httpPort: port, csrfToken: 'tok-valid' }), { mode: 0o600 })
  chmodSync(validHubPath, 0o600)

  const nodeFind = await startFakeNode(t)
  const rtFind = createDesktopRuntime({ dir, socketPath: nodeFind.path, workingPollMs: 0 })
  t.after(() => rtFind.stop())
  await rtFind.start()
  await nodeFind.ready
  await waitUntil('default findHub discovers live hub despite symlink and null-JSON files', () =>
    Array.isArray(nodeFind.last('runtime.sessions')?.sessions))

  // 3. send() wraps params.context with persona-context envelope (ignoring whitespace-only context) so cleanUserText & client_msg_id match.
  const key = '22222222-3333-4444-8555-666666666666'
  const sid = 'desktop-agy-' + key
  const logsDir = join(dir, 'brain', key, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const transcriptPath = join(logsDir, 'transcript.jsonl')
  writeFileSync(transcriptPath, '')
  const sentPayloads = []
  const nodeSend = await startFakeNode(t)
  const rtSend = createDesktopRuntime({
    dir,
    socketPath: nodeSend.path,
    workingPollMs: 0,
    discover: async () => hub,
    conversationCall: async () => ({ conversations: [] }),
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') {
        return { trajectorySummaries: { [key]: { summary: 'ctx test', lastModifiedTime: new Date().toISOString(), stepCount: 0 } } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        return { steps: [{ userInput: { userConfig: { plannerConfig: { planModel: 'pro' } } } }] }
      }
      if (method === 'SendUserCascadeMessage') {
        sentPayloads.push(params)
        return {}
      }
      return {}
    },
  })
  t.after(() => rtSend.stop())
  await rtSend.start()
  await nodeSend.ready

  await nodeSend.peer.call('session.send', { session_id: sid, context: '   \n  ', text: 'plain msg', client_msg_id: 'cid-1' })
  assert.equal(sentPayloads[0].items[0].text, 'plain msg')
  writeFileSync(
    transcriptPath,
    JSON.stringify({ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'plain msg' }) + '\n',
  )

  await nodeSend.peer.call('session.send', { session_id: sid, context: 'Branch: main', text: 'check diff', client_msg_id: 'cid-2' })
  const wrapped = sentPayloads[1].items[0].text
  assert.match(wrapped, /^Content of persona-context:\/\/\/snapshot\.txt:\n<persona-context>\nBranch: main\n<\/persona-context>\n\ncheck diff$/)
  assert.equal(cleanUserText(wrapped), 'check diff')

  // Transcript readback matches recorded client_msg_id because cleanUserText strips the wrapped context.
  appendFileSync(
    transcriptPath,
    JSON.stringify({ step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: wrapped }) + '\n',
  )
  const pageRes = await nodeSend.peer.call('session.items', { session_id: sid })
  assert.equal(pageRes.items[0].client_msg_id, 'cid-1')
  assert.equal(pageRes.items[1].text, 'check diff')
  assert.equal(pageRes.items[1].client_msg_id, 'cid-2')

  // Two <persona-context> blocks with middle text and lowercase context headers must still be wrapped in an outer envelope
  // so cleanUserText strips all context cleanly without leaking middle text into the user prompt.
  const twoBlockCtx = '<persona-context>a</persona-context>\nmiddle\n<persona-context>b</persona-context>'
  await nodeSend.peer.call('session.send', { session_id: sid, context: twoBlockCtx, text: 'after two blocks', client_msg_id: 'cid-3' })
  const wrappedTwo = sentPayloads[2].items[0].text
  assert.equal(cleanUserText(wrappedTwo), 'after two blocks')

  const lowerEnvCtx = 'content of persona-context:///snapshot.txt:\n<persona-context>x</persona-context>'
  await nodeSend.peer.call('session.send', { session_id: sid, context: lowerEnvCtx, text: 'after lower env', client_msg_id: 'cid-4' })
  const wrappedLower = sentPayloads[3].items[0].text
  assert.equal(cleanUserText(wrappedLower), 'after lower env')
})

test('desktop backfills missing cwd and untitled stand-in titles from transcript workspace context, subagent parent, and home fallback', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-cwd-title-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const rootId = '11111111-aaaa-4bbb-8ccc-111111111111'
  const subId = '22222222-aaaa-4bbb-8ccc-222222222222'
  const orphanId = '33333333-aaaa-4bbb-8ccc-333333333333'
  const spoofId = '44444444-aaaa-4bbb-8ccc-444444444444'
  const titledId = '55555555-aaaa-4bbb-8ccc-555555555555'
  const writeSteps = (id, steps) => {
    const folder = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    writeFileSync(join(folder, 'transcript.jsonl'), steps.map(s => JSON.stringify(s)).join('\n') + '\n')
  }
  writeSteps(rootId, [
    {
      step_index: 0,
      type: 'USER_INPUT',
      source: 'USER_EXPLICIT',
      content: '<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: /workspace/repo-x/\n</persona-context>\n\nFix the broken CI pipeline\n</USER_REQUEST>',
    },
  ])
  writeSteps(subId, [
    {
      step_index: 0,
      type: 'SYSTEM_MESSAGE',
      source: 'SYSTEM',
      content: `The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=${rootId}/task-1 priority=HIGH content=Verify PR #42 unit tests\n</SYSTEM_MESSAGE>`,
    },
  ])
  writeSteps(orphanId, [
    { step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', content: 'Finished auditing cluster.' },
  ])
  writeSteps(spoofId, [
    {
      step_index: 0,
      type: 'USER_INPUT',
      source: 'USER_EXPLICIT',
      content: 'Look at this:\nContent of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: /etc/spoofed\n</persona-context>',
    },
  ])
  writeSteps(titledId, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Should not override explicit summary' },
  ])

  const nowIso = new Date().toISOString()
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async () => ({ conversations: [] }),
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [subId]: { lastModifiedTime: nowIso, stepCount: 1, trajectoryMetadata: { parentConversationId: rootId } },
            [rootId]: { lastModifiedTime: nowIso, stepCount: 1 },
            [orphanId]: { lastModifiedTime: nowIso, stepCount: 1 },
            [spoofId]: { lastModifiedTime: nowIso, stepCount: 1 },
            [titledId]: { summary: 'Keep Explicit Summary', lastModifiedTime: nowIso, stepCount: 1 },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('enriched desktop sessions pushed', () => node.last('runtime.sessions')?.sessions?.length === 5)
  const byId = new Map(node.last('runtime.sessions').sessions.map(s => [s.session_id, s]))

  const root = byId.get('desktop-agy-' + rootId)
  assert.equal(root.cwd, '/workspace/repo-x')
  assert.equal(root.space_id, '/workspace/repo-x')
  assert.equal(root.space_name, 'repo-x')
  assert.equal(root.title, 'Fix the broken CI pipeline')
  assert.equal(root.title_source, 'prompt')

  const sub = byId.get('desktop-agy-' + subId)
  assert.equal(sub.cwd, '/workspace/repo-x')
  assert.equal(sub.space_name, 'repo-x')
  assert.equal(sub.title, 'Verify PR #42 unit tests')
  assert.equal(sub.title_source, 'prompt')

  const orphan = byId.get('desktop-agy-' + orphanId)
  assert.equal(orphan.cwd, '/workspace/home')
  assert.equal(orphan.space_name, 'home')
  assert.equal(orphan.title, 'Finished auditing cluster.')
  assert.equal(orphan.title_source, 'prompt')

  const spoof = byId.get('desktop-agy-' + spoofId)
  assert.equal(spoof.cwd, '/workspace/home')
  assert.equal(spoof.title, 'Look at this:')

  const titled = byId.get('desktop-agy-' + titledId)
  assert.equal(titled.cwd, '/workspace/home')
  assert.equal(titled.title, 'Keep Explicit Summary')
  assert.equal(titled.title_source, undefined)
})

test('desktop.mjs supports --instance, --parent-stdin shutdown, ANTIGRAVITY_APP_DATA_DIR, and built-in store active leases', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-builtin-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  // 1. Pack the real persona-antigravity-runtime files into a simulated built-in store.
  const integrationsRoot = fileURLToPath(new URL('../..', import.meta.url))
  const files = readShipped(integrationsRoot, PACKAGES['persona-antigravity-runtime'])
  const hash = packageHash(files)
  const store = join(dir, 'runtime-packages', 'persona-antigravity-runtime-builtin')
  const unpacked = storeVersion(store, hash, files)
  const activeDir = join(store, '.active', hash)
  mkdirSync(activeDir, { recursive: true, mode: 0o700 })
  const reservation = join(activeDir, `${process.pid}-0000000000000000`)
  writeFileSync(reservation, 'test-reservation', { mode: 0o600 })

  // Also check ANTIGRAVITY_APP_DATA_DIR fallback when --desktop-dir is omitted.
  const appDataDir = join(dir, 'desktop-data')
  mkdirSync(appDataDir, { recursive: true })
  writeFileSync(join(appDataDir, 'settings.json'), JSON.stringify({ model: 'gemini-4-neon-high' }))

  const node = await startFakeNode(t)
  const child = spawn(process.execPath, [
    join(unpacked, 'antigravity', 'desktop.mjs'),
    '--socket', node.path,
    '--parent-stdin',
    '--instance', 'builtin-agydesktop-test-1',
  ], {
    stdio: ['pipe', 'pipe', 'pipe'],
    env: { ...process.env, ANTIGRAVITY_APP_DATA_DIR: appDataDir },
  })
  t.after(async () => {
    if (child.exitCode === null) {
      child.kill('SIGTERM')
      await new Promise(resolve => child.once('exit', resolve))
    }
  })

  await node.ready
  assert.equal(node.hello.runtime, 'antigravity-desktop')
  assert.equal(node.hello.agent, 'antigravity-desktop')
  assert.equal(node.hello.instance, 'builtin-agydesktop-test-1')
  assert.equal(node.hello.launcher_model, 'gemini-4-neon-high')

  // Built-in desktop.mjs registers its own active lease and clears the parent's startup reservation.
  assert.equal(existsSync(reservation), false)
  const leases = readdirSync(activeDir)
  assert.ok(leases.some(name => name.startsWith(`${child.pid}-`)), `expected child lease in ${JSON.stringify(leases)}`)

  // Closing parent stdin shuts down desktop.mjs cleanly and releases its active lease.
  child.stdin.end()
  const [code] = await new Promise(resolve => child.once('exit', (...args) => resolve(args)))
  assert.equal(code, 0)
  const remaining = existsSync(activeDir) ? readdirSync(activeDir) : []
  assert.equal(remaining.some(name => name.startsWith(`${child.pid}-`)), false)
})

test('desktop history changes when transcript_full.jsonl replaces compact fallback and clears 48KB assistant reply truncation', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-full-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const key = '44444444-5555-4666-8777-888888888888'
  const session_id = 'desktop-agy-' + key
  const folder = join(dir, 'brain', key, '.system_generated', 'logs')
  mkdirSync(folder, { recursive: true })
  const compactFile = join(folder, 'transcript.jsonl')
  const fullFile = join(folder, 'transcript_full.jsonl')
  const mediumReply = '中文段落与代码块。\n'.repeat(1600).trim() // >24 KiB, <=48 KiB
  writeFileSync(compactFile, [
    { step_index: 0, type: 'USER_INPUT', created_at: '2026-12-03T10:00:00Z', content: 'hi' },
    { step_index: 1, type: 'PLANNER_RESPONSE', created_at: '2026-12-03T10:00:01Z', status: 'DONE', content: 'compact\n<truncated 30000 bytes>' },
  ].map((s) => JSON.stringify(s)).join('\n') + '\n')

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 50,
    discover: async () => ({}),
    call: async (_, method) => method === 'GetAllCascadeTrajectories' ? { trajectorySummaries: { [key]: { lastModifiedTime: '2026-12-03T10:00:02Z', stepCount: 2 } } } : {},
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const first = await node.peer.call('session.items', { session_id })
  assert.match(first.history, /:compact$/)
  assert.match(first.items[1].text, /<truncated 30000 bytes>/)

  await node.peer.call('session.watch', { session_id })
  writeFileSync(fullFile, [
    { step_index: 0, type: 'USER_INPUT', created_at: '2026-12-03T10:00:00Z', content: 'hi' },
    { step_index: 1, type: 'PLANNER_RESPONSE', created_at: '2026-12-03T10:00:01Z', status: 'DONE', content: mediumReply },
  ].map((s) => JSON.stringify(s)).join('\n') + '\n')

  await waitUntil('full history pushed', () => node.last('session.items')?.from_seq === 0 && !node.last('session.items')?.history?.endsWith(':compact'))
  const second = await node.peer.call('session.items', { session_id })
  assert.doesNotMatch(second.history, /:compact$/)
  assert.notEqual(second.history, first.history)
  assert.equal(second.items[1].text, mediumReply)
  assert.equal(second.items[1].full_size, undefined)
})

test('desktop pre-filters before reading transcripts, uses compact list reads, invalidates itemsCache on client_msg_id, and stops idle watch list spam', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-perf-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const makeUuid = n => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`
  const now = Date.now()
  const oldTime = new Date(now - 20 * 86400_000)
  const settledTime = new Date(now - 5_000)
  const trajs = {}
  const hotId = makeUuid(1)
  const oldActiveId = makeUuid(200)
  const oldInactiveId = makeUuid(201)

  const writeTranscript = (id, file, steps, mtime) => {
    const folder = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    const p = join(folder, file)
    writeFileSync(p, steps.map(s => JSON.stringify(s)).join('\n') + '\n')
    utimesSync(p, mtime, mtime)
    return p
  }

  // 85 recent idle sessions; hotId has distinct compact vs full transcripts.
  for (let i = 1; i <= 85; i++) {
    const id = makeUuid(i)
    trajs[id] = { summary: `Recent ${i}`, lastModifiedTime: new Date(now - i * 1000).toISOString(), stepCount: 2 }
    writeTranscript(id, 'transcript.jsonl', [
      { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: `Prompt ${i}` },
      { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', model: i === 1 ? 'model-recent-1' : undefined, content: i === 1 ? 'compact-list-reply' : `Reply ${i}` },
    ], settledTime)
  }
  writeTranscript(hotId, 'transcript_full.jsonl', [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Prompt 1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', model: 'model-recent-1', content: 'full-only-reply' },
  ], settledTime)

  // Old (>14 days) active session must stay pinned; old inactive session must be pre-filtered without reading its transcript.
  trajs[oldActiveId] = { summary: 'Old Active', status: 'CASCADE_RUN_STATUS_RUNNING', lastModifiedTime: oldTime.toISOString(), stepCount: 1 }
  trajs[oldInactiveId] = { summary: 'Old Inactive', lastModifiedTime: oldTime.toISOString(), stepCount: 1 }
  writeTranscript(oldInactiveId, 'transcript.jsonl', [
    { step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', model: 'should-never-be-read-old-model', content: 'old' },
  ], oldTime)

  let listCalls = 0
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    pollMs: 25,
    watchIdleMaxMs: 60,
    discover: async () => ({}),
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        listCalls++
        return { trajectorySummaries: trajs }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        return { steps: [{ userInput: { userConfig: { plannerConfig: { planModel: 'model-recent-1' } } } }] }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('initial desktop inventory pushed', () => node.last('runtime.sessions')?.sessions?.length > 0)
  const sessions = node.last('runtime.sessions').sessions
  assert.equal(sessions.length, 80, 'recent cap keeps total listed sessions bounded to 80')
  assert.ok(sessions.some(s => s.session_id === 'desktop-agy-' + oldActiveId), 'old active session stays pinned')
  assert.equal(sessions.some(s => s.session_id === 'desktop-agy-' + oldInactiveId), false, 'old inactive session excluded')

  // listSessions uses compact transcript.jsonl, never reading transcript_full.jsonl or old inactive transcripts.
  const hotRow = sessions.find(s => s.session_id === 'desktop-agy-' + hotId)
  assert.equal(hotRow.last_text, 'compact-list-reply')
  const catalog = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
  assert.equal(catalog.models.some(m => m.id === 'should-never-be-read-old-model'), false, 'pre-filtered old transcript was never read')

  // On-demand session.items reads transcript_full.jsonl and invalidates cache when recordClientMsgId bumps clientMsgKey.
  const hotSid = 'desktop-agy-' + hotId
  const firstItems = await node.peer.call('session.items', { session_id: hotSid })
  assert.equal(firstItems.items[1].text, 'full-only-reply')
  const secondItems = await node.peer.call('session.items', { session_id: hotSid })
  assert.deepEqual(secondItems, firstItems)

  // Watching an idle session does not spam GetAllCascadeTrajectories every pollMs.
  await node.peer.call('session.watch', { session_id: hotSid })
  await waitUntil('watch triggered initial refresh', () => listCalls >= 2)
  const stableCount = listCalls
  await delay(140)
  assert.equal(listCalls, stableCount, 'idle watch does not keep calling sessionsChanged/listSessions')

  // Sending with a client_msg_id bumps clientMsgKey and appending transcript pushes via watch.
  await node.peer.call('session.send', { session_id: hotSid, text: 'Follow up', client_msg_id: 'cid-cache-1' })
  appendFileSync(
    join(dir, 'brain', hotId, '.system_generated', 'logs', 'transcript_full.jsonl'),
    JSON.stringify({ step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Follow up' }) + '\n',
  )
  await waitUntil('watch pushed appended step with client_msg_id', () =>
    node.last('session.items')?.items?.some(it => it.client_msg_id === 'cid-cache-1'))
  const afterSendItems = await node.peer.call('session.items', { session_id: hotSid })
  assert.equal(afterSendItems.items.at(-1).client_msg_id, 'cid-cache-1')
})

test('desktop refreshWaiting tails large trajectories with PROD_UI verbosity and send falls back on >16 MiB RPC responses', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-large-rpc-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const waitId = '11111111-bbbb-4ccc-8ddd-111111111111'
  const fallbackId = '22222222-bbbb-4ccc-8ddd-222222222222'
  const trajectoryId = 'large-traj-1'
  const logsB = join(dir, 'brain', fallbackId, '.system_generated', 'logs')
  mkdirSync(logsB, { recursive: true })
  writeFileSync(join(logsB, 'transcript.jsonl'), JSON.stringify({
    step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', model: 'claude-opus-5-5-high', content: 'Done',
  }) + '\n')

  const stepCalls = []
  const handled = []
  const sent = []
  let failSendSteps = false
  const cachedConfig = { plannerConfig: { planModel: 'gemini-4-neon-high' } }
  const cachedAgentSpec = { name: 'custom-spec' }
  const node = await startFakeNode(t, { strict: true })
  node.resolve = () => ({ allow: true })

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    discover: async () => ({}),
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [waitId]: {
              trajectoryId,
              status: 'CASCADE_RUN_STATUS_RUNNING',
              stepCount: 2000,
              lastUserInputStepIndex: 1950,
              lastModifiedTime: new Date().toISOString(),
            },
            [fallbackId]: {
              trajectoryId: fallbackId,
              status: 'CASCADE_RUN_STATUS_IDLE',
              stepCount: 3000,
              lastUserInputStepIndex: 2900,
              lastModifiedTime: new Date().toISOString(),
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        stepCalls.push(params)
        if (params.cascadeId === waitId && params.stepOffset === 1984) {
          const tail = Array.from({ length: 16 }, () => ({ status: 'CORTEX_STEP_STATUS_DONE' }))
          tail[14] = {
            status: 'CORTEX_STEP_STATUS_WAITING',
            requestedInteraction: { runCommand: {} },
            runCommand: { commandLine: 'echo tail' },
          }
          return { steps: tail }
        }
        if (params.cascadeId === waitId && params.stepOffset === 1950) {
          if (failSendSteps) throw new Error('Desktop RPC response is too large')
          return { steps: [{ userInput: { userConfig: cachedConfig, userAgentSpec: cachedAgentSpec } }] }
        }
        if (params.cascadeId === fallbackId) {
          throw new Error('Desktop RPC response is too large')
        }
        return { steps: [] }
      }
      if (method === 'HandleCascadeUserInteraction') {
        handled.push(params)
        return {}
      }
      if (method === 'SendUserCascadeMessage') {
        sent.push(params)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('tail waiting interaction handled with offset-adjusted stepIndex', () => handled.length === 1)
  const waitStepCall = stepCalls.find(c => c.cascadeId === waitId && c.stepOffset === 1984)
  assert.deepEqual(waitStepCall, {
    cascadeId: waitId,
    stepOffset: 1984,
    trajectoryVerbosity: 'CLIENT_TRAJECTORY_VERBOSITY_PROD_UI',
  })
  assert.equal(stepCalls.some(c => c.stepOffset === 0), false, 'refreshWaiting never requests stepOffset 0 on a 2000-step trajectory')
  assert.deepEqual(handled[0], {
    cascadeId: waitId,
    interaction: {
      trajectoryId,
      stepIndex: 1998,
      runCommand: { confirm: true, proposedCommandLine: 'echo tail', submittedCommandLine: 'echo tail' },
    },
  })

  // First send succeeds with PROD_UI verbosity and caches userConfig + customAgentSpec.
  await node.peer.call('session.send', { session_id: 'desktop-agy-' + waitId, text: 'first' })
  assert.deepEqual(stepCalls.at(-1), {
    cascadeId: waitId,
    stepOffset: 1950,
    trajectoryVerbosity: 'CLIENT_TRAJECTORY_VERBOSITY_PROD_UI',
  })
  assert.deepEqual(sent[0], {
    cascadeId: waitId,
    items: [{ text: 'first' }],
    cascadeConfig: cachedConfig,
    customAgentSpec: cachedAgentSpec,
  })

  // Second send hits >16 MiB response error and reuses cached userConfig + customAgentSpec.
  failSendSteps = true
  await node.peer.call('session.send', { session_id: 'desktop-agy-' + waitId, text: 'second' })
  assert.deepEqual(sent[1], {
    cascadeId: waitId,
    items: [{ text: 'second' }],
    cascadeConfig: cachedConfig,
    customAgentSpec: cachedAgentSpec,
  })

  // Uncached session hitting >16 MiB falls back to transcript model config rather than failing or omitting cascadeConfig.
  await node.peer.call('session.send', { session_id: 'desktop-agy-' + fallbackId, text: 'fallback' })
  assert.deepEqual(sent[2], {
    cascadeId: fallbackId,
    items: [{ text: 'fallback' }],
    cascadeConfig: { plannerConfig: { requestedModel: { model: 'claude-opus-5-5-high' } } },
  })
})

test('desktop start and send accept null or omitted images, and resolveModel accepts a null catalog', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-null-images-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const createdIds = [
    'aaaaaaaa-1111-4222-8333-444444444444',
    'bbbbbbbb-1111-4222-8333-444444444444',
    'cccccccc-1111-4222-8333-444444444444',
  ]
  let createIndex = 0
  const convCalls = []
  const sent = []
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 42100, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      convCalls.push({ method, params })
      if (method === 'ListConversations') return { conversations: [] }
      if (method === 'ListModels') return { models: [{ id: 'pro', displayName: 'Pro', default: true }] }
      if (method === 'CreateConversation') {
        const id = createdIds[createIndex++]
        return { conversation: { id, metadata: { createTime: '2026-12-05T00:00:00Z' } } }
      }
      if (method === 'GetConversation') return { conversation: { id: params.conversationId } }
      return {}
    },
    call: async (_hub, method, params) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: {} }
      if (method === 'SendUserCascadeMessage') {
        sent.push(params)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const startedNull = await node.peer.call('session.start', {
    cwd: '/workspace/home',
    prompt: 'Hello with null images',
    images: null,
    model: 'pro',
  })
  assert.equal(startedNull.session.session_id, 'desktop-agy-' + createdIds[0])
  assert.deepEqual(convCalls.filter(c => c.method === 'CreateConversation')[0].params.prompt, [{ text: 'Hello with null images' }])

  const startedOmitted = await node.peer.call('session.start', {
    cwd: '/workspace/home',
    prompt: 'Hello without images',
    model: 'pro',
  })
  assert.equal(startedOmitted.session.session_id, 'desktop-agy-' + createdIds[1])
  assert.deepEqual(convCalls.filter(c => c.method === 'CreateConversation')[1].params.prompt, [{ text: 'Hello without images' }])

  const startedIdleNull = await node.peer.call('session.start', {
    cwd: '/workspace/home',
    images: null,
    model: 'pro',
  })
  assert.equal(startedIdleNull.session.status, 'idle')
  assert.equal(convCalls.filter(c => c.method === 'CreateConversation')[2].params.prompt, undefined)

  await node.peer.call('session.send', {
    session_id: startedNull.session.session_id,
    text: 'Follow-up with null images',
    images: null,
  })
  await node.peer.call('session.send', {
    session_id: startedNull.session.session_id,
    text: 'Follow-up without images',
  })
  assert.deepEqual(sent.map(p => p.items), [
    [{ text: 'Follow-up with null images' }],
    [{ text: 'Follow-up without images' }],
  ])

  assert.equal(resolveModel('pro', 'high', null), 'pro')
})

test('desktop excludes trajectories archived directly in Antigravity Desktop when ListConversations(includeArchived:false) omits them', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-downstream-archive-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const activeId = 'aaaaaaaa-2222-4222-8333-444444444444'
  const archivedId = 'bbbbbbbb-2222-4222-8333-444444444444'
  const nowIso = new Date().toISOString()
  let archived = true
  let getConvCalls = 0
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        const list = [
          { id: activeId, annotations: { title: 'Active chat', archived: false }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } },
        ]
        if (!archived) {
          list.push({ id: archivedId, annotations: { title: 'Restored chat', archived: false }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } })
        }
        return { conversations: list }
      }
      if (method === 'GetConversation' && params?.conversationId === archivedId) {
        getConvCalls++
        return { conversation: { id: archivedId, annotations: { title: 'Archived in Desktop', archived } } }
      }
      return {}
    },
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [activeId]: { summary: 'Active chat', lastModifiedTime: nowIso, stepCount: 2 },
            [archivedId]: { summary: 'Archived in Desktop', lastModifiedTime: nowIso, stepCount: 2 },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('archived trajectory excluded via GetConversation', () => {
    const ids = node.last('runtime.sessions')?.sessions?.map(s => s.session_id) || []
    return ids.length === 1 && ids[0] === 'desktop-agy-' + activeId
  })
  const callsAfterFirstPoll = getConvCalls
  assert.ok(callsAfterFirstPoll >= 1, 'expected GetConversation check for omitted trajectory')

  // Repeated poll with unchanged trajectory stamp reuses the negative cache without re-querying GetConversation.
  await runtime.pushNow()
  assert.equal(getConvCalls, callsAfterFirstPoll)

  // Unarchiving in Antigravity Desktop brings it back via ListConversations and clears the exclusion cache.
  archived = false
  await runtime.pushNow()
  await waitUntil('unarchived conversation restored', () => {
    const ids = node.last('runtime.sessions')?.sessions?.map(s => s.session_id) || []
    return ids.includes('desktop-agy-' + activeId) && ids.includes('desktop-agy-' + archivedId)
  })
})

test('desktop reports and clears host_pids, verifies Turn-1/archived sessions, and resolves unique live tool calls fail-closed', async t => {
  const { createHash } = await import('node:crypto')
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-vouch-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const node = await startFakeNode(t)
  const convA = '11111111-2222-4333-8444-555555555551'
  const convB = '22222222-3333-4444-8555-666666666662'
  const convTurn1 = '33333333-4444-4555-8666-777777777773'
  const nowIso = new Date().toISOString()

  let currentHub = { pid: 5100, httpPort: 51234, csrfToken: 'tok' }
  let archivedA = false
  let listHasTurn1 = false
  let trajs = {
    [convA]: { summary: 'Conv A', status: 'CASCADE_RUN_STATUS_RUNNING', lastModifiedTime: nowIso, stepCount: 3 },
    [convB]: { summary: 'Conv B', status: 'CASCADE_RUN_STATUS_IDLE', lastModifiedTime: nowIso, stepCount: 2 },
  }
  let stepsById = {
    [convA]: [],
    [convB]: [],
  }

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => currentHub,
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        const list = []
        if (!archivedA) {
          list.push({ id: convA, annotations: { title: 'Conv A', archived: false }, metadata: { createTime: nowIso }, state: { runState: trajs[convA]?.status === 'CASCADE_RUN_STATUS_RUNNING' ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso } })
        }
        list.push({ id: convB, annotations: { title: 'Conv B', archived: false }, metadata: { createTime: nowIso }, state: { runState: trajs[convB]?.status === 'CASCADE_RUN_STATUS_RUNNING' ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso } })
        if (listHasTurn1) {
          list.push({ id: convTurn1, annotations: { title: 'Turn 1', archived: false }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso } })
        }
        return { conversations: list }
      }
      if (method === 'GetConversation') {
        if (params?.conversationId === convA) {
          return { conversation: { id: convA, annotations: { title: 'Conv A', archived: archivedA }, state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso } } }
        }
        if (params?.conversationId === convTurn1) {
          return { conversation: { id: convTurn1, annotations: { title: 'Turn 1', archived: false }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso } } }
        }
        throw new Error('HTTP 404: not found')
      }
      return {}
    },
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: trajs }
      if (method === 'GetCascadeTrajectorySteps') return { steps: stepsById[params?.cascadeId] || [] }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  assert.equal(node.hello.caps.verify_session, true)
  assert.equal(node.hello.caps.resolve_call, true)

  // 1. Companion publishes hub.pid via runtime.host_pids on discovery.
  await waitUntil('host_pids published', () => node.last('runtime.host_pids')?.pids?.[0] === 5100)

  // 2. session.verify discovers Turn-1 conversation not yet in ListConversations and pushes runtime.sessions immediately.
  const verifyTurn1 = await node.peer.call('session.verify', { session_id: 'desktop-agy-' + convTurn1 })
  assert.deepEqual(verifyTurn1, { active: true, session_id: 'desktop-agy-' + convTurn1 })
  assert.ok(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + convTurn1))

  // 3. session.verify rejects archived conversation immediately and evicts it from runtime.sessions.
  archivedA = true
  const verifyArchived = await node.peer.call('session.verify', { session_id: 'desktop-agy-' + convA })
  assert.deepEqual(verifyArchived, { active: false })
  assert.ok(!node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + convA))
  archivedA = false
  // Unarchive via fresh runtime check by testing convB for resolve_call below.

  // 4. session.resolve_call matches strictly 1 running MCP_TOOL step (including HTML <>& canonical hash).
  const htmlArgs = { html: '<h1>Hello & Welcome</h1>', title: 'Demo' }
  const wantHash = createHash('sha256').update('{"html":"<h1>Hello & Welcome</h1>","title":"Demo"}').digest('hex')
  trajs[convB].status = 'CASCADE_RUN_STATUS_RUNNING'
  stepsById[convB] = [{
    status: 'CORTEX_STEP_STATUS_RUNNING',
    mcpTool: {
      serverName: 'persona-desktop',
      toolCall: {
        name: 'mcp_persona-desktop_web_publish',
        // Reversed key order verifies canonical JSON hashing.
        argumentsJson: JSON.stringify({ title: 'Demo', html: '<h1>Hello & Welcome</h1>' }),
      },
    },
  }]
  const resolvedUnique = await node.peer.call('session.resolve_call', { kind: 'mcp', tool_name: 'web_publish', args_sha256: wantHash })
  assert.deepEqual(resolvedUnique, { session_id: 'desktop-agy-' + convB, matches: 1 })

  // 5. Wrong args hash -> 0 matches (fail closed).
  const wrongHash = createHash('sha256').update('{"title":"Other"}').digest('hex')
  const resolvedMismatch = await node.peer.call('session.resolve_call', { kind: 'mcp', tool_name: 'web_publish', args_sha256: wrongHash })
  assert.deepEqual(resolvedMismatch, { session_id: '', matches: 0 })

  // 6. Ambiguous: two concurrent running cascades with identical call -> fail closed (matches: 2, session_id: "").
  listHasTurn1 = true
  trajs[convTurn1] = { summary: 'Turn 1', status: 'CASCADE_RUN_STATUS_RUNNING', lastModifiedTime: nowIso, stepCount: 1 }
  stepsById[convTurn1] = [{
    status: 'RUNNING',
    metadata: {
      toolCall: {
        name: 'call_mcp_tool',
        args: { ServerName: 'persona-desktop', ToolName: 'web_publish', Arguments: htmlArgs },
      },
    },
  }]
  const resolvedAmbiguous = await node.peer.call('session.resolve_call', { kind: 'mcp', tool_name: 'web_publish', args_sha256: wantHash })
  assert.deepEqual(resolvedAmbiguous, { session_id: '', matches: 2 })

  // 7. CLI run_command resolution matches strictly 1 active persona-node tool web_publish step.
  stepsById[convTurn1] = []
  stepsById[convB] = [{
    status: 'CORTEX_STEP_STATUS_RUNNING',
    runCommand: { commandLine: '~/.persona/bin/persona-node tool web_publish \'{"title":"Demo"}\'' },
  }]
  const resolvedCLI = await node.peer.call('session.resolve_call', { kind: 'cli', tool_name: 'web_publish' })
  assert.deepEqual(resolvedCLI, { session_id: 'desktop-agy-' + convB, matches: 1 })

  // 8. When Desktop restarts with a new PID, host_pids updates; when Desktop goes offline, host_pids clears to [].
  currentHub = { pid: 5200, httpPort: 51235, csrfToken: 'tok2' }
  await runtime.pushNow()
  await waitUntil('host_pids updated on restart', () => node.last('runtime.host_pids')?.pids?.[0] === 5200)

  currentHub = undefined
  await runtime.pushNow()
  await waitUntil('host_pids cleared when offline', () => Array.isArray(node.last('runtime.host_pids')?.pids) && node.last('runtime.host_pids').pids.length === 0)
  const verifyOffline = await node.peer.call('session.verify', { session_id: 'desktop-agy-' + convB })
  assert.deepEqual(verifyOffline, { active: false })
})

test('desktop clears stale archivedIds when a conversation is unarchived directly in Antigravity Desktop', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-unarchive-sync-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const convId = 'aaaaaaaa-1111-4222-8333-444444444444'
  const sessionId = 'desktop-agy-' + convId
  const nowIso = new Date().toISOString()
  let archived = false
  let omitFromListPage1 = false
  let running = false
  let steps = []

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5300, httpPort: 51236, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListConversations') {
        const includeArchived = Boolean(params?.includeArchived)
        if (!includeArchived && (archived || omitFromListPage1)) return { conversations: [] }
        return {
          conversations: [{
            id: convId,
            annotations: { title: 'Unarchive Me', archived },
            metadata: { createTime: nowIso },
            state: { runState: running ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso },
          }],
        }
      }
      if (method === 'GetConversation' && params?.conversationId === convId) {
        return {
          conversation: {
            id: convId,
            annotations: { title: 'Unarchive Me', archived },
            metadata: { createTime: nowIso },
            state: { runState: running ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso },
          },
        }
      }
      if (method === 'UpdateConversation' && params?.conversationId === convId) {
        if (typeof params?.annotations?.archived === 'boolean') archived = params.annotations.archived
        return { ok: true }
      }
      if (method === 'ListModels') return { models: [] }
      return {}
    },
    call: async (_hub, method, params) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [convId]: {
              summary: 'Unarchive Me',
              status: running ? 'CASCADE_RUN_STATUS_RUNNING' : 'CASCADE_RUN_STATUS_IDLE',
              lastModifiedTime: nowIso,
              stepCount: Math.max(1, steps.length),
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps' && params?.cascadeId === convId) {
        return { steps }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('initial listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // Archive via Persona (populates archivedIds), then verify sees archived.
  await node.peer.call('session.archive', { session_id: sessionId })
  await waitUntil('archived removed from runtime.sessions', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId }), { active: false })

  // User unarchives directly in Antigravity Desktop (outside Persona's session.unarchive RPC).
  archived = false

  // 1. session.verify must re-query GetConversation and return active: true (clearing stale archivedIds).
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId }), { active: true, session_id: sessionId })
  assert.ok(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // Re-archive via Persona, then unarchive directly in Desktop and let listSessions/listHistory observe it first.
  await node.peer.call('session.archive', { session_id: sessionId })
  await waitUntil('re-archived removed', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  archived = false

  // 2. listHistory must reflect authoritative archived: false from Desktop instead of stale archivedIds.
  const hist = await node.peer.call('sessions.history', { since: new Date(Date.now() - 86400e3).toISOString(), until: new Date(Date.now() + 86400e3).toISOString(), limit: 10 })
  const histRow = hist.rows.find(s => s.session_id === sessionId)
  assert.ok(histRow, 'expected conversation in sessions.history')
  assert.equal(histRow.archived, undefined)

  // Re-archive via Persona, then unarchive directly in Desktop and let listSessions clear stale archivedIds.
  await node.peer.call('session.archive', { session_id: sessionId })
  await waitUntil('re-archived removed again', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  archived = false
  await runtime.pushNow()
  await waitUntil('restored in runtime.sessions', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // 3. After listSessions clears archivedIds, resolve_call's trajectory fallback must find the running unarchived conversation.
  omitFromListPage1 = true
  running = true
  steps = [{
    status: 'CORTEX_STEP_STATUS_RUNNING',
    runCommand: { commandLine: '~/.persona/bin/persona-node tool web_publish \'{"title":"Restored"}\'' },
  }]
  const resolved = await node.peer.call('session.resolve_call', { kind: 'cli', tool_name: 'web_publish' })
  assert.deepEqual(resolved, { session_id: sessionId, matches: 1 })
})

test('listHistory filters deleted/probe conversations, deduplicates mixed-case UUIDs, and preserves recentlyCreated cwd (#27476)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-history-filter-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const nowIso = new Date().toISOString()

  const probeId = '11111111-1111-4222-8333-111111111111'
  const deletedTopId = '22222222-1111-4222-8333-222222222222'
  const deletedStateId = '33333333-1111-4222-8333-333333333333'
  const archivedId = '44444444-1111-4222-8333-444444444444'
  const mixedDiskId = 'bbbbbbbb-1111-4222-8333-444444444444'
  const mixedHubId = mixedDiskId.toUpperCase()
  const mixedTrajId = 'BbBbBbBb-1111-4222-8333-444444444444'
  const freshId = 'eeeeeeee-1111-4222-8333-eeeeeeeeeeee'

  // Put brain/<uuid> dirs on disk for probe, deleted, archived, and lowercase mixed-case conversation.
  for (const id of [probeId, deletedTopId, deletedStateId, archivedId, mixedDiskId]) {
    mkdirSync(join(dir, 'brain', id), { recursive: true })
  }

  let deleteFreshOnHub = false
  const workspaceCwd = '/tmp/desktop-custom-workspace'
  const mixedWorkspaceCwd = '/tmp/desktop-mixed-case-ws'

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5301, httpPort: 51237, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListConversations') {
        const conversations = [
          { id: probeId, metadata: { createTime: nowIso, tags: ['persona-probe'] }, annotations: { title: 'Probe' }, state: { updateTime: nowIso } },
          { id: deletedTopId, deleted: true, metadata: { createTime: nowIso }, annotations: { title: 'Deleted Top' }, state: { updateTime: nowIso } },
          { id: deletedStateId, metadata: { createTime: nowIso }, annotations: { title: 'Deleted State' }, state: { deleted: true, updateTime: nowIso } },
          { id: archivedId, metadata: { createTime: nowIso }, annotations: { title: 'Kept Archived', archived: true }, state: { updateTime: nowIso } },
          { id: mixedHubId, metadata: { createTime: nowIso }, annotations: { title: 'Hub Enriched Title', archived: true }, state: { updateTime: nowIso } },
        ]
        if (deleteFreshOnHub) {
          conversations.push({ id: freshId.toUpperCase(), deleted: true, metadata: { createTime: nowIso }, state: { updateTime: nowIso } })
        }
        return { conversations }
      }
      if (method === 'CreateConversation') {
        return {
          conversation: {
            id: freshId,
            metadata: { createTime: nowIso },
            annotations: { title: params?.title || 'Fresh Session' },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          },
        }
      }
      if (method === 'ListModels') return { models: [] }
      return {}
    },
    call: async (_hub, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [mixedTrajId]: {
              summary: 'Traj Summary',
              lastModifiedTime: nowIso,
              stepCount: 7,
              workspaces: [{ workspaceFolderAbsoluteUri: 'file://' + mixedWorkspaceCwd }],
            },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // Start a fresh session in a custom workspace; it stays in recentlyCreated (not on disk / not in ListConversations).
  await node.peer.call('session.start', { cwd: workspaceCwd, title: 'Fresh Session' })

  const hist = await node.peer.call('sessions.history', {
    since: new Date(Date.now() - 86400e3).toISOString(),
    until: new Date(Date.now() + 86400e3).toISOString(),
    limit: 50,
  })
  const rows = hist.rows
  const idsLower = rows.map(r => r.session_id.toLowerCase())

  // 1. Deleted and persona-probe conversations must be excluded even though brain/<uuid> dirs exist on disk.
  assert.ok(!idsLower.includes('desktop-agy-' + probeId), 'probe conversation leaked into sessions.history')
  assert.ok(!idsLower.includes('desktop-agy-' + deletedTopId), 'deleted conversation leaked into sessions.history')
  assert.ok(!idsLower.includes('desktop-agy-' + deletedStateId), 'state.deleted conversation leaked into sessions.history')

  // Archived conversations stay in history marked archived: true.
  const archivedRow = rows.find(r => r.session_id === 'desktop-agy-' + archivedId)
  assert.ok(archivedRow, 'archived conversation should remain in sessions.history')
  assert.equal(archivedRow.archived, true)

  // 2. Mixed-case UUID across brain/<uuid>, hub ListConversations, and trajectories must deduplicate and enrich.
  const mixedRows = rows.filter(r => r.session_id.toLowerCase() === 'desktop-agy-' + mixedDiskId)
  assert.equal(mixedRows.length, 1, `expected 1 deduplicated row for mixed-case UUID, got ${mixedRows.length}`)
  assert.equal(mixedRows[0].session_id, 'desktop-agy-' + mixedDiskId)
  assert.equal(mixedRows[0].title, 'Hub Enriched Title')
  assert.equal(mixedRows[0].archived, true)
  assert.equal(mixedRows[0].cwd, mixedWorkspaceCwd)
  assert.equal(mixedRows[0].rev, 7)

  // 3. recentlyCreated fallback must preserve sessionMeta.cwd instead of hardcoding homedir().
  const freshRow = rows.find(r => r.session_id === 'desktop-agy-' + freshId)
  assert.ok(freshRow, 'recentlyCreated session missing from sessions.history')
  assert.equal(freshRow.cwd, workspaceCwd)
  assert.equal(freshRow.space_id, workspaceCwd)
  assert.equal(freshRow.space_name, 'desktop-custom-workspace')

  // 4. If a recentlyCreated conversation is deleted on the hub (even with different UUID case), exclude it too.
  deleteFreshOnHub = true
  const histAfterDelete = await node.peer.call('sessions.history', {
    since: new Date(Date.now() - 86400e3).toISOString(),
    until: new Date(Date.now() + 86400e3).toISOString(),
    limit: 50,
  })
  assert.ok(
    !histAfterDelete.rows.some(r => r.session_id.toLowerCase() === 'desktop-agy-' + freshId),
    'deleted recentlyCreated conversation leaked into sessions.history',
  )
})

test('follow-up send honors explicit model and effort overrides without mutating cached userConfig (#28020)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-send-override-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const cascadeId = '12121212-3434-4567-89ab-121212121212'
  const sessionId = 'desktop-agy-' + cascadeId
  const nowIso = new Date().toISOString()

  const previousUserConfig = {
    plannerConfig: {
      requestedModel: { model: 'gemini-4-neon-high' },
      keepFlag: true,
    },
  }
  const sent = []
  let failStepsTooLarge = false
  let listModelsCalls = 0

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5401, httpPort: 51241, csrfToken: 'tok' }),
    conversationCall: async (_hub, method) => {
      if (method === 'ListConversations') {
        return {
          conversations: [{
            id: cascadeId,
            metadata: { createTime: nowIso },
            annotations: { title: 'Follow-up Override' },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          }],
        }
      }
      if (method === 'ListModels') {
        listModelsCalls += 1
        return {
          models: [
            { id: 'gemini-4-neon-high', displayName: 'Gemini 4 Neon (High)', default: true },
            { id: 'gemini-4-neon-low', displayName: 'Gemini 4 Neon (Low)' },
            { id: 'pro', displayName: 'Antigravity Pro (Auto)' },
          ],
        }
      }
      return {}
    },
    call: async (_hub, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [cascadeId]: {
              summary: 'Follow-up Override',
              lastModifiedTime: nowIso,
              stepCount: 2,
              lastUserInputStepIndex: 0,
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (failStepsTooLarge) throw new Error('message larger than max')
        return { steps: [{ userInput: { userConfig: previousUserConfig } }] }
      }
      if (method === 'SendUserCascadeMessage') {
        sent.push(structuredClone(body))
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('session listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // 1. Explicit display-name model + effort on follow-up loads catalog on demand and overrides requestedModel without mutating previousUserConfig.
  await node.peer.call('session.send', {
    session_id: sessionId,
    text: 'switch to low',
    model: 'Gemini 4 Neon (High)',
    effort: 'low',
  })
  assert.equal(listModelsCalls, 1, 'send should discover Desktop catalog on demand for display-name/effort overrides')
  assert.deepEqual(sent.at(-1).cascadeConfig, {
    plannerConfig: {
      requestedModel: { model: 'gemini-4-neon-low' },
      keepFlag: true,
    },
  })
  assert.equal(previousUserConfig.plannerConfig.requestedModel.model, 'gemini-4-neon-high', 'previousUserConfig must not be mutated in place')

  // 2. When GetCascadeTrajectorySteps fails with too-large and send falls back to meta.lastUserConfig, explicit effort-only still overrides requestedModel.
  failStepsTooLarge = true
  await node.peer.call('session.send', {
    session_id: sessionId,
    text: 'back to high',
    effort: 'high',
  })
  assert.deepEqual(sent.at(-1).cascadeConfig, {
    plannerConfig: {
      requestedModel: { model: 'gemini-4-neon-high' },
      keepFlag: true,
    },
  })

  // 3. Plain follow-up without model/effort preserves the cached cascadeConfig.
  await node.peer.call('session.send', {
    session_id: sessionId,
    text: 'plain follow-up',
  })
  assert.deepEqual(sent.at(-1).cascadeConfig, {
    plannerConfig: {
      requestedModel: { model: 'gemini-4-neon-high' },
      keepFlag: true,
    },
  })
})

test('listSessions deduplicates mixed-case UUIDs and archive clears lowercase verifiedActive and pending waitingAsks (#28020)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-mixed-archive-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const upperId = 'AAAAAAAA-1111-4222-8333-444444444444'
  const lowerId = upperId.toLowerCase()
  const nowIso = new Date().toISOString()
  mkdirSync(join(dir, 'brain', lowerId, '.system_generated', 'logs'), { recursive: true })
  writeFileSync(join(dir, 'brain', lowerId, '.system_generated', 'logs', 'transcript.jsonl'),
    JSON.stringify({ step_index: 0, type: 'USER_INPUT', content: 'Canonical transcript check' }) + '\n')
  let archived = false
  let omitFromList = false
  let releaseBlockedList = null
  let blockList = false
  const updateCalls = []

  const waitingStep = {
    stepIndex: 1,
    step: {
      status: 'CORTEX_STEP_STATUS_WAITING',
      requestedInteraction: { runCommand: {} },
      runCommand: { commandLine: 'rm -rf /tmp/demo' },
    },
  }

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5402, httpPort: 51242, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListConversations') {
        if (blockList) await new Promise(resolve => { releaseBlockedList = resolve })
        if (omitFromList) return { conversations: [] }
        return {
          conversations: [{
            id: upperId,
            metadata: { createTime: nowIso },
            annotations: { title: 'Mixed Case', archived },
            state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso },
          }],
        }
      }
      if (method === 'GetConversation') {
        return {
          conversation: {
            id: upperId,
            metadata: { createTime: nowIso },
            annotations: { title: 'Mixed Case', archived },
            state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso },
          },
        }
      }
      if (method === 'UpdateConversation') {
        updateCalls.push(params)
        if (params?.annotations?.archived === true) archived = true
        return {}
      }
      if (method === 'ListModels') return { models: [] }
      return {}
    },
    call: async (_hub, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [lowerId]: {
              summary: 'Mixed Case',
              status: 'CASCADE_RUN_STATUS_RUNNING',
              lastModifiedTime: nowIso,
              stepCount: 2,
              workspaces: [{ workspaceFolderAbsoluteUri: 'file:///tmp/mixed-ws' }],
              waitingSteps: [waitingStep],
            },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())

  let releaseAsk
  node.resolve = () => new Promise(resolve => { releaseAsk = resolve })

  await runtime.start()
  await node.ready

  // Verify stores lowerId in verifiedActive while ListConversations returns upperId and trajectories return lowerId.
  const verified = await node.peer.call('session.verify', { session_id: 'desktop-agy-' + upperId })
  assert.equal(verified.active, true)

  await runtime.pushNow()
  await waitUntil('single deduplicated mixed-case session listed with waiting ask', () => {
    const rows = node.last('runtime.sessions')?.sessions || []
    return rows.length > 0 && node.asked.length === 1
  })
  const rows = node.last('runtime.sessions').sessions
  assert.equal(rows.length, 1, `expected 1 deduplicated session, got ${rows.map(r => r.session_id).join(', ')}`)
  assert.equal(rows[0].session_id, 'desktop-agy-' + lowerId, 'mixed-case row must emit canonical lowercase session_id')
  assert.equal(rows[0].cwd, '/tmp/mixed-ws', 'case-mismatched trajectory workspace cwd should enrich listed row')
  const itemsRes = await node.peer.call('session.items', { session_id: rows[0].session_id })
  assert.equal(itemsRes.items[0]?.text, 'Canonical transcript check')
  const card = node.asked[0]
  assert.equal(card.session_id, 'desktop-agy-' + lowerId)

  // Archive using canonical lowercase session_id: must send retained hub ID to UpdateConversation,
  // cancel pending ask immediately before listSessions completes, and clear lowercase verifiedActive.
  omitFromList = true
  blockList = true
  await node.peer.call('session.archive', { session_id: 'desktop-agy-' + lowerId })
  assert.deepEqual(updateCalls.at(-1), { conversationId: upperId, annotations: { archived: true } })
  await waitUntil('pending ask cancelled immediately on archive', () => node.last('interaction.cancel')?.id === card.id)
  releaseAsk?.({ dismiss: true })
  blockList = false
  releaseBlockedList?.()
  await waitUntil('archived mixed-case session removed', () => (node.last('runtime.sessions')?.sessions?.length ?? 1) === 0)
})

test('start, listHistory, exclusion probe, rename, and unarchive canonicalize mixed-case hub IDs (#28049)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-canonical-all-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const createdUpper = 'BBBBBBBB-1111-4222-8333-444444444444'
  const createdLower = createdUpper.toLowerCase()
  const directArchivedUpper = 'DDDDDDDD-1111-4222-8333-444444444444'
  const directArchivedLower = directArchivedUpper.toLowerCase()
  const archivedHubUpper = 'CCCCCCCC-1111-4222-8333-444444444444'
  const archivedHubLower = archivedHubUpper.toLowerCase()
  const nowIso = new Date().toISOString()

  let directArchivedInDesktop = false
  let archivedHubArchived = true
  const getConvIds = []
  const updateCalls = []

  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5409, httpPort: 51249, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListModels') return { models: [{ id: 'pro', displayName: 'Pro', default: true }] }
      if (method === 'CreateConversation') {
        return {
          conversation: {
            id: createdUpper,
            metadata: { createTime: nowIso },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          },
        }
      }
      if (method === 'ListConversations') {
        const list = []
        if (!directArchivedInDesktop) {
          list.push({
            id: directArchivedUpper,
            metadata: { createTime: nowIso },
            annotations: { title: 'Direct Archive Target', archived: false },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          })
        }
        if (params?.includeArchived || !archivedHubArchived) {
          list.push({
            id: archivedHubUpper,
            metadata: { createTime: nowIso },
            annotations: { title: 'Hub History Row', archived: archivedHubArchived },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          })
        }
        return { conversations: list }
      }
      if (method === 'GetConversation') {
        getConvIds.push(params?.conversationId)
        // Strict case-sensitive hub: only the original uppercase ID succeeds.
        if (params?.conversationId === directArchivedUpper) {
          return {
            conversation: {
              id: directArchivedUpper,
              metadata: { createTime: nowIso },
              annotations: { title: 'Direct Archive Target', archived: directArchivedInDesktop },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          }
        }
        if (params?.conversationId === archivedHubUpper) {
          return {
            conversation: {
              id: archivedHubUpper,
              metadata: { createTime: nowIso },
              annotations: { title: 'Hub History Row', archived: archivedHubArchived },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          }
        }
        throw new Error('conversation not found for non-hub casing: ' + params?.conversationId)
      }
      if (method === 'UpdateConversation') {
        updateCalls.push(params)
        if (params?.conversationId === archivedHubUpper && params?.annotations?.archived === false) {
          archivedHubArchived = false
        }
        return {}
      }
      return {}
    },
    call: async (_hub, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [directArchivedLower]: { summary: 'Direct Archive Target', lastModifiedTime: nowIso, stepCount: 3 },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // Seed convIds with directArchivedUpper via initial ListConversations.
  await runtime.pushNow()
  await waitUntil('direct-archive target listed with canonical lowercase id', () =>
    (node.last('runtime.sessions')?.sessions || []).some(r => r.session_id === 'desktop-agy-' + directArchivedLower))

  // 1. start() canonicalizes mixed-case hub ID, retains hub casing for UpdateConversation, and keeps sessionMeta/recentlyCreated aligned with listSessions().
  const started = await node.peer.call('session.start', {
    cwd: '/workspace/project-alpha',
    title: 'Initial Title',
    model: 'pro',
  })
  assert.equal(started.session.session_id, 'desktop-agy-' + createdLower)

  await runtime.pushNow()
  await waitUntil('started session listed with canonical lowercase id and preserved meta', () => {
    const rows = node.last('runtime.sessions')?.sessions || []
    return rows.some(r => r.session_id === 'desktop-agy-' + createdLower)
  })
  const listed = node.last('runtime.sessions').sessions.find(r => r.session_id === 'desktop-agy-' + createdLower)
  assert.equal(listed.cwd, '/workspace/project-alpha')
  assert.equal(listed.started_by_persona, true)
  assert.equal(listed.model, 'pro')

  // Rename using uppercase or lowercase session_id sends retained hub ID and updates cached meta/recentlyCreated.
  await node.peer.call('session.rename', { session_id: 'desktop-agy-' + createdUpper, title: 'Renamed Title' })
  assert.deepEqual(updateCalls.at(-1), { conversationId: createdUpper, annotations: { title: 'Renamed Title' } })
  await runtime.pushNow()
  await waitUntil('renamed title reflected in listSessions', () =>
    node.last('runtime.sessions')?.sessions?.some(r => r.session_id === 'desktop-agy-' + createdLower && r.title === 'Renamed Title'))

  // 2. Archived directly in Desktop (omitted from ListConversations, still in trajectories under lowerId):
  // the conv === null GetConversation exclusion probe must use retained hub casing (directArchivedUpper) and exclude it.
  directArchivedInDesktop = true
  await runtime.pushNow()
  await waitUntil('exclusion probe uses retained hub ID and filters directly archived session', () =>
    getConvIds.includes(directArchivedUpper) &&
    !(node.last('runtime.sessions')?.sessions || []).some(r => r.session_id === 'desktop-agy-' + directArchivedLower))

  // 3. listHistory() emits canonical lowercase session_id for hub-only uppercase archived rows and retains convIds so unarchive() sends archivedHubUpper.
  const hist = await node.peer.call('sessions.history', {
    since: new Date(Date.now() - 86400e3).toISOString(),
    until: new Date(Date.now() + 86400e3).toISOString(),
    limit: 20,
  })
  const histRow = hist.rows.find(r => r.session_id === 'desktop-agy-' + archivedHubLower)
  assert.ok(histRow, `expected lowercase history row, got ${hist.rows.map(s => s.session_id).join(', ')}`)
  assert.equal(histRow.archived, true)

  await node.peer.call('session.unarchive', { session_id: 'desktop-agy-' + archivedHubLower })
  assert.deepEqual(updateCalls.at(-1), { conversationId: archivedHubUpper, annotations: { archived: false } })
})

test('desktop preserves hub cascadeId casing in send/interrupt/waiting/resolveCall, persists initial send model override, and canonicalizes disk brain IDs in listHistory (#28090)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-hub-casing-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const mixedUpper = 'EEEEEEEE-1111-4222-8333-555555555555'
  const mixedLower = mixedUpper.toLowerCase()
  const freshUpper = 'FFFFFFFF-1111-4222-8333-666666666666'
  const freshLower = freshUpper.toLowerCase()
  const parentUpper = '99999999-1111-4222-8333-777777777777'
  const parentLower = parentUpper.toLowerCase()
  const childLower = '88888888-1111-4222-8333-888888888888'
  const diskOnlyUpper = 'AAAAAAAA-9999-4222-8333-999999999999'
  const diskOnlyLower = diskOnlyUpper.toLowerCase()
  const nowIso = new Date().toISOString()

  mkdirSync(join(dir, 'brain', diskOnlyUpper, '.system_generated', 'logs'), { recursive: true })
  writeFileSync(
    join(dir, 'brain', diskOnlyUpper, '.system_generated', 'logs', 'transcript.jsonl'),
    JSON.stringify({ step_index: 0, type: 'USER_INPUT', content: 'Disk only mixed case' }) + '\n',
  )

  const stepCalls = []
  const sendCalls = []
  const cancelCalls = []
  const interactCalls = []
  let showWaiting = true
  let showResolveCall = false

  const waitingStep = {
    stepIndex: 1,
    step: {
      status: 'CORTEX_STEP_STATUS_WAITING',
      requestedInteraction: { runCommand: {} },
      runCommand: { commandLine: 'echo hello' },
    },
  }

  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5410, httpPort: 51250, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListModels') {
        return {
          models: [
            { id: 'gemini-4-neon-high', displayName: 'Gemini 4 Neon (High)', default: true },
            { id: 'gemini-4-neon-low', displayName: 'Gemini 4 Neon (Low)' },
            { id: 'pro', displayName: 'Antigravity Pro (Auto)' },
          ],
        }
      }
      if (method === 'CreateConversation') {
        return {
          conversation: {
            id: freshUpper,
            metadata: { createTime: nowIso },
            annotations: { title: params?.title || 'Fresh' },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          },
        }
      }
      if (method === 'ListConversations') {
        return {
          conversations: [
            {
              // Hub ConversationService returns lowercase while trajectories use uppercase.
              id: mixedLower,
              metadata: { createTime: nowIso },
              annotations: { title: 'Mixed Traj' },
              state: { runState: showWaiting || showResolveCall ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso },
            },
            {
              id: childLower,
              metadata: { createTime: nowIso },
              annotations: { title: 'Child' },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          ],
        }
      }
      if (method === 'GetConversation') {
        if (params?.conversationId === freshUpper) {
          return {
            conversation: {
              id: freshUpper,
              metadata: { createTime: nowIso },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          }
        }
        if (params?.conversationId === mixedLower) {
          return {
            conversation: {
              id: mixedLower,
              metadata: { createTime: nowIso },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          }
        }
        throw new Error('not found: ' + params?.conversationId)
      }
      return {}
    },
    call: async (_hub, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [mixedUpper]: {
              summary: 'Mixed Traj',
              status: showWaiting || showResolveCall ? 'CASCADE_RUN_STATUS_RUNNING' : 'CASCADE_RUN_STATUS_IDLE',
              lastModifiedTime: nowIso,
              stepCount: 2,
              lastUserInputStepIndex: 0,
            },
            [parentUpper]: {
              summary: 'Parent',
              status: 'CASCADE_RUN_STATUS_IDLE',
              lastModifiedTime: nowIso,
              stepCount: 1,
              workspaces: [{ workspaceFolderAbsoluteUri: 'file:///workspace/parent-project' }],
            },
            [childLower]: {
              summary: 'Child',
              status: 'CASCADE_RUN_STATUS_IDLE',
              lastModifiedTime: nowIso,
              stepCount: 1,
              trajectoryMetadata: { parentConversationId: parentUpper },
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        stepCalls.push(body.cascadeId)
        if (body.cascadeId !== mixedUpper) throw new Error('wrong cascadeId casing: ' + body.cascadeId)
        if (showResolveCall) {
          return {
            steps: [{
              status: 'CORTEX_STEP_STATUS_RUNNING',
              runCommand: { commandLine: '~/.persona/bin/persona-node tool web_publish \'{"title":"Case"}\'' },
            }],
          }
        }
        if (showWaiting) return { steps: [waitingStep] }
        return {
          steps: [{
            userInput: {
              userConfig: { plannerConfig: { requestedModel: { model: 'gemini-4-neon-high' } } },
            },
          }],
        }
      }
      if (method === 'HandleCascadeUserInteraction') {
        interactCalls.push(body)
        if (body.cascadeId !== mixedUpper) throw new Error('wrong interaction cascadeId casing: ' + body.cascadeId)
        showWaiting = false
        return {}
      }
      if (method === 'SendUserCascadeMessage') {
        sendCalls.push(structuredClone(body))
        return {}
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls.push(body.cascadeId)
        if (body.cascadeId !== mixedUpper) throw new Error('wrong cancel cascadeId casing: ' + body.cascadeId)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())

  node.resolve = async () => ({ allow: true })

  await runtime.start()
  await node.ready

  // 1. refreshWaiting uses uppercase hub cascadeId for GetCascadeTrajectorySteps and HandleCascadeUserInteraction,
  // while keeping canonical lowercase session_id on the interaction card.
  await waitUntil('waiting interaction handled with hub cascadeId casing', () => interactCalls.length === 1)
  assert.equal(node.asked[0].session_id, 'desktop-agy-' + mixedLower)
  assert.equal(interactCalls[0].cascadeId, mixedUpper)
  assert.equal(interactCalls[0].interaction.trajectoryId, mixedUpper)

  // 2. listSessions inherits parent cwd when parent trajectory key is uppercase.
  await runtime.pushNow()
  await waitUntil('child row listed with inherited parent cwd', () => {
    const child = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === 'desktop-agy-' + childLower)
    return child?.cwd === '/workspace/parent-project'
  })

  // 3. send() and interrupt() preserve mixedUpper trajectory cascadeId.
  await node.peer.call('session.send', { session_id: 'desktop-agy-' + mixedLower, text: 'hello mixed' })
  assert.equal(sendCalls.at(-1).cascadeId, mixedUpper)
  await node.peer.call('session.interrupt', { session_id: 'desktop-agy-' + mixedLower })
  assert.equal(cancelCalls.at(-1), mixedUpper)

  // 4. resolveCall() matches trajectory under mixedUpper even when ListConversations returned mixedLower.
  showResolveCall = true
  const resolved = await node.peer.call('session.resolve_call', { kind: 'cli', tool_name: 'web_publish' })
  assert.deepEqual(resolved, { session_id: 'desktop-agy-' + mixedLower, matches: 1 })
  showResolveCall = false

  // 5. Initial send() with explicit model/effort on a freshly created conversation uses freshUpper
  // AND persists the overridden model in sessionMeta so listSessions reflects it immediately.
  const started = await node.peer.call('session.start', { cwd: '/workspace/fresh', title: 'Fresh', model: 'pro' })
  assert.equal(started.session.session_id, 'desktop-agy-' + freshLower)
  await node.peer.call('session.send', {
    session_id: 'desktop-agy-' + freshLower,
    text: 'first prompt with override',
    model: 'gemini-4-neon-high',
    effort: 'low',
  })
  assert.equal(sendCalls.at(-1).cascadeId, freshUpper)
  assert.equal(sendCalls.at(-1).cascadeConfig?.plannerConfig?.requestedModel?.model, 'gemini-4-neon-low')
  await runtime.pushNow()
  await waitUntil('fresh session reflects persisted initial send model override', () => {
    const row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === 'desktop-agy-' + freshLower)
    return row?.model === 'gemini-4-neon-low'
  })

  // 6. listHistory() emits canonical lowercase session_id for mixed-case brain/<UUID> directories on disk.
  const hist = await node.peer.call('sessions.history', {
    since: new Date(Date.now() - 86400e3).toISOString(),
    until: new Date(Date.now() + 86400e3).toISOString(),
    limit: 50,
  })
  assert.ok(
    hist.rows.some(r => r.session_id === 'desktop-agy-' + diskOnlyLower),
    `expected canonical lowercase session_id for mixed-case disk brain dir, got ${hist.rows.map(r => r.session_id).join(', ')}`,
  )
  assert.ok(
    !hist.rows.some(r => r.session_id === 'desktop-agy-' + diskOnlyUpper),
    'mixed-case disk brain dir must not emit non-canonical uppercase session_id',
  )
})

test('concurrent refreshWaiting deduplicates asks without orphaning controllers, drops stale out-of-order responses, and aborts on archive (#28498)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-refresh-race-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const cidA = 'aaaaaaaa-1111-4111-8111-111111111111'
  const cidB = 'bbbbbbbb-2222-4222-8222-222222222222'
  const cidC = 'cccccccc-3333-4333-8333-333333333333'
  const nowIso = new Date().toISOString()
  const waitingStep = {
    status: 'CORTEX_STEP_STATUS_WAITING',
    requestedInteraction: { runCommand: {} },
    runCommand: { commandLine: 'pwd' },
  }
  const doneStep = { status: 'CORTEX_STEP_STATUS_DONE' }
  const deferred = () => {
    let resolve
    const promise = new Promise(r => { resolve = r })
    return { promise, resolve }
  }
  const node = await startFakeNode(t)
  node.resolve = () => new Promise(() => {})

  let activeCids = [cidA]
  const gates = { [cidA]: [], [cidB]: [], [cidC]: [] }
  const maxGates = { [cidA]: 2, [cidB]: 2, [cidC]: 1 }
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    pollMs: 0,
    discover: async () => ({}),
    conversationCall: async (_, method) => {
      if (method === 'ListConversations') {
        return {
          conversations: activeCids.map(id => ({
            id,
            state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso, summary: id },
          })),
        }
      }
      if (method === 'UpdateConversation') return {}
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: Object.fromEntries(activeCids.map(id => [id, {
            trajectoryId: id,
            status: 'CASCADE_RUN_STATUS_RUNNING',
            lastModifiedTime: nowIso,
            stepCount: 1,
          }])),
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (gates[body.cascadeId].length < maxGates[body.cascadeId]) {
          const g = deferred()
          gates[body.cascadeId].push(g)
          return await g.promise
        }
        return { steps: [waitingStep] }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())

  // 1. Overlapping refreshWaiting across a node reconnect before waitingAsks has an entry for cidA:
  //    both GetCascadeTrajectorySteps calls return the same waiting step,
  //    yet only ONE ask card may be emitted and archiving must cancel it.
  await runtime.start()
  await node.ready
  await waitUntil('first refreshWaiting in flight for cidA', () => gates[cidA].length >= 1)
  node.peer.close()
  await waitUntil('runtime reconnected and started second refreshWaiting for cidA', () => node.hellos >= 2 && gates[cidA].length >= 2)
  gates[cidA][0].resolve({ steps: [waitingStep] })
  gates[cidA][1].resolve({ steps: [waitingStep] })
  await waitUntil('sessions pushed after concurrent refreshWaiting', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + cidA))
  await waitUntil('ask emitted for cidA', () => node.asked.length >= 1)
  assert.equal(node.asked.length, 1, 'overlapping refreshWaiting must not emit duplicate asks or orphan the first controller')

  // Archiving cidA must cancel the single ask (proving no orphaned controller).
  const firstAskId = node.asked[0].id
  activeCids = []
  await node.peer.call('session.archive', { session_id: 'desktop-agy-' + cidA })
  await waitUntil('single ask cancelled on archive', () => node.all('interaction.cancel').some(c => c.id === firstAskId))
  assert.equal(node.asked.length, 1)

  // 2. Out-of-order refreshWaiting completion for cidB across reconnect:
  //    newer call finishes first with waiting step; older call finishes second with stale done steps
  //    and must NOT abort the ask created by the newer call.
  activeCids = [cidB]
  void runtime.pushNow()
  await waitUntil('first refreshWaiting in flight for cidB', () => gates[cidB].length >= 1)
  node.peer.close()
  await waitUntil('second refreshWaiting in flight for cidB', () => node.hellos >= 3 && gates[cidB].length >= 2)
  gates[cidB][1].resolve({ steps: [waitingStep] })
  await waitUntil('ask emitted for cidB', () => node.asked.some(a => a.session_id === 'desktop-agy-' + cidB))
  const cidBAskId = node.asked.find(a => a.session_id === 'desktop-agy-' + cidB).id
  gates[cidB][0].resolve({ steps: [doneStep] })
  await new Promise(r => setImmediate(r))
  await new Promise(r => setImmediate(r))
  assert.equal(node.all('interaction.cancel').some(c => c.id === cidBAskId), false, 'stale older refreshWaiting must not abort ask created by newer refreshWaiting')

  // 3. Archive racing with in-flight refreshWaiting for cidC:
  //    archive runs while GetCascadeTrajectorySteps is pending; when it resolves, ZERO asks may be created.
  activeCids = [cidC]
  const pc1 = runtime.pushNow()
  await waitUntil('refreshWaiting in flight for cidC', () => gates[cidC].length >= 1)
  activeCids = []
  await node.peer.call('session.archive', { session_id: 'desktop-agy-' + cidC })
  gates[cidC][0].resolve({ steps: [waitingStep] })
  await pc1
  assert.equal(node.asked.some(a => a.session_id === 'desktop-agy-' + cidC), false, 'refreshWaiting resolved after archive must not create a stale ask')
})

test('offline transition and externally dropped sessions abort in-flight refreshWaiting queries before ask creation (#28698)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-pending-clear-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const cidOffline = 'dddddddd-4444-4444-8444-444444444444'
  const cidDropped = 'eeeeeeee-5555-4555-8555-555555555555'
  const cidKeep = 'ffffffff-6666-4666-8666-666666666666'
  const nowIso = new Date().toISOString()
  const waitingStep = {
    status: 'CORTEX_STEP_STATUS_WAITING',
    requestedInteraction: { runCommand: {} },
    runCommand: { commandLine: 'ls' },
  }
  const doneStep = { status: 'CORTEX_STEP_STATUS_DONE' }
  const deferred = () => {
    let resolve
    const promise = new Promise(r => { resolve = r })
    return { promise, resolve }
  }
  const node = await startFakeNode(t)
  node.resolve = () => new Promise(() => {})

  let online = true
  let sessionMode = { [cidOffline]: 'running' }
  let gateSteps = { [cidOffline]: true, [cidDropped]: false, [cidKeep]: false }
  const gates = { [cidOffline]: [], [cidDropped]: [], [cidKeep]: [] }
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    hubCacheMs: 0,
    refreshMs: 0,
    workingPollMs: 0,
    pollMs: 0,
    discover: async () => (online ? {} : null),
    conversationCall: async (_, method) => {
      if (method === 'ListConversations') {
        return {
          conversations: Object.entries(sessionMode).map(([id, mode]) => ({
            id,
            state: { runState: mode === 'running' ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso, summary: id },
          })),
        }
      }
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: Object.fromEntries(Object.entries(sessionMode).map(([id, mode]) => [id, {
            trajectoryId: id,
            status: mode === 'running' ? 'CASCADE_RUN_STATUS_RUNNING' : 'CASCADE_RUN_STATUS_IDLE',
            lastModifiedTime: nowIso,
            stepCount: 1,
          }])),
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (gateSteps[body.cascadeId]) {
          const g = deferred()
          gates[body.cascadeId].push(g)
          return await g.promise
        }
        return { steps: [doneStep] }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())

  // 1. Desktop goes offline while refreshWaiting for cidOffline is in flight (before waitingAsks has cidOffline),
  //    then returns online with cidOffline now IDLE (so the new pass skips GetCascadeTrajectorySteps and lists cidOffline).
  //    When the stale pre-offline GetCascadeTrajectorySteps resolves, it must NOT emit a phantom ask.
  await runtime.start()
  await node.ready
  await waitUntil('pre-offline refreshWaiting in flight for cidOffline', () => gates[cidOffline].length === 1)
  online = false
  node.peer.close()
  await waitUntil('offline pass pushed empty sessions', () => node.hellos >= 2 && Array.isArray(node.last('runtime.sessions')?.sessions) && node.last('runtime.sessions').sessions.length === 0)
  online = true
  sessionMode = { [cidOffline]: 'idle' }
  gateSteps[cidOffline] = false
  node.peer.close()
  await waitUntil('post-recovery idle session listed', () => node.hellos >= 3 && node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + cidOffline))
  gates[cidOffline][0].resolve({ steps: [waitingStep] })
  // Round-trip over the same socket so any phantom interaction.create queued before this response arrives at node.asked.
  await node.peer.call('session.rename', { session_id: 'desktop-agy-' + cidOffline, title: '' })
  assert.equal(node.asked.some(a => a.session_id === 'desktop-agy-' + cidOffline), false, 'pre-offline refreshWaiting must be aborted on offline transition and not emit a phantom ask')

  // 2. cidDropped is active and refreshWaiting is in flight (before waitingAsks has cidDropped).
  //    cidDropped disappears from Desktop (externally archived/deleted) on the next pass, then reappears IDLE
  //    on a later pass (or while cidKeep stays listed). Resolving the stale pre-removal flight must NOT emit a phantom ask.
  sessionMode = { [cidDropped]: 'running', [cidKeep]: 'running' }
  gateSteps = { [cidOffline]: false, [cidDropped]: true, [cidKeep]: false }
  node.peer.close()
  await waitUntil('refreshWaiting in flight for cidDropped', () => node.hellos >= 4 && gates[cidDropped].length === 1)
  sessionMode = { [cidKeep]: 'running' }
  node.peer.close()
  await waitUntil('removal pass listed only cidKeep', () => {
    if (node.hellos < 5) return false
    const sessions = node.last('runtime.sessions')?.sessions ?? []
    return sessions.length === 1 && sessions[0].session_id === 'desktop-agy-' + cidKeep
  })
  sessionMode = { [cidDropped]: 'idle', [cidKeep]: 'running' }
  gateSteps[cidDropped] = false
  node.peer.close()
  await waitUntil('cidDropped re-listed as idle', () => node.hellos >= 6 && node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + cidDropped))
  gates[cidDropped][0].resolve({ steps: [waitingStep] })
  await node.peer.call('session.rename', { session_id: 'desktop-agy-' + cidKeep, title: '' })
  assert.equal(node.asked.some(a => a.session_id === 'desktop-agy-' + cidDropped), false, 'refreshWaiting for externally dropped session must be aborted and not emit a phantom ask')
})

test('desktop waiting cards retry after transient hub/node unavailability and deliver on hub reconnect without re-popping user dismissals (#28951)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-unavailable-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  // Part 1: transient RpcError ('hub_away' then 'state_loading') makes rt.ask resolve to
  // { dismiss: true, unavailable: true }. refreshWaiting must keep the original interaction ID
  // for unavailable retries so a kept resumable card on the hub is rejoined rather than duplicated,
  // while still minting a fresh ID if post-answer HandleCascadeUserInteraction fails (HTTP 500).
  {
    const id = '11111111-2222-4333-8444-555555555555'
    const node = await startFakeNode(t)
    const handled = []
    let polls = 0
    let attempts = 0
    node.resolve = () => {
      attempts++
      if (attempts === 1) throw new RpcError('hub unavailable', 'hub_away')
      if (attempts === 2) throw new RpcError('state loading', 'state_loading')
      return { allow: true }
    }
    const runtime = createDesktopRuntime({
      dir,
      socketPath: node.path,
      refreshMs: 0,
      workingPollMs: 25,
      hubCacheMs: 60000,
      discover: async () => ({}),
      call: async (_hub, method, params) => {
        if (method === 'GetAllCascadeTrajectories') {
          polls++
          return {
            trajectorySummaries: {
              [id]: {
                trajectoryId: id,
                waitingSteps: [{
                  stepIndex: 4,
                  step: { status: 'WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' } },
                }],
              },
            },
          }
        }
        if (method === 'HandleCascadeUserInteraction') {
          handled.push(params)
          if (handled.length === 1) throw Object.assign(new Error('HTTP 500'), { code: 'HTTP 500' })
        }
        return {}
      },
    })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('card retried after unavailable errors and HTTP 500', () => handled.length === 2, 2000)
    assert.equal(attempts, 4)
    assert.equal(node.asked.length, 4)
    assert.equal(new Set(node.asked.slice(0, 3).map(card => card.id)).size, 1, 'unavailable retries must reuse the original interaction ID to rejoin kept hub cards')
    assert.notEqual(node.asked[3].id, node.asked[2].id, 'post-answer delivery failure must still mint a fresh interaction ID')
    assert.deepEqual(handled[1], {
      cascadeId: id,
      interaction: {
        trajectoryId: id,
        stepIndex: 4,
        runCommand: { confirm: true, proposedCommandLine: 'pwd', submittedCommandLine: 'pwd' },
      },
    })
    const settledPolls = polls
    await waitUntil('subsequent polls do not re-ask after successful delivery', () => polls >= settledPolls + 2, 2000)
    assert.equal(node.asked.length, 4)
    runtime.stop()
  }

  // Part 2: when the hub starts disconnected (hub: false), Desktop keeps the session blocked
  // without spamming interaction.create, then immediately sends the waiting card on hub reconnect
  // (even with refreshMs: 0 and workingPollMs: 0). Meanwhile, an ordinary user dismissal
  // ({ dismiss: true } without unavailable) must stay deduplicated across polls and hub reconnects.
  {
    const id = '22222222-3333-4444-8555-666666666666'
    const node = await startFakeNode(t, { hub: false })
    let resolvedReply = { dismiss: true }
    node.resolve = () => resolvedReply
    const runtime = createDesktopRuntime({
      dir,
      socketPath: node.path,
      refreshMs: 0,
      workingPollMs: 0,
      hubCacheMs: 60000,
      discover: async () => ({}),
      call: async (_hub, method) => {
        if (method === 'GetAllCascadeTrajectories') {
          return {
            trajectorySummaries: {
              [id]: {
                trajectoryId: id,
                waitingSteps: [{
                  stepIndex: 2,
                  step: { status: 'WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'ls' } },
                }],
              },
            },
          }
        }
        return {}
      },
    })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('blocked session listed while hub is disconnected', () =>
      node.last('runtime.sessions')?.sessions?.[0]?.status === 'blocked', 2000)
    await node.peer.call('session.rename', { session_id: 'desktop-agy-' + id, title: '' })
    assert.equal(node.asked.length, 0, 'must not spam interaction.create while hub is disconnected')

    node.setHub(true)
    await waitUntil('waiting card sent immediately after hub reconnect', () => node.asked.length === 1, 2000)

    // The user explicitly dismissed the card ({ dismiss: true }); hub bounce must NOT re-pop it.
    node.setHub(false)
    node.setHub(true)
    await node.peer.call('session.rename', { session_id: 'desktop-agy-' + id, title: '' })
    assert.equal(node.asked.length, 1, 'ordinary user dismissal must stay deduplicated across polls and hub reconnects')
  }
})

test('desktop history token carries content-v4 and resets subscribers resubscribing with pre-fix no-tool-media cursors', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-content-v4-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const key = '55555555-6666-4777-8888-999999999999'
  const session_id = 'desktop-agy-' + key
  const folder = join(dir, 'brain', key, '.system_generated', 'logs')
  mkdirSync(folder, { recursive: true })
  const fused = '<USER_REQUEST>\nCheckContent of persona-context:///snapshot.txt:\n<persona-context>\nSnapshot\n</persona-context>\n</USER_REQUEST>'
  writeFileSync(join(folder, 'transcript_full.jsonl'), JSON.stringify({
    step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
    created_at: '2026-12-15T08:00:00Z', content: fused,
  }) + '\n')

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 50,
    refreshMs: 0,
    workingPollMs: 0,
    discover: async () => ({}),
    call: async (_, method) => method === 'GetAllCascadeTrajectories'
      ? { trajectorySummaries: { [key]: { lastModifiedTime: '2026-12-15T08:00:01Z', stepCount: 1 } } } : {},
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const page = await node.peer.call('session.items', { session_id })
  assert.match(page.history, /:no-tool-media:content-v4:/)
  assert.equal(page.items[0].text, 'Check')

  const legacyHistory = page.history.replace(':content-v4:', ':')
  assert.notEqual(legacyHistory, page.history)
  const before = node.all('session.items').length
  await node.peer.call('session.watch', { session_id, since_seq: 1, history: legacyHistory })
  await waitUntil('desktop content-v4 history reset emitted', () =>
    node.all('session.items').slice(before).some(m => m.history === page.history))
})

test('desktop emits is_subagent and parent_session_id for subagent conversations (#14817)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-subagent-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const parentId = '66666666-1111-4222-8333-000000000001'
  const childId = '66666666-1111-4222-8333-000000000002'
  const iso = new Date().toISOString()
  for (const [id, step] of [
    [parentId, { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Main task', created_at: iso }],
    [childId, { step_index: 0, type: 'SYSTEM_MESSAGE', source: 'SYSTEM', content: `[Message] sender=${parentId} sub task`, created_at: iso }],
  ]) {
    const folder = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    writeFileSync(join(folder, 'transcript.jsonl'), JSON.stringify(step) + '\n')
  }

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    discover: async () => ({ dir }),
    call: async (_, method) => method === 'GetAllCascadeTrajectories' ? {
      trajectorySummaries: {
        [parentId]: { lastModifiedTime: iso, stepCount: 1, status: 'CASCADE_RUN_STATUS_RUNNING' },
        [childId]: {
          lastModifiedTime: iso, stepCount: 1, status: 'CASCADE_RUN_STATUS_RUNNING',
          trajectoryMetadata: { parentConversationId: parentId },
        },
      },
    } : {},
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await waitUntil('desktop parent and child listed', () => (node.last('runtime.sessions')?.sessions?.length ?? 0) === 2)

  const byId = Object.fromEntries(node.last('runtime.sessions').sessions.map(r => [r.session_id, r]))
  assert.equal(byId['desktop-agy-' + parentId]?.is_subagent, undefined)
  assert.equal(byId['desktop-agy-' + childId]?.agent_introduced, true)
  assert.equal(byId['desktop-agy-' + childId]?.is_subagent, true)
  assert.equal(byId['desktop-agy-' + childId]?.parent_session_id, 'desktop-agy-' + parentId)
})

test('desktop checks a missing native terminal error after an exported user input', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-ended-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = 'a1b23456-1234-4000-b111-1a0000000001'
  const folder = join(dir, 'brain', id, '.system_generated', 'logs')
  mkdirSync(folder, { recursive: true })
  const iso = new Date().toISOString()
  const file = join(folder, 'transcript.jsonl')
  writeFileSync(file, JSON.stringify({ step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT',
    status: 'DONE', created_at: iso, content: 'Write an outline' }) + '\n')
  const node = await startFakeNode(t)
  const calls = []
  let summary = { lastModifiedTime: iso, trajectoryId: 'test-branch', stepCount: 6, status: 'CASCADE_RUN_STATUS_IDLE' }
  const runtime = createDesktopRuntime({
    dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0, pollMs: 50,
    discover: async () => ({}),
    call: async (_, method, args) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: { [id]: summary } }
      if (method !== 'GetCascadeTrajectorySteps') return {}
      calls.push(args)
      return { steps: [{ type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', status: 'CORTEX_STEP_STATUS_DONE',
        metadata: { createdAt: iso }, errorMessage: { error: {
          userErrorMessage: 'Agent execution terminated due to error.', shortError: 'No capacity available', errorCode: 503,
        } } }] }
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  const row = () => node.last('runtime.sessions')?.sessions?.[0]
  await waitUntil('idle session publishes native failure', () => row()?.turn_error)
  assert.equal(row().turn_error, 'No capacity available')
  assert.equal(row().turn_error_kind, 'transient')
  assert.equal(row().turn_error_code, 'capacity_unavailable')
  assert.equal(row().status, 'idle')
  assert.equal(calls.length, 1)
  assert.equal(calls[0].cascadeId, id)
  assert.equal(calls[0].stepOffset, 5)
  assert.equal(calls[0].disableRehydration, true)
  // The same local files can persist through the next live prompt.
  summary = { ...summary, status: 'CASCADE_RUN_STATUS_RUNNING', waitingSteps: [] }
  await runtime.listNow()
  await waitUntil('a new turn clears the old error', () => row()?.status === 'working')
  assert.equal(row().turn_error, undefined)
  assert.equal(calls.length, 1)
})
