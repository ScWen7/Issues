import type { AttemptEvent } from './types'

export function advanceRunCursor(cursors: Map<string, number>, runId: string, events: AttemptEvent[]) {
  let lastSeq = cursors.get(runId) ?? 0
  for (const event of events) lastSeq = Math.max(lastSeq, event.seq)
  cursors.set(runId, lastSeq)
}

// A detail refresh can finish after newer events have arrived on the stream.
export function mergeRunHistory(history: AttemptEvent[], live: AttemptEvent[]) {
  const seen = new Set<number>()
  return [...history, ...live].filter((event) => {
    if (seen.has(event.seq)) return false
    seen.add(event.seq)
    return true
  })
}

export function subscribeRunEvents(runId: string, cursors: Map<string, number>, onEvent: EventListener) {
  let source: EventSource
  let retryTimer: number
  function connect() {
    const seq = cursors.get(runId) ?? 0
    const url = `/api/runs/${encodeURIComponent(runId)}/events`
    source = new EventSource(seq > 0 ? `${url}?afterSeq=${seq}` : url)
    source.addEventListener('attempt_event', onEvent)
    source.onerror = () => {
      if (source.readyState === EventSource.CLOSED) return
      // The server gives afterSeq precedence over the browser's Last-Event-ID.
      source.close()
      retryTimer = window.setTimeout(connect, 3000)
    }
  }
  connect()
  return () => {
    window.clearTimeout(retryTimer)
    source.close()
  }
}
