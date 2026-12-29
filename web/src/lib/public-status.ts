import type { components } from './api.generated'

export type PublicStatusPage = components['schemas']['PublicStatusPage']
export type PublicStatusResult =
  { state: 'ready'; page: PublicStatusPage } | { state: 'missing' } | { state: 'unavailable' }

export const publicSlug = /^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/

/** Shared by the server render and the browser refresh. Only a 404 means the page is gone. */
export async function readPublicStatus(response: Response): Promise<PublicStatusResult> {
  if (response.status === 404) return { state: 'missing' }
  if (!response.ok) return { state: 'unavailable' }
  const page = (await response.json()) as PublicStatusPage
  return typeof page?.title === 'string' && Array.isArray(page.checks)
    ? { state: 'ready', page }
    : { state: 'unavailable' }
}

export const publicHeadline = {
  up: 'Everything works',
  down: 'Something is down',
  unknown: 'Status unknown',
} as const
