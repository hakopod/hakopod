import { createFileRoute } from '@tanstack/react-router'
import { NewSiteCheck } from '../components/site-check-form'
import { newCheckSearch } from '../lib/site-checks'

export const Route = createFileRoute('/checks/new')({
  validateSearch: newCheckSearch,
  component: Page,
})
function Page() {
  const { project, environment, kind = 'http', url } = Route.useSearch()
  const navigate = Route.useNavigate()
  return (
    <NewSiteCheck
      key={`${project}/${environment}`}
      scope={{ project, environment }}
      kind={kind}
      url={url}
      onKind={(next) =>
        void navigate({ search: (previous) => ({ ...previous, kind: next }), replace: true })
      }
    />
  )
}
