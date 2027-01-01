import assert from 'node:assert/strict'
import test from 'node:test'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterContextProvider,
} from '@tanstack/react-router'
import { APIError } from '../lib/api'
import {
  applySuggestion,
  canManageModels,
  curlExample,
  defaultModelName,
  failedFirst,
  deleteBlocker,
  downloadPercent,
  filterCatalog,
  formatBytes,
  hubContexts,
  hubPage,
  modelNameVariables,
  modelPollInterval,
  planBlocker,
  planChanged,
  withoutDigests,
  type Model,
  type ModelCatalogEntry,
  type ModelConnection,
  type ModelFit,
  type HuggingFaceModel,
  type ModelPlan,
} from '../lib/models'
import { ScopeContext } from '../lib/scope'
import { agentModelOptions } from '../lib/template-models'
import type { Identity } from '../lib/types'
import { CatalogEntry } from './model-catalog'
import { ModelConnect } from './model-connect'
import { DeleteModelFields } from './model-delete'
import { SelectedFit } from './model-deploy'
import { ModelAttention, ModelEndpoint } from './model-detail'
import { HubResult, HuggingFaceToken, tokenSaved } from './model-hugging-face'
import { GatewayExposure } from './model-gateway'
import { ModelKeyRows, NewModelKey } from './model-keys'
import { ModelCard } from './model-list'
import { ModelProgress } from './model-parts'
import { ModelPlanReview, ReviewChanges } from './model-review'

const gib = 1024 ** 3
const router = createRouter({
  routeTree: createRootRoute(),
  history: createMemoryHistory({ initialEntries: ['/'] }),
})
const render = (node: ReactNode) =>
  renderToStaticMarkup(<RouterContextProvider router={router}>{node}</RouterContextProvider>)

const fit = (patch: Partial<ModelFit> = {}): ModelFit => ({
  verdict: 'fits',
  accelerator: 'cpu',
  node: 'worker-1',
  reasons: [],
  warnings: [],
  required_memory_bytes: 7 * gib,
  available_memory_bytes: 12 * gib,
  required_vram_bytes: 0,
  available_vram_bytes: 0,
  required_disk_bytes: 10 * gib,
  available_disk_bytes: 80 * gib,
  weights_cached: false,
  performance: {
    class: 'cpu',
    low_tokens_per_second: 2,
    high_tokens_per_second: 9,
    note: 'Based on memory bandwidth.',
  },
  ...patch,
})
const plan = (patch: Partial<ModelFit> = {}) =>
  ({
    application_id: '',
    expected_revision: 0,
    spec: { schema_version: 1, name: 'model-qwen3-8b', services: {} },
    changes: [
      { service: 'engine', field: 'image', before: null, after: 'ollama', sensitive: false },
    ],
    warnings: ['Reserve warning'],
    request: {
      project: 'shop',
      environment: 'staging',
      name: 'qwen3-8b',
      catalog_id: 'qwen3-8b',
      quant: 'Q8',
    },
    selection: {
      catalog_id: 'qwen3-8b',
      quant: 'Q8',
      reference: 'qwen3:8b',
      digest: 'a'.repeat(64),
      kind: 'chat',
      context: 8192,
      accelerator: 'cpu',
      node: 'worker-1',
      volume_gib: 12,
      memory_mib: 7320,
      cpu_request: '2',
      cpu_limit: '7',
    },
    fit: fit(patch),
    effects: [
      { kind: 'workload', action: 'create', name: 'model-qwen3-8b', detail: 'Runs the model' },
    ],
    plan_digest: 'd',
  }) as ModelPlan
const model = (patch: Partial<Model> = {}): Model => ({
  id: 'b'.repeat(32),
  project: 'shop',
  environment: 'staging',
  name: 'qwen3-8b',
  application_id: 'c'.repeat(32),
  application: 'model-qwen3-8b',
  engine: 'ollama',
  selection: plan().selection,
  desired: 'running',
  revision: 1,
  status: 'ready',
  progress: { completed_bytes: 0, total_bytes: 0 },
  weights_cached: true,
  published: true,
  attempts: 0,
  created_at: '2026-12-26T10:00:00Z',
  updated_at: '2026-12-26T10:00:00Z',
  internal_url: 'http://gateway.models.svc.cluster.local:4000/v1',
  ...patch,
})
const review = (value: ModelPlan, acknowledged = false, changed = false) =>
  render(
    <ModelPlanReview
      plan={value}
      changed={changed}
      acknowledged={acknowledged}
      onAcknowledge={() => {}}
      onSuggestion={() => {}}
    />,
  )

test('a model that does not fit cannot be deployed, even when acknowledged', () => {
  const blocked = plan({
    verdict: 'does_not_fit',
    reasons: ['worker-1 is short of 3.0 GiB memory.'],
    available_memory_bytes: 4 * gib,
    suggestion: { quant: 'Q4', message: 'Q4 fits on worker-1.' },
  })
  for (const acknowledged of [false, true])
    assert.match(planBlocker(blocked, acknowledged), /^Does not fit: worker-1 is short/)
  const html = review(blocked)
  assert.match(html, /Does not fit/)
  assert.match(html, /4\.0 GiB · 3\.0 GiB short/)
  assert.match(html, /Q4 fits on worker-1\./)
  assert.match(html, /Use this suggestion/)
  assert.equal(/type="checkbox"/.test(html), false, 'a known misfit offers no override')
})

test('an unknown fit needs an explicit acknowledgement and never shows a measured zero', () => {
  const unknown = plan({
    verdict: 'unknown',
    accelerator: 'gpu',
    required_vram_bytes: 6 * gib,
    available_vram_bytes: 0,
    performance: {
      class: 'unknown',
      low_tokens_per_second: 0,
      high_tokens_per_second: 0,
      note: '',
    },
  })
  assert.match(planBlocker(unknown, false), /Confirm above/)
  assert.equal(planBlocker(unknown, true), '')
  const html = review(unknown)
  assert.match(html, /type="checkbox"/)
  assert.equal(/checked=""/.test(html), false)
  assert.match(html, /GPU memory<\/th><td>6\.0 GiB<\/td><td>Unknown/)
  assert.match(html, /No estimate for this server/)
})

test('capacity the viewer may not see reads as unknown, never as a number', () => {
  const hidden = plan({
    accelerator: 'gpu',
    node: '',
    required_vram_bytes: 6 * gib,
    available_memory_bytes: -1,
    available_vram_bytes: -1,
    available_disk_bytes: -1,
  })
  for (const verdict of ['fits', 'does_not_fit', 'unknown'] as const) {
    const html = review({ ...hidden, fit: { ...hidden.fit, verdict } })
    assert.equal(html.match(/<td>Unknown<\/td>/g)?.length, 3)
    assert.match(html, /Server unknown/)
    assert.equal(/ short|&lt; 1 MiB|>-1/.test(html), false)
  }
  assert.equal(formatBytes(-1), 'unknown')
})

test('the review leads with fit, then effects, then warnings and the application diff', () => {
  assert.equal(planBlocker(plan(), false), '')
  const html = review(plan(), false, true)
  const order = [
    'The plan changed',
    '>Fit</h2>',
    'What will change',
    'Reserve warning',
    'Application configuration',
    'diff-table',
  ]
  const positions = order.map((text) => html.indexOf(text))
  assert.ok(positions.every((position) => position >= 0))
  assert.deepEqual(
    positions,
    [...positions].sort((a, b) => a - b),
  )
  assert.match(html, /Estimate: 2 to 9 tokens per second/)
  assert.equal(html.includes('GPU memory'), false, 'a CPU plan has no GPU row')
})

test('only the plan_changed conflict asks for a new plan', () => {
  assert.equal(planChanged(new APIError('changed', 409, 'plan_changed')), true)
  assert.equal(planChanged(new APIError('does not fit', 409, 'does_not_fit')), false)
  assert.equal(planChanged(new Error('plan_changed')), false)
})

test('a suggestion keeps typed names and drops a context from another model', () => {
  const request = { ...plan().request, context: 32768 }
  assert.deepEqual(applySuggestion(request, { quant: 'Q4', message: '' }), {
    ...request,
    quant: 'Q4',
    accelerator: undefined,
    parallel_requests: undefined,
  })
  assert.equal(
    applySuggestion({ ...request, parallel_requests: 4 }, { parallel_requests: 1, message: '' })
      .parallel_requests,
    1,
  )
  const other = applySuggestion(request, { catalog_id: 'qwen3.5-4b', quant: 'Q4', message: '' })
  assert.equal(other.context, undefined)
  assert.equal(other.name, 'qwen3-5-4b')
  assert.equal(
    applySuggestion({ ...request, name: 'support-bot' }, { catalog_id: 'other', message: '' }).name,
    'support-bot',
  )
  for (const id of ['qwen3.5-4b', 'BGE-M3', '3-model.', 'x'.repeat(60)])
    assert.match(defaultModelName(id), /^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$/)
})

test('an access key value appears only where it is created', () => {
  const value = 'fixture-model-key-value'
  const created = render(<NewModelKey name="notebook" value={value} />)
  assert.equal(created.split(value).length - 1, 1)
  assert.match(created, /shown once/)
  assert.match(created, /aria-label="Copy access key notebook"/)
  const key = {
    id: 'd'.repeat(32),
    kind: 'access' as const,
    name: 'notebook',
    models: ['qwen3-8b'],
    requests_per_minute: 60,
    created_at: '2026-12-26T10:00:00Z',
  }
  // A server mistake that returned the value again must still not reach the page.
  const list = render(
    <ModelKeyRows
      keys={[
        { ...key, value } as typeof key,
        { ...key, id: 'e', kind: 'application', name: 'web' },
      ]}
      onDelete={() => {}}
    />,
  )
  assert.equal(list.includes(value), false)
  assert.match(list, /Delete access key notebook/)
  assert.equal(list.includes('Delete access key web'), false, 'application keys follow connections')
})

test('deleting requires a weights choice, the typed name and no connections', () => {
  assert.match(deleteBlocker('qwen3-8b', 'qwen3-8b', '', 0), /weights/)
  assert.match(deleteBlocker('qwen3-8b', 'qwen3', 'keep', 0), /Type qwen3-8b/)
  assert.match(deleteBlocker('qwen3-8b', 'qwen3-8b', 'delete', 1), /Disconnect/)
  assert.equal(deleteBlocker('qwen3-8b', 'qwen3-8b', 'delete', 0), '')
  const fields = (value: Model, connections: ModelConnection[] = []) =>
    render(
      <DeleteModelFields
        model={value}
        connections={connections}
        weights=""
        onWeights={() => {}}
        confirmation=""
        onConfirmation={() => {}}
      />,
    )
  const html = fields(model())
  assert.equal((html.match(/type="radio"/g) || []).length, 2)
  assert.equal(/checked=""/.test(html), false, 'neither choice is preselected')
  assert.match(fields(model({ status: 'stopped' })), /Already stopped with its weights kept/)
  const connection = (service: string): ModelConnection => ({
    application_id: '1'.repeat(32),
    application_name: 'storefront',
    project: 'shop',
    environment: 'staging',
    service,
    variables: ['OPENAI_BASE_URL'],
  })
  const connected = fields(model(), [connection('web'), connection('worker')])
  assert.match(connected, /Disconnect these applications first/)
  assert.equal(/<input|<fieldset|disabled/.test(connected), false, 'nothing that cannot be used')
  for (const service of ['web', 'worker'])
    assert.match(
      connected,
      new RegExp(
        `<a (?=[^>]*aria-label="Disconnect storefront / ${service}")(?=[^>]*href="/models/b{32}/connect\\?[^"]*disconnect=true[^"]*service=${service}")`,
      ),
    )
})

test('download progress is a labelled progress bar and never invents a percentage', () => {
  const html = render(
    <ModelProgress
      model={{ name: 'qwen3-8b', progress: { completed_bytes: gib, total_bytes: 4 * gib } }}
    />,
  )
  assert.match(html, /role="progressbar"/)
  assert.match(html, /aria-label="Download of qwen3-8b"/)
  assert.match(html, /aria-valuenow="25"/)
  assert.match(html, /1\.0 GiB of 4\.0 GiB/)
  const unknown = { completed_bytes: 0, total_bytes: 0 }
  assert.equal(downloadPercent(unknown), undefined)
  assert.equal(downloadPercent({ completed_bytes: 999, total_bytes: 1000 }), 99)
  assert.equal(
    render(<ModelProgress model={{ name: 'm', progress: unknown }} />).includes('aria-valuenow'),
    false,
  )
  assert.equal(formatBytes(500 * 1024 ** 2), '500 MiB')
})

test('a changed upstream digest is shown and must be approved before retrying', () => {
  const found = 'f'.repeat(64)
  const changed = model({
    status: 'error',
    error_code: 'upstream_changed',
    upstream_digest: found,
    message: `The model changed in the Ollama registry after this version was approved. Approved digest ${'a'.repeat(64)}; the registry now has ${found}.`,
  })
  const recovery = render(
    <QueryClientProvider client={new QueryClient()}>
      <ModelAttention model={changed} canManage />
    </QueryClientProvider>,
  )
  assert.match(recovery, /<button[^>]*disabled=""[^>]*>Approve and retry/)
  assert.match(recovery, new RegExp(`<dd[^>]*>${found}`))
  // The title leaves the digests out; the full ones are listed once, beside the approval.
  assert.equal(recovery.split(found).length, 2)
  assert.equal(recovery.includes('…'), false)
  assert.match(
    recovery,
    /<strong>The model changed in the Ollama registry after this version was approved\.<\/strong>/,
  )
  assert.match(
    recovery,
    /If you did not expect this change, do not approve it; update Hakopod instead\./,
  )
  assert.equal(withoutDigests('Pulling qwen3:0.6b. Done.'), 'Pulling qwen3:0.6b. Done.')
  const readOnly = render(
    <ModelAttention model={{ ...model(), status: 'stopped' }} canManage={false} />,
  )
  assert.match(readOnly, /does not download them/)
})

test('a disconnect plan without warnings still renders and finds a custom name variable', () => {
  // Go encodes the empty warning list of a connection plan as null.
  const html = render(<ReviewChanges changes={[]} warnings={null} />)
  assert.match(html, /Application configuration/)
  assert.equal(html.includes('Warning'), false)
  assert.deepEqual(modelNameVariables({ CHAT_MODEL: 'qwen3-8b', PORT: '80' }, 'qwen3-8b'), [
    'CHAT_MODEL',
  ])
  assert.deepEqual(modelNameVariables(undefined, 'qwen3-8b'), [])
})

test('the example request uses a placeholder key and the right API for the model type', () => {
  const chat = curlExample(model(), 'https://models.example.test/v1/')
  assert.match(chat, /^curl https:\/\/models\.example\.test\/v1\/chat\/completions/)
  assert.match(chat, /Bearer YOUR_ACCESS_KEY/)
  const embedding = model()
  embedding.selection = { ...embedding.selection, kind: 'embedding' }
  assert.match(curlExample(embedding, 'http://gateway/v1'), /\/v1\/embeddings/)
  const html = render(<ModelEndpoint model={model({ status: 'loading' })} admin={false} />)
  assert.match(html, /once its status is Ready/)
  assert.equal(html.includes('Gateway settings'), false)
  assert.match(html, /<pre[^>]*role="region"/)
})

test('a model without a public address says who can reach it and what to do', () => {
  const endpoint = (admin: boolean, patch: Partial<Model> = {}) =>
    render(<ModelEndpoint model={model(patch)} admin={admin} />)
  const limit =
    /This address works only from connected applications\. To call the model from elsewhere, turn on public access\./
  assert.match(endpoint(true), limit)
  assert.match(endpoint(true), /<a [^>]*href="\/models\/gateway[^>]*>Gateway settings/)
  assert.match(endpoint(false), limit)
  assert.match(endpoint(false), /Ask an installation administrator to turn on public access\./)
  assert.equal(limit.test(endpoint(true, { public_url: 'https://models.example.test/v1' })), false)
})

test('a disconnect link that names no application explains itself and leads back', () => {
  const target = model()
  const cache = new QueryClient()
  cache.setQueryData(['model', target.id], target)
  const scope = {
    project: 'shop',
    environment: 'staging',
    identity: { admin: true, permissions: [], project_roles: [] } as unknown as Identity,
    can: () => true,
    syncScope: () => {},
  }
  for (const initial of [{ disconnect: true }, { disconnect: true, application: 'a' }]) {
    const html = render(
      <QueryClientProvider client={cache}>
        <ScopeContext.Provider value={scope}>
          <ModelConnect id={target.id} initial={initial} />
        </ScopeContext.Provider>
      </QueryClientProvider>,
    )
    assert.match(html, /does not name an application to disconnect/)
    assert.match(html, /<a [^>]*href="\/models\/b{32}\?[^>]*>Back to qwen3-8b/)
    assert.equal(html.includes('<form'), false)
  }
})

test('failed models lead the list and say their endpoint is not available', () => {
  const models = [
    model({ name: 'one' }),
    model({ name: 'two', status: 'error' }),
    model({ name: 'three', status: 'loading' }),
    model({ name: 'four', status: 'error' }),
  ]
  assert.deepEqual(
    failedFirst(models).map((item) => item.name),
    ['two', 'four', 'one', 'three'],
  )
  for (const status of ['error', 'stopped'] as const)
    assert.match(render(<ModelCard model={model({ status })} />), />Not available</)
  assert.match(render(<ModelCard model={model({ status: 'loading' })} />), /No endpoint yet/)
  assert.match(render(<ModelCard model={model()} />), /<a [^>]*title="qwen3-8b"/)
})

test('making the gateway public states what becomes reachable and needs a confirmation', () => {
  const exposure = (value: boolean) =>
    render(
      <GatewayExposure
        plan={{ public: value }}
        hostname="models.example.test"
        acknowledged={false}
        onAcknowledge={() => {}}
      />,
    )
  const html = exposure(true)
  assert.match(html, /Anyone on the internet will be able to reach https:\/\/models\.example\.test/)
  assert.match(html, /\/v1\/chat\/completions/)
  assert.match(html, /type="checkbox"/)
  assert.match(exposure(false), /stops answering from the internet/)
})

test('the catalog reports an unreadable inventory as unknown and filters by type and fit', () => {
  const entry = (id: string, kind: 'chat' | 'embedding', verdict?: ModelFit['verdict']) =>
    ({
      id,
      name: id,
      family: id,
      kind,
      description: 'Description',
      parameters: '8B',
      license: 'Apache 2.0',
      license_url: 'https://example.test/license',
      context_length: 32768,
      default_context: 8192,
      contexts: [8192],
      gpu_recommended: false,
      default_quant: 'Q4',
      quants: [
        {
          name: 'Q4',
          reference: id,
          digest: 'a'.repeat(64),
          download_bytes: 5 * gib,
          minimum_ram_bytes: 7 * gib,
          minimum_vram_bytes: 6 * gib,
          fit: verdict && fit({ verdict, reasons: ['Short of memory.'] }),
        },
      ],
    }) as ModelCatalogEntry
  const items = [
    entry('one', 'chat', 'fits'),
    entry('two', 'chat', 'does_not_fit'),
    entry('three', 'embedding'),
  ]
  const ids = (kind: string, fits: boolean) =>
    filterCatalog(items, kind, fits).map((item) => item.id)
  assert.deepEqual(ids('', false), ['one', 'two', 'three'])
  assert.deepEqual(ids('chat', true), ['one'])
  assert.deepEqual(ids('embedding', true), [])
  const card = (item: ModelCatalogEntry, canDeploy = true) =>
    render(
      <CatalogEntry entry={item} search={{ project: '', environment: '' }} canDeploy={canDeploy} />,
    )
  assert.match(card(items[1]), /Does not fit[\s\S]*Short of memory\./)
  assert.match(card(items[2]), /Cannot tell[\s\S]*could not be read/)
  assert.match(card(items[0]), /5\.0 GiB download[\s\S]*Fits on CPU/)
  assert.equal(card(items[0], false).includes('Deploy'), false)
})

test('the catalog fit is shown only for the settings it was made for', () => {
  const quant = {
    name: 'Q4',
    reference: 'qwen3:8b',
    digest: 'a'.repeat(64),
    download_bytes: 5 * gib,
    minimum_ram_bytes: 7 * gib,
    minimum_vram_bytes: 6 * gib,
    fit: fit(),
  }
  const entry = {
    id: 'qwen3-8b',
    default_context: 8192,
    parameters: '8B',
    license: 'Apache 2.0',
    license_url: 'https://example.test/license',
    quants: [quant],
  } as unknown as ModelCatalogEntry
  const badge = (patch: Partial<ModelPlan['request']>) =>
    render(<SelectedFit request={{ ...plan().request, ...patch }} entry={entry} quant={quant} />)
  for (const same of [{}, { context: 8192, accelerator: 'auto' as const }]) {
    assert.match(badge(same), />Fits</)
    assert.equal(badge(same).includes('Review checks these settings'), false)
  }
  for (const other of [{ context: 32768 }, { accelerator: 'gpu' as const }, { node: 'worker-1' }]) {
    assert.match(badge(other), /Review checks these settings/)
    assert.equal(badge(other).includes('Fits'), false)
  }
})

test('model writes follow project access and polling speeds up while a model changes', () => {
  const identity = (role: string, application = '') =>
    ({
      admin: false,
      credential_type: 'browser',
      permissions: [],
      application,
      project_roles: [{ project: 'shop', role }],
    }) as unknown as Identity
  assert.equal(canManageModels(identity('developer'), 'shop'), true)
  assert.equal(canManageModels(identity('viewer'), 'shop'), false)
  assert.equal(canManageModels(identity('developer'), 'other'), false)
  assert.equal(canManageModels(identity('developer', 'web'), 'shop'), false)
  assert.equal(modelPollInterval([model()]), 5000)
  assert.equal(modelPollInterval([model(), model({ status: 'downloading' })]), 2000)
})

test('Personal Agents offer running chat models and disable a short context', () => {
  const model = (name: string, context: number, patch = {}) =>
    ({ name, desired: 'running', selection: { kind: 'chat', context }, ...patch }) as Model
  assert.deepEqual(
    agentModelOptions([
      model('small', 8192),
      model('large', 32768),
      model('off', 32768, { desired: 'stopped' }),
      model('vectors', 32768, { selection: { kind: 'embedding', context: 32768 } }),
    ]),
    [
      { value: 'small', label: 'small · 8,192 tokens', disabled: true },
      { value: 'large', label: 'large · 32,768 tokens', disabled: false },
    ],
  )
})

const hubCommit = '4f1c0b7a9d3e2c5f6a8b1d0e7c9f3a2b5d4e6f80'
const hubFile = 'e'.repeat(64)
const fromHub = (patch: object = {}) => {
  const value = plan()
  value.request = { ...value.request, catalog_id: 'hf.co/maker/Notes-8B-GGUF', commit: hubCommit }
  value.selection = {
    ...value.selection,
    catalog_id: 'hf.co/maker/Notes-8B-GGUF',
    digest: hubFile,
    hugging_face: {
      repository: 'maker/Notes-8B-GGUF',
      revision: 'main',
      commit: hubCommit,
      files: [{ path: 'Notes-8B-Q8_0.gguf', bytes: 8 * gib, sha256: hubFile }],
      architecture: 'llama',
      kind: 'chat',
      parameters: 8e9,
      context_length: 40960,
      bytes_per_token: 1000,
      chat_template: true,
      license: '',
      gated: 'manual',
      ...patch,
    },
  } as ModelPlan['selection']
  return value
}

test('the review of a Hugging Face model names its publisher, license, access and exact files', () => {
  const html = review(fromHub())
  for (const text of [
    /<dt>Publisher<\/dt><dd>maker/,
    /<dt>License<\/dt><dd>Not stated/,
    /<dt>Access<\/dt><dd>Gated\. The publisher approves each request\./,
    new RegExp(`${hubCommit}<\/code> from main`),
    /Notes-8B-Q8_0\.gguf[\s\S]*8\.0 GiB/,
    new RegExp(hubFile),
    /href="https:\/\/huggingface\.co\/maker\/Notes-8B-GGUF"/,
  ])
    assert.match(html, text)
  assert.equal(review(plan()).includes('Publisher'), false, 'catalog models have no such section')
})

test('a repository without GGUF offers conversions with their publisher and deploys nothing', () => {
  const found: HuggingFaceModel = {
    repository: 'maker/Notes-8B',
    publisher: 'maker',
    revision: 'main',
    commit: hubCommit,
    license: 'mit',
    gated: 'no',
    private: false,
    token_used: false,
    token_saved: false,
    downloads: 10,
    base_models: [],
    unlisted_files: 0,
    inventory_available: true,
    chat_template: false,
    problem: { code: 'hugging_face_no_gguf', message: 'maker/Notes-8B has no GGUF file.' },
    conversions: [
      { repository: 'other/Notes-8B-GGUF', publisher: 'other', downloads: 1200, gated: true },
    ],
  }
  const result = (value: HuggingFaceModel) =>
    render(
      <HubResult
        model={value}
        scope={{ project: 'shop', environment: 'staging' }}
        onLookup={() => {}}
      />,
    )
  const html = result(found)
  assert.match(html, /has no GGUF file\./)
  assert.match(html, /Published by other[\s\S]*1,200 downloads[\s\S]*Gated/)
  assert.match(html, /aria-label="Look up other\/Notes-8B-GGUF"/)
  assert.equal(/Deploy|base model/.test(html), false)
  assert.match(result({ ...found, conversions: [] }), /lists no GGUF conversion/)

  const link = result({
    ...found,
    problem: undefined,
    selected_quant: 'Q4_K_M',
    suggested_quant: 'Q4_K_M',
    entry: {
      id: 'hf.co/maker/Notes-8B',
      name: 'Notes-8B',
      kind: 'chat',
      parameters: '8B',
      context_length: 40960,
      quants: [{ name: 'Q4_K_M', download_bytes: 5 * gib, fit: fit() }],
    } as unknown as ModelCatalogEntry,
  })
  assert.match(link, /Suggested/)
  assert.match(link, new RegExp(`href="[^"]*quant=Q4_K_M[^"]*commit=${hubCommit}`))
  assert.match(link, /no chat template/)
})

test('a version is suggested only when it fits, and comes before everything else', () => {
  const show = (patch: Partial<HuggingFaceModel>) =>
    render(
      <HubResult
        model={
          {
            repository: 'maker/Notes-8B',
            publisher: 'maker',
            revision: 'main',
            commit: hubCommit,
            license: 'mit',
            gated: 'no',
            unlisted_files: 0,
            inventory_available: true,
            chat_template: true,
            conversions: [],
            entry: {
              id: 'hf.co/maker/Notes-8B',
              name: 'Notes-8B',
              kind: 'chat',
              parameters: '8B',
              context_length: 40960,
              quants: ['Q3_K_M', 'Q4_K_M', 'Q8_0'].map((name) => ({
                name,
                download_bytes: 5 * gib,
                fit: fit(),
              })),
            },
            ...patch,
          } as unknown as HuggingFaceModel
        }
        scope={{ project: 'shop', environment: 'staging' }}
        onLookup={() => {}}
      />,
    )
  const smaller = show({ suggested_quant: 'Q3_K_M', selected_quant: 'Q8_0' })
  assert.match(smaller, /Q3_K_M[^Q]*Suggested/)
  assert.match(smaller, /Q8_0[^Q]*From your link/)
  assert.equal(smaller.match(/Suggested/g)?.length, 1)
  assert.equal(smaller.includes('No version is known to fit'), false)
  assert.ok(smaller.indexOf('quant=Q3_K_M') < smaller.indexOf(hubCommit.slice(0, 12) + '</code>'))

  const none = show({})
  assert.match(none, /No version is known to fit on a server here/)
  assert.equal(/Suggested|From your link/.test(none), false)
  const unknown = show({ inventory_available: false })
  assert.match(unknown, /Fit is unknown right now/)
  assert.equal(unknown.includes('No version is known to fit'), false)
})

test('a saved token is called accepted only when Hugging Face said so', () => {
  assert.match(tokenSaved({ confirmed: true }), /^Hugging Face accepted the token/)
  for (const answer of [{ confirmed: false }, {}]) {
    assert.match(tokenSaved(answer), /could not confirm that it is valid/)
    assert.equal(tokenSaved(answer).includes('accepted'), false)
  }
})

test('the token field stays closed until it is needed and never shows a value', () => {
  const token = (needed: boolean) =>
    render(
      <QueryClientProvider client={new QueryClient()}>
        <HuggingFaceToken
          project="shop"
          environment="staging"
          needed={needed}
          onChanged={() => false}
        />
      </QueryClientProvider>,
    )
  assert.equal(/<details[^>]* open/.test(token(false)), false)
  assert.match(token(true), /<details[^>]* open/)
  assert.match(token(true), /<input[^>]*type="password"[^>]*value=""/)
  assert.match(token(false), /optional/)
  assert.equal(/optional/.test(token(true)), false)
})

test('Hugging Face names become safe model names, links and context choices', () => {
  assert.equal(defaultModelName('hf.co/maker/Llama_3.2-1B-Instruct-GGUF'), 'llama-3-2-1b-instruct')
  assert.equal(defaultModelName('hf.co/maker/7-GGUF'), '')
  for (const typed of [
    'maker/Tiny',
    'hf.co/maker/Tiny:Q4',
    'https://huggingface.co/maker/Tiny/tree/main',
  ])
    assert.equal(hubPage(typed), 'https://huggingface.co/maker/Tiny')
  for (const typed of ['javascript:alert(1)', 'https://example.test/', ''])
    assert.equal(hubPage(typed), 'https://huggingface.co')
  assert.match(hubPage('https://example.test/maker/Tiny'), /^https:\/\/huggingface\.co(\/|$)/)
  assert.deepEqual(hubContexts(10000), [2048, 4096, 8192])
  assert.deepEqual(hubContexts(512), [512])
})

test('a suggested catalog model drops the revision and commit of the Hugging Face one', () => {
  const next = applySuggestion(fromHub().request, { catalog_id: 'qwen3-0.6b', message: '' })
  assert.equal(next.commit, undefined)
  assert.equal(next.revision, undefined)
  assert.equal(applySuggestion(fromHub().request, { quant: 'Q4', message: '' }).commit, hubCommit)
})

test('a Hugging Face model says what changed and where a missing token goes', () => {
  const attention = (patch: Partial<Model>) =>
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ModelAttention
          model={model({ status: 'error', selection: fromHub().selection, ...patch })}
          canManage
        />
      </QueryClientProvider>,
    )
  const moved = attention({ error_code: 'upstream_changed', upstream_digest: 'f'.repeat(64) })
  assert.match(moved, /SHA-256 on Hugging Face now/)
  assert.match(moved, /do not approve it\./)
  assert.equal(moved.includes('update Hakopod instead'), false)
  assert.match(attention({ error_code: 'access_denied' }), /href="[^"]*hugging-face[^"]*token=true/)
})
