import { useId } from 'react'
import { Link } from '@tanstack/react-router'
import { useQueryClient } from '@tanstack/react-query'
import { client, unwrap } from '../lib/client'
import {
  useModelGateway,
  useReviewedPlan,
  type ModelGateway,
  type ModelGatewayPlan,
} from '../lib/models'
import { useScope } from '../lib/scope'
import { timestamp } from '../lib/api'
import { FormError, FormPage, FormSection } from './form-page'
import { ModelPageState } from './model-parts'
import { ModelEffects, ReviewChanges, ReviewRegion } from './model-review'
import { CopyValue, ReviewFacts, ReviewNotice } from './operation-review'
import { ResourceEmpty, ResourceError, StaleNotice } from './resource-card'
import { Loading, Status } from './shared'
import { Button } from './ui/button'

const title = 'Model gateway'

export function ModelGatewaySettings() {
  const { identity, project, environment } = useScope()
  const query = useModelGateway(identity.admin)
  if (!identity.admin)
    return (
      <ModelPageState title={title}>
        <ResourceEmpty
          icon="lock"
          title="Gateway settings need an installation administrator"
          description="Models and access keys are managed from each model."
        />
      </ModelPageState>
    )
  if (query.isPending)
    return (
      <ModelPageState title={title}>
        <Loading />
      </ModelPageState>
    )
  if (!query.data)
    return (
      <ModelPageState title={title}>
        <ResourceError
          error={query.error}
          retry={() => void query.refetch()}
          subject="the model gateway"
        />
      </ModelPageState>
    )
  if (query.data.status === 'absent')
    return (
      <ModelPageState title={title}>
        <ResourceEmpty
          icon="network"
          title="The gateway is not running"
          description="It is created with the first model."
          action={
            <Button asChild>
              <Link to="/models/catalog" search={{ project, environment }}>
                Browse models
              </Link>
            </Button>
          }
        />
      </ModelPageState>
    )
  return (
    <GatewayForm
      gateway={query.data}
      stale={
        query.error && (
          <StaleNotice updatedAt={query.dataUpdatedAt} retry={() => void query.refetch()} />
        )
      }
    />
  )
}

function GatewayForm({ gateway, stale }: { gateway: ModelGateway; stale: React.ReactNode }) {
  const cache = useQueryClient()
  const footerNote = useId()
  const flow = useReviewedPlan<boolean, ModelGatewayPlan, ModelGateway>({
    plan: (value) => unwrap(client.POST('/model-gateway/plan', { body: { public: value } })),
    submit: ({ input, plan, key }) =>
      unwrap(
        client.POST('/model-gateway/deploy', {
          params: { header: { 'Idempotency-Key': key } },
          body: { public: input, plan_digest: plan.plan_digest },
        }),
      ),
    done: (next) => {
      cache.setQueryData(['model-gateway'], next)
      void cache.invalidateQueries({ queryKey: ['model-gateway'] })
      void cache.invalidateQueries({ queryKey: ['model'] })
      flow.edit()
    },
  })
  const { plan } = flow
  const blocked = Boolean(plan?.public && !flow.acknowledged)
  return (
    <FormPage title={plan ? 'Review model gateway' : title} breadcrumbs={[]}>
      {stale}
      <form
        className="settings-task-form min-w-0"
        onSubmit={(event) => {
          event.preventDefault()
          if (plan && !blocked) void flow.submit()
        }}
      >
        {plan ? (
          <ReviewRegion key={plan.plan_digest} changed={flow.changed}>
            <GatewayExposure
              plan={plan}
              hostname={gateway.hostname}
              acknowledged={flow.acknowledged}
              onAcknowledge={flow.setAcknowledged}
              disabled={flow.busy}
            />
            <ModelEffects effects={plan.effects} />
            <ReviewChanges
              title="Gateway configuration"
              changes={plan.changes}
              warnings={plan.warnings}
            />
          </ReviewRegion>
        ) : (
          <>
            <FormSection title="Status">
              {gateway.status === 'error' && (
                <ReviewNotice
                  tone="danger"
                  title={gateway.message || 'The model gateway is not answering.'}
                >
                  Models cannot be reached until it recovers. Check its application logs.
                </ReviewNotice>
              )}
              <ReviewFacts
                label="Gateway"
                facts={[
                  [
                    'State',
                    <span key="status" className="flex flex-wrap items-center gap-2" role="status">
                      <Status value={gateway.status} small />
                      {gateway.observed_at && (
                        <span className="text-muted-foreground">
                          Observed {timestamp(gateway.observed_at)}
                        </span>
                      )}
                    </span>,
                  ],
                  gateway.status !== 'error' && gateway.message && ['Message', gateway.message],
                  ['Version', gateway.version],
                  [
                    'Private address',
                    <span key="internal" className="flex flex-wrap items-center gap-1">
                      <code>{gateway.internal_url}</code>
                      <CopyValue value={gateway.internal_url} what="private address" />
                    </span>,
                  ],
                  gateway.application_id && [
                    'Application',
                    <Link
                      key="application"
                      className="model-text-link"
                      to="/applications/$applicationId"
                      params={{ applicationId: gateway.application_id }}
                      search={{ inspect: 'gateway', itab: 'logs' }}
                    >
                      Gateway logs
                    </Link>,
                  ],
                ]}
              />
            </FormSection>
            <FormSection title="Public access">
              <ReviewFacts
                label="Public access"
                facts={[
                  ['Reachable from the internet', gateway.public ? 'Yes' : 'No'],
                  [
                    'Hostname',
                    gateway.hostname ? (
                      <code>{gateway.hostname}</code>
                    ) : (
                      'Not available. Set an application domain for this installation first.'
                    ),
                  ],
                  gateway.public &&
                    gateway.public_url && [
                      'Public address',
                      <span key="public" className="flex flex-wrap items-center gap-1">
                        <code>{gateway.public_url}</code>
                        <CopyValue value={gateway.public_url} what="public address" />
                      </span>,
                    ],
                ]}
              />
              <div>
                <Button
                  disabled={
                    flow.busy ||
                    gateway.status === 'deploying' ||
                    (!gateway.public && !gateway.hostname)
                  }
                  aria-busy={flow.busy || undefined}
                  onClick={() => void flow.review(!gateway.public)}
                >
                  {flow.busy
                    ? 'Reviewing…'
                    : gateway.public
                      ? 'Turn off public access'
                      : 'Turn on public access'}
                </Button>
              </div>
            </FormSection>
          </>
        )}
        {flow.error && <FormError>{flow.error}</FormError>}
        {plan && (
          <div className="form-footer">
            {blocked && (
              <p className="dialog-footer-note" id={footerNote}>
                Confirm the public address above.
              </p>
            )}
            <Button disabled={flow.busy} onClick={flow.edit}>
              Back to settings
            </Button>
            <Button
              type="submit"
              variant="primary"
              aria-busy={flow.busy || undefined}
              aria-describedby={blocked ? footerNote : undefined}
              disabled={flow.busy || blocked}
            >
              {flow.busy
                ? 'Working…'
                : plan.public
                  ? 'Turn on public access'
                  : 'Turn off public access'}
            </Button>
          </div>
        )}
      </form>
    </FormPage>
  )
}

export function GatewayExposure({
  plan,
  hostname,
  acknowledged,
  onAcknowledge,
  disabled,
}: {
  plan: Pick<ModelGatewayPlan, 'public'>
  hostname?: string
  acknowledged: boolean
  onAcknowledge: (value: boolean) => void
  disabled?: boolean
}) {
  const host = hostname || 'the gateway’s public hostname'
  if (!plan.public)
    return (
      <ReviewNotice title={`${host} stops answering from the internet`}>
        Connected applications keep working through the private address. Anything outside this
        installation that uses the public address stops working.
      </ReviewNotice>
    )
  return (
    <FormSection title="What becomes public">
      <ReviewNotice
        tone="warn"
        title={`Anyone on the internet will be able to reach https://${host}`}
      >
        <ul className="mb-2 grid list-disc gap-1 pl-4">
          {['/v1/chat/completions', '/v1/completions', '/v1/embeddings', '/v1/models'].map(
            (path) => (
              <li key={path}>
                <code>{path}</code>
              </li>
            ),
          )}
        </ul>
        <p>
          This applies to every model in this installation. Requests without a valid key are
          refused. Any valid key can list the names of all models.
        </p>
      </ReviewNotice>
      <label className="review-option">
        <input
          type="checkbox"
          checked={acknowledged}
          disabled={disabled}
          onChange={(event) => onAcknowledge(event.target.checked)}
        />
        <span>Make {host} reachable from the internet</span>
      </label>
    </FormSection>
  )
}
