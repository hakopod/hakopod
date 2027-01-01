import { useRef, useState, type FormEvent } from 'react'
import { Link } from '@tanstack/react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Trash2 } from 'lucide-react'
import type { components } from '../lib/api.generated'
import { APIError } from '../lib/api'
import { client, unwrap } from '../lib/client'
import { gitNames, useGitConnections } from '../lib/git-connections'
import { useProjects } from '../lib/projects'
import { useReturnedFocus } from '../lib/returned-focus'
import { Button } from './ui/button'
import { Dialog } from './ui/dialog'
import { Input } from './ui/input'
import { SelectField } from './ui/select'
import { ErrorState, Loading, Note, RequestError } from './shared'
import { StateLabel } from './build-summary'
import { focusedDialog, plural } from './operation-review'
import { ServiceIcon } from './service-icon'
import { SettingsEmpty, SettingsRow, SettingsRows, SettingsSection } from './settings-section'

type Access = components['schemas']['GitAccess']
type AllowedRepository = components['schemas']['AllowedRepository']

const queryKey = ['git-access']
const title = 'Project access'
const help =
  'These connections belong to the installation. A project can read a repository once an administrator connects it to an application or allows it here. Only installation administrators install builds, unless you let project administrators do it. They can then use every repository these connections reach.'

export function GitAccessPanel() {
  const query = useQuery({
    queryKey,
    queryFn: ({ signal }) => unwrap(client.GET('/settings/git-access', { signal })),
    retry: false,
    refetchOnWindowFocus: false,
  })
  if (!query.data)
    return (
      <SettingsSection title={title} help={help}>
        {query.error ? (
          <ErrorState error={query.error} retry={() => void query.refetch()} />
        ) : (
          <Loading />
        )}
      </SettingsSection>
    )
  return <GitAccess access={query.data} />
}

export function GitAccess({ access }: { access: Access }) {
  return (
    <>
      <ProjectAccess access={access} />
      <AllowedRepositories items={access.repositories} />
      {access.builds_to_review.length > 0 && <BuildsToReview items={access.builds_to_review} />}
    </>
  )
}

function ProjectAccess({ access }: { access: Access }) {
  const cache = useQueryClient()
  const [enabled, setEnabled] = useState(access.projects_may_connect)
  const [busy, setBusy] = useState(false)
  useReturnedFocus(busy)
  const [error, setError] = useState<unknown>(null)
  const [conflict, setConflict] = useState(false)
  const save = async (event: FormEvent) => {
    event.preventDefault()
    if (busy) return
    setBusy(true)
    setError(null)
    setConflict(false)
    try {
      await unwrap(
        client.PUT('/settings/git-access', {
          body: { projects_may_connect: enabled, expected_revision: access.revision },
        }),
      )
    } catch (cause) {
      if (cause instanceof APIError && cause.status === 409) setConflict(true)
      else setError(cause)
    } finally {
      await cache.invalidateQueries({ queryKey })
      setBusy(false)
    }
  }
  return (
    <SettingsSection
      title={title}
      help={help}
      state={
        access.projects_may_connect
          ? 'Project administrators use every repository'
          : 'Installation administrators only'
      }
    >
      <form className="grid gap-3" onSubmit={save}>
        <label className="checkbox-row">
          <Input
            type="checkbox"
            checked={enabled}
            onChange={(event) => setEnabled(event.target.checked)}
          />
          Let project administrators connect repositories and install builds
        </label>
        {conflict && (
          <Note>
            Someone else changed this setting. It is currently{' '}
            {access.projects_may_connect ? 'on' : 'off'}; review and save again.
          </Note>
        )}
        {Boolean(error) && <RequestError error={error} />}
        <div className="settings-inline-controls">
          <Button
            type="submit"
            variant="primary"
            disabled={busy || enabled === access.projects_may_connect}
          >
            {busy ? 'Saving…' : 'Save'}
          </Button>
        </div>
      </form>
    </SettingsSection>
  )
}

function AllowedRepositories({ items }: { items: AllowedRepository[] }) {
  const cache = useQueryClient()
  const connections = useGitConnections()
  const projects = useProjects()
  const options = (connections.data?.items || [])
    .filter((item) => !item.legacy || item.configured)
    .map((item) => ({ value: item.id, label: item.legacy ? gitNames[item.provider] : item.name }))
  const names = new Map(options.map((option) => [option.value, option.label]))
  const [connection, setConnection] = useState('')
  const [repository, setRepository] = useState('')
  const [project, setProject] = useState('')
  const [busy, setBusy] = useState(false)
  useReturnedFocus(busy)
  const [error, setError] = useState<unknown>(null)
  const [removing, setRemoving] = useState<AllowedRepository | null>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const selected = connection || (options.length === 1 ? options[0].value : '')
  const run = async (change: () => Promise<unknown>, done?: () => void) => {
    if (busy) return
    setBusy(true)
    setError(null)
    let failed = false
    try {
      await change()
    } catch (cause) {
      failed = true
      setError(cause)
    }
    // Also after an error: someone else may have changed the list.
    await cache.invalidateQueries({ queryKey })
    setBusy(false)
    if (!failed) done?.()
  }
  return (
    <SettingsSection
      title="Allowed repositories"
      headingRef={heading}
      help="A project can use an allowed repository in its sources and builds. Repositories that an administrator connected to an application do not need an entry."
      state={items.length ? plural(items.length, 'repository', 'repositories') : undefined}
    >
      {items.length > 0 && (
        <SettingsRows label="Allowed repositories">
          {items.map((item) => (
            <SettingsRow
              key={item.id}
              mark={<ServiceIcon name={item.provider} size={16} />}
              name={item.repository}
              detail={names.get(item.connection_id) || gitNames[item.provider]}
              meta={`Project ${item.project}`}
              actions={
                <Button
                  size="sm"
                  aria-label={`Remove ${item.repository} from ${item.project}`}
                  onClick={() => {
                    setError(null)
                    setRemoving(item)
                  }}
                >
                  Remove
                </Button>
              }
            />
          ))}
        </SettingsRows>
      )}
      {connections.data && !options.length ? (
        <SettingsEmpty title="No connection to share">
          Add a connection before you allow a repository.
        </SettingsEmpty>
      ) : (
        <form
          className="mt-3 grid items-end gap-3 md:grid-cols-[1fr_1fr_1fr_auto]"
          onSubmit={(event) => {
            event.preventDefault()
            void run(
              () =>
                unwrap(
                  client.POST('/settings/git-access/repositories', {
                    body: { connection_id: selected, repository: repository.trim(), project },
                  }),
                ),
              () => setRepository(''),
            )
          }}
        >
          <label>
            Connection
            <SelectField
              label="Connection"
              required
              value={selected}
              onValueChange={setConnection}
              options={options}
              disabled={busy || !options.length}
            />
          </label>
          <label>
            Repository
            <Input
              required
              maxLength={300}
              placeholder="owner/repository"
              autoComplete="off"
              spellCheck={false}
              value={repository}
              disabled={busy}
              onChange={(event) => setRepository(event.target.value)}
            />
          </label>
          <label>
            Project
            <SelectField
              label="Project"
              required
              value={project}
              onValueChange={setProject}
              options={(projects.data?.items || []).map((item) => ({
                value: item.name,
                label: item.name,
              }))}
              disabled={busy || !projects.data}
            />
          </label>
          <Button
            type="submit"
            className="justify-self-start"
            disabled={busy || !selected || !repository.trim() || !project}
          >
            {busy && !removing ? 'Allowing…' : 'Allow'}
          </Button>
        </form>
      )}
      {Boolean(error) && <RequestError error={error} />}
      <Dialog
        open={Boolean(removing)}
        className={focusedDialog}
        onOpenChange={(open) => {
          if (!open && !busy) setRemoving(null)
        }}
        title="Remove allowed repository"
        description={`${removing?.project} can no longer use ${removing?.repository} in new sources and builds, unless an administrator connected it there or installed a build with it. Applications and installed builds that already use it keep it.`}
      >
        <div className="dialog-footer">
          <Button disabled={busy} onClick={() => setRemoving(null)}>
            Cancel
          </Button>
          <Button
            variant="danger"
            disabled={busy}
            onClick={() =>
              void run(
                async () => {
                  try {
                    await unwrap(
                      client.DELETE('/settings/git-access/repositories/{id}', {
                        params: { path: { id: removing!.id } },
                      }),
                    )
                  } catch (cause) {
                    // Another administrator removed it first.
                    if (!(cause instanceof APIError && cause.status === 404)) throw cause
                  } finally {
                    // The dialog would cover the message.
                    setRemoving(null)
                  }
                  // The button that opened the dialog is gone with its row.
                },
                () => heading.current?.focus(),
              )
            }
          >
            <Trash2 size={16} aria-hidden="true" />
            {busy ? 'Removing…' : 'Remove'}
          </Button>
        </div>
      </Dialog>
    </SettingsSection>
  )
}

function BuildsToReview({ items }: { items: Access['builds_to_review'] }) {
  return (
    <SettingsSection
      title="Builds to review"
      help="These builds use a connection of the installation, but no present installation administrator approved them. An upgrade stopped some of them: their pushes do not build or deploy. The others keep running. Check the repository and the workflow. Installing the workflow again as an administrator approves the build, starts it if it is stopped, and removes it from this list."
      state={plural(items.length, 'build')}
    >
      <SettingsRows label="Builds to review">
        {items.map((item) => (
          <SettingsRow
            key={item.id}
            name={`${item.name} / ${item.service}`}
            detail={`${item.project} / ${item.environment} · ${item.repository}`}
            status={item.stopped && <StateLabel label="Stopped" tone="warning" />}
            meta={
              item.stopped
                ? 'Pushes do not build'
                : item.approved_by
                  ? `Installed by ${item.approved_by}`
                  : 'Installer unknown'
            }
            actions={
              <Button asChild size="sm" aria-label={`Review ${item.name} / ${item.service}`}>
                <Link to="/builds/$buildId" params={{ buildId: item.id }}>
                  Review
                </Link>
              </Button>
            }
          />
        ))}
      </SettingsRows>
    </SettingsSection>
  )
}
