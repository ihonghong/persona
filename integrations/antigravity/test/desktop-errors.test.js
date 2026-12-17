import assert from 'node:assert/strict'
import { test } from 'node:test'
import { desktopErrorReader, desktopInputTail } from '../lib/desktop-errors.js'

const at = '2026-01-01T00:00:01Z'
const input = { type: 'USER_INPUT', status: 'DONE', step_index: 4, created_at: at }
const tail = desktopInputTail(input)
const trajectory = { status: 'CASCADE_RUN_STATUS_IDLE', trajectoryId: 'branch-1', stepCount: 6, lastModifiedTime: at }
const error = { type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', status: 'CORTEX_STEP_STATUS_DONE', stepIndex: 5,
  metadata: { createdAt: at }, errorMessage: { error: { shortError: 'No capacity available', errorCode: 503 } } }

test('Desktop only probes one missing idle step immediately after the exported input', async () => {
  let calls = 0
  const reader = desktopErrorReader(() => assert.fail('no error expected'))
  const fetch = async () => { calls++; return [error] }
  assert.equal(desktopInputTail(), undefined)
  for (const change of [{ type: 'PLANNER_RESPONSE' }, { status: 'CANCELED' }, { step_index: -1 }, { step_index: 1.5 }]) {
    assert.equal(desktopInputTail({ ...input, ...change }), undefined)
  }
  for (const change of [{ stepCount: 7 }, { stepCount: 5 }, { stepCount: null }, { lastUserInputStepIndex: 5 },
    { status: 'CASCADE_RUN_STATUS_RUNNING' }, { status: undefined }]) {
    assert.equal(reader.read('id', true, tail, 'v', { ...trajectory, ...change }, fetch), undefined)
  }
  reader.read('id', false, tail, 'v', trajectory, fetch)
  reader.read('id', true, undefined, 'v', trajectory, fetch)
  assert.equal(calls, 0)
})

test('Desktop ignores mismatched, cancelled, non-error and unconfirmed native tails', async () => {
  for (const response of [undefined, [], [null], [error, error], [{...error, stepIndex: 6}],
    [{ ...error, status: 'CORTEX_STEP_STATUS_CANCELLED' }], [{ ...error, type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE' }],
    [{ ...error, metadata: { createdAt: '2026-01-01T00:00:00Z' } }], new Error('offline')]) {
    let changed = 0, calls = 0
    const reader = desktopErrorReader(() => changed++)
    const check = () => reader.read('id', true, tail, 'v', trajectory, async () => {
      calls++
      if (response instanceof Error) throw response
      return response
    })
    assert.equal(check(), undefined)
    await Promise.resolve()
    assert.equal(check(), undefined)
    assert.equal(changed, 0)
    assert.equal(calls, 1)
  }
})

test('Desktop invalidates a pending failure when the input, branch, status or connection changes', async () => {
  for (const reset of ['export', 'branch', 'busy', 'offline']) {
    const pending = Promise.withResolvers()
    let changed = 0, calls = 0
    const reader = desktopErrorReader(() => changed++)
    const probe = () => reader.read('id', true, tail, 'v', trajectory, () => { calls++; return pending.promise })
    probe()
    probe()
    assert.equal(calls, 1)
    if (reset === 'offline') reader.clear()
    else reader.read('id', reset !== 'busy', tail, reset === 'export' ? 'new' : 'v',
      reset === 'branch' ? { ...trajectory, trajectoryId: 'branch-2' } : trajectory, async () => [])
    pending.resolve([error])
    await pending.promise
    assert.equal(changed, 0)
  }
})

test('Desktop bounds concurrent history reads and caches an outcome only for the same generation', async () => {
  let changed = 0, calls = 0
  const reader = desktopErrorReader(() => changed++)
  const pending = Promise.withResolvers()
  const probe = (id, version = 'v') => reader.read(id, true, tail, version, trajectory, () => { calls++; return pending.promise })
  for (let i = 0; i < 10; i++) probe(String(i))
  assert.equal(calls, 2)
  pending.resolve([error])
  await pending.promise
  assert.equal(changed, 2)
  assert.equal(probe('0').turn_error_code, 'capacity_unavailable')
  assert.equal(calls, 2)
  assert.equal(probe('0', 'new'), undefined)
  assert.equal(calls, 3)
})
