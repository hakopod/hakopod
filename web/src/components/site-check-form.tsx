import { useEffect, useReducer, useRef, useState, type FormEvent } from 'react'
import { Link, useNavigate } from '@tanstack/react-router'
import { useQueryClient } from '@tanstack/react-query'
import { message } from '../lib/api'
import { client, unwrap } from '../lib/client'
import { projectRouteScopeMatches } from '../lib/projects'
import { useResourceScope, useScope } from '../lib/scope'
import {
  canManageChecks,
  checkFields,
  checkForm,
  checkFormProblems,
  checkFormReducer,
  checkName,
  completeAddress,
  cut,
  every,
  periodPresets,
  saveProblem,
  testKey,
  testSentence,
  unitSeconds,
  splitSeconds,
  useSiteCheck,
  type CheckForm,
  type CheckFormAction,
  type CheckKind,
  type CheckScope,
  type SiteCheck,
  type Unit,
} from '../lib/site-checks'
import { ChoiceCards, PendingButton } from './create-flow'
import { FormPage, FormSection } from './form-page'
import { ResourceEmpty, ResourceError } from './resource-card'
import { Loading, RequestError } from './shared'
import { CheckPage, OneTimeAddress, useKeptFocus, useOneTimeSecret } from './site-check-parts'
import { Button } from './ui/button'
import { Input } from './ui/input'
import { SelectField } from './ui/select'

export function NewSiteCheck({
  scope,
  kind,
  url,
  onKind,
}: {
  scope: CheckScope
  kind: CheckKind
  url?: string
  onKind: (kind: CheckKind) => void
}) {
  const workspace = useScope()
  const title = kind === 'job' ? 'Add a job' : 'Add a site'
  if (!scope.project || !scope.environment || !projectRouteScopeMatches(workspace, scope))
    return (
      <CheckPage title={title}>
        <ResourceEmpty
          icon="lock"
          title="Choose a project and environment"
          description="Each check belongs to one project environment. Pick one you can open above."
        />
      </CheckPage>
    )
  if (!canManageChecks(workspace.identity, scope.project))
    return (
      <CheckPage title={title}>
        <ResourceEmpty
          icon="lock"
          title="Adding a check requires deployment access"
          description="Ask a project administrator for access."
        />
      </CheckPage>
    )
  return <CheckEditor scope={scope} kind={kind} url={url} onKind={onKind} />
}

export function EditSiteCheck({ id }: { id: string }) {
  const query = useSiteCheck(id)
  const check = query.data?.check
  useResourceScope(check)
  if (query.isPending)
    return (
      <CheckPage title="Edit site check">
        <Loading />
      </CheckPage>
    )
  if (!check)
    return (
      <CheckPage title="Edit site check">
        <ResourceError
          error={query.error}
          retry={() => void query.refetch()}
          subject="this site check"
        />
      </CheckPage>
    )
  if (!check.can_manage)
    return (
      <CheckPage title={check.name}>
        <ResourceEmpty
          icon="lock"
          title="Changing a check requires deployment access"
          description="Ask a project administrator for access."
        />
      </CheckPage>
    )
  return <CheckEditor scope={check} kind={check.kind} check={check} />
}

function CheckEditor({
  scope: { project, environment },
  kind,
  url,
  check,
  onKind,
}: {
  scope: CheckScope
  kind: CheckKind
  url?: string
  check?: SiteCheck
  onKind?: (kind: CheckKind) => void
}) {
  const navigate = useNavigate()
  const cache = useQueryClient()
  const [form, dispatch] = useReducer(checkFormReducer, undefined, () => checkForm(check, url))
  // Background refreshes must not move the revision this edit started from.
  const [revision, setRevision] = useState(check?.revision || 0)
  // A test looks only at the fields it uses; saving looks at all of them.
  const [attempt, setAttempt] = useState<{ for: 'test' | 'save' } | null>(null)
  const flow = useRef<HTMLFormElement>(null)
  const [created, setCreated] = useOneTimeSecret<{ id: string; name: string; address: string }>()
  const testing = useRef<AbortController | null>(null)
  const keepFocus = useKeptFocus(form.saving)
  const search = { project, environment }
  const all = checkFormProblems(form, kind)
  const tested = { url: all.url, exact: all.exact }
  const problems = !attempt ? {} : attempt.for === 'save' ? all : tested

  // Every refused attempt leads to the first wrong field, even inside closed options.
  useEffect(() => {
    if (!attempt) return
    const field = flow.current?.querySelector<HTMLElement>('[aria-invalid="true"]')
    const options = field?.closest('details')
    if (options) options.open = true
    field?.focus()
  }, [attempt])

  async function test() {
    if (form.saving || form.test.state === 'busy') return
    if (tested.url || tested.exact) {
      setAttempt({ for: 'test' })
      return
    }
    const key = testKey(form)
    testing.current?.abort()
    const controller = new AbortController()
    testing.current = controller
    dispatch({ type: 'test' })
    try {
      const { url, expected_status } = checkFields(form, 'http')
      const result = await unwrap(
        client.POST('/site-checks/test', {
          signal: controller.signal,
          body: { ...search, url: url!, expected_status },
        }),
      )
      if (testing.current === controller) dispatch({ type: 'tested', for: key, result })
    } catch (cause) {
      if (testing.current === controller)
        dispatch({ type: 'tested', for: key, error: message(cause) })
    }
  }

  async function save(event: FormEvent) {
    event.preventDefault()
    if (form.saving) return
    if (Object.keys(all).length) {
      setAttempt({ for: 'save' })
      return
    }
    keepFocus()
    dispatch({ type: 'save' })
    const fields = checkFields(form, kind)
    try {
      if (check) {
        await unwrap(
          client.PUT('/site-checks/{id}', {
            params: { path: { id: check.id } },
            body: { ...fields, enabled: check.enabled, expected_revision: revision },
          }),
        )
        void cache.invalidateQueries({ queryKey: ['site-checks'] })
        await cache.invalidateQueries({ queryKey: ['site-check', check.id] })
        void navigate({ to: '/checks/$checkId', params: { checkId: check.id }, search })
        return
      }
      const result = await unwrap(
        client.POST('/site-checks', { body: { ...search, kind, ...fields } }),
      )
      void cache.invalidateQueries({ queryKey: ['site-checks'] })
      const { id, name } = result.check
      if (result.check_in_url) setCreated({ id, name, address: result.check_in_url })
      else void navigate({ to: '/checks/$checkId', params: { checkId: id }, search })
    } catch (cause) {
      const problem = await saveProblem(cause, revision, async () => {
        if (!check) return revision
        const latest = await unwrap(
          client.GET('/site-checks/{id}', { params: { path: { id: check.id } } }),
        )
        // The switch is not part of this form, so the next save keeps its latest position.
        cache.setQueryData(['site-check', check.id], latest)
        return latest.check.revision
      })
      setRevision(problem.revision)
      dispatch({ type: 'failed', error: problem.error })
    }
  }

  if (created)
    return (
      <FormPage title={`${created.name} is ready`} breadcrumbs={[]}>
        <div className="form-body field-stack">
          <OneTimeAddress name={created.name} address={created.address} />
        </div>
        <div className="form-footer deploy-footer">
          <span className="dialog-footer-note">
            The check waits for the first call. Nothing counts as late before that.
          </span>
          <div className="deploy-footer-actions">
            <Button asChild variant="primary">
              <Link to="/checks/$checkId" params={{ checkId: created.id }} search={search}>
                I have copied it
              </Link>
            </Button>
          </div>
        </div>
      </FormPage>
    )
  return (
    <FormPage
      title={check ? `Edit ${check.name}` : kind === 'job' ? 'Add a job' : 'Add a site'}
      breadcrumbs={[]}
    >
      <form
        ref={flow}
        className="check-flow settings-task-form min-w-0"
        noValidate
        onSubmit={(event) => void save(event)}
      >
        {onKind && (
          <ChoiceCards<CheckKind>
            label="What to check"
            compact
            value={kind}
            onChange={onKind}
            disabled={form.saving}
            choices={[
              { value: 'http', title: 'A site', description: 'Hakopod looks at an address.' },
              { value: 'job', title: 'A job', description: 'Your job calls Hakopod when it ran.' },
            ]}
          />
        )}
        <SiteCheckFields
          kind={kind}
          form={form}
          problems={problems}
          dispatch={dispatch}
          onTest={() => void test()}
        />
        {form.error && <RequestError error={form.error} />}
        <div className="form-footer deploy-footer">
          <span className="dialog-footer-note">
            {project} / {environment}
          </span>
          <div className="deploy-footer-actions">
            <Button asChild>
              {check ? (
                <Link to="/checks/$checkId" params={{ checkId: check.id }} search={search}>
                  Cancel
                </Link>
              ) : (
                <Link to="/checks" search={search}>
                  Cancel
                </Link>
              )}
            </Button>
            <PendingButton
              type="submit"
              variant="primary"
              pending={form.saving}
              pendingLabel="Saving…"
            >
              {check ? 'Save changes' : kind === 'job' ? 'Add job' : 'Add site'}
            </PendingButton>
          </div>
        </div>
      </form>
    </FormPage>
  )
}

export function SiteCheckFields({
  kind,
  form,
  problems,
  dispatch,
  onTest,
}: {
  kind: CheckKind
  form: CheckForm
  problems: ReturnType<typeof checkFormProblems>
  dispatch: (action: CheckFormAction) => void
  onTest: () => void
}) {
  const change = (fields: Extract<CheckFormAction, { type: 'change' }>['fields']) =>
    dispatch({ type: 'change', fields })
  const busy = form.saving
  const name = (
    <label>
      Name
      <Input
        value={checkName(form)}
        autoComplete="off"
        disabled={busy}
        error={problems.name}
        onChange={(event) => change({ name: cut(event.target.value, 80) })}
      />
    </label>
  )
  if (kind === 'job') {
    const period = String(Number(form.every.amount) * unitSeconds[form.every.unit])
    return (
      <FormSection title="Job">
        {name}
        <label>
          How often it runs
          <SelectField
            label="How often it runs"
            value={form.customPeriod ? 'custom' : period}
            disabled={busy}
            onValueChange={(value) =>
              change(
                value === 'custom'
                  ? { customPeriod: true }
                  : { customPeriod: false, every: splitSeconds(Number(value)) },
              )
            }
            options={[
              ...periodPresets.map(({ value, title }) => ({ value, label: title })),
              { value: 'custom', label: 'Custom' },
            ]}
          />
        </label>
        {form.customPeriod && (
          <Duration
            label="Runs every"
            value={form.every}
            units={['minute', 'hour', 'day', 'week']}
            error={problems.every}
            disabled={busy}
            onChange={(every) => change({ every })}
          />
        )}
        <Duration
          label="How late it may be"
          help="The job counts as down when no call arrives in this extra time."
          value={form.late}
          units={['minute', 'hour', 'day']}
          error={problems.late}
          disabled={busy}
          onChange={(late) => change({ late })}
        />
      </FormSection>
    )
  }
  return (
    <FormSection title="Site">
      <div className="grid min-w-0 gap-2">
        <label>
          Address
          <Input
            type="url"
            inputMode="url"
            placeholder="https://example.com"
            value={form.url}
            autoComplete="off"
            spellCheck={false}
            disabled={busy}
            error={problems.url}
            aria-describedby="check-address-help"
            onChange={(event) => change({ url: event.target.value })}
            onBlur={() => {
              const url = completeAddress(form.url)
              if (url !== form.url) change({ url })
            }}
          />
          <span className="field-help" id="check-address-help">
            Hakopod looks at it from its own server and does not follow redirects.
          </span>
        </label>
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2">
          <Button
            type="button"
            disabled={busy}
            aria-disabled={form.test.state === 'busy' || undefined}
            onClick={onTest}
          >
            {form.test.state === 'busy' ? 'Testing…' : 'Test now'}
          </Button>
          <p className="m-0 min-w-0 flex-1 basis-56 [overflow-wrap:anywhere]" role="status">
            {form.test.state === 'done'
              ? testSentence(form.test.result)
              : form.test.state === 'failed'
                ? `The test could not run. ${form.test.error}`
                : ''}
          </p>
        </div>
      </div>
      {name}
      <details className="config-details">
        <summary>Advanced options</summary>
        <div className="grid min-w-0 items-start gap-4 pt-3 sm:grid-cols-2">
          <label>
            Expected answer
            <SelectField
              label="Expected answer"
              value={form.anyAnswer ? 'any' : 'exact'}
              disabled={busy}
              onValueChange={(value) => change({ anyAnswer: value === 'any' })}
              options={[
                { value: 'any', label: 'Any code from 200 to 399' },
                { value: 'exact', label: 'One exact code' },
              ]}
            />
          </label>
          {!form.anyAnswer && (
            <label>
              Exact code
              <Input
                inputMode="numeric"
                value={form.exact}
                disabled={busy}
                error={problems.exact}
                onChange={(event) => change({ exact: event.target.value })}
              />
            </label>
          )}
          <label>
            How often to look
            <SelectField
              label="How often to look"
              value={form.interval}
              disabled={busy}
              onValueChange={(interval) => change({ interval })}
              options={withCurrent(form.interval, [60, 300, 900, 3600], (value) =>
                every(value).replace('e', 'E'),
              )}
            />
          </label>
          <label>
            Failures in a row before an alarm
            <SelectField
              label="Failures in a row before an alarm"
              value={form.failures}
              disabled={busy}
              onValueChange={(failures) => change({ failures })}
              options={withCurrent(form.failures, [1, 2, 3, 5, 10], String)}
            />
          </label>
        </div>
      </details>
    </FormSection>
  )
}

// The API accepts values between the offered ones; editing must not change them silently.
const withCurrent = (current: string, values: number[], label: (value: number) => string) =>
  [...new Set([...values, Number(current)])]
    .sort((a, b) => a - b)
    .map((value) => ({ value: String(value), label: label(value) }))

function Duration({
  label,
  help,
  value,
  units,
  error,
  disabled,
  onChange,
}: {
  label: string
  help?: string
  value: CheckForm['every']
  units: Unit[]
  error?: string
  disabled?: boolean
  onChange: (value: CheckForm['every']) => void
}) {
  // The API accepts seconds. They are offered only where a saved value needs them.
  const [odd] = useState(value.unit === 'second')
  return (
    <div className="grid min-w-0 grid-cols-2 items-start gap-x-4 gap-y-1">
      <label>
        {label}
        <Input
          type="number"
          inputMode="numeric"
          min={1}
          step={1}
          value={value.amount}
          disabled={disabled}
          error={error}
          onChange={(event) => onChange({ ...value, amount: event.target.value })}
        />
      </label>
      <label>
        Unit
        <SelectField
          label={`Unit of "${label}"`}
          value={value.unit}
          disabled={disabled}
          onValueChange={(unit) => onChange({ ...value, unit: unit as Unit })}
          options={(odd ? (['second', ...units] as Unit[]) : units).map((unit) => ({
            value: unit,
            label: `${unit[0].toUpperCase()}${unit.slice(1)}s`,
          }))}
        />
      </label>
      {help && <span className="field-help col-span-2">{help}</span>}
    </div>
  )
}
