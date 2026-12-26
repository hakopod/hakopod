import { useId, useState } from 'react'
import { useNavigate } from '@tanstack/react-router'
import { useQueryClient } from '@tanstack/react-query'
import { client, unwrap } from '../lib/client'
import {
  canManageModels,
  formatTokens,
  planBlocker,
  useModel,
  useModelCatalog,
  useReviewedPlan,
  type Model,
  type ModelPlan,
} from '../lib/models'
import { useResourceScope, useScope } from '../lib/scope'
import { FormError, FormPage, FormSection } from './form-page'
import { ModelPageState } from './model-parts'
import { ModelPlanReview } from './model-review'
import { ReviewFacts } from './operation-review'
import { ResourceEmpty, ResourceError } from './resource-card'
import { Loading } from './shared'
import { Button } from './ui/button'
import { SelectField } from './ui/select'

/** Changes the context length, or starts a stopped model again. Both redeploy the engine. */
export function ModelChange({ id }: { id: string }) {
  const query = useModel(id)
  useResourceScope(query.data)
  const { identity } = useScope()
  const model = query.data
  const title = model?.status === 'stopped' ? 'Start model' : 'Change context length'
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
          title="Changing a model requires deployment access"
          description="Ask a project administrator for access."
        />
      </ModelPageState>
    )
  return <ChangeForm model={model} title={title} />
}

function ChangeForm({ model, title }: { model: Model; title: string }) {
  const catalog = useModelCatalog()
  const navigate = useNavigate()
  const cache = useQueryClient()
  const footerNote = useId()
  const stopped = model.status === 'stopped'
  const [context, setContext] = useState(model.selection.context)
  const entry = catalog.data?.items.find((item) => item.id === model.selection.catalog_id)
  const search = { project: model.project, environment: model.environment }
  const back = () =>
    void navigate({ to: '/models/$modelId', params: { modelId: model.id }, search })
  const flow = useReviewedPlan<number, ModelPlan, Model>({
    plan: (value) =>
      unwrap(
        client.POST('/models/{id}/plan', {
          params: { path: { id: model.id } },
          body: { context: value },
        }),
      ),
    submit: ({ input, plan, key, acknowledged }) =>
      unwrap(
        client.POST('/models/{id}/deploy', {
          params: { path: { id: model.id }, header: { 'Idempotency-Key': key } },
          body: {
            context: input,
            plan_digest: plan.plan_digest,
            acknowledge_unknown_fit: acknowledged,
          },
        }),
      ),
    done: () => {
      void cache.invalidateQueries({ queryKey: ['models'] })
      void cache.invalidateQueries({ queryKey: ['model', model.id] })
      back()
    },
  })
  const { plan } = flow
  const blocker = plan ? planBlocker(plan, flow.acknowledged) : ''
  const suggested = plan?.fit.suggestion
  // This page can only change the context; other suggestions need a new deployment.
  const applicable =
    suggested?.context && !suggested.catalog_id && !suggested.quant && !suggested.accelerator
      ? suggested.context
      : undefined
  const contexts = [...new Set([...(entry?.contexts || []), model.selection.context])].sort(
    (a, b) => a - b,
  )
  const unchanged = !stopped && context === model.selection.context
  return (
    <FormPage title={plan ? `Review ${model.name}` : title} breadcrumbs={[]}>
      <form
        className="settings-task-form min-w-0"
        onSubmit={(event) => {
          event.preventDefault()
          if (!plan) void flow.review(context)
          else if (!blocker) void flow.submit()
        }}
      >
        {plan ? (
          <ModelPlanReview
            key={plan.plan_digest}
            plan={plan}
            changed={flow.changed}
            acknowledged={flow.acknowledged}
            onAcknowledge={flow.setAcknowledged}
            disabled={flow.busy}
            onSuggestion={
              applicable
                ? () => {
                    setContext(applicable)
                    void flow.review(applicable)
                  }
                : undefined
            }
          />
        ) : (
          <FormSection title={model.name}>
            <ReviewFacts
              label="Current settings"
              facts={[
                ['Model', `${model.selection.catalog_id} · ${model.selection.quant}`],
                ['Server', model.selection.node],
                model.selection.kind === 'chat' && [
                  'Current context length',
                  formatTokens(model.selection.context),
                ],
              ]}
            />
            {model.selection.kind === 'chat' && (
              <label>
                Context length
                <SelectField
                  label="Context length"
                  value={String(context)}
                  disabled={flow.busy || catalog.isPending}
                  onValueChange={(value) => setContext(Number(value))}
                  options={contexts.map((tokens) => ({
                    value: String(tokens),
                    label: formatTokens(tokens),
                  }))}
                />
                <span className="field-help">
                  A longer context reserves more memory.
                  {!stopped && ' The model restarts and cannot answer until it has loaded again.'}
                </span>
              </label>
            )}
            {catalog.error && !catalog.data && (
              <ResourceError
                error={catalog.error}
                retry={() => void catalog.refetch()}
                subject="the model catalog"
              />
            )}
          </FormSection>
        )}
        {flow.error && <FormError>{flow.error}</FormError>}
        <div className="form-footer">
          {blocker && (
            <p className="dialog-footer-note" id={footerNote}>
              {blocker}
            </p>
          )}
          <Button disabled={flow.busy} onClick={plan ? flow.edit : back}>
            {plan ? 'Back to settings' : 'Cancel'}
          </Button>
          <Button
            type="submit"
            variant="primary"
            aria-busy={flow.busy || undefined}
            aria-describedby={blocker ? footerNote : undefined}
            disabled={flow.busy || (plan ? Boolean(blocker) : unchanged)}
          >
            {plan
              ? flow.busy
                ? 'Working…'
                : stopped
                  ? `Start ${model.name}`
                  : `Redeploy ${model.name}`
              : flow.busy
                ? 'Checking fit…'
                : 'Review'}
          </Button>
        </div>
      </form>
    </FormPage>
  )
}
