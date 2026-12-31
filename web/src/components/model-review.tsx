import { useEffect, useRef, type ReactNode } from 'react'
import {
  estimatedSpeed,
  fitLabels,
  formatBytes,
  formatTokens,
  hubAccess,
  hubPage,
  parallelLabel,
  suggestionApplies,
  type ModelEffect,
  type ModelFit,
  type ModelPlan,
} from '../lib/models'
import { DiffTable } from './deploy-dialog'
import { FormSection } from './form-page'
import { FitBadge, HubLink } from './model-parts'
import { ReviewFacts, ReviewNotice } from './operation-review'
import { Button } from './ui/button'

/** Moves focus to the review when it opens and says when it replaced an older one. */
export function ReviewRegion({ changed, children }: { changed: boolean; children: ReactNode }) {
  const region = useRef<HTMLDivElement>(null)
  useEffect(() => {
    region.current?.focus({ preventScroll: true })
    window.scrollTo({ top: 0 })
  }, [])
  return (
    <div
      ref={region}
      tabIndex={-1}
      role="region"
      aria-label="Review"
      className="grid min-w-0 gap-4 outline-offset-4 focus-visible:outline-2 focus-visible:outline-ring"
    >
      <div role="status" className="empty:hidden">
        {changed && (
          <ReviewNotice tone="warn" title="The plan changed after you reviewed it">
            Nothing was deployed. This is the new plan; check it and confirm again.
          </ReviewNotice>
        )}
      </div>
      {children}
    </div>
  )
}

const effectKinds: Record<ModelEffect['kind'], string> = {
  workload: 'Application',
  volume: 'Volume',
  gateway: 'Gateway',
  route: 'Route',
  domain: 'Domain',
  key: 'Key',
  environment: 'Environment',
}
const effectActions: Record<ModelEffect['action'], string> = {
  create: 'Create',
  update: 'Update',
  keep: 'Keep',
  delete: 'Delete',
}

export function ModelEffects({
  effects,
  children,
}: {
  effects: ModelEffect[]
  children?: ReactNode
}) {
  return (
    <FormSection title="What will change">
      {children}
      {effects.length ? (
        <ul className="model-effects">
          {effects.map((effect) => (
            <li key={`${effect.kind}/${effect.action}/${effect.name}`}>
              <span className={effect.action === 'delete' ? 'text-destructive' : undefined}>
                {effectActions[effect.action]}
              </span>
              <span>
                <strong>
                  {effectKinds[effect.kind]} <code>{effect.name}</code>
                </strong>
                {effect.detail && <small>{effect.detail}</small>}
              </span>
            </li>
          ))}
        </ul>
      ) : (
        <p>Nothing outside the application configuration changes.</p>
      )}
    </FormSection>
  )
}

export function ReviewChanges({
  changes,
  warnings,
  title = 'Application configuration',
}: {
  changes: ModelPlan['changes']
  // The API sends null when a connection change has nothing to warn about.
  warnings: string[] | null
  title?: string
}) {
  return (
    <>
      {warnings && warnings.length > 0 && (
        <ReviewNotice tone="warn" title={warnings.length === 1 ? 'Warning' : 'Warnings'}>
          <ul className="grid list-disc gap-1 pl-4">
            {warnings.map((warning) => (
              <li key={warning}>{warning}</li>
            ))}
          </ul>
        </ReviewNotice>
      )}
      <FormSection title={title}>
        <DiffTable changes={changes} />
      </FormSection>
    </>
  )
}

export function FitReview({
  fit,
  downloadBytes,
  acknowledged,
  onAcknowledge,
  onSuggestion,
  disabled,
}: {
  fit: ModelFit
  downloadBytes?: number
  acknowledged: boolean
  onAcknowledge: (value: boolean) => void
  onSuggestion?: () => void
  disabled?: boolean
}) {
  const speed = estimatedSpeed(fit)
  const rows = [
    ['Memory', fit.required_memory_bytes, fit.available_memory_bytes],
    ...(fit.accelerator === 'gpu'
      ? [['GPU memory', fit.required_vram_bytes, fit.available_vram_bytes] as const]
      : []),
    ['Disk', fit.required_disk_bytes, fit.available_disk_bytes],
  ] as const
  return (
    <FormSection title="Fit">
      <div className="flex flex-wrap items-center gap-2">
        <FitBadge verdict={fit.verdict} />
        {fit.node ? (
          <span>
            on <code>{fit.node}</code>
          </span>
        ) : (
          fit.available_memory_bytes < 0 && !fit.capacity_hidden && <span>Server unknown</span>
        )}
      </div>
      {fit.reasons.length > 0 && (
        <ul className="grid list-disc gap-1 pl-4" aria-label="Why">
          {fit.reasons.map((reason) => (
            <li key={reason}>{reason}</li>
          ))}
        </ul>
      )}
      <table className="model-fit-table">
        <caption className="sr-only">Required and available capacity</caption>
        <thead>
          <tr>
            <th scope="col">Resource</th>
            <th scope="col">Required</th>
            <th scope="col">Available</th>
          </tr>
        </thead>
        <tbody>
          {rows.map(([label, required, available]) => {
            // An unmeasured value is not zero.
            const known = available > 0 || (available === 0 && fit.verdict !== 'unknown')
            const short = known && available < required
            return (
              <tr key={label}>
                <th scope="row">{label}</th>
                <td>{formatBytes(required)}</td>
                <td className={short ? 'text-destructive' : undefined}>
                  {fit.capacity_hidden
                    ? 'Only administrators see this'
                    : known
                      ? formatBytes(available)
                      : 'Unknown'}
                  {short && ` · ${formatBytes(required - available)} short`}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
      <ReviewFacts
        label="Expected behavior"
        facts={[
          [
            'Runs on',
            fit.accelerator === 'gpu'
              ? `GPU${fit.gpu_product ? ` · ${fit.gpu_product}` : ''}`
              : 'CPU',
          ],
          [
            'Speed',
            <>
              {speed ? `Estimate: ${speed}` : 'No estimate for this server'}
              {fit.performance.note && (
                <small className="block text-muted-foreground">{fit.performance.note}</small>
              )}
            </>,
          ],
          [
            'Weights',
            fit.weights_cached
              ? 'Already on this server'
              : downloadBytes
                ? `${formatBytes(downloadBytes)} to download`
                : 'Downloaded after deployment',
          ],
        ]}
      />
      {fit.warnings.length > 0 && (
        <ReviewNotice tone="warn" title="About this result">
          <ul className="grid list-disc gap-1 pl-4">
            {fit.warnings.map((warning) => (
              <li key={warning}>{warning}</li>
            ))}
          </ul>
        </ReviewNotice>
      )}
      {fit.suggestion && (
        <ReviewNotice title="Suggestion">
          <p>{fit.suggestion.message}</p>
          {onSuggestion && suggestionApplies(fit.suggestion) && (
            <Button className="mt-3" size="sm" disabled={disabled} onClick={onSuggestion}>
              Use this suggestion
            </Button>
          )}
        </ReviewNotice>
      )}
      {fit.verdict === 'unknown' && (
        <label className="review-option">
          <input
            type="checkbox"
            checked={acknowledged}
            disabled={disabled}
            onChange={(event) => onAcknowledge(event.target.checked)}
          />
          <span>
            Deploy without knowing whether it fits
            <small>The model may run slowly or fail to load on this server.</small>
          </span>
        </label>
      )}
    </FormSection>
  )
}

/** Where a Hugging Face model comes from and which exact files will run. */
export function HubSource({ selection }: { selection: ModelPlan['selection'] }) {
  const source = selection.hugging_face
  if (!source) return null
  return (
    <FormSection title="Source">
      <ReviewFacts
        label="Hugging Face"
        facts={[
          ['Publisher', source.repository.split('/')[0]],
          [
            'Model',
            <HubLink key="model" href={hubPage(source.repository)}>
              {source.repository}
            </HubLink>,
          ],
          ['License', source.license || 'Not stated'],
          ['Access', hubAccess(source)],
          [
            'Commit',
            <>
              <code className="[overflow-wrap:anywhere]">{source.commit}</code>
              {source.revision !== source.commit && ` from ${source.revision}`}
            </>,
          ],
          ...source.files.map(
            (file, index) =>
              [
                source.files.length > 1 ? `File ${index + 1}` : 'File',
                <>
                  <code className="[overflow-wrap:anywhere]">{file.path}</code>
                  <small className="block text-muted-foreground">
                    {formatBytes(file.bytes)} · SHA-256{' '}
                    <code className="[overflow-wrap:anywhere]">{file.sha256}</code>
                  </small>
                </>,
              ] as const,
          ),
        ]}
      />
    </FormSection>
  )
}

export function ModelPlanReview({
  plan,
  changed,
  downloadBytes,
  acknowledged,
  onAcknowledge,
  onSuggestion,
  disabled,
}: {
  plan: ModelPlan
  changed: boolean
  downloadBytes?: number
  acknowledged: boolean
  onAcknowledge: (value: boolean) => void
  onSuggestion?: () => void
  disabled?: boolean
}) {
  const { selection } = plan
  return (
    <ReviewRegion changed={changed}>
      <span className="sr-only" role="status">
        Fit result: {fitLabels[plan.fit.verdict]}
      </span>
      <FitReview
        fit={plan.fit}
        downloadBytes={downloadBytes}
        acknowledged={acknowledged}
        onAcknowledge={onAcknowledge}
        onSuggestion={onSuggestion}
        disabled={disabled}
      />
      <HubSource selection={selection} />
      <ModelEffects effects={plan.effects}>
        <ReviewFacts
          label="Model"
          facts={[
            ['Name', <code key="name">{plan.request.name}</code>],
            ['Model', `${selection.catalog_id} · ${selection.quant}`],
            ['Scope', `${plan.request.project} / ${plan.request.environment}`],
            selection.kind === 'chat' && ['Context length', formatTokens(selection.context)],
            selection.kind === 'chat' && ['Requests', parallelLabel(selection.parallel_requests)],
            [
              'Reserved',
              `${formatBytes(selection.memory_mib * 1024 ** 2)} memory · ${selection.cpu_request} to ${selection.cpu_limit} CPU cores · ${selection.volume_gib} GiB volume`,
            ],
          ]}
        />
      </ModelEffects>
      <ReviewChanges changes={plan.changes} warnings={plan.warnings} />
    </ReviewRegion>
  )
}
