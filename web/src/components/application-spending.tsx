import { Fragment, useEffect, useId, useRef, useState } from 'react'
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { client, unwrap } from '../lib/client'
import {
  amountIn,
  axisLabel,
  axisTop,
  bucketLabel,
  bucketSentence,
  costText,
  counted,
  crossesYears,
  customDates,
  groupName,
  localDay,
  money,
  plausibleDay,
  spendingPeriod,
  spendingRanges,
  spendingRefresh,
  splitText,
  unpricedReasons,
  vmHours,
  type Spending,
  type SpendingBucket,
  type SpendingRow,
  type SpendingSearch,
} from '../lib/spending'
import { useBarStrip } from '../lib/use-bar-strip'
import { Empty, ErrorState, HeadingHelp, Loading, Note } from './shared'
import { Button } from './ui/button'
import { Input } from './ui/input'
import { SelectField } from './ui/select'

const timeZone = () => Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'

export const spendingKey = (
  applicationId: string,
  { range = '30d', from, to, pool }: SpendingSearch,
) => ['actions-spending', applicationId, range, from, to, pool, timeZone()]

/** What the VM runner pools of an application cost, from the usage ledger. */
export function ApplicationSpending({
  applicationId,
  search,
  onSearch,
}: {
  applicationId: string
  search: SpendingSearch
  onSearch: (search: SpendingSearch) => void
}) {
  const { range = '30d', pool } = search
  const { error } = spendingPeriod(search, new Date())
  const query = useQuery({
    queryKey: spendingKey(applicationId, search),
    queryFn: ({ signal }) => {
      const { from: start, to: end, group } = spendingPeriod(search, new Date())
      return unwrap(
        client.GET('/applications/{id}/actions/spending', {
          signal,
          params: {
            path: { id: applicationId },
            query: { from: start, to: end, group, service: pool, time_zone: timeZone() },
          },
        }),
      )
    },
    enabled: !error,
    placeholderData: keepPreviousData,
    refetchInterval: spendingRefresh(range),
    refetchIntervalInBackground: false,
  })
  const today = localDay(new Date())
  const dates = customDates(search, new Date())
  const errorId = useId()
  const services = query.data?.services || []
  return (
    <section
      className="app-workspace-section spending !gap-4"
      aria-labelledby="app-spending-heading"
    >
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-3">
        <div className="flex min-h-8 items-center gap-1">
          <h2 id="app-spending-heading" className="m-0 text-[length:var(--type-section-size)]">
            Spending
          </h2>
          <HeadingHelp title="Spending">
            Every VM that ran jobs for this application's runner pools, at the cloud's public price
            for the time it ran. A running VM counts up to now.
          </HeadingHelp>
        </div>
        <div className="flex w-full min-w-0 flex-wrap items-end gap-2 sm:w-auto">
          <div className="min-w-36 flex-1 sm:w-48 sm:flex-none">
            <SelectField
              label="Period"
              value={range}
              onValueChange={(value) =>
                onSearch(
                  value === 'custom'
                    ? { range: value, ...customDates({}, new Date()), pool }
                    : { range: value, pool },
                )
              }
              options={spendingRanges}
            />
          </div>
          {range === 'custom' && (
            <>
              <DateField
                label="First day"
                value={dates.from}
                max={today}
                errorId={error && errorId}
                onCommit={(from) => onSearch({ ...search, ...dates, from })}
              />
              <DateField
                label="Last day"
                value={dates.to}
                max={today}
                errorId={error && errorId}
                onCommit={(to) => onSearch({ ...search, ...dates, to })}
              />
            </>
          )}
          {(services.length > 1 || pool) && (
            <div className="min-w-36 flex-1 sm:w-44 sm:flex-none">
              <SelectField
                label="Runner pool"
                value={pool || ''}
                onValueChange={(value) => onSearch({ ...search, pool: value || undefined })}
                options={[
                  { value: '', label: 'All pools' },
                  ...[...new Set([...services, ...(pool ? [pool] : [])])].map((name) => ({
                    value: name,
                    label: name,
                  })),
                ]}
              />
            </div>
          )}
        </div>
      </div>
      {error ? (
        <p id={errorId} role="alert" className="m-0 text-sm text-destructive">
          {error}
        </p>
      ) : query.data ? (
        <div
          className={`grid min-w-0 gap-6 transition-opacity ${query.isPlaceholderData ? 'opacity-60' : ''}`}
          aria-busy={query.isPlaceholderData}
        >
          {query.error && (
            <div
              role="status"
              className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-[var(--muted)]"
            >
              Could not refresh. These figures are from{' '}
              {new Date(query.dataUpdatedAt).toLocaleTimeString('en-US', {
                hour: '2-digit',
                minute: '2-digit',
                hourCycle: 'h23',
              })}
              .
              <Button size="sm" onClick={() => void query.refetch()}>
                Retry
              </Button>
            </div>
          )}
          <SpendingReport data={query.data} />
        </div>
      ) : query.error ? (
        <ErrorState error={query.error} retry={() => void query.refetch()} />
      ) : (
        <Loading rows={4} />
      )}
    </section>
  )
}

/**
 * A date that can be typed: the browser reports a year of 0002 on the way to 2026, and writing
 * that back would reset the field. The page follows shortly after a whole date, or on leaving.
 */
export function DateField({
  label,
  value,
  max,
  errorId,
  onCommit,
}: {
  label: string
  value: string
  max: string
  errorId?: string
  onCommit: (day: string) => void
}) {
  const id = useId()
  const [draft, setDraft] = useState(value)
  const sent = useRef(value)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => {
    // Our own change coming back must not undo what was typed since.
    if (value !== sent.current) setDraft(value)
    sent.current = value
  }, [value])
  useEffect(() => () => clearTimeout(timer.current), [])
  const commit = (day: string) => {
    clearTimeout(timer.current)
    if (day === value || !plausibleDay(day)) return
    sent.current = day
    onCommit(day)
  }
  return (
    <div className="grid min-w-36 flex-1 gap-1 sm:w-44 sm:flex-none">
      <label htmlFor={id} className="text-xs text-[var(--muted)]">
        {label}
      </label>
      <Input
        id={id}
        type="date"
        value={draft}
        max={max}
        aria-invalid={errorId ? true : undefined}
        aria-describedby={errorId}
        onChange={(event) => {
          const day = event.target.value
          setDraft(day)
          clearTimeout(timer.current)
          timer.current = setTimeout(() => commit(day), 700)
        }}
        onBlur={() => {
          commit(draft)
          // An emptied or unfinished date shows the one in use again.
          if (!plausibleDay(draft)) setDraft(value)
        }}
        onKeyDown={(event) => {
          if (event.key === 'Enter') commit(draft)
        }}
      />
    </div>
  )
}

const fullDate = (value: string) =>
  new Date(value).toLocaleDateString('en-US', { month: 'long', day: 'numeric', year: 'numeric' })

const young = (data: Spending) => Date.parse(data.counting_since) > Date.parse(data.from)

export function SpendingReport({ data }: { data: Spending }) {
  const { totals } = data
  if (!totals.vms && !totals.amounts.length)
    return (
      <Empty
        icon="server"
        title={data.has_usage ? 'No VMs in this period' : 'Nothing counted yet'}
        description={
          !data.has_usage
            ? `No runner pool of this application has used a VM since counting began on ${fullDate(data.counting_since)}. The next VM will appear here.`
            : `No runner pool of this application used a VM.${young(data) ? ` Spending before ${fullDate(data.counting_since)} was not recorded.` : ''} Choose another period.`
        }
      />
    )
  const saved = totals.amounts.filter((amount) => amount.saved_vms > 0)
  const spotVMs = saved.reduce((sum, amount) => sum + amount.saved_vms, 0)
  return (
    <>
      <dl
        className={`m-0 grid grid-cols-2 gap-x-6 gap-y-4 lg:grid-cols-[minmax(0,2fr)_repeat(3,minmax(0,1fr))] ${saved.length ? 'sm:grid-cols-3' : ''}`}
      >
        <Figure
          wide
          label="Estimated compute cost"
          value={costText(totals)}
          detail={splitText(data)}
          note={
            totals.unpriced_vms > 0 && totals.amounts.length > 0
              ? `Without ${counted(totals.unpriced_vms, 'VM')} that have no known price`
              : undefined
          }
          span={saved.length ? 'sm:col-span-3' : ''}
        />
        {saved.length > 0 && (
          <Figure
            label="Saved by using spot"
            value={saved
              .map(({ saved_micros, currency }) => money(saved_micros, currency))
              .join(' + ')}
            note={`Against on-demand prices, for ${counted(spotVMs, 'VM')}`}
          />
        )}
        <Figure label="VM hours" value={vmHours(totals.vm_seconds)} />
        <Figure
          label="VMs"
          value={totals.vms.toLocaleString('en-US')}
          note={
            totals.interrupted_vms > 0
              ? `${totals.interrupted_vms.toLocaleString('en-US')} interrupted`
              : undefined
          }
        />
      </dl>
      {data.unpriced.length > 0 && (
        <Note>
          <strong>
            {counted(totals.unpriced_vms, 'VM')} ({vmHours(totals.unpriced_seconds)} VM hours){' '}
            {totals.unpriced_vms === 1 ? 'has' : 'have'} no known price and{' '}
            {totals.unpriced_vms === 1 ? 'is' : 'are'} missing from every amount.
          </strong>
          <ul className="m-0 mt-1 list-none p-0">
            {unpricedReasons(data.unpriced).map((reason) => (
              <li key={reason}>{reason}</li>
            ))}
          </ul>
        </Note>
      )}
      {totals.amounts.length ? (
        totals.amounts.map(({ currency }) => (
          <SpendingChart
            key={currency}
            data={data}
            currency={currency}
            named={totals.amounts.length > 1}
          />
        ))
      ) : (
        <SpendingChart data={data} />
      )}
      <PeriodTable data={data} />
      <Breakdown title="Runner pools" column="Pool" rows={data.by_service} />
      <Breakdown title="Instance types" column="Type" rows={data.by_instance_type} />
      <Breakdown title="Repositories" column="Repository" rows={data.by_repository} />
      {data.truncated && (
        <p className="m-0 text-xs text-[var(--muted)]">
          Tables show their 50 largest rows. The totals include the rest.
        </p>
      )}
      <p className="m-0 max-w-[80ch] text-xs leading-5 text-[var(--muted)]">
        An estimate from public prices. It leaves out disks, public IPv4 addresses, data transfer,
        waiting standbys, image builds, tax, discounts and credits. Your cloud bill is the
        authority. Counting began on {fullDate(data.counting_since)}; earlier spending was not
        recorded.
      </p>
    </>
  )
}

function Figure({
  label,
  value,
  detail,
  note,
  wide,
  span = '',
}: {
  label: string
  value: string
  detail?: string
  note?: string
  wide?: boolean
  span?: string
}) {
  return (
    <div className={`min-w-0 ${wide ? `col-span-2 lg:col-span-1 ${span}` : ''}`}>
      <dt className="text-xs text-[var(--muted)]">{label}</dt>
      <dd
        className={`m-0 font-medium [overflow-wrap:anywhere] ${wide ? 'text-4xl leading-tight' : 'text-xl leading-8'}`}
      >
        {value}
      </dd>
      {detail && <dd className="m-0 text-sm tabular-nums">{detail}</dd>}
      {note && <dd className="m-0 text-xs text-[var(--muted)]">{note}</dd>}
    </div>
  )
}

/** One bar per hour, day or week, in one currency; or in VM hours while no price is known. */
function SpendingChart({
  data,
  currency,
  named,
}: {
  data: Spending
  currency?: string
  named?: boolean
}) {
  const { buckets, group } = data
  const { chosen, list, bar } = useBarStrip(buckets.length)
  const bars = buckets.map((bucket) => {
    if (!currency) return { spot: 0, other: bucket.vm_seconds / 3600 }
    const amount = amountIn(bucket, currency)
    return { spot: amount?.spot_micros || 0, other: amount?.on_demand_micros || 0 }
  })
  const top = axisTop(Math.max(...bars.map(({ spot, other }) => spot + other)))
  const year = crossesYears(buckets)
  // Without a stub, a day whose VMs have no price looks like a day without VMs.
  const unpriced = (bucket: SpendingBucket) => Boolean(currency) && bucket.unpriced_vms > 0
  const title = currency
    ? `Cost by ${group}${named ? ` in ${currency}` : ''}`
    : `VM hours by ${group}`
  const summary = [
    young(data) && `Nothing was recorded before ${fullDate(data.counting_since)}.`,
    `Times are in ${data.time_zone.replaceAll('_', ' ')}. Choose a bar for its details.`,
  ]
    .filter(Boolean)
    .join(' ')
  return (
    <figure className="m-0 grid min-w-0 gap-2">
      <figcaption className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
        <h3 className="m-0 text-sm font-medium">{title}</h3>
        {currency && (
          <span className="flex gap-4 text-xs text-[var(--muted)]" aria-hidden="true">
            <Key color="bg-[var(--spending-spot)]">Spot</Key>
            <Key color="bg-[var(--spending-on-demand)]">On-demand</Key>
            {buckets.some(unpriced) && <Key color="bg-[var(--muted)]">No price</Key>}
          </span>
        )}
      </figcaption>
      <div className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] gap-x-2">
        <div
          aria-hidden="true"
          className="flex h-44 flex-col justify-between text-right text-xs leading-none text-[var(--muted)] tabular-nums"
        >
          {[top, top / 2, 0].map((value) => (
            // No height of its own, so that each value is centered on its line.
            <span key={value} className="flex h-px items-center justify-end">
              {axisLabel(value, top, currency)}
            </span>
          ))}
        </div>
        <div className="min-w-0">
          <div className="relative h-44">
            <div
              aria-hidden="true"
              className="absolute inset-0 flex flex-col justify-between [&>span]:h-px [&>span]:bg-[var(--hairline)]"
            >
              <span />
              <span />
              <span />
            </div>
            <ul
              aria-label={title}
              className="relative m-0 flex h-full touch-pan-y list-none p-0"
              {...list}
            >
              {buckets.map((bucket, index) => {
                const { spot, other } = bars[index]
                return (
                  <li key={bucket.start} className="h-full min-w-0 flex-1">
                    <button
                      {...bar(index)}
                      aria-label={bucketSentence(bucket, group, data.counting_since, year)}
                      className={`flex h-full min-h-0 w-full min-w-0 cursor-default flex-col items-center justify-end gap-0.5 border-0 bg-transparent p-0 px-[0.5px] md:px-px ${chosen === index ? 'bg-[var(--surface-3)]' : ''}`}
                    >
                      {unpriced(bucket) && (
                        <span className="block h-1.5 w-full max-w-6 shrink-0 bg-[var(--muted)] forced-color-adjust-none" />
                      )}
                      {other > 0 && (
                        <span
                          className={`block min-h-0.5 w-full max-w-6 shrink rounded-t-[3px] forced-color-adjust-none ${currency ? 'bg-[var(--spending-on-demand)]' : 'bg-[var(--muted)]'}`}
                          style={{ height: `${(other / top) * 100}%` }}
                        />
                      )}
                      {spot > 0 && (
                        <span
                          className={`block min-h-0.5 w-full max-w-6 shrink bg-[var(--spending-spot)] forced-color-adjust-none ${other > 0 ? '' : 'rounded-t-[3px]'}`}
                          style={{ height: `${(spot / top) * 100}%` }}
                        />
                      )}
                    </button>
                  </li>
                )
              })}
            </ul>
          </div>
          <p
            aria-hidden="true"
            className="m-0 mt-1.5 flex justify-between text-xs text-[var(--muted)]"
          >
            {[0, Math.floor((buckets.length - 1) / 2), buckets.length - 1]
              .filter((index, place, all) => all.indexOf(index) === place)
              .map((index) => (
                <span key={index}>{bucketLabel(buckets[index], group, { short: true, year })}</span>
              ))}
          </p>
        </div>
      </div>
      <p className="m-0 min-h-10 text-xs leading-5 text-[var(--muted)] sm:min-h-5">
        {chosen === null
          ? summary
          : bucketSentence(buckets[chosen], group, data.counting_since, year)}
        {/* Pointing at a bar replaces the visible line, not what a screen reader finds here. */}
        {chosen !== null && <span className="sr-only"> {summary}</span>}
      </p>
    </figure>
  )
}

function Key({ color, children }: { color: string; children: string }) {
  return (
    <span className="flex items-center gap-1.5">
      <span className={`size-2.5 rounded-[2px] forced-color-adjust-none ${color}`} />
      {children}
    </span>
  )
}

/** The chart's figures as text, newest first. Days without a VM are left out. */
function PeriodTable({ data }: { data: Spending }) {
  const [open, setOpen] = useState(false)
  const rows = data.buckets.filter((bucket) => bucket.vms > 0 || bucket.amounts.length).reverse()
  const currencies = data.totals.amounts.map(({ currency }) => currency)
  const year = crossesYears(data.buckets)
  return (
    <details
      className="min-w-0"
      open={open}
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary className="w-fit cursor-pointer py-3 text-sm sm:py-1">
        Show every {data.group} as a table
      </summary>
      {open && (
        <div className="table-container ops-table mt-2">
          <table>
            <thead>
              <tr>
                <th scope="col">{groupName[data.group]}</th>
                <th scope="col">Spot</th>
                <th scope="col">On-demand</th>
                <th scope="col">Total</th>
                <th scope="col">VM hours</th>
                <th scope="col">VMs</th>
                <th scope="col">No price</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((bucket) => {
                const part = (key: 'spot_micros' | 'on_demand_micros') =>
                  currencies
                    .flatMap((currency) => {
                      const amount = amountIn(bucket, currency)
                      return amount ? [money(amount[key], currency)] : []
                    })
                    .join(' + ') || 'Not known'
                return (
                  <tr key={bucket.start}>
                    <th scope="row" className="!text-left !normal-case">
                      {bucketLabel(bucket, data.group, { year })}
                    </th>
                    <td>{part('spot_micros')}</td>
                    <td>{part('on_demand_micros')}</td>
                    <td>{costText(bucket)}</td>
                    <td>{vmHours(bucket.vm_seconds)}</td>
                    <td>{bucket.vms.toLocaleString('en-US')}</td>
                    <td>{bucket.unpriced_vms.toLocaleString('en-US')}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      {open && (
        <p className="m-0 mt-2 text-xs text-[var(--muted)]">
          A VM that runs past the end of {data.group === 'hour' ? 'an hour' : `a ${data.group}`}{' '}
          counts in both {data.group}s.
        </p>
      )}
    </details>
  )
}

const withoutPrice = (row: SpendingRow) =>
  row.unpriced_vms > 0 && row.amounts.length > 0
    ? `${counted(row.unpriced_vms, 'VM')} without a price`
    : ''
const interrupted = (row: SpendingRow) =>
  row.interrupted_vms > 0 ? `${row.interrupted_vms.toLocaleString('en-US')} interrupted` : ''
const rowNotes = (row: SpendingRow) => [withoutPrice(row), interrupted(row)].filter(Boolean)

const Aside = ({ children }: { children: string }) =>
  children && <small className="ops-table-sub">{children}</small>

function Breakdown({
  title,
  column,
  rows,
}: {
  title: string
  column: string
  rows: SpendingRow[]
}) {
  return (
    <section className="grid min-w-0 gap-2" aria-label={title}>
      <h3 className="m-0 text-sm font-medium">{title}</h3>
      <div className="table-container ops-table">
        <table>
          <thead>
            <tr>
              <th scope="col">{column}</th>
              <th scope="col">Cost</th>
              <th scope="col">VM hours</th>
              <th scope="col">VMs</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr key={row.name}>
                <td className="min-w-24 [overflow-wrap:anywhere]">
                  {/* On a phone, break after the owner before breaking inside a name. */}
                  {row.name
                    ? row.name.split('/').map((part, index) => (
                        <Fragment key={index}>
                          {index > 0 && '/'}
                          {index > 0 && <wbr />}
                          {part}
                        </Fragment>
                      ))
                    : 'Not known'}
                  {/* Shown on a phone, in place of the notes beside the figures. */}
                  {rowNotes(row).length > 0 && (
                    <small className="ops-table-sub">{rowNotes(row).join(', ')}</small>
                  )}
                </td>
                <td>
                  {costText(row)}
                  <Aside>{withoutPrice(row)}</Aside>
                </td>
                <td>{vmHours(row.vm_seconds)}</td>
                <td>
                  {row.vms.toLocaleString('en-US')}
                  <Aside>{interrupted(row)}</Aside>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  )
}
