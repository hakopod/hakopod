import assert from 'node:assert/strict'
import test from 'node:test'
import type { ReactElement, ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import {
  ComposeImport,
  ConversionNotes,
  ImportError,
  ImportSourceField,
  importInput,
  type ImportSource,
} from './compose-import'

const field = (source: ImportSource, disabled = false, onSource = (_: ImportSource) => {}) => (
  <ImportSourceField
    source={source}
    command={'docker run -d \\\n  nginx'}
    disabled={disabled}
    onSource={onSource}
    onCommand={() => {}}
  />
)

test('the importer offers a Compose file and a docker run command', () => {
  const html = renderToStaticMarkup(
    <ComposeImport project="demo" environment="development" name="" onUse={() => {}} />,
  )
  assert.match(html, /role="group" aria-label="Import from"/)
  assert.match(html, /aria-pressed="true"[^>]*>(?:(?!<\/button>).)*Compose file<\/button>/)
  assert.match(html, /aria-pressed="false"[^>]*>(?:(?!<\/button>).)*docker run command<\/button>/)
  assert.match(html, /Docker Compose YAML/)
  assert.match(html, /<button[^>]*disabled=""[^>]*>Generate config\.toml/)
  assert.match(html, /Generating saves passwords[^<]*right away\.[^<]*Nothing is deployed\./)
  assert.doesNotMatch(html, /at review/)
  assert.match(html, /<p class="sr-only" role="status"><\/p>/)
  assert.match(html, /justify-self-start[^>]*aria-label="Import from"/)
})

test('conversion notes are one list, and several problems are listed on the page', () => {
  const notes = renderToStaticMarkup(<ConversionNotes notes={['first', 'second']} />)
  assert.equal(notes.match(/hako-note/g)?.length, 1)
  assert.match(notes, /<ul class="[^"]*gap-3[^"]*"[^>]*><li>first<\/li><li>second<\/li><\/ul>/)
  assert.equal(renderToStaticMarkup(<ConversionNotes notes={[]} />), '')
  const error = renderToStaticMarkup(<ImportError error={'2 parts\n--gpus: no\n-u: no'} />)
  assert.match(error, /role="alert"/)
  assert.match(error, /2 parts:<\/span><ul><li>--gpus: no<\/li><li>-u: no<\/li><\/ul>/)
  assert.doesNotMatch(renderToStaticMarkup(<ImportError error="-u: no" />), /<li>/)
})

test('the docker run field keeps the command and shows an example', () => {
  const html = renderToStaticMarkup(field('run'))
  assert.match(html, /<textarea[^>]*placeholder="docker run -d --name uptime-kuma \\/)
  assert.match(html, />docker run -d \\\n {2}nginx<\/textarea>/)
  assert.doesNotMatch(renderToStaticMarkup(field('compose')), /<textarea/)
  assert.equal(renderToStaticMarkup(field('run', true)).match(/disabled=""/g)?.length, 3)
})

test('each choice selects its own source', () => {
  const chosen: ImportSource[] = []
  const visit = (node: ReactNode) => {
    if (Array.isArray(node)) return node.forEach(visit)
    if (!node || typeof node !== 'object' || !('props' in node)) return
    const { type, props } = node as ReactElement<{ onClick?: () => void; children?: ReactNode }>
    if (type === 'button') props.onClick?.()
    visit(props.children)
  }
  visit(ImportSourceField(field('compose', false, (source) => chosen.push(source)).props))
  assert.deepEqual(chosen, ['compose', 'run'])
})

test('only the chosen source is sent, and the other text stays unchanged', () => {
  const typed = {
    yaml: 'services: {}',
    command: 'docker run nginx',
    variables: [
      { id: 'a', name: 'TAG', value: '1' },
      { id: 'b', name: '', value: '' },
    ],
  }
  assert.deepEqual(importInput('run', typed), { docker_run: 'docker run nginx' })
  const compose = importInput('compose', typed)
  assert.equal(compose.yaml, 'services: {}')
  assert.deepEqual({ ...compose.variables }, { TAG: '1' })
  assert.equal('docker_run' in compose, false)
  // An unfinished Compose variable must not block a docker run import.
  const unfinished = { ...typed, variables: [{ id: 'a', name: '9BAD', value: '1' }] }
  assert.throws(() => importInput('compose', unfinished))
  assert.deepEqual(importInput('run', unfinished), { docker_run: 'docker run nginx' })
  assert.equal(typed.yaml, 'services: {}')
})
