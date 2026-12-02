import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'
import { advanceRunCursor, mergeRunHistory, subscribeRunEvents } from '../src/sseCursor.ts'

let server, chat, api
before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL('../', import.meta.url)),
    server: { middlewareMode: true, hmr: false, ws: false }, appType: 'custom',
    optimizeDeps: { noDiscovery: true },
  })
  chat = await server.ssrLoadModule('/src/components/ChatView.tsx')
  api = (await server.ssrLoadModule('/src/api.ts')).api
})
after(() => server?.close())

test('a stale history refresh keeps live events and deduplicates by sequence', () => {
  const history = [{ seq: 3, id: 'third' }, { seq: 1, id: 'first' }]
  const live = [{ seq: 3, id: 'replay' }, { seq: 4, id: 'fourth' }]
  assert.deepEqual(mergeRunHistory(history, live), [...history, live[1]])
})

test('reconnect opens a new stream at the latest cursor for this run and cleanup cancels retries', (t) => {
  const sources = []
  let retry
  const originalSource = globalThis.EventSource
  globalThis.EventSource = class extends EventTarget {
    static CLOSED = 2
    constructor(url) { super(); this.url = url; sources.push(this) }
    close() { this.readyState = 2 }
  }
  t.after(() => {
    if (originalSource) globalThis.EventSource = originalSource
    else delete globalThis.EventSource
    delete globalThis.window
  })
  globalThis.window = {
    setTimeout(callback) { retry = callback; return 1 },
    clearTimeout() { retry = undefined },
  }
  const cursors = new Map()
  advanceRunCursor(cursors, 'other', [{ seq: 99 }])
  const subscribe = () => subscribeRunEvents('a/b', cursors, (e) => {
    advanceRunCursor(cursors, 'a/b', [JSON.parse(e.data)])
  })
  const close = subscribe()
  assert.equal(sources[0].url, '/api/runs/a%2Fb/events')
  sources[0].dispatchEvent(new MessageEvent('attempt_event', { data: '{"seq":8}' }))
  advanceRunCursor(cursors, 'a/b', [{ seq: 5 }])
  sources[0].onerror()
  assert.equal(sources[0].readyState, EventSource.CLOSED)
  retry()
  assert.equal(sources[1].url, '/api/runs/a%2Fb/events?afterSeq=8')
  sources[1].onerror()
  close()
  assert.equal(retry, undefined)
  advanceRunCursor(cursors, 'a/b', [{ seq: 14 }, { seq: 12 }])
  const closeAgain = subscribe()
  assert.equal(sources[2].url, '/api/runs/a%2Fb/events?afterSeq=14')
  closeAgain()
})

const user = { id: 'u', sessionId: 's', role: 'user', status: 'completed', content: 'question' }
const assistant = {
  id: 'a', sessionId: 's', role: 'assistant', content: '', steps: [],
  status: 'running', version: 1, createdAt: '2026-01-01', model: 'model',
}
const event = (type, args) => ({ sessionId: 's', messageId: 'a', version: 1, type, ...args })

test('early deltas and tool steps survive the send response in user/assistant order', () => {
  let rows = chat.applyChatEvent([], event('delta', { content: 'first' }))
  rows = chat.applyChatEvent(rows, event('delta', { content: ' chunk' }))
  const step = { id: 'tool-1', callId: 'call', kind: 'tool', status: 'running' }
  rows = chat.applyChatEvent(rows, event('step', { step }))
  const finalStep = { ...step, id: 'result', status: 'done' }
  rows = chat.applyChatEvent(rows, event('step', { step: finalStep }))
  const merged = chat.mergeChatStart(rows, assistant, user)
  assert.deepEqual(merged, [user, { ...assistant, content: 'first chunk', steps: [finalStep] }])
  assert.deepEqual(chat.mergeChatStart(merged, assistant, user), merged)
})

test('queued deltas on either side of a snapshot can have the same message version', () => {
  let rows = [{ ...assistant, content: 'first', version: 2 }]
  const queued = [
    event('delta', { seq: 7, version: 2, content: 'first' }),
    event('delta', { seq: 8, version: 2, content: ' second' }),
  ]
  for (const data of queued) {
    if (chat.isNewChatEvent(data, 7)) rows = chat.applyChatEvent(rows, data)
  }
  assert.equal(rows[0].content, 'first second')
})

test('a late send failure only unlocks and refreshes the originating session', async () => {
  for (const stillSelected of [false, true]) {
    const selected = { current: 'A' }
    let running = true, refreshed = 0, notices = 0
    const send = Promise.withResolvers()
    const handled = send.promise.catch((error) => chat.recoverFailedChatSend(
      'A', selected, error, (value) => { running = value }, () => { notices++ }, async () => { refreshed++ },
    ))
    if (!stillSelected) selected.current = 'B'
    send.reject(new Error('send failed'))
    await handled
    assert.equal(running, !stillSelected)
    assert.equal(refreshed, Number(stillSelected))
    assert.equal(notices, Number(stillSelected))
  }
})

test('done and error may arrive before the send response', () => {
  for (const [terminal, status] of [['done', 'completed'], ['error', 'failed']]) {
    const rows = chat.applyChatEvent([], event(terminal, { version: 2, content: 'answer', error: 'error' }))
    const [, reply] = chat.mergeChatStart(rows, assistant, user)
    assert.equal(reply.status, status)
    assert.equal(reply.version, 2)
    if (terminal === 'done') assert.equal(reply.content, 'answer')
    else assert.equal(reply.errorMessage, 'error')
  }
})

test('failed regeneration restores the original answer and steps before or after HTTP acknowledgement', () => {
  const backup = {
    ...assistant, content: 'original', status: 'completed', version: 4,
    steps: [{ id: 'first', kind: 'tool', status: 'done' }], usage: { model: { outputTokens: 2 } },
  }
  const start = { ...assistant, model: 'new', version: 5 }
  const failure = event('error', { version: 6, error: 'cancelled' })
  for (const early of [true, false]) {
    let rows = chat.applyChatEvent([start], event('delta', { version: 5, content: 'partial' }))
    if (!early) rows = chat.mergeChatStart(rows, start)
    rows = chat.applyChatEvent(rows, failure, backup)
    if (early) rows = chat.mergeChatStart(rows, start)
    assert.deepEqual(rows, [{ ...backup, version: 6 }])
  }
  const [failed] = chat.applyChatEvent([start], failure, { ...backup, content: '' })
  assert.equal(failed.status, 'failed')
})

test('stop waits for the cancellation response and the session lock release', async (t) => {
  const stopResponse = Promise.withResolvers()
  const release = Promise.withResolvers()
  const busy = Promise.withResolvers()
  t.mock.method(api, 'stopChatSession', () => stopResponse.promise)
  let checks = 0
  const detail = t.mock.method(api, 'getChatSession', async () => {
    if (++checks === 1) {
      busy.resolve()
      return { running: true }
    }
    return release.promise
  })
  globalThis.window = { setTimeout: (callback) => setTimeout(callback, 0) }
  t.after(() => { delete globalThis.window })
  let settled = false
  const waiting = chat.waitForChatStop('s', () => true).then((result) => {
    settled = true
    return result
  })
  assert.equal(detail.mock.callCount(), 0)
  stopResponse.resolve({ stopped: true })
  await busy.promise
  assert.equal(settled, false)
  release.resolve({ running: false, messages: [user] })
  assert.deepEqual(await waiting, { running: false, messages: [user] })
  assert.equal(detail.mock.callCount(), 2)
})
