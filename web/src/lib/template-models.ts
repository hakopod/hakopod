import { formatTokens, type Model } from './models'

// The server checks the same limit: RakazoMinimumContext in internal/spec.
export const agentMinimumContext = 16384

export function agentModelOptions(models: readonly Model[]) {
  return models
    .filter((model) => model.desired === 'running' && model.selection.kind === 'chat')
    .map((model) => ({
      value: model.name,
      label: `${model.name} · ${formatTokens(model.selection.context)}`,
      disabled: model.selection.context < agentMinimumContext,
    }))
}
