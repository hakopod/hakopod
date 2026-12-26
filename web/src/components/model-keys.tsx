import { useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { message, timestamp } from '../lib/api'
import { client, unwrap } from '../lib/client'
import { useModelKeys, type Model, type ModelKey } from '../lib/models'
import { useScope } from '../lib/scope'
import { Icon } from './icons'
import { PrivateAddressNote } from './model-parts'
import {
  CopyValue,
  DiscardPrompt,
  focusedDialog,
  ReviewFacts,
  ReviewNotice,
} from './operation-review'
import { ResourceEmpty, ResourceError, ResourceRow, ResourceRows } from './resource-card'
import { HeadingHelp, Loading, RequestError } from './shared'
import { Button } from './ui/button'
import { Dialog } from './ui/dialog'
import { Input } from './ui/input'

const limit = (perMinute: number) =>
  perMinute ? `${perMinute.toLocaleString('en-US')} requests per minute` : 'No request limit'

export function ModelKeys({ model, canManage }: { model: Model; canManage: boolean }) {
  const keys = useModelKeys(model.id)
  const [creating, setCreating] = useState(false)
  const [deleting, setDeleting] = useState<ModelKey | null>(null)
  return (
    <section className="app-workspace-section" aria-labelledby="model-keys-heading">
      <div className="app-workspace-section-head">
        <div className="flex items-center gap-1">
          <h2 id="model-keys-heading">Access keys</h2>
          <HeadingHelp title="access keys">
            An access key lets a person or a script outside your applications call this model
            through its public address. Connected applications receive their own key and do not need
            one of these.
          </HeadingHelp>
        </div>
        {canManage && (
          <Button size="sm" onClick={() => setCreating(true)}>
            Create access key
          </Button>
        )}
      </div>
      {keys.isPending ? (
        <Loading rows={2} />
      ) : !keys.data ? (
        <ResourceError
          error={keys.error}
          retry={() => void keys.refetch()}
          subject="this model’s access keys"
        />
      ) : (
        <ModelKeyRows
          keys={keys.data.items}
          onDelete={canManage ? (key) => setDeleting(key) : undefined}
        />
      )}
      {creating && <CreateModelKey model={model} onClose={() => setCreating(false)} />}
      {deleting && (
        <DeleteModelKey model={model} target={deleting} onClose={() => setDeleting(null)} />
      )}
    </section>
  )
}

export function ModelKeyRows({
  keys,
  onDelete,
}: {
  keys: ModelKey[]
  onDelete?: (key: ModelKey) => void
}) {
  if (!keys.length) return <ResourceEmpty icon="key" title="No access keys" />
  return (
    <ResourceRows label="Access keys" className="model-key-rows">
      {keys.map((key) => (
        <ResourceRow
          key={key.id}
          identity={<span>{key.name}</span>}
          detail={
            <span>
              {limit(key.requests_per_minute)}
              {key.kind === 'application' && ' · Application key, removed when it disconnects'}
            </span>
          }
          meta={`Created ${timestamp(key.created_at)}`}
          actions={
            onDelete &&
            key.kind === 'access' && (
              <Button
                size="icon"
                variant="ghost"
                aria-label={`Delete access key ${key.name}`}
                onClick={() => onDelete(key)}
              >
                <Icon name="trash" size={14} />
              </Button>
            )
          }
        />
      ))}
    </ResourceRows>
  )
}

/** The only place a key value is rendered. */
export function NewModelKey({ name, value }: { name: string; value: string }) {
  return (
    <>
      <ReviewNotice tone="warn" title="Copy this key now">
        It is shown once. Hakopod cannot show it again; if you lose it, delete it and create
        another.
      </ReviewNotice>
      <div className="created-key">
        <code className="select-all">{value}</code>
        <CopyValue value={value} what={`access key ${name}`} />
      </div>
    </>
  )
}

function CreateModelKey({ model, onClose }: { model: Model; onClose: () => void }) {
  const cache = useQueryClient()
  const { identity } = useScope()
  const [name, setName] = useState('')
  const [perMinute, setPerMinute] = useState('60')
  // The value lives only in this dialog's state: never in a query cache, URL or storage.
  const [value, setValue] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [discarding, setDiscarding] = useState(false)
  useEffect(() => {
    // A page kept by the browser's back cache must not still hold the key.
    const drop = () => setValue('')
    window.addEventListener('pagehide', drop)
    return () => window.removeEventListener('pagehide', drop)
  }, [])
  return (
    <Dialog
      open
      className={focusedDialog}
      onOpenChange={(open) => {
        if (open || busy) return
        if (value || name) setDiscarding(true)
        else onClose()
      }}
      title={value ? 'Your access key is ready' : 'Create access key'}
      description={
        value ? `It can call ${model.name} and no other model.` : `For requests to ${model.name}.`
      }
    >
      <form
        onSubmit={async (event) => {
          event.preventDefault()
          if (busy || value) return
          setBusy(true)
          setError('')
          try {
            const created = await unwrap(
              client.POST('/models/{id}/keys', {
                params: { path: { id: model.id } },
                body: { name: name.trim(), requests_per_minute: Number(perMinute) },
              }),
            )
            setValue(created.value)
            void cache.invalidateQueries({ queryKey: ['model-keys', model.id] })
          } catch (cause) {
            setError(message(cause))
          } finally {
            setBusy(false)
          }
        }}
      >
        <div className="dialog-body field-stack">
          {value ? (
            <NewModelKey name={name} value={value} />
          ) : (
            <>
              {model.internal_url && !model.public_url && (
                <div className="grid gap-1">
                  <code className="break-all text-xs">{model.internal_url}</code>
                  <PrivateAddressNote model={model} admin={identity.admin} />
                </div>
              )}
              <label>
                Key name
                <Input
                  required
                  maxLength={64}
                  autoComplete="off"
                  placeholder="notebook"
                  value={name}
                  disabled={busy}
                  onChange={(event) => setName(event.target.value)}
                />
              </label>
              <label>
                Requests per minute
                <Input
                  required
                  type="number"
                  inputMode="numeric"
                  min={0}
                  max={100000}
                  step={1}
                  value={perMinute}
                  disabled={busy}
                  aria-describedby="model-key-limit-help"
                  onChange={(event) => setPerMinute(event.target.value)}
                />
                <span className="field-help" id="model-key-limit-help">
                  Use 0 for no limit.
                </span>
              </label>
            </>
          )}
          {error && <RequestError error={error} />}
        </div>
        {discarding ? (
          <DiscardPrompt
            keepLabel={value ? 'Keep key visible' : 'Keep editing'}
            discardLabel={value ? 'Close' : 'Discard draft'}
            onKeep={() => setDiscarding(false)}
            onDiscard={onClose}
          >
            {value
              ? 'This key is not shown again. Copy it before closing.'
              : 'Discard this access key draft?'}
          </DiscardPrompt>
        ) : (
          <div className="dialog-footer">
            {value ? (
              <Button variant="primary" onClick={onClose}>
                Done
              </Button>
            ) : (
              <>
                <Button disabled={busy} onClick={onClose}>
                  Cancel
                </Button>
                <Button
                  type="submit"
                  variant="primary"
                  aria-busy={busy || undefined}
                  disabled={busy || !name.trim()}
                >
                  {busy ? 'Creating…' : 'Create access key'}
                </Button>
              </>
            )}
          </div>
        )}
      </form>
    </Dialog>
  )
}

function DeleteModelKey({
  model,
  target,
  onClose,
}: {
  model: Model
  target: ModelKey
  onClose: () => void
}) {
  const cache = useQueryClient()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  return (
    <Dialog
      open
      className={focusedDialog}
      onOpenChange={(open) => {
        if (!open && !busy) onClose()
      }}
      title={`Delete access key ${target.name}?`}
      description="This cannot be undone."
    >
      <div className="dialog-body field-stack">
        <ReviewFacts
          facts={[
            ['Key', target.name],
            ['Model', <code key="model">{model.name}</code>],
            ['Effect', 'Requests that use this key are refused. Other keys keep working.'],
          ]}
        />
        {error && <RequestError error={error} />}
      </div>
      <div className="dialog-footer">
        <Button disabled={busy} onClick={onClose}>
          Cancel
        </Button>
        <Button
          variant="danger"
          disabled={busy}
          aria-busy={busy || undefined}
          onClick={async () => {
            setBusy(true)
            setError('')
            try {
              await unwrap(
                client.DELETE('/models/{id}/keys/{key_id}', {
                  params: { path: { id: model.id, key_id: target.id } },
                }),
              )
              void cache.invalidateQueries({ queryKey: ['model-keys', model.id] })
              onClose()
            } catch (cause) {
              setError(message(cause))
              setBusy(false)
            }
          }}
        >
          <Icon name="trash" size={14} />
          {busy ? 'Deleting…' : 'Delete key'}
        </Button>
      </div>
    </Dialog>
  )
}
