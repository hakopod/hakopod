import assert from 'node:assert/strict'
import test from 'node:test'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  axisLabel,
  axisTop,
  bucketSentence,
  costText,
  localDay,
  money,
  plausibleDay,
  spendingPeriod,
  spendingRefresh,
  spendingSearch,
  splitText,
  unpricedReasons,
  vmHours,
  type Spending,
} from '../lib/spending'
import { ApplicationSpending, SpendingReport, spendingKey } from './application-spending'
import { actionsUsageQuery, managedActionsQuery } from './managed-actions-status'

const render = (node: ReactNode) => renderToStaticMarkup(node)
const plain = (html: string) => html.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ')

const usd = (spot: number, other = 0, saved = 0, savedVMs = 0) => ({
  currency: 'USD',
  amount_micros: spot + other,
  spot_micros: spot,
  on_demand_micros: other,
  saved_micros: saved,
  saved_vms: savedVMs,
})
const group = (patch: Partial<Spending['totals']> = {}): Spending['totals'] => ({
  amounts: [],
  vm_seconds: 0,
  vms: 0,
  interrupted_vms: 0,
  unpriced_vms: 0,
  unpriced_spot_vms: 0,
  unpriced_seconds: 0,
  ...patch,
})
const bucket = (day: number, patch: Partial<Spending['totals']> = {}) => ({
  // Noon keeps the calendar day the same in every time zone the tests run in.
  start: `2026-03-${String(day).padStart(2, '0')}T12:00:00Z`,
  end: `2026-03-${String(day + 1).padStart(2, '0')}T12:00:00Z`,
  ...group(patch),
})
const spending = (patch: Partial<Spending> = {}): Spending => ({
  from: '2026-03-01T12:00:00Z',
  to: '2026-03-04T12:00:00Z',
  time_zone: 'Europe/Berlin',
  group: 'day',
  counting_since: '2026-01-15T12:00:00Z',
  services: ['linux'],
  has_usage: true,
  totals: group({
    amounts: [usd(3_200_000, 800_000, 6_000_000, 40)],
    vm_seconds: 180000,
    vms: 50,
    interrupted_vms: 3,
  }),
  buckets: [
    bucket(1, { amounts: [usd(3_200_000)], vm_seconds: 144000, vms: 40 }),
    bucket(2),
    bucket(3, { amounts: [usd(0, 800_000)], vm_seconds: 36000, vms: 10 }),
  ],
  by_service: [
    {
      name: 'linux',
      ...group({ amounts: [usd(3_200_000, 800_000)], vm_seconds: 180000, vms: 50 }),
    },
  ],
  by_instance_type: [],
  by_repository: [{ name: '', ...group({ amounts: [usd(1)], vms: 1 }) }],
  unpriced: [],
  truncated: false,
  ...patch,
})

test('spending filters come from the URL and nothing else does', () => {
  assert.deepEqual(
    spendingSearch({ range: '90d', from: '2026-03-01', to: 'soon', pool: 'linux' }),
    {
      range: '90d',
      from: '2026-03-01',
      to: undefined,
      pool: 'linux',
    },
  )
  assert.equal(spendingSearch({ range: 'forever', from: '2026-13-40' }).range, undefined)
  assert.equal(spendingSearch({ from: 'junk' }).from, undefined)
})

test('a period is whole local days, and hours for a day or less', () => {
  const now = new Date(2026, 3, 2, 9, 30)
  const days = (value: string) => localDay(new Date(value))
  const month = spendingPeriod({}, now)
  assert.equal(days(month.from!), '2026-03-04')
  assert.equal(new Date(month.from!).getHours(), 0)
  assert.equal(month.group, 'day')
  assert.equal(days(spendingPeriod({ range: '7d' }, now).from!), '2026-03-27')
  const day = spendingPeriod({ range: '24h' }, now)
  assert.equal(now.getTime() - Date.parse(day.from!), 86400000)
  assert.equal(day.group, 'hour')
  const one = spendingPeriod({ range: 'custom', from: '2026-03-10', to: '2026-03-10' }, now)
  assert.equal(one.group, 'hour')
  assert.deepEqual([days(one.from!), days(one.to!)], ['2026-03-10', '2026-03-11'])
  assert.match(
    spendingPeriod({ range: 'custom', from: '2026-03-11', to: '2026-03-10' }, now).error!,
    /first day/,
  )
  assert.match(
    spendingPeriod({ range: 'custom', from: '2024-01-01', to: '2026-03-10' }, now).error!,
    /400 days/,
  )
  assert.equal(
    spendingPeriod({ range: 'custom', from: '2025-02-04', to: '2026-03-10' }, now).error,
    undefined,
  )
})

test('money keeps small amounts and never adds currencies or invents a zero', () => {
  assert.equal(money(4_000_000, 'USD'), '$4.00')
  assert.equal(money(3_100, 'USD'), '$0.0031')
  assert.equal(money(0, 'USD'), '$0.00')
  assert.equal(
    costText(
      group({
        amounts: [{ ...usd(1), currency: 'EUR', amount_micros: 1_500_000 }, usd(2_000_000)],
        vms: 2,
      }),
    ),
    '€1.50 + $2.00',
  )
  assert.equal(costText(group({ vms: 2, unpriced_vms: 2 })), 'Not known')
  assert.equal(costText(group()), 'None')
  assert.equal(vmHours(60), '0.017')
  assert.deepEqual(
    [axisTop(0), axisTop(3_200_000), axisTop(0.7), axisTop(10)],
    [1, 4_000_000, 1, 10],
  )
})

test('the report shows the total, the split, the saving and what is left out', () => {
  const html = render(<SpendingReport data={spending()} />)
  const words = plain(html)
  for (const text of [
    'Estimated compute cost $4.00',
    'Saved by using spot $6.00 Against on-demand prices, for 40 VMs',
    'VM hours 50',
    'VMs 50 3 interrupted',
    'Counting began on January 15, 2026',
    'Your cloud bill is the authority',
    'data transfer',
    'Not known',
  ])
    assert.ok(words.includes(text), text)
  // The chart is one tab stop, and each bar says its figures.
  assert.equal(html.match(/tabindex="0"/gi)?.length, 1)
  assert.ok(
    html.includes('aria-label="March 1: $3.20 (spot $3.20, on-demand $0.00), 40 VMs, 40 VM hours"'),
  )
  assert.ok(html.includes('aria-label="March 2: no VMs"'))
  assert.ok(html.includes('Show every day as a table'))
  assert.ok(!words.includes('no known price'))
})

test('unpriced VMs are named, with the reason, and never cost zero', () => {
  const data = spending({
    totals: group({
      amounts: [usd(2_000_000)],
      vm_seconds: 7200,
      vms: 5,
      unpriced_vms: 3,
      unpriced_spot_vms: 1,
      unpriced_seconds: 3600,
    }),
    unpriced: [
      { cloud: 'aws', lifecycle: 'on-demand', reason: 'denied', vms: 2, vm_seconds: 1800 },
      { cloud: 'gcp', lifecycle: 'spot', reason: 'unsupported', vms: 1, vm_seconds: 1800 },
    ],
  })
  const words = plain(render(<SpendingReport data={data} />))
  assert.ok(words.includes('Without 3 VMs that have no known price'))
  assert.ok(
    words.includes('3 VMs (1 VM hour) have no known price and are missing from every amount.'),
    words,
  )
  assert.ok(words.includes('pricing:GetProducts'))
  assert.ok(words.includes('Hakopod does not read prices of this cloud'))
  assert.ok(!words.includes('Saved by using spot'))
  // No price at all: the chart falls back to hours.
  const none = group({ vm_seconds: 3600, vms: 1, unpriced_vms: 1, unpriced_seconds: 3600 })
  const hours = plain(
    render(
      <SpendingReport
        data={spending({
          totals: none,
          buckets: [bucket(1, none)],
          by_service: [],
          by_repository: [],
        })}
      />,
    ),
  )
  assert.ok(hours.includes('Estimated compute cost Not known') && hours.includes('VM hours by day'))
  assert.ok(!hours.includes('$'))
  assert.equal(bucketSentence(bucket(1, none), 'day'), 'March 1: cost not known, 1 VM, 1 VM hour')
})

test('two currencies get two charts', () => {
  const amounts = [{ ...usd(1_000_000), currency: 'EUR' }, usd(2_000_000)]
  const words = plain(
    render(<SpendingReport data={spending({ totals: group({ amounts, vms: 2 }) })} />),
  )
  assert.ok(
    words.includes('€1.00 + $2.00') &&
      words.includes('Cost by day in EUR') &&
      words.includes('Cost by day in USD'),
  )
})

test('an empty period says whether counting is new', () => {
  const empty = { totals: group(), buckets: [bucket(1)] }
  assert.ok(
    plain(
      render(
        <SpendingReport data={spending({ ...empty, counting_since: '2026-03-02T12:00:00Z' })} />,
      ),
    ).includes('Spending before March 2, 2026 was not recorded. Choose another period.'),
  )
  assert.ok(
    plain(render(<SpendingReport data={spending(empty)} />)).includes('No VMs in this period'),
  )
})

test('an application that never used a VM is not sent to another period', () => {
  const never = spending({ totals: group(), buckets: [bucket(1)], has_usage: false })
  const words = plain(render(<SpendingReport data={never} />))
  assert.ok(words.includes('Nothing counted yet') && words.includes('The next VM will appear here'))
  assert.ok(!words.includes('another period'))
})

test('each missing price says what is true about it', () => {
  const why = (cloud: string, lifecycle: string, reason: Spending['unpriced'][number]['reason']) =>
    unpricedReasons([{ cloud, lifecycle, reason, vms: 1, vm_seconds: 60 }])[0]
  assert.match(why('aws', 'on-demand', 'denied'), /pricing:GetProducts/)
  assert.match(why('aws', 'spot', 'denied'), /DescribeSpotPriceHistory/)
  // Not read yet: no permission is to blame.
  assert.doesNotMatch(why('aws', 'on-demand', 'pending'), /permission/)
  assert.match(why('azure', 'spot', 'failed'), /keeps trying/)
  for (const reason of ['expired', 'no_capacity', 'unsupported'] as const)
    assert.doesNotMatch(why('aws', 'spot', reason), /trying|again|later/)
})

test('a date can be typed: only a whole date with a real year is used', () => {
  // What a browser reports while 12/10/2026 is typed.
  const typed = ['', '0002-12-10', '0020-12-10', '0202-12-10', '2026-12-10']
  assert.deepEqual(typed.filter(plausibleDay), ['2026-12-10'])
  assert.ok(!plausibleDay('2026-02-31'))
})

const dates = (search: { from?: string; to?: string }) =>
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ApplicationSpending
        applicationId="app"
        search={{ range: 'custom', ...search }}
        onSearch={() => {}}
      />
    </QueryClientProvider>,
  )

test('the date fields show the dates in use, and an error is tied to them', () => {
  const today = localDay(new Date())
  assert.ok(dates({}).includes(`value="${today}"`), 'a missing last day shows today')
  const html = dates({ from: '2026-02-31', to: '2026-03-10' })
  assert.ok(plain(html).includes('2026-02-31 is not a day in the calendar'))
  const id = html.match(/id="([^"]+)" role="alert"/)?.[1]
  assert.equal(html.split(`aria-describedby="${id}"`).length, 3)
  assert.equal(html.match(/aria-invalid="true"/g)?.length, 2)
  assert.ok(!dates({}).includes('aria-invalid'))
})

test('a long range is drawn as weeks and always fits', () => {
  const now = new Date(2026, 11, 30, 9)
  const by = (from: string, to: string) => spendingPeriod({ range: 'custom', from, to }, now).group
  assert.equal(spendingPeriod({ range: '90d' }, now).group, 'day')
  assert.equal(by('2026-09-30', '2026-12-30'), 'day')
  assert.equal(by('2026-09-01', '2026-12-30'), 'week')
  const data = spending({
    group: 'week',
    counting_since: '2025-11-01T12:00:00Z',
    buckets: Array.from({ length: 57 }, (_, week) => ({
      ...group({ amounts: [usd(1_000_000)], vm_seconds: 3600, vms: 1 }),
      start: new Date(2025, 11, 1 + week * 7).toISOString(),
      end: new Date(2025, 11, 8 + week * 7).toISOString(),
    })),
  })
  const html = render(<SpendingReport data={data} />)
  assert.ok(plain(html).includes('Cost by week') && html.includes('Show every week as a table'))
  // Nothing may widen the chart past the page; the range crosses a year, so years are said.
  assert.ok(!html.includes('min-width') && !html.includes('overflow-x-auto'))
  assert.match(html, /aria-label="December 1\s–\s7, 2025: \$1\.00/)
  assert.ok(plain(html).includes('Dec 1, 2025'))
})

test('the headline splits spot from on-demand', () => {
  const split = (amounts: Spending['totals']['amounts'], unpriced_vms = 0, unpriced_spot_vms = 0) =>
    splitText(group({ amounts, vms: 9, unpriced_vms, unpriced_spot_vms }))
  assert.ok(
    plain(render(<SpendingReport data={spending()} />)).includes(
      '$4.00 Spot $3.20, on-demand $0.80',
    ),
  )
  assert.equal(split([usd(2_000_000)]), 'Spot $2.00, on-demand $0.00')
  assert.equal(split([usd(2_000_000)], 2), 'Spot $2.00, on-demand not known')
  assert.equal(split([usd(0, 2_000_000)], 2, 2), 'Spot not known, on-demand $2.00')
  assert.equal(split([usd(2_000_000)], 2, 2), 'Spot $2.00, on-demand $0.00')
  assert.equal(
    split([{ ...usd(1_000_000), currency: 'EUR' }, usd(2_000_000, 500_000)]),
    'Spot €1.00 + $2.00, on-demand $0.50',
  )
  assert.equal(split([]), undefined)
})

test('days without a price are marked in the chart', () => {
  const stub = 'bg-[var(--muted)] forced-color-adjust-none'
  const report = (unpriced: number, amounts = [usd(3_200_000)]) =>
    render(
      <SpendingReport
        data={spending({
          buckets: [bucket(1, { amounts, vms: 4, unpriced_vms: unpriced }), bucket(2)],
        })}
      />,
    )
  assert.ok(!report(0).includes(stub) && !plain(report(0)).includes('No price'))
  // Wholly and partly without a price; the day without VMs stays empty.
  for (const html of [report(4, []), report(1)]) {
    assert.equal(html.split(stub).length, 2)
    assert.ok(plain(html).includes('No price'))
  }
})

test('a failed refresh keeps the figures and offers a retry', () => {
  const page = (data?: Spending) => {
    const queries = new QueryClient()
    const queryKey = spendingKey('app', {})
    if (data) queries.setQueryData(queryKey, data)
    queries
      .getQueryCache()
      .build(queries, { queryKey })
      .setState({ status: 'error', error: new Error('no answer'), errorUpdatedAt: Date.now() })
    return plain(
      render(
        <QueryClientProvider client={queries}>
          <ApplicationSpending applicationId="app" search={{}} onSearch={() => {}} />
        </QueryClientProvider>,
      ),
    )
  }
  const kept = page(spending())
  assert.ok(kept.includes('Could not refresh') && kept.includes('Retry'))
  assert.ok(kept.includes('Estimated compute cost $4.00') && !kept.includes('no answer'))
  assert.ok(!page().includes('Could not refresh') && !page().includes('Estimated compute cost'))
})

test('the page asks once whether there are VMs, and long ranges refresh less often', () => {
  const usage = actionsUsageQuery('app')
  assert.equal(usage.refetchInterval, false)
  assert.equal(usage.staleTime, Infinity)
  // The Overview's own query fills the same entry.
  assert.deepEqual(usage.queryKey, managedActionsQuery('app').queryKey)
  assert.equal(spendingRefresh('24h'), 60000)
  assert.equal(spendingRefresh('90d'), 300000)
})

test('axis values carry no needless zeros', () => {
  const axis = (top: number) => [top, top / 2, 0].map((value) => axisLabel(value, top, 'USD'))
  assert.deepEqual(axis(2_000_000), ['$2', '$1', '$0'])
  assert.deepEqual(axis(1_000_000), ['$1.00', '$0.50', '$0'])
  assert.deepEqual(axis(50_000), ['$0.050', '$0.025', '$0'])
})

test('impossible dates are explained beside the date fields', () => {
  const html = render(
    <QueryClientProvider client={new QueryClient()}>
      <ApplicationSpending
        applicationId="app"
        search={{ range: 'custom', from: '2026-03-11', to: '2026-03-10' }}
        onSearch={() => {}}
      />
    </QueryClientProvider>,
  )
  assert.match(html, /role="alert"[^>]*>The first day must not be after the last day/)
  assert.ok(html.includes('First day</label>') && html.includes('Last day</label>'))
})

test('a day says which kind has no known price, in its line and in the table', () => {
  const day = (amount: ReturnType<typeof usd>, spot: number) =>
    bucketSentence(
      bucket(1, {
        amounts: [amount],
        vm_seconds: 7200,
        vms: 2,
        unpriced_vms: 1,
        unpriced_spot_vms: spot,
      }),
      'day',
    )
  assert.ok(day(usd(2_000_000), 0).includes('$2.00 (spot $2.00, on-demand not known)'))
  assert.ok(day(usd(0, 2_000_000), 1).includes('$2.00 (spot not known, on-demand $2.00)'))
})
