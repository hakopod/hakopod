import { useId, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { APIError, message, timestamp } from '../lib/api'
import { client, unwrap } from '../lib/client'
import {
  canManageModels,
  formatTokens,
  gatewayProject,
  hubAccess,
  hubPage,
  hubTokenHelps,
  useHuggingFaceModel,
  useHuggingFaceToken,
  type HuggingFaceModel,
} from '../lib/models'
import { useProjects } from '../lib/projects'
import { useScope } from '../lib/scope'
import { FormError, FormPage, FormSection } from './form-page'
import { HubLink, ModelPageState, ModelQuants, ModelScopeFields } from './model-parts'
import { CopyValue, ReviewFacts, ReviewNotice } from './operation-review'
import { ResourceEmpty, ResourceError, ResourceRow, ResourceRows } from './resource-card'
import { Loading } from './shared'
import { Button } from './ui/button'
import { Input } from './ui/input'

export type HuggingFaceSearch = {
  project: string
  environment: string
  model?: string
  revision?: string
  token?: boolean
}

export function HuggingFacePage({
  search,
  onSearch,
}: {
  search: HuggingFaceSearch
  onSearch: (next: HuggingFaceSearch) => void
}) {
  const { identity } = useScope()
  const projects = useProjects()
  const [draft, setDraft] = useState({
    project: search.project,
    environment: search.environment,
    model: search.model || '',
    revision: search.revision || '',
  })
  const field = useRef<HTMLInputElement>(null)
  const allowed = (projects.data?.items || []).filter(
    (item) => item.name !== gatewayProject && canManageModels(identity, item.name),
  )
  const scoped = (value: { project: string; environment: string }) =>
    allowed
      .find((item) => item.name === value.project)
      ?.environments.some((item) => item.name === value.environment) || false
  const lookup = useHuggingFaceModel(search, Boolean(search.model && scoped(search)))
  const title = 'Deploy from Hugging Face'
  if (projects.isPending)
    return (
      <ModelPageState title={title}>
        <Loading />
      </ModelPageState>
    )
  if (!projects.data)
    return (
      <ModelPageState title={title}>
        <ResourceError
          error={projects.error}
          retry={() => void projects.refetch()}
          subject="projects"
        />
      </ModelPageState>
    )
  if (!allowed.length)
    return (
      <ModelPageState title={title}>
        <ResourceEmpty
          icon="lock"
          title="Deploying a model requires deployment access"
          description="Ask a project administrator for access, or create a project first."
        />
      </ModelPageState>
    )
  const find = (next: typeof draft) => {
    const model = next.model.trim()
    const revision = next.revision.trim() || undefined
    if (
      model === search.model &&
      revision === search.revision &&
      next.project === search.project &&
      next.environment === search.environment
    )
      void lookup.refetch()
    else onSearch({ project: next.project, environment: next.environment, model, revision })
  }
  const code = lookup.error instanceof APIError ? lookup.error.code : ''
  // The answer below belongs to the last lookup, not to what is typed now.
  const current = search.model && scoped(search)
  return (
    <FormPage
      title={title}
      description="Run a GGUF model from huggingface.co on your own servers. Nothing is downloaded until you review and deploy it."
      breadcrumbs={[]}
    >
      <div className="settings-task-form min-w-0">
        <form
          className="contents"
          onSubmit={(event) => {
            event.preventDefault()
            if (!lookup.isFetching) find(draft)
          }}
        >
          <FormSection title="Find a model">
            <ModelScopeFields
              projects={allowed}
              project={draft.project}
              environment={draft.environment}
              onChange={(next) => setDraft((value) => ({ ...value, ...next }))}
            />
            <label>
              Hugging Face model
              <Input
                ref={field}
                required
                value={draft.model}
                maxLength={600}
                placeholder="owner/name"
                autoComplete="off"
                autoCapitalize="none"
                spellCheck={false}
                aria-describedby="hub-model-help"
                onChange={(event) => setDraft((value) => ({ ...value, model: event.target.value }))}
              />
              <span className="field-help" id="hub-model-help">
                Enter the owner and name, or paste the model's huggingface.co address. Models with
                GGUF files can run here.
              </span>
            </label>
            <details className="config-details" open={draft.revision ? true : undefined}>
              <summary>Advanced</summary>
              <label className="pt-3">
                Branch or tag
                <Input
                  value={draft.revision}
                  maxLength={128}
                  placeholder="main"
                  autoComplete="off"
                  autoCapitalize="none"
                  spellCheck={false}
                  onChange={(event) =>
                    setDraft((value) => ({ ...value, revision: event.target.value }))
                  }
                />
                <span className="field-help">
                  The deployment always uses the exact commit that you review.
                </span>
              </label>
            </details>
            <div className="flex justify-end">
              <Button
                type="submit"
                variant="primary"
                aria-busy={lookup.isFetching || undefined}
                disabled={lookup.isFetching || !draft.model.trim() || !scoped(draft)}
              >
                {lookup.isFetching ? 'Looking…' : 'Look up model'}
              </Button>
            </div>
          </FormSection>
        </form>
        {current && lookup.error && !lookup.isFetching && (
          <FormError key={lookup.errorUpdatedAt} className="text-destructive">
            {message(lookup.error)}
            {code === 'hugging_face_terms_required' || code === 'hugging_face_token_required' ? (
              <>
                {' '}
                <HubLink href={hubPage(search.model || '')}>Open the model page</HubLink>
              </>
            ) : null}
          </FormError>
        )}
        {scoped(draft) && (
          <HuggingFaceToken
            key={`${draft.project}/${draft.environment}`}
            project={draft.project}
            environment={draft.environment}
            needed={
              Boolean(current && lookup.error && hubTokenHelps(code || '')) || search.token === true
            }
            onSaved={() => {
              if (current && draft.project === search.project) void lookup.refetch()
            }}
          />
        )}
        <div role="status" className="contents">
          {current && lookup.isFetching && !lookup.data && (
            <>
              <span className="sr-only">Reading the model from Hugging Face</span>
              <Loading rows={3} />
            </>
          )}
          {current && lookup.data && (
            <span className="sr-only">
              {lookup.data.entry
                ? `${lookup.data.entry.quants.length} versions of ${lookup.data.repository} found`
                : `${lookup.data.repository} cannot run here`}
            </span>
          )}
        </div>
        {current && lookup.data && !lookup.error && (
          <HubResult
            model={lookup.data}
            scope={{ project: search.project, environment: search.environment }}
            onLookup={(repository) => {
              const next = { ...draft, ...search, model: repository, revision: '' }
              setDraft({
                project: next.project,
                environment: next.environment,
                model: next.model,
                revision: '',
              })
              find(next)
              // The pressed button is about to disappear.
              field.current?.focus()
            }}
          />
        )}
      </div>
    </FormPage>
  )
}

export function HubResult({
  model,
  scope,
  onLookup,
}: {
  model: HuggingFaceModel
  scope: { project: string; environment: string }
  onLookup: (repository: string) => void
}) {
  const { entry, problem } = model
  return (
    <>
      <FormSection title={model.repository}>
        <ReviewFacts
          label="About this model"
          facts={[
            ['Publisher', model.publisher],
            ['License', model.license || 'Not stated'],
            ['Access', hubAccess(model)],
            entry && [
              'Type',
              `${entry.kind === 'chat' ? 'Chat' : 'Embedding'} · ${entry.parameters} parameters · ${formatTokens(entry.context_length)} at most`,
            ],
            [
              'Commit',
              <span key="commit" className="inline-flex items-center gap-1">
                <code title={model.commit}>{model.commit.slice(0, 12)}</code>
                <CopyValue value={model.commit} what="commit" />
              </span>,
            ],
            [
              'Page',
              <HubLink key="page" href={hubPage(model.repository)}>
                huggingface.co
              </HubLink>,
            ],
          ]}
        />
        {problem && <ReviewNotice tone="warn" title={problem.message} />}
        {entry && !model.chat_template && entry.kind === 'chat' && (
          <ReviewNotice tone="warn" title="This may be a base model">
            It has no chat template, so its answers to chat messages may not make sense.
          </ReviewNotice>
        )}
        {entry && !model.inventory_available && (
          <ReviewNotice tone="warn" title="Fit is unknown right now">
            Hakopod could not read the servers in this installation. The review checks again.
          </ReviewNotice>
        )}
      </FormSection>
      {entry && (
        <FormSection title="Versions">
          <p className="field-help m-0">
            Smaller versions need less memory and lose some answer quality.
          </p>
          <ModelQuants
            entry={entry}
            suggested={model.selected_quant}
            search={{ ...scope, revision: model.revision, commit: model.commit }}
            canDeploy
          />
          {model.unlisted_files > 0 && (
            <p className="field-help m-0">
              {model.unlisted_files === 1
                ? '1 other GGUF file is not listed, because it is not a complete model that can run here.'
                : `${model.unlisted_files} other GGUF files are not listed, because they are not complete models that can run here.`}
            </p>
          )}
        </FormSection>
      )}
      {!entry && model.conversions.length > 0 && (
        <FormSection title="GGUF conversions">
          <p className="field-help m-0">
            Hugging Face lists these conversions of the model. Check who published one before you
            choose it; Hakopod does not check them.
          </p>
          <ResourceRows label="Conversions" className="model-conversion-rows">
            {model.conversions.map((item) => (
              <ResourceRow
                key={item.repository}
                identity={<span className="[overflow-wrap:anywhere]">{item.repository}</span>}
                detail={
                  <>
                    <span>Published by {item.publisher}</span>
                    <span>{item.downloads.toLocaleString('en-US')} downloads</span>
                    {item.gated && <span>Gated</span>}
                  </>
                }
                actions={
                  <Button
                    size="sm"
                    aria-label={`Look up ${item.repository}`}
                    onClick={() => onLookup(item.repository)}
                  >
                    Look up
                  </Button>
                }
              />
            ))}
          </ResourceRows>
        </FormSection>
      )}
      {!entry && problem?.code === 'hugging_face_no_gguf' && !model.conversions.length && (
        <p className="field-help">Hugging Face lists no GGUF conversion of this model.</p>
      )}
    </>
  )
}

/** The value leaves this form only to be saved. Nothing can read it back. */
export function HuggingFaceToken({
  project,
  environment,
  needed,
  onSaved,
}: {
  project: string
  environment: string
  needed: boolean
  onSaved: () => void
}) {
  const state = useHuggingFaceToken(project, environment)
  const cache = useQueryClient()
  const help = useId()
  const [opened, setOpened] = useState<boolean>()
  const [value, setValue] = useState('')
  const [removing, setRemoving] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [done, setDone] = useState('')
  const saved = state.data?.saved === true
  const query = { project, environment }
  async function run(work: () => Promise<unknown>, result: string) {
    if (busy) return
    setBusy(true)
    setError('')
    setDone('')
    try {
      await work()
      setValue('')
      setRemoving(false)
      setDone(result)
      await cache.invalidateQueries({ queryKey: ['hugging-face-token', project, environment] })
      onSaved()
    } catch (cause) {
      setError(message(cause))
    } finally {
      setBusy(false)
    }
  }
  return (
    <details
      className="config-details bg-card"
      open={opened ?? needed}
      onToggle={(event) => {
        const next = event.currentTarget.open
        if (next !== (opened ?? needed)) setOpened(next)
      }}
    >
      <summary>
        Access token for private or gated models
        {(saved || !needed) && (
          <span className="text-muted-foreground"> · {saved ? 'saved' : 'optional'}</span>
        )}
      </summary>
      <form
        className="grid min-w-0 gap-3 pt-3"
        onSubmit={(event) => {
          event.preventDefault()
          void run(
            () =>
              unwrap(
                client.PUT('/models/hugging-face/token', {
                  params: { query },
                  body: { token: value.trim() },
                }),
              ),
            'Hugging Face accepted the token. It is saved.',
          )
        }}
      >
        {state.error && !state.data ? (
          <ResourceError
            error={state.error}
            retry={() => void state.refetch()}
            subject="the saved token"
          />
        ) : (
          <p className="m-0">
            {state.isPending
              ? 'Checking for a saved token…'
              : saved
                ? `A token is saved for ${project} / ${environment}${state.data?.updated_at ? ` since ${timestamp(state.data.updated_at)}` : ''}. Hakopod uses it only when a model is not public.`
                : `No token is saved for ${project} / ${environment}. Public models do not need one.`}
          </p>
        )}
        <label>
          {saved ? 'New token' : 'Hugging Face token'}
          <Input
            type="password"
            required
            value={value}
            maxLength={512}
            disabled={busy}
            autoComplete="off"
            spellCheck={false}
            aria-describedby={help}
            onChange={(event) => setValue(event.target.value)}
          />
          <span className="field-help" id={help}>
            Create one with read access in your{' '}
            <HubLink href="https://huggingface.co/settings/tokens">Hugging Face settings</HubLink>.
            It is stored encrypted, cannot be shown again and is sent only to huggingface.co.
            Everyone who can deploy to this environment can use it.
          </span>
        </label>
        {error && <FormError className="text-destructive">{error}</FormError>}
        <span role="status" className="empty:hidden">
          {done}
        </span>
        {removing ? (
          <ReviewNotice tone="warn" title="Remove the saved token?">
            <p>
              Models that are already downloaded keep running. A private or gated model that is not
              downloaded yet needs a token again.
            </p>
            <div className="mt-3 flex flex-wrap gap-2">
              <Button size="sm" disabled={busy} onClick={() => setRemoving(false)}>
                Keep token
              </Button>
              <Button
                size="sm"
                variant="danger"
                disabled={busy}
                onClick={() =>
                  void run(
                    () =>
                      unwrap(client.DELETE('/models/hugging-face/token', { params: { query } })),
                    'The token is removed.',
                  )
                }
              >
                Remove token
              </Button>
            </div>
          </ReviewNotice>
        ) : (
          <div className="flex flex-wrap justify-end gap-2">
            {saved && (
              <Button disabled={busy} onClick={() => setRemoving(true)}>
                Remove
              </Button>
            )}
            <Button type="submit" aria-busy={busy || undefined} disabled={busy || !value.trim()}>
              {busy ? 'Checking…' : saved ? 'Replace token' : 'Save token'}
            </Button>
          </div>
        )}
      </form>
    </details>
  )
}
