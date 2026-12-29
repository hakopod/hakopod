import { publicSlug, readPublicStatus, type PublicStatusResult } from '../lib/public-status.ts'
import { apiURL, privateHeaders } from './session.ts'

// Anyone may read a published status page, so nothing about the visitor is passed on.
const read = (slug: string, signal?: AbortSignal) =>
  fetch(apiURL(`public/status-pages/${slug}`), {
    headers: { Accept: 'application/json' },
    redirect: 'error',
    signal: AbortSignal.any([...(signal ? [signal] : []), AbortSignal.timeout(10000)]),
  })

const endpoint = /^\/api\/(?:v1\/)?public\/status-pages\/([^/]+)$/

export async function forwardPublicStatus(request: Request) {
  const slug = new URL(request.url).pathname.match(endpoint)?.[1]
  if (!slug || !publicSlug.test(slug))
    return Response.json(
      { error: { code: 'not_found', message: 'This page does not exist.' } },
      { status: 404, headers: privateHeaders },
    )
  if (request.method !== 'GET')
    return new Response(null, { status: 405, headers: { ...privateHeaders, Allow: 'GET' } })
  try {
    const response = await read(slug, request.signal)
    return new Response(response.body, {
      status: response.status,
      headers: { ...privateHeaders, 'Content-Type': 'application/json' },
    })
  } catch {
    return Response.json(
      { error: { code: 'api_unavailable', message: 'The status could not be loaded.' } },
      { status: 503, headers: privateHeaders },
    )
  }
}

/** The first render of /status/{slug}. */
export async function loadPublicStatus(slug: string): Promise<PublicStatusResult> {
  if (!publicSlug.test(slug)) return { state: 'missing' }
  try {
    return await readPublicStatus(await read(slug))
  } catch {
    return { state: 'unavailable' }
  }
}
