// Nothing may put a dashboard page in a frame: one stolen click could approve a
// sign-in or delete an application. GitHub App setup posts a form to github.com.
const everywhere = [
  "base-uri 'none'",
  "object-src 'none'",
  "form-action 'self' https://github.com",
  "frame-ancestors 'none'",
]

// router.tsx imports this, and the browser loads that file too, so no Node module here.
export const newNonce = () =>
  btoa(String.fromCharCode(...crypto.getRandomValues(new Uint8Array(18))))

/** The policy of a rendered page. Only its own files and scripts with the nonce run. */
export function pagePolicy(nonce: string) {
  return [
    "default-src 'self'",
    `script-src 'self' 'nonce-${nonce}'`,
    // The code editor, the terminal and React style attributes need inline styles.
    "style-src 'self' 'unsafe-inline'",
    // Optional profile pictures come from DiceBear; see components/avatar.tsx.
    "img-src 'self' data: blob: https://api.dicebear.com",
    "font-src 'self' data:",
    "frame-src 'none'",
    ...everywhere,
  ].join('; ')
}

const defaults = {
  'Content-Security-Policy': everywhere.join('; '),
  'X-Frame-Options': 'DENY',
  'X-Content-Type-Options': 'nosniff',
  'Referrer-Policy': 'no-referrer',
}

/** Adds the protection headers a response does not set itself. */
export function secure(response: Response) {
  const missing = Object.entries(defaults).filter(([name]) => !response.headers.has(name))
  if (!missing.length) return response
  try {
    for (const [name, value] of missing) response.headers.set(name, value)
    return response
  } catch {
    // Redirects and answers taken from fetch have read-only headers.
    const copy = new Response(response.body, response)
    for (const [name, value] of missing) copy.headers.set(name, value)
    return copy
  }
}
