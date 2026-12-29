import { createFileRoute, notFound } from '@tanstack/react-router'
import { PublicStatus, PublicStatusView } from '../components/status-page-public'
import { readPublicStatus, type PublicStatusResult } from '../lib/public-status'

// Public and signed out: __root.tsx renders this route without the dashboard shell.
export const Route = createFileRoute('/status/$slug')({
  loader: async ({ params: { slug }, abortController }): Promise<PublicStatusResult> => {
    let result: PublicStatusResult
    if (import.meta.env.SSR) {
      const { loadPublicStatus } = await import('../server/public-status')
      result = await loadPublicStatus(slug)
    } else
      result = await fetch(`/api/public/status-pages/${encodeURIComponent(slug)}`, {
        signal: abortController.signal,
        credentials: 'omit',
        cache: 'no-store',
      }).then(readPublicStatus, () => ({ state: 'unavailable' }) as const)
    if (result.state === 'missing') throw notFound()
    return result
  },
  head: ({ loaderData }) => ({
    meta: [
      { title: loaderData?.state === 'ready' ? loaderData.page.title : 'Status' },
      { name: 'description', content: 'Current status and recent outages.' },
      { name: 'robots', content: 'noindex, nofollow' },
    ],
  }),
  headers: () => ({ 'X-Robots-Tag': 'noindex, nofollow', 'Cache-Control': 'no-store' }),
  component: Page,
  notFoundComponent: () => <PublicStatusView result={{ state: 'missing' }} />,
  errorComponent: () => <PublicStatusView result={{ state: 'unavailable' }} />,
})
function Page() {
  const { slug } = Route.useParams()
  return <PublicStatus key={slug} slug={slug} initial={Route.useLoaderData()} />
}
