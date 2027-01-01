import assert from 'node:assert/strict'
import { once } from 'node:events'
import { createServer, request as httpRequest, type IncomingMessage } from 'node:http'
import { connect, type AddressInfo } from 'node:net'
import test from 'node:test'
import { serve } from 'srvx/node'
import { proxy } from './api-proxy.ts'
import {
  answered,
  apiTimeout,
  boundedBytes,
  copyLength,
  peerNetwork,
  publicBodyLimit,
  streamedBody,
  withRequestBodies,
} from './request-body.ts'

const MiB = 1024 * 1024
const turn = () => new Promise((resolve) => setTimeout(resolve, 5))

/** A body that has sent some bytes and stays open until it is finished or dropped. */
function openBody(bytes: number, headers: HeadersInit = {}) {
  let control!: ReadableStreamDefaultController<Uint8Array<ArrayBuffer>>
  const input = {
    cancelled: false,
    headers: new Headers(headers),
    body: new ReadableStream<Uint8Array<ArrayBuffer>>({
      start(controller) {
        control = controller
        if (bytes) controller.enqueue(new Uint8Array(bytes))
      },
      cancel() {
        input.cancelled = true
      },
    }),
    send: (size: number) => control.enqueue(new Uint8Array(size)),
    finish: () => control.close(),
  }
  return input
}
const completeBody = (bytes: number) => {
  const input = openBody(bytes)
  input.finish()
  return input
}

test('one IPv4 address or one IPv6 network is one sender', () => {
  assert.equal(peerNetwork(undefined), 'unknown')
  assert.equal(peerNetwork('192.0.2.7'), '192.0.2.7')
  assert.equal(peerNetwork('::ffff:192.0.2.7'), '192.0.2.7')
  assert.equal(peerNetwork('2001:db8:1:2:3:4:5:6'), peerNetwork('2001:db8:1:2::9'))
  assert.equal(peerNetwork('2001:0db8:0001:0002::9'), peerNetwork('2001:db8:1:2::9'))
  assert.notEqual(peerNetwork('2001:db8:1:2::9'), peerNetwork('2001:db8:1:3::9'))
  assert.equal(peerNetwork('fe80::1%en0'), peerNetwork('fe80::2%en1'))
})

test('unfinished bodies give way to a new body from the same or another sender', async () => {
  const held = Array.from({ length: 20 }, () => openBody(512 * 1024))
  const reads = held.map((input) =>
    withRequestBodies({ ip: '192.0.2.1' }, () => boundedBytes(input, 512 * 1024)).then(
      () => 'read',
      () => 'dropped',
    ),
  )
  await turn()
  assert.equal(held.filter((input) => !input.cancelled).length, 16)
  assert.deepEqual(
    held.slice(0, 4).map((input) => input.cancelled),
    [true, true, true, true],
    'the oldest bodies are dropped first',
  )
  for (const address of ['192.0.2.1', '192.0.2.2']) {
    const bytes = await withRequestBodies({ ip: address }, () =>
      boundedBytes(completeBody(20000), 512 * 1024),
    )
    assert.equal(bytes?.byteLength, 20000)
  }
  held.filter((input) => !input.cancelled).forEach((input) => input.finish())
  const results = await Promise.all(reads)
  assert.equal(results.filter((result) => result === 'read').length, 15)
})

test('bodies stay counted until their request is answered', async () => {
  let answer!: () => void
  const answered = new Promise<void>((resolve) => (answer = resolve))
  const requests: Promise<unknown>[] = []
  // Each body is read completely before the next request starts.
  const submit = async (index: number) => {
    let read!: (result: string) => void
    const result = new Promise<string>((resolve) => (read = resolve))
    requests.push(
      withRequestBodies({ ip: `192.0.2.${index}` }, async () => {
        await boundedBytes(completeBody(MiB), MiB)
        read('read')
        await answered
      }).catch(() => read('refused')),
    )
    return result
  }
  const results: string[] = []
  for (let index = 0; index < 40; index++) results.push(await submit(index))
  assert.equal(results.filter((result) => result === 'read').length, 32)
  assert.equal(results.filter((result) => result === 'refused').length, 8)
  // People with a session do not share this budget.
  const session = await withRequestBodies({ ip: '192.0.2.1' }, () =>
    boundedBytes(completeBody(MiB), MiB, 'session-token'),
  )
  assert.equal(session?.byteLength, MiB)
  answer()
  await Promise.all(requests)
  const later = await withRequestBodies({ ip: '192.0.2.1' }, () =>
    boundedBytes(completeBody(MiB), MiB),
  )
  assert.equal(later?.byteLength, MiB)
})

test('a body without a login must arrive within 15 seconds', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const slow = openBody(100)
  const login = openBody(100)
  let result = ''
  void boundedBytes(slow, MiB).then(
    () => (result = 'read'),
    () => (result = 'dropped'),
  )
  const session = boundedBytes(login, MiB, 'session-token')
  await new Promise(setImmediate)
  t.mock.timers.tick(14999)
  await new Promise(setImmediate)
  assert.equal(result, '')
  t.mock.timers.tick(1)
  await new Promise(setImmediate)
  assert.equal(result, 'dropped')
  assert.equal(slow.cancelled, true)
  assert.equal(login.cancelled, false)
  login.finish()
  assert.equal((await session)?.byteLength, 100)
})

test('an API answer is not counted as a request body', async () => {
  for (let index = 0; index < 40; index++) {
    const bytes = await boundedBytes(new Response(new Uint8Array(MiB)), MiB)
    assert.equal(bytes?.byteLength, MiB)
  }
})

test('an early answer stays open until the client has sent its body, within limits', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const settle = async () => {
    for (let index = 0; index < 5; index++) await new Promise(setImmediate)
  }
  const start = async (limit = MiB) => {
    const input = openBody(10)
    const upload = await streamedBody(input, limit, new Headers())
    assert.ok(upload)
    const answer = await upload.answer(new Response('refused', { status: 401 }))
    assert.equal(answer.status, 401)
    let text = ''
    void answer.text().then((value) => (text = value))
    await settle()
    assert.equal(text, '', 'the connection must not close while the client is sending')
    return { input, text: () => text }
  }
  const finished = await start()
  finished.input.send(1000)
  finished.input.finish()
  await settle()
  assert.equal(finished.text(), 'refused')
  assert.equal(finished.input.cancelled, false)

  const stalled = await start()
  t.mock.timers.tick(15000)
  await settle()
  assert.equal(stalled.text(), 'refused')
  assert.equal(stalled.input.cancelled, true)

  const many = []
  for (let index = 0; index < 33; index++) many.push(await start())
  assert.deepEqual(
    many.map(({ input }) => input.cancelled),
    [true, ...Array(32).fill(false)],
    'the oldest gives way when 32 answered uploads are still arriving',
  )
  many.slice(1).forEach(({ input }) => input.finish())
  await settle()

  // In HTTP/2 the end of an answer does not close the connection.
  const multiplexed = await withRequestBodies(
    { runtime: { node: { req: { httpVersion: '2.0', headers: {} } as IncomingMessage } } },
    async () => {
      const input = openBody(10)
      const upload = await streamedBody(input, MiB, new Headers())
      const answer = await upload?.answer(new Response('refused', { status: 401 }))
      const result = { input, text: '' }
      void answer?.text().then((text) => (result.text = text))
      return result
    },
  )
  await settle()
  assert.equal(multiplexed.text, 'refused')
  assert.equal(multiplexed.input.cancelled, false)
  t.mock.timers.tick(15000)
  await settle()
  assert.equal(multiplexed.input.cancelled, true)

  const large = await start(2000)
  large.input.send(2000)
  await settle()
  assert.equal(large.text(), 'refused')
  assert.equal(large.input.cancelled, true)
})

test('the time for the upload does not count as time for the API', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const start = async () => {
    const input = openBody(10)
    const upload = await streamedBody(input, MiB, new Headers())
    assert.ok(upload)
    const signal = apiTimeout(new AbortController().signal, upload)
    const body = new Response(upload.init.body).arrayBuffer()
    return { input, body, signal }
  }
  const slow = await start()
  const endless = await start()
  t.mock.timers.tick(26000)
  slow.input.finish()
  await slow.body
  await new Promise(setImmediate)
  t.mock.timers.tick(34999)
  assert.equal(slow.signal.aborted, false)
  assert.equal(endless.signal.aborted, true)
  t.mock.timers.tick(1)
  assert.equal(slow.signal.aborted, true)
})

test('a length is passed on only when it is the length of the body', () => {
  const length = (answer: Response) => {
    const headers = new Headers()
    copyLength(answer, headers)
    return headers.get('content-length')
  }
  const headers = { 'Content-Length': '2' }
  assert.equal(length(new Response('{}', { headers })), '2')
  assert.equal(length(new Response('{}')), null)
  assert.equal(length(new Response(null, { status: 204 })), null)
  assert.equal(length(new Response(null, { status: 304, headers })), null)
  assert.equal(
    length(new Response('{ }', { headers: { ...headers, 'Content-Encoding': 'gzip' } })),
    null,
  )
})

test('a streamed body without a length stops at the limit', async () => {
  const input = {
    headers: new Headers(),
    body: new ReadableStream<Uint8Array<ArrayBuffer>>({
      pull: (controller) => controller.enqueue(new Uint8Array(1000)),
    }),
  }
  const upload = await streamedBody(input, 4500, new Headers())
  assert.ok(upload)
  await assert.rejects(new Response(upload.init.body).arrayBuffer())
  assert.equal(upload.exceeded, true)
})

test('routes without a login accept only a small body', async (t) => {
  const origin = 'http://127.0.0.1:4173'
  const fetch = t.mock.method(globalThis, 'fetch', async () => {
    throw new Error('must not forward')
  })
  for (const path of [
    'v1/oauth/register',
    'v1/oauth/token',
    'v1/auth/device/start',
    'v1/auth/device/token',
    'auth/passkeys/login/finish',
    'auth/invites/inspect',
  ]) {
    const request = new Request(`${origin}/api/${path}`, {
      method: 'POST',
      headers: { Origin: origin, 'Content-Type': 'application/json' },
      body: 'x'.repeat(publicBodyLimit + 1),
    })
    assert.equal((await proxy({ request, params: { _splat: path } })).status, 413, path)
  }
  assert.equal(fetch.mock.callCount(), 0)
})

test('the API refuses an unknown key before the dashboard has read the body', async (t) => {
  const received: { path: string; declared?: string; bytes: number }[] = []
  let refusedBytes = 0
  const api = createServer((request, response) => {
    const key = request.headers.authorization
    if (key === 'Bearer hp_broken') return void request.socket.destroy()
    if (key !== 'Bearer hp_valid') {
      request.on('data', (chunk) => (refusedBytes += chunk.length))
      request.pause()
      // Like Go: answer, stop reading, and close the connection a little later.
      request.socket.write(
        'HTTP/1.1 401 Unauthorized\r\nConnection: close\r\n' +
          (key === 'Bearer hp_chunked'
            ? 'Transfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n'
            : 'Content-Length: 2\r\n\r\n{}'),
      )
      return void setTimeout(() => request.socket.destroy(), 500)
    }
    let bytes = 0
    request.on('data', (chunk) => (bytes += chunk.length))
    request.on('end', () => {
      const declared = request.headers['content-length']
      received.push({ path: String(request.url), declared, bytes })
      response.writeHead(200, { 'Content-Type': 'application/json' }).end('{}')
    })
  }).listen(0, '127.0.0.1')
  await once(api, 'listening')
  const previous = process.env.HAKOPOD_API_URL
  process.env.HAKOPOD_API_URL = `http://127.0.0.1:${(api.address() as AddressInfo).port}`
  const dashboard = serve({
    hostname: '127.0.0.1',
    port: 0,
    silent: true,
    fetch: (request) =>
      withRequestBodies(request, () =>
        proxy({ request, params: { _splat: new URL(request.url).pathname.slice(5) } }),
      ),
  })
  await dashboard.ready()
  t.after(async () => {
    if (previous === undefined) delete process.env.HAKOPOD_API_URL
    else process.env.HAKOPOD_API_URL = previous
    await dashboard.close(true)
    api.closeAllConnections()
    api.close()
  })
  const base = new URL(String(dashboard.url))
  const call = `/api/v1/applications/${'a'.repeat(32)}/services/web/sessions/${'b'.repeat(32)}/call`
  const paths = [call, '/api/v1/plan', '/api/v1/mcp']

  /** Declares 1000 bytes, sends one, and waits for the status line. */
  const unfinished = (path: string) =>
    new Promise<string>((resolve) => {
      const socket = connect(Number(base.port), '127.0.0.1')
      const finish = (result: string) => {
        socket.destroy()
        resolve(result)
      }
      socket.setTimeout(5000, () => finish('no answer'))
      socket.on('error', () => finish('error'))
      socket.on('data', (data) => finish(String(data).split(' ')[1]))
      socket.write(
        `POST ${path} HTTP/1.1\r\nHost: ${base.host}\r\nAuthorization: Bearer hp_unknown\r\n` +
          'Content-Type: application/json\r\nContent-Length: 1000\r\n\r\n{',
      )
    })
  for (const path of paths) {
    const statuses = await Promise.all(Array.from({ length: 4 }, () => unfinished(path)))
    assert.deepEqual(statuses, ['401', '401', '401', '401'], path)
  }
  assert.ok(refusedBytes <= 12, 'only the byte that was sent can reach the API')

  // Such a client sends its whole body before it reads, and asks to close.
  const sendAll = (path: string, size: number, key = 'hp_unknown') =>
    new Promise<string>((resolve) => {
      const socket = connect(Number(base.port), '127.0.0.1')
      let text = ''
      let sent = 0
      const more = () => {
        while (sent < size) {
          const part = Math.min(65536, size - sent)
          sent += part
          if (!socket.write(Buffer.alloc(part))) return void socket.once('drain', more)
        }
        socket.on('data', (data) => (text += data))
      }
      socket.on('error', (error) => resolve(error.message))
      socket.on('close', () => resolve(text.split(' ')[1] || 'closed without an answer'))
      socket.write(
        `POST ${path} HTTP/1.1\r\nHost: ${base.host}\r\nAuthorization: Bearer ${key}\r\n` +
          `Content-Type: application/json\r\nConnection: close\r\nContent-Length: ${size}\r\n\r\n`,
      )
      more()
    })
  for (const [path, size] of [
    [call, 20 * MiB],
    ['/api/v1/plan', 900000],
    ['/api/v1/mcp', 500000],
  ] as const) {
    const statuses = await Promise.all(Array.from({ length: 8 }, () => sendAll(path, size)))
    assert.deepEqual(statuses, Array(8).fill('401'), path)
    assert.equal(await sendAll(path, size, 'hp_broken'), '503', `${path} without the API`)
  }

  // curl stops sending at a refusal and waits until the answer is complete: by its
  // length, or by its last chunk, which comes early only on a lasting connection.
  const stopSending = (path: string, key: string, connection: string) =>
    new Promise<string>((resolve) => {
      const started = Date.now()
      const upload = httpRequest(new URL(path, base), {
        method: 'POST',
        headers: {
          Authorization: `Bearer ${key}`,
          'Content-Length': 400000,
          Connection: connection,
        },
      })
      upload.on('error', () => {})
      upload.write(Buffer.alloc(100000))
      upload.on('response', (answer) => {
        answer.resume()
        answer.on('end', () => {
          const late = Date.now() - started > 2000 ? ' late' : ''
          resolve(`${answer.statusCode}${late}`)
          upload.destroy()
        })
      })
    })
  for (const path of paths) {
    const answers = await Promise.all([
      stopSending(path, 'hp_unknown', 'keep-alive'),
      stopSending(path, 'hp_unknown', 'close'),
      stopSending(path, 'hp_chunked', 'keep-alive'),
      stopSending(path, 'hp_broken', 'keep-alive'),
      stopSending(path, 'hp_broken', 'close'),
    ])
    assert.deepEqual(answers, ['401', '401', '401', '503', '503'], path)
  }
  await turn()
  await turn()
  assert.equal(answered.size, 0, 'an upload gives its place back when the client leaves')

  for (const [path, size] of [
    [call, 3 * MiB],
    ['/api/v1/plan', 300000],
    ['/api/v1/mcp', 200000],
    ['/api/v1/plan', 5],
  ] as const) {
    const response = await fetch(new URL(path, base), {
      method: 'POST',
      headers: { Authorization: 'Bearer hp_valid', 'Content-Type': 'application/json' },
      body: new Uint8Array(size),
    })
    assert.equal(response.status, 200, path)
    const last = received.at(-1)
    assert.equal(last?.bytes, size)
    assert.equal(last?.declared, String(size))
  }
})
