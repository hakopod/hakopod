import { Link } from '@tanstack/react-router'
import {
  canManageModels,
  failedFirst,
  modelChanging,
  useModels,
  withoutDigests,
  type Model,
} from '../lib/models'
import { projectRouteScopeMatches } from '../lib/projects'
import { useScope } from '../lib/scope'
import { Icon } from './icons'
import { ModelProgress } from './model-parts'
import {
  GuidedEmpty,
  ObservedState,
  ResourceCard,
  ResourceEmpty,
  ResourceError,
  StaleNotice,
} from './resource-card'
import { Copy, Loading, PageHeader } from './shared'
import { Button } from './ui/button'

export function ModelList({ scope }: { scope: { project: string; environment: string } }) {
  const workspace = useScope()
  const scopeMatches = projectRouteScopeMatches(workspace, scope)
  const query = useModels(scope.project, scope.environment, scopeMatches)
  const canManage = scopeMatches && canManageModels(workspace.identity, scope.project)
  const models = failedFirst(query.data?.items || [])
  const browse = (
    <Button asChild variant="primary">
      <Link to="/models/catalog" search={scope}>
        {canManage ? 'Deploy model' : 'Browse models'}
      </Link>
    </Button>
  )
  return (
    <div className="ops-page">
      <PageHeader
        title="Models"
        description="Open models served from your own servers behind one OpenAI-compatible gateway."
        action={
          <div className="flex flex-wrap gap-2">
            {workspace.identity.admin && (
              <Button asChild>
                <Link to="/models/gateway" search={scope}>
                  Gateway settings
                </Link>
              </Button>
            )}
            {models.length > 0 && browse}
          </div>
        }
      />
      {!scopeMatches ? (
        <ResourceEmpty
          icon="lock"
          title="Workspace unavailable"
          description="Choose an accessible project and environment above."
        />
      ) : !scope.project || !scope.environment ? (
        <ResourceEmpty
          icon="cpu"
          title="Choose a project and environment"
          description="Each model belongs to one project environment."
        />
      ) : query.isPending ? (
        <Loading />
      ) : !query.data ? (
        <ResourceError
          error={query.error}
          retry={() => void query.refetch()}
          subject="models in this environment"
        />
      ) : !models.length ? (
        <GuidedEmpty
          icon="cpu"
          satellites={[
            { icon: 'box', label: 'Apps' },
            { icon: 'key', label: 'Keys' },
            { icon: 'server', label: 'Servers' },
            { icon: 'lock', label: 'Private' },
          ]}
          title={canManage ? 'Deploy your first model' : 'No models in this environment'}
          description="Run an open model on your own server and call it through an OpenAI-compatible endpoint."
          primary={
            <Button asChild variant="primary">
              <Link to="/models/catalog" search={scope}>
                Browse models
              </Link>
            </Button>
          }
          steps={
            canManage
              ? [
                  {
                    title: 'Pick a model',
                    detail: 'The catalog shows which ones fit your servers.',
                  },
                  { title: 'Review and deploy', detail: 'See memory, disk and speed first.' },
                  {
                    title: 'Connect an application',
                    detail: 'It receives the address and its own key.',
                  },
                ]
              : undefined
          }
        />
      ) : (
        <>
          {query.error && (
            <StaleNotice updatedAt={query.dataUpdatedAt} retry={() => void query.refetch()} />
          )}
          <ModelSummary models={models} />
          <div className="resource-grid" aria-label="Models">
            {models.map((model) => (
              <ModelCard key={model.id} model={model} />
            ))}
          </div>
        </>
      )}
    </div>
  )
}

export function ModelSummary({ models }: { models: Model[] }) {
  const failing = models.filter((model) => model.status === 'error').length
  const changing = models.filter(modelChanging).length
  const ready = models.filter((model) => model.status === 'ready').length
  return (
    <p className="db-list-summary" role="status">
      <span>
        {models.length} {models.length === 1 ? 'model' : 'models'}
      </span>
      {failing > 0 && <span>{failing} need attention</span>}
      {changing > 0 && <span>{changing} changing</span>}
      <span>{ready} ready</span>
    </p>
  )
}

export function ModelCard({ model }: { model: Model }) {
  const { selection } = model
  return (
    <ResourceCard
      cue={<Icon name="cpu" size={20} />}
      name={
        <Link
          className="ops-card-link"
          title={model.name}
          to="/models/$modelId"
          params={{ modelId: model.id }}
          search={{ project: model.project, environment: model.environment }}
        >
          {model.name}
        </Link>
      }
      meta={`${selection.catalog_id} · ${selection.quant} · ${model.project} / ${model.environment}`}
      endpoint={
        model.status === 'ready' && model.internal_url ? (
          <>
            <code title={model.internal_url}>{model.internal_url}</code>
            <Copy value={model.internal_url} label={`Copy ${model.name} endpoint`} iconOnly />
          </>
        ) : (
          <span className="resource-card-absent">
            {['error', 'stopping', 'stopped', 'deleting', 'deleted'].includes(model.status)
              ? 'Not available'
              : 'No endpoint yet'}
          </span>
        )
      }
      state={
        <div className="grid gap-2">
          <div>
            <ObservedState
              status={model.status}
              observedAt={model.observed_at}
              note={model.status === 'error' ? withoutDigests(model.message || '') : undefined}
            />
          </div>
          {model.status === 'downloading' && <ModelProgress model={model} />}
        </div>
      }
      metric={
        <dl className="resource-metric">
          <dt>Server</dt>
          <dd>
            {selection.node} · {selection.accelerator === 'gpu' ? 'GPU' : 'CPU'}
          </dd>
        </dl>
      }
    />
  )
}
