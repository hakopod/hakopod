import { createFileRoute, Outlet, useLocation } from '@tanstack/react-router'
import { SiteChecks } from '../components/site-check-list'
import { checkSearch } from '../lib/site-checks'

export const Route = createFileRoute('/checks')({
  validateSearch: checkSearch,
  component: ChecksRoute,
})
function ChecksRoute() {
  const { project, environment, tab } = Route.useSearch()
  return useLocation().pathname === '/checks' ? (
    <SiteChecks scope={{ project, environment }} tab={tab} />
  ) : (
    <Outlet />
  )
}
