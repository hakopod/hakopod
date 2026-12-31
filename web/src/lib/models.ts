import { useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { components } from './api.generated'
import { APIError, message } from './api'
import { client, unwrap } from './client'
import { canAccess } from './scope'
import type { Identity } from './types'

export type Model = components['schemas']['Model']
export type ModelCatalog = components['schemas']['ModelCatalog']
export type ModelCatalogEntry = components['schemas']['ModelCatalogEntry']
export type ModelCatalogQuant = components['schemas']['ModelCatalogQuant']
export type ModelFit = components['schemas']['ModelFit']
export type ModelEffect = components['schemas']['ModelEffect']
export type ModelPlan = components['schemas']['ModelPlan']
export type ModelRequest = components['schemas']['ModelRequest']
export type ModelConnection = components['schemas']['ModelConnection']
export type ModelConnectionPlan = components['schemas']['ModelConnectionPlan']
export type ModelConnectionRequest = components['schemas']['ModelConnectionRequest']
export type ModelKey = components['schemas']['ModelKey']
export type ModelGateway = components['schemas']['ModelGateway']
export type HuggingFaceModel = components['schemas']['HuggingFaceModel']
export type ModelGatewayPlan = components['schemas']['ModelGatewayPlan']

// The gateway's own project never holds user models.
export const gatewayProject = 'model-gateway'
export const engineService = 'engine'
export const modelNamePattern = '[a-z]([a-z0-9\\-]{0,38}[a-z0-9])?'

export const modelSearch = (search: Record<string, unknown>) => ({
  project: typeof search.project === 'string' ? search.project : '',
  environment: typeof search.environment === 'string' ? search.environment : '',
})

export const modelText = (value: unknown, limit: number) =>
  typeof value === 'string' && value ? value.slice(0, limit) : undefined

const changing = ['deploying', 'downloading', 'loading', 'publishing', 'stopping', 'deleting']
export const modelChanging = (model: Pick<Model, 'status'>) => changing.includes(model.status)
export const modelPollInterval = (models?: Pick<Model, 'status'>[]) =>
  models?.some(modelChanging) ? 2000 : 5000

export function canManageModels(identity: Identity, project: string) {
  return !identity.application && canAccess(identity, project, 'deployments:write')
}

export function useModelCatalog(enabled = true) {
  return useQuery({
    queryKey: ['model-catalog'],
    queryFn: ({ signal }) => unwrap(client.GET('/models/catalog', { signal })),
    enabled,
    staleTime: 30000,
    gcTime: 0,
  })
}
export function useModels(project: string, environment: string, enabled = true) {
  return useQuery({
    queryKey: ['models', project, environment],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/models', { signal, params: { query: { project, environment } } })),
    enabled: enabled && Boolean(project && environment),
    refetchInterval: (query) => modelPollInterval(query.state.data?.items),
    gcTime: 0,
  })
}
export function useModel(id?: string) {
  return useQuery({
    queryKey: ['model', id],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/models/{id}', { signal, params: { path: { id: id! } } })),
    enabled: Boolean(id),
    refetchInterval: (query) =>
      modelPollInterval(query.state.data ? [query.state.data] : undefined),
    gcTime: 0,
  })
}
export function useModelConnections(id: string) {
  return useQuery({
    queryKey: ['model-connections', id],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/models/{id}/connections', { signal, params: { path: { id } } })),
    refetchInterval: 15000,
    gcTime: 0,
  })
}
export function useModelKeys(id: string) {
  return useQuery({
    queryKey: ['model-keys', id],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/models/{id}/keys', { signal, params: { path: { id } } })),
    gcTime: 0,
  })
}
export function useModelGateway(enabled = true) {
  return useQuery({
    queryKey: ['model-gateway'],
    queryFn: ({ signal }) => unwrap(client.GET('/model-gateway', { signal })),
    enabled,
    refetchInterval: (query) => (query.state.data?.status === 'deploying' ? 2000 : 10000),
    gcTime: 0,
  })
}

/** Looks a model up on Hugging Face, with the environment's saved token when it needs one. */
export function useHuggingFaceModel(
  lookup: {
    project: string
    environment: string
    model?: string
    revision?: string
    commit?: string
  },
  enabled: boolean,
) {
  const { project, environment, model = '', revision, commit } = lookup
  return useQuery({
    queryKey: ['hugging-face', project, environment, model, revision, commit],
    queryFn: ({ signal }) =>
      unwrap(
        client.GET('/models/hugging-face', {
          signal,
          params: { query: { project, environment, model, revision, commit } },
        }),
      ),
    enabled: enabled && Boolean(model),
    // Asking again changes nothing until the user changes the model or the token.
    retry: false,
    refetchOnWindowFocus: false,
    staleTime: 60000,
    gcTime: 0,
  })
}
export function useHuggingFaceToken(project: string, environment: string) {
  return useQuery({
    queryKey: ['hugging-face-token', project, environment],
    queryFn: ({ signal }) =>
      unwrap(
        client.GET('/models/hugging-face/token', {
          signal,
          params: { query: { project, environment } },
        }),
      ),
    gcTime: 0,
  })
}

/** Models from Hugging Face are named hf.co/owner/name; catalog IDs never hold a slash. */
export const fromHuggingFace = (id?: string) => Boolean(id?.includes('/'))
/** Built from the owner and name only, so a pasted address never becomes a link. */
export function hubPage(model: string) {
  const [, owner, name] =
    /^(?:https?:\/\/)?(?:www\.)?(?:(?:huggingface\.co|hf\.co)\/)?([\w.-]+)\/([\w.-]+)/.exec(
      model.trim(),
    ) || []
  return owner && name
    ? `https://huggingface.co/${encodeURIComponent(owner)}/${encodeURIComponent(name)}`
    : 'https://huggingface.co'
}
export const hubAccess = (model: { gated?: string; private?: boolean }) =>
  model.private
    ? 'Private'
    : model.gated === 'manual'
      ? 'Gated. The publisher approves each request.'
      : model.gated === 'auto'
        ? "Gated. The publisher's terms must be accepted."
        : 'Public'
/** The answers of Hugging Face that a saved, replaced or better token can change. */
export const hubTokenHelps = (code: string) =>
  [
    'hugging_face_token_required',
    'hugging_face_token_refused',
    'hugging_face_terms_required',
    'hugging_face_not_found',
  ].includes(code)

/** The context lengths a model from Hugging Face offers, as its catalog entry lists them. */
export function hubContexts(length: number) {
  const sizes = [2048, 4096, 8192, 16384, 32768, 65536, 131072].filter((size) => size <= length)
  return sizes.length ? sizes : [length]
}

export function formatBytes(bytes: number) {
  // The API sends -1 for a value it could not measure or may not show.
  if (bytes < 0) return 'unknown'
  const gib = bytes / 1024 ** 3
  if (gib >= 1) return `${gib.toFixed(gib >= 100 ? 0 : 1)} GiB`
  const mib = bytes / 1024 ** 2
  return mib >= 1 || bytes === 0 ? `${Math.round(mib)} MiB` : '< 1 MiB'
}
export const formatTokens = (tokens: number) => `${tokens.toLocaleString('en-US')} tokens`

// Undefined until the engine reports a size, so an unknown total never reads as 0%.
export function downloadPercent({ completed_bytes, total_bytes }: Model['progress']) {
  if (total_bytes <= 0) return undefined
  return Math.floor((Math.min(Math.max(completed_bytes, 0), total_bytes) / total_bytes) * 100)
}

export const fitLabels = {
  fits: 'Fits',
  does_not_fit: 'Does not fit',
  unknown: 'Cannot tell',
} as const

/** Names the processor of a catalog fit, which is the default way to run the model. */
export const catalogFitLabel = (quant: ModelCatalogQuant) =>
  quant.fit?.verdict === 'fits'
    ? `Fits on ${quant.fit.accelerator === 'gpu' ? 'GPU' : 'CPU'}`
    : fitLabels[quant.fit?.verdict || 'unknown']

/** A catalog fit only holds for the default context, automatic accelerator and any server. */
export const catalogFitApplies = (request: ModelRequest, entry: ModelCatalogEntry) =>
  (!request.context || request.context === entry.default_context) &&
  (!request.accelerator || request.accelerator === 'auto') &&
  (request.parallel_requests || 1) === 1 &&
  !request.node

export function quantFit(quant: ModelCatalogQuant) {
  if (!quant.fit)
    return {
      verdict: 'unknown' as const,
      reason: 'The servers in this installation could not be read.',
    }
  return {
    verdict: quant.fit.verdict,
    reason: quant.fit.reasons[0] || quant.fit.suggestion?.message || '',
  }
}

export function filterCatalog(items: ModelCatalogEntry[], kind: string, fits: boolean) {
  return items.filter(
    (entry) =>
      (!kind || entry.kind === kind) &&
      (!fits || entry.quants.some((quant) => quant.fit?.verdict === 'fits')),
  )
}

export function estimatedSpeed({ performance }: ModelFit) {
  const { low_tokens_per_second: low, high_tokens_per_second: high } = performance
  if (performance.class === 'unknown' || high <= 0) return undefined
  return low === high ? `${high} tokens per second` : `${low} to ${high} tokens per second`
}

// Catalog IDs may hold characters a route name cannot.
export function defaultModelName(id: string) {
  return (fromHuggingFace(id) ? id.split('/').pop()! : id)
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/-gguf$/, '')
    .replace(/^[^a-z]+/, '')
    .slice(0, 40)
    .replace(/-+$/, '')
}

export function applySuggestion(
  request: ModelRequest,
  suggestion: NonNullable<ModelFit['suggestion']>,
): ModelRequest {
  const id = suggestion.catalog_id || request.catalog_id
  // Another model has its own files, so the reviewed revision and commit stay behind.
  const { revision: _revision, commit: _commit, ...unpinned } = request
  return {
    ...(id === request.catalog_id ? request : unpinned),
    catalog_id: id,
    quant: suggestion.quant || request.quant,
    // A context chosen for another model may not exist in the suggested one.
    context: suggestion.context || (id === request.catalog_id ? request.context : undefined),
    accelerator: suggestion.accelerator || request.accelerator,
    parallel_requests: suggestion.parallel_requests || request.parallel_requests,
    // Keep a name the user typed; follow the model when the name was only the default.
    name:
      request.name === defaultModelName(request.catalog_id) ? defaultModelName(id) : request.name,
  }
}

/** How many requests a chat model can answer at the same time. */
export const parallelChoices = [1, 2, 4] as const
export const parallelChoice = (value: string) =>
  parallelChoices.find((requests) => String(requests) === value)
export const parallelLabel = (requests?: number) =>
  (requests || 1) === 1 ? 'One at a time' : `${requests} at once`

export const suggestionApplies = (suggestion?: ModelFit['suggestion']) =>
  Boolean(
    suggestion &&
    (suggestion.catalog_id || suggestion.quant || suggestion.context || suggestion.accelerator),
  )

/** Why the reviewed plan cannot be deployed yet, or an empty string when it can. */
export function planBlocker(plan: Pick<ModelPlan, 'fit'>, acknowledged: boolean) {
  if (plan.fit.verdict === 'does_not_fit')
    return `Does not fit: ${plan.fit.reasons[0] || 'no server has enough free capacity.'}`
  if (plan.fit.verdict === 'unknown' && !acknowledged)
    return 'Confirm above that you want to deploy without knowing whether it fits.'
  return ''
}

// The full digests are listed beside the approval, so sentences that only repeat them are left out.
export const withoutDigests = (text: string) =>
  text
    .split(/(?<=\.)\s+/)
    .filter((sentence) => !/\b[a-f0-9]{64}\b/.test(sentence))
    .join(' ')

/** Models that need attention come first; the rest keep the order the API gave them. */
export const failedFirst = (models: Model[]) =>
  [...models].sort((a, b) => Number(b.status === 'error') - Number(a.status === 'error'))

/** Variables that hold the model's name, so a disconnect can remove one with a custom name. */
export const modelNameVariables = (env: Record<string, string> | undefined, name: string) =>
  Object.keys(env || {}).filter((key) => env![key] === name)

/** What still has to be chosen before a model can be deleted. Weights have no default. */
export function deleteBlocker(
  name: string,
  confirmation: string,
  weights: '' | 'keep' | 'delete',
  connections: number,
) {
  if (connections) return 'Disconnect its applications first.'
  if (!weights) return 'Choose what happens to the downloaded weights.'
  if (confirmation !== name) return `Type ${name} to confirm.`
  return ''
}

export const keyPlaceholder = 'YOUR_ACCESS_KEY'
export function curlExample(model: Pick<Model, 'name' | 'selection'>, baseURL: string) {
  const embedding = model.selection.kind === 'embedding'
  const body = JSON.stringify(
    embedding
      ? { model: model.name, input: 'Hello' }
      : { model: model.name, messages: [{ role: 'user', content: 'Hello' }] },
  )
  return [
    `curl ${baseURL.replace(/\/$/, '')}/${embedding ? 'embeddings' : 'chat/completions'} \\`,
    `  -H "Authorization: Bearer ${keyPlaceholder}" \\`,
    '  -H "Content-Type: application/json" \\',
    `  -d '${body}'`,
  ].join('\n')
}

export const planChanged = (error: unknown) =>
  error instanceof APIError && error.status === 409 && error.code === 'plan_changed'

/**
 * Plan, review, submit. When the server answers that the plan would now differ, the
 * same input is planned again and every confirmation has to be given again.
 */
export function useReviewedPlan<Input, Plan, Result>(options: {
  plan: (input: Input) => Promise<Plan>
  submit: (reviewed: {
    input: Input
    plan: Plan
    key: string
    acknowledged: boolean
    confirmation: string
  }) => Promise<Result>
  done: (result: Result) => void
}) {
  const [reviewed, setReviewed] = useState<{ input: Input; plan: Plan; key: string } | null>(null)
  const [acknowledged, setAcknowledged] = useState(false)
  const [confirmation, setConfirmation] = useState('')
  const [changed, setChanged] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const running = useRef(false)
  const reviewing = useRef(false)
  // Leaving a review starts at the form's heading. An error takes the focus itself.
  useEffect(() => {
    if (reviewing.current && !reviewed && !error) {
      const heading = document.querySelector<HTMLElement>('main h1')
      if (heading) heading.tabIndex = -1
      heading?.focus({ preventScroll: true })
      window.scrollTo({ top: 0 })
    }
    reviewing.current = Boolean(reviewed)
  }, [reviewed])

  async function load(input: Input, wasChanged: boolean) {
    setAcknowledged(false)
    setConfirmation('')
    try {
      const plan = await options.plan(input)
      setReviewed({ input, plan, key: crypto.randomUUID() })
      setChanged(wasChanged)
    } catch (cause) {
      // An outdated plan must not stay on screen as if it could still be deployed.
      if (wasChanged) setReviewed(null)
      setError(
        wasChanged
          ? `The plan changed and could not be read again: ${message(cause)}`
          : message(cause),
      )
    }
  }
  async function run(work: () => Promise<void>) {
    if (running.current) return
    running.current = true
    setBusy(true)
    setError('')
    try {
      await work()
    } finally {
      running.current = false
      setBusy(false)
    }
  }
  return {
    plan: reviewed?.plan,
    acknowledged,
    setAcknowledged,
    confirmation,
    setConfirmation,
    changed,
    busy,
    error,
    review: (input: Input) => run(() => load(input, false)),
    submit: () =>
      run(async () => {
        if (!reviewed) return
        try {
          options.done(await options.submit({ ...reviewed, acknowledged, confirmation }))
        } catch (cause) {
          if (planChanged(cause)) await load(reviewed.input, true)
          else setError(message(cause))
        }
      }),
    edit: () => {
      setReviewed(null)
      setChanged(false)
      setAcknowledged(false)
      setConfirmation('')
      setError('')
    },
  }
}
