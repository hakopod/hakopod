import { Link } from '@tanstack/react-router'
import { projectRouteScopeMatches } from '../lib/projects'
import { useScope } from '../lib/scope'
import {
  canManageChecks,
  downFirst,
  failing,
  lastLook,
  share,
  useSiteChecks,
  watches,
  type CheckScope,
  type SiteCheck,
} from '../lib/site-checks'
import { useActiveSection } from '../lib/use-active-section'
import {
  ResourceEmpty,
  ResourceError,
  ResourceRow,
  ResourceRows,
  StaleNotice,
} from './resource-card'
import { Loading, PageHeader } from './shared'
import { CheckState } from './site-check-parts'
import { StatusPageList } from './status-page-list'
import { Button } from './ui/button'

const tabs = [
  [undefined, 'Checks'],
  ['status-pages', 'Status pages'],
] as const

export function SiteChecks({ scope, tab }: { scope: CheckScope; tab?: 'status-pages' }) {
  const workspace = useScope()
  const matches = projectRouteScopeMatches(workspace, scope)
  const query = useSiteChecks(scope, matches)
  const navigation = useActiveSection(tab || 'checks', '.tab-list')
  const chosen = matches && Boolean(scope.project && scope.environment)
  const canManage = chosen && canManageChecks(workspace.identity, scope.project)
  return (
    <div className="ops-page">
      <PageHeader
        title="Site checks"
        description="Hakopod looks at your sites from its own server, waits for your jobs to call in, and raises an alarm when one stops working."
        action={
          canManage &&
          (tab ? (
            <Button asChild variant="primary">
              <Link to="/checks/status-pages/new" search={scope}>
                Add a status page
              </Link>
            </Button>
          ) : (
            Boolean(query.data?.items.length) && <AddCheck scope={scope} />
          ))
        }
      />
      <nav ref={navigation} className="tab-list" aria-label="Site check sections">
        {tabs.map(([value, label]) => (
          <Link
            key={label}
            to="/checks"
            search={{ ...scope, tab: value }}
            className={`tab-trigger ${tab === value ? 'selected' : ''}`}
            data-state={tab === value ? 'active' : 'inactive'}
            aria-current={tab === value ? 'page' : undefined}
          >
            {label}
          </Link>
        ))}
      </nav>
      <div className="tab-content">
        {!matches ? (
          <ResourceEmpty
            icon="lock"
            title="Workspace unavailable"
            description="Choose an accessible project and environment above."
          />
        ) : !chosen ? (
          <ResourceEmpty
            icon="check"
            title="Choose a project and environment"
            description="Each check belongs to one project environment."
          />
        ) : tab ? (
          <StatusPageList scope={scope} />
        ) : query.isPending ? (
          <Loading />
        ) : !query.data ? (
          <ResourceError
            error={query.error}
            retry={() => void query.refetch()}
            subject="site checks in this environment"
          />
        ) : (
          <>
            {query.error && (
              <StaleNotice updatedAt={query.dataUpdatedAt} retry={() => void query.refetch()} />
            )}
            <SiteCheckRows
              checks={query.data.items}
              limit={query.data.limit}
              scope={scope}
              canManage={canManage}
            />
          </>
        )}
      </div>
    </div>
  )
}

function AddCheck({ scope }: { scope: CheckScope }) {
  return (
    <div className="flex flex-wrap gap-2">
      <Button asChild>
        <Link to="/checks/new" search={{ ...scope, kind: 'job' }}>
          Add a job
        </Link>
      </Button>
      <Button asChild variant="primary">
        <Link to="/checks/new" search={{ ...scope, kind: 'http' }}>
          Add a site
        </Link>
      </Button>
    </div>
  )
}

export function SiteCheckRows({
  checks,
  limit,
  scope,
  canManage,
}: {
  checks: SiteCheck[]
  limit: number
  scope: CheckScope
  canManage: boolean
}) {
  if (!checks.length)
    return (
      <ResourceEmpty
        icon="check"
        title="No checks yet"
        description="A check looks at a site every minute, or waits for a job to call in. You get an alarm when the site stops answering or the job does not run."
        action={canManage && <AddCheck scope={scope} />}
      />
    )
  const count = (status: SiteCheck['status']) =>
    checks.filter((item) => item.status === status).length
  return (
    <>
      <p className="db-list-summary" role="status">
        <span>
          {checks.length} {checks.length === 1 ? 'check' : 'checks'}
        </span>
        {count('down') > 0 && <span>{count('down')} down</span>}
        <span>{count('up')} working</span>
        {checks.length >= limit && <span>This environment has reached its limit of {limit}.</span>}
      </p>
      <ResourceRows label="Site checks" className="check-rows">
        {downFirst(checks).map((check) => (
          <ResourceRow
            key={check.id}
            identity={
              <Link
                className="resource-row-link"
                to="/checks/$checkId"
                params={{ checkId: check.id }}
                search={scope}
              >
                {check.name}
              </Link>
            }
            detail={
              <>
                <span className="check-target" title={watches(check)}>
                  {watches(check)}
                </span>
                {failing(check) && check.last_error && (
                  <span className="check-error">{check.last_error}</span>
                )}
              </>
            }
            status={<CheckState status={check.status} />}
            meta={
              <>
                <span>
                  {check.uptime_30d === null
                    ? 'No results yet'
                    : `${share(check.uptime_30d)} in 30 days`}
                </span>
                <span>{lastLook(check)}</span>
              </>
            }
          />
        ))}
      </ResourceRows>
    </>
  )
}
