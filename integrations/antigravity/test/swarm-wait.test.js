import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { DatabaseSync } from 'node:sqlite'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { toPersonaId } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { FOREGROUND_LIMIT_MS, PROBE_MS, unknownOutcomeText } from '../lib/work-progress.js'

// #29258: a coordinator parked in swarm_wait sends no ACP updates while its native Swarm workers run in the same
// agy acp process. The coordinator can release its foreground while that worker continues to report.

const FAKE = fileURLToPath(new URL('./fake-acp-cancel.mjs', import.meta.url))
const SESSION = '0c7d2c4e-5b1a-4f3e-9a6d-2f8b1c3d4e5f' // the coordinator the fake agent opens
const WORKER = '7a1e2b3c-4d5e-4f60-8a7b-9c0d1e2f3a4b'
const SLOW = 15_000

async function swarmRuntime(t) {
  let elapsed = 0
  const dir = mkdtempSync(join(tmpdir(), 'agy-swarm-'))
  const record = join(dir, 'record.jsonl')
  writeFileSync(record, '')
  const received = () => readFileSync(record, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line))
  t.after(() => {
    for (const m of received()) {
      if (m.started) {
        try {
          process.kill(m.started, 'SIGKILL')
        } catch {}
      }
    }
    rmSync(dir, { recursive: true, force: true })
  })
  const agyBin = join(dir, 'agy')
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' --record '${record}' "$@"\n`)
  chmodSync(agyBin, 0o755)
  const agyDir = join(dir, 'config')
  const swarmDir = join(agyDir, 'brain', SESSION, '.system_generated', 'swarm')
  mkdirSync(swarmDir, { recursive: true })
  // The roster agy's swarm writes under the coordinator (its board sidecar documents the shape).
  const roster = join(swarmDir, 'members.json')
  writeFileSync(roster, JSON.stringify({
    title: 'split the work',
    members: {
      lead: { conversation_id: SESSION, role: 'coordinator', wake_mode: 'mentions' },
      build: { conversation_id: WORKER, role: 'worker', wake_mode: 'mentions', killed: false },
    },
  }))
  const workerLogs = join(agyDir, 'brain', WORKER, '.system_generated', 'logs')
  mkdirSync(workerLogs, { recursive: true })
  const workerTranscript = join(workerLogs, 'transcript.jsonl')
  writeFileSync(workerTranscript, '{}\n')
  const old = new Date(Date.now() - 3_600_000)
  utimesSync(workerTranscript, old, old)

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.close()
  const workerStatus = (status) => {
    const conn = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
    try {
      conn.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 3, ?, ?, ?)')
        .run(WORKER, status, 'build', '[]', new Date().toISOString())
    } finally {
      conn.close()
    }
  }
  // The worker takes a step: agy appends to its transcript.
  let workerIndex = 0
  const workerStep = () => appendFileSync(workerTranscript, JSON.stringify({
    step_index: workerIndex++, type: 'PLANNER_RESPONSE', status: 'RUNNING', content: 'Working on the build.',
  }) + '\n')

  const logs = []
  const n = await startFakeNode(t)
  n.resolve = () => new Promise(() => {})
  const runtime = createAgyRuntime({
    agyBin, agyDir, home: dir, socketPath: n.path, exportPollMs: 20,
    workClock: () => elapsed,
    log: line => logs.push(line),
  })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready
  const logsDir = join(agyDir, 'brain', SESSION, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const transcript = join(logsDir, 'transcript_full.jsonl')
  let stepIndex = 0
  const exportStep = (type, data) => appendFileSync(transcript, JSON.stringify({
    step_index: stepIndex++, type, status: 'DONE', created_at: new Date().toISOString(), ...data,
  }) + '\n')
  const start = async ({ dependency = true } = {}) => {
    const { session } = await n.peer.call('session.start', { cwd: dir, prompt: 'ignore-cancel' })
    assert.equal(session.session_id, toPersonaId(SESSION))
    await until('coordinator prompt is open', () => received().some(r => r.method === 'session/prompt'), SLOW)
    exportStep('USER_INPUT', { source: 'USER_EXPLICIT', content: 'ignore-cancel' })
    if (dependency) {
      exportStep('PLANNER_RESPONSE', { tool_calls: [{ name: 'swarm_wait', args: {} }] })
      exportStep('GENERIC', { status: 'RUNNING', content: 'Waiting for the Swarm.' })
    }
    return session.session_id
  }
  const row = (pid) => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
  const has = (text) => logs.filter((line) => line.includes(text)).length
  const advance = ms => { elapsed += ms }
  return { n, received, start, row, has, workerStatus, workerStep, advance, exportStep, roster }
}

test('an explicitly awaited Swarm keeps running and reports after the foreground limit', async (t) => {
  const { n, received, start, row, has, workerStatus, workerStep, advance, exportStep } = await swarmRuntime(t)
  workerStatus('CASCADE_RUN_STATUS_RUNNING')
  const pid = await start()
  // The prompt reaches ACP before the fake node necessarily sees the first
  // session snapshot. Start the probe only after the coordinator is visible.
  await until('working coordinator published', () => row(pid)?.status === 'working', SLOW)
  workerStep()
  advance(PROBE_MS)
  await until('the runtime sampled the advancing Swarm', () => has('"swarm":true') === 1, SLOW)
  assert.equal(row(pid)?.status, 'working')
  workerStep()
  advance(FOREGROUND_LIMIT_MS - PROBE_MS)
  await until('foreground was handed back', () => row(pid)?.status === 'idle', SLOW)
  assert.equal(row(pid).turn_error, undefined)

  // The late result arrives through the same resident worker and can open another model response.
  workerStep()
  workerStatus('CASCADE_RUN_STATUS_IDLE')
  const at = new Date().toISOString()
  exportStep('SYSTEM_MESSAGE', {
    content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${at} sender=${WORKER} priority=MESSAGE_PRIORITY_HIGH content=Build finished.\n</SYSTEM_MESSAGE>`,
  })
  exportStep('PLANNER_RESPONSE', { content: 'The Swarm finished the build.' })
  await until('the late response is settled', () => row(pid)?.last_text === 'The Swarm finished the build.' && row(pid)?.status === 'done', SLOW)
  const { items } = await n.peer.call('session.items', { session_id: pid })
  assert.ok(items.some(item => item.text === 'The Swarm finished the build.'))
  await n.peer.call('session.send', { session_id: pid, text: 'reply' })
  await until('the same worker processes the next prompt', () => row(pid)?.last_text === 'Finished.', SLOW)
  assert.equal(received().filter(m => m.started).length, 1)
  assert.equal(received().filter(m => m.method === 'session/cancel').length, 0)
})

for (const scenario of ['static running', 'idle worker', 'no dependency', 'unreadable roster']) {
  test(`a coordinator releases an unknown result with ${scenario}`, async (t) => {
    const swarm = await swarmRuntime(t)
    swarm.workerStatus(scenario === 'idle worker' ? 'CASCADE_RUN_STATUS_IDLE' : 'CASCADE_RUN_STATUS_RUNNING')
    const pid = await swarm.start({ dependency: scenario !== 'no dependency' })
    if (scenario !== 'static running') swarm.workerStep()
    if (scenario === 'unreadable roster') writeFileSync(swarm.roster, '{')
    swarm.advance(FOREGROUND_LIMIT_MS)
    await until('the coordinator releases the foreground', () => swarm.row(pid)?.status === 'idle' && swarm.row(pid)?.turn_error, SLOW)
    assert.equal(swarm.row(pid).turn_error, unknownOutcomeText())
    assert.equal(swarm.received().filter(m => m.started).length, 1)
    assert.equal(swarm.received().filter(m => m.method === 'session/cancel').length, 0)
  })
}
