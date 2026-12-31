import { useId, useState } from 'react'
import { Link, useNavigate } from '@tanstack/react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { client, unwrap } from '../lib/client'
import {
  applySuggestion,
  canManageModels,
  catalogFitApplies,
  defaultModelName,
  fitLabels,
  formatBytes,
  formatTokens,
  fromHuggingFace,
  gatewayProject,
  modelNamePattern,
  parallelChoice,
  parallelChoices,
  parallelLabel,
  planBlocker,
  quantFit,
  useHuggingFaceModel,
  useModelCatalog,
  useReviewedPlan,
  type HuggingFaceModel,
  type ModelCatalog,
  type ModelCatalogEntry,
  type ModelCatalogQuant,
  type ModelPlan,
  type ModelRequest,
} from '../lib/models'
import { useProjects } from '../lib/projects'
import { useScope } from '../lib/scope'
import { FormError, FormPage, FormSection } from './form-page'
import { FitBadge, LicenseLink, ModelPageState, ModelScopeFields } from './model-parts'
import { ModelPlanReview } from './model-review'
import { ReviewNotice } from './operation-review'
import { ResourceEmpty, ResourceError } from './resource-card'
import { Loading } from './shared'
import { Button } from './ui/button'
import { Input } from './ui/input'
import { SelectField } from './ui/select'

export type DeploySearch = {
  project: string
  environment: string
  model?: string
  quant?: string
  revision?: string
  commit?: string
}

export function ModelDeploy({ initial }: { initial: DeploySearch }) {
  const catalog = useModelCatalog()
  const { identity } = useScope()
  const hub = fromHuggingFace(initial.model)
  const scoped = Boolean(initial.project && initial.environment)
  const source = useHuggingFaceModel(initial, hub && scoped)
  const lookup = {
    project: initial.project,
    environment: initial.environment,
    model: initial.model,
    revision: initial.revision,
  }
  if (catalog.isPending || (hub && scoped && source.isPending))
    return (
      <ModelPageState title="Deploy model">
        <Loading />
      </ModelPageState>
    )
  if (!catalog.data)
    return (
      <ModelPageState title="Deploy model">
        <ResourceError
          error={catalog.error}
          retry={() => void catalog.refetch()}
          subject="the model catalog"
        />
      </ModelPageState>
    )
  if (catalog.data.gateway_status === 'absent' && !identity.admin)
    return (
      <ModelPageState title="Deploy model">
        <ResourceEmpty
          icon="lock"
          title="The first model needs an administrator"
          description="It also creates the model gateway for this installation. Ask an installation administrator to deploy it; you can deploy models afterwards."
        />
      </ModelPageState>
    )
  if (!hub) return <DeployForm catalog={catalog.data} initial={initial} />
  if (!source.data?.entry)
    return (
      <ModelPageState title="Deploy model">
        {source.error && (
          <ResourceError
            error={source.error}
            retry={() => void source.refetch()}
            subject="the model on Hugging Face"
          />
        )}
        <ResourceEmpty
          icon="search"
          title="Look up the model first"
          description="The lookup shows what the model offers and what can run here."
          action={
            <Button asChild variant="primary">
              <Link to="/models/hugging-face" search={lookup}>
                Look up on Hugging Face
              </Link>
            </Button>
          }
        />
      </ModelPageState>
    )
  return (
    <DeployForm
      catalog={{ ...catalog.data, items: [source.data.entry, ...catalog.data.items] }}
      source={source.data}
      initial={{ ...initial, model: source.data.entry.id }}
    />
  )
}

function DeployForm({
  catalog,
  source,
  initial,
}: {
  catalog: ModelCatalog
  source?: HuggingFaceModel
  initial: DeploySearch
}) {
  const { identity } = useScope()
  const projects = useProjects()
  const navigate = useNavigate()
  const cache = useQueryClient()
  const footerNote = useId()
  const first = catalog.items.find((entry) => entry.id === initial.model)
  const [request, setRequest] = useState<ModelRequest>({
    project: initial.project,
    environment: initial.environment,
    name: first ? defaultModelName(first.id) : '',
    catalog_id: first?.id || '',
    quant:
      first?.quants.find((quant) => quant.name === initial.quant)?.name ||
      first?.default_quant ||
      '',
    context: first?.default_context,
    accelerator: 'auto',
    ...(source ? { revision: source.revision, commit: source.commit } : {}),
  })
  const flow = useReviewedPlan<ModelRequest, ModelPlan, { id: string }>({
    plan: (body) => unwrap(client.POST('/models/plan', { body })),
    submit: ({ input, plan, key, acknowledged }) =>
      unwrap(
        client.POST('/models', {
          params: { header: { 'Idempotency-Key': key } },
          body: {
            // The automatic number depends on free memory, so name the reviewed one.
            request: { ...input, parallel_requests: plan.selection.parallel_requests },
            plan_digest: plan.plan_digest,
            acknowledge_unknown_fit: acknowledged,
          },
        }),
      ),
    done: (model) => {
      void cache.invalidateQueries({ queryKey: ['models'] })
      void navigate({
        to: '/models/$modelId',
        params: { modelId: model.id },
        search: { project: request.project, environment: request.environment },
      })
    },
  })
  const allowed = (projects.data?.items || []).filter(
    (project) => project.name !== gatewayProject && canManageModels(identity, project.name),
  )
  const project = allowed.find((item) => item.name === request.project)
  const environment = project?.environments.find((item) => item.name === request.environment)
  const nodes = useQuery({
    queryKey: ['placement-nodes', request.project, request.environment, ''],
    queryFn: ({ signal }) =>
      unwrap(
        client.GET('/placement/nodes', {
          signal,
          params: { query: { project: request.project, environment: request.environment } },
        }),
      ),
    enabled: Boolean(environment),
    staleTime: 30000,
  })
  const entry = catalog.items.find((item) => item.id === request.catalog_id)
  const quant = entry?.quants.find((item) => item.name === request.quant)
  const defaults = entry && catalogFitApplies(request, entry)
  const change = (next: Partial<ModelRequest>) => setRequest((current) => ({ ...current, ...next }))
  const choose = (id: string) => {
    const next = catalog.items.find((item) => item.id === id)
    change({
      catalog_id: id,
      quant: next?.default_quant || '',
      context: next?.default_context,
      parallel_requests: undefined,
      revision: source && id === source.entry?.id ? source.revision : undefined,
      commit: source && id === source.entry?.id ? source.commit : undefined,
      name:
        !request.name || request.name === defaultModelName(request.catalog_id)
          ? defaultModelName(id)
          : request.name,
    })
  }
  const { plan } = flow
  const blocker = plan ? planBlocker(plan, flow.acknowledged) : ''
  if (projects.isPending)
    return (
      <ModelPageState title="Deploy model">
        <Loading />
      </ModelPageState>
    )
  if (!projects.data)
    return (
      <ModelPageState title="Deploy model">
        <ResourceError
          error={projects.error}
          retry={() => void projects.refetch()}
          subject="projects"
        />
      </ModelPageState>
    )
  if (!allowed.length)
    return (
      <ModelPageState title="Deploy model">
        <ResourceEmpty
          icon="lock"
          title="Deploying a model requires deployment access"
          description="Ask a project administrator for access, or create a project first."
        />
      </ModelPageState>
    )
  return (
    <FormPage title={plan ? `Review ${plan.request.name}` : 'Deploy model'} breadcrumbs={[]}>
      <form
        className="settings-task-form min-w-0"
        onSubmit={(event) => {
          event.preventDefault()
          if (!plan) void flow.review(request)
          else if (!blocker) void flow.submit()
        }}
      >
        {plan ? (
          <ModelPlanReview
            key={plan.plan_digest}
            plan={plan}
            changed={flow.changed}
            downloadBytes={
              catalog.items
                .find((item) => item.id === plan.selection.catalog_id)
                ?.quants.find((item) => item.name === plan.selection.quant)?.download_bytes
            }
            acknowledged={flow.acknowledged}
            onAcknowledge={flow.setAcknowledged}
            disabled={flow.busy}
            onSuggestion={() => {
              const next = applySuggestion(request, plan.fit.suggestion!)
              setRequest(next)
              void flow.review(next)
            }}
          />
        ) : (
          <>
            <FormSection title="Model">
              <div className="grid min-w-0 gap-4 sm:grid-cols-2">
                <label>
                  Model
                  <SelectField
                    label="Model"
                    required
                    value={request.catalog_id}
                    disabled={flow.busy}
                    onValueChange={choose}
                    options={[
                      { value: '', label: 'Choose a model' },
                      ...catalog.items.map((item) => ({
                        value: item.id,
                        label: `${item.name} · ${item.kind === 'chat' ? 'Chat' : 'Embedding'}${fromHuggingFace(item.id) ? ' · Hugging Face' : ''}`,
                      })),
                    ]}
                  />
                </label>
                <label>
                  Quantization
                  <SelectField
                    label="Quantization"
                    required
                    value={request.quant}
                    disabled={flow.busy || !entry}
                    aria-describedby="model-quant-help"
                    onValueChange={(value) => change({ quant: value })}
                    options={[
                      { value: '', label: 'Choose a quantization' },
                      ...(entry?.quants || []).map((item) => ({
                        value: item.name,
                        label: `${item.name} · ${formatBytes(item.download_bytes)}${defaults ? ` · ${fitLabels[quantFit(item).verdict]}` : ''}`,
                      })),
                    ]}
                  />
                  <span className="field-help" id="model-quant-help">
                    Smaller versions need less memory and lose some answer quality.
                  </span>
                </label>
              </div>
              {entry && quant && <SelectedFit request={request} entry={entry} quant={quant} />}
            </FormSection>
            <FormSection title="Name and placement">
              <label>
                Name
                <Input
                  required
                  value={request.name}
                  maxLength={40}
                  pattern={modelNamePattern}
                  autoComplete="off"
                  spellCheck={false}
                  disabled={flow.busy}
                  aria-describedby="model-name-help"
                  onChange={(event) => change({ name: event.target.value })}
                />
                <span className="field-help" id="model-name-help">
                  Applications send this name in each request. It must be unique in this
                  installation. Use 1–40 lowercase letters, digits or hyphens, starting with a
                  letter.
                </span>
              </label>
              <ModelScopeFields
                projects={allowed}
                project={request.project}
                environment={request.environment}
                disabled={flow.busy}
                onChange={(next) =>
                  // Servers are listed for one environment.
                  change({ ...next, node: undefined })
                }
              />
            </FormSection>
            <FormSection title="Runtime">
              <div className="grid min-w-0 items-start gap-4 sm:grid-cols-2">
                <label>
                  Context length
                  <SelectField
                    label="Context length"
                    value={String(request.context || entry?.default_context || '')}
                    disabled={flow.busy || !entry}
                    onValueChange={(value) => change({ context: Number(value) })}
                    options={(entry?.contexts || []).map((tokens) => ({
                      value: String(tokens),
                      label: `${formatTokens(tokens)}${tokens === entry?.default_context ? ' (default)' : ''}`,
                    }))}
                  />
                  <span className="field-help">
                    How much text one request can hold. A longer context reserves more memory.
                  </span>
                </label>
                {entry?.kind !== 'embedding' && (
                  <label>
                    Requests at once
                    <SelectField
                      label="Requests at once"
                      value={String(request.parallel_requests || '')}
                      disabled={flow.busy || !entry}
                      onValueChange={(value) =>
                        change({ parallel_requests: parallelChoice(value) })
                      }
                      options={[
                        { value: '', label: 'Automatic' },
                        ...parallelChoices.map((requests) => ({
                          value: String(requests),
                          label: parallelLabel(requests),
                        })),
                      ]}
                    />
                    <span className="field-help">
                      More requests wait less for each other, and each one reserves memory for its
                      own context. Automatic uses spare memory.
                    </span>
                  </label>
                )}
                <label>
                  Accelerator
                  <SelectField
                    label="Accelerator"
                    value={request.accelerator || 'auto'}
                    disabled={flow.busy}
                    onValueChange={(value) =>
                      change({ accelerator: value as ModelRequest['accelerator'] })
                    }
                    options={[
                      { value: 'auto', label: 'Automatic' },
                      { value: 'cpu', label: 'CPU only' },
                      { value: 'gpu', label: 'NVIDIA GPU' },
                    ]}
                  />
                  <span className="field-help">
                    {entry?.gpu_recommended
                      ? 'A GPU is recommended for this model.'
                      : 'Automatic uses a free GPU when the whole model fits on it.'}
                  </span>
                </label>
              </div>
              <details className="config-details">
                <summary>Advanced</summary>
                <div className="grid gap-2 pt-3">
                  <label>
                    Server
                    <SelectField
                      label="Server"
                      value={request.node || ''}
                      disabled={flow.busy}
                      onValueChange={(value) => change({ node: value || undefined })}
                      options={[
                        { value: '', label: 'Chosen by the fit check' },
                        ...(nodes.data?.items || []).map((node) => ({
                          value: node.name,
                          label: node.available
                            ? node.name
                            : `${node.name} · ${node.reason || 'unavailable'}`,
                          disabled: !node.available,
                        })),
                      ]}
                    />
                  </label>
                  {nodes.error && (
                    <p className="field-help">
                      The server list could not be read. The fit check still chooses a server.
                    </p>
                  )}
                </div>
              </details>
            </FormSection>
            {!catalog.inventory_available && (
              <ReviewNotice tone="warn" title="Fit is unknown right now">
                Hakopod could not read the servers in this installation. The review checks again.
              </ReviewNotice>
            )}
          </>
        )}
        {flow.error && <FormError>{flow.error}</FormError>}
        <div className="form-footer">
          {blocker && (
            <p className="dialog-footer-note" id={footerNote}>
              {blocker}
            </p>
          )}
          {plan ? (
            <Button disabled={flow.busy} onClick={flow.edit}>
              Back to settings
            </Button>
          ) : (
            <Button
              disabled={flow.busy}
              onClick={() =>
                void (source
                  ? navigate({
                      to: '/models/hugging-face',
                      search: {
                        project: initial.project,
                        environment: initial.environment,
                        model: source.repository,
                        revision: initial.revision,
                      },
                    })
                  : navigate({
                      to: '/models/catalog',
                      search: { project: initial.project, environment: initial.environment },
                    }))
              }
            >
              {source ? 'Back to versions' : 'Cancel'}
            </Button>
          )}
          <Button
            type="submit"
            variant="primary"
            aria-busy={flow.busy || undefined}
            aria-describedby={blocker ? footerNote : undefined}
            disabled={flow.busy || (plan ? Boolean(blocker) : !entry || !project || !environment)}
          >
            {plan
              ? flow.busy
                ? 'Working…'
                : `Deploy ${plan.request.name}`
              : flow.busy
                ? 'Checking fit…'
                : 'Review'}
          </Button>
        </div>
      </form>
    </FormPage>
  )
}

/** The catalog's fit for the chosen version, only while the settings are the ones it was made for. */
export function SelectedFit({
  request,
  entry,
  quant,
}: {
  request: ModelRequest
  entry: ModelCatalogEntry
  quant: ModelCatalogQuant
}) {
  const fit = quantFit(quant)
  return (
    <div className="flex flex-wrap items-center gap-2" role="status">
      {catalogFitApplies(request, entry) ? (
        <>
          <FitBadge verdict={fit.verdict} />
          {fit.verdict !== 'fits' && fit.reason && <span>{fit.reason}</span>}
        </>
      ) : (
        <span>Review checks these settings</span>
      )}
      <span className="text-muted-foreground">
        {entry.parameters} parameters ·{' '}
        <LicenseLink license={entry.license} url={entry.license_url} />
      </span>
    </div>
  )
}
