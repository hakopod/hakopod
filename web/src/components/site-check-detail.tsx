import { useState } from 'react'
import { Link, useNavigate } from '@tanstack/react-router'
import { useQueryClient } from '@tanstack/react-query'
import { message, timestamp } from '../lib/api'
import { client, unwrap } from '../lib/client'
import { useResourceScope } from '../lib/scope'
import {
  ago,
  ahead,
  checkDays,
  every,
  historyDays,
  lastLook,
  lengthOf,
  outageLength,
  shareSentence,
  stateSentence,
  switched,
  useSiteCheck,
  watches,
  type SiteCheck,
} from '../lib/site-checks'
import type { components } from '../lib/api.generated'
import { Icon } from './icons'
import { DiscardPrompt, focusedDialog } from './operation-review'
import {
  ResourceEmpty,
  ResourceError,
  ResourceRow,
  ResourceRows,
  StaleNotice,
} from './resource-card'
import { Loading, RequestError } from './shared'
import {
  CheckPage,
  CheckState,
  HistoryStrip,
  OneTimeAddress,
  useOneTimeSecret,
} from './site-check-parts'
import { ReviewFacts } from './task-review'
import { Button } from './ui/button'
import { Dialog } from './ui/dialog'
import { RowActions } from './ui/row-actions'

const actionsID = 'site-check-actions'
/** Both dialogs open from the menu, which no longer exists when they close. */
const focusActions = (event: Event) => {
  event.preventDefault()
  document.getElementById(actionsID)?.focus()
}

export function SiteCheckDetail({ id }: { id: string }) {
  const query = useSiteCheck(id)
  const cache = useQueryClient()
  const [dialog, setDialog] = useState<'' | 'delete' | 'replace'>('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useResourceScope(query.data?.check)
  if (query.isPending)
    return (
      <CheckPage title="Site check">
        <Loading />
      </CheckPage>
    )
  if (!query.data)
    return (
      <CheckPage title="Site check">
        <ResourceError
          error={query.error}
          retry={() => void query.refetch()}
          subject="this site check"
        />
      </CheckPage>
    )
  const { check } = query.data
  const search = { project: check.project, environment: check.environment }
  async function toggle() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await unwrap(
        client.PUT('/site-checks/{id}', {
          params: { path: { id } },
          body: switched(check, !check.enabled),
        }),
      )
      void cache.invalidateQueries({ queryKey: ['site-checks'] })
    } catch (cause) {
      setError(message(cause))
    } finally {
      await query.refetch()
      setBusy(false)
    }
  }
  return (
    <div className="ops-page app-workspace check-workspace">
      <header className="app-workspace-head">
        <div className="app-workspace-identity">
          <nav className="app-workspace-scope" aria-label="Site check scope">
            <Link to="/projects/$project" params={{ project: check.project }}>
              {check.project}
            </Link>
            <span aria-hidden="true">/</span>
            <span>{check.environment}</span>
            <span aria-hidden="true">/</span>
            <Link to="/checks" search={search}>
              Site checks
            </Link>
          </nav>
          <div className="app-workspace-title">
            <h1>{check.name}</h1>
          </div>
          <div className="app-workspace-meta">
            {check.kind === 'http' ? (
              <a
                className="check-target"
                href={check.url}
                target="_blank"
                rel="noreferrer"
                title={check.url}
                aria-label={`${check.url} (opens in a new tab)`}
              >
                {check.url}
              </a>
            ) : (
              <span>{watches(check)}</span>
            )}
          </div>
        </div>
        {check.can_manage && (
          <div className="app-workspace-actions">
            <Button asChild>
              <Link to="/checks/$checkId/edit" params={{ checkId: id }} search={search}>
                Edit
              </Link>
            </Button>
            <Button
              aria-disabled={busy || undefined}
              aria-busy={busy || undefined}
              onClick={() => void toggle()}
            >
              {check.enabled ? 'Pause' : 'Resume'}
            </Button>
            <RowActions
              id={actionsID}
              label={check.name}
              actions={[
                ...(check.kind === 'job'
                  ? [{ label: 'Replace address', run: () => setDialog('replace') }]
                  : []),
                { label: 'Delete', run: () => setDialog('delete'), destructive: true },
              ]}
            />
          </div>
        )}
      </header>
      {query.error && (
        <div className="pt-4">
          <StaleNotice updatedAt={query.dataUpdatedAt} retry={() => void query.refetch()} />
        </div>
      )}
      {error && <RequestError error={error} />}
      <SiteCheckReport detail={query.data} />
      {dialog === 'delete' && <DeleteCheck check={check} onClose={() => setDialog('')} />}
      {dialog === 'replace' && <ReplaceAddress check={check} onClose={() => setDialog('')} />}
    </div>
  )
}

export function certificateText(end: string, now = Date.now()) {
  const date = new Date(end).toLocaleDateString('en-US', {
    month: 'long',
    day: 'numeric',
    year: 'numeric',
  })
  return Date.parse(end) <= now ? `${date}, already over` : `${date}, ${ahead(end, now)}`
}

export function SiteCheckReport({ detail }: { detail: components['schemas']['SiteCheckDetail'] }) {
  const { check, days, outages } = detail
  const job = check.kind === 'job'
  const next = !check.enabled
    ? 'None while paused'
    : check.next_check_at
      ? ahead(check.next_check_at)
      : job
        ? `After the ${check.last_checked_at ? 'next' : 'first'} call`
        : 'Soon'
  return (
    <div className="app-workspace-overview pt-4">
      <section className="grid min-w-0 gap-3" aria-label="Current state">
        <p className="check-state-line" role="status">
          <CheckState status={check.status} />
          <span>{stateSentence(check)}</span>
        </p>
        <ReviewFacts
          label="Facts"
          items={[
            ['Last 30 days', shareSentence(check.kind, check.uptime_30d)],
            [
              job ? 'Last call' : 'Last look',
              <span title={timestamp(check.last_checked_at)}>{lastLook(check)}</span>,
            ],
            ...(!check.last_ok_at || check.last_ok_at === check.last_checked_at
              ? []
              : ([['Last worked', ago(check.last_ok_at)]] as const)),
            [job ? 'Counts as late' : 'Next look', next],
            job
              ? ['May be late by', lengthOf(check.grace_seconds)]
              : ['Looks', every(check.interval_seconds)],
            ...(check.certificate_expires_at
              ? ([['Certificate ends', certificateText(check.certificate_expires_at)]] as const)
              : []),
          ]}
        />
      </section>
      <section className="app-workspace-section" aria-labelledby="check-history-heading">
        <div className="app-workspace-section-head">
          <h2 id="check-history-heading">Last 90 days</h2>
        </div>
        <HistoryStrip
          name={check.name}
          days={historyDays(check.kind, checkDays(check.kind, days), new Date().toISOString())}
        />
      </section>
      <section className="app-workspace-section" aria-labelledby="check-outages-heading">
        <div className="app-workspace-section-head">
          <h2 id="check-outages-heading">Outages</h2>
        </div>
        {!outages.length ? (
          <ResourceEmpty icon="check" title="No outages recorded" />
        ) : (
          <ResourceRows label="Outages" className="check-rows">
            {outages.map((outage) => (
              <ResourceRow
                key={outage.started_at}
                identity={<time dateTime={outage.started_at}>{timestamp(outage.started_at)}</time>}
                detail={<span>{outage.reason}</span>}
                status={outage.ended_at ? 'Over' : 'Still down'}
                meta={
                  <span>
                    Lasted {outageLength(outage.started_at, outage.ended_at)}
                    {!outage.ended_at && ' so far'}
                  </span>
                }
              />
            ))}
          </ResourceRows>
        )}
      </section>
    </div>
  )
}

function DeleteCheck({ check, onClose }: { check: SiteCheck; onClose: () => void }) {
  const cache = useQueryClient()
  const navigate = useNavigate()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function remove() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await unwrap(client.DELETE('/site-checks/{id}', { params: { path: { id: check.id } } }))
      void cache.invalidateQueries({ queryKey: ['site-checks'] })
      void navigate({
        to: '/checks',
        search: { project: check.project, environment: check.environment },
      })
    } catch (cause) {
      setError(message(cause))
      setBusy(false)
    }
  }
  return (
    <Dialog
      open
      className={focusedDialog}
      onCloseAutoFocus={focusActions}
      onOpenChange={(open) => !open && !busy && onClose()}
      title={`Delete ${check.name}?`}
      description="This cannot be undone."
    >
      <div className="dialog-body field-stack">
        <p>
          Its history and outages are deleted, and it disappears from every status page that shows
          it.{check.kind === 'job' && ' Its secret address stops working.'}
        </p>
        {error && <RequestError error={error} />}
      </div>
      <div className="dialog-footer">
        <Button disabled={busy} onClick={onClose}>
          Cancel
        </Button>
        <Button
          variant="danger"
          disabled={busy}
          aria-busy={busy || undefined}
          onClick={() => void remove()}
        >
          <Icon name="trash" size={14} />
          {busy ? 'Deleting…' : 'Delete check'}
        </Button>
      </div>
    </Dialog>
  )
}

function ReplaceAddress({ check, onClose }: { check: SiteCheck; onClose: () => void }) {
  const cache = useQueryClient()
  const [address, setAddress] = useOneTimeSecret<string>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [closing, setClosing] = useState(false)
  async function replace() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const result = await unwrap(
        client.POST('/site-checks/{id}/check-in-url', { params: { path: { id: check.id } } }),
      )
      setAddress(result.check_in_url)
      void cache.invalidateQueries({ queryKey: ['site-check', check.id] })
    } catch (cause) {
      setError(message(cause))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog
      open
      className={focusedDialog}
      onCloseAutoFocus={focusActions}
      onOpenChange={(open) => {
        if (open || busy) return
        if (address) setClosing(true)
        else onClose()
      }}
      title={address ? 'The new address is ready' : `Replace the address of ${check.name}?`}
      description={
        address ? 'The old address no longer works.' : 'The old address stops working at once.'
      }
    >
      <div className="dialog-body field-stack">
        {address ? (
          <OneTimeAddress name={check.name} address={address} />
        ) : (
          <p>
            Until you put the new address into the job, its calls are refused
            {check.enabled && check.last_checked_at ? ' and it soon counts as late' : ''}.
          </p>
        )}
        {error && <RequestError error={error} />}
      </div>
      {closing ? (
        <DiscardPrompt
          keepLabel="Keep it visible"
          discardLabel="Close"
          onKeep={() => setClosing(false)}
          onDiscard={onClose}
        >
          This address is not shown again. Copy it before closing.
        </DiscardPrompt>
      ) : (
        <div className="dialog-footer">
          {address ? (
            <Button variant="primary" onClick={onClose}>
              I have copied it
            </Button>
          ) : (
            <>
              <Button disabled={busy} onClick={onClose}>
                Cancel
              </Button>
              <Button
                variant="danger"
                disabled={busy}
                aria-busy={busy || undefined}
                onClick={() => void replace()}
              >
                {busy ? 'Replacing…' : 'Replace address'}
              </Button>
            </>
          )}
        </div>
      )}
    </Dialog>
  )
}
