<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { apiClient } from '../api/client'
import type { AuditEvent, EntityDetail, SSEEvent } from '../api/types'
import MarkdownViewer from '../components/MarkdownViewer.vue'
import EpicBadge from '../components/EpicBadge.vue'
import EpicProgress from '../components/EpicProgress.vue'
import { useEpics } from '../composables/useEpics'
import { useEventListener, useEventStream, useOnReconnect } from '../composables/useEventStream'
import { useSourcePosition } from '../composables/useSourcePosition'
import ProjectPrompt from '../components/ProjectPrompt.vue'
import { useProjects } from '../composables/useProjects'
import {
  parseFrontmatter,
  shortHash,
  statusBadgeClass,
  TICKET_STATUSES,
  ticketStatusDotClass,
} from '../utils/entity'
import { t, formatTimestamp, codeLabel, formatNumber, formatPercent } from '../i18n'
import { LocalizedError, useRequestError } from '../i18n/errors'

const { selectedProject } = useProjects()
const { statusLabel, isLive } = useEventStream()
const { epics, error: epicError, refresh: refreshEpics } = useEpics()
const activeEpics = computed(() => epics.value.filter((epic) => epic.status === 'active'))

const projectDetail = ref<EntityDetail | null>(null)
useSourcePosition(() => projectDetail.value?.uid)
const detailLoading = ref(false)
const detailError = useRequestError('error.project')

const auditEvents = ref<AuditEvent[]>([])
const auditLoading = ref(false)
const auditError = useRequestError('error.activity')
const livePulse = ref(false)

let detailController: AbortController | null = null
let auditController: AbortController | null = null
let refreshTimer: ReturnType<typeof setTimeout> | null = null
let pendingAuditProject = ''
let pulseTimer: ReturnType<typeof setTimeout> | null = null

const projectFrontmatter = computed<Record<string, unknown>>(() => {
  const raw = projectDetail.value?.frontmatter_json ?? selectedProject.value?.frontmatter_json
  return parseFrontmatter(raw)
})

const workspaceRoot = computed<string>(() => {
  const val = projectFrontmatter.value.workspace_root
  return typeof val === 'string' && val.trim() ? val.trim() : ''
})

const projectPrefix = computed<string>(() => {
  const val = projectFrontmatter.value.prefix
  return typeof val === 'string' && val.trim() ? val.trim() : ''
})

const statusBreakdown = computed(() => {
  const counts = selectedProject.value?.ticket_counts ?? {}
  const total = selectedProject.value?.total_tickets ?? 0
  return TICKET_STATUSES.map((status) => {
    const count = counts[status] ?? 0
    const pct = total > 0 ? count / total : 0
    return {
      status,
      label: codeLabel('status', status),
      count,
      pct,
    }
  })
})

function triggerLivePulse(): void {
  livePulse.value = true
  if (pulseTimer !== null) {
    clearTimeout(pulseTimer)
  }
  pulseTimer = setTimeout(() => {
    livePulse.value = false
  }, 2000)
}

async function fetchProjectDetail(uid: string, silent = false): Promise<void> {
  if (detailController) {
    detailController.abort()
  }
  const controller = new AbortController()
  detailController = controller

  if (!silent) {
    detailLoading.value = true
    detailError.value = null
  }

  try {
    const detail = await apiClient.getEntity(uid, controller.signal)
    if (controller.signal.aborted) {
      return
    }
    if (detail.type !== 'project') throw new LocalizedError(() => t('error.expectedProject'))
    projectDetail.value = detail
    detailError.value = null
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      return
    }
    detailError.value = err
  } finally {
    if (detailController === controller) {
      detailController = null
      detailLoading.value = false
    }
  }
}

async function fetchProjectAudit(projectId: string, silent = false): Promise<void> {
  if (auditController) {
    auditController.abort()
  }
  const controller = new AbortController()
  auditController = controller

  if (!silent) {
    auditLoading.value = true
    auditError.value = null
  }

  try {
    const events = await apiClient.listAudit(
      { project: projectId, limit: 25, order: 'desc' },
      controller.signal,
    )
    if (controller.signal.aborted) {
      return
    }
    auditEvents.value = events
    auditError.value = null
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      return
    }
    auditError.value = err
  } finally {
    if (auditController === controller) {
      auditController = null
      auditLoading.value = false
    }
  }
}

function scheduleLiveRefresh(ev?: SSEEvent): void {
  const proj = selectedProject.value
  if (!proj) {
    return
  }
  const local = !ev || ev.type === 'reindex.completed' || !ev.project || ev.project === proj.project_id
  if (local) {
    pendingAuditProject = proj.project_id
    triggerLivePulse()
  }

  if (refreshTimer !== null) {
    clearTimeout(refreshTimer)
  }
  refreshTimer = setTimeout(() => {
    refreshTimer = null
    const current = selectedProject.value
    const refreshAudit = pendingAuditProject === current?.project_id
    pendingAuditProject = ''
    if (!current) {
      return
    }
    if (refreshAudit) void fetchProjectAudit(current.project_id, true)
    void fetchProjectDetail(current.uid, true)
  }, 200)
}

watch(
  () => selectedProject.value?.uid ?? '',
  (uid, prevUid) => {
    if (!uid) {
      projectDetail.value = null
      auditEvents.value = []
      detailError.value = null
      auditError.value = null
      return
    }
    const proj = selectedProject.value
    if (!proj) {
      return
    }
    const isSameProject = uid === prevUid
    void fetchProjectDetail(uid, isSameProject)
    void fetchProjectAudit(proj.project_id, isSameProject)
  },
  { immediate: true },
)

useEventListener(
  ['entity.created', 'entity.updated', 'artifact.added', 'reindex.completed'],
  scheduleLiveRefresh,
)
useOnReconnect(scheduleLiveRefresh)

onUnmounted(() => {
  if (detailController) {
    detailController.abort()
  }
  if (auditController) {
    auditController.abort()
  }
  if (refreshTimer !== null) {
    clearTimeout(refreshTimer)
  }
  if (pulseTimer !== null) {
    clearTimeout(pulseTimer)
  }
})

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
  if (action.includes('transition') || action.includes('status')) {
    return 'border-info-fill/30 bg-info-fill/15 text-info'
  }
  if (action.includes('create')) {
    return 'border-success-fill/30 bg-success-fill/15 text-success'
  }
  if (action.includes('artifact')) {
    return 'border-adr-fill/30 bg-adr-fill/15 text-adr'
  }
  return 'border-edge bg-subtle/90 text-body'
}

function formatAuditDetailSummary(ev: AuditEvent): string {
  const details = ev.details
  if (!details) {
    return ''
  }
  const from = typeof details.from === 'string' ? details.from : ''
  const to = typeof details.to === 'string' ? details.to : ''
  if (from && to) {
    return `${codeLabel('status', from)} → ${codeLabel('status', to)}`
  }
  if (typeof details.filename === 'string' && details.filename) {
    return details.filename
  }
  if (typeof details.status === 'string' && details.status) {
    return t('dashboard.status', { status: codeLabel('status', details.status) })
  }
  return ''
}
</script>

<template>
  <section class="flex h-full flex-col gap-4 wrap-anywhere">
    <ProjectPrompt v-if="!selectedProject" />

    <template v-else>
      <!-- Project Summary Header -->
      <div class="@container rounded-xl border border-line bg-panel/60 p-4">
        <div class="flex flex-wrap items-start justify-between gap-4">
          <div class="min-w-0 flex-1 basis-80">
            <div class="flex flex-wrap items-center gap-2.5">
              <h2 class="text-xl font-semibold tracking-tight text-heading">
                {{ selectedProject.title || selectedProject.project_id }}
              </h2>
              <span
                :class="[
                  'rounded-full border px-2.5 py-0.5 font-mono text-[11px] font-semibold uppercase',
                  statusBadgeClass(selectedProject.status),
                ]"
              >
                {{ codeLabel('status', selectedProject.status) }}
              </span>
              <span
                v-if="projectPrefix"
                class="rounded-md border border-edge/80 bg-canvas px-2 py-0.5 font-mono text-[11px] text-secondary"
                :title="t('projects.prefix')"
              >
                {{ projectPrefix }}-*
              </span>
            </div>

            <div class="mt-2.5 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs text-muted">
              <span class="font-mono text-secondary">{{ selectedProject.uid }}</span>
              <span
                v-if="workspaceRoot"
                class="inline-flex max-w-full items-center gap-1.5 rounded-md border border-line bg-canvas/90 px-2 py-0.5 font-mono text-[11px] text-secondary"
                :title="workspaceRoot"
              >
                <svg class="h-3.5 w-3.5 shrink-0 text-muted" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                  <path d="M3.75 3A1.75 1.75 0 002 4.75v10.5c0 .966.784 1.75 1.75 1.75h12.5A1.75 1.75 0 0018 15.25v-8.5A1.75 1.75 0 0016.25 5h-4.836a.25.25 0 01-.177-.073L9.823 3.513A1.75 1.75 0 008.586 3H3.75z" />
                </svg>
                <span class="truncate">{{ workspaceRoot }}</span>
              </span>
              <span v-else class="font-mono text-[11px] text-muted">workspace_root: —</span>
              <span class="font-mono text-[11px] text-muted" :title="selectedProject.revision">
                {{ t('common.rev') }} {{ shortHash(selectedProject.revision, 8) }}
              </span>
              <span class="text-[11px] text-muted">
                {{ t('common.updated') }} {{ formatTimestamp(selectedProject.updated_at) }}
              </span>
            </div>
          </div>

          <div class="flex items-center gap-2">
            <RouterLink
              :to="{ name: 'tickets' }"
              class="rounded-lg border border-accent-fill/30 bg-accent-fill/15 px-3 py-1.5 text-xs font-medium text-accent-strong transition hover:bg-accent-fill/25"
            >
              {{ t('dashboard.viewTickets') }}
            </RouterLink>
          </div>
        </div>

        <!-- Top-level Metric Cards -->
        <div class="mt-3 grid grid-cols-1 gap-3 @min-[17rem]:grid-cols-2 @min-[35rem]:grid-cols-4">
          <RouterLink
            :to="{ name: 'tickets' }"
            class="rounded-lg border border-line bg-canvas/70 p-3.5 transition hover:border-edge"
          >
            <div class="text-xs text-muted">{{ t('dashboard.openTickets') }}</div>
            <div class="mt-1 flex flex-wrap items-baseline gap-x-2">
              <span class="text-2xl font-semibold text-heading">{{ formatNumber(selectedProject.open_tickets) }}</span>
              <span class="text-xs text-muted">/ {{ formatNumber(selectedProject.total_tickets) }} {{ t('dashboard.total') }}</span>
            </div>
          </RouterLink>
          <RouterLink
            :to="{ name: 'adrs' }"
            class="rounded-lg border border-line bg-canvas/70 p-3.5 transition hover:border-edge"
          >
            <div class="text-xs text-muted">{{ t('nav.adrs') }}</div>
            <div class="mt-1 text-2xl font-semibold text-heading">{{ formatNumber(selectedProject.adr_count) }}</div>
          </RouterLink>
          <RouterLink
            :to="{ name: 'docs' }"
            class="rounded-lg border border-line bg-canvas/70 p-3.5 transition hover:border-edge"
          >
            <div class="text-xs text-muted">{{ t('nav.docs') }}</div>
            <div class="mt-1 text-2xl font-semibold text-heading">{{ formatNumber(selectedProject.doc_count) }}</div>
          </RouterLink>
          <div class="rounded-lg border border-line bg-canvas/70 p-3.5">
            <div class="text-xs text-muted">{{ t('common.artifacts') }}</div>
            <div class="mt-1 text-2xl font-semibold text-heading">{{ formatNumber(selectedProject.artifact_count) }}</div>
          </div>
        </div>

        <!-- Ticket Counters by Status -->
        <div class="mt-3 border-t border-line/80 pt-3">
          <div class="flex items-center justify-between gap-2">
            <h3 class="font-mono text-[11px] font-semibold uppercase tracking-wider text-muted">
              {{ t('dashboard.byStatus') }}
            </h3>
            <span class="font-mono text-[11px] text-muted">
              {{ formatNumber(selectedProject.total_tickets) }} {{ t('dashboard.total') }}
            </span>
          </div>

          <!-- Stacked distribution bar -->
          <div
            v-if="selectedProject.total_tickets > 0"
            class="mt-2.5 flex h-2 w-full overflow-hidden rounded-full bg-subtle/90"
          >
            <div
              v-for="item in statusBreakdown"
              :key="`bar-${item.status}`"
              v-show="item.count > 0"
              :class="[ticketStatusDotClass(item.status), 'h-full transition-all duration-300']"
              :style="{ width: `${(item.count / selectedProject.total_tickets) * 100}%` }"
              :title="`${item.label}: ${formatNumber(item.count)} (${formatPercent(item.pct)})`"
            />
          </div>

          <div class="mt-3 grid grid-cols-1 gap-2 @min-[17rem]:grid-cols-2 @min-[35rem]:grid-cols-4 @min-[62rem]:grid-cols-7">
            <RouterLink
              v-for="item in statusBreakdown"
              :key="item.status"
              :to="{ name: 'tickets', query: { status: item.status } }"
              class="group flex items-center justify-between rounded-lg border border-line/90 bg-canvas/60 px-2 py-2 transition hover:border-edge hover:bg-panel"
            >
              <div class="flex min-w-0 items-center gap-2">
                <span :class="['h-2 w-2 shrink-0 rounded-full', ticketStatusDotClass(item.status)]" />
                <span class="text-xs text-secondary group-hover:text-heading">
                  {{ item.label }}
                </span>
              </div>
              <span class="ml-2 font-mono text-sm font-semibold text-heading">
                {{ formatNumber(item.count) }}
              </span>
            </RouterLink>
          </div>
        </div>
      </div>

      <div class="grid min-h-144 flex-1 grid-cols-1 grid-rows-2 gap-4 md:min-h-60 md:grid-cols-2 md:grid-rows-1">
        <div class="flex min-h-0 flex-col gap-4">
          <section v-if="epics.length || epicError" class="max-h-[45%] shrink-0 overflow-y-auto rounded-xl border border-line bg-panel/60 px-4 py-3">
            <header class="flex flex-wrap items-center justify-between gap-2">
              <h3 class="text-sm font-semibold text-heading">{{ t('dashboard.activeEpics') }} ({{ formatNumber(activeEpics.length) }})</h3>
              <RouterLink :to="{ name: 'epics' }" class="text-xs text-accent hover:underline">
                {{ t('dashboard.allEpics') }}
              </RouterLink>
            </header>
            <p v-if="epicError" role="alert" class="mt-3 text-sm text-danger">
              {{ epicError }} <button type="button" class="underline" @click="refreshEpics">{{ t('common.retry') }}</button>
            </p>
            <div
              v-for="epic in activeEpics"
              :key="epic.uid"
              class="mt-3 grid items-center gap-3 border-t border-line pt-3 sm:grid-cols-[auto_minmax(0,1fr)_30%]"
            >
              <EpicBadge class="justify-self-start" :epic-id="epic.id" :project-id="selectedProject.project_id" />
              <span class="text-sm wrap-anywhere text-body">{{ epic.title }}</span>
              <EpicProgress :epic="epic" />
            </div>
          </section>

          <!-- Rendered project.md -->
          <div class="flex min-h-0 flex-col rounded-xl border border-line bg-panel/60">
            <div class="flex flex-wrap items-center justify-between gap-2 border-b border-line/80 px-4 py-3">
              <div class="flex items-center gap-2">
                <h3 class="text-sm font-semibold text-heading">{{ t('dashboard.overview') }}</h3>
                <span class="rounded border border-line bg-canvas px-1.5 py-0.5 font-mono text-[11px] text-muted">
                  project.md
                </span>
              </div>
              <RouterLink
                :to="{ name: 'entity-detail', params: { uid: selectedProject.uid } }"
                class="font-mono text-[11px] text-muted transition hover:text-accent"
              >
                {{ t('dashboard.inspect') }}
              </RouterLink>
            </div>

            <div class="overflow-auto p-4">
              <div v-if="detailLoading && !projectDetail" class="text-sm text-muted">
                {{ t('dashboard.loading') }}
              </div>
              <div
                v-else-if="detailError"
                class="rounded-lg border border-danger-fill/30 bg-danger-fill/10 p-3.5 text-xs text-danger"
              >
                {{ detailError }}
              </div>
              <MarkdownViewer
                v-else-if="projectDetail?.body_md?.trim()"
                :content="projectDetail.body_md"
                :links="projectDetail.link_occurrences"
              />
              <p v-else class="text-sm italic text-muted">
                {{ t('dashboard.noDescription') }}
              </p>
            </div>
          </div>
        </div>

        <!-- Live Agent Activity Feed -->
        <div class="flex h-full flex-col rounded-xl border border-line bg-panel/60">
          <div class="flex flex-wrap items-center justify-between gap-2 border-b border-line/80 px-4 py-3">
            <div class="flex items-center gap-2.5">
              <h3 class="text-sm font-semibold text-heading">{{ t('dashboard.activity') }}</h3>
              <span
                :class="[
                  'inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase transition',
                  isLive
                    ? 'border-success-fill/30 bg-success-fill/10 text-success'
                    : 'border-warning-fill/30 bg-warning-fill/10 text-warning',
                  livePulse ? 'ring-2 ring-accent-fill/50' : '',
                ]"
              >
                <span
                  :class="['h-1.5 w-1.5 rounded-full', isLive ? 'bg-success-fill' : 'bg-warning-fill']"
                />
                {{ statusLabel }}
              </span>
            </div>

            <RouterLink
              :to="{ name: 'audit' }"
              class="font-mono text-[11px] text-muted transition hover:text-accent"
            >
              {{ t('dashboard.log') }}
            </RouterLink>
          </div>

          <div class="flex-1 overflow-auto p-4">
            <div v-if="auditLoading && auditEvents.length === 0" class="py-4 text-xs text-muted">
              {{ t('dashboard.loadingActivity') }}
            </div>
            <div
              v-else-if="auditError"
              class="rounded-lg border border-danger-fill/30 bg-danger-fill/10 p-3 text-xs text-danger"
            >
              {{ auditError }}
            </div>
            <div v-else-if="auditEvents.length === 0" class="py-6 text-center text-xs text-muted">
              {{ t('dashboard.noActivity', { project: selectedProject.project_id }) }}
            </div>

            <ul v-else class="divide-y divide-line/80">
              <li
                v-for="ev in auditEvents"
                :key="ev.id"
                class="py-3 first:pt-0 last:pb-0"
              >
                <div class="flex flex-wrap items-start justify-between gap-2">
                  <div class="flex min-w-0 flex-wrap items-center gap-1.5">
                    <span
                      :class="[
                        'rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium',
                        actionBadgeClass(ev.action),
                      ]"
                    >
                      {{ ev.action }}
                    </span>
                    <RouterLink
                      v-if="ev.entity_uid"
                      :to="{ name: 'entity-detail', params: { uid: ev.entity_uid } }"
                      class="truncate font-mono text-xs text-accent hover:text-accent-strong hover:underline"
                    >
                      {{ ev.entity_uid }}
                    </RouterLink>
                  </div>
                  <span class="shrink-0 font-mono text-[10px] text-muted">
                    {{ formatTimestamp(ev.timestamp) }}
                  </span>
                </div>

                <div class="mt-1.5 flex flex-wrap items-center gap-2 text-[11px] text-muted">
                  <span
                    :class="[
                      'rounded border px-1.5 py-0.2 font-mono text-[10px] uppercase',
                      roleBadgeClass(ev.role),
                    ]"
                  >
                    {{ ev.role }}
                  </span>
                  <span class="font-mono text-secondary">{{ ev.actor }}</span>
                  <RouterLink
                    v-if="ev.run_id"
                    :to="{ name: 'audit', query: { run_id: ev.run_id } }"
                    class="rounded border border-line bg-canvas/70 px-1.5 py-0.2 font-mono text-muted transition hover:border-accent-fill/60 hover:text-accent-strong"
                    :title="t('audit.openRun', { id: ev.run_id })"
                  >
                    {{ t('audit.run') }}:{{ ev.run_id }}
                  </RouterLink>
                  <span
                    v-if="formatAuditDetailSummary(ev)"
                    class="rounded bg-subtle/80 px-1.5 py-0.2 font-mono text-[10px] text-secondary"
                  >
                    {{ formatAuditDetailSummary(ev) }}
                  </span>
                </div>
              </li>
            </ul>
          </div>
        </div>
      </div>
    </template>
  </section>
</template>
