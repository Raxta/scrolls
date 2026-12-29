import { computed, readonly, ref } from 'vue'
import { apiClient } from '../api/client'
import type { HealthResponse, ValidationErrorRecord } from '../api/types'
import { subscribeEventStream } from './useEventStream'
import { useRequestError } from '../i18n/errors'

const health = ref<HealthResponse | null>(null)
const loading = ref(false)
const error = useRequestError('error.health')
const lastUpdatedAt = ref<string | null>(null)

let initialized = false
let refreshTimer: ReturnType<typeof setTimeout> | null = null
let activeController: AbortController | null = null

export async function refreshHealth(): Promise<void> {
  if (activeController) {
    activeController.abort()
  }
  const controller = new AbortController()
  activeController = controller

  loading.value = true
  error.value = null
  try {
    const data = await apiClient.getHealth(controller.signal)
    health.value = data
    lastUpdatedAt.value = new Date().toISOString()
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      return
    }
    error.value = err
  } finally {
    if (activeController === controller) {
      activeController = null
      loading.value = false
    }
  }
}

function scheduleRefresh(): void {
  if (refreshTimer !== null) {
    clearTimeout(refreshTimer)
  }
  refreshTimer = setTimeout(() => {
    refreshTimer = null
    void refreshHealth()
  }, 250)
}

export function initHealthMonitor(): void {
  if (initialized) {
    return
  }
  initialized = true
  void refreshHealth()

  subscribeEventStream(
    [
      'validation.error',
      'reindex.completed',
      'entity.created',
      'entity.updated',
      'artifact.added',
    ],
    () => {
      scheduleRefresh()
    },
  )
}

const validationErrors = computed<ValidationErrorRecord[]>(
  () => health.value?.validation_errors ?? [],
)
const validationErrorCount = computed(() => validationErrors.value.length)
const isDegraded = computed(
  () => validationErrorCount.value > 0 || health.value?.status === 'degraded',
)

export function useHealth() {
  initHealthMonitor()
  return {
    health: readonly(health),
    loading: readonly(loading),
    error: readonly(error),
    lastUpdatedAt: readonly(lastUpdatedAt),
    validationErrors,
    validationErrorCount,
    isDegraded,
    refresh: refreshHealth,
  }
}
