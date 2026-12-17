import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createDesktopRuntime } from '../lib/desktop.js'
import { completedReply, readTranscript, rememberObservedWake, stepsToItems, transcriptStatus } from '../lib/map.js'
import { completionDue, createTurnCompletions, scanLiveWakes, turnCompletionEvidence } from '../lib/turn-lifecycle.js'
import { createWorkProgress } from '../lib/work-progress.js'

const AT0 = '2026-11-24T08:00:00Z'
const AT1 = '2026-11-24T08:00:01Z'
const AT2 = '2026-11-24T08:00:02Z'
const PARENT = '00000000-0000-4000-8000-000000000001'
const CHILD = '00000000-0000-4000-8000-000000000002'
const wrapSystem = (inner) =>
  `The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n${inner}\n</SYSTEM_MESSAGE>`
const systemNotice = (sender, content) =>
  wrapSystem(`[Message] timestamp=${AT1} sender=${sender} priority=MESSAGE_PRIORITY_HIGH content=${content}`)

test('completedReply and transcriptStatus accept CORTEX_STEP_STATUS_DONE/FINISHED and reject errored DONE', () => {
  const idle = { status: 'CASCADE_RUN_STATUS_IDLE', step_count: 1 }
  for (const status of ['DONE', 'FINISHED', 'CORTEX_STEP_STATUS_DONE', 'CORTEX_STEP_STATUS_FINISHED']) {
    const reply = { step_index: 0, type: 'PLANNER_RESPONSE', status, created_at: AT0, content: 'All set.' }
    assert.equal(completedReply(reply), true, `completedReply should accept ${status}`)
    assert.equal(transcriptStatus([reply], idle), 'done', `transcriptStatus should report done for ${status}`)
  }
  assert.equal(completedReply(undefined), false)
  assert.equal(
    completedReply({ step_index: 0, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'Upstream 503', error: 'upstream 503' }),
    false,
  )
})

test('applyTranscriptLine updates earlier CORTEX_STEP_STATUS_RUNNING steps in place without truncating later steps', (t) => {
  const brainDir = mkdtempSync(join(tmpdir(), 'agy-cortex-inplace-'))
  t.after(() => rmSync(brainDir, { recursive: true, force: true }))
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const lines = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'Run check' },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, tool_calls: [{ name: 'run_command', args: { CommandLine: 'echo ok' } }] },
    { step_index: 2, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_RUNNING', created_at: AT1, content: 'running...' },
    { step_index: 3, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT2, content: 'Later step' },
    // Out-of-order terminal update for step 2 must update step 2 in place and keep step 3 intact.
    { step_index: 2, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT1, content: 'done output' },
  ]
  writeFileSync(join(logs, 'transcript.jsonl'), lines.map((l) => JSON.stringify(l)).join('\n') + '\n')

  const { steps } = readTranscript(brainDir, true)
  assert.deepEqual(
    steps.map((s) => [s.step_index, s.status, s.content]),
    [
      [0, 'CORTEX_STEP_STATUS_DONE', 'Run check'],
      [1, 'CORTEX_STEP_STATUS_DONE', undefined],
      [2, 'CORTEX_STEP_STATUS_DONE', 'done output'],
      [3, 'CORTEX_STEP_STATUS_DONE', 'Later step'],
    ],
  )
})

test('stepsToItems handles CORTEX_STEP_STATUS_DONE plan updates, CORTEX_STEP_STATUS_ERROR tool results, and CORTEX_STEP_TYPE_SYSTEM_MESSAGE notices', (t) => {
  const report = systemNotice('system', `Subagent ${CHILD} has gone idle. This was the subagent's most recent response: Done.`)
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'Track plan' },
    {
      step_index: 1,
      type: 'PLANNER_RESPONSE',
      status: 'CORTEX_STEP_STATUS_DONE',
      created_at: AT0,
      tool_calls: [
        { name: 'default_api:update_steps', args: { steps: [{ title: 'Verify enums', status: 'done' }] } },
        { name: 'default_api:run_command', args: { CommandLine: 'false' } },
      ],
    },
    { step_index: 2, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'Updated plan.' },
    { step_index: 3, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_ERROR', created_at: AT0, content: 'exit status 1' },
    { step_index: 4, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'Waiting on worker.' },
    { step_index: 5, type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE', source: 'SYSTEM', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT1, content: report },
    { step_index: 6, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT2, content: 'Worker complete.' },
  ]

  const mapped = stepsToItems(steps)
  const toolResults = mapped.items.filter((it) => it.kind === 'tool_result')
  assert.equal(toolResults.length, 2)
  assert.ok(toolResults[0].plan_snapshot, 'update_steps GENERIC result with CORTEX_STEP_STATUS_DONE should attach plan_snapshot')
  assert.equal(mapped.plan?.done, 1, 'update_steps GENERIC result with CORTEX_STEP_STATUS_DONE should populate mapped.plan')
  assert.equal(toolResults[0].is_error, false)
  assert.equal(toolResults[1].is_error, true, 'GENERIC tool_result with CORTEX_STEP_STATUS_ERROR should set is_error=true')

  const notices = mapped.items.filter((it) => it.kind === 'notice')
  assert.deepEqual(
    notices.map((it) => [it.task?.title, it.wake]),
    [['Done.', undefined], [undefined, true]],
    'CORTEX_STEP_TYPE_SYSTEM_MESSAGE should emit task notice and preserve wake notice on resumed planner reply',
  )

  // Single-item lookup (skip-range path) must also recognize CORTEX_STEP_TYPE_SYSTEM_MESSAGE as marking wake state.
  const wakeNotice = notices.find((it) => it.wake === true)
  assert.ok(wakeNotice, 'expected wake notice item')
  const targeted = stepsToItems(steps, { targetItemId: wakeNotice.id })
  assert.deepEqual(targeted.items.map((it) => [it.id, it.wake]), [[wakeNotice.id, true]], 'skip-range scan must track CORTEX_STEP_TYPE_SYSTEM_MESSAGE wake state')

  // rememberObservedWake must not write a wake receipt when a CORTEX_STEP_TYPE_SYSTEM_MESSAGE already bridges the wake.
  const brainDir = mkdtempSync(join(tmpdir(), 'agy-cortex-wake-'))
  t.after(() => rmSync(brainDir, { recursive: true, force: true }))
  rememberObservedWake(brainDir, steps, 5)
  assert.equal(existsSync(join(brainDir, '.persona-observed-wakes')), false, 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE already accounts for wake')

  // Positive control: without the bridging system message, rememberObservedWake writes .persona-observed-wakes.
  const controlDir = mkdtempSync(join(tmpdir(), 'agy-cortex-wake-control-'))
  t.after(() => rmSync(controlDir, { recursive: true, force: true }))
  rememberObservedWake(controlDir, [...steps.slice(0, 5), steps[6]], 5)
  assert.equal(existsSync(join(controlDir, '.persona-observed-wakes')), true, 'positive control must write .persona-observed-wakes without system message')
})

test('work-progress foreground recognizes default_api:swarm_wait and CORTEX_STEP_STATUS_RUNNING/PENDING GENERIC steps', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-cortex-swarm-wait-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const swarmDir = join(dir, 'brain', PARENT, '.system_generated', 'swarm')
  mkdirSync(swarmDir, { recursive: true })
  writeFileSync(join(swarmDir, 'members.json'), JSON.stringify({
    title: 'swarm',
    members: {
      lead: { conversation_id: PARENT, role: 'coordinator' },
      worker: { conversation_id: CHILD, role: 'worker', killed: false },
    },
  }))
  const childLogs = join(dir, 'brain', CHILD, '.system_generated', 'logs')
  mkdirSync(childLogs, { recursive: true })
  writeFileSync(join(childLogs, 'transcript.jsonl'), '{}\n')

  const wp = createWorkProgress(dir, (s) => s?.status === 'CASCADE_RUN_STATUS_RUNNING', {
    grace: 5_000, quiet: 10_000, probe: 5_000, limit: 10_000, epoch: Date.now() - 20_000,
  }, () => {})
  const worker = { proc: {}, startedAt: Date.now() - 10_000, loadedSessions: new Map(), isSessionLoaded: () => true }
  const states = () => new Map([[CHILD, { status: 'CASCADE_RUN_STATUS_RUNNING' }]])
  const tasks = () => ({ runningAll: [] })

  for (const status of ['CORTEX_STEP_STATUS_RUNNING', 'CORTEX_STEP_STATUS_PENDING']) {
    const exported = {
      history: 'h1',
      branch: 'b1',
      steps: [
        { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'go' },
        { step_index: 1, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, tool_calls: [{ name: 'default_api:swarm_wait', args: {} }] },
        { step_index: 2, type: 'GENERIC', status, created_at: AT1, content: 'waiting' },
      ],
    }
    const turn = {
      baseMaxIndex: -1,
      exportedBaseMax: -1,
      exportBranch: 'b1',
      inputCount: 1,
      foregroundAt: 0,
      wakeCheckedMax: -1,
      streamingText: '',
      activeThoughtStep: null,
      pendingThought: '',
      liveSteps: [],
      wakeScan: { exportedInputs: 1 },
    }
    const decision = wp.foreground(worker, PARENT, turn, exported, 10_000, states, tasks)
    assert.deepEqual(decision, { kind: 'background' }, `default_api:swarm_wait + ${status} should yield background`)
  }
})

test('turn-lifecycle handles CORTEX_STEP_TYPE_SYSTEM_MESSAGE wakes and CORTEX_STEP_STATUS_* tool/done statuses', () => {
  // 1) liveWakes recognizes CORTEX_STEP_TYPE_SYSTEM_MESSAGE after a completed reply.
  const wakeSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'start' },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'Waiting on background job.' },
    { step_index: 2, type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE', source: 'SYSTEM', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT1, content: systemNotice('system', 'done') },
    { step_index: 3, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT2, content: 'Resumed reply.' },
  ]
  const wakeTurn = {
    exportedBaseMax: -1,
    wakeCheckedMax: -1,
    inputCount: 1,
    exportBaseInputs: 0,
    priorPending: [],
  }
  const wakes = scanLiveWakes(wakeTurn, wakeSteps, true)
  assert.equal(wakes.length, 1, 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE must be detected as a live wake')
  assert.equal(wakes[0].idx, 2)
  assert.equal(wakes[0].hasWork, true)

  // 2) completionDue must not settle while a live tool step is CORTEX_STEP_STATUS_RUNNING.
  assert.equal(
    completionDue({
      foregroundAt: 0,
      streamingText: 'Working...',
      activeThoughtStep: null,
      pendingThought: '',
      liveSteps: [{ step_index: 1, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_RUNNING', tool_calls: [{ name: 'run_command' }] }],
    }, 10_000, 5_000, 10_000),
    false,
    'CORTEX_STEP_STATUS_RUNNING tool call must block premature completionDue',
  )

  // 3) turnCompletionEvidence and settlement store accept CORTEX_STEP_STATUS_DONE GENERIC steps.
  const genStep = { step_index: 2, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT1, content: 'tool done' }
  const ev = turnCompletionEvidence('h1', genStep)
  assert.ok(ev?.idle, 'turnCompletionEvidence should emit idle hash for GENERIC with CORTEX_STEP_STATUS_DONE')

  const written = new Map()
  const store = createTurnCompletions({
    read: (id) => written.get(id) ?? '',
    write: (id, value) => written.set(id, value),
  })
  const base = { history: 'h0', branch: 'b1', steps: [] }
  const exported = {
    history: 'h1',
    branch: 'b1',
    steps: [
      { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'run tool' },
      { step_index: 1, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, tool_calls: [{ name: 'run_command' }] },
      genStep,
    ],
  }
  store.rememberSettledTurn(PARENT, {
    base,
    exportBranch: 'b1',
    exportedBaseMax: -1,
    inputCount: 1,
    foregroundAt: 0,
    streamingText: '',
    activeThoughtStep: null,
    pendingThought: '',
    liveSteps: [genStep],
    toolActivity: true,
    liveToolsById: new Map([['t1', {}]]),
  }, exported)
  assert.equal(store.matchesSettledTurn(PARENT, exported), 'idle')
  assert.equal(store.matchesSettledMeta(PARENT, {
    history: 'h1',
    branch: 'b1',
    lastRelevant: genStep,
    explicitInputCount: 1,
    genericAfterBase: () => 1,
  }), 'idle')
  assert.ok(written.get(PARENT)?.startsWith('idle:'), 'settlement marker should persist idle hash for CORTEX_STEP_STATUS_DONE GENERIC')
})

test('desktop runtime status reports done for CORTEX_STEP_STATUS_DONE and idle for errored DONE planner reply', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-cortex-status-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const doneId = PARENT
  const errId = CHILD
  const writeSteps = (id, steps) => {
    const folder = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    writeFileSync(join(folder, 'transcript.jsonl'), steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  }
  writeSteps(doneId, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT0, content: 'Hi' },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: AT1, content: 'Finished cleanly.' },
  ])
  writeSteps(errId, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT0, content: 'Hi' },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: AT1, content: 'Upstream 503', error: 'upstream 503' },
  ])

  const now = new Date().toISOString()
  const node = await startFakeNode(t, { strict: true })
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 50,
    pollMs: 50,
    discover: async () => ({}),
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [doneId]: { trajectoryId: 't-done', lastModifiedTime: now, status: 'CASCADE_RUN_STATUS_IDLE' },
            [errId]: { trajectoryId: 't-err', lastModifiedTime: now, status: 'CASCADE_RUN_STATUS_IDLE' },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await until('two desktop sessions listed', () => (node.last('runtime.sessions')?.sessions?.length ?? 0) === 2)
  const byId = new Map(node.last('runtime.sessions').sessions.map((s) => [s.session_id, s]))
  assert.equal(byId.get(`desktop-agy-${doneId}`)?.status, 'done', 'CORTEX_STEP_STATUS_DONE reply should be done')
  assert.equal(byId.get(`desktop-agy-${errId}`)?.status, 'idle', 'DONE planner reply with error should be idle')
})
