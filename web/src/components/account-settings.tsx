import { Input } from './ui/input'
import { Link } from '@tanstack/react-router'
import { Avatar } from './avatar'
import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useReturnedFocus } from '../lib/returned-focus'
import { client, unwrap } from '../lib/client'
import { useAuthStatus } from '../lib/installation-settings'
import { message, timestamp } from '../lib/api'
import { passkeyCredential } from '../lib/webauthn'
import { useScope } from '../lib/scope'
import { Button } from './ui/button'
import { Dialog } from './ui/dialog'
import { Copy, ErrorState, Loading, Note, RequestError } from './shared'
import { Icon } from './icons'
import { focusedDialog, plural, ReviewFacts } from './operation-review'
import {
  SettingsEmpty,
  SettingsRow,
  SettingsRows,
  SettingsSection,
  SettingsState,
} from './settings-section'
import type { components } from '../lib/api.generated'

type Session = components['schemas']['HumanSession']
type Provider = 'github' | 'google' | 'gitlab' | 'oidc'

const providerNames: Record<Provider, string> = {
  github: 'GitHub',
  google: 'Google',
  gitlab: 'GitLab',
  oidc: 'Company SSO',
}
const providerErrors: Record<string, string> = {
  provider_address_mismatch:
    'That provider account uses a different email address. Choose the one with the address of this account.',
  provider_in_use: 'That provider account already signs in to another Hakopod account.',
  mfa_verification_required: 'Verify this session first, then connect the provider again.',
  conflict: 'Another account at this provider is already connected.',
}

// onDialogChange tells the caller when a sign-in method is being set up, so it
// keeps this page until the recovery codes were seen.
export default function AccountSettings({
  onDialogChange,
}: {
  onDialogChange?: (open: boolean) => void
} = {}) {
  const { identity } = useScope()
  const cache = useQueryClient()
  const [action, setAction] = useState<'totp' | 'disable' | 'passkey' | 'codes' | null>(null)
  const [connect, setConnect] = useState<Provider | null>(null)
  const [outcome, setOutcome] = useState<{ connected?: string; error?: string }>({})
  const [remove, setRemove] = useState<{ id: string; name: string } | null>(null)
  const [revoke, setRevoke] = useState<Session | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [verified, setVerified] = useState(false)
  const addPasskeyButton = useRef<HTMLButtonElement>(null)
  const passkeysChanged = useRef(false)
  const security = useQuery({
    queryKey: ['account-security'],
    queryFn: ({ signal }) => unwrap(client.GET('/auth/security', { signal })),
    staleTime: 30000,
    gcTime: 0,
  })
  const sessions = useQuery({
    queryKey: ['account-sessions'],
    queryFn: ({ signal }) => unwrap(client.GET('/auth/sessions', { signal })),
    staleTime: 30000,
    gcTime: 0,
  })
  const signIn = useAuthStatus()
  // A provider returns here with its outcome in the address.
  useEffect(() => {
    const result = new URLSearchParams(window.location.hash.slice(1))
    const connected = providerNames[result.get('provider') as Provider]
    const failed = providerErrors[result.get('provider_error') || '']
    if (!connected && !failed) return
    setOutcome({ connected, error: failed })
    window.history.replaceState(null, '', window.location.pathname + window.location.search)
  }, [])
  const refresh = () => {
    void cache.invalidateQueries({ queryKey: ['me'] })
    void cache.invalidateQueries({ queryKey: ['cloud-session'] })
    void cache.invalidateQueries({ queryKey: ['account-security'] })
    void cache.invalidateQueries({ queryKey: ['account-sessions'] })
  }
  const role = identity.owner ? 'Super admin' : identity.admin ? 'Administrator' : 'Member'
  const data = security.data
  const factor = Boolean(data && (data.totp_enabled || data.passkeys.length))
  // The API refuses these changes until this session proved a factor.
  const unverified = Boolean(data && factor && !data.mfa_verified)
  const passkeyCount = data?.passkeys.length
  // "Add passkey" moves when the first passkey arrives or the last one goes, and
  // a removed row takes its button along. Keep the keyboard focus here.
  useEffect(() => {
    if (passkeysChanged.current && document.activeElement === document.body)
      addPasskeyButton.current?.focus()
  }, [passkeyCount])
  const passkeyDone = () => {
    passkeysChanged.current = true
    refresh()
  }
  const passkeyDialogClosed = (event: Event) => {
    if (!passkeysChanged.current) return
    event.preventDefault()
    addPasskeyButton.current?.focus()
  }
  const settingUp = Boolean(action)
  useEffect(() => onDialogChange?.(settingUp), [onDialogChange, settingUp])
  const providers = (Object.keys(providerNames) as Provider[]).filter(
    (name) => signIn.data?.providers.includes(name) || data?.providers?.includes(name),
  )
  const sessionCount = sessions.data?.items.length
  const summary = [
    data && (data.totp_enabled ? 'Two-factor on' : 'Two-factor off'),
    data && plural(data.passkeys.length, 'passkey'),
    sessionCount !== undefined && plural(sessionCount, 'active session'),
  ]
    .filter(Boolean)
    .join(' · ')
  const addPasskey = (
    <Button
      ref={addPasskeyButton}
      disabled={!data?.password_enabled || unverified}
      onClick={() => {
        passkeysChanged.current = false
        setAction('passkey')
      }}
    >
      Add passkey
    </Button>
  )
  return (
    <>
      <SettingsSection
        title="Account security"
        help="How you sign in, and the browser and CLI sessions issued to your account."
        state={summary || undefined}
      >
        <SettingsRows label="Your account">
          <SettingsRow
            className="settings-row-member"
            mark={<Avatar name={identity.name || 'Member'} url={identity.avatar_url} />}
            name={identity.name || 'Member'}
            detail={
              data?.address_confirmed === false
                ? `${identity.email} · Address not confirmed`
                : identity.email
            }
            status={<span className="label-chip">{role}</span>}
            actions={
              <Button asChild size="sm">
                <Link to="/settings/profile">Edit profile</Link>
              </Button>
            }
          />
        </SettingsRows>
        {data?.organization_mfa_required && !unverified && (
          <Note>
            MFA is required by your organization. Keep at least one authenticator or passkey.
          </Note>
        )}
        {data?.organization_mfa_required && !factor && (
          <Note>Add an authenticator or passkey below to continue.</Note>
        )}
        {outcome.connected && <Note>{outcome.connected} now signs in to this account.</Note>}
        {outcome.error && <RequestError error={outcome.error} />}
        {data && !data.password_enabled && (
          <Note>
            Set a password before adding an authenticator or passkey.{' '}
            <a href="/login/forgot">Set a password by email</a>. Existing passkeys still work for
            sign-in.
          </Note>
        )}
      </SettingsSection>
      {security.isPending ? (
        <Loading />
      ) : security.error ? (
        <ErrorState error={security.error} />
      ) : (
        data && (
          <>
            {unverified && (
              <VerifySession
                passkey={data.passkeys.length > 0}
                authenticator={data.totp_enabled}
                required={Boolean(data.organization_mfa_required)}
                onSuccess={() => {
                  setVerified(true)
                  refresh()
                }}
              />
            )}
            {verified && !unverified && <VerifiedNotice />}
            <SettingsSection
              level={3}
              title="Two-factor authentication"
              help="Protect sign-in with an authenticator app."
              state={data.totp_enabled ? 'On' : 'Off'}
              actions={
                <Button
                  disabled={
                    !data.password_enabled ||
                    unverified ||
                    Boolean(
                      data.organization_mfa_required && data.totp_enabled && !data.passkeys.length,
                    )
                  }
                  onClick={() => setAction(data.totp_enabled ? 'disable' : 'totp')}
                >
                  {data.totp_enabled ? 'Disable authenticator' : 'Set up authenticator'}
                </Button>
              }
            />
            <SettingsSection
              level={3}
              title="Passkeys"
              help="Sign in with this device or a security key."
              state={data.passkeys.length ? plural(data.passkeys.length, 'passkey') : undefined}
              actions={data.passkeys.length > 0 && addPasskey}
            >
              {data.passkeys.length ? (
                <SettingsRows label="Passkeys">
                  {data.passkeys.map((key) => (
                    <SettingsRow
                      key={key.id}
                      mark={<Icon name="key" size={16} />}
                      name={key.name}
                      detail={`Added ${timestamp(key.created_at)}`}
                      meta={
                        key.last_used_at ? `Last used ${timestamp(key.last_used_at)}` : 'Never used'
                      }
                      actions={
                        <Button
                          size="sm"
                          variant="ghost"
                          disabled={!data.password_enabled || unverified}
                          aria-label={`Remove passkey ${key.name}`}
                          onClick={() => {
                            passkeysChanged.current = false
                            setRemove(key)
                          }}
                        >
                          Remove
                        </Button>
                      }
                    />
                  ))}
                </SettingsRows>
              ) : (
                <SettingsEmpty title="No passkeys" action={addPasskey}>
                  Add one to sign in without a password.
                </SettingsEmpty>
              )}
            </SettingsSection>
            {factor && (
              <SettingsSection
                level={3}
                title="Recovery codes"
                help="Each code signs you in once when your passkey or authenticator is lost. Without a code, an administrator can reset your sign-in methods under People."
                state={
                  data.recovery_codes_remaining
                    ? `${plural(data.recovery_codes_remaining, 'code')} left`
                    : 'None left. Create new codes before you need them.'
                }
                actions={
                  <Button
                    disabled={!data.password_enabled || unverified}
                    onClick={() => setAction('codes')}
                  >
                    New recovery codes
                  </Button>
                }
              />
            )}
            {providers.length > 0 && (
              <SettingsSection
                level={3}
                title="Sign-in providers"
                help="The provider account must use the same email address as this account. Connecting it confirms the address."
              >
                <SettingsRows label="Sign-in providers">
                  {providers.map((name) => {
                    const connected = data.providers?.includes(name)
                    return (
                      <SettingsRow
                        key={name}
                        mark={<Icon name="shield" size={16} />}
                        name={providerNames[name]}
                        status={
                          <SettingsState tone={connected ? 'ok' : 'muted'}>
                            {connected ? 'Connected' : 'Not connected'}
                          </SettingsState>
                        }
                        actions={
                          !connected && (
                            <Button
                              size="sm"
                              disabled={!data.password_enabled || unverified}
                              aria-label={`Connect ${providerNames[name]}`}
                              onClick={() => setConnect(name)}
                            >
                              Connect
                            </Button>
                          )
                        }
                      />
                    )
                  })}
                </SettingsRows>
              </SettingsSection>
            )}
            {connect && (
              <SecurityAction
                action="connect"
                provider={connect}
                accountLabel={identity.email || identity.name || identity.id}
                mfa={data.totp_enabled}
                onClose={() => setConnect(null)}
                onSuccess={refresh}
              />
            )}
            {action && (
              <SecurityAction
                action={action}
                accountLabel={identity.email || identity.name || identity.id}
                mfa={data.totp_enabled}
                onClose={() => setAction(null)}
                onSuccess={action === 'passkey' ? passkeyDone : refresh}
                onCloseAutoFocus={action === 'passkey' ? passkeyDialogClosed : undefined}
              />
            )}
            {remove && (
              <SecurityAction
                action="remove"
                accountLabel={identity.email || identity.name || identity.id}
                passkey={remove}
                mfa={data.totp_enabled}
                onClose={() => setRemove(null)}
                onSuccess={passkeyDone}
                onCloseAutoFocus={passkeyDialogClosed}
              />
            )}
          </>
        )
      )}
      <SettingsSection
        level={3}
        title="Active sessions"
        help="Browser and CLI sessions issued to your account."
        state={sessionCount !== undefined ? plural(sessionCount, 'session') : undefined}
      >
        {sessions.isPending ? (
          <Loading rows={2} />
        ) : sessions.error ? (
          <ErrorState error={sessions.error} />
        ) : (
          <SettingsRows label="Active sessions">
            {sessions.data?.items.slice(0, 100).map((session) => (
              <SettingsRow
                key={session.id}
                mark={<Icon name={session.kind === 'browser' ? 'globe' : 'terminal'} size={16} />}
                name={<span className="capitalize">{session.kind}</span>}
                detail={`Created ${timestamp(session.created_at)} · Expires ${timestamp(session.expires_at)}`}
                status={session.current && <SettingsState tone="ok">This session</SettingsState>}
                meta={
                  session.last_used_at
                    ? `Last used ${timestamp(session.last_used_at)}`
                    : 'Never used'
                }
                actions={
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() => {
                      setError('')
                      setRevoke(session)
                    }}
                    aria-label={`Revoke ${session.kind} session ${session.id}`}
                  >
                    Revoke
                  </Button>
                }
              />
            ))}
          </SettingsRows>
        )}
      </SettingsSection>
      <Dialog
        open={Boolean(revoke)}
        className={focusedDialog}
        onOpenChange={(open) => {
          if (!busy && !open) setRevoke(null)
        }}
        title="Revoke this session?"
        description={
          revoke?.current
            ? 'You will be signed out of this browser.'
            : 'This browser or terminal will need to sign in again.'
        }
      >
        <div className="dialog-body">
          {revoke && (
            <ReviewFacts
              facts={[
                ['Session', `${revoke.kind}${revoke.current ? ' · this session' : ''}`],
                ['Created', timestamp(revoke.created_at)],
                ['Last used', revoke.last_used_at ? timestamp(revoke.last_used_at) : 'Never used'],
              ]}
            />
          )}
          {error && <RequestError error={error} />}
        </div>
        <div className="dialog-footer">
          <Button disabled={busy} onClick={() => setRevoke(null)}>
            Cancel
          </Button>
          <Button
            variant="danger"
            disabled={busy || !revoke}
            onClick={async () => {
              if (!revoke || busy) return
              setBusy(true)
              setError('')
              try {
                await unwrap(
                  client.DELETE('/auth/sessions/{id}', { params: { path: { id: revoke.id } } }),
                )
                if (revoke.current) {
                  await fetch('/session', { method: 'DELETE' })
                  window.location.assign('/')
                } else {
                  setRevoke(null)
                  refresh()
                }
              } catch (err) {
                setError(message(err))
              } finally {
                setBusy(false)
              }
            }}
          >
            {busy ? 'Revoking…' : revoke?.current ? 'Revoke and sign out' : 'Revoke session'}
          </Button>
        </div>
      </Dialog>
    </>
  )
}

// The form it replaces is gone, so this takes the keyboard focus.
function VerifiedNotice() {
  const notice = useRef<HTMLDivElement>(null)
  useEffect(() => notice.current?.focus(), [])
  return (
    <div ref={notice} role="status" tabIndex={-1}>
      <Note>This session is verified. You can change how you sign in.</Note>
    </div>
  )
}

// The second step of a password sign-in. A passkey, an authenticator code and a
// recovery code all prove the account to this session.
function VerifySession({
  passkey,
  authenticator,
  required,
  onSuccess,
}: {
  passkey: boolean
  authenticator: boolean
  required: boolean
  onSuccess: () => void
}) {
  const [code, setCode] = useState('')
  const [busy, setBusy] = useState(false)
  useReturnedFocus(busy)
  const [error, setError] = useState('')
  async function verify(proof: () => Promise<unknown>) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await proof()
      setCode('')
      onSuccess()
    } catch (err) {
      setError(message(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <SettingsSection
      level={3}
      title="Verify this session"
      state={
        required
          ? 'Confirm a second factor to continue.'
          : 'Confirm a second factor to change how you sign in or who controls the server.'
      }
      help="If your passkey or authenticator is lost, enter one of your recovery codes. If you have none left, an administrator can reset your sign-in methods under People. The installation owner resets them on the server."
    >
      <form
        className="settings-inline-controls mt-3"
        onSubmit={(event) => {
          event.preventDefault()
          void verify(() => unwrap(client.POST('/auth/mfa/verify', { body: { code } })))
        }}
      >
        {passkey && (
          <Button
            type="button"
            variant="primary"
            disabled={busy}
            onClick={() =>
              void verify(async () => {
                const start = await unwrap(client.POST('/auth/passkeys/verify/start', { body: {} }))
                const credential = await passkeyCredential(start.options.publicKey)
                await unwrap(
                  client.POST('/auth/passkeys/verify/finish', {
                    body: { challenge: start.challenge, credential },
                  }),
                )
              })
            }
          >
            Verify with passkey
          </Button>
        )}
        <label className="grid gap-1.5">
          {authenticator ? 'Authenticator or recovery code' : 'Recovery code'}
          <Input
            autoComplete="one-time-code"
            required
            maxLength={128}
            value={code}
            onChange={(event) => setCode(event.target.value)}
          />
        </label>
        <Button type="submit" variant={passkey ? undefined : 'primary'} disabled={busy}>
          Verify code
        </Button>
      </form>
      {error && <RequestError error={error} />}
    </SettingsSection>
  )
}

function SecurityAction({
  action,
  accountLabel,
  passkey,
  provider,
  mfa,
  onClose,
  onSuccess,
  onCloseAutoFocus,
}: {
  action: 'totp' | 'disable' | 'passkey' | 'remove' | 'codes' | 'connect'
  accountLabel: string
  provider?: Provider
  passkey?: { id: string; name: string }
  mfa: boolean
  onClose: () => void
  onSuccess: () => void
  onCloseAutoFocus?: (event: Event) => void
}) {
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [name, setName] = useState('')
  const [confirmation, setConfirmation] = useState('')
  const confirmationTarget =
    action === 'remove'
      ? passkey?.name || passkey?.id
      : action === 'disable'
        ? accountLabel
        : undefined
  const [setup, setSetup] = useState<{
    challenge: string
    secret: string
    otpauth_url: string
  } | null>(null)
  const [recovery, setRecovery] = useState<string[]>([])
  const [busy, setBusy] = useState(false)
  useReturnedFocus(busy)
  const [error, setError] = useState('')
  const titles = {
    totp: 'Set up an authenticator',
    disable: 'Disable authenticator',
    passkey: 'Add a passkey',
    remove: `Remove ${passkey?.name || 'passkey'}`,
    codes: 'Create new recovery codes',
    connect: `Connect ${provider ? providerNames[provider] : 'provider'}`,
  }
  const submitLabels = {
    totp: 'Start setup',
    disable: 'Disable authenticator',
    passkey: 'Register passkey',
    remove: 'Remove passkey',
    codes: 'Replace recovery codes',
    connect: `Continue to ${provider ? providerNames[provider] : 'provider'}`,
  }
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!busy && !open) onClose()
      }}
      onCloseAutoFocus={onCloseAutoFocus}
      title={titles[action]}
      description={
        recovery.length
          ? 'Save these recovery codes now. Each works once.'
          : action === 'codes'
            ? 'Codes you saved earlier stop working.'
            : 'Confirm this account change securely.'
      }
    >
      <form
        onSubmit={async (event) => {
          event.preventDefault()
          if (busy || (confirmationTarget && confirmation !== confirmationTarget)) return
          setBusy(true)
          setError('')
          try {
            if (action === 'totp' && !setup) {
              setSetup(await unwrap(client.POST('/auth/mfa/totp/start', { body: { password } })))
              setPassword('')
            } else if (action === 'totp' && setup) {
              const result = await unwrap(
                client.POST('/auth/mfa/totp/confirm', {
                  body: { challenge: setup.challenge, code },
                }),
              )
              setRecovery(result.recovery_codes)
              setSetup(null)
              setCode('')
              onSuccess()
            } else if (action === 'disable') {
              await unwrap(client.POST('/auth/mfa/totp/disable', { body: { password, code } }))
              onSuccess()
              onClose()
            } else if (action === 'remove' && passkey) {
              await unwrap(
                client.DELETE('/auth/passkeys/{id}', {
                  params: { path: { id: passkey.id } },
                  body: { password, code },
                }),
              )
              onSuccess()
              onClose()
            } else if (action === 'passkey') {
              const start = await unwrap(
                client.POST('/auth/passkeys/register/start', { body: { name, password, code } }),
              )
              setPassword('')
              setCode('')
              const credential = await passkeyCredential(start.options.publicKey, true)
              const result = await unwrap(
                client.POST('/auth/passkeys/register/finish', {
                  body: { challenge: start.challenge, credential },
                }),
              )
              onSuccess()
              if (result.recovery_codes?.length) setRecovery(result.recovery_codes)
              else onClose()
            } else if (action === 'codes') {
              const result = await unwrap(
                client.POST('/auth/mfa/recovery-codes', { body: { password, code } }),
              )
              setPassword('')
              setCode('')
              setRecovery(result.recovery_codes)
              onSuccess()
            } else if (action === 'connect' && provider) {
              const result = await unwrap(
                client.POST('/auth/oauth/{provider}/connect', {
                  params: { path: { provider } },
                  body: { password, code },
                }),
              )
              window.location.assign(result.authorization_url)
              return
            }
          } catch (err) {
            setError(message(err))
          } finally {
            setBusy(false)
          }
        }}
      >
        <div className="dialog-body auth-form">
          {recovery.length ? (
            <>
              <div className="recovery-codes">
                {recovery.map((value) => (
                  <code key={value}>{value}</code>
                ))}
              </div>
              <Copy value={recovery.join('\n')} />
              <Note>
                Keep these codes somewhere secure outside this account. They will not appear again.
              </Note>
            </>
          ) : setup ? (
            <>
              <p>
                Add this setup key to your authenticator app, then enter its current six-digit code.
              </p>
              <div className="secret-once">
                <code>{setup.secret}</code>
                <Copy value={setup.secret} />
              </div>
              <label>
                Authenticator code
                <Input
                  value={code}
                  onChange={(e) => setCode(e.target.value)}
                  autoComplete="one-time-code"
                  inputMode="numeric"
                  pattern="[0-9]{6}"
                  maxLength={6}
                  required
                />
              </label>
            </>
          ) : (
            <>
              {action === 'passkey' && (
                <label>
                  Passkey name
                  <Input
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    placeholder="This device"
                    maxLength={80}
                    required
                  />
                </label>
              )}
              <label>
                Current password
                <Input
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  autoComplete="current-password"
                  maxLength={128}
                  required
                />
              </label>
              {(mfa || action === 'disable') && (
                <label>
                  Authenticator or recovery code
                  <Input
                    value={code}
                    onChange={(e) => setCode(e.target.value)}
                    autoComplete="one-time-code"
                    maxLength={128}
                    required
                  />
                </label>
              )}
              {confirmationTarget && (
                <label>
                  Type <code>{confirmationTarget}</code> to confirm{' '}
                  {action === 'remove' ? 'passkey removal' : 'disabling your authenticator'}
                  <Input
                    value={confirmation}
                    onChange={(event) => setConfirmation(event.target.value)}
                    autoComplete="off"
                    spellCheck={false}
                    required
                    aria-label={action === 'remove' ? 'Confirm passkey name' : 'Confirm account'}
                  />
                </label>
              )}
            </>
          )}
          {error && <RequestError error={error} />}
        </div>
        <div className="dialog-footer">
          <Button type="button" disabled={busy} onClick={onClose}>
            {recovery.length ? 'I saved my codes' : 'Cancel'}
          </Button>
          {!recovery.length && (
            <Button
              type="submit"
              variant={action === 'disable' || action === 'remove' ? 'danger' : 'primary'}
              disabled={busy || Boolean(confirmationTarget && confirmation !== confirmationTarget)}
            >
              {busy ? 'Working…' : setup ? 'Verify authenticator' : submitLabels[action]}
            </Button>
          )}
        </div>
      </form>
    </Dialog>
  )
}
