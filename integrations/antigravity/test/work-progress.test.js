import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { extractBackground } from '../lib/background.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { createWorkProgress, exportProgress, ownedTasks, parseStaleWorking, unknownOutcomeText } from '../lib/work-progress.js'

const SESSION = '11111111-2222-4333-8444-555555555555'

test('recovery guidance uses the companion locale', () => {
  assert.equal(unknownOutcomeText('en-US'), 'Result unconfirmed. Check the conversation before retrying.')
  assert.equal(unknownOutcomeText('zh-Hans'), '结果尚未确认。请先查看对话，再重试。')
  assert.equal(unknownOutcomeText('ja-JP'), '結果を確認できません。再試行の前に会話を確認してください。')
})

test('worker protection considers owned tasks beyond the display limit', () => {
  const now = Date.now()
  const steps = Array.from({ length: 70 }, (_, i) => ({
    type: 'GENERIC', step_index: i, status: 'RUNNING',
    created_at: new Date(i === 69 ? now : now - 60_000).toISOString(),
    content: 'Tool is running as a background task with task id: ' + SESSION + '/task-' + (i + 1),
  }))
  const tasks = extractBackground(steps, SESSION, now)
  const worker = { proc: {}, startedAt: now, loadedSessions: new Map(), isSessionLoaded: id => id === SESSION }
  assert.equal(tasks.running.length, 50)
  assert.equal(tasks.runningAll.length, 70)
  assert.deepEqual(ownedTasks(worker, SESSION, tasks).map(task => task.id), [SESSION + '/task-70'])
})

test('foreground evidence reads only the current suffix of a 130,000-step export', () => {
  const base = 129_999
  const steps = Array(base + 1)
  steps[base] = { step_index: base, type: 'SYSTEM_MESSAGE' }
  steps.push(
    { step_index: base + 1, type: 'USER_INPUT', source: 'USER_EXPLICIT' },
    { step_index: base + 2, type: 'PLANNER_RESPONSE', status: 'DONE',
      created_at: '2026-12-01T00:00:05Z', tool_calls: [{ name: 'swarm_wait' }] },
  )
  const guarded = new Proxy(steps, { get(target, key) {
    if (typeof key === 'string' && /^\d+$/.test(key)) assert.ok(Number(key) >= base, 'older prefix was scanned')
    return Reflect.get(target, key)
  } })
  const turn = {
    exportedBaseMax: base, exportBranch: '', inputCount: 10_001,
    foregroundAt: 0, wakeCheckedMax: base, wakeScan: { exportedInputs: 10_001 },
  }
  const exportView = { branch: '', steps: guarded }
  const epoch = Date.parse('2026-12-01T00:00:00Z')
  // A newer steer was written but has no matching input in this export.
  assert.equal(exportProgress({ ...turn, inputCount: 10_002 }, exportView, 30_000, epoch), undefined)
  assert.equal(exportProgress(turn, exportView, 30_000, epoch), 5_000)
  assert.equal(exportProgress(turn, exportView, 70_000, epoch), undefined)
})

test('an attributable native subagent protects its worker across the foreground boundary', (t) => {
  const now = Date.now()
  const child = '22222222-3333-4444-8555-666666666666'
  const other = '12345678-1234-4234-8234-123456789012'
  const dir = mkdtempSync(join(tmpdir(), 'agy-progress-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const work = createWorkProgress(dir, state => state?.status === 'RUNNING', {}, () => {})
  const worker = { proc: {}, startedAt: now, loadedSessions: new Map(), isSessionLoaded: id => id === SESSION }
  const at = new Date(now).toISOString()
  const old = new Date(now - 60_000).toISOString()
  const inventory = { runningAll: [], invokedSubagents: new Map([[child, at]]) }
  assert.equal(work.protectsWorker(worker, SESSION, new Map([[child, { status: 'RUNNING' }]]), inventory, true), true)
  assert.equal(work.protectsWorker(worker, SESSION, new Map([[other, { status: 'RUNNING' }]]), inventory, true), false)
  inventory.invokedSubagents.set(child, old)
  assert.equal(work.protectsWorker(worker, SESSION, new Map([[child, { status: 'RUNNING' }]]), inventory, true), false)
})

test('read-only inspectOnly sessions never own tasks or protect workers', (t) => {
  const now = Date.now()
  const child = '22222222-3333-4444-8555-666666666666'
  const dir = mkdtempSync(join(tmpdir(), 'agy-progress-inspect-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const work = createWorkProgress(dir, state => state?.status === 'RUNNING', {}, () => {})
  const at = new Date(now).toISOString()
  const steps = [{
    type: 'GENERIC', step_index: 0, status: 'RUNNING',
    created_at: at,
    content: 'Tool is running as a background task with task id: ' + SESSION + '/task-1',
  }]
  const tasks = extractBackground(steps, SESSION, now)
  const inventory = { ...tasks, invokedSubagents: new Map([[child, at]]) }
  const inspectWorker = {
    proc: {},
    startedAt: now,
    loadedSessions: new Map([[SESSION, { loadedAt: now, inspectOnly: true }]]),
    isSessionLoaded: () => true,
  }
  assert.deepEqual(ownedTasks(inspectWorker, SESSION, inventory), [])
  assert.equal(work.protectsWorker(inspectWorker, SESSION, new Map([[child, { status: 'RUNNING' }]]), inventory, true), false)
})

test('parseStaleWorking parses step marks and owner records and rejects malformed values', () => {
  assert.deepEqual(parseStaleWorking('0'), { kind: 'step', mark: 0 })
  assert.deepEqual(parseStaleWorking(' 12\n'), { kind: 'step', mark: 12 })
  assert.deepEqual(parseStaleWorking('-1'), { kind: 'step', mark: -1 })
  assert.deepEqual(parseStaleWorking('p:1234:5678'), { kind: 'owner', pid: 1234, childPid: 5678 })
  for (const bad of [undefined, '', '   ', '-2', '1.5', 'NaN', 'p:', 'p:1234', 'p:0:5678', 'p:1234:-1', 'p:1:2:3', 'garbage']) {
    assert.equal(parseStaleWorking(bad), undefined, `reject ${JSON.stringify(bad)}`)
  }
})

test('work.activityAt considers conversation files and active task logs before marking a session quiet', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-activity-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const work = createWorkProgress(dir, state => state?.status === 'RUNNING', {}, () => {})
  const now = Date.now()
  const oldMs = now - 30 * 60_000
  const freshMs = now - 5_000
  const logsDir = join(dir, 'brain', SESSION, '.system_generated', 'logs')
  const tasksDir = join(dir, 'brain', SESSION, '.system_generated', 'tasks')
  mkdirSync(logsDir, { recursive: true })
  mkdirSync(tasksDir, { recursive: true })
  const transcript = join(logsDir, 'transcript_full.jsonl')
  writeFileSync(transcript, '{}\n')
  utimesSync(transcript, new Date(oldMs), new Date(oldMs))

  const quietAt = work.activityAt(SESSION, oldMs, dir, 16 * 60_000, now)
  assert.ok(quietAt > 0 && now - quietAt >= 16 * 60_000, 'old transcript and summary stay quiet')

  const taskLog = join(tasksDir, 'task-1.log')
  writeFileSync(taskLog, 'building...\n')
  utimesSync(taskLog, new Date(freshMs), new Date(freshMs))
  const activeAt = work.activityAt(SESSION, oldMs, dir, 16 * 60_000, now)
  assert.ok(now - activeAt < 60_000, 'fresh task log keeps activity timestamp fresh')
})

test('work.quiet, work.activityAt, and swarmProgress resolve managed-profile conversationDir', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-managed-progress-'))
  const profileDir = mkdtempSync(join(tmpdir(), 'agy-managed-profile-'))
  const workerProfileDir = mkdtempSync(join(tmpdir(), 'agy-managed-worker-profile-'))
  t.after(() => {
    rmSync(dir, { recursive: true, force: true })
    rmSync(profileDir, { recursive: true, force: true })
    rmSync(workerProfileDir, { recursive: true, force: true })
  })

  const onlyDb = '33333333-4444-4555-8666-777777777777'
  const workerUnindexed = '44444444-5555-4666-8777-888888888888'
  const workerIndexed = '55555555-6666-4777-8888-999999999999'
  const profileMap = new Map([
    [SESSION, profileDir],
    [onlyDb, profileDir],
    [workerIndexed, workerProfileDir],
  ])
  const work = createWorkProgress(dir, state => state?.status === 'RUNNING', {}, () => {}, id => profileMap.get(id) ?? dir)
  const now = Date.now()
  const oldMs = now - 5 * 60_000
  const freshMs = now - 5_000

  // 1. Old brain transcript + fresh managed-profile DB WAL: must NOT be quiet.
  const logsDir = join(dir, 'brain', SESSION, '.system_generated', 'logs')
  const convDir = join(profileDir, 'conversations')
  mkdirSync(logsDir, { recursive: true })
  mkdirSync(convDir, { recursive: true })
  const transcript = join(logsDir, 'transcript_full.jsonl')
  writeFileSync(transcript, '{}\n')
  utimesSync(transcript, new Date(oldMs), new Date(oldMs))
  const wal = join(convDir, `${SESSION}.db-wal`)
  writeFileSync(wal, 'active')
  utimesSync(wal, new Date(freshMs), new Date(freshMs))
  assert.equal(work.quiet(SESSION), false, 'fresh managed-profile db-wal keeps quiet() false')
  assert.ok(now - work.activityAt(SESSION, oldMs, undefined, 16 * 60_000, now) < 60_000, 'activityAt defaults to convDirOf(id)')

  // Once the managed-profile DB WAL ages past 60s, quiet() becomes true.
  utimesSync(wal, new Date(oldMs), new Date(oldMs))
  assert.equal(work.quiet(SESSION), true, 'aged managed-profile db-wal allows quiet() true')

  // 2. Managed-profile session with only conversations/<id>.db and no brain transcript yet.
  const onlyDbPath = join(convDir, `${onlyDb}.db`)
  writeFileSync(onlyDbPath, 'sqlite')
  utimesSync(onlyDbPath, new Date(oldMs), new Date(oldMs))
  assert.equal(work.quiet(onlyDb), true, 'aged managed-profile db settles quiet even without brain logs')

  // 3. Managed-profile swarm workers protect coordinator worker even before child is indexed.
  const swarmDir = join(dir, 'brain', SESSION, '.system_generated', 'swarm')
  mkdirSync(swarmDir, { recursive: true })
  writeFileSync(join(swarmDir, 'members.json'), JSON.stringify({
    members: {
      coordinator: { conversation_id: SESSION, role: 'coordinator' },
      workerA: { conversation_id: workerUnindexed, role: 'worker' },
    },
  }))
  const unindexedChildWal = join(convDir, `${workerUnindexed}.db-wal`)
  writeFileSync(unindexedChildWal, 'working')
  utimesSync(unindexedChildWal, new Date(freshMs), new Date(freshMs))
  const worker = { proc: {}, startedAt: now - 10_000, loadedSessions: new Map(), isSessionLoaded: id => id === SESSION }
  assert.equal(
    work.protectsWorker(worker, SESSION, new Map([[workerUnindexed, { status: 'RUNNING' }]]), { runningAll: [] }, true),
    true,
    'unindexed swarm worker falls back to coordinator managed profile dir',
  )

  // 4. Swarm worker indexed in its own managed profile dir uses its own convDirOf(child).
  writeFileSync(join(swarmDir, 'members.json'), JSON.stringify({
    members: {
      coordinator: { conversation_id: SESSION, role: 'coordinator' },
      workerB: { conversation_id: workerIndexed, role: 'worker' },
    },
  }))
  const workerConvDir = join(workerProfileDir, 'conversations')
  mkdirSync(workerConvDir, { recursive: true })
  const indexedChildDb = join(workerConvDir, `${workerIndexed}.db`)
  writeFileSync(indexedChildDb, 'working')
  utimesSync(indexedChildDb, new Date(freshMs), new Date(freshMs))
  assert.equal(
    work.protectsWorker(worker, SESSION, new Map([[workerIndexed, { status: 'RUNNING' }]]), { runningAll: [] }, true),
    true,
    'indexed swarm worker resolves its own managed profile dir',
  )
})

test('runtime wires conversationDir into work.quiet for managed-profile UNSPECIFIED sessions', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-runtime-managed-quiet-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const profileDir = join(home, '.persona', 'agy-profiles', 'work', 'home', '.gemini', 'antigravity-cli')
  const logsDir = join(agyDir, 'brain', SESSION, '.system_generated', 'logs')
  const convDir = join(profileDir, 'conversations')
  mkdirSync(logsDir, { recursive: true })
  mkdirSync(convDir, { recursive: true })

  const now = Date.now()
  const oldMs = now - 5 * 60_000
  const oldIso = new Date(oldMs).toISOString()
  const transcriptPath = join(logsDir, 'transcript_full.jsonl')
  writeFileSync(transcriptPath, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: oldIso, content: 'hi' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: oldIso, content: 'done' },
  ].map(s => JSON.stringify(s)).join('\n') + '\n')
  utimesSync(transcriptPath, new Date(oldMs), new Date(oldMs))

  // Fresh WAL in the managed profile's conversations dir keeps work.quiet(SESSION) false.
  const walPath = join(convDir, `${SESSION}.db-wal`)
  writeFileSync(walPath, 'active-write')
  utimesSync(walPath, new Date(now), new Date(now))

  const db = new DatabaseSync(join(profileDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(
    SESSION, 'CASCADE_RUN_STATUS_UNSPECIFIED', 2, 'Managed Quiet', JSON.stringify([`file://${home}`]), oldIso,
  )
  db.close()

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home,
    agyDir,
    agyBin: join(home, 'missing-agy'),
    socketPath: node.path,
    exportPollMs: 50,
    watchPollMs: 50,
  })
  runtime.start()
  t.after(() => runtime.stop())
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions?.find(s => s.session_id === `agy-${SESSION}`)
  await until('managed-profile session listed', () => !!row())
  assert.equal(row().status, 'unknown', 'fresh managed-profile db-wal prevents premature quietUnspecified -> idle')
})
