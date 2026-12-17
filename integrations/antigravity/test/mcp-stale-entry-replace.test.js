import assert from 'node:assert/strict'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'

const policyFake = new URL('./fake-acp-policy.mjs', import.meta.url)

async function fixture(t) {
  const home = mkdtempSync(join(tmpdir(), 'agy-mcp-stale-entry-'))
  const binary = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  writeFileSync(record, '')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${policyFake.pathname}' --record '${record}' "$@"\n`, { mode: 0o700 })
  const node = await startFakeNode(t, { features: ['assistant_pids'] })
  const runtime = createAgyRuntime({ home, agyBin: binary, personadBin: binary, socketPath: node.path, log: () => {} })
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  await runtime.start()
  await node.ready
  const calls = () => readFileSync(record, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse)
  const start = async (params = {}) => (await node.peer.call('session.start', { cwd: home, ...params })).session.session_id
  return { home, node, runtime, calls, start }
}

test('a flagged idle worker is replaced before a newly started session reuses it', async (t) => {
  const { runtime, calls, start } = await fixture(t)
  const firstId = await start()
  const firstPid = await until('first worker initializes', () => calls().find((c) => c.method === 'initialize')?.worker)
  const firstAcp = runtime._debugAcp(firstId)
  assert.equal(firstAcp.proc.pid, firstPid)
  // The marker the failed preload recovery leaves on the exact worker.
  firstAcp.mcpStale = 'discovery_unconfirmed'

  const secondId = await start()
  const secondAcp = runtime._debugAcp(secondId)
  await until('replacement worker initializes', () => calls().filter((c) => c.method === 'initialize').length >= 2)
  assert.notEqual(secondAcp.proc.pid, firstPid, 'the new session lands on a fresh process')
  assert.equal(secondAcp === firstAcp, true, 'the same pooled worker entry is restarted, not duplicated')
  assert.equal(secondAcp.mcpStale, null, 'the replacement clears the stale marker')
  // The replacement process received the new session/resume chain.
  const resumes = calls().filter((c) => c.method === 'session/resume')
  assert.ok(resumes.some((c) => c.worker === secondAcp.proc.pid), 'the new worker resumed the session')
})

test('a flagged busy or protected worker is not replaced by a newly started session', async (t) => {
  const { runtime, calls, start } = await fixture(t)
  // An open prompt turn holds a lease on the shared worker.
  const busyId = await start({ prompt: 'hold' })
  const busyPid = await until('busy worker initializes', () => calls().find((c) => c.method === 'initialize')?.worker)
  const busyAcp = runtime._debugAcp(busyId)
  await delay(500)
  assert.ok(busyAcp.leases > 0, 'the held prompt keeps a lease')
  busyAcp.mcpStale = 'discovery_unconfirmed'

  const otherId = await start()
  await delay(700)
  assert.equal(busyAcp.proc.pid, busyPid, 'the busy worker stays alive despite the stale marker')
  assert.equal(runtime._debugAcp(otherId)?.proc?.pid ?? busyAcp.proc.pid, busyPid)
  assert.ok(calls().filter((c) => c.method === 'initialize').length <= 1, 'no replacement process started')
})
