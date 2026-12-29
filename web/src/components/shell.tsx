import { useDatabase } from '../lib/databases'
import { useModel } from '../lib/models'
import { useSiteCheck, useStatusPage } from '../lib/site-checks'
import { useManagedPlatform } from '../lib/managed-platforms'
import AccountSettings from './account-settings'
import { Brand, brandLabel } from './brand'
import { useEditionFeatures } from '../lib/dashboard-edition'
import {
  dashboardEdition,
  EditionControls,
  EditionGate,
  useEditionAuth,
} from '../lib/dashboard-edition'
import { InstallationUpdateNotice } from './installation'
import { SecurityBanner } from './security-banner'
import { lazy, Suspense, useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { Link, useNavigate, useLocation } from '@tanstack/react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Brackets } from '@hakopod/hatch-ui/components/brackets'
import { Menu, MenuItem, MenuSeparator } from '@hakopod/hatch-ui/components/dropdown-menu'
import { SettingsLayout } from '@hakopod/hatch-ui/blocks/settings-layout'
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
  SheetDescription,
  SheetBody,
} from '@hakopod/hatch-ui/components/sheet'
import { useLicense } from '../lib/license'
import { APIError, message } from '../lib/api'
import { client, unwrap } from '../lib/client'
import type { Identity } from '../lib/types'
import { ScopeContext, canAccess, canCreateEnvironment, resolveWorkspaceScope } from '../lib/scope'
import { resolveProjectRouteScope, useProjects } from '../lib/projects'
import { useTheme } from '../lib/appearance'
import { useActiveSection } from '../lib/use-active-section'
import { resourceApplicationID } from '../lib/navigation'
import { Avatar } from './avatar'
import { Logo, Icon } from './icons'
import { Button } from './ui/button'
import { Dialog } from './ui/dialog'
import { SelectField } from './ui/select'
import { Tooltip } from './ui/surfaces'
import { ParentBackLink } from './parent-navigation'
import { Bot, ChevronLeft, ChevronRight } from 'lucide-react'
import { Copy, Empty, ErrorState, Loading, Note, RequestError } from './shared'
import { AuthScreen } from './auth-screen'
import { NotificationButton } from './notification-button'
import { useAgentApprovals } from '../lib/agent-policies'

const CommandPalette = lazy(() => import('./command-palette'))
const ProjectWizard = lazy(() => import('./project-wizard'))
const ProjectEnvironment = lazy(() => import('./project-environment'))
const WorkspaceGuidance = lazy(() => import('./workspace-guidance'))
const AppearanceSettings = lazy(() =>
  import('./appearance-settings').then((module) => ({ default: module.AppearanceSettings })),
)

function revealNavigationItem(nav: HTMLElement, item: HTMLElement) {
  const bounds = nav.getBoundingClientRect()
  const rect = item.getBoundingClientRect()
  if (rect.left < bounds.left + 4) nav.scrollLeft -= bounds.left + 4 - rect.left
  if (rect.right > bounds.right - 4) nav.scrollLeft += rect.right - bounds.right + 4
}

export function DashboardShell({ children }: { children: ReactNode }) {
  useEditionAuth()
  const [mounted, setMounted] = useState(false)
  const [resetError, setResetError] = useState('')
  const [theme, setTheme] = useTheme()
  useEffect(() => setMounted(true), [])
  const identity = useQuery({
    queryKey: ['me'],
    queryFn: ({ signal }) => unwrap(client.GET('/me', { signal })),
    enabled: mounted,
    retry: false,
    staleTime: 30000,
  })
  const queryClient = useQueryClient()
  useEffect(() => {
    if (identity.data?.credential_type !== 'browser') return
    const destination = sessionStorage.getItem('hakopod-auth-return')
    if (dashboardEdition.authReturn(destination)) {
      sessionStorage.removeItem('hakopod-auth-return')
      if (destination !== window.location.pathname + window.location.search)
        window.location.assign(destination!)
    }
  }, [identity.data?.credential_type])
  const toggleTheme = () => setTheme(theme === 'dark' ? 'light' : 'dark')
  const emailVerificationRequired =
    identity.error instanceof APIError && identity.error.code === 'email_verification_required'
  async function resetSession() {
    setResetError('')
    try {
      const response = await fetch('/session', { method: 'DELETE' })
      if (!response.ok) throw new Error('The session could not be cleared. Try again.')
      queryClient.clear()
      void identity.refetch()
    } catch (error) {
      setResetError(message(error))
    }
  }
  if (!mounted || identity.isPending)
    return (
      <div className="hako-connection-page">
        <Logo size={32} />
        <h1>Connecting to your workspace</h1>
        <Loading rows={3} />
      </div>
    )
  if (identity.error instanceof APIError && identity.error.status === 409)
    return (
      <div className="hako-connection-page">
        <h1>Session context changed</h1>
        <p>{message(identity.error)}</p>
        <Button variant="primary" onClick={() => window.location.reload()}>
          Reload page
        </Button>
      </div>
    )
  if (
    emailVerificationRequired &&
    !['/login/forgot', '/login/reset', '/login/verify'].includes(window.location.pathname)
  )
    return (
      <div className="hako-connection-page">
        <Logo size={32} />
        <h1>Verify your email</h1>
        <p>
          You are signed in. Verify your email before opening your workspace. Password recovery
          sends a link to your inbox and lets you choose a new password.
        </p>
        <Button variant="primary" asChild>
          <a href="/login/forgot">Recover access</a>
        </Button>
        <Button
          variant="outline"
          disabled={identity.isFetching}
          onClick={() => void identity.refetch()}
        >
          {identity.isFetching ? 'Checking…' : 'Check verification'}
        </Button>
        {resetError && <RequestError error={resetError} />}
        <Button variant="ghost" onClick={() => void resetSession()}>
          Sign out
        </Button>
      </div>
    )
  if (
    identity.error &&
    !emailVerificationRequired &&
    !(identity.error instanceof APIError && identity.error.status === 401)
  )
    return (
      <div className="hako-connection-page">
        <Logo size={32} />
        <h1>Reconnect to Hakopod</h1>
        <p>The console couldn’t reach the management API.</p>
        <ErrorState error={identity.error} retry={() => void identity.refetch()} />
        {resetError && <RequestError error={resetError} />}
        <Button variant="outline" onClick={() => void resetSession()}>
          Sign in again
        </Button>
      </div>
    )
  if (!identity.data || identity.data.credential_type !== 'browser')
    return (
      <AuthScreen
        inviteToken={
          window.location.pathname === '/login/invite'
            ? new URLSearchParams(window.location.search).get('token') || ''
            : ''
        }
        onSuccess={() => {
          const destination = sessionStorage.getItem('hakopod-auth-return')
          sessionStorage.removeItem('hakopod-auth-return')
          if (dashboardEdition.authReturn(destination)) window.location.assign(destination!)
          else {
            void queryClient.invalidateQueries({ queryKey: ['me'] })
            void queryClient.invalidateQueries({ queryKey: ['auth-status'] })
          }
        }}
        toggleTheme={toggleTheme}
        theme={theme}
      />
    )
  return (
    <Workspace identity={identity.data} theme={theme} toggleTheme={toggleTheme}>
      {children}
    </Workspace>
  )
}

function Workspace({
  identity,
  children,
  theme,
  toggleTheme,
}: {
  identity: Identity
  children: ReactNode
  theme: string
  toggleTheme: () => void
}) {
  const features = useEditionFeatures()
  const location = useLocation()
  const projects = useProjects()
  // Share detail caches so a deep link never inherits another project's navigation.
  const deploymentId = /^\/deployments\/([^/]+)$/.exec(location.pathname)?.[1]
  const deployment = useQuery({
    queryKey: ['deployment', deploymentId],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/deployments/{id}', { signal, params: { path: { id: deploymentId! } } })),
    enabled: Boolean(deploymentId),
    select: (item) => item.application_id,
    staleTime: 5000,
    gcTime: 0,
  })
  const databasePath = /^\/databases\/([a-f0-9]{32})(?:\/|$)/.exec(location.pathname)?.[1]
  const database = useDatabase(databasePath)
  const platformPath = /^\/platforms\/([a-f0-9]{32})(?:\/|$)/.exec(location.pathname)?.[1] || ''
  const platform = useManagedPlatform(platformPath)
  const modelPath = /^\/models\/([a-f0-9]{32})(?:\/|$)/.exec(location.pathname)?.[1]
  const model = useModel(modelPath)
  const statusPagePath = /^\/checks\/status-pages\/(?!new$)([^/]+)$/.exec(location.pathname)?.[1]
  const statusPage = useStatusPage(statusPagePath)
  const checkPath = /^\/checks\/(?!new$|status-pages(?:\/|$))([^/]+)/.exec(location.pathname)?.[1]
  const check = useSiteCheck(checkPath)
  const buildPath = /^\/builds\/([^/]+)/.exec(location.pathname)?.[1]
  const buildId = buildPath && buildPath !== 'new' ? buildPath : undefined
  const build = useQuery({
    queryKey: ['build', buildId],
    queryFn: ({ signal }) =>
      unwrap(client.GET('/builds/{id}', { signal, params: { path: { id: buildId! } } })),
    enabled: Boolean(buildId),
    select: (item) => ({ project: item.project, environment: item.environment }),
    staleTime: 5000,
    gcTime: 0,
  })
  const applicationId = resourceApplicationID(location.pathname, location.search, deployment.data)
  const resource = useQuery({
    queryKey: ['application', applicationId],
    queryFn: ({ signal }) =>
      unwrap(
        client.GET('/applications/{id}', { signal, params: { path: { id: applicationId! } } }),
      ),
    enabled: Boolean(applicationId),
    select: (item) => ({ project: item.project, environment: item.environment }),
    staleTime: 5000,
    gcTime: 0,
  })
  const [selected, setSelected] = useState(() => {
    try {
      const saved = JSON.parse(sessionStorage.getItem('hakopod-scope') || '{}')
      return {
        project: typeof saved.project === 'string' ? saved.project : '',
        environment: typeof saved.environment === 'string' ? saved.environment : '',
      }
    } catch {
      return { project: '', environment: '' }
    }
  })
  const syncScope = useCallback((project: string, environment: string) => {
    setSelected((current) =>
      current.project === project && current.environment === environment
        ? current
        : { project, environment },
    )
    try {
      sessionStorage.setItem('hakopod-scope', JSON.stringify({ project, environment }))
    } catch {}
  }, [])
  const [projectOpen, setProjectOpen] = useState(false)
  const [environmentOpen, setEnvironmentOpen] = useState(false)
  const [mobileOpen, setMobileOpen] = useState(false)
  // Cloud rail: 'auto' collapses at <=1100px; an explicit choice is remembered.
  const [sidebarChoice, setSidebarChoice] = useState<'auto' | 'collapsed' | 'expanded'>('auto')
  const [sidebarNarrow, setSidebarNarrow] = useState(false)
  useEffect(() => {
    try {
      const saved = localStorage.getItem('hakopod-sidebar')
      if (saved === 'collapsed' || saved === 'expanded') setSidebarChoice(saved)
    } catch {}
    const narrow = window.matchMedia('(max-width: 1100px)')
    const sync = () => setSidebarNarrow(narrow.matches)
    sync()
    narrow.addEventListener('change', sync)
    return () => narrow.removeEventListener('change', sync)
  }, [])
  const sidebarCollapsed =
    sidebarChoice === 'collapsed' || (sidebarChoice === 'auto' && sidebarNarrow)
  const toggleSidebar = () => {
    const next = sidebarCollapsed ? 'expanded' : 'collapsed'
    // Matching the viewport default stores 'auto' so auto-collapse keeps working.
    const choice = (next === 'collapsed') === sidebarNarrow ? 'auto' : next
    setSidebarChoice(choice)
    try {
      if (choice === 'auto') localStorage.removeItem('hakopod-sidebar')
      else localStorage.setItem('hakopod-sidebar', choice)
    } catch {}
  }
  const [commandOpen, setCommandOpen] = useState(false)
  const [preferencesOpen, setPreferencesOpen] = useState(false)
  const [assistantOpen, setAssistantOpen] = useState(false)
  const navigationTrigger = useRef<HTMLButtonElement>(null)
  const desktopNavigation = useRef<HTMLElement>(null)
  useEffect(() => {
    const nav = desktopNavigation.current
    if (!nav) return
    const revealActive = () => {
      const active = nav.querySelector<HTMLElement>('[data-active]')
      if (!active) return
      revealNavigationItem(nav, active)
    }
    const resize = new ResizeObserver(revealActive)
    const observeLinks = () => {
      resize.disconnect()
      resize.observe(nav)
      nav.querySelectorAll('a').forEach((link) => resize.observe(link))
      revealActive()
    }
    const changes = new MutationObserver(observeLinks)
    changes.observe(nav, { childList: true, subtree: true })
    observeLinks()
    return () => {
      resize.disconnect()
      changes.disconnect()
    }
  }, [location.pathname])
  const accountTrigger = useRef<HTMLButtonElement>(null)
  const environmentTrigger = useRef<HTMLButtonElement>(null)
  const [sessionError, setSessionError] = useState('')
  const license = useLicense()
  useEffect(() => {
    const key = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        if (!commandOpen && document.querySelector('[role="dialog"]')) return
        setCommandOpen((open) => !open)
      }
    }
    const desktop = window.matchMedia('(min-width: 1280px)')
    const onResize = () => {
      if (desktop.matches) setMobileOpen(false)
    }
    window.addEventListener('keydown', key)
    desktop.addEventListener('change', onResize)
    return () => {
      window.removeEventListener('keydown', key)
      desktop.removeEventListener('change', onResize)
    }
  }, [commandOpen])
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const preferredScope = resolveWorkspaceScope(projects.data?.items, {
    project: identity.project || selected.project,
    environment: identity.environment || selected.environment,
  })
  const overview = location.pathname === '/'
  const projectPath = /^\/projects\/([^/]+)\/?$/.exec(location.pathname)
  let routeProject = ''
  try {
    routeProject = projectPath ? decodeURIComponent(projectPath[1]) : ''
  } catch {}
  const scopedListPage = /^\/(?:databases(?:\/(?:new|import))?|platforms(?:\/new(?:\/[^/]+)?)?|models(?:\/(?:new|catalog))?|checks(?:\/(?:new|status-pages\/new))?)$/.test(location.pathname)
  const routeScope = (scopedListPage || location.pathname === '/settings/keys/new')
    ? resolveProjectRouteScope(
        projects.data?.items,
        typeof location.search.project === 'string' ? location.search.project : '',
        location.search.environment,
      )
    : projectPath
      ? resolveProjectRouteScope(projects.data?.items, routeProject, location.search.environment)
      : undefined
  const resourcePage = Boolean(applicationId || deploymentId || buildId || databasePath || platformPath || modelPath || checkPath || statusPagePath)
  const resourceData = checkPath
    ? check.isError
      ? undefined
      : check.data?.check
    : statusPagePath
    ? statusPage.isError
      ? undefined
      : statusPage.data
    : modelPath
    ? model.isError
      ? undefined
      : model.data
    : platformPath
    ? platform.isError
      ? undefined
      : platform.data
    : databasePath
    ? database.isError
      ? undefined
      : database.data
    : buildId
      ? build.isError
        ? undefined
        : build.data
      : resource.isError
        ? undefined
        : resource.data
  const resourceScope = resourcePage
    ? resolveProjectRouteScope(
        projects.data?.items,
        resourceData?.project || '',
        resourceData?.environment,
      )
    : undefined
  const { project: currentProject, environment } = overview
    ? { project: undefined, environment: '' }
    : routeScope || resourceScope || preferredScope
  const project = currentProject?.name || ''
  const createEnvironmentAllowed = canCreateEnvironment(identity, project)
  const can = (permission: string) => canAccess(identity, project, permission)
  const changeScope = (next: { project: string; environment: string }) => {
    syncScope(next.project, next.environment)
    void navigate({
      to: '/projects/$project',
      params: { project: next.project },
      search: { environment: next.environment },
    })
    setMobileOpen(false)
  }
  const scopedNavigation = dashboardEdition.scopedNavigation(location.pathname)
  const navigation = [
    {
      to: !scopedNavigation
        ? dashboardEdition.home
        : project
          ? `/projects/${encodeURIComponent(project)}`
          : '/',
      search: project && environment ? { environment } : undefined,
      icon: 'grid',
      label: !scopedNavigation ? 'Workspaces' : project ? 'Applications' : 'Projects',
    },
    { to: '/templates', icon: 'box', label: 'Catalog' },
    { to: '/builds', icon: 'branch', label: 'Builds' },
    { to: '/databases', search: { project, environment }, icon: 'database', label: 'Databases' },
    { to: '/models', search: { project, environment }, icon: 'cpu', label: 'Models' },
    { to: '/networks', icon: 'network', label: 'Networks' },
    { to: '/requests', icon: 'activity', label: 'Requests' },
    { to: '/checks', search: { project, environment }, icon: 'check', label: 'Site checks' },
    { to: '/infrastructure', icon: 'server', label: 'Infrastructure' },
    ...(identity.admin ? [{ to: '/approvals', icon: 'shield', label: 'Approvals' }] : []),
    ...(identity.can_manage_backups || identity.admin
      ? [{ to: '/backups', icon: 'archive', label: 'Backups' }]
      : []),
    { to: '/settings', icon: 'settings', label: 'Settings' },
  ]
  const isActive = (to: string) =>
    to === '/' || to.startsWith('/projects/')
      ? location.pathname === '/' ||
        /^\/(projects|applications|deployments)(\/|$)/.test(location.pathname)
      : location.pathname === to || location.pathname.startsWith(to + '/') ||
        to === '/databases' && /^\/platforms(?:\/|$)/.test(location.pathname)
  const accountRole = dashboardEdition.cloud
    ? 'Cloud account'
    : identity.owner
      ? 'Super admin'
      : identity.admin
        ? 'Installation administrator'
        : 'Scoped project access'
  const signOut = async () => {
    setSessionError('')
    try {
      const response = await fetch('/session', { method: 'DELETE' })
      if (!response.ok) throw new Error('Sign-out failed. Try again.')
      queryClient.clear()
      window.location.assign('/')
    } catch (error) {
      setSessionError(message(error))
    }
  }
  const links = (mobile = false) =>
    navigation
      .filter(
        ({ to }) =>
          dashboardEdition.navigation(to, features) &&
          (scopedNavigation || to === dashboardEdition.home || to === '/settings'),
      )
      .map(({ to, search, icon, label }) => (
        <Link
          key={to}
          to={to}
          search={search}
          className="hako-nav-link interactive"
          aria-label={label}
          title={label}
          data-active={isActive(to) || undefined}
          aria-current={isActive(to) ? 'page' : undefined}
          onClick={() => setMobileOpen(false)}
        >
          {mobile && <Icon name={icon} size={18} />}
          <span>{label}</span>
          {to === '/approvals' && <PendingApprovals />}
          {dashboardEdition.cloud && <Brackets />}
        </Link>
      ))
  return (
    <ScopeContext.Provider value={{ project, environment, identity, can, syncScope }}>
      <a href="#main-content" className="skip-link">
        Skip to main content
      </a>
      <div className="hako-shell" data-sidebar-collapsed={sidebarCollapsed || undefined}>
        {dashboardEdition.cloud && (
          <aside className="hako-cloud-sidebar" aria-label="Workspace navigation">
            <div className="hako-cloud-sidebar-brand">
              <Button variant="ghost" size="icon" aria-label={sidebarCollapsed ? 'Expand sidebar' : 'Collapse sidebar'} aria-expanded={!sidebarCollapsed} aria-controls="cloud-sidebar-navigation" onClick={toggleSidebar}>
                {sidebarCollapsed ? <ChevronRight size={16} /> : <ChevronLeft size={16} />}
              </Button>
              <Link to={dashboardEdition.home} aria-label="Hakopod workspaces">
                {sidebarCollapsed ? <Logo size={24} /> : <Brand />}
              </Link>
            </div>
            <nav id="cloud-sidebar-navigation" aria-label="Cloud main navigation">{links(true)}</nav>
            <div className="hako-cloud-sidebar-bottom">
              <Button variant="ghost" onClick={toggleTheme}>{theme === 'dark' ? 'Light theme' : 'Dark theme'}</Button>
              <Button variant="ghost" onClick={() => setPreferencesOpen(true)}>Appearance</Button>
            </div>
          </aside>
        )}
        <header className="hako-global-header">
          <div className="hako-brand-group">
            <ParentBackLink />
            <Button
              variant="ghost"
              size="icon"
              className="hako-mobile-toggle"
              ref={navigationTrigger}
              aria-label="Open navigation"
              aria-controls="workspace-navigation"
              aria-expanded={mobileOpen}
              onClick={() => setMobileOpen(true)}
            >
              {dashboardEdition.cloud ? <ChevronRight size={16} /> : <Icon name="menu" />}
            </Button>
            <Link
              to={dashboardEdition.home}
              className="hako-wordmark"
              data-edition-brand={Boolean(dashboardEdition.brandSuffix) || undefined}
              aria-label={`${brandLabel} ${dashboardEdition.cloud ? 'workspaces' : 'projects'}`}
            >
              <Brand icon={dashboardEdition.cloud} />
            </Link>
          </div>
          <div className="hako-scope-fields" role="group" aria-label="Workspace scope">
            <EditionControls />
            {scopedNavigation && (
              <>
                <div className="hako-scope-select hako-project-select">
                  <SelectField
                    compact
                    label="Project"
                    title={currentProject?.display_name || project || 'All projects'}
                    value={project}
                    disabled={Boolean(identity.project) && !overview}
                    onValueChange={(value) => {
                      if (!value) {
                        void navigate({ to: '/' })
                        return
                      }
                      changeScope({
                        project: value,
                        environment:
                          projects.data?.items.find((item) => item.name === value)
                            ?.environments?.[0]?.name || '',
                      })
                    }}
                    options={[
                      { value: '', label: 'All projects' },
                      ...(project && !currentProject ? [{ value: project, label: project }] : []),
                      ...(projects.data?.items.map((item) => ({
                        value: item.name,
                        label: item.display_name || item.name,
                      })) || []),
                    ]}
                  />
                </div>
                {!overview && <Icon name="chevron" size={12} />}
                {!overview && (
                  <div className="hako-scope-select hako-environment-select">
                    <SelectField
                      compact
                      ref={environmentTrigger}
                      label="Environment"
                      title={environment || 'Select an environment'}
                      value={environment}
                      disabled={Boolean(identity.environment) || !project}
                      onValueChange={(value) => {
                        if (value === '__create_environment__') setEnvironmentOpen(true)
                        else changeScope({ project, environment: value })
                      }}
                      options={[
                        ...(!environment ? [{ value: '', label: 'Select an environment' }] : []),
                        ...(environment &&
                        !currentProject?.environments.some((item) => item.name === environment)
                          ? [{ value: environment, label: environment }]
                          : []),
                        ...(currentProject?.environments.map((item) => ({
                          value: item.name,
                          label: item.name,
                        })) || []),
                        ...(createEnvironmentAllowed && currentProject
                          ? [{ value: '__create_environment__', label: 'Create environment…' }]
                          : []),
                      ]}
                    />
                  </div>
                )}
                {identity.admin && (
                  <Tooltip content="Create a project">
                    <Button
                      variant="ghost"
                      size="icon"
                      aria-label="Create project"
                      onClick={() => setProjectOpen(true)}
                    >
                      <Icon name="plus" size={16} />
                    </Button>
                  </Tooltip>
                )}
              </>
            )}
          </div>
          <nav
            className="hako-global-nav"
            aria-label="Main navigation"
            ref={desktopNavigation}
            onFocusCapture={(event) => {
              const link = (event.target as HTMLElement).closest('a')
              if (link) revealNavigationItem(event.currentTarget, link)
            }}
          >
            {links()}
          </nav>
          <div className="hako-header-tools">
            {!dashboardEdition.cloud && <InstallationUpdateNotice />}
            <Tooltip content="Quick navigation · ⌘ K">
              <Button
                variant="ghost"
                size="icon"
                className="hako-command-trigger"
                aria-label="Quick navigation"
                onClick={() => setCommandOpen(true)}
              >
                <Icon name="search" />
              </Button>
            </Tooltip>
            <a
              className="hako-docs-link interactive"
              href="https://github.com/hakopod/hakopod/blob/main/docs/cockpit.md"
              target="_blank"
              rel="noreferrer"
            >
              Docs
              <Brackets />
            </a>
            <Tooltip content="Workspace assistant">
              <Button
                variant="ghost"
                size="icon"
                className="hako-assistant-trigger"
                aria-label="Open assistant"
                aria-expanded={assistantOpen}
                onClick={() => setAssistantOpen(true)}
              >
                <Bot size={19} strokeWidth={1.75} aria-hidden="true" />
              </Button>
            </Tooltip>
            {scopedNavigation && <NotificationButton />}
            <Menu
              className="hako-account-menu"
              trigger={
                <Button
                  variant="ghost"
                  size="icon"
                  aria-label="Account menu"
                  ref={accountTrigger}
                  className="hako-account-trigger"
                >
                  <Avatar name={identity.name || 'Member'} url={identity.avatar_url} size={28} />
                </Button>
              }
            >
              <div className="hako-account-identity">
                <div>
                  <Avatar name={identity.name || 'Member'} url={identity.avatar_url} size={28} />
                  <strong>{identity.name || 'Member'}</strong>
                </div>
                {identity.email && <p>{identity.email}</p>}
                <small>{accountRole}</small>
              </div>
              <MenuItem onSelect={() => setPreferencesOpen(true)}>
                <Icon name="user" />
                Personal preferences
              </MenuItem>
              <MenuItem
                onSelect={() => void navigate({ to: '/settings', search: { tab: 'account' } })}
              >
                <Icon name="shield" />
                Account security
              </MenuItem>
              {(identity.admin || identity.can_manage_keys) &&
                dashboardEdition.settings('keys', features) && (
                  <MenuItem
                    onSelect={() => void navigate({ to: '/settings', search: { tab: 'keys' } })}
                  >
                    <Icon name="key" />
                    API keys
                  </MenuItem>
                )}
              <MenuItem
                onSelect={() =>
                  void navigate(
                    dashboardEdition.cloud
                      ? { to: dashboardEdition.home }
                      : { to: '/settings', search: { tab: 'license' } },
                  )
                }
              >
                <Icon name="info" />
                {dashboardEdition.cloud
                  ? 'Cloud workspaces'
                  : license.data?.plan
                    ? `Hakopod ${license.data.plan === 'pro' ? 'Pro' : 'Free'}`
                    : 'Installation license'}
              </MenuItem>
              <MenuItem onSelect={toggleTheme}>
                <Icon name={theme === 'dark' ? 'sun' : 'moon'} />
                Use {theme === 'dark' ? 'light' : 'dark'} theme
              </MenuItem>
              <MenuSeparator />
              <MenuItem onSelect={() => void signOut()}>
                <Icon name="logout" />
                Sign out
              </MenuItem>
            </Menu>
          </div>
        </header>
        <main id="main-content" tabIndex={-1} className="page-content hako-page-content">
          {sessionError && <RequestError error={sessionError} />}
          {!identity.mfa_required &&
            scopedNavigation &&
            projects.error &&
            !overview &&
            !projectPath && (
              <ErrorState error={projects.error} retry={() => void projects.refetch()} />
            )}
          {!identity.mfa_required && <SecurityBanner />}
          <EditionGate>
            {identity.mfa_required ? (
              <>
                <Note>
                  Your organization requires a verified MFA session before you can access workloads.
                </Note>
                <AccountSettings />
              </>
            ) : dashboardEdition.cloud ||
              overview ||
              projectPath ||
              resourcePage ||
              scopedListPage ? (
              children
            ) : !project && projects.isPending ? (
              <Loading />
            ) : !project &&
              !projects.error &&
              !location.pathname.startsWith('/settings') &&
              !location.pathname.startsWith('/alarms') &&
              !location.pathname.startsWith('/login/') ? (
              <Empty
                icon="box"
                title="Create your first project"
                description="Projects organize applications and environments, with access scoped to your team."
                action={
                  identity.admin ? (
                    <Button variant="primary" onClick={() => setProjectOpen(true)}>
                      <Icon name="plus" />
                      Create project
                    </Button>
                  ) : (
                    <Note>Ask your administrator to create a project and invite you to it.</Note>
                  )
                }
              />
            ) : (
              children
            )}
          </EditionGate>
        </main>
        <footer className="hako-footer">
          <span>Hakopod · Infrastructure you own</span>
          <span>{dashboardEdition.label} · API v1</span>
        </footer>
      </div>
      <Sheet open={mobileOpen} onOpenChange={setMobileOpen}>
        <SheetContent
          className="hako-mobile-sheet"
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            if (navigationTrigger.current?.getClientRects().length)
              navigationTrigger.current.focus()
            else {
              const link =
                desktopNavigation.current?.querySelector<HTMLAnchorElement>(
                  'a[aria-current="page"]',
                ) || desktopNavigation.current?.querySelector<HTMLAnchorElement>('a')
              link?.focus()
            }
          }}
        >
          <SheetHeader>
            <SheetTitle>Navigation</SheetTitle>
            <SheetDescription>
              {dashboardEdition.cloud
                ? 'Workspaces, projects and applications.'
                : 'Projects, applications and installation controls.'}
            </SheetDescription>
          </SheetHeader>
          <SheetBody>
            <nav
              id="workspace-navigation"
              className="hako-mobile-links"
              aria-label="Workspace navigation"
            >
              {links(true)}
              <Button
                variant="ghost"
                onClick={() => {
                  setMobileOpen(false)
                  setCommandOpen(true)
                }}
              >
                Quick navigation
              </Button>
              <Button
                variant="ghost"
                onClick={() => {
                  setMobileOpen(false)
                  setAssistantOpen(true)
                }}
              >
                Workspace assistant
              </Button>
              <Button asChild variant="ghost">
                <Link to="/alarms" onClick={() => setMobileOpen(false)}>
                  Alarms
                </Link>
              </Button>
              <a
                className="hako-nav-link interactive"
                href="https://github.com/hakopod/hakopod/blob/main/docs/cockpit.md"
                target="_blank"
                rel="noreferrer"
                onClick={() => setMobileOpen(false)}
              >
                <Icon name="book" size={18} />
                <span>Documentation</span>
                <Brackets />
              </a>
            </nav>
          </SheetBody>
        </SheetContent>
      </Sheet>
      {commandOpen && (
        <Suspense fallback={null}>
          <CommandPalette
            open={commandOpen}
            onOpenChange={setCommandOpen}
            project={project}
            environment={environment}
            onPreferences={() => setPreferencesOpen(true)}
          />
        </Suspense>
      )}
      {preferencesOpen && (
        <Preferences
          identity={identity}
          open={preferencesOpen}
          onOpenChange={setPreferencesOpen}
          restoreFocus={() => accountTrigger.current?.focus()}
        />
      )}
      {identity.admin && projectOpen && (
        <Suspense fallback={null}>
          <ProjectWizard
            open={projectOpen}
            onOpenChange={setProjectOpen}
            onCreated={async (name, env) => {
              await queryClient.invalidateQueries({ queryKey: ['projects'] })
              changeScope({ project: name, environment: env })
            }}
          />
        </Suspense>
      )}
      {createEnvironmentAllowed && environmentOpen && currentProject && (
        <Suspense fallback={null}>
          <ProjectEnvironment
            project={currentProject}
            onClose={() => setEnvironmentOpen(false)}
            restoreFocus={() => environmentTrigger.current?.focus()}
            onCreated={(nextEnvironment) => {
              queryClient.setQueryData<typeof projects.data>(
                ['projects'],
                (current) =>
                  current && {
                    ...current,
                    items: current.items.map((item) =>
                      item.name === project &&
                      !item.environments.some((entry) => entry.name === nextEnvironment)
                        ? {
                            ...item,
                            environments: [...item.environments, { name: nextEnvironment }],
                          }
                        : item,
                    ),
                  },
              )
              void queryClient.invalidateQueries({ queryKey: ['projects'] })
              changeScope({ project, environment: nextEnvironment })
            }}
          />
        </Suspense>
      )}
      {assistantOpen && (
        <Suspense fallback={null}>
          <WorkspaceGuidance
            open={assistantOpen}
            onOpenChange={setAssistantOpen}
            onCreateProject={() => setProjectOpen(true)}
            onCommands={() => setCommandOpen(true)}
          />
        </Suspense>
      )}
    </ScopeContext.Provider>
  )
}

function Preferences({
  identity,
  open,
  onOpenChange,
  restoreFocus,
}: {
  identity: Identity
  open: boolean
  onOpenChange: (open: boolean) => void
  restoreFocus: () => void
}) {
  const [section, setSection] = useState('profile')
  const navigationRoot = useActiveSection(section)
  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      title="Personal preferences"
      description="Your account and browser preferences."
      onCloseAutoFocus={(event) => {
        event.preventDefault()
        restoreFocus()
      }}
      wide
    >
      <div className="hako-preferences" ref={navigationRoot}>
        <SettingsLayout
          sections={[
            { id: 'profile', label: 'Profile', group: 'Personal' },
            { id: 'appearance', label: 'Appearance' },
          ]}
          active={section}
          onSectionChange={setSection}
          label="Personal preference sections"
        >
          {section === 'appearance' ? (
            <Suspense fallback={<Loading rows={2} />}>
              <AppearanceSettings />
            </Suspense>
          ) : (
            <div className="hako-preferences-profile">
              <div className="hako-profile-summary">
                <Avatar name={identity.name || 'Member'} url={identity.avatar_url} size={40} />
                <div>
                  <h2>{identity.name || 'Member'}</h2>
                  {identity.email && <p>{identity.email}</p>}
                </div>
              </div>
              <dl className="hako-profile-details">
                <div>
                  <dt>Account ID</dt>
                  <dd>
                    <code>{identity.id}</code>
                    <Copy value={identity.id} label="Copy ID" />
                  </dd>
                </div>
                <div>
                  <dt>Access</dt>
                  <dd>
                    {identity.owner
                      ? 'Super admin'
                      : identity.admin
                        ? 'Installation administrator'
                        : 'Scoped project access'}
                  </dd>
                </div>
              </dl>
              <div className="hako-preferences-actions">
                <Button variant="primary" asChild>
                  <Link to="/settings/profile" onClick={() => onOpenChange(false)}>
                    Edit profile
                  </Link>
                </Button>
                <Button variant="outline" asChild>
                  <Link
                    to="/settings"
                    search={{ tab: 'account' }}
                    onClick={() => onOpenChange(false)}
                  >
                    Account security
                  </Link>
                </Button>
              </div>
            </div>
          )}
        </SettingsLayout>
      </div>
    </Dialog>
  )
}

// Mounted only for administrators, who see the Approvals entry; errors such as a missing license show nothing.
function PendingApprovals() {
  const pending = useAgentApprovals('pending').data?.pending || 0
  return pending > 0 ? (
    <span className="ml-1 rounded-full bg-muted px-1.5 text-xs tabular-nums" aria-label={`${pending} pending`}>
      {pending}
    </span>
  ) : null
}
