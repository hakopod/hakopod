import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Status } from '@hakopod/hatch-ui/components/status'
import {
  publicHeadline,
  readPublicStatus,
  type PublicStatusPage,
  type PublicStatusResult,
} from '../lib/public-status'
import { historyDays, outageLength, share } from '../lib/site-checks'
import { HistoryStrip } from './site-check-parts'

const words = {
  up: { label: 'Working', tone: 'success' },
  down: { label: 'Down', tone: 'error' },
  unknown: { label: 'Status unknown', tone: 'neutral' },
} as const
const staleAfter = 180000

export function PublicStatus({ slug, initial }: { slug: string; initial: PublicStatusResult }) {
  const query = useQuery({
    queryKey: ['public-status', slug],
    // The session cookie is not needed here, so it is not sent.
    queryFn: async ({ signal }) =>
      readPublicStatus(
        await fetch(`/api/public/status-pages/${encodeURIComponent(slug)}`, {
          signal,
          credentials: 'omit',
          cache: 'no-store',
        }),
      ),
    initialData: initial,
    initialDataUpdatedAt: initial.state === 'unavailable' ? 0 : undefined,
    refetchInterval: 60000,
    refetchIntervalInBackground: false,
    // Without a connection a refresh must fail visibly instead of waiting in silence.
    networkMode: 'always',
    retry: false,
  })
  // A tab that slept must not show its old state as current while it asks again.
  const old =
    query.isFetching && query.dataUpdatedAt > 0 && Date.now() - query.dataUpdatedAt > staleAfter
  return <PublicStatusView result={query.error || old ? { state: 'unavailable' } : query.data} />
}

export function PublicStatusView({ result }: { result: PublicStatusResult }) {
  return (
    <main className="public-status">
      {result.state === 'ready' ? (
        <PublicReport page={result.page} />
      ) : result.state === 'missing' ? (
        <h1>This page does not exist.</h1>
      ) : (
        <>
          <h1>Status unknown</h1>
          <p>The current status could not be loaded. This page tries again every minute.</p>
        </>
      )}
      <footer>
        <a href="https://hakopod.com" rel="noreferrer">
          Powered by Hakopod
        </a>
      </footer>
    </main>
  )
}

function PublicReport({ page }: { page: PublicStatusPage }) {
  return (
    <>
      <header>
        <h1>{page.title}</h1>
        <p className="public-status-overall" data-status={page.status} role="status">
          <Status tone={words[page.status].tone}>{publicHeadline[page.status]}</Status>
        </p>
        <p className="public-status-time">
          Checked at <LocalTime value={page.generated_at} />
        </p>
      </header>
      {page.message && <p className="public-status-message">{page.message}</p>}
      {!page.checks.length && <p>No checks are shown on this page yet.</p>}
      {page.checks.map((check, index) => (
        <section key={index} aria-labelledby={`public-check-${index}`}>
          <div className="public-status-check">
            <h2 id={`public-check-${index}`}>{check.label}</h2>
            <Status tone={words[check.status].tone}>{words[check.status].label}</Status>
          </div>
          <HistoryStrip
            name={check.label}
            days={historyDays(
              check.days.map((item) => ({ day: item.day, share: item.uptime })),
              page.generated_at,
            )}
          />
          <p className="public-status-share">
            {check.uptime_90d === null
              ? 'No results yet'
              : `Worked ${share(check.uptime_90d)} of the time in 90 days`}
          </p>
          {check.outages.length > 0 && (
            <>
              <h3>Recent outages</h3>
              <ul className="public-status-outages">
                {check.outages.map((outage) => (
                  <li key={outage.started_at}>
                    <LocalTime value={outage.started_at} />
                    <span>
                      {outage.ended_at
                        ? `Lasted ${outageLength(outage.started_at, outage.ended_at)}`
                        : `Still down after ${outageLength(outage.started_at, null, Date.parse(page.generated_at))}`}
                    </span>
                  </li>
                ))}
              </ul>
            </>
          )}
        </section>
      ))}
    </>
  )
}

/** The server does not know the visitor's time zone, so the first render is in UTC. */
function LocalTime({ value }: { value: string }) {
  const [local, setLocal] = useState(false)
  useEffect(() => setLocal(true), [])
  return (
    <time dateTime={value}>
      {new Date(value).toLocaleString('en-US', {
        month: 'short',
        day: 'numeric',
        hour: '2-digit',
        minute: '2-digit',
        timeZoneName: 'short',
        ...(local ? {} : { timeZone: 'UTC' }),
      })}
    </time>
  )
}
