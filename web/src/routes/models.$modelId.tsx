import { createFileRoute, Outlet, useLocation } from '@tanstack/react-router'
import { ModelDetail } from '../components/model-detail'

export const Route = createFileRoute('/models/$modelId')({ component: Page })
function Page() {
  const { modelId } = Route.useParams()
  return useLocation().pathname === `/models/${modelId}` ? (
    <ModelDetail key={modelId} id={modelId} />
  ) : (
    <Outlet />
  )
}
