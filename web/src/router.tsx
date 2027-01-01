import { createRouter } from '@tanstack/react-router'
import type {} from '@tanstack/react-start'
import { routeTree } from './routeTree.gen'
import { ErrorState } from './components/shared'
import { APIError } from './lib/api'
import { newNonce } from './server/security-headers'
export function getRouter() {
  return createRouter({
    routeTree,
    // Made once for each request. The router reads it before server.ts runs.
    ssr: import.meta.env.SSR && !import.meta.env.DEV ? { nonce: newNonce() } : undefined,
    scrollRestoration: true,
    defaultPreload: false,
    defaultErrorComponent: ({ error, reset }) => (
      <div className="ops-page">
        <ErrorState
          title="This page could not load"
          error={
            error instanceof APIError
              ? error
              : 'Try loading the page again. If you just submitted a change, check its status before retrying it.'
          }
          retry={reset}
        />
      </div>
    ),
  })
}
declare module '@tanstack/react-router' {
  interface Register {
    router: ReturnType<typeof getRouter>
  }
}
