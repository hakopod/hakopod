import type { components } from './api.generated'

type RerunState = components['schemas']['ActionsEviction']['rerun_state']

const text: Record<RerunState, string> = {
  searching: 'Looking for the job',
  waiting: 'Waiting for the run to finish',
  rerun: 'Rerun started',
  already_rerun: 'Rerun by someone else',
  no_job: 'No job was running',
  finished: 'Job had finished',
  cancelled: 'Run was cancelled',
  superseded: 'Not rerun, a newer run exists',
  failed: 'Not rerun',
  unchecked: 'Not checked',
}

/** What became of the job on a reclaimed spot VM. */
export const spotRerun = (state: RerunState) => text[state] ?? 'Not checked'

/** Why, without the words that the state already says. */
export function spotRerunReason(error = '') {
  const reason = error.replace(/^Not rerun: /, '')
  return reason.charAt(0).toUpperCase() + reason.slice(1)
}
