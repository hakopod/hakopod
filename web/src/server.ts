import {
  createStartHandler,
  defaultStreamHandler,
  defineHandlerCallback,
} from '@tanstack/react-start/server'
import { withRequestBodies, type Received } from './server/request-body.ts'
import { newNonce, pagePolicy, secure } from './server/security-headers.ts'

// Every edition builds this entry, so the rules here do not depend on the
// program that serves it. Launchers also pass static files through secure.
const handle = createStartHandler(
  defineHandlerCallback((context) => {
    // Vite's development server adds inline scripts without a nonce.
    if (!import.meta.env.DEV) {
      const nonce = newNonce()
      context.router.update({ ssr: { ...context.router.options.ssr, nonce } })
      context.responseHeaders.set('Content-Security-Policy', pagePolicy(nonce))
    }
    return defaultStreamHandler(context)
  }),
)

export default {
  fetch: async (request: Request & Received) =>
    secure(await withRequestBodies(request, async () => handle(request))),
  secure,
}
