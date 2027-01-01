import type { ReactNode } from 'react'
import { Link } from '@tanstack/react-router'
import { ExternalLink } from 'lucide-react'
import type { components } from '../lib/api.generated'
import {
  catalogFitLabel,
  downloadPercent,
  fitLabels,
  formatBytes,
  quantFit,
  type Model,
  type ModelCatalogEntry,
  type ModelConnection,
  type ModelFit,
} from '../lib/models'
import { PageHeader } from './shared'
import { Button } from './ui/button'
import { SelectField } from './ui/select'
import { Badge } from './ui/surfaces'

const fitTones = { fits: 'success', does_not_fit: 'danger', unknown: 'warning' } as const

export function FitBadge({
  verdict,
  label = fitLabels[verdict],
}: {
  verdict: ModelFit['verdict']
  label?: string
}) {
  return <Badge tone={fitTones[verdict]}>{label}</Badge>
}

/** Opens the reviewed disconnect for one application service. */
export function DisconnectLink({
  model,
  connection,
}: {
  model: Pick<Model, 'id' | 'project' | 'environment'>
  connection: ModelConnection
}) {
  return (
    <Button asChild size="sm">
      <Link
        to="/models/$modelId/connect"
        params={{ modelId: model.id }}
        search={{
          project: model.project,
          environment: model.environment,
          disconnect: true,
          application: connection.application_id,
          service: connection.service,
        }}
        aria-label={`Disconnect ${connection.application_name} / ${connection.service}`}
      >
        Disconnect
      </Link>
    </Button>
  )
}

/** Without a public address, a key alone does not make the model reachable from elsewhere. */
export function PrivateAddressNote({
  model,
  admin,
}: {
  model: Pick<Model, 'project' | 'environment' | 'public_url'>
  admin: boolean
}) {
  if (model.public_url) return null
  return (
    <p className="m-0 basis-full">
      This address works only from connected applications. To call the model from elsewhere, turn on
      public access.{' '}
      {admin ? (
        <Link
          className="model-text-link"
          to="/models/gateway"
          search={{ project: model.project, environment: model.environment }}
        >
          Gateway settings
        </Link>
      ) : (
        'Ask an installation administrator to turn on public access.'
      )}
    </p>
  )
}

export function ModelProgress({ model }: { model: Pick<Model, 'name' | 'progress'> }) {
  const percent = downloadPercent(model.progress)
  const { completed_bytes: completed, total_bytes: total } = model.progress
  const amount =
    percent === undefined
      ? completed > 0
        ? `${formatBytes(completed)} downloaded, total size not reported yet`
        : 'Waiting for the download size'
      : `${formatBytes(completed)} of ${formatBytes(total)}`
  return (
    <div className="grid min-w-0 gap-1">
      <div
        className="model-progress"
        role="progressbar"
        aria-label={`Download of ${model.name}`}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={percent}
        aria-valuetext={amount}
        data-indeterminate={percent === undefined || undefined}
      >
        <span style={percent === undefined ? undefined : { width: `${percent}%` }} />
      </div>
      <div className="flex min-w-0 justify-between gap-3 text-xs text-muted-foreground">
        <span>{amount}</span>
        {percent !== undefined && <span className="font-mono">{percent}%</span>}
      </div>
    </div>
  )
}

export function LicenseLink({ license, url }: { license: string; url: string }) {
  return (
    <a
      className="model-text-link"
      href={url}
      target="_blank"
      rel="noreferrer"
      aria-label={`${license} license (opens in a new tab)`}
    >
      {license}
      <ExternalLink size={12} aria-hidden="true" />
    </a>
  )
}

export function HubLink({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a className="model-text-link" href={href} target="_blank" rel="noreferrer">
      {children}
      <ExternalLink size={12} aria-hidden="true" />
      <span className="sr-only">(opens in a new tab)</span>
    </a>
  )
}

/** The versions of one model with their download size and fit, each with its deploy link. */
export function ModelQuants({
  entry,
  search,
  canDeploy,
  suggested,
  named,
}: {
  entry: ModelCatalogEntry
  search: { project: string; environment: string; revision?: string; commit?: string }
  canDeploy: boolean
  suggested?: string
  /** The version that the user's link names. */
  named?: string
}) {
  return (
    <ul className="model-quants" aria-label={`Versions of ${entry.name}`}>
      {entry.quants.map((quant) => {
        const { verdict, reason } = quantFit(quant)
        return (
          <li key={quant.name}>
            <div className="min-w-0">
              <span className="flex flex-wrap items-center gap-2">
                <code className="[overflow-wrap:anywhere]">{quant.name}</code>
                <span>{formatBytes(quant.download_bytes)} download</span>
                <FitBadge verdict={verdict} label={catalogFitLabel(quant)} />
                {(quant.name === suggested || quant.name === named) && (
                  <span className="text-xs text-muted-foreground">
                    {quant.name === suggested ? 'Suggested' : 'From your link'}
                  </span>
                )}
              </span>
              {verdict !== 'fits' && reason && (
                <span className="block text-xs text-muted-foreground">{reason}</span>
              )}
            </div>
            {canDeploy && (
              <Button asChild size="sm">
                <Link
                  to="/models/new"
                  search={{
                    project: search.project,
                    environment: search.environment,
                    model: entry.id,
                    quant: quant.name,
                    revision: search.revision,
                    commit: search.commit,
                  }}
                  aria-label={`Deploy ${entry.name} ${quant.name}, ${catalogFitLabel(quant)}`}
                >
                  Deploy
                </Link>
              </Button>
            )}
          </li>
        )
      })}
    </ul>
  )
}

export function ModelScopeFields({
  projects,
  project,
  environment,
  disabled,
  onChange,
}: {
  projects: components['schemas']['Project'][]
  project: string
  environment: string
  disabled?: boolean
  onChange: (next: { project: string; environment: string }) => void
}) {
  const chosen = projects.find((item) => item.name === project)
  const environments = chosen?.environments || []
  return (
    <div className="grid min-w-0 gap-4 sm:grid-cols-2">
      <label>
        Project
        <SelectField
          label="Project"
          required
          value={chosen ? project : ''}
          disabled={disabled}
          onValueChange={(value) =>
            onChange({
              project: value,
              environment:
                projects.find((item) => item.name === value)?.environments[0]?.name || '',
            })
          }
          options={[
            { value: '', label: 'Choose a project' },
            ...projects.map((item) => ({
              value: item.name,
              label: item.display_name || item.name,
            })),
          ]}
        />
      </label>
      <label>
        Environment
        <SelectField
          label="Environment"
          required
          value={environments.some((item) => item.name === environment) ? environment : ''}
          disabled={disabled || !chosen}
          onValueChange={(value) => onChange({ project, environment: value })}
          options={[
            { value: '', label: 'Choose an environment' },
            ...environments.map((item) => ({ value: item.name, label: item.name })),
          ]}
        />
      </label>
    </div>
  )
}

export function ModelPageState({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="ops-page">
      <PageHeader title={title} />
      {children}
    </div>
  )
}
