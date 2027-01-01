import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { cp, mkdir, mkdtemp, rm, symlink, writeFile } from 'node:fs/promises'
import { createServer, get, type IncomingHttpHeaders } from 'node:http'
import type { AddressInfo } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import test from 'node:test'

const file = (path: string) => fileURLToPath(new URL(path, import.meta.url))
const listen = async (server: ReturnType<typeof createServer>) => {
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  return (server.address() as AddressInfo).port
}

// The API's own test, TestDashboardKeepsTheAddressThatTheProxyAdded, checks the
// decision for the same headers.
test('the released entrypoint passes on the end of a long forwarded header', async (t) => {
  let seen: IncomingHttpHeaders = {}
  const api = createServer((request, response) => {
    seen = request.headers
    response.writeHead(204).end()
  })
  const apiPort = await listen(api)
  const probe = createServer()
  const port = await listen(probe)
  probe.close()
  const dir = await mkdtemp(join(tmpdir(), 'hakopod-dashboard-'))
  await mkdir(join(dir, 'dist/server'), { recursive: true })
  await mkdir(join(dir, 'dist/client'))
  await cp(file('../../../installer/serve.mjs'), join(dir, 'serve.mjs'))
  await symlink(file('../../node_modules'), join(dir, 'node_modules'))
  await writeFile(join(dir, 'package.json'), '{"type":"module"}')
  await writeFile(
    join(dir, 'dist/server/server.js'),
    `export default { secure: (response) => response, fetch: () => new Response('ok') }`,
  )
  const dashboard = spawn(process.execPath, [join(dir, 'serve.mjs')], {
    env: {
      ...process.env,
      HAKOPOD_API_URL: `http://127.0.0.1:${apiPort}`,
      HAKOPOD_SESSION_SECRET: 's'.repeat(32),
      HOST: '127.0.0.1',
      PORT: String(port),
    },
    stdio: 'ignore',
  })
  t.after(async () => {
    dashboard.kill('SIGKILL')
    api.close()
    await rm(dir, { recursive: true, force: true })
  })
  const ask = (headers: Record<string, string | string[]>) =>
    new Promise<IncomingHttpHeaders>((resolve, reject) => {
      seen = {}
      get({ host: '127.0.0.1', port, headers, agent: false }, (response) => {
        response.resume()
        response.on('end', () => resolve(seen))
      }).on('error', reject)
    })
  for (let i = 0; ; i++) {
    try {
      await ask({})
      break
    } catch (error) {
      if (i === 100) throw error
      await new Promise((resolve) => setTimeout(resolve, 100))
    }
  }

  const name = 'x-hakopod-peer-x-forwarded-for'
  const forged = '203.0.113.5, '.repeat(400)
  assert.equal(
    (await ask({ 'X-Forwarded-For': '192.0.2.1, 192.0.2.2' }))[name],
    '192.0.2.1, 192.0.2.2',
  )
  const long = String((await ask({ 'X-Forwarded-For': `${forged}192.0.2.3` }))[name])
  assert.ok(long.length <= 2048 && long.endsWith(', 192.0.2.3'))
  assert.ok(long.split(', ').every((hop) => hop === '203.0.113.5' || hop === '192.0.2.3'))
  const lines = await ask({ 'X-Forwarded-For': [forged.slice(0, -2), '192.0.2.4'] })
  assert.ok(String(lines[name]).endsWith(', 192.0.2.4'))
  const single = `x${' '.repeat(3000)}203.0.113.5`
  assert.equal((await ask({ 'X-Forwarded-For': single }))[name], 'invalid')
  assert.equal(
    (await ask({ 'X-Real-IP': `203.0.113.5,${single}` }))['x-hakopod-peer-x-real-ip'],
    'invalid',
  )
  // A new value, because the entrypoint remembers a decision for a few seconds.
  const chosen = await ask({ 'X-Hakopod-Peer-IP': '203.0.113.5', 'X-Real-IP': '192.0.2.5' })
  assert.equal(chosen['x-hakopod-peer-ip'], '127.0.0.1')
})
