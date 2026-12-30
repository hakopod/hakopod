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
  typeof value === 'string' && /^\d{4}-\d{2}-\d{2}$/.test(value) ? value : undefined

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
/** More days than this are drawn as weeks, or a bar is thinner than a pixel or two on a phone. */
const mostDailyBars = 92

/** The dates a custom range uses, also while the URL leaves one out. */
export const customDates = (search: SpendingSearch, now: Date) => ({
  from: search.from || localDay(midnight(localDay(now), -6)),
  to: search.to || localDay(now),
})

/** A year someone means, and not the 0002 of a date that is still being typed. */
export const plausibleDay = (day: string) =>
  dayExists(day) && Number(day.slice(0, 4)) >= 2020 && Number(day.slice(0, 4)) < 2100

const dayExists = (day: string) => localDay(midnight(day)) === day
const daysIn = (from: string, to: string) =>
  Math.round((midnight(to, 1).getTime() - midnight(from).getTime()) / 86400000)

/** What to ask the API for: calendar days of this browser's time zone, today included. */
export function spendingPeriod(search: SpendingSearch, now: Date) {
  const range = search.range || '30d'
  if (range === '24h')
    return {
      from: new Date(now.getTime() - 86400000).toISOString(),
      group: 'hour' as const,
    }
  if (range !== 'custom')
    return {
      from: midnight(localDay(now), 1 - parseInt(range, 10)).toISOString(),
      group: 'day' as const,
    }
  const { from, to } = customDates(search, now)
  const error = spendingDatesError(from, to)
  if (error) return { error }
  return {
    from: midnight(from).toISOString(),
    to: midnight(to, 1).toISOString(),
    // One bar says little; a single day is shown by the hour.
    group:
      from === to
        ? ('hour' as const)
        : daysIn(from, to) > mostDailyBars
          ? ('week' as const)
          : ('day' as const),
  }
}

/** A long range changes little in a minute, and takes the server longer to add up. */
export const spendingRefresh = (range = '30d') =>
  range === '24h' || range === '7d' ? 60000 : 5 * 60000

export function spendingDatesError(from: string, to: string) {
  if (!dayExists(from)) return `${from} is not a day in the calendar. Choose another first day.`
  if (!dayExists(to)) return `${to} is not a day in the calendar. Choose another last day.`
  if (from > to) return 'The first day must not be after the last day.'
  if (daysIn(from, to) > longestSpendingRange) return `Choose at most ${longestSpendingRange} days.`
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

/** The cost of one kind. When all its VMs lack a price it is not known, never zero. */
export function kindText(group: Group, kind: 'spot' | 'on_demand') {
  const amounts = group.amounts.filter((amount) => amount[`${kind}_micros`] > 0)
  if (amounts.length)
    return amounts.map((amount) => money(amount[`${kind}_micros`], amount.currency)).join(' + ')
  const spot = group.unpriced_spot_vms
  if ((kind === 'spot' ? spot : group.unpriced_vms - spot) > 0) return 'not known'
  return group.amounts.length ? money(0, group.amounts[0].currency) : 'none'
}

/** Spot and on-demand apart. */
export const splitText = (group: Group) =>
  group.amounts.length
    ? `Spot ${kindText(group, 'spot')}, on-demand ${kindText(group, 'on_demand')}`
    : undefined

/** An axis value with the digits its half needs, so $2 and not $2.00. */
export function axisLabel(value: number, top: number, currency?: string) {
  if (!currency) return `${value.toLocaleString('en-US')} h`
  if (!value) return money(0, currency).replace(/\.0+/, '')
  const half = top / 2 / 1_000_000
  const digits = [0, 2, 3, 4].find((n) => Math.abs(half - Number(half.toFixed(n))) < 1e-9) ?? 4
  return new Intl.NumberFormat('en-US', {
    style: 'currency',
    currency,
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  }).format(value / 1_000_000)
}

/** A round number at or above the largest bar, for an axis marked at 0, half and full. */
export function axisTop(largest: number) {
  if (largest <= 0) return 1
  const unit = 10 ** Math.floor(Math.log10(largest))
  return unit * ([1, 2, 4, 5, 10].find((step) => step * unit >= largest) || 10)
}

export const groupName = { hour: 'Hour', day: 'Day', week: 'Week' }

/** Whether a range needs its years said. */
export const crossesYears = (buckets: SpendingBucket[]) =>
  buckets.length > 0 &&
  new Date(buckets[0].start).getFullYear() !==
    new Date(buckets[buckets.length - 1].start).getFullYear()

export function bucketLabel(
  bucket: SpendingBucket,
  group: Spending['group'],
  { short = false, year = false } = {},
) {
  const start = new Date(bucket.start)
  const date = {
    month: short ? 'short' : 'long',
    day: 'numeric',
    year: year ? 'numeric' : undefined,
  } as const
  if (group === 'week' && !short)
    // The first and last week can be shorter. The end itself is not included.
    return new Intl.DateTimeFormat('en-US', date).formatRange(
      start,
      new Date(Math.max(start.getTime(), Date.parse(bucket.end) - 1)),
    )
  if (group !== 'hour') return start.toLocaleDateString('en-US', date)
  const time = { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' } as const
  return short
    ? start.toLocaleTimeString('en-US', time)
    : start.toLocaleString('en-US', { ...date, ...time })
}

/** A day before counting began is unknown, which is not the same as free. */
export function bucketSentence(
  bucket: SpendingBucket,
  group: Spending['group'],
  countingSince = bucket.start,
  year = false,
) {
  const label = bucketLabel(bucket, group, { year })
  if (Date.parse(bucket.end) <= Date.parse(countingSince)) return `${label}: not recorded`
  if (!bucket.vms && !bucket.amounts.length) return `${label}: no VMs`
  const priced = bucket.amounts.length > 0
  return `${label}: ${[
    priced
      ? `${costText(bucket)} (spot ${kindText(bucket, 'spot')}, on-demand ${kindText(bucket, 'on_demand')})`
      : 'cost not known',
    counted(bucket.vms, 'VM'),
    hoursText(bucket.vm_seconds, 'VM '),
    priced && bucket.unpriced_vms > 0 && `${counted(bucket.unpriced_vms, 'VM')} without a price`,
  ]
    .filter(Boolean)
    .join(', ')}`
}

export const hoursText = (seconds: number, unit = '') =>
  `${vmHours(seconds)} ${unit}${vmHours(seconds) === '1' ? 'hour' : 'hours'}`

const cloudNames: Record<string, string> = { aws: 'AWS', gcp: 'Google Cloud', azure: 'Azure' }

const why: Record<Spending['unpriced'][number]['reason'], string> = {
  pending: 'the price is not read yet. Hakopod fills it in later.',
  denied: "the capacity's role may not read this price. Hakopod tries again every hour.",
  unlisted: 'the cloud lists no single price for them. Hakopod looks again every hour.',
  failed: 'the last try to read the price failed. Hakopod keeps trying.',
  no_capacity: 'no capacity of that cloud and region is left to read the price with.',
  expired:
    'the price can no longer be read, because they ran over 89 days ago or their zone was never seen.',
  unsupported: 'Hakopod does not read prices of this cloud.',
}

/** Why some VMs have no price, and what would change that. */
export function unpricedReasons(rows: Spending['unpriced']) {
  return rows.map(({ cloud, lifecycle, reason, vms, vm_seconds }) => {
    const spot = lifecycle === 'spot'
    const what = `${counted(vms, `${cloudNames[cloud] || cloud} ${spot ? 'spot' : 'on-demand'} VM`)} (${hoursText(vm_seconds)})`
    if (reason === 'denied' && cloud === 'aws')
      return spot
        ? `${what}: the capacity's role needs the ec2:DescribeSpotPriceHistory permission.`
        : `${what}: the capacity's role needs the optional pricing:GetProducts permission.`
    return `${what}: ${why[reason]}`
  })
}
