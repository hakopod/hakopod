// Starts the built dashboard with both launchers against a stand-in API, and checks
// what unit tests cannot see: that the server entry sends the protection headers
// and counts request bodies until they are answered. Run it after pnpm build.
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { copyFile, mkdir, mkdtemp, rm, symlink } from 'node:fs/promises'
import { createServer } from 'node:http'
import { fileURLToPath } from 'node:url'

const web = fileURLToPath(new URL('..', import.meta.url))
const waiting = []
const api = createServer((request, response) => {
  request.resume()
  if (request.url === '/internal/access/check') return response.writeHead(204).end()
  if (!request.url.startsWith('/api/v1/webhooks/')) return response.writeHead(401).end()
  request.on('end', () => waiting.push(response))
})
api.listen(0, '127.0.0.1')
await once(api, 'listening')

async function freePort() {
  const server = createServer().listen(0, '127.0.0.1')
  await once(server, 'listening')
  const { port } = server.address()
  server.close()
  await once(server, 'close')
  return port
}

async function check(name, launcher) {
  const origin = `http://127.0.0.1:${await freePort()}`
  const env = {
    ...process.env,
    HOST: '127.0.0.1',
    PORT: new URL(origin).port,
    HAKOPOD_API_URL: `http://127.0.0.1:${api.address().port}`,
    HAKOPOD_WEB_URL: origin,
    HAKOPOD_SESSION_SECRET: 'x'.repeat(48),
  }
  const dashboard = spawn(process.execPath, [launcher], { env, stdio: 'inherit' })
  try {
    for (let attempt = 0; ; attempt++) {
      if (await fetch(origin + '/api/me').catch(() => null)) break
      assert.ok(attempt < 100 && dashboard.exitCode === null, `${name}: the dashboard starts`)
      await new Promise((resolve) => setTimeout(resolve, 100))
    }
    const smoke = spawn(process.execPath, ['scripts/smoke-proxy.mjs', '--public-only'], {
      cwd: web,
      env,
      stdio: 'inherit',
    })
    assert.equal((await once(smoke, 'exit'))[0], 0, `${name}: the smoke checks pass`)

    // Sixteen bodies of 512 KiB are the 8 MiB one address may hold. They have
    // arrived in full, so only the pending answers keep them in memory.
    const send = (timeout = 20000) =>
      fetch(origin + '/api/v1/webhooks/github', {
        method: 'POST',
        body: new Uint8Array(512 * 1024),
        signal: AbortSignal.timeout(timeout),
      }).then(async (response) => (await response.arrayBuffer(), response.status))
    waiting.length = 0
    const held = []
    // A failed check closes the dashboard under them. Report the check, not that.
    const hold = () => held.push(send().catch((error) => error.message))
    for (let count = 1; count <= 16; count++) {
      hold()
      for (let attempt = 0; waiting.length < count; attempt++) {
        assert.ok(attempt < 500, `${name}: body ${count} of 16 reaches the API`)
        await new Promise((resolve) => setTimeout(resolve, 10))
      }
    }
    const refused = await send(5000).catch(() => 'no answer')
    assert.equal(refused, 503, `${name}: unanswered bodies count against the limit`)
    const answerAll = () => waiting.splice(0).forEach((response) => response.writeHead(202).end())
    answerAll()
    assert.deepEqual(await Promise.all(held), Array(16).fill(202))
    const next = send()
    while (!waiting.length) await new Promise((resolve) => setTimeout(resolve, 10))
    answerAll()
    assert.equal(await next, 202, `${name}: answered bodies are no longer counted`)
    console.log(`PASS: ${name}`)
  } finally {
    dashboard.kill('SIGKILL')
  }
}

// The launchers add the headers to static files, and so to everything. An edition
// with another launcher relies on the entry itself.
process.env.HAKOPOD_API_URL = `http://127.0.0.1:${api.address().port}`
process.env.HAKOPOD_SESSION_SECRET = 'x'.repeat(48)
const { default: application } = await import('../dist/server/server.js')
for (const path of ['/', '/api/me']) {
  const answer = await application.fetch(new Request('http://127.0.0.1' + path))
  await answer.arrayBuffer()
  assert.equal(answer.headers.get('x-frame-options'), 'DENY', `the entry protects ${path}`)
  assert.equal(answer.headers.get('x-content-type-options'), 'nosniff')
  assert.match(answer.headers.get('content-security-policy'), /frame-ancestors 'none'/)
  if (answer.headers.get('content-type')?.startsWith('text/html')) assert.equal(answer.headers.get('cache-control'), 'no-store')
}
console.log('PASS: server entry without a launcher')

// The installer puts its launcher next to dist. Inside node_modules it finds srvx.
await mkdir(web + 'node_modules/.cache', { recursive: true })
const release = await mkdtemp(web + 'node_modules/.cache/hakopod-production-')
try {
  await symlink(web + 'dist', release + '/dist')
  await copyFile(web + '../installer/serve.mjs', release + '/serve.mjs')
  await check('scripts/serve.mjs', web + 'scripts/serve.mjs')
  await check('installer/serve.mjs', release + '/serve.mjs')
} finally {
  await rm(release, { recursive: true })
}
// The imported entry and the stand-in API would keep this process running.
process.exit(0)
