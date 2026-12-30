import type { components } from './api.generated'

export type Spending = components['schemas']['ActionsSpending']
export type SpendingBucket = components['schemas']['ActionsSpendingBucket']
export type SpendingRow = components['schemas']['ActionsSpendingRow']
type Amount = components['schemas']['ActionsSpendingAmount']
type Group = Omit<SpendingBucket, 'start' | 'end'>

export const spendingRanges = [
  { value: '24h', label: 'Last 24 hours' },
  { value: '7d', label: 'Last 7 days' },
  { value: '30d', label: 'Last 30 days' },
  { value: '90d', label: 'Last 90 days' },
  { value: 'custom', label: 'Custom dates' },
]
/** The view's filters, as they are kept in the URL. */
export type SpendingSearch = { range?: string; from?: string; to?: string; pool?: string }

const calendarDay = (value: unknown) =>
  typeof value === 'string' &&
  /^\d{4}-\d{2}-\d{2}$/.test(value) &&
  !Number.isNaN(Date.parse(`${value}T00:00:00Z`))
    ? value
    : undefined

export function spendingSearch(search: Record<string, unknown>): SpendingSearch {
  return {
    range: spendingRanges.some(({ value }) => value === search.range)
      ? (search.range as string)
      : undefined,
    from: calendarDay(search.from),
    to: calendarDay(search.to),
    pool: typeof search.pool === 'string' ? search.pool.slice(0, 63) : undefined,
  }
}

/** The local calendar day of a moment, as a date field holds it. */
export const localDay = (at: Date) =>
  [at.getFullYear(), at.getMonth() + 1, at.getDate()]
    .map((part) => String(part).padStart(2, '0'))
    .join('-')
const midnight = (day: string, offset = 0) => {
  const [year, month, date] = day.split('-').map(Number)
  return new Date(year, month - 1, date + offset)
}

export const longestSpendingRange = 400

/** What to ask the API for: calendar days of this browser's time zone, today included. */
export function spendingPeriod(search: SpendingSearch, now: Date) {
  const range = search.range || '30d'
  if (range === '24h')
    return {
      from: new Date(now.getTime() - 86400000).toISOString(),
      group: 'hour' as const,
    }
  const today = localDay(now)
  if (range !== 'custom')
    return {
      from: midnight(today, 1 - parseInt(range, 10)).toISOString(),
      group: 'day' as const,
    }
  const from = search.from || localDay(midnight(today, -6))
  const to = search.to || today
  const error = spendingDatesError(from, to)
  if (error) return { error }
  return {
    from: midnight(from).toISOString(),
    to: midnight(to, 1).toISOString(),
    // One bar says little; a single day is shown by the hour.
    group: from === to ? ('hour' as const) : ('day' as const),
  }
}

export function spendingDatesError(from: string, to: string) {
  if (from > to) return 'The first day must not be after the last day.'
  const days = Math.round((midnight(to, 1).getTime() - midnight(from).getTime()) / 86400000)
  if (days > longestSpendingRange) return `Choose at most ${longestSpendingRange} days.`
}

/** Runner jobs cost cents, so small amounts keep the digits that matter. */
export function money(micros: number, currency: string) {
  const value = micros / 1_000_000
  const digits = value !== 0 && Math.abs(value) < 0.1 ? 4 : 2
  return new Intl.NumberFormat('en-US', {
    style: 'currency',
    currency,
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  }).format(value)
}
export function vmHours(seconds: number) {
  const hours = seconds / 3600
  return new Intl.NumberFormat('en-US', {
    maximumFractionDigits: hours !== 0 && hours < 0.1 ? 3 : 1,
  }).format(hours)
}
export const counted = (count: number, one: string, many = `${one}s`) =>
  `${count.toLocaleString('en-US')} ${count === 1 ? one : many}`

export const amountIn = (group: Group, currency: string): Amount | undefined =>
  group.amounts.find((amount) => amount.currency === currency)

/** Every currency side by side; an unknown price is said and never shown as zero. */
export function costText(group: Group) {
  if (!group.vms && !group.amounts.length) return 'None'
  if (!group.amounts.length) return 'Not known'
  return group.amounts
    .map(({ amount_micros, currency }) => money(amount_micros, currency))
    .join(' + ')
}

/** A round number at or above the largest bar, for an axis marked at 0, half and full. */
export function axisTop(largest: number) {
  if (largest <= 0) return 1
  const unit = 10 ** Math.floor(Math.log10(largest))
  return unit * ([1, 2, 4, 5, 10].find((step) => step * unit >= largest) || 10)
}

export function bucketLabel(bucket: SpendingBucket, group: Spending['group'], short = false) {
  const start = new Date(bucket.start)
  if (group === 'day')
    return start.toLocaleDateString('en-US', {
      month: short ? 'short' : 'long',
      day: 'numeric',
    })
  const time = { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' } as const
  return short
    ? start.toLocaleTimeString('en-US', time)
    : start.toLocaleString('en-US', { month: 'long', day: 'numeric', ...time })
}

/** A day before counting began is unknown, which is not the same as free. */
export function bucketSentence(
  bucket: SpendingBucket,
  group: Spending['group'],
  countingSince = bucket.start,
) {
  const label = bucketLabel(bucket, group)
  if (Date.parse(bucket.end) <= Date.parse(countingSince)) return `${label}: not recorded`
  if (!bucket.vms && !bucket.amounts.length) return `${label}: no VMs`
  const amounts = bucket.amounts.map(
    ({ currency, amount_micros, spot_micros, on_demand_micros }) =>
      `${money(amount_micros, currency)} (spot ${money(spot_micros, currency)}, on-demand ${money(on_demand_micros, currency)})`,
  )
  return `${label}: ${[
    amounts.join(' + ') || 'cost not known',
    counted(bucket.vms, 'VM'),
    `${vmHours(bucket.vm_seconds)} VM hours`,
    amounts.length > 0 &&
      bucket.unpriced_vms > 0 &&
      `${counted(bucket.unpriced_vms, 'VM')} without a price`,
  ]
    .filter(Boolean)
    .join(', ')}`
}

const cloudNames: Record<string, string> = { aws: 'AWS', gcp: 'Google Cloud', azure: 'Azure' }

/** Why some VMs have no price, and what would change that. */
export function unpricedReasons(rows: Spending['unpriced']) {
  return rows.map(({ cloud, lifecycle, vms, vm_seconds }) => {
    const spot = lifecycle === 'spot'
    const what = `${counted(vms, `${cloudNames[cloud] || cloud} ${spot ? 'spot' : 'on-demand'} VM`)} (${vmHours(vm_seconds)} hours)`
    if (cloud === 'gcp') return `${what}: Hakopod does not read Google Cloud prices.`
    if (cloud === 'aws' && !spot)
      return `${what}: the capacity's role needs the optional pricing:GetProducts permission.`
    return `${what}: the price is not read yet. Hakopod keeps trying.`
  })
}
