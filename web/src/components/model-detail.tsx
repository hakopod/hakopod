import { useState } from 'react'
import { Link, useNavigate } from '@tanstack/react-router'
import { useQueryClient } from '@tanstack/react-query'
import { Menu, MenuItem, MenuSeparator } from '@hakopod/hatch-ui/components/dropdown-menu'
import { message, relative, timestamp } from '../lib/api'
import { client, unwrap } from '../lib/client'
import {
  canManageModels,
  curlExample,
  engineService,
  formatBytes,
  formatTokens,
  hubPage,
  keyPlaceholder,
  modelChanging,
  parallelLabel,
  withoutDigests,
  useModel,
  useModelConnections,
  type Model,
} from '../lib/models'
import { useResourceScope, useScope } from '../lib/scope'
import { Icon } from './icons'
import { DeleteModel } from './model-delete'
import { ModelKeys } from './model-keys'
import {
  DisconnectLink,
  HubLink,
  ModelPageState,
  ModelProgress,
  PrivateAddressNote,
} from './model-parts'
import { CopyValue, ReviewNotice } from './operation-review'
import {
  ResourceEmpty,
  ResourceError,
  ResourceRow,
  ResourceRows,
  StaleNotice,
} from './resource-card'
import { HeadingHelp, Loading, RequestError, Status } from './shared'
import { Button } from './ui/button'
import { Input } from './ui/input'

export function ModelDetail({ id }: { id: string }) {
  const query = useModel(id)
  const connections = useModelConnections(id)
  useResourceScope(query.data)
  const { identity } = useScope()
  const navigate = useNavigate()
  const [deleting, setDeleting] = useState(false)
  if (query.isPending)
    return (
      <ModelPageState title="Model">
        <Loading />
      </ModelPageState>
    )
  if (!query.data)
    return (
      <ModelPageState title="Model">
        <ResourceError
          error={query.error}
          retry={() => void query.refetch()}
          subject="this model"
        />
      </ModelPageState>
    )
  const model = query.data
  const canManage = canManageModels(identity, model.project)
  const search = { project: model.project, environment: model.environment }
  const deletable = !['deleting', 'deleted'].includes(model.status)
  const adjustable = ['ready', 'error', 'stopped'].includes(model.status)
  const stopped = model.status === 'stopped'
  const openContext = () =>
    void navigate({ to: '/models/$modelId/context', params: { modelId: id }, search })
  return (
    <div className="ops-page app-workspace model-workspace">
      <header className="app-workspace-head">
        <div className="app-workspace-identity">
          <nav className="app-workspace-scope" aria-label="Model scope">
            <Link to="/projects/$project" params={{ project: model.project }}>
              {model.project}
            </Link>
            <span aria-hidden="true">/</span>
            <span>{model.environment}</span>
            <span aria-hidden="true">/</span>
            <Link to="/models" search={search}>
              Models
            </Link>
          </nav>
          <div className="app-workspace-title">
            <h1>{model.name}</h1>
          </div>
          <div className="app-workspace-meta">
            <span className="inline-flex" role="status" aria-label="Model status">
              <Status value={model.status} small />
            </span>
            <span>
              {model.selection.catalog_id} · {model.selection.quant}
            </span>
            {model.observed_at && (
              <time dateTime={model.observed_at} title={timestamp(model.observed_at)}>
                Observed {relative(model.observed_at).toLowerCase()}
              </time>
            )}
          </div>
        </div>
        <div className="app-workspace-actions">
          {canManage && model.status === 'ready' && (
            <Button asChild variant="primary">
              <Link to="/models/$modelId/connect" params={{ modelId: id }} search={search}>
                Connect application
              </Link>
            </Button>
          )}
          {canManage && stopped && (
            <Button asChild variant="primary">
              <Link to="/models/$modelId/context" params={{ modelId: id }} search={search}>
                Start again
              </Link>
            </Button>
          )}
          <Menu
            trigger={
              <Button variant="ghost" size="icon" aria-label="More model actions">
                <span aria-hidden="true">···</span>
              </Button>
            }
          >
            <MenuItem
              onSelect={() =>
                void navigate({
                  to: '/applications/$applicationId',
                  params: { applicationId: model.application_id },
                  search: stopped ? {} : { inspect: engineService, itab: 'logs' },
                })
              }
            >
              <Icon name="terminal" size={14} />
              {stopped ? 'Model application' : 'Application logs'}
            </MenuItem>
            {canManage && adjustable && !stopped && model.selection.kind === 'chat' && (
              <MenuItem onSelect={openContext}>
                <Icon name="settings" size={14} />
                Change settings
              </MenuItem>
            )}
            {canManage && deletable && (
              <>
                <MenuSeparator />
                <MenuItem destructive onSelect={() => setDeleting(true)}>
                  <Icon name="trash" size={14} />
                  {stopped ? 'Delete model' : 'Stop or delete model'}
                </MenuItem>
              </>
            )}
          </Menu>
        </div>
      </header>
      <div className="app-workspace-overview pt-4">
        {query.error && (
          <StaleNotice updatedAt={query.dataUpdatedAt} retry={() => void query.refetch()} />
        )}
        <ModelAttention model={model} canManage={canManage} />
        <div className="app-workspace-columns">
          <div className="app-workspace-overview">
            <ModelEndpoint model={model} admin={identity.admin} />
            <section className="app-workspace-section" aria-labelledby="model-apps-heading">
              <div className="app-workspace-section-head">
                <h2 id="model-apps-heading">Connected applications</h2>
              </div>
              {connections.isPending ? (
                <Loading rows={2} />
              ) : !connections.data ? (
                <ResourceError
                  error={connections.error}
                  retry={() => void connections.refetch()}
                  subject="connected applications"
                />
              ) : !connections.data.items.length ? (
                <ResourceEmpty icon="box" title="No connected applications" />
              ) : (
                <ResourceRows label="Connected applications" className="model-connection-rows">
                  {connections.data.items.map((item) => (
                    <ResourceRow
                      key={`${item.application_id}/${item.service}`}
                      identity={
                        <Link
                          className="resource-row-link"
                          to="/applications/$applicationId"
                          params={{ applicationId: item.application_id }}
                        >
                          {item.application_name} / {item.service}
                        </Link>
                      }
                      detail={
                        <>
                          <span>{item.environment}</span>
                          {item.variables.map((variable) => (
                            <code key={variable}>{variable}</code>
                          ))}
                        </>
                      }
                      actions={canManage && <DisconnectLink model={model} connection={item} />}
                    />
                  ))}
                </ResourceRows>
              )}
            </section>
            <ModelKeys key={model.id} model={model} canManage={canManage} />
          </div>
          <div className="app-workspace-overview">
            <ModelFacts model={model} />
          </div>
        </div>
      </div>
      {deleting && (
        <DeleteModel
          model={model}
          connections={connections.data?.items || []}
          onClose={() => setDeleting(false)}
        />
      )}
    </div>
  )
}

const progressTitles: Partial<Record<Model['status'], string>> = {
  deploying: 'Starting the model engine',
  downloading: 'Downloading the weights',
  loading: 'Loading the model into memory',
  publishing: 'Publishing the model on the gateway',
  stopping: 'Stopping the model',
  deleting: 'Deleting the model',
}

export function ModelAttention({ model, canManage }: { model: Model; canManage: boolean }) {
  const waiting = model.next_attempt_at && Date.parse(model.next_attempt_at) > Date.now()
  if (model.status === 'error')
    return (
      <div role="status">
        <ReviewNotice
          tone="danger"
          title={withoutDigests(model.message || 'The model stopped with a problem.')}
        >
          {model.next_step && <p>{model.next_step}</p>}
          {model.progress.total_bytes > 0 && !model.weights_cached && (
            <p className="mt-1">
              {formatBytes(model.progress.completed_bytes)} of{' '}
              {formatBytes(model.progress.total_bytes)} is downloaded and kept.
            </p>
          )}
          <ModelRecovery
            key={`${model.error_code}/${model.message}`}
            model={model}
            canManage={canManage}
          />
        </ReviewNotice>
      </div>
    )
  if (model.status === 'stopped')
    return (
      <ReviewNotice title="This model is stopped">
        {model.weights_cached
          ? `Its weights are still on ${model.selection.node}. Starting it again does not download them.`
          : 'Starting it again downloads the weights.'}
      </ReviewNotice>
    )
  if (!modelChanging(model)) return null
  return (
    <section className="grid max-w-3xl gap-2" aria-label="Progress">
      <p role="status">
        {progressTitles[model.status]}
        {model.message && (
          <span className="text-muted-foreground"> · {withoutDigests(model.message)}</span>
        )}
      </p>
      {model.status === 'downloading' && <ModelProgress model={model} />}
      {model.attempts > 1 && (
        <p className="text-xs text-muted-foreground">
          Attempt {model.attempts}
          {waiting && ` · next try ${timestamp(model.next_attempt_at)}`}
        </p>
      )}
    </section>
  )
}

function ModelRecovery({ model, canManage }: { model: Model; canManage: boolean }) {
  const cache = useQueryClient()
  const moved = model.error_code === 'upstream_changed'
  const found = model.upstream_digest || ''
  const [typed, setTyped] = useState('')
  const [approved, setApproved] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const hub = Boolean(model.selection.hugging_face)
  const foundLabel = hub ? 'SHA-256 on Hugging Face now' : 'Digest in the registry now'
  const digest = found || typed.trim().replace(/^sha256:/, '')
  if (!canManage) return null
  return (
    <form
      className="mt-3 grid gap-3"
      onSubmit={async (event) => {
        event.preventDefault()
        if (busy || (moved && !approved)) return
        setBusy(true)
        setError('')
        try {
          await unwrap(
            client.POST('/models/{id}/retry', {
              params: { path: { id: model.id } },
              body: moved ? { accept_digest: digest } : {},
            }),
          )
          await cache.invalidateQueries({ queryKey: ['model', model.id] })
        } catch (cause) {
          setError(message(cause))
        } finally {
          setBusy(false)
        }
      }}
    >
      {moved && (
        <>
          <dl className="grid gap-1">
            <div>
              <dt className="text-xs">{hub ? 'Approved SHA-256' : 'Approved digest'}</dt>
              <dd className="m-0 break-all font-mono text-xs">{model.selection.digest}</dd>
            </div>
            {found && (
              <div>
                <dt className="text-xs">{foundLabel}</dt>
                <dd className="m-0 break-all font-mono text-xs">{found}</dd>
              </div>
            )}
          </dl>
          {!found && (
            <label>
              {foundLabel}
              <Input
                required
                value={typed}
                disabled={busy}
                pattern="(sha256:)?[a-f0-9]{64}"
                autoComplete="off"
                spellCheck={false}
                onChange={(event) => {
                  setTyped(event.target.value)
                  setApproved(false)
                }}
              />
            </label>
          )}
          <label className="review-option">
            <input
              type="checkbox"
              checked={approved}
              disabled={busy || !digest}
              onChange={(event) => setApproved(event.target.checked)}
            />
            <span>
              Approve the changed version
              <small>
                The publisher replaced the files behind this name. Hakopod has not checked the new
                ones. If you did not expect this change, do not approve it
                {hub ? '.' : '; update Hakopod instead.'}
              </small>
            </span>
          </label>
        </>
      )}
      {error && <RequestError error={error} />}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" size="sm" disabled={busy || (moved && !approved)}>
          {busy ? 'Retrying…' : moved ? 'Approve and retry' : 'Retry'}
        </Button>
        {model.error_code === 'access_denied' && (
          <Button asChild size="sm">
            <Link
              to="/models/hugging-face"
              search={{ project: model.project, environment: model.environment, token: true }}
            >
              Hugging Face token
            </Link>
          </Button>
        )}
        {model.error_code === 'out_of_memory' && model.selection.kind === 'chat' && (
          <Button asChild size="sm">
            <Link
              to="/models/$modelId/context"
              params={{ modelId: model.id }}
              search={{ project: model.project, environment: model.environment }}
            >
              Change settings
            </Link>
          </Button>
        )}
        <Button asChild size="sm" variant="ghost">
          <Link
            to="/applications/$applicationId"
            params={{ applicationId: model.application_id }}
            search={{ inspect: engineService, itab: 'logs' }}
          >
            Application logs
          </Link>
        </Button>
      </div>
    </form>
  )
}

export function ModelEndpoint({ model, admin }: { model: Model; admin: boolean }) {
  const base = model.public_url || model.internal_url
  const example = base && curlExample(model, base)
  const rows = [
    ['Address for applications', model.internal_url || '', 'private address'],
    ['Public address', model.public_url || '', 'public address'],
    ['Model name', model.name, 'model name'],
  ] as const
  return (
    <section className="app-workspace-section" aria-labelledby="model-endpoint-heading">
      <div className="app-workspace-section-head">
        <div className="flex items-center gap-1">
          <h2 id="model-endpoint-heading">Endpoint</h2>
          <HeadingHelp title="the endpoint">
            An OpenAI-compatible API. Every request needs a key and the model name. The private
            address answers only for connected applications.
          </HeadingHelp>
        </div>
      </div>
      <ResourceRows label="Endpoint" className="model-endpoint-rows">
        {rows.map(([label, value, what]) => (
          <ResourceRow
            key={label}
            identity={<span className="text-xs text-muted-foreground">{label}</span>}
            detail={
              value ? (
                <>
                  <code className="select-all text-foreground">{value}</code>
                  {what === 'private address' && <PrivateAddressNote model={model} admin={admin} />}
                </>
              ) : (
                <span>{label === 'Public address' ? 'Off' : 'Not available yet'}</span>
              )
            }
            actions={value && <CopyValue value={value} what={what} />}
          />
        ))}
      </ResourceRows>
      {example && (
        <div className="model-example">
          <div>
            <span>
              Example request · replace <code>{keyPlaceholder}</code>
            </span>
            <CopyValue value={example} what="example request" />
          </div>
          <pre tabIndex={0} role="region" aria-label="Example request">
            <code>{example}</code>
          </pre>
        </div>
      )}
      {model.status !== 'ready' && (
        <p className="text-xs text-muted-foreground">
          The endpoint answers for this model once its status is Ready.
        </p>
      )}
    </section>
  )
}

function ModelFacts({ model }: { model: Model }) {
  const { selection } = model
  const source = selection.hugging_face
  const facts = [
    ['Model', selection.catalog_id],
    ['Quantization', selection.quant],
    ...(selection.kind === 'chat'
      ? [
          ['Context length', formatTokens(selection.context)] as const,
          ['Requests', parallelLabel(selection.parallel_requests)] as const,
        ]
      : []),
    ['Type', selection.kind === 'chat' ? 'Chat' : 'Embedding'],
    ['Runs on', selection.accelerator === 'gpu' ? 'GPU' : 'CPU'],
    ['Server', selection.node],
    ['Reserved memory', formatBytes(selection.memory_mib * 1024 ** 2)],
    ['CPU', `${selection.cpu_request} to ${selection.cpu_limit} cores`],
    ['Volume', `${selection.volume_gib} GiB`],
    ['Weights', model.weights_cached ? 'On the server' : 'Not downloaded yet'],
    ['Created', timestamp(model.created_at)],
  ] as const
  return (
    <section className="app-workspace-section" aria-labelledby="model-details-heading">
      <div className="app-workspace-section-head">
        <h2 id="model-details-heading">Details</h2>
      </div>
      <dl className="app-workspace-details">
        {facts.map(([label, value]) => (
          <div key={label}>
            <dt>{label}</dt>
            <dd>{value}</dd>
          </div>
        ))}
        {source && (
          <>
            <div>
              <dt>Publisher</dt>
              <dd>
                <HubLink href={hubPage(source.repository)}>
                  {source.repository.split('/')[0]}
                </HubLink>
              </dd>
            </div>
            <div>
              <dt>License</dt>
              <dd>{source.license || 'Not stated'}</dd>
            </div>
            <div>
              <dt>Commit</dt>
              <dd className="flex items-center gap-1">
                <code title={source.commit}>{source.commit.slice(0, 12)}</code>
                <CopyValue value={source.commit} what="commit" />
              </dd>
            </div>
          </>
        )}
        <div>
          <dt>Digest</dt>
          <dd className="flex items-center gap-1">
            {/* Clipped, not cut, so selecting it still gives the whole digest. */}
            <code
              className="max-w-[13ch] overflow-hidden text-ellipsis whitespace-nowrap select-all"
              title={selection.digest}
            >
              {selection.digest}
            </code>
            <CopyValue value={selection.digest} what="model digest" />
          </dd>
        </div>
      </dl>
    </section>
  )
}
