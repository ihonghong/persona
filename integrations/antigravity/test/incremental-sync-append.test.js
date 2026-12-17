import assert from 'node:assert/strict'
import fs, {
  appendFileSync,
  closeSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readFileSync,
  rmSync,
  utimesSync,
  writeFileSync,
  writeSync,
} from 'node:fs'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import {
  clearItemsStateCache,
  hasCachedItems,
  hasCachedTranscript,
  itemsStateCacheStats,
  markImmutableSteps,
  protectActiveTranscript,
  protectBrainDir,
  readTranscript,
  releaseColdTranscriptCaches,
  stepsToItems,
  stepsToItemsAsync,
} from '../lib/map.js'
import { promptTextDigest, writePromptNotices } from '../lib/prompt-notice.js'
import { createPromptRetries } from '../lib/prompt-session.js'
import { createAgyRuntime } from '../lib/runtime.js'

const FAKE = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))

function isoAt(sec) {
  const h = Math.floor(sec / 3600) % 24
  const m = Math.floor(sec / 60) % 60
  const s = sec % 60
  return `2026-12-01T${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}.000Z`
}

function writeBulkLines(file, count, makeLine) {
  const fd = openSync(file, 'w')
  try {
    let buf = ''
    for (let i = 0; i < count; i++) {
      buf += makeLine(i)
      if (buf.length >= 1 << 20) {
        writeSync(fd, buf)
        buf = ''
      }
    }
    if (buf) writeSync(fd, buf)
  } finally {
    closeSync(fd)
  }
}

function percentile(values, p) {
  const sorted = [...values].sort((a, b) => a - b)
  if (!sorted.length) return 0
  const idx = Math.min(sorted.length - 1, Math.floor((sorted.length - 1) * p))
  return sorted[idx]
}

function assertMinSeqEquivalence(steps, opts, minSeq, label) {
  const full = stepsToItems(steps, { ...opts, skipCache: true })
  const inc = stepsToItems(steps, { ...opts, minSeq })

  const expectedFiltered = full.items.filter((it) => it.seq >= minSeq)
  const actualFiltered = inc.items.filter((it) => it.seq >= minSeq)
  assert.deepEqual(actualFiltered, expectedFiltered, `${label}: items(seq >= ${minSeq}) mismatch`)

  assert.equal(inc.toSeq, full.toSeq, `${label}: toSeq mismatch`)
  assert.equal(inc.lastText, full.lastText, `${label}: lastText mismatch`)
  assert.deepEqual(inc.turnError, full.turnError, `${label}: turnError mismatch`)
  assert.deepEqual(inc.usage, full.usage, `${label}: usage mismatch`)
  assert.equal(inc.compacted, full.compacted, `${label}: compacted mismatch`)
  assert.deepEqual(inc.plan, full.plan, `${label}: plan mismatch`)

  if (opts.turnEnded === true) {
    const fullTd = full.items.findLast((it) => it.kind === 'turn_duration')
    const incTd = inc.items.findLast((it) => it.kind === 'turn_duration')
    assert.deepEqual(incTd, fullTd, `${label}: findLast(turn_duration) mismatch`)
    for (const it of inc.items) {
      if (it.seq < minSeq) {
        assert.equal(it.kind, 'turn_duration', `${label}: non-turn_duration item with seq < minSeq leaked`)
      }
    }
  } else {
    for (const it of inc.items) {
      assert.ok(it.seq >= minSeq, `${label}: item seq ${it.seq} < minSeq ${minSeq} leaked when turnEnded=${opts.turnEnded}`)
    }
  }
  return { full, inc }
}

test('bit-for-bit equivalence: >1500 steps across checkpoints, cross-boundary tools/update_steps, retried inputs, prompt notices, turn_duration, botmux interrupts, wakes, mode notices, sparse/non-monotonic seq, and middle/rewind invalidation', async () => {
  clearItemsStateCache()

  // 1. Multi-checkpoint (>1500 steps) with cross-boundary parallel tool calls + out-of-order GENERIC + update_steps plan_snapshot.
  const longSteps = []
  let idx = 0
  for (let turn = 0; turn < 380; turn++) {
    longSteps.push({
      step_index: idx++,
      type: 'USER_INPUT',
      source: 'USER_EXPLICIT',
      status: 'DONE',
      created_at: isoAt(idx),
      content: `Turn ${turn} prompt`,
    })
    longSteps.push({
      step_index: idx++,
      type: 'PLANNER_RESPONSE',
      source: 'MODEL',
      status: 'DONE',
      model: turn < 200 ? 'model-a' : 'model-b',
      input_tokens: 100 + turn,
      output_tokens: 20,
      context_window: 200000,
      created_at: isoAt(idx),
      thinking: `Thinking ${turn}`,
      tool_calls: [
        { name: 'run_command', args: { CommandLine: `echo ${turn}` } },
        {
          name: 'update_steps',
          args: {
            steps: [
              { title: `Step A ${turn}`, status: 'done' },
              { title: `Step B ${turn}`, status: 'in_progress' },
            ],
          },
        },
      ],
    })
    // Emit GENERIC results out of order (second tool result first, then first tool result).
    const firstResultIdx = idx++
    const secondResultIdx = idx++
    longSteps.push({
      step_index: secondResultIdx,
      type: 'GENERIC',
      source: 'MODEL',
      status: 'DONE',
      created_at: isoAt(secondResultIdx),
      content: '{"ok":true}',
    })
    longSteps.push({
      step_index: firstResultIdx,
      type: 'GENERIC',
      source: 'MODEL',
      status: 'DONE',
      created_at: isoAt(firstResultIdx),
      content: `Created At: 2026-12-01T00:00:00Z\nCompleted At: 2026-12-01T00:00:01Z\nOutput:\nran ${turn}`,
    })
    if (turn % 50 === 49) {
      longSteps.push({
        step_index: idx++,
        type: 'PLANNER_RESPONSE',
        source: 'MODEL',
        status: 'DONE',
        created_at: isoAt(idx),
        content: `Completed turn ${turn}`,
      })
    }
  }
  assert.ok(longSteps.length > 1520)

  // Warm itemsStateCache across multiple minSeq boundaries (crossing 512, 1024, 1536, cross-tool boundary, tip).
  const cacheSlot = '/tmp/equiv-long|0|1'
  const cacheKey = `${cacheSlot}|h1|m0`
  const baseOpts = { full: false, includeMedia: true, turnEnded: true, cacheSlot, cacheKey, brainDir: '/tmp/equiv-long' }
  for (const ms of [1, 510, 513, 1023, 1025, 1500, 1535, longSteps.length - 1, longSteps.length, longSteps.length + 1]) {
    assertMinSeqEquivalence(longSteps, baseOpts, ms, `long-cached-minSeq-${ms}`)
    assertMinSeqEquivalence(longSteps, { ...baseOpts, turnEnded: false }, ms, `long-open-minSeq-${ms}`)
  }
  // Async equivalence check too.
  const asyncInc = await stepsToItemsAsync(longSteps, { ...baseOpts, minSeq: 1500 })
  const syncFull = stepsToItems(longSteps, { ...baseOpts, skipCache: true })
  assert.deepEqual(
    asyncInc.items.filter((it) => it.seq >= 1500),
    syncFull.items.filter((it) => it.seq >= 1500),
    'stepsToItemsAsync(minSeq) must match full sync output',
  )

  // Middle dirty step object replacement at index 700 (between checkpoints 512 and 1024) must invalidate cleanly.
  const mutated = longSteps.slice()
  mutated[700] = { ...mutated[700], content: 'Modified middle step 700' }
  assertMinSeqEquivalence(mutated, baseOpts, 701, 'middle-dirty-minSeq-701')
  assertMinSeqEquivalence(mutated, baseOpts, 1500, 'middle-dirty-minSeq-1500')

  // Rewind / truncation from >1500 down to 600 steps must roll back to checkpoint 512 and match full.
  const truncated = longSteps.slice(0, 600)
  assertMinSeqEquivalence(truncated, baseOpts, 595, 'truncated-minSeq-595')

  // 2. prompt_notice deferred to next non-steered USER_INPUT AND flushed at end + retried inputs filtered out.
  const noticeSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(1), content: 'Prompt with notice', prompt_notice: { text: 'API Error: upstream failed', ts: isoAt(2), error: { turn_error: 'upstream failed' } } },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(3), tool_calls: [{ name: 'run_command', args: { CommandLine: 'ls' } }] },
    { step_index: 2, type: 'GENERIC', source: 'MODEL', status: 'DONE', created_at: isoAt(4), content: 'ok' },
    { step_index: 3, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(5), content: 'Steered follow-up', steered: true },
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(6), content: 'Next real turn', prompt_notice: { text: 'Tail notice', ts: isoAt(7) } },
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(8), content: 'Answer 2' },
  ]
  for (let ms = 1; ms <= 7; ms++) {
    assertMinSeqEquivalence(noticeSteps, { full: false, includeMedia: true, turnEnded: true, cacheKey: 'notice-k', cacheSlot: 'notice-s' }, ms, `notice-ms-${ms}`)
  }

  // 2b. withoutRetriedInputs hiding earlier retried user input + transient 401 error step (including cache transition from unfiltered -> filtered).
  const retryRawSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(100), content: 'Prior turn' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(101), content: 'Prior reply' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(102), content: 'Retry me' },
    { step_index: 3, type: 'ERROR_MESSAGE', status: 'DONE', created_at: isoAt(103), content: 'HTTP 401 UNAUTHENTICATED: missing required authentication credentials' },
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(104), content: 'Retry me' },
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(105), content: 'Recovered after 401 retry' },
  ]
  const retryHelper = createPromptRetries({
    exported: () => retryRawSteps,
    signInRequired: /sign in required/i,
    delayMs: 1,
  })
  retryHelper.promptRetries.set('retry-conv', [{
    base: 1,
    inputCount: 2,
    text: 'Retry me',
    startedAt: Date.parse(isoAt(102)),
    retriedAt: Date.parse(isoAt(104)),
    endedAt: Date.parse(isoAt(106)),
  }])
  const retryFiltered = retryHelper.withoutRetriedInputs('retry-conv', retryRawSteps)
  assert.deepEqual(retryFiltered.map((s) => s.step_index), [0, 1, 2, 5], 'withoutRetriedInputs must hide transient 401 error + duplicate retried user input')
  // Prime itemsStateCache with unfiltered steps first, then run minSeq on retryFiltered with the same cacheKey to verify mismatch invalidation.
  assertMinSeqEquivalence(retryRawSteps, { full: false, includeMedia: true, turnEnded: true, cacheKey: 'retry-k', cacheSlot: 'retry-s' }, 6, 'retry-unfiltered-prime')
  for (let ms = 1; ms <= 7; ms++) {
    const res = assertMinSeqEquivalence(retryFiltered, { full: false, includeMedia: true, turnEnded: true, cacheKey: 'retry-k', cacheSlot: 'retry-s' }, ms, `retry-filtered-ms-${ms}`)
    assert.equal(res.inc.turnError, undefined, `retry-filtered-ms-${ms}: hidden transient 401 must not surface turnError`)
  }

  // 3. turn_duration across boundary: (a) pendingReply before minSeq followed by CHECKPOINT; (b) lastTurnDuration before minSeq followed by error turn.
  const tdCheckpointSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(10), content: 'Q1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(11), content: 'A1' },
    { step_index: 2, type: 'CHECKPOINT', status: 'DONE', created_at: isoAt(12) },
  ]
  assertMinSeqEquivalence(tdCheckpointSteps, { full: false, includeMedia: true, turnEnded: true, cacheKey: 'td-cp', cacheSlot: 'td-cp' }, 3, 'td-checkpoint-ended')
  assertMinSeqEquivalence(tdCheckpointSteps, { full: false, includeMedia: true, turnEnded: false, cacheKey: 'td-cp', cacheSlot: 'td-cp' }, 3, 'td-checkpoint-open')

  const tdErrorAfterDoneSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(20), content: 'Q1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(21), content: 'A1' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(22), content: 'Q2' },
    { step_index: 3, type: 'ERROR_MESSAGE', status: 'DONE', created_at: isoAt(23), content: 'Backend failed' },
  ]
  assertMinSeqEquivalence(tdErrorAfterDoneSteps, { full: false, includeMedia: true, turnEnded: true, cacheKey: 'td-err', cacheSlot: 'td-err' }, 4, 'td-lastTurnDuration-preserved')
  assertMinSeqEquivalence(tdErrorAfterDoneSteps, { full: false, includeMedia: true, turnEnded: false, cacheKey: 'td-err', cacheSlot: 'td-err' }, 4, 'td-lastTurnDuration-not-ended')

  // #33041 parity: cancelled/interrupted pendingReply (a.c=1) at seq < minSeq must NOT overwrite lastTurnDuration or leak a notice with seq < minSeq.
  const tdCancelledAfterDoneSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(24), content: 'Q1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(25), content: 'A1' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(26), content: 'Q2' },
    { step_index: 3, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_CANCELLED', created_at: isoAt(27), content: 'cancelled tool' },
    { step_index: 4, type: 'CHECKPOINT', status: 'DONE', created_at: isoAt(28) },
  ]
  assertMinSeqEquivalence(tdCancelledAfterDoneSteps, { full: false, includeMedia: true, turnEnded: true, cacheKey: 'td-canc', cacheSlot: 'td-canc' }, 5, 'td-cancelled-preserves-prior-turn-duration')
  assertMinSeqEquivalence(tdCancelledAfterDoneSteps, { full: false, includeMedia: true, turnEnded: true, cacheKey: 'td-canc', cacheSlot: 'td-canc' }, 4, 'td-cancelled-emits-notice-at-minSeq')

  // 4. BOTMUX_NOTHING_TO_SEND followed by interrupted ERROR_MESSAGE ("已中断") vs real text followed by interrupted ERROR_MESSAGE.
  const botmuxInterrupted = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(30), content: 'Ping' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(31), content: 'BOTMUX_NOTHING_TO_SEND' },
    { step_index: 2, type: 'ERROR_MESSAGE', status: 'DONE', created_at: isoAt(32), content: 'The stream was interrupted.' },
  ]
  const bmRes = assertMinSeqEquivalence(botmuxInterrupted, { full: false, includeMedia: true, turnEnded: false, cacheKey: 'bm-1', cacheSlot: 'bm-1' }, 3, 'botmux-interrupted')
  assert.ok(bmRes.inc.items.some((it) => it.kind === 'notice' && it.text === '已中断'), 'BOTMUX_NOTHING_TO_SEND must leave lastText empty so interrupted notice emits')

  const realTextInterrupted = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(33), content: 'Ping' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(34), content: 'Real reply' },
    { step_index: 2, type: 'ERROR_MESSAGE', status: 'DONE', created_at: isoAt(35), content: 'The stream was interrupted.' },
  ]
  const rtRes = assertMinSeqEquivalence(realTextInterrupted, { full: false, includeMedia: true, turnEnded: false, cacheKey: 'bm-2', cacheSlot: 'bm-2' }, 3, 'real-text-interrupted')
  assert.equal(rtRes.inc.items.some((it) => it.kind === 'notice' && it.text === '已中断'), false)

  // 5. Background wake boundaries (SYSTEM_MESSAGE, PERSONA_AUTONOMOUS_WAKE).
  const wakeSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(40), content: 'Start task' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(41), content: 'Started' },
    { step_index: 2, type: 'SYSTEM_MESSAGE', status: 'DONE', created_at: isoAt(42), content: '<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-01T00:00:42Z sender=s/task-1 content=Task id "s/task-1" finished with result:\nCommand exited with code 0.\n</SYSTEM_MESSAGE>' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(43), content: 'Wake follow-up' },
    { step_index: 4, type: 'PERSONA_AUTONOMOUS_WAKE', status: 'DONE', created_at: isoAt(44) },
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(45), content: 'Autonomous reply' },
  ]
  for (let ms = 1; ms <= 6; ms++) {
    assertMinSeqEquivalence(wakeSteps, { full: false, includeMedia: true, turnEnded: true, cacheKey: 'wake-k', cacheSlot: 'wake-s' }, ms, `wake-ms-${ms}`)
  }

  // 6. Sparse/non-monotonic step_index + modeNotices reindexing + nativeTails gap error.
  const weirdSteps = [
    { step_index: 0, native_step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(50), content: 'First' },
    { step_index: 1, type: 'PERSONA_MODE_NOTICE', status: 'DONE', created_at: isoAt(51), content: 'Mode fallback notice' },
    { step_index: 5, native_step_index: 4, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(52), content: 'Sparse reply' },
    { step_index: 3, native_step_index: 2, type: 'ERROR_MESSAGE', status: 'DONE', created_at: isoAt(53), content: 'Gap native error' },
    { step_index: 10, native_step_index: 9, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(54), content: 'Later reply' },
  ]
  for (const ms of [1, 2, 4, 6, 11]) {
    assertMinSeqEquivalence(weirdSteps, { full: false, includeMedia: true, turnEnded: true, cacheKey: 'weird-k', cacheSlot: 'weird-s' }, ms, `weird-ms-${ms}`)
  }

  clearItemsStateCache()
})

test('F === t.stepCount itemsCache prefix reuse + oversized >48 MiB skips itemsCache, evicts stale slot, and populates bounded itemsStateCache', () => {
  clearItemsStateCache()
  const brainDir = '/tmp/agy-oversize-cache-test'
  const cacheSlot = `${brainDir}|0|1`
  const smallKey = `${cacheSlot}|h-small|m0`
  const smallSteps = markImmutableSteps(Array.from({ length: 100 }, (_, i) => ({
    step_index: i,
    type: i % 2 === 0 ? 'USER_INPUT' : 'PLANNER_RESPONSE',
    source: i % 2 === 0 ? 'USER_EXPLICIT' : 'MODEL',
    status: 'DONE',
    created_at: isoAt(i),
    content: `Step ${i}`,
  })))

  // Warm itemsCache for 100 immutable steps.
  const baseRes = stepsToItems(smallSteps, { brainDir, full: false, includeMedia: true, cacheSlot, cacheKey: smallKey, immutablePrefix: smallSteps.length })
  assert.equal(hasCachedItems(smallKey), true)

  // Now map 100 immutable + 1 live step with captureStateAt === 100 (F === t.stepCount!).
  const liveStep = { step_index: 100, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'RUNNING', created_at: isoAt(100), content: 'Live tail' }
  const liveRes = stepsToItems([...smallSteps, liveStep], {
    brainDir,
    full: false,
    includeMedia: true,
    cacheSlot,
    cacheKey: smallKey,
    immutablePrefix: smallSteps.length,
    baseSteps: smallSteps,
    captureStateAt: smallSteps.length,
  })
  assert.ok(liveRes.capturedState, 'captureStateAt === t.stepCount must still produce capturedState')
  assert.equal(liveRes.capturedItemCount, baseRes.items.length)
  assert.equal(liveRes.items[0], baseRes.items[0], 'F === t.stepCount must reuse cached prefix items instead of remapping')
  assert.equal(liveRes.capturedItems[0], baseRes.items[0], 'capturedItems must match cached prefix')
  assert.equal(liveRes.items.at(-1).text, 'Live tail')

  // Now build an oversized >48 MiB transcript (2,200 steps x ~12,000 chars = ~53 MiB UTF-16 itemWeight > 48 MiB ordinary cap).
  const chunk = 'a'.repeat(12_000)
  const hugeSteps = markImmutableSteps(Array.from({ length: 2200 }, (_, i) => ({
    step_index: i,
    type: 'PLANNER_RESPONSE',
    source: 'MODEL',
    status: 'DONE',
    created_at: isoAt(i),
    content: `Huge ${i} ${chunk}`,
  })))
  const hugeKey = `${cacheSlot}|h-huge|m0`
  const hugeRes = stepsToItems(hugeSteps, { brainDir, full: false, includeMedia: true, cacheSlot, cacheKey: hugeKey, immutablePrefix: hugeSteps.length, turnEnded: false })
  assert.equal(hugeRes.items.length, 2200)
  assert.equal(hasCachedItems(hugeKey), false, 'oversized >48 MiB items must not enter itemsCache')
  assert.equal(hasCachedItems(smallKey), false, 'oversized run on same cacheSlot must evict stale itemsCache slot entry')

  const stAfterHuge = itemsStateCacheStats()
  assert.equal(stAfterHuge.count, 1, 'oversized full run must populate itemsStateCache')
  assert.ok(stAfterHuge.bytes > 0 && stAfterHuge.bytes <= 8 * 1024 * 1024)

  // Subsequent minSeq call on the same immutable hugeSteps hits itemsStateCache via O(1) stepsRef!
  const incRes = stepsToItems(hugeSteps, {
    brainDir,
    full: false,
    includeMedia: true,
    cacheSlot,
    cacheKey: hugeKey,
    immutablePrefix: hugeSteps.length,
    baseSteps: hugeSteps,
    turnEnded: false,
    minSeq: 2200,
  })
  assert.equal(incRes.items.length, 1)
  assert.equal(incRes.items[0].seq, 2200)

  // releaseColdTranscriptCaches evicts itemsStateCache for an unprotected brainDir, while protecting a watched one.
  protectBrainDir(brainDir, true)
  releaseColdTranscriptCaches(brainDir, 0)
  assert.equal(itemsStateCacheStats().count, 1, 'protected brainDir keeps itemsStateCache')
  protectBrainDir(brainDir, false)
  releaseColdTranscriptCaches(brainDir, 0)
  assert.equal(itemsStateCacheStats().count, 0, 'releaseColdTranscriptCaches clears unprotected brainDir itemsStateCache')

  // Cap enforcement: 80 distinct cacheKeys stay <= 64 entries and <= 8 MiB; same cacheSlot evicts previous key immediately.
  for (let i = 0; i < 80; i++) {
    stepsToItems(smallSteps, {
      brainDir: `/tmp/agy-cap-${i}`,
      full: false,
      includeMedia: true,
      cacheSlot: `/tmp/agy-cap-${i}|0|1`,
      cacheKey: `/tmp/agy-cap-${i}|0|1|h${i}|m0`,
      minSeq: 100,
    })
  }
  const stCapped = itemsStateCacheStats()
  assert.ok(stCapped.count <= 64, `expected <= 64 entries, got ${stCapped.count}`)
  assert.ok(stCapped.bytes <= 8 * 1024 * 1024, `expected <= 8 MiB, got ${stCapped.bytes}`)

  clearItemsStateCache()
  stepsToItems(smallSteps, { brainDir, full: false, includeMedia: true, cacheSlot, cacheKey: `${cacheSlot}|hA|m0`, minSeq: 100 })
  stepsToItems(smallSteps, { brainDir, full: false, includeMedia: true, cacheSlot, cacheKey: `${cacheSlot}|hB|m0`, minSeq: 100 })
  assert.equal(itemsStateCacheStats().count, 1, 'rewriting same cacheSlot must evict old state key immediately')

  // P1 regression: itemsStateCache cold-start from non-512-aligned itemsCache must preserve checkpoints and self-heal on fallback instead of locking into O(N) rescans.
  clearItemsStateCache()
  const nonAlignedN = 2000 // 2000 % 512 !== 0, small enough to enter itemsCache
  const nonAlignedBase = markImmutableSteps(Array.from({ length: nonAlignedN }, (_, i) => ({
    step_index: i,
    type: i % 2 === 0 ? 'USER_INPUT' : 'PLANNER_RESPONSE',
    source: i % 2 === 0 ? 'USER_EXPLICIT' : 'MODEL',
    status: 'DONE',
    created_at: isoAt(i),
    content: `NonAligned ${i}`,
  })))
  const naBrain = '/tmp/agy-non-aligned-p1'
  const naSlot = `${naBrain}|0|1`
  const naKey = `${naSlot}|h-na|m0`
  stepsToItems(nonAlignedBase, { brainDir: naBrain, full: false, includeMedia: true, turnEnded: false, cacheSlot: naSlot, cacheKey: naKey })
  assert.equal(hasCachedItems(naKey), true)

  const step2000 = { step_index: nonAlignedN, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(nonAlignedN), content: 'Tail 2000' }
  const step2001 = { step_index: nonAlignedN + 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(nonAlignedN + 1), content: 'Tail 2001' }
  const steps2001 = markImmutableSteps([...nonAlignedBase, step2000])
  const steps2002 = markImmutableSteps([...nonAlignedBase, step2000, step2001])

  // Step 2001 seeds itemsStateCache from itemsCache (2000 -> [2000, 2001]).
  stepsToItems(steps2001, { brainDir: naBrain, full: false, includeMedia: true, turnEnded: false, cacheSlot: naSlot, cacheKey: naKey, minSeq: nonAlignedN + 1 })
  // Step 2002 advances from 2001 -> must retain checkpoint 2001 (not drop all non-512 checkpoints!).
  stepsToItems(steps2002, { brainDir: naBrain, full: false, includeMedia: true, turnEnded: false, cacheSlot: naSlot, cacheKey: naKey, minSeq: nonAlignedN + 2 })

  let tipMsgIdCalls = 0
  const tipRepeat = stepsToItems(steps2002, {
    brainDir: naBrain,
    full: false,
    includeMedia: true,
    turnEnded: true,
    cacheSlot: naSlot,
    cacheKey: naKey,
    minSeq: nonAlignedN + 2,
    clientMsgIdFor: () => { tipMsgIdCalls++; return undefined },
  })
  assert.ok(tipMsgIdCalls <= 2, `repeated minSeq=N+2 must resume from preserved checkpoint 2001 (O(1)), got ${tipMsgIdCalls} USER_INPUT scans`)
  const full2002 = stepsToItems(steps2002, { brainDir: naBrain, full: false, includeMedia: true, turnEnded: true, skipCache: true })
  assert.deepEqual(tipRepeat.items.filter((it) => it.seq >= nonAlignedN + 2), full2002.items.filter((it) => it.seq >= nonAlignedN + 2))
  assert.deepEqual(tipRepeat.items.findLast((it) => it.kind === 'turn_duration'), full2002.items.findLast((it) => it.kind === 'turn_duration'))

  // Querying earlier minSeq=1000 triggers one fallback scan that self-heals full stride-512 checkpoints; second query at minSeq=1000 must hit checkpoint 512!
  stepsToItems(steps2002, { brainDir: naBrain, full: false, includeMedia: true, turnEnded: true, cacheSlot: naSlot, cacheKey: naKey, minSeq: 1000 })
  let healedMsgIdCalls = 0
  const healedRes = stepsToItems(steps2002, {
    brainDir: naBrain,
    full: false,
    includeMedia: true,
    turnEnded: true,
    cacheSlot: naSlot,
    cacheKey: naKey,
    minSeq: 1000,
    clientMsgIdFor: () => { healedMsgIdCalls++; return undefined },
  })
  assert.ok(healedMsgIdCalls < 800, `self-healed stride-512 checkpoints must resume from step 512 (~745 user steps, not ~1001), got ${healedMsgIdCalls}`)
  assert.deepEqual(healedRes.items.filter((it) => it.seq >= 1000), full2002.items.filter((it) => it.seq >= 1000))

  // P2 #1 regression: itemsCache warmed with turnEnded:undefined (ce=false) must NOT poison a subsequent turnEnded:true (ce=true) full or minSeq>0 lookup.
  clearItemsStateCache()
  const tdMixSteps = markImmutableSteps([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(10), content: 'Mix Q1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(11), content: 'Mix A1' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(12), content: 'Mix Q2' },
    { step_index: 3, type: 'ERROR_MESSAGE', status: 'DONE', created_at: isoAt(13), content: 'Mix failure' },
  ])
  const mixBrain = '/tmp/agy-td-mix-p2'
  const mixSlot = `${mixBrain}|0|1`
  const mixKey = `${mixSlot}|h-mix|m0`
  const mixFull = stepsToItems(tdMixSteps, { brainDir: mixBrain, full: false, includeMedia: true, turnEnded: true, skipCache: true })
  const expectedMixTd = mixFull.items.findLast((it) => it.kind === 'turn_duration')
  assert.ok(expectedMixTd, 'full mapping must produce prior turn_duration')
  // Warm itemsCache with turnEnded: undefined (ce=false, lastTurnDuration=null).
  stepsToItems(tdMixSteps.slice(0, 3), { brainDir: mixBrain, full: false, includeMedia: true, cacheSlot: mixSlot, cacheKey: mixKey })
  // Now call with turnEnded: true AND minSeq: 4 on the SAME cacheKey -> must NOT inherit null lastTurnDuration from ce=false itemsCache entry!
  const mixInc = stepsToItems(tdMixSteps, { brainDir: mixBrain, full: false, includeMedia: true, turnEnded: true, cacheSlot: mixSlot, cacheKey: mixKey, minSeq: 4 })
  assert.deepEqual(mixInc.items.findLast((it) => it.kind === 'turn_duration'), expectedMixTd, 'ce=false itemsCache warm-up must not drop turn_duration on ce=true minSeq lookup')
  // Also verify full-path itemsCache hit respects trackTurnEnd when turnEnded changes from undefined -> true.
  stepsToItems(tdMixSteps, { brainDir: mixBrain, full: false, includeMedia: true, cacheSlot: mixSlot, cacheKey: mixKey })
  const mixFullAfter = stepsToItems(tdMixSteps, { brainDir: mixBrain, full: false, includeMedia: true, turnEnded: true, cacheSlot: mixSlot, cacheKey: mixKey })
  assert.deepEqual(mixFullAfter.items.findLast((it) => it.kind === 'turn_duration'), expectedMixTd, 'ce=false itemsCache entry must not be reused for ce=true full lookup')

  clearItemsStateCache()
})

test('stack-overflow P0 regression: applyTranscriptLine / readTranscript merges 150,000 tail/rest and restored steps without RangeError', { timeout: 30_000 }, (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-tail-stack-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const brainDir = join(dir, 'brain')
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')

  const N = 150_000
  const fd = openSync(file, 'w')
  try {
    let buf = ''
    for (let i = 0; i < N; i++) {
      buf += `{"step_index":${i},"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-01T00:00:00Z","content":"s${i}"}\n`
      if (buf.length >= 1 << 20) {
        writeSync(fd, buf)
        buf = ''
      }
    }
    // 1) Branch rewind to step_index 0: puts all 150,000 steps into state.tail!
    buf += `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-01T01:00:00Z","content":"branch-0"}\n`
    // 2) Step past tail's last index (150,000 > 149,999): restores all 150,000 tail + rest via merge/sort without out.push(...arr) stack overflow!
    buf += `{"step_index":${N},"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-01T01:00:01Z","content":"after-tail"}\n`
    // 3) Step <= state.restored.at(-1).step_index (149,999): triggers reviseTranscript(..., state.restored) + O(N) compaction without stack overflow!
    buf += `{"step_index":${N - 1},"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-01T01:00:02Z","content":"overwrite-restored"}\n`
    writeSync(fd, buf)
  } finally {
    closeSync(fd)
  }

  const parsed = readTranscript(brainDir, true)
  assert.equal(parsed.steps.length, 3, 'restored tail removed on later overwrite, leaving branch-0, overwrite-restored, after-tail')
  assert.deepEqual(parsed.steps.map((s) => s.step_index), [0, N - 1, N])
  assert.equal(parsed.steps[1].content, 'overwrite-restored')
})

test('unwatched & transcript:true active polls skip mapping and preserve catch-up on watch; yielded huge >16 MiB poll performs 0 sync readFileSync; stop() clears itemsStateCache', { timeout: 60_000 }, async (t) => {
  clearItemsStateCache()
  const dir = mkdtempSync(join(tmpdir(), 'agy-inc-runtime-'))
  writeFileSync(join(dir, 'updates.jsonl'), '')
  writeFileSync(join(dir, 'calls.jsonl'), '')
  const rawId = '11111111-2222-4333-8444-555555555555'
  const sid = `agy-${rawId}`
  const agyDir = join(dir, 'config')
  const logs = join(agyDir, 'brain', rawId, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')

  // Write a >17 MiB transcript (2,400 steps x ~7.5 KiB = ~18 MiB > 16 MiB HUGE_TRANSCRIPT_READ_BYTES).
  const pad = 'p'.repeat(7_500)
  const baseCount = 2400
  writeBulkLines(file, baseCount, (i) => JSON.stringify({
    step_index: i,
    type: i % 2 === 0 ? 'USER_INPUT' : 'PLANNER_RESPONSE',
    source: i % 2 === 0 ? 'USER_EXPLICIT' : 'MODEL',
    status: 'DONE',
    created_at: isoAt(i),
    content: `Base ${i} ${pad}`,
  }) + '\n')
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(
    rawId, 'CASCADE_RUN_STATUS_IDLE', baseCount, 'Huge Active', JSON.stringify([`file://${dir}`]), '2026-12-01T00:00:00Z',
  )

  let clockNow = 1_000
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: process.execPath,
    agyArgs: [FAKE, dir],
    agyDir,
    home: dir,
    socketPath: node.path,
    exportPollMs: 40,
    watchPollMs: 40,
    foregroundLimitMs: 500,
    workClock: () => clockNow,
    log: () => {},
  })
  t.after(async () => {
    await runtime.stop().catch(() => {})
    try { db.close() } catch {}
    rmSync(dir, { recursive: true, force: true })
    clearItemsStateCache()
  })

  const calls = () => readFileSync(join(dir, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const update = (value) => appendFileSync(join(dir, 'updates.jsonl'), `${JSON.stringify(value)}\n`)

  runtime.start()
  await node.ready
  await until('session listed', () => node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === sid), 15_000)

  // Subscribe with transcript: true (no session.items push subscription -> watchedPolls does NOT include sid).
  await node.peer.call('session.watch', { session_id: sid, transcript: true })
  await node.peer.call('session.send', { session_id: sid, text: 'Active huge question', client_msg_id: 'cmid-huge-1' })
  await until('prompt started', () => calls().filter((c) => c.method === 'session/prompt').length === 1, 15_000)

  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Thinking while transcript:true' } })
  // Poll repeatedly while transcript:true: must be fast (<5ms/tick) and push 0 session.items.
  await new Promise((r) => setTimeout(r, 200))
  const t0 = performance.now()
  for (let k = 0; k < 20; k++) runtime.pollAppend(rawId)
  const unwatchedMs = (performance.now() - t0) / 20
  assert.ok(unwatchedMs < 5, `transcript:true live polls must short-circuit cheaply, got ${unwatchedMs.toFixed(2)}ms/tick`)
  assert.equal(node.all('session.items').length, 0)

  // Now switch to real watch (since_seq: 0) -> must catch up and deliver the live thinking & final reply!
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await until('rewatch delivers live thinking', () =>
    node.all('session.items').some((b) => (b.items ?? []).some((it) => it.kind === 'thinking' && it.text.includes('Thinking while transcript:true'))),
  10_000)

  // Keep session.watch ACTIVE and advance workClock past foregroundLimitMs so turn.yielded becomes true (liveOverlay becomes null while promptTurns still has turn AND watchedPolls stays active!).
  clockNow += 1_000
  await until('foreground turn yielded to idle', () =>
    node.last('runtime.sessions')?.sessions?.find((r) => r.session_id === sid)?.status === 'idle',
  10_000)

  // Evict `file` from transcriptCache even while activeTranscriptBrains + watchedRawIds protect it (130 tier-4 entries exceed MAX_CACHED_TRANSCRIPTS=128).
  const evictedDirs = []
  const releases = []
  for (let i = 0; i < 130 && hasCachedTranscript(file); i++) {
    const evDir = join(dir, 'evict-t4', String(i))
    const evLogs = join(evDir, '.system_generated', 'logs')
    mkdirSync(evLogs, { recursive: true })
    writeFileSync(join(evLogs, 'transcript_full.jsonl'), `${JSON.stringify({ step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: isoAt(i), content: `e${i}` })}\n`)
    releases.push(protectActiveTranscript(evDir))
    readTranscript(evDir, true)
    evictedDirs.push(evDir)
  }
  for (const rel of releases) rel()
  for (const evDir of evictedDirs) releaseColdTranscriptCaches(evDir, 0)
  assert.equal(hasCachedTranscript(file), false, 'test setup must evict >16 MiB file from transcriptCache so isUncachedHugeTranscript is true')

  // Append new disk steps while yielded + watched + uncached (>16 MiB): runPromptPollTick must route to async syncTranscriptAppendAsync with 0 sync readFileSync AND deliver the new reply to the watched client!
  let syncFullReads = 0
  const origReadFileSync = fs.readFileSync
  fs.readFileSync = function (p, ...args) {
    if (String(p) === file) syncFullReads++
    return origReadFileSync.call(this, p, ...args)
  }
  syncBuiltinESMExports()
  t.after(() => {
    fs.readFileSync = origReadFileSync
    syncBuiltinESMExports()
  })

  appendFileSync(
    file,
    `${JSON.stringify({ step_index: baseCount, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(baseCount), content: 'Active huge question' })}\n` +
    `${JSON.stringify({ step_index: baseCount + 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: isoAt(baseCount + 1), content: 'Yielded disk reply delivered async' })}\n`,
  )
  await until('watched yielded huge disk append delivered asynchronously', () =>
    node.all('session.items').some((b) => (b.items ?? []).some((it) => it.kind === 'text' && it.text.includes('Yielded disk reply delivered async'))),
  15_000)
  assert.equal(syncFullReads, 0, `runPromptPollTick on watched yielded uncached >16 MiB session must perform 0 sync readFileSync, got ${syncFullReads}`)

  // Finish the turn cleanly and verify stop() clears itemsStateCache to 0.
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Done after yield' } })
  update({ end: true })
  await until('turn finished', () => runtime._debugStats().itemsStateCacheCount >= 0, 5_000)
  // Seed itemsStateCache explicitly via a minSeq call so we prove stop() clears non-zero state.
  stepsToItems([{ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(0), content: 'x' }], {
    brainDir: join(agyDir, 'brain', rawId),
    cacheSlot: `${join(agyDir, 'brain', rawId)}|0|1`,
    cacheKey: `${join(agyDir, 'brain', rawId)}|0|1|h-stop|m0`,
    minSeq: 1,
  })
  assert.ok(runtime._debugStats().itemsStateCacheCount > 0)
  await runtime.stop()
  assert.equal(runtime._debugStats().itemsStateCacheCount, 0, 'stop() must clear itemsStateCache count to 0')
  assert.equal(runtime._debugStats().itemsStateCacheBytes, 0, 'stop() must clear itemsStateCache bytes to 0')
})

test('20k-step active-polling benchmark (>48 MiB itemsCache bypass): unwatched/transcript:true, watched steady-state, and watched with promptNotices (rollingTails disabled)', { timeout: 60_000 }, async (t) => {
  clearItemsStateCache()
  const dir = mkdtempSync(join(tmpdir(), 'agy-20k-bench-'))
  writeFileSync(join(dir, 'updates.jsonl'), '')
  writeFileSync(join(dir, 'calls.jsonl'), '')
  const rawId = '22222222-3333-4444-8555-666666666666'
  const sid = `agy-${rawId}`
  const agyDir = join(dir, 'config')
  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')

  // 20,000 steps x ~1,800 chars => ~76 MiB UTF-16 itemWeight (exceeds BOTH 48 MiB and 64 MiB itemsCache caps!).
  const N = 20_000
  const bodyPad = 'b'.repeat(1_800)
  writeBulkLines(file, N, (i) => JSON.stringify({
    step_index: i,
    type: i % 2 === 0 ? 'USER_INPUT' : 'PLANNER_RESPONSE',
    source: i % 2 === 0 ? 'USER_EXPLICIT' : 'MODEL',
    status: 'DONE',
    created_at: isoAt(i),
    content: `Step ${i} ${bodyPad}`,
  }) + '\n')
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)

  // Write a real matching .persona-prompt-notices receipt BEFORE runtime.start() so loadedPromptNoticeIds loads it,
  // disabling rollingEligible() (rollingTailCount === 0) and genuinely exercising withPromptNotices + promptNoticeStepCache!
  writePromptNotices(brainDir, new Map([[
    1,
    {
      startedAt: 0,
      textHash: promptTextDigest(`Step 0 ${bodyPad}`),
      notice: { text: 'Prior notice', ts: '2026-12-01T23:59:59Z' },
    },
  ]]))

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(
    rawId, 'CASCADE_RUN_STATUS_IDLE', N, '20k Bench', JSON.stringify([`file://${dir}`]), '2026-12-01T00:00:00Z',
  )

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: process.execPath,
    agyArgs: [FAKE, dir],
    agyDir,
    home: dir,
    socketPath: node.path,
    exportPollMs: 60_000,
    watchPollMs: 60_000,
    log: () => {},
  })
  t.after(async () => {
    await runtime.stop().catch(() => {})
    try { db.close() } catch {}
    rmSync(dir, { recursive: true, force: true })
    clearItemsStateCache()
  })

  const calls = () => readFileSync(join(dir, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const update = (value) => appendFileSync(join(dir, 'updates.jsonl'), `${JSON.stringify(value)}\n`)

  runtime.start()
  await node.ready
  await until('20k session listed', () => node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === sid), 25_000)

  // (c) Watched with promptNotices (rollingTails disabled, loaded before start) incremental append on exported transcript!
  await node.peer.call('session.watch', { session_id: sid, since_seq: N })
  const firstPage = await node.peer.call('session.items', { session_id: sid, before_seq: 4, limit: 10 })
  assert.ok(firstPage.items.some((it) => it.kind === 'notice' && it.text === 'Prior notice'), 'loaded prompt_notice must genuinely render via withPromptNotices')
  assert.equal(runtime._debugStats().rollingTailCount, 0, 'real loaded promptNotices must disable rollingTails (rollingTailCount === 0)')

  const noticeAppendTimes = []
  let seqNow = N
  // Prime first exported append so itemsStateCache has 20,000 steps.
  appendFileSync(file, JSON.stringify({ step_index: seqNow++, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: isoAt(seqNow), content: 'Prime exported' }) + '\n')
  runtime.pollAppend(rawId)
  for (let i = 0; i < 50; i++) {
    appendFileSync(file, JSON.stringify({ step_index: seqNow++, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: isoAt(seqNow), content: `Exported delta ${i}` }) + '\n')
    const t0 = performance.now()
    runtime.pollAppend(rawId)
    noticeAppendTimes.push(performance.now() - t0)
  }
  assert.equal(runtime._debugStats().rollingTailCount, 0, '50 watched exported appends with promptNotices must keep rollingTailCount === 0')

  // Start an active live turn on the 20,000+ step session to benchmark Tier 1/2/3 live polling.
  await node.peer.call('session.watch', { session_id: sid, transcript: true })
  await node.peer.call('session.send', { session_id: sid, text: 'Bench live prompt', client_msg_id: 'cmid-bench-1' })
  await until('bench prompt started', () => calls().filter((c) => c.method === 'session/prompt').length === 1, 15_000)

  // (a) 50 active poll ticks while unwatched / transcript:true.
  runtime.pollAppend(rawId) // prime snap
  const unwatchedTimes = []
  for (let i = 0; i < 50; i++) {
    const t0 = performance.now()
    runtime.pollAppend(rawId)
    unwatchedTimes.push(performance.now() - t0)
  }

  // (b) 50 active poll ticks while watched (steady-state unchanged + live 1-step tail updates).
  await node.peer.call('session.watch', { session_id: sid, since_seq: seqNow })
  runtime.pollAppend(rawId) // initial watched sync (primes itemsStateCache)
  const watchedSteadyTimes = []
  for (let i = 0; i < 50; i++) {
    const t0 = performance.now()
    runtime.pollAppend(rawId)
    watchedSteadyTimes.push(performance.now() - t0)
  }

  // Measure live tail 1-step incremental append (20,051 immutable prefix + 1 new live step per tick via itemsStateCache).
  const watchedAppendTimes = []
  const baseSteps = readTranscript(brainDir, true).steps
  const baseLen = baseSteps.length
  assert.equal(baseLen, seqNow)
  const benchSlot = `${brainDir}|0|1`
  const benchKey = `${benchSlot}|bench-live|m1`
  // Prime itemsStateCache at baseLen steps.
  stepsToItems([...baseSteps, { step_index: baseLen, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: isoAt(baseLen), content: 'Live 0' }], {
    brainDir,
    full: false,
    includeMedia: true,
    cacheSlot: benchSlot,
    cacheKey: benchKey,
    immutablePrefix: baseLen,
    baseSteps,
    turnEnded: false,
    minSeq: baseLen + 1,
  })
  for (let i = 1; i <= 50; i++) {
    const live = [{ step_index: baseLen + i, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'RUNNING', created_at: isoAt(baseLen + i), thinking: `Step ${i}` }]
    const combined = baseSteps.concat(live)
    const t0 = performance.now()
    const mapped = stepsToItems(combined, {
      brainDir,
      full: false,
      includeMedia: true,
      cacheSlot: benchSlot,
      cacheKey: benchKey,
      immutablePrefix: baseLen,
      baseSteps,
      turnEnded: false,
      minSeq: baseLen + i + 1,
    })
    watchedAppendTimes.push(performance.now() - t0)
    assert.equal(mapped.items.length, 1)
    assert.equal(mapped.items[0].seq, baseLen + i + 1)
  }

  update({ sessionId: rawId, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Bench done reply' } })
  update({ end: true })
  await until('bench turn settled', () => node.last('runtime.sessions')?.sessions?.find((r) => r.session_id === sid)?.status !== 'working', 15_000)

  const dbg = runtime._debugStats()
  const p50Unwatched = percentile(unwatchedTimes, 0.5)
  const maxUnwatched = Math.max(...unwatchedTimes)
  const p50Steady = percentile(watchedSteadyTimes, 0.5)
  const maxSteady = Math.max(...watchedSteadyTimes)
  const p50LiveAppend = percentile(watchedAppendTimes, 0.5)
  const maxLiveAppend = Math.max(...watchedAppendTimes)
  const p50NoticeAppend = percentile(noticeAppendTimes, 0.5)
  const maxNoticeAppend = Math.max(...noticeAppendTimes)

  console.log(
    `20k-step bench (50 ticks each): ` +
    `unwatched p50=${p50Unwatched.toFixed(3)}ms max=${maxUnwatched.toFixed(3)}ms | ` +
    `watched-steady p50=${p50Steady.toFixed(3)}ms max=${maxSteady.toFixed(3)}ms | ` +
    `watched-live-1step p50=${p50LiveAppend.toFixed(3)}ms max=${maxLiveAppend.toFixed(3)}ms | ` +
    `watched-promptNotice-append p50=${p50NoticeAppend.toFixed(3)}ms max=${maxNoticeAppend.toFixed(3)}ms | ` +
    `itemsStateCache=${dbg.itemsStateCacheCount} entries / ${(dbg.itemsStateCacheBytes / 1024).toFixed(1)} KiB`,
  )

  assert.ok(p50Unwatched < 15, `unwatched p50 ${p50Unwatched.toFixed(2)}ms must be < 15ms`)
  assert.ok(p50Steady < 15, `watched steady-state p50 ${p50Steady.toFixed(2)}ms must be < 15ms`)
  assert.ok(p50LiveAppend < 15, `watched live 1-step append p50 ${p50LiveAppend.toFixed(2)}ms must be < 15ms`)
  assert.ok(p50NoticeAppend < 15, `watched promptNotice append p50 ${p50NoticeAppend.toFixed(2)}ms must be < 15ms`)
  assert.ok(dbg.itemsStateCacheBytes <= 8 * 1024 * 1024, `itemsStateCacheBytes ${dbg.itemsStateCacheBytes} exceeded 8 MiB`)
  assert.ok(dbg.itemsStateCacheCount <= 64, `itemsStateCacheCount ${dbg.itemsStateCacheCount} exceeded 64`)
})
