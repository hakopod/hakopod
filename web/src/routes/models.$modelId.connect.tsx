import { createFileRoute } from '@tanstack/react-router'
import { ModelConnect, type ConnectSearch } from '../components/model-connect'

export const Route = createFileRoute('/models/$modelId/connect')({
  validateSearch: (search: Record<string, unknown>): ConnectSearch => ({
    disconnect: search.disconnect === true || undefined,
    application: typeof search.application === 'string' ? search.application : undefined,
    service: typeof search.service === 'string' ? search.service : undefined,
  }),
  component: Page,
})
function Page() {
  const { modelId } = Route.useParams()
  const search = Route.useSearch()
  return (
    <ModelConnect
      key={`${modelId}/${search.disconnect}/${search.application}/${search.service}`}
      id={modelId}
      initial={search}
    />
  )
}
