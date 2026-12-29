<script setup lang="ts">
import { computed, onUnmounted, ref, watch, watchEffect } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { apiClient, ApiError } from '../api/client'
import type { ArtifactResource, EntityDetail } from '../api/types'
import ArtifactGallery from '../components/ArtifactGallery.vue'
import DocHistory from '../components/DocHistory.vue'
import EpicBadge from '../components/EpicBadge.vue'
import EntityLinksPanel from '../components/EntityLinksPanel.vue'
import FrontmatterSource from '../components/FrontmatterSource.vue'
import MarkdownViewer from '../components/MarkdownViewer.vue'
import TicketVerification from '../components/TicketVerification.vue'
import WorklogTimeline from '../components/WorklogTimeline.vue'
import PermalinkButton from '../components/PermalinkButton.vue'
import { useLinkUpdates } from '../composables/useEventStream'
import { useSourcePosition } from '../composables/useSourcePosition'
import { useTicketOrigin } from '../composables/useTicketBoard'
import { collectionRoute } from '../utils/links'
import {
  entityTypeBadgeClass,
  extractMarkdownHeadings,
  parseEntityUid,
  priorityBadgeClass,
  shortHash,
  splitTicketBody,
  statusBadgeClass,
} from '../utils/entity'
import { t, formatTimestamp, codeLabel, formatNumber } from '../i18n'
import { LocalizedError, errorDetail } from '../i18n/errors'

const props = defineProps<{
  uid: string
}>()

const entity = ref<EntityDetail | null>(null)
const loading = ref(true)
const refreshing = ref(false)
const error = ref<{ code: string; reason: unknown } | null>(null)
const liveUpdatedFlash = ref(false)
const revisionCopied = ref(false)

const router = useRouter()
const route = useRoute()
const ticketOrigin = useTicketOrigin()
const artifact = ref<ArtifactResource | null>(null)

watchEffect(() => {
  const item = entity.value
  const title = artifact.value?.filename || item?.title
  const type = artifact.value ? 'artifact' : item?.type
  document.title = [item?.local_id, title, type ? codeLabel('type', type) : t('nav.entity'), 'Scrolls']
    .filter(Boolean).join(' — ')
})

let activeController: AbortController | null = null
let flashTimer: ReturnType<typeof setTimeout> | null = null
let copyTimer: ReturnType<typeof setTimeout> | null = null

const normalizedUid = computed(() => props.uid.replace(/^\/+/, ''))
const showHistory = computed(() => entity.value?.type === 'doc' && route.query.history === '1')

useSourcePosition(() => entity.value?.uid === normalizedUid.value ? entity.value.uid : undefined)

const galleryArtifacts = computed(() => entity.value?.artifacts.map((item) => ({
  ...item, owner_uid: item.entity_uid || item.ticket_uid || entity.value?.uid,
})) ?? [])

const headingIds = computed(() => {
  if (!entity.value || !splitBody.value.hasWorklog) return
  const headings = extractMarkdownHeadings(entity.value.body_md, { minLevel: 1, maxLevel: 6 })
  return new Map(headings.map(({ line, id }) => [line, id]))
})

const splitBody = computed(() => {
  if (!entity.value) {
    return { description: '', worklogRaw: '', hasWorklog: false, worklogLine: 0 }
  }
  if (entity.value.type === 'ticket') {
    return splitTicketBody(entity.value.body_md)
  }
  return {
    description: entity.value.body_md || '',
    worklogRaw: '',
    hasWorklog: false, worklogLine: 0,
  }
})

const parsedFrontmatter = computed<Record<string, unknown>>(() => {
  if (!entity.value?.frontmatter_json) {
    return {}
  }
  try {
    const parsed = JSON.parse(entity.value.frontmatter_json)
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, unknown>) : {}
  } catch {
    return {}
  }
})

const adrSupersedes = computed(() => {
  const val = parsedFrontmatter.value.supersedes
  return typeof val === 'string' && val.trim() ? val.trim() : null
})

const adrSupersededBy = computed(() => {
  const val = parsedFrontmatter.value.superseded_by
  return typeof val === 'string' && val.trim() ? val.trim() : null
})

const showArtifactsSection = computed(() => {
  if (!entity.value) {
    return false
  }
  return (
    entity.value.artifacts.length > 0 ||
    (entity.value.type === 'ticket' && entity.value.requires_evidence)
  )
})

const showWorklogSection = computed(() => {
  if (!entity.value) {
    return false
  }
  return entity.value.type === 'ticket' || splitBody.value.hasWorklog
})

const backRoute = computed(() => {
  const { type, project } = parseEntityUid(normalizedUid.value)
  if (type === 'ticket') {
    const origin = ticketOrigin.value
    return {
      name: 'tickets', label: t('nav.toTickets'),
      query: origin ? router.resolve(origin.path).query : { project },
    }
  }
  switch (entity.value?.type) {
    case 'adr':
      return { name: 'adrs', label: t('nav.toAdrs') }
    case 'doc':
      return {
        name: 'docs', label: t('nav.toDocs'),
        query: { project: entity.value.project_id, doc: entity.value.local_id },
      }
    default:
      return { name: 'dashboard', label: t('nav.toDashboard') }
  }
})

function returnToTickets(event: MouseEvent) {
  const origin = ticketOrigin.value
  if (!origin || event.button !== 0 ||
    event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  router.go(origin.position - history.state.position)
}

function triggerLiveFlash(): void {
  liveUpdatedFlash.value = true
  if (flashTimer !== null) {
    clearTimeout(flashTimer)
  }
  flashTimer = setTimeout(() => {
    liveUpdatedFlash.value = false
  }, 3000)
}

async function fetchEntity(uid: string, options?: { silent?: boolean }): Promise<void> {
  if (!uid) {
    entity.value = null
    loading.value = false
    error.value = { code: 'VALIDATION_ERROR', reason: new LocalizedError(() => t('error.emptyUid')) }
    return
  }

  if (activeController) {
    activeController.abort()
  }
  const controller = new AbortController()
  activeController = controller

  const silent = Boolean(options?.silent && (entity.value || artifact.value))
  if (silent) {
    refreshing.value = true
  } else {
    loading.value = true
    error.value = null
  }

  try {
    const project = typeof route.query.project === 'string' ? route.query.project : undefined
    const detail = await apiClient.getEntity(uid, controller.signal, project)
    if (controller.signal.aborted) {
      return
    }
    if (detail.type === 'view') {
      const destination = collectionRoute(detail.view.canonical_uri)
      if (!destination) throw new LocalizedError(() => t('error.invalidCollection'))
      await router.replace(destination)
      return
    }
    if (detail.uid !== uid) {
      const { history, version, from, to } = route.query
      const query = detail.type === 'doc' && history === '1' ? { history, version, from, to } : undefined
      await router.replace({ name: 'entity-detail', params: { uid: detail.uid }, query, hash: route.hash })
      return
    }
    if (detail.type === 'artifact') {
      artifact.value = detail
      error.value = null
      return
    }
    const prevRev = entity.value?.revision
    const prevArtifactCount = entity.value?.artifacts.length ?? 0
    entity.value = detail
    error.value = null

    if (silent && (prevRev !== detail.revision || prevArtifactCount !== detail.artifacts.length)) {
      triggerLiveFlash()
    }
  } catch (err) {
    if (controller.signal.aborted) {
      return
    }
    if (!silent || (err instanceof ApiError && err.status === 404)) {
      entity.value = null
      artifact.value = null
      error.value = {
        code: err instanceof ApiError ? err.code : err instanceof Error ? 'NETWORK_ERROR' : 'UNKNOWN_ERROR',
        reason: err,
      }
    }
  } finally {
    if (activeController === controller) {
      loading.value = false
      refreshing.value = false
      activeController = null
    }
  }
}

async function copyRevision(): Promise<void> {
  if (!entity.value?.revision) {
    return
  }
  try {
    await navigator.clipboard.writeText(entity.value.revision)
    revisionCopied.value = true
    if (copyTimer !== null) {
      clearTimeout(copyTimer)
    }
    copyTimer = setTimeout(() => {
      revisionCopied.value = false
    }, 1800)
  } catch {
    // ignore clipboard failures
  }
}

watch(
  [normalizedUid, () => route.query.project],
  ([uid]) => {
    entity.value = null
    artifact.value = null
    void fetchEntity(uid)
  },
  { immediate: true },
)

useLinkUpdates(() => { void fetchEntity(normalizedUid.value, { silent: true }) })

onUnmounted(() => {
  if (activeController) {
    activeController.abort()
  }
  if (flashTimer !== null) {
    clearTimeout(flashTimer)
  }
  if (copyTimer !== null) {
    clearTimeout(copyTimer)
  }
})
</script>

<template>
  <div class="flex h-full flex-col gap-4 wrap-anywhere">
    <!-- Top bar / Breadcrumb -->
    <div class="flex flex-wrap items-center justify-between gap-3">
      <RouterLink
        :to="{ name: backRoute.name, query: backRoute.query }"
        @click.capture="returnToTickets"
        class="inline-flex items-center gap-1.5 rounded-lg border border-line bg-panel/70 px-3 py-1.5 text-xs font-medium text-secondary transition hover:border-edge hover:text-heading"
      >
        <svg class="h-3.5 w-3.5" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
          <path
            fill-rule="evenodd"
            d="M17 10a.75.75 0 01-.75.75H5.612l4.158 3.96a.75.75 0 11-1.04 1.08l-5.5-5.25a.75.75 0 010-1.08l5.5-5.25a.75.75 0 111.04 1.08L5.612 9.25H16.25A.75.75 0 0117 10z"
            clip-rule="evenodd"
          />
        </svg>
        <span>{{ backRoute.label }}</span>
      </RouterLink>

      <div class="flex flex-wrap items-center gap-2">
        <RouterLink
          v-if="entity?.type === 'doc'"
          :to="{ query: showHistory ? {} : { history: '1' } }"
          class="rounded-lg border border-accent-fill/35 bg-accent-fill/10 px-3 py-1.5 text-xs font-medium text-accent-strong hover:bg-accent-fill/20"
        >
          {{ showHistory ? t('docs.current') : t('history.heading') }}
        </RouterLink>
        <PermalinkButton v-if="entity || artifact" />
        <span
          v-if="liveUpdatedFlash && !showHistory"
          class="inline-flex items-center gap-1.5 rounded-full border border-success-fill/40 bg-success-fill/15 px-2.5 py-0.5 font-mono text-[11px] text-success"
        >
          <span class="h-1.5 w-1.5 rounded-full bg-success-fill" />
          {{ t('docs.live') }}
        </span>
        <span
          v-else-if="refreshing"
          class="font-mono text-[11px] text-muted"
        >
          {{ t('common.sync') }}
        </span>
        <button
          v-if="entity"
          type="button"
          class="rounded-lg border border-line bg-panel/70 px-2.5 py-1.5 font-mono text-xs text-secondary transition hover:border-edge hover:text-heading"
          @click="fetchEntity(normalizedUid, { silent: true })"
        >
          {{ t('common.refresh') }}
        </button>
      </div>
    </div>

    <!-- Loading skeleton -->
    <section
      v-if="loading && !entity && !artifact"
      class="rounded-xl border border-line bg-panel/60 p-8 text-center text-sm text-muted"
    >
      {{ t('common.loading') }} <span class="font-mono text-body">{{ normalizedUid }}</span>...
    </section>

    <!-- Error state -->
    <section
      v-else-if="error && !entity"
      class="rounded-xl border border-danger-fill/40 bg-danger-fill/10 p-6"
    >
      <div class="flex flex-wrap items-start justify-between gap-4">
        <div>
          <span
            class="inline-block rounded border border-danger-fill/40 bg-danger-fill/15 px-2 py-0.5 font-mono text-xs font-semibold text-danger"
          >
            {{ error.code }}
          </span>
          <h2 class="mt-2 text-base font-semibold text-heading">{{ t('error.entity') }}</h2>
          <p class="mt-1 text-sm text-danger">{{ errorDetail(error.reason) }}</p>
          <p class="mt-2 font-mono text-xs text-muted">{{ normalizedUid }}</p>
        </div>
        <button
          type="button"
          class="rounded-lg border border-edge bg-panel px-3 py-1.5 font-mono text-xs text-body hover:border-muted hover:text-heading"
          @click="fetchEntity(normalizedUid)"
        >
          {{ t('common.retry') }}
        </button>
      </div>
    </section>

    <template v-else-if="artifact">
      <ArtifactGallery :key="artifact.uid" class="min-h-48 overflow-auto" :artifacts="[artifact]" direct />
    </template>

    <DocHistory v-else-if="showHistory && entity" :key="entity.uid" :entity="entity" />

    <!-- Entity Detail Content -->
    <template v-else-if="entity">
      <FrontmatterSource :links="entity.link_occurrences" />
      <!-- Entity Header Card -->
      <header class="rounded-xl border border-line bg-panel/60 p-5">
        <div class="flex flex-wrap items-center gap-2">
          <span
            :class="[
              'rounded border px-2 py-0.5 font-mono text-[11px] font-semibold uppercase',
              entityTypeBadgeClass(entity.type),
            ]"
          >
            {{ codeLabel('type', entity.type) }}
          </span>
          <span class="font-mono text-sm font-semibold text-body">
            {{ entity.local_id }}
          </span>
          <EpicBadge
            v-if="entity.type === 'ticket' && entity.epic"
            :epic-id="entity.epic.id"
            :project-id="entity.project_id"
            :title="entity.epic.title"
          />
          <span
            v-if="entity.external_id"
            class="rounded border border-epic-fill/35 bg-epic-fill/10 px-2 py-0.5 font-mono text-[11px] font-medium text-epic"
            :title="entity.external_source ? t('entity.externalRef', { source: entity.external_source, id: entity.external_id }) : t('entity.externalId', { id: entity.external_id })"
          >
            {{ entity.external_source ? `${entity.external_source}:${entity.external_id}` : entity.external_id }}
          </span>
          <span
            :class="[
              'rounded-full border px-2.5 py-0.5 font-mono text-[11px] font-semibold uppercase',
              statusBadgeClass(entity.status),
            ]"
          >
            {{ codeLabel('status', entity.status) }}
          </span>
          <span
            v-if="entity.priority"
            :class="[
              'rounded-full border px-2.5 py-0.5 font-mono text-[11px] font-semibold uppercase',
              priorityBadgeClass(entity.priority),
            ]"
          >
            {{ codeLabel('priority', entity.priority) }}
          </span>
        </div>

        <h2 class="mt-2.5 text-xl font-semibold tracking-tight text-heading">
          {{ entity.title }}
        </h2>

        <div class="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-[11px] text-muted">
          <span>{{ entity.uid }}</span>
          <span v-if="entity.file_path" class="truncate text-muted" :title="entity.file_path">
            {{ entity.file_path }}
          </span>
        </div>
      </header>

      <!-- Main + Sidebar Grid -->
      <div :key="entity.uid" class="grid grid-cols-1 gap-4 md:min-h-80 md:flex-1 md:grid-cols-[minmax(0,1fr)_min(35%,22rem)] md:grid-rows-1">
        <!-- Main Column -->
        <div class="min-w-0 space-y-4 overflow-auto max-md:max-h-[65dvh]">
          <!-- Markdown Description / Body -->
          <section class="rounded-xl border border-line bg-panel/60 p-5 sm:p-6">
            <div v-if="splitBody.description" class="min-w-0">
              <MarkdownViewer
                :content="splitBody.description"
                :links="entity.link_occurrences"
                :heading-ids="headingIds"
              />
            </div>
            <p v-else class="text-sm italic text-muted">
              {{ t('history.empty') }}
            </p>
          </section>

          <TicketVerification
            v-if="entity.type === 'ticket' && parsedFrontmatter.commits"
            :project="entity.project_id"
            :frontmatter="parsedFrontmatter"
          />

          <!-- Evidence / Artifact Gallery -->
          <ArtifactGallery
            v-if="showArtifactsSection"
            :artifacts="galleryArtifacts"
            :requires-evidence="entity.requires_evidence"
          />

          <!-- Worklog Timeline -->
          <WorklogTimeline
            v-if="showWorklogSection"
            :worklog-raw="splitBody.worklogRaw"
            :worklog-line="splitBody.worklogLine"
            :heading-ids="headingIds"
            :links="entity.link_occurrences"
            :artifacts="entity.artifacts"
          />
        </div>

        <!-- Right Metadata & Relations Sidebar -->
        <aside class="flex min-h-0 flex-col gap-4">
          <!-- Metadata Panel -->
          <section class="overflow-y-auto rounded-xl border border-line bg-panel/60 p-4 md:max-h-[55%]">
            <h3 class="font-mono text-xs font-semibold uppercase tracking-wider text-secondary">
              {{ t('entity.metadata') }}
            </h3>

            <dl class="mt-3 space-y-3 text-xs">
              <div class="flex items-center justify-between gap-2">
                <dt class="text-muted">{{ t('common.status') }}</dt>
                <dd>
                  <span
                    :class="[
                      'rounded-full border px-2 py-0.5 font-mono text-[11px] font-semibold uppercase',
                      statusBadgeClass(entity.status),
                    ]"
                  >
                    {{ codeLabel('status', entity.status) }}
                  </span>
                </dd>
              </div>

              <div v-if="entity.type === 'ticket' || entity.priority" class="flex items-center justify-between gap-2">
                <dt class="text-muted">{{ t('tickets.priority') }}</dt>
                <dd>
                  <span
                    v-if="entity.priority"
                    :class="[
                      'rounded-full border px-2 py-0.5 font-mono text-[11px] font-semibold uppercase',
                      priorityBadgeClass(entity.priority),
                    ]"
                  >
                    {{ codeLabel('priority', entity.priority) }}
                  </span>
                  <span v-else class="font-mono text-muted">—</span>
                </dd>
              </div>

              <div v-if="entity.type === 'ticket'" class="flex items-center justify-between gap-2">
                <dt class="text-muted">{{ t('tickets.assignee') }}</dt>
                <dd class="font-mono text-body">
                  {{ entity.assignee || t('tickets.unassigned') }}
                </dd>
              </div>

              <div v-if="entity.type === 'ticket'" class="flex items-center justify-between gap-2">
                <dt class="text-muted">{{ t('entity.requires') }}</dt>
                <dd>
                  <span
                    v-if="entity.requires_evidence"
                    :class="[
                      'rounded border px-2 py-0.5 font-mono text-[11px]',
                      entity.artifacts.length > 0
                        ? 'border-success-fill/35 bg-success-fill/15 text-success'
                        : 'border-warning-fill/40 bg-warning-fill/15 text-warning',
                    ]"
                  >
                    {{ t('common.yes') }} ({{ formatNumber(entity.artifacts.length) }})
                  </span>
                  <span
                    v-else
                    class="rounded border border-edge bg-subtle/80 px-2 py-0.5 font-mono text-[11px] text-muted"
                  >
                    {{ t('common.no') }}
                  </span>
                </dd>
              </div>

              <div v-if="adrSupersedes" class="flex items-center justify-between gap-2">
                <dt class="text-muted">{{ t('entity.replaces') }}</dt>
                <dd>
                  <RouterLink
                    :to="{ name: 'entity-detail', params: { uid: `${entity.project_id}:adr:${adrSupersedes}` } }"
                    class="font-mono text-accent hover:underline"
                  >
                    {{ adrSupersedes }}
                  </RouterLink>
                </dd>
              </div>

              <div v-if="adrSupersededBy" class="flex items-center justify-between gap-2">
                <dt class="text-muted">{{ t('entity.replaced') }}</dt>
                <dd>
                  <RouterLink
                    :to="{ name: 'entity-detail', params: { uid: `${entity.project_id}:adr:${adrSupersededBy}` } }"
                    class="font-mono text-warning hover:underline"
                  >
                    {{ adrSupersededBy }}
                  </RouterLink>
                </dd>
              </div>

              <div v-if="entity.external_id" class="flex items-center justify-between gap-2">
                <dt class="text-muted">{{ t('entity.external') }}</dt>
                <dd class="font-mono text-epic">
                  {{ entity.external_source ? `${entity.external_source}:${entity.external_id}` : entity.external_id }}
                </dd>
              </div>

              <!-- Revision (copyable SHA-256) -->
              <div class="border-t border-line/80 pt-3">
                <div class="flex items-center justify-between gap-2">
                  <dt class="text-muted">{{ t('entity.revision') }}</dt>
                  <button
                    type="button"
                    class="rounded border border-edge bg-subtle/90 px-2 py-0.5 font-mono text-[10px] text-body transition hover:border-accent-fill/60 hover:text-heading"
                    :title="entity.revision"
                    @click="copyRevision"
                  >
                    {{ revisionCopied ? t('common.copied') : t('common.copy') }}
                  </button>
                </div>
                <dd
                  class="mt-1.5 break-all rounded-md border border-line bg-canvas/80 px-2.5 py-1.5 font-mono text-[11px] text-secondary select-all"
                  :title="entity.revision"
                >
                  {{ shortHash(entity.revision, 24) }}<span v-if="entity.revision.length > 24" class="text-muted">{{ entity.revision.slice(24) }}</span>
                </dd>
              </div>

              <!-- Labels / Tags -->
              <div v-if="entity.tags.length > 0" class="border-t border-line/80 pt-3">
                <dt class="mb-1.5 text-muted">{{ t('entity.tags') }}</dt>
                <dd class="flex flex-wrap gap-1.5">
                  <span
                    v-for="tag in entity.tags"
                    :key="tag"
                    class="rounded-md border border-edge/80 bg-subtle/80 px-2 py-0.5 font-mono text-[11px] text-body"
                  >
                    {{ tag }}
                  </span>
                </dd>
              </div>

              <!-- Timestamps -->
              <div class="space-y-1.5 border-t border-line/80 pt-3">
                <div class="flex items-center justify-between gap-2">
                  <dt class="text-muted">{{ t('type.project') }}</dt>
                  <dd class="font-mono text-body">{{ entity.project_id }}</dd>
                </div>
                <div class="flex items-center justify-between gap-2">
                  <dt class="text-muted">{{ t('common.created') }}</dt>
                  <dd class="font-mono text-[11px] text-secondary" :title="entity.created_at">
                    {{ formatTimestamp(entity.created_at) }}
                  </dd>
                </div>
                <div class="flex items-center justify-between gap-2">
                  <dt class="text-muted">{{ t('common.updated') }}</dt>
                  <dd class="font-mono text-[11px] text-secondary" :title="entity.updated_at">
                    {{ formatTimestamp(entity.updated_at) }}
                  </dd>
                </div>
              </div>
            </dl>
          </section>

          <!-- Incoming / Outgoing Relations -->
          <EntityLinksPanel
            class="overflow-y-auto max-md:max-h-[60dvh] md:flex-1"
            :outgoing-links="entity.outgoing_links"
            :incoming-links="entity.incoming_links"
          />
        </aside>
      </div>
    </template>
  </div>
</template>
