import { createFileRoute, Outlet, useLocation } from '@tanstack/react-router'
import { SiteCheckDetail } from '../components/site-check-detail'

export const Route = createFileRoute('/checks/$checkId')({ component: Page })
function Page() {
  const { checkId } = Route.useParams()
  return useLocation().pathname.endsWith('/edit') ? (
    <Outlet />
  ) : (
    <SiteCheckDetail key={checkId} id={checkId} />
  )
}
