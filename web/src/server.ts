import {
  createStartHandler,
  defaultStreamHandler,
  defineHandlerCallback,
} from '@tanstack/react-start/server'
import { withRequestBodies, type Received } from './server/request-body.ts'
import { pagePolicy, secure } from './server/security-headers.ts'

// Every edition builds this entry, so the rules here do not depend on the
// program that serves it. Launchers also pass static files through secure.
const handle = createStartHandler(
  defineHandlerCallback((context) => {
    // Vite's development server adds inline scripts without a nonce.
    if (!import.meta.env.DEV) {
      const nonce = context.router.options.ssr?.nonce
      if (!nonce) throw new Error('The page has no nonce for its scripts.')
      context.responseHeaders.set('Content-Security-Policy', pagePolicy(nonce))
      // A stored page would repeat its nonce.
      context.responseHeaders.set('Cache-Control', 'no-store')
    }
    return defaultStreamHandler(context)
  }),
)

export default {
  fetch: async (request: Request & Received) =>
    secure(await withRequestBodies(request, async () => handle(request))),
  secure,
}
