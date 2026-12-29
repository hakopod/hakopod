import { Link } from '@tanstack/react-router'
import { useStatusPages, type CheckScope, type StatusPage } from '../lib/site-checks'
import {
  ExternalEndpoint,
  ResourceEmpty,
  ResourceError,
  ResourceRow,
  ResourceRows,
  StaleNotice,
} from './resource-card'
import { Loading } from './shared'

export function StatusPageList({ scope }: { scope: CheckScope }) {
  const query = useStatusPages(scope)
  if (query.isPending) return <Loading />
  if (!query.data)
    return (
      <ResourceError
        error={query.error}
        retry={() => void query.refetch()}
        subject="status pages in this environment"
      />
    )
  return (
    <>
      {query.error && (
        <StaleNotice updatedAt={query.dataUpdatedAt} retry={() => void query.refetch()} />
      )}
      <StatusPageRows pages={query.data.items} scope={scope} />
    </>
  )
}

export function StatusPageRows({ pages, scope }: { pages: StatusPage[]; scope: CheckScope }) {
  if (!pages.length)
    return (
      <ResourceEmpty
        icon="globe"
        title="No status pages yet"
        description="A status page shows visitors whether your sites work, without signing in. You choose which checks it shows and what they are called."
      />
    )
  return (
    <ResourceRows label="Status pages" className="check-rows">
      {pages.map((page) => (
        <ResourceRow
          key={page.id}
          identity={
            <Link
              className="resource-row-link"
              to="/checks/status-pages/$pageId"
              params={{ pageId: page.id }}
              search={scope}
            >
              {page.title}
            </Link>
          }
          detail={
            page.published ? (
              <ExternalEndpoint url={page.url} label={page.title} />
            ) : (
              <span className="check-target" title={page.url}>
                {page.url.replace(/^https?:\/\//, '')}
              </span>
            )
          }
          status={page.published ? 'Published' : 'Not published'}
          meta={
            <>
              <span>
                {page.checks.length} {page.checks.length === 1 ? 'check' : 'checks'}
              </span>
              {page.published && page.network_restricted && <span>Listed networks only</span>}
            </>
          }
        />
      ))}
    </ResourceRows>
  )
}
