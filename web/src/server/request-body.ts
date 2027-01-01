import { AsyncLocalStorage } from 'node:async_hooks'
import type { IncomingMessage } from 'node:http'
import type { Socket } from 'node:net'

// Request bodies must not exhaust this small process. Two ways in:
// - boundedBytes keeps a body in memory and counts it against a shared budget.
//   Routes without a login and routes with a sealed session have their own.
// - streamedBody passes a body on as it arrives. The API checks the bearer key
//   before it reads the body, so an unknown key costs little memory here. The API
//   also limits how many requests wait for a slow body; it knows whose they are.

const MiB = 1024 * 1024
const pools = {
  public: { total: 32 * MiB, share: 8 * MiB, used: 0, peers: new Map<string, number>() },
  session: { total: 32 * MiB, share: 8 * MiB, used: 0, peers: new Map<string, number>() },
}
type Pool = (typeof pools)[keyof typeof pools]
type Hold = { pool: Pool; peer: string; size: number; stop?: () => void }

/** The largest body accepted on a route that needs no login. */
export const publicBodyLimit = 64 * 1024
const publicReadMilliseconds = 15000

// Bodies still being read, oldest first.
const reading = new Set<Hold>()
const requests = new AsyncLocalStorage<{ peer: string; holds: Hold[]; node?: NodeRequest }>()

/** One IPv4 address or one IPv6 /64 network counts as one sender. */
export function peerNetwork(address: string | undefined) {
  if (!address) return 'unknown'
  const mapped = address.match(/^::ffff:(\d+\.\d+\.\d+\.\d+)$/i)
  if (mapped) return mapped[1]
  if (!address.includes(':')) return address
  const [head, tail] = address.split('%')[0].split('::')
  const start = head ? head.split(':') : []
  const end = tail ? tail.split(':') : []
  const groups =
    tail === undefined
      ? start
      : [...start, ...Array(Math.max(0, 8 - start.length - end.length)).fill('0'), ...end]
  return groups
    .slice(0, 4)
    .map((group) => group.replace(/^0+(?=.)/, ''))
    .join(':')
}

/** What the server adds to a request: the sender's address and Node's own request. */
export type Received = {
  ip?: string
  runtime?: { node?: { req?: NodeRequest } }
}
type NodeRequest = Pick<IncomingMessage, 'httpVersion' | 'headers' | 'socket'>

/** Whether the server keeps the connection open after it has sent an answer. */
function outlivesAnswer(request: NodeRequest | undefined) {
  if (request?.httpVersion === '2.0') return true
  return request?.httpVersion === '1.1' && !/\bclose\b/i.test(request.headers.connection || '')
}

/** Counts buffered bodies until the request is answered, not only while they arrive. */
export async function withRequestBodies<T>(request: Received, run: () => Promise<T>) {
  const scope = {
    peer: peerNetwork(request.ip),
    holds: [] as Hold[],
    node: request.runtime?.node?.req,
  }
  try {
    return await requests.run(scope, run)
  } finally {
    scope.holds.forEach(release)
  }
}

function grow(hold: Hold, bytes: number) {
  const { pool, peer } = hold
  const full = () =>
    (pool.peers.get(peer) || 0) + bytes > pool.share
      ? (other: Hold) => other.pool === pool && other.peer === peer
      : pool.used + bytes > pool.total
        ? (other: Hold) => other.pool === pool
        : null
  // Make room by dropping the body that has been arriving longest. Refusing the
  // newcomer instead would let a few slow senders keep everybody out.
  for (let matches = full(); matches; matches = full()) {
    const oldest = [...reading].find(matches)
    if (!oldest) throw new Error('Too many request bodies are held in memory.')
    oldest.stop?.()
    release(oldest)
    if (oldest === hold) throw new Error('The request body arrived too slowly.')
  }
  hold.size += bytes
  pool.used += bytes
  pool.peers.set(peer, (pool.peers.get(peer) || 0) + bytes)
}

function release(hold: Hold) {
  reading.delete(hold)
  const left = (hold.pool.peers.get(hold.peer) || 0) - hold.size
  if (left > 0) hold.pool.peers.set(hold.peer, left)
  else hold.pool.peers.delete(hold.peer)
  hold.pool.used -= hold.size
  hold.size = 0
}

/**
 * Reads a whole body, or returns null when it is larger than limit. Pass the
 * opened session token when there is one; everything else shares the budget for
 * senders without a login. Throws when the budget is full or the sender stalls.
 */
export async function boundedBytes(
  request: Pick<Request, 'headers' | 'body'>,
  limit: number,
  session?: string,
): Promise<Uint8Array<ArrayBuffer> | null> {
  const declared = Number(request.headers.get('content-length'))
  if (declared > limit) return null
  if (!request.body) return new Uint8Array(0)
  const reader = request.body.getReader()
  const scope = requests.getStore()
  let stopped = false
  const stop = () => {
    stopped = true
    void reader.cancel().catch(() => {})
  }
  // An answer from the API is not a request body.
  const hold: Hold | null =
    request instanceof Response
      ? null
      : session
        ? { pool: pools.session, peer: session, size: 0, stop }
        : { pool: pools.public, peer: scope?.peer || 'unknown', size: 0, stop }
  const timer = hold && !session ? setTimeout(stop, publicReadMilliseconds) : undefined
  let kept = false
  try {
    // Terminal keystrokes and small JSON requests must not reserve the whole limit.
    const initial = Number.isSafeInteger(declared) && declared > 0 ? Math.min(4096, declared) : 4096
    if (hold) {
      reading.add(hold)
      grow(hold, Math.min(limit, initial))
    }
    let bytes = new Uint8Array(Math.min(limit, initial))
    let size = 0
    while (true) {
      const { done, value } = await reader.read()
      if (stopped) throw new Error('The request body was dropped.')
      if (done) break
      if (size + value.byteLength > limit) {
        await reader.cancel()
        return null
      }
      if (size + value.byteLength > bytes.byteLength) {
        const capacity = Math.min(limit, Math.max(size + value.byteLength, bytes.byteLength * 2))
        if (hold) grow(hold, capacity - bytes.byteLength)
        const expanded = new Uint8Array(capacity)
        expanded.set(bytes.subarray(0, size))
        bytes = expanded
      }
      bytes.set(value, size)
      size += value.byteLength
    }
    if (hold && scope) {
      reading.delete(hold)
      scope.holds.push(hold)
      kept = true
    }
    return bytes.subarray(0, size)
  } finally {
    clearTimeout(timer)
    if (hold && !kept) release(hold)
    reader.releaseLock()
  }
}

export async function boundedBody(
  request: Pick<Request, 'headers' | 'body'>,
  limit: number,
  session?: string,
): Promise<string | null> {
  const bytes = await boundedBytes(request, limit, session)
  return bytes === null ? null : new TextDecoder().decode(bytes)
}

/**
 * Copies the length of an API answer, so that a client knows when it is complete
 * before the answer ends. fetch has already unpacked a compressed body.
 */
export function copyLength(from: Response, to: Headers) {
  const length = from.headers.get('content-length')
  if (length !== null && from.body && !from.headers.has('content-encoding'))
    to.set('Content-Length', length)
}

/** Response.json with a length, for the same reason. */
export function jsonAnswer(value: unknown, status: number, headers: Record<string, string>) {
  const body = new TextEncoder().encode(JSON.stringify(value))
  return new Response(body, {
    status,
    headers: {
      ...headers,
      'Content-Type': 'application/json',
      'Content-Length': String(body.byteLength),
    },
  })
}

const apiMilliseconds = 35000
/** Ends a request to the API when the upload or the work after it takes too long. */
export function apiTimeout(signal: AbortSignal, upload?: StreamedBody) {
  const late = new AbortController()
  const start = () =>
    setTimeout(
      () => late.abort(new DOMException('The API did not answer in time.', 'TimeoutError')),
      apiMilliseconds,
    ).unref()
  const timer = start()
  void upload?.sent.then(() => {
    clearTimeout(timer)
    start()
  })
  return AbortSignal.any([signal, late.signal])
}

// How long a client may go on sending after its answer is ready.
const discardMilliseconds = 15000
// Bytes per millisecond that all clients together may send after their answers.
// Node frees dropped chunks late, so a faster pace would fill the memory.
const discardPace = 64 * 1024
let discardedUntil = 0
// Answered uploads that are still arriving, oldest first. Each holds buffers, so
// one more than the limit closes the oldest.
const maxAnswered = 32
/** Exported for the tests. */
export const answered = new Set<() => void>()

export type StreamedBody = {
  /** Spread into the fetch options. */
  init: RequestInit & { duplex?: 'half' }
  /** Resolves when the whole body went to the API. */
  sent: Promise<void>
  /** Set when a body without a declared length turned out to be too large. */
  exceeded: boolean
  /** Every answer to the client goes through this, also when fetch failed. */
  answer: (response: Response) => Response | Promise<Response>
}

/**
 * Passes a body to the API without keeping it, or returns null when it is larger
 * than limit. Use it only where the API checks the credential in headers before
 * it reads the body, and limits slow uploads. Adds the declared length.
 */
export async function streamedBody(
  request: Pick<Request, 'headers' | 'body'>,
  limit: number,
  headers: Headers,
): Promise<StreamedBody | null> {
  const length = request.headers.get('content-length')
  if (Number(length) > limit) return null
  const result: StreamedBody = {
    init: { body: new Uint8Array(0) },
    sent: Promise.resolve(),
    exceeded: false,
    answer: (response) => response,
  }
  if (!request.body) return result
  const reader = request.body.getReader()
  const first = await reader.read()
  if (first.done) return result
  if (first.value.byteLength > limit) {
    void reader.cancel().catch(() => {})
    return null
  }
  // Most requests are one small JSON object that has already arrived.
  if (Number(length) === first.value.byteLength) {
    result.init.body = first.value as Uint8Array<ArrayBuffer>
    return result
  }

  let received = first.value.byteLength
  let open = true
  let ended!: () => void
  const end = new Promise<void>((resolve) => (ended = resolve))
  let complete!: () => void
  result.sent = new Promise((resolve) => (complete = resolve))
  const finish = () => {
    open = false
    answered.delete(cut)
    ended()
  }
  /** Closes the connection when the client is still sending. */
  const cut = () => {
    if (!open) return
    finish()
    void reader.cancel().catch(() => {})
  }
  const read = async () => {
    try {
      const chunk = await reader.read()
      if (chunk.done) finish()
      else received += chunk.value.byteLength
      return chunk
    } catch (error) {
      finish()
      throw error
    }
  }
  // The API may answer before the upload ends. Some clients read the answer only
  // after they have sent everything, and lose it when the connection closes
  // earlier. So read the rest and drop it, up to the limit of the route.
  let discarding = false
  const discard = async () => {
    if (discarding) return
    discarding = true
    try {
      while (open && received <= limit) {
        const chunk = await read()
        const now = Date.now()
        discardedUntil =
          Math.max(discardedUntil, now) + (chunk.value?.byteLength || 0) / discardPace
        const wait = discardedUntil - now
        if (wait > 5) await new Promise((resolve) => setTimeout(resolve, wait))
      }
    } catch {
      // The client is gone.
    }
    cut()
  }

  let next: Uint8Array | undefined = first.value
  const body = new ReadableStream<Uint8Array>(
    {
      async pull(controller) {
        try {
          const chunk = next ? { done: false as const, value: next } : await read()
          next = undefined
          if (chunk.done) {
            complete()
            return controller.close()
          }
          if (received > limit) {
            result.exceeded = true
            cut()
            throw new Error('The request body is too large.')
          }
          controller.enqueue(chunk.value)
        } catch (error) {
          controller.error(error)
        }
      },
      cancel() {
        void discard()
      },
    },
    { highWaterMark: 0 },
  )
  if (length !== null) headers.set('Content-Length', length)
  result.init = { body, duplex: 'half' }
  result.answer = async (response) => {
    if (!open) return response
    // Other clients stop sending when they see a refusal, and wait for its end.
    // So delay the end only where it closes the connection. Those clients know
    // from the length when the answer is complete.
    const node = requests.getStore()?.node
    const mayEnd = outlivesAnswer(node) ? Promise.resolve() : end
    // After the end of an answer, Node does not tell the request that its client left.
    if (node?.httpVersion === '1.1') {
      const socket = node.socket as Socket | null
      if (!socket || socket.destroyed) cut()
      else {
        socket.once('close', cut)
        void end.then(() => socket.off('close', cut))
      }
      if (!open) return response
    }
    answered.add(cut)
    if (answered.size > maxAnswered) answered.values().next().value?.()
    // A client that stalls gets no more time than it had before the answer.
    const timer = setTimeout(cut, discardMilliseconds)
    void end.then(() => clearTimeout(timer))
    if (!response.body) {
      void discard()
      await mayEnd
      return response
    }
    const source = response.body.getReader()
    const held = new ReadableStream<Uint8Array>({
      async pull(controller) {
        const chunk = await source.read()
        if (!chunk.done) return controller.enqueue(chunk.value)
        void discard()
        await mayEnd
        controller.close()
      },
      cancel(reason) {
        cut()
        return source.cancel(reason)
      },
    })
    return new Response(held, response)
  }
  return result
}
