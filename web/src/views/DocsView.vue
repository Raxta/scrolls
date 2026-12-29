<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter, type LocationQueryRaw } from 'vue-router'
import { apiClient } from '../api/client'
import type { EntityDetail, EntitySummary, SSEEvent } from '../api/types'
import DocsTree from '../components/DocsTree.vue'
import MarkdownViewer from '../components/MarkdownViewer.vue'
import PermalinkButton from '../components/PermalinkButton.vue'
import { useEventListener, useOnReconnect } from '../composables/useEventStream'
import { useSourcePosition } from '../composables/useSourcePosition'
import ProjectPrompt from '../components/ProjectPrompt.vue'
import { useProjects } from '../composables/useProjects'
import { linkExplanation, linkRoute } from '../utils/links'
import {
  extractMarkdownHeadings,
  statusBadgeClass,
  type MarkdownHeading,
} from '../utils/entity'
import { t, formatTimestamp, codeLabel, formatNumber } from '../i18n'
import { LocalizedError, useRequestError } from '../i18n/errors'

const route = useRoute()
const router = useRouter()
const { selectedProject } = useProjects()

const allDocs = ref<EntitySummary[]>([])
const listLoading = ref(false)
const listError = useRequestError('error.docs')

const selectedUid = ref('')
const activeDoc = ref<EntityDetail | null>(null)
useSourcePosition(() => activeDoc.value?.uid)
const docLoading = ref(false)
const docError = useRequestError('error.doc')
const activeHeadingId = ref('')
const liveUpdatedFlash = ref(false)

let listController: AbortController | null = null
let detailController: AbortController | null = null
let sseRefreshTimer: ReturnType<typeof setTimeout> | null = null
let flashTimer: ReturnType<typeof setTimeout> | null = null

function readQueryString(key: string): string {
  const val = route.query[key]
  if (Array.isArray(val)) {
    return typeof val[0] === 'string' ? val[0].trim() : ''
  }
  return typeof val === 'string' ? val.trim() : ''
}

const queryDocParam = computed(() => readQueryString('doc'))

const tocHeadings = computed<MarkdownHeading[]>(() => {
  if (!activeDoc.value?.body_md) {
    return []
  }
  return extractMarkdownHeadings(activeDoc.value.body_md, { minLevel: 2, maxLevel: 3 })
})

const pathBreadcrumbs = computed<string[]>(() => {
  if (!activeDoc.value?.local_id) {
    return []
  }
  return activeDoc.value.local_id.split('/').filter(Boolean)
})

function triggerLiveFlash(): void {
  liveUpdatedFlash.value = true
  if (flashTimer !== null) {
    clearTimeout(flashTimer)
  }
  flashTimer = setTimeout(() => {
    liveUpdatedFlash.value = false
  }, 2500)
}

function selectDoc(doc: EntitySummary, replaceQuery = false): void {
  selectedUid.value = doc.uid
  const nextQuery: LocationQueryRaw = { ...route.query, doc: doc.local_id }
  if (replaceQuery) {
    void router.replace({ query: nextQuery })
  } else {
    void router.push({ query: nextQuery })
  }
}

function scrollToHeading(id: string): void {
  activeHeadingId.value = id
  if (route.hash !== '#' + id) {
    void router.push({ query: route.query, hash: '#' + id })
    return
  }
  const el = document.getElementById(id)
  if (el) {
    el.scrollIntoView({ behavior: 'smooth', block: 'start' })
  }
}

async function fetchDocDetail(uid: string, silent = false): Promise<void> {
  if (!uid) {
    activeDoc.value = null
    docLoading.value = false
    docError.value = null
    return
  }

  if (detailController) {
    detailController.abort()
  }
  const controller = new AbortController()
  detailController = controller

  if (!silent || !activeDoc.value || activeDoc.value.uid !== uid) {
    docLoading.value = true
    docError.value = null
  }

  try {
    const prevRev = activeDoc.value?.uid === uid ? activeDoc.value.revision : null
    const detail = await apiClient.getEntity(uid, controller.signal)
    if (controller.signal.aborted) {
      return
    }
    if (detail.type !== 'doc' || detail.uid !== uid) {
      await router.replace({ name: 'entity-detail', params: { uid }, hash: route.hash })
      return
    }
    activeDoc.value = detail
    docError.value = null
    if (silent && prevRev && prevRev !== detail.revision) {
      triggerLiveFlash()
    }
    if (tocHeadings.value.length > 0 && !tocHeadings.value.some((h) => h.id === activeHeadingId.value)) {
      activeHeadingId.value = tocHeadings.value[0].id
    }
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      return
    }
    docError.value = err
  } finally {
    if (detailController === controller) {
      detailController = null
      docLoading.value = false
    }
  }
}

function pickInitialDoc(docs: EntitySummary[]): EntitySummary | null {
  if (docs.length === 0) {
    return null
  }
  const q = queryDocParam.value
  if (q) {
    const exact = docs.find((d) => d.local_id === q || d.uid === q)
    if (exact) {
      return exact
    }
  }
  const sorted = [...docs].sort((a, b) => a.local_id.localeCompare(b.local_id))
  return sorted[0]
}

async function fetchDocsList(projectId: string, silent = false): Promise<void> {
  if (!projectId) {
    allDocs.value = []
    selectedUid.value = ''
    activeDoc.value = null
    listLoading.value = false
    listError.value = null
    return
  }

  if (listController) {
    listController.abort()
  }
  const controller = new AbortController()
  listController = controller

  if (!silent || allDocs.value.length === 0) {
    listLoading.value = true
    listError.value = null
  }

  try {
    const docs = await apiClient.listProjectEntities(
      projectId,
      { type: 'doc', limit: 1000 },
      controller.signal,
    )
    if (controller.signal.aborted) {
      return
    }

    allDocs.value = docs
    listError.value = null

    if (queryDocParam.value && !docs.some((d) => d.local_id === queryDocParam.value || d.uid === queryDocParam.value)) {
      // A bookmark can contain a former document ID or a workspace path.
      const old = queryDocParam.value + route.hash
      const addresses = old.includes(':') ? [old] : [`${projectId}:doc:${old}`, old]
      const results = await apiClient.resolveLinks(projectId, addresses, controller.signal)
      if (controller.signal.aborted) return
      const link = results.find((item) => item.reason !== 'missing_target' && item.reason !== 'invalid_path') ?? results[0]
      const destination = linkRoute(link)
      if (!destination) throw new LocalizedError(() => linkExplanation(link))
      await router.replace(destination)
      return
    }

    const stillExists = docs.some((d) => d.uid === selectedUid.value)
    if (!stillExists) {
      const initial = pickInitialDoc(docs)
      if (initial) {
        selectedUid.value = initial.uid
        if (queryDocParam.value !== initial.local_id) {
          void router.replace({ query: { ...route.query, doc: initial.local_id } })
        }
      } else {
        selectedUid.value = ''
        activeDoc.value = null
      }
    } else if (silent && selectedUid.value) {
      void fetchDocDetail(selectedUid.value, true)
    }
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      return
    }
    listError.value = err
  } finally {
    if (listController === controller) {
      listController = null
      listLoading.value = false
    }
  }
}

function handleSSEEvent(ev?: SSEEvent): void {
  const proj = selectedProject.value
  if (!proj) {
    return
  }
  if (ev && ev.type !== 'reindex.completed' && ev.project && ev.project !== proj.project_id) {
    if (selectedUid.value) void fetchDocDetail(selectedUid.value, true)
    return
  }
  if (sseRefreshTimer !== null) {
    clearTimeout(sseRefreshTimer)
  }
  sseRefreshTimer = setTimeout(() => {
    sseRefreshTimer = null
    const current = selectedProject.value
    if (current) {
      void fetchDocsList(current.project_id, true)
    }
  }, 150)
}

watch(
  () => selectedProject.value?.project_id ?? '',
  (projectId) => {
    selectedUid.value = ''
    activeDoc.value = null
    void fetchDocsList(projectId, false)
  },
  { immediate: true },
)

watch(
  () => queryDocParam.value,
  (docParam) => {
    if (!docParam || allDocs.value.length === 0) {
      return
    }
    const match = allDocs.value.find((d) => d.local_id === docParam || d.uid === docParam)
    if (match && match.uid !== selectedUid.value) {
      selectedUid.value = match.uid
    }
  },
)

watch(
  () => selectedUid.value,
  (uid) => {
    activeHeadingId.value = ''
    void fetchDocDetail(uid, false)
  },
)

useEventListener(['entity.created', 'entity.updated', 'artifact.added', 'reindex.completed'], handleSSEEvent)
useOnReconnect(handleSSEEvent)

onUnmounted(() => {
  if (listController) {
    listController.abort()
  }
  if (detailController) {
    detailController.abort()
  }
  if (sseRefreshTimer !== null) {
    clearTimeout(sseRefreshTimer)
  }
  if (flashTimer !== null) {
    clearTimeout(flashTimer)
  }
})
</script>

<template>
  <section class="h-full">
    <ProjectPrompt v-if="!selectedProject" />

    <div
      v-else-if="listError"
      class="rounded-xl border border-danger-fill/40 bg-danger-fill/10 p-4 text-sm text-danger"
    >
      {{ listError }}
    </div>

    <div
      v-else-if="listLoading && allDocs.length === 0"
      class="rounded-xl border border-line bg-panel/50 p-8 text-center text-sm text-muted"
    >
      {{ t('docs.loading') }}
    </div>

    <div
      v-else-if="allDocs.length === 0"
      class="rounded-xl border border-line bg-panel/50 p-8 text-center"
    >
      <h2 class="text-base font-semibold text-heading">{{ t('docs.empty') }}</h2>
      <p class="mt-1.5 text-sm text-muted">
        {{ t('docs.noPages', { project: selectedProject.project_id }) }}
      </p>
    </div>

    <!-- Two-pane Docs Browser + Right TOC -->
    <div v-else class="flex h-full flex-col gap-4 md:flex-row">
      <!-- Left Pane: Hierarchical Docs Tree -->
      <DocsTree
        class="min-h-40 shrink-0 max-md:max-h-[35%] md:w-56 md:max-w-[28%] xl:w-64"
        :docs="allDocs"
        :selected-uid="selectedUid"
        @select="selectDoc"
      />

      <!-- Center Pane: Document Viewer -->
      <div :key="activeDoc?.uid" class="min-h-48 min-w-0 flex-1 overflow-auto wrap-anywhere">
        <div
          v-if="docError"
          class="rounded-xl border border-danger-fill/40 bg-danger-fill/10 p-4 text-sm text-danger"
        >
          {{ docError }}
        </div>

        <div
          v-else-if="docLoading && !activeDoc"
          class="rounded-xl border border-line bg-panel/50 p-8 text-center text-sm text-muted"
        >
          {{ t('docs.loadingDoc') }}
        </div>

        <article
          v-else-if="activeDoc"
          class="rounded-xl border border-line bg-panel/60"
        >
          <!-- Document Header -->
          <header class="border-b border-line/80 p-5">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex flex-wrap items-center gap-1.5 font-mono text-xs text-muted">
                <template v-for="(seg, idx) in pathBreadcrumbs" :key="`${seg}-${idx}`">
                  <span v-if="idx > 0" class="text-muted">/</span>
                  <span :class="idx === pathBreadcrumbs.length - 1 ? 'text-doc' : 'text-muted'">
                    {{ seg }}
                  </span>
                </template>
              </div>

              <div class="flex flex-wrap items-center gap-2">
                <span
                  v-if="liveUpdatedFlash"
                  class="rounded-full border border-success-fill/40 bg-success-fill/15 px-2 py-0.5 font-mono text-[10px] font-semibold text-success"
                >
                  {{ t('docs.live') }}
                </span>
                <span
                  :class="[
                    'rounded-full border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase',
                    statusBadgeClass(activeDoc.status),
                  ]"
                >
                  {{ codeLabel('status', activeDoc.status) }}
                </span>
                <PermalinkButton :to="{ name: 'entity-detail', params: { uid: activeDoc.uid }, hash: route.hash }" />
                <RouterLink
                  :to="{ name: 'entity-detail', params: { uid: activeDoc.uid }, query: { history: '1' } }"
                  class="rounded-lg border border-accent-fill/35 bg-accent-fill/10 px-3 py-1.5 text-xs font-medium text-accent-strong hover:bg-accent-fill/20"
                >
                  {{ t('history.heading') }}
                </RouterLink>
                <RouterLink
                  :to="{ name: 'entity-detail', params: { uid: activeDoc.uid } }"
                  class="rounded-md border border-edge/80 bg-canvas px-2 py-0.5 font-mono text-[11px] text-secondary transition hover:border-accent-fill/50 hover:text-heading"
                >
                  {{ t('docs.entity') }}
                </RouterLink>
              </div>
            </div>

            <h2 class="mt-2.5 text-xl font-semibold tracking-tight text-heading">
              {{ activeDoc.title }}
            </h2>

            <div class="mt-2.5 flex flex-wrap items-center gap-2 text-xs text-muted">
              <span class="font-mono text-[11px] text-muted">
                {{ t('common.updated') }} {{ formatTimestamp(activeDoc.updated_at) }}
              </span>
              <span
                v-for="tag in activeDoc.tags"
                :key="tag"
                class="rounded border border-edge/80 bg-canvas/70 px-1.5 py-0.5 font-mono text-[10px] text-muted"
              >
                #{{ tag }}
              </span>
            </div>

            <!-- Compact TOC for viewports narrower than xl -->
            <details
              v-if="tocHeadings.length > 0"
              class="mt-4 rounded-lg border border-line bg-canvas/70 p-3 xl:hidden"
            >
              <summary class="cursor-pointer font-mono text-[11px] font-semibold uppercase tracking-wider text-secondary">
                {{ t('docs.onPage') }} ({{ formatNumber(tocHeadings.length) }})
              </summary>
              <ul class="mt-2 space-y-1">
                <li v-for="heading in tocHeadings" :key="heading.id">
                  <button
                    type="button"
                    :class="[
                      'block w-full truncate rounded px-2 py-1 text-left text-xs transition',
                      heading.level === 3 ? 'pl-5' : '',
                      activeHeadingId === heading.id
                        ? 'bg-accent-fill/15 text-accent-strong'
                        : 'text-muted hover:bg-subtle/70 hover:text-body',
                    ]"
                    @click="scrollToHeading(heading.id)"
                  >
                    {{ heading.text }}
                  </button>
                </li>
              </ul>
            </details>
          </header>

          <!-- Document Body -->
          <div class="p-5 lg:p-6">
            <MarkdownViewer
              v-if="activeDoc.body_md.trim()"
              :content="activeDoc.body_md"
              :links="activeDoc.link_occurrences"
            />
            <p v-else class="text-sm italic text-muted">
              {{ t('docs.emptyBody') }}
            </p>
          </div>
        </article>
      </div>

      <!-- Right Pane: Table of Contents (H2 / H3) -->
      <aside
        v-if="activeDoc"
        class="hidden w-56 max-w-[22%] shrink-0 wrap-anywhere xl:block"
        :aria-label="t('docs.toc')"
      >
        <div class="flex max-h-full flex-col rounded-xl border border-line bg-panel/60 p-3.5">
          <h3 class="font-mono text-[11px] font-semibold uppercase tracking-wider text-secondary">
            {{ t('docs.onPage') }}
          </h3>

          <p v-if="tocHeadings.length === 0" class="mt-2.5 text-xs text-muted">
            {{ t('docs.noHeadings') }}
          </p>

          <ul v-else class="mt-2.5 space-y-1 overflow-y-auto">
            <li v-for="heading in tocHeadings" :key="heading.id">
              <button
                type="button"
                :class="[
                  'block w-full truncate rounded-md border-l-2 py-1 pr-2 text-left text-xs transition',
                  heading.level === 3 ? 'pl-4' : 'pl-2.5',
                  activeHeadingId === heading.id
                    ? 'border-accent-fill bg-accent-fill/10 font-medium text-accent-strong'
                    : 'border-transparent text-muted hover:border-muted hover:text-body',
                ]"
                :title="heading.text"
                @click="scrollToHeading(heading.id)"
              >
                {{ heading.text }}
              </button>
            </li>
          </ul>
        </div>
      </aside>
    </div>
  </section>
</template>
