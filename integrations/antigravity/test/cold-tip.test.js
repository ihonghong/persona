import assert from 'node:assert/strict'
import fs, { appendFileSync, mkdirSync, mkdtempSync, rmSync, statSync, utimesSync, writeFileSync } from 'node:fs'
import fsPromises from 'node:fs/promises'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { page } from '../../runtime-sdk/index.js'
import { startFakeNode } from '../../runtime-sdk/testing/fake-node.js'
import { coldTipPage, createColdHistoryCache } from '../lib/cold-history.js'
import { readTranscript, stepsToItems } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

// The Hub probes the tail of every listed conversation every 30 s (session.items after its last stored seq). An idle
// companion must answer that for an unchanged transcript of any size without opening it again, and read it again
// only once it changes.

function makeSteps(from, count, pad) {
  const steps = []
  for (let idx = from; idx < from + count; idx++) {
    const turn = Math.floor(idx / 3)
    const at = `2026-12-01T10:${String(Math.floor(idx / 60) % 60).padStart(2, '0')}:${String(idx % 60).padStart(2, '0')}Z`
    if (idx % 3 === 0) {
      steps.push({ step_index: idx, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: `<USER_REQUEST>\nprompt ${turn}\n</USER_REQUEST>` })
    } else if (idx % 3 === 1) {
      steps.push({ step_index: idx, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, model: 'test-model', content: `answer ${turn} ${pad}`, tool_calls: [{ name: 'run_command', args: { CommandLine: `echo ${turn}` } }] })
    } else {
      steps.push({ step_index: idx, type: 'GENERIC', status: 'DONE', created_at: at, content: `Created At: ${at}\nCompleted At: ${at}\nOutput:\nout-${turn} ${pad}` })
    }
  }
  return steps
}

function settle(file, agoMs) {
  const past = new Date(Date.now() - agoMs)
  utimesSync(file, past, past)
}

function writeTranscript(agyDir, rawId, steps) {
  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  writeFileSync(file, steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  settle(file, 20_000)
  return { brainDir, file }
}

function writeSummary(agyDir, rawId, stepCount, modified = '2026-12-01T00:00:00Z') {
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare("INSERT OR REPLACE INTO conversation_summaries VALUES (?, 'CASCADE_RUN_STATUS_IDLE', 0, 0, ?, 'Tip Session', '[]', ?)").run(rawId, stepCount, modified)
  db.close()
}

// countTranscriptReads counts every open and read of a transcript under root, sync and async.
function countTranscriptReads(t, root) {
  const orig = { open: fsPromises.open, readFile: fsPromises.readFile, readFileSync: fs.readFileSync, openSync: fs.openSync, readSync: fs.readSync }
  const stats = { opens: 0, bytesRead: 0 }
  const fds = new Set()
  const match = (p) => typeof p === 'string' && p.startsWith(root) && /transcript(?:_full)?\.jsonl$/.test(p)
  fsPromises.open = async function (path, ...rest) {
    const fh = await orig.open.call(this, path, ...rest)
    if (match(path)) {
      stats.opens++
      const read = fh.read.bind(fh)
      fh.read = async (...args) => {
        const res = await read(...args)
        stats.bytesRead += res?.bytesRead || 0
        return res
      }
    }
    return fh
  }
  fsPromises.readFile = async function (path, ...rest) {
    const data = await orig.readFile.call(this, path, ...rest)
    if (match(path)) {
      stats.opens++
      stats.bytesRead += Buffer.byteLength(data)
    }
    return data
  }
  fs.readFileSync = function (path, ...rest) {
    const data = orig.readFileSync.call(this, path, ...rest)
    if (match(path)) {
      stats.opens++
      stats.bytesRead += Buffer.byteLength(data)
    }
    return data
  }
  fs.openSync = function (path, ...rest) {
    const fd = orig.openSync.call(this, path, ...rest)
    if (match(path)) {
      stats.opens++
      fds.add(fd)
    }
    return fd
  }
  fs.readSync = function (fd, ...rest) {
    const n = orig.readSync.call(this, fd, ...rest)
    if (fds.has(fd)) stats.bytesRead += n
    return n
  }
  syncBuiltinESMExports()
  t.after(() => {
    Object.assign(fsPromises, { open: orig.open, readFile: orig.readFile })
    Object.assign(fs, { readFileSync: orig.readFileSync, openSync: orig.openSync, readSync: orig.readSync })
    syncBuiltinESMExports()
  })
  return { stats, reset() { stats.opens = 0; stats.bytesRead = 0; fds.clear() } }
}

async function startRuntime(t, prefix) {
  const home = mkdtempSync(join(tmpdir(), prefix))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  const node = await startFakeNode(t)
  const now = Date.now
  return {
    home,
    agyDir,
    node,
    start() {
      // utimes changes ctime even when mtime is old. Both the original file
      // and the appended one must be past the parser's racy-stat window.
      t.mock.method(Date, 'now', () => now() + 5_000)
      const runtime = createAgyRuntime({ agyBin: join(home, 'missing-agy'), agyDir, home, socketPath: node.path, refreshMs: 0, maxSessions: 0, log: () => {} })
      t.after(() => runtime.stop())
      runtime.start()
      return node.ready
    },
  }
}

const probe = (sid, after) => ({ session_id: sid, after_seq: after, limit: 500, lazy_images: true })

test('the tail probe of an unchanged small transcript reads nothing from disk', async (t) => {
  const env = await startRuntime(t, 'agy-cold-tip-')
  const rawId = '55555555-5555-4555-8555-000000000001'
  const sid = `agy-${rawId}`
  const steps = makeSteps(0, 30, 'x'.repeat(64))
  const { brainDir, file } = writeTranscript(env.agyDir, rawId, steps)
  writeSummary(env.agyDir, rawId, steps.length)
  assert.ok(statSync(file).size < 1024 * 1024, 'well under the 8 MiB floor of the tail cache')
  await env.start()

  const meter = countTranscriptReads(t, env.agyDir)
  const first = await env.node.peer.call('session.items', probe(sid, 0))
  assert.ok(meter.stats.opens > 0, 'the first read loads the transcript')
  const mapped = stepsToItems(readTranscript(brainDir, true).steps, { brainDir, full: false, includeMedia: true, skipCache: true, turnEnded: true })
  const meta = { history: first.history, toSeq: mapped.toSeq }
  assert.equal(first.to_seq, mapped.toSeq)

  meter.reset()
  for (let i = 0; i < 5; i++) {
    const tip = await env.node.peer.call('session.items', probe(sid, first.to_seq))
    assert.deepEqual(tip, page(mapped.items, probe(sid, first.to_seq), meta))
    assert.deepEqual(tip.items, [])
  }
  const ahead = await env.node.peer.call('session.items', probe(sid, first.to_seq + 7))
  assert.deepEqual(ahead, page(mapped.items, probe(sid, first.to_seq + 7), meta))
  const generation = await env.node.peer.call('session.items', { session_id: sid, before_seq: 1, limit: 1, lazy_images: true })
  assert.deepEqual(generation, page(mapped.items, { before_seq: 1, limit: 1 }, meta))
  assert.equal(meter.stats.opens, 0, 'probes past the tip of an unchanged transcript must not open it')
  assert.equal(meter.stats.bytesRead, 0)

  // A read that needs items still goes to the transcript and answers as before.
  const behind = await env.node.peer.call('session.items', probe(sid, first.to_seq - 4))
  assert.deepEqual(behind, page(mapped.items, probe(sid, first.to_seq - 4), meta))
  assert.ok(behind.items.length > 0)
})

test('a changed transcript is read again once, and its new tip is then answered without reads', async (t) => {
  const env = await startRuntime(t, 'agy-cold-tip-grow-')
  const rawId = '55555555-5555-4555-8555-000000000002'
  const sid = `agy-${rawId}`
  const pad = 'y'.repeat(2048)
  const steps = makeSteps(0, 90, pad)
  const { brainDir, file } = writeTranscript(env.agyDir, rawId, steps)
  writeSummary(env.agyDir, rawId, steps.length)
  await env.start()

  const first = await env.node.peer.call('session.items', probe(sid, 0))
  const meter = countTranscriptReads(t, env.agyDir)
  await env.node.peer.call('session.items', probe(sid, first.to_seq))
  assert.equal(meter.stats.opens, 0)

  // agy appends a turn: the file and its summary row change.
  const more = makeSteps(steps.length, 3, pad)
  appendFileSync(file, more.map((s) => JSON.stringify(s)).join('\n') + '\n')
  settle(file, 5_000)
  writeSummary(env.agyDir, rawId, steps.length + more.length, '2026-12-01T00:05:00Z')
  const size = statSync(file).size

  meter.reset()
  const grown = await env.node.peer.call('session.items', probe(sid, first.to_seq))
  const mapped = stepsToItems(readTranscript(brainDir, true).steps, { brainDir, full: false, includeMedia: true, skipCache: true, turnEnded: true })
  assert.equal(grown.history, first.history, 'an append keeps the history token')
  assert.deepEqual(grown, page(mapped.items, probe(sid, first.to_seq), { history: first.history, toSeq: mapped.toSeq }))
  assert.ok(grown.items.length > 0, 'the new turn is returned')
  assert.ok(meter.stats.opens > 0, 'a changed transcript is read again')
  // An unwatched transcript is not kept in the transcript cache, so the change costs one read of the file, not more.
  assert.ok(meter.stats.bytesRead <= size * 1.25, `one read of the changed file (${meter.stats.bytesRead} of ${size} bytes)`)

  meter.reset()
  const tip = await env.node.peer.call('session.items', probe(sid, grown.to_seq))
  assert.deepEqual(tip.items, [])
  assert.equal(tip.to_seq, grown.to_seq)
  assert.equal(meter.stats.opens, 0, 'the new tip is answered without reads')
})

test('coldTipPage answers only reads that end past the tip', () => {
  const cache = createColdHistoryCache()
  const items = [1, 2, 2, 3].map((seq, i) => ({ id: `${seq}#${i}`, seq, role: 'assistant', kind: 'text', text: `t${i}` }))
  const meta = { key: 'k1', history: 'h1', toSeq: 3 }
  cache.saveTip('a', meta, { items, history: 'h1', toSeq: 3 })
  const tip = cache.tip('a')
  assert.equal(tip.key, 'k1')
  assert.equal(tip.lastSeq, 3)
  assert.equal(cache.tips, 1)
  for (const params of [{ after_seq: 3 }, { after_seq: 9, limit: 500 }, { before_seq: 1, limit: 1 }]) {
    assert.deepEqual(coldTipPage(tip, params), page(items, params, { history: 'h1', toSeq: 3 }))
  }
  for (const params of [{ after_seq: 2 }, { after_seq: 0 }, { turns: 1 }, { limit: 20 }, { before_seq: 3 }, { from_seq: 1, through_seq: 3 }]) {
    assert.equal(coldTipPage(tip, params), undefined, JSON.stringify(params))
  }
  assert.equal(coldTipPage(undefined, { after_seq: 3 }), undefined)

  // An item past the reported toSeq keeps the probe on the full read.
  cache.saveTip('b', { key: 'k2', history: 'h2', toSeq: 2 }, { items, history: 'h2', toSeq: 2 })
  assert.equal(coldTipPage(cache.tip('b'), { after_seq: 2 }), undefined)

  // An oversized tip is not kept; clear() drops tips with the tails.
  cache.saveTip('c', { key: 'k'.repeat(64 * 1024), history: 'h3', toSeq: 3 }, { items, history: 'h3', toSeq: 3 })
  assert.equal(cache.tip('c'), undefined)
  cache.clear()
  assert.equal(cache.tips, 0)
  assert.equal(cache.tip('a'), undefined)
})
