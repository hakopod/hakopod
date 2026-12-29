import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createRootRoute,
  createRouter,
  Outlet,
  RouterProvider,
  useLocation,
} from '@tanstack/react-router'
import type { components } from '../../src/lib/api.generated'
import '../../src/styles.css'

// Browser-only, synthetic test data. This module never calls the original fetch.
type Schemas = components['schemas']
type Check = Schemas['SiteCheck']
const query = new URLSearchParams(location.search)
const remember = (name: string, fallback: string) => {
  const value = query.get(name) || sessionStorage.getItem(`site-checks-${name}`) || fallback
  sessionStorage.setItem(`site-checks-${name}`, value)
  return value
}
// ready, empty, readonly, error, restricted, save-fails
const scenario = remember('fixture', 'ready')
// Performs one click path after loading, so a state behind a button has its own URL.
const act = query.get('act')
const now = Date.now()
const ago = (seconds: number) => new Date(now - seconds * 1000).toISOString()
const day = (back: number) => new Date(now - back * 86400000).toISOString().slice(0, 10)
const scope = { project: 'shop', environment: 'staging' }

const check = (id: string, patch: Partial<Check>): Check => ({
  id,
  ...scope,
  kind: 'http',
  name: 'Shop front page',
  enabled: true,
  url: 'https://shop.example.com/',
  expected_status: 0,
  interval_seconds: 60,
  failures_to_alarm: 3,
  period_seconds: 86400,
  grace_seconds: 3600,
  revision: 2,
  status: 'up',
  consecutive_failures: 0,
  last_checked_at: ago(130),
  last_ok_at: ago(130),
  last_status_code: 200,
  last_latency_ms: 210,
  last_error: '',
  certificate_expires_at: ago(-41 * 86400),
  next_check_at: ago(-50),
  uptime_30d: 99.98,
  created_at: ago(100 * 86400),
  updated_at: ago(130),
  can_manage: scenario !== 'readonly',
  ...patch,
})
const checks: Check[] =
  scenario === 'empty'
    ? []
    : [
        check('check-up', {}),
        check('check-down', {
          name: 'Payments API',
          url: 'https://payments.example.com/v2/health/with/a/long/path/that/does/not/fit?region=eu-central-1&detail=full',
          status: 'down',
          consecutive_failures: 6,
          last_checked_at: ago(35),
          last_ok_at: ago(1980),
          last_status_code: 502,
          last_latency_ms: 88,
          last_error: 'The site answered with status 502.',
          uptime_30d: 97.41,
        }),
        check('check-pending', {
          kind: 'job',
          name: 'Nightly export',
          url: '',
          status: 'pending',
          last_checked_at: null,
          last_ok_at: null,
          next_check_at: null,
          certificate_expires_at: null,
          uptime_30d: null,
          last_status_code: 0,
          last_latency_ms: 0,
        }),
        // Called before, then resumed. Its period does not fit a whole minute.
        check('check-resumed', {
          kind: 'job',
          name: 'Search index rebuild',
          url: '',
          status: 'pending',
          period_seconds: 301,
          grace_seconds: 90,
          last_checked_at: ago(7200),
          last_ok_at: ago(7200),
          next_check_at: ago(-380),
          certificate_expires_at: null,
          uptime_30d: 99,
          last_status_code: 0,
          last_latency_ms: 0,
        }),
        check('check-paused', {
          name: 'Old landing page',
          url: 'https://old.example.com/',
          status: 'paused',
          enabled: false,
          next_check_at: null,
          last_checked_at: ago(9 * 86400),
          last_ok_at: ago(9 * 86400),
          uptime_30d: 100,
        }),
        check('check-stale', {
          kind: 'job',
          name: 'Invoice mailer',
          url: '',
          status: 'stale',
          period_seconds: 3600,
          grace_seconds: 900,
          last_checked_at: ago(5 * 3600),
          last_ok_at: ago(5 * 3600),
          last_latency_ms: 0,
          certificate_expires_at: null,
          uptime_30d: 99.1,
        }),
      ]
const outages: Schemas['SiteCheckOutage'][] = [
  { started_at: ago(1800), ended_at: null, reason: 'The site answered with status 502.' },
  {
    started_at: ago(6 * 86400),
    ended_at: ago(6 * 86400 - 5400),
    reason: 'No answer within 10 seconds.',
  },
  {
    started_at: ago(31 * 86400),
    ended_at: ago(31 * 86400 - 240),
    reason: 'The certificate is not valid for this name.',
  },
]
// 90 days with a gap (days 60 to 66), two days with some failures and one bad day.
const days: Schemas['SiteCheckDay'][] = Array.from({ length: 90 }, (_, index) => 89 - index)
  .filter((back) => back < 60 || back > 66)
  .map((back) => ({
    day: day(back),
    // The API measures time, so this is not the share of looks.
    uptime: back === 6 ? 76.38 : back === 31 ? 99.72 : back === 0 ? 95.9 : 100,
    successes: back === 6 ? 1100 : back === 31 ? 1436 : back === 0 ? 700 : 1440,
    failures: back === 6 ? 340 : back === 31 ? 4 : back === 0 ? 30 : 0,
    average_latency_ms: 180 + (back % 7) * 9,
  }))
const jobDays: Schemas['SiteCheckDay'][] = days.map(({ day }, index) => ({
  day,
  uptime: index === 70 ? 96 : 100,
  successes: index === 70 ? 23 : 24,
  failures: index === 70 ? 1 : 0,
  average_latency_ms: 0,
}))
const page = (id: string, patch: Partial<Schemas['StatusPage']>): Schemas['StatusPage'] => ({
  id,
  ...scope,
  slug: 'shop',
  title: 'Shop status',
  message: 'We move to a new payment provider on Sunday between 02:00 and 04:00.',
  published: true,
  checks: [
    { check_id: 'check-up', label: 'Website' },
    { check_id: 'check-down', label: 'Payments' },
  ],
  url: `${location.origin}/status/shop`,
  network_restricted: scenario === 'restricted',
  revision: 3,
  created_at: ago(86400),
  updated_at: ago(3600),
  can_manage: scenario !== 'readonly',
  ...patch,
})
const pages =
  scenario === 'empty'
    ? []
    : [
        page('page-1', {}),
        page('page-2', {
          slug: 'shop-internal',
          title: 'Internal tools',
          message: '',
          published: false,
          url: `${location.origin}/status/shop-internal`,
        }),
      ]
const publicDays = days.map(({ day, uptime }) => ({ day, uptime: uptime! }))
const good = publicDays.map((item) => ({ ...item, uptime: 100 }))
const publicPage = (status: 'up' | 'down' | 'unknown'): Schemas['PublicStatusPage'] => ({
  title: 'Shop status',
  message: status === 'up' ? '' : pages[0]?.message || '',
  status,
  generated_at: new Date().toISOString(),
  checks: [
    {
      label: 'Website',
      kind: 'http',
      status: status === 'unknown' ? 'unknown' : 'up',
      uptime_90d: status === 'unknown' ? null : 100,
      days: status === 'unknown' ? [] : good,
      outages: [],
    },
    {
      label: 'Payments',
      kind: 'http',
      status,
      uptime_90d: status === 'unknown' ? 98.77 : 99.71,
      days: publicDays,
      outages: outages
        .filter((item) => status === 'down' || item.ended_at)
        .map(({ started_at, ended_at }) => ({ started_at, ended_at })),
    },
    {
      label: 'Nightly invoices',
      kind: 'job',
      status: status === 'unknown' ? 'unknown' : 'up',
      uptime_90d: status === 'unknown' ? null : 99,
      days:
        status === 'unknown' ? [] : jobDays.map(({ day, uptime }) => ({ day, uptime: uptime! })),
      outages: [],
    },
  ],
})

const alarm = (id: string, patch: object) => ({
  id,
  rule: 'site_check_down',
  resource_type: 'check',
  resource_id: 'check-down',
  resource_name: 'Payments API',
  ...scope,
  application_id: '',
  service: '',
  status: 'active',
  summary: 'The site answered with status 502.',
  first_observed_at: ago(1980),
  fired_at: ago(1800),
  recovered_at: null,
  last_observed_at: ago(35),
  updated_at: ago(35),
  last_event_id: 7,
  read: false,
  acknowledged: false,
  observation_status: 'observed',
  ...patch,
})

const fixture = {
  synthetic: true,
  ready: false,
  scenario,
  requests: [] as { method: string; path: string; body?: any }[],
  blocked: [] as string[],
}
Object.assign(window, { __siteChecksFixture: fixture })
const failure = (message: string, code: string, status: number) => ({
  status,
  data: { error: { code, message } },
})
const secretAddress = () =>
  `https://hakopod.example.com/api/v1/webhooks/check-ins/fixture-only-not-a-credential-${crypto.randomUUID().slice(0, 8)}`

type Reply = { status?: number; data: unknown }
function answer(
  method: string,
  path: string,
  params: URLSearchParams,
  body: any,
): Reply | undefined {
  const here = params.get('project') === 'shop' && params.get('environment') === 'staging'
  if (method === 'GET')
    switch (path) {
      case '/api/me':
        return {
          data: {
            id: 'fixture-user',
            name: 'Review Operator',
            email: 'review@example.invalid',
            admin: scenario !== 'readonly',
            owner: false,
            credential_type: 'browser',
            permissions: ['deployments:read', 'deployments:write', 'logs:read'],
            project_roles: [
              { project: 'shop', role: scenario === 'readonly' ? 'viewer' : 'developer' },
            ],
            host_permissions: [],
            avatar_url: '',
            mfa_required: false,
          },
        }
      case '/api/projects':
        return {
          data: {
            items: [
              {
                id: 'fixture-project',
                name: 'shop',
                display_name: 'Shop',
                personal: false,
                environments: [{ name: 'staging' }, { name: 'production' }],
              },
            ],
          },
        }
      case '/api/auth/status':
        return {
          data: {
            setup_required: false,
            deployment_mode: 'self-hosted',
            password: true,
            signup_enabled: false,
            providers: [],
            passkeys: true,
            totp: true,
            email_delivery: false,
          },
        }
      case '/api/license':
        return {
          data: {
            valid: false,
            plan: 'free',
            state: 'inactive',
            installation_id: 'fixture',
            revision: 1,
            edition: 'community',
            catalog: [],
          },
        }
      case '/api/security/advisories':
        return {
          data: {
            feed: {
              feed_enabled: true,
              osv_enabled: true,
              revision: 0,
              issued_at: null,
              expires_at: null,
              checked_at: null,
              stale: false,
              error: '',
            },
            applications: [],
            summary: { affected_applications: 0, critical: 0, high: 0 },
          },
        }
      case '/api/alarms':
        return {
          data: {
            items: [
              alarm('alarm-1', {}),
              alarm('alarm-2', {
                resource_id: 'check-stale',
                resource_name: 'Invoice mailer',
                status: 'recovered',
                recovered_at: ago(4000),
                summary: 'The job did not call in time.',
                read: true,
              }),
            ],
            next_cursor: '',
            summary: { active: 1, unread: 1 },
          },
        }
      case '/api/agent-approvals':
        return { data: { items: [], next_cursor: '', pending: 0 } }
      case '/api/site-checks':
        return scenario === 'error'
          ? failure('Site checks are unavailable right now.', 'unavailable', 503)
          : { data: { items: here ? checks : [], can_manage: scenario !== 'readonly', limit: 50 } }
      case '/api/status-pages':
        return { data: { items: here ? pages : [] } }
      case '/api/public/status-pages/shop':
      case '/api/public/status-pages/shop-down':
        return { data: publicPage('down') }
      case '/api/public/status-pages/shop-up':
        return { data: publicPage('up') }
      case '/api/public/status-pages/shop-unknown':
        return { data: publicPage('unknown') }
      case '/api/public/status-pages/shop-offline':
        return failure('Unavailable.', 'unavailable', 503)
      case '/api/public/status-pages/shop-missing':
        return failure('Not found.', 'not_found', 404)
    }
  if (method === 'POST' && path === '/api/site-checks/test')
    return {
      data: body.url.includes('down')
        ? {
            ok: false,
            status_code: 502,
            latency_ms: 91,
            error: 'The site answered with status 502.',
            certificate_expires_at: null,
          }
        : {
            ok: true,
            status_code: 200,
            latency_ms: 142,
            error: '',
            certificate_expires_at: ago(-41 * 86400),
          },
    }
  if (scenario === 'save-fails' && ['POST', 'PUT', 'DELETE'].includes(method))
    return failure('A check with this name already exists in this environment.', 'conflict', 409)
  if (method === 'POST' && path === '/api/site-checks') {
    const created = check(`check-new-${checks.length}`, {
      ...body,
      status: 'pending',
      last_checked_at: null,
      last_ok_at: null,
      uptime_30d: null,
      certificate_expires_at: null,
      next_check_at: null,
      revision: 1,
    })
    checks.push(created)
    return {
      status: 201,
      data: { check: created, check_in_url: body.kind === 'job' ? secretAddress() : '' },
    }
  }
  if (method === 'POST' && path === '/api/status-pages') {
    const created = page(`page-${pages.length + 1}`, {
      ...body,
      revision: 1,
      url: `${location.origin}/status/${body.slug}`,
    })
    pages.push(created)
    return { status: 201, data: created }
  }
  const target = checks.find((item) => path.startsWith(`/api/site-checks/${item.id}`))
  if (target) {
    if (path.endsWith('/check-in-url') && method === 'POST')
      return { data: { check: target, check_in_url: secretAddress() } }
    if (method === 'GET')
      return {
        data: target.last_checked_at
          ? {
              check: target,
              days: target.kind === 'job' ? jobDays : days,
              outages:
                target.kind === 'job' ? [] : target.status === 'down' ? outages : outages.slice(1),
            }
          : { check: target, days: [], outages: [] },
      }
    if (method === 'PUT') {
      const { expected_revision, ...fields } = body
      if (expected_revision !== target.revision)
        return failure('The check changed.', 'conflict', 409)
      Object.assign(target, fields, {
        revision: target.revision + 1,
        status: fields.enabled
          ? target.status === 'paused'
            ? 'pending'
            : target.status
          : 'paused',
      })
      return { data: target }
    }
    if (method === 'DELETE') {
      checks.splice(checks.indexOf(target), 1)
      return { data: { deleted: true } }
    }
  }
  const found = pages.find((item) => path === `/api/status-pages/${item.id}`)
  if (found) {
    if (method === 'GET') return { data: found }
    if (method === 'PUT') {
      const { expected_revision, ...fields } = body
      if (expected_revision !== found.revision) return failure('The page changed.', 'conflict', 409)
      Object.assign(found, fields, {
        revision: found.revision + 1,
        url: `${location.origin}/status/${fields.slug}`,
      })
      return { data: { ...found } }
    }
    if (method === 'DELETE') {
      pages.splice(pages.indexOf(found), 1)
      return { data: { deleted: true } }
    }
  }
  return undefined
}

window.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
  const request =
    input instanceof Request ? input : new Request(new URL(String(input), location.origin), init)
  const url = new URL(request.url)
  const method = init?.method || request.method
  const text = method === 'GET' ? '' : await request.text()
  const body = text ? JSON.parse(text) : undefined
  const reply =
    url.origin === location.origin
      ? answer(method, url.pathname, url.searchParams, body)
      : undefined
  fixture.requests.push({ method, path: url.pathname, body })
  if (fixture.requests.length > 256) fixture.requests.shift()
  if (!reply) {
    const blocked = `${method} ${url.origin}${url.pathname}`
    fixture.blocked.push(blocked)
    throw new Error(`Synthetic fixture blocked unexpected request: ${blocked}`)
  }
  await new Promise((resolve) => setTimeout(resolve, 30))
  return new Response(JSON.stringify(reply.data), {
    status: reply.status || 200,
    headers: { 'Content-Type': 'application/json' },
  })
}

const [{ DashboardShell }, list, create, detail, edit, newPage, editPage, visitor, alarms] =
  await Promise.all([
    import('../../src/components/shell'),
    import('../../src/routes/checks'),
    import('../../src/routes/checks.new'),
    import('../../src/routes/checks.$checkId'),
    import('../../src/routes/checks.$checkId.edit'),
    import('../../src/routes/checks.status-pages.new'),
    import('../../src/routes/checks.status-pages.$pageId'),
    import('../../src/routes/status.$slug'),
    import('../../src/routes/alarms'),
  ])
const root = createRootRoute({
  // Same rule as __root.tsx: a public page renders without the shell.
  component: function Root() {
    return /^\/status\/[^/]+\/?$/.test(useLocation().pathname) ? (
      <Outlet />
    ) : (
      <DashboardShell>
        <Outlet />
      </DashboardShell>
    )
  },
  notFoundComponent: () => <p data-fixture-destination>Outside this fixture</p>,
})
const attach = (route: unknown, path: string, parent: unknown) =>
  (route as typeof list.Route).update({
    id: path,
    path,
    getParentRoute: () => parent,
  } as never) as typeof list.Route
const listRoute = attach(list.Route, '/checks', root)
const detailRoute = attach(detail.Route, '/$checkId', listRoute)
const router = createRouter({
  routeTree: root.addChildren([
    attach(visitor.Route, '/status/$slug', root),
    attach(alarms.Route, '/alarms', root),
    listRoute.addChildren([
      attach(create.Route, '/new', listRoute),
      attach(newPage.Route, '/status-pages/new', listRoute),
      attach(editPage.Route, '/status-pages/$pageId', listRoute),
      detailRoute.addChildren([attach(edit.Route, '/edit', detailRoute)] as never),
    ] as never),
  ] as never),
  defaultPreload: false,
} as any)
const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } },
})
createRoot(document.getElementById('root')!).render(
  <QueryClientProvider client={queryClient}>
    <RouterProvider router={router as never} />
  </QueryClientProvider>,
)

async function until<T>(find: () => T | null | undefined): Promise<T> {
  for (let tries = 0; tries < 200; tries++) {
    const found = find()
    if (found) return found
    await new Promise((resolve) => setTimeout(resolve, 50))
  }
  throw new Error('The fixture action did not find its control.')
}
const button = (label: string) =>
  until(() =>
    [...document.querySelectorAll('button')].find(
      (item) => !item.disabled && item.textContent?.includes(label),
    ),
  )
if (act === 'test') (await button('Test now')).click()
if (act === 'job') {
  const input = await until(() =>
    document.querySelector<HTMLInputElement>('.check-flow .hako-form-section input'),
  )
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(
    input,
    'Nightly backup',
  )
  input.dispatchEvent(new Event('input', { bubbles: true }))
  await new Promise((resolve) => setTimeout(resolve, 50))
  ;(await button('Add job')).click()
}
fixture.ready = true
