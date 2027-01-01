import test from 'node:test'
import assert from 'node:assert/strict'
import { renderToStaticMarkup } from 'react-dom/server'
import type { components } from '../lib/api.generated'
import { WorkflowAttention, workflowState } from './build-summary'

const build = {
  provider: 'github',
  repository: 'acme/storefront',
  branch: 'main',
  auto_build: true,
  revision: 2,
  installed_revision: 0,
  can_install: false,
} as components['schemas']['BuildDetail']
const text = (values: Partial<typeof build>) =>
  renderToStaticMarkup(<WorkflowAttention build={{ ...build, ...values }} />).replace(
    /<[^>]+>/g,
    '',
  )

test('a build that an upgrade stopped says so, and who can start it again', () => {
  const stopped = { approval_ended_at: '2027-01-01T10:00:00Z' }
  assert.equal(workflowState({ ...build, ...stopped }).status, 'Stopped, needs approval')
  assert.match(text(stopped), /stopped until an administrator approves it/)
  assert.match(text(stopped), /Pushes no longer build or deploy/)
  assert.match(text(stopped), /Ask an installation administrator/)
  assert.match(text({ ...stopped, can_install: true }), /review and install the workflow/)
  // A new installation approves it, even if an old marker came along.
  assert.equal(workflowState({ ...build, ...stopped, installed_revision: 2 }).installed, true)
})

test('a build without an installed workflow is not called stopped, and shows an ignored push', () => {
  assert.equal(workflowState(build).status, 'Workflow not installed')
  assert.doesNotMatch(text({}), /stopped|was not built/)
  const ignored = text({
    ignored_push_at: '2027-01-01T10:00:00Z',
    ignored_push_commit: '0123456789abcdef',
  })
  assert.match(ignored, /The push of 012345678 to main was not built/)
})
