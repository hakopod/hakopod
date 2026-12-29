import { useQuery } from '@tanstack/react-query'
import type { components } from './api.generated'
import { APIError, message } from './api'
import { client, unwrap } from './client'
import { canAccess } from './scope'
import type { Identity } from './types'

export type SiteCheck = components['schemas']['SiteCheck']
export type SiteCheckDay = components['schemas']['SiteCheckDay']
export type SiteCheckTestResult = components['schemas']['SiteCheckTestResult']
export type StatusPage = components['schemas']['StatusPage']
export type StatusPageCheck = components['schemas']['StatusPageCheck']
export type CheckKind = SiteCheck['kind']
export type CheckScope = { project: string; environment: string }

const text = (value: unknown) => (typeof value === 'string' ? value : '')
export const checkSearch = (
  search: Record<string, unknown>,
): CheckScope & { tab?: 'status-pages' } => ({
  project: text(search.project),
  environment: text(search.environment),
  tab: search.tab === 'status-pages' ? 'status-pages' : undefined,
})
export const newCheckSearch = (
  search: Record<string, unknown>,
): { kind?: CheckKind; url?: string } => ({
  kind: search.kind === 'job' || search.kind === 'http' ? search.kind : undefined,
  url: checkAddressProblem(text(search.url)) ? undefined : text(search.url).trim(),
})

export const canManageChecks = (identity: Identity, project: string) =>
  !identity.application && canAccess(identity, project, 'deployments:write')

const polled = { refetchInterval: 30000, refetchIntervalInBackground: false, gcTime: 0 } as const

export function useSiteChecks({ project, environment }: CheckScope, enabled = true) {
  return useQuery({
    queryKey: ['site-checks', project, environment],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/site-checks', { signal, params: { query: { project, environment } } })),
    enabled: enabled && Boolean(project && environment),
    ...polled,
  })
}
export function useSiteCheck(id?: string) {
  return useQuery({
    queryKey: ['site-check', id],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/site-checks/{id}', { signal, params: { path: { id: id! } } })),
    enabled: Boolean(id),
    ...polled,
  })
}
export function useStatusPages({ project, environment }: CheckScope, enabled = true) {
  return useQuery({
    queryKey: ['status-pages', project, environment],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/status-pages', { signal, params: { query: { project, environment } } })),
    enabled: enabled && Boolean(project && environment),
    ...polled,
  })
}
export function useStatusPage(id?: string) {
  return useQuery({
    queryKey: ['status-page', id],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/status-pages/{id}', { signal, params: { path: { id: id! } } })),
    enabled: Boolean(id),
    gcTime: 0,
  })
}

// ---- Words ----

export const checkStates = {
  down: { label: 'Down', tone: 'error' },
  stale: { label: 'No recent result', tone: 'warning' },
  pending: { label: 'Waiting for a result', tone: 'neutral' },
  up: { label: 'Working', tone: 'success' },
  paused: { label: 'Paused', tone: 'neutral' },
} as const
const order = Object.keys(checkStates) as SiteCheck['status'][]

const counted = {
  down: 'down',
  stale: 'without a recent result',
  pending: 'waiting',
  up: 'working',
  paused: 'paused',
}
/** Every state that occurs, in list order, so the counts add up to the total. */
export const stateCounts = (checks: SiteCheck[]) =>
  order.flatMap((status) => {
    const count = checks.filter((item) => item.status === status).length
    return count ? [`${count} ${counted[status]}`] : []
  })

/** Checks that are down come first, then those whose state cannot be trusted. */
export const downFirst = (checks: SiteCheck[]) =>
  [...checks].sort(
    (a, b) => order.indexOf(a.status) - order.indexOf(b.status) || a.name.localeCompare(b.name),
  )

const units = [
  ['week', 604800],
  ['day', 86400],
  ['hour', 3600],
  ['minute', 60],
  ['second', 1],
] as const
export type Unit = (typeof units)[number][0]
export const unitSeconds = Object.fromEntries(units) as Record<Unit, number>

/** Splits seconds into the largest unit that fits exactly, as a form shows it. */
export function splitSeconds(seconds: number): { amount: string; unit: Unit } {
  const [unit, size] = units.find(([, size]) => seconds % size === 0) || units[4]
  return { amount: String(seconds / size), unit }
}
export function lengthOf(seconds: number) {
  const { amount, unit } = splitSeconds(seconds)
  return `${amount} ${unit}${amount === '1' ? '' : 's'}`
}
export const every = (seconds: number) => `every ${lengthOf(seconds).replace(/^1 /, '')}`

export const watches = (check: SiteCheck) =>
  check.kind === 'http' ? check.url : `Job, ${every(check.period_seconds)}`

const largest = (seconds: number) => {
  const [unit, size] = units.slice(1).find(([, size]) => seconds >= size) || units[3]
  const amount = Math.floor(seconds / size)
  return `${amount} ${unit}${amount === 1 ? '' : 's'}`
}
export function ago(date: string, now = Date.now()) {
  const seconds = (now - Date.parse(date)) / 1000
  return seconds < 60 ? 'less than a minute ago' : `${largest(seconds)} ago`
}
export function ahead(date: string, now = Date.now()) {
  const seconds = (Date.parse(date) - now) / 1000
  return seconds <= 0
    ? 'due now'
    : seconds < 60
      ? 'in less than a minute'
      : `in ${largest(seconds)}`
}
export function outageLength(start: string, end: string | null, now = Date.now()) {
  const seconds = ((end ? Date.parse(end) : now) - Date.parse(start)) / 1000
  const minutes = Math.max(0, Math.floor(seconds / 60))
  if (minutes < 1) return 'less than a minute'
  const [days, hours] = [Math.floor(minutes / 1440), Math.floor((minutes % 1440) / 60)]
  const part = (value: number, unit: string) => value && `${value} ${unit}${value === 1 ? '' : 's'}`
  return [part(days, 'day'), part(hours, 'hour'), !days && part(minutes % 60, 'minute')]
    .filter(Boolean)
    .join(' ')
}

export function lastLook(check: SiteCheck, now = Date.now()) {
  if (!check.last_checked_at) return check.kind === 'job' ? 'No call yet' : 'Not looked at yet'
  const latency = check.kind === 'http' && check.last_latency_ms > 0
  return `${ago(check.last_checked_at, now)}${latency ? `, ${check.last_latency_ms} ms` : ''}`
}
export const failing = (check: SiteCheck) =>
  check.status === 'down' ||
  (['up', 'pending'].includes(check.status) && check.consecutive_failures > 0)

/** Never rounds a share with failures up to 100%. */
export const share = (value: number | null) =>
  value === null ? 'Not measured yet' : `${Math.floor(value * 100 + 1e-6) / 100}%`
/** A site is measured by watched time, a job by the calls it owed. */
export const shareSentence = (kind: CheckKind, value: number | null) =>
  value === null
    ? share(value)
    : kind === 'job'
      ? `${share(value)} of expected calls arrived`
      : `Worked ${share(value)} of the time`

const sentence = (text: string) => text.trim().replace(/([^.!?])$/, '$1.')

/** What the current state means, in plain words. */
export function stateSentence(check: SiteCheck) {
  const job = check.kind === 'job'
  if (check.status !== 'down' && failing(check))
    return `The last ${job ? 'call' : 'look'} failed. ${sentence(check.last_error)}${job ? '' : ` The site counts as down after ${check.failures_to_alarm} failures in a row.`}`.trim()
  switch (check.status) {
    case 'down':
      return (
        check.last_error ||
        (job ? 'The job did not call in time.' : 'The site did not answer as expected.')
      )
    case 'stale':
      return 'There is no recent result, so the last known state is not shown as current.'
    case 'pending':
      if (check.last_checked_at)
        return job
          ? 'The job has not called since this check was resumed. It counts as late if the next call does not arrive in time.'
          : 'The next look has not finished yet.'
      return job
        ? 'The job has not called its address yet. Nothing counts as late before the first call.'
        : 'The first look has not finished yet.'
    case 'paused':
      return `${job ? 'Missed calls are ignored' : 'The site is not looked at'} and no alarm is raised until you resume it.`
    case 'up':
      return job ? 'The job calls on time.' : 'The site answers as expected.'
  }
}

const day = (value: string) =>
  new Date(value).toLocaleDateString('en-US', { month: 'long', day: 'numeric', year: 'numeric' })
export function testSentence(result: SiteCheckTestResult) {
  const answered = result.status_code
    ? `It answered ${result.status_code} in ${result.latency_ms} ms.`
    : ''
  return [
    result.ok ? 'The site works.' : 'The site does not work.',
    result.ok ? answered : sentence(result.error) || answered,
    result.certificate_expires_at &&
      `Its certificate ${Date.parse(result.certificate_expires_at) > Date.now() ? 'ends' : 'ended'} on ${day(result.certificate_expires_at)}.`,
  ]
    .filter(Boolean)
    .join(' ')
}

// ---- Form ----

export function checkAddressProblem(value: string) {
  const address = value.trim()
  if (!address) return 'Enter the address to look at.'
  if (address.length > 2048) return 'Use an address of at most 2,048 characters.'
  if (!/^https?:\/\//i.test(address) || !URL.canParse(address))
    return 'Enter a full address that starts with https:// or http://.'
  const url = new URL(address)
  if (url.username || url.password) return 'Remove the user name and password from the address.'
  if (address.includes('#')) return 'Remove the part after # from the address.'
  return ''
}
/** "example.com" is a common way to type an address, so leaving the field completes it. */
export function completeAddress(value: string) {
  const address = value.trim()
  const completed = `https://${address}`
  return address && !/^[a-z][a-z0-9+.-]*:\/\//i.test(address) && !checkAddressProblem(completed)
    ? completed
    : address
}
const hostOf = (value: string) => (checkAddressProblem(value) ? '' : new URL(value.trim()).hostname)

export type CheckForm = {
  url: string
  name: string
  nameTyped: boolean
  /** Empty accepts any answer from 200 to 399. */
  exact: string
  anyAnswer: boolean
  interval: string
  failures: string
  every: { amount: string; unit: Unit }
  customPeriod: boolean
  late: { amount: string; unit: Unit }
  lateTyped: boolean
  /** A result only describes the address and expected answer it was made with. */
  test:
    | { state: 'idle' | 'busy' }
    | { state: 'done'; result: SiteCheckTestResult }
    | { state: 'failed'; error: string }
  saving: boolean
  error: string
}
export const periodPresets = [
  { value: '300', title: 'Every 5 minutes' },
  { value: '3600', title: 'Every hour' },
  { value: '86400', title: 'Every day' },
  { value: '604800', title: 'Every week' },
] as const

export function checkForm(check?: SiteCheck, url = ''): CheckForm {
  const period = check?.kind === 'job' ? check.period_seconds : 86400
  return {
    url: check?.url || url,
    name: check?.name || '',
    nameTyped: Boolean(check),
    exact: check?.expected_status ? String(check.expected_status) : '200',
    anyAnswer: !check?.expected_status,
    interval: String((check?.kind === 'http' && check.interval_seconds) || 60),
    failures: String((check?.kind === 'http' && check.failures_to_alarm) || 3),
    every: splitSeconds(period),
    customPeriod: !periodPresets.some((preset) => Number(preset.value) === period),
    late: splitSeconds(check?.kind === 'job' ? check.grace_seconds : 3600),
    lateTyped: Boolean(check),
    test: { state: 'idle' },
    saving: false,
    error: '',
  }
}

// A job that runs often should not be allowed to be an hour late.
const suggestedLate = (period: number) =>
  splitSeconds(period <= 900 ? 300 : period <= 21600 ? 900 : period <= 172800 ? 3600 : 21600)

type Fields = Omit<CheckForm, 'nameTyped' | 'lateTyped' | 'test' | 'saving' | 'error'>
export type CheckFormAction =
  | { type: 'change'; fields: Partial<Fields> }
  | { type: 'test' }
  | { type: 'tested'; for: string; result?: SiteCheckTestResult; error?: string }
  | { type: 'save' }
  | { type: 'failed'; error: string }

export const testKey = (form: CheckForm) =>
  JSON.stringify([form.url.trim(), form.anyAnswer ? 0 : form.exact])

export function checkFormReducer(form: CheckForm, action: CheckFormAction): CheckForm {
  switch (action.type) {
    case 'change': {
      const next = {
        ...form,
        ...action.fields,
        nameTyped: form.nameTyped || action.fields.name !== undefined,
        lateTyped: form.lateTyped || action.fields.late !== undefined,
      }
      if (action.fields.every && !next.lateTyped) next.late = suggestedLate(seconds(next.every))
      return testKey(next) === testKey(form) ? next : { ...next, test: { state: 'idle' } }
    }
    case 'test':
      return { ...form, test: { state: 'busy' } }
    case 'tested':
      // An answer for an address that has since been edited says nothing about the new one.
      if (action.for !== testKey(form) || form.test.state !== 'busy') return form
      return {
        ...form,
        test: action.result
          ? { state: 'done', result: action.result }
          : { state: 'failed', error: action.error || 'The test could not run.' },
      }
    case 'save':
      return { ...form, saving: true, error: '' }
    case 'failed':
      return { ...form, saving: false, error: action.error }
  }
}

/** Cuts at whole characters, which is how the server counts. maxLength counts an emoji twice. */
export const cut = (text: string, limit: number) => [...text].slice(0, limit).join('')
export const checkName = (form: CheckForm) =>
  form.nameTyped ? form.name : form.name || cut(hostOf(form.url), 80)
const seconds = ({ amount, unit }: CheckForm['every']) => Number(amount) * unitSeconds[unit]
const whole = (value: string) => /^\d+$/.test(value.trim())

export function checkFormProblems(form: CheckForm, kind: CheckKind) {
  const problems: Partial<Record<'url' | 'name' | 'exact' | 'every' | 'late', string>> = {}
  if (!checkName(form).trim()) problems.name = 'Enter a name.'
  if (kind === 'http') {
    const address = checkAddressProblem(form.url)
    if (address) problems.url = address
    if (!form.anyAnswer && !(whole(form.exact) && +form.exact >= 100 && +form.exact <= 599))
      problems.exact = 'Enter a status code from 100 to 599.'
    return problems
  }
  const [period, late] = [seconds(form.every), seconds(form.late)]
  if (!whole(form.every.amount) || period < 300 || period > 2678400)
    problems.every = 'Choose between 5 minutes and 31 days.'
  if (!whole(form.late.amount) || late < 60 || late > 86400)
    problems.late = 'Choose between 1 minute and 1 day.'
  return problems
}

/** Only the fields that belong to this kind are sent. */
export function checkFields(form: CheckForm, kind: CheckKind) {
  const name = checkName(form).trim()
  return kind === 'http'
    ? {
        name,
        url: form.url.trim(),
        expected_status: form.anyAnswer ? 0 : Number(form.exact),
        interval_seconds: Number(form.interval),
        failures_to_alarm: Number(form.failures),
      }
    : { name, period_seconds: seconds(form.every), grace_seconds: seconds(form.late) }
}
/** Pause and resume. The server keeps every setting that is not sent. */
export const switched = (check: SiteCheck, enabled: boolean) => ({
  name: check.name,
  enabled,
  expected_revision: check.revision,
})

/**
 * A 409 can mean a taken name or an edit made elsewhere. When the saved revision has moved,
 * the entered values stay and the next save applies on top of the newer version.
 */
export async function saveProblem(
  cause: unknown,
  revision: number,
  latest: () => Promise<number>,
): Promise<{ error: string; revision: number }> {
  if (cause instanceof APIError && cause.status === 409) {
    const current = await latest().catch(() => revision)
    if (current !== revision)
      return {
        error:
          'This was changed somewhere else in the meantime. Your entries are kept. Save again to replace the other change.',
        revision: current,
      }
  }
  return { error: message(cause), revision }
}

export const checkInCommand = (address: string) =>
  `your-command && curl -fsS --retry 5 --retry-connrefused -X POST "${address}"`

// ---- History ----

export type HistoryDay = { day: string; share: number | null; label: string }

const dayLabel = (day: string) =>
  new Date(`${day}T00:00:00Z`).toLocaleDateString('en-US', {
    month: 'long',
    day: 'numeric',
    timeZone: 'UTC',
  })

/** Exactly 90 days ending today (UTC). A day the API left out has no data; it is not a good day. */
export function historyDays(
  kind: CheckKind,
  days: { day: string; uptime: number | null; detail?: string }[],
  today: string,
): HistoryDay[] {
  const known = new Map(days.map((item) => [item.day.slice(0, 10), item]))
  const end = Date.parse(`${today.slice(0, 10)}T00:00:00Z`)
  return Array.from({ length: 90 }, (_, index) => {
    const day = new Date(end - (89 - index) * 86400000).toISOString().slice(0, 10)
    const { uptime = null, detail = '' } = known.get(day) || {}
    const text = shareSentence(kind, uptime)
    return {
      day,
      share: uptime,
      label: `${dayLabel(day)}: ${uptime === null ? 'no data' : `${text[0].toLowerCase()}${text.slice(1)}${detail}`}`,
    }
  })
}
export const checkDays = (kind: CheckKind, days: SiteCheckDay[]) =>
  days.map(({ day, uptime, successes, failures, average_latency_ms: latency }) => ({
    day,
    uptime,
    detail:
      kind === 'job'
        ? failures > 0
          ? `, ${failures} failed or missing`
          : ''
        : `${failures > 0 ? `, ${failures} of ${successes + failures} looks failed` : ''}${latency > 0 ? `, ${latency} ms on average` : ''}`,
  }))
export function historySummary(days: HistoryDay[]) {
  const known = days.filter((item) => item.share !== null)
  if (!known.length) return 'No results in the last 90 days.'
  const bad = known.filter((item) => item.share! < 100).length
  const count = (value: number) => `${value} ${value === 1 ? 'day' : 'days'}`
  return `${count(known.length)} of the last 90 with results: ${bad ? `${count(bad)} had failures` : 'none had failures'}.`
}

// ---- Status pages ----

export const slugPattern = '[a-z0-9][a-z0-9\\-]{1,61}[a-z0-9]'
export const suggestSlug = (title: string) =>
  title
    .normalize('NFKD')
    .toLowerCase()
    .replace(/[\u0300-\u036f]/g, '')
    .replace(/[^a-z0-9]+/g, '-')
    .slice(0, 63)
    .replace(/^-+|-+$/g, '')
export const slugProblem = (slug: string) =>
  new RegExp(`^${slugPattern}$`).test(slug)
    ? ''
    : 'Use 3 to 63 lowercase letters, digits or hyphens. Start and end with a letter or digit.'

export function moved<T>(items: T[], from: number, to: number) {
  if (to < 0 || to >= items.length) return items
  const next = [...items]
  next.splice(to, 0, ...next.splice(from, 1))
  return next
}
