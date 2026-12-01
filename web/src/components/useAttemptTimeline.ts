import { useEffect, useMemo, useState } from 'react'
import { api } from '../api'
import type { AttemptEvent } from '../types'
import { buildTimelineFromAttemptEvents } from '../utils'

export function useAttemptTimeline(
  attemptId: string | undefined,
  liveEvents: AttemptEvent[],
  running: boolean,
  onNotify?: (message: string, isError?: boolean) => void,
) {
  const [history, setHistory] = useState<{ id: string; events: AttemptEvent[]; seen: Set<string> } | null>(null)
  useEffect(() => {
    if (!attemptId) return
    const controller = new AbortController()
    void api.getAttemptEvents(attemptId, controller.signal).then(({ events }) => {
      if (!controller.signal.aborted) {
        setHistory({ id: attemptId, events, seen: new Set(events.map((event) => event.id)) })
      }
    }).catch(() => {
      if (!controller.signal.aborted) onNotify?.('读取步骤执行记录失败，请重新打开该步骤', true)
    })
    return () => controller.abort()
  }, [attemptId, onNotify])

  return useMemo(() => {
    if (!attemptId) return []
    const saved = history?.id === attemptId ? history : null
    const incoming = liveEvents.filter((event) => event.attemptId === attemptId && !saved?.seen.has(event.id))
    return buildTimelineFromAttemptEvents(saved ? saved.events.concat(incoming) : incoming, running)
  }, [attemptId, history, liveEvents, running])
}
