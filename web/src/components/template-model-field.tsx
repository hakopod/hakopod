import { Link } from '@tanstack/react-router'
import { formatTokens, useModels, type Model } from '../lib/models'
import { agentMinimumContext, agentModelOptions } from '../lib/template-models'
import { RequestError } from './shared'
import { SelectField } from './ui/select'

/** Chooses one of the running chat models in the application's own scope. */
export function TemplateModelField({
  project,
  environment,
  ...field
}: {
  id: string
  project: string
  environment: string
  value: string
  error?: string
  onValueChange: (value: string) => void
}) {
  const models = useModels(project, environment)
  if (models.error) return <RequestError error={models.error} />
  return <ModelChoice {...field} models={models.data?.items} scope={{ project, environment }} />
}

export function ModelChoice({
  models,
  scope,
  id,
  ...field
}: {
  models?: Model[]
  scope: { project: string; environment: string }
  id: string
  value: string
  error?: string
  onValueChange: (value: string) => void
}) {
  const options = agentModelOptions(models || [])
  const usable = options.some((option) => !option.disabled)
  return (
    <>
      <SelectField
        {...field}
        id={id}
        label="Hakopod model"
        aria-describedby="template-help-model-name"
        required
        disabled={!usable}
        options={[
          { value: '', label: models ? 'Choose a model' : 'Loading models', disabled: true },
          ...options,
        ]}
      />
      {models && !usable && (
        <span className="field-help">
          {options.length
            ? `Agents need a context of at least ${formatTokens(agentMinimumContext)}. Raise it on the model's page, or `
            : 'This environment has no running chat model. '}
          <Link to="/models" search={scope}>
            {options.length ? 'choose another model' : 'Deploy one first'}
          </Link>
          .
        </span>
      )}
    </>
  )
}
