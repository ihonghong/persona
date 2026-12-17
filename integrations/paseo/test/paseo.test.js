import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { PaseoClient } from '../lib/paseo.js'

function fakeWs() {
  const ws = new EventEmitter()
  ws.sent = []
  ws.closedWith = []
  ws.local = false
  ws.sendResult = true
  ws.send = (text) => {
    ws.sent.push(text)
    return ws.sendResult
  }
  ws.close = (code, reason) => {
    ws.local = true
    ws.closedWith.push({ code, reason })
    ws.emit('close', code, reason)
  }
  return ws
}

function fakeHome(t) {
  const home = mkdtempSync(join(tmpdir(), 'ppaseo-client-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  writeFileSync(join(home, 'paseo.pid'), JSON.stringify({ pid: process.pid, listen: '127.0.0.1:7001' }))
  return home
}

test('a stale dial settling after stop and restart is closed without disrupting the active connection', async (t) => {
  const home = fakeHome(t)
  const dials = []
  const client = new PaseoClient({
    home,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: () => new Promise((resolve) => dials.push(resolve)),
  })
  t.after(() => client.stop())

  let disconnects = 0
  client.on('disconnected', () => { disconnects++ })

  client.start()
  assert.equal(dials.length, 1)
  client.stop()
  client.start()
  assert.equal(dials.length, 2)

  const fresh = fakeWs()
  const stale = fakeWs()
  dials[1](fresh)
  await new Promise((r) => setImmediate(r))
  fresh.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'status', payload: { status: 'server_info', serverId: 's2' } },
  }))
  assert.equal(client.connected, true)

  const pending = client.request('ping_request', {}, { timeoutMs: 5000 })
  const reqId = JSON.parse(fresh.sent.at(-1)).message.requestId

  // Late dial from before stop/start settles now; it must be closed and ignored.
  dials[0](stale)
  await new Promise((r) => setImmediate(r))
  assert.equal(stale.closedWith.length, 1)
  assert.equal(client.connected, true)
  assert.equal(disconnects, 0)

  // The active connection's pending request still resolves normally.
  fresh.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'ping_response', payload: { requestId: reqId, ok: true } },
  }))
  assert.deepEqual(await pending, { requestId: reqId, ok: true })
})

test('request rejects immediately when ws.send returns false and guards duplicate requestIds', async (t) => {
  const home = fakeHome(t)
  const ws = fakeWs()
  const client = new PaseoClient({
    home,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: async () => ws,
  })
  t.after(() => client.stop())

  const ready = new Promise((resolve) => client.once('connected', resolve))
  client.start()
  await new Promise((r) => setImmediate(r))
  ws.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'status', payload: { status: 'server_info', serverId: 's1' } },
  }))
  await ready

  // Duplicate in-flight requestId must reject without stranding the original request.
  const first = client.request('perm_request', {}, { requestId: 'dup-1', timeoutMs: 5000 })
  await assert.rejects(
    client.request('perm_request', {}, { requestId: 'dup-1', timeoutMs: 5000 }),
    (err) => err.code === 'duplicate_request_id',
  )
  ws.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'perm_response', payload: { requestId: 'dup-1', ok: true } },
  }))
  assert.deepEqual(await first, { requestId: 'dup-1', ok: true })

  // Failed ws.send() must reject immediately instead of waiting for timeoutMs.
  ws.sendResult = false
  await assert.rejects(
    client.request('fail_send_request', {}, { timeoutMs: 50 }),
    (err) => err.code === 'disconnected',
  )
  assert.equal(client.pending.size, 0)
})
