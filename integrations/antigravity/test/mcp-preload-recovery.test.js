import assert from 'node:assert/strict'
import { appendFileSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, sep } from 'node:path'
import { describe, it } from 'node:test'
import { fileURLToPath } from 'node:url'
import { AgyAcpClient } from '../lib/acp.js'

const TIMEOUT = { timeout: 15_000 }
const PRELOAD_WARN =
  "W1205 02:10:30.355213 120 session_handlers.go:401] Failed to preload the session's MCP servers: context deadline exceeded\n"
// What agy 1.5.30 logs on a resume while it cannot reach Google, and once it reaches Google again.
const GOOGLE_UNREACHABLE =
  'E1214 05:38:24.137183 33 server.go:871] failed to get model config: failed to get load code assist response: Post "https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist": EOF\n'
const GOOGLE_REACHED =
  'I1214 05:44:13.160385 675 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist Trace: 0x1\n'
// agy 1.5.32 logs its plugin admin controls at start (disabled while it cannot reach Google) and on every change.
const PLUGINS_DISABLED =
  'I1217 07:40:15.427151 312 plugin_admin_controls.go:278] [Admin Control] Plugins disabled by admin controls: true\n'
const PLUGINS_ALLOWED =
  'I1217 07:41:10.120385 312 plugin_admin_controls.go:278] [Admin Control] Plugins disabled by admin controls: false\n'

function makeFakeAgyScript(dir) {
  const scriptPath = join(dir, 'fake-agy-preload.mjs')
  writeFileSync(
    scriptPath,
    `#!/usr/bin/env node
import { spawn } from 'node:child_process'
import { appendFileSync, readFileSync, writeFileSync } from 'node:fs'
import { createInterface } from 'node:readline'
import { dirname, join } from 'node:path'

const args = process.argv.slice(2)
const logIdx = args.indexOf('--log-file')
const logFile = logIdx >= 0 ? args[logIdx + 1] : ''
const cfgPath = process.env.FAKE_AGY_CFG
const callsPath = process.env.FAKE_AGY_CALLS

let resumeCount = 0
let newCount = 0

function cfg() {
  try { return JSON.parse(readFileSync(cfgPath, 'utf8')) } catch { return {} }
}
function record(entry) {
  if (callsPath) appendFileSync(callsPath, JSON.stringify({ ...entry, at: Date.now() }) + '\\n')
}
function send(msg) {
  process.stdout.write(JSON.stringify(msg) + '\\n')
}

const proxies = new Map()
async function preload(msg, sessionId, config) {
  const server = msg.params?.mcpServers?.find(({ name }) => name === 'persona')
  if (!config.preload || !server) return
  proxies.get(sessionId)?.stdin.end()
  const proxy = spawn(server.command, server.args, {
    env: { ...process.env, ...Object.fromEntries(server.env.map(({ name, value }) => [name, value])) },
    stdio: ['pipe', 'pipe', 'ignore'],
  })
  proxies.set(sessionId, proxy)
  const listed = new Promise((resolve) => {
    proxy.once('error', resolve)
    proxy.once('exit', resolve)
    proxy.stdin.on('error', resolve)
    createInterface({ input: proxy.stdout }).on('line', (line) => {
      const response = JSON.parse(line)
      if (response.id === 1) {
        proxy.stdin.write(JSON.stringify({ jsonrpc: '2.0', method: 'notifications/initialized' }) + '\\n')
        proxy.stdin.write(JSON.stringify({
          jsonrpc: '2.0', id: 2, method: 'tools/list', params: { fail: config.failList },
        }) + '\\n')
      }
      if (response.id === 2) resolve()
    })
  })
  proxy.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'initialize' }) + '\\n')
  await listed
}

createInterface({ input: process.stdin, crlfDelay: Infinity }).on('close', () => {
  for (const proxy of proxies.values()) proxy.stdin.end()
}).on('line', (line) => {
  const trimmed = line.trim()
  if (!trimmed) return
  const msg = JSON.parse(trimmed)
  record({ method: msg.method, params: msg.params })
  const c = cfg()
  if (msg.method === 'initialize') {
    send({ jsonrpc: '2.0', id: msg.id, result: { protocolVersion: 1, agentInfo: { version: '1.5.20' }, authMethods: [] } })
    return
  }
  if (msg.method === 'session/new') {
    newCount++
    const delayMs = Number(c.newDelayMs || 0)
    setTimeout(async () => {
      const sessionId = c.sessionId || ('sess-new-' + newCount)
      await preload(msg, sessionId, c)
      if (logFile && c.warnOnNew) appendFileSync(logFile, ${JSON.stringify(PRELOAD_WARN)})
      send({
        jsonrpc: '2.0',
        id: msg.id,
        result: { sessionId, models: { availableModels: [{ id: 'm-new' }] } },
      })
    }, delayMs)
    return
  }
  if (msg.method === 'session/resume') {
    resumeCount++
    const warnCount = Number(c.warnOnResumeCount || 0)
    const delayMs = Number((Array.isArray(c.resumeDelays) ? c.resumeDelays[resumeCount - 1] : c.resumeDelayMs) || 0)
    const n = resumeCount
    setTimeout(async () => {
      // While Google is unreachable agy starts no MCP server; it logs the failed settings fetch instead.
      if (n <= Number(c.unreachableResumes || 0)) {
        if (logFile) appendFileSync(logFile, ${JSON.stringify(GOOGLE_UNREACHABLE)})
        if (logFile && c.reachedAfterMs !== undefined && n === Number(c.unreachableResumes)) {
          setTimeout(() => appendFileSync(logFile, ${JSON.stringify(GOOGLE_REACHED)}), Number(c.reachedAfterMs))
        }
      } else if (c.lateReceiptMs !== undefined && n === 1) {
        // Simulate a loaded box where the resume RPC returns before mcp-proxy finishes tools/list and writes its pid.
        // The receipt is the empty file the companion created; write this live fake pid after the delay.
        const server = msg.params?.mcpServers?.find(({ name }) => name === 'persona')
        const receiptName = server?.args?.[server.args.indexOf('--receipt') + 1]
        const receiptPath = receiptName ? join(dirname(logFile), receiptName) : ''
        send({
          jsonrpc: '2.0',
          id: msg.id,
          result: { models: { availableModels: [{ id: 'm-resume-' + resumeCount }] } },
        })
        if (receiptPath) setTimeout(() => writeFileSync(receiptPath, process.pid + '\\n'), Number(c.lateReceiptMs))
        return
      } else await preload(msg, msg.params.sessionId, c)
      if (logFile && resumeCount <= warnCount) appendFileSync(logFile, ${JSON.stringify(PRELOAD_WARN)})
      send({
        jsonrpc: '2.0',
        id: msg.id,
        result: { models: { availableModels: [{ id: 'm-resume-' + resumeCount }] } },
      })
    }, delayMs)
    return
  }
  if (msg.id !== undefined) send({ jsonrpc: '2.0', id: msg.id, result: {} })
})
`,
    { mode: 0o755 },
  )
  return scriptPath
}

function makeHarness(t, cfg, clientOpts = {}, dir = mkdtempSync(join(tmpdir(), 'agy-preload-test-'))) {
  const scriptPath = makeFakeAgyScript(dir)
  const cfgPath = join(dir, 'cfg.json')
  const callsPath = join(dir, 'calls.jsonl')
  writeFileSync(cfgPath, JSON.stringify(cfg))
  writeFileSync(callsPath, '')
  const logs = []
  const client = new AgyAcpClient({
    bin: process.execPath,
    args: [scriptPath, 'acp'],
    env: { FAKE_AGY_CFG: cfgPath, FAKE_AGY_CALLS: callsPath },
    log: (m) => logs.push(m),
    // Keep the default recovery timing fast and deterministic for the broad suite; the timing-specific cases
    // override these with the production windows/backoff table.
    mcpReceiptWaitMs: 0,
    mcpDiscoveryBackoffMs: [0, 0, 0],
    ...clientOpts,
  })
  const calls = () =>
    readFileSync(callsPath, 'utf8')
      .split('\n')
      .filter(Boolean)
      .map((l) => JSON.parse(l))
  t.after(async () => {
    await client.stop()
    rmSync(dir, { recursive: true, force: true })
  })
  return { dir, client, logs, calls, setCfg: (next) => writeFileSync(cfgPath, JSON.stringify(next)) }
}

const MCP_SERVERS = [{ name: 'persona', command: 'node', args: ['mcp.mjs'], env: [] }]
// What agy receives: the companion adds the version agy reported (1.5.20 in this fake) for the proxy.
const SENT_SERVERS = [{ ...MCP_SERVERS[0], env: [{ name: 'PERSONA_AGY_VERSION', value: '1.5.20' }] }]
const PROXY = fileURLToPath(new URL('../mcp-proxy.mjs', import.meta.url))
const UPSTREAM = fileURLToPath(new URL('./fake-mcp-server.mjs', import.meta.url))
function proxiedMcp(dir, tools) {
  const catalog = join(dir, 'catalog.json')
  writeFileSync(catalog, JSON.stringify(tools))
  return [{ name: 'persona', command: process.execPath, args: [PROXY, process.execPath, UPSTREAM, catalog], env: [] }]
}
const preloadLogs = (logs) => logs.filter((line) => line.startsWith('{"event":"agy_mcp_preload"')).map(JSON.parse)

describe('required Persona MCP discovery', () => {
  for (const [name, config, reason] of [
    ['server never started', {}, 'discovery_unconfirmed'],
    ['discovery returned an empty catalog', { preload: true }, 'empty_catalog'],
    ['discovery returned an error', { preload: true, failList: true }, 'discovery_failed'],
  ]) {
    it(`rejects a successful ACP resume when ${name}`, TIMEOUT, async (t) => {
      const { dir, client, calls, logs } = makeHarness(t, config, { verifyPersonaMcp: true })
      const servers = proxiedMcp(dir, [])
      await assert.rejects(async () => {
        await client.ensureSessionLoaded('s-required', dir, servers)
        await client.prompt('s-required', [{ type: 'text', text: 'First input' }])
      }, { code: 'agy_mcp_unavailable' })
      assert.equal(calls().filter((call) => call.method === 'session/resume').length, 3)
      assert.equal(calls().some((call) => call.method === 'session/prompt'), false)
      assert.equal(preloadLogs(logs).at(-1)?.reason, reason)
    })
  }

  it('waits for agy to reach Google again before retrying, then recovers', TIMEOUT, async (t) => {
    const { dir, client, calls, logs } = makeHarness(
      t, { preload: true, unreachableResumes: 1, reachedAfterMs: 400 }, { verifyPersonaMcp: true },
    )
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    await client.ensureSessionLoaded('s-blip', dir, servers)
    await client.prompt('s-blip', [{ type: 'text', text: 'First input' }])
    const resumes = calls().filter((call) => call.method === 'session/resume')
    assert.equal(resumes.length, 2)
    assert.deepEqual(resumes[1].params.mcpServers, resumes[0].params.mcpServers)
    const waited = resumes[1].at - resumes[0].at
    assert.ok(waited >= 350 && waited < 4_000, `retried ${waited} ms after the unreachable resume`)
    assert.deepEqual(preloadLogs(logs).map(({ outcome, reason }) => [outcome, reason]), [
      ['retrying', 'google_unreachable'], ['recovered', undefined],
    ])
  })

  it('says Google is unreachable when agy cannot reach it within the budget', TIMEOUT, async (t) => {
    const { dir, client, calls, logs } = makeHarness(
      t, { preload: true, unreachableResumes: 10 }, { verifyPersonaMcp: true, mcpPreloadRecoveryBudgetMs: 900 },
    )
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    const started = Date.now()
    await assert.rejects(async () => {
      await client.ensureSessionLoaded('s-offline', dir, servers)
      await client.prompt('s-offline', [{ type: 'text', text: 'First input' }])
    }, (error) => {
      assert.equal(error.code, 'agy_mcp_unavailable')
      assert.equal(error.message, 'Antigravity can’t reach Google right now. Check the network connection, then try again.')
      assert.deepEqual(error.data, { delivered: 'none', retryable: true, reason: 'google_unreachable' })
      return true
    })
    const resumes = calls().filter((call) => call.method === 'session/resume')
    assert.equal(resumes.length, 3, 'the first resume and two retries')
    for (let i = 1; i < resumes.length; i++) {
      assert.ok(resumes[i].at - resumes[i - 1].at >= 200, 'retries wait instead of following at once')
    }
    assert.ok(Date.now() - started < 3_000)
    assert.equal(calls().some((call) => call.method === 'session/prompt'), false)
    assert.equal(preloadLogs(logs).at(-1)?.reason, 'google_unreachable')
  })

  it('protects a normal resume from late history inspection cleanup', TIMEOUT, async (t) => {
    const { dir, client } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true, mcpPreloadRetryLimit: 0 })
    const servers = proxiedMcp(dir, [{ name: 'task_get', inputSchema: { type: 'object' } }])
    await client.ensureSessionLoaded('s', dir, servers, [], { inspectOnly: true })
    const child = client.proc
    const call = client._rawCall.bind(client)
    client._rawCall = async (method, ...args) => {
      const result = await call(method, ...args)
      // History finishes after discovery but before the normal resume records ownership.
      if (method === 'session/resume') assert.equal(client.evictInspectOnlySession('s', child), true)
      return result
    }
    await client.ensureSessionLoaded('s', dir, servers)
    assert.equal(client.isSessionLoaded('s'), true)
    assert.equal(client.mcpPromptIssue('s'), undefined)
  })

  it('keeps the server entry stable across reloads and reconnects but requires fresh discovery', TIMEOUT, async (t) => {
    const { dir, client, calls, setCfg } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true, mcpPreloadRetryLimit: 0 })
    const servers = proxiedMcp(dir, [{ name: 'task_get', inputSchema: { type: 'object' } }])
    const load = (id) => client.ensureSessionLoaded(id, dir, servers)
    const entries = () => calls().filter(({ method }) => method === 'session/resume').map(({ params }) => params.mcpServers)
    await Promise.all([load('one'), load('two')])
    const initial = calls().find(({ params }) => params.sessionId === 'one').params.mcpServers
    assert.notDeepEqual(entries()[0], entries()[1])
    client.invalidateMcp('one')
    await Promise.all([load('one'), load('one')])
    assert.equal(entries().length, 3)
    assert.deepEqual(entries().at(-1), initial)
    assert.equal(client.mcpPromptIssue('two'), undefined)
    setCfg({})
    await assert.rejects(client.ensureSessionLoaded('one', dir, servers, [dir]), { code: 'agy_mcp_unavailable' })
    assert.deepEqual(entries().at(-1), initial)
    setCfg({ preload: true })
    await client.recycle('capacity')
    await load('one')
    assert.deepEqual(entries().at(-1), initial)
    assert.equal(client.mcpPromptIssue('one'), undefined)
  })

  it('confirms Persona MCP inside the write sandbox before prompting',{ ...TIMEOUT, skip: process.platform !== 'darwin' }, async (t) => {
    const dir = realpathSync(mkdtempSync(join(tmpdir(), 'agy-sandbox-mcp-')))
    const runtimeTmp = join(dir, 'runtime-tmp')
    mkdirSync(runtimeTmp)
    const policy = [
      '(version 1)', '(allow default)', '(deny file-write*)',
      '(allow file-write-data (literal "/dev/null"))',
      `(allow file-write* (subpath ${JSON.stringify(dir)}))`,
    ].join('\n')
    const { client, calls } = makeHarness(t, { preload: true }, {
      verifyPersonaMcp: true,
      sandbox: ['/usr/bin/env', `TMPDIR=${runtimeTmp}`, '/usr/bin/sandbox-exec', '-p', policy],
    }, dir)

    const { sessionId } = await client.newSession({ cwd: dir })
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    await client.ensureSessionLoaded(sessionId, dir, servers)
    const attached = calls().find(({ method }) => method === 'session/resume')
    const args = attached.params.mcpServers[0].args
    const receipt = join(client.nativeLogs.get(client.proc).directory, args[args.indexOf('--receipt') + 1])
    assert.ok(receipt.startsWith(runtimeTmp + sep))
    assert.match(readFileSync(receipt, 'utf8'), /^\d+\n$/)
    await client.prompt(sessionId, [{ type: 'text', text: 'First input' }])
    assert.deepEqual(calls().filter(({ method }) => method.startsWith('session/')).map(({ method }) => method), [
      'session/new', 'session/resume', 'session/prompt',
    ])
  })

  it('confirms a real proxy list on session/new and refuses to prompt on an unprepared replacement', TIMEOUT, async (t) => {
    const { dir, client, calls } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true })
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    const { sessionId } = await client.newSession({ cwd: dir, mcpServers: servers })
    await client.prompt(sessionId, [{ type: 'text', text: 'First input' }])
    await client.recycle('capacity')
    await assert.rejects(client.prompt(sessionId, [{ type: 'text', text: 'Second input' }]), { code: 'agy_mcp_unavailable' })
    await client.ensureSessionLoaded(sessionId, dir, servers)
    const [created, resumed] = calls().filter(({ method }) => ['session/new', 'session/resume'].includes(method))
    assert.deepEqual(resumed.params.mcpServers, created.params.mcpServers)
    await client.prompt(sessionId, [{ type: 'text', text: 'Retry input' }])
    assert.deepEqual(calls().filter((call) => call.method.startsWith('session/')).map((call) => call.method), [
      'session/new', 'session/prompt', 'session/resume', 'session/prompt',
    ])
  })
})

describe('a deleted agy start directory (#32251)', () => {
  it('recreates it so new and existing sessions verify Persona MCP again, and marks the process stale', TIMEOUT, async (t) => {
    const { dir, client, calls, logs } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true })
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    const first = await client.newSession({ cwd: dir, mcpServers: servers })
    const child = client.proc
    const { directory } = client.nativeLogs.get(child)

    rmSync(directory, { recursive: true, force: true })
    // A new session on the same process: before the fix every one failed with receipt_unavailable.
    const second = await client.newSession({ cwd: dir, mcpServers: servers })
    await client.prompt(second.sessionId, [{ type: 'text', text: 'Second session' }])
    // The first session's receipt went with the directory: it is resumed again before it prompts.
    await assert.rejects(client.prompt(first.sessionId, [{ type: 'text', text: 'Too early' }]), { code: 'agy_mcp_unavailable' })
    await client.ensureSessionLoaded(first.sessionId, dir, servers)
    await client.prompt(first.sessionId, [{ type: 'text', text: 'First session' }])

    assert.equal(client.proc, child, 'the running process stays until the runtime replaces it')
    assert.equal(client.launchDirLost(), true, 'recreating the directory does not bring the native log back')
    assert.deepEqual(calls().filter(({ method }) => method.startsWith('session/')).map(({ method }) => method), [
      'session/new', 'session/new', 'session/prompt', 'session/resume', 'session/prompt',
    ])
    assert.deepEqual(preloadLogs(logs).map(({ method, reason }) => [method, reason]), [['session/prompt', 'discovery_unconfirmed']])
    assert.deepEqual(logs.filter((line) => line.startsWith('{"event":"agy_launch_dir"')).map(JSON.parse), [
      { event: 'agy_launch_dir', outcome: 'missing' }, { event: 'agy_launch_dir', outcome: 'recreated' },
    ])
    assert.match(readFileSync(join(directory, '.persona-owner'), 'utf8'), new RegExp(`"childPid":${child.pid}`))
  })

  for (const taken of ['file', 'directory']) it(`does not use a path someone else took (${taken}), and a fresh process starts clean`, TIMEOUT, async (t) => {
    const { dir, client, logs } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true })
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    await client.ensureStarted()
    const { directory } = client.nativeLogs.get(client.proc)
    assert.equal(client.launchDirLost(), false)
    rmSync(directory, { recursive: true, force: true })
    if (taken === 'file') writeFileSync(directory, '')
    else mkdirSync(directory)
    try {
      await assert.rejects(client.newSession({ cwd: dir, mcpServers: servers }), { code: 'agy_mcp_unavailable' })
      assert.equal(preloadLogs(logs).at(-1)?.reason, 'receipt_unavailable')
      assert.equal(client.launchDirLost(), true)
      if (taken === 'directory') assert.deepEqual(readdirSync(directory), [], 'no receipt in a directory this client did not make')
      await client.recycle('its temporary start directory was deleted')
      const { sessionId } = await client.newSession({ cwd: dir, mcpServers: servers })
      await client.prompt(sessionId, [{ type: 'text', text: 'On a fresh process' }])
      assert.equal(client.launchDirLost(), false)
    } finally {
      rmSync(directory, { recursive: true, force: true })
    }
  })
})

describe('agy acp MCP preload timeout detection and recovery', () => {
  it('takes zero-overhead fast path when no preload timeout is logged and ignores earlier log entries', TIMEOUT, async (t) => {
    const { dir, client, logs, calls } = makeHarness(t, { warnOnResumeCount: 0 })
    await client.ensureStarted()
    // Seed a stale preload timeout warning in native.log BEFORE session/resume runs.
    const logFile = client.nativeLogs.get(client.proc).file
    appendFileSync(logFile, PRELOAD_WARN)

    await client.ensureSessionLoaded('s-fast', dir, MCP_SERVERS)
    const resumes = calls().filter((c) => c.method === 'session/resume')
    assert.equal(resumes.length, 1, 'stale native.log warning before offset must not trigger retry')
    assert.equal(client.loadedSessions.get('s-fast')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.deepEqual(preloadLogs(logs), [])

    // Subsequent call with identical mcpServers hits loadedSessions cache without another RPC.
    await client.ensureSessionLoaded('s-fast', dir, MCP_SERVERS)
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 1)
  })

  it('skips preload timeout inspection when mcpServers is empty', TIMEOUT, async (t) => {
    const { dir, client, calls } = makeHarness(t, { warnOnResumeCount: 5 })
    await client.ensureSessionLoaded('s-nomcp', dir, [])
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 1)
  })

  it('detects preload timeout during session/resume and recovers on bounded retry', TIMEOUT, async (t) => {
    const { dir, client, logs, calls } = makeHarness(t, { warnOnResumeCount: 1 })
    const res = await client.ensureSessionLoaded('s-recover', dir, MCP_SERVERS)
    const resumes = calls().filter((c) => c.method === 'session/resume')
    assert.equal(resumes.length, 2, 'should retry session/resume once after preload timeout')
    assert.deepEqual(resumes[1].params.mcpServers, SENT_SERVERS)
    assert.equal(res?.models?.availableModels?.[0]?.id, 'm-resume-2')
    assert.equal(client.loadedSessions.get('s-recover')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.deepEqual(preloadLogs(logs).map(({ method, outcome }) => [method, outcome]), [
      ['session/resume', 'retrying'], ['session/resume', 'recovered'],
    ])
  })

  it('detects preload timeout during session/new with mcpServers and recovers via session/resume while preserving sessionId', TIMEOUT, async (t) => {
    const { dir, client, logs, calls } = makeHarness(t, { warnOnNew: true, warnOnResumeCount: 0, sessionId: 'sess-fresh-1' })
    const res = await client.newSession({ cwd: dir, mcpServers: MCP_SERVERS })
    assert.equal(res.sessionId, 'sess-fresh-1')
    const resumes = calls().filter((c) => c.method === 'session/resume')
    assert.equal(resumes.length, 1, 'should recover session/new preload timeout with session/resume')
    assert.equal(resumes[0].params.sessionId, 'sess-fresh-1')
    assert.deepEqual(resumes[0].params.mcpServers, SENT_SERVERS)
    assert.equal(client.loadedSessions.get('sess-fresh-1')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.equal(client.availableModels?.[0]?.id, 'm-resume-1')
    assert.deepEqual(preloadLogs(logs).map(({ method, outcome }) => [method, outcome]), [
      ['session/new', 'retrying'], ['session/new', 'recovered'],
    ])
  })

  it('blocks the prompt after bounded resume retries and lets a later turn recover', TIMEOUT, async (t) => {
    const { dir, client, logs, calls, setCfg } = makeHarness(
      t,
      { warnOnResumeCount: 10 },
      { mcpPreloadRetryLimit: 2 },
    )
    await assert.rejects(async () => {
      await client.ensureSessionLoaded('s-exhaust', dir, MCP_SERVERS)
      await client.prompt('s-exhaust', [{ type: 'text', text: 'First input' }])
    }, { code: 'agy_mcp_unavailable' })
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 3, 'initial + 2 bounded retries')
    assert.equal(client.isSessionLoaded('s-exhaust'), false)
    assert.equal(calls().some((c) => c.method === 'session/prompt'), false)
    assert.equal(preloadLogs(logs).at(-1)?.reason, 'preload_timeout')

    // Once MCP recovers, the next ensureSessionLoaded is not skipped and succeeds cleanly.
    setCfg({ warnOnResumeCount: 0 })
    await client.ensureSessionLoaded('s-exhaust', dir, MCP_SERVERS)
    await client.prompt('s-exhaust', [{ type: 'text', text: 'Retry input' }])
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 4)
    assert.equal(client.loadedSessions.get('s-exhaust')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.equal(calls().filter((c) => c.method === 'session/prompt').length, 1)
  })

  it('blocks the first prompt when session/new cannot recover MCP preload', TIMEOUT, async (t) => {
    const { dir, client, calls } = makeHarness(t, {
      warnOnNew: true, warnOnResumeCount: 5, sessionId: 's-new-exhaust',
    })
    await assert.rejects(async () => {
      const { sessionId } = await client.newSession({ cwd: dir, mcpServers: MCP_SERVERS })
      await client.prompt(sessionId, [{ type: 'text', text: 'First input' }])
    }, { code: 'agy_mcp_unavailable' })
    assert.equal(client.isSessionLoaded('s-new-exhaust'), false)
    assert.deepEqual(calls().map((call) => call.method).slice(1), [
      'session/new', 'session/resume', 'session/resume',
    ])
  })

  it('respects abort signal during preload timeout recovery and rolls back newSession on abort', TIMEOUT, async (t) => {
    const { dir, client, calls } = makeHarness(t, {
      warnOnNew: true,
      warnOnResumeCount: 0,
      resumeDelayMs: 500,
      sessionId: 'sess-abort-1',
    })
    const ac = new AbortController()
    const lateRollbacks = []
    const p = client.newSession(
      { cwd: dir, mcpServers: MCP_SERVERS },
      { signal: ac.signal, onLateSession: (id) => lateRollbacks.push(id) },
    )
    // Wait until recovery session/resume is dispatched, then abort.
    const deadline = Date.now() + 5_000
    while (!calls().some((c) => c.method === 'session/resume')) {
      if (Date.now() > deadline) throw new Error('recovery session/resume did not start')
      await new Promise((r) => setTimeout(r, 15))
    }
    ac.abort(new Error('caller cancelled'))
    await assert.rejects(p, /caller cancelled/)
    assert.deepEqual(lateRollbacks, ['sess-abort-1'])
    assert.equal(client.loadedSessions.has('sess-abort-1'), false)
  })

  it('bounds recovery within mcpPreloadRecoveryBudgetMs without throwing an unhandled timeout', TIMEOUT, async (t) => {
    const { dir, client, logs, calls } = makeHarness(
      t,
      { warnOnResumeCount: 5, resumeDelays: [0, 800] },
      { mcpPreloadRetryLimit: 2, mcpPreloadRecoveryBudgetMs: 120 },
    )
    await assert.rejects(client.ensureSessionLoaded('s-budget', dir, MCP_SERVERS), { code: 'agy_mcp_unavailable' })
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 2)
    assert.notEqual(client.loadedSessions.get('s-budget')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.equal(preloadLogs(logs).at(-1)?.reason, 'retry_timeout')
  })

  it('resets appliedModel/appliedMode/appliedEffort/appliedOrch after session/resume in ensureSessionLoaded and newSession recovery', TIMEOUT, async (t) => {
    const { dir, client } = makeHarness(
      t,
      { warnOnNew: true, warnOnResumeCount: 0, sessionId: 'sess-reset-new' },
      { mcpPreloadRetryLimit: 1 },
    )
    await client.ensureStarted()

    // Case 1: ensureSessionLoaded succeeds (mcpLoaded === true) after a prior session entry had cached applied options.
    client.loadedSessions.set('s-reset-ok', {
      mcpKey: 'stale-mcp',
      extraDirsKey: '[]',
      appliedModel: 'm-old',
      appliedMode: 'default',
      appliedEffort: 'high',
      appliedOrch: '{"x":1}',
    })
    await client.ensureSessionLoaded('s-reset-ok', dir, MCP_SERVERS)
    const okEntry = client.loadedSessions.get('s-reset-ok')
    assert.equal(okEntry?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.equal(okEntry?.appliedModel, undefined)
    assert.equal(okEntry?.appliedMode, undefined)
    assert.equal(okEntry?.appliedEffort, undefined)
    assert.equal(okEntry?.appliedOrch, undefined)

    // Case 2: ensureSessionLoaded exhausts retries (mcpLoaded === false) with an existing loadedSessions entry.
    const { dir: dir2, client: client2 } = makeHarness(
      t,
      { warnOnResumeCount: 5 },
      { mcpPreloadRetryLimit: 1 },
    )
    await client2.ensureStarted()
    client2.loadedSessions.set('s-reset-fail', {
      mcpKey: 'stale-mcp',
      extraDirsKey: '[]',
      appliedModel: 'm-old',
      appliedMode: 'default',
      appliedEffort: 'high',
      appliedOrch: '{"x":1}',
    })
    await assert.rejects(client2.ensureSessionLoaded('s-reset-fail', dir2, MCP_SERVERS), { code: 'agy_mcp_unavailable' })
    assert.equal(client2.loadedSessions.has('s-reset-fail'), false)

    // Case 3: newSession preload recovery runs session/resume and resets applied* fields.
    await client.newSession({ cwd: dir, mcpServers: MCP_SERVERS })
    const newEntry = client.loadedSessions.get('sess-reset-new')
    assert.equal(newEntry?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.equal(newEntry?.appliedModel, undefined)
    assert.equal(newEntry?.appliedMode, undefined)
    assert.equal(newEntry?.appliedEffort, undefined)
    assert.equal(newEntry?.appliedOrch, undefined)
  })
})

describe('warm reconnect with an unreadable or missing proxy pid (#33248)', () => {
  it('marks the warm worker stale after bounded resumes and recovers on a replaced process', TIMEOUT, async (t) => {
    const { dir, client, setCfg } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true, mcpPreloadRetryLimit: 1 })
    const servers = proxiedMcp(dir, [{ name: 'task_get', inputSchema: { type: 'object' } }])
    await client.ensureSessionLoaded('s-warm-stale', dir, servers)
    const firstChild = client.proc
    const receipt = client.loadedSessions.get('s-warm-stale').mcpReceipt
    assert.ok(receipt, 'the successful first load owns a receipt')
    assert.match(readFileSync(receipt, 'utf8'), /^\d+\n$/, 'the first discovery wrote the proxy pid')

    // The reconnect cannot read a pid: the receipt was emptied and the warm agy keeps its live connection, so no
    // new proxy rewrites it. The fake stops driving discovery on resume, matching the reused-connection fixture.
    writeFileSync(receipt, '')
    setCfg({})
    await assert.rejects(client.ensureSessionLoaded('s-warm-stale', dir, servers), { code: 'agy_mcp_unavailable' })

    assert.equal(client.proc, firstChild, 'the current send still refuses and does not kill the worker inline')
    const staleReason = client.mcpDiscoveryStaleReason()
    assert.ok(staleReason, 'the warm worker is marked stale for the idle replacement path')
    assert.match(staleReason, /unconfirmed/)
    assert.equal(client.mcpStale, 'discovery_unconfirmed')

    // The runtime's idle-worker path recycles the marked process; a fresh worker rediscovers and confirms tools.
    await client.recycle('idle replacement for unconfirmed MCP')
    assert.notEqual(client.proc, firstChild)
    assert.equal(client.mcpDiscoveryStaleReason(), '', 'the marker is bound to the retired child')
    setCfg({ preload: true })
    await client.ensureSessionLoaded('s-warm-stale', dir, servers)
    assert.equal(client.mcpPromptIssue('s-warm-stale'), undefined)
    await client.prompt('s-warm-stale', [{ type: 'text', text: 'next send' }])
  })

  it('does not mark a cold worker when its first discovery never confirms', TIMEOUT, async (t) => {
    const { dir, client } = makeHarness(t, {}, { verifyPersonaMcp: true, mcpPreloadRetryLimit: 0 })
    await assert.rejects(client.ensureSessionLoaded('s-cold', dir, MCP_SERVERS), { code: 'agy_mcp_unavailable' })
    assert.ok(!client.mcpStaleFor)
    assert.equal(client.mcpDiscoveryStaleReason(), '')
  })

  it('marks a cold worker whose agy skipped plugins while offline once it allows them again', TIMEOUT, async (t) => {
    const { dir, client, logs, setCfg } = makeHarness(t, {}, { verifyPersonaMcp: true, mcpPreloadRetryLimit: 0 })
    const servers = proxiedMcp(dir, [{ name: 'task_get', inputSchema: { type: 'object' } }])
    const load = () => assert.rejects(client.ensureSessionLoaded('s-offline-start', dir, servers), { code: 'agy_mcp_unavailable' })
    await load()
    const firstChild = client.proc
    const nativeLog = client.nativeLogs.get(firstChild).file
    // agy 1.5.32 started while Google was unreachable: plugins off, so the session's MCP server is never started.
    appendFileSync(nativeLog, PLUGINS_DISABLED)
    await load()
    assert.equal(client.mcpDiscoveryStaleReason(), '', 'plugins still off: a new process could not start the tools either')
    // Google answers again and the controls allow plugins, but this process still starts no MCP server.
    appendFileSync(nativeLog, PLUGINS_ALLOWED)
    await load()
    assert.equal(client.proc, firstChild, 'the current send still refuses and does not kill the worker inline')
    assert.match(client.mcpDiscoveryStaleReason(), /unconfirmed/)
    assert.deepEqual(preloadLogs(logs).at(-2), {
      event: 'agy_mcp_preload', method: 'session/resume', outcome: 'worker_marked_stale', reason: 'discovery_unconfirmed', cause: 'plugins_skipped_offline',
    })

    await client.recycle('idle replacement for unconfirmed MCP')
    assert.notEqual(client.proc, firstChild)
    assert.equal(client.mcpDiscoveryStaleReason(), '')
    setCfg({ preload: true })
    await client.ensureSessionLoaded('s-offline-start', dir, servers)
    assert.equal(client.mcpPromptIssue('s-offline-start'), undefined)
  })

  it('does not mark a cold worker whose plugins are still disabled', TIMEOUT, async (t) => {
    const { dir, client } = makeHarness(t, {}, { verifyPersonaMcp: true, mcpPreloadRetryLimit: 0 })
    await assert.rejects(client.ensureSessionLoaded('s-admin-off', dir, MCP_SERVERS), { code: 'agy_mcp_unavailable' })
    // Allowed once, then disabled again (an admin switched plugins off): replacing the process would not help.
    appendFileSync(client.nativeLogs.get(client.proc).file, PLUGINS_DISABLED + PLUGINS_ALLOWED + PLUGINS_DISABLED)
    await assert.rejects(client.ensureSessionLoaded('s-admin-off', dir, MCP_SERVERS), { code: 'agy_mcp_unavailable' })
    assert.equal(client.mcpDiscoveryStaleReason(), '')
  })

  it('does not mark the worker when a normal warm reconnect rediscovers successfully', TIMEOUT, async (t) => {
    const { dir, client } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true, mcpPreloadRetryLimit: 0 })
    const servers = proxiedMcp(dir, [{ name: 'task_get', inputSchema: { type: 'object' } }])
    await client.ensureSessionLoaded('s-warm-ok', dir, servers)
    client.invalidateMcp('s-warm-ok')
    await client.ensureSessionLoaded('s-warm-ok', dir, servers)
    assert.equal(client.mcpDiscoveryStaleReason(), '')
    assert.equal(client.mcpPromptIssue('s-warm-ok'), undefined)
  })

  it('waits for the current receipt to be written and confirms the first resume without reconnecting', TIMEOUT, async (t) => {
    // The resume RPC answers at once while a loaded proxy still needs ~150 ms to finish tools/list. The old 50 ms
    // backoff reconnect ripped the starting proxy away; the receipt poll now catches the late pid and succeeds.
    const { dir, client, calls, logs } = makeHarness(
      t,
      { lateReceiptMs: 150 },
      { verifyPersonaMcp: true, mcpPreloadRetryLimit: 2, mcpReceiptWaitMs: 1_000, mcpReceiptPollMs: 25 },
    )
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    const started = Date.now()
    const res = await client.ensureSessionLoaded('s-late-receipt', dir, servers)
    const elapsed = Date.now() - started
    const resumes = calls().filter((call) => call.method === 'session/resume')
    assert.equal(resumes.length, 1, 'the delayed receipt is confirmed before any retry resume')
    assert.equal(res?.models?.availableModels?.[0]?.id, 'm-resume-1')
    assert.equal(client.mcpPromptIssue('s-late-receipt'), undefined)
    assert.equal(client.mcpStale, null)
    assert.ok(elapsed >= 120 && elapsed < 1_500, `waited for the receipt, got ${elapsed} ms`)
    assert.deepEqual(preloadLogs(logs).map(({ outcome, waitedReceipt }) => [outcome, waitedReceipt === true]), [
      ['recovered', true],
    ])
  })

  it('spaces discovery_unconfirmed retries with the configured 250/500/1000 ms backoff', TIMEOUT, async (t) => {
    const { dir, client, calls } = makeHarness(
      t,
      {},
      {
        verifyPersonaMcp: true, mcpPreloadRetryLimit: 3, mcpPreloadRecoveryBudgetMs: 60_000,
        mcpReceiptWaitMs: 0, mcpDiscoveryBackoffMs: [250, 500, 1000],
      },
    )
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    await assert.rejects(client.ensureSessionLoaded('s-backoff', dir, servers), { code: 'agy_mcp_unavailable' })
    const resumes = calls().filter((call) => call.method === 'session/resume')
    assert.equal(resumes.length, 4, 'the triggering resume plus three retries')
    const gaps = resumes.slice(1).map((call, index) => call.at - resumes[index].at)
    assert.ok(gaps[0] >= 240 && gaps[0] < 400, `first backoff ~250 ms, got ${gaps[0]}`)
    assert.ok(gaps[1] >= 490 && gaps[1] < 700, `second backoff ~500 ms, got ${gaps[1]}`)
    assert.ok(gaps[2] >= 990 && gaps[2] < 1_300, `third backoff ~1000 ms, got ${gaps[2]}`)
  })

  it('caps the discovery backoff at the remaining recovery budget and repeats the last table entry', () => {
    const client = new AgyAcpClient({ mcpDiscoveryBackoffMs: [250, 500, 1000] })
    const now = Date.now()
    assert.equal(client._discoveryBackoffMs(1, now + 60_000), 250)
    assert.equal(client._discoveryBackoffMs(2, now + 60_000), 500)
    assert.equal(client._discoveryBackoffMs(9, now + 60_000), 1000)
    assert.ok(client._discoveryBackoffMs(1, now + 120) <= 120)
    assert.equal(client._discoveryBackoffMs(1, now), 0)
  })

  it('does not spend the budget on a Google marker wait after the final retry (ma-review P2)', TIMEOUT, async () => {
    const client = new AgyAcpClient({ mcpPreloadRetryLimit: 1, mcpPreloadRecoveryBudgetMs: 5_000 })
    // No native log ever contains the reached marker, so every wait would run to its slice. Count waits and make
    // _awaitNativeLog record the requested window; the final iteration must not call it at all.
    let waits = 0
    const waitWindows = []
    client._awaitNativeLog = async (_child, _marker, ms) => { waits++; waitWindows.push(ms) }
    client._sessionSeqValid = () => true
    client.call = async () => ({ models: {} })
    client._mcpPreloadIssue = () => 'google_unreachable'
    const started = Date.now()
    await assert.rejects(
      client._recoverMcpPreload({
        sessionId: 's-google-final', params: { cwd: process.cwd() }, originMethod: 'session/resume',
        probe: { child: {}, receipt: undefined }, seq: 1, signal: undefined, timeoutMs: 100, reason: 'google_unreachable',
      }),
      { code: 'agy_mcp_unavailable' },
    )
    const elapsed = Date.now() - started
    assert.equal(waits, 1, 'only the wait before the one retry resume runs; the discarded final wait is skipped')
    assert.ok(elapsed < 1_500, `the refusal must not wait the full budget, took ${elapsed} ms`)
  })

  it('polls the current receipt within its window and stops once the window expires', TIMEOUT, async () => {
    const dir = mkdtempSync(join(tmpdir(), 'agy-receipt-wait-'))
    try {
      const receipt = join(dir, 'mcp-receipt')
      writeFileSync(receipt, '')
      const client = new AgyAcpClient({ mcpReceiptWaitMs: 200, mcpReceiptPollMs: 20 })
      const probe = { receipt }
      assert.equal(await client._awaitMcpReceiptConfirmation(probe, Date.now() + 60_000), false, 'empty receipt never confirms')

      const delayed = join(dir, 'mcp-receipt-late')
      writeFileSync(delayed, '')
      const lateProbe = { receipt: delayed }
      setTimeout(() => writeFileSync(delayed, `${process.pid}\n`), 120)
      const started = Date.now()
      assert.equal(await client._awaitMcpReceiptConfirmation(lateProbe, Date.now() + 60_000), true)
      assert.ok(Date.now() - started >= 100, 'waited for the delayed pid')

      const shortClient = new AgyAcpClient({ mcpReceiptWaitMs: 60, mcpReceiptPollMs: 15 })
      const shortProbe = { receipt: delayed }
      writeFileSync(delayed, '')
      const t0 = Date.now()
      assert.equal(await shortClient._awaitMcpReceiptConfirmation(shortProbe, Date.now() + 60_000), false)
      assert.ok(Date.now() - t0 < 400, 'the configured window bounds the wait')

      const immediate = new AgyAcpClient({ mcpReceiptWaitMs: 0 })
      assert.equal(await immediate._awaitMcpReceiptConfirmation({ receipt: delayed }, Date.now() + 60_000), false)
    } finally {
      rmSync(dir, { recursive: true, force: true })
    }
  })
})

describe('stale worker replacement before a newly arriving session (#12-17 incident)', () => {
  it('replaces a flagged idle worker inside newSession before the new session is dispatched', TIMEOUT, async (t) => {
    const { dir, client } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true })
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    const first = await client.newSession({ cwd: dir, mcpServers: servers })
    const firstPid = client.proc.pid
    assert.ok(first.sessionId)
    // Simulate the marker a failed preload recovery leaves on this exact worker.
    client.mcpStale = 'discovery_unconfirmed'
    let guardSawWorker = false
    client.replaceStaleWorker = async (worker) => {
      guardSawWorker = worker === client
      await worker.recycle('idle stale replacement before new session')
      return true
    }
    const second = await client.newSession({ cwd: dir, mcpServers: servers })
    assert.equal(guardSawWorker, true)
    assert.ok(second.sessionId)
    assert.notEqual(client.proc.pid, firstPid, 'the new session must run on a replacement process')
    assert.equal(client.mcpStale, null, 'a successful discovery on the replacement clears the marker')
  })

  it('does not replace when the runtime guard refuses (busy/protected worker), and reuses the process', TIMEOUT, async (t) => {
    const { dir, client } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true })
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    await client.newSession({ cwd: dir, mcpServers: servers })
    const firstPid = client.proc.pid
    client.mcpStale = 'discovery_unconfirmed'
    let calls = 0
    client.replaceStaleWorker = async () => { calls++; return false }
    await client.ensureSessionLoaded('s-busy-guard', dir, servers)
    assert.equal(calls, 1)
    assert.equal(client.proc.pid, firstPid, 'a guard refusal keeps the busy/protected worker untouched')
  })

  it('does not invoke the guard when the worker is not flagged or when only an inspect-only load runs', TIMEOUT, async (t) => {
    const { dir, client } = makeHarness(t, { preload: true }, { verifyPersonaMcp: true })
    const servers = proxiedMcp(dir, [{ name: 'agents_list', inputSchema: { type: 'object' } }])
    await client.ensureSessionLoaded('s-clean', dir, servers)
    let calls = 0
    client.replaceStaleWorker = async () => { calls++; return true }
    await client.ensureSessionLoaded('s-clean', dir, servers)
    assert.equal(calls, 0, 'a healthy cached load never asks for replacement')

    client.mcpStale = 'discovery_unconfirmed'
    // Force a cache miss while inspect-only: history inspection must not recycle the worker.
    await client.ensureSessionLoaded('s-inspect', dir, servers, [], { inspectOnly: true })
    assert.equal(calls, 0, 'inspect-only loads never trigger the stale replacement')
  })
})

describe('mcpPromptIssue', () => {
  it('is the single prompt-verification source and honors the verify flag and guest isolation', () => {
    const dir = mkdtempSync(join(tmpdir(), 'agy-mcp-issue-'))
    try {
      const receipt = join(dir, 'mcp-receipt')
      assert.equal(new AgyAcpClient({ verifyPersonaMcp: false }).mcpPromptIssue('s'), undefined)

      const client = new AgyAcpClient({ verifyPersonaMcp: true })
      assert.equal(client.mcpPromptIssue('missing'), 'session_changed')
      client.loadedSessions.set('s', { mcpReceipt: receipt })
      assert.equal(client.mcpPromptIssue('s'), 'discovery_unconfirmed')
      writeFileSync(receipt, 'proxy_exited')
      assert.equal(client.mcpPromptIssue('s'), 'proxy_exited')
      writeFileSync(receipt, String(process.pid))
      assert.equal(client.mcpPromptIssue('s'), undefined)

      const guest = new AgyAcpClient({ verifyPersonaMcp: true, guest: true })
      guest.loadedSessions.set('g', { mcpReceipt: receipt })
      writeFileSync(receipt, 'proxy_exited')
      assert.equal(guest.mcpPromptIssue('g'), undefined, 'guest MCP is not receipt-verified')
    } finally {
      rmSync(dir, { recursive: true, force: true })
    }
  })
})
