import { useEffect, useId, useRef, type ReactNode } from 'react'
import type { CredentialError, SecretAction } from '../lib/installation-settings'
import { Input } from './ui/input'
import { SelectField } from './ui/select'
import { ReviewFacts } from './operation-review'

// Moves the focus to the control that solves a problem. A new error object
// repeats that for each attempt.
export function useCredentialFocus<T extends HTMLElement>(problem: CredentialError | null) {
  const ref = useRef<T>(null)
  useEffect(() => {
    if (!problem) return
    const control = ref.current?.querySelector<HTMLElement>('[aria-invalid="true"]')
    control?.focus()
    control?.scrollIntoView({ block: 'center' })
  }, [problem])
  return ref
}

export function InstallationCredential({
  label,
  configured,
  moved = false,
  clearable = true,
  clearBlocked = '',
  problem = null,
  action,
  onAction,
  value,
  onValue,
  maxLength = 8192,
}: {
  label: string
  configured: boolean
  // The draft names another server or account than the stored credential is for.
  moved?: boolean
  // False where the credential is always needed.
  clearable?: boolean
  // Why clearing is not possible with the current draft.
  clearBlocked?: string
  problem?: CredentialError | null
  action: SecretAction
  onAction: (value: SecretAction) => void
  value: string
  onValue: (value: string) => void
  maxLength?: number
}) {
  const ref = useCredentialFocus<HTMLDivElement>(problem)
  const errorID = useId()
  const replacing = action === 'replace'
  return (
    <div ref={ref} className="grid gap-3">
      <label>
        {label}
        <SelectField
          label={`${label} action`}
          value={action}
          error={replacing ? undefined : problem?.message}
          onValueChange={(next) => {
            onAction(next as SecretAction)
            onValue('')
          }}
          options={[
            {
              value: 'keep',
              label: configured ? 'Keep stored credential' : 'No stored credential',
              disabled: configured && moved,
            },
            { value: 'replace', label: configured ? 'Replace credential' : 'Add credential' },
            ...(clearable
              ? [
                  {
                    value: 'clear',
                    label: 'Clear stored credential',
                    disabled: !configured || Boolean(clearBlocked),
                  },
                ]
              : []),
          ]}
        />
      </label>
      {replacing && (
        <label>
          New {label.toLowerCase()}
          <Input
            type="password"
            required
            value={value}
            onChange={(event) => onValue(event.target.value)}
            autoComplete="new-password"
            maxLength={maxLength}
            spellCheck={false}
            aria-invalid={problem ? true : undefined}
            aria-describedby={problem ? errorID : undefined}
          />
          {problem && (
            <span id={errorID} className="field-error" role="alert">
              {problem.message}
            </span>
          )}
        </label>
      )}
      <p className="field-help">
        {replacing
          ? configured
            ? 'The new value replaces the stored one when you save and is used from then on. Revoke the old one at its source afterwards.'
            : 'Credentials are write-only and never shown again after saving.'
          : action === 'clear'
            ? clearBlocked ||
              'Saving erases the stored credential; anything that needs it stops working until a new one is added.'
            : configured && moved
              ? `The stored credential belongs to the previous server or account. Choose Replace credential and enter it again${
                  clearable && !clearBlocked
                    ? ', or clear it.'
                    : `. ${clearable ? clearBlocked : ''}`.trimEnd()
                }`
              : `Stored credentials are write-only and never returned to the browser. ${
                  configured && clearable ? clearBlocked : ''
                }`.trimEnd()}
      </p>
    </div>
  )
}

export function InstallationReviewRows({ rows }: { rows: [string, ReactNode][] }) {
  return <ReviewFacts facts={rows} />
}

export function credentialSummary(action: SecretAction, configured: boolean) {
  return action === 'replace'
    ? configured
      ? 'Replace with the entered credential'
      : 'Add the entered credential'
    : action === 'clear'
      ? 'Clear the stored credential'
      : configured
        ? 'Keep the stored credential'
        : 'None'
}

export function useInstallationFormFocus(review: boolean) {
  const ref = useRef<HTMLFormElement>(null)
  const reviewed = useRef(false)
  useEffect(() => {
    if (review) reviewed.current = true
    if (reviewed.current) {
      ref.current?.focus()
      ref.current?.scrollIntoView({ block: 'start' })
    }
  }, [review])
  return ref
}
