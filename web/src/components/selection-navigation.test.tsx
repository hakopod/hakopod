import assert from 'node:assert/strict'
import test from 'node:test'
import { renderToStaticMarkup } from 'react-dom/server'
import { parentNavigation, resourceApplicationID } from '../lib/navigation'
import { canCreateEnvironment } from '../lib/scope'
import type { Identity } from '../lib/types'
import { SelectField } from './ui/select'

test('select fields preserve an empty choice and submitted external values', () => {
  for (const value of ['', 'option-0', 'private-registry']) {
    const label = value === '' ? 'No registry' : value
    const html = renderToStaticMarkup(
      <form>
        <SelectField
          name="registry"
          label="Registry credential"
          value={value}
          onValueChange={() => {}}
          options={[
            { value: '', label: 'No registry' },
            { value: 'option-0', label: 'option-0' },
            { value: 'private-registry', label: 'private-registry' },
          ]}
        />
      </form>,
    )
    const trigger = html.match(/<button\b[^>]*>[\s\S]*?<\/button>/)?.[0] || ''
    assert.match(trigger, /type="button"/)
    assert.match(trigger, /role="combobox"/)
    assert.match(trigger, /aria-label="Registry credential"/)
    assert.ok(trigger.includes(`>${label}<`), 'the selected label is available before hydration')
    const submitted = html.match(/<input\b[^>]*name="registry"[^>]*>/)?.[0] || ''
    assert.ok(submitted.includes(`value="${value}"`), 'form submission preserves the API value')
    assert.equal((html.match(/name="registry"/g) || []).length, 1)
  }
})

test('required empty selection and disabled fields retain form semantics', () => {
  for (const disabled of [false, true]) {
    const html = renderToStaticMarkup(
      <form>
        <SelectField
          label="Database"
          name="database"
          value=""
          onValueChange={() => {}}
          required
          disabled={disabled}
          options={[
            { value: '', label: 'Choose a database' },
            { value: 'unavailable', label: 'Database unavailable', disabled: true },
          ]}
        />
      </form>,
    )
    const trigger = html.match(/<button\b[^>]*>/)?.[0] || ''
    const formControl = html.match(/<select\b[^>]*>/)?.[0] || ''
    assert.match(trigger, /aria-required="true"/)
    assert.match(trigger, /data-placeholder=""/)
    assert.match(formControl, /required=""/)
    assert.equal(trigger.includes('disabled=""'), disabled)
    assert.equal(formControl.includes('disabled=""'), disabled)
    const submitted = html.match(/<input\b[^>]*name="database"[^>]*>/)?.[0] || ''
    assert.equal(submitted.includes('disabled=""'), disabled)
  }
})

test('parent navigation uses route context without relying on browser history', () => {
  assert.deepEqual(parentNavigation('/workspaces/database-review/cluster'), { to: '/workspaces/database-review', label: 'Back to workspace' })
  const databaseScope = { project: 'connection-project', environment: 'staging' }
  for (const route of ['/databases/external/new', '/databases/external/connection-id'])
    assert.deepEqual(parentNavigation(route, {}, undefined, databaseScope), { to: '/databases', label: 'Back to databases', search: databaseScope })
  for (const route of ['/databases/external/connection-id/edit', '/databases/external/connection-id/connect'])
    assert.deepEqual(parentNavigation(route, { project: 'stale-project' }, undefined, databaseScope), { to: '/databases/external/connection-id', label: 'Back to connection', search: databaseScope })
  for (const route of ['/models/catalog', '/models/gateway', '/models/model-id'])
    assert.deepEqual(parentNavigation(route, { project: 'stale-project' }, undefined, databaseScope), { to: '/models', label: 'Back to models', search: databaseScope })
  for (const route of ['/models/new', '/models/hugging-face'])
    assert.deepEqual(parentNavigation(route, {}, undefined, databaseScope), { to: '/models/catalog', label: 'Back to model catalog', search: databaseScope })
  for (const route of ['/models/model-id/connect', '/models/model-id/context'])
    assert.deepEqual(parentNavigation(route, {}, undefined, databaseScope), { to: '/models/model-id', label: 'Back to model', search: databaseScope })
  assert.equal(parentNavigation('/models'), null)
  assert.equal(parentNavigation('/'), null)
  assert.equal(parentNavigation('/networks'), null)
  for (const route of ['/platforms/new', '/platforms/new/secrets-2', '/platforms/resource-id'])
    assert.deepEqual(parentNavigation(route, { project: 'stale-project' }, undefined, databaseScope), { to: '/platforms', label: 'Back to platforms', search: databaseScope })
  for (const route of ['/platforms/resource-id/backup', '/platforms/resource-id/restore'])
    assert.deepEqual(parentNavigation(route, { project: 'stale-project' }, undefined, databaseScope), { to: '/platforms/resource-id', label: 'Back to platform', search: { ...databaseScope, tab: 'recovery' } })
  assert.deepEqual(parentNavigation('/platforms/resource-id/configure/secrets-2', {}, undefined, databaseScope), { to: '/platforms/resource-id', label: 'Back to platform', search: { ...databaseScope, tab: 'configuration' } })
  assert.deepEqual(parentNavigation('/platforms/resource-id/backup', { project: 'stale-project' }), { to: '/platforms/resource-id', label: 'Back to platform', search: { tab: 'recovery' } })
  assert.deepEqual(parentNavigation('/settings/edge'), {
    to: '/settings',
    label: 'Back to settings',
    search: { tab: 'edge' },
  })
  assert.deepEqual(parentNavigation('/applications/example', { service: 'worker', tab: 'logs' }), {
    to: '/applications/example',
    label: 'Back to application',
    search: { tab: 'services' },
  })
  for (const route of ['configure', 'environment']) {
    assert.deepEqual(parentNavigation(`/applications/example/${route}`, { service: 'worker' }), {
      to: '/applications/example',
      label: 'Back to service',
      search: { tab: route === 'environment' ? 'environment' : 'settings', service: 'worker' },
    })
  }
  assert.deepEqual(parentNavigation('/applications/example/domains', { service: 'web' }), {
    to: '/applications/example',
    label: 'Back to service',
    search: { tab: 'network', service: 'web' },
  })
  assert.deepEqual(parentNavigation('/applications/example/domains'), {
    to: '/applications/example',
    label: 'Back to application',
    search: { tab: 'networking' },
  })
  assert.deepEqual(parentNavigation('/applications/example/source'), {
    to: '/applications/example',
    label: 'Back to application',
    search: { tab: 'source' },
  })
  assert.deepEqual(parentNavigation('/deployments/release', {}, 'example'), {
    to: '/applications/example',
    label: 'Back to application',
    search: { tab: 'deployments' },
  })
  assert.deepEqual(parentNavigation('/deployments/release'), {
    to: '/',
    label: 'Back to projects',
  })
  assert.deepEqual(parentNavigation('/networks/private/connect'), {
    to: '/networks/private',
    label: 'Back to network',
  })
  for (const route of ['/networks/private', '/networks/new'])
    assert.deepEqual(parentNavigation(route), { to: '/networks', label: 'Back to networks' })
  assert.deepEqual(parentNavigation('/builds/source/edit'), {
    to: '/builds/source',
    label: 'Back to build',
  })
  assert.deepEqual(parentNavigation('/builds/new', { application: 'example' }), {
    to: '/applications/example',
    label: 'Back to application',
    search: { tab: 'source' },
  })
  for (const tab of ['destinations', 'schedules', 'artifacts'])
    assert.deepEqual(parentNavigation(`/backups/${tab}/example/edit`), {
      to: '/backups',
      label: 'Back to backups',
      search: { tab },
    })
  assert.deepEqual(parentNavigation('/infrastructure/nodes/worker/terminal'), {
    to: '/infrastructure',
    label: 'Back to infrastructure',
    search: { tab: 'nodes' },
  })
  assert.deepEqual(parentNavigation('/settings/integrations/github'), {
    to: '/settings',
    label: 'Back to settings',
    search: { tab: 'github' },
  })
  assert.deepEqual(
    parentNavigation('/alarms/settings', {
      project: 'team-a',
      environment: 'staging',
      application_id: 'example',
      token: 'omit',
    }),
    {
      to: '/alarms',
      label: 'Back to alarms',
      search: { project: 'team-a', environment: 'staging', application_id: 'example' },
    },
  )
  assert.deepEqual(
    parentNavigation('/templates/database', { q: 'data', category: 'database', token: 'omit' }),
    {
      to: '/templates',
      label: 'Back to catalog',
      search: { q: 'data', category: 'database' },
    },
  )
})

test('project navigation returns to its URL scope and has a safe unscoped fallback', () => {
  assert.deepEqual(parentNavigation('/projects/production', { environment: 'staging' }), {
    to: '/',
    label: 'Back to projects',
  })
  for (const path of [
    '/applications/example',
    '/applications/new',
    '/applications/import',
    '/applications/migrate',
  ]) {
    assert.deepEqual(
      parentNavigation(path, {}, undefined, { project: 'team/a', environment: 'staging' }),
      {
        to: '/projects/team%2Fa',
        label: 'Back to applications',
        search: { environment: 'staging' },
      },
    )
    assert.deepEqual(parentNavigation(path), { to: '/', label: 'Back to projects' })
  }
})

test('environment creation is available to project owners but never scoped viewers or developers', () => {
  const identity: Identity = {
    id: 'member',
    name: 'Member',
    admin: false,
    owner: false,
    credential_type: 'browser',
    permissions: ['admin'],
    project: '',
    environment: '',
    project_roles: [{ project: 'personal', role: 'admin' }],
  }
  assert.equal(canCreateEnvironment(identity, 'personal'), true)
  assert.equal(canCreateEnvironment(identity, 'unrelated'), false)
  assert.equal(canCreateEnvironment({ ...identity, admin: true }, 'unrelated'), true)
  for (const role of ['developer', 'viewer'])
    assert.equal(
      canCreateEnvironment(
        { ...identity, project_roles: [{ project: 'personal', role }] },
        'personal',
      ),
      false,
    )
  assert.equal(canCreateEnvironment({ ...identity, project: 'other' }, 'personal'), false)
  assert.equal(canCreateEnvironment({ ...identity, environment: 'development' }, 'personal'), false)
  assert.equal(canCreateEnvironment({ ...identity, application: 'example' }, 'personal'), false)
  assert.equal(canCreateEnvironment({ ...identity, credential_type: 'machine' }, 'personal'), false)
  assert.equal(canCreateEnvironment(identity, ''), false)
})

test('runner setup and service navigation resolve the loaded application before browser preferences', () => {
  assert.deepEqual(
    parentNavigation('/templates/managed-actions', {
      application: 'pool/in-narstri',
      runner: 'runner',
    }),
    {
      to: '/applications/pool%2Fin-narstri',
      label: 'Back to service',
      search: { tab: 'overview', service: 'runner' },
    },
  )
  assert.deepEqual(
    parentNavigation('/templates/managed-actions', { application: 'pool-in-narstri' }),
    {
      to: '/applications/pool-in-narstri',
      label: 'Back to application',
      search: { tab: 'overview' },
    },
  )
  assert.equal(parentNavigation('/templates/managed-actions')?.to, '/templates')
  assert.equal(
    parentNavigation('/templates/postgres', { application: 'pool-in-narstri', runner: 'runner' })
      ?.to,
    '/templates',
  )
  assert.equal(
    resourceApplicationID('/templates/managed-actions', {
      application: 'pool-in-narstri',
      runner: 'runner',
    }),
    'pool-in-narstri',
  )
  assert.equal(
    resourceApplicationID('/templates', { application: 'pool-in-narstri' }),
    'pool-in-narstri',
  )
  assert.equal(resourceApplicationID('/applications/pool-in-narstri', {}), 'pool-in-narstri')
  assert.equal(resourceApplicationID('/applications/migrate', { id: 'a'.repeat(32) }), undefined)
  assert.equal(
    resourceApplicationID('/applications/pool-in-narstri/configure', { application: 'wrong' }),
    'pool-in-narstri',
  )
  assert.equal(
    resourceApplicationID('/builds/new', { application: 'pool-in-narstri' }),
    'pool-in-narstri',
  )
  assert.equal(resourceApplicationID('/templates/managed-actions', { project: 'demo' }), undefined)
  assert.equal(resourceApplicationID('/templates/managed-actions', { application: 123 }), undefined)
  assert.equal(resourceApplicationID('/applications/new', {}), undefined)
})
