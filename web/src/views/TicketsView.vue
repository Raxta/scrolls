<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter, type LocationQueryRaw } from 'vue-router'
import { apiClient } from '../api/client'
import type { EntitySummary } from '../api/types'
import KanbanBoard from '../components/KanbanBoard.vue'
import TicketsTable from '../components/TicketsTable.vue'
import { useEpics, useProjectUpdates } from '../composables/useEpics'
import { useProjectPreferences, type ViewMode } from '../composables/usePreferences'
import ProjectPrompt from '../components/ProjectPrompt.vue'
import { useProjects } from '../composables/useProjects'
import { onBoardDefaultChange, savedTicketPosition } from '../composables/useTicketBoard'
import {
  buildTicketDependencyMap,
  matchesTicketStatus,
  parseFrontmatter,
  TICKET_PRIORITIES,
  TICKET_STATUSES,
} from '../utils/entity'
import { t, codeLabel, formatNumber } from '../i18n'
import { useRequestError } from '../i18n/errors'

const UNASSIGNED_FILTER_VALUE = '__unassigned__'
const WITHOUT_EPIC = '__without_epic__'

const route = useRoute()
const router = useRouter()
const { selectedProject } = useProjects()
const { projectId, epics, error: epicError, refresh: refreshEpics } = useEpics()

const allTickets = ref<EntitySummary[]>([])
const loading = ref(false)
const refreshing = ref(false)
const error = useRequestError('error.tickets')
const highlightedUids = ref<Set<string>>(new Set())

let activeController: AbortController | null = null
const highlightTimers = new Map<string, ReturnType<typeof setTimeout>>()

function readQueryString(key: string): string {
  const val = route.query[key]
  if (Array.isArray(val)) {
    return typeof val[0] === 'string' ? val[0].trim() : ''
  }
  return typeof val === 'string' ? val.trim() : ''
}

const viewMode = ref<ViewMode>('table')
const explicitView = computed(() => {
  const explicit = readQueryString('view')
  return explicit === 'table' || explicit === 'kanban' ? explicit : undefined
})
watch([projectId, () => route.fullPath], ([id, path]) => {
  viewMode.value = explicitView.value ?? savedTicketPosition(path, id)?.view
    ?? (id ? useProjectPreferences(id).settings.value.view : 'table')
}, { immediate: true })

onBoardDefaultChange(view => {
  const id = projectId.value
  viewMode.value = explicitView.value ?? useProjectPreferences(id).settings.value.view
  const saved = savedTicketPosition(route.fullPath, id)
  if (!saved) return
  // A different layout cannot reuse the old scroll offsets or focus target.
  if (saved.view !== viewMode.value) {
    history.replaceState({ ...history.state, ticketPosition: null }, '')
  } else if (view === null) {
    history.replaceState({ ...history.state, ticketPosition: { ...saved, collapsed: [] } }, '')
  }
})

const defaultStatus = computed(() => viewMode.value === 'table' ? 'open' : 'all')
const statusFilter = computed(() => readQueryString('status') || defaultStatus.value)
const closedRange = computed(() => {
  const value = readQueryString('closed')
  return value === '7' || value === 'all' ? value : '14'
})
const now = ref(Date.now())
const closedSince = computed(() =>
  viewMode.value === 'kanban' && closedRange.value !== 'all'
    ? now.value - Number(closedRange.value) * 86_400_000
    : null,
)

// An idle live board can stay open across the cutoff without receiving events.
watch([viewMode, closedRange], ([mode, range], _, onCleanup) => {
  if (mode !== 'kanban' || range === 'all') return
  now.value = Date.now()
  const timer = setInterval(() => { now.value = Date.now() }, 60_000)
  onCleanup(() => clearInterval(timer))
}, { immediate: true })

const epicFilter = computed(() =>
  readQueryString('without_epic') === 'true' ? WITHOUT_EPIC : readQueryString('epic_id'),
)
const priorityFilter = computed<string>(() => readQueryString('priority'))
const assigneeFilter = computed<string>(() => readQueryString('assignee'))
const labelFilter = computed<string>(
  () => readQueryString('label') || readQueryString('tag'),
)

const hasActiveFilters = computed(
  () =>
    Boolean(
      statusFilter.value !== defaultStatus.value ||
        (viewMode.value === 'kanban' && closedRange.value !== '14') ||
        epicFilter.value ||
        priorityFilter.value ||
        assigneeFilter.value ||
        labelFilter.value,
    ),
)

function updateQuery(patch: Record<string, string | undefined>): void {
  const next: LocationQueryRaw = { ...route.query }
  // Changing filters invalidates the saved path. Keep the restored view if its default changed.
  if (!next.view && viewMode.value !== useProjectPreferences(projectId.value).settings.value.view) {
    next.view = viewMode.value
  }
  // Normalize legacy `tag` query param into `label` if label is updated.
  if ('label' in patch) {
    delete next.tag
  }
  for (const [key, value] of Object.entries(patch)) {
    if (!value) {
      delete next[key]
    } else {
      next[key] = value
    }
  }
  // A replaced URL must not revive an old return position when filters are cleared.
  void router.replace({ query: next, state: { ticketPosition: null } })
}

function setViewMode(mode: ViewMode): void {
  useProjectPreferences(projectId.value).update({ view: mode })
  updateQuery({ view: mode })
}

function onStatusChange(event: Event): void {
  const val = (event.target as HTMLSelectElement).value
  updateQuery({ status: val === defaultStatus.value ? undefined : val })
}

function onClosedRangeChange(event: Event): void {
  const val = (event.target as HTMLSelectElement).value
  updateQuery({ closed: val === '14' ? undefined : val })
}

function onEpicChange(event: Event): void {
  const value = (event.target as HTMLSelectElement).value
  updateQuery({
    epic_id: value === WITHOUT_EPIC ? undefined : value,
    without_epic: value === WITHOUT_EPIC ? 'true' : undefined,
  })
}

function onPriorityChange(event: Event): void {
  const val = (event.target as HTMLSelectElement).value
  updateQuery({ priority: val || undefined })
}

function onAssigneeChange(event: Event): void {
  const val = (event.target as HTMLSelectElement).value
  updateQuery({ assignee: val || undefined })
}

function onLabelChange(event: Event): void {
  const val = (event.target as HTMLSelectElement).value
  updateQuery({ label: val || undefined })
}

function clearFilters(): void {
  updateQuery({
    epic_id: undefined,
    without_epic: undefined,
    status: undefined,
    closed: undefined,
    priority: undefined,
    assignee: undefined,
    label: undefined,
  })
}

const dependencyMap = computed(() => buildTicketDependencyMap(allTickets.value))

const availableAssignees = computed<string[]>(() => {
  const set = new Set<string>()
  for (const t of allTickets.value) {
    if (t.assignee && t.assignee.trim()) {
      set.add(t.assignee.trim())
    }
  }
  if (
    assigneeFilter.value &&
    assigneeFilter.value !== UNASSIGNED_FILTER_VALUE &&
    !set.has(assigneeFilter.value)
  ) {
    set.add(assigneeFilter.value)
  }
  return Array.from(set).sort((a, b) => a.localeCompare(b))
})

const availableLabels = computed<string[]>(() => {
  const set = new Set<string>()
  for (const t of allTickets.value) {
    for (const tag of t.tags) {
      if (tag && tag.trim()) {
        set.add(tag.trim())
      }
    }
  }
  if (labelFilter.value && !set.has(labelFilter.value)) {
    set.add(labelFilter.value)
  }
  return Array.from(set).sort((a, b) => a.localeCompare(b))
})

const filteredTickets = computed<EntitySummary[]>(() => {
  const st = statusFilter.value
  const since = closedSince.value
  const pr = priorityFilter.value
  const asg = assigneeFilter.value
  const lbl = labelFilter.value
  const epic = epicFilter.value

  return allTickets.value.filter((ticket) => {
    if (epic && (ticket.epic_id ?? WITHOUT_EPIC) !== epic) {
      return false
    }
    if (!matchesTicketStatus(ticket, st, since)) {
      return false
    }
    if (pr && ticket.priority !== pr) {
      return false
    }
    if (asg) {
      if (asg === UNASSIGNED_FILTER_VALUE) {
        if (ticket.assignee && ticket.assignee.trim() !== '') {
          return false
        }
      } else if (ticket.assignee !== asg) {
        return false
      }
    }
    if (lbl && !ticket.tags.includes(lbl)) {
      return false
    }
    return true
  })
})

function markHighlighted(uids: string[]): void {
  if (uids.length === 0) {
    return
  }
  const next = new Set(highlightedUids.value)
  for (const uid of uids) {
    next.add(uid)
    const prevTimer = highlightTimers.get(uid)
    if (prevTimer !== undefined) {
      clearTimeout(prevTimer)
    }
    const timer = setTimeout(() => {
      highlightTimers.delete(uid)
      const updated = new Set(highlightedUids.value)
      updated.delete(uid)
      highlightedUids.value = updated
    }, 2500)
    highlightTimers.set(uid, timer)
  }
  highlightedUids.value = next
}

async function fetchTickets(projectId: string, silent = false): Promise<void> {
  activeController?.abort()
  if (!silent || !projectId) allTickets.value = []
  if (!projectId) {
    loading.value = false
    refreshing.value = false
    error.value = null
    return
  }

  const controller = new AbortController()
  activeController = controller

  if (silent && allTickets.value.length > 0) {
    refreshing.value = true
  } else {
    loading.value = true
    error.value = null
  }

  try {
    // Dependency badges need the status of tickets outside the selected epic.
    const list: EntitySummary[] = []
    const limit = 1000
    while (true) {
      const page = await apiClient.listProjectEntities(
        projectId,
        { type: 'ticket', limit, offset: list.length },
        controller.signal,
      )
      if (controller.signal.aborted) return
      for (const ticket of page) {
        const id = parseFrontmatter(ticket.frontmatter_json).epic_id
        if (typeof id === 'string' && id) ticket.epic_id = id
        list.push(ticket)
      }
      if (page.length < limit) break
    }

    if (silent && allTickets.value.length > 0) {
      const prevByUid = new Map(allTickets.value.map((t) => [t.uid, t]))
      const changed: string[] = []
      for (const nextTicket of list) {
        const prev = prevByUid.get(nextTicket.uid)
        if (
          !prev ||
          prev.status !== nextTicket.status ||
          prev.revision !== nextTicket.revision ||
          prev.artifact_count !== nextTicket.artifact_count
        ) {
          changed.push(nextTicket.uid)
        }
      }
      if (changed.length > 0) {
        markHighlighted(changed)
      }
    }

    allTickets.value = list
    error.value = null
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      return
    }
    error.value = err
  } finally {
    if (activeController === controller) {
      activeController = null
      loading.value = false
      refreshing.value = false
    }
  }
}

watch(projectId, (id) => void fetchTickets(id), { immediate: true })
useProjectUpdates(projectId, () => void fetchTickets(projectId.value, true))

onUnmounted(() => {
  if (activeController) {
    activeController.abort()
  }
  for (const timer of highlightTimers.values()) {
    clearTimeout(timer)
  }
  highlightTimers.clear()
})
</script>

<template>
  <section class="flex h-full flex-col gap-4">
    <ProjectPrompt v-if="!selectedProject" />

    <template v-else>
      <!-- Header & View Mode Switcher -->
      <div class="@container rounded-xl border border-line bg-panel/60 p-4 wrap-anywhere">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <div class="flex flex-wrap items-center gap-2.5">
              <h2 class="text-lg font-semibold text-heading">{{ t('nav.tickets') }}</h2>
              <span class="rounded-full border border-edge/80 bg-canvas px-2 py-0.5 font-mono text-[11px] text-secondary">
                {{ formatNumber(filteredTickets.length) }} / {{ formatNumber(allTickets.length) }}
              </span>
              <span
                v-if="refreshing"
                class="font-mono text-[11px] text-accent"
              >
                {{ t('common.sync') }}
              </span>
            </div>
            <p class="mt-0.5 text-xs text-muted">
              {{ t('tickets.description', { project: selectedProject.project_id }) }}
            </p>
          </div>

          <button
            v-if="hasActiveFilters"
            type="button"
            class="ms-auto rounded-lg border border-edge bg-panel px-2.5 py-1.5 text-xs font-medium text-secondary transition hover:bg-subtle hover:text-heading"
            @click="clearFilters"
          >
            {{ t('common.resetFilters') }}
          </button>

          <!-- Table <-> Kanban Switcher -->
          <div
            class="inline-flex flex-wrap rounded-lg border border-line bg-canvas p-1"
            role="tablist"
            :aria-label="t('tickets.mode')"
          >
            <button
              type="button"
              role="tab"
              :aria-selected="viewMode === 'table'"
              :class="[
                'inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-xs font-medium transition',
                viewMode === 'table'
                  ? 'bg-accent-fill/20 text-accent-strong ring-1 ring-inset ring-accent-fill/30'
                  : 'text-muted hover:text-body',
              ]"
              @click="setViewMode('table')"
            >
              <svg class="h-3.5 w-3.5" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                <path
                  fill-rule="evenodd"
                  d="M2 4.75A.75.75 0 012.75 4h14.5a.75.75 0 010 1.5H2.75A.75.75 0 012 4.75zm0 5A.75.75 0 012.75 9h14.5a.75.75 0 010 1.5H2.75A.75.75 0 012 9.75zm0 5a.75.75 0 01.75-.75h14.5a.75.75 0 010 1.5H2.75a.75.75 0 01-.75-.75z"
                  clip-rule="evenodd"
                />
              </svg>
              <span>{{ t('tickets.table') }}</span>
            </button>

            <button
              type="button"
              role="tab"
              :aria-selected="viewMode === 'kanban'"
              :class="[
                'inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-xs font-medium transition',
                viewMode === 'kanban'
                  ? 'bg-accent-fill/20 text-accent-strong ring-1 ring-inset ring-accent-fill/30'
                  : 'text-muted hover:text-body',
              ]"
              @click="setViewMode('kanban')"
            >
              <svg class="h-3.5 w-3.5" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                <path d="M2.5 4A1.5 1.5 0 014 2.5h2A1.5 1.5 0 017.5 4v12A1.5 1.5 0 016 17.5H4A1.5 1.5 0 012.5 16V4zm6 0A1.5 1.5 0 0110 2.5h2A1.5 1.5 0 0113.5 4v8A1.5 1.5 0 0112 13.5h-2A1.5 1.5 0 018.5 12V4zm6 0A1.5 1.5 0 0116 2.5h.5A1.5 1.5 0 0118 4v10a1.5 1.5 0 01-1.5 1.5H16a1.5 1.5 0 01-1.5-1.5V4z" />
              </svg>
              <span>{{ t('tickets.kanban') }}</span>
            </button>
          </div>
        </div>

        <!-- Filters Bar (URL-synced) -->
        <div class="mt-3 grid grid-cols-1 gap-2.5 border-t border-line/80 pt-3 @min-[17rem]:grid-cols-2 @min-[33rem]:grid-cols-3 @min-[54rem]:auto-cols-fr @min-[54rem]:grid-flow-col @min-[54rem]:grid-cols-none [&_select]:w-full max-xl:[&_select]:px-1.5">
          <div>
            <label for="filter-epic" class="font-mono text-[10px] uppercase tracking-wider text-muted">
              {{ t('type.epic') }}
            </label>
            <select
              id="filter-epic"
              :value="epicFilter"
              class="rounded-lg border border-edge/80 bg-canvas px-2.5 py-1.5 text-xs text-body"
              @change="onEpicChange"
            >
              <option value="">{{ t('tickets.allEpics') }}</option>
              <option :value="WITHOUT_EPIC">{{ t('tickets.withoutEpic') }}</option>
              <option v-if="epicFilter && epicFilter !== WITHOUT_EPIC && !epics.some(e => e.id === epicFilter)" :value="epicFilter">
                {{ epicFilter }}
              </option>
              <option v-for="epic in epics" :key="epic.uid" :value="epic.id">
                {{ epic.id }} · {{ epic.title }}
              </option>
            </select>
          </div>
          <!-- Status -->
          <div>
            <label for="filter-status" class="font-mono text-[10px] uppercase tracking-wider text-muted">
              {{ t('common.status') }}
            </label>
            <select
              id="filter-status"
              :value="statusFilter"
              class="rounded-lg border border-edge/80 bg-canvas px-2.5 py-1.5 text-xs text-body transition focus:border-focus"
              @change="onStatusChange"
            >
              <option value="open">{{ t('tickets.open') }}</option>
              <option value="all">{{ t('tickets.allStatuses') }}</option>
              <option v-for="st in TICKET_STATUSES" :key="st" :value="st">
                {{ codeLabel('status', st) }}
              </option>
            </select>
          </div>

          <div v-if="viewMode === 'kanban'">
            <label for="filter-closed" class="font-mono text-[10px] uppercase tracking-wider text-muted">
              {{ t('tickets.closed') }}
            </label>
            <select
              id="filter-closed"
              :title="t('tickets.closedHint')"
              :value="closedRange"
              class="rounded-lg border border-edge/80 bg-canvas px-2.5 py-1.5 text-xs text-body"
              @change="onClosedRangeChange"
            >
              <option value="7">{{ t('tickets.week') }}</option>
              <option value="14">{{ t('tickets.fortnight') }}</option>
              <option value="all">{{ t('tickets.allTime') }}</option>
            </select>
          </div>

          <!-- Priority -->
          <div>
            <label for="filter-priority" class="font-mono text-[10px] uppercase tracking-wider text-muted">
              {{ t('tickets.priority') }}
            </label>
            <select
              id="filter-priority"
              :value="priorityFilter"
              class="rounded-lg border border-edge/80 bg-canvas px-2.5 py-1.5 text-xs text-body transition focus:border-focus"
              @change="onPriorityChange"
            >
              <option value="">{{ t('tickets.allPriorities') }}</option>
              <option v-for="pr in TICKET_PRIORITIES" :key="pr" :value="pr">
                {{ codeLabel('priority', pr) }}
              </option>
            </select>
          </div>

          <!-- Assignee -->
          <div>
            <label for="filter-assignee" class="font-mono text-[10px] uppercase tracking-wider text-muted">
              {{ t('tickets.assignee') }}
            </label>
            <select
              id="filter-assignee"
              :value="assigneeFilter"
              class="rounded-lg border border-edge/80 bg-canvas px-2.5 py-1.5 text-xs text-body transition focus:border-focus"
              @change="onAssigneeChange"
            >
              <option value="">{{ t('tickets.allAssignees') }}</option>
              <option :value="UNASSIGNED_FILTER_VALUE">{{ t('tickets.unassigned') }}</option>
              <option v-for="asg in availableAssignees" :key="asg" :value="asg">
                {{ asg }}
              </option>
            </select>
          </div>

          <!-- Label -->
          <div>
            <label for="filter-label" class="font-mono text-[10px] uppercase tracking-wider text-muted">
              {{ t('tickets.label') }}
            </label>
            <select
              id="filter-label"
              :value="labelFilter"
              class="rounded-lg border border-edge/80 bg-canvas px-2.5 py-1.5 text-xs text-body transition focus:border-focus"
              @change="onLabelChange"
            >
              <option value="">{{ t('tickets.allLabels') }}</option>
              <option v-for="lbl in availableLabels" :key="lbl" :value="lbl">
                {{ lbl }}
              </option>
            </select>
          </div>
        </div>
      </div>

      <!-- Error Banner -->
      <div v-if="epicError" role="alert" class="text-sm text-danger">
        {{ epicError }} <button type="button" class="underline" @click="refreshEpics">{{ t('epics.retry') }}</button>
      </div>
      <div
        v-if="error"
        role="alert"
        class="rounded-xl border border-danger-fill/40 bg-danger-fill/10 p-4 text-sm text-danger"
      >
        {{ error }}
        <button type="button" class="ms-2 underline" @click="fetchTickets(projectId)">{{ t('common.retry') }}</button>
      </div>

      <!-- Initial Loading -->
      <div
        v-else-if="loading && allTickets.length === 0"
        class="rounded-xl border border-line bg-panel/50 p-8 text-center text-sm text-muted"
      >
        {{ t('tickets.loading') }}
      </div>

      <p v-else-if="!allTickets.length" class="rounded-xl border border-line bg-panel/50 p-8 text-center text-sm text-muted">
        {{ t('tickets.empty') }}
      </p>

      <!-- Tickets Table or Read-Only Kanban -->
      <template v-else>
        <p v-if="viewMode === 'kanban' && !filteredTickets.length" class="text-center text-sm text-muted">
          {{ t('tickets.noMatches') }}
        </p>
        <TicketsTable
          v-if="viewMode === 'table'"
          :tickets="filteredTickets"
          :dependency-map="dependencyMap"
          :highlighted-uids="highlightedUids"
        />

        <KanbanBoard
          v-else
          :tickets="filteredTickets"
          :dependency-map="dependencyMap"
          :highlighted-uids="highlightedUids"
          :active-status-filter="statusFilter"
        />
      </template>
    </template>
  </section>
</template>
