<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter, type LocationQueryRaw } from 'vue-router'
import { apiClient } from '../api/client'
import type { AuditEvent, EntityType, SSEEvent } from '../api/types'
import { useEventListener, useEventStream, useOnReconnect } from '../composables/useEventStream'
import { useHealth } from '../composables/useHealth'
import { useProjects } from '../composables/useProjects'
import LinkDiagnostics from '../components/LinkDiagnostics.vue'
import {
  entityTypeBadgeClass,
  parseEntityUid,
  shortHash,
} from '../utils/entity'
import hljs from '../utils/highlight'
import { t, formatTimestamp, codeLabel, formatNumber, type MessageKey } from '../i18n'
import { useRequestError } from '../i18n/errors'

type ActiveTab = 'audit' | 'health' | 'links'
type SortOrder = 'desc' | 'asc'

const PAGE_SIZES = [25, 50, 100] as const

const KNOWN_ACTION_GROUPS: ReadonlyArray<{ label: MessageKey; actions: readonly string[] }> = [
  {
    label: 'nav.tickets',
    actions: [
      'ticket.create',
      'ticket.set_status',
      'ticket.append_worklog',
      'ticket.update_fields',
      'ticket.update_body',
      'ticket.collect_artifacts',
    ],
  },
  {
    label: 'nav.adrs',
    actions: [
      'adr.create',
      'adr.update_proposed',
      'adr.accept',
      'adr.reject',
      'adr.supersede',
    ],
  },
  {
    label: 'nav.docs',
    actions: [
      'doc.create',
      'doc.update_section',
      'doc.append',
      'doc.replace_body',
      'doc.set_status',
    ],
  },
  {
    label: 'nav.projects',
    actions: ['project.create', 'project.update', 'project.set_status'],
  },
  {
    label: 'health.index',
    actions: ['index.reindex'],
  },
]

const ALL_KNOWN_ACTIONS = new Set(KNOWN_ACTION_GROUPS.flatMap((g) => g.actions))

const NAVIGABLE_ENTITY_TYPES = new Set<string>(['project', 'ticket', 'adr', 'doc'])
const ENTITY_TYPE_ORDER: readonly EntityType[] = ['project', 'ticket', 'adr', 'doc']

const route = useRoute()
const router = useRouter()

const {
  health,
  loading: healthLoading,
  error: healthError,
  lastUpdatedAt: healthLastUpdatedAt,
  validationErrors,
  validationErrorCount,
  isDegraded,
  refresh: refreshHealth,
} = useHealth()

const { projects, selectedProjectId } = useProjects()
const { isLive, statusLabel } = useEventStream()

function readTab(value: unknown): ActiveTab {
  return value === 'health' || value === 'links' ? value : 'audit'
}
const activeTab = ref<ActiveTab>(readTab(route.query.tab))

// Audit filter state
const projectFilter = ref<string>(readQueryString(route.query.project))
const actorFilter = ref<string>(readQueryString(route.query.actor))
const runIdFilter = ref<string>(readQueryString(route.query.run_id))
const actionFilter = ref<string>(readQueryString(route.query.action))
const entityUidFilter = ref<string>(readQueryString(route.query.entity_uid))
const sortOrder = ref<SortOrder>(route.query.order === 'asc' ? 'asc' : 'desc')
const pageSize = ref<number>(50)
const pageIndex = ref<number>(0)

// Audit list state
const events = ref<AuditEvent[]>([])
const hasNextPage = ref(false)
const auditLoading = ref(false)
const auditError = useRequestError('error.audit')
const expandedIds = ref<Set<number>>(new Set())

// Live SSE state
const liveEnabled = ref(true)
const pendingLiveCount = ref(0)
const recentLiveIds = ref<Set<number>>(new Set())
const livePulse = ref(false)

// Copy feedback state
const copiedKey = ref<string | null>(null)

// Health diagnostics filter
const validationSearch = ref('')

let listController: AbortController | null = null
let liveController: AbortController | null = null
let filterDebounceTimer: ReturnType<typeof setTimeout> | null = null
let liveDebounceTimer: ReturnType<typeof setTimeout> | null = null
let pulseTimer: ReturnType<typeof setTimeout> | null = null
let copiedTimer: ReturnType<typeof setTimeout> | null = null
const liveHighlightTimers = new Map<number, ReturnType<typeof setTimeout>>()
let syncingFromRoute = false

function readQueryString(val: unknown): string {
  if (Array.isArray(val)) {
    return typeof val[0] === 'string' ? val[0].trim() : ''
  }
  return typeof val === 'string' ? val.trim() : ''
}

const hasActiveFilters = computed(
  () =>
    Boolean(
      projectFilter.value ||
        actorFilter.value ||
        runIdFilter.value ||
        actionFilter.value ||
        entityUidFilter.value,
    ),
)

const isCustomActionFilter = computed(
  () => Boolean(actionFilter.value) && !ALL_KNOWN_ACTIONS.has(actionFilter.value),
)

const isCustomProjectFilter = computed(
  () =>
    Boolean(projectFilter.value) &&
    !projects.value.some((p) => p.project_id === projectFilter.value),
)

const rangeStart = computed(() => (events.value.length === 0 ? 0 : pageIndex.value * pageSize.value + 1))
const rangeEnd = computed(() => pageIndex.value * pageSize.value + events.value.length)

const maxLoadedId = computed(() => {
  let maxId = 0
  for (const ev of events.value) {
    if (ev.id > maxId) {
      maxId = ev.id
    }
  }
  return maxId
})

const entityTypeCounters = computed(() => {
  const byType = health.value?.entities_by_type ?? {}
  return ENTITY_TYPE_ORDER.map((type) => ({
    type,
    count: byType[type] ?? 0,
  }))
})

const filteredValidationErrors = computed(() => {
  const q = validationSearch.value.trim().toLowerCase()
  if (!q) {
    return validationErrors.value
  }
  return validationErrors.value.filter(
    (item) =>
      item.file_path.toLowerCase().includes(q) ||
      item.error_code.toLowerCase().includes(q) ||
      item.message.toLowerCase().includes(q),
  )
})

function buildQueryParams(): LocationQueryRaw {
  if (activeTab.value === 'links') {
    return { tab: 'links', project: projectFilter.value || selectedProjectId.value || undefined }
  }
  const q: LocationQueryRaw = {}
  if (activeTab.value === 'health') {
    q.tab = 'health'
  }
  if (projectFilter.value) {
    q.project = projectFilter.value
  }
  if (actorFilter.value) {
    q.actor = actorFilter.value
  }
  if (runIdFilter.value) {
    q.run_id = runIdFilter.value
  }
  if (actionFilter.value) {
    q.action = actionFilter.value
  }
  if (entityUidFilter.value) {
    q.entity_uid = entityUidFilter.value
  }
  if (sortOrder.value === 'asc') {
    q.order = 'asc'
  }
  return q
}

function syncUrlQuery(): void {
  if (syncingFromRoute) {
    return
  }
  const nextQuery = buildQueryParams()
  const currentKeys = Object.keys(route.query)
  const nextKeys = Object.keys(nextQuery)
  const same =
    currentKeys.length === nextKeys.length &&
    nextKeys.every((key) => readQueryString(route.query[key]) === String(nextQuery[key] ?? ''))
  if (!same) {
    void router.replace({ name: 'audit', query: nextQuery })
  }
}

function currentFilterParams() {
  return {
    project: projectFilter.value || undefined,
    actor: actorFilter.value || undefined,
    run_id: runIdFilter.value || undefined,
    action: actionFilter.value || undefined,
    entity_uid: entityUidFilter.value || undefined,
  }
}

async function fetchAuditEvents(options?: { silent?: boolean }): Promise<void> {
  if (listController) {
    listController.abort()
  }
  const controller = new AbortController()
  listController = controller

  if (!options?.silent) {
    auditLoading.value = true
    auditError.value = null
  }

  try {
    const fetched = await apiClient.listAudit(
      {
        ...currentFilterParams(),
        order: sortOrder.value,
        limit: pageSize.value + 1,
        offset: pageIndex.value * pageSize.value,
      },
      controller.signal,
    )
    if (controller.signal.aborted) {
      return
    }
    hasNextPage.value = fetched.length > pageSize.value
    events.value = hasNextPage.value ? fetched.slice(0, pageSize.value) : fetched
    auditError.value = null
    if (pageIndex.value === 0 && sortOrder.value === 'desc') {
      pendingLiveCount.value = 0
    }
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      return
    }
    if (!options?.silent) {
      auditError.value = err
    }
  } finally {
    if (listController === controller) {
      listController = null
      auditLoading.value = false
    }
  }
}

function triggerLivePulse(): void {
  livePulse.value = true
  if (pulseTimer !== null) {
    clearTimeout(pulseTimer)
  }
  pulseTimer = setTimeout(() => {
    livePulse.value = false
  }, 1800)
}

function markRecentLive(ids: number[]): void {
  if (ids.length === 0) {
    return
  }
  const next = new Set(recentLiveIds.value)
  for (const id of ids) {
    next.add(id)
    const existing = liveHighlightTimers.get(id)
    if (existing) {
      clearTimeout(existing)
    }
    const timer = setTimeout(() => {
      liveHighlightTimers.delete(id)
      const updated = new Set(recentLiveIds.value)
      updated.delete(id)
      recentLiveIds.value = updated
    }, 4500)
    liveHighlightTimers.set(id, timer)
  }
  recentLiveIds.value = next
}

async function fetchIncrementalLiveEvents(): Promise<void> {
  if (pageIndex.value !== 0 || sortOrder.value !== 'desc') {
    pendingLiveCount.value += 1
    return
  }

  const afterId = maxLoadedId.value
  if (afterId <= 0) {
    await fetchAuditEvents({ silent: true })
    return
  }

  if (liveController) {
    liveController.abort()
  }
  const controller = new AbortController()
  liveController = controller

  try {
    const incoming = await apiClient.listAudit(
      {
        ...currentFilterParams(),
        after_id: afterId,
        order: 'asc',
        limit: 100,
      },
      controller.signal,
    )
    if (controller.signal.aborted || incoming.length === 0) {
      return
    }

    const existingIds = new Set(events.value.map((e) => e.id))
    const fresh = incoming.filter((e) => !existingIds.has(e.id))
    if (fresh.length === 0) {
      return
    }

    const merged = [...fresh.reverse(), ...events.value]
    if (merged.length > pageSize.value) {
      hasNextPage.value = true
      events.value = merged.slice(0, pageSize.value)
    } else {
      events.value = merged
    }

    markRecentLive(fresh.map((e) => e.id))
    triggerLivePulse()
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      return
    }
    // Keep existing list intact on transient live-poll failure.
  } finally {
    if (liveController === controller) {
      liveController = null
    }
  }
}

function handleSSEEvent(ev: SSEEvent): void {
  if (activeTab.value !== 'audit') return
  if (
    projectFilter.value &&
    ev.type !== 'reindex.completed' &&
    ev.project &&
    ev.project !== projectFilter.value
  ) {
    return
  }
  if (actorFilter.value && ev.actor && ev.actor !== actorFilter.value) {
    return
  }
  if (runIdFilter.value && ev.run_id && ev.run_id !== runIdFilter.value) {
    return
  }

  if (!liveEnabled.value || pageIndex.value > 0 || sortOrder.value === 'asc') {
    pendingLiveCount.value += 1
    return
  }

  if (liveDebounceTimer !== null) {
    clearTimeout(liveDebounceTimer)
  }
  liveDebounceTimer = setTimeout(() => {
    liveDebounceTimer = null
    void fetchIncrementalLiveEvents()
  }, 250)
}

useEventListener(
  ['entity.created', 'entity.updated', 'artifact.added', 'reindex.completed'],
  handleSSEEvent,
)
useOnReconnect(() => {
  if (activeTab.value === 'audit' && liveEnabled.value && pageIndex.value === 0 && sortOrder.value === 'desc') {
    void fetchAuditEvents({ silent: true })
  }
})

function scheduleFilterFetch(immediate = false): void {
  pageIndex.value = 0
  pendingLiveCount.value = 0
  syncUrlQuery()

  if (filterDebounceTimer !== null) {
    clearTimeout(filterDebounceTimer)
    filterDebounceTimer = null
  }

  if (immediate) {
    void fetchAuditEvents()
    return
  }

  filterDebounceTimer = setTimeout(() => {
    filterDebounceTimer = null
    void fetchAuditEvents()
  }, 250)
}

function setTab(tab: ActiveTab): void {
  if (tab === activeTab.value) return
  activeTab.value = tab
  syncUrlQuery()
  if (tab === 'health') {
    void refreshHealth()
  }
  if (tab === 'audit') void fetchAuditEvents()
}

function resetFilters(): void {
  projectFilter.value = ''
  actorFilter.value = ''
  runIdFilter.value = ''
  actionFilter.value = ''
  entityUidFilter.value = ''
  sortOrder.value = 'desc'
  pageIndex.value = 0
  scheduleFilterFetch(true)
}

function applyRunIdFilter(runId: string): void {
  if (!runId) {
    return
  }
  activeTab.value = 'audit'
  runIdFilter.value = runId
  scheduleFilterFetch(true)
}

function applyActorFilter(actor: string): void {
  if (!actor) {
    return
  }
  activeTab.value = 'audit'
  actorFilter.value = actor
  scheduleFilterFetch(true)
}

function applyActionFilter(action: string): void {
  if (!action) {
    return
  }
  activeTab.value = 'audit'
  actionFilter.value = action
  scheduleFilterFetch(true)
}

function toggleOrder(): void {
  sortOrder.value = sortOrder.value === 'desc' ? 'asc' : 'desc'
  scheduleFilterFetch(true)
}

function toggleLive(): void {
  liveEnabled.value = !liveEnabled.value
  if (liveEnabled.value && pendingLiveCount.value > 0) {
    jumpToLatest()
  }
}

function jumpToLatest(): void {
  liveEnabled.value = true
  sortOrder.value = 'desc'
  pageIndex.value = 0
  pendingLiveCount.value = 0
  syncUrlQuery()
  void fetchAuditEvents()
}

function goPrevPage(): void {
  if (pageIndex.value === 0) {
    return
  }
  pageIndex.value -= 1
  void fetchAuditEvents()
}

function goNextPage(): void {
  if (!hasNextPage.value) {
    return
  }
  pageIndex.value += 1
  void fetchAuditEvents()
}

function onPageSizeChange(event: Event): void {
  const value = Number((event.target as HTMLSelectElement).value)
  if (Number.isFinite(value) && value > 0) {
    pageSize.value = value
    pageIndex.value = 0
    void fetchAuditEvents()
  }
}

function toggleExpand(id: number): void {
  const next = new Set(expandedIds.value)
  if (next.has(id)) {
    next.delete(id)
  } else {
    next.add(id)
  }
  expandedIds.value = next
}

function isExpanded(id: number): boolean {
  return expandedIds.value.has(id)
}

function expandAllVisible(): void {
  expandedIds.value = new Set(events.value.map((e) => e.id))
}

function collapseAll(): void {
  expandedIds.value = new Set()
}

function isNavigableEntityUid(uid?: string): boolean {
  if (!uid) {
    return false
  }
  const parsed = parseEntityUid(uid)
  return Boolean(parsed.project && parsed.localId && NAVIGABLE_ENTITY_TYPES.has(parsed.type))
}

function roleBadgeClass(role: string): string {
  switch (role) {
    case 'agent':
      return 'border-accent-fill/30 bg-accent-fill/15 text-accent'
    case 'harness':
      return 'border-warning-fill/30 bg-warning-fill/15 text-warning'
    default:
      return 'border-edge bg-subtle text-secondary'
  }
}

function actionBadgeClass(action: string): string {
  if (action.includes('create')) {
    return 'border-success-fill/30 bg-success-fill/15 text-success'
  }
  if (action.includes('status') || action.includes('accept') || action.includes('supersede')) {
    return 'border-info-fill/30 bg-info-fill/15 text-info'
  }
  if (action.includes('reject')) {
    return 'border-danger-fill/30 bg-danger-fill/15 text-danger'
  }
  if (action.includes('artifact')) {
    return 'border-adr-fill/30 bg-adr-fill/15 text-adr'
  }
  if (action.includes('worklog')) {
    return 'border-doc-fill/30 bg-doc-fill/15 text-doc'
  }
  if (action.includes('reindex')) {
    return 'border-warning-fill/30 bg-warning-fill/15 text-warning'
  }
  return 'border-edge bg-subtle/90 text-body'
}

function formatDetailsJson(details?: Record<string, unknown>): string {
  if (!details || Object.keys(details).length === 0) {
    return '{}'
  }
  try {
    return JSON.stringify(details, null, 2)
  } catch {
    return '{}'
  }
}

function highlightJson(details?: Record<string, unknown>): string {
  const raw = formatDetailsJson(details)
  try {
    return hljs.highlight(raw, { language: 'json', ignoreIllegals: true }).value
  } catch {
    return raw
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
  }
}

function hasDetailsPayload(details?: Record<string, unknown>): boolean {
  return Boolean(details && Object.keys(details).length > 0)
}

async function copyText(value: string, key: string): Promise<void> {
  if (!value) {
    return
  }
  try {
    await navigator.clipboard.writeText(value)
    copiedKey.value = key
    if (copiedTimer !== null) {
      clearTimeout(copiedTimer)
    }
    copiedTimer = setTimeout(() => {
      if (copiedKey.value === key) {
        copiedKey.value = null
      }
    }, 1800)
  } catch {
    // ignore clipboard failures in restricted contexts
  }
}

// React to external URL query changes (e.g. clicking run_id in Worklog/Artifact or Open Diagnostics banner)
watch(
  () => route.query,
  (q) => {
    syncingFromRoute = true
    const nextTab = readTab(q.tab)
    if (nextTab === 'links') {
      activeTab.value = nextTab
      syncingFromRoute = false
      return
    }
    const nextProject = readQueryString(q.project)
    const nextActor = readQueryString(q.actor)
    const nextRunId = readQueryString(q.run_id)
    const nextAction = readQueryString(q.action)
    const nextEntityUid = readQueryString(q.entity_uid)
    const nextOrder: SortOrder = q.order === 'asc' ? 'asc' : 'desc'

    const filtersChanged =
      nextProject !== projectFilter.value ||
      nextActor !== actorFilter.value ||
      nextRunId !== runIdFilter.value ||
      nextAction !== actionFilter.value ||
      nextEntityUid !== entityUidFilter.value ||
      nextOrder !== sortOrder.value

    activeTab.value = nextTab
    projectFilter.value = nextProject
    actorFilter.value = nextActor
    runIdFilter.value = nextRunId
    actionFilter.value = nextAction
    entityUidFilter.value = nextEntityUid
    sortOrder.value = nextOrder
    syncingFromRoute = false

    if (filtersChanged) {
      pageIndex.value = 0
      pendingLiveCount.value = 0
      void fetchAuditEvents()
    }
  },
)

// Initial load
if (activeTab.value === 'audit') void fetchAuditEvents()

onUnmounted(() => {
  if (listController) {
    listController.abort()
  }
  if (liveController) {
    liveController.abort()
  }
  if (filterDebounceTimer !== null) {
    clearTimeout(filterDebounceTimer)
  }
  if (liveDebounceTimer !== null) {
    clearTimeout(liveDebounceTimer)
  }
  if (pulseTimer !== null) {
    clearTimeout(pulseTimer)
  }
  if (copiedTimer !== null) {
    clearTimeout(copiedTimer)
  }
  for (const timer of liveHighlightTimers.values()) {
    clearTimeout(timer)
  }
  liveHighlightTimers.clear()
})
</script>

<template>
  <section class="flex h-full flex-col gap-4">
    <!-- Header + Tabs -->
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h2 class="text-lg font-semibold text-heading">{{ t('audit.heading') }}</h2>
        <p class="text-sm text-muted">
          {{ t('audit.description') }}
        </p>
      </div>

      <!-- Segmented Tab Switcher -->
      <div
        class="inline-flex flex-wrap rounded-xl border border-line bg-panel/80 p-1"
        role="tablist"
        :aria-label="t('audit.tabs')"
      >
        <button
          type="button"
          role="tab"
          :aria-selected="activeTab === 'audit'"
          :class="[
            'inline-flex items-center gap-2 rounded-lg px-3.5 py-1.5 text-xs font-semibold transition',
            activeTab === 'audit'
              ? 'bg-accent-fill/20 text-accent-strong ring-1 ring-inset ring-accent-fill/35'
              : 'text-muted hover:text-body',
          ]"
          @click="setTab('audit')"
        >
          <span>{{ t('audit.log') }}</span>
          <span
            v-if="health"
            class="rounded-full bg-subtle/90 px-1.5 py-0.2 font-mono text-[10px] text-secondary"
          >
            {{ formatNumber(health.total_audit_events) }}
          </span>
        </button>

        <button
          type="button"
          role="tab"
          :aria-selected="activeTab === 'health'"
          :class="[
            'inline-flex items-center gap-2 rounded-lg px-3.5 py-1.5 text-xs font-semibold transition',
            activeTab === 'health'
              ? 'bg-accent-fill/20 text-accent-strong ring-1 ring-inset ring-accent-fill/35'
              : 'text-muted hover:text-body',
          ]"
          @click="setTab('health')"
        >
          <span>{{ t('health.heading') }}</span>
          <span
            v-if="validationErrorCount > 0"
            class="rounded-full bg-warning-fill/20 px-1.5 py-0.2 font-mono text-[10px] font-semibold text-warning ring-1 ring-inset ring-warning-fill/40"
          >
            {{ formatNumber(validationErrorCount) }}
          </span>
          <span
            v-else-if="health"
            class="h-2 w-2 rounded-full bg-success-fill"
            :title="t('health.healthy')"
          />
        </button>
        <button
          type="button"
          role="tab"
          :aria-selected="activeTab === 'links'"
          class="rounded-lg px-3.5 py-1.5 text-xs font-semibold text-muted hover:text-body aria-selected:bg-accent-fill/20 aria-selected:text-accent-strong aria-selected:ring-1 aria-selected:ring-accent-fill/35"
          @click="setTab('links')"
        >
          {{ t('links.tab') }}
        </button>
      </div>
    </div>

    <!-- ==================== TAB 1: AUDIT LOG ==================== -->
    <div v-if="activeTab === 'audit'" class="flex min-h-0 flex-1 flex-col gap-4">
      <!-- Session Banner when filtering by run_id -->
      <div
        v-if="runIdFilter"
        class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-accent-fill/35 bg-accent-fill/10 px-4 py-3"
      >
        <div class="flex flex-wrap items-center gap-2.5 text-xs">
          <span
            class="rounded border border-accent-fill/40 bg-accent-fill/20 px-2 py-0.5 font-mono text-[11px] font-semibold uppercase text-accent-strong"
          >
            {{ t('audit.session') }}
          </span>
          <span class="text-secondary">{{ t('audit.trail') }}:</span>
          <code
            class="rounded border border-edge bg-canvas/90 px-2 py-0.5 font-mono text-xs font-semibold text-heading"
          >
            {{ runIdFilter }}
          </code>
        </div>
        <div class="flex items-center gap-2">
          <button
            v-if="sortOrder === 'desc'"
            type="button"
            class="rounded-lg border border-accent-fill/35 bg-accent-fill/15 px-2.5 py-1 font-mono text-[11px] text-accent-strong transition hover:bg-accent-fill/25"
            @click="toggleOrder"
          >
            {{ t('audit.oldestFirst') }}
          </button>
          <button
            type="button"
            class="rounded-lg border border-edge bg-panel px-2.5 py-1 font-mono text-[11px] text-secondary transition hover:border-muted hover:text-heading"
            @click="
              () => {
                runIdFilter = ''
                scheduleFilterFetch(true)
              }
            "
          >
            {{ t('audit.clearRun') }}
          </button>
        </div>
      </div>

      <!-- Filter Bar -->
      <div class="rounded-xl border border-line bg-panel/60 p-4">
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <!-- Project filter -->
          <div>
            <label
              for="audit-filter-project"
              class="mb-1 block font-mono text-[10px] font-medium uppercase tracking-wider text-muted"
            >
              {{ t('type.project') }}
            </label>
            <select
              id="audit-filter-project"
              v-model="projectFilter"
              class="w-full rounded-lg border border-edge/80 bg-canvas/90 px-2.5 py-1.5 text-xs text-body transition focus:border-focus focus:ring-2 focus:ring-accent-fill/20"
              @change="scheduleFilterFetch(true)"
            >
              <option value="">{{ t('projects.all') }}</option>
              <option v-if="isCustomProjectFilter" :value="projectFilter">
                {{ projectFilter }}
              </option>
              <option v-for="proj in projects" :key="proj.project_id" :value="proj.project_id">
                {{ proj.title || proj.project_id }} ({{ proj.project_id }})
              </option>
            </select>
          </div>

          <!-- Actor filter -->
          <div>
            <label
              for="audit-filter-actor"
              class="mb-1 block font-mono text-[10px] font-medium uppercase tracking-wider text-muted"
            >
              {{ t('audit.actor') }}
            </label>
            <div class="relative">
              <input
                id="audit-filter-actor"
                v-model.trim="actorFilter"
                type="text"
                :placeholder="t('audit.actorExample')"
                class="w-full rounded-lg border border-edge/80 bg-canvas/90 px-2.5 py-1.5 pr-7 font-mono text-xs text-body placeholder-muted transition focus:border-focus focus:ring-2 focus:ring-accent-fill/20"
                @input="scheduleFilterFetch(false)"
                @keydown.enter="scheduleFilterFetch(true)"
              />
              <button
                v-if="actorFilter"
                type="button"
                class="absolute right-1.5 top-1/2 -translate-y-1/2 rounded p-0.5 text-muted hover:text-heading"
                :aria-label="t('audit.clearActor')"
                @click="
                  () => {
                    actorFilter = ''
                    scheduleFilterFetch(true)
                  }
                "
              >
                ×
              </button>
            </div>
          </div>

          <!-- Run ID filter -->
          <div>
            <label
              for="audit-filter-run-id"
              class="mb-1 block font-mono text-[10px] font-medium uppercase tracking-wider text-muted"
            >
              {{ t('audit.runId') }}
            </label>
            <div class="relative">
              <input
                id="audit-filter-run-id"
                v-model.trim="runIdFilter"
                type="text"
                :placeholder="t('audit.runExample')"
                class="w-full rounded-lg border border-edge/80 bg-canvas/90 px-2.5 py-1.5 pr-7 font-mono text-xs text-body placeholder-muted transition focus:border-focus focus:ring-2 focus:ring-accent-fill/20"
                @input="scheduleFilterFetch(false)"
                @keydown.enter="scheduleFilterFetch(true)"
              />
              <button
                v-if="runIdFilter"
                type="button"
                class="absolute right-1.5 top-1/2 -translate-y-1/2 rounded p-0.5 text-muted hover:text-heading"
                :aria-label="t('audit.clearRunFilter')"
                @click="
                  () => {
                    runIdFilter = ''
                    scheduleFilterFetch(true)
                  }
                "
              >
                ×
              </button>
            </div>
          </div>

          <!-- Action filter -->
          <div>
            <label
              for="audit-filter-action"
              class="mb-1 block font-mono text-[10px] font-medium uppercase tracking-wider text-muted"
            >
              {{ t('audit.action') }}
            </label>
            <select
              id="audit-filter-action"
              v-model="actionFilter"
              class="w-full rounded-lg border border-edge/80 bg-canvas/90 px-2.5 py-1.5 font-mono text-xs text-body transition focus:border-focus focus:ring-2 focus:ring-accent-fill/20"
              @change="scheduleFilterFetch(true)"
            >
              <option value="">{{ t('audit.allActions') }}</option>
              <option v-if="isCustomActionFilter" :value="actionFilter">
                {{ actionFilter }}
              </option>
              <optgroup v-for="group in KNOWN_ACTION_GROUPS" :key="group.label" :label="t(group.label)">
                <option v-for="act in group.actions" :key="act" :value="act">
                  {{ act }}
                </option>
              </optgroup>
            </select>
          </div>
        </div>

        <!-- Secondary Toolbar: live status, sort, page size, expand/collapse, reset -->
        <div
          class="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-line/80 pt-3"
        >
          <div class="flex flex-wrap items-center gap-2">
            <!-- SSE Live Toggle -->
            <button
              type="button"
              :class="[
                'inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 font-mono text-[11px] font-medium transition',
                liveEnabled && isLive
                  ? 'border-success-fill/35 bg-success-fill/10 text-success'
                  : liveEnabled
                    ? 'border-warning-fill/35 bg-warning-fill/10 text-warning'
                    : 'border-edge bg-canvas text-muted hover:text-body',
                livePulse ? 'ring-2 ring-accent-fill/50' : '',
              ]"
              :title="liveEnabled ? t('stream.pause') : t('stream.resume')"
              @click="toggleLive"
            >
              <span
                :class="[
                  'h-1.5 w-1.5 rounded-full',
                  liveEnabled && isLive
                    ? 'bg-success-fill'
                    : liveEnabled
                      ? 'bg-warning-fill'
                      : 'bg-canceled',
                ]"
              />
              <span>{{ liveEnabled ? t('stream.updates', { status: statusLabel }) : t('stream.paused') }}</span>
            </button>

            <!-- Pending new events pill -->
            <button
              v-if="pendingLiveCount > 0"
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border border-accent-fill/40 bg-accent-fill/20 px-2.5 py-1 font-mono text-[11px] font-semibold text-accent-strong transition hover:bg-accent-fill/30"
              @click="jumpToLatest"
            >
              <span>{{ t('count.newEvents', { count: pendingLiveCount }) }}</span>
              <span>↑</span>
            </button>

            <!-- Entity UID filter chip if active via URL -->
            <span
              v-if="entityUidFilter"
              class="inline-flex items-center gap-1.5 rounded-lg border border-edge bg-canvas px-2 py-1 font-mono text-[11px] text-secondary"
            >
              <span>{{ t('audit.entity') }}: {{ entityUidFilter }}</span>
              <button
                type="button"
                class="text-muted hover:text-heading"
                :aria-label="t('audit.clearEntity')"
                @click="
                  () => {
                    entityUidFilter = ''
                    scheduleFilterFetch(true)
                  }
                "
              >
                ×
              </button>
            </span>

            <button
              v-if="hasActiveFilters || sortOrder === 'asc'"
              type="button"
              class="rounded-lg border border-edge bg-canvas px-2.5 py-1 font-mono text-[11px] text-secondary transition hover:border-muted hover:text-heading"
              @click="resetFilters"
            >
              {{ t('common.resetFilters') }}
            </button>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <button
              type="button"
              class="rounded-lg border border-edge bg-canvas px-2.5 py-1 font-mono text-[11px] text-secondary transition hover:border-muted hover:text-heading"
              @click="toggleOrder"
            >
              {{ sortOrder === 'desc' ? t('audit.newest') : t('audit.oldest') }}
            </button>

            <select
              :value="pageSize"
              :aria-label="t('audit.size')"
              class="rounded-lg border border-edge bg-canvas px-2 py-1 font-mono text-[11px] text-secondary focus:border-focus"
              @change="onPageSizeChange"
            >
              <option v-for="size in PAGE_SIZES" :key="size" :value="size">
                {{ formatNumber(size) }} {{ t('audit.perPage') }}
              </option>
            </select>

            <button
              v-if="events.length > 0 && expandedIds.size < events.length"
              type="button"
              class="rounded-lg border border-line bg-canvas px-2 py-1 font-mono text-[11px] text-muted transition hover:border-edge hover:text-body"
              @click="expandAllVisible"
            >
              {{ t('audit.expandAll') }}
            </button>
            <button
              v-if="expandedIds.size > 0"
              type="button"
              class="rounded-lg border border-line bg-canvas px-2 py-1 font-mono text-[11px] text-muted transition hover:border-edge hover:text-body"
              @click="collapseAll"
            >
              {{ t('audit.collapseAll') }}
            </button>

            <button
              type="button"
              :disabled="auditLoading"
              class="rounded-lg border border-edge bg-panel px-2.5 py-1 font-mono text-[11px] font-medium text-body transition hover:bg-subtle disabled:opacity-50"
              @click="fetchAuditEvents()"
            >
              {{ auditLoading ? t('common.loading') : t('common.refresh') }}
            </button>
          </div>
        </div>
      </div>

      <!-- Error Alert -->
      <div
        v-if="auditError"
        class="rounded-xl border border-danger-fill/40 bg-danger-fill/10 p-4 text-sm text-danger"
      >
        {{ auditError }}
      </div>

      <!-- Audit Events Table -->
      <div class="flex min-h-56 flex-1 flex-col rounded-xl border border-line bg-panel/60">
        <div
          v-if="auditLoading && events.length === 0"
          class="p-8 text-center font-mono text-xs text-muted"
        >
          {{ t('audit.loading') }}
        </div>

        <div
          v-else-if="events.length === 0"
          class="p-8 text-center text-sm text-muted"
        >
          <p>{{ t('audit.empty') }}</p>
          <button
            v-if="hasActiveFilters"
            type="button"
            class="mt-3 rounded-lg border border-edge bg-panel px-3 py-1.5 font-mono text-xs text-body hover:border-muted hover:text-heading"
            @click="resetFilters"
          >
            {{ t('common.clearAll') }}
          </button>
        </div>

        <div v-else :key="pageIndex" class="flex-1 scroll-pt-10 overflow-auto">
          <table class="min-w-full divide-y divide-line text-left text-xs">
            <thead class="sticky top-0 z-10 bg-canvas font-mono text-[11px] uppercase tracking-wider text-muted">
              <tr>
                <th class="w-9 px-3 py-2.5" :aria-label="t('common.expand')" />
                <th class="px-3 py-2.5">ID</th>
                <th class="px-3 py-2.5">{{ t('audit.timestamp') }}</th>
                <th class="px-3 py-2.5">{{ t('audit.action') }}</th>
                <th class="px-3 py-2.5">{{ t('nav.entity') }}</th>
                <th class="px-3 py-2.5">{{ t('audit.actorRole') }}</th>
                <th class="px-3 py-2.5">{{ t('audit.runId') }}</th>
                <th class="px-3 py-2.5">{{ t('common.revision') }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-line/80">
              <template v-for="ev in events" :key="ev.id">
                <tr
                  :class="[
                    'cursor-pointer transition',
                    isExpanded(ev.id)
                      ? 'bg-subtle/50'
                      : recentLiveIds.has(ev.id)
                        ? 'bg-accent-fill/10 hover:bg-accent-fill/10'
                        : 'hover:bg-subtle/35',
                  ]"
                  @click="toggleExpand(ev.id)"
                >
                  <!-- Expand Chevron -->
                  <td class="px-3 py-2.5 text-muted">
                    <button
                      type="button"
                      class="flex h-5 w-5 items-center justify-center rounded text-muted hover:bg-subtle hover:text-heading"
                      :aria-expanded="isExpanded(ev.id)"
                      :aria-label="isExpanded(ev.id) ? t('audit.collapse') : t('audit.expand')"
                      @click.stop="toggleExpand(ev.id)"
                    >
                      <svg
                        :class="[
                          'h-3.5 w-3.5 transition-transform duration-150',
                          isExpanded(ev.id) ? 'rotate-90 text-accent' : '',
                        ]"
                        viewBox="0 0 20 20"
                        fill="currentColor"
                      >
                        <path
                          fill-rule="evenodd"
                          d="M7.21 14.77a.75.75 0 01.02-1.06L11.168 10 7.23 6.29a.75.75 0 111.04-1.08l4.5 4.25a.75.75 0 010 1.08l-4.5 4.25a.75.75 0 01-1.06-.02z"
                          clip-rule="evenodd"
                        />
                      </svg>
                    </button>
                  </td>

                  <!-- ID -->
                  <td class="whitespace-nowrap px-3 py-2.5 font-mono text-muted">
                    <span>#{{ ev.id }}</span>
                    <span
                      v-if="recentLiveIds.has(ev.id)"
                      class="ml-1.5 rounded bg-success-fill/20 px-1 py-0.2 font-mono text-[9px] font-semibold uppercase text-success"
                    >
                      {{ t('audit.new') }}
                    </span>
                  </td>

                  <!-- Timestamp -->
                  <td
                    class="whitespace-nowrap px-3 py-2.5 font-mono text-[11px] text-secondary"
                    :title="ev.timestamp"
                  >
                    {{ formatTimestamp(ev.timestamp) }}
                  </td>

                  <!-- Action -->
                  <td class="whitespace-nowrap px-3 py-2.5">
                    <button
                      type="button"
                      :class="[
                        'rounded border px-2 py-0.5 font-mono text-[11px] font-medium transition hover:brightness-110',
                        actionBadgeClass(ev.action),
                      ]"
                      :title="t('audit.filterAction')"
                      @click.stop="applyActionFilter(ev.action)"
                    >
                      {{ ev.action }}
                    </button>
                  </td>

                  <!-- Entity UID -->
                  <td class="max-w-[16rem] truncate px-3 py-2.5 font-mono text-[11px]">
                    <RouterLink
                      v-if="isNavigableEntityUid(ev.entity_uid)"
                      :to="{ name: 'entity-detail', params: { uid: ev.entity_uid } }"
                      class="text-accent transition hover:text-accent-strong hover:underline"
                      :title="t('common.openItem', { name: ev.entity_uid })"
                      @click.stop
                    >
                      {{ ev.entity_uid }}
                    </RouterLink>
                    <span v-else class="text-muted" :title="ev.entity_uid">
                      {{ ev.entity_uid || '—' }}
                    </span>
                  </td>

                  <!-- Actor & Role -->
                  <td class="whitespace-nowrap px-3 py-2.5">
                    <div class="flex items-center gap-1.5">
                      <span
                        :class="[
                          'rounded border px-1.5 py-0.2 font-mono text-[10px] uppercase',
                          roleBadgeClass(ev.role),
                        ]"
                      >
                        {{ ev.role }}
                      </span>
                      <button
                        v-if="ev.actor"
                        type="button"
                        class="font-mono text-xs text-body transition hover:text-accent hover:underline"
                        :title="t('audit.filterActor')"
                        @click.stop="applyActorFilter(ev.actor)"
                      >
                        {{ ev.actor }}
                      </button>
                      <span v-else class="font-mono text-muted">—</span>
                    </div>
                  </td>

                  <!-- Run ID -->
                  <td class="max-w-[12rem] truncate px-3 py-2.5 font-mono text-[11px]">
                    <button
                      v-if="ev.run_id"
                      type="button"
                      class="max-w-full truncate rounded border border-edge/80 bg-canvas px-1.5 py-0.5 text-secondary transition hover:border-accent-fill/60 hover:text-accent-strong"
                      :title="t('audit.filterSession', { id: ev.run_id })"
                      @click.stop="applyRunIdFilter(ev.run_id)"
                    >
                      {{ ev.run_id }}
                    </button>
                    <span v-else class="text-muted">—</span>
                  </td>

                  <!-- Revision Pair (compact) -->
                  <td class="whitespace-nowrap px-3 py-2.5 font-mono text-[11px] text-muted">
                    <span v-if="ev.prev_rev || ev.new_rev" class="inline-flex items-center gap-1">
                      <span class="text-muted" :title="ev.prev_rev || t('audit.none')">
                        {{ ev.prev_rev ? shortHash(ev.prev_rev, 8) : '∅' }}
                      </span>
                      <span class="text-muted">→</span>
                      <span class="text-success" :title="ev.new_rev || t('audit.none')">
                        {{ ev.new_rev ? shortHash(ev.new_rev, 8) : '∅' }}
                      </span>
                    </span>
                    <span v-else class="text-muted">—</span>
                  </td>
                </tr>

                <!-- Expanded Details Row -->
                <tr v-if="isExpanded(ev.id)" class="bg-canvas/85">
                  <td colspan="8" class="px-5 py-4">
                    <div class="grid grid-cols-1 gap-4 lg:grid-cols-12">
                      <!-- Left: Revision Pair & Quick Actions -->
                      <div class="space-y-3 lg:col-span-5">
                        <div class="rounded-lg border border-line bg-panel/70 p-3.5">
                          <div
                            class="mb-2 font-mono text-[10px] font-semibold uppercase tracking-wider text-muted"
                          >
                            {{ t('audit.transition') }}
                          </div>

                          <div class="space-y-2 font-mono text-[11px]">
                            <div>
                              <div class="flex items-center justify-between text-[10px] text-muted">
                                <span>prev_rev</span>
                                <button
                                  v-if="ev.prev_rev"
                                  type="button"
                                  class="text-muted hover:text-accent"
                                  @click="copyText(ev.prev_rev, `prev-${ev.id}`)"
                                >
                                  {{ copiedKey === `prev-${ev.id}` ? t('common.copied') : t('common.copy') }}
                                </button>
                              </div>
                              <div
                                class="mt-0.5 break-all rounded border border-line bg-canvas px-2 py-1 text-muted"
                              >
                                {{ ev.prev_rev || t('audit.initial') }}
                              </div>
                            </div>

                            <div class="flex justify-center text-muted" aria-hidden="true">↓</div>

                            <div>
                              <div class="flex items-center justify-between text-[10px] text-muted">
                                <span>new_rev</span>
                                <button
                                  v-if="ev.new_rev"
                                  type="button"
                                  class="text-muted hover:text-accent"
                                  @click="copyText(ev.new_rev, `new-${ev.id}`)"
                                >
                                  {{ copiedKey === `new-${ev.id}` ? t('common.copied') : t('common.copy') }}
                                </button>
                              </div>
                              <div
                                class="mt-0.5 break-all rounded border border-line bg-canvas px-2 py-1 text-success"
                              >
                                {{ ev.new_rev || t('audit.missing') }}
                              </div>
                            </div>
                          </div>
                        </div>

                        <!-- Navigation & Filter Actions -->
                        <div class="flex flex-wrap items-center gap-2">
                          <RouterLink
                            v-if="isNavigableEntityUid(ev.entity_uid)"
                            :to="{ name: 'entity-detail', params: { uid: ev.entity_uid } }"
                            class="inline-flex items-center gap-1.5 rounded-lg border border-accent-fill/40 bg-accent-fill/15 px-3 py-1.5 font-mono text-xs font-medium text-accent-strong transition hover:bg-accent-fill/25"
                          >
                            <span>{{ t('audit.openEntity') }}</span>
                            <span>→</span>
                          </RouterLink>

                          <button
                            v-if="ev.run_id"
                            type="button"
                            class="rounded-lg border border-edge bg-panel px-2.5 py-1.5 font-mono text-[11px] text-secondary transition hover:border-accent-fill/50 hover:text-heading"
                            @click="applyRunIdFilter(ev.run_id)"
                          >
                            {{ t('audit.filterRun') }}
                          </button>

                          <button
                            v-if="ev.actor"
                            type="button"
                            class="rounded-lg border border-edge bg-panel px-2.5 py-1.5 font-mono text-[11px] text-secondary transition hover:border-accent-fill/50 hover:text-heading"
                            @click="applyActorFilter(ev.actor)"
                          >
                            {{ t('audit.filterByActor') }}
                          </button>
                        </div>
                      </div>

                      <!-- Right: details_json viewer -->
                      <div class="flex flex-col lg:col-span-7">
                        <div
                          class="flex flex-1 flex-col overflow-hidden rounded-lg border border-line bg-panel/70"
                        >
                          <div
                            class="flex items-center justify-between border-b border-line px-3.5 py-2"
                          >
                            <span
                              class="font-mono text-[10px] font-semibold uppercase tracking-wider text-muted"
                            >
                              details_json
                            </span>
                            <button
                              type="button"
                              class="rounded border border-edge bg-canvas px-2 py-0.5 font-mono text-[10px] text-secondary transition hover:border-accent-fill/50 hover:text-heading"
                              @click="copyText(formatDetailsJson(ev.details), `json-${ev.id}`)"
                            >
                              {{ copiedKey === `json-${ev.id}` ? t('common.copied') : t('audit.copyJson') }}
                            </button>
                          </div>

                          <div v-if="!hasDetailsPayload(ev.details)" class="p-3.5 font-mono text-xs text-muted">
                            {} <span class="ml-2 text-[11px] italic">{{ t('audit.noDetails') }}</span>
                          </div>
                          <!-- eslint-disable-next-line vue/no-v-html -->
                          <pre
                            v-else
                            class="hljs max-h-72 flex-1 overflow-auto p-3.5 font-mono text-xs leading-relaxed"
                          ><code v-html="highlightJson(ev.details)" /></pre>
                        </div>
                      </div>
                    </div>
                  </td>
                </tr>
              </template>
            </tbody>
          </table>
        </div>

        <!-- Pagination Footer -->
        <div
          v-if="events.length > 0 || pageIndex > 0"
          class="flex flex-wrap items-center justify-between gap-3 border-t border-line bg-canvas/50 px-4 py-3 text-xs"
        >
          <div class="font-mono text-[11px] text-muted">
            <span v-if="events.length > 0">
              {{ t('audit.showing') }} <strong class="text-body">{{ formatNumber(rangeStart) }}–{{ formatNumber(rangeEnd) }}</strong>
            </span>
            <span v-else>{{ t('audit.noPageEvents') }}</span>
            <span class="mx-2 text-muted">•</span>
            <span>{{ t('common.page') }} {{ formatNumber(pageIndex + 1) }}</span>
          </div>

          <div class="flex items-center gap-2">
            <button
              type="button"
              :disabled="pageIndex === 0 || auditLoading"
              class="rounded-lg border border-edge bg-panel px-3 py-1 font-mono text-xs text-body transition hover:bg-subtle disabled:cursor-not-allowed disabled:opacity-40"
              @click="goPrevPage"
            >
              {{ t('common.previous') }}
            </button>
            <button
              type="button"
              :disabled="!hasNextPage || auditLoading"
              class="rounded-lg border border-edge bg-panel px-3 py-1 font-mono text-xs text-body transition hover:bg-subtle disabled:cursor-not-allowed disabled:opacity-40"
              @click="goNextPage"
            >
              {{ t('common.next') }}
            </button>
          </div>
        </div>
      </div>
    </div>

    <LinkDiagnostics v-else-if="activeTab === 'links'" />

    <!-- ==================== TAB 2: HEALTH & DIAGNOSTICS ==================== -->
    <div v-else class="min-h-48 flex-1 space-y-5 overflow-y-auto">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex items-center gap-2.5 text-xs text-muted">
          <span
            v-if="health"
            :class="[
              'inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 font-mono text-[11px] font-semibold uppercase',
              !isDegraded
                ? 'border-success-fill/35 bg-success-fill/15 text-success'
                : 'border-warning-fill/40 bg-warning-fill/15 text-warning',
            ]"
          >
            <span
              :class="[
                'h-1.5 w-1.5 rounded-full',
                !isDegraded ? 'bg-success-fill' : 'bg-warning-fill',
              ]"
            />
            {{ t('health.index') }} {{ codeLabel('status', health.status) }}
          </span>
          <span v-if="healthLastUpdatedAt" class="font-mono text-[11px] text-muted">
            {{ t('common.updated') }} {{ formatTimestamp(healthLastUpdatedAt) }}
          </span>
        </div>

        <button
          type="button"
          :disabled="healthLoading"
          class="rounded-lg border border-edge bg-panel px-3 py-1.5 font-mono text-xs font-medium text-body transition hover:bg-subtle disabled:opacity-50"
          @click="refreshHealth()"
        >
          {{ healthLoading ? t('health.refreshing') : t('health.refresh') }}
        </button>
      </div>

      <div
        v-if="healthError"
        class="rounded-xl border border-danger-fill/40 bg-danger-fill/10 p-4 text-sm text-danger"
      >
        {{ healthError }}
      </div>

      <!-- Top Summary Counters -->
      <div v-if="health" class="grid grid-cols-2 gap-3 sm:grid-cols-5">
        <div class="rounded-xl border border-line bg-panel/60 p-4">
          <div class="font-mono text-[11px] uppercase tracking-wider text-muted">{{ t('common.status') }}</div>
          <div
            :class="[
              'mt-1.5 font-mono text-lg font-semibold uppercase',
              health.status === 'ok' ? 'text-success' : 'text-warning',
            ]"
          >
            {{ codeLabel('status', health.status) }}
          </div>
        </div>
        <div class="rounded-xl border border-line bg-panel/60 p-4">
          <div class="font-mono text-[11px] uppercase tracking-wider text-muted">{{ t('nav.projects') }}</div>
          <div class="mt-1.5 text-2xl font-semibold text-heading">{{ formatNumber(health.total_projects) }}</div>
        </div>
        <div class="rounded-xl border border-line bg-panel/60 p-4">
          <div class="font-mono text-[11px] uppercase tracking-wider text-muted">{{ t('health.entities') }}</div>
          <div class="mt-1.5 text-2xl font-semibold text-heading">{{ formatNumber(health.total_entities) }}</div>
        </div>
        <div class="rounded-xl border border-line bg-panel/60 p-4">
          <div class="font-mono text-[11px] uppercase tracking-wider text-muted">{{ t('common.artifacts') }}</div>
          <div class="mt-1.5 text-2xl font-semibold text-heading">{{ formatNumber(health.total_artifacts) }}</div>
        </div>
        <div class="rounded-xl border border-line bg-panel/60 p-4">
          <div class="font-mono text-[11px] uppercase tracking-wider text-muted">{{ t('health.auditEvents') }}</div>
          <div class="mt-1.5 text-2xl font-semibold text-heading">{{ formatNumber(health.total_audit_events) }}</div>
        </div>
      </div>

      <!-- Entities by Type Breakdown -->
      <div v-if="health" class="rounded-xl border border-line bg-panel/60 p-5">
        <div class="flex items-center justify-between gap-2 border-b border-line/80 pb-3">
          <h3 class="text-sm font-semibold text-heading">{{ t('health.byType') }}</h3>
          <span class="font-mono text-xs text-muted">
            {{ t('common.total') }}: {{ formatNumber(health.total_entities) }}
          </span>
        </div>

        <div class="mt-4 grid grid-cols-2 gap-3 sm:grid-cols-4">
          <div
            v-for="item in entityTypeCounters"
            :key="item.type"
            class="flex items-center justify-between rounded-lg border border-line bg-canvas/70 px-4 py-3"
          >
            <span
              :class="[
                'rounded border px-2 py-0.5 font-mono text-[11px] font-semibold uppercase',
                entityTypeBadgeClass(item.type),
              ]"
            >
              {{ codeLabel('type', item.type) }}
            </span>
            <span class="font-mono text-lg font-semibold text-heading">{{ formatNumber(item.count) }}</span>
          </div>
        </div>
      </div>

      <!-- Validation Errors Table -->
      <div class="overflow-hidden rounded-xl border border-line bg-panel/60">
        <div class="flex flex-wrap items-center justify-between gap-3 border-b border-line px-5 py-3.5">
          <div class="flex items-center gap-2.5">
            <h3 class="text-sm font-semibold text-heading">{{ t('health.errors') }}</h3>
            <span
              :class="[
                'rounded-full px-2.5 py-0.5 font-mono text-xs font-semibold',
                validationErrorCount > 0
                  ? 'bg-warning-fill/20 text-warning ring-1 ring-inset ring-warning-fill/35'
                  : 'bg-success-fill/15 text-success',
              ]"
            >
              {{ formatNumber(validationErrorCount) }}
            </span>
          </div>

          <input
            v-if="validationErrorCount > 0"
            v-model.trim="validationSearch"
            type="text"
            :placeholder="t('health.filter')"
            class="w-full max-w-xs rounded-lg border border-edge/80 bg-canvas/90 px-2.5 py-1.5 font-mono text-xs text-body placeholder-muted focus:border-focus"
          />
        </div>

        <div v-if="validationErrorCount === 0" class="p-6 text-sm text-muted">
          {{ t('health.valid') }}
        </div>

        <div
          v-else-if="filteredValidationErrors.length === 0"
          class="p-6 text-sm text-muted"
        >
          {{ t('health.noMatches') }} <code class="font-mono text-body">{{ validationSearch }}</code>.
        </div>

        <div v-else class="max-h-[50dvh] scroll-pt-10 overflow-auto">
          <table class="min-w-full divide-y divide-line text-left text-xs">
            <thead class="sticky top-0 z-10 bg-canvas font-mono text-[11px] uppercase tracking-wider text-muted">
              <tr>
                <th class="px-4 py-2.5">{{ t('health.filePath') }}</th>
                <th class="px-4 py-2.5">{{ t('health.errorCode') }}</th>
                <th class="px-4 py-2.5">{{ t('health.message') }}</th>
                <th class="px-4 py-2.5">{{ t('health.detected') }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-line/80">
              <tr
                v-for="item in filteredValidationErrors"
                :key="`${item.file_path}:${item.error_code}:${item.detected_at}`"
                class="hover:bg-subtle/30"
              >
                <td class="px-4 py-3 font-mono text-warning">{{ item.file_path }}</td>
                <td class="whitespace-nowrap px-4 py-3">
                  <span
                    class="rounded border border-danger-fill/35 bg-danger-fill/15 px-2 py-0.5 font-mono text-[11px] text-danger"
                  >
                    {{ item.error_code }}
                  </span>
                </td>
                <td class="px-4 py-3 text-body">{{ item.message }}</td>
                <td
                  class="whitespace-nowrap px-4 py-3 font-mono text-[11px] text-muted"
                  :title="item.detected_at"
                >
                  {{ formatTimestamp(item.detected_at) }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </div>
  </section>
</template>
