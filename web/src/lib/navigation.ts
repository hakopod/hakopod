export type ParentNavigation = {
  to: string
  label: string
  search?: Record<string, string>
}

export function parentNavigation(
  pathname: string,
  search: Record<string, unknown> = {},
  deploymentApplication?: string,
  scope?: { project: string; environment: string },
): ParentNavigation | null {
  const parts = pathname.split('/').filter(Boolean)
  const applications: ParentNavigation = scope?.project
    ? {
        to: `/projects/${encodeURIComponent(scope.project)}`,
        label: 'Back to applications',
        search: scope.environment ? { environment: scope.environment } : {},
      }
    : { to: '/', label: 'Back to projects' }
  const service = typeof search.service === 'string' ? search.service : ''
  const application = (id: string, tab: string, includeService = false): ParentNavigation => ({
    to: `/applications/${id}`,
    label: includeService && service ? 'Back to service' : 'Back to application',
    search: { tab, ...(includeService && service ? { service } : {}) },
  })
  if (parts[0] === 'alarms' && parts[1])
    return {
      to: '/alarms',
      label: 'Back to alarms',
      search: Object.fromEntries(
        ['project', 'environment', 'application_id'].flatMap((key) =>
          typeof search[key] === 'string' ? [[key, search[key] as string]] : [],
        ),
      ),
    }
  if (parts[0] === 'projects') return { to: '/', label: 'Back to projects' }
  if (parts[0] === 'workspaces' && parts[1] && parts[2])
    return { to: `/workspaces/${parts[1]}`, label: 'Back to workspace' }
  if (parts[0] === 'applications' && parts[1]) {
    if (['new', 'import', 'migrate'].includes(parts[1])) return applications
    if (parts[2]) {
      if (parts[2] === 'source') return application(parts[1], 'source')
      const tab = ['domains', 'certificates'].includes(parts[2])
        ? service
          ? 'network'
          : 'networking'
        : service
          ? parts[2] === 'environment'
            ? 'environment'
            : 'settings'
          : 'configuration'
      return application(parts[1], tab, true)
    }
    return service ? application(parts[1], 'services') : applications
  }
  if (parts[0] === 'deployments' && parts[1])
    return deploymentApplication
      ? application(encodeURIComponent(deploymentApplication), 'deployments')
      : applications
  if (parts[0] === 'builds' && parts[1]) {
    if (parts[2] === 'edit') return { to: `/builds/${parts[1]}`, label: 'Back to build' }
    if (parts[1] === 'new' && typeof search.application === 'string' && search.application)
      return application(encodeURIComponent(search.application), 'source')
    return { to: '/builds', label: 'Back to builds' }
  }
  if (parts[0] === 'databases' && parts[1]) {
    const databaseScope: Record<string, string> = scope?.project
      ? { project: scope.project, environment: scope.environment }
      : {}
    if (parts[1] === 'external')
      return parts[3] && parts[2] !== 'new'
        ? {
            to: `/databases/external/${parts[2]}`,
            label: 'Back to connection',
            search: databaseScope,
          }
        : { to: '/databases', label: 'Back to databases', search: databaseScope }
    return parts[2]
      ? { to: `/databases/${parts[1]}`, label: 'Back to database', search: databaseScope }
      : { to: '/databases', label: 'Back to databases', search: databaseScope }
  }
  if (parts[0] === 'models' && parts[1]) {
    const modelScope: Record<string, string> = scope?.project
      ? { project: scope.project, environment: scope.environment }
      : {}
    if (parts[2]) return { to: `/models/${parts[1]}`, label: 'Back to model', search: modelScope }
    return parts[1] === 'new' || parts[1] === 'hugging-face'
      ? { to: '/models/catalog', label: 'Back to model catalog', search: modelScope }
      : { to: '/models', label: 'Back to models', search: modelScope }
  }
  if (parts[0] === 'checks' && parts[1]) {
    const checkScope: Record<string, string> = scope?.project
      ? { project: scope.project, environment: scope.environment }
      : {}
    if (parts[1] === 'status-pages')
      return {
        to: '/checks',
        label: 'Back to status pages',
        search: { ...checkScope, tab: 'status-pages' },
      }
    return parts[2]
      ? { to: `/checks/${parts[1]}`, label: 'Back to site check', search: checkScope }
      : { to: '/checks', label: 'Back to site checks', search: checkScope }
  }
  if (parts[0] === 'platforms' && parts[1]) {
    const platformScope: Record<string, string> = scope?.project
      ? { project: scope.project, environment: scope.environment }
      : {}
    return parts[1] !== 'new' && parts[2]
      ? {
          to: `/platforms/${parts[1]}`,
          label: 'Back to platform',
          search: {
            ...platformScope,
            tab: ['backup', 'restore'].includes(parts[2]) ? 'recovery' : 'configuration',
          },
        }
      : { to: '/platforms', label: 'Back to platforms', search: platformScope }
  }
  if (parts[0] === 'backups' && parts[1]) {
    const tab = ['destinations', 'schedules', 'artifacts'].includes(parts[1]) ? parts[1] : 'jobs'
    return { to: '/backups', search: { tab }, label: 'Back to backups' }
  }
  if (parts[0] === 'infrastructure' && parts[1])
    return {
      to: '/infrastructure',
      search: { tab: parts[1] === 'registries' ? 'registries' : 'nodes' },
      label: 'Back to infrastructure',
    }
  if (parts[0] === 'settings' && parts[1]) {
    if (parts[1] === 'git')
      return { to: '/settings', search: { tab: 'github' }, label: 'Back to Git providers' }
    const tab =
      {
        'login-providers': 'login-providers',
        smtp: 'smtp',
        edge: 'edge',
        vpn: 'vpn',
        keys: 'keys',
        roles: 'teams',
        'secret-providers': 'secret-providers',
        'dns-providers': 'dns-providers',
        integrations: parts[2] === 'slack' ? 'integrations' : 'github',
        'host-access': 'users',
      }[parts[1]] || 'account'
    return { to: '/settings', search: { tab }, label: 'Back to settings' }
  }
  if (parts[0] === 'networks' && parts[1])
    return parts[2] === 'connect'
      ? { to: `/networks/${parts[1]}`, label: 'Back to network' }
      : { to: '/networks', label: 'Back to networks' }
  if (
    parts[0] === 'templates' &&
    parts[1] === 'managed-actions' &&
    typeof search.application === 'string' &&
    search.application
  ) {
    const runner = typeof search.runner === 'string' ? search.runner : ''
    return {
      to: `/applications/${encodeURIComponent(search.application)}`,
      label: runner ? 'Back to service' : 'Back to application',
      search: { tab: 'overview', ...(runner ? { service: runner } : {}) },
    }
  }
  if (parts[0] === 'templates' && parts[1])
    return {
      to: '/templates',
      label: 'Back to catalog',
      search: Object.fromEntries(
        ['q', 'category'].flatMap((key) =>
          typeof search[key] === 'string' ? [[key, search[key]]] : [],
        ),
      ),
    }
  if (parts[0] === 'login' && parts[1]) return { to: '/', label: 'Back to workspace' }
  return null
}

// Resource editing routes share the loaded application's scope with the shell.
// Until that query resolves, callers must not substitute a browser preference.
export function resourceApplicationID(
  pathname: string,
  search: Record<string, unknown>,
  deploymentApplication?: string,
) {
  const path = /^\/applications\/([^/]+)/.exec(pathname)?.[1]
  if (path && !['new', 'import', 'migrate'].includes(path)) return path
  if (
    (pathname === '/builds/new' || /^\/templates(?:\/|$)/.test(pathname)) &&
    typeof search.application === 'string' &&
    search.application
  )
    return search.application
  return deploymentApplication
}
