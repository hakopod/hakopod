import type { components } from '../lib/api.generated'
import { spotRerun, spotRerunReason } from '../lib/actions-reruns'

type Eviction = components['schemas']['ActionsEviction']

/** A pool's reclaimed spot VMs and what became of their jobs. */
export function SpotInterruptions({ evictions }: { evictions: Eviction[] }) {
  return (
    <ul className="grid min-w-0" aria-label="Spot interruptions">
      {evictions.map((eviction) => (
        <li key={`${eviction.slot_id}/${eviction.instance_id}`} className="runner-row">
          <code className="break-all">
            {eviction.instance_id} {eviction.instance_type}
          </code>
          <span
            className={`wrap-anywhere ${
              eviction.rerun_state === 'failed' ||
              (eviction.rerun_state === 'rerun' && eviction.rerun_error)
                ? 'text-[var(--warn)]'
                : ''
            }`}
          >
            {spotRerun(eviction.rerun_state)}
          </span>
          <time className="muted-text" dateTime={eviction.evicted_at}>
            {new Date(eviction.evicted_at).toLocaleString()}
          </time>
          {eviction.repository && eviction.run_id ? (
            <span className="muted-text wrap-anywhere sm:col-span-full">
              {eviction.repository} run {eviction.run_id}
              {eviction.run_attempt ? ` attempt ${eviction.run_attempt}` : ''}
            </span>
          ) : null}
          {eviction.rerun_error && (
            <p className="m-0 max-w-[72ch] wrap-anywhere sm:col-span-full">
              {spotRerunReason(eviction.rerun_error)}
            </p>
          )}
        </li>
      ))}
    </ul>
  )
}
