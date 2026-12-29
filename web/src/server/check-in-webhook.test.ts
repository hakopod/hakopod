import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { allowed, proxy } from './api-proxy.ts'
import { loadPublicStatus } from './public-status.ts'
import { sealSession, sessionCookie } from './session.ts'

const origin = 'http://127.0.0.1:4173'
const secret = 'fixture_check-in_token_not_a_credential'

function signedIn(path: string, init: RequestInit = {}) {
  const headers = new Headers({
    Origin: origin,
    Authorization: 'Bearer browser-value',
    'X-Forwarded-For': '203.0.113.9',
    'Content-Type': 'text/plain',
  })
  headers.set('Cookie', sessionCookie(new Request(origin), sealSession('fixture')).split(';')[0])
  return new Request(`${origin}/api/${path}`, { headers, ...init })
}
const call = (request: Request) =>
  proxy({ request, params: { _splat: new URL(request.url).pathname.slice('/api/'.length) } })

test('signed-in users reach exactly the documented site check and status page paths', async (t) => {
  const open = (path: string) => allowed.some((pattern) => pattern.test(path))
  for (const path of [
    'site-checks',
    'site-checks/test',
    'site-checks/check_A-1',
    'site-checks/check_A-1/check-in-url',
    'status-pages',
    'status-pages/page_A-1',
  ])
    assert.ok(open(path), path)
  for (const path of [
    'site-checks/',
    'site-checks/a/b',
    'site-checks/a/check-in-url/b',
    'site-checks/a.b',
    'site-checks/a%2Fb',
    'status-pages/a/checks',
    'public/status-pages/shop',
    'webhooks/check-ins/token',
  ])
    assert.ok(!open(path), path)

  const mocked = t.mock.method(globalThis, 'fetch', async () => Response.json({}))
  const signedOut = await call(new Request(`${origin}/api/site-checks?project=a&environment=b`))
  assert.equal(signedOut.status, 401)
  const foreign = signedIn('site-checks/test', { method: 'POST', body: '{}' })
  foreign.headers.set('Origin', 'https://untrusted.example')
  assert.equal((await call(foreign)).status, 403)
  assert.equal(mocked.mock.callCount(), 0)
})

test('a check-in is forwarded without its body, cookies or credentials', async (t) => {
  for (const suffix of ['', '/fail']) {
    const mocked = t.mock.method(
      globalThis,
      'fetch',
      async (url: unknown, init: RequestInit = {}) => {
        assert.equal(new URL(String(url)).pathname, `/api/v1/webhooks/check-ins/${secret}${suffix}`)
        assert.equal(new URL(String(url)).search, '')
        assert.equal(init.method, 'POST')
        assert.equal(init.body, undefined)
        assert.equal(init.redirect, 'error')
        assert.deepEqual([...new Headers(init.headers).keys()], ['accept'])
        return new Response(null, { status: 204 })
      },
    )
    const response = await call(
      signedIn(`v1/webhooks/check-ins/${secret}${suffix}?extra=1`, {
        method: 'POST',
        body: 'job output that must stay here',
      }),
    )
    assert.equal(response.status, 204)
    assert.equal(response.headers.get('Cache-Control'), 'no-store')
    assert.equal(mocked.mock.callCount(), 1)
    mocked.mock.restore()
  }
})

test('check-ins need the exact path and POST, and failures never repeat the secret', async (t) => {
  const mocked = t.mock.method(globalThis, 'fetch', async () => {
    throw new Error(`connect failed for ${secret}`)
  })
  for (const path of [`${secret}/other`, `${secret}/fail/x`, `${secret}.`, '', `a%2Fb`])
    assert.equal(
      (await call(signedIn(`v1/webhooks/check-ins/${path}`, { method: 'POST' }))).status,
      404,
    )
  const wrongMethod = await call(signedIn(`v1/webhooks/check-ins/${secret}`))
  assert.equal(wrongMethod.status, 405)
  assert.equal(wrongMethod.headers.get('Allow'), 'POST')
  assert.equal(mocked.mock.callCount(), 0)

  const logged: unknown[] = []
  for (const name of ['log', 'info', 'warn', 'error'] as const)
    t.mock.method(console, name, (...values: unknown[]) => void logged.push(...values))
  const failed = await call(signedIn(`v1/webhooks/check-ins/${secret}`, { method: 'POST' }))
  assert.equal(failed.status, 503)
  assert.ok(!(await failed.text()).includes(secret))
  assert.deepEqual(logged, [])
})

test('the access gate exempts check-ins like signed webhooks, but not public status pages', () => {
  const source = readFileSync(new URL('../../../installer/serve.mjs', import.meta.url), 'utf8')
  const pattern = new RegExp(source.match(/^const webhook = \/(.+)\/$/m)![1])
  for (const path of [secret, `${secret}/fail`])
    assert.ok(pattern.test(`/api/v1/webhooks/check-ins/${path}`), path)
  for (const path of [
    `/api/v1/webhooks/check-ins/${secret}/other`,
    '/api/v1/webhooks/check-ins/',
    '/api/v1/public/status-pages/shop',
    '/api/public/status-pages/shop',
    '/status/shop',
  ])
    assert.ok(!pattern.test(path), path)
})

test('a public status page is read without passing anything about the visitor on', async (t) => {
  const page = { title: 'Shop', message: '', status: 'up', generated_at: '', checks: [] }
  const mocked = t.mock.method(
    globalThis,
    'fetch',
    async (url: unknown, init: RequestInit = {}) => {
      assert.equal(new URL(String(url)).pathname, '/api/v1/public/status-pages/shop-1')
      assert.equal(new URL(String(url)).search, '')
      assert.deepEqual([...new Headers(init.headers).keys()], ['accept'])
      return Response.json(page)
    },
  )
  for (const prefix of ['', 'v1/']) {
    const response = await call(signedIn(`${prefix}public/status-pages/shop-1?project=x`))
    assert.equal(response.status, 200)
    assert.deepEqual(await response.json(), page)
    assert.equal(response.headers.get('Set-Cookie'), null)
  }
  assert.deepEqual(await loadPublicStatus('shop-1'), { state: 'ready', page })
  assert.equal(mocked.mock.callCount(), 3)
  const wrongMethod = await call(signedIn('public/status-pages/shop-1', { method: 'POST' }))
  assert.equal(wrongMethod.status, 405)
  for (const slug of ['Shop', 'a', '-shop', 'shop/checks', '..%2Fme'])
    assert.equal((await call(signedIn(`public/status-pages/${slug}`))).status, 404, slug)
  assert.equal(mocked.mock.callCount(), 3)
})

test('a missing page and an unreachable API are told apart', async (t) => {
  const answers = [
    () => Response.json({ error: {} }, { status: 404 }),
    () => Response.json({ error: {} }, { status: 503 }),
    () => Response.json({ unexpected: true }),
    () => {
      throw new Error('offline')
    },
  ]
  t.mock.method(globalThis, 'fetch', async () => answers.shift()!())
  assert.deepEqual(await loadPublicStatus('shop'), { state: 'missing' })
  for (let i = 0; i < 3; i++)
    assert.deepEqual(await loadPublicStatus('shop'), { state: 'unavailable' })
  assert.deepEqual(await loadPublicStatus('Not a slug'), { state: 'missing' })
})
