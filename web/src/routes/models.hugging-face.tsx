import { createFileRoute } from '@tanstack/react-router'
import { HuggingFacePage, type HuggingFaceSearch } from '../components/model-hugging-face'
import { modelText } from '../lib/models'

export const Route = createFileRoute('/models/hugging-face')({
  validateSearch: (
    search: Record<string, unknown>,
  ): Pick<HuggingFaceSearch, 'model' | 'revision' | 'token'> => ({
    model: modelText(search.model, 600),
    revision: modelText(search.revision, 128),
    token: search.token === true || undefined,
  }),
  component: Page,
})
function Page() {
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  return <HuggingFacePage search={search} onSearch={(next) => void navigate({ search: next })} />
}
