import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRootRoute, createRouter, Outlet, RouterProvider } from '@tanstack/react-router'
import type { components } from '../../src/lib/api.generated'
import '../../src/styles.css'

// Browser-only, synthetic test data. This module never calls the original fetch.
type Schemas = components['schemas']
const query = new URLSearchParams(location.search)
const scenario = query.get('fixture') || sessionStorage.getItem('models-fixture') || 'ready'
sessionStorage.setItem('models-fixture', scenario)
const admin = scenario !== 'readonly' && scenario !== 'developer'
const gib = 1024 ** 3
const now = Date.now()
const ago = (seconds: number) => new Date(now - seconds * 1000).toISOString()
const id = (letter: string) => letter.repeat(32)
const digest = 'a'.repeat(64)
const movedDigest = '7df6b6e09427a769808717c0a93cadc4ae99ed4eb8bf5ca557c90846becea435'

const fits = (patch: Partial<Schemas['ModelFit']> = {}): Schemas['ModelFit'] => ({
  verdict: 'fits',
  accelerator: 'cpu',
  node: 'worker-1',
  reasons: [],
  warnings: [],
  required_memory_bytes: 7.1 * gib,
  available_memory_bytes: 12.4 * gib,
  required_vram_bytes: 0,
  available_vram_bytes: 0,
  required_disk_bytes: 9.9 * gib,
  available_disk_bytes: 82 * gib,
  weights_cached: false,
  performance: {
    class: 'cpu',
    low_tokens_per_second: 2,
    high_tokens_per_second: 9,
    note: 'From typical CPU memory bandwidth and the size of the weights.',
  },
  ...patch,
})
const misfit = (): Schemas['ModelFit'] =>
  fits({
    verdict: 'does_not_fit',
    reasons: ['worker-1 has 12.4 GiB of memory available and this model needs 20.6 GiB.'],
    required_memory_bytes: 20.6 * gib,
    required_disk_bytes: 22.3 * gib,
    suggestion: {
      catalog_id: 'qwen3-8b',
      quant: 'Q4',
      context: 8192,
      message: 'Qwen3 8B at Q4 fits on worker-1.',
    },
  })
const unknown = (): Schemas['ModelFit'] =>
  fits({
    verdict: 'unknown',
    accelerator: 'gpu',
    node: 'gpu-1',
    reasons: ['gpu-1 does not report how much GPU memory it has.'],
    warnings: ['Install GPU feature discovery to let Hakopod read GPU memory.'],
    required_vram_bytes: 6.4 * gib,
    available_vram_bytes: 0,
    performance: {
      class: 'unknown',
      low_tokens_per_second: 0,
      high_tokens_per_second: 0,
      note: '',
    },
  })

const inventory = scenario !== 'no-inventory'
const quant = (
  name: string,
  size: number,
  fit: Schemas['ModelFit'],
): Schemas['ModelCatalogQuant'] => ({
  name,
  reference: `library/example:${name.toLowerCase()}`,
  digest,
  download_bytes: size * gib,
  minimum_ram_bytes: size * 1.4 * gib,
  minimum_vram_bytes: size * 1.3 * gib,
  ...(inventory ? { fit } : {}),
})
const entry = (
  patch: Partial<Schemas['ModelCatalogEntry']> &
    Pick<Schemas['ModelCatalogEntry'], 'id' | 'name' | 'quants'>,
): Schemas['ModelCatalogEntry'] => ({
  family: 'qwen3',
  kind: 'chat',
  description: 'A general chat model with tool calling.',
  parameters: '8B',
  license: 'Apache 2.0',
  license_url: 'https://www.apache.org/licenses/LICENSE-2.0',
  context_length: 40960,
  default_context: 8192,
  contexts: [4096, 8192, 16384, 32768],
  gpu_recommended: false,
  default_quant: patch.quants[0].name,
  ...patch,
})
const catalog: Schemas['ModelCatalog'] = {
  version: 'fixture',
  gateway_status: scenario === 'developer' || scenario === 'empty' ? 'absent' : 'ready',
  inventory_available: inventory,
  items: [
    entry({
      id: 'qwen3-0.6b',
      name: 'Qwen3 0.6B',
      parameters: '0.6B',
      description: 'A very small chat model for tests and tiny servers.',
      quants: [quant('Q4', 0.49, fits({ required_memory_bytes: 1.3 * gib }))],
    }),
    entry({
      id: 'qwen3-8b',
      name: 'Qwen3 8B',
      quants: [quant('Q4', 4.87, fits()), quant('Q8', 8.24, unknown())],
    }),
    entry({
      id: 'llama-3.1-8b',
      name: 'Llama 3.1 8B',
      license: 'Llama 3.1 Community',
      description:
        'A widely supported chat model with a long context. Its license has conditions for large products.',
      context_length: 131072,
      quants: [quant('Q4', 4.58, fits()), quant('Q8', 7.95, fits())],
    }),
    entry({
      id: 'mistral-small-3.2-24b',
      name: 'Mistral Small 3.2 24B',
      parameters: '24B',
      gpu_recommended: true,
      context_length: 131072,
      quants: [quant('Q4', 14.14, misfit())],
    }),
    entry({
      id: 'nomic-embed-text-1.5',
      name: 'Nomic Embed Text 1.5',
      kind: 'embedding',
      parameters: '137M',
      description: 'Turns text into vectors for search and retrieval.',
      context_length: 2048,
      default_context: 2048,
      contexts: [2048],
      quants: [quant('F16', 0.26, fits({ required_memory_bytes: 0.9 * gib }))],
    }),
  ],
}
const selection = (patch: Partial<Schemas['ModelSelection']> = {}): Schemas['ModelSelection'] => ({
  catalog_id: 'qwen3-8b',
  quant: 'Q4',
  reference: 'qwen3:8b-q4_K_M',
  digest,
  kind: 'chat',
  context: 8192,
  accelerator: 'cpu',
  node: 'worker-1',
  volume_gib: 10,
  memory_mib: 7320,
  cpu_request: '2',
  cpu_limit: '7',
  ...patch,
})
const internal = 'http://gateway.hk-model-gateway-production.svc.cluster.local:4000/v1'
const model = (letter: string, patch: Partial<Schemas['Model']>): Schemas['Model'] => ({
  id: id(letter),
  project: 'shop',
  environment: 'staging',
  name: 'qwen3-8b',
  application_id: id('9'),
  application: 'model-qwen3-8b-4f1c',
  engine: 'ollama',
  selection: selection(),
  desired: 'running',
  revision: 1,
  status: 'ready',
  progress: { completed_bytes: 0, total_bytes: 0 },
  weights_cached: true,
  published: true,
  attempts: 0,
  observed_at: ago(20),
  created_at: ago(86400),
  updated_at: ago(20),
  internal_url: internal,
  ...(scenario === 'public' ? { public_url: 'https://models.apps.example.test/v1' } : {}),
  ...patch,
})
const models: Schemas['Model'][] =
  scenario === 'empty' || scenario === 'developer'
    ? []
    : [
        model('a', {}),
        model('b', {
          name: 'support-assistant',
          status: 'downloading',
          weights_cached: false,
          published: false,
          attempts: 2,
          selection: selection({ catalog_id: 'llama-3.1-8b' }),
          progress: { completed_bytes: 1.9 * gib, total_bytes: 4.58 * gib },
        }),
        model('c', {
          name: 'search-embeddings',
          status: 'error',
          weights_cached: false,
          published: false,
          error_code: 'upstream_changed',
          upstream_digest: movedDigest,
          message: `The model changed in the Ollama registry after this version was approved. Approved digest ${digest}; the registry now has ${movedDigest}.`,
          next_step:
            'Compare the two digests, then retry and approve the new one, or update Hakopod for a newer catalog.',
          selection: selection({
            catalog_id: 'nomic-embed-text-1.5',
            quant: 'F16',
            kind: 'embedding',
          }),
        }),
        model('d', {
          name: 'code-review-large-context',
          status: 'error',
          error_code: 'out_of_memory',
          published: false,
          message: 'The model ran out of memory.',
          next_step: 'Choose a shorter context, or deploy a smaller version of this model instead.',
          selection: selection({ context: 32768, node: 'gpu-1', accelerator: 'gpu' }),
        }),
        model('e', {
          name: 'qwen3-8b-old',
          status: 'stopped',
          desired: 'stopped',
          published: false,
        }),
      ]
const connections: Schemas['ModelConnection'][] = [
  {
    application_id: id('1'),
    application_name: 'storefront',
    project: 'shop',
    environment: 'staging',
    service: 'web',
    variables: ['OPENAI_BASE_URL', 'OPENAI_API_KEY', 'OPENAI_MODEL'],
  },
]
let keys: Schemas['ModelKey'][] = [
  {
    id: id('5'),
    kind: 'access',
    name: 'notebook',
    model_id: id('a'),
    models: ['qwen3-8b'],
    requests_per_minute: 60,
    created_at: ago(7200),
  },
]
const application = (letter: string, name: string, services: string[]) => ({
  id: id(letter),
  project: 'shop',
  environment: 'staging',
  name,
  revision: 4,
  spec: {
    schema_version: 1,
    name,
    services: Object.fromEntries(
      services.map((service) => [service, { image: 'example', env: { CHAT_MODEL: 'qwen3-8b' } }]),
    ),
  },
})
const applications = [
  application('1', 'storefront', ['web', 'worker']),
  application('9', 'model-qwen3-8b-4f1c', ['engine']),
]
let gateway: Schemas['ModelGateway'] = {
  application_id: id('8'),
  public: scenario === 'public',
  status: scenario === 'empty' ? 'absent' : 'ready',
  observed_at: ago(15),
  version: '1.8.1',
  hostname: 'models.apps.example.test',
  internal_url: internal,
  ...(scenario === 'public' ? { public_url: 'https://models.apps.example.test/v1' } : {}),
}
const fixture = {
  synthetic: true,
  ready: false,
  scenario,
  // The next deploy, connect or gateway request is refused once with plan_changed.
  planChanged: false,
  requests: [] as { method: string; path: string; body?: any }[],
  blocked: [] as string[],
}
Object.assign(window, { __modelsFixture: fixture })

const failure = (message: string, code: string, status: number) =>
  ({ status, data: { error: { code, message } } }) as const
const change = (service: string, field: string, after: unknown, before: unknown = null) => ({
  service,
  field,
  before,
  after,
  sensitive: false,
})
let planNumber = 0
function plan(request: Schemas['ModelRequest'], existing?: Schemas['Model']): Schemas['ModelPlan'] {
  const item = catalog.items.find((value) => value.id === request.catalog_id)!
  const chosen = item.quants.find((value) => value.name === request.quant)!
  const fit = structuredClone(chosen.fit || unknown())
  const chosenSelection = selection({
    catalog_id: item.id,
    quant: chosen.name,
    kind: item.kind,
    context: request.context || item.default_context,
    accelerator: fit.accelerator,
    node: fit.node,
  })
  return {
    application_id: existing?.application_id || '',
    expected_revision: existing?.revision || 0,
    spec: { schema_version: 1, name: `model-${request.name}`, services: {} },
    changes: existing
      ? [
          change(
            'engine',
            'env.OLLAMA_CONTEXT_LENGTH',
            String(request.context),
            String(existing.selection.context),
          ),
          change('engine', 'resources.memory_limit', '9400Mi', '7320Mi'),
        ]
      : [
          change('engine', 'image', `ollama/ollama:0.40.26@sha256:${digest}`),
          change('engine', 'port', 11434),
          change('engine', 'volume', { mount_path: '/models', size_gib: 10 }),
          change('engine', 'resources.memory_limit', '7320Mi'),
        ],
    warnings: ['The memory is reserved while the model runs, even when nobody uses it.'],
    request,
    selection: chosenSelection,
    fit,
    effects: existing
      ? [
          {
            kind: 'workload',
            action: 'update',
            name: existing.application,
            detail: 'Restarts the engine with the new context.',
          },
          { kind: 'volume', action: 'keep', name: 'models', detail: 'The weights stay on disk.' },
          {
            kind: 'route',
            action: 'keep',
            name: request.name,
            detail: 'Answers again after the model has loaded.',
          },
        ]
      : [
          {
            kind: 'workload',
            action: 'create',
            name: `model-${request.name}-4f1c`,
            detail: `Ollama on ${fit.node}, private to the gateway.`,
          },
          { kind: 'volume', action: 'create', name: 'models', detail: '10 GiB for the weights.' },
          {
            kind: 'route',
            action: 'create',
            name: request.name,
            detail: 'Added to the model gateway once the model answers.',
          },
        ],
    plan_digest: `fixture-${++planNumber}`,
  }
}
function gatewayPlan(value: boolean): Schemas['ModelGatewayPlan'] {
  return {
    application_id: id('8'),
    expected_revision: 3,
    spec: { schema_version: 1, name: 'model-gateway', services: {} },
    changes: [change('gateway', 'public', value, !value)],
    warnings: [],
    public: value,
    effects: [
      {
        kind: 'domain',
        action: value ? 'create' : 'delete',
        name: 'models.apps.example.test',
        detail: value ? 'Gets a TLS certificate.' : 'The hostname stops answering.',
      },
      {
        kind: 'gateway',
        action: 'update',
        name: 'model-gateway',
        detail: 'Redeployed with the new route.',
      },
    ],
    plan_digest: `fixture-${++planNumber}`,
  }
}
function refusedOnce() {
  if (!fixture.planChanged) return undefined
  fixture.planChanged = false
  return failure('The plan changed after it was reviewed. Review it again.', 'plan_changed', 409)
}

type Reply = { status?: number; data: unknown }
function answer(
  method: string,
  path: string,
  params: URLSearchParams,
  body: any,
): Reply | undefined {
  const target = models.find((value) => path.startsWith(`/api/models/${value.id}`))
  const action = target ? path.slice(`/api/models/${target.id}`.length) : ''
  if (method === 'GET')
    switch (path) {
      case '/api/me':
        return {
          data: {
            id: 'fixture-user',
            name: 'Review Operator',
            email: 'review@example.invalid',
            admin,
            owner: false,
            credential_type: 'browser',
            permissions: ['deployments:read', 'deployments:write', 'logs:read'],
            project_roles: [
              { project: 'shop', role: scenario === 'readonly' ? 'viewer' : 'developer' },
            ],
            host_permissions: [],
            avatar_url: '',
            mfa_required: false,
          },
        }
      case '/api/projects':
        return {
          data: {
            items: [
              {
                id: 'fixture-project',
                name: 'shop',
                display_name: 'Shop',
                personal: false,
                environments: [{ name: 'staging' }, { name: 'production' }],
              },
            ],
          },
        }
      case '/api/auth/status':
        return {
          data: {
            setup_required: false,
            deployment_mode: 'self-hosted',
            password: true,
            signup_enabled: false,
            providers: [],
            passkeys: true,
            totp: true,
            email_delivery: false,
          },
        }
      case '/api/license':
        return {
          data: {
            valid: false,
            plan: 'free',
            state: 'inactive',
            installation_id: 'fixture',
            revision: 1,
            edition: 'community',
            catalog: [],
          },
        }
      case '/api/security/advisories':
        return {
          data: {
            feed: {
              feed_enabled: true,
              osv_enabled: true,
              revision: 0,
              issued_at: null,
              expires_at: null,
              checked_at: null,
              stale: false,
              error: '',
            },
            applications: [],
            summary: { affected_applications: 0, critical: 0, high: 0 },
          },
        }
      case '/api/alarms':
        return { data: { items: [], next_cursor: '', summary: { active: 0, unread: 0 } } }
      case '/api/agent-approvals':
        return { data: { items: [], next_cursor: '', pending: 0 } }
      case '/api/models/catalog':
        return { data: catalog }
      case '/api/models':
        return scenario === 'error'
          ? failure('Models are unavailable right now.', 'unavailable', 503)
          : { data: { items: params.get('environment') === 'staging' ? models : [] } }
      case '/api/placement/nodes':
        return {
          data: {
            items: [
              { name: 'worker-1', architecture: 'amd64', available: true, reason: '' },
              { name: 'gpu-1', architecture: 'amd64', available: true, reason: '' },
              { name: 'worker-2', architecture: 'amd64', available: false, reason: 'not ready' },
            ],
            serverless_available: false,
          },
        }
      case '/api/applications':
        return {
          data: {
            items: params.get('environment') === 'staging' ? applications : [],
            next_cursor: '',
          },
        }
      case '/api/model-gateway':
        return { data: gateway }
    }
  if (method === 'GET' && path.startsWith('/api/applications/')) {
    const found = applications.find((value) => path === `/api/applications/${value.id}`)
    return found && { data: found }
  }
  if (method === 'POST' && path === '/api/models/plan') return { data: plan(body) }
  if (method === 'POST' && path === '/api/models') {
    const refused = refusedOnce()
    if (refused) return refused
    const created = model('f', {
      name: body.request.name,
      status: 'deploying',
      published: false,
      weights_cached: false,
      observed_at: undefined,
    })
    models.push(created)
    return { status: 202, data: created }
  }
  if (method === 'POST' && path === '/api/model-gateway/plan')
    return { data: gatewayPlan(body.public) }
  if (method === 'POST' && path === '/api/model-gateway/deploy') {
    const refused = refusedOnce()
    if (refused) return refused
    gateway = {
      ...gateway,
      public: body.public,
      status: 'deploying',
      public_url: body.public ? 'https://models.apps.example.test/v1' : undefined,
    }
    return { status: 202, data: gateway }
  }
  if (!target) return undefined
  switch (`${method} ${action}`) {
    case 'GET ':
      return { data: target }
    case 'DELETE ':
      target.status = body.weights === 'keep' ? 'stopping' : 'deleting'
      return { status: 202, data: target }
    case 'GET /connections':
      return { data: { items: target.id === id('a') ? connections : [] } }
    case 'GET /keys':
      return scenario === 'readonly'
        ? failure('Access keys need deployment access.', 'forbidden', 403)
        : { data: { items: target.id === id('a') ? keys : [] } }
    case 'POST /keys': {
      const key: Schemas['ModelKey'] = {
        id: id('6'),
        kind: 'access',
        name: body.name,
        models: [target.name],
        requests_per_minute: body.requests_per_minute,
        created_at: new Date().toISOString(),
      }
      keys = [...keys, key]
      return { status: 201, data: { key, value: 'fixture-only-not-a-credential-0123456789abcdef' } }
    }
    case 'POST /plan':
      return {
        data: plan(
          {
            project: target.project,
            environment: target.environment,
            name: target.name,
            catalog_id: target.selection.catalog_id,
            quant: target.selection.quant,
            context: body.context,
          },
          target,
        ),
      }
    case 'POST /deploy':
    case 'POST /retry':
      target.status = 'deploying'
      target.message = undefined
      return { status: 202, data: target }
    case 'POST /connection-plan':
      return {
        data: {
          model_id: target.id,
          model_name: target.name,
          application_id: body.application_id,
          application_name: 'storefront',
          expected_revision: 4,
          service: body.service,
          spec: { schema_version: 1, name: 'storefront', services: {} },
          changes: body.disconnect
            ? [change(body.service, 'bindings.OPENAI_BASE_URL', null, { model_gateway: 'url' })]
            : [
                change(body.service, `bindings.${body.url_variable}`, { model_gateway: 'url' }),
                change(
                  body.service,
                  `bindings.${body.key_variable}`,
                  { model_gateway: 'key', models: [target.name] },
                  'secret openai-key',
                ),
              ],
          warnings: body.disconnect
            ? null
            : ['OPENAI_API_KEY already has a value and is replaced.'],
          effects: [
            {
              kind: 'key',
              action: body.disconnect ? 'delete' : 'create',
              name: 'storefront',
              detail: body.disconnect
                ? 'Deleted once no revision uses it.'
                : 'May call qwen3-8b only.',
            },
          ],
          plan_digest: `fixture-${++planNumber}`,
        } as unknown as Schemas['ModelConnectionPlan'],
      }
    case 'POST /connect':
      return refusedOnce() || { status: 202, data: { id: id('7'), application_id: id('1') } }
  }
  if (method === 'DELETE' && action.startsWith('/keys/')) {
    keys = keys.filter((key) => action !== `/keys/${key.id}`)
    return { data: { deleted: true } }
  }
  return undefined
}

window.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
  const request =
    input instanceof Request ? input : new Request(new URL(String(input), location.origin), init)
  const url = new URL(request.url)
  const method = init?.method || request.method
  const text = method === 'GET' ? '' : await request.text()
  const body = text ? JSON.parse(text) : undefined
  const reply =
    url.origin === location.origin
      ? answer(method, url.pathname, url.searchParams, body)
      : undefined
  fixture.requests.push({ method, path: url.pathname, body })
  if (fixture.requests.length > 256) fixture.requests.shift()
  if (!reply) {
    const blocked = `${method} ${url.origin}${url.pathname}`
    fixture.blocked.push(blocked)
    throw new Error(`Synthetic fixture blocked unexpected request: ${blocked}`)
  }
  await new Promise((resolve) => setTimeout(resolve, 30))
  return new Response(JSON.stringify(reply.data), {
    status: reply.status || 200,
    headers: { 'Content-Type': 'application/json' },
  })
}

const [{ DashboardShell }, list, catalogPage, create, gatewayPage, detail, connect, context] =
  await Promise.all([
    import('../../src/components/shell'),
    import('../../src/routes/models'),
    import('../../src/routes/models.catalog'),
    import('../../src/routes/models.new'),
    import('../../src/routes/models.gateway'),
    import('../../src/routes/models.$modelId'),
    import('../../src/routes/models.$modelId.connect'),
    import('../../src/routes/models.$modelId.context'),
  ])
const root = createRootRoute({
  component: () => (
    <DashboardShell>
      <Outlet />
    </DashboardShell>
  ),
  notFoundComponent: () => <p data-fixture-destination>Outside this fixture</p>,
})
const attach = (route: unknown, path: string, parent: unknown, fullId = path) =>
  (route as typeof list.Route).update({
    id: fullId,
    path,
    getParentRoute: () => parent,
  } as never) as typeof list.Route
const listRoute = attach(list.Route, '/models', root)
const detailRoute = attach(detail.Route, '/$modelId', listRoute)
const router = createRouter({
  routeTree: root.addChildren([
    listRoute.addChildren([
      attach(catalogPage.Route, '/catalog', listRoute),
      attach(create.Route, '/new', listRoute),
      attach(gatewayPage.Route, '/gateway', listRoute),
      detailRoute.addChildren([
        attach(connect.Route, '/connect', detailRoute),
        attach(context.Route, '/context', detailRoute),
      ] as never),
    ] as never),
  ]),
  defaultPreload: false,
})
const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } },
})
createRoot(document.getElementById('root')!).render(
  <QueryClientProvider client={queryClient}>
    <RouterProvider router={router as never} />
  </QueryClientProvider>,
)
fixture.ready = true
