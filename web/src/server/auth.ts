import { editionSignOutCookies } from './dashboard-edition.ts'
import {
  apiURL,
  boundedBody,
  openSession,
  privateHeaders,
  requireSameOrigin,
  sealSession,
  sessionCookie,
  sessionToken,
  trustedOrigin,
} from './session.ts'

const failure = (status: number, message: string, code = 'invalid_request') =>
  Response.json({ error: { code, message } }, { status, headers: privateHeaders })

function upstreamFailure(status: number, value: unknown) {
  const error = value && typeof value === 'object' ? (value as Record<string, unknown>) : {}
  return failure(
    status,
    typeof error.message === 'string' ? error.message.slice(0, 2000) : 'Unable to authenticate.',
    typeof error.code === 'string' ? error.code.slice(0, 100) : 'authentication_failed',
  )
}

function temporaryCookie(request: Request, name: string, value: string, lax = false) {
  const secure = trustedOrigin(request).startsWith('https://')
  return `${secure ? '__Host-' : ''}${name}=${value}; Path=/; HttpOnly; SameSite=${lax ? 'Lax' : 'Strict'}; Max-Age=${value ? 300 : 0}${secure ? '; Secure' : ''}`
}
function cookieValue(request: Request, name: string) {
  const prefix = `${trustedOrigin(request).startsWith('https://') ? '__Host-' : ''}${name}=`
  return (
    request.headers
      .get('cookie')
      ?.split(';')
      .map((item) => item.trim())
      .find((item) => item.startsWith(prefix))
      ?.slice(prefix.length) || ''
  )
}
export function pendingMFA(request: Request) {
  return Boolean(openSession(cookieValue(request, 'hakopod_mfa')))
}

// Go owns authentication and revocation. Its opaque human token is sealed in a
// host cookie and never returned in browser JSON or placed in browser storage.
export async function authenticatedResponse(
  request: Request,
  response: Response,
  redirect = false,
) {
  const text = await boundedBody(response, 64 * 1024)
  if (text === null) return failure(502, 'The authentication response exceeded its size limit.')
  let result: Record<string, unknown>
  try {
    result = JSON.parse(text)
  } catch {
    return failure(502, 'The authentication service returned an invalid response.')
  }
  if (!result || typeof result !== 'object' || Array.isArray(result))
    return failure(502, 'The authentication service returned an invalid response.')
  if (!response.ok) return upstreamFailure(response.status, result.error)
  if (typeof result.token !== 'string' || !/^hs_[A-Za-z0-9_-]{16,509}$/.test(result.token))
    return failure(502, 'The authentication service did not return a valid human session.')
  const headers = new Headers({
    ...privateHeaders,
    'Set-Cookie': sessionCookie(request, sealSession(result.token)),
  })
  headers.append('Set-Cookie', temporaryCookie(request, 'hakopod_mfa', ''))
  if (redirect) headers.set('Location', result.onboarding_required ? '/login/onboarding' : '/')
  return redirect
    ? new Response(null, { status: 303, headers })
    : Response.json(
        {
          authenticated: true,
          user: result.user,
          expires_at: result.expires_at,
          onboarding_required: result.onboarding_required === true,
        },
        { headers },
      )
}

export async function signIn(request: Request) {
  try {
    const rejected = requireSameOrigin(request)
    if (rejected) return rejected
    const body = await boundedBody(request, 4096)
    if (body === null) return failure(413, 'The sign-in request is too large.')
    let input: Record<string, unknown>
    try {
      input = JSON.parse(body)
    } catch {
      return failure(400, 'Expected a JSON request body.')
    }
    if (!input || typeof input !== 'object' || Array.isArray(input))
      return failure(400, 'Expected a sign-in request.')
    const action = input.action
    if (
      ![
        'login',
        'setup',
        'invite',
        'mfa',
        'register',
        'verify',
        'forgot',
        'reset',
        'onboarding',
      ].includes(String(action))
    )
      return failure(400, 'Choose a supported sign-in method.')
    const headers = new Headers({ 'Content-Type': 'application/json', Accept: 'application/json' })
    let payload: Record<string, unknown>
    let path: string
    if (action === 'login') {
      path = 'auth/login'
      payload = { email: input.email, password: input.password, code: input.code || '' }
    } else if (action === 'setup') {
      path = 'auth/setup'
      const installer =
        typeof input.installer_credential === 'string' ? input.installer_credential.trim() : ''
      const existing = sessionToken(request)
      const bootstrap = installer.startsWith('hp_')
        ? installer
        : existing?.startsWith('hp_')
          ? existing
          : ''
      if (bootstrap) headers.set('Authorization', `Bearer ${bootstrap}`)
      payload = {
        name: input.name,
        email: input.email,
        password: input.password,
        setup_token: bootstrap ? '' : installer,
      }
    } else if (action === 'mfa') {
      path = 'auth/mfa/complete'
      const challenge = openSession(cookieValue(request, 'hakopod_mfa'))
      if (!challenge) return failure(401, 'This sign-in challenge expired. Start sign-in again.')
      payload = { challenge, code: input.code }
    } else if (action === 'register') {
      path = 'auth/register'
      payload = { name: input.name, email: input.email, password: input.password }
    } else if (action === 'verify') {
      path = 'auth/register/verify'
      payload = { token: input.token }
    } else if (action === 'forgot') {
      path = 'auth/password/forgot'
      payload = { email: input.email }
    } else if (action === 'reset') {
      path = 'auth/password/reset'
      payload = { token: input.token, password: input.password }
    } else if (action === 'onboarding') {
      path = 'auth/onboarding'
      const existing = sessionToken(request)
      if (existing) headers.set('Authorization', `Bearer ${existing}`)
      payload = { choice: input.choice, invite_id: input.invite_id }
    } else {
      path = 'auth/invites/accept'
      const existing = sessionToken(request)
      if (existing) headers.set('Authorization', `Bearer ${existing}`)
      payload = {
        token: input.invite_token,
        name: input.name,
        password: input.password,
        workspace: input.workspace,
      }
    }
    const response = await fetch(apiURL(path), {
      method: 'POST',
      headers,
      body: JSON.stringify(payload),
      redirect: 'error',
      signal: AbortSignal.any([request.signal, AbortSignal.timeout(15000)]),
    })
    if (['register', 'forgot', 'reset'].includes(String(action))) {
      const text = await boundedBody(response, 64 * 1024)
      if (text === null) return failure(502, 'The authentication response exceeded its size limit.')
      let result: Record<string, unknown>
      try {
        result = JSON.parse(text)
      } catch {
        return failure(502, 'The authentication service returned an invalid response.')
      }
      if (!response.ok) return upstreamFailure(response.status, result?.error)
      if (
        !result ||
        typeof result !== 'object' ||
        (action === 'reset' ? result.reset !== true : result.accepted !== true)
      )
        return failure(502, 'The authentication service returned an invalid response.')
      const responseHeaders = new Headers(privateHeaders)
      if (action === 'reset') responseHeaders.append('Set-Cookie', sessionCookie(request, '', true))
      return Response.json(action === 'reset' ? { reset: true } : { accepted: true }, {
        status: response.status,
        headers: responseHeaders,
      })
    }
    return await authenticatedResponse(request, response)
  } catch {
    return failure(
      503,
      'Cannot connect securely to the authentication service. Try again when the management API is ready.',
      'connection_failed',
    )
  }
}

// The API binds each provider round trip to this browser with a cookie. Take its
// value from the API response and store it under this dashboard's own name.
function providerBinding(request: Request, response: Response) {
  const value = response.headers
    .getSetCookie()
    .find((item) => item.startsWith('hakopod_oauth='))
    ?.split(';')[0]
    .slice('hakopod_oauth='.length)
  return value && value.length <= 1024
    ? temporaryCookie(request, 'hakopod_oauth', value, true)
    : undefined
}

// Connecting a provider starts from a signed-in page with a password, so it is a
// POST. The browser then follows the returned address.
export async function connectProvider(request: Request, path: string, token: string) {
  try {
    const input = await boundedBody(request, 4096, token)
    if (input === null) return failure(413, 'The request is too large.')
    const response = await fetch(apiURL(path), {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Accept: 'application/json',
        Authorization: `Bearer ${token}`,
      },
      body: input,
      redirect: 'error',
      signal: AbortSignal.any([request.signal, AbortSignal.timeout(15000)]),
    })
    const text = await boundedBody(response, 64 * 1024)
    if (text === null)
      return failure(502, 'The identity provider response exceeded its size limit.')
    const result = JSON.parse(text)
    if (!response.ok) return upstreamFailure(response.status, result?.error)
    const cookie = providerBinding(request, response)
    if (
      !cookie ||
      typeof result?.authorization_url !== 'string' ||
      new URL(result.authorization_url).protocol !== 'https:'
    )
      return failure(502, 'The identity provider did not initialize securely.')
    return Response.json(
      { authorization_url: result.authorization_url },
      { headers: { ...privateHeaders, 'Set-Cookie': cookie } },
    )
  } catch {
    return failure(
      503,
      'The provider could not be connected. Try again when the management API is ready.',
      'connection_failed',
    )
  }
}

// Outcomes of a provider round trip that a person can act on. They belong on a
// page with the next step, not in a bare API response.
const providerOutcomes: Record<string, string> = {
  address_unconfirmed: '/#notice=address_unconfirmed',
  provider_address_mismatch: '/settings?tab=account#provider_error=provider_address_mismatch',
  provider_in_use: '/settings?tab=account#provider_error=provider_in_use',
  mfa_verification_required: '/settings?tab=account#provider_error=mfa_verification_required',
  conflict: '/settings?tab=account#provider_error=conflict',
}

export async function oauth(request: Request, path: string) {
  const match = path.match(/^auth\/oauth\/(github|google|gitlab|oidc)\/(start|callback)$/)
  if (!match || request.method !== 'GET') return failure(404, 'Unknown sign-in endpoint.')
  try {
    const state = cookieValue(request, 'hakopod_oauth')
    const response = await fetch(apiURL(path) + new URL(request.url).search, {
      headers: state ? { Cookie: `hakopod_oauth=${state}` } : {},
      redirect: 'manual',
      signal: AbortSignal.any([request.signal, AbortSignal.timeout(15000)]),
    })
    if (match[2] === 'start') {
      const location = response.headers.get('location')
      if (!location || ![302, 303, 307].includes(response.status)) {
        const body = await boundedBody(response, 64 * 1024)
        if (body === null)
          return failure(502, 'The identity provider response exceeded its size limit.')
        try {
          return upstreamFailure(response.ok ? 502 : response.status, JSON.parse(body)?.error)
        } catch {
          return failure(502, 'The identity provider did not initialize securely.')
        }
      }
      if (new URL(location).protocol !== 'https:')
        return failure(502, 'The identity provider did not return a secure redirect.')
      const binding = providerBinding(request, response)
      if (!binding) return failure(502, 'The identity provider did not initialize securely.')
      return new Response(null, {
        status: 302,
        headers: {
          ...privateHeaders,
          Location: location,
          'Set-Cookie': binding,
        },
      })
    }
    const body = await boundedBody(response, 64 * 1024)
    if (body === null) return failure(502, 'The authentication response exceeded its size limit.')
    let result: Record<string, unknown>
    try {
      result = JSON.parse(body)
    } catch {
      return failure(502, 'The identity provider returned an invalid response.')
    }
    if (!result || typeof result !== 'object' || Array.isArray(result))
      return failure(502, 'The identity provider returned an invalid response.')
    if (
      response.ok &&
      result.mfa_required === true &&
      typeof result.challenge === 'string' &&
      result.challenge.length > 16 &&
      result.challenge.length <= 512
    ) {
      const headers = new Headers({ ...privateHeaders, Location: '/?mfa=1' })
      headers.append('Set-Cookie', temporaryCookie(request, 'hakopod_oauth', '', true))
      headers.append(
        'Set-Cookie',
        temporaryCookie(request, 'hakopod_mfa', sealSession(result.challenge)),
      )
      return new Response(null, { status: 303, headers })
    }
    const code = (result.error as Record<string, unknown> | undefined)?.code
    const outcome =
      response.ok && result.connected === true
        ? `/settings?tab=account#provider=${match[1]}`
        : !response.ok && typeof code === 'string' && Object.hasOwn(providerOutcomes, code)
          ? providerOutcomes[code]
          : undefined
    if (outcome)
      return new Response(null, {
        status: 303,
        headers: {
          ...privateHeaders,
          Location: outcome,
          'Set-Cookie': temporaryCookie(request, 'hakopod_oauth', '', true),
        },
      })
    const authenticated = await authenticatedResponse(
      request,
      new Response(body, {
        status: response.status,
        headers: { 'Content-Type': 'application/json' },
      }),
      true,
    )
    authenticated.headers.append('Set-Cookie', temporaryCookie(request, 'hakopod_oauth', '', true))
    return authenticated
  } catch {
    return failure(
      503,
      'The identity provider sign-in could not be completed. Try again.',
      'connection_failed',
    )
  }
}

export async function signOut(request: Request) {
  const rejected = requireSameOrigin(request)
  if (rejected) return rejected
  const token = sessionToken(request)
  let revoked = true
  if (token?.startsWith('hs_')) {
    try {
      const response = await fetch(apiURL('auth/logout'), {
        method: 'POST',
        headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
        body: '{}',
        redirect: 'error',
        signal: AbortSignal.timeout(10000),
      })
      revoked = response.ok || response.status === 401
    } catch {
      revoked = false
    }
  }
  const headers = new Headers(privateHeaders)
  headers.append('Set-Cookie', sessionCookie(request, '', true))
  for (const cookie of editionSignOutCookies(request)) headers.append('Set-Cookie', cookie)
  return Response.json({ authenticated: false, server_session_revoked: revoked }, { headers })
}
