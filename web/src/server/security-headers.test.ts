import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { newNonce, pagePolicy, secure } from './security-headers.ts'

test('every kind of answer gets the protection headers', () => {
  const answers = [
    Response.redirect('https://dashboard.example/login'),
    new Response('<!doctype html>', { headers: { 'Referrer-Policy': 'same-origin' } }),
    new Response(null, { status: 204 }),
  ]
  for (const answer of answers) {
    const own = answer.headers.get('Referrer-Policy')
    const result = secure(answer)
    assert.equal(result.status, answer.status)
    assert.equal(result.headers.get('Location'), answer.headers.get('Location'))
    assert.equal(result.headers.get('X-Frame-Options'), 'DENY')
    assert.equal(result.headers.get('X-Content-Type-Options'), 'nosniff')
    assert.equal(result.headers.get('Referrer-Policy'), own || 'no-referrer')
    const policy = result.headers.get('Content-Security-Policy')?.split('; ')
    for (const rule of [
      "frame-ancestors 'none'",
      "base-uri 'none'",
      "object-src 'none'",
      "form-action 'self' https://github.com",
    ])
      assert.ok(policy?.includes(rule), rule)
  }
})

test('a page runs only its own scripts', () => {
  const nonce = newNonce()
  assert.notEqual(nonce, newNonce())
  const policy = pagePolicy(nonce)
  const rules = policy.split('; ')
  assert.ok(rules.includes(`script-src 'self' 'nonce-${nonce}'`))
  assert.ok(rules.includes("frame-ancestors 'none'"))
  assert.ok(!policy.includes('unsafe-eval'))
  const page = secure(new Response('', { headers: { 'Content-Security-Policy': policy } }))
  assert.equal(page.headers.get('Content-Security-Policy'), policy)
})

test('both launchers add the headers to static files', () => {
  for (const launcher of ['../../scripts/serve.mjs', '../../../installer/serve.mjs']) {
    let source: string
    try {
      source = readFileSync(new URL(launcher, import.meta.url), 'utf8')
    } catch (error) {
      // An edition can build from a copy of web/ without the installer.
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') continue
      throw error
    }
    const middleware = source.slice(source.indexOf('middleware: ['))
    const first = middleware
      .split('\n')
      .slice(1)
      .find((line) => !line.trim().startsWith('//'))
    assert.equal(
      first?.trim(),
      'async (_request, next) => application.secure(await next()),',
      launcher,
    )
  }
})
