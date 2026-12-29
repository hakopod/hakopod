import { createFileRoute } from '@tanstack/react-router'
import { EditStatusPage } from '../components/status-page-form'

export const Route = createFileRoute('/checks/status-pages/$pageId')({ component: Page })
function Page() {
  const { pageId } = Route.useParams()
  return <EditStatusPage key={pageId} id={pageId} />
}
