import { createFileRoute } from '@tanstack/react-router'
import { ModelChange } from '../components/model-change'

export const Route = createFileRoute('/models/$modelId/context')({ component: Page })
function Page() {
  const { modelId } = Route.useParams()
  return <ModelChange key={modelId} id={modelId} />
}
