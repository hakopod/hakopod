import { useState } from 'react'
import { Link, useNavigate } from '@tanstack/react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { client, unwrap } from '../lib/client'
import {
  canManageModels,
  modelNameVariables,
  useModel,
  useReviewedPlan,
  type Model,
  type ModelConnectionPlan,
  type ModelConnectionRequest,
} from '../lib/models'
import { useProjects } from '../lib/projects'
import { useResourceScope, useScope } from '../lib/scope'
import type { Deployment } from '../lib/types'
import { FormError, FormPage, FormSection } from './form-page'
import { ModelPageState } from './model-parts'
import { ModelEffects, ReviewChanges, ReviewRegion } from './model-review'
import { ReviewFacts } from './operation-review'
import { ResourceEmpty, ResourceError } from './resource-card'
import { Loading } from './shared'
import { Button } from './ui/button'
import { Input } from './ui/input'
import { SelectField } from './ui/select'

export type ConnectSearch = { disconnect?: boolean; application?: string; service?: string }

export function ModelConnect({ id, initial }: { id: string; initial: ConnectSearch }) {
  const query = useModel(id)
  useResourceScope(query.data)
  const { identity } = useScope()
  const model = query.data
  const title = initial.disconnect ? 'Disconnect application' : 'Connect application'
  if (query.isPending)
    return (
      <ModelPageState title={title}>
        <Loading />
      </ModelPageState>
    )
  if (!model)
    return (
      <ModelPageState title={title}>
        <ResourceError
          error={query.error}
          retry={() => void query.refetch()}
          subject="this model"
        />
      </ModelPageState>
    )
  if (!canManageModels(identity, model.project))
    return (
      <ModelPageState title={title}>
        <ResourceEmpty
          icon="lock"
          title={`${title.split(' ')[0]}ing an application requires deployment access`}
          description="Ask a project administrator for access."
        />
      </ModelPageState>
    )
  if (initial.disconnect && (!initial.application || !initial.service))
    return (
      <ModelPageState title={title}>
        <ResourceEmpty
          icon="alert"
          title="This link does not name an application to disconnect"
          description="Choose Disconnect beside the application on the model’s page."
          action={
            <Button asChild size="sm">
              <Link
                to="/models/$modelId"
                params={{ modelId: id }}
                search={{ project: model.project, environment: model.environment }}
              >
                Back to {model.name}
              </Link>
            </Button>
          }
        />
      </ModelPageState>
    )
  if (!initial.disconnect && model.status !== 'ready')
    return (
      <ModelPageState title={title}>
        <ResourceEmpty
          icon="clock"
          title="This model is not ready"
          description="Applications can be connected once its status is Ready."
        />
      </ModelPageState>
    )
  return <ConnectForm model={model} initial={initial} title={title} />
}

const variablePattern = '[A-Za-z_][A-Za-z0-9_]*'

function ConnectForm({
  model,
  initial,
  title,
}: {
  model: Model
  initial: ConnectSearch
  title: string
}) {
  const disconnect = Boolean(initial.disconnect)
  const navigate = useNavigate()
  const cache = useQueryClient()
  const projects = useProjects()
  const [environment, setEnvironment] = useState(model.environment)
  const [cursor, setCursor] = useState('')
  const [connection, setConnection] = useState<ModelConnectionRequest>({
    application_id: initial.application || '',
    service: initial.service || '',
    ...(disconnect
      ? { disconnect: true }
      : { url_variable: 'OPENAI_BASE_URL', key_variable: 'OPENAI_API_KEY', model_variable: '' }),
  })
  const applications = useQuery({
    queryKey: ['applications', model.project, environment, cursor],
    queryFn: ({ signal }) =>
      unwrap(
        client.GET('/applications', {
          signal,
          params: { query: { project: model.project, environment, cursor, limit: 50 } },
        }),
      ),
    enabled: !disconnect,
    gcTime: 0,
  })
  const application = useQuery({
    queryKey: ['application', connection.application_id],
    queryFn: ({ signal }) =>
      unwrap(
        client.GET('/applications/{id}', {
          signal,
          params: { path: { id: connection.application_id } },
        }),
      ),
    enabled: Boolean(connection.application_id),
    gcTime: 0,
  })
  const flow = useReviewedPlan<ModelConnectionRequest, ModelConnectionPlan, Deployment>({
    plan: (body) =>
      unwrap(
        client.POST('/models/{id}/connection-plan', { params: { path: { id: model.id } }, body }),
      ),
    submit: ({ input, plan, key, confirmation }) =>
      unwrap(
        client.POST('/models/{id}/connect', {
          params: { path: { id: model.id }, header: { 'Idempotency-Key': key } },
          body: {
            connection: input,
            plan_digest: plan.plan_digest,
            confirm_application: confirmation,
          },
        }),
      ),
    done: (deployment) => {
      void cache.invalidateQueries({ queryKey: ['applications'] })
      void cache.invalidateQueries({ queryKey: ['application', connection.application_id] })
      void cache.invalidateQueries({ queryKey: ['model-connections', model.id] })
      void navigate({
        to: '/deployments/$deploymentId',
        params: { deploymentId: deployment.id },
      })
    },
  })
  const change = (next: Partial<ModelConnectionRequest>) =>
    setConnection((current) => ({ ...current, ...next }))
  const { plan } = flow
  // Hakopod removes OPENAI_MODEL by itself; any other name has to be sent with the request.
  const nameVariable =
    connection.model_variable ??
    modelNameVariables(application.data?.spec.services[connection.service]?.env, model.name)[0] ??
    ''
  const services = Object.keys(application.data?.spec.services || {})
  const environments =
    projects.data?.items.find((project) => project.name === model.project)?.environments || []
  const blocked = plan
    ? flow.confirmation !== plan.application_name
    : !connection.application_id || !connection.service
  return (
    <FormPage title={plan ? `Review ${title.toLowerCase()}` : title} breadcrumbs={[]}>
      <form
        className="settings-task-form min-w-0"
        onSubmit={(event) => {
          event.preventDefault()
          if (blocked) return
          if (plan) void flow.submit()
          else void flow.review({ ...connection, model_variable: nameVariable || undefined })
        }}
      >
        {plan ? (
          <ReviewRegion key={plan.plan_digest} changed={flow.changed}>
            <ModelEffects effects={plan.effects}>
              <ReviewFacts
                label="Connection"
                facts={[
                  ['Model', <code key="model">{plan.model_name}</code>],
                  ['Application', `${plan.application_name} / ${plan.service}`],
                  [
                    'Revision',
                    `${plan.expected_revision} to ${plan.expected_revision + 1}. The application is redeployed.`,
                  ],
                ]}
              />
            </ModelEffects>
            <ReviewChanges changes={plan.changes} warnings={plan.warnings} />
            <FormSection title="Confirm">
              <label>
                <span>
                  Type <strong className="break-all">{plan.application_name}</strong> to redeploy it
                </span>
                <Input
                  required
                  autoComplete="off"
                  spellCheck={false}
                  value={flow.confirmation}
                  disabled={flow.busy}
                  onChange={(event) => flow.setConfirmation(event.target.value)}
                />
              </label>
            </FormSection>
          </ReviewRegion>
        ) : disconnect ? (
          <FormSection title="Connection">
            <ReviewFacts
              label="Connection"
              facts={[
                ['Model', <code key="model">{model.name}</code>],
                [
                  'Application',
                  `${application.data?.display_name || application.data?.name || 'Loading…'} / ${connection.service}`,
                ],
                [
                  'Effect',
                  'Its variables, key and network access for this model are removed in a reviewed redeployment.',
                ],
              ]}
            />
            <label className="max-w-lg">
              Model name variable (optional)
              <Input
                maxLength={128}
                pattern={variablePattern}
                spellCheck={false}
                value={nameVariable}
                disabled={flow.busy || application.isPending}
                aria-describedby="model-name-variable-help"
                onChange={(event) => change({ model_variable: event.target.value })}
              />
              <span className="field-help" id="model-name-variable-help">
                Removed when its value is still {model.name} and no other model uses this service.
              </span>
            </label>
            {application.error && (
              <ResourceError
                error={application.error}
                retry={() => void application.refetch()}
                subject="this application"
              />
            )}
          </FormSection>
        ) : (
          <>
            <FormSection title="Application">
              <div className="grid min-w-0 items-start gap-4 sm:grid-cols-2 lg:grid-cols-3">
                <label>
                  Environment
                  <SelectField
                    label="Environment"
                    required
                    value={environment}
                    disabled={flow.busy}
                    onValueChange={(value) => {
                      setEnvironment(value)
                      setCursor('')
                      change({ application_id: '', service: '' })
                    }}
                    options={(environments.length
                      ? environments.map((item) => item.name)
                      : [model.environment]
                    ).map((name) => ({ value: name, label: name }))}
                  />
                </label>
                <label>
                  Application
                  <SelectField
                    label="Application"
                    required
                    value={connection.application_id}
                    disabled={flow.busy || applications.isPending}
                    onValueChange={(value) => change({ application_id: value, service: '' })}
                    options={[
                      { value: '', label: 'Choose an application' },
                      ...(applications.data?.items || [])
                        .filter((item) => item.id !== model.application_id)
                        .map((item) => ({ value: item.id, label: item.display_name || item.name })),
                    ]}
                  />
                </label>
                <label>
                  Service
                  <SelectField
                    label="Service"
                    required
                    value={services.includes(connection.service) ? connection.service : ''}
                    disabled={flow.busy || !application.data}
                    onValueChange={(value) => change({ service: value })}
                    options={[
                      { value: '', label: 'Choose a service' },
                      ...services.map((name) => ({ value: name, label: name })),
                    ]}
                  />
                </label>
              </div>
              {(cursor || applications.data?.next_cursor) && (
                <div className="flex flex-wrap gap-2">
                  <Button
                    size="sm"
                    disabled={flow.busy || !cursor}
                    onClick={() => {
                      setCursor('')
                      change({ application_id: '', service: '' })
                    }}
                  >
                    First applications
                  </Button>
                  <Button
                    size="sm"
                    disabled={flow.busy || !applications.data?.next_cursor}
                    onClick={() => {
                      setCursor(applications.data?.next_cursor || '')
                      change({ application_id: '', service: '' })
                    }}
                  >
                    Next applications
                  </Button>
                </div>
              )}
              {applications.data &&
                !cursor &&
                !applications.data.next_cursor &&
                !applications.data.items.some((item) => item.id !== model.application_id) && (
                  <p role="status">This environment has no applications to connect.</p>
                )}
              {(applications.error || application.error) && (
                <ResourceError
                  error={applications.error || application.error}
                  retry={() => {
                    void applications.refetch()
                    if (connection.application_id) void application.refetch()
                  }}
                  subject="applications in this environment"
                />
              )}
            </FormSection>
            <FormSection title="Variables">
              <div className="grid min-w-0 items-start gap-4 sm:grid-cols-2 lg:grid-cols-3">
                <label>
                  Address variable
                  <Input
                    required
                    maxLength={128}
                    pattern={variablePattern}
                    spellCheck={false}
                    value={connection.url_variable || ''}
                    disabled={flow.busy}
                    onChange={(event) => change({ url_variable: event.target.value })}
                  />
                </label>
                <label>
                  Key variable
                  <Input
                    required
                    maxLength={128}
                    pattern={variablePattern}
                    spellCheck={false}
                    value={connection.key_variable || ''}
                    disabled={flow.busy}
                    onChange={(event) => change({ key_variable: event.target.value })}
                  />
                </label>
                <label>
                  Model name variable (optional)
                  <Input
                    maxLength={128}
                    pattern={variablePattern}
                    spellCheck={false}
                    placeholder="OPENAI_MODEL"
                    value={connection.model_variable || ''}
                    disabled={flow.busy}
                    onChange={(event) => change({ model_variable: event.target.value })}
                  />
                </label>
              </div>
              <p className="field-help">
                The application must send the model name <code>{model.name}</code> in each request.
                Hakopod creates its key; you never need to copy one.
              </p>
            </FormSection>
          </>
        )}
        {flow.error && <FormError>{flow.error}</FormError>}
        <div className="form-footer">
          <Button
            disabled={flow.busy}
            onClick={() =>
              plan
                ? flow.edit()
                : void navigate({
                    to: '/models/$modelId',
                    params: { modelId: model.id },
                    search: { project: model.project, environment: model.environment },
                  })
            }
          >
            {plan ? 'Back to settings' : 'Cancel'}
          </Button>
          <Button
            type="submit"
            variant="primary"
            aria-busy={flow.busy || undefined}
            disabled={flow.busy || blocked}
          >
            {flow.busy
              ? 'Working…'
              : plan
                ? disconnect
                  ? 'Disconnect and redeploy'
                  : 'Connect and redeploy'
                : 'Review'}
          </Button>
        </div>
      </form>
    </FormPage>
  )
}
