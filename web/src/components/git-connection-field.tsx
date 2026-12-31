import { useScope } from '../lib/scope'
import {
  gitConnectionOptions,
  gitNames,
  useGitConnections,
  useProjectGitConnections,
  type GitProvider,
} from '../lib/git-connections'
import { ErrorState } from './shared'
import { SelectField } from './ui/select'
export function GitConnectionField({
  provider,
  value,
  onValueChange,
  builds = false,
  error,
}: {
  provider: GitProvider
  value: string
  onValueChange: (value: string) => void
  builds?: boolean
  error?: string
}) {
  const scope = useScope()
  const query = useGitConnections()
  const project = useProjectGitConnections()
  if (!(scope.identity.admin || scope.identity.can_manage_git)) {
    const items = project.data?.items.filter((item) => item.provider === provider) || []
    const selected = value || `${provider}-default`
    if (!items.length || project.error)
      return (
        <p className="field-help">
          Connection: {value || `${gitNames[provider]} default`}. An installation administrator
          connects or allows repositories for this project.
        </p>
      )
    return (
      <label>
        Repository connection
        <SelectField
          label="Repository connection"
          error={error}
          value={selected}
          onValueChange={onValueChange}
          options={[
            ...items.map((item) => ({ value: item.id, label: item.name })),
            ...(items.some((item) => item.id === selected)
              ? []
              : [
                  {
                    value: selected,
                    label: value ? `Unavailable connection · ${value}` : 'Choose a connection',
                    disabled: true,
                  },
                ]),
          ]}
        />
      </label>
    )
  }
  return (
    <div className="grid gap-2">
      <label>
        Repository connection
        <SelectField
          label="Repository connection"
          error={error}
          value={value === `${provider}-default` ? '' : value}
          onValueChange={onValueChange}
          disabled={query.isPending || Boolean(query.error)}
          options={gitConnectionOptions(query.data?.items || [], provider, value, builds)}
        />
      </label>
      {query.error ? (
        <ErrorState error={query.error} />
      ) : (
        <p className="field-help">
          This connection controls repository access.{' '}
          <a href="/settings?tab=github" target="_blank" rel="noopener noreferrer">
            Manage connections in a new tab
          </a>
        </p>
      )}
    </div>
  )
}
