import { fieldError } from '../lib/form-errors'
import { EnvironmentFiles, environmentFilePayload, type EnvironmentFile } from './environment-files'
import { EnvironmentFields } from './runtime-settings-fields'
import { parseEnvironment, type EnvironmentRow } from '../lib/service-environment'
import { useEffect, useId, useRef, useState } from 'react'
import type { Application } from '../lib/types'
import type { components } from '../lib/api.generated'
import { client, unwrap } from '../lib/client'
import { message } from '../lib/api'
import { Button } from './ui/button'
import { Input } from './ui/input'
import { Textarea } from './ui/textarea'
import { Icon } from './icons'
import { TOMLEditor } from './toml-editor'
import { FormError } from './form-page'
import { Note, RequestError } from './shared'

export type ComposeDraft = components['schemas']['ComposeImport']

export type ImportSource = 'compose' | 'run'

const runExample = `docker run -d --name uptime-kuma \\
  -p 3001:3001 \\
  -v uptime-kuma:/app/data \\
  louislam/uptime-kuma:1`

// Only the visible source is sent, so text kept in the other one cannot interfere.
export function importInput(
  source: ImportSource,
  { yaml, command, variables }: { yaml: string; command: string; variables: EnvironmentRow[] },
) {
  if (source === 'run') return { docker_run: command }
  return {
    yaml,
    variables: parseEnvironment(
      variables.filter((row) => row.name || row.value),
      [],
    ),
  }
}

export function ImportSourceField({
  source,
  command,
  disabled,
  onSource,
  onCommand,
}: {
  source: ImportSource
  command: string
  disabled: boolean
  onSource: (source: ImportSource) => void
  onCommand: (command: string) => void
}) {
  return (
    <>
      <div
        className="segmented-control deployment-methods mb-0! justify-self-start"
        role="group"
        aria-label="Import from"
      >
        <button
          type="button"
          disabled={disabled}
          aria-pressed={source === 'compose'}
          className={source === 'compose' ? 'selected' : ''}
          onClick={() => onSource('compose')}
        >
          <Icon name="code" size={15} />
          Compose file
        </button>
        <button
          type="button"
          disabled={disabled}
          aria-pressed={source === 'run'}
          className={source === 'run' ? 'selected' : ''}
          onClick={() => onSource('run')}
        >
          <Icon name="terminal" size={15} />
          docker run command
        </button>
      </div>
      {source === 'run' && (
        <label className="field-stack">
          docker run command
          <Textarea
            className="code-editor min-h-40!"
            value={command}
            disabled={disabled}
            rows={7}
            spellCheck={false}
            autoCapitalize="off"
            autoComplete="off"
            placeholder={runExample}
            onChange={(event) => onCommand(event.target.value)}
          />
        </label>
      )}
    </>
  )
}

// One command can have several problems. A list on the page stays readable while
// people correct the command; a notification would run the lines together.
export function ImportError({ error }: { error: string }) {
  if (!error) return null
  const [first, ...problems] = error.split('\n')
  if (!problems.length) return <RequestError error={error} />
  return (
    <FormError className="create-issues">
      <span>{first}:</span>
      <ul>
        {problems.map((problem) => (
          <li key={problem}>{problem}</li>
        ))}
      </ul>
    </FormError>
  )
}

export function ConversionNotes({ notes }: { notes: string[] }) {
  if (!notes.length) return null
  return (
    <Note>
      <ul className="m-0 grid list-none gap-3 p-0" aria-label="Conversion notes">
        {notes.map((note, index) => (
          <li key={index}>{note}</li>
        ))}
      </ul>
    </Note>
  )
}

export function ComposeImport({
  application,
  project,
  environment,
  name: initialName,
  onUse,
  onBusyChange,
}: {
  application?: Application
  project: string
  environment: string
  name: string
  onUse: (draft: ComposeDraft) => void
  onBusyChange?: (busy: boolean) => void
}) {
  const [name, setName] = useState(application?.name || initialName)
  const [source, setSource] = useState<ImportSource>('compose')
  const [yaml, setYAML] = useState('')
  const [command, setCommand] = useState('')
  const [envFiles, setEnvFiles] = useState<EnvironmentFile[]>([])
  const [variables, setVariables] = useState<EnvironmentRow[]>([])
  const [draft, setDraft] = useState<ComposeDraft | null>(null)
  const [acknowledged, setAcknowledged] = useState(false)
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    onBusyChange?.(busy)
    return () => onBusyChange?.(false)
  }, [busy, onBusyChange])
  const [error, setError] = useState('')
  const resultTitle = useRef<HTMLHeadingElement>(null)
  const resultTitleID = useId()
  // The result appears below the button, so take keyboard and screen readers there.
  useEffect(() => {
    if (!draft) return
    resultTitle.current?.focus({ preventScroll: true })
    // Start at the heading, so the sticky footer does not hide what was generated.
    resultTitle.current?.scrollIntoView?.({ block: 'start' })
  }, [draft])
  function reset() {
    setDraft(null)
    setAcknowledged(false)
    setError('')
  }
  async function convert() {
    setBusy(true)
    setError('')
    setDraft(null)
    setAcknowledged(false)
    try {
      setDraft(
        await unwrap(
          client.POST('/compose/convert', {
            body: {
              project,
              environment,
              name,
              ...importInput(source, { yaml, command, variables }),
              env_files: environmentFilePayload(envFiles),
              ...(application
                ? { application_id: application.id, expected_revision: application.revision }
                : {}),
            },
          }),
        ),
      )
    } catch (cause) {
      setError(message(cause))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="grid min-w-0 gap-4">
      {application && (
        <Note>
          An import adds new services to this application. Existing service names cannot be
          replaced.
        </Note>
      )}
      <label className="field-stack">
        Application name
        <Input
          value={name}
          error={fieldError(error, 'name')}
          disabled={Boolean(application) || busy}
          maxLength={40}
          placeholder={
            source === 'run'
              ? 'my-app (or use --name in the command)'
              : 'my-app (or use name in Compose)'
          }
          onChange={(event) => {
            setName(event.target.value)
            reset()
          }}
        />
      </label>
      <ImportSourceField
        source={source}
        command={command}
        disabled={busy}
        onSource={(next) => {
          if (next === source) return
          setSource(next)
          reset()
        }}
        onCommand={(value) => {
          setCommand(value)
          reset()
        }}
      />
      {source === 'compose' && (
        <>
          <label className="field-stack">
            Upload a Compose file
            <Input
              type="file"
              accept=".yaml,.yml,text/yaml,application/yaml"
              disabled={busy}
              onChange={(event) => {
                const file = event.target.files?.[0]
                if (!file) return
                reset()
                if (file.size > 262144) {
                  setError('Compose files must be at most 256 KiB.')
                  return
                }
                setBusy(true)
                void file
                  .text()
                  .then(setYAML)
                  .catch(() => setError('Could not read this file. Paste the YAML below.'))
                  .finally(() => setBusy(false))
              }}
            />
          </label>
          <label className="field-stack">
            Docker Compose YAML
            <TOMLEditor
              label="Docker Compose YAML"
              language="yaml"
              purpose="compose"
              value={yaml}
              disabled={busy}
              onChange={(value) => {
                setYAML(value)
                reset()
              }}
            />
          </label>
        </>
      )}
      <EnvironmentFiles
        files={envFiles}
        onChange={(files) => {
          setEnvFiles(files)
          reset()
        }}
        disabled={busy}
        onBusyChange={setBusy}
        reference={source === 'run' ? '--env-file' : 'env_file'}
        savedAt="when you generate the configuration"
      />
      {source === 'compose' && (
        <details>
          <summary className="cursor-pointer">Interpolation variables</summary>
          <div className="mt-2">
            <EnvironmentFields
              rows={variables}
              onBusyChange={setBusy}
              onChange={(rows) => {
                setVariables(rows)
                reset()
              }}
              label="Compose interpolation"
              disabled={busy}
              allowSecrets={false}
            />
          </div>
          <p className="field-help">
            Paste or import .env values for Compose placeholders. Host variables and shell commands
            are never evaluated. Use application secret references for passwords and tokens.
          </p>
        </details>
      )}
      <p className="field-help">
        {source === 'run'
          ? 'The command is read as text and never run. Folders from your computer cannot be mounted. Published ports become private until you configure HTTP or a provisioned TCP listener.'
          : 'Import services with built images. Dockerfile builds, host mounts, Compose health checks and other unsupported options require explicit changes. Published ports become private until you configure HTTP or a provisioned TCP listener.'}
      </p>
      <ImportError error={error} />
      <div className="flex flex-wrap items-center gap-3">
        <Button
          disabled={busy || !(source === 'run' ? command : yaml).trim()}
          onClick={() => void convert()}
          variant="primary"
        >
          {busy ? 'Converting…' : 'Generate config.toml'}
        </Button>
        <p className="field-help m-0! min-w-0 flex-1 basis-56">
          {source === 'run'
            ? 'Generating saves passwords, tokens and keys from -e and environment files as application secrets right away.'
            : 'Generating saves passwords, tokens and keys from environment files as application secrets right away.'}{' '}
          Nothing is deployed.
        </p>
      </div>
      <p className="sr-only" role="status">
        {draft
          ? `Configuration generated. Review ${draft.warnings.length} conversion ${draft.warnings.length === 1 ? 'note' : 'notes'}.`
          : ''}
      </p>
      {draft && (
        <section className="grid min-w-0 gap-3" aria-labelledby={resultTitleID}>
          <h2
            ref={resultTitle}
            id={resultTitleID}
            tabIndex={-1}
            className="m-0 scroll-mt-32 text-sm font-medium"
          >
            Generated config.toml
          </h2>
          <TOMLEditor
            label="Generated TOML configuration"
            value={draft.toml}
            onChange={() => {}}
            readOnly
          />
          <ConversionNotes notes={draft.warnings} />
          <label className="checkbox-label">
            <Input
              type="checkbox"
              checked={acknowledged}
              onChange={(event) => setAcknowledged(event.target.checked)}
            />
            I have reviewed these conversion differences.
          </label>
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="primary" disabled={!acknowledged} onClick={() => onUse(draft)}>
              Edit generated TOML
            </Button>
            <Button
              onClick={() => {
                const url = URL.createObjectURL(
                  new Blob([draft.toml], { type: 'application/toml' }),
                )
                const link = document.createElement('a')
                link.href = url
                link.download = 'config.toml'
                link.click()
                URL.revokeObjectURL(url)
              }}
            >
              Download config.toml
            </Button>
          </div>
          <p className="field-help">
            Nothing is deployed yet. Edit the TOML, then review the deployment plan.
          </p>
        </section>
      )}
    </div>
  )
}
