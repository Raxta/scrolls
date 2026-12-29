import { computed, onUnmounted, ref, shallowRef, watch, type Ref } from 'vue'
import { apiClient } from '../api/client'
import type { EpicSummary } from '../api/types'
import { useEventListener, useOnReconnect } from './useEventStream'
import { useProjects } from './useProjects'
import { useRequestError } from '../i18n/errors'

export function useProjectUpdates(projectId: Ref<string>, refresh: () => void) {
  useOnReconnect(refresh)
  let timer: ReturnType<typeof setTimeout> | undefined
  useEventListener(['entity.created', 'entity.updated', 'artifact.added', 'reindex.completed'], (ev) => {
    if (ev.type !== 'reindex.completed' && ev.project && ev.project !== projectId.value) return
    clearTimeout(timer)
    timer = setTimeout(refresh, 150)
  })
  onUnmounted(() => clearTimeout(timer))
}

export function useEpics() {
  const { selectedProject } = useProjects()
  const projectId = computed(() => selectedProject.value?.project_id ?? '')
  const epics = shallowRef<EpicSummary[]>([])
  const loading = ref(false)
  const error = useRequestError('error.epics')
  let controller: AbortController | undefined

  async function refresh() {
    controller?.abort()
    if (!projectId.value) return
    const request = new AbortController()
    controller = request
    loading.value = true
    try {
      const list = await apiClient.listEpics(projectId.value, request.signal)
      if (!request.signal.aborted) {
        epics.value = list
        error.value = null
      }
    } catch (err) {
      if (!request.signal.aborted) {
        error.value = err
      }
    } finally {
      if (controller === request) loading.value = false
    }
  }

  watch(projectId, () => {
    epics.value = []
    error.value = null
    void refresh()
  }, { immediate: true })
  useProjectUpdates(projectId, refresh)
  onUnmounted(() => controller?.abort())

  return { projectId, epics, loading, error, refresh }
}
