import { Link } from '@tanstack/react-router'
import {
  canManageModels,
  catalogFitLabel,
  filterCatalog,
  formatBytes,
  formatTokens,
  quantFit,
  useModelCatalog,
  type ModelCatalogEntry,
} from '../lib/models'
import { useScope } from '../lib/scope'
import { FitBadge, LicenseLink } from './model-parts'
import { ReviewNotice } from './operation-review'
import { ResourceEmpty, ResourceError, StaleNotice } from './resource-card'
import { Loading, PageHeader } from './shared'
import { Button } from './ui/button'

export type CatalogSearch = {
  project: string
  environment: string
  kind?: 'chat' | 'embedding'
  fits?: boolean
}

export function ModelCatalogPage({
  search,
  onFilter,
}: {
  search: CatalogSearch
  onFilter: (next: { kind?: CatalogSearch['kind']; fits?: boolean }) => void
}) {
  const catalog = useModelCatalog()
  const { identity } = useScope()
  const items = catalog.data?.items || []
  const available = catalog.data?.inventory_available === true
  const fits = Boolean(search.fits && available)
  const matches = filterCatalog(items, search.kind || '', fits)
  // Without a project in the URL, the deploy page asks for one the user can deploy to.
  const canDeploy = !search.project || canManageModels(identity, search.project)
  return (
    <div className="catalog-page templates-page">
      <PageHeader
        title="Model catalog"
        description="Open models that run on your own servers. Choosing one opens its settings; nothing is downloaded until you review and deploy it."
      />
      {catalog.isPending ? (
        <Loading rows={4} />
      ) : !catalog.data ? (
        <ResourceError
          error={catalog.error}
          retry={() => void catalog.refetch()}
          subject="the model catalog"
        />
      ) : (
        <>
          <div className="templates-toolbar">
            <div className="catalog-categories" role="group" aria-label="Type">
              {(
                [
                  [undefined, 'All'],
                  ['chat', 'Chat'],
                  ['embedding', 'Embedding'],
                ] as const
              ).map(([kind, label]) => (
                <Button
                  key={label}
                  variant="chip"
                  aria-pressed={search.kind === kind}
                  onClick={() => onFilter({ kind, fits: search.fits })}
                >
                  {label}{' '}
                  <span className="catalog-category-count">
                    {filterCatalog(items, kind || '', fits).length}
                  </span>
                </Button>
              ))}
              <Button
                variant="chip"
                aria-pressed={fits}
                disabled={!available}
                onClick={() => onFilter({ kind: search.kind, fits: fits ? undefined : true })}
              >
                Fits this installation
              </Button>
            </div>
            <span className="sr-only" role="status">
              {matches.length} models
            </span>
          </div>
          {catalog.error && (
            <StaleNotice updatedAt={catalog.dataUpdatedAt} retry={() => void catalog.refetch()} />
          )}
          {!available && (
            <div className="mb-4">
              <ReviewNotice tone="warn" title="Fit is unknown right now">
                <p>
                  Hakopod could not read the servers in this installation, so it cannot say which
                  models fit. You can still choose one; its review checks again.
                </p>
                <Button
                  className="mt-3"
                  size="sm"
                  disabled={catalog.isFetching}
                  onClick={() => void catalog.refetch()}
                >
                  {catalog.isFetching ? 'Checking…' : 'Check again'}
                </Button>
              </ReviewNotice>
            </div>
          )}
          {!matches.length ? (
            <ResourceEmpty
              icon="search"
              title={fits ? 'No model fits this installation' : 'No models of this type'}
              description={
                fits
                  ? 'Show all models to see how much memory or disk space each one needs.'
                  : undefined
              }
              action={<Button onClick={() => onFilter({})}>Show all models</Button>}
            />
          ) : (
            <ul className="model-catalog" aria-label="Models">
              {matches.map((entry) => (
                <CatalogEntry key={entry.id} entry={entry} search={search} canDeploy={canDeploy} />
              ))}
            </ul>
          )}
        </>
      )}
    </div>
  )
}

export function CatalogEntry({
  entry,
  search,
  canDeploy,
}: {
  entry: ModelCatalogEntry
  search: CatalogSearch
  canDeploy: boolean
}) {
  return (
    <li className="ops-catalog-card model-catalog-card">
      <div className="grid min-w-0 content-start gap-1">
        <h2>{entry.name}</h2>
        <p className="text-xs text-muted-foreground">
          {entry.kind === 'chat' ? 'Chat' : 'Embedding'} · {entry.parameters} parameters ·{' '}
          {formatTokens(entry.context_length)} at most
          {entry.gpu_recommended && ' · GPU recommended'}
        </p>
        <p className="text-sm">{entry.description}</p>
        <p className="text-xs text-muted-foreground">
          License: <LicenseLink license={entry.license} url={entry.license_url} />
        </p>
      </div>
      <ul className="model-quants" aria-label={`Versions of ${entry.name}`}>
        {entry.quants.map((quant) => {
          const { verdict, reason } = quantFit(quant)
          return (
            <li key={quant.name}>
              <div className="min-w-0">
                <span className="flex flex-wrap items-center gap-2">
                  <code>{quant.name}</code>
                  <span>{formatBytes(quant.download_bytes)} download</span>
                  <FitBadge verdict={verdict} label={catalogFitLabel(quant)} />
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
    </li>
  )
}
