import { Link } from '@tanstack/react-router'
import { useQuery } from '@tanstack/react-query'
import { Status as HatchStatus, type StatusTone } from '@hakopod/hatch-ui/components/status'
import type { components } from '../lib/api.generated'
import { relative, timestamp } from '../lib/api'
import { client, unwrap } from '../lib/client'
import { frameworkLabel } from './framework-build-fields'
import { Icon } from './icons'
import { Button } from './ui/button'

// Labels and states shared by the source build list, detail and form. Styles live in builds.css.

type Build = components['schemas']['BuildConfig']
type Detail = components['schemas']['BuildDetail']
type Run = components['schemas']['BuildRun']

export const providerName = (provider: Build['provider']) =>
  provider === 'gitlab' ? 'GitLab' : 'GitHub'
export const providerRunner = (provider: Build['provider']) =>
  provider === 'gitlab' ? 'GitLab CI' : 'GitHub Actions'

// A mask in currentColor, so the mark follows the text color in both themes.
export function ProviderMark({ provider, size = 14 }: { provider: string; size?: number }) {
  return (
    <span
      aria-hidden="true"
      className="provider-mark"
      style={{
        width: size,
        height: size,
        maskImage: `url(/icons/${provider === 'gitlab' ? 'gitlab' : 'github'}.svg)`,
      }}
    />
  )
}

export function buildMethodLabel(build: Pick<Build, 'mode' | 'preset' | 'framework'>): string {
  if (build.mode === 'framework') return frameworkLabel(build.framework?.framework || '')
  if (build.mode === 'buildpacks') return `Buildpacks · ${build.preset}`
  return 'Dockerfile'
}

// The generated workflow must be committed before a configuration revision can build.
export function workflowState(
  build: Pick<Build, 'revision' | 'installed_revision' | 'approval_ended_at'>,
): {
  status: string
  tone: StatusTone
  installed: boolean
} {
  if (build.installed_revision === build.revision)
    return { status: 'Workflow installed', tone: 'success', installed: true }
  if (build.approval_ended_at)
    return { status: 'Stopped, needs approval', tone: 'warning', installed: false }
  if (build.installed_revision > 0)
    return { status: 'Workflow update required', tone: 'warning', installed: false }
  return { status: 'Workflow not installed', tone: 'warning', installed: false }
}

// Provider states we do not recognise are shown as reported, never as progress.
export function runState(run: Pick<Run, 'status' | 'conclusion'>): [string, StatusTone] {
  if (run.conclusion === 'success') return ['Succeeded', 'success']
  if (run.conclusion === 'timed_out') return ['Timed out', 'error']
  if (run.conclusion === 'failure' || run.status === 'failed') return ['Failed', 'error']
  if (run.conclusion === 'cancelled' || run.status === 'cancelled') return ['Cancelled', 'neutral']
  if (run.status === 'in_progress') return ['Building', 'running']
  if (run.status === 'dispatching') return ['Dispatching', 'running']
  if (run.status === 'cancelling') return ['Cancelling', 'running']
  if (run.status === 'queued') return ['Queued', 'neutral']
  if (run.status === 'dispatch_unknown') return ['Dispatch not confirmed', 'warning']
  const raw = (run.conclusion || run.status || 'unknown').replaceAll('_', ' ')
  return [raw.charAt(0).toUpperCase() + raw.slice(1), 'neutral']
}

export function StateLabel({
  label,
  tone,
  small = true,
}: {
  label: string
  tone: StatusTone
  small?: boolean
}) {
  return (
    <HatchStatus tone={tone} className={`hako-status ${small ? 'hako-status-small' : ''}`}>
      {label}
    </HatchStatus>
  )
}

export function RunStatus({ run, small = true }: { run: Run; small?: boolean }) {
  const [label, tone] = runState(run)
  return <StateLabel label={label} tone={tone} small={small} />
}

export function WorkflowStatus({ build, small = true }: { build: Build; small?: boolean }) {
  const state = workflowState(build)
  return <StateLabel label={state.status} tone={state.tone} small={small} />
}

/** Why a saved configuration does not build, and who has to do what. */
export function WorkflowAttention({ build }: { build: Detail }) {
  const stopped = build.approval_ended_at
  const [title, reason] = stopped
    ? [
        'This build is stopped until an administrator approves it',
        `An upgrade stopped it on ${timestamp(stopped)}, because a migration had installed its workflow for someone without permission to change ${build.repository}. Pushes no longer build or deploy. The running application is not affected.`,
      ]
    : build.installed_revision > 0
      ? [
          'Commit the updated workflow before the next build',
          `${build.repository} still runs the workflow for configuration r${build.installed_revision}. Configuration r${build.revision} builds only after its workflow is committed.`,
        ]
      : [
          'Install the workflow before building',
          `Configuration r${build.revision} is saved, but its ${providerRunner(build.provider)} workflow is not installed in ${build.repository}.${build.auto_build ? ' Until then, pushes do not build.' : ''}`,
        ]
  const next = stopped
    ? build.can_install
      ? 'Check the repository, then review and install the workflow to start it again.'
      : 'Ask an installation administrator to open this page and install the workflow.'
    : build.can_install
      ? ''
      : 'An installation administrator must commit it.'
  return (
    <div className="build-attention" data-tone="warning" role="status">
      <Icon name="alert" size={18} />
      <div className="build-attention-body">
        <h2>{title}</h2>
        <p>
          {reason} {next}
        </p>
        {build.ignored_push_at && (
          <p>
            The push of <code>{build.ignored_push_commit?.slice(0, 9)}</code> to{' '}
            <code>{build.branch}</code> was not built ·{' '}
            <time dateTime={build.ignored_push_at} title={timestamp(build.ignored_push_at)}>
              {relative(build.ignored_push_at)}
            </time>
          </p>
        )}
      </div>
    </div>
  )
}

/** Tells on the application page that new commits no longer reach the application. */
export function StoppedBuilds({
  application,
}: {
  application: { id: string; name: string; project: string; environment: string }
}) {
  const { id, name, project, environment } = application
  const builds = useQuery({
    queryKey: ['builds', project, environment],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/builds', { signal, params: { query: { project, environment } } })),
    staleTime: 60_000,
  })
  const stopped = (builds.data?.items || []).filter(
    // A build is linked to its application by its first deployment, until then by name.
    (build) =>
      (build.application_id ? build.application_id === id : build.name === name) &&
      build.approval_ended_at,
  )
  return stopped.map((build) => (
    <section
      key={build.id}
      className="build-attention"
      data-tone="warning"
      aria-label={`Stopped source build of ${build.service}`}
    >
      <Icon name="alert" size={18} />
      <div className="build-attention-body">
        <h2>The source build of {build.service} is stopped</h2>
        <p>
          New commits do not reach this application until an administrator approves the build. The
          running version is not affected.
        </p>
        <div className="build-attention-actions">
          <Button asChild size="sm">
            <Link to="/builds/$buildId" params={{ buildId: build.id }}>
              Open build
            </Link>
          </Button>
        </div>
      </div>
    </section>
  ))
}
