<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter, type LocationQueryRaw } from 'vue-router'
import { apiClient } from '../api/client'
import type { ADRStatus, EntitySummary, SSEEvent } from '../api/types'
import { useEventListener, useOnReconnect } from '../composables/useEventStream'
import ProjectPrompt from '../components/ProjectPrompt.vue'
import { useProjects } from '../composables/useProjects'
import {
  ADR_STATUSES,
  buildAdrChainMap,
  compareAdrLocalId,
  statusBadgeClass,
} from '../utils/entity'
import { t, formatTimestamp, codeLabel, formatNumber } from '../i18n'
import { useRequestError } from '../i18n/errors'

type SortMode = 'id' | 'updated'

const route = useRoute()
const router = useRouter()
const { selectedProject } = useProjects()

const allAdrs = ref<EntitySummary[]>([])
const loading = ref(false)
const refreshing = ref(false)
const error = useRequestError('error.adrs')
const searchQuery = ref('')
const sortMode = ref<SortMode>('id')
const highlightedUids = ref<Set<string>>(new Set())

let activeController: AbortController | null = null
let sseRefreshTimer: ReturnType<typeof setTimeout> | null = null
const highlightTimers = new Map<string, ReturnType<typeof setTimeout>>()

function readQueryString(key: string): string {
  const val = route.query[key]
  if (Array.isArray(val)) {
    return typeof val[0] === 'string' ? val[0].trim() : ''
  }
  return typeof val === 'string' ? val.trim() : ''
}

const statusFilter = computed<string>(() => {
  const raw = readQueryString('status').toLowerCase()
  return (ADR_STATUSES as readonly string[]).includes(raw) ? raw : ''
})

function setStatusFilter(status: ADRStatus | ''): void {
  const next: LocationQueryRaw = { ...route.query }
  if (!status) {
    delete next.status
  } else {
    next.status = status
  }
  void router.replace({ query: next })
}

const statusCounts = computed<Record<string, number>>(() => {
  const counts: Record<string, number> = {
    all: allAdrs.value.length,
    proposed: 0,
    accepted: 0,
    rejected: 0,
    superseded: 0,
  }
  for (const adr of allAdrs.value) {
    const key = (adr.status || '').toLowerCase()
    if (key in counts) {
      counts[key] += 1
    }
  }
  return counts
})

const chainData = computed(() => buildAdrChainMap(allAdrs.value))

const filteredAdrs = computed<EntitySummary[]>(() => {
  const st = statusFilter.value
  const q = searchQuery.value.trim().toLowerCase()

  const list = allAdrs.value.filter((adr) => {
    if (st && adr.status.toLowerCase() !== st) {
      return false
    }
    if (q) {
      const hay = `${adr.local_id} ${adr.title} ${adr.tags.join(' ')}`.toLowerCase()
      if (!hay.includes(q)) {
        return false
      }
    }
    return true
  })

  return [...list].sort((a, b) => {
    if (sortMode.value === 'updated') {
      const timeDiff = Date.parse(b.updated_at || '') - Date.parse(a.updated_at || '')
      if (!Number.isNaN(timeDiff) && timeDiff !== 0) {
        return timeDiff
      }
    }
    return compareAdrLocalId(a.local_id, b.local_id)
  })
})

function adrTargetUid(projectId: string, localId: string): string {
  return `${projectId}:adr:${localId}`
}

function adrTargetTitle(localId: string): string | undefined {
  return chainData.value.adrByLocalId[localId]?.title
}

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

async function fetchAdrs(projectId: string, silent = false): Promise<void> {
  if (!projectId) {
    allAdrs.value = []
    loading.value = false
    refreshing.value = false
    error.value = null
    return
  }

  if (activeController) {
    activeController.abort()
  }
  const controller = new AbortController()
  activeController = controller

  if (silent && allAdrs.value.length > 0) {
    refreshing.value = true
  } else {
    loading.value = true
    error.value = null
  }

  try {
    const list = await apiClient.listProjectEntities(
      projectId,
      { type: 'adr', limit: 1000 },
      controller.signal,
    )
    if (controller.signal.aborted) {
      return
    }

    if (silent && allAdrs.value.length > 0) {
      const prevByUid = new Map(allAdrs.value.map((a) => [a.uid, a]))
      const changed: string[] = []
      for (const nextAdr of list) {
        const prev = prevByUid.get(nextAdr.uid)
        if (!prev || prev.status !== nextAdr.status || prev.revision !== nextAdr.revision) {
          changed.push(nextAdr.uid)
        }
      }
      if (changed.length > 0) {
        markHighlighted(changed)
      }
    }

    allAdrs.value = list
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

function handleSSEEvent(ev?: SSEEvent): void {
  const proj = selectedProject.value
  if (!proj) {
    return
  }
  if (ev && ev.type !== 'reindex.completed' && ev.project && ev.project !== proj.project_id) {
    return
  }
  if (sseRefreshTimer !== null) {
    clearTimeout(sseRefreshTimer)
  }
  sseRefreshTimer = setTimeout(() => {
    sseRefreshTimer = null
    const current = selectedProject.value
    if (current) {
      void fetchAdrs(current.project_id, true)
    }
  }, 150)
}

watch(
  () => selectedProject.value?.project_id ?? '',
  (projectId) => {
    void fetchAdrs(projectId, false)
  },
  { immediate: true },
)

useEventListener(['entity.created', 'entity.updated', 'reindex.completed'], handleSSEEvent)
useOnReconnect(handleSSEEvent)

onUnmounted(() => {
  if (activeController) {
    activeController.abort()
  }
  if (sseRefreshTimer !== null) {
    clearTimeout(sseRefreshTimer)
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
      <!-- Header & Status Filter Bar -->
      <div class="rounded-xl border border-line bg-panel/60 p-4 wrap-anywhere">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <div class="flex flex-wrap items-center gap-2.5">
              <h2 class="text-lg font-semibold text-heading">{{ t('adrs.heading') }}</h2>
              <span
                class="rounded-full border border-edge/80 bg-canvas px-2 py-0.5 font-mono text-[11px] text-secondary"
              >
                {{ formatNumber(filteredAdrs.length) }} / {{ formatNumber(allAdrs.length) }}
              </span>
              <span v-if="refreshing" class="font-mono text-[11px] text-accent">
                {{ t('common.sync') }}
              </span>
            </div>
            <p class="mt-0.5 text-xs text-muted">
              {{ t('adrs.description', { project: selectedProject.project_id }) }}
            </p>
          </div>

          <div class="flex max-w-full flex-wrap items-center gap-2 [&>*]:max-w-full">
            <input
              v-model="searchQuery"
              type="search"
              :placeholder="t('adrs.filter')"
              :aria-label="t('adrs.filterLabel')"
              class="w-48 rounded-lg border border-edge/80 bg-canvas px-2.5 py-1.5 text-xs text-body placeholder-muted transition focus:border-focus"
            />
            <select
              v-model="sortMode"
              :aria-label="t('adrs.sort')"
              class="rounded-lg border border-edge/80 bg-canvas px-2.5 py-1.5 text-xs text-body transition focus:border-focus"
            >
              <option value="id">{{ t('adrs.sortId') }}</option>
              <option value="updated">{{ t('adrs.sortUpdated') }}</option>
            </select>
          </div>
        </div>

        <!-- Status Filter Pills -->
        <div
          class="mt-4 flex flex-wrap items-center gap-2 border-t border-line/80 pt-3.5"
          role="tablist"
          :aria-label="t('adrs.status')"
        >
          <button
            type="button"
            role="tab"
            :aria-selected="statusFilter === ''"
            :class="[
              'inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium transition',
              statusFilter === ''
                ? 'border-accent-fill/40 bg-accent-fill/20 text-accent-strong'
                : 'border-line bg-canvas/70 text-muted hover:border-edge hover:text-body',
            ]"
            @click="setStatusFilter('')"
          >
            <span>{{ t('common.all') }}</span>
            <span class="rounded bg-panel/90 px-1.5 py-0.5 font-mono text-[10px]">
              {{ formatNumber(statusCounts.all) }}
            </span>
          </button>

          <button
            v-for="st in ADR_STATUSES"
            :key="st"
            type="button"
            role="tab"
            :aria-selected="statusFilter === st"
            :class="[
              'inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium transition',
              statusFilter === st
                ? statusBadgeClass(st)
                : 'border-line bg-canvas/70 text-muted hover:border-edge hover:text-body',
            ]"
            @click="setStatusFilter(st)"
          >
            <span>{{ codeLabel('status', st) }}</span>
            <span class="rounded bg-canvas/70 px-1.5 py-0.5 font-mono text-[10px]">
              {{ formatNumber(statusCounts[st] ?? 0) }}
            </span>
          </button>

          <button
            v-if="statusFilter || searchQuery"
            type="button"
            class="ml-auto rounded-lg border border-edge bg-panel px-2.5 py-1 text-xs font-medium text-secondary transition hover:bg-subtle hover:text-heading"
            @click="
              () => {
                setStatusFilter('')
                searchQuery = ''
              }
            "
          >
            {{ t('common.reset') }}
          </button>
        </div>
      </div>

      <!-- Error Banner -->
      <div
        v-if="error"
        class="rounded-xl border border-danger-fill/40 bg-danger-fill/10 p-4 text-sm text-danger"
      >
        {{ error }}
      </div>

      <!-- Loading -->
      <div
        v-else-if="loading && allAdrs.length === 0"
        class="rounded-xl border border-line bg-panel/50 p-8 text-center text-sm text-muted"
      >
        {{ t('adrs.loading') }}
      </div>

      <!-- Empty State -->
      <div
        v-else-if="filteredAdrs.length === 0"
        class="rounded-xl border border-line bg-panel/50 p-8 text-center"
      >
        <p class="text-sm font-medium text-secondary">
          {{ allAdrs.length === 0 ? t('adrs.empty') : t('adrs.noMatches') }}
        </p>
        <button
          v-if="statusFilter || searchQuery"
          type="button"
          class="mt-3 rounded-lg border border-edge bg-subtle px-3 py-1.5 text-xs font-medium text-body hover:bg-edge"
          @click="
            () => {
              setStatusFilter('')
              searchQuery = ''
            }
          "
        >
          {{ t('common.clearFilters') }}
        </button>
      </div>

      <!-- ADR List -->
      <div v-else class="min-h-48 flex-1 space-y-3 overflow-y-auto wrap-anywhere">
        <article
          v-for="adr in filteredAdrs"
          :key="adr.uid"
          :class="[
            'relative rounded-xl border bg-panel/60 p-4 transition hover:bg-subtle/60',
            highlightedUids.has(adr.uid)
              ? 'border-accent-fill/70 ring-2 ring-accent-fill/30'
              : adr.status === 'superseded'
                ? 'border-warning-fill/25 bg-panel/40'
                : 'border-line hover:border-edge',
          ]"
        >
          <div class="flex flex-wrap items-start justify-between gap-3">
            <div class="min-w-0 flex-1 basis-64 space-y-2">
              <!-- Top metadata row -->
              <div class="flex flex-wrap items-center gap-2">
                <RouterLink
                  :to="{ name: 'entity-detail', params: { uid: adr.uid } }"
                  class="relative z-10 rounded-md border border-adr-fill/30 bg-adr-fill/15 px-2 py-0.5 font-mono text-xs font-semibold text-adr transition hover:border-adr-fill/60 hover:bg-adr-fill/25"
                >
                  {{ adr.local_id }}
                </RouterLink>

                <span
                  :class="[
                    'rounded-full border px-2 py-0.5 font-mono text-[11px] font-semibold uppercase',
                    statusBadgeClass(adr.status),
                  ]"
                >
                  {{ codeLabel('status', adr.status) }}
                </span>

                <span
                  v-for="tag in adr.tags"
                  :key="tag"
                  class="rounded border border-edge/80 bg-canvas/70 px-1.5 py-0.5 font-mono text-[10px] text-muted"
                >
                  #{{ tag }}
                </span>
              </div>

              <!-- Title -->
              <h3 class="text-base font-semibold leading-snug">
                <RouterLink
                  :to="{ name: 'entity-detail', params: { uid: adr.uid } }"
                  :class="[
                    'transition after:absolute after:inset-0 hover:text-accent',
                    adr.status === 'superseded' ? 'text-secondary line-through decoration-warning-fill/50' : 'text-heading',
                  ]"
                >
                  {{ adr.title }}
                </RouterLink>
              </h3>

              <!-- Bidirectional Supersession Chain Badges -->
              <div
                v-if="
                  (chainData.linksByUid[adr.uid]?.supersededBy.length ?? 0) > 0 ||
                  (chainData.linksByUid[adr.uid]?.supersedes.length ?? 0) > 0
                "
                class="flex flex-wrap items-center gap-2 pt-1 [&_a]:relative [&_a]:flex-wrap"
              >
                <!-- Forward: ADR-001 -> superseded by ADR-004 -->
                <RouterLink
                  v-for="nextId in chainData.linksByUid[adr.uid]?.supersededBy ?? []"
                  :key="`by-${nextId}`"
                  :to="{
                    name: 'entity-detail',
                    params: { uid: adrTargetUid(adr.project_id, nextId) },
                  }"
                  :title="adrTargetTitle(nextId) ? `${nextId}: ${adrTargetTitle(nextId)}` : nextId"
                  class="inline-flex items-center gap-1.5 rounded-lg border border-warning-fill/40 bg-warning-fill/15 px-2.5 py-1 font-mono text-xs font-medium text-warning transition hover:border-warning-fill/70 hover:bg-warning-fill/25"
                >
                  <span>{{ adr.local_id }}</span>
                  <span aria-hidden="true" class="text-warning">→</span>
                  <span class="text-warning">{{ t('adrs.replaced') }}</span>
                  <span class="font-semibold text-warning">{{ nextId }}</span>
                </RouterLink>

                <!-- Backward: ADR-004 -> supersedes ADR-001 -->
                <RouterLink
                  v-for="prevId in chainData.linksByUid[adr.uid]?.supersedes ?? []"
                  :key="`sup-${prevId}`"
                  :to="{
                    name: 'entity-detail',
                    params: { uid: adrTargetUid(adr.project_id, prevId) },
                  }"
                  :title="adrTargetTitle(prevId) ? `${prevId}: ${adrTargetTitle(prevId)}` : prevId"
                  class="inline-flex items-center gap-1.5 rounded-lg border border-info-fill/35 bg-info-fill/15 px-2.5 py-1 font-mono text-xs font-medium text-info transition hover:border-info-fill/70 hover:bg-info-fill/25"
                >
                  <span>{{ adr.local_id }}</span>
                  <span aria-hidden="true" class="text-info">→</span>
                  <span class="text-info">{{ t('adrs.replaces') }}</span>
                  <span class="font-semibold text-info">{{ prevId }}</span>
                </RouterLink>
              </div>
            </div>

            <!-- Right Metadata -->
            <div class="flex shrink-0 flex-col items-end gap-1.5 text-right">
              <span class="font-mono text-[11px] text-muted" :title="t('common.lastUpdated')">
                {{ formatTimestamp(adr.updated_at) }}
              </span>
              <RouterLink
                :to="{ name: 'entity-detail', params: { uid: adr.uid } }"
                class="relative text-xs font-medium text-accent transition hover:text-accent-strong"
              >
                {{ t('adrs.read') }}
              </RouterLink>
            </div>
          </div>
        </article>
      </div>
    </template>
  </section>
</template>
