import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Link, useNavigate } from '@tanstack/react-router'
import { useQueryClient } from '@tanstack/react-query'
import { message } from '../lib/api'
import { client, unwrap } from '../lib/client'
import { projectRouteScopeMatches } from '../lib/projects'
import { useResourceScope, useScope } from '../lib/scope'
import {
  canManageChecks,
  cut,
  moved,
  saveProblem,
  slugProblem,
  suggestSlug,
  useSiteChecks,
  useStatusPage,
  type CheckScope,
  type SiteCheck,
  type StatusPage,
} from '../lib/site-checks'
import { PendingButton } from './create-flow'
import { FormPage, FormSection } from './form-page'
import { Icon } from './icons'
import { focusedDialog, ReviewNotice } from './operation-review'
import { ResourceEmpty, ResourceError } from './resource-card'
import { Loading, RequestError } from './shared'
import { CheckPage, useKeptFocus } from './site-check-parts'
import { Button } from './ui/button'
import { Dialog } from './ui/dialog'
import { Input } from './ui/input'
import { SelectField } from './ui/select'
import { Textarea } from './ui/textarea'

export function NewStatusPage({ scope }: { scope: CheckScope }) {
  const workspace = useScope()
  const matches =
    Boolean(scope.project && scope.environment) && projectRouteScopeMatches(workspace, scope)
  if (!matches || !canManageChecks(workspace.identity, scope.project))
    return (
      <CheckPage title="Add a status page">
        <ResourceEmpty
          icon="lock"
          title={
            matches
              ? 'Adding a status page requires deployment access'
              : 'Choose a project and environment'
          }
          description={
            matches
              ? 'Ask a project administrator for access.'
              : 'Each status page belongs to one project environment. Pick one you can open above.'
          }
        />
      </CheckPage>
    )
  return <StatusPageEditor scope={scope} />
}

export function EditStatusPage({ id }: { id: string }) {
  const query = useStatusPage(id)
  useResourceScope(query.data)
  if (query.isPending)
    return (
      <CheckPage title="Status page">
        <Loading />
      </CheckPage>
    )
  if (!query.data)
    return (
      <CheckPage title="Status page">
        <ResourceError
          error={query.error}
          retry={() => void query.refetch()}
          subject="this status page"
        />
      </CheckPage>
    )
  return <StatusPageEditor key={id} scope={query.data} page={query.data} />
}

export type StatusPageDraft = Pick<
  StatusPage,
  'title' | 'slug' | 'message' | 'published' | 'checks'
>
const empty: StatusPageDraft = { title: '', slug: '', message: '', published: false, checks: [] }

function StatusPageEditor({ scope, page }: { scope: CheckScope; page?: StatusPage }) {
  const { project, environment } = scope
  const search = { project, environment }
  const navigate = useNavigate()
  const cache = useQueryClient()
  const checks = useSiteChecks(search)
  const [draft, setDraft] = useState<StatusPageDraft>(() =>
    page
      ? {
          title: page.title,
          slug: page.slug,
          message: page.message,
          published: page.published,
          checks: page.checks,
        }
      : empty,
  )
  const [slugTyped, setSlugTyped] = useState(Boolean(page))
  const [revision, setRevision] = useState(page?.revision || 0)
  const [submitted, setSubmitted] = useState(false)
  const [state, setState] = useState<'' | 'saving' | 'saved'>('')
  const [error, setError] = useState('')
  const [deleting, setDeleting] = useState(false)
  const keepFocus = useKeptFocus(state === 'saving')
  const slug = slugTyped ? draft.slug : suggestSlug(draft.title)
  const problems = statusPageProblems({ ...draft, slug })
  const base = page?.url ? page.url.replace(/[^/]*$/, '') : `${window.location.origin}/status/`

  async function save(event: FormEvent) {
    event.preventDefault()
    if (state === 'saving') return
    setSubmitted(true)
    if (Object.values(problems).some(Boolean)) return
    keepFocus()
    setState('saving')
    setError('')
    const body = {
      ...draft,
      slug,
      title: draft.title.trim(),
      message: draft.message.trim(),
      checks: draft.checks.map((item) => ({ ...item, label: item.label.trim() })),
    }
    try {
      if (page) {
        const saved = await unwrap(
          client.PUT('/status-pages/{id}', {
            params: { path: { id: page.id } },
            body: { ...body, expected_revision: revision },
          }),
        )
        setRevision(saved.revision)
        cache.setQueryData(['status-page', page.id], saved)
        setState('saved')
      } else {
        const saved = await unwrap(client.POST('/status-pages', { body: { ...search, ...body } }))
        void navigate({ to: '/checks/status-pages/$pageId', params: { pageId: saved.id }, search })
      }
      void cache.invalidateQueries({ queryKey: ['status-pages'] })
    } catch (cause) {
      let visibility = ''
      const problem = await saveProblem(cause, revision, async () => {
        if (!page) return revision
        const latest = await unwrap(
          client.GET('/status-pages/{id}', { params: { path: { id: page.id } } }),
        )
        if (latest.revision !== revision && latest.published !== draft.published)
          visibility = latest.published
            ? ' The page is published now, and saving takes it offline.'
            : ' The page is offline now, and saving publishes it.'
        return latest.revision
      })
      setRevision(problem.revision)
      setError(problem.error + visibility)
      setState('')
    }
  }

  return (
    <FormPage title={page ? page.title : 'Add a status page'} breadcrumbs={[]}>
      <form
        className="check-flow settings-task-form min-w-0"
        noValidate
        onSubmit={(event) => void save(event)}
      >
        <StatusPageFields
          draft={{ ...draft, slug }}
          base={base}
          available={checks.data?.items}
          loadError={checks.data ? '' : checks.error ? message(checks.error) : ''}
          problems={submitted ? problems : {}}
          disabled={state === 'saving' || page?.can_manage === false}
          restricted={page?.network_restricted}
          wasPublished={page?.published}
          onChange={(fields) => {
            if (fields.slug !== undefined) setSlugTyped(true)
            setState('')
            setDraft((current) => ({ ...current, ...fields }))
          }}
        />
        {error && <RequestError error={error} />}
        <div className="form-footer deploy-footer">
          <span className="dialog-footer-note" role="status">
            {state === 'saved' ? 'Saved.' : `${project} / ${environment}`}
          </span>
          <div className="deploy-footer-actions">
            {page?.published && (
              <Button asChild>
                <a href={page.url} target="_blank" rel="noreferrer">
                  Open page
                  <Icon name="external" size={14} />
                  <span className="sr-only">(opens in a new tab)</span>
                </a>
              </Button>
            )}
            {page?.can_manage && (
              <Button
                type="button"
                variant="danger"
                disabled={state === 'saving'}
                onClick={() => setDeleting(true)}
              >
                <Icon name="trash" size={14} />
                Delete
              </Button>
            )}
            {!page && (
              <Button asChild>
                <Link to="/checks" search={{ ...search, tab: 'status-pages' }}>
                  Cancel
                </Link>
              </Button>
            )}
            {page?.can_manage !== false && (
              <PendingButton
                type="submit"
                variant="primary"
                pending={state === 'saving'}
                pendingLabel="Saving…"
              >
                {page ? 'Save changes' : 'Add status page'}
              </PendingButton>
            )}
          </div>
        </div>
      </form>
      {page && deleting && <DeleteStatusPage page={page} onClose={() => setDeleting(false)} />}
    </FormPage>
  )
}

export function statusPageProblems(draft: StatusPageDraft) {
  return {
    title: draft.title.trim() ? '' : 'Enter a title.',
    slug: slugProblem(draft.slug),
    labels: draft.checks.some((item) => !item.label.trim()) ? 'Enter a public label.' : '',
  }
}

export function StatusPageFields({
  draft,
  base,
  available,
  loadError,
  problems,
  disabled,
  restricted,
  wasPublished = false,
  onChange,
}: {
  draft: StatusPageDraft
  base: string
  available?: Pick<SiteCheck, 'id' | 'name'>[]
  loadError?: string
  problems: Partial<ReturnType<typeof statusPageProblems>>
  disabled?: boolean
  /** Unknown until a page is saved. */
  restricted?: boolean
  wasPublished?: boolean
  onChange: (fields: Partial<StatusPageDraft>) => void
}) {
  const [announcement, setAnnouncement] = useState('')
  const rest = (available || []).filter(
    (check) => !draft.checks.some((item) => item.check_id === check.id),
  )
  const status = useRef<HTMLSpanElement>(null)
  // Moving or removing a row drops focus, so it is placed again once the new order is rendered.
  const focusNext = useRef<{ id?: string; action: string } | null>(null)
  useEffect(() => {
    const next = focusNext.current
    if (!next) return
    focusNext.current = null
    const section = status.current?.parentElement
    const row = [...(section?.querySelectorAll('li') || [])].find(
      (item) => item.dataset.check === next.id,
    )
    const controls = [
      row?.querySelector<HTMLElement>(`[data-action="${next.action}"]:not(:disabled)`),
      row?.querySelector<HTMLElement>('[data-action]:not(:disabled)'),
      section?.querySelector<HTMLElement>('[role="combobox"]:not(:disabled)'),
    ]
    controls.find(Boolean)?.focus()
  }, [draft.checks])
  const move = (from: number, to: number) => {
    const { check_id: id, label } = draft.checks[from]
    focusNext.current = { id, action: to < from ? 'up' : 'down' }
    onChange({ checks: moved(draft.checks, from, to) })
    setAnnouncement(`${label} is now number ${to + 1} of ${draft.checks.length}.`)
  }
  const remove = (index: number) => {
    const next = draft.checks[index + 1] || draft.checks[index - 1]
    focusNext.current = { id: next?.check_id, action: 'remove' }
    onChange({ checks: draft.checks.filter((_, position) => position !== index) })
    setAnnouncement(`${draft.checks[index].label} is no longer on this page.`)
  }
  const visibility = !draft.published
    ? 'The address answers "This page does not exist."'
    : restricted
      ? 'Only visitors from the listed networks can open the page. They do not sign in.'
      : `Anyone ${restricted === undefined ? 'who can reach this installation' : 'with the address'} can open the page without signing in.`
  return (
    <>
      {restricted && (
        <ReviewNotice tone="warn" title="Only listed networks can open this page">
          This installation admits only the networks an administrator listed. Other visitors cannot
          open the page, even when it is published.
        </ReviewNotice>
      )}
      <FormSection title="Page">
        <label>
          Title
          <Input
            value={draft.title}
            autoComplete="off"
            disabled={disabled}
            error={problems.title}
            onChange={(event) => onChange({ title: cut(event.target.value, 80) })}
          />
        </label>
        <label>
          Last part of the address
          <Input
            value={draft.slug}
            maxLength={63}
            autoComplete="off"
            spellCheck={false}
            disabled={disabled}
            error={problems.slug}
            aria-describedby="status-address"
            onChange={(event) => onChange({ slug: event.target.value.toLowerCase() })}
          />
          <span className="field-help [overflow-wrap:anywhere]" id="status-address">
            Public address: {base}
            {draft.slug || '…'}
          </span>
        </label>
        <label>
          Message (optional)
          <Textarea
            rows={3}
            value={draft.message}
            disabled={disabled}
            onChange={(event) => onChange({ message: cut(event.target.value, 1000) })}
          />
        </label>
      </FormSection>
      <FormSection title="Checks on this page">
        <p className="m-0">
          Visitors see the title, the message, and for each check its label, state, daily history
          and outage times. They never see addresses, error messages or anything else in this
          project.
        </p>
        {draft.checks.length > 0 && (
          <ol className="status-page-checks" aria-label="Checks on this page">
            {draft.checks.map((item, index) => {
              const check = available?.find((entry) => entry.id === item.check_id)
              return (
                <li key={item.check_id} data-check={item.check_id}>
                  <label>
                    Public label{check && ` for ${check.name}`}
                    <Input
                      value={item.label}
                      autoComplete="off"
                      disabled={disabled}
                      error={item.label.trim() ? undefined : problems.labels}
                      onChange={(event) => {
                        const label = cut(event.target.value, 80)
                        setAnnouncement('')
                        onChange({
                          checks: draft.checks.map((entry) =>
                            entry === item ? { ...entry, label } : entry,
                          ),
                        })
                      }}
                    />
                  </label>
                  <div className="status-page-check-actions">
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      disabled={disabled || index === 0}
                      data-action="up"
                      aria-label={`Move ${item.label} up`}
                      onClick={() => move(index, index - 1)}
                    >
                      Up
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      disabled={disabled || index === draft.checks.length - 1}
                      data-action="down"
                      aria-label={`Move ${item.label} down`}
                      onClick={() => move(index, index + 1)}
                    >
                      Down
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      disabled={disabled}
                      data-action="remove"
                      aria-label={`Remove ${item.label} from this page`}
                      onClick={() => remove(index)}
                    >
                      Remove
                    </Button>
                  </div>
                </li>
              )
            })}
          </ol>
        )}
        <span ref={status} className="sr-only" role="status">
          {announcement}
        </span>
        {loadError ? (
          <p className="field-error">The checks could not be loaded. {loadError}</p>
        ) : available && !available.length ? (
          <p className="field-help">
            This environment has no checks yet. Add a site or a job first.
          </p>
        ) : draft.checks.length >= 20 ? (
          <p className="field-help">A page shows at most 20 checks.</p>
        ) : (
          <label>
            Add a check
            <SelectField
              label="Add a check"
              value=""
              // Stays usable after the last check was added, because it holds the focus then.
              disabled={disabled || !available}
              onValueChange={(id) => {
                const check = rest.find((item) => item.id === id)
                if (!check) return
                // The list of checks to add disappears with the last free place.
                if (draft.checks.length === 19) focusNext.current = { id, action: 'up' }
                onChange({ checks: [...draft.checks, { check_id: check.id, label: check.name }] })
                setAnnouncement(`${check.name} is now on this page.`)
              }}
              options={[
                {
                  value: '',
                  label: !available
                    ? 'Loading checks'
                    : rest.length
                      ? 'Choose a check'
                      : 'Every check is on the page',
                },
                ...rest.map((check) => ({ value: check.id, label: check.name })),
              ]}
            />
          </label>
        )}
      </FormSection>
      <FormSection title="Visibility">
        <label className="review-option">
          <input
            type="checkbox"
            checked={draft.published}
            disabled={disabled}
            onChange={(event) => onChange({ published: event.target.checked })}
          />
          <span>
            Published
            <small>
              {draft.published === wasPublished
                ? visibility
                : `After you save, ${visibility[0].toLowerCase()}${visibility.slice(1)}`}
            </small>
          </span>
        </label>
      </FormSection>
    </>
  )
}

function DeleteStatusPage({ page, onClose }: { page: StatusPage; onClose: () => void }) {
  const cache = useQueryClient()
  const navigate = useNavigate()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function remove() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await unwrap(client.DELETE('/status-pages/{id}', { params: { path: { id: page.id } } }))
      void cache.invalidateQueries({ queryKey: ['status-pages'] })
      void navigate({
        to: '/checks',
        search: { project: page.project, environment: page.environment, tab: 'status-pages' },
      })
    } catch (cause) {
      setError(message(cause))
      setBusy(false)
    }
  }
  return (
    <Dialog
      open
      className={focusedDialog}
      onOpenChange={(open) => !open && !busy && onClose()}
      title={`Delete ${page.title}?`}
      description="This cannot be undone."
    >
      <div className="dialog-body field-stack">
        <p>Its public address stops working. The checks and their history stay.</p>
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
          onClick={() => void remove()}
        >
          <Icon name="trash" size={14} />
          {busy ? 'Deleting…' : 'Delete status page'}
        </Button>
      </div>
    </Dialog>
  )
}
