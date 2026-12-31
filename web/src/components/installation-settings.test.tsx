import assert from 'node:assert/strict'
import test from 'node:test'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ScopeContext } from '../lib/scope'
import { InstallationAccess } from './installation-access'
import { InstallationCredential, credentialSummary } from './installation-form-fields'
import {
  CredentialError,
  loginProviderClearBlocked,
  loginProviderMoved,
  prepareLoginProvider,
  prepareSMTP,
  smtpClearBlocked,
  type LoginProviderSettings,
  type SMTPSettings,
} from '../lib/installation-settings'

const provider: LoginProviderSettings = {
  provider: 'oidc',
  enabled: true,
  client_id: 'client',
  secret_configured: true,
  issuer_url: 'https://id.example.test/realm',
  revision: 7,
  callback_url: 'https://console.example.test/api/v1/auth/oauth/oidc/callback',
  encryption_ready: true,
}
const smtp: SMTPSettings = {
  revision: 3,
  source: 'operator',
  enabled: true,
  host: 'smtp.example.test',
  port: 587,
  security: 'starttls',
  username: 'sender',
  from_email: 'sender@example.test',
  password_set: true,
  encryption_ready: true,
}

test('a stored credential is not kept when its server or account changes', () => {
  for (const change of [
    { host: 'other.example.test' },
    { port: 465 },
    { security: 'tls' as const },
    { username: 'someone-else' },
  ]) {
    const draft = { ...smtp, ...change }
    assert.throws(() => prepareSMTP(draft, 'keep', '', smtp), /SMTP password again/)
    assert.throws(
      () => prepareSMTP({ ...draft, enabled: false }, 'keep', '', smtp),
      /SMTP password again/,
    )
    assert.equal(prepareSMTP(draft, 'replace', 'entered-again', smtp).password, 'entered-again')
  }
  assert.equal(
    prepareSMTP(
      { ...smtp, host: 'SMTP.example.test ', from_email: 'new@example.test' },
      'keep',
      '',
      smtp,
    ).from_email,
    'new@example.test',
  )
  assert.equal(
    prepareSMTP({ ...smtp, host: 'new.example.test' }, 'keep', '', {
      ...smtp,
      password_set: false,
      username: '',
    }).host,
    'new.example.test',
  )
  for (const change of [
    { issuer_url: 'https://other.example.test/realm' },
    { client_id: 'other-client' },
  ]) {
    const draft = { ...provider, ...change }
    assert.equal(loginProviderMoved(provider, draft), true)
    assert.throws(() => prepareLoginProvider(draft, 'keep', '', provider), /client secret again/)
    assert.equal(
      prepareLoginProvider(draft, 'replace', 'entered-again', provider).client_secret,
      'entered-again',
    )
  }
  assert.equal(
    prepareLoginProvider({ ...provider, enabled: false }, 'keep', '', provider).enabled,
    false,
  )
  const field = (moved: boolean) =>
    renderToStaticMarkup(
      <InstallationCredential
        label="SMTP password"
        configured
        moved={moved}
        action="keep"
        onAction={() => {}}
        value=""
        onValue={() => {}}
      />,
    )
  assert.match(field(true), /belongs to the previous server or account/)
  assert.doesNotMatch(field(false), /belongs to the previous/)
})

test('clearing a stored credential is offered only where it is accepted', () => {
  // The hint and the check before the review must agree.
  for (const enabled of [true, false]) {
    for (const username of ['sender', '']) {
      const draft = { ...smtp, enabled, username }
      if (smtpClearBlocked(draft))
        assert.throws(() => prepareSMTP(draft, 'clear', '', smtp), CredentialError)
      else assert.equal(prepareSMTP(draft, 'clear', '', smtp).clear_password, true)
    }
    const draft = { ...provider, enabled }
    if (loginProviderClearBlocked(draft))
      assert.throws(() => prepareLoginProvider(draft, 'clear', '', provider), CredentialError)
    else assert.equal(prepareLoginProvider(draft, 'clear', '', provider).clear_secret, true)
  }
  assert.throws(
    () => prepareSMTP({ ...smtp, host: 'other.example.test' }, 'keep', '', smtp),
    (error: Error) => error instanceof CredentialError && !/clear/.test(error.message),
  )
  assert.throws(
    () => prepareSMTP({ ...smtp, username: '' }, 'keep', '', smtp),
    (error: Error) => error instanceof CredentialError && /or clear it/.test(error.message),
  )
  // Errors of other fields are not shown at the credential.
  assert.throws(
    () => prepareSMTP({ ...smtp, host: '' }, 'keep', '', smtp),
    (error: Error) => !(error instanceof CredentialError),
  )
  assert.equal(credentialSummary('replace', false), 'Add the entered credential')
  assert.equal(credentialSummary('replace', true), 'Replace with the entered credential')
})

test('a credential problem is shown at the credential field', () => {
  const field = (props: Partial<Parameters<typeof InstallationCredential>[0]>) =>
    renderToStaticMarkup(
      <InstallationCredential
        label="Auth key"
        configured
        moved
        action="keep"
        onAction={() => {}}
        value=""
        onValue={() => {}}
        {...props}
      />,
    )
  for (const action of ['keep', 'replace'] as const) {
    const html = field({ action, problem: new CredentialError('Enter the key again.') })
    assert.match(html, /role="alert"[^>]*>Enter the key again\./)
    const control = html.match(action === 'keep' ? /<button[^>]*>/ : /<input type="password"[^>]*>/)
    assert.match(control?.[0] ?? '', /aria-invalid="true"/)
    const described = control?.[0].match(/aria-describedby="([^"]+)"/)?.[1]
    assert.ok(described && html.includes(`id="${described}"`))
  }
  assert.doesNotMatch(field({}), /role="alert"|aria-invalid="true"/)
  assert.match(field({}), /or clear it/)
  assert.doesNotMatch(field({ clearable: false }), /clear/i)
  assert.match(
    field({ clearBlocked: 'Turn off sign-in to clear it.' }),
    /Turn off sign-in to clear it/,
  )
  assert.doesNotMatch(field({ clearBlocked: 'Turn off sign-in to clear it.' }), /or clear it/)
})

test('installation forms retain stored credentials unless replacement or removal is explicit', () => {
  assert.equal(
    'client_secret' in prepareLoginProvider(provider, 'keep', 'stale-local-secret'),
    false,
  )
  assert.equal('clear_secret' in prepareLoginProvider(provider, 'keep', ''), false)
  assert.equal(
    prepareLoginProvider(provider, 'replace', 'new-local-secret').client_secret,
    'new-local-secret',
  )
  assert.throws(() => prepareLoginProvider(provider, 'replace', ''), /new client secret/)
  assert.throws(() => prepareLoginProvider(provider, 'clear', ''), /enabled provider/)
  assert.equal(
    prepareLoginProvider({ ...provider, enabled: false }, 'clear', '').clear_secret,
    true,
  )
  assert.equal(prepareLoginProvider(provider, 'keep', '').expected_revision, 7)
  assert.equal('password' in prepareSMTP(smtp, 'keep', 'stale-local-password'), false)
  assert.equal('clear_password' in prepareSMTP(smtp, 'keep', ''), false)
  assert.equal(prepareSMTP(smtp, 'replace', 'new-local-password').password, 'new-local-password')
  assert.throws(() => prepareSMTP(smtp, 'clear', ''), /SMTP authentication/)
  assert.equal(prepareSMTP({ ...smtp, username: '' }, 'clear', '').clear_password, true)
  assert.equal(prepareSMTP(smtp, 'keep', '').expected_revision, 3)
})

test('installation form validation rejects unsafe issuer URLs and invalid ports', () => {
  for (const issuer_url of [
    'http://id.example.test',
    'https://user:password@id.example.test',
    'https://id.example.test/?token=value',
    'https://id.example.test/#token',
  ])
    assert.throws(
      () => prepareLoginProvider({ ...provider, issuer_url }, 'keep', ''),
      /HTTPS issuer/,
    )
  for (const port of [0, 65536, NaN, 12.5])
    assert.throws(() => prepareSMTP({ ...smtp, port }, 'keep', ''), /port/)
})

test('installation controls stay unmounted for Cloud and non-admin identities', () => {
  for (const admin of [false, true])
    for (const mode of ['managed-cloud', 'self-hosted', undefined]) {
      const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } })
      if (mode) cache.setQueryData(['auth-status'], { deployment_mode: mode })
      const identity = {
        id: 'fixture',
        name: 'Fixture',
        admin,
        owner: admin,
        permissions: [],
        project: '',
        environment: '',
        credential_type: 'browser' as const,
      }
      try {
        const html = renderToStaticMarkup(
          <QueryClientProvider client={cache}>
            <ScopeContext.Provider
              value={{
                project: '',
                environment: '',
                identity,
                can: () => false,
                syncScope: () => {},
              }}
            >
              <InstallationAccess>
                <button>Private installation control</button>
              </InstallationAccess>
            </ScopeContext.Provider>
          </QueryClientProvider>,
        )
        assert.equal(
          html.includes('Private installation control'),
          admin && mode === 'self-hosted',
          `${admin}/${mode}`,
        )
      } finally {
        cache.clear()
      }
    }
})

test('SMTP validation applies backend byte limits before review', () => {
  assert.throws(() => prepareSMTP({ ...smtp, username: 'é'.repeat(129) }, 'keep', ''), /256 bytes/)
  assert.throws(
    () => prepareSMTP({ ...smtp, from_email: 'é'.repeat(128) }, 'keep', ''),
    /254 bytes/,
  )
  assert.throws(() => prepareSMTP(smtp, 'replace', 'é'.repeat(2049)), /4096 bytes/)
  assert.equal(prepareSMTP(smtp, 'replace', 'é'.repeat(2048)).password?.length, 2048)
  for (const delimiter of ['\0', '\r', '\n'])
    assert.throws(
      () => prepareSMTP(smtp, 'replace', `password${delimiter}suffix`),
      /NUL or line breaks/,
    )
  assert.throws(
    () => prepareSMTP({ ...smtp, username: 'user\u0085name' }, 'keep', ''),
    /control characters/,
  )
})
