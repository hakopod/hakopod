import { createFileRoute } from '@tanstack/react-router'
import { ModelCatalogPage, type CatalogSearch } from '../components/model-catalog'

export const Route = createFileRoute('/models/catalog')({
  validateSearch: (search: Record<string, unknown>): Pick<CatalogSearch, 'kind' | 'fits'> => ({
    kind: search.kind === 'chat' || search.kind === 'embedding' ? search.kind : undefined,
    fits: search.fits === true || undefined,
  }),
  component: Page,
})
function Page() {
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  return (
    <ModelCatalogPage
      search={search}
      onFilter={(next) =>
        void navigate({ search: (previous) => ({ ...previous, ...next }), replace: true })
      }
    />
  )
}
