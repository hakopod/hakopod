import { createFileRoute, Outlet, useLocation } from '@tanstack/react-router'
import { ModelList } from '../components/model-list'
import { modelSearch } from '../lib/models'

export const Route = createFileRoute('/models')({
  validateSearch: modelSearch,
  component: ModelsRoute,
})
function ModelsRoute() {
  const scope = Route.useSearch()
  return useLocation().pathname === '/models' ? (
    <ModelList scope={{ project: scope.project, environment: scope.environment }} />
  ) : (
    <Outlet />
  )
}
