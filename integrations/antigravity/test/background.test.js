import assert from 'node:assert/strict'
import { test } from 'node:test'
import { backgroundRow, extractBackground, nonDaemonShell, priorBackgroundNotice, runningLimit } from '../lib/background.js'

const conversation = '11111111-2222-4333-8444-555555555555'
const id = `${conversation}/task-1`
const started = '2026-06-01T10:00:00Z'
const fired = '2026-06-01T10:01:01Z'

function bgStep(step_index, status, created_at, taskNum, description, extra = {}) {
  return {
    step_index,
    type: 'GENERIC',
    status,
    created_at,
    content: `Created At: ${created_at}\nTool is running as a background task with task id: ${conversation}/task-${taskNum}\nTask Description: ${description}`,
    ...extra,
  }
}

function systemMessage(step_index, created_at, content) {
  return { step_index, type: 'SYSTEM_MESSAGE', created_at, content }
}

test('reconciles immutable RUNNING task starts with completion message timestamps', () => {
  const short = `${conversation}/task-2`
  const outcome = {
    type: 'SYSTEM_MESSAGE', step_index: 2, status: 'DONE',
    content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${fired} sender=system priority=MESSAGE_PRIORITY_HIGH content=Task id "${short}" finished with result: OK\n</SYSTEM_MESSAGE>`,
  }
  const { running, ended } = extractBackground([
    bgStep(0, 'RUNNING', started, 1, 'Still running', { created_at: undefined }),
    bgStep(1, 'RUNNING', started, 2, 'Check output', { created_at: undefined }),
    outcome,
  ], conversation)
  assert.deepEqual(running.map((task) => [task.id, task.started_at]), [[id, started]])
  assert.deepEqual(ended.map((task) => [task.id, task.status, task.ended_at]), [[short, 'completed', fired]])
})

const cases = [
  { name: 'timer duration', args: { DurationSeconds: 60 }, description: 'Check status', completed: true },
  { name: 'timer description', completed: true },
  { name: 'cron expression', args: { CronExpression: '0 * * * *' } },
  { name: 'cron description', args: { DurationSeconds: '60' }, description: 'Cron: 0 * * * *' },
  { name: 'cron iteration', args: { DurationSeconds: '60' }, message: 'Check again (iteration 1)' },
  { name: 'timer prompt containing still running', args: { DurationSeconds: '60' }, message: 'Check build progress if still running', completed: true },
  { name: 'heartbeat', args: { DurationSeconds: '60' }, message: 'Task is still running' },
  { name: 'heartbeat with notice prefix', args: { DurationSeconds: '60' }, message: '[Notice] Task is still running' },
  { name: 'heartbeat with task id', args: { DurationSeconds: '60' }, message: 'Task id "task-3" is still running' },
  { name: 'different sender', sender: `${id}0` },
]

for (const { name, args, description = 'Timer: 60s', sender = id, message = 'Check again', completed } of cases) {
  test(`AGY schedule message: ${name}`, () => {
    const { running, ended } = extractBackground([
      { type: 'PLANNER_RESPONSE', tool_calls: [{ name: 'schedule', args }] },
      { type: 'GENERIC', status: 'RUNNING', created_at: started,
        content: `Tool is running as a background task with task id: ${id}\nTask Description: ${description}` },
      { type: 'SYSTEM_MESSAGE', created_at: fired,
        content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${started} sender=${sender} priority=MESSAGE_PRIORITY_HIGH content=${message}\n</SYSTEM_MESSAGE>` },
    ], conversation)
    const task = { id, kind: 'monitor', description, started_at: started }
    assert.deepEqual(running, completed ? [] : [task])
    assert.deepEqual(ended, completed ? [{ ...task, status: 'completed', ended_at: fired }] : [])
  })
}

test('AGY server restart notice kills prior running tasks and keeps later tasks running', () => {
  const completedAt = '2026-06-01T10:01:00Z'
  const restartedAt = '2026-06-01T10:05:00Z'
  const resumedAt = '2026-06-01T10:06:00Z'
  const notice = `The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=${restartedAt} sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`
  const { running, ended } = extractBackground([
    {
      step_index: 0,
      type: 'PLANNER_RESPONSE',
      created_at: started,
      tool_calls: [
        { name: 'run_command', args: { CommandLine: 'npm test' } },
        { name: 'schedule', args: { CronExpression: '*/5 * * * *' } },
        { name: 'run_workflow' },
      ],
    },
    bgStep(1, 'RUNNING', started, 1, 'Run tests'),
    bgStep(2, 'RUNNING', started, 2, 'Cron: */5 * * * * Poll'),
    bgStep(3, 'DONE', started, 3, 'Already completed', { updated_at: completedAt }),
    systemMessage(4, restartedAt, notice),
    {
      step_index: 5,
      type: 'PLANNER_RESPONSE',
      created_at: resumedAt,
      tool_calls: [{ name: 'run_command', args: { CommandLine: 'npm run build' } }],
    },
    bgStep(6, 'RUNNING', resumedAt, 4, 'Build after restart'),
  ], conversation)
  assert.deepEqual(running.map(t => t.id), [`${conversation}/task-4`])
  assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [
    [`${conversation}/task-3`, 'completed', completedAt],
    [`${conversation}/task-1`, 'killed', restartedAt],
    [`${conversation}/task-2`, 'killed', restartedAt],
  ])
})

test('AGY server restart notice handles bare notices, message timestamp fallback, same-timestamp order, and ignores non-restart messages', () => {
  const restartedAt = '2026-06-01T10:05:00Z'
  const secondRestartAt = '2026-06-01T10:10:00Z'
  const afterSecondAt = '2026-06-01T10:11:00Z'

  // Bare notice with preamble wrapper.
  {
    const bare = 'The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>'
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Prior task'),
      systemMessage(1, restartedAt, bare),
    ], conversation)
    assert.deepEqual(running, [])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [[`${conversation}/task-1`, 'killed', restartedAt]])
  }

  // Fallback to [Message] timestamp when step.created_at is omitted.
  {
    const wrapped = `<SYSTEM_MESSAGE>\n[Message] timestamp=${restartedAt} sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Prior task'),
      { step_index: 1, type: 'SYSTEM_MESSAGE', content: wrapped },
    ], conversation)
    assert.deepEqual(running, [])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [[`${conversation}/task-1`, 'killed', restartedAt]])
  }

  // Same-timestamp tie-break and multiple restarts preserve earliest restart per task.
  {
    const msg = (ts) => `<SYSTEM_MESSAGE>\n[Message] timestamp=${ts} sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', restartedAt, 1, 'Before first restart same ts'),
      systemMessage(1, restartedAt, msg(restartedAt)),
      bgStep(2, 'RUNNING', restartedAt, 2, 'After first restart same ts'),
      systemMessage(3, secondRestartAt, msg(secondRestartAt)),
      bgStep(4, 'RUNNING', afterSecondAt, 3, 'After second restart'),
    ], conversation)
    assert.deepEqual(running.map(t => t.id), [`${conversation}/task-3`])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [
      [`${conversation}/task-1`, 'killed', restartedAt],
      [`${conversation}/task-2`, 'killed', secondRestartAt],
    ])
  }

  // Quoted restart text from a task sender or a subagent idle report must not kill running tasks.
  {
    const fromTask = `<SYSTEM_MESSAGE>\n[Message] timestamp=${restartedAt} sender=${conversation}/task-1 priority=MESSAGE_PRIORITY_HIGH content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`
    const fromSubagentReport = `<SYSTEM_MESSAGE>\n[Message] timestamp=${restartedAt} sender=system priority=MESSAGE_PRIORITY_HIGH content=Subagent 00000000-0000-4000-8000-000000000002 has gone idle. This was the subagent's most recent response: All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Echo test output'),
      bgStep(1, 'RUNNING', started, 2, 'Still alive'),
      systemMessage(2, restartedAt, fromTask),
      systemMessage(3, restartedAt, fromSubagentReport),
    ], conversation)
    assert.deepEqual(running.map(t => t.id), [`${conversation}/task-1`, `${conversation}/task-2`])
    assert.deepEqual(ended, [])
  }

  // Updated Antigravity notice stops background tasks while auto-resuming subagents.
  {
    const childId = '00000000-0000-4000-8000-000000000009'
    const invokedChildId = '00000000-0000-4000-8000-000000000010'
    const bgOnlyRestart = `The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=${restartedAt} sender=system priority=MESSAGE_PRIORITY_NORMAL content=[Notice] All your background tasks have been stopped due to server restart. Interrupted subagents are being resumed automatically and may report back on their own. Please resume your work and restart tasks as needed.\n</SYSTEM_MESSAGE>`
    const plannerBefore = {
      step_index: 0,
      type: 'PLANNER_RESPONSE',
      created_at: started,
      tool_calls: [
        { name: 'run_command', args: { CommandLine: 'npm test' } },
        { name: 'schedule', args: { CronExpression: '*/5 * * * *' } },
        { name: 'invoke_subagent' },
        { name: 'invoke_subagent' },
      ],
    }
    const subagentStart = {
      step_index: 3,
      type: 'GENERIC',
      status: 'RUNNING',
      created_at: started,
      content: `Tool is running as a background task with task id: ${conversation}/task-3\nSubagent conversationId: ${childId}`,
    }
    const subagentReceipt = {
      step_index: 4,
      type: 'GENERIC',
      status: 'DONE',
      created_at: started,
      content: `Created the following subagent:\n{"conversationId":"${invokedChildId}"}\nThe subagent will send you a message when it has completed.`,
    }
    const { running, ended, invokedSubagents } = extractBackground([
      plannerBefore,
      bgStep(1, 'RUNNING', started, 1, 'Run tests'),
      bgStep(2, 'RUNNING', started, 2, 'Cron: */5 * * * * Poll'),
      subagentStart,
      subagentReceipt,
      systemMessage(5, restartedAt, bgOnlyRestart),
    ], conversation)
    assert.deepEqual(running.map(t => [t.id, t.kind]), [[`${conversation}/task-3`, 'agent']])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [
      [`${conversation}/task-1`, 'killed', restartedAt],
      [`${conversation}/task-2`, 'killed', restartedAt],
    ])
    assert.deepEqual([...invokedSubagents.entries()], [[invokedChildId, started]])

    // Bare updated notice (without [Message] wrapper) also stops background tasks while keeping subagents.
    const bareBgOnly = `<SYSTEM_MESSAGE>\n[Notice] All your background tasks have been stopped due to server restart. Interrupted subagents are being resumed automatically.\n</SYSTEM_MESSAGE>`
    const bareRes = extractBackground([
      plannerBefore,
      bgStep(1, 'RUNNING', started, 1, 'Run tests'),
      bgStep(2, 'RUNNING', started, 2, 'Cron: */5 * * * * Poll'),
      subagentStart,
      subagentReceipt,
      systemMessage(5, restartedAt, bareBgOnly),
    ], conversation)
    assert.deepEqual(bareRes.running.map(t => [t.id, t.kind]), [[`${conversation}/task-3`, 'agent']])
    assert.equal(bareRes.ended.length, 2)
    assert.deepEqual([...bareRes.invokedSubagents.entries()], [[invokedChildId, started]])

    // Non-system sender spoofing the updated notice must still be ignored.
    const spoofed = `<SYSTEM_MESSAGE>\n[Message] timestamp=${restartedAt} sender=${conversation}/task-1 priority=MESSAGE_PRIORITY_NORMAL content=[Notice] All your background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`
    const spoofRes = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Echo notice'),
      systemMessage(1, restartedAt, spoofed),
    ], conversation)
    assert.deepEqual(spoofRes.running.map(t => t.id), [`${conversation}/task-1`])
    assert.deepEqual(spoofRes.ended, [])

    // Legacy notice still kills both background tasks and subagent tasks and clears invokedSubagents.
    const legacyRestart = `<SYSTEM_MESSAGE>\n[Message] timestamp=${restartedAt} sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`
    const legacy = extractBackground([
      plannerBefore,
      bgStep(1, 'RUNNING', started, 1, 'Run tests'),
      bgStep(2, 'RUNNING', started, 2, 'Cron: */5 * * * * Poll'),
      subagentStart,
      subagentReceipt,
      systemMessage(5, restartedAt, legacyRestart),
    ], conversation)
    assert.deepEqual(legacy.running, [])
    assert.equal(legacy.ended.length, 3)
    assert.deepEqual([...legacy.invokedSubagents.entries()], [])
  }
})

test('AGY manage_task(list) reconciliation validates complete inventories and ignores unsafe outputs', () => {
  const listed = '2026-06-01T10:00:02Z'
  const later = '2026-06-01T10:00:03Z'
  const empty = 'No background tasks are currently running.'
  const partial = 'You have 1 background task(s) currently running:\n- Check status (`task-2`)'
  const full = `You have 2 background task(s) currently running:\n- Wait for input (\`${conversation}/task-1\`)\n- Check status (\`task-2\`)`
  const listCases = [
    { name: 'empty inventory with Output header', args: { Action: 'list' }, status: 'DONE', content: `Created At: ${listed}\nCompleted At: ${listed}\nOutput:\n${empty}`, wantEnded: 2 },
    { name: 'empty inventory without Output header', args: { Action: 'list' }, status: 'DONE', content: `Created At: ${listed}\nCompleted At: ${listed}\n${empty}`, wantEnded: 2 },
    { name: 'listed task stays running (JSON-encoded action)', args: { Action: JSON.stringify('list') }, status: 'DONE', content: `Created At: ${listed}\nCompleted At: ${listed}\nOutput:\n${partial}`, wantEnded: 1 },
    { name: 'all tasks listed', args: { Action: 'list' }, status: 'DONE', content: `Created At: ${listed}\nCompleted At: ${listed}\nOutput:\n${full}`, wantEnded: 0 },
    { name: 'status is not a list', args: { Action: 'status' }, status: 'DONE', content: empty, wantEnded: 0 },
    { name: 'failed list status', args: { Action: 'list' }, status: 'ERROR', content: empty, wantEnded: 0 },
    { name: 'failed list error field', args: { Action: 'list' }, status: 'DONE', error: 'tool failed', content: empty, wantEnded: 0 },
    { name: 'truncated content', args: { Action: 'list' }, status: 'DONE', content: partial, truncated_fields: ['content'], wantEnded: 0 },
    { name: 'truncated planner tool_calls', args: { Action: 'list' }, status: 'DONE', content: empty, plannerTruncated: ['tool_calls'], wantEnded: 0 },
    { name: 'missing row', args: { Action: 'list' }, status: 'DONE', content: partial.replace('have 1', 'have 2'), wantEnded: 0 },
    { name: 'duplicate row', args: { Action: 'list' }, status: 'DONE', content: `${partial}\n- Check status (\`task-2\`)`, wantEnded: 0 },
    { name: 'foreign inventory', args: { Action: 'list' }, status: 'DONE', content: partial.replace('task-2', 'another-conversation/task-2'), wantEnded: 0 },
    { name: 'mixed inventory', args: { Action: 'list' }, status: 'DONE', content: full.replace('(`task-2`)', '(`another-conversation/task-2`)'), wantEnded: 0 },
    { name: 'filtered TaskId', args: { Action: 'list', TaskId: 'task-2' }, status: 'DONE', content: partial, wantEnded: 0 },
    { name: 'unknown selector', args: { Action: 'list', Scope: 'current-turn' }, status: 'DONE', content: empty, wantEnded: 0 },
    { name: 'empty TaskId string', args: { Action: 'list', TaskId: '' }, status: 'DONE', content: empty, wantEnded: 2 },
    { name: 'null TaskId', args: { Action: 'list', TaskId: null }, status: 'DONE', content: empty, wantEnded: 2 },
    { name: 'unknown output', args: { Action: 'list' }, status: 'DONE', content: 'Unable to list tasks', wantEnded: 0 },
  ]

  for (const tc of listCases) {
    const planner = {
      step_index: 2,
      type: 'PLANNER_RESPONSE',
      created_at: listed,
      tool_calls: [{ name: 'run_command' }, { name: 'manage_task', args: tc.args }],
      ...(tc.plannerTruncated ? { truncated_fields: tc.plannerTruncated } : {}),
    }
    const result = {
      step_index: 4,
      type: 'GENERIC',
      status: tc.status,
      created_at: listed,
      content: tc.content,
      ...(tc.error ? { error: tc.error } : {}),
      ...(tc.truncated_fields ? { truncated_fields: tc.truncated_fields } : {}),
    }
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Wait for input'),
      bgStep(1, 'RUNNING', started, 2, 'Check status'),
      planner,
      result,
      bgStep(3, 'RUNNING', later, 3, 'Started after list'),
    ], conversation)
    assert.equal(ended.length, tc.wantEnded, `${tc.name}: ended count`)
    assert.equal(running.length, 3 - tc.wantEnded, `${tc.name}: running count`)
    assert.equal(running[running.length - 1].id, `${conversation}/task-3`, `${tc.name}: later task kept running`)
    for (let i = 0; i < ended.length; i += 1) {
      assert.equal(ended[i].id, `${conversation}/task-${i + 1}`, `${tc.name}: ended id`)
      assert.equal(ended[i].status, 'completed', `${tc.name}: ended status`)
      assert.equal(ended[i].ended_at, listed, `${tc.name}: ended_at`)
    }
  }
})

test('AGY manage_task(list) respects slot ownership, call time, and newer task updates', () => {
  const first = '2026-06-01T10:00:01Z'
  const second = '2026-06-01T10:00:02Z'
  const written = '2026-06-01T10:00:03Z'
  const empty = 'No background tasks are currently running.'
  const present = 'You have 1 background task(s) currently running:\n- Wait for input (`task-1`)'
  const listCall = { name: 'manage_task', args: { Action: 'list' } }
  const planner = (step_index, created_at, tool_calls) => ({ step_index, type: 'PLANNER_RESPONSE', created_at, tool_calls })
  const result = (step_index, created_at, content) => ({ step_index, type: 'GENERIC', status: 'DONE', created_at, content })

  const ownershipCases = [
    {
      name: 'late result keeps its native slot',
      steps: [planner(1, first, [listCall]), planner(3, second, [listCall]), result(2, written, empty)],
      endedAt: first,
    },
    {
      name: 'late result after user input',
      steps: [planner(1, first, [listCall]), { step_index: 3, type: 'USER_INPUT' }, result(2, written, empty)],
      endedAt: first,
    },
    {
      name: 'old result in newer planner slot',
      steps: [planner(1, first, [listCall]), planner(3, written, [listCall]), result(4, second, empty)],
      endedAt: '',
    },
    {
      name: 'old tool timestamp in newer planner slot',
      steps: [
        planner(1, first, [listCall]),
        planner(3, second, [listCall]),
        result(4, written, `Created At: ${first}\nCompleted At: ${written}\nOutput:\n${empty}`),
      ],
      endedAt: '',
    },
    {
      name: 'overlapping planner slots',
      steps: [planner(1, first, [{ name: 'run_command' }, listCall]), planner(2, second, [listCall]), result(3, written, empty)],
      endedAt: '',
    },
    {
      name: 'newer snapshot wins over later export',
      steps: [planner(1, first, [listCall]), planner(3, second, [listCall]), result(4, second, present), result(2, written, empty)],
      endedAt: '',
    },
    {
      name: 'repeated omission preserves first completion',
      steps: [planner(1, first, [listCall]), planner(3, second, [listCall]), result(4, second, empty), result(2, written, empty)],
      endedAt: first,
    },
  ]

  for (const tc of ownershipCases) {
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Wait for input'),
      ...tc.steps,
    ], conversation)
    if (!tc.endedAt) {
      assert.equal(running.length, 1, `${tc.name}: expected running`)
      assert.equal(ended.length, 0, `${tc.name}: expected no ended`)
    } else {
      assert.equal(running.length, 0, `${tc.name}: expected no running`)
      assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [[`${conversation}/task-1`, 'completed', tc.endedAt]], tc.name)
    }
  }

  // Call time and later heartbeat / updated_at keep active tasks running.
  const heartbeat = `[Message] timestamp=${second} sender=${conversation}/task-3 priority=MESSAGE_PRIORITY_HIGH content=Task is still running`
  const { running, ended } = extractBackground([
    bgStep(0, 'RUNNING', started, 1, 'Omitted older task'),
    bgStep(1, 'RUNNING', started, 2, 'Task with later update', { updated_at: second }),
    bgStep(2, 'RUNNING', started, 3, 'Task with later heartbeat'),
    planner(3, first, [{ name: 'run_command' }, listCall]),
    bgStep(4, 'RUNNING', second, 4, 'Started after the list call'),
    result(5, written, empty),
    systemMessage(6, second, heartbeat),
  ], conversation)
  assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [[`${conversation}/task-1`, 'completed', first]])
  assert.deepEqual(running.map(t => t.id), [
    `${conversation}/task-2`,
    `${conversation}/task-3`,
    `${conversation}/task-4`,
  ])
})

test('AGY reconciles earliest event between manage_task(list) and server restart', () => {
  const listTime = '2026-06-01T10:02:00Z'
  const afterList = '2026-06-01T10:03:00Z'
  const restartTime = '2026-06-01T10:05:00Z'
  const laterListTime = '2026-06-01T10:06:00Z'
  const listCall = { name: 'manage_task', args: { Action: 'list' } }
  const restartMsg = `<SYSTEM_MESSAGE>\n[Message] timestamp=${restartTime} sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`

  // List omission before restart ends task-1 as completed; restart ends task-2 as killed.
  {
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Already gone before list'),
      { step_index: 1, type: 'PLANNER_RESPONSE', created_at: listTime, tool_calls: [listCall] },
      { step_index: 2, type: 'GENERIC', status: 'DONE', created_at: listTime, content: 'No background tasks are currently running.' },
      bgStep(3, 'RUNNING', afterList, 2, 'Running at restart'),
      systemMessage(4, restartTime, restartMsg),
    ], conversation)
    assert.deepEqual(running, [])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [
      [`${conversation}/task-1`, 'completed', listTime],
      [`${conversation}/task-2`, 'killed', restartTime],
    ])
  }

  // Server restart before empty list preserves killed status at restart time.
  {
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Killed by restart'),
      systemMessage(1, restartTime, restartMsg),
      { step_index: 2, type: 'PLANNER_RESPONSE', created_at: laterListTime, tool_calls: [listCall] },
      { step_index: 3, type: 'GENERIC', status: 'DONE', created_at: laterListTime, content: 'No background tasks are currently running.' },
    ], conversation)
    assert.deepEqual(running, [])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [
      [`${conversation}/task-1`, 'killed', restartTime],
    ])
  }
})

test('AGY TimerCondition early cancellation reconciles matching messages and guards active tasks', () => {
  const received = '2026-06-01T10:00:02Z'
  const sender = `${conversation}/task-2`
  const subagent = '22222222-3333-4444-8555-666666666666'
  const cases = [
    { name: 'any sender (task finish)', args: { DurationSeconds: 180, TimerCondition: 'any' }, msgSender: sender, msgBody: `Task id "${sender}" finished with result: ok`, at: received, canceled: true },
    { name: 'any sender (JSON-encoded compact args)', args: { DurationSeconds: '180', TimerCondition: JSON.stringify('any') }, msgSender: sender, msgBody: 'Done', at: received, canceled: true },
    { name: 'any sender (subagent message)', args: { DurationSeconds: 60, TimerCondition: 'any' }, msgSender: subagent, msgBody: 'Subagent finished', at: received, canceled: true },
    { name: 'specific subagent idle system notice', args: { DurationSeconds: 60, TimerCondition: subagent }, msgSender: 'system', msgBody: `Subagent ${subagent} has gone idle. This was the subagent's most recent response: Done`, at: received, canceled: true },
    { name: 'specific full task sender', args: { DurationSeconds: 60, TimerCondition: sender }, msgSender: sender, msgBody: 'Ready', at: received, canceled: true },
    { name: 'specific short task sender', args: { DurationSeconds: 60, TimerCondition: 'task-2' }, msgSender: sender, msgBody: 'Ready', at: received, canceled: true },
    { name: 'different sender', args: { DurationSeconds: 60, TimerCondition: sender }, msgSender: `${conversation}/task-3`, msgBody: 'Ready', at: received, canceled: false },
    { name: 'TimerCondition never', args: { DurationSeconds: 60, TimerCondition: 'never' }, msgSender: sender, msgBody: 'Ready', at: received, canceled: false },
    { name: 'TimerCondition omitted', args: { DurationSeconds: 60 }, msgSender: sender, msgBody: 'Ready', at: received, canceled: false },
    { name: 'message before timer start', args: { DurationSeconds: 60, TimerCondition: 'any' }, msgSender: sender, msgBody: 'Ready', at: '2026-06-01T09:59:59Z', canceled: false },
    { name: 'message after timer deadline', args: { DurationSeconds: 60, TimerCondition: 'any' }, msgSender: sender, msgBody: 'Ready', at: '2026-06-01T10:01:01Z', canceled: false },
    { name: 'own heartbeat does not cancel', args: { DurationSeconds: 60, TimerCondition: 'any' }, msgSender: id, msgBody: 'Task is still running', at: received, canceled: false },
    { name: 'other task heartbeat does not cancel any', args: { DurationSeconds: 60, TimerCondition: 'any' }, msgSender: sender, msgBody: '[Notice] Task id "task-2" is still running', at: received, canceled: false },
    { name: 'watched task heartbeat does not cancel', args: { DurationSeconds: 60, TimerCondition: 'task-2' }, msgSender: sender, msgBody: 'Task is STILL RUNNING', at: received, canceled: false },
    { name: 'empty message does not cancel', args: { DurationSeconds: 60, TimerCondition: 'any' }, msgSender: sender, msgBody: '', at: received, canceled: false },
    { name: 'general system update does not cancel', args: { DurationSeconds: 60, TimerCondition: 'any' }, msgSender: 'system', msgBody: 'Reminder: Background tasks are still running', at: received, canceled: false },
    { name: 'watched task [Notice] update does not cancel', args: { DurationSeconds: 60, TimerCondition: 'task-2' }, msgSender: sender, msgBody: '[Notice] Task started', at: received, canceled: false },
    { name: 'cron iteration tick does not cancel', args: { DurationSeconds: 60, TimerCondition: 'any' }, msgSender: sender, msgBody: 'Poll (iteration 1)', at: received, canceled: false },
    { name: 'system task-finish notice still cancels any', args: { DurationSeconds: 60, TimerCondition: 'any' }, msgSender: 'system', msgBody: `Task id "${sender}" finished`, at: received, canceled: true },
    { name: 'cron ignores TimerCondition', args: { CronExpression: '*/5 * * * *', TimerCondition: 'any' }, description: 'Cron: */5 * * * *', msgSender: sender, msgBody: 'Ready', at: received, canceled: false },
    { name: 'cron expression takes precedence over duration', args: { CronExpression: '*/5 * * * *', DurationSeconds: 60, TimerCondition: 'any' }, description: 'Timer: 60s', msgSender: sender, msgBody: 'Ready', at: received, canceled: false },
    { name: 'cron description takes precedence over duration', args: { DurationSeconds: 60, TimerCondition: 'any' }, description: 'Cron: */5 * * * *', msgSender: sender, msgBody: 'Ready', at: received, canceled: false },
  ]
  for (const tc of cases) {
    const desc = tc.description ?? 'Timer: 3m, Prompt: Check status'
    const msg = `<SYSTEM_MESSAGE>\n[Message] timestamp=${tc.at} sender=${tc.msgSender} priority=MESSAGE_PRIORITY_HIGH content=${tc.msgBody}\n</SYSTEM_MESSAGE>`
    const { running, ended } = extractBackground([
      { step_index: 0, type: 'PLANNER_RESPONSE', created_at: started, tool_calls: [{ name: 'schedule', args: tc.args }] },
      bgStep(1, 'RUNNING', started, 1, desc),
      systemMessage(2, tc.at, msg),
    ], conversation)
    if (tc.canceled) {
      assert.deepEqual(running, [], `${tc.name}: expected running empty`)
      assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [[id, 'killed', tc.at]], tc.name)
    } else {
      assert.deepEqual(running.map(t => t.id), [id], `${tc.name}: expected timer running`)
      assert.deepEqual(ended, [], `${tc.name}: expected ended empty`)
    }
  }

  // Later liveness proof (listed in manage_task(list)) prevents condition cancellation from falsely killing a live timer.
  {
    const listedAt = '2026-06-01T10:00:05Z'
    const msg = `<SYSTEM_MESSAGE>\n[Message] timestamp=${received} sender=${sender} priority=MESSAGE_PRIORITY_HIGH content=Ready\n</SYSTEM_MESSAGE>`
    const listJSON = `You have 1 background task(s) currently running:\n${JSON.stringify([{ taskId: id, toolName: 'schedule' }])}`
    const { running, ended } = extractBackground([
      { step_index: 0, type: 'PLANNER_RESPONSE', created_at: started, tool_calls: [{ name: 'schedule', args: { DurationSeconds: 60, TimerCondition: 'any' } }] },
      bgStep(1, 'RUNNING', started, 1, 'Timer: 60s'),
      systemMessage(2, received, msg),
      { step_index: 3, type: 'PLANNER_RESPONSE', created_at: listedAt, tool_calls: [{ name: 'manage_task', args: { Action: 'list' } }] },
      { step_index: 4, type: 'GENERIC', status: 'DONE', created_at: listedAt, content: listJSON },
    ], conversation)
    assert.deepEqual(running.map(t => t.id), [id])
    assert.deepEqual(ended, [])
  }

  // Earliest event wins between TimerCondition and server restart.
  {
    const beforeRestart = '2026-06-01T10:01:00Z'
    const restartAt = '2026-06-01T10:02:00Z'
    const afterRestart = '2026-06-01T10:03:00Z'
    const msg = (at, s, body) => `<SYSTEM_MESSAGE>\n[Message] timestamp=${at} sender=${s} priority=MESSAGE_PRIORITY_HIGH content=${body}\n</SYSTEM_MESSAGE>`
    const { running, ended } = extractBackground([
      {
        step_index: 0,
        type: 'PLANNER_RESPONSE',
        created_at: started,
        tool_calls: [
          { name: 'schedule', args: { DurationSeconds: 600, TimerCondition: 'early' } },
          { name: 'schedule', args: { DurationSeconds: 600, TimerCondition: 'late' } },
        ],
      },
      bgStep(1, 'RUNNING', started, 1, 'Timer: 10m'),
      bgStep(2, 'RUNNING', started, 2, 'Timer: 10m'),
      systemMessage(3, beforeRestart, msg(beforeRestart, 'early', 'Ready')),
      systemMessage(4, restartAt, msg(restartAt, 'system', '[Notice] All your subagents and background tasks have been stopped due to server restart.')),
      systemMessage(5, afterRestart, msg(afterRestart, 'late', 'Ready')),
    ], conversation)
    assert.deepEqual(running, [])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [
      [`${conversation}/task-1`, 'killed', beforeRestart],
      [`${conversation}/task-2`, 'killed', restartAt],
    ])
  }

  // Out-of-order late-exported timer GENERIC step still reconciles against a later-timestamped condition message.
  {
    const msg = `<SYSTEM_MESSAGE>\n[Message] timestamp=${received} sender=${sender} priority=MESSAGE_PRIORITY_HIGH content=Ready\n</SYSTEM_MESSAGE>`
    const { running, ended } = extractBackground([
      { step_index: 0, type: 'PLANNER_RESPONSE', created_at: started, tool_calls: [{ name: 'schedule', args: { DurationSeconds: 60, TimerCondition: 'any' } }] },
      systemMessage(2, received, msg),
      bgStep(1, 'RUNNING', started, 1, 'Timer: 60s'),
    ], conversation)
    assert.deepEqual(running, [])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [[id, 'killed', received]])
  }
})

test('AGY manage_task(list) reconciles real JSON array inventories and rejects malformed JSON', () => {
  const listed = '2026-06-01T10:00:02Z'
  const later = '2026-06-01T10:00:03Z'
  const dupHeaders = `Created At: ${listed}\nCompleted At: ${listed}\nCreated At: ${listed}\nCompleted At: ${listed}\n`
  const oneJSON = `You have 1 background task(s) currently running:\n${JSON.stringify([{ taskId: `${conversation}/task-2`, toolName: 'run_command', description: 'npm test' }])}`
  const shortJSON = `You have 1 background task(s) currently running:\n${JSON.stringify([{ taskId: 'task-2', toolName: 'run_command' }])}`
  const twoJSON = `You have 2 background task(s) currently running:\n${JSON.stringify([{ taskId: `${conversation}/task-1` }, { taskId: 'task-2' }])}`

  const cases = [
    { name: 'JSON array with duplicated headers keeps listed task and ends omitted', content: dupHeaders + oneJSON, wantEnded: 1 },
    { name: 'JSON array with short taskId', content: shortJSON, wantEnded: 1 },
    { name: 'JSON array with all tasks listed', content: dupHeaders + twoJSON, wantEnded: 0 },
    { name: 'malformed JSON array fails closed', content: 'You have 1 background task(s) currently running:\n[{"taskId":', wantEnded: 0 },
    { name: 'JSON array count mismatch fails closed', content: oneJSON.replace('have 1', 'have 2'), wantEnded: 0 },
    { name: 'JSON array duplicate taskId fails closed', content: `You have 2 background task(s) currently running:\n${JSON.stringify([{ taskId: 'task-2' }, { taskId: `${conversation}/task-2` }])}`, wantEnded: 0 },
    { name: 'JSON array foreign taskId fails closed', content: `You have 1 background task(s) currently running:\n${JSON.stringify([{ taskId: 'other-conv/task-2' }])}`, wantEnded: 0 },
    { name: 'JSON array missing taskId fails closed', content: `You have 1 background task(s) currently running:\n${JSON.stringify([{ toolName: 'run_command' }])}`, wantEnded: 0 },
  ]
  for (const tc of cases) {
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Ghost timer'),
      bgStep(1, 'RUNNING', started, 2, 'Active command'),
      { step_index: 2, type: 'PLANNER_RESPONSE', created_at: listed, tool_calls: [{ name: 'manage_task', args: { Action: JSON.stringify('list') } }] },
      { step_index: 3, type: 'GENERIC', status: 'DONE', created_at: listed, content: tc.content },
      bgStep(4, 'RUNNING', later, 3, 'Started after list'),
    ], conversation)
    assert.equal(ended.length, tc.wantEnded, `${tc.name}: ended count`)
    assert.equal(running.length, 3 - tc.wantEnded, `${tc.name}: running count`)
    if (tc.wantEnded === 1) {
      assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [[`${conversation}/task-1`, 'completed', listed]], tc.name)
      assert.deepEqual(running.map(t => t.id), [`${conversation}/task-2`, `${conversation}/task-3`], tc.name)
    }
  }
})

test('AGY manage_task(status) reconciles terminal statuses and refreshes liveness for RUNNING', () => {
  const checked = '2026-06-01T10:00:05Z'
  const dupHeaders = `Created At: ${checked}\nCompleted At: ${checked}\nCreated At: ${checked}\nCompleted At: ${checked}\n`
  const statusCases = [
    { name: 'DONE ends requested task as completed', reported: 'DONE', wantStatus: 'completed' },
    { name: 'ERROR ends requested task as failed', reported: 'ERROR', wantStatus: 'failed' },
    { name: 'FAILED ends requested task as failed', reported: 'FAILED', wantStatus: 'failed' },
    { name: 'CANCELED ends requested task as killed', reported: 'CANCELED', wantStatus: 'killed' },
    { name: 'CANCELLED ends requested task as killed', reported: 'CANCELLED', wantStatus: 'killed' },
    { name: 'RUNNING keeps task alive', reported: 'RUNNING', wantStatus: '' },
  ]
  for (const tc of statusCases) {
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Checked task'),
      bgStep(1, 'RUNNING', started, 2, 'Unrelated task'),
      { step_index: 2, type: 'PLANNER_RESPONSE', created_at: checked, tool_calls: [{ name: 'manage_task', args: { Action: JSON.stringify('status'), TaskId: JSON.stringify(id) } }] },
      { step_index: 3, type: 'GENERIC', status: 'DONE', created_at: checked, content: `${dupHeaders}Task: ${id}\nStatus: ${tc.reported}\nLog: file:///tmp/task-1.log\nLog output:\nhello` },
    ], conversation)
    if (tc.wantStatus) {
      assert.deepEqual(running.map(t => t.id), [`${conversation}/task-2`], tc.name)
      assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [[id, tc.wantStatus, checked]], tc.name)
    } else {
      assert.deepEqual(running.map(t => t.id), [id, `${conversation}/task-2`], tc.name)
      assert.deepEqual(ended, [], tc.name)
    }
  }

  // Mismatched Task line or errored status step fails closed.
  for (const [name, step] of [
    ['mismatched task id', { step_index: 2, type: 'GENERIC', status: 'DONE', created_at: checked, content: `Task: ${conversation}/task-2\nStatus: DONE` }],
    ['errored status step', { step_index: 2, type: 'GENERIC', status: 'ERROR', created_at: checked, content: `Task: ${id}\nStatus: DONE` }],
    ['older created header', { step_index: 2, type: 'GENERIC', status: 'DONE', created_at: checked, content: `Created At: ${started}\nCompleted At: ${checked}\nTask: ${id}\nStatus: DONE` }],
  ]) {
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Checked task'),
      { step_index: 1, type: 'PLANNER_RESPONSE', created_at: checked, tool_calls: [{ name: 'manage_task', args: { Action: 'status', TaskId: id } }] },
      step,
    ], conversation)
    assert.deepEqual(running.map(t => t.id), [id], name)
    assert.deepEqual(ended, [], name)
  }

  // Status: RUNNING refreshes lastSeen so an earlier list omission does not kill it.
  {
    const listed = '2026-06-01T10:00:02Z'
    const { running, ended } = extractBackground([
      bgStep(0, 'RUNNING', started, 1, 'Alive task'),
      { step_index: 1, type: 'PLANNER_RESPONSE', created_at: listed, tool_calls: [{ name: 'manage_task', args: { Action: 'list' } }] },
      { step_index: 2, type: 'GENERIC', status: 'DONE', created_at: listed, content: 'No background tasks are currently running.' },
      { step_index: 3, type: 'PLANNER_RESPONSE', created_at: checked, tool_calls: [{ name: 'manage_task', args: { Action: 'status', TaskId: id } }] },
      { step_index: 4, type: 'GENERIC', status: 'DONE', created_at: checked, content: `Task: ${id}\nStatus: RUNNING` },
    ], conversation)
    assert.deepEqual(running.map(t => t.id), [id])
    assert.deepEqual(ended, [])
  }
})

test('AGY one-shot timer expires after duration + grace while cron and shell stay running', () => {
  const startMs = Date.parse(started)
  const deadline60 = startMs + 60_000
  const expiry60 = deadline60 + 60_000
  const deadline90 = startMs + 90_000
  const expiry90 = deadline90 + 60_000
  const steps = [
    {
      step_index: 0,
      type: 'PLANNER_RESPONSE',
      created_at: started,
      tool_calls: [
        { name: 'schedule', args: { DurationSeconds: 60 } },
        { name: 'schedule', args: { DurationSeconds: 60, CronExpression: '0 * * * *' } },
        { name: 'run_command', args: { CommandLine: 'npm run watch' } },
      ],
    },
    bgStep(1, 'RUNNING', started, 1, 'Timer: 60s, Prompt: Check CI'),
    bgStep(2, 'RUNNING', started, 2, 'Cron: 0 * * * *'),
    bgStep(3, 'RUNNING', started, 3, 'Watch build'),
    // Fallback timer without planner args (e.g. truncated tool_calls): parses "Timer: 1m 30s" from description.
    bgStep(9, 'RUNNING', started, 4, 'Timer: 1m 30s, Prompt: Follow up'),
  ]

  const before = extractBackground(steps, conversation, expiry60 - 1)
  assert.deepEqual(before.running.map(t => t.id), [
    `${conversation}/task-1`, `${conversation}/task-2`, `${conversation}/task-3`, `${conversation}/task-4`,
  ])
  assert.equal(before.nextExpiry, expiry60)

  const atFirst = extractBackground(steps, conversation, expiry60)
  assert.deepEqual(atFirst.running.map(t => t.id), [
    `${conversation}/task-2`, `${conversation}/task-3`, `${conversation}/task-4`,
  ])
  assert.deepEqual(atFirst.ended.map(t => [t.id, t.status, Date.parse(t.ended_at)]), [
    [`${conversation}/task-1`, 'completed', deadline60],
  ])
  assert.equal(atFirst.nextExpiry, expiry90)

  const atSecond = extractBackground(steps, conversation, expiry90)
  assert.deepEqual(atSecond.running.map(t => t.id), [
    `${conversation}/task-2`, `${conversation}/task-3`,
  ])
  assert.deepEqual(atSecond.ended.map(t => [t.id, t.status, Date.parse(t.ended_at)]), [
    [`${conversation}/task-1`, 'completed', deadline60],
    [`${conversation}/task-4`, 'completed', deadline90],
  ])
  assert.equal(atSecond.nextExpiry, undefined)
})

test('AGY schedule MaxIterations completes on final iteration while unlimited cron keeps running', () => {
  const t1 = '2026-06-01T10:05:00Z'
  const t2 = '2026-06-01T10:10:00Z'
  const iterMsg = (taskNum, at, n) => systemMessage(
    10 + n,
    at,
    `<SYSTEM_MESSAGE>\n[Message] timestamp=${at} sender=${conversation}/task-${taskNum} priority=MESSAGE_PRIORITY_HIGH content=Poll status (iteration ${n})\n</SYSTEM_MESSAGE>`,
  )
  const baseSteps = [
    {
      step_index: 0,
      type: 'PLANNER_RESPONSE',
      created_at: started,
      tool_calls: [
        { name: 'schedule', args: { CronExpression: '*/5 * * * *', MaxIterations: '2' } },
        { name: 'schedule', args: { CronExpression: '*/5 * * * *' } },
        { name: 'schedule', args: { DurationSeconds: 900, TimerCondition: 'task-1' } },
      ],
    },
    bgStep(1, 'RUNNING', started, 1, 'Cron: */5 * * * * (max 2)'),
    bgStep(2, 'RUNNING', started, 2, 'Cron: */5 * * * * (unlimited)'),
    bgStep(3, 'RUNNING', started, 3, 'Timer: 15m'),
    iterMsg(1, t1, 1),
    iterMsg(2, t1, 1),
  ]

  const after1 = extractBackground(baseSteps, conversation)
  assert.deepEqual(after1.running.map(t => t.id), [`${conversation}/task-1`, `${conversation}/task-2`, `${conversation}/task-3`])
  assert.deepEqual(after1.ended, [])

  const after2 = extractBackground([...baseSteps, iterMsg(1, t2, 2), iterMsg(2, t2, 2)], conversation)
  assert.deepEqual(after2.running.map(t => t.id), [`${conversation}/task-2`])
  assert.deepEqual(after2.ended.map(t => [t.id, t.status, t.ended_at]), [
    [`${conversation}/task-1`, 'completed', t2],
    [`${conversation}/task-3`, 'killed', t2],
  ])
})

test('AGY manage_subagents reconciles agent tasks without affecting shell, monitor, or workflow tasks', () => {
  const actAt = '2026-06-01T10:02:00Z'
  const afterAt = '2026-06-01T10:03:00Z'
  const sub1 = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1'
  const sub2 = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee2'
  const agentStep = (idx, num, subId, at = started) => ({
    step_index: idx,
    type: 'GENERIC',
    status: 'RUNNING',
    created_at: at,
    content: `Created At: ${at}\nTool is running as a background task with task id: ${conversation}/task-${num}\nTask Description: Subagent ${subId}`,
  })
  const base = [
    {
      step_index: 0,
      type: 'PLANNER_RESPONSE',
      created_at: started,
      tool_calls: [
        { name: 'run_command', args: { CommandLine: 'npm test' } },
        { name: 'schedule', args: { CronExpression: '*/5 * * * *' } },
        { name: 'run_workflow' },
        { name: 'invoke_subagent' },
        { name: 'invoke_subagent' },
      ],
    },
    bgStep(1, 'RUNNING', started, 1, 'Run tests'),
    bgStep(2, 'RUNNING', started, 2, 'Cron: */5 * * * *'),
    bgStep(3, 'RUNNING', started, 3, 'Workflow'),
    agentStep(4, 4, sub1),
    agentStep(5, 5, sub2),
  ]

  // A direct report is progress. Only the native idle notice ends the matched subagent.
  {
    const report = (step_index, sender, content) => ({ step_index, type: 'SYSTEM_MESSAGE', created_at: actAt,
      content: '<SYSTEM_MESSAGE>\n[Message] timestamp=' + actAt + ' sender=' + sender +
        ' priority=MESSAGE_PRIORITY_HIGH content=' + content + '\n</SYSTEM_MESSAGE>' })
    const reported = extractBackground([...base, report(6, sub1, 'Review complete.')], conversation)
    assert.equal(reported.running.filter((task) => task.kind === 'agent').length, 2)
    const idled = extractBackground([...base, report(6, sub1, 'Review complete.'),
      report(7, 'system', 'Subagent ' + sub1 + " has gone idle. This was the subagent's most recent response: Review complete.")], conversation)
    assert.deepEqual(idled.running.filter((task) => task.kind === 'agent').map((task) => task.id), [conversation + '/task-5'])
    assert.deepEqual(idled.ended.map((task) => [task.id, task.status]), [[conversation + '/task-4', 'completed']])
  }

  // kill_all kills only prior agent tasks.
  {
    const { running, ended } = extractBackground([
      ...base,
      { step_index: 6, type: 'PLANNER_RESPONSE', created_at: actAt, tool_calls: [{ name: 'manage_subagents', args: { Action: JSON.stringify('kill_all') } }] },
      { step_index: 7, type: 'GENERIC', status: 'DONE', created_at: actAt, content: 'Successfully killed 2 subagent(s) and their descendants.' },
      { step_index: 8, type: 'PLANNER_RESPONSE', created_at: afterAt, tool_calls: [{ name: 'invoke_subagent' }] },
      agentStep(9, 6, 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee3', afterAt),
    ], conversation)
    assert.deepEqual(running.map(t => t.id), [
      `${conversation}/task-1`, `${conversation}/task-2`, `${conversation}/task-3`, `${conversation}/task-6`,
    ])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [
      [`${conversation}/task-4`, 'killed', actAt],
      [`${conversation}/task-5`, 'killed', actAt],
    ])
  }

  // kill with specific ConversationIds kills only matching agent task.
  {
    const { running, ended } = extractBackground([
      ...base,
      { step_index: 6, type: 'PLANNER_RESPONSE', created_at: actAt, tool_calls: [{ name: 'manage_subagents', args: { Action: 'kill', ConversationIds: [sub1] } }] },
      { step_index: 7, type: 'GENERIC', status: 'DONE', created_at: actAt, content: 'Successfully killed 1 subagent(s).' },
    ], conversation)
    assert.deepEqual(running.map(t => t.id), [
      `${conversation}/task-1`, `${conversation}/task-2`, `${conversation}/task-3`, `${conversation}/task-5`,
    ])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [
      [`${conversation}/task-4`, 'killed', actAt],
    ])
  }

  // list with 0 active subagents completes prior agent tasks without touching non-agent tasks.
  {
    const { running, ended } = extractBackground([
      ...base,
      { step_index: 6, type: 'PLANNER_RESPONSE', created_at: actAt, tool_calls: [{ name: 'manage_subagents', args: { Action: 'list' } }] },
      { step_index: 7, type: 'GENERIC', status: 'DONE', created_at: actAt, content: `Created At: ${actAt}\nCompleted At: ${actAt}\nYou have 0 active subagent(s):\n[]` },
    ], conversation)
    assert.deepEqual(running.map(t => t.id), [
      `${conversation}/task-1`, `${conversation}/task-2`, `${conversation}/task-3`,
    ])
    assert.deepEqual(ended.map(t => [t.id, t.status, t.ended_at]), [
      [`${conversation}/task-4`, 'completed', actAt],
      [`${conversation}/task-5`, 'completed', actAt],
    ])
  }

  // Failed manage_subagents call leaves all tasks running.
  {
    const { running, ended } = extractBackground([
      ...base,
      { step_index: 6, type: 'PLANNER_RESPONSE', created_at: actAt, tool_calls: [{ name: 'manage_subagents', args: { Action: 'kill_all' } }] },
      { step_index: 7, type: 'GENERIC', status: 'ERROR', created_at: actAt, content: 'permission denied' },
    ], conversation)
    assert.equal(running.length, 5)
    assert.deepEqual(ended, [])
  }
})

test('AGY send_message refreshes invokedSubagents only for verified direct children across restarts and kills', () => {
  const child1 = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1'
  const child2 = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee2'
  const child3 = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee3'
  const parentOrPeer = '99999999-8888-4777-8666-555555555555'
  const t0 = '2026-06-01T10:00:00Z'
  const t1 = '2026-06-01T10:01:00Z'
  const tRestart = '2026-06-01T10:05:00Z'
  const tList = '2026-06-01T10:06:00Z'
  const tSend = '2026-06-01T10:06:05Z'
  const tKill = '2026-06-01T10:07:00Z'
  const tAfterKill = '2026-06-01T10:08:00Z'

  const plannerStep = (step_index, created_at, tool_calls, extra = {}) => ({
    step_index, type: 'PLANNER_RESPONSE', created_at, tool_calls, ...extra,
  })
  const genericStep = (step_index, created_at, content, extra = {}) => ({
    step_index, type: 'GENERIC', status: 'DONE', created_at, content, ...extra,
  })
  const invokeReceipt = (step_index, created_at, childId) => genericStep(
    step_index, created_at,
    `Created At: ${created_at}\nCompleted At: ${created_at}\nCreated the following subagent:\n${JSON.stringify({ conversationId: childId })}`,
  )
  const sendReceipt = (step_index, created_at, recipientId, extra = {}) => genericStep(
    step_index, created_at,
    `Created At: ${created_at}\nCompleted At: ${created_at}\nMessage sent to "${recipientId}".`,
    extra,
  )
  const restartStep = (step_index, created_at) => systemMessage(
    step_index, created_at,
    `<SYSTEM_MESSAGE>\n[Message] timestamp=${created_at} sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`,
  )

  // 1) Post-restart manage_subagents(list) with real AGY header + send_message refreshes invokedSubagents.
  //    Listing alone does not mark subagents active; only send_message refreshes the target child.
  {
    const dupHeader = `Created At: ${tList}\nCompleted At: ${tList}\nCreated At: ${tList}\nCompleted At: ${tList}\nOutput:\n`
    const listOutput = `${dupHeader}You have 2 active subagent(s):\n${JSON.stringify([
      { conversationId: child1, state: 'waiting', lastMessage: `Saw {"conversationId": "${parentOrPeer}"}` },
      { conversationId: child2.toUpperCase(), state: 'waiting' },
      { conversationId: conversation, state: 'working' },
    ], null, 2)}`
    const listedOnly = extractBackground([
      restartStep(0, tRestart),
      plannerStep(1, tList, [{ name: 'manage_subagents', args: { Action: JSON.stringify('list') } }]),
      genericStep(2, tList, listOutput),
    ], conversation)
    assert.deepEqual([...listedOnly.invokedSubagents.entries()], [], 'listing alone must not populate invokedSubagents')

    const woken = extractBackground([
      restartStep(0, tRestart),
      plannerStep(1, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(2, tList, listOutput),
      plannerStep(3, tSend, [
        { name: 'send_message', args: { Recipient: JSON.stringify(child2), Message: 'Resume task.' } },
        { name: 'send_message', args: { Recipient: parentOrPeer, Message: 'Should be ignored.' } },
        { name: 'send_message', args: { Recipient: conversation, Message: 'Self must be ignored.' } },
      ]),
      sendReceipt(4, tSend, child2),
      sendReceipt(5, tSend, parentOrPeer),
      sendReceipt(6, tSend, conversation),
    ], conversation)
    assert.deepEqual([...woken.invokedSubagents.entries()], [[child2, tSend]])
  }

  // 2) Clean JSON array manage_subagents(list) AND truncated/middle-elided list output (never throws, ignores escaped strings).
  {
    const cleanArray = JSON.stringify([{ conversationId: child1, state: 'idle' }])
    const cleanRes = extractBackground([
      plannerStep(0, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(1, tList, cleanArray),
      plannerStep(2, tSend, [{ name: 'send_message', args: { Recipient: child1, Message: 'Continue.' } }]),
      genericStep(3, tSend, `Created At: ${tSend}\nCompleted At: ${tSend}\nOutput:\nMessage sent to "${child1}".`),
    ], conversation)
    assert.deepEqual([...cleanRes.invokedSubagents.entries()], [[child1, tSend]])

    const bareRes = extractBackground([
      plannerStep(0, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(1, tList, cleanArray),
      plannerStep(2, tSend, [{ name: 'send_message', args: { Recipient: child1, Message: 'Continue bare.' } }]),
      genericStep(3, tSend, `Message sent to "${child1}"`),
    ], conversation)
    assert.deepEqual([...bareRes.invokedSubagents.entries()], [[child1, tSend]])

    const truncatedList = `You have 3 active subagent(s):\n[\n  {"conversationId":"${child1}","prompt":"quoted \\"conversationId\\": \\"${parentOrPeer}\\""},\n  <truncated 4096 bytes>\n  {"conversationId":"${child3}","state":"waiting"}\n]`
    const truncRes = extractBackground([
      plannerStep(0, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(1, tList, truncatedList, { truncated_fields: ['content'] }),
      plannerStep(2, tSend, [
        { name: 'send_message', args: { Recipient: child1, Message: 'Wake 1' } },
        { name: 'send_message', args: { Recipient: child3, Message: 'Wake 3' } },
        { name: 'send_message', args: { Recipient: parentOrPeer, Message: 'Must ignore escaped uuid' } },
      ]),
      sendReceipt(3, tSend, child1),
      sendReceipt(4, tSend, child3),
      sendReceipt(5, tSend, parentOrPeer),
    ], conversation)
    assert.deepEqual([...truncRes.invokedSubagents.entries()], [[child1, tSend], [child3, tSend]])
  }

  // 3) Pre-restart invoke_subagent -> serverRestartNotice -> post-restart send_message (without manage_subagents(list)).
  {
    const beforePostSend = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
      invokeReceipt(1, t0, child1),
      plannerStep(2, t1, [{ name: 'send_message', args: { Recipient: child1, Message: 'Pre-restart ping' } }]),
      sendReceipt(3, t1, child1),
      restartStep(4, tRestart),
    ], conversation)
    assert.deepEqual([...beforePostSend.invokedSubagents.entries()], [], 'pre-restart invoke and send_message must clear on restart')

    const afterPostSend = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
      invokeReceipt(1, t0, child1),
      restartStep(2, tRestart),
      plannerStep(3, tSend, [{ name: 'send_message', args: { Recipient: child1, Message: 'Post-restart wake' } }]),
      sendReceipt(4, tSend, child1),
    ], conversation)
    assert.deepEqual([...afterPostSend.invokedSubagents.entries()], [[child1, tSend]])
  }

  // 4) Unknown/peer/self UUIDs and failed/errored/mismatched send_message calls never populate or refresh invokedSubagents.
  {
    const rejectedCases = [
      { name: 'unknown recipient', args: { Recipient: parentOrPeer, Message: 'hi' }, step: sendReceipt(4, tSend, parentOrPeer) },
      { name: 'self recipient', args: { Recipient: conversation, Message: 'hi' }, step: sendReceipt(4, tSend, conversation) },
      { name: 'ERROR status', args: { Recipient: child1, Message: 'hi' }, step: sendReceipt(4, tSend, child1, { status: 'ERROR' }) },
      { name: 'step.error set', args: { Recipient: child1, Message: 'hi' }, step: sendReceipt(4, tSend, child1, { error: 'failed to send' }) },
      { name: 'error text in DONE result', args: { Recipient: child1, Message: 'hi' }, step: genericStep(4, tSend, `Error: subagent "${child1}" not found`) },
      { name: 'recipient mismatch', args: { Recipient: child1, Message: 'hi' }, step: sendReceipt(4, tSend, child2) },
      { name: 'truncated send_message content', args: { Recipient: child1, Message: 'hi' }, step: sendReceipt(4, tSend, child1, { truncated_fields: ['content'] }) },
      { name: 'truncated planner tool_calls', args: { Recipient: child1, Message: 'hi' }, plannerExtra: { truncated_fields: ['tool_calls'] }, step: sendReceipt(4, tSend, child1) },
      { name: 'backdated result timestamp', args: { Recipient: child1, Message: 'hi' }, step: sendReceipt(4, tRestart, child1) },
    ]
    for (const tc of rejectedCases) {
      const res = extractBackground([
        plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
        invokeReceipt(1, t0, child1),
        restartStep(2, tRestart),
        plannerStep(3, tSend, [{ name: 'send_message', args: tc.args }], tc.plannerExtra),
        tc.step,
      ], conversation)
      assert.deepEqual([...res.invokedSubagents.entries()], [], `${tc.name}: must not refresh invokedSubagents`)
    }
  }

  // 5) manage_subagents(kill) and kill_all remove killed children from BOTH invokedSubagents and knownSubagents.
  {
    const killedOne = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }, { name: 'invoke_subagent' }]),
      invokeReceipt(1, t0, child1),
      invokeReceipt(2, t0, child2),
      plannerStep(3, tSend, [
        { name: 'send_message', args: { Recipient: child1, Message: 'go 1' } },
        { name: 'send_message', args: { Recipient: child2, Message: 'go 2' } },
      ]),
      sendReceipt(4, tSend, child1),
      sendReceipt(5, tSend, child2),
      plannerStep(6, tKill, [{ name: 'manage_subagents', args: { Action: 'kill', ConversationIds: [child1] } }]),
      genericStep(7, tKill, 'Successfully killed 1 subagent(s).'),
      // Messaging a killed child without re-listing/re-invoking must not re-add it.
      plannerStep(8, tAfterKill, [{ name: 'send_message', args: { Recipient: child1, Message: 'stale wake' } }]),
      sendReceipt(9, tAfterKill, child1),
    ], conversation)
    assert.deepEqual([...killedOne.invokedSubagents.entries()], [[child2, tSend]])

    const killedAll = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
      invokeReceipt(1, t0, child1),
      plannerStep(2, tSend, [{ name: 'send_message', args: { Recipient: child1, Message: 'go' } }]),
      sendReceipt(3, tSend, child1),
      plannerStep(4, tKill, [{ name: 'manage_subagents', args: { Action: 'kill_all' } }]),
      genericStep(5, tKill, 'Successfully killed 1 subagent(s).'),
      plannerStep(6, tAfterKill, [{ name: 'send_message', args: { Recipient: child1, Message: 'after kill_all' } }]),
      sendReceipt(7, tAfterKill, child1),
    ], conversation)
    assert.deepEqual([...killedAll.invokedSubagents.entries()], [])
  }

  // 6) Same-timestamp chronological order: parallel [list, send] works; send then kill clears; late-exported send before kill clears.
  {
    const parallelListSend = extractBackground([
      plannerStep(0, tSend, [
        { name: 'manage_subagents', args: { Action: 'list' } },
        { name: 'send_message', args: { Recipient: child1, Message: 'wake' } },
      ]),
      genericStep(1, tSend, `You have 1 active subagent(s):\n${JSON.stringify([{ conversationId: child1 }])}`),
      sendReceipt(2, tSend, child1),
    ], conversation)
    assert.deepEqual([...parallelListSend.invokedSubagents.entries()], [[child1, tSend]])

    const lateSendBeforeKill = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
      invokeReceipt(1, t0, child1),
      plannerStep(2, tSend, [{ name: 'send_message', args: { Recipient: child1, Message: 'wake' } }]),
      plannerStep(4, tKill, [{ name: 'manage_subagents', args: { Action: 'kill', ConversationIds: [child1] } }]),
      genericStep(5, tKill, 'Successfully killed 1 subagent(s).'),
      sendReceipt(3, tSend, child1),
    ], conversation)
    assert.deepEqual([...lateSendBeforeKill.invokedSubagents.entries()], [])

    // Non-truncated empty_list clears active invokedSubagents while preserving knownSubagents.
    const emptyListThenSend = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
      invokeReceipt(1, t0, child1),
      plannerStep(2, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(3, tList, `You have 0 active subagent(s):\n[]`),
    ], conversation)
    assert.deepEqual([...emptyListThenSend.invokedSubagents.entries()], [])

    const revivedAfterEmptyList = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
      invokeReceipt(1, t0, child1),
      plannerStep(2, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(3, tList, `You have 0 active subagent(s):\n[]`),
      plannerStep(4, tSend, [{ name: 'send_message', args: { Recipient: child1, Message: 'revive' } }]),
      sendReceipt(5, tSend, child1),
    ], conversation)
    assert.deepEqual([...revivedAfterEmptyList.invokedSubagents.entries()], [[child1, tSend]])
  }

  // 7) [P0] Real spilled output.txt overflow previews (no truncated_fields, with and without inner Created At header)
  //    must populate knownSubagents and never misclassify as empty_list.
  {
    const previewWithInnerHeader = [
      "The tool's output was truncated due to being too long. You can find the full output in a file at file:///tmp/output.txt.",
      '',
      'Here is a preview with the middle of the output truncated:',
      `Created At: ${tList}`,
      `Completed At: ${tList}`,
      'You have 3 active subagent(s):',
      `[{"conversationId":"${child1}","state":"waiting"},`,
      '<truncated 4096 bytes from the middle of the output>',
      `{"conversationId":"${child3}","state":"idle"}]`,
    ].join('\n')
    const previewWithoutInnerHeader = [
      "The tool's output was truncated (65536 bytes, 800 lines). Full output saved to file:///tmp/output2.txt.",
      '',
      'You have 2 active subagent(s):',
      `[{"conversationId":"${child2}","state":"waiting"}, <truncated 2048 bytes>]`,
    ].join('\n')
    const overflowWithHeader = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
      {
        step_index: 1, type: 'GENERIC', status: 'RUNNING', created_at: t0,
        content: `Created At: ${t0}\nTool is running as a background task with task id: ${conversation}/task-1\nTask Description: Subagent ${child1}`,
      },
      plannerStep(2, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(3, tList, previewWithInnerHeader),
      plannerStep(4, tSend, [
        { name: 'send_message', args: { Recipient: child1, Message: 'wake 1' } },
        { name: 'send_message', args: { Recipient: child3, Message: 'wake 3' } },
      ]),
      sendReceipt(5, tSend, child1),
      sendReceipt(6, tSend, child3),
    ], conversation)
    assert.equal(overflowWithHeader.running.length, 1, 'overflow preview must never trigger empty_list')
    assert.deepEqual([...overflowWithHeader.invokedSubagents.entries()], [[child1, tSend], [child3, tSend]])

    const overflowWithoutHeader = extractBackground([
      restartStep(0, tRestart),
      plannerStep(1, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(2, tList, previewWithoutInnerHeader),
      plannerStep(3, tSend, [{ name: 'send_message', args: { Recipient: child2, Message: 'wake 2' } }]),
      sendReceipt(4, tSend, child2),
    ], conversation)
    assert.deepEqual([...overflowWithoutHeader.invokedSubagents.entries()], [[child2, tSend]])
  }

  // 8) [P1-1] invoke_subagent receipts with trailing notification sentence and batch Created the following [N] subagents:.
  {
    const singleWithFooter = `Created At: ${t0}\nCompleted At: ${t0}\nCreated the following subagent:\n${JSON.stringify({
      conversationId: child1, logAbsoluteUri: 'file:///tmp/log', workspaceUris: [],
    }, null, 2)}\nThe subagent will send you a message when it has completed its task.`
    const batchCountWithFooter = `Created At: ${t0}\nCompleted At: ${t0}\nCreated the following 2 subagents:\n${JSON.stringify([
      { conversationId: child1, logAbsoluteUri: 'file:///tmp/1', workspaceUris: [] },
      { conversationId: child2, logAbsoluteUri: 'file:///tmp/2', workspaceUris: [] },
      { conversationId: conversation, logAbsoluteUri: 'file:///tmp/self', workspaceUris: [] },
    ], null, 2)}\n\nThe subagents will send you a message when they have completed their tasks.`
    const batchNoCountWithFooter = `Created the following subagents:\n${JSON.stringify([
      { conversationId: child3 },
    ])}\nThe subagents will send you a message when they have completed.`

    const singleAfterRestart = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
      genericStep(1, t0, singleWithFooter),
      restartStep(2, tRestart),
      plannerStep(3, tSend, [{ name: 'send_message', args: { Recipient: child1, Message: 'resume' } }]),
      sendReceipt(4, tSend, child1),
    ], conversation)
    assert.deepEqual([...singleAfterRestart.invokedSubagents.entries()], [[child1, tSend]])

    const batchRes = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }, { name: 'invoke_subagent' }]),
      genericStep(1, t0, batchCountWithFooter),
      genericStep(2, t0, batchNoCountWithFooter),
    ], conversation)
    assert.deepEqual([...batchRes.invokedSubagents.entries()], [[child1, t0], [child2, t0], [child3, t0]])
  }

  // 9) [P1-2] pendingSends promotes parallel [send, list] and sequential send -> list, but never resurrects across restart/kill/empty_list.
  {
    const parallelSendList = extractBackground([
      plannerStep(0, tSend, [
        { name: 'send_message', args: { Recipient: child1, Message: 'wake' } },
        { name: 'manage_subagents', args: { Action: 'list' } },
      ]),
      sendReceipt(1, tSend, child1),
      genericStep(2, tSend, `You have 1 active subagent(s):\n${JSON.stringify([{ conversationId: child1 }])}`),
    ], conversation)
    assert.deepEqual([...parallelSendList.invokedSubagents.entries()], [[child1, tSend]])

    const seqSendThenList = extractBackground([
      plannerStep(0, tSend, [{ name: 'send_message', args: { Recipient: child1, Message: 'wake' } }]),
      sendReceipt(1, tSend, child1),
      plannerStep(2, tKill, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(3, tKill, `You have 1 active subagent(s):\n${JSON.stringify([{ conversationId: child1 }])}`),
    ], conversation)
    assert.deepEqual([...seqSendThenList.invokedSubagents.entries()], [[child1, tSend]])

    const sendThenRestartThenList = extractBackground([
      plannerStep(0, t1, [{ name: 'send_message', args: { Recipient: child1, Message: 'pre-restart' } }]),
      sendReceipt(1, t1, child1),
      restartStep(2, tRestart),
      plannerStep(3, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(4, tList, `You have 1 active subagent(s):\n${JSON.stringify([{ conversationId: child1 }])}`),
    ], conversation)
    assert.deepEqual([...sendThenRestartThenList.invokedSubagents.entries()], [], 'pre-restart pendingSend must never resurrect on later list')

    const sendThenKillThenList = extractBackground([
      plannerStep(0, t1, [{ name: 'send_message', args: { Recipient: child1, Message: 'before-kill' } }]),
      sendReceipt(1, t1, child1),
      plannerStep(2, tKill, [{ name: 'manage_subagents', args: { Action: 'kill', ConversationIds: [child1] } }]),
      genericStep(3, tKill, 'Successfully killed 1 subagent(s).'),
      plannerStep(4, tAfterKill, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(5, tAfterKill, `You have 1 active subagent(s):\n${JSON.stringify([{ conversationId: child1 }])}`),
    ], conversation)
    assert.deepEqual([...sendThenKillThenList.invokedSubagents.entries()], [], 'killed pendingSend must never resurrect on later list')
  }

  // 10) [P2-1] Non-header [ERROR] payload injection must fail closed (both bare and inside overflow preview).
  {
    const errPayload = `[ERROR] failed inspecting peer {"conversationId":"${parentOrPeer}"}`
    const errOverflow = `The tool's output was truncated due to being too long. You can find the full output in a file at file:///tmp/err.txt.\n\nHere is a preview with the middle of the output truncated:\n${errPayload}`
    for (const content of [errPayload, errOverflow]) {
      const res = extractBackground([
        plannerStep(0, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
        genericStep(1, tList, content),
        plannerStep(2, tSend, [{ name: 'send_message', args: { Recipient: parentOrPeer, Message: 'wake' } }]),
        sendReceipt(3, tSend, parentOrPeer),
      ], conversation)
      assert.deepEqual([...res.invokedSubagents.entries()], [], '[ERROR] list output must never register knownSubagents')
    }
  }

  // 11) [P2-3] send_message(Recipient="@children") broadcast wakes verified children and rejects failed/zero/unknown broadcasts.
  {
    const broadcastOk = extractBackground([
      plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
      genericStep(1, t0, `Created the following 2 subagents:\n${JSON.stringify([{ conversationId: child1 }, { conversationId: child2 }])}\nThe subagents will send you a message when they have completed.`),
      restartStep(2, tRestart),
      plannerStep(3, tSend, [{ name: 'send_message', args: { Recipient: JSON.stringify('@children'), Message: 'Resume all.' } }]),
      genericStep(4, tSend, `Created At: ${tSend}\nCompleted At: ${tSend}\nMessage sent to 2 subagents: ${child1}, ${child2}, ${parentOrPeer}, ${conversation}.`),
    ], conversation)
    assert.deepEqual([...broadcastOk.invokedSubagents.entries()], [[child1, tSend], [child2, tSend]])

    const broadcastPartial = extractBackground([
      plannerStep(0, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(1, tList, `You have 2 active subagent(s):\n${JSON.stringify([{ conversationId: child1 }, { conversationId: child2 }])}`),
      plannerStep(2, tSend, [{ name: 'send_message', args: { Recipient: '@children', Message: 'Resume.' } }]),
      genericStep(3, tSend, `Message sent to 1 of 2 subagents: ${child1}.`),
    ], conversation)
    assert.deepEqual([...broadcastPartial.invokedSubagents.entries()], [[child1, tSend]])

    const broadcastPartialWithFailureTail = extractBackground([
      plannerStep(0, tList, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(1, tList, `You have 2 active subagent(s):\n${JSON.stringify([{ conversationId: child1 }, { conversationId: child2 }])}`),
      plannerStep(2, tSend, [{ name: 'send_message', args: { Recipient: '@children', Message: 'Resume.' } }]),
      genericStep(3, tSend, `Message sent to 1 of 2 subagents: ${child1}. Failed to deliver to "${child2}": subagent stopped.`),
    ], conversation)
    assert.deepEqual([...broadcastPartialWithFailureTail.invokedSubagents.entries()], [[child1, tSend]], 'partial @children delivery must refresh only succeeded child and ignore failed delivery tail')

    const broadcastThenList = extractBackground([
      plannerStep(0, tSend, [{ name: 'send_message', args: { Recipient: '@children', Message: 'Resume.' } }]),
      genericStep(1, tSend, `Message sent to 1 subagent: ${child1}.`),
      plannerStep(2, tKill, [{ name: 'manage_subagents', args: { Action: 'list' } }]),
      genericStep(3, tKill, `You have 1 active subagent(s):\n${JSON.stringify([{ conversationId: child1 }])}`),
    ], conversation)
    assert.deepEqual([...broadcastThenList.invokedSubagents.entries()], [[child1, tSend]])

    for (const [label, step] of [
      ['zero subagents', genericStep(4, tSend, 'Message sent to 0 subagents.')],
      ['zero of N subagents', genericStep(4, tSend, `Message sent to 0 of 2 subagents: ${child1}.`)],
      ['error message', genericStep(4, tSend, 'No active subagents to message.')],
      ['ERROR status', genericStep(4, tSend, `Message sent to 1 subagent: ${child1}.`, { status: 'ERROR' })],
      ['truncated content', genericStep(4, tSend, `Message sent to 1 subagent: ${child1}.`, { truncated_fields: ['content'] })],
    ]) {
      const res = extractBackground([
        plannerStep(0, t0, [{ name: 'invoke_subagent' }]),
        invokeReceipt(1, t0, child1),
        restartStep(2, tRestart),
        plannerStep(3, tSend, [{ name: 'send_message', args: { Recipient: '@children', Message: 'Resume.' } }]),
        step,
      ], conversation)
      assert.deepEqual([...res.invokedSubagents.entries()], [], `@children ${label} must not refresh invokedSubagents`)
    }
  }
})

test('extractBackground caps running at runningLimit while exposing full runningAll for lifecycle filtering', () => {
  const total = runningLimit + 5
  const steps = []
  for (let i = 1; i <= total; i++) {
    const ts = new Date(Date.parse(started) + i * 1000).toISOString()
    steps.push(bgStep(i - 1, 'RUNNING', ts, i, `Task ${i}`))
  }
  const extracted = extractBackground(steps, conversation)
  assert.equal(extracted.running.length, runningLimit)
  assert.equal(extracted.runningAll.length, total)
  assert.equal(extracted.runningAll[total - 1].id, `${conversation}/task-${total}`)
  const row = backgroundRow({ ...extracted, running: extracted.runningAll }, true, Date.parse(started) + (total + 1) * 1000)
  assert.equal(row.background.length, runningLimit)
  assert.equal(row.background[0].id, `${conversation}/task-1`)
  assert.equal(row.background[runningLimit - 1].id, `${conversation}/task-${runningLimit}`)
})

test('extractBackground allSubagents retains invoked and listed children across kill and restart without changing invokedSubagents', () => {
  const child1 = '11111111-1111-4111-8111-111111111111'
  const child2 = '22222222-2222-4222-8222-222222222222'
  const t0 = '2026-12-13T04:00:00.000Z'
  const t1 = '2026-12-13T04:00:05.000Z'
  const t2 = '2026-12-13T04:00:10.000Z'
  const t3 = '2026-12-13T04:00:15.000Z'
  const res = extractBackground([
    { step_index: 0, type: 'PLANNER_RESPONSE', created_at: t0, tool_calls: [{ name: 'invoke_subagent' }] },
    {
      step_index: 1, type: 'GENERIC', status: 'DONE', created_at: t0,
      content: `Created At: ${t0}\nCompleted At: ${t0}\nCreated the following subagent:\n${JSON.stringify({ conversationId: child1 })}\nThe subagent will send you a message when done.`,
    },
    { step_index: 2, type: 'PLANNER_RESPONSE', created_at: t1, tool_calls: [{ name: 'manage_subagents', args: { Action: 'list' } }] },
    {
      step_index: 3, type: 'GENERIC', status: 'DONE', created_at: t1,
      content: `Created At: ${t1}\nCompleted At: ${t1}\nYou have 1 active subagent(s):\n${JSON.stringify([{ conversationId: child2 }])}`,
    },
    { step_index: 4, type: 'PLANNER_RESPONSE', created_at: t2, tool_calls: [{ name: 'manage_subagents', args: { Action: 'kill_all' } }] },
    { step_index: 5, type: 'GENERIC', status: 'DONE', created_at: t2, content: `Created At: ${t2}\nCompleted At: ${t2}\nKilled all subagents.` },
    { step_index: 6, type: 'SYSTEM_MESSAGE', created_at: t3, content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${t3} sender=system priority=MESSAGE_PRIORITY_HIGH content=All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>` },
  ], conversation)
  assert.deepEqual([...res.invokedSubagents.entries()], [], 'invokedSubagents still clears on kill_all/restart')
  assert.deepEqual([...res.allSubagents].sort(), [child1, child2], 'allSubagents retains historical child subagents')
})

test('extractBackground handles default_api: tool names, CORTEX_STEP_* enums, failed planners, and errored DONE steps', () => {
  const child1 = '11111111-1111-4111-8111-111111111111'
  const t0 = '2026-12-16T10:00:00.000Z'
  const t1 = '2026-12-16T10:01:00.000Z'
  const t2 = '2026-12-16T10:02:00.000Z'
  const t3 = '2026-12-16T10:03:00.000Z'

  // 1) priorBackgroundNotice recognizes CORTEX_STEP_STATUS_RUNNING.
  assert.ok(
    priorBackgroundNotice(bgStep(0, 'CORTEX_STEP_STATUS_RUNNING', t0, 1, 'Cortex running')),
    'priorBackgroundNotice must recognize CORTEX_STEP_STATUS_RUNNING',
  )

  // 2) default_api: tool names + CORTEX_STEP_STATUS_DONE + manage_task/manage_subagents/invoke_subagent/send_message.
  {
    const res = extractBackground([
      {
        step_index: 0, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: t0,
        tool_calls: [
          { name: 'default_api:run_command', args: { CommandLine: 'echo hi' } },
          { name: 'default_api:schedule', args: { DurationSeconds: 3600, TimerCondition: 'any' } },
          { name: 'default_api:run_workflow', args: {} },
          { name: 'default_api:invoke_subagent', args: {} },
        ],
      },
      bgStep(1, 'CORTEX_STEP_STATUS_RUNNING', t0, 1, 'Shell cmd'),
      bgStep(2, 'CORTEX_STEP_STATUS_RUNNING', t0, 2, 'Timer: 1h'),
      bgStep(3, 'CORTEX_STEP_STATUS_RUNNING', t0, 3, 'Workflow run'),
      {
        step_index: 4, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_DONE', created_at: t0,
        content: `Created At: ${t0}\nCompleted At: ${t0}\nCreated the following subagent:\n${JSON.stringify({ conversationId: child1 })}\nThe subagent will send you a message when done.`,
      },
      {
        step_index: 5, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: t1,
        tool_calls: [
          { name: 'default_api:send_message', args: { Recipient: child1, Message: 'ping' } },
          { name: 'default_api:manage_task', args: { Action: 'status', TaskId: 'task-3' } },
        ],
      },
      {
        step_index: 6, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_DONE', created_at: t1,
        content: `Created At: ${t1}\nCompleted At: ${t1}\nMessage sent to "${child1}".`,
      },
      {
        step_index: 7, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_DONE', created_at: t1,
        content: `Created At: ${t1}\nCompleted At: ${t1}\nTask: ${conversation}/task-3\nStatus: CORTEX_STEP_STATUS_DONE\n`,
      },
    ], conversation)

    assert.equal(res.running.length, 2, `want task-1 and task-2 running, got ${JSON.stringify(res.running)}`)
    const tShell = res.running.find(t => t.id === `${conversation}/task-1`)
    const tTimer = res.running.find(t => t.id === `${conversation}/task-2`)
    assert.equal(tShell?.command, 'echo hi')
    assert.equal(tShell?.[nonDaemonShell], true)
    assert.equal(tTimer?.kind, 'monitor')
    assert.equal(res.ended.length, 1)
    assert.equal(res.ended[0].id, `${conversation}/task-3`)
    assert.equal(res.ended[0].kind, 'workflow')
    assert.equal(res.ended[0].status, 'completed')
    assert.deepEqual([...res.invokedSubagents.entries()], [[child1, t1]])
  }

  // 3) Failed PLANNER_RESPONSE (CORTEX_STEP_STATUS_ERROR or DONE with error) must not kill running tasks,
  //    while a valid default_api:manage_task(kill) does.
  {
    const keptAlive = extractBackground([
      { step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: t0, tool_calls: [{ name: 'default_api:run_command', args: { CommandLine: 'sleep 60' } }] },
      bgStep(1, 'RUNNING', t0, 1, 'Long job'),
      { step_index: 2, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_ERROR', created_at: t1, tool_calls: [{ name: 'default_api:manage_task', args: { Action: 'kill', TaskId: 'task-1' } }] },
      { step_index: 3, type: 'PLANNER_RESPONSE', status: 'DONE', error: 'quota exceeded', created_at: t2, tool_calls: [{ name: 'default_api:manage_task', args: { Action: 'kill', TaskId: 'task-1' } }] },
    ], conversation)
    assert.equal(keptAlive.running.length, 1, 'failed planner manage_task(kill) must not kill running task')
    assert.equal(keptAlive.ended.length, 0)

    const killed = extractBackground([
      { step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: t0, tool_calls: [{ name: 'default_api:run_command', args: { CommandLine: 'sleep 60' } }] },
      bgStep(1, 'RUNNING', t0, 1, 'Long job'),
      { step_index: 2, type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: t1, tool_calls: [{ name: 'default_api:manage_task', args: { Action: 'kill', TaskId: 'task-1' } }] },
    ], conversation)
    assert.equal(killed.running.length, 0)
    assert.equal(killed.ended.length, 1)
    assert.equal(killed.ended[0].status, 'killed')
  }

  // 4) CORTEX_STEP_TYPE_SYSTEM_MESSAGE finishes tasks and triggers restart reconciliation.
  {
    const res = extractBackground([
      bgStep(0, 'CORTEX_STEP_STATUS_RUNNING', t0, 1, 'Job 1'),
      bgStep(1, 'CORTEX_STEP_STATUS_RUNNING', t0, 2, 'Job 2'),
      {
        step_index: 2, type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE', created_at: t1,
        content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${t1} sender=${conversation}/task-1 priority=MESSAGE_PRIORITY_HIGH content=Task id "${conversation}/task-1" finished with result: ok\n</SYSTEM_MESSAGE>`,
      },
      {
        step_index: 3, type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE', created_at: t2,
        content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${t2} sender=system priority=MESSAGE_PRIORITY_HIGH content=All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>`,
      },
    ], conversation)
    assert.equal(res.running.length, 0)
    assert.equal(res.ended.length, 2)
    assert.equal(res.ended.find(t => t.id === `${conversation}/task-1`)?.status, 'completed')
    assert.equal(res.ended.find(t => t.id === `${conversation}/task-2`)?.status, 'killed')
  }

  // 5) GENERIC step with CORTEX_STEP_STATUS_DONE / DONE and non-empty error finishes as 'failed',
  //    and CORTEX_STEP_STATUS_ERROR finishes as 'failed'.
  {
    const res = extractBackground([
      bgStep(0, 'CORTEX_STEP_STATUS_DONE', t0, 1, 'Errored done', { error: 'exit status 1', updated_at: t1 }),
      bgStep(1, 'CORTEX_STEP_STATUS_ERROR', t0, 2, 'Cortex error', { updated_at: t2 }),
      bgStep(2, 'CORTEX_STEP_STATUS_DONE', t0, 3, 'Clean done', { updated_at: t3 }),
    ], conversation)
    assert.equal(res.running.length, 0)
    assert.equal(res.ended.length, 3)
    assert.equal(res.ended.find(t => t.id === `${conversation}/task-1`)?.status, 'failed')
    assert.equal(res.ended.find(t => t.id === `${conversation}/task-2`)?.status, 'failed')
    assert.equal(res.ended.find(t => t.id === `${conversation}/task-3`)?.status, 'completed')
  }
})
