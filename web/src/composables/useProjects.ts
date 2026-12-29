import { computed, readonly, ref, watch } from 'vue'
import { apiClient } from '../api/client'
import type { ProjectStats } from '../api/types'
import { subscribeEventStream } from './useEventStream'
import { useRequestError } from '../i18n/errors'

const STORAGE_KEY = 'scrolls.selectedProject'

const projects = ref<ProjectStats[]>([])
const loading = ref(false)
const error = useRequestError('error.projects')
const selectedProjectId = ref<string>(readStoredProject())

let initialized = false
let refreshTimer: ReturnType<typeof setTimeout> | null = null
let activeController: AbortController | null = null

function readStoredProject(): string {
  try {
    return localStorage.getItem(STORAGE_KEY) ?? ''
  } catch {
    return ''
  }
}

function writeStoredProject(projectId: string): void {
  try {
    if (projectId) {
      localStorage.setItem(STORAGE_KEY, projectId)
    } else {
      localStorage.removeItem(STORAGE_KEY)
    }
  } catch {
    // Ignore storage errors in restricted environments.
  }
}

export function selectProject(projectId: string): void {
  selectedProjectId.value = projectId
  if (!projectId) writeStoredProject('')
}

export async function refreshProjects(): Promise<void> {
  if (activeController) {
    activeController.abort()
  }
  const controller = new AbortController()
  activeController = controller

  loading.value = true
  error.value = null
  try {
    const list = await apiClient.listProjects(controller.signal)
    projects.value = list

    const hasSelected = list.some((p) => p.project_id === selectedProjectId.value)
    if (!hasSelected && list.length > 0) {
      selectProject(list[0].project_id)
    } else if (list.length === 0) {
      selectProject('')
    }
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
    void refreshProjects()
  }, 250)
}

export function initProjectsStore(): void {
  if (initialized) {
    return
  }
  initialized = true
  void refreshProjects()

  subscribeEventStream(
    ['entity.created', 'entity.updated', 'artifact.added', 'reindex.completed'],
    () => {
      scheduleRefresh()
    },
  )
}

const selectedProject = computed<ProjectStats | null>(
  () => projects.value.find((p) => p.project_id === selectedProjectId.value) ?? null,
)

// Only persist a project from the loaded list. A URL may contain arbitrary text.
watch(() => selectedProject.value?.project_id, id => {
  if (id) writeStoredProject(id)
})

export function useProjects() {
  initProjectsStore()
  return {
    projects: readonly(projects),
    loading: readonly(loading),
    error: readonly(error),
    selectedProjectId: readonly(selectedProjectId),
    selectedProject,
    selectProject,
    refresh: refreshProjects,
  }
}
