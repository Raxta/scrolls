import { computed, onUnmounted, readonly, ref, watch } from 'vue'
import { apiClient } from '../api/client'
import { SSE_EVENT_TYPES, type SSEEvent, type SSEEventType } from '../api/types'
import { t } from '../i18n'

export type EventStreamStatus = 'connecting' | 'live' | 'reconnecting'
export type EventFilter = SSEEventType | readonly SSEEventType[] | '*'
export type EventHandler = (event: SSEEvent) => void

interface Subscription {
  filter: EventFilter
  handler: EventHandler
}

const MAX_RECENT_EVENTS = 50
const BASE_RECONNECT_DELAY_MS = 1000
const MAX_RECONNECT_DELAY_MS = 15000

const status = ref<EventStreamStatus>('connecting')
const lastEvent = ref<SSEEvent | null>(null)
const lastEventAt = ref<string | null>(null)
const recentEvents = ref<SSEEvent[]>([])
const eventCount = ref(0)

const subscriptions = new Set<Subscription>()

let eventSource: EventSource | null = null
let reconnectTimer: ReturnType<typeof setTimeout> | null = null
let reconnectAttempt = 0
let started = false

function clearReconnectTimer(): void {
  if (reconnectTimer !== null) {
    clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
}

function matchesFilter(filter: EventFilter, type: SSEEventType): boolean {
  if (filter === '*') {
    return true
  }
  if (typeof filter === 'string') {
    return filter === type
  }
  return filter.includes(type)
}

function dispatchEvent(ev: SSEEvent): void {
  lastEvent.value = ev
  lastEventAt.value = ev.timestamp || new Date().toISOString()
  eventCount.value += 1
  recentEvents.value = [ev, ...recentEvents.value].slice(0, MAX_RECENT_EVENTS)

  for (const sub of subscriptions) {
    if (matchesFilter(sub.filter, ev.type)) {
      try {
        sub.handler(ev)
      } catch (err) {
        console.error('[SSE] subscriber error:', err)
      }
    }
  }
}

function parseMessageEvent(raw: MessageEvent<string>, fallbackType?: SSEEventType): SSEEvent | null {
  try {
    const parsed = JSON.parse(raw.data) as Partial<SSEEvent>
    const type = parsed.type ?? fallbackType
    if (!type) {
      return null
    }
    return {
      id: parsed.id ?? (raw.lastEventId ? Number(raw.lastEventId) || undefined : undefined),
      type,
      timestamp: parsed.timestamp ?? new Date().toISOString(),
      project: parsed.project,
      entity_uid: parsed.entity_uid,
      actor: parsed.actor,
      run_id: parsed.run_id,
      payload: parsed.payload,
    }
  } catch (err) {
    console.warn('[SSE] failed to parse event payload:', err)
    return null
  }
}

function scheduleReconnect(): void {
  if (!started || reconnectTimer !== null) {
    return
  }
  const delay = Math.min(
    BASE_RECONNECT_DELAY_MS * Math.pow(2, reconnectAttempt),
    MAX_RECONNECT_DELAY_MS,
  )
  reconnectAttempt += 1
  reconnectTimer = setTimeout(() => {
    reconnectTimer = null
    if (started) {
      openConnection()
    }
  }, delay)
}

function closeConnection(): void {
  clearReconnectTimer()
  if (eventSource) {
    eventSource.close()
    eventSource = null
  }
}

function openConnection(): void {
  closeConnection()

  if (typeof EventSource === 'undefined') {
    status.value = 'reconnecting'
    return
  }

  const es = new EventSource(apiClient.getEventsUrl())
  eventSource = es

  es.onopen = () => {
    reconnectAttempt = 0
    status.value = 'live'
  }

  es.onerror = () => {
    status.value = 'reconnecting'
    if (es.readyState === EventSource.CLOSED) {
      if (eventSource === es) {
        eventSource = null
      }
      scheduleReconnect()
    }
  }

  for (const eventType of SSE_EVENT_TYPES) {
    es.addEventListener(eventType, (msg) => {
      const ev = parseMessageEvent(msg as MessageEvent<string>, eventType)
      if (ev) {
        dispatchEvent(ev)
      }
    })
  }

  es.onmessage = (msg) => {
    const ev = parseMessageEvent(msg as MessageEvent<string>)
    if (ev) {
      dispatchEvent(ev)
    }
  }
}

export function startEventStream(): void {
  if (started) {
    return
  }
  started = true
  status.value = 'connecting'
  openConnection()
}

export function stopEventStream(): void {
  started = false
  reconnectAttempt = 0
  closeConnection()
  status.value = 'reconnecting'
}

export function reconnectEventStream(): void {
  started = true
  reconnectAttempt = 0
  status.value = 'reconnecting'
  openConnection()
}

export function subscribeEventStream(
  filter: EventFilter,
  handler: EventHandler,
): () => void {
  const sub: Subscription = { filter, handler }
  subscriptions.add(sub)
  return () => {
    subscriptions.delete(sub)
  }
}

const isLive = computed(() => status.value === 'live')
const statusLabel = computed(() => t(status.value === 'live' ? 'stream.live' : 'stream.retry'))

export function useEventStream() {
  return {
    status: readonly(status),
    statusLabel,
    isLive,
    lastEvent: readonly(lastEvent),
    lastEventAt: readonly(lastEventAt),
    recentEvents: readonly(recentEvents),
    eventCount: readonly(eventCount),
    start: startEventStream,
    stop: stopEventStream,
    reconnect: reconnectEventStream,
    onEvent: subscribeEventStream,
  }
}

export function useEventListener(filter: EventFilter, handler: EventHandler): void {
  const unsubscribe = subscribeEventStream(filter, handler)
  onUnmounted(unsubscribe)
}

// The SSE endpoint only sends future events. Fetch the current state after a gap.
export function useOnReconnect(refresh: () => void): void {
  watch(status, (current, previous) => {
    if (previous === 'reconnecting' && current === 'live') refresh()
  })
}

// A new target or alias can change sources in other projects.
export function useLinkUpdates(refresh: () => void): void {
  useOnReconnect(refresh)
  let timer: ReturnType<typeof setTimeout> | undefined
  useEventListener(['entity.created', 'entity.updated', 'artifact.added', 'reindex.completed'], () => {
    clearTimeout(timer)
    timer = setTimeout(refresh, 150)
  })
  onUnmounted(() => clearTimeout(timer))
}
