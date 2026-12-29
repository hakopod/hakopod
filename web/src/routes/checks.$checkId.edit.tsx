import { createFileRoute } from '@tanstack/react-router'
import { EditSiteCheck } from '../components/site-check-form'

export const Route = createFileRoute('/checks/$checkId/edit')({ component: Page })
function Page() {
  const { checkId } = Route.useParams()
  return <EditSiteCheck key={checkId} id={checkId} />
}
