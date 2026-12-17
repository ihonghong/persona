import assert from 'node:assert/strict'
import { chmodSync, lstatSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { stepsToItems, transcriptStateEvidence } from '../lib/map.js'
import {
  MAX_PROMPT_NOTICES,
  PROMPT_NOTICES,
  PROMPT_RETRIES,
  parsePromptNotices,
  parsePromptRetries,
  promptTextDigest,
  readPromptNotices,
  readPromptRetries,
  serializePromptNotices,
  serializePromptRetries,
  writePromptNotices,
  writePromptRetries,
} from '../lib/prompt-notice.js'

const AT = '2026-01-01T00:00:00Z'
const user = (step_index, content, extra = {}) => ({ step_index, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content, ...extra })
const tool = (step_index, name = 'run_command') => ({ step_index, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, tool_calls: [{ name, args: {} }] })
const generic = (step_index, content = 'ok') => ({ step_index, type: 'GENERIC', source: 'MODEL', status: 'DONE', created_at: AT, content })

test('PLANNER_RESPONSE ERROR and error text map to an API error after tool work in full, summary and targeted paths', () => {
  const steps = [
    user(0, 'Run the check'),
    tool(1),
    generic(2),
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'ERROR', created_at: AT, content: '', error: 'response encountered a generation error' },
  ]
  for (const opts of [{}, { full: true }, { summaryOnly: true }]) {
    const result = stepsToItems(steps, opts)
    assert.deepEqual(result.turnError, {
      turn_error: 'response encountered a generation error',
      turn_error_after_work: true,
    })
    if (!opts.summaryOnly) {
      assert.deepEqual(result.items.map((item) => [item.role, item.kind, item.text]), [
        ['user', 'text', 'Run the check'],
        ['assistant', 'tool_use', undefined],
        ['user', 'tool_result', 'ok'],
        ['assistant', 'text', 'API Error: response encountered a generation error'],
      ])
    }
  }
  const errorItem = stepsToItems(steps).items.at(-1)
  const targeted = stepsToItems(steps, { targetItemId: errorItem.id })
  assert.deepEqual(targeted.items.map((item) => item.text), ['API Error: response encountered a generation error'])
  assert.equal(transcriptStateEvidence(steps).last?.failed, true)
})

test('repeated PLANNER_RESPONSE generation errors, CORTEX_STEP_STATUS_ERROR and bare error fields never swallow the failure', () => {
  const repeated = {
    step_index: 2, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'CORTEX_STEP_STATUS_ERROR', created_at: AT,
    content: 'response encountered a generation error',
  }
  const bareError = {
    step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT,
    content: '', error: 'response encountered a generation error',
  }
  const result = stepsToItems([user(0, 'Go'), tool(1), repeated])
  assert.equal(result.items.at(-1).text, 'API Error: response encountered a generation error')
  assert.equal(result.turnError?.turn_error, 'response encountered a generation error')
  assert.equal(result.turnError?.turn_error_after_work, true)

  const bare = stepsToItems([user(0, 'Go'), tool(1), generic(2), bareError], { summaryOnly: true })
  assert.equal(bare.turnError?.turn_error, 'response encountered a generation error')
  assert.equal(bare.turnError?.turn_error_after_work, true)
  assert.equal(transcriptStateEvidence([user(0, 'Go'), bareError]).last?.failed, true)
})

test('PLANNER_RESPONSE interrupted, cancelled and media-budget errors follow ERROR_MESSAGE classification', () => {
  const interrupted = stepsToItems([
    user(0, 'Go'),
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'ERROR', created_at: AT, error: 'The stream was interrupted. Please continue the task you were working on.' },
  ])
  assert.equal(interrupted.items.some((item) => item.text?.startsWith('API Error:')), false)
  assert.equal(interrupted.turnError, undefined)
  assert.equal(interrupted.items.at(-1).text, '已中断')

  const cancelled = stepsToItems([
    user(0, 'Go'),
    tool(1),
    { step_index: 2, type: 'PLANNER_RESPONSE', status: 'CANCELLED', created_at: AT, error: 'Cancelled request' },
  ])
  assert.equal(cancelled.items.some((item) => item.text?.startsWith('API Error:')), false)
  assert.equal(cancelled.turnError, undefined)

  const media = stepsToItems([
    user(0, 'Go'),
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'ERROR', created_at: AT, error: 'mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824' },
  ])
  assert.equal(media.turnError?.turn_error_kind, 'user')
  assert.equal(media.turnError?.turn_error_code, 'media_budget_exceeded')
  assert.match(media.items.at(-1).text, /^API Error: mediaresolve:/)
})

test('prompt_notice items are emitted at the turn tail after tool work and before the next non-steered user input', () => {
  const absentText = 'Run task.'
  const nextUser = { step_index: 3, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: AT, content: 'Steered follow-up', steered: true }
  const boundary = { step_index: 6, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: AT, content: 'Next request' }
  const notice = { text: 'API Error: Verification Required', ts: '2026-01-01T00:00:05.000Z', error: { turn_error: 'Verification Required', turn_error_kind: 'user' } }
  const steps = [
    user(0, absentText, { prompt_notice: notice }),
    tool(1),
    generic(2),
    nextUser,
    generic(4, 'steered result'),
    boundary,
  ]
  const beforeNext = stepsToItems(steps.slice(0, 5), { full: true })
  assert.equal(beforeNext.items.at(-1).kind, 'notice')
  assert.equal(beforeNext.items.at(-1).seq, 5, 'notice belongs to the last step of the turn')
  assert.deepEqual(beforeNext.turnError, {
    turn_error: 'Verification Required',
    turn_error_kind: 'user',
    turn_error_after_work: true,
  })
  const result = stepsToItems(steps, { full: true })
  const noticeIndex = result.items.findIndex((item) => item.kind === 'notice')
  const lastToolIndex = result.items.findLastIndex((item) => item.kind === 'tool_result')
  const nextUserIndex = result.items.findIndex((item) => item.kind === 'text' && item.text === 'Next request')
  assert.ok(lastToolIndex >= 0 && noticeIndex > lastToolIndex)
  assert.ok(nextUserIndex > noticeIndex)
  assert.equal(result.items[noticeIndex].text, 'API Error: Verification Required')
  assert.equal(result.items[noticeIndex].seq, 5, 'notice belongs to the last step before the next turn')
  const atEnd = stepsToItems([user(0, absentText, { prompt_notice: notice }), tool(1), generic(2)], { full: true })
  assert.equal(atEnd.items.at(-1).kind, 'notice')
  assert.equal(atEnd.items.at(-1).seq, 3)
  assert.equal(stepsToItems(steps.slice(0, 5), { summaryOnly: true }).turnError?.turn_error, 'Verification Required')
})

test('prompt notice receipts persist atomically, bound their size and never follow symlinks', () => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-prompt-notice-'))
  try {
    assert.equal(writePromptNotices(dir, new Map()), true)
    const path = join(dir, PROMPT_NOTICES)
    assert.equal(lstatSync(path).mode & 0o777, 0o600)
    const receipts = new Map()
    for (let input = 1; input <= MAX_PROMPT_NOTICES + 5; input++) {
      receipts.set(input, {
        startedAt: input * 1000,
        textHash: promptTextDigest(`prompt ${input}`),
        notice: { text: `API Error: ${input}`, ts: new Date(input * 1000).toISOString(), error: { turn_error: `failure ${input}` } },
      })
    }
    assert.equal(writePromptNotices(dir, receipts), true)
    const raw = readFileSync(path, 'utf8')
    assert.ok(Buffer.byteLength(raw) <= 64 * 1024)
    const parsed = parsePromptNotices(raw)
    assert.equal(parsed.size, MAX_PROMPT_NOTICES)
    assert.equal(parsed.has(1), false)
    assert.equal(parsed.get(MAX_PROMPT_NOTICES + 5)?.notice.text, `API Error: ${MAX_PROMPT_NOTICES + 5}`)
    const reloaded = readPromptNotices(dir)
    assert.deepEqual([...reloaded.entries()], [...parsed.entries()])

    // A symlink receipt file is neither read nor replaced.
    const target = join(dir, 'target.json')
    writeFileSync(target, serializePromptNotices(new Map([[1, {
      startedAt: 1000, textHash: promptTextDigest('p'), notice: { text: 'API Error: target', ts: AT },
    }]])))
    const link = join(dir, 'link')
    const linkDir = join(dir, 'linked')
    mkdirSync(linkDir)
    symlinkSync(target, join(linkDir, PROMPT_NOTICES))
    assert.equal(readPromptNotices(linkDir).size, 0)
    assert.equal(writePromptNotices(linkDir, new Map([[1, {
      startedAt: 2000, textHash: promptTextDigest('p'), notice: { text: 'API Error: replaced', ts: AT },
    }]])), false)
    assert.match(readFileSync(target, 'utf8'), /API Error: target/)
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test('prompt retry markers persist atomically and bound their size without accepting symlinks', () => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-prompt-retry-'))
  try {
    const markers = [{
      base: 4, inputCount: 2, text: 'Retry me.', startedAt: 1000, retriedAt: 2000, endedAt: 3000,
    }]
    assert.equal(writePromptRetries(dir, markers), true)
    const path = join(dir, PROMPT_RETRIES)
    assert.equal(lstatSync(path).mode & 0o777, 0o600)
    assert.deepEqual(readPromptRetries(dir), markers)
    const raw = readFileSync(path, 'utf8')
    assert.deepEqual(parsePromptRetries(raw), markers)
    assert.deepEqual(parsePromptRetries(serializePromptRetries([...markers, { ...markers[0], endedAt: Number.POSITIVE_INFINITY }])).at(-1)?.endedAt, Number.POSITIVE_INFINITY)

    const many = Array.from({ length: 70 }, (_, i) => ({
      base: i, inputCount: i + 1, text: `Prompt ${i} ${'x'.repeat(200)}`, startedAt: i * 1000, retriedAt: i * 1000 + 500, endedAt: i * 1000 + 900,
    }))
    assert.equal(writePromptRetries(dir, many), true)
    const boundedRaw = readFileSync(path, 'utf8')
    assert.ok(Buffer.byteLength(boundedRaw) <= 64 * 1024)
    assert.ok(parsePromptRetries(boundedRaw).length <= 64)
    assert.ok(parsePromptRetries(boundedRaw).at(-1)?.inputCount === 70)

    const linkDir = join(dir, 'linked')
    mkdirSync(linkDir)
    symlinkSync(path, join(linkDir, PROMPT_RETRIES))
    assert.deepEqual(readPromptRetries(linkDir), [])
    assert.equal(writePromptRetries(linkDir, markers), false)
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})
