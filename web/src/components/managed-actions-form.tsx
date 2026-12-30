import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { dashboardEdition } from '../lib/dashboard-edition'
import { canAccess } from '../lib/scope'
import { Link, useNavigate } from '@tanstack/react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { Application, Plan, Service } from '../lib/types'
import { client, unwrap } from '../lib/client'
import { message } from '../lib/api'
import { useScope } from '../lib/scope'
import { Button } from './ui/button'
import { Input } from './ui/input'
import { SelectField } from './ui/select'
import { FormPage } from './form-page'
import { Empty, ErrorState, HeadingHelp, Loading, Note, RequestError } from './shared'
import { DeploymentSecrets } from './deployment-secrets'
import { ServiceIcon } from './service-icon'
import { ManagedActionsTokenHelp } from './managed-actions-token-help'
import { DeploymentForm, DiffTable } from './deploy-dialog'
import { actionsProvider } from '../lib/actions-provider'
import { serviceResources } from '../lib/service-resources'
import { runnerReservationLabel, type RunnerResources } from '../lib/runner-resources'
import {
  runnerBinding,
  runnerResourcesMeetMinimum,
  withRunnerMinimum,
} from '../lib/runner-bindings'
import {
  RunnerCapacity,
  RunnerScaling,
  RunnerChoices,
  RunnerDisclosureSummary,
  RunnerLabels,
  RunnerFact,
  RunnerField,
  RunnerPlacement,
  RunnerPolicyRows,
  RunnerPoolSummary,
  RunnerResourceFields,
  RunnerSteps,
  RunnerWorkflowGuide,
  runnerResourcePresets,
  runnerCustomLabels,
  runnerLabelError,
  runnerWorkflowLabels,
} from './managed-actions-setup'

type ManagedActionsFormProps = {
  application?: Application
  serviceName?: string
  onClose: () => void
}

export function ManagedActionsForm(props: ManagedActionsFormProps) {
  const [application] = useState(props.application)
  const actions = props.serviceName
    ? application?.spec.services[props.serviceName]?.actions
    : undefined
  if (
    actions &&
    ((actions.gitlab && actions.bitbucket) ||
      (actions.gitlab && actions.provider !== 'gitlab') ||
      (actions.bitbucket && actions.provider !== 'bitbucket'))
  )
    return (
      <DeploymentForm
        application={application}
        serviceName={props.serviceName}
        initialMode="toml"
        onClose={props.onClose}
      />
    )
  return <RunnerPoolForm {...props} />
}

function RunnerPoolForm({
  application: currentApplication,
  serviceName,
  onClose,
}: ManagedActionsFormProps) {
  // A background refetch must not silently advance the revision behind a draft.
  const [application] = useState(currentApplication)
  const scope = useScope()
  const navigate = useNavigate()
  const cache = useQueryClient()
  const original = serviceName ? application?.spec.services[serviceName] : undefined
  const project = application?.project || scope.project
  const environment = application?.environment || scope.environment
  const [provider, setProvider] = useState<string>(
    original?.actions ? actionsProvider(original.actions) : 'github',
  )
  const providerName =
    provider === 'gitlab' ? 'GitLab' : provider === 'bitbucket' ? 'Bitbucket' : 'GitHub'
  const [gitlabHost, setGitlabHost] = useState(
    original?.actions?.gitlab?.url && original.actions.gitlab.url !== 'https://gitlab.com'
      ? 'self-managed'
      : 'cloud',
  )
  const [gitlabURL, setGitlabURL] = useState(original?.actions?.gitlab?.url || '')
  const [gitlabScope, setGitlabScope] = useState(
    original?.actions?.gitlab?.group_id ? 'group' : 'project',
  )
  const [gitlabID, setGitlabID] = useState(
    String(original?.actions?.gitlab?.project_id || original?.actions?.gitlab?.group_id || ''),
  )
  const [trustPolicy, setTrustPolicy] = useState(original?.actions?.gitlab?.trust_policy || '')
  const [bitbucketWorkspace, setBitbucketWorkspace] = useState(
    original?.actions?.bitbucket?.workspace || '',
  )
  const [bitbucketRepository, setBitbucketRepository] = useState(
    original?.actions?.bitbucket?.repository || '',
  )
  const [name, setName] = useState(application?.name || '')
  const [runnerName, setRunnerName] = useState(serviceName || 'runner')
  const [runnerScope, setRunnerScope] = useState(
    original?.actions?.repository ? 'repository' : 'organization',
  )
  const [organization, setOrganization] = useState(original?.actions?.organization || '')
  const [runnerGroup, setRunnerGroup] = useState(
    original?.actions?.runner_group_id ? String(original.actions.runner_group_id) : '',
  )
  const [repository, setRepository] = useState(original?.actions?.repository || '')
  const [credential, setCredential] = useState(
    original?.actions?.credential || 'github-runner-token',
  )
  const [jobsCredential, setJobsCredential] = useState(original?.actions?.jobs_credential || '')
  const [labels, setLabels] = useState(() =>
    runnerCustomLabels(original?.actions?.labels, provider),
  )
  const [replicas, setReplicas] = useState(String(original?.replicas ?? 1))
  const savedIdleSeconds = original?.actions?.idle_seconds || 0
  const savedIdleMinutes = String(Math.max(1, Math.round((savedIdleSeconds || 300) / 60)))
  const [scaleToZero, setScaleToZero] = useState(savedIdleSeconds > 0)
  const [idleMinutes, setIdleMinutes] = useState(savedIdleMinutes)
  const [warmRunners, setWarmRunners] = useState(String(original?.actions?.min_replicas || 0))
  const [architecture, setArchitecture] = useState(original?.architecture || '')
  const [nodeName, setNodeName] = useState(original?.node_name || '')
  const [step, setStep] = useState(0)
  const [visited, setVisited] = useState(0)
  const [resourcePreset, setResourcePreset] = useState(original ? 'saved' : 'defaults')
  const [timeout, setTimeout] = useState(String(original?.actions?.timeout_minutes || 60))
  const [cacheEnabled, setCacheEnabled] = useState(!!original?.actions?.cache)
  const [cacheCredential, setCacheCredential] = useState(
    original?.actions?.cache?.credential || 'gitlab-cache',
  )
  const [workspaceSize, setWorkspaceSize] = useState(
    String(original?.actions?.workspace_size_gib || 2),
  )
  const [resources, setResources] = useState<RunnerResources>(
    original?.resources ||
      (!original && dashboardEdition.cloud
        ? { cpu_request: '500m', cpu_limit: '2500m', memory_request: '1Gi', memory_limit: '4Gi' }
        : {}),
  )
  // A GitHub pool can run each job on a single-use VM of a named installation capacity.
  const [vmCapacity, setVmCapacity] = useState(original?.actions?.capacity || '')
  const [spotRetries, setSpotRetries] = useState(String(original?.actions?.spot_retries ?? 2))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [plan, setPlan] = useState<Plan | null>(null)
  const key = useRef('')
  const formId = useId()
  const capabilities = useQuery({
    queryKey: ['actions-capabilities', project, environment],
    queryFn: ({ signal }) =>
      unwrap(
        client.GET('/actions/capabilities', {
          signal,
          params: { query: { project, environment } },
        }),
      ),
    enabled: !!project && !!environment,
  })
  const providerCapability = capabilities.data?.providers?.find(
    (item) => item.provider === provider,
  )
  const onVM = provider === 'github' && !!vmCapacity
  // Only installation administrators can list capacities; others type the name.
  const vmCapacities = useQuery({
    queryKey: ['actions-capacity'],
    queryFn: ({ signal }) => unwrap(client.GET('/settings/actions-capacity', { signal })),
    enabled: provider === 'github',
    retry: false,
    refetchOnWindowFocus: false,
  })
  const minimum = providerCapability?.minimum_resources
  const size = original?.size || (dashboardEdition.cloud ? 'large' : 'compute')
  const effective = serviceResources(
    { image: '', size, resources },
    capabilities.data?.resource_profiles,
  )
  const rawResources: RunnerResources = {
    cpu_request: resources.cpu_request ?? effective?.CPURequest,
    cpu_limit: resources.cpu_limit ?? effective?.CPULimit,
    memory_request: resources.memory_request ?? effective?.MemoryRequest,
    memory_limit: resources.memory_limit ?? effective?.MemoryLimit,
  }
  const effectiveResources =
    !original && resourcePreset === 'defaults'
      ? withRunnerMinimum(rawResources, minimum)
      : rawResources
  const profile = serviceResources({ image: '', size }, capabilities.data?.resource_profiles)
  const installationResources: RunnerResources = {
    cpu_request: profile?.CPURequest,
    cpu_limit: profile?.CPULimit,
    memory_request: profile?.MemoryRequest,
    memory_limit: profile?.MemoryLimit,
  }
  const savedProfile = original && serviceResources(original, capabilities.data?.resource_profiles)
  const savedResources: RunnerResources = {
    cpu_request: original?.resources?.cpu_request ?? savedProfile?.CPURequest,
    cpu_limit: original?.resources?.cpu_limit ?? savedProfile?.CPULimit,
    memory_request: original?.resources?.memory_request ?? savedProfile?.MemoryRequest,
    memory_limit: original?.resources?.memory_limit ?? savedProfile?.MemoryLimit,
  }
  // A VM capacity pool reserves nothing on this installation's nodes.
  const reservationLabel = onVM
    ? "Nothing is reserved on this installation's nodes."
    : runnerReservationLabel(effectiveResources, Number(replicas))
  const canWrite = canAccess(scope.identity, project, 'deployments:write')
  const nodes = useQuery({
    queryKey: ['placement-nodes', project, environment, name, 'actions'],
    queryFn: ({ signal }) =>
      unwrap(
        client.GET('/placement/nodes', {
          signal,
          params: { query: { project, environment, application: name, runtime: 'actions' } },
        }),
      ),
    enabled: !!project && !!environment && !!name && canWrite && step >= 2,
    staleTime: 30_000,
  })
  const selectedNode = nodes.data?.items.find((node) => node.name === nodeName)
  const invalidNode = Boolean(
    nodeName &&
    nodes.data &&
    (!selectedNode ||
      !selectedNode.available ||
      (architecture && architecture !== selectedNode.architecture)),
  )
  const workflowLabels = [
    ...new Set(
      labels
        .split(',')
        .map((label) => label.trim())
        .filter(Boolean),
    ),
  ]
  const lifecycle =
    providerCapability?.lifecycle || (provider === 'bitbucket' ? 'dedicated' : 'ephemeral')
  const scaling = provider === 'github' && lifecycle !== 'dedicated' && scaleToZero
  // An unchanged saved value keeps its exact seconds, including ones TOML set off the minute.
  const scalingValid =
    scaling &&
    Number.isInteger(Number(idleMinutes)) &&
    Number(idleMinutes) >= 1 &&
    Number(idleMinutes) <= 1440 &&
    Number.isInteger(Number(warmRunners)) &&
    Number(warmRunners) >= 0 &&
    Number(warmRunners) <= Number(replicas)
  const idleLabel = `${idleMinutes} idle ${idleMinutes === '1' ? 'minute' : 'minutes'}`
  const scalingLabel =
    Number(warmRunners) === 0
      ? `Stops all runners after ${idleLabel}`
      : `Scales down to ${warmRunners} ${warmRunners === '1' ? 'runner' : 'runners'} after ${idleLabel}`
  const idleSeconds =
    savedIdleSeconds && idleMinutes === savedIdleMinutes
      ? savedIdleSeconds
      : Number(idleMinutes) * 60
  const target = {
    gitlab:
      provider === 'gitlab'
        ? {
            url: gitlabHost === 'cloud' ? 'https://gitlab.com' : gitlabURL,
            project_id: gitlabScope === 'project' ? Number(gitlabID) : undefined,
            group_id: gitlabScope === 'group' ? Number(gitlabID) : undefined,
            trust_policy: gitlabHost === 'self-managed' ? trustPolicy : undefined,
          }
        : undefined,
    bitbucket:
      provider === 'bitbucket'
        ? { workspace: bitbucketWorkspace, repository: bitbucketRepository }
        : undefined,
  }
  const approvedBindings = (providerCapability?.bindings || []).filter(
    (item) =>
      (!application || item.application === application.name) &&
      (!original || item.service === runnerName),
  )
  const binding = runnerBinding(providerCapability?.bindings, {
    application: name,
    service: runnerName,
    architecture,
    ...target,
  })
  const cacheAvailable =
    provider === 'gitlab' ? !!binding?.cache : !!providerCapability?.cache.persistent
  const resourcesValid = runnerResourcesMeetMinimum(effectiveResources, minimum)
  const providerAvailable = providerCapability
    ? providerCapability.available
    : provider === 'github'
  const runnerImage =
    provider === 'github'
      ? providerCapability?.image || capabilities.data?.runner_image
      : binding?.image
  const bindingReason =
    provider === 'github' || binding
      ? ''
      : !providerAvailable
        ? providerCapability?.reason ||
          `${providerName} execution is not available on this installation yet.`
        : !architecture
          ? 'Choose the architecture approved for this pool.'
          : 'No approved runner matches this pool name, service, provider target and architecture. Choose an approved pool or ask your operator to approve this exact configuration.'
  const workspaceMinimum = minimum?.workspace_gib || 2
  const ready =
    canWrite &&
    !!capabilities.data?.licensed &&
    !!capabilities.data?.runtime_ready &&
    !!effective &&
    providerAvailable &&
    !!runnerImage &&
    (onVM || (resourcesValid && Number(workspaceSize) >= workspaceMinimum)) &&
    (!cacheEnabled || provider !== 'gitlab' || cacheAvailable)
  const canDraft = canWrite && !!capabilities.data?.licensed
  const targetLabel =
    provider === 'github'
      ? runnerScope === 'organization'
        ? organization
        : repository
      : provider === 'gitlab'
        ? `${gitlabHost === 'cloud' ? 'gitlab.com' : gitlabURL} / ${gitlabScope} ${gitlabID}`
        : [bitbucketWorkspace, bitbucketRepository].filter(Boolean).join(' / ')
  function chooseProvider(next: string) {
    setProvider(next)
    if (!original && resourcePreset !== 'custom') {
      const nextMinimum = capabilities.data?.providers?.find(
        (item) => item.provider === next,
      )?.minimum_resources
      setResources(withRunnerMinimum(resources, nextMinimum))
      if (nextMinimum)
        setWorkspaceSize(String(Math.max(Number(workspaceSize), nextMinimum.workspace_gib)))
    }
    if (!original && credential === `${provider}-runner-token`)
      setCredential(`${next}-runner-token`)
  }
  function chooseBinding(value: string) {
    if (value === '') return
    const approved = approvedBindings[Number(value)]
    if (!approved) return
    if (!application) setName(approved.application)
    if (!original) setRunnerName(approved.service)
    setArchitecture(approved.architecture as 'amd64' | 'arm64')
    if (approved.gitlab) {
      setGitlabHost(
        approved.gitlab.url.replace(/\/+$/, '') === 'https://gitlab.com' ? 'cloud' : 'self-managed',
      )
      setGitlabURL(approved.gitlab.url)
      setGitlabScope(approved.gitlab.group_id ? 'group' : 'project')
      setGitlabID(String(approved.gitlab.project_id || approved.gitlab.group_id || ''))
      setTrustPolicy(approved.gitlab.trust_policy || '')
    }
    if (approved.bitbucket) {
      setBitbucketWorkspace(approved.bitbucket.workspace)
      setBitbucketRepository(approved.bitbucket.repository || '')
    }
    if (!original && resourcePreset !== 'custom') {
      setResources(
        withRunnerMinimum(
          resourcePreset === 'defaults'
            ? installationResources
            : runnerResourcePresets[resourcePreset] || resources,
          minimum,
        ),
      )
      setWorkspaceSize(String(Math.max(Number(workspaceSize), workspaceMinimum)))
    }
  }
  const bindingOptions = approvedBindings.map((item, index) => ({
    value: String(index),
    label: `${item.application} / ${item.service}`,
    detail: `${item.architecture.toUpperCase()} · ${item.gitlab ? `${item.gitlab.url} / ${item.gitlab.project_id ? `project ${item.gitlab.project_id}` : `group ${item.gitlab.group_id}`}` : item.bitbucket?.repository || 'Repository unavailable'}`,
  }))
  const reviewFocus = useRef<HTMLDivElement>(null)
  const nameFocus = useRef<HTMLInputElement>(null)
  const stepFocus = useRef<HTMLDivElement>(null)
  const form = useRef<HTMLFormElement>(null)
  useEffect(() => {
    const target = plan ? reviewFocus.current : stepFocus.current
    target?.focus({ preventScroll: true })
    target?.scrollIntoView({ block: 'start' })
  }, [step, !!plan])
  const wrongApplication =
    application && Object.values(application.spec.services).some((service) => !service.actions)
  function move(next: number) {
    if (busy || next === step) return
    if (next > step && !form.current?.reportValidity()) return
    setPlan(null)
    setError('')
    setStep(next)
    setVisited((current) => Math.max(current, next))
  }
  async function advance(event: FormEvent) {
    event.preventDefault()
    if (step === 1 && provider !== 'github' && !architecture) {
      setError('Choose AMD64 or ARM64 for this runner image.')
      return
    }
    if (step === 1 && workflowLabels.length === 0 && provider !== 'bitbucket') {
      setError('Add at least one workflow label.')
      return
    }
    if (step === 1 && runnerLabelError(workflowLabels, provider)) {
      setError(runnerLabelError(workflowLabels, provider))
      return
    }
    if (step === 2 && onVM) {
      const retries = Number(spotRetries)
      if (!Number.isInteger(retries) || retries < 0 || retries > 5) {
        setError('Choose 0 to 5 automatic reruns after spot interruptions.')
        return
      }
    }
    if (step === 2 && !onVM && invalidNode) {
      setError('Choose an eligible node for this architecture, or use Automatic placement.')
      return
    }
    if (step === 2 && scaling) {
      const idle = Number(idleMinutes)
      const warm = Number(warmRunners)
      if (!Number.isInteger(idle) || idle < 1 || idle > 1440) {
        setError('Choose 1 to 1,440 idle minutes.')
        return
      }
      if (!Number.isInteger(warm) || warm < 0 || warm > Number(replicas)) {
        setError(`Keep 0 to ${replicas} runners online while idle.`)
        return
      }
    }
    if (step === 2 && !onVM && !resourcesValid) {
      setError('Choose a pool preset or increase the values to meet this provider’s minimums.')
      return
    }
    if (step < 3) move(step + 1)
    else await review(event)
  }
  async function review(event: FormEvent) {
    event.preventDefault()
    if (busy || !ready) return
    setBusy(true)
    setError('')
    try {
      if (workflowLabels.length === 0 && provider !== 'bitbucket')
        throw new Error('Add at least one workflow label.')
      const labelError = runnerLabelError(workflowLabels, provider)
      if (labelError) throw new Error(labelError)
      if (application?.spec.services[runnerName] && !original)
        throw new Error('Choose a service name that is not already used.')
      const service: Service = {
        ...original,
        image: runnerImage!,
        public: false,
        // The capacity decides the machine, so pod sizing and placement are left out.
        size: onVM ? undefined : size,
        resources: onVM
          ? undefined
          : !original && resourcePreset === 'defaults'
            ? effectiveResources
            : Object.keys(resources).length
              ? resources
              : undefined,
        replicas: Number(replicas),
        architecture: !onVM && architecture ? (architecture as 'amd64' | 'arm64') : undefined,
        node_name: (!onVM && nodeName) || undefined,
        actions: {
          ...original?.actions,
          provider: provider as 'github' | 'gitlab' | 'bitbucket',
          gitlab:
            provider === 'gitlab'
              ? {
                  url: gitlabHost === 'cloud' ? 'https://gitlab.com' : gitlabURL,
                  project_id: gitlabScope === 'project' ? Number(gitlabID) : undefined,
                  group_id: gitlabScope === 'group' ? Number(gitlabID) : undefined,
                  trust_policy: gitlabHost === 'self-managed' ? trustPolicy : undefined,
                }
              : undefined,
          bitbucket:
            provider === 'bitbucket'
              ? { workspace: bitbucketWorkspace, repository: bitbucketRepository || undefined }
              : undefined,
          organization:
            provider === 'github' && runnerScope === 'organization' ? organization : undefined,
          repository:
            provider === 'github' && runnerScope === 'repository' ? repository : undefined,
          runner_group_id:
            provider === 'github' && runnerScope === 'organization' && runnerGroup
              ? Number(runnerGroup)
              : undefined,
          credential,
          jobs_credential: jobsCredential || undefined,
          cache:
            provider === 'gitlab' && cacheEnabled ? { credential: cacheCredential } : undefined,
          capacity: onVM ? vmCapacity : undefined,
          spot_retries: onVM ? Number(spotRetries) : undefined,
          labels: runnerWorkflowLabels(workflowLabels, provider, architecture),
          timeout_minutes:
            lifecycle === 'dedicated' ? original?.actions?.timeout_minutes : Number(timeout),
          workspace_size_gib: onVM ? undefined : Number(workspaceSize),
          idle_seconds: scaling ? idleSeconds : undefined,
          min_replicas: scaling && Number(warmRunners) > 0 ? Number(warmRunners) : undefined,
        },
      }
      const result = await unwrap(
        client.POST('/plan', {
          body: {
            project,
            environment,
            spec: {
              ...application?.spec,
              schema_version: 1,
              name,
              services: { ...application?.spec.services, [runnerName]: service },
            },
          },
        }),
      )
      if (
        result.expected_revision !== (application?.revision || 0) ||
        (application && result.application_id !== application.id)
      )
        throw new Error(
          'The application changed. Reload its latest revision before reviewing again.',
        )
      setPlan(result)
      setStep(4)
      setVisited(4)
      key.current = crypto.randomUUID()
    } catch (err) {
      setError(message(err))
    } finally {
      setBusy(false)
    }
  }
  async function deploy() {
    if (!plan || busy || !ready || plan.missing_secrets?.length) return
    setBusy(true)
    setError('')
    try {
      const result = await unwrap(
        client.POST('/deployments', {
          body: {
            project,
            environment,
            spec: plan.spec,
            expected_revision: plan.expected_revision,
          },
          params: { header: { 'Idempotency-Key': key.current } },
        }),
      )
      void cache.invalidateQueries({ queryKey: ['applications'] })
      if (application) void cache.invalidateQueries({ queryKey: ['application', application.id] })
      void navigate({ to: '/deployments/$deploymentId', params: { deploymentId: result.id } })
    } catch (err) {
      setError(message(err))
    } finally {
      setBusy(false)
    }
  }
  if (!project || !environment)
    return (
      <FormPage
        title="Create runner pool"
        description="Connect a CI provider and choose where its jobs run."
        breadcrumbs={[]}
      >
        <Empty
          title="Choose a project"
          description="Select a project and environment before creating a runner pool."
        />
      </FormPage>
    )
  if (serviceName && !original?.actions)
    return (
      <FormPage
        title="Configure runner pool"
        description="Configure an existing runner service."
        breadcrumbs={[]}
      >
        <Empty
          title="Runner pool not found"
          description="Return to the application and choose an existing runner pool."
        />
      </FormPage>
    )
  function resourceChoice(value: string) {
    setResourcePreset(value)
    if (value === 'saved') setResources(original?.resources || {})
    else if (value === 'defaults') setResources(withRunnerMinimum(installationResources, minimum))
    else if (runnerResourcePresets[value])
      setResources(withRunnerMinimum(runnerResourcePresets[value], minimum))
    else if (value === 'custom') setResources({ ...effectiveResources })
  }
  function resourceFacts(value: RunnerResources) {
    const cpu = (amount?: string) => {
      if (!amount) return 'Unavailable'
      const cores = amount.endsWith('m') ? Number(amount.slice(0, -1)) / 1000 : Number(amount)
      return Number.isFinite(cores) ? `${cores} ${cores === 1 ? 'core' : 'cores'}` : amount
    }
    const memory = (amount?: string) => amount?.replace(/(Ki|Mi|Gi|Ti)$/, '$1B') || 'Unavailable'
    return [
      {
        label: 'CPU limit',
        value: cpu(value.cpu_limit),
        detail: `${cpu(value.cpu_request)} reserved`,
      },
      {
        label: 'Memory limit',
        value: memory(value.memory_limit),
        detail: `${memory(value.memory_request)} reserved`,
      },
    ]
  }
  function presetFacts(preset: RunnerResources) {
    const value = withRunnerMinimum(preset, minimum)
    return resourceFacts(value)
  }
  function readablePlanValue(value: unknown) {
    if (value === null || value === undefined || value === '') return 'not set'
    if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean')
      return String(value)
    return 'updated configuration'
  }
  const reviewChanges =
    plan?.changes.map((change) => {
      const subject = change.service && change.service !== runnerName ? `${change.service}: ` : ''
      const key = change.field.split('.').at(-1) || change.field
      const labels: Record<string, string> = {
        replicas: 'Concurrent jobs',
        idle_seconds: 'Idle time in seconds',
        min_replicas: 'Runners kept online',
        architecture: 'Architecture',
        node_name: 'Placement',
        workspace_size_gib: 'Workspace size',
        timeout_minutes: 'Maximum runner lifetime',
        labels: 'Workflow routing labels',
        credential: 'Runner credential binding',
        jobs_credential: 'Job logs credential binding',
        cpu_request: 'Reserved CPU',
        cpu_limit: 'CPU limit',
        memory_request: 'Reserved memory',
        memory_limit: 'Memory limit',
      }
      if (key === 'image') return 'Update the managed runner image.'
      if (key === 'resources') return 'Update runner CPU and memory settings.'
      const field = labels[key]
      if (!field) return `Update a ${subject}configuration setting.`
      if (change.sensitive || key === 'labels') return `${subject}${field} will be updated.`
      if (change.before === null || change.before === undefined || change.before === '')
        return `${subject}Set ${field[0].toLowerCase()}${field.slice(1)} to ${readablePlanValue(change.after)}.`
      if (change.after === null || change.after === undefined || change.after === '')
        return `Remove ${subject}${field}.`
      if (typeof change.before === 'object' || typeof change.after === 'object')
        return `${subject}${field} will use updated configuration.`
      return `${subject}${field} changes from ${readablePlanValue(change.before)} to ${readablePlanValue(change.after)}.`
    }) || []
  const nativeArchitectures = providerCapability?.build.native_architectures || []
  // Only describe emulation when the installation reports that it supports it.
  const emulation = !!(binding?.cross_architecture || providerCapability?.build.cross_architecture)
  const sharedCache = provider === 'gitlab' && cacheEnabled && cacheAvailable
  const persistentCache =
    provider === 'gitlab' ? sharedCache : !!providerCapability?.cache.persistent
  const cacheRows = [
    {
      label: 'Scope',
      value:
        lifecycle === 'dedicated'
          ? `Dedicated to ${targetLabel || 'the selected repository'}. Other repositories never use this runner or its disk.`
          : provider === 'github'
            ? `Runners serve ${runnerScope === 'organization' ? `repositories in ${organization || 'the organization'}` : repository || 'the selected repository'}. No local files pass between jobs.`
            : `Runners serve GitLab ${gitlabScope} ${gitlabID || '(not set)'}${gitlabHost === 'self-managed' && trustPolicy ? ` under trust policy ${trustPolicy}` : ''}. No local files pass between jobs.`,
    },
    {
      label: 'Quota',
      value: `${workspaceSize} GiB workspace per ${lifecycle === 'dedicated' ? 'runner' : 'job slot'}, shared by source, tools and Docker images.`,
    },
    {
      label: 'Expiry',
      value:
        lifecycle === 'dedicated'
          ? 'Kept while this runner stays assigned; removed when it is replaced or deleted.'
          : `Deleted when each job ends. Idle runners are replaced within ${timeout} minutes.`,
    },
    {
      label: 'Shared cache',
      value: persistentCache
        ? `${providerCapability?.cache.backend || 'Installation-approved storage'}. Storage credentials stay with the runner manager.`
        : provider === 'github'
          ? 'None on the runner. Use actions/cache or your setup action, keyed by architecture and lockfile hash; GitHub applies its own cache quota and expiry. Docker layers can use a registry cache.'
          : provider === 'gitlab'
            ? 'None. Docker build layers can use a registry cache.'
            : 'None on the runner. Configure caches in bitbucket-pipelines.yml and use a registry cache for Docker layers.',
    },
    {
      label: 'Start state',
      value:
        lifecycle === 'dedicated'
          ? 'Can be warm between steps on the same runner; cold after the runner is replaced.'
          : persistentCache
            ? 'Workspace starts cold; jobs restore from the shared cache when their keys match.'
            : 'Cold. Every job starts with an empty workspace.',
    },
  ]
  const summary = {
    provider: providerName,
    target: targetLabel,
    pool: [name, runnerName].filter(Boolean).join(' / '),
    architecture: onVM ? 'Set by capacity' : architecture,
    replicas,
    placement: onVM ? `Single-use VMs in ${vmCapacity}` : nodeName,
    resources: reservationLabel,
    workspace: onVM
      ? `VM root disk · ${timeout} minute lifetime · No shared cache`
      : `${workspaceSize} GiB${lifecycle !== 'dedicated' ? ` · ${timeout} minute lifetime` : ' · Retained for this repository'} · ${persistentCache ? 'Shared cache' : 'No shared cache'}`,
    labels: runnerWorkflowLabels(workflowLabels, provider, architecture),
    scaling: scalingValid ? scalingLabel : undefined,
  }
  // One set of step actions: below the form on small screens, under the
  // sticky pool summary on desktop. `form` keeps submit bound to the form.
  const actions = plan ? (
    <>
      <Button disabled={busy} onClick={() => move(3)}>
        Back to cache policy
      </Button>
      <Button
        variant="primary"
        disabled={busy || !!plan.missing_secrets?.length || !ready}
        onClick={() => void deploy()}
      >
        {busy
          ? original
            ? 'Updating runner pool…'
            : 'Creating runner pool…'
          : original
            ? 'Update runner pool'
            : 'Create runner pool'}
      </Button>
    </>
  ) : (
    <>
      <Button type="button" disabled={busy} onClick={() => (step ? move(step - 1) : onClose())}>
        {step ? 'Back' : 'Cancel'}
      </Button>
      <Button
        type="submit"
        form={formId}
        variant="primary"
        disabled={busy || !canDraft || (step === 3 && !ready)}
        aria-busy={busy || undefined}
      >
        {busy
          ? 'Preparing review…'
          : ['Choose image', 'Set capacity', 'Set cache policy'][step] || 'Review runner pool'}
      </Button>
    </>
  )
  return (
    <FormPage
      title={original ? 'Configure runner pool' : 'Create runner pool'}
      description="Connect your CI provider, choose compute and review the changes."
      breadcrumbs={[]}
    >
      {capabilities.isPending ? (
        <Loading />
      ) : capabilities.error ? (
        <ErrorState error={capabilities.error} retry={() => void capabilities.refetch()} />
      ) : (
        <div className="grid min-w-0 gap-4">
          {!canWrite && (
            <Note>You need deployment write access to create or update runner pools.</Note>
          )}
          {!capabilities.data.licensed && (
            <Note>
              Managed runners require {dashboardEdition.cloud ? 'Cloud Team' : 'Pro'} access.{' '}
              {!dashboardEdition.cloud && scope.identity.admin && (
                <Link to="/settings" search={{ tab: 'license' }}>
                  Open license settings
                </Link>
              )}
            </Note>
          )}
          {!capabilities.data.runtime_ready && (
            <Note>
              {capabilities.data.message || 'The runner sandbox is not ready.'} Ask your operator to
              prepare a runner node.
            </Note>
          )}
          {currentApplication && currentApplication.revision !== application?.revision && (
            <Note>
              The application changed while you were editing. Your draft is preserved; review checks
              the original revision.
            </Note>
          )}
          {wrongApplication ? (
            <Note>
              Runner pools need a dedicated application. Create a separate application for these
              jobs.
            </Note>
          ) : (
            <>
              <RunnerSteps step={step} visited={visited} busy={busy} onStep={move} />
              <div
                className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 text-xs muted-text"
                aria-label="Pool scope"
              >
                <span>
                  {project} / {environment}
                </span>
                <span>
                  {name || 'New pool'}
                  {original ? ` · ${runnerName}` : ''}
                </span>
                <span>
                  {replicas} {replicas === '1' ? 'job slot' : 'job slots'}
                </span>
              </div>
              <RunnerPoolSummary {...summary} mode="mobile" />
              <div className="grid min-w-0 items-start gap-6 lg:grid-cols-[minmax(0,2fr)_minmax(18rem,1fr)]">
                <div className="min-w-0">
                  {plan ? (
                    <div
                      ref={reviewFocus}
                      tabIndex={-1}
                      aria-label="Review runner pool"
                      className="grid min-w-0 gap-4 outline-none"
                    >
                      <RunnerSection title="Review runner pool">
                        <RunnerPolicyRows
                          label={original ? 'What this updates' : 'What this creates'}
                          rows={[
                            {
                              label: original ? 'Updates' : 'Creates',
                              value: original
                                ? `Runner service ${runnerName} in ${name}`
                                : `Application ${name} with runner service ${runnerName}`,
                            },
                            { label: 'Scope', value: `${project} / ${environment}` },
                            {
                              label: 'Runners',
                              value: scaling
                                ? `Starts up to ${replicas} ${providerName} ${replicas === '1' ? 'runner' : 'runners'} for queued jobs in ${targetLabel}. ${scalingLabel}.`
                                : `${original ? 'Keeps' : 'Registers'} ${replicas} ${providerName} ${replicas === '1' ? 'runner' : 'runners'} for ${targetLabel}`,
                            },
                            ...(scaling
                              ? [
                                  {
                                    label: 'Wakes on',
                                    value:
                                      'GitHub Workflow jobs webhook events. Enable that event on the GitHub connection for this repository.',
                                  },
                                ]
                              : []),
                            {
                              label: 'Image',
                              value: `${architecture ? architecture.toUpperCase() : 'Automatic architecture'}${runnerImage ? ` · ${runnerImage.split('@')[0]}` : ''}`,
                            },
                            {
                              label: 'Placement',
                              value: onVM
                                ? `Single-use VMs in ${vmCapacity} · ${reservationLabel}`
                                : `${nodeName || 'Automatic'} · ${reservationLabel}`,
                            },
                            {
                              label: 'Cache',
                              value: onVM
                                ? 'VM root disk set by the capacity · no shared cache'
                                : `${workspaceSize} GiB workspace · ${persistentCache ? 'shared cache' : 'no shared cache'}`,
                            },
                          ]}
                        />
                        <div className="grid gap-2 rounded-[var(--radius-card)] border border-[var(--hairline)] p-3 text-sm">
                          <h3 className="font-semibold">What will change</h3>
                          <ul className="grid list-disc gap-1 pl-5">
                            {(reviewChanges.length
                              ? reviewChanges
                              : ['The plan contains no configuration changes.']
                            ).map((change, index) => (
                              <li key={`${index}-${change}`}>{change}</li>
                            ))}
                          </ul>
                        </div>
                        {nodeName && (
                          <p className="text-sm">
                            Jobs wait if {nodeName} is unavailable; they will not move to another
                            node.
                          </p>
                        )}
                        <p className="text-sm">
                          {lifecycle === 'dedicated'
                            ? 'This runner stays assigned to one repository. Updating or stopping it may interrupt an active pipeline step.'
                            : 'Busy runners finish their jobs before updates apply. Each new job receives a fresh workspace.'}
                        </p>
                        <details className="group border-y border-[var(--hairline)]">
                          <RunnerDisclosureSummary>Configuration details</RunnerDisclosureSummary>
                          <dl className="grid min-w-0 gap-3 pb-3 text-sm sm:grid-cols-2">
                            <div>
                              <dt className="muted-text">Application / service</dt>
                              <dd className="wrap-anywhere">
                                {name} / {runnerName}
                              </dd>
                            </div>
                            <div>
                              <dt className="muted-text">Runner credential</dt>
                              <dd className="wrap-anywhere">
                                <code>{credential}</code>
                              </dd>
                            </div>
                            <div>
                              <dt className="muted-text">Job logs credential</dt>
                              <dd className="wrap-anywhere">
                                <code>{jobsCredential || credential}</code>
                                {(!jobsCredential || jobsCredential === credential) &&
                                  ' · Same as runner'}
                              </dd>
                            </div>
                            <div>
                              <dt className="muted-text">Reserved per runner</dt>
                              <dd>
                                {effectiveResources.cpu_request} CPU ·{' '}
                                {effectiveResources.memory_request} memory
                              </dd>
                            </div>
                            <div>
                              <dt className="muted-text">Limit per runner</dt>
                              <dd>
                                {effectiveResources.cpu_limit} CPU ·{' '}
                                {effectiveResources.memory_limit} memory
                              </dd>
                            </div>
                            {provider === 'github' && runnerScope === 'organization' && (
                              <div>
                                <dt className="muted-text">Runner group</dt>
                                <dd>{runnerGroup || 'GitHub default group'}</dd>
                              </div>
                            )}
                          </dl>
                        </details>
                        <details className="group border-b border-[var(--hairline)]">
                          <RunnerDisclosureSummary>
                            Raw configuration changes
                          </RunnerDisclosureSummary>
                          <div className="pb-3">
                            <DiffTable changes={plan.changes} />
                          </div>
                        </details>
                        <DeploymentSecrets
                          plan={plan}
                          project={project}
                          environment={environment}
                          busy={busy}
                          onBusy={setBusy}
                          onChange={(missing) =>
                            setPlan((current) =>
                              current ? { ...current, missing_secrets: missing } : current,
                            )
                          }
                        />
                        <div className="flex flex-wrap items-center justify-end gap-2 border-t border-[var(--hairline)] pt-3 lg:hidden">
                          {actions}
                        </div>
                      </RunnerSection>
                    </div>
                  ) : (
                    <form
                      id={formId}
                      ref={form}
                      onSubmit={(event) => void advance(event)}
                      className="grid min-w-0 gap-4"
                      onInvalidCapture={(event) => {
                        const details = (event.target as HTMLElement).closest('details')
                        if (details) details.open = true
                      }}
                    >
                      <div
                        ref={stepFocus}
                        tabIndex={-1}
                        aria-label={`${['Provider and source scope', 'Runner image', 'Capacity and placement', 'Cache policy'][step]} step`}
                        className="min-w-0 outline-none"
                      >
                        {step === 0 && (
                          <RunnerSection title="Provider and source scope">
                            {original ? (
                              <RunnerFact label="CI provider">{providerName}</RunnerFact>
                            ) : (
                              <RunnerChoices
                                label="CI provider"
                                value={provider}
                                onChange={chooseProvider}
                                disabled={busy}
                                options={(
                                  [
                                    ['github', 'GitHub', 'GitHub Actions'],
                                    ['gitlab', 'GitLab', 'GitLab.com or self-managed'],
                                    ['bitbucket', 'Bitbucket', 'Bitbucket Cloud Pipelines'],
                                  ] as const
                                ).map(([value, label, detail]) => {
                                  const capability = capabilities.data?.providers?.find(
                                    (item) => item.provider === value,
                                  )
                                  return {
                                    value,
                                    label,
                                    icon: <ServiceIcon name={value} size={20} />,
                                    detail: (capability ? capability.available : value === 'github')
                                      ? detail
                                      : `${detail} · Not available here yet`,
                                  }
                                })}
                              />
                            )}
                            {!providerAvailable && (
                              <Note>
                                {providerCapability?.reason ||
                                  `${providerName} execution is not available on this installation yet. You can explore the setup; deployment stays disabled.`}
                              </Note>
                            )}
                            {provider !== 'github' &&
                              bindingOptions.length > 0 &&
                              (bindingOptions.length <= 6 ? (
                                <RunnerChoices
                                  label="Approved runner pools"
                                  value={binding ? String(approvedBindings.indexOf(binding)) : ''}
                                  options={bindingOptions}
                                  disabled={busy}
                                  onChange={chooseBinding}
                                />
                              ) : (
                                <SelectField
                                  label="Approved runner pool"
                                  value={binding ? String(approvedBindings.indexOf(binding)) : ''}
                                  options={[
                                    { value: '', label: 'Choose an approved pool' },
                                    ...bindingOptions.map((item) => ({
                                      value: item.value,
                                      label: `${item.label} · ${item.detail}`,
                                    })),
                                  ]}
                                  disabled={busy}
                                  onValueChange={chooseBinding}
                                />
                              ))}
                            {provider !== 'github' && providerAvailable && bindingReason && (
                              <p className="text-sm muted-text" role="status">
                                {bindingReason}
                              </p>
                            )}
                            <div className="grid min-w-0 gap-4 lg:grid-cols-2">
                              <div className="grid content-start gap-4">
                                <label className="grid gap-2 text-sm font-medium">
                                  Pool name
                                  <Input
                                    ref={nameFocus}
                                    required
                                    readOnly={!!application}
                                    disabled={busy}
                                    value={name}
                                    pattern={'[a-z][a-z0-9\\-]{0,39}'}
                                    maxLength={40}
                                    placeholder="team-runners"
                                    onChange={(event) => setName(event.target.value)}
                                  />
                                </label>
                                {provider === 'github' && (
                                  <>
                                    <RunnerChoices
                                      compact
                                      label="Share runners with"
                                      value={runnerScope}
                                      onChange={setRunnerScope}
                                      disabled={busy}
                                      options={[
                                        { value: 'organization', label: 'Organization' },
                                        { value: 'repository', label: 'Repository' },
                                      ]}
                                    />
                                    <label className="grid gap-2 text-sm font-medium">
                                      {runnerScope === 'organization'
                                        ? 'GitHub organization'
                                        : 'GitHub repository'}
                                      <Input
                                        required
                                        value={
                                          runnerScope === 'organization' ? organization : repository
                                        }
                                        placeholder={
                                          runnerScope === 'organization'
                                            ? 'your-team'
                                            : 'your-team/your-repository'
                                        }
                                        maxLength={201}
                                        disabled={busy}
                                        onChange={(event) =>
                                          runnerScope === 'organization'
                                            ? setOrganization(event.target.value)
                                            : setRepository(event.target.value)
                                        }
                                      />
                                    </label>
                                  </>
                                )}
                                {provider === 'gitlab' && (
                                  <>
                                    <RunnerChoices
                                      compact
                                      label="GitLab installation"
                                      value={gitlabHost}
                                      onChange={setGitlabHost}
                                      disabled={busy}
                                      options={[
                                        { value: 'cloud', label: 'GitLab.com' },
                                        { value: 'self-managed', label: 'Self-managed' },
                                      ]}
                                    />
                                    <RunnerChoices
                                      compact
                                      label="Share runners with"
                                      value={gitlabScope}
                                      onChange={setGitlabScope}
                                      disabled={busy}
                                      options={[
                                        { value: 'project', label: 'Project' },
                                        { value: 'group', label: 'Group' },
                                      ]}
                                    />
                                    <label className="grid gap-2 text-sm font-medium">
                                      GitLab {gitlabScope} ID
                                      <Input
                                        required
                                        type="number"
                                        min={1}
                                        max={9007199254740991}
                                        value={gitlabID}
                                        disabled={busy}
                                        placeholder="12345"
                                        onChange={(event) => setGitlabID(event.target.value)}
                                      />
                                      <span className="field-help">
                                        Find this numeric ID in your {gitlabScope}'s GitLab
                                        settings.
                                      </span>
                                    </label>
                                    {gitlabHost === 'self-managed' && (
                                      <details
                                        open
                                        className="group border-t border-[var(--hairline)]"
                                      >
                                        <RunnerDisclosureSummary>
                                          Instance connection
                                        </RunnerDisclosureSummary>
                                        <div className="grid gap-3 pb-3">
                                          <label className="grid gap-2 text-sm">
                                            GitLab URL
                                            <Input
                                              required
                                              type="url"
                                              value={gitlabURL}
                                              placeholder="https://gitlab.example.com"
                                              disabled={busy}
                                              onChange={(event) => setGitlabURL(event.target.value)}
                                            />
                                          </label>
                                          <label className="grid gap-2 text-sm">
                                            Trust policy
                                            <Input
                                              required
                                              value={trustPolicy}
                                              disabled={busy}
                                              placeholder="Your operator's policy name"
                                              onChange={(event) =>
                                                setTrustPolicy(event.target.value)
                                              }
                                            />
                                            <span className="field-help">
                                              Ask your operator for the policy allowing this
                                              instance.
                                            </span>
                                          </label>
                                        </div>
                                      </details>
                                    )}
                                  </>
                                )}
                                {provider === 'bitbucket' && (
                                  <>
                                    <label className="grid gap-2 text-sm font-medium">
                                      Workspace UUID
                                      <Input
                                        required
                                        maxLength={38}
                                        value={bitbucketWorkspace}
                                        placeholder="{workspace-uuid}"
                                        disabled={busy}
                                        onChange={(event) =>
                                          setBitbucketWorkspace(event.target.value)
                                        }
                                      />
                                    </label>
                                    <label className="grid gap-2 text-sm font-medium">
                                      Repository UUID
                                      <Input
                                        required
                                        maxLength={38}
                                        value={bitbucketRepository}
                                        placeholder="{repository-uuid}"
                                        disabled={busy}
                                        onChange={(event) =>
                                          setBitbucketRepository(event.target.value)
                                        }
                                      />
                                      <span className="field-help">
                                        Copy UUIDs from Bitbucket's runner setup. This runner stays
                                        dedicated to the selected repository.
                                      </span>
                                    </label>
                                  </>
                                )}
                              </div>
                              <div className="grid content-start gap-3">
                                {lifecycle === 'dedicated' && (
                                  <p className="text-sm">
                                    This runner stays assigned to one repository and reuses its
                                    sandbox between pipeline steps.
                                  </p>
                                )}
                                <div className="rounded-[var(--radius-card)] bg-[var(--surface-2)] p-4">
                                  <div className="flex items-center gap-2 text-sm font-medium">
                                    Connect securely
                                    <HeadingHelp title="Runner credentials">
                                      Hakopod stores credentials as application secrets. Do not
                                      place credentials in workflow labels or repository names.
                                    </HeadingHelp>
                                  </div>
                                  <p className="mt-2 text-sm muted-text">
                                    You will save the {providerName} credential at review.
                                  </p>
                                </div>
                                <details className="group border-b border-[var(--hairline)]">
                                  <RunnerDisclosureSummary>
                                    What access is needed?
                                  </RunnerDisclosureSummary>
                                  <div className="pb-3">
                                    {provider === 'github' ? (
                                      <ManagedActionsTokenHelp
                                        organization={runnerScope === 'organization'}
                                        repository={runnerScope === 'repository'}
                                        jobs={!jobsCredential || jobsCredential === credential}
                                        rerun={onVM && spotRetries !== '0'}
                                      />
                                    ) : (
                                      <p className="text-sm">
                                        {provider === 'gitlab'
                                          ? 'Use a scoped GitLab token allowed to create and remove runners for the selected project or group. A separate read-only token can supply job status and logs.'
                                          : 'Use a Bitbucket OAuth access token or JSON with email and api_token. Hakopod generates runner registration credentials separately; you do not enter them here.'}
                                      </p>
                                    )}
                                  </div>
                                </details>
                                {jobsCredential && jobsCredential !== credential && (
                                  <p className="field-help">
                                    Job details and logs use <code>{jobsCredential}</code>
                                    {provider === 'github'
                                      ? ` with repository Actions: ${onVM && spotRetries !== '0' ? 'Read and write' : 'Read-only'} access.`
                                      : '.'}
                                  </p>
                                )}
                              </div>
                            </div>
                            <details className="group border-t border-[var(--hairline)]">
                              <RunnerDisclosureSummary>
                                Advanced connection settings
                              </RunnerDisclosureSummary>
                              <div className="grid gap-3 pb-3 sm:grid-cols-2">
                                <RunnerField label="Service name">
                                  <Input
                                    required
                                    disabled={!!original || busy}
                                    value={runnerName}
                                    pattern={'[a-z][a-z0-9\\-]{0,39}'}
                                    maxLength={40}
                                    onChange={(event) => setRunnerName(event.target.value)}
                                  />
                                </RunnerField>
                                <RunnerField
                                  label="Runner credential"
                                  help="Application secret name; save the secret itself at review."
                                >
                                  <Input
                                    required
                                    value={credential}
                                    maxLength={40}
                                    disabled={busy}
                                    onChange={(event) => setCredential(event.target.value)}
                                  />
                                </RunnerField>
                                <RunnerField
                                  label="Job logs credential (optional)"
                                  help="Leave blank to use the runner credential."
                                  helpId="runner-jobs-credential-help"
                                >
                                  <Input
                                    id="runner-jobs-credential"
                                    value={jobsCredential}
                                    maxLength={40}
                                    pattern={'[a-z]([a-z0-9\\-]{0,38}[a-z0-9])?'}
                                    placeholder="Use runner credential"
                                    disabled={busy}
                                    aria-describedby="runner-jobs-credential-help"
                                    onChange={(event) => setJobsCredential(event.target.value)}
                                  />
                                </RunnerField>
                                {provider === 'github' && runnerScope === 'organization' && (
                                  <RunnerField label="Runner group ID (optional)">
                                    <Input
                                      type="number"
                                      min={1}
                                      max={9007199254740991}
                                      step={1}
                                      value={runnerGroup}
                                      placeholder="GitHub default group"
                                      disabled={busy}
                                      onChange={(event) => setRunnerGroup(event.target.value)}
                                    />
                                  </RunnerField>
                                )}
                              </div>
                            </details>
                          </RunnerSection>
                        )}
                        {step === 1 && (
                          <RunnerSection title="Runner image and architecture">
                            <RunnerChoices
                              compact
                              label="Architecture"
                              value={architecture}
                              onChange={setArchitecture}
                              disabled={busy}
                              options={[
                                ...(provider === 'github'
                                  ? [{ value: '', label: 'Automatic' }]
                                  : []),
                                ...['amd64', 'arm64'].map((value) => ({
                                  value,
                                  label: value.toUpperCase(),
                                  detail:
                                    nativeArchitectures.length &&
                                    !nativeArchitectures.includes(value)
                                      ? emulation
                                        ? 'Emulated build'
                                        : 'No native support'
                                      : undefined,
                                })),
                              ]}
                            />
                            <RunnerPolicyRows
                              label="Runner image"
                              rows={[
                                {
                                  label: 'Image',
                                  value: runnerImage ? (
                                    <code className="wrap-anywhere">{runnerImage}</code>
                                  ) : provider === 'github' ? (
                                    'Unavailable. The installation has not published a runner image.'
                                  ) : (
                                    'Comes from the approved pool for this architecture.'
                                  ),
                                },
                                ...(emulation
                                  ? [
                                      {
                                        label: 'Emulation',
                                        value:
                                          providerCapability?.build.reason ||
                                          `Builds for ${nativeArchitectures.length ? 'non-native architectures' : 'another architecture'} run under emulation and take longer.`,
                                      },
                                    ]
                                  : []),
                              ]}
                            />
                            {provider !== 'github' && bindingReason && (
                              <p className="text-sm muted-text" role="status">
                                {bindingReason}
                              </p>
                            )}
                            <div className="grid min-w-0 gap-4 lg:grid-cols-2">
                              <RunnerLabels
                                value={labels}
                                onChange={setLabels}
                                disabled={busy}
                                label={
                                  provider === 'gitlab'
                                    ? 'Pipeline tags'
                                    : provider === 'bitbucket'
                                      ? 'Custom labels'
                                      : 'Workflow labels'
                                }
                                provider={provider}
                              />
                              <RunnerWorkflowGuide
                                labels={workflowLabels}
                                provider={provider}
                                architecture={architecture}
                              />
                            </div>
                          </RunnerSection>
                        )}
                        {step === 2 && (
                          <RunnerSection title="Capacity and placement">
                            {provider === 'github' &&
                              (vmCapacities.data ? (
                                <RunnerChoices
                                  label="Where jobs run"
                                  value={vmCapacity}
                                  onChange={setVmCapacity}
                                  disabled={busy}
                                  options={[
                                    {
                                      value: '',
                                      label: 'Runner pods',
                                      detail: "On this installation's nodes",
                                    },
                                    ...vmCapacities.data.capacities.map((c) => ({
                                      value: c.name,
                                      label: c.name,
                                      detail: `${c.cloud === 'aws' ? 'AWS' : 'Google Cloud'} ${c.region} · ${c.spot ? 'Spot' : 'On-demand'} VMs · up to ${c.max_instances}`,
                                    })),
                                    ...(vmCapacity &&
                                    !vmCapacities.data.capacities.some((c) => c.name === vmCapacity)
                                      ? [
                                          {
                                            value: vmCapacity,
                                            label: vmCapacity,
                                            detail: 'Not defined',
                                          },
                                        ]
                                      : []),
                                  ]}
                                />
                              ) : (
                                vmCapacities.error && (
                                  <label className="grid gap-1 text-sm">
                                    VM capacity (optional)
                                    <Input
                                      value={vmCapacity}
                                      placeholder="aws-spot"
                                      disabled={busy}
                                      autoComplete="off"
                                      pattern="[a-z][a-z0-9-]{0,62}"
                                      onChange={(e) => setVmCapacity(e.target.value.trim())}
                                    />
                                    <span className="text-xs muted-text">
                                      Leave empty to run pods on this installation. An installation
                                      administrator defines VM capacity in Settings.
                                    </span>
                                  </label>
                                )
                              ))}
                            {onVM && (
                              <>
                                <p className="text-xs muted-text">
                                  Each job runs on its own single-use VM in {vmCapacity}. The
                                  capacity decides machine type, disk and architecture.
                                </p>
                                <label className="grid max-w-xs gap-1 text-sm">
                                  Reruns after spot interruptions
                                  <Input
                                    type="number"
                                    min={0}
                                    max={5}
                                    value={spotRetries}
                                    disabled={busy}
                                    onChange={(e) => setSpotRetries(e.target.value)}
                                  />
                                  <span className="text-xs muted-text">
                                    Per workflow run. 0 turns them off and raises an alarm instead.
                                  </span>
                                </label>
                              </>
                            )}
                            {!onVM && (
                              <>
                                <RunnerChoices
                                  label="Pool preset"
                                  value={resourcePreset}
                                  onChange={resourceChoice}
                                  disabled={busy}
                                  options={[
                                    ...(original
                                      ? [
                                          {
                                            value: 'saved',
                                            label: 'Current settings',
                                            facts: resourceFacts(savedResources),
                                          },
                                        ]
                                      : []),
                                    {
                                      value: 'defaults',
                                      label: 'Installation defaults',
                                      facts: presetFacts(installationResources),
                                    },
                                    {
                                      value: 'balanced',
                                      label: 'Balanced',
                                      facts: presetFacts(runnerResourcePresets.balanced),
                                    },
                                    {
                                      value: 'builds',
                                      label: 'Larger builds',
                                      facts: presetFacts(runnerResourcePresets.builds),
                                    },
                                    {
                                      value: 'custom',
                                      label: 'Custom',
                                      detail: 'Set reservations and limits',
                                    },
                                  ]}
                                />
                                {minimum && (
                                  <p className="text-xs muted-text">
                                    {providerName} requires at least {minimum.cpu_request} CPU and{' '}
                                    {minimum.memory_request} memory reserved per runner, with limits
                                    of {minimum.cpu_limit} CPU and {minimum.memory_limit} memory or
                                    more.
                                  </p>
                                )}
                                {!resourcesValid && (
                                  <Note>
                                    Current values are preserved. Choose a preset or increase custom
                                    resources to meet these minimums.
                                  </Note>
                                )}
                                {resourcePreset === 'custom' && (
                                  <RunnerResourceFields
                                    effective={effectiveResources}
                                    minimum={minimum}
                                    expanded
                                    disabled={busy || !effective}
                                    onChange={(key, value) =>
                                      setResources((current) => ({ ...current, [key]: value }))
                                    }
                                  />
                                )}
                              </>
                            )}
                            <div className="grid min-w-0 gap-x-4 gap-y-3 lg:grid-cols-2">
                              <RunnerCapacity
                                value={replicas}
                                reservationLabel={reservationLabel}
                                providerName={providerName}
                                maximum={Math.max(
                                  Number(original?.replicas || 0),
                                  dashboardEdition.cloud ? 3 : 10,
                                )}
                                disabled={busy}
                                onChange={setReplicas}
                                scaled={scaling}
                              />
                              {!onVM && (
                                <RunnerPlacement
                                  value={nodeName}
                                  architecture={architecture}
                                  nodes={nodes.data?.items}
                                  loading={nodes.isPending}
                                  failed={!!nodes.error}
                                  refreshing={nodes.isFetching}
                                  disabled={busy}
                                  onChange={setNodeName}
                                  onRetry={() => void nodes.refetch()}
                                />
                              )}
                              {provider === 'github' && lifecycle !== 'dedicated' && (
                                <div className="min-w-0 pt-3 lg:col-span-2">
                                  <RunnerScaling
                                    enabled={scaleToZero}
                                    idleMinutes={idleMinutes}
                                    warmRunners={warmRunners}
                                    slots={Number(replicas) || 1}
                                    disabled={busy}
                                    onEnabled={setScaleToZero}
                                    onIdleMinutes={setIdleMinutes}
                                    onWarmRunners={setWarmRunners}
                                  />
                                </div>
                              )}
                            </div>
                          </RunnerSection>
                        )}
                        {step === 3 && (
                          <RunnerSection title="Cache policy">
                            <RunnerPolicyRows label="Cache policy" rows={cacheRows} />
                            {providerCapability?.cache.reason && (
                              <p className="text-xs muted-text">
                                {providerCapability.cache.reason}
                              </p>
                            )}
                            {onVM ? (
                              <p className="text-xs muted-text">
                                The VM's root disk, set by {vmCapacity}, holds source, tools and
                                Docker images. It is deleted with the VM after each job.
                              </p>
                            ) : (
                              <>
                                <RunnerChoices
                                  compact
                                  label={
                                    lifecycle === 'dedicated'
                                      ? 'Runner workspace quota'
                                      : 'Workspace quota per job'
                                  }
                                  value={workspaceSize}
                                  onChange={setWorkspaceSize}
                                  disabled={busy}
                                  options={[
                                    ...new Set([
                                      workspaceSize,
                                      String(workspaceMinimum),
                                      '2',
                                      '8',
                                      '16',
                                    ]),
                                  ]
                                    .sort((a, b) => Number(a) - Number(b))
                                    .map((value) => ({
                                      value,
                                      label: `${value} GiB`,
                                      disabled: Number(value) < workspaceMinimum,
                                    }))}
                                />
                                <span className="text-xs muted-text">
                                  Minimum {workspaceMinimum} GiB.{' '}
                                  {lifecycle === 'dedicated'
                                    ? 'Source, tools and Docker images share the runner disk. The sandbox is reused for this repository; local files are not a durable cache.'
                                    : 'Source, tools and Docker images share this disk. It is deleted after each job.'}
                                </span>
                              </>
                            )}
                            {lifecycle !== 'dedicated' && (
                              <div className="grid gap-2">
                                <RunnerChoices
                                  compact
                                  label="Maximum runner lifetime"
                                  value={timeout}
                                  onChange={setTimeout}
                                  disabled={busy}
                                  options={[...new Set([timeout, '30', '60', '120', '360'])]
                                    .sort((a, b) => Number(a) - Number(b))
                                    .map((value) => ({ value, label: `${value} minutes` }))}
                                />
                                <p className="text-xs muted-text">
                                  Includes startup, waiting for a job and execution. The workspace
                                  expires with the runner.
                                </p>
                              </div>
                            )}
                            {provider === 'gitlab' && (
                              <div className="grid gap-3">
                                <RunnerChoices
                                  label="Dependency cache"
                                  value={cacheEnabled ? 'shared' : 'none'}
                                  onChange={(value) => setCacheEnabled(value === 'shared')}
                                  disabled={busy}
                                  options={[
                                    {
                                      value: 'none',
                                      label: 'No shared cache',
                                      detail: 'Every job starts cold',
                                    },
                                    {
                                      value: 'shared',
                                      label: 'Shared cache',
                                      detail:
                                        providerCapability?.cache.backend ||
                                        'Installation-approved storage',
                                      disabled: !cacheAvailable,
                                    },
                                  ]}
                                />
                                {!cacheAvailable && (
                                  <p className="text-xs muted-text">
                                    {binding
                                      ? 'Shared caching is not approved for this pool.'
                                      : 'Choose an approved pool to see its cache support.'}{' '}
                                    {cacheEnabled &&
                                      'Your saved cache choice is preserved; disable it or select a matching approval before deploying.'}
                                  </p>
                                )}
                                {cacheEnabled && (
                                  <label className="grid gap-2 text-sm">
                                    Cache credential
                                    <Input
                                      required
                                      value={cacheCredential}
                                      maxLength={40}
                                      disabled={busy}
                                      onChange={(event) => setCacheCredential(event.target.value)}
                                    />
                                    <span className="field-help">
                                      Application secret for the storage credentials. Save it
                                      securely at review; the runner manager keeps the secret.
                                    </span>
                                  </label>
                                )}
                              </div>
                            )}
                            {!ready && (
                              <Note>
                                {bindingReason ||
                                  (!resourcesValid
                                    ? 'Increase the resource reservations and limits to meet the provider minimums.'
                                    : Number(workspaceSize) < workspaceMinimum
                                      ? `Choose at least ${workspaceMinimum} GiB of workspace.`
                                      : cacheEnabled && provider === 'gitlab' && !cacheAvailable
                                        ? 'Shared caching is not approved for this pool.'
                                        : providerCapability?.reason ||
                                          'This pool cannot deploy until its provider and runner environment are ready.')}
                              </Note>
                            )}
                          </RunnerSection>
                        )}
                      </div>
                      {error && <RequestError error={error} />}
                      <div className="flex flex-wrap items-center justify-end gap-2 border-t border-[var(--hairline)] pt-3 lg:hidden">
                        {actions}
                      </div>
                    </form>
                  )}
                </div>
                <RunnerPoolSummary {...summary} mode="desktop" actions={actions} />
              </div>
            </>
          )}
        </div>
      )}
      {error && plan && <RequestError error={error} />}
    </FormPage>
  )
}

function RunnerSection({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="grid min-w-0 gap-4" aria-label={title}>
      <h2 className="text-base font-semibold">{title}</h2>
      {children}
    </section>
  )
}
