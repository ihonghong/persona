import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { AgyAcpClient } from '../lib/acp.js'
import { until } from '../../runtime-sdk/testing/fake-node.js'

const posix = process.platform !== 'win32'

function script(t, body) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-usage-cli-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const bin = join(dir, 'agy')
  writeFileSync(bin, `#!/bin/sh\n${body}\n`)
  chmodSync(bin, 0o700)
  return { dir, bin }
}

const alive = (pid) => { try { process.kill(pid, 0); return true } catch { return false } }

test('usageCli runs `usage --json` with the worker environment from a private directory', { skip: !posix }, async (t) => {
  const { dir, bin } = script(t, `
printf '%s|%s|%s|%s\\n' "$1" "$2" "$(pwd)" "$ANTIGRAVITY_CLI_CONFIG_DIR" > "$PERSONA_TEST_OUT"
echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}'
echo warning >&2`)
  const out = join(dir, 'out')
  const client = new AgyAcpClient({ bin, env: { PERSONA_TEST_OUT: out, ANTIGRAVITY_CLI_CONFIG_DIR: 'relative-config' } })
  const result = await client.usageCli()
  assert.equal(result.code, 0)
  assert.match(result.stdout, /"name":"usage"/)
  assert.equal(result.stderr, 'warning\n')
  const [first, second, cwd, configDir] = readFileSync(out, 'utf8').trim().split('|')
  assert.deepEqual([first, second], ['usage', '--json'])
  assert.match(cwd, /persona-usage-agy-/)
  assert.equal(existsSync(cwd), false, 'the private directory is removed')
  assert.equal(configDir, join(process.cwd(), 'relative-config'))
})

test('usageCli returns an old agy refusal for the caller to read', { skip: !posix }, async (t) => {
  const { bin } = script(t, `echo 'error: unexpected argument "usage" found' >&2; exit 2`)
  const result = await new AgyAcpClient({ bin }).usageCli()
  assert.equal(result.code, 2)
  assert.match(result.stderr, /unexpected argument "usage"/)
})

for (const mode of ['timeout', 'abort']) {
  test(`usageCli kills the whole process group on ${mode}`, { skip: !posix }, async (t) => {
    const { dir, bin } = script(t, `sleep 60 &\necho "$$ $!" > "$PERSONA_TEST_PIDS"\nwait`)
    const pids = join(dir, 'pids')
    const client = new AgyAcpClient({ bin, env: { PERSONA_TEST_PIDS: pids } })
    const abort = new AbortController()
    const started = Date.now()
    // Observe rejection immediately, even if a busy host delays the first PID read.
    // Give the shell time to start both processes within the same five-second bound.
    const read = client.usageCli(mode === 'timeout' ? { timeoutMs: 1500 } : { signal: abort.signal })
    try {
      await Promise.all([
        assert.rejects(read, mode === 'timeout' ? /timed out/ : { name: 'AbortError' }),
        until('fake agy started', () => existsSync(pids) && readFileSync(pids, 'utf8').includes(' ')).then(() => {
          if (mode === 'abort') abort.abort()
        }),
      ])
    } finally {
      abort.abort()
    }
    assert.ok(Date.now() - started < 5000)
    for (const pid of readFileSync(pids, 'utf8').trim().split(' ').map(Number)) {
      await until(`process ${pid} exits`, () => !alive(pid))
    }
  })
}

test('usageCli kills what the command leaves behind once it exits', { skip: !posix }, async (t) => {
  const { dir, bin } = script(t, `sleep 60 >/dev/null 2>&1 &\necho $! > "$PERSONA_TEST_PIDS"\necho '{}'`)
  const pids = join(dir, 'pids')
  const result = await new AgyAcpClient({ bin, env: { PERSONA_TEST_PIDS: pids } }).usageCli()
  assert.equal(result.code, 0)
  const pid = Number(readFileSync(pids, 'utf8').trim())
  await until(`leftover ${pid} exits`, () => !alive(pid))
})

test('usageCli rejects a missing binary', async () => {
  await assert.rejects(new AgyAcpClient({ bin: '/nonexistent/agy' }).usageCli(), { code: 'ENOENT' })
})
