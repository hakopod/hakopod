import { createFileRoute } from '@tanstack/react-router'
import { ModelDeploy, type DeploySearch } from '../components/model-deploy'

export const Route = createFileRoute('/models/new')({
  validateSearch: (search: Record<string, unknown>): Pick<DeploySearch, 'model' | 'quant'> => ({
    model: typeof search.model === 'string' ? search.model.slice(0, 80) : undefined,
    quant: typeof search.quant === 'string' ? search.quant.slice(0, 40) : undefined,
  }),
  component: Page,
})
function Page() {
  const search = Route.useSearch()
  return <ModelDeploy key={`${search.model}/${search.quant}`} initial={search} />
}
