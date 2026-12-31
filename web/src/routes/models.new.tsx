import { createFileRoute } from '@tanstack/react-router'
import { ModelDeploy, type DeploySearch } from '../components/model-deploy'
import { modelText } from '../lib/models'

export const Route = createFileRoute('/models/new')({
  validateSearch: (
    search: Record<string, unknown>,
  ): Pick<DeploySearch, 'model' | 'quant' | 'revision' | 'commit'> => ({
    model: modelText(search.model, 200),
    quant: modelText(search.quant, 200),
    revision: modelText(search.revision, 128),
    commit: modelText(search.commit, 40),
  }),
  component: Page,
})
function Page() {
  const search = Route.useSearch()
  return <ModelDeploy key={`${search.model}/${search.quant}/${search.commit}`} initial={search} />
}
