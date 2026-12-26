import { useRef, useState } from 'react'
import { useNavigate } from '@tanstack/react-router'
import { useQueryClient } from '@tanstack/react-query'
import { message } from '../lib/api'
import { client, unwrap } from '../lib/client'
import { deleteBlocker, type Model, type ModelConnection } from '../lib/models'
import { ChoiceCards } from './create-flow'
import { Icon } from './icons'
import { DisconnectLink } from './model-parts'
import { ReviewFacts, ReviewNotice, reviewDialog } from './operation-review'
import { RequestError } from './shared'
import { Button } from './ui/button'
import { Dialog } from './ui/dialog'
import { Input } from './ui/input'

type Weights = 'keep' | 'delete'

export function DeleteModel({
  model,
  connections,
  onClose,
}: {
  model: Model
  connections: ModelConnection[]
  onClose: () => void
}) {
  const cache = useQueryClient()
  const navigate = useNavigate()
  const [weights, setWeights] = useState<'' | Weights>('')
  const [confirmation, setConfirmation] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const key = useRef('')
  const connected = connections.length > 0
  const blocker = deleteBlocker(model.name, confirmation, weights, connections.length)
  return (
    <Dialog
      open
      className={reviewDialog}
      onOpenChange={(open) => {
        if (!open && !busy) onClose()
      }}
      title={`Delete ${model.name}?`}
      description={
        connected
          ? 'Applications still use this model.'
          : 'Its endpoint stops answering. Choose what happens to the downloaded weights.'
      }
    >
      <form
        onSubmit={async (event) => {
          event.preventDefault()
          if (busy || blocker || !weights) return
          setBusy(true)
          setError('')
          if (!key.current) key.current = crypto.randomUUID()
          try {
            await unwrap(
              client.DELETE('/models/{id}', {
                params: { path: { id: model.id }, header: { 'Idempotency-Key': key.current } },
                body: { confirm_name: confirmation, weights },
              }),
            )
            void cache.invalidateQueries({ queryKey: ['models'] })
            void cache.invalidateQueries({ queryKey: ['model', model.id] })
            onClose()
            if (weights === 'delete')
              void navigate({
                to: '/models',
                search: { project: model.project, environment: model.environment },
              })
          } catch (cause) {
            setError(message(cause))
            setBusy(false)
          }
        }}
      >
        <DeleteModelFields
          model={model}
          connections={connections}
          weights={weights}
          onWeights={(value) => {
            setWeights(value)
            key.current = ''
          }}
          confirmation={confirmation}
          onConfirmation={setConfirmation}
          busy={busy}
          error={error}
        />
        <div className="dialog-footer">
          <Button disabled={busy} onClick={onClose}>
            Cancel
          </Button>
          {!connected && (
            <Button
              type="submit"
              variant="danger"
              disabled={busy || Boolean(blocker)}
              aria-busy={busy || undefined}
            >
              <Icon name="trash" size={14} />
              {busy ? 'Deleting…' : weights === 'keep' ? 'Stop and keep weights' : 'Delete model'}
            </Button>
          )}
        </div>
      </form>
    </Dialog>
  )
}

export function DeleteModelFields({
  model,
  connections,
  weights,
  onWeights,
  confirmation,
  onConfirmation,
  busy,
  error,
}: {
  model: Model
  connections: ModelConnection[]
  weights: '' | Weights
  onWeights: (value: Weights) => void
  confirmation: string
  onConfirmation: (value: string) => void
  busy?: boolean
  error?: string
}) {
  const stopped = model.status === 'stopped'
  if (connections.length > 0)
    return (
      <div className="dialog-body">
        <ReviewNotice tone="warn" title="Disconnect these applications first">
          <ul className="m-0 grid list-none gap-2 p-0">
            {connections.map((item) => (
              <li
                key={`${item.application_id}/${item.service}`}
                className="flex flex-wrap items-center justify-between gap-2"
              >
                <span className="min-w-0">
                  {item.application_name} / {item.service}
                </span>
                <DisconnectLink model={model} connection={item} />
              </li>
            ))}
          </ul>
        </ReviewNotice>
      </div>
    )
  return (
    <div className="dialog-body">
      <ReviewFacts
        facts={[
          ['Scope', `${model.project} / ${model.environment}`],
          ['Server', model.selection.node],
          ['Removed', 'The running engine, the gateway route and the model’s access keys.'],
        ]}
      />
      <div className="grid gap-2">
        <span className="field-label">Downloaded weights</span>
        <ChoiceCards<Weights>
          label="Downloaded weights"
          compact
          value={weights}
          onChange={onWeights}
          disabled={busy}
          choices={[
            {
              value: 'keep',
              title: 'Keep weights',
              description:
                'The model shows as stopped and its disk space stays in use. Start it again without downloading.',
              disabled: stopped,
              unavailable: 'Already stopped with its weights kept.',
            },
            {
              value: 'delete',
              title: 'Delete weights',
              description:
                'Frees the disk space and removes the model’s application. Using it again needs a new download.',
            },
          ]}
        />
      </div>
      <label className="grid gap-1.5">
        <span>
          Type <strong className="break-all">{model.name}</strong> to confirm
        </span>
        <Input
          autoComplete="off"
          spellCheck={false}
          value={confirmation}
          disabled={busy}
          onChange={(event) => onConfirmation(event.target.value)}
        />
      </label>
      {error && <RequestError error={error} />}
    </div>
  )
}
