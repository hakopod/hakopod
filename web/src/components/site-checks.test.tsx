import assert from 'node:assert/strict'
import test from 'node:test'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterContextProvider,
} from '@tanstack/react-router'
import { APIError } from '../lib/api'
import type { PublicStatusPage } from '../lib/public-status'
import {
  checkDays,
  checkFields,
  checkForm,
  checkFormProblems,
  checkFormReducer,
  checkInCommand,
  checkName,
  completeAddress,
  cut,
  downFirst,
  historyDays,
  historySummary,
  lastLook,
  moved,
  newCheckSearch,
  outageLength,
  saveProblem,
  share,
  slugProblem,
  stateCounts,
  stateSentence,
  suggestSlug,
  switched,
  testKey,
  testSentence,
  type CheckFormAction,
  type SiteCheck,
} from '../lib/site-checks'
import { parentNavigation } from '../lib/navigation'
import { fittingLinks } from './main-navigation'
import { SiteCheckReport } from './site-check-detail'
import { SiteCheckFields } from './site-check-form'
import { SiteCheckRows } from './site-check-list'
import { HistoryStrip, OneTimeAddress } from './site-check-parts'
import { StatusPageFields, statusPageProblems } from './status-page-form'
import { PublicStatusView } from './status-page-public'

const router = createRouter({
  routeTree: createRootRoute(),
  history: createMemoryHistory({ initialEntries: ['/'] }),
})
const render = (node: ReactNode) =>
  renderToStaticMarkup(<RouterContextProvider router={router}>{node}</RouterContextProvider>)
const plain = (html: string) => html.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ')

const now = Date.now()
const past = (seconds: number) => new Date(now - seconds * 1000).toISOString()
const scope = { project: 'shop', environment: 'live' }
const check = (patch: Partial<SiteCheck> = {}): SiteCheck => ({
  id: 'check-1',
  ...scope,
  kind: 'http',
  name: 'Shop',
  enabled: true,
  url: 'https://shop.example.com/health',
  expected_status: 0,
  interval_seconds: 300,
  failures_to_alarm: 3,
  period_seconds: 86400,
  grace_seconds: 3600,
  revision: 4,
  status: 'up',
  consecutive_failures: 0,
  last_checked_at: past(125),
  last_ok_at: past(125),
  last_status_code: 200,
  last_latency_ms: 210,
  last_error: '',
  certificate_expires_at: null,
  next_check_at: null,
  uptime_30d: 99.996,
  created_at: past(9e6),
  updated_at: past(125),
  can_manage: true,
  ...patch,
})

test('a prefilled address and kind are taken from the URL only when they are valid', () => {
  assert.deepEqual(newCheckSearch({ kind: 'http', url: ' https://a.example/x?y=1 ' }), {
    kind: 'http',
    url: 'https://a.example/x?y=1',
  })
  assert.equal(newCheckSearch({ kind: 'job' }).kind, 'job')
  for (const url of [
    'javascript:alert(1)',
    'ftp://a.example',
    'https://user:pass@a.example',
    'https://a.example/#part',
    'https://',
    `https://a.example/${'x'.repeat(2100)}`,
    ['https://a.example'],
    undefined,
  ])
    assert.equal(newCheckSearch({ kind: 'other', url }).url, undefined, String(url))
  assert.equal(newCheckSearch({ kind: 'other' }).kind, undefined)
  assert.equal(completeAddress('shop.example.com'), 'https://shop.example.com')
  assert.equal(completeAddress('http://shop.example.com'), 'http://shop.example.com')
})

test('the name follows the host until someone types one', () => {
  let form = checkForm(undefined, 'https://shop.example.com/health')
  assert.equal(checkName(form), 'shop.example.com')
  form = checkFormReducer(form, { type: 'change', fields: { url: 'https://api.example.com' } })
  assert.equal(checkName(form), 'api.example.com')
  form = checkFormReducer(form, { type: 'change', fields: { name: '' } })
  assert.equal(checkName(form), '', 'a cleared name stays cleared')
  assert.ok(checkFormProblems(form, 'http').name)
})

test('a test result clears with the address, and a late answer for the old one is ignored', () => {
  const result = {
    ok: true,
    status_code: 200,
    latency_ms: 87,
    error: '',
    certificate_expires_at: null,
  }
  const start = checkForm(undefined, 'https://a.example')
  const busy = checkFormReducer(start, { type: 'test' })
  const done = checkFormReducer(busy, { type: 'tested', for: testKey(busy), result })
  assert.equal(done.test.state, 'done')
  const show = (form: typeof done) =>
    plain(
      render(
        <SiteCheckFields
          kind="http"
          form={form}
          problems={{}}
          dispatch={() => {}}
          onTest={() => {}}
        />,
      ),
    )
  assert.match(show(done), /The site works\. It answered 200 in 87 ms\./)
  const renamed = checkFormReducer(done, { type: 'change', fields: { name: 'Front page' } })
  assert.equal(renamed.test.state, 'done', 'the name does not affect the result')
  for (const fields of [{ url: 'https://b.example' }, { anyAnswer: false }]) {
    const changed = checkFormReducer(done, { type: 'change', fields })
    assert.equal(changed.test.state, 'idle')
    assert.doesNotMatch(show(changed), /The site works/)
  }
  const edited = checkFormReducer(busy, { type: 'change', fields: { url: 'https://b.example' } })
  assert.equal(
    checkFormReducer(edited, { type: 'tested', for: testKey(busy), result }).test.state,
    'idle',
  )
  assert.equal(
    testSentence({ ...result, ok: false, status_code: 500, error: 'It answered 500, not 200' }),
    'The site does not work. It answered 500, not 200.',
  )
})

test('a failed save keeps every entered value', async () => {
  const actions: CheckFormAction[] = [
    { type: 'change', fields: { url: 'https://a.example/path', name: 'My site' } },
    { type: 'change', fields: { anyAnswer: false, exact: '204', interval: '900', failures: '5' } },
    { type: 'save' },
  ]
  const saving = actions.reduce(checkFormReducer, checkForm())
  assert.equal(saving.saving, true)
  const failed = checkFormReducer(saving, { type: 'failed', error: 'The name is taken.' })
  assert.deepEqual(checkFields(failed, 'http'), checkFields(saving, 'http'))
  assert.deepEqual(checkFields(failed, 'http'), {
    name: 'My site',
    url: 'https://a.example/path',
    expected_status: 204,
    interval_seconds: 900,
    failures_to_alarm: 5,
  })
  assert.equal(failed.saving, false)
  assert.equal(failed.error, 'The name is taken.')

  const conflict = new APIError('conflict', 409, 'conflict')
  const moved = await saveProblem(conflict, 4, async () => 5)
  assert.equal(moved.revision, 5)
  assert.match(moved.error, /Your entries are kept/)
  assert.deepEqual(await saveProblem(conflict, 4, async () => 4), {
    error: 'conflict',
    revision: 4,
  })
})

test('job settings map to seconds, stay in range, and saved values are never rounded', () => {
  const change = (fields: Extract<CheckFormAction, { type: 'change' }>['fields']) =>
    checkFormReducer(checkForm(), { type: 'change', fields: { name: 'Backup', ...fields } })
  const frequent = change({ every: { amount: '5', unit: 'minute' } })
  assert.deepEqual(checkFields(frequent, 'job'), {
    name: 'Backup',
    period_seconds: 300,
    grace_seconds: 300,
  })
  assert.deepEqual(checkFormProblems(frequent, 'job'), {})
  for (const every of [
    { amount: '4', unit: 'minute' },
    { amount: '32', unit: 'day' },
    { amount: '1.5', unit: 'hour' },
    { amount: '', unit: 'hour' },
  ] as const)
    assert.ok(checkFormProblems(change({ every }), 'job').every, JSON.stringify(every))
  assert.ok(checkFormProblems(change({ late: { amount: '2', unit: 'day' } }), 'job').late)
  const job = check({ kind: 'job', url: '', period_seconds: 5400, grace_seconds: 120 })
  assert.equal(checkForm(job).customPeriod, true)
  for (const saved of [
    job,
    check({ kind: 'job', url: '', period_seconds: 301, grace_seconds: 90 }),
  ])
    assert.deepEqual(checkFields(checkForm(saved), 'job'), {
      name: 'Shop',
      period_seconds: saved.period_seconds,
      grace_seconds: saved.grace_seconds,
    })
  const site = check({ expected_status: 204, interval_seconds: 95, failures_to_alarm: 4 })
  assert.deepEqual(checkFields(checkForm(site), 'http'), {
    name: 'Shop',
    url: site.url,
    expected_status: 204,
    interval_seconds: 95,
    failures_to_alarm: 4,
  })
})

test('pausing sends only the switch, and names are counted in whole characters', () => {
  const name = '\u{1F6D2}'.repeat(80)
  const saved = check({ kind: 'job', url: '', name, period_seconds: 301 })
  assert.deepEqual(switched(saved, false), { name, enabled: false, expected_revision: 4 })
  assert.equal(checkFields(checkForm(saved), 'job').name, name)
  assert.equal(cut(`${name}x`, 80), name)
})

test('the list puts failing checks first and names every state in words', () => {
  const checks = [
    check({ id: 'a', name: 'Paused one', status: 'paused', enabled: false }),
    check({ id: 'b', name: 'Working one' }),
    check({
      id: 'c',
      name: 'New job',
      kind: 'job',
      url: '',
      status: 'pending',
      last_checked_at: null,
      uptime_30d: null,
    }),
    check({ id: 'd', name: 'Old one', status: 'stale' }),
    check({
      id: 'e',
      name: 'Broken one',
      status: 'down',
      last_error: 'The site answered with status 502.',
    }),
  ]
  assert.deepEqual(
    downFirst(checks).map((item) => item.status),
    ['down', 'stale', 'pending', 'up', 'paused'],
  )
  assert.deepEqual(stateCounts(checks), [
    '1 down',
    '1 without a recent result',
    '1 waiting',
    '1 working',
    '1 paused',
  ])
  const html = render(<SiteCheckRows checks={checks} limit={50} scope={scope} canManage />)
  const words = plain(html)
  for (const text of [
    'Down',
    'Working',
    '5 checks: 1 down, 1 without a recent result, 1 waiting, 1 working, 1 paused',
    'Waiting for a result',
    'Paused',
    'No recent result',
    'Job, every day',
    'The site answered with status 502.',
    'No call yet',
    'Not measured yet',
    'Worked 99.99% of the time',
    '2 minutes ago, 210 ms',
  ])
    assert.ok(words.includes(text), text)
  assert.ok(words.indexOf('Broken one') < words.indexOf('Working one'))
  assert.equal(share(100), '100%')
  assert.equal(share(99.999), '99.99%')
  assert.equal(
    lastLook(check({ last_checked_at: past(20), last_latency_ms: 0 }), now),
    'less than a minute ago',
  )
  assert.match(
    stateSentence(check({ consecutive_failures: 1, last_error: 'Timed out.' })),
    /^The last look failed\. Timed out\. The site counts as down after 3 failures in a row\.$/,
  )
})

test('a job that called before is not described as one that never called', () => {
  const show = (patch: Partial<SiteCheck>) => {
    const job = check({ kind: 'job', url: '', status: 'pending', ...patch })
    return plain(render(<SiteCheckReport detail={{ check: job, days: [], outages: [] }} />))
  }
  const fresh = show({ last_checked_at: null, last_ok_at: null, uptime_30d: null })
  assert.match(fresh, /has not called its address yet/)
  assert.match(fresh, /After the first call/)
  const resumed = show({ next_check_at: new Date(Date.now() + 7300000).toISOString() })
  assert.match(resumed, /has not called since this check was resumed/)
  assert.match(resumed, /in 2 hours/)
  assert.doesNotMatch(resumed, /has not called its address|first call/)
})

test('an empty list explains checks and offers both kinds only to people who can add them', () => {
  const show = (canManage: boolean) =>
    render(<SiteCheckRows checks={[]} limit={50} scope={scope} canManage={canManage} />)
  assert.match(plain(show(true)), /Add a job .*Add a site/)
  assert.match(show(true), /href="[^"]*kind=job/)
  assert.doesNotMatch(plain(show(false)), /Add a/)
})

test('a secret address appears with its ready command and only through the one-time view', () => {
  const address = 'https://hakopod.example/api/v1/webhooks/check-ins/fixture-not-a-secret'
  assert.equal(
    checkInCommand(address),
    `your-command && curl -fsS --retry 5 --retry-connrefused -X POST "${address}"`,
  )
  const words = plain(render(<OneTimeAddress name="Backup" address={address} />))
  assert.match(words, /shown only once/)
  assert.ok(words.includes('your-command &amp;&amp; curl -fsS --retry 5'))
  assert.match(
    render(<OneTimeAddress name="Backup" address={address} />),
    /Copy secret address of Backup/,
  )
  const job = check({ kind: 'job', url: '' })
  const report = render(<SiteCheckReport detail={{ check: job, days: [], outages: [] }} />)
  assert.doesNotMatch(report, /check-ins/)
})

test('the strip shows 90 labelled days, keeps gaps apart and takes one tab stop', () => {
  const days = historyDays(
    'http',
    checkDays('http', [
      { day: '2026-12-28', uptime: 99.9, successes: 287, failures: 1, average_latency_ms: 200 },
      { day: '2026-12-29', uptime: null, successes: 0, failures: 0, average_latency_ms: 0 },
      { day: '2026-12-30', uptime: 100, successes: 10, failures: 0, average_latency_ms: 190 },
      { day: '2025-01-01', uptime: 100, successes: 1, failures: 0, average_latency_ms: 1 },
    ]),
    '2026-12-30T10:00:00Z',
  )
  assert.equal(days.length, 90)
  assert.equal(days[0].day, '2026-10-02')
  assert.equal(days[88].label, 'December 29: no data')
  assert.equal(
    days[87].label,
    'December 28: worked 99.9% of the time, 1 of 288 looks failed, 200 ms on average',
  )
  const jobDays = historyDays(
    'job',
    checkDays('job', [
      { day: '2026-12-30', uptime: 96, successes: 24, failures: 1, average_latency_ms: 0 },
    ]),
    '2026-12-30',
  )
  assert.equal(jobDays[89].label, 'December 30: 96% of expected calls arrived, 1 failed or missing')
  assert.equal(historySummary(days), '2 days of the last 90 with results: 1 day had failures.')
  assert.equal(
    historySummary(historyDays('http', [], '2026-12-30')),
    'No results in the last 90 days.',
  )
  const html = render(<HistoryStrip days={days} name="Shop" />)
  assert.equal(html.match(/<li>/g)?.length, 90)
  assert.equal(html.match(/<button[^>]*aria-label="[^"]+"/g)?.length, 90)
  assert.equal(html.match(/tabindex="0"/gi)?.length, 1)
  assert.equal(html.match(/data-day="none"/g)?.length, 88)
  assert.ok(plain(html).includes(historySummary(days)))
})

test('the detail lists outages with their length and reason', () => {
  const words = plain(
    render(
      <SiteCheckReport
        detail={{
          check: check({ status: 'down', last_error: 'Connection refused.' }),
          days: [],
          outages: [
            { started_at: past(600), ended_at: null, reason: 'Connection refused.' },
            {
              started_at: past(90000),
              ended_at: past(90000 - 5400),
              reason: 'The site answered with status 502.',
            },
          ],
        }}
      />,
    ),
  )
  assert.match(words, /Still down/)
  assert.match(words, /Lasted 10 minutes so far/)
  assert.match(words, /Lasted 1 hour 30 minutes/)
  assert.equal(outageLength(past(20), past(10)), 'less than a minute')
})

test('status page addresses are suggested, checked and reorderable', () => {
  assert.equal(suggestSlug('  Café Shop — Status! '), 'cafe-shop-status')
  assert.equal(slugProblem('cafe-shop'), '')
  for (const slug of ['', 'ab', 'Shop', '-shop', 'shop-', 'a'.repeat(64)])
    assert.ok(slugProblem(slug), slug)
  assert.deepEqual(moved(['a', 'b', 'c'], 2, 0), ['c', 'a', 'b'])
  assert.deepEqual(moved(['a', 'b'], 0, -1), ['a', 'b'])
  const draft = {
    title: 'Shop',
    slug: 'shop',
    message: '',
    published: false,
    checks: [
      { check_id: 'a', label: 'Website' },
      { check_id: 'b', label: '' },
    ],
  }
  assert.ok(statusPageProblems(draft).labels)
  const show = (restricted?: boolean, published = false, wasPublished = false) =>
    render(
      <StatusPageFields
        draft={{ ...draft, published }}
        base="https://hakopod.example/status/"
        available={[{ id: 'a', name: 'shop-web' }]}
        problems={{}}
        restricted={restricted}
        wasPublished={wasPublished}
        onChange={() => {}}
      />,
    )
  assert.match(plain(show(true)), /Only listed networks can open this page/)
  assert.doesNotMatch(plain(show(false)), /Only listed networks/)
  assert.match(plain(show(false, true, true)), / Anyone with the address can open the page/)
  assert.match(plain(show(undefined, true)), /After you save, anyone who can reach this install/)
  for (const wasPublished of [true, false]) {
    const words = plain(show(true, true, wasPublished))
    assert.match(words, /nly visitors from the listed networks can open the page/)
    assert.doesNotMatch(words, /[Aa]nyone/)
  }
  assert.match(plain(show(false, false, true)), /After you save, the address answers/)
  assert.doesNotMatch(plain(show(false)), /After you save/)
  assert.match(plain(show(false)), /https:\/\/hakopod\.example\/status\/ ?shop/)
  assert.match(plain(show(false)), /They never see addresses, error messages/)
  assert.match(
    show(false),
    /disabled=""[^>]*aria-label="Move Website up"|aria-label="Move Website up"[^>]*disabled=""/,
  )
})

test('the public page says its state in words and never shows an old one after a failure', () => {
  const page = (status: PublicStatusPage['status']): PublicStatusPage => ({
    title: 'Shop status',
    message: 'Planned work on Sunday.',
    status,
    generated_at: '2026-12-30T10:00:00Z',
    checks: [
      {
        label: 'Website',
        kind: 'http',
        status,
        uptime_90d: status === 'unknown' ? null : 99.95,
        days: [{ day: '2026-12-30', uptime: 99.5 }],
        outages: [{ started_at: '2026-12-30T09:00:00Z', ended_at: null }],
      },
      { label: 'Invoices', kind: 'job', status, uptime_90d: 99, days: [], outages: [] },
    ],
  })
  const show = (result: Parameters<typeof PublicStatusView>[0]['result']) =>
    render(<PublicStatusView result={result} />)
  for (const [status, words] of [
    ['up', 'Everything works'],
    ['down', 'Something is down'],
    ['unknown', 'Status unknown'],
  ] as const) {
    const html = show({ state: 'ready', page: page(status) })
    assert.ok(plain(html).includes(words))
    assert.match(plain(html), /Page updated at Dec 30, 10:00 AM UTC/)
    assert.match(plain(html), /99% of expected calls arrived in 90 days/)
    assert.match(plain(html), /Still down after 1 hour/)
    assert.deepEqual(html.match(/href="[^"]*"/g), ['href="https://hakopod.com"'])
  }
  const missing = plain(show({ state: 'missing' }))
  assert.match(missing, /This page does not exist\./)
  const failed = plain(show({ state: 'unavailable' }))
  assert.match(failed, /could not be loaded/)
  assert.doesNotMatch(failed, /Everything works/)
})

test('check pages lead back within their own project', () => {
  const back = (path: string) => parentNavigation(path, { project: 'other' }, undefined, scope)
  assert.deepEqual(back('/checks/new'), {
    to: '/checks',
    label: 'Back to site checks',
    search: scope,
  })
  assert.deepEqual(back('/checks/check-1/edit'), {
    to: '/checks/check-1',
    label: 'Back to site check',
    search: scope,
  })
  assert.deepEqual(back('/checks/status-pages/page-1'), {
    to: '/checks',
    label: 'Back to status pages',
    search: { ...scope, tab: 'status-pages' },
  })
  assert.equal(back('/checks'), null)
})

test('main navigation moves only the links that do not fit into More', () => {
  assert.equal(fittingLinks([50, 50, 50], 40, 10, 170), 3, 'a full row needs no menu')
  assert.equal(fittingLinks([50, 50, 50], 40, 10, 169), 2)
  assert.equal(fittingLinks([50, 50, 50], 40, 10, 159), 1)
  assert.equal(fittingLinks([50, 50, 50], 40, 10, 60), 0)
  assert.equal(fittingLinks([], 40, 10, 60), 0)
})
