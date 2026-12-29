import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { allowed, proxy, proxyTimeoutMilliseconds } from './api-proxy.ts'
import { sealSession, sessionCookie } from './session.ts'

// These endpoints use dedicated authentication transports.
const alternate = new Set([
  '/mcp',
  // Isolated sessions use dedicated machine identity and owner authority.
  '/applications/{id}/services/{service}/sessions',
  '/applications/{id}/services/{service}/sessions/{session}',
  '/applications/{id}/services/{service}/sessions/{session}/heartbeat',
  '/applications/{id}/services/{service}/sessions/{session}/call',
  // Trusted invocation callers use the bearer API, not browser session cookies.
  '/applications/{id}/services/{service}/invocations',
  '/applications/{id}/services/{service}/invocations/{invocation}',
  '/applications/{id}/services/{service}/invocations/{invocation}/cancel',
  '/applications/{id}/services/{service}/invocations/{invocation}/logs',
  '/auth/setup',
  '/auth/login',
  '/auth/logout',
  '/auth/mfa/complete',
  '/auth/invites/accept',
  '/auth/register',
  '/auth/register/verify',
  '/auth/password/forgot',
  '/auth/password/reset',
  '/auth/oauth/{provider}/start',
  '/auth/oauth/{provider}/callback',
  '/webhooks/git/{connection}',
  '/webhooks/github-app/{app}',
  '/webhooks/github',
  '/webhooks/gitlab',
  // Published status pages are read without a session.
  '/public/status-pages/{slug}',
  // CLI device exchanges call the API directly, without browser session cookies.
  '/auth/device/start',
  '/auth/device/token',
])
test('every documented API path has dashboard coverage or an explicit alternate transport', () => {
  const spec = JSON.parse(
    readFileSync(new URL('../../../api/openapi.json', import.meta.url), 'utf8'),
  )
  for (const path of Object.keys(spec.paths)) {
    const concrete = path
      .slice(1)
      .replace('{provider}', 'github')
      .replace('{action}', 'retry')
      .replace(/\{[^}]+\}/g, 'a'.repeat(32))
    assert.ok(alternate.has(path) || allowed.some((pattern) => pattern.test(concrete)), path)
  }
  for (const path of alternate) assert.ok(spec.paths[path], `obsolete exception ${path}`)
})

test('capabilities, schema and idempotency lookups use the authenticated proxy', async (t) => {
  for (const path of [
    'cloud/capabilities',
    'openapi.json',
    'idempotency/deploy-12345678',
    'placement/nodes',
    'database-placement/nodes',
    `databases/${'a'.repeat(32)}/failures`,
    `databases/${'a'.repeat(32)}/public-endpoint-capabilities`,
    `applications/${'a'.repeat(32)}/services/web/bindings/DATABASE_URL`,
    `installation/cleanup/operations/${'a'.repeat(32)}`,
    'managed-platforms',
    `managed-platforms/${'a'.repeat(32)}/trust`,
    `managed-platforms/${'a'.repeat(32)}/operations`,
    `managed-platform-operations/${'a'.repeat(32)}`,
    `managed-platforms/${'a'.repeat(32)}/recovery-operations`,
    `managed-platform-recovery-operations/${'a'.repeat(32)}`,
  ]) {
    const input = new Request(`http://127.0.0.1/api/${path}`)
    input.headers.set('Cookie', sessionCookie(input, sealSession('fixture-token')).split(';')[0])
    const mocked = t.mock.method(globalThis, 'fetch', async (url: unknown, init?: RequestInit) => {
      assert.equal(new URL(String(url)).pathname, `/api/v1/${path}`)
      assert.equal(new Headers(init?.headers).get('Authorization'), 'Bearer fixture-token')
      return Response.json({ accepted: true })
    })
    const response = await proxy({ request: input, params: { _splat: path } })
    assert.equal(response.status, 200)
    assert.deepEqual(await response.json(), { accepted: true })
    assert.equal(mocked.mock.callCount(), 1)
    mocked.mock.restore()
  }
})

test('recovery workflow writes preserve authentication, origin and retry authority', async (t) => {
  for (const path of [
    'managed-platform-recovery/reviews',
    'managed-platform-recovery/operations',
    `managed-platform-recovery-operations/${'a'.repeat(32)}/cancel`,
    `databases/${'a'.repeat(32)}/private-access`,
    `databases/${'a'.repeat(32)}/application-provisioning-plan`,
    `databases/${'a'.repeat(32)}/application-provision`,
    `databases/${'a'.repeat(32)}/migration-lock-recovery-plan`,
    `databases/${'a'.repeat(32)}/migration-lock-recover`,
    'installation/cleanup/review',
    'installation/cleanup/execute',
    `deployments/${'a'.repeat(32)}/resume`,
  ]) {
    const body = '{\n "project": "fixture", "environment": "development"\n}'
    const input = new Request(`http://127.0.0.1/api/${path}`, {
      method: 'POST',
      headers: { Origin: 'http://127.0.0.1', 'Idempotency-Key': 'recovery-retry-123' },
      body,
    })
    const unauthenticated = await proxy({ request: input.clone(), params: { _splat: path } })
    assert.equal(unauthenticated.status, 401)
    input.headers.set('Cookie', sessionCookie(input, sealSession('fixture-token')).split(';')[0])
    const mocked = t.mock.method(globalThis, 'fetch', async (url: unknown, init?: RequestInit) => {
      assert.equal(new URL(String(url)).pathname, `/api/v1/${path}`)
      assert.equal(init?.method, 'POST')
      assert.equal(new Headers(init?.headers).get('Authorization'), 'Bearer fixture-token')
      assert.equal(new Headers(init?.headers).get('Idempotency-Key'), 'recovery-retry-123')
      assert.equal(init?.body, body)
      return Response.json({ error: { code: 'managed_platform_recovery_unavailable' } }, { status: 503 })
    })
    const response = await proxy({ request: input, params: { _splat: path } })
    assert.equal(response.status, 503)
    assert.equal(mocked.mock.callCount(), 1)
    mocked.mock.restore()
  }
})

test('recovery workflow transport rejects unregistered paths', () => {
  for (const path of [
    'managed-platform-recovery/admin',
    `managed-platform-recovery-operations/${'a'.repeat(32)}/execute`,
    `managed-platforms/${'a'.repeat(32)}/recovery-operations/cancel`,
    'installation/cleanup/all',
    `installation/cleanup/operations/${'a'.repeat(32)}/execute`,
    `applications/${'a'.repeat(32)}/services/web/bindings/DATABASE_URL/admin`,
    `databases/${'a'.repeat(32)}/private-access/execute`,
  ]) assert.equal(allowed.some((pattern) => pattern.test(path)), false, path)
})

test('migration lock inspection outlives its bounded backend review', () => {
  assert.equal(
    proxyTimeoutMilliseconds(
      `databases/${'a'.repeat(32)}/migration-lock-recovery-plan`,
      'POST',
    ),
    45000,
  )
})

test('deployment events preserve streaming, reconnection cursor and cancellation', async (t) => {
  const path = 'deployments/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/events'
  const input = new Request(`http://127.0.0.1/api/${path}`, { headers: { 'Last-Event-ID': '42' } })
  input.headers.set('Cookie', sessionCookie(input, sealSession('fixture-token')).split(';')[0])
  const events = 'id: 43\nevent: deployment\ndata: {"stage":"ready"}\n\n'
  t.mock.method(globalThis, 'fetch', async (_url: unknown, init?: RequestInit) => {
    assert.equal(new Headers(init?.headers).get('Last-Event-ID'), '42')
    assert.ok(init?.signal)
    return new Response(events, { headers: { 'Content-Type': 'text/event-stream' } })
  })
  const response = await proxy({ request: input, params: { _splat: path } })
  assert.equal(response.headers.get('X-Accel-Buffering'), 'no')
  assert.equal(response.headers.get('Content-Type'), 'text/event-stream')
  assert.equal(response.headers.get('Cache-Control'), 'no-store')
  assert.equal(await response.text(), events)
})

test('dashboard execution transports retain session and origin enforcement', async (t) => {
  const paths = [`databases/${'a'.repeat(32)}/query`, `applications/${'a'.repeat(32)}/services/web/exec`]
  const mocked = t.mock.method(globalThis, 'fetch', async (_url: unknown, init?: RequestInit) => {
    assert.equal(init?.method, 'POST')
    assert.equal(new Headers(init?.headers).get('Authorization'), 'Bearer fixture-token')
    return Response.json({ outcome: 'read' })
  })
  for (const path of paths) {
    const input = new Request(`http://127.0.0.1/api/${path}`, { method: 'POST', headers: { Origin: 'http://127.0.0.1' }, body: '{}' })
    assert.equal((await proxy({ request: input.clone(), params: { _splat: path } })).status, 401)
    input.headers.set('Cookie', sessionCookie(input, sealSession('fixture-token')).split(';')[0])
    assert.equal((await proxy({ request: input, params: { _splat: path } })).status, 200)
    const read = new Request(`http://127.0.0.1/api/${path}`)
    assert.equal((await proxy({ request: read, params: { _splat: path } })).status, 405)
    const foreign = new Request(`http://127.0.0.1/api/${path}`, { method: 'POST', headers: { Origin: 'https://other.example' }, body: '{}' })
    assert.equal((await proxy({ request: foreign, params: { _splat: path } })).status, 403)
  }
  assert.equal(mocked.mock.callCount(), 2)
})

test('new key route refuses unavailable URL scope and the header uses that scope', () => {
  const page = readFileSync(new URL('../routes/settings.keys.new.tsx', import.meta.url), 'utf8')
  const shell = readFileSync(new URL('../components/shell.tsx', import.meta.url), 'utf8')
  assert.ok(page.includes('resolveProjectRouteScope(projects.data?.items, scope.project, scope.environment)'))
  assert.ok(page.indexOf("selected.status !== 'ready'") < page.indexOf('<CreateKey'))
  assert.ok(shell.includes("scopedListPage || location.pathname === '/settings/keys/new'"))
})


test('scope deletion transports retain authentication, origin and confirmation', async (t) => {
  for (const path of ['projects/demo', 'projects/demo/environments/staging']) {
    const body = JSON.stringify({ confirm_name: path.endsWith('staging') ? 'staging' : 'demo' })
    const input = new Request(`http://127.0.0.1/api/${path}`, {
      method: 'DELETE', headers: { Origin: 'http://127.0.0.1' }, body,
    })
    assert.equal((await proxy({ request: input.clone(), params: { _splat: path } })).status, 401)
    input.headers.set('Cookie', sessionCookie(input, sealSession('fixture-token')).split(';')[0])
    const mocked = t.mock.method(globalThis, 'fetch', async (url: unknown, init?: RequestInit) => {
      assert.equal(new URL(String(url)).pathname, `/api/v1/${path}`)
      assert.equal(init?.method, 'DELETE')
      assert.equal(new Headers(init?.headers).get('Authorization'), 'Bearer fixture-token')
      assert.equal(init?.body, body)
      return Response.json({ deleted: true })
    })
    assert.equal((await proxy({ request: input, params: { _splat: path } })).status, 200)
    const foreign = new Request(`http://127.0.0.1/api/${path}`, {
      method: 'DELETE', headers: { Origin: 'https://other.example' }, body,
    })
    assert.equal((await proxy({ request: foreign, params: { _splat: path } })).status, 403)
    assert.equal(mocked.mock.callCount(), 1)
    mocked.mock.restore()
  }
  for (const path of ['projects/demo/environments/staging/delete', 'projects/demo/members/user'])
    assert.equal(allowed.some((pattern) => pattern.test(path)), false, path)
})
