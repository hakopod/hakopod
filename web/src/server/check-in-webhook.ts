import { apiURL, privateHeaders } from './session.ts'

const endpoint = /^\/api\/v1\/webhooks\/check-ins\/([A-Za-z0-9_-]+(?:\/fail)?)$/

// The secret in the path is the only credential, so it must never reach a log or an error.
// Browser cookies, bearer credentials and the request body are left behind.
export async function forwardCheckIn(request: Request) {
  const match = new URL(request.url).pathname.match(endpoint)
  if (!match) return new Response(null, { status: 404, headers: privateHeaders })
  if (request.method !== 'POST')
    return new Response(null, { status: 405, headers: { ...privateHeaders, Allow: 'POST' } })
  try {
    const response = await fetch(apiURL(`webhooks/check-ins/${match[1]}`), {
      method: 'POST',
      headers: { Accept: 'application/json' },
      redirect: 'error',
      signal: AbortSignal.any([request.signal, AbortSignal.timeout(15000)]),
    })
    return new Response(response.body, {
      status: response.status,
      headers: { ...privateHeaders, 'Content-Type': 'application/json' },
    })
  } catch {
    return Response.json(
      {
        error: {
          code: 'webhook_unavailable',
          message: 'The check-in endpoint is temporarily unavailable.',
        },
      },
      { status: 503, headers: privateHeaders },
    )
  }
}
