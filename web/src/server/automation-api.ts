import { generatedAgentRoute } from './agent-routes.ts'
import {
  apiTimeout,
  copyLength,
  jsonAnswer,
  publicBodyLimit,
  streamedBody,
  type StreamedBody,
} from './request-body.ts'
import { apiURL, boundedBytes, privateHeaders } from './session.ts'

// Public machine API: keep browser cookie authentication on /api/* separate.
// Canonical Go handlers enforce key expiry, scope, permissions and rate limits.
const routes: [RegExp, string[]][] = [
  [/^me$/, ['GET']],
  [/^auth\/logout$/, ['POST']],
  [/^projects$/, ['GET', 'POST']],
  [/^projects\/[A-Za-z0-9_-]+$/, ['DELETE']],
  [/^projects\/[A-Za-z0-9_-]+\/environments$/, ['POST']],
  [/^cloud\/capabilities$/, ['GET']],
  [/^git\/connections$/, ['GET']],
  [/^builds$/, ['GET', 'POST']],
  [/^builds\/detect$/, ['POST']],
  [/^builds\/[A-Za-z0-9_-]+$/, ['GET', 'PUT']],
  [/^builds\/[A-Za-z0-9_-]+\/(?:preview|install|run)$/, ['POST']],
  [/^builds\/[A-Za-z0-9_-]+\/runs(?:\/[A-Za-z0-9_-]+)?$/, ['GET']],
  [/^builds\/[A-Za-z0-9_-]+\/runs\/[A-Za-z0-9_-]+\/(?:plan|deploy)$/, ['POST']],
  [/^auth\/device\/(?:start|token)$/, ['POST']],
  [/^oauth\/(?:register|token)$/, ['POST']],
  // Session calls retain explicit owner and generation authority.
  [/^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/sessions$/, ['GET', 'POST']],
  [
    /^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/sessions\/[a-f0-9]{32}$/,
    ['GET', 'DELETE'],
  ],
  [
    /^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/sessions\/[a-f0-9]{32}\/(?:heartbeat|call)$/,
    ['POST'],
  ],
  // Invocation callers use explicit machine credentials and tenant owner authority.
  [/^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/invocations$/, ['GET', 'POST']],
  [/^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/invocations\/[a-f0-9]{32}$/, ['GET']],
  [
    /^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/invocations\/[a-f0-9]{32}\/cancel$/,
    ['POST'],
  ],
  [
    /^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/invocations\/[a-f0-9]{32}\/logs$/,
    ['GET'],
  ],
  [/^applications$/, ['GET']],
  [/^applications\/[A-Za-z0-9_-]+$/, ['GET', 'DELETE']],
  [/^applications\/[A-Za-z0-9_-]+\/provenance$/, ['GET']],
  [/^applications\/[A-Za-z0-9_-]+\/rollback$/, ['POST']],
  [/^applications\/[A-Za-z0-9_-]+\/logs$/, ['GET']],
  [/^applications\/[A-Za-z0-9_-]+\/logs\/query$/, ['POST']],
  [/^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/runtime$/, ['GET']],
  [/^tls\/issuers$/, ['GET']],
  [/^applications\/[A-Za-z0-9_-]+\/tls\/issuers$/, ['GET', 'POST']],
  [/^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/tls$/, ['GET', 'POST']],
  [
    /^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/(?:scale|restart|stop|resume)$/,
    ['POST'],
  ],
  [/^databases$/, ['GET', 'POST']],
  [/^databases\/[a-f0-9]{32}\/query$/, ['POST']],
  [/^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/exec$/, ['POST']],
  [/^managed-platforms(?:\/catalog)?$/, ['GET']],
  [/^managed-platforms\/[a-f0-9]{32}(?:\/(?:operations|recovery-operations|trust))?$/, ['GET']],
  [/^managed-platforms\/(?:reviews|operations)$/, ['POST']],
  [/^managed-platform-operations\/[a-f0-9]{32}$/, ['GET']],
  [/^managed-platform-recovery\/(?:reviews|operations)$/, ['POST']],
  [/^managed-platform-recovery-operations\/[a-f0-9]{32}$/, ['GET']],
  [/^managed-platform-recovery-operations\/[a-f0-9]{32}\/cancel$/, ['POST']],
  [/^database-placement\/nodes$/, ['GET']],
  [/^external-databases$/, ['GET', 'POST']],
  [/^external-databases\/[a-f0-9]{32}$/, ['GET', 'PUT', 'DELETE']],
  [/^external-databases\/[a-f0-9]{32}\/(?:connections|trust)$/, ['GET']],
  [/^external-databases\/[a-f0-9]{32}\/(?:connection-plan|connect)$/, ['POST']],
  [/^external-database-operations\/[a-f0-9]{32}$/, ['GET']],
  [/^databases\/[A-Za-z0-9_-]+$/, ['GET', 'DELETE']],
  [/^databases\/[A-Za-z0-9_-]+\/(?:operations|connections|trust|metrics)$/, ['GET']],
  [
    /^databases\/[A-Za-z0-9_-]+\/(?:credentials|resize-plan|resize-retry-plan|resize-retry|resize|restore-plan|connection-plan|connect|inspect|switchover-plan|switchover|switchover-retry|application-provisioning-plan|application-provision|migration-lock-recovery-plan|migration-lock-recover)$/,
    ['POST'],
  ],
  [/^database-operations\/[A-Za-z0-9_-]+$/, ['GET']],
  [
    /^database-(?:application-provisioning|migration-lock-recovery)-operations\/[A-Za-z0-9_-]+$/,
    ['GET'],
  ],
  [/^databases\/[a-f0-9]{32}\/public-endpoint-capabilities$/, ['GET']],
  [/^databases\/[a-f0-9]{32}\/public-endpoint-plan$/, ['POST']],
  [/^databases\/[a-f0-9]{32}\/public-endpoints$/, ['GET', 'POST']],
  [/^databases\/[a-f0-9]{32}\/public-endpoints\/[a-f0-9]{32}$/, ['DELETE']],
  [/^database-public-endpoint-operations\/[a-f0-9]{32}$/, ['GET']],
  [/^backup-destinations$/, ['GET', 'POST']],
  [/^backup-destinations\/[A-Za-z0-9_-]+$/, ['PUT', 'DELETE']],
  [/^backup-destinations\/[A-Za-z0-9_-]+\/test$/, ['POST']],
  [/^backup-targets$/, ['GET']],
  [/^backups$/, ['GET', 'POST']],
  [/^backups\/[A-Za-z0-9_-]+$/, ['GET']],
  [/^backups\/[A-Za-z0-9_-]+\/cancel$/, ['POST']],
  [/^backup-artifacts$/, ['GET']],
  [/^backup-artifacts\/[A-Za-z0-9_-]+$/, ['GET', 'DELETE']],
  [/^backup-artifacts\/[A-Za-z0-9_-]+\/(?:restore-plan|restore)$/, ['POST']],
  [/^backup-schedules$/, ['GET', 'POST']],
  [/^backup-schedules\/[A-Za-z0-9_-]+$/, ['PUT', 'DELETE']],
  [/^backup-imports$/, ['POST']],
  [/^backup-imports\/[A-Za-z0-9_-]+$/, ['GET']],
  [/^virtual-networks$/, ['GET', 'POST']],
  [/^virtual-networks\/plan$/, ['POST']],
  [/^virtual-networks\/[A-Za-z0-9_-]+$/, ['GET', 'PUT', 'DELETE']],
  [/^secrets$/, ['GET']],
  [/^secrets\/[A-Za-z0-9_.-]+$/, ['POST', 'PUT', 'DELETE']],
  [/^plan$/, ['POST']],
  [/^deployments$/, ['POST']],
  [/^deployments\/[A-Za-z0-9_-]+$/, ['GET']],
  [/^deployments\/[A-Za-z0-9_-]+\/cancel$/, ['POST']],
  [/^idempotency\/[A-Za-z0-9_.:-]+$/, ['GET']],
  [/^openapi\.json$/, ['GET']],
]

export async function forwardAutomationAPI(request: Request) {
  const url = new URL(request.url)
  const path = url.pathname.slice('/api/v1/'.length)
  const route = url.pathname.startsWith('/api/v1/')
    ? routes.find(([pattern]) => pattern.test(path)) ||
      (() => {
        const generated = generatedAgentRoute(path)
        return generated ? ([new RegExp('^$'), generated.methods] as [RegExp, string[]]) : undefined
      })()
    : undefined
  if (!route)
    return Response.json(
      { error: { code: 'not_found', message: 'Unknown automation API endpoint.' } },
      { status: 404, headers: privateHeaders },
    )
  if (!route[1].includes(request.method))
    return new Response(null, {
      status: 405,
      headers: { ...privateHeaders, Allow: route[1].join(', ') },
    })
  const authorization = request.headers.get('Authorization')
  const deviceExchange = /^(?:auth\/device\/(?:start|token)|oauth\/(?:register|token))$/.test(path)
  if (!deviceExchange && !/^Bearer (hp_|hs_)/.test(authorization || ''))
    return Response.json(
      { error: { code: 'unauthorized', message: 'A CLI session or machine API key is required.' } },
      { status: 401, headers: privateHeaders },
    )
  let upload: StreamedBody | undefined
  try {
    const headers = new Headers({ Accept: 'application/json' })
    if (!deviceExchange && authorization) headers.set('Authorization', authorization)
    const workspace = request.headers.get('X-Hakopod-Workspace')
    if (workspace && !/^[a-f0-9]{32}$/.test(workspace))
      return Response.json(
        { error: { code: 'invalid_scope', message: 'Use an exact Cloud workspace ID.' } },
        { status: 400, headers: privateHeaders },
      )
    if (!deviceExchange && workspace && /^[a-f0-9]{32}$/.test(workspace))
      headers.set('X-Hakopod-Workspace', workspace)
    for (const name of ['Content-Type', 'Idempotency-Key']) {
      const value = request.headers.get(name)
      if (value !== null) headers.set(name, value)
    }
    if (
      /^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/(?:invocations|sessions)(?:\/|$)/.test(
        path,
      )
    ) {
      const owner = request.headers.get('X-Hakopod-Owner-Scope')
      if (owner !== null) headers.set('X-Hakopod-Owner-Scope', owner)
    }
    if (/^applications\/[A-Za-z0-9_-]+\/services\/[A-Za-z0-9_-]+\/sessions(?:\/|$)/.test(path)) {
      const generation = request.headers.get('X-Hakopod-Session-Generation')
      if (generation !== null) headers.set('X-Hakopod-Session-Generation', generation)
      if (path.endsWith('/call')) return forwardSessionCall(request, path, headers)
    }
    let init: RequestInit = {}
    if (deviceExchange) {
      // No credential to check first, so read a small body here.
      const body = await boundedBytes(request, publicBodyLimit)
      if (body === null) return bodyLimit('Request exceeds 64 KiB.')
      init = { body }
    } else if (['POST', 'PUT', 'PATCH', 'DELETE'].includes(request.method)) {
      const body = await streamedBody(request, 1024 * 1024, headers)
      if (body === null) return bodyLimit('Request exceeds 1 MiB.')
      upload = body
      init = body.init
    }
    const response = await fetch(apiURL(path) + url.search, {
      ...init,
      method: request.method,
      headers,
      redirect: 'error',
      signal: apiTimeout(request.signal, upload),
    })
    const returned = new Headers(privateHeaders)
    for (const name of ['Content-Type', 'Retry-After', 'WWW-Authenticate', 'Allow']) {
      const value = response.headers.get(name)
      if (value !== null) returned.set(name, value)
    }
    copyLength(response, returned)
    const answer = new Response(response.body, { status: response.status, headers: returned })
    return upload ? await upload.answer(answer) : answer
  } catch {
    if (upload?.exceeded) return bodyLimit('Request exceeds 1 MiB.')
    const answer = jsonAnswer(
      {
        error: {
          code: 'api_unavailable',
          message: 'The automation API is temporarily unavailable.',
        },
      },
      503,
      privateHeaders,
    )
    return upload ? upload.answer(answer) : answer
  }
}

const bodyLimit = (message: string) =>
  Response.json(
    { error: { code: 'body_limit', message } },
    { status: 413, headers: privateHeaders },
  )

// The API checks the credential, limits concurrent calls and stops slow input
// before it starts a call. Holding a place or the 48 MiB input here first would
// let requests with an unknown key keep everybody else out.
async function forwardSessionCall(request: Request, path: string, headers: Headers) {
  let upload: StreamedBody | undefined
  try {
    const body = await streamedBody(request, 48 * 1024 * 1024, headers)
    if (body === null) return bodyLimit('Session input exceeds 48 MiB.')
    upload = body
    const signal = AbortSignal.any([request.signal, AbortSignal.timeout(170000)])
    const response = await fetch(apiURL(path), {
      ...body.init,
      method: 'POST',
      headers,
      redirect: 'error',
      signal,
    })
    const returned = new Headers(privateHeaders)
    for (const name of ['Content-Type', 'Retry-After']) {
      const value = response.headers.get(name)
      if (value !== null) returned.set(name, value)
    }
    returned.set('X-Accel-Buffering', 'no')
    copyLength(response, returned)
    if (!response.body)
      return await body.answer(new Response(null, { status: response.status, headers: returned }))
    const reader = response.body.getReader()
    let used = 0
    let finished = false
    let output: ReadableStreamDefaultController<Uint8Array> | undefined
    const finish = () => {
      finished = true
      signal.removeEventListener('abort', abort)
    }
    const abort = () => {
      if (finished) return
      finish()
      void reader.cancel().catch(() => {})
      output?.error(signal.reason ?? new Error('Session transport aborted.'))
    }
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        output = controller
        signal.addEventListener('abort', abort, { once: true })
        if (signal.aborted) abort()
      },
      async pull(controller) {
        if (finished) return
        try {
          const next = await reader.read()
          if (finished) return
          if (next.done) {
            finish()
            controller.close()
            return
          }
          used += next.value.byteLength
          if (used > 52 * 1024 * 1024) throw new Error('Session output exceeded its limit.')
          controller.enqueue(next.value)
        } catch (error) {
          if (finished) return
          void reader.cancel().catch(() => {})
          finish()
          controller.error(error)
        }
      },
      async cancel(reason) {
        try {
          await reader.cancel(reason)
        } finally {
          finish()
        }
      },
    })
    return await body.answer(new Response(stream, { status: response.status, headers: returned }))
  } catch {
    if (upload?.exceeded) return bodyLimit('Session input exceeds 48 MiB.')
    const answer = jsonAnswer(
      {
        error: {
          code: 'call_interrupted',
          message: 'Session call outcome is uncertain. Do not replay this request.',
        },
      },
      503,
      privateHeaders,
    )
    return upload ? upload.answer(answer) : answer
  }
}
