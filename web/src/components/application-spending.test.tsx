import assert from 'node:assert/strict'
import test from 'node:test'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  axisTop,
  bucketSentence,
  costText,
  localDay,
  money,
  spendingPeriod,
  spendingSearch,
  unpricedReasons,
  vmHours,
  type Spending,
} from '../lib/spending'
import { ApplicationSpending, SpendingReport } from './application-spending'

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
  assert.equal(spendingSearch({ from: '2026-13-40' }).from, undefined)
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
      unpriced_seconds: 3600,
    }),
    unpriced: [
      { cloud: 'aws', lifecycle: 'on-demand', vms: 2, vm_seconds: 1800 },
      { cloud: 'gcp', lifecycle: 'spot', vms: 1, vm_seconds: 1800 },
    ],
  })
  const words = plain(render(<SpendingReport data={data} />))
  assert.ok(words.includes('Without 3 VMs that have no known price'))
  assert.ok(
    words.includes('3 VMs (1 VM hours) have no known price and are missing from every amount.'),
    words,
  )
  assert.ok(words.includes('pricing:GetProducts'))
  assert.ok(words.includes('Hakopod does not read Google Cloud prices'))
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
  assert.equal(bucketSentence(bucket(1, none), 'day'), 'March 1: cost not known, 1 VM, 1 VM hours')
  assert.match(
    unpricedReasons([{ cloud: 'azure', lifecycle: 'spot', vms: 1, vm_seconds: 60 }])[0],
    /keeps trying/,
  )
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
    ).includes('Counting began on March 2, 2026 and starts with the next VM'),
  )
  assert.ok(
    plain(render(<SpendingReport data={spending(empty)} />)).includes('No VMs in this period'),
  )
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
  assert.ok(html.includes('aria-label="First day"') && html.includes('aria-label="Last day"'))
})
