import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Status as HatchStatus } from '@hakopod/hatch-ui/components/status'
import {
  checkInCommand,
  checkStates,
  historySummary,
  type HistoryDay,
  type SiteCheck,
} from '../lib/site-checks'
import { useBarStrip } from '../lib/use-bar-strip'
import { CopyValue, ReviewNotice } from './operation-review'
import { PageHeader } from './shared'

export function CheckState({ status }: { status: SiteCheck['status'] }) {
  const { label, tone } = checkStates[status]
  return <HatchStatus tone={tone}>{label}</HatchStatus>
}

export function CheckPage({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="ops-page">
      <PageHeader title={title} />
      {children}
    </div>
  )
}

/**
 * Fields and buttons are disabled while a form saves, which drops the focus. Call the result
 * when saving starts; the focus returns when the form is usable again.
 */
export function useKeptFocus(saving: boolean) {
  const held = useRef<Element | null>(null)
  useEffect(() => {
    if (saving) return
    if (held.current instanceof HTMLElement && document.activeElement === document.body)
      held.current.focus()
    held.current = null
  }, [saving])
  return () => {
    held.current = document.activeElement
  }
}

const barState = (share: number | null) =>
  share === null ? 'none' : share >= 100 ? 'good' : share >= 90 ? 'some' : 'bad'

/**
 * One bar per day. Every bar carries its own text, and the whole strip is one tab stop:
 * arrow keys move between days. Height differs as well as colour.
 */
export function HistoryStrip({ days, name }: { days: HistoryDay[]; name: string }) {
  const { chosen, list, bar } = useBarStrip(days.length)
  return (
    <div className="history-strip">
      <ul aria-label={`${name}, last 90 days`} {...list}>
        {days.map((item, index) => (
          <li key={item.day}>
            <button
              {...bar(index)}
              aria-label={item.label}
              title={item.label}
              data-day={barState(item.share)}
            >
              <span />
            </button>
          </li>
        ))}
      </ul>
      <p aria-hidden="true" className="history-strip-scale">
        <span>90 days ago</span>
        <span>Today</span>
      </p>
      <p className="history-strip-text">
        {chosen === null ? historySummary(days) : days[chosen].label}
        {/* Pointing at a day replaces the visible line, not what a screen reader finds here. */}
        {chosen !== null && <span className="sr-only"> {historySummary(days)}</span>}
      </p>
    </div>
  )
}

/** The only place a job's secret address is shown. Callers keep it in component state alone. */
export function OneTimeAddress({ name, address }: { name: string; address: string }) {
  const command = checkInCommand(address)
  return (
    <>
      <ReviewNotice tone="warn" title="Copy this address now. It is shown only once.">
        Anyone who has it can report that the job ran, so keep it like a password. If you lose it,
        replace it on the page of this check.
      </ReviewNotice>
      <div className="created-key">
        <span className="field-help">Secret address</span>
        <code className="select-all">{address}</code>
        <CopyValue value={address} what={`secret address of ${name}`} />
      </div>
      <div className="created-key">
        <span className="field-help">
          Command line: calls the address after your command succeeds
        </span>
        <code className="select-all">{command}</code>
        <CopyValue value={command} what="command line" />
      </div>
      <p className="field-help">
        To report a failed run at once, call the same address with /fail at the end.
      </p>
    </>
  )
}

/** Holds a secret for one screen. The browser's back cache must not bring it back. */
export function useOneTimeSecret<T>() {
  const [secret, setSecret] = useState<T | null>(null)
  useEffect(() => {
    const drop = () => setSecret(null)
    window.addEventListener('pagehide', drop)
    return () => window.removeEventListener('pagehide', drop)
  }, [])
  return [secret, setSecret] as const
}
