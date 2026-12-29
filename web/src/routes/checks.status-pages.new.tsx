import { createFileRoute } from '@tanstack/react-router'
import { NewStatusPage } from '../components/status-page-form'

export const Route = createFileRoute('/checks/status-pages/new')({ component: Page })
function Page() {
  const { project, environment } = Route.useSearch()
  return <NewStatusPage key={`${project}/${environment}`} scope={{ project, environment }} />
}
