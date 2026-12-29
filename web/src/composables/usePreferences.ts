import { readonly, ref, shallowRef } from 'vue'
import type { TicketStatus } from '../api/types'
import { TICKET_STATUSES } from '../utils/entity'

export type ViewMode = 'table' | 'kanban'

interface BrowserPreferences {
  theme: 'system' | 'light' | 'dark'
  language: 'browser' | 'ru' | 'en'
}

interface ProjectPreferences {
  view: ViewMode
  collapsed: readonly TicketStatus[]
}

// Apply the same allowlist to stored data and updates. Never serialize the caller's object.
function browserSettings({ theme, language }: Partial<BrowserPreferences>): BrowserPreferences {
  return {
    theme: theme === 'light' || theme === 'dark' ? theme : 'system',
    language: language === 'ru' || language === 'en' ? language : 'browser',
  }
}

function projectSettings({ view, collapsed }: Partial<ProjectPreferences>): ProjectPreferences {
  return {
    view: view === 'kanban' ? view : 'table',
    collapsed: Array.isArray(collapsed) ? TICKET_STATUSES.filter(s => collapsed.includes(s)) : [],
  }
}

function createPreferences<T extends object>(key: string, normalize: (input: Partial<T>) => T) {
  const persistent = ref(true)

  function read(fallback?: T): T {
    let raw: string | null
    try {
      raw = localStorage.getItem(key)
    } catch {
      persistent.value = false
      return fallback ?? normalize({})
    }
    try {
      const parsed = raw && JSON.parse(raw)
      if (parsed?.version === 1) return normalize(parsed)
    } catch {
      // An invalid record affects only this scope.
    }
    return normalize({})
  }

  const settings = shallowRef(read())

  function save(next: T | null) {
    settings.value = next ?? normalize({})
    try {
      if (next) localStorage.setItem(key, JSON.stringify({ version: 1, ...next }))
      else localStorage.removeItem(key)
      persistent.value = true
    } catch {
      persistent.value = false
    }
  }

  function update(patch: Partial<T>) {
    // Another tab may have changed a different field since this board opened.
    const current = persistent.value ? read(settings.value) : settings.value
    save(normalize({ ...current, ...patch }))
  }

  return {
    settings: readonly(settings),
    persistent: readonly(persistent),
    update,
    reset: () => save(null),
  }
}

const browser = createPreferences('scrolls.preferences', browserSettings)
const projects = new Map<string, ReturnType<typeof createPreferences<ProjectPreferences>>>()

export function useBrowserPreferences() {
  return browser
}

export function useProjectPreferences(projectId: string) {
  let preferences = projects.get(projectId)
  if (!preferences) {
    preferences = createPreferences(`scrolls.preferences.${projectId}`, projectSettings)
    projects.set(projectId, preferences)
  }
  return preferences
}
